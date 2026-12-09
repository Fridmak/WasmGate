# Plugins

Guest sources are grouped by implementation language. The host loads a compiled
`.wasm` module and does not care which language produced it; every guest here
targets the same [ABI v4](../docs/en/plugin-abi-v4.md) contract.

```text
plugins/
├── rust/               Rust guests, SDK and project template
│   ├── examples/       ten reference guests (prebuilt .wasm)
│   ├── sdk/            wg-sdk author crate for ABI v4 policies
│   └── template/       starting point for wasmgate plugin new
└── go/                 reserved for a Go SDK; not implemented yet
```

## Choosing a language

- **Rust** is the supported path today: the reference guests, the author SDK
  (`wg-sdk`) and the embedded template all live under `rust/`. Use the SDK for
  new policies; [`rust/examples/`](rust/examples/README.md) documents each guest
  and the exact build that reproduces the committed `.wasm` bytes.
- **Go** has no SDK yet. `go/` only reserves the directory; the
  [`ipguard/tinygo`](rust/examples/ipguard/tinygo/main.go) source is an
  alternative lifecycle example, not a supported SDK.

## Building

Build from [`rust/examples/`](rust/examples/README.md) so Cargo reads its
`.cargo/config.toml` (16 KiB wasm stack). Building from the repository root with
`--manifest-path` silently uses Rust's 1 MiB default and produces different
bytes. Test the SDK and the template from their own directories:

```bash
cd plugins/rust/examples && cargo build --locked --workspace --release --target wasm32-unknown-unknown
cd plugins/rust/sdk && cargo test --locked
cd plugins/rust/template && cargo test --locked
```
