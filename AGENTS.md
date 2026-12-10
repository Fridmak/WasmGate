# WasmGate — инструкции для агента

Этот файл дополняет глобальный `~/.config/opencode/AGENTS.md`. Разделы «Язык» и «Документация метода» из глобального файла обязательны и не переопределяются.

## Agent skills

### Issue tracker

Issues tracked in GitHub Issues for `Fridmak/WasmGate` via `gh`. See `docs/agents/issue-tracker.md`.

### Domain docs

Single-context domain docs (`GLOSSARY.md` + `docs/adr/` at repo root). See `docs/agents/domain.md`.

## Обзор репозитория

WasmGate — TCP/L4 reverse proxy на Go + опциональная control plane на .NET 10 (Native AOT API, SQLite). Data plane — один статический бинарник без CGO; control plane управляет агентами, релизами, сертификатами и деплоями.

- `cmd/wasmgate/` — flags/process wiring data plane.
- `internal/` — Go-пакеты: `config`, `proxy/*`, `plugin/abi4/*`, `tlspeek`, `ratelimit`, `observe`, `controlplane/*`.
- `control-plane/` — C# solution (`WasmGate.Control.sln`), API/Core/Infrastructure + xunit tests.
- `deployments/` — Dockerfiles, compose-сценарии, systemd, dev certs.
- `docs/en/`, `docs/ru/` — продуктовая документация; пары должны обновляться вместе.
- `configs/` — reference/showcase конфиги; `configs/wasmgate.yaml` — пример, не self-contained runtime.

## Команды проверки

### Go (data plane)

```bash
go build ./...
go test ./...
go test -race ./...          # Linux/CI; на Windows без C toolchain использовать Docker
go vet ./...
gofmt -l .                   # должен быть пустым
golangci-lint run            # v2 config: .golangci.yml
make build                   # bin/wasmgate
```

### .NET (control plane)

```bash
cd control-plane
dotnet build WasmGate.Control.sln -c Release
dotnet test  WasmGate.Control.sln -c Release
dotnet format WasmGate.Control.sln --verify-no-changes
```

Native AOT publish требует C toolchain (MSVC на Windows, `clang` + `zlib` на Linux). Для локальной проверки достаточно framework-dependent publish: `dotnet publish src/WasmGate.Control.Api -c Release -p:PublishAot=false -o out`.

### gRPC contract

Общий контракт: `control-plane/src/WasmGate.Control.Api/Protos/agent_control.proto`. После изменения:

```bash
make proto   # regenerates internal/controlplane/wasmgatepb
```

C# bindings генерируются сборкой; Go bindings проверяются в репозитории.

## Документация и контент

- Любой tracked-документ существует в паре: `README.md` / `README.ru.md`, `docs/en/...` / `docs/ru/...`. Изменяй обе версии в одном коммите.
- Не утверждай в документации больше, чем делает код. Ограничения фиксируй явно и, если нужно, заводи follow-up issue.
- Для публичных Go/C# API следуй глобальному правилу документации метода; перед написанием доков загружай `@method-documentation`.

## Git / ветки / релизы

- Долгоживущие ветки: `main`, `stable`, `develop`; они защищены от deletion/force-push.
- Рабочие изменения делай в feature/fix/test ветках; в `main/stable/develop` попадай через PR/merge по принятому процессу.
- Один логический change-set на PR. Не смешивай unrelated refactor/format/docs.

## Особенности проекта

- Data plane hot path критичен: без лишних аллокаций, без lock/mutex/semaphore в relay hot path; `splice`/zero-copy поведение не ломать.
- Тесты Go рядом с исходником (`*_test.go`); тесты C# в `control-plane/tests/WasmGate.Control.Tests/`.
- Flaky/infra failures фиксировать отдельно от продуктовых регрессий; не маскировать `Sleep`.
- Security-sensitive зоны: admin API auth/host filter, gRPC mTLS/cert lifecycle, artifact signing/verification, rate/concurrency limits, config validation. При изменениях проверяй default-config behaviour и fail-fast инварианты.
