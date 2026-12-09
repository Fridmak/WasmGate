# secret_redact

ABI v4 reference guest for `body_mode: buffered` (C15). It receives exactly one
`First | Last` body event per message, validates the body as JSON, masks the
string values of declared secret keys with `*`, and returns the complete body
through OUT section 11. The kernel recomputes `Content-Length`.

Masked keys: `password`, `token`, `secret`, `api_key`, `authorization`,
`access_token`, `refresh_token` (case-insensitive). Only string values are
masked; numbers, booleans, `null`, objects and arrays are left unchanged. Keys
are compared in their raw JSON spelling, so an escaped spelling such as
`pass\u0077ord` is not recognized. This is a reference guest for the buffered
ABI, not a general redaction policy engine. A body that is not valid JSON or
exceeds 32 KiB is denied.

The guest exports an 80 KiB IN window and a 40 KiB OUT window, which fit the
kernel windows derived from `max_buffered_body: 32768`. Use the SDK macro
`wg_v4_plugin_window!` when a buffered guest needs different sizes.

```yaml
plugin:
  path: "../plugins/examples/secret_redact/secret_redact.wasm"
  data_mode: http
  head_policy: each
  body_policy: both
  body_mode: buffered
  max_buffered_body: 32768
  hook_budget_per_conn: 250ms
```

Build and test from `plugins/examples`:

```bash
cargo build --locked --workspace --release --target wasm32-unknown-unknown
cargo test --locked -p wg-common -p secret_redact
wasmgate plugin test --wasm plugins/examples/secret_redact/secret_redact.wasm \
                     --fixtures plugins/examples/secret_redact/fixtures
```
