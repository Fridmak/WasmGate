# Conformance fixtures

Fixtures that describe a policy, not an implementation. Every reference build
of the same policy is loaded by the production `abi4.Engine` and must produce
the same verdict on the same inputs.

## ipguard

The Rust and Go reference builds deny IPv4 clients whose last octet is 99 and
allow everything else. The fixtures cover loopback, another subnet and an IPv6
client.

Run both builds with the CLI:

```bash
wasmgate plugin test --wasm plugins/rust/examples/ipguard/ipguard.wasm --fixtures plugins/conformance/ipguard
wasmgate plugin test --wasm plugins/go/examples/ipguard/ipguard.wasm --fixtures plugins/conformance/ipguard
```

Run the parity test, which loads both builds and compares the verdicts:

```bash
go test ./plugins/conformance -count=1
```

The test requires both committed `.wasm` artifacts. A fixture without an
`expect` block fails the test: a fixture that asserts nothing cannot prove
parity.
