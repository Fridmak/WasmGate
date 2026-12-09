# Плагины (ABI v4)

WasmGate исполняет L4- и L7-плагины через `wazero`. Все десять собранных
[примеров](../../plugins/rust/examples/README.md) используют ABI v4. Загрузчик
отклоняет модули v3; старого рантайма и fallback нет. Экспорты, биты
возможностей и формат сообщений описаны в [контракте ABI v4](plugin-abi-v4.md).

## Режимы инспекции

| `data_mode` | Что проверяется | Маршрутизация |
|---|---|---|
| Не задан | L4: `on_accept`, `on_close` или `on_close_ex` | Нет |
| `once` | Первое чтение клиента до подключения к бэкенду | Да |
| `headers` | Полные индексированные заголовки HTTP/1 до подключения к бэкенду | Да |
| `http` | Каждый запрос и ответ keep-alive HTTP/1-соединения | Только с `head_policy: first` |
| `stream` | Блоки байтов в обоих направлениях | Нет |

- Без `body_policy` режим `headers` проверяет **только первый запрос**.
  Следующие запросы keep-alive проходят без инспекции. Поддерживаются
  HTTP/1.0 и HTTP/1.1 с CRLF. Размер заголовков ограничен `max_header_bytes`
  (по умолчанию 16 КиБ) и 512 полями; сбор ограничен `inspect_timeout`.
  Для `headers` требуется положительный `timeout`.
- `http` держит одно соединение для многих сообщений. С `head_policy: first`
  (по умолчанию) он проверяет первый запрос и либо отдаёт соединение opaque
  relay (без `body_policy`), либо проводит один фреймированный обмен. С
  `head_policy: each` он проверяет каждый запрос, и соединение живёт до
  закрытия пиром, отказа по вердикту или ошибки framing. В полёте всегда не
  более одного запроса: следующий head читается только после пересылки
  предыдущего ответа, поэтому pipelined-байты ждут в буфере соединения. Если
  финальный ответ приходит до конца загрузки, соединение закрывается.
  `route_pools` с `each` запрещён.
- `once` проверяет первое чтение, а не полное сообщение. `stream` видит
  границы чтений, а не запросов. Оба режима не меняют данные. При
  `idle_timeout: 0` режимы `once` и `headers` без body-политики могут
  вернуться к `splice(2)` на Linux.
- При терминации TLS плагин получает открытые данные. При passthrough он
  видит зашифрованный поток. `headers` и `http` несовместимы с
  SNI-маршрутизацией без терминации TLS.
- `alpn: [h2]` допускается только там, где нет HTTP/1-инспекции. `headers` и
  `http` отвергают его при загрузке, а h2-соединение на таком листенере
  закрывается сразу после handshake. `once` и `stream` получают HTTP/2 как
  opaque-байты: они видят бинарные кадры, а не запросы, поэтому маршрутизация
  и вердикты применяются к блокам байтов.

## Бюджеты исполнения и время жизни соединения

Любой листенер с плагином обязан задать положительный `hook_budget_per_conn`.
Ключ требуется во всех режимах, включая L4-lifecycle; значения по умолчанию и
предупреждения нет, конфигурация без него отклоняется при загрузке. Бюджет
учитывает измеренный span вызова гостя для каждого хука. В него не входят
ожидание слота инстанса, TLS, чтение для инспекции и relay I/O.

```yaml
plugin:
  path: "../plugins/rust/examples/http_body_guard/http_body_guard.wasm"
  data_mode: headers
  timeout: 1s
  hook_budget_per_conn: 250ms    # обязательно, > 0
  hook_budget_per_second: 2s     # опционально: пополнение на листенер; 0 = выкл
```

- Когда бюджет соединения исчерпан, следующие вызовы `on_event` на этом
  соединении отклоняются, а соединение закрывается. `on_accept` и `on_close`
  никогда не гейтятся; их время по-прежнему учитывается, а `on_close`
  вызывается ровно один раз на принятое соединение. Лимит может пересечь не
  более одного вызова на каждого конкурентного вызывающего.
- `hook_budget_per_second` добавляет листенерное ведро токенов в единицах
  времени гостя. Оно гейтит только `on_event`: пустое ведро никогда не
  отклоняет `on_accept`. Ведро стартует полным, с одной секундой кредита. `0`
  выключает лимит.
