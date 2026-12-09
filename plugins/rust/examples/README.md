# ABI v4 reference plugins

These Rust `no_std` guests are built for `wasm32-unknown-unknown` without WASI.
The adjacent `.wasm` files are prebuilt; Rust is only needed to rebuild them.
The [showcase config](../../configs/showcase.yaml) demonstrates the L4 and L7
guests on loopback; the buffered `secret_redact` guest needs `body_mode:
buffered` with `mutation_policy: redact` and is exercised by the
[integration matrix](../../deployments/scenarios/06-integration-matrix/).
They are examples, not a production authentication or WAF boundary.

| Guest | Mode | Demonstrates |
|---|---|---|
| `ipguard` | L4, omit `data_mode` | Accept/deny and close hooks on `wg-sdk::lifecycle!` |
| `http_guard` | `headers` | Indexed method/path/headers and public demo Basic credentials |
| `http_headers_guard` | `headers` | Request-head validation and a path policy |
| `http_body_guard` | `headers`, `body_policy: both`, `mutation_policy: replace` | Cross-chunk request state and same-length response replacement |
| `path_router` | `headers` | Host/path routing to `[api, static, ws]` |
| `sni_guard` | `once` | TLS ClientHello SNI routing; configure a native SNI route to enable the full record peek |
| `protocol_router` | `once` | First-read classification to `[tls, http, ssh, postgres, redis]` |
| `redis_guard` | `stream` | Inspect the first command in a client chunk, not a complete Redis ACL |
| `stream_guard` | `stream` | Read-only byte signature inspection, no reassembly |
| `sse_guard` | `http`, `sse: events` | Event-aligned phase 6 allow/deny |
| `secret_redact` | `http`, `body_policy: both`, `body_mode: buffered`, `mutation_policy: redact`, optionally `header_ops: true` | Name declared JSON string fields for span masking in a whole message on `wg-sdk`, and mask the first `Authorization` head through a header op |

`http_body_guard` replaces ASCII digits with `*` only in an identity-encoded,
`text/plain` 200 response bearing `X-WG-Mask-Digits: yes`. It demonstrates the
OUT contract; it is not a JSON or secret-redaction implementation. Opaque
`stream` guests do not mutate traffic. `once` can see incomplete messages.

Most guests use the raw `wg-common` bindings. The SDK-level references are
`secret_redact` (event policy with the effect writer, matcher and JSON scanner),
`ipguard` (lifecycle policy with `wg_sdk::lifecycle!`) and the template copied by
`wasmgate plugin new`. `plugins/rust/template-lifecycle/` is the standalone L4
template.

## Build and update the prebuilt guests

Run Cargo from this directory. Cargo reads `.cargo/config.toml` from the
working directory, not from the manifest, and that file sets the 16 KiB wasm
stack used by the committed artifacts. Building from the repository root with
`--manifest-path` silently uses Rust's 1 MiB default and produces different
bytes.

```bash
cd plugins/rust/examples
cargo test --locked -p wg-common -p secret_redact -p ipguard
cargo build --locked --workspace --release --target wasm32-unknown-unknown
for guest in */*.wasm; do
  cp "target/wasm32-unknown-unknown/release/${guest##*/}" "$guest"
done
```

Test the SDK on its own:

```bash
cd plugins/rust/sdk
cargo test --locked
```

The Rust toolchain and target are pinned in `rust-toolchain.toml`. See the
[ABI contract](../../docs/en/plugin-abi-v4.md),
the plugin guides ([EN](../../docs/en/plugins.md), [RU](../../docs/ru/plugins.md)) and
the v1–v3 migration guide ([EN](../../docs/en/migration-to-v4.md),
[RU](../../docs/ru/migration-to-v4.md)).
