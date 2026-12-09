// Minimal WasmGate ABI v4 guest on the Go SDK.
//
// Build with TinyGo:
//
//	tinygo build -o template.wasm -target=wasm-unknown -gc=leaking -no-debug .
//
// Replace inspect with your policy. The same function runs under plain go test
// through wg.Run, without Wasm.
package main

import wg "wasmgate/plugins/go/sdk"

func init() {
	wg.Handle(inspect)
}

// inspect allows request heads that carry a start line and denies every other
// phase. The policy sees the host-indexed headers through ctx.Headers().
func inspect(ctx *wg.Ctx) wg.Verdict {
	switch ctx.Phase() {
	case wg.PhaseRequestHeaders:
		if _, ok := ctx.RequestLine(); !ok {
			return wg.VerdictDeny
		}
		return wg.VerdictAllow
	default:
		return wg.VerdictDeny
	}
}

func main() {}
