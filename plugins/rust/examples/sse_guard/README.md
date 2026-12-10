# sse_guard

Reference guest for ABI v4 phase 6 (`CapSSEEvents`). It is a conformance
target for the event-aligned `text/event-stream` path, not a production WAF:
the policy is a byte substring check, not an SSE parser, and it writes no OUT
effect.

With `sse: events` every complete SSE event is dispatched as one phase 6 call,
so the guest sees event boundaries instead of body chunks.

```yaml
plugin:
  path: "../plugins/rust/examples/sse_guard/sse_guard.wasm"
  data_mode: http
  head_policy: each
  sse: events
  hook_budget_per_conn: 250ms
```

The guest declares `CapHTTPHeaders | CapSSEEvents` and applies this policy:

| Phase | Verdict |
|---|---|
| request and response headers | allow |
| SSE event | allow, unless the event body contains `blocked` |
| truncated event | deny |
| request/response body and opaque | deny |

## Fixtures

`fixtures/` exercises the policy through `wasmgate plugin test`:

```bash
go run ./cmd/wasmgate plugin test \
  --wasm plugins/rust/examples/sse_guard/sse_guard.wasm \
  --fixtures plugins/rust/examples/sse_guard/fixtures
```

- `01_allow.json` — `data: hello\n\n` is allowed.
- `02_deny.json` — `event: blocked\ndata: x\n\n` is denied.
- `03_headers.json` — a `text/event-stream` response head is allowed.

## Build

Build from `plugins/rust/examples` so `.cargo/config.toml` supplies the 16 KiB
wasm stack:

```bash
cd plugins/rust/examples
cargo build --locked --release --target wasm32-unknown-unknown -p sse_guard
cp target/wasm32-unknown-unknown/release/sse_guard.wasm sse_guard/sse_guard.wasm
```

Run the native policy tests:

```bash
cd plugins/rust/examples
cargo test --locked -p sse_guard
```
