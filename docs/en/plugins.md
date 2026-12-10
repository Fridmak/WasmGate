# Plugins (ABI v4)

WasmGate runs L4 lifecycle and L7 plugins through `wazero`. All eleven prebuilt
[reference guests](../../plugins/rust/examples/README.md) use ABI v4. The loader
rejects legacy modules; there is no v3 runtime or fallback. For exports,
capability bits, and wire layout, see the [ABI v4 contract](plugin-abi-v4.md).

## Choose an inspection mode

| `data_mode` | Dispatch | Routing |
|---|---|---|
| omitted | L4 `on_accept`, `on_close` or `on_close_ex` | No |
| `once` | First opaque client read, before dialing | Yes |
| `headers` | Complete, indexed HTTP/1 request head before dialing | Yes |
| `http` | Every request and response of a keep-alive HTTP/1 connection | With `head_policy: first` only |
| `stream` | Opaque reads in both directions | No |

- Without a body policy, `headers` inspects **only the opening request**;
  later keep-alive messages are relayed without inspection. The head must
  be HTTP/1.0 or HTTP/1.1, use CRLF, and fit `max_header_bytes` (default 16 KiB)
  and 512 fields. `inspect_timeout` bounds head collection; `timeout` must
  be positive for a headers listener.
- `http` keeps one connection for many messages. With `head_policy: first`
  (the default) it inspects the first request and either hands the connection
  to the opaque relay (no `body_policy`) or runs one framed exchange. With
  `head_policy: each` it inspects every request head, and the connection
  stays open until a peer closes it, a verdict denies a message, or a framing
  error ends it. Exactly one request is in flight: the next head is read only
  after the previous response is forwarded, so pipelined request bytes wait in
  the connection buffer. A final response that arrives before the upload ends
  closes the connection. `route_pools` is refused with `each`.
- `once` is a first-read routing hint, not complete message inspection.
  `stream` sees read boundaries, not messages. Both are read-only. With
  `idle_timeout: 0`, `once` and header-only listeners can resume Linux splice.
- TLS termination provides plaintext. TLS passthrough provides encrypted
  records; do not use `headers` with passthrough SNI routing.
- `alpn: [h2]` is accepted only where no HTTP/1 inspection runs. `headers` and
  `http` refuse it at load, and an h2 connection on such a listener is closed
  after the handshake. `once` and `stream` receive HTTP/2 as opaque bytes: they
  see binary frames, not requests, so routing and verdicts apply to chunks.

## Execution budgets and connection lifetime

Every listener with a plugin must set `hook_budget_per_conn` to a positive
duration. The key is required in every mode, including L4 lifecycle listeners;
there is no default and no warning, and a configuration without it is rejected
at load. The budget charges the measured guest call span of every hook. It does
not charge time spent waiting for an instance slot, TLS, inspection reads, or
relay I/O.

```yaml
plugin:
  path: "../plugins/rust/examples/http_body_guard/http_body_guard.wasm"
  data_mode: headers
  timeout: 1s
  hook_budget_per_conn: 250ms    # required, > 0
  hook_budget_per_second: 2s     # optional listener-wide refill; 0 = off
```

- When the per-connection budget is exhausted, further `on_event` calls on that
  connection are refused and the connection is closed. `on_accept` and
  `on_close` are never gated; their time is still charged, and `on_close` runs
  exactly once per accepted connection. At most one in-flight call per
  concurrent caller can cross the limit.
- `hook_budget_per_second` adds a listener-wide token bucket measured in guest
  time. It gates `on_event` only: an empty bucket never rejects `on_accept`.
  The bucket starts full with one second of credit. `0` disables it.
- `max_conn_lifetime` on the listener is separate from the guest budget. It is
  an optional wall-clock limit measured from the accepted `on_accept` verdict.
  The deadline cancels the relay context, which closes both sockets through the
  same path as shutdown. `0` disables it. SSE and other long-lived streams need
  a lifetime longer than the expected stream, or no lifetime at all.
- Budget and lifetime cuts are silent on the wire; they are visible in
  `wasmgate_plugin_budget_denied_total`, `wasmgate_plugin_verdicts_total`,
  `wasmgate_connections_lifetime_closed_total`, and the existing rejection
  counters (see [metrics](metrics.md)).

## HTTP body policy