- `max_conn_lifetime` на листенере не связан с бюджетом гостя. Это
  необязательный wall-clock лимит с момента разрешающего `on_accept`. Дедлайн
  отменяет контекст релея и закрывает обе стороны тем же путём, что и
  shutdown. `0` выключает лимит. Для SSE и других долгих потоков задавайте
  время жизни больше ожидаемого потока либо не задавайте вовсе.
- Срез по бюджету или времени жизни не виден на проводе; он отражается в
  `wasmgate_plugin_budget_denied_total`, `wasmgate_plugin_verdicts_total`,
  `wasmgate_connections_lifetime_closed_total` и существующих счётчиках
  отказов (см. [метрики](metrics.md)).

## Политика HTTP-тела

```yaml
plugin:
  path: "../plugins/rust/examples/http_body_guard/http_body_guard.wasm"
  data_mode: headers
  timeout: 1s
  inspect_timeout: 3s
  body_policy: both          # request, response или both
  mutation_policy: replace  # none (по умолчанию) | replace | redact; replace требует CapMutation
  hook_budget_per_conn: 250ms
```

**`body_policy` выбирает, какие body-события видит гость. Сколько сообщений она
покрывает, решает режим.** Настройка выбирает,
какие body-события получает гость; границы сообщений проверяются в обоих
направлениях в любом случае, а `response` и `both` дополнительно отправляют
head ответа. В режиме `headers` политика относится к единственному
открывающему запросу, который проверяет режим, поэтому оба сокета закрываются
после его финального ответа: это свойство режима вместе с политикой, а не
ограничение механизма инспекции, который поддерживает много сообщений на
соединении. В режиме `http` та же политика применяется к каждому сообщению
соединения, и соединение остаётся открытым до отказа, ошибки framing, раннего
финального ответа во время незавершённой загрузки или закрытия пиром.
Заголовки не переписываются, чтобы объявить закрытие.

```yaml
plugin:
  path: "../plugins/rust/examples/http_guard/http_guard.wasm"
  data_mode: http
  head_policy: each          # first (по умолчанию) | each
  state_scope: connection    # message (по умолчанию) | connection
  state_model: envelope      # envelope (по умолчанию) | pinned
  body_policy: both
  hook_budget_per_conn: 250ms
```

- Запрос без `Content-Length` считается запросом без тела. Для ответа
  требуется один корректный `Content-Length`, кроме HEAD и статусов 204,
  205 и 304. Длина в ответе на HEAD или в 304 относится к представлению, не
  к телу. `max_body_bytes` (по умолчанию 1 МиБ) ограничивает заявленную длину
  в обоих направлениях и проверяется до чтения тела. Тело до EOF, CONNECT,
  апгрейды, `Expect`, промежуточные ответы и неоднозначные длины не
  поддерживаются. `Transfer-Encoding: chunked` принимается только с
  `chunked: decode`.
- Заголовки ответа удерживаются до проверки. `inspect_timeout` отсчитывается
  от первого байта ответа; чтобы ограничить ожидание молчащего бэкенда,
  задайте `idle_timeout`. Чтение, захватившее данные за границей тела,
  отклоняется; следующий обмен не пересылается. Ошибка транспорта до конца
  тела закрывает соединение. Ранний финальный ответ прерывает только ту часть
  загрузки, для которой нужно ещё одно чтение с клиента; уже прочитанные байты
  тела уходят в бэкенд до закрытия.
- `mutation_policy: replace` разрешает замену проверяемого блока байт только
  на блок той же длины. Мутации заголовков запрещены. Ошибка политики
  закрывает соединение; уже отправленные байты при этом отозвать нельзя.
  Прокси не декодирует сжатие и не пересчитывает прикладные контрольные суммы.
- `mutation_policy: redact` разрешает гостю с `CapSpans` называть свежие
  диапазоны тела в OUT-секции 9; ядро маскирует их `*` на месте. Длина тела и
  `Content-Length` не меняются, поэтому ни один байт head не переписывается.
  В одном событии не более 128 диапазонов по 1..1024 байта, помещающихся в
  свежий payload. Spans никогда не адресуют префикс overlap, SSE-единицу или
  opaque-чанк: некорректная или неразрешённая запись, замена вместе со spans
  или spans на не-body событии закрывают соединение. В режиме `framed`
  редакция, как и замена, потоковая по юнитам: уже пересланные байты отозвать
  нельзя.
