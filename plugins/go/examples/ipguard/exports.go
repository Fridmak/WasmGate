//go:build tinygo || wasm

// The ABI exports. TinyGo has no macros, so the guest package declares each
// entry point and forwards it to the SDK. A lifecycle guest needs only the two
// metadata exports and its hooks; it must not export on_event or the event
// windows, because the engine rejects a lifecycle-only module that carries an
// event entry point.
package main

import wg "wasmgate/plugins/go/sdk"

//go:wasmexport wg_abi
func wgABI() int32 { return wg.ABI() }

//go:wasmexport wg_caps
func wgCaps() int64 { return wg.DeclaredCaps() }

//go:wasmexport on_accept
func onAccept(ipHi int64, ipLo int64, port int32) int32 {
	return wg.Accept(ipHi, ipLo, port)
}

//go:wasmexport on_close
func onClose(ipHi int64, ipLo int64, rxBytes int64, txBytes int64) {
	wg.Close(ipHi, ipLo, rxBytes, txBytes)
}