```yaml
plugin:
  path: "../plugins/rust/examples/http_body_guard/http_body_guard.wasm"
  data_mode: headers
  timeout: 1s
  inspect_timeout: 3s
  body_policy: both          # request, response, or both
  mutation_policy: replace  # none (default) | replace | redact; replace needs CapMutation
  hook_budget_per_conn: 250ms
```

**A `body_policy` selects the body events the guest sees. The mode decides how
many messages it covers.** It selects
the body events the guest sees; framing is enforced in both directions either
way, and `response` and `both` also dispatch the response head. In `headers`
mode the policy belongs to the single opening request the mode inspects, so
both sockets close after its final response: that is a property of the mode
combined with the policy, not a limit of the inspection engine, which supports
many messages per connection. In `http` mode the same policy applies to every
message of the connection, and the connection stays open until a deny, a
framing error, an early final response during an unfinished upload, or a peer
close. Headers are not rewritten to advertise a close.

```yaml
plugin:
  path: "../plugins/rust/examples/http_guard/http_guard.wasm"
  data_mode: http
  head_policy: each          # first (default) | each
  state_scope: connection    # message (default) | connection
  state_model: envelope      # envelope (default) | pinned
  body_policy: both
  hook_budget_per_conn: 250ms
```

- A request without `Content-Length` has no body. A response must have a
  single valid `Content-Length`, except for HEAD and statuses 204, 205 and
  304. A length on HEAD or 304 describes a representation, not body bytes.
  `max_body_bytes` (default 1 MiB) bounds the declared length in both
  directions and is checked before any body bytes are read. HTTP/1 upgrades,
  CONNECT, `Expect`, informational responses, close-delimited bodies, and
  ambiguous lengths are not supported. `Transfer-Encoding: chunked` is
  supported only with `chunked: decode`.
- Response heads are held until validated and, if selected, inspected. A
  split response head has its own `inspect_timeout` measured from its first
  byte; set a listener `idle_timeout` to also bound a silent peer. Reads
  crossing the declared body end are rejected, and later messages are never
  forwarded. A transport error before the body ends closes the exchange. An
  early final response aborts only the part of an upload that still needs a
  client read; body bytes already read are forwarded before the connection
  closes.
- With `mutation_policy: replace`, a guest can replace an inspected body
  chunk with exactly the same number of bytes. A body replacement cannot edit a
  head; header masking and dropping are a separate `header_ops` mechanism.
  An unauthorized or invalid replacement closes the connection. Body checks
  are streaming, not atomic over the whole message: bytes already forwarded
  cannot be recalled on a later rejection. The proxy does not decode content
  encodings or update application-level checksums/signatures.
- With `mutation_policy: redact`, a guest declaring `CapSpans` names fresh body
  ranges in OUT section 9 and the kernel masks them with `*` in place. The body
  length and `Content-Length` stay unchanged, so no head byte is rewritten.
  Each event names at most 128 ranges of 1..1024 bytes that fit the fresh
  payload. Spans never address the overlap prefix, an SSE unit or an opaque
  chunk: an invalid or unauthorized record, a replacement sent together with
  spans, or a span on a non-body event closes the connection. In `framed` mode,
  redaction is streaming per unit, like replacement: bytes already forwarded
  cannot be recalled. Set `holdback_bytes` to withhold the unit tail so a
  cross-unit match can be masked before it is forwarded.
- State is optional. Guests declaring both state capabilities can keep small,
  separate state values per direction. `state_scope` selects the lifetime:
  `message` (default) resets a direction's state at each head of that
  direction; `connection` keeps it until the connection closes. State is
  applied only after a valid allowed result; a deny keeps the previous state.
  `state_model` selects ownership: `envelope` (default) carries state in the
  ABI sections and returns the guest instance to the pool after every call;
  `pinned` keeps one instance for the connection and the guest stores state in
  its own memory. `pinned` requires `state_scope: connection`, because the
  kernel cannot reset guest memory at a message boundary. In both models the
  state of one connection is never readable by another; this is an invariant,
  not a warning. Do not use persisted Wasm globals as session state in
  `envelope` mode: pooled instances are reused across connections.

## Header operations