- Состояние необязательно: если плагин объявил обе state-возможности,
  прокси хранит отдельное ограниченное состояние для каждого направления.
  `state_scope` задаёт время жизни: `message` (по умолчанию) сбрасывает
  состояние направления на каждом его head; `connection` хранит его до
  закрытия соединения. Состояние применяется после успешной проверки
  разрешающего результата; отказ сохраняет предыдущее состояние.
  `state_model` задаёт владельца: `envelope` (по умолчанию) передаёт состояние
  в секциях ABI и возвращает инстанс гостя в пул после каждого вызова;
  `pinned` закрепляет один инстанс за соединением, и гость хранит состояние в
  своей памяти. `pinned` требует `state_scope: connection`, потому что ядро не
  может сбросить память гостя на границе сообщения. В обеих моделях состояние
  одного соединения не читается другим; это инвариант, а не предупреждение.
  Глобальные переменные WASM не заменяют состояние соединения в режиме
  `envelope`: инстансы переиспользуются.

## Chunked-тела и SSE-события

`data_mode: http` принимает `Transfer-Encoding: chunked` только при
`chunked: decode`; значение по умолчанию `reject` сохраняет прежний отказ.
`chunked: decode` декодирует каждый чанк для инспекции, но пересылает исходные
байты провода: строки размера чанка, CRLF и терминальный чанк не
переписываются, поэтому замена той же длины правит только payload.
Chunked-тело завершается событием `Last` нулевой длины с терминальным чанком.
Грамматика строгая: chunk extensions, trailers, одиночный LF, больше 16
hex-цифр и декодированное тело больше `max_body_bytes` — ошибки фрейминга;
`Transfer-Encoding` вместе с `Content-Length` — тоже ошибка в обоих
направлениях.

```yaml
plugin:
  path: "../plugins/rust/examples/http_body_guard/http_body_guard.wasm"
  data_mode: http
  head_policy: each
  chunked: decode           # reject (по умолчанию) | decode
  body_policy: both
  hook_budget_per_conn: 250ms
```

`sse: events` выравнивает ответ `text/event-stream` по событиям: одно
завершённое событие (заканчивается пустой строкой) — одно событие фазы 6, и
гость должен объявить `CapSSEEvents`. Прокси пересылает событие N сразу, как
только пришла его пустая строка, и не ждёт событие N+1. Событие больше границы
юнита (32 КиБ) — ошибка фрейминга, событие никогда не разрезается. Событие
может занимать несколько чанков и собирается до отправки.

```yaml
plugin:
  path: "../plugins/rust/examples/http_body_guard/http_body_guard.wasm"
  data_mode: http
  head_policy: each
  sse: events               # body (по умолчанию) | events
  hook_budget_per_conn: 250ms
```

`sse: events` требует `data_mode: http`, несовместим с `body_mode: buffered`
и `mutation_policy: replace` или `redact` и может сочетаться с
`chunked: decode`; адаптер событий декодирует chunked SSE-тело даже при
`chunked: reject`. Chunked SSE-поток завершается событием `Last` нулевой длины
с терминальным чанком;
поток с `Content-Length` помечает последнее событие `Last`. Незавершённый
хвостовой ивент пересылается, но не отправляется в плагин. Листенер с
`chunked: decode` или `sse: events` всегда работает через по-сообщенческий
цикл сессии, даже с `head_policy: first`.

## Межблочная детекция (overlap)

`overlap_bytes` хранит последние N свежих байтов тела каждого направления и
добавляет их к следующему событию тела. Гость может найти шаблон,
пересекающий границу чтения или чанка, не ведя собственный префикс. Значение
— 0 (по умолчанию) или 1..64, требует `body_policy` и гостя с `CapOverlap`
(бит 11); модуль без бита отвергается при загрузке.

```yaml
plugin:
  path: "../plugins/rust/examples/secret_redact/secret_redact.wasm"
  data_mode: http
  head_policy: each
  body_policy: both
  overlap_bytes: 32          # 0 (по умолчанию) .. 64
  hook_budget_per_conn: 250ms
```

