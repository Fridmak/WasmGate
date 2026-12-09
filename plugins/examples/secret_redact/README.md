# secret_redact

ABI v4 reference guest for `body_mode: buffered` (C15), written on `wg-sdk`.
It receives exactly one `First | Last` body event per message, masks the string
values of declared secret keys with `*`, and returns the complete body through
OUT section 11. The kernel recomputes `Content-Length`.

Masked keys: `password`, `token`, `secret`, `api_key`, `authorization`,
`access_token`, `refresh_token` (case-insensitive). Only string values are
masked; numbers, booleans, `null`, objects and arrays are left unchanged. Keys
are compared in their raw JSON spelling, so an escaped spelling such as
`pass\u0077ord` is not recognized. This is a reference guest for the buffered
ABI, not a general redaction policy engine.

The policy uses `wg_sdk::matcher::Matcher` for the key set and
`wg_sdk::json::strings` for the string-literal scan. It preserves length by
masking the raw bytes between the quotes. The scanner validates string
escapes, bracket balance and empty members; it is not a full JSON parser, so a
body that is structurally malformed is denied, while a body with a grammar
error outside those checks (for example a leading zero in a number) may pass.
A body larger than 32 KiB is denied.

`wg_sdk::plugin!` exports an 80 KiB IN window and a 40 KiB OUT window, which
fit the kernel windows derived from `max_buffered_body: 32768`.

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

The policy is about 40 lines; the native tests cover masking, nesting, every
offset, malformed bodies, the scratch limit and idempotence. Build and test
from `plugins/examples`:

```bash
cargo build --locked --workspace --release --target wasm32-unknown-unknown
cargo test --locked -p wg-common -p secret_redact
wasmgate plugin test --wasm plugins/examples/secret_redact/secret_redact.wasm \
                     --fixtures plugins/examples/secret_redact/fixtures
```