`header_ops: true` lets a guest mask or drop individual headers of an inspected
request or response head. It requires `data_mode: http`, `head_policy: each`,
and a guest declaring `CapHeaderOps` (bit 10); a module without the bit is
refused at load. `data_mode: headers` and `http` with `head_policy: first` are
refused at validation: the one-head compatibility path has no per-message head
rebuild. The value defaults to `false`.

```yaml
plugin:
  path: "../plugins/rust/examples/secret_redact/secret_redact.wasm"
  data_mode: http
  head_policy: each
  header_ops: true
  hook_budget_per_conn: 250ms
```

- A head event carries the usual IN header index. The guest returns OUT
  section 10 records in guest order: little-endian
  `{op u8, reserved u8, index u16}`, four bytes each, at most 128 records per
  event. `op` is `1` (mask) or `2` (drop); `reserved` must be zero. `index`
  addresses an entry of that event's header index, which is capped at 512
  entries like any other head.
- A mask overwrites the value bytes with `*` and changes nothing else: the
  name, colon, spacing, CRLF and the total head length stay unchanged. A drop
  removes the complete header line, name through value and CRLF, and keeps the
  order of the remaining lines.
- The kernel rebuilds the head and re-parses it with the request or response
  grammar before forwarding. A malformed record, an out-of-range index, an
  index entry that does not describe a header line, a forbidden name, or a
  rebuilt head that does not re-parse denies the message and closes the
  connection; nothing of that head is forwarded.
- Framing and connection state are protected. `Content-Length`,
  `Transfer-Encoding`, `Connection`, `Upgrade`, `Expect`, `Keep-Alive`, `TE`,
  `Trailer` and `Proxy-Connection` cannot be dropped; `Content-Length` and
  `Transfer-Encoding` cannot be masked. Names compare case-insensitively, and
  framing is derived from the original head, so a drop never changes the body
  length the relay uses.
- Header ops apply per head and never leak into the next message of a
  keep-alive connection. They do not require `body_policy`, and they add no
  response-head event: a response head is inspected only when the plan selects
  it, for example with `body_policy: response` or `both`. Section 10 is
  mutually exclusive with mutation (6), spans (9) and body replacement (11) in
  one event: header and body effects are separate.
- `plugins/rust/examples/secret_redact/` is the reference guest for this
  mechanism: with `header_ops: true` it masks the first `Authorization` header
  on request and response heads, and a head without that header is allowed
  without an effect. Its header fixture is
  `08_header_mask_authorization.json`.

## Chunked bodies and SSE events

`data_mode: http` accepts `Transfer-Encoding: chunked` only when the listener
sets `chunked: decode`; the default `reject` keeps the pre-P3 refusal.
`chunked: decode` decodes each chunk for inspection and forwards the original
wire bytes: chunk-size lines, CRLF and the terminating chunk are not rewritten,
so a same-length replacement touches only payload bytes. A chunked body ends
with a zero-length `Last` event carrying the terminating chunk. The grammar is
strict: chunk extensions, trailers, a bare LF, more than 16 hex digits and a
decoded body above `max_body_bytes` are framing errors, and so is
`Transfer-Encoding` together with `Content-Length` in either direction.

```yaml
plugin:
  path: "../plugins/rust/examples/http_body_guard/http_body_guard.wasm"
  data_mode: http
  head_policy: each
  chunked: decode           # reject (default) | decode
  body_policy: both
  hook_budget_per_conn: 250ms
```

`sse: events` makes a `text/event-stream` response event-aligned: one complete
event, ending with an empty line, is one phase 6 event and requires a guest
declaring `CapSSEEvents`. The proxy forwards event N as soon as its empty line
arrives; it does not wait for event N+1. An event above the unit bound (32 KiB)
is a framing error and an event is never split. An event may span several
chunks and is reassembled before dispatch.

```yaml
plugin:
  path: "../plugins/rust/examples/sse_guard/sse_guard.wasm"
  data_mode: http
  head_policy: each
  sse: events               # body (default) | events
  hook_budget_per_conn: 250ms
```

`plugins/rust/examples/sse_guard/` is the reference guest for this phase: it
declares `CapSSEEvents`, allows clean events and denies an event containing a
blocked marker.

