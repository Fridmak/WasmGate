// Example WasmGate plugin in Go on the wg SDK.
//
// Build with TinyGo:
//
//	tinygo build -o ipguard.wasm -target=wasm-unknown -gc=leaking -no-debug .
//
// The module is a lifecycle guest: it exports wg_abi, wg_caps, on_accept and
// on_close, and no event entry points.
package main

import wg "wasmgate/plugins/go/sdk"

func init() {
	wg.OnAccept(guard)
	wg.OnClose(noteClose)
}

// guard denies any IPv4 client whose last octet is 99. IPv6 connections are
// allowed: the example only demonstrates the L4 decision, not a full policy.
func guard(info wg.AcceptInfo) wg.Verdict {
	ipv4, ok := info.IPv4()
	if ok && ipv4[3] == 99 {
		return wg.VerdictDeny
	}
	return wg.VerdictAllow
}

// noteClose is the L4 close hook. The example keeps no per-connection state.
func noteClose(wg.CloseInfo) {}

func main() {}
