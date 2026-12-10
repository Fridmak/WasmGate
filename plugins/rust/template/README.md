# WasmGate plugin template

A minimal `#![no_std]` ABI v4 guest on `wg-sdk 4.x`. The policy lives in
`src/lib.rs`; `wg_sdk::plugin!` exports `wg_abi`, `wg_caps`, `wg_buf_ptr`,
`wg_buf_len`, `wg_out_ptr`, `wg_out_len` and `on_event`, and installs the panic
handler. The SDK adds no import to the module: it is a parsing library, not a
bridge to the host.

The policy matches the phase exhaustively. `Phase` is re-exported from the ABI
crate, so adding a phase to the contract makes this match fail to compile
instead of silently ignoring the new event.

## Build

Rust and the `wasm32-unknown-unknown` target are needed only to compile the
`.wasm`. The Go `wasmgate` binary runs the result and does not need Rust.

```bash
rustup target add wasm32-unknown-unknown
cargo build --release --target wasm32-unknown-unknown
```

The artifact is
`target/wasm32-unknown-unknown/release/wasmgate_plugin.wasm`. Rename the
package in `Cargo.toml` if you want a different file name.

The `wg-sdk` dependency points at `../sdk`, which is correct for the template as
checked out in `plugins/rust/template`. A project created by
`wasmgate plugin new` lands in `plugins/<name>` by default, so point the path in
its `Cargo.toml` at `<checkout>/plugins/rust/sdk`. `.cargo/config.toml` sets the 16 KiB wasm stack used by
the repository's reference guests; build from this directory so Cargo reads it.

For an L4 lifecycle listener, start from `../template-lifecycle` instead: it uses
`wg_sdk::lifecycle!` and exports `on_accept`/`on_close_ex`. It is not copied by
`wasmgate plugin new`.

## Test locally

The same policy function runs natively, without Wasm:

```bash
cargo test
```

`wg_sdk::testing::run` supplies a fake `Ctx` and decodes the OUT effect the
policy wrote. Then run the compiled module against the fixture with the real
`abi4.Engine`:

```bash
wasmgate plugin test --wasm target/wasm32-unknown-unknown/release/wasmgate_plugin.wasm --fixtures fixtures
wasmgate plugin run  --wasm target/wasm32-unknown-unknown/release/wasmgate_plugin.wasm --fixture fixtures/allow.json
```

`plugin run` uses the same `abi4.Engine` as the proxy. Add `--json` for
machine-readable output.

## ABI version

The SDK version tracks the ABI major version: `wg-sdk 4.x` targets ABI `0x0400`.
There is no runtime negotiation; a module built against another ABI major is
rejected at load.