`sse: events` requires `data_mode: http`, excludes `body_mode: buffered` and
`mutation_policy: replace` or `redact`, and can be combined with
`chunked: decode`; the event adapter decodes a chunked SSE body even when
`chunked` is `reject`. A chunked SSE stream ends with a zero-length `Last`
event carrying the terminating
chunk; a `Content-Length` stream marks its final event `Last`. An incomplete
trailing event is forwarded but not dispatched. `sse: events` always runs the
per-message session loop, even with `head_policy: first`, because it inspects
the response direction. `chunked: decode` alone does not: without a body policy
no body is inspected, so `head_policy: first` still hands the connection to the
opaque relay and chunked bytes pass through untouched.

## Cross-unit detection (overlap)

`overlap_bytes` keeps the last N fresh body bytes of each direction and prepends
them to the next body event. A guest can then match a pattern that crosses a
read or chunk boundary without carrying its own prefix. The value is 0 (the
default) or 1..64, requires `body_policy`, and requires a guest declaring
`CapOverlap` (bit 11); a module without the bit is refused at load.

```yaml
plugin:
  path: "../plugins/rust/examples/secret_redact/secret_redact.wasm"
  data_mode: http
  head_policy: each
  body_policy: both
  overlap_bytes: 32          # 0 (default) .. 64
  hook_budget_per_conn: 250ms
```

