package wg

import "unsafe"

// The static windows match the fixed windows of the Rust SDK. The engine
// requires wg_buf_len >= InCap + OutCap even though the OUT window is separate,
// so the IN region reserves the extra OutCap bytes; the host never writes past
// InCap.
var (
	inWindow  [InCap + OutCap]byte
	outWindow [OutCap]byte
	scratch   [OutCap]byte
)

var (
	eventPolicy   func(*Ctx) Verdict
	eventCaps     Caps
	acceptHandler func(AcceptInfo) Verdict
	closeHandler  func(CloseInfo)

	// eventCtx is the static Ctx reused by every OnEvent call. The host
	// serializes calls per instance, so one slot is enough, and a static slot
	// keeps the hot path free of a heap allocation for the pointer handed to
	// the policy.
	eventCtx Ctx
)

// Option configures Handle.
type Option func(*handleConfig)

type handleConfig struct {
	caps Caps
}

// WithCaps adds capability bits to the set Handle declares. Handle always
// declares CapBlob and CapHTTPHeaders; lifecycle bits are derived from the
// registered lifecycle hooks.
func WithCaps(caps Caps) Option {
	return func(cfg *handleConfig) { cfg.caps |= caps }
}

// Handle registers the event policy and the capability bits the guest
// declares. Call it once from init; the last call wins.
//
// The default capability set is CapBlob | CapHTTPHeaders, which loads under
// every HTTP event plan. A policy that reads state, connection metadata, rate
// counters or overlap, or that writes a mutation or a replacement body, adds
// the matching bits with WithCaps. Declaring a capability the policy does not
// use is harmless for framing but may make the host store state or assemble
// metadata, so declare only what the policy reads.
//
// Handle panics on a nil policy: a guest with no policy would otherwise load
// and deny every event, hiding the bug until production traffic.
func Handle(policy func(*Ctx) Verdict, opts ...Option) {
	if policy == nil {
		panic("wg: nil event policy")
	}
	cfg := handleConfig{caps: CapBlob | CapHTTPHeaders}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	eventPolicy = policy
	eventCaps = cfg.caps
}

// OnAccept registers the L4 accept hook. The guest exports on_accept and
// forwards it to Accept. A nil hook panics for the same reason as Handle.
func OnAccept(hook func(AcceptInfo) Verdict) {
	if hook == nil {
		panic("wg: nil on_accept hook")
	}
	acceptHandler = hook
}

// OnClose registers the L4 close hook, shared by on_close and on_close_ex. The
// guest exports on_close (or on_close_ex) and forwards it to Close (or
// CloseEx). A nil hook panics for the same reason as Handle.
func OnClose(hook func(CloseInfo)) {
	if hook == nil {
		panic("wg: nil on_close hook")
	}
	closeHandler = hook
}

// ABI returns the ABI version for the wg_abi export.
func ABI() int32 { return ABIVersion }

// DeclaredCaps returns the capability bits for the wg_caps export.
//
// The value is the event capability set from Handle plus CapLifecycle when a
// lifecycle hook is registered. A guest that registers nothing declares zero
// and is rejected at load.
func DeclaredCaps() int64 {
	var caps Caps
	if eventPolicy != nil {
		caps |= eventCaps
	}
	if acceptHandler != nil || closeHandler != nil {
		caps |= CapLifecycle
	}
	return int64(caps)
}

// BufPtr returns the IN window address for the wg_buf_ptr export.
func BufPtr() int32 { return int32(uintptr(unsafe.Pointer(&inWindow[0]))) }

// BufLen returns the IN window size for the wg_buf_len export. The engine
// requires the value to cover InCap + OutCap.
func BufLen() int32 { return InCap + OutCap }

// OutPtr returns the OUT window address for the wg_out_ptr export.
func OutPtr() int32 { return int32(uintptr(unsafe.Pointer(&outWindow[0]))) }

// OutLen returns the OUT window size for the wg_out_len export.
func OutLen() int32 { return OutCap }

// OnEvent implements the on_event export. The guest forwards its five
// arguments and returns the int64 result unchanged.
//
// It rejects a pointer that is not the SDK IN window, a length above InCap,
// unknown flags, an unknown phase and a malformed envelope. A rejection is a
// deny verdict, not a trap, so one malformed event does not discard the
// instance.
func OnEvent(connID int64, phase int32, flags int32, ptr int32, length int32) int64 {
	if eventPolicy == nil {
		return int64(VerdictDeny)
	}
	if length < 0 || int(length) > InCap {
		return int64(VerdictDeny)
	}
	if uint32(ptr) != uint32(uintptr(unsafe.Pointer(&inWindow[0]))) {
		return int64(VerdictDeny)
	}
	eventFlags := Flags(flags)
	if eventFlags&^allFlags != 0 {
		return int64(VerdictDeny)
	}
	eventPhase := Phase(phase)
	if !eventPhase.Valid() {
		return int64(VerdictDeny)
	}
	event, ok := ParseEvent(inWindow[:length])
	if !ok {
		return int64(VerdictDeny)
	}
	eventCtx = NewCtx(event, eventPhase, eventFlags, uint64(connID), outWindow[:], eventCaps)
	return int64(eventPolicy(&eventCtx).Code())
}
