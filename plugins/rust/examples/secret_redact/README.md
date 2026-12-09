# secret_redact

ABI v4 reference guest for span redaction (C1), written on `wg-sdk`. It scans a
complete buffered body and names the byte ranges of declared secret string
values through OUT section 9. The kernel masks those ranges with `*` in place,
so the body length and `Content-Length` stay unchanged. On head events it masks
the first `Authorization` header through OUT section 10 when the listener
enables `header_ops`.

The guest declares `CapSpans` and `CapHeaderOps`. The span path requires a
listener with the `redact` mutation policy; the header path requires
`header_ops: true` on an `http` listener. It no longer declares
`CapBodyReplace` and returns no body replacement. A listener without the
matching policy or flag rejects the effect section; a guest without the
capability is denied by the kernel.

```yaml
plugin:
  path: "../plugins/rust/examples/secret_redact/secret_redact.wasm"
  data_mode: http
  head_policy: each
  body_policy: both
  body_mode: buffered
  mutation_policy: redact
  header_ops: true
  max_buffered_body: 32768
  hook_budget_per_conn: 250ms
```

With `header_ops: true` the guest finds the first header named `Authorization`
(ASCII case-insensitive) on request and response heads and masks its value with
`HeaderOp::mask`; the head length stays unchanged. A head without that header
is allowed without an effect. Header ops and body spans are separate sections,
so a listener can enable either or both.

The same guest covers cross-unit detection (C13) in framed mode: it declares
`CapOverlap`, and when a body event is not a single complete event with an empty
overlap it scans `overlap + fresh` for a quoted declared key. A match is a
`DENY`; the guest does not try to mask bytes that were already forwarded
(I13.3). Detection is complete for a key of length L when `overlap_bytes` is at
least L-1 bytes; the configured maximum is 64. `body_mode: buffered` and
`overlap_bytes > 0` are mutually exclusive, so a listener uses one mode or the
other.

```yaml
plugin:
  path: "../plugins/rust/examples/secret_redact/secret_redact.wasm"
  data_mode: http
  head_policy: each
  body_policy: both
  overlap_bytes: 32
  hook_budget_per_conn: 250ms
```

The ABI carries no per-listener mode flag, so a framed body that arrives as one
`First | Last` event with no overlap is indistinguishable from the buffered
contract; the guest takes the span path in that case. Detection-only applies to
every other shape: a multi-unit stream, or any event with an overlap prefix.

Masked keys: `password`, `token`, `secret`, `api_key`, `authorization`,
`access_token`, `refresh_token` (case-insensitive). Only string values are
named; numbers, booleans, `null`, objects and arrays are left unchanged, and an
empty string value produces no record. Keys are compared in their raw JSON
spelling, so an escaped spelling such as `pass\u0077ord` is not recognized.
Keys match by exact name, not by substring, and nesting arms only the direct
value of a key.

The policy uses `wg_sdk::matcher::Matcher` for the key set and
`wg_sdk::json::strings` for the string-literal scan. A value longer than 1024
bytes is split into consecutive records of at most 1024 bytes. More than 128
records deny the event. The scanner validates string escapes, bracket balance
and empty members; it is not a full JSON parser, so a body that is structurally
malformed is denied, while a body with a grammar error outside those checks (for
example a leading zero in a number) may pass. A body larger than 32 KiB is
denied.

`wg_sdk::plugin!` exports an 80 KiB IN window and a 40 KiB OUT window, which
fit the kernel windows derived from `max_buffered_body: 32768`.

The fixtures cover masking in request and response bodies, nesting and
case-insensitive keys, non-string and empty values, malformed JSON, a key cut
between two units (`06_overlap_deny_split_key.json`) with a unit pair without a
complete key (`07_overlap_allow_without_key.json`), and the request
`Authorization` header mask (`08_header_mask_authorization.json`).

The native tests cover masking, nesting, every offset, malformed bodies, the
body and span limits, long-value splitting, idempotence, and the header mask on
request and response heads. Build and test from `plugins/rust/examples`:

```bash
cargo build --locked --workspace --release --target wasm32-unknown-unknown
cargo test --locked -p wg-common -p secret_redact
wasmgate plugin test --wasm plugins/rust/examples/secret_redact/secret_redact.wasm \
                     --fixtures plugins/rust/examples/secret_redact/fixtures
```
