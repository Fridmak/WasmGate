//go:build tinygo || wasm

// The ABI exports. TinyGo has no macros, so the guest package declares each
// entry point and forwards it to the SDK. An event guest exports the two
// metadata functions, the IN and OUT windows, and on_event.
package main

import wg "wasmgate/plugins/go/sdk"

//go:wasmexport wg_abi
func wgABI() int32 { return wg.ABI() }

//go:wasmexport wg_caps
func wgCaps() int64 { return wg.DeclaredCaps() }

//go:wasmexport wg_buf_ptr
func wgBufPtr() int32 { return wg.BufPtr() }

//go:wasmexport wg_buf_len
func wgBufLen() int32 { return wg.BufLen() }

//go:wasmexport wg_out_ptr
func wgOutPtr() int32 { return wg.OutPtr() }

//go:wasmexport wg_out_len
func wgOutLen() int32 { return wg.OutLen() }

//go:wasmexport on_event
func onEvent(connID int64, phase int32, flags int32, ptr int32, length int32) int64 {
	return wg.OnEvent(connID, phase, flags, ptr, length)
}