- Гость видит один непрерывный blob: первые байты (не больше `overlap_bytes`)
  уже пересланы, остальное свежее. Ядро пересылает только свежие байты;
  overlap никогда не уходит пиру второй раз (I13.1). Замена той же длины и
  диапазон spans разрешаются только в свежем хвосте.
- Окно скользит по всему направлению и сбрасывается на границах сообщений.
  Разрез на три части собирается, когда окно покрывает все предыдущие байты;
  именно `CapOverlap` позволяет секции дойти до гостя.
- Overlap — только детекция. Ядро не может переписать уже ушедшие байты,
  поэтому гость, нашедший совпадение с overlap, обязан вернуть запрет (I13.3).
  Holdback в этом режиме отсутствует: `holdback_bytes` — отдельный opt-in
  механизм для маскирования, его нет в текущем релизе.
- Секрет длиннее окна можно пропустить. Детекция на исчерпывающей матрице
  разрезов полна для секрета длины L при `overlap_bytes >= L - 1`; при более
  коротком окне число промахов зависит от размера последней части, а предел
  документирован как 64 байта.
- У `body_mode: buffered` нет границы блока, поэтому он отвергается вместе с
  `overlap_bytes > 0`. `chunked: decode` и `sse: events` сохраняют свой
  фрейминг; overlap применяется к событиям тела фаз 2 и 4, но не к SSE-событиям
  фазы 6.
- `plugins/rust/examples/secret_redact/` покрывает и этот режим: если событие тела
  не является единственным буферным `First | Last`, гость сканирует общий
  payload на объявленный ключ и запрещает полное или разрезанное совпадение.
  В его фикстурах есть ключ, разрезанный между двумя блоками.

## Тела целиком в буферном режиме

`body_mode: buffered` делает единицей инспекции всё тело сообщения. Ядро
накапливает тело и, если в нём есть хотя бы один байт, отправляет ровно одно
событие `First | Last`. Оно применяет выбранный путь эффекта и только после
этого пересылает head и тело. При `redact` гость возвращает spans OUT-секции 9,
ядро маскирует названные свежие байты на месте, а длина и `Content-Length` не
меняются. Иначе гость может вернуть необязательный `BodyReplace`, и ядро
пересчитывает `Content-Length`. Гость видит сообщение целиком, поэтому ему не
нужно состояние между блоками, а замена может быть короче, равной или длиннее
исходного тела. У тела нулевой длины нечего инспектировать и заменять, поэтому
события нет, а head уходит сразу.

```yaml
plugin:
  path: "../plugins/rust/examples/secret_redact/secret_redact.wasm"
  data_mode: http
  head_policy: each
  body_policy: both
  body_mode: buffered
  mutation_policy: redact
  max_buffered_body: 32768   # по умолчанию 32 КиБ; на сообщение, оба направления
  hook_budget_per_conn: 250ms
```

- Для тела длиной хотя бы один байт до вердикта его события не пересылается ни
  один байт тела и ни один байт head. Отказ, некорректная span-запись,
  некорректная или слишком большая замена и тело больше `max_buffered_body`
  закрывают соединение: у пира остаётся ноль байт сообщения. У тела нулевой
  длины события нет и заменять нечего, поэтому пересылается только head.
  Транспортная ошибка до заявленного конца тоже закрывает соединение;
  буферное тело никогда не пересылается частично.
- На пути замены ядро переписывает `Content-Length` под длину замены и
  передаёт остальные байты head без изменений. Путь spans маскирует на месте и
  ничего не переписывает. В этом режиме поддерживается только identity
  framing через `Content-Length`; `Transfer-Encoding` отвергается до чтения
  тела.
- У листенера ровно один механизм тела. `buffered` нельзя совмещать с
  `chunked: decode`, `sse: events`, `mutation_policy: replace` и
  `overlap_bytes > 0`. Он сочетается с `mutation_policy: redact`: эта политика
  выбирает spans вместо замены тела и не требует `CapBodyReplace`.
  `holdback_bytes` в текущем релизе отсутствует, настроить его нельзя.
  `max_buffered_body` принимается только вместе с `buffered`.