- The guest sees one contiguous blob: the first `overlap_len` bytes are the
  already-inspected prefix, the rest is fresh. The prefix normally holds bytes
  that were already forwarded; holdback can leave part of it unforwarded and
  carry the same bytes again in fresh (see
  [holdback](#holdback-for-framed-redaction)). The kernel forwards only the
  fresh bytes; overlap is never sent to the peer a second time (I13.1). A
  same-length replacement and a span range are resolved in the fresh tail only.
- The window slides over the whole direction and resets at message boundaries.
  A three-way split is reassembled when the window covers every earlier byte;
  `CapOverlap` is what lets the section travel to the guest.
- Overlap by itself is detection-only. The kernel cannot rewrite bytes that
  already left the proxy, so a guest that finds a match touching the overlap
  must return a deny (I13.3). Holdback is a separate opt-in mechanism:
  `overlap_bytes` repeats the inspected prefix, normally bytes that were
  already forwarded, while `holdback_bytes` withholds bytes that were not
  forwarded yet. See
  [holdback for framed redaction](#holdback-for-framed-redaction).
- A secret longer than the window can be missed. Detection over an exhaustive
  split matrix is complete for a secret of length L when
  `overlap_bytes >= L - 1`; with a shorter window the miss count follows the
  final-part size, and the limit is documented as 64 bytes.
- `body_mode: buffered` has no unit boundary and is refused with
  `overlap_bytes > 0`. `chunked: decode` and `sse: events` keep their framing;
  overlap applies to phase 2 and phase 4 body events, not to phase 6 SSE
  events.
- `plugins/rust/examples/secret_redact/` also covers this mode: when a body event is
  not the single `First | Last` buffered event, it scans the combined payload
  for a declared key and denies a split or complete match. Its fixtures include
  a key cut across two units.

## Holdback for framed redaction

`holdback_bytes` lets framed redaction mask a match that crosses a unit
boundary without buffering the whole message. With a positive N, the kernel
withholds the last N bytes of every framed identity unit from the peer until
the next read and prepends them to the next unit. The held tail is carried in
the fresh payload, not in a new ABI section, so the section layout does not
change. A span returned for the unit may cover the tail; the kernel masks it in
place before the tail is forwarded with the next unit. The final unit is never
withheld: its tail is released after the guest has seen it with `Last`. A deny
on that unit forwards no tail byte. The value is 0 (the default) or 1..256; 0
leaves the framed path unchanged.

```yaml
plugin:
  path: "./redactor.wasm"    # must declare CapSpans and return section 9 spans
  data_mode: http
  head_policy: each
  body_policy: request
  mutation_policy: redact
  holdback_bytes: 32         # 0 (default) .. 256
  hook_budget_per_conn: 250ms
```

- Overlap and holdback protect opposite sides of a unit. `overlap_bytes`
  normally repeats bytes that were already forwarded, so the guest can detect a
  match; `holdback_bytes` keeps bytes that were not forwarded yet, so the guest
  can mask a match. A holdback listener requires `mutation_policy: redact`
  (masking) or `overlap_bytes > 0` (detection). With both, the overlap window
  is the tail of the inspected stream and can include part of the held tail, so
  all or part of the tail can appear twice in the next event: once in the
  overlap prefix and again in the fresh payload. The guest must not treat the
  duplicate as new input.
- Holdback is available only on identity-framed bodies in `data_mode: http`
  with `head_policy: each` and `body_policy`. It is refused with
  `body_mode: buffered`, `chunked: decode`, `sse: events` and
  `head_policy: first`; it is also refused with `data_mode: headers`, where
  `head_policy` cannot be set.
- The holdback buffer is at most 256 bytes per direction per connection and
  does not grow with the body. The cost is tail latency: only the last N bytes
  of a non-final unit wait for the next read. A body that arrives as a single
  unit is its own `Last` unit, so nothing is withheld.
- For a pattern of length L, `holdback_bytes >= L - 1` is the full guarantee:
  every occurrence is presented whole to the guest in some event before any of
  its bytes are forwarded. With `redact` the guest can name spans for it; with
  overlap-only detection it can deny the unit. A smaller N gives partial
  protection: the head of a longer occurrence may already be forwarded, and the
  kernel cannot mask it retroactively; the guest can only deny such a unit.
- Spans returned with a held unit still address only fresh bytes; the overlap
  prefix stays out of bounds. `secret_redact` is the buffered-redaction and
  overlap-detection reference, not a holdback example: it names spans only for
  one complete `First | Last` unit without overlap and otherwise denies when it
  finds a declared key.

## Buffered whole-message bodies

`body_mode: buffered` makes one complete message body the unit of inspection.
The kernel accumulates the whole body and, for a body with at least one byte,
dispatches exactly one `First | Last` body event. It applies the configured
effect path and only then forwards the head and body. With `redact`, the guest
returns OUT section 9 spans, the kernel masks the named fresh bytes in place,
and the length and `Content-Length` stay unchanged. Otherwise the guest may
return an optional `BodyReplace`, and the kernel recomputes `Content-Length`. A
guest sees the whole message, so it does not need cross-unit state, and a
replacement may be shorter, equal or longer than the original. A zero-length
body has nothing to inspect or replace, so it produces no body event and the
head is forwarded directly.

```yaml
plugin:
  path: "../plugins/rust/examples/secret_redact/secret_redact.wasm"
  data_mode: http
  head_policy: each
  body_policy: both
  body_mode: buffered
  mutation_policy: redact
  max_buffered_body: 32768   # default 32 KiB; per message, both directions
  hook_budget_per_conn: 250ms
```

- For a body with at least one byte, no body byte and no head byte is forwarded
  before its event returns a verdict. A deny, an invalid span record, an invalid
  or oversize replacement, and a body above `max_buffered_body` close the
  connection with zero bytes of the message at the peer. A zero-length body has
  no event and nothing to replace, so only its head is forwarded. A transport
  error before the declared end is also refused: a buffered body is never
  forwarded partially.
- On the replacement path, the kernel rewrites `Content-Length` to the
  replacement length and forwards every other head byte unchanged. The span
  path masks in place and rewrites nothing. Identity `Content-Length` framing is
  the only supported framing in this mode; `Transfer-Encoding` is refused
  before the body is read.
- A listener has exactly one body mechanism. `buffered` cannot be combined
  with `chunked: decode`, `sse: events`, `mutation_policy: replace`,
  `overlap_bytes > 0` or `holdback_bytes > 0`. It can be combined with
  `mutation_policy: redact`, which selects spans instead of a replacement body
  and does not require `CapBodyReplace`. `max_buffered_body` is accepted only
  with `buffered`.
- Memory is bounded per direction by `max_buffered_body` plus one replacement
  buffer. The IN window is the larger of 40 KiB (the framed header minimum) and
  `max_buffered_body + 4224`; the OUT window is `max_buffered_body + 4224`. The
  guest must export `wg_buf_len >= inCap + outCap` and
  `wg_out_len >= outCap`. `max_memory_pages` must cover both windows, otherwise
  validation fails and names both numbers. The Rust SDK's
  `wg_sdk::plugin!` macro sizes both windows explicitly (it wraps
  `wg_v4_plugin_window!`); the default `wg_v4_plugin!` windows are too small
  for buffered mode because the kernel derives both windows from
  `max_buffered_body` whatever effect is selected.
- Buffering trades latency for atomicity: the request reaches the upstream
  after its body arrives, and a buffered response is not streamed. SSE and
  long downloads stay on `framed`. `body_mode` applies to both inspected
  directions; use `body_policy` to select a direction.
- `plugins/rust/examples/secret_redact/` is the conformance guest: with
  `mutation_policy: redact` it returns spans for declared JSON string fields
  (`password`, `token`, `secret`, `api_key`, `authorization`, `access_token`,
  `refresh_token`) in a whole body, preserves the body length, and denies a
  structurally malformed body. It returns no body replacement and does not
  declare `CapBodyReplace`. With `overlap_bytes` it switches to detection: it
  scans `overlap + fresh` and denies a split or complete key match. It is
  written on `wg-sdk`; its `.wasm` is built with `wg_sdk::plugin!` for a 32 KiB
  message limit.

## Run a plugin locally

`wasmgate plugin` executes one compiled module against JSON fixtures. It uses
the same `abi4.Engine` as the proxy: the module is compiled, its exports and
declared capability bits are validated, and the result is read through the
normal OUT envelope. The command is local only; it opens no sockets and does
not start a listener.

```bash
wasmgate plugin run  --wasm plugins/rust/examples/http_guard/http_guard.wasm \
                     --fixture fixture.json
wasmgate plugin test --wasm plugins/rust/examples/ipguard/ipguard.wasm \
                     --fixtures fixtures/
wasmgate plugin new  my_guard --dir plugins
wasmgate plugin new  my_go_guard --lang go --dir plugins
```

A fixture names the phase and carries the event block as base64:

```json
{
  "name": "allow-get",
  "phase": "request_headers",
  "block": "R0VUIC8gSFRUUC8xLjENCg==",
  "headers": ["Host: example.test"],
  "expect": {"verdict": "allow"}
}
```

`phase` is required and is one of `lifecycle`, `request_headers`,
`request_body`, `response_headers`, `response_body`, `sse_event` or `opaque`.
`flags`, `state`, `conn` and `counters` are optional. A `request_body` or
`response_body` fixture that exercises whole-body replacement
sets `"body_replace": true`; the runner then adds the `InspectBodyReplace` plan
bit and accepts OUT section 11 from a guest declaring `CapBodyReplace`. A
fixture that exercises span redaction sets `"spans": true`; the runner adds
`CapSpans` and accepts OUT section 9, and `expect.spans` compares `{start, end}`
ranges in fresh-payload order. `spans` and `body_replace` are mutually
exclusive. A `request_headers` or `response_headers` fixture that exercises
header operations sets `"header_ops": true`; the runner adds `CapHeaderOps` and
accepts OUT section 10, and `expect.header_ops` compares `{op, index}` records
(`op` is `"mask"` or `"drop"`) in guest order. `header_ops` is mutually
exclusive with `spans` and `body_replace`. A body fixture may set `"overlap"`
(base64) to exercise the section 7 prefix; the runner adds `CapOverlap` to the
required capabilities. When
`headers` is present, `block` may be empty or hold only the start line; the
runner appends the header lines before building the host index. `expect`
compares the verdict and any listed `mutation`, `body_replace`, `spans`,
`header_ops` or `state`. `plugin test` prints `PASS` or `FAIL` per file and
exits non-zero when any fixture fails.

Keep one fixture directory per guest. The runner takes a single module and runs
every file in the directory against it, so mixing guests in one directory
produces load errors that read like fixture failures. The repository keeps
guest fixtures beside the guest (`plugins/rust/examples/<guest>/fixtures`) and the
runner regression fixtures in `internal/plugindev/testdata/<guest>`.

`plugin run --json` and `plugin test --json` print machine-readable results.
`plugin new` copies the embedded template and refuses to overwrite an existing
directory. `--lang rust` (the default) copies the Rust template; `--lang go`
copies the TinyGo template. Rust and the `wasm32-unknown-unknown` target, or
TinyGo and its `wasm-unknown` target, are needed only to build the `.wasm`, not
to run the tool. The templates use `wg-sdk 4.x` and the Go SDK respectively and
are built and tested in this repository; their READMEs list the build and
native-test commands.

## Write a plugin on the SDK

`plugins/rust/sdk/` is the `wg-sdk 4.x` crate. It wraps the raw `wg-common` ABI
bindings in the pieces a policy needs, without adding an import to the module.
The crate version tracks the ABI major version; there is no runtime
negotiation.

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

`Phase` is the ABI enum, re-exported by the SDK: adding a phase to the contract
makes an exhaustive policy match fail to compile instead of silently skipping
the event.

An L4 listener uses `lifecycle!` instead of `plugin!`, with one policy for both
hooks:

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

`lifecycle!` declares `CapLifecycle`, exports `wg_abi`, `wg_caps`, `on_accept`
and `on_close_ex`, and installs the panic handler. `on_accept` keeps the
connection only on `ALLOW`; any nonzero verdict denies it. The close verdict is
ignored. `Hook` says which hook is running, so one exhaustive `match` serves
both. `LifecycleCtx` carries `conn_id`, `peer`, `rx_bytes`, `tx_bytes` and
`phase`. `PeerAddr` decodes the `ip_hi`/`ip_lo` words, unwraps the IPv4-mapped
form into `V4`, and implements `Display`. `on_accept` has no connection id in
ABI v4, so `conn_id` is `0` on `Hook::Accept`; the source port is not exposed by
`LifecycleCtx` either.

The SDK exports `on_close_ex`, not `on_close`: it is the only close hook that
carries `conn_id`. The kernel accepts either hook and calls exactly one. Use
either `plugin!` or `lifecycle!` in a crate, not both, because each exports the
metadata and panic handler; a module that needs both L4 lifecycle and L7 events
declares its metadata with `wg_v4_metadata!` and writes the two lifecycle
exports by hand.

| API | Purpose |
|---|---|
| `plugin!(caps, policy[, in_len, out_len])` | Exports, panic handler, IN/OUT windows |
| `lifecycle!([caps,] policy)` | `CapLifecycle`, `on_accept`, `on_close_ex`, panic handler |
| `Ctx` | `phase()`, `flags()`, `body()`, `fresh()`, `overlap()`, `payload()`, `headers()`, `request_line()`, `state::<T>()`, `out()` |
| `LifecycleCtx` | `conn_id`, `peer`, `rx_bytes`, `tx_bytes`, `phase` |
| `PeerAddr` | `from_words`, `is_ipv4`, `octets`, `as_ipv4`, `Display`; IPv4-mapped and IPv6 |
| `Hook` | `Accept`, `Close` |
| `Payload` | `overlap()`, `fresh()`, `byte()`, `find()`, `find_ci()`, `contains()`, searching across the overlap boundary |
| `Out` | `replace_body`, `replace`, `replace_same_len`, `rewrite_body`, `spans`, `state`, `allow`, `deny` |
| `Verdict` | `ALLOW`, `DENY`, `route(index)` |
| `matcher::Matcher` | Allocation-free multi-pattern search: `find`, `matches`, case-insensitive variants |
| `json::strings` | String-literal iterator with escape handling, key flag and container depth |
| `State` / `Bytes<N>` | Fixed-size typed state with explicit missing, size and overflow errors |

`Out` maps each effect to an existing section and capability bit:

| Method | OUT section | Capability |
|---|---|---|
| `replace_same_len` | 6 mutation | `CapMutation` |
| `spans` | 9 spans | `CapSpans` |
| `header_ops` | 10 header ops | `CapHeaderOps` |
| `replace`, `replace_body`, `rewrite_body` | 11 body replace | `CapBodyReplace` |
| `state` | 5 state | `CapStateOut` |

### Go SDK

`plugins/go/sdk` is the `wg` package for TinyGo guests. It is a separate Go
module, imports only `unsafe`, owns the same 44 KiB IN and 4 KiB OUT windows as
the Rust SDK, and adds no import to the module. A lifecycle policy registers
hooks; an event policy registers one function and declares the capabilities it
reads or writes:

```go
func init() { wg.Handle(inspect) }

func inspect(ctx *wg.Ctx) wg.Verdict {
	if _, ok := ctx.Headers().First([]byte("host")); !ok {
		return wg.VerdictDeny
	}
	return wg.VerdictAllow
}
```

| API | Purpose |
|---|---|
| `wg.Handle(policy[, wg.WithCaps(...)])` | Register an event policy and its capability bits |
| `wg.OnAccept`, `wg.OnClose` | Register L4 lifecycle hooks |
| `wg.Ctx` | `Phase`, `Body`, `Fresh`, `Overlap`, `Headers`, `StartLine`, `State`, `Conn`, `Counters`, `Out` |
| `wg.Out` | `State`, `ReplaceSameLen`, `ReplaceBody`, `Allow`, `Deny` |
| `wg.Matcher` | Allocation-free multi-pattern search: `Find`, `FindFrom`, `IsMatch`, `IsMatchCI`, `IsExactCI` |
| `wg.JSONStrings` | String-literal iterator with escape handling, key flag and container depth |
| `wg.Run` | Native policy test harness: no Wasm, no allocation |

TinyGo has no macros, so the ABI exports stay in the guest package and forward
to the SDK; `wasmgate plugin new NAME --lang go` generates the declarations.
The same policy runs under plain `go test` through `wg.Run`.

The SDK is a parsing library: it uses no WASI, socket, file, clock, or random
source. A Go test reads the built reference guests, including the TinyGo
ipguard, and asserts that their import sections are empty (`I7.1`, `A44`).

The same policy function runs under `cargo test` through
`wg_sdk::testing::run`, with a fake `Ctx` and a decoded `Outcome`:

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

`plugins/rust/template/` is the event starting point copied by
`wasmgate plugin new --lang rust`; it is built and tested in this repository.
`plugins/rust/template-lifecycle/` is the L4 variant on `lifecycle!`; it is a
standalone template, not a `plugin new` target.
`plugins/rust/examples/secret_redact/` is the SDK-level conformance guest;
`plugins/rust/examples/ipguard/` is the lifecycle guest on `lifecycle!`, and
`plugins/rust/examples/http_body_guard/` keeps the raw `wg-common`
implementation as the low-level reference. `plugins/go/template/` is the
`--lang go` template, and `plugins/go/examples/ipguard/` is the lifecycle
example.

Build and test the SDK and the guests:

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

## Sandbox and migration

The guests have no WASI, sockets, filesystem, clocks, or randomness. The
default memory cap is 17 pages (1.06 MiB) per instance: a ceiling, not an
initial size. The reference guests built with the repository's
`.cargo/config.toml` request 1–2 pages; the same cap still fits modules built
with Rust's default 1 MiB stack. The engine bounds idle instances
and `max_instances` (default 64, hard cap 1024) caps concurrent guest
instances per listener; requests beyond the limit wait for a slot or fail on
their deadline. `max_conns` bounds listener concurrency when configured. Load
has a 5s deadline and each hook has its own deadline (default 1s). A trap or
timeout fails closed and the instance is discarded. After `on_accept` allows a
connection, `on_close` or `on_close_ex` runs exactly once, including TLS,
header, routing and dial failures before the relay starts.

## Differences from the legacy v3 runtime

ABI v4 is a smaller, fail-closed contract, not a drop-in reimplementation of
every v3 feature. The following v3 behaviours are intentionally absent:

- no mutation of opaque `stream` chunks; replacements and span masks are
  limited to `body_policy` body events, with `mutation_policy: replace` for
  replacements and `mutation_policy: redact` for spans;
- no persistent state passed between arbitrary stream chunks; keep-alive
  state exists only in `http` mode, with the lifetime and ownership chosen by
  `state_scope` and `state_model`;
- no fallback from `on_headers` to `on_data` hooks; a module must export the
  v4 `on_event` surface for its declared plan.

A v3 deployment that depends on these behaviours needs a guest or config
redesign, not just a rebuild.

To upgrade, rebuild v3 modules as v4: export `wg_abi` and `wg_caps`, replace
L7 hooks with `on_event`, and use the OUT envelope for state/replacements.
Declare `CapLifecycle` on L4 modules. Code written against the initial v4
body slice must now opt into replacements with `mutation_policy: replace` or
into span masks with `mutation_policy: redact`.
The [migration guide](migration-to-v4.md) maps each legacy hook and config key
to its v4 replacement.

Build and check the SDK and the reference guests:

```bash
cd plugins/rust/sdk
cargo test --locked

cd ../examples
cargo test --locked -p wg-common -p secret_redact
cargo build --locked --workspace --release --target wasm32-unknown-unknown
```

See [`configs/showcase.yaml`](../../configs/showcase.yaml) for a runnable
loopback showcase. Validate it with `wasmgate -config configs/showcase.yaml -validate`.
