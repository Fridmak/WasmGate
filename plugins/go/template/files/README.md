# WasmGate Go plugin template

A minimal ABI v4 guest on the WasmGate Go SDK. `main.go` holds the policy;
`exports.go` declares the ABI entry points that forward to the SDK, because
TinyGo has no macros and the compiler only sees `//go:wasmexport` in the guest
package.

The module depends on `wasmgate/plugins/go/sdk` through a relative replace. The
path `../go/sdk` is correct when the project lands in `plugins/<name>` inside a
WasmGate checkout. If you create the project elsewhere, point the replace in
`go.mod` at `<checkout>/plugins/go/sdk`.

## Build

TinyGo is needed only to compile the `.wasm`; the `wasmgate` binary runs the
result and needs neither TinyGo nor Go.

```bash
tinygo build -o template.wasm -target=wasm-unknown -gc=leaking -no-debug .
```

The module has no imports: the SDK is a parsing library, not a bridge to the
host.

## Test locally

The same policy function runs natively, without Wasm:

```bash
go test ./...
```

Then run the compiled module against the fixture with the real `abi4.Engine`:

```bash
wasmgate plugin test --wasm template.wasm --fixtures fixtures
wasmgate plugin run  --wasm template.wasm --fixture fixtures/allow.json
```

Add `--json` for machine-readable output.

## ABI version

The SDK version tracks the ABI major version: this template targets ABI
`0x0400`. There is no runtime negotiation; a module built against another ABI
major is rejected at load.
