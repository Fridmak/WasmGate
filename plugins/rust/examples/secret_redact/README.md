# secret_redact

ABI v4 reference guest for `body_mode: buffered` (C15), written on `wg-sdk`.
It receives exactly one `First | Last` body event per message, masks the string
values of declared secret keys with `*`, and returns the complete body through
OUT section 11. The kernel recomputes `Content-Length`.

The same guest covers cross-unit detection (C13): it declares `CapOverlap`, and
when a body event is not the single buffered event it scans `overlap + fresh`
for a quoted declared key. A match that starts in the overlap or crosses the
boundary is a `DENY`; the guest does not try to mask bytes that were already
forwarded (I13.3). The window is `overlap_bytes: 1..64`; detection is complete
for a key of length L when the window is at least L-1 bytes. `body_mode:
buffered` and `overlap_bytes > 0` are mutually exclusive, so a listener uses
one mode or the other.

The ABI carries no per-listener mode flag, so a framed body that arrives as one
`First | Last` event is indistinguishable from the buffered contract; the guest
takes the masking path in that case. Overlap detection applies when the body
spans at least two events. This is a property of the reference guest, not of the
kernel.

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
  path: "../plugins/rust/examples/secret_redact/secret_redact.wasm"
  data_mode: http
  head_policy: each
  body_policy: both
  body_mode: buffered
  max_buffered_body: 32768
  hook_budget_per_conn: 250ms
```

For cross-unit detection instead of buffering:

```yaml
plugin:
  path: "../plugins/rust/examples/secret_redact/secret_redact.wasm"
  data_mode: http
  head_policy: each
  body_policy: both
  overlap_bytes: 32
  hook_budget_per_conn: 250ms
```

The fixtures include a key cut between two units
(`06_overlap_deny_split_key.json`) and a unit pair without a complete key
(`07_overlap_allow_without_key.json`).

The policy is about 40 lines; the native tests cover masking, nesting, every
offset, malformed bodies, the scratch limit and idempotence. Build and test
from `plugins/rust/examples`:

```bash
cargo build --locked --workspace --release --target wasm32-unknown-unknown
cargo test --locked -p wg-common -p secret_redact
wasmgate plugin test --wasm plugins/rust/examples/secret_redact/secret_redact.wasm \
                     --fixtures plugins/rust/examples/secret_redact/fixtures
```
