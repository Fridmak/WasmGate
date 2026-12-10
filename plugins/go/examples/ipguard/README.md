# ipguard in Go

A lifecycle guest on the WasmGate Go SDK. It denies IPv4 clients whose last
octet is 99 and allows everything else, the same policy as the Rust build in
[`rust/examples/ipguard`](../../../rust/examples/ipguard/).

The module exports only `wg_abi`, `wg_caps`, `on_accept` and `on_close`; it
does not export `on_event` or the event windows, because the engine rejects a
lifecycle-only module that carries an event entry point.

## Build

```bash
tinygo build -o ipguard.wasm -target=wasm-unknown -gc=leaking -no-debug .
```

The committed `ipguard.wasm` is produced by exactly this command from
`plugins/go/examples/ipguard/`. The module is self-contained: it has zero
imports, and the SDK adds only `unsafe` to the guest source.

## Test

The policy runs natively, without Wasm:

```bash
go test ./...
```

Run the compiled module against the language-independent fixtures:

```bash
wasmgate plugin test --wasm ipguard.wasm --fixtures ../../../plugins/conformance/ipguard
```

Or run one fixture for a readable report:

```bash
wasmgate plugin run --wasm ipguard.wasm --fixture ../../../plugins/conformance/ipguard/02_deny_last_octet_99.json
```

The Rust and Go builds must return the same verdict on every fixture;
[`plugins/conformance`](../../../conformance/README.md) runs that comparison in
`go test`.