- Память ограничена на направление: `max_buffered_body` плюс один буфер
  замены. IN-окно — это большее из 40 КиБ (минимум для framed-заголовков) и
  `max_buffered_body + 4224`; OUT-окно равно `max_buffered_body + 4224`. Гость
  обязан экспортировать `wg_buf_len >= inCap + outCap` и
  `wg_out_len >= outCap`. `max_memory_pages` должен покрывать оба окна, иначе
  валидация падает и называет оба числа. Макрос Rust SDK `wg_sdk::plugin!`
  задаёт размеры окон явно (внутри он использует `wg_v4_plugin_window!`);
  стандартные окна `wg_v4_plugin!` слишком малы для буферного режима, потому
  что ядро выводит оба окна из `max_buffered_body` независимо от выбранного
  эффекта.
- Буферизация меняет задержку на атомарность: запрос уходит в upstream после
  прихода тела, а буферный ответ не стримится. SSE и долгие выгрузки остаются
  на `framed`. `body_mode` применяется к обоим инспектируемым направлениям;
  направление выбирает `body_policy`.
- `plugins/rust/examples/secret_redact/` — эталонный гость: при
  `mutation_policy: redact` он возвращает spans для объявленных строковых полей
  JSON (`password`, `token`, `secret`, `api_key`, `authorization`,
  `access_token`, `refresh_token`) во всём теле, сохраняет длину тела и
  отклоняет структурно некорректное тело. Замену тела он не возвращает и
  `CapBodyReplace` не объявляет. При включённом `overlap_bytes` он работает
  как детектор: сканирует `overlap + fresh` и запрещает разрезанное или полное
  совпадение ключа. Гость написан на `wg-sdk`; его `.wasm` собран с
  `wg_sdk::plugin!` под лимит сообщения 32 КиБ.

## Локальный прогон плагина

`wasmgate plugin` выполняет один собранный модуль на JSON-фикстурах. Используется
тот же `abi4.Engine`, что и в прокси: модуль компилируется, его экспорты и
объявленные cap-биты проверяются, а результат читается через обычный
OUT-конверт. Команда работает только локально: не открывает сокеты и не
запускает listener.

```bash
wasmgate plugin run  --wasm plugins/rust/examples/http_guard/http_guard.wasm \
                     --fixture fixture.json
wasmgate plugin test --wasm plugins/rust/examples/ipguard/ipguard.wasm \
                     --fixtures fixtures/
wasmgate plugin new  my_guard --dir plugins
wasmgate plugin new  my_go_guard --lang go --dir plugins
```

Фикстура задаёт фазу и блок события в base64:

```json
{
  "name": "allow-get",
  "phase": "request_headers",
  "block": "R0VUIC8gSFRUUC8xLjENCg==",
  "headers": ["Host: example.test"],
  "expect": {"verdict": "allow"}
}
```

`phase` обязательна и принимает значения `lifecycle`, `request_headers`,
`request_body`, `response_headers`, `response_body`, `sse_event` или `opaque`. Поля
`flags`, `state`, `conn` и `counters` опциональны. Для фикстуры
`request_body` или `response_body`, проверяющей замену тела целиком, задайте
`"body_replace": true`: раннер добавит план-бит `InspectBodyReplace` и примет
OUT-секцию 11 от гостя с `CapBodyReplace`. Для проверки span-редакции задайте
`"spans": true`: раннер добавит `CapSpans` и примет OUT-секцию 9, а
`expect.spans` сравнит диапазоны `{start, end}` в порядке свежего payload.
`spans` и `body_replace` взаимоисключающи. Поле `"overlap"` (base64) задаёт
префикс секции 7; раннер добавит `CapOverlap` в требуемые возможности. Если
задан `headers`, `block` может
быть пустым или содержать только стартовую строку; строки заголовков
добавляются до построения host-индекса. `expect` сравнивает вердикт и
указанные `mutation`, `body_replace`, `spans` или `state`. `plugin test` печатает
`PASS` или `FAIL` по каждому файлу и завершается с ненулевым кодом, если хотя
бы одна фикстура не прошла.

