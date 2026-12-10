# Go plugins

Go guests target the same [ABI v4](../../docs/en/plugin-abi-v4.md) contract as
the Rust guests and are built with TinyGo. The host loads the compiled `.wasm`
and does not care which language produced it.

```text
go/
├── sdk/            wg, the author SDK for ABI v4 policies
├── examples/
│   └── ipguard/    lifecycle guest (prebuilt .wasm) and its native tests
└── template/       starting point for wasmgate plugin new NAME --lang go
```

## SDK

`plugins/go/sdk` is a separate Go module (`wasmgate/plugins/go/sdk`). It is a
parsing and encoding library, not a bridge to the host: it imports only
`unsafe`, adds no import to the produced module, and allocates nothing in the
hot path. It owns the 44 KiB IN window and the 4 KiB OUT window, matches and
scans bytes without allocation, and encodes the OUT effects the ABI defines.

An event policy registers one function:

```go
func init() {
	wg.Handle(inspect)
}

func inspect(ctx *wg.Ctx) wg.Verdict {
	if _, ok := ctx.Headers().First([]byte("host")); !ok {
		return wg.VerdictDeny
	}
	return wg.VerdictAllow
}
```

A lifecycle policy registers hooks instead:

```go
func init() {
	wg.OnAccept(guard)
	wg.OnClose(noteClose)
}
```

TinyGo has no macros, so the ABI exports stay in the guest package and forward
to the SDK. `wasmgate plugin new NAME --lang go` generates the declarations; an
event guest needs seven, a lifecycle guest four. See
[`examples/ipguard/exports.go`](examples/ipguard/exports.go).

Run the SDK tests on the host, without Wasm:

```bash
cd plugins/go/sdk && go test ./...
```

## Build and test a guest

Build from the guest directory so the relative `replace` in its `go.mod`
resolves to `plugins/go/sdk`:

```bash
cd plugins/go/examples/ipguard
tinygo build -o ipguard.wasm -target=wasm-unknown -gc=leaking -no-debug .
go test ./...
wasmgate plugin test --wasm ipguard.wasm --fixtures ../../../plugins/conformance/ipguard
```

## Requirements

- TinyGo 0.45 or newer with the `wasm-unknown` target.
- No C toolchain and no cgo: the guest is a static module with zero imports.
- The generated project points at the SDK with a relative replace. The default
  `plugins/<name>` location resolves it as `../go/sdk`; a project created
  elsewhere must edit that path to `<checkout>/plugins/go/sdk`.
