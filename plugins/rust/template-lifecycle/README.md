# WasmGate lifecycle plugin template

A minimal `#![no_std]` ABI v4 L4 guest on `wg-sdk 4.x`. It is the lifecycle
counterpart of [`../template`](../template), which handles L7 events. The policy
lives in `src/lib.rs`; `wg_sdk::lifecycle!` exports `wg_abi`, `wg_caps`,
`on_accept` and `on_close_ex`, and installs the panic handler. The SDK is a
parsing library and adds no import to the module.

`on_accept` decides whether a TCP connection reaches the upstream: `ALLOW`
keeps it, and every nonzero verdict (`DENY` or a route) closes it. `on_close_ex`
observes the final byte counters; its verdict is ignored. Both hooks run the same
`fn(LifecycleCtx) -> Verdict`, and `ctx.phase` says which one is active, so the
match stays exhaustive when the SDK adds a hook type.

The example rule rejects the documentation range `192.0.2.0/24`. Replace
`policy` with your own condition.

## Exports

| Export | Signature | Note |
|---|---|---|
| `wg_abi` | `() -> i32` | `0x0400` |
| `wg_caps` | `() -> i64` | `CapLifecycle` plus the optional bits |
| `on_accept` | `(i64, i64, i32) -> i32` | `ip_hi, ip_lo, port`; nonzero denies |
| `on_close_ex` | `(i64, i64, i64, i64, i64) -> ()` | `conn_id, ip_hi, ip_lo, rx, tx` |

The macro exports `on_close_ex` rather than `on_close` because only the `_ex`
form carries `conn_id`, the value `LifecycleCtx::conn_id` exposes. The kernel
accepts either hook and calls exactly one of them.

## Build

Rust and the `wasm32-unknown-unknown` target are needed only to compile the
`.wasm`. The Go `wasmgate` binary runs the result and does not need Rust.

```bash
rustup target add wasm32-unknown-unknown
cargo build --release --target wasm32-unknown-unknown
```

The artifact is
`target/wasm32-unknown-unknown/release/wasmgate_lifecycle_plugin.wasm`. Rename
the package in `Cargo.toml` if you want a different file name.

The `wg-sdk` dependency points at `../sdk`, which is correct for the crate as
checked out in `plugins/rust/template-lifecycle`. A project copied elsewhere
must point the path in its `Cargo.toml` at `<checkout>/plugins/rust/sdk`.

## Test locally

The same policy runs natively, without Wasm:

```bash
cargo test
```

The tests call `wg_sdk::dispatch_accept` with the same `i64` words the host
passes, so they exercise the address decoding, not only the policy.

## Use it in a listener

A lifecycle guest is the listener's `plugins` entry without `data_mode`; the
listener needs no L7 inspection keys. The source port passed to `on_accept` is
not part of `LifecycleCtx`; a policy that needs it must use the raw `wg-common`
exports.

```yaml
listeners:
  - address: ":5432"
    plugins:
      - path: ./wasmgate_lifecycle_plugin.wasm
```

This crate is a starting point, not a `wasmgate plugin new` target: the CLI
copies `../template`, which is the event guest.