`plugin run --json` и `plugin test --json` печатают машиночитаемый результат.
Держите отдельный каталог фикстур на каждого гостя. Инструмент берёт один
модуль и прогоняет все файлы каталога через него, поэтому разные гости в одном
каталоге дают ошибки загрузки, похожие на провал фикстур. В репозитории
фикстуры гостя лежат рядом с ним (`plugins/rust/examples/<guest>/fixtures`), а
регрессионные фикстуры раннера — в `internal/plugindev/testdata/<guest>`.
`plugin new` копирует встроенный шаблон и отказывается перезаписывать
существующий каталог. `--lang rust` (по умолчанию) копирует Rust-шаблон,
`--lang go` — шаблон на TinyGo. Rust и target `wasm32-unknown-unknown` либо
TinyGo и target `wasm-unknown` нужны только для сборки `.wasm`, а не для
запуска инструмента. Шаблоны используют `wg-sdk 4.x` и Go SDK соответственно,
собираются и тестируются в этом репозитории; команды сборки и нативных тестов
перечислены в их README.

## Плагин на SDK

`plugins/rust/sdk/` — крейт `wg-sdk 4.x`. Он оборачивает низкоуровневые биндинги
`wg-common` в то, что нужно политике, и не добавляет модулю ни одного импорта.
Версия крейта совпадает с major-версией ABI; переговоров о версии во время
работы нет.

```rust
use wg_sdk::{caps, plugin, Ctx, Phase, Verdict};

plugin!(caps::HTTP_HEADERS | caps::BODY_REPLACE, handle, 80 * 1024, 40 * 1024);

fn handle(ctx: &mut Ctx<'_>) -> Verdict {
    if ctx.flags().truncated() {
        return Verdict::DENY;
    }
    match ctx.phase() {
        Phase::RequestHeaders | Phase::ResponseHeaders => Verdict::ALLOW,
        Phase::RequestBody | Phase::ResponseBody => redact(ctx),
        Phase::Opaque => Verdict::DENY,
    }
}
```

`Phase` — это enum ABI, реэкспортированный SDK: новая фаза контракта ломает
исчерпывающий `match` в политике, а не молча пропускается.

L4-листенер использует `lifecycle!` вместо `plugin!`, с одной политикой на оба
хука:

```rust
use wg_sdk::{lifecycle, Hook, LifecycleCtx, Verdict};

lifecycle!(guard);

fn guard(ctx: LifecycleCtx) -> Verdict {
    match ctx.phase {
        Hook::Accept if ctx.peer.as_ipv4().is_some_and(|ip| ip[3] == 99) => Verdict::DENY,
        Hook::Accept | Hook::Close => Verdict::ALLOW,
    }
}
```

`lifecycle!` объявляет `CapLifecycle`, экспортирует `wg_abi`, `wg_caps`,
`on_accept` и `on_close_ex` и ставит panic handler. `on_accept` сохраняет
соединение только при `ALLOW`; любой ненулевой вердикт его закрывает. Вердикт
close игнорируется. `Hook` показывает, какой хук работает, поэтому один
исчерпывающий `match` обслуживает оба. `LifecycleCtx` содержит `conn_id`,
`peer`, `rx_bytes`, `tx_bytes` и `phase`. `PeerAddr` разбирает слова
`ip_hi`/`ip_lo`, превращает IPv4-mapped форму в `V4` и реализует `Display`.
У `on_accept` в ABI v4 нет идентификатора соединения, поэтому на
`Hook::Accept` поле `conn_id` равно `0`; исходный порт `LifecycleCtx` тоже не
отдаёт.

SDK экспортирует `on_close_ex`, а не `on_close`: только форма `_ex` передаёт
`conn_id`. Ядро принимает любой из двух хуков и вызывает ровно один. В одном
крейте используйте либо `plugin!`, либо `lifecycle!`: каждый экспортирует
метаданные и panic handler. Модулю, которому нужны и L4 lifecycle, и L7
события, придётся объявить метаданные через `wg_v4_metadata!` и написать два
lifecycle-экспорта вручную.

