// Package wg is the author SDK for WasmGate ABI v4 plugins written in Go and
// built with TinyGo.
//
// The package is a parsing and encoding library, not a bridge to the host: it
// imports nothing but unsafe, so it adds no import to the produced module. A
// guest registers one policy function and re-exports a handful of entry points
// that forward to this package; TinyGo has no macros, so the exports stay in
// the guest package where the compiler can see them.
//
// # Policy shape
//
//	func inspect(ctx *wg.Ctx) wg.Verdict {
//		if ctx.Phase() != wg.PhaseRequestHeaders {
//			return wg.VerdictDeny
//		}
//		if _, ok := ctx.Headers().First([]byte("host")); !ok {
//			return wg.VerdictDeny
//		}
//		return wg.VerdictAllow
//	}
//
//	func init() { wg.Handle(inspect) }
//
// The guest must still declare the ABI exports in its own package:
//
//	//go:wasmexport wg_abi
//	func wgABI() int32 { return wg.ABI() }
//
//	//go:wasmexport wg_caps
//	func wgCaps() int64 { return wg.DeclaredCaps() }
//
//	//go:wasmexport wg_buf_ptr
//	func wgBufPtr() int32 { return wg.BufPtr() }
//
//	//go:wasmexport wg_buf_len
//	func wgBufLen() int32 { return wg.BufLen() }
//
//	//go:wasmexport wg_out_ptr
//	func wgOutPtr() int32 { return wg.OutPtr() }
//
//	//go:wasmexport wg_out_len
//	func wgOutLen() int32 { return wg.OutLen() }
//
//	//go:wasmexport on_event
//	func onEvent(connID int64, phase, flags, ptr, length int32) int64 {
//		return wg.OnEvent(connID, phase, flags, ptr, length)
//	}
//
// L4 policies register OnAccept and OnClose instead and export on_accept and
// on_close; they do not export on_event or the window functions.
//
// # Buffers
//
// The package owns static IN and OUT windows. The IN window reserves 44 KiB
// because the engine requires wg_buf_len >= inCap + outCap; the first 40 KiB
// carry events. The OUT window is 4 KiB. Both sizes match the fixed windows of
// the Rust SDK, so a listener that loads a Rust guest loads a Go guest too.
//
// # Native tests
//
// The same policy function runs under plain go test: NewCtx builds a Ctx from
// an Event that a test assembles by hand, and the policy is called directly.
// Nothing in the hot path allocates.
package wg
