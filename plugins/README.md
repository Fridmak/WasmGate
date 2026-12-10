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
├── go/                 TinyGo guests, wg SDK and project template
│   ├── examples/       ipguard lifecycle guest (prebuilt .wasm)
│   ├── sdk/            wg author SDK for ABI v4 policies
│   └── template/       starting point for wasmgate plugin new --lang go
└── conformance/        language-independent fixtures
```

## Choosing a language

- **Rust** is the reference path: the reference guests, the author SDK
  (`wg-sdk`) and the embedded template live under `rust/`. Use the SDK for new
  policies; [`rust/examples/`](rust/examples/README.md) documents each guest and
  the exact build that reproduces the committed `.wasm` bytes.
- **Go** guests are built with TinyGo on the [`go/sdk`](go/README.md) `wg`
  package. The SDK has the same fixed windows and zero-import guarantee as the
  Rust SDK. [`go/examples/ipguard`](go/examples/ipguard/README.md) is a
  lifecycle example; `wasmgate plugin new NAME --lang go` starts a project from
  [`go/template`](go/template).

The same policy can be checked across languages with the fixtures in
[`conformance/`](conformance/README.md).

## Building

Build from [`rust/examples/`](rust/examples/README.md) so Cargo reads its
`.cargo/config.toml` (16 KiB wasm stack). Building from the repository root with
`--manifest-path` silently uses Rust's 1 MiB default and produces different
bytes. Test the SDK and the template from their own directories:

```bash
cd plugins/rust/examples && cargo build --locked --workspace --release --target wasm32-unknown-unknown
cd plugins/rust/sdk && cargo test --locked
cd plugins/rust/template && cargo test --locked
cd plugins/go/sdk && go test ./...
cd plugins/go/examples/ipguard && tinygo build -o ipguard.wasm -target=wasm-unknown -gc=leaking -no-debug .
```

`plugins/go/template` embeds the guest project in `files/`; build it in place
with `cd plugins/go/template/files && tinygo build ...` because the template
module's replace points at `../sdk`.