| API | Назначение |
|---|---|
| `plugin!(caps, policy[, in_len, out_len])` | Экспорты, panic handler, окна IN/OUT |
| `lifecycle!([caps,] policy)` | `CapLifecycle`, `on_accept`, `on_close_ex`, panic handler |
| `Ctx` | `phase()`, `flags()`, `body()`, `fresh()`, `overlap()`, `payload()`, `headers()`, `request_line()`, `state::<T>()`, `out()` |
| `LifecycleCtx` | `conn_id`, `peer`, `rx_bytes`, `tx_bytes`, `phase` |
| `PeerAddr` | `from_words`, `is_ipv4`, `octets`, `as_ipv4`, `Display`; IPv4-mapped и IPv6 |
| `Hook` | `Accept`, `Close` |
| `Payload` | `overlap()`, `fresh()`, `byte()`, `find()`, `find_ci()`, `contains()`; поиск через границу overlap |
| `Out` | `replace_body`, `replace`, `replace_same_len`, `rewrite_body`, `spans`, `state`, `allow`, `deny` |
| `Verdict` | `ALLOW`, `DENY`, `route(index)` |
| `matcher::Matcher` | Поиск по нескольким подстрокам без аллокаций: `find`, `matches`, варианты без учёта регистра |
| `json::strings` | Итератор строковых литералов с обработкой экранирования, признаком ключа и глубиной контейнера |
| `State` / `Bytes<N>` | Типизированное состояние фиксированного размера с явными ошибками missing, size и overflow |

`Out` отображает каждый эффект на существующую секцию и cap-бит:

| Метод | OUT-секция | Capability |
|---|---|---|
| `replace_same_len` | 6 mutation | `CapMutation` |
| `spans` | 9 spans | `CapSpans` |
| `replace`, `replace_body`, `rewrite_body` | 11 body replace | `CapBodyReplace` |
| `state` | 5 state | `CapStateOut` |

### Go SDK

`plugins/go/sdk` — пакет `wg` для гостей на TinyGo. Это отдельный Go-модуль:
он импортирует только `unsafe`, держит те же статические окна IN 44 КиБ и OUT
4 КиБ, что и Rust SDK, и не добавляет модулю ни одного импорта.
Lifecycle-политика регистрирует хуки, event-политика — одну функцию и
объявляет возможности, которые читает или пишет:

```go
func init() { wg.Handle(inspect) }

func inspect(ctx *wg.Ctx) wg.Verdict {
	if _, ok := ctx.Headers().First([]byte("host")); !ok {
		return wg.VerdictDeny
	}
	return wg.VerdictAllow
}
```

| API | Назначение |
|---|---|
| `wg.Handle(policy[, wg.WithCaps(...)])` | Регистрация event-политики и её cap-битов |
| `wg.OnAccept`, `wg.OnClose` | Регистрация L4 lifecycle-хуков |
| `wg.Ctx` | `Phase`, `Body`, `Fresh`, `Overlap`, `Headers`, `StartLine`, `State`, `Conn`, `Counters`, `Out` |
| `wg.Out` | `State`, `ReplaceSameLen`, `ReplaceBody`, `Allow`, `Deny` |
| `wg.Matcher` | Поиск по нескольким подстрокам без аллокаций: `Find`, `FindFrom`, `IsMatch`, `IsMatchCI`, `IsExactCI` |
| `wg.JSONStrings` | Итератор строковых литералов с экранированием, признаком ключа и глубиной |
| `wg.Run` | Нативный harness: политика без Wasm и без аллокаций |

Макросов в Go нет, поэтому ABI-экспорты остаются в пакете гостя и
переадресуются в SDK; `wasmgate plugin new NAME --lang go` генерирует эти
объявления. Та же политика запускается обычным `go test` через `wg.Run`.

SDK — библиотека разбора: она не использует WASI, сокеты, файлы, часы и
генератор случайных чисел. Go-тест читает собранные эталонные модули, включая
ipguard на TinyGo, и проверяет, что их секции импортов пусты (`I7.1`, `A44`).

Та же функция политики запускается под `cargo test` через
`wg_sdk::testing::run` с фейковым `Ctx` и разобранным `Outcome`:

```rust
#[test]
fn allows_a_head() {
    let mut out = [0u8; 64];
    let mut scratch = [0u8; 64];
    let mut test = wg_sdk::testing::Test::new(
        wg_sdk::Phase::RequestHeaders,
        b"",
        &mut out,
        &mut scratch,
    );
    test.request_line = Some(wg_sdk::RequestLine {
        method: b"GET",
        target: b"/",
        version: b"HTTP/1.1",
    });
    assert_eq!(
        wg_sdk::testing::run(test, inspect).verdict,
        wg_sdk::Verdict::ALLOW
    );
}
```

`plugins/rust/template/` — стартовая точка для событий, которую копирует
`wasmgate plugin new --lang rust`; она собирается и тестируется в этом
репозитории. `plugins/rust/template-lifecycle/` — L4-вариант на `lifecycle!`;
это отдельный шаблон, а не цель `plugin new`.
`plugins/rust/examples/secret_redact/` — эталонный гость уровня SDK;
`plugins/rust/examples/ipguard/` — lifecycle-гость на `lifecycle!`, а
`plugins/rust/examples/http_body_guard/` сохраняет реализацию на голом
`wg-common` как низкоуровневый пример. `plugins/go/template/` — шаблон для
`--lang go`, `plugins/go/examples/ipguard/` — lifecycle-пример.

Сборка и проверка SDK и гостей:

```bash
cd plugins/rust/sdk
cargo test --locked

cd ../examples
cargo test --locked -p wg-common -p secret_redact -p ipguard
cargo build --locked --workspace --release --target wasm32-unknown-unknown

cd ../template-lifecycle
cargo test --locked

cd ../../go/sdk && go test ./...
cd ../examples/ipguard && go test ./... &&
    tinygo build -o ipguard.wasm -target=wasm-unknown -gc=leaking -no-debug .
```

## Песочница и миграция

У гостя нет WASI, доступа к сокетам, файлам, часам и генератору случайных чисел.
По умолчанию лимит памяти — 17 страниц (1,06 МиБ) на инстанс: это потолок, а
не начальный размер. Референсные гости, собранные с `.cargo/config.toml` из
этого репозитория, запрашивают 1–2 страницы; тот же потолок вмещает и модули
со стандартным стеком Rust 1 MiB. Движок ограничивает число
простаивающих инстансов, а `max_instances` (по умолчанию 64, жёсткий предел
1024) ограничивает число одновременных инстансов на listener; запросы сверх
лимита ждут слот или завершаются по дедлайну. `max_conns`, если задан,
ограничивает число активных соединений. Загрузка ограничена 5 с, у хука свой
`timeout` (по умолчанию 1 с). Ошибка или таймаут закрывает соединение и
уничтожает инстанс. После разрешающего `on_accept` хук `on_close` или
`on_close_ex` вызывается ровно один раз, включая сбои TLS, заголовков,
маршрутизации и dial до старта релея.

## Отличия от legacy-рантайма v3

ABI v4 — меньший fail-closed контракт, а не полная замена всех возможностей v3.
Следующие поведения v3 намеренно отсутствуют:

- мутация непрозрачных чанков `stream`; замены и span-маски доступны только для
  событий тела при `body_policy`: замены — с `mutation_policy: replace`, spans —
  с `mutation_policy: redact`;
- постоянное состояние между произвольными чанками потока и состояние
  keep-alive между обменами; состояние существует только для фаз
  заголовков/тела, выбранных `body_policy`;
- fallback с `on_headers` на `on_data`; модуль обязан экспортировать v4-хуки
  `on_event` для объявленного плана.

Развёртыванию, которое зависит от этих возможностей, нужен редизайн гостя или
конфигурации, а не только пересборка.

При переходе с v3 пересоберите плагины: добавьте `wg_abi` и `wg_caps`, замените
L7-хуки на `on_event` и используйте OUT для состояния и замен. L4-плагин
объявляет `CapLifecycle`. Плагины ранней реализации v4, которые меняют тело,
теперь требуют `mutation_policy: replace` или `mutation_policy: redact` для
span-масок в конфигурации. Полное сопоставление
хуков и параметров конфигурации — в [руководстве по миграции](migration-to-v4.md).

```bash
cd plugins/rust/sdk
cargo test --locked

cd ../examples
cargo test --locked -p wg-common -p secret_redact
cargo build --locked --workspace --release --target wasm32-unknown-unknown
```

Демо: [`configs/showcase.yaml`](../../configs/showcase.yaml). Проверка:
`wasmgate -config configs/showcase.yaml -validate`.
