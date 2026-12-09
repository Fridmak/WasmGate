package wg

// ABIVersion is the ABI this SDK targets, as encoded in wg_abi.
const ABIVersion int32 = 0x0400

// ABIMajor is the ABI major version. A module built against another major is
// rejected at load; there is no runtime negotiation.
const ABIMajor = ABIVersion >> 8

// Window sizes. InCap is the usable IN capacity the engine writes; the static
// IN window is larger so wg_buf_len can satisfy the engine's inCap+outCap
// contract without a second exported region.
const (
	// InCap is the number of IN bytes one event may occupy.
	InCap = 40 * 1024
	// OutCap is the OUT window size.
	OutCap = 4 * 1024
)

// Caps is the guest capability bitset returned by wg_caps.
type Caps uint64

const (
	// CapBlob declares the IN blob section. Every event guest needs it.
	CapBlob Caps = 1 << iota
	// CapHeaderIndex declares the indexed HTTP header section.
	CapHeaderIndex
	// CapStartLine declares the request or response start line.
	CapStartLine
	// CapConnInfo asks for connection metadata on pre-dial events.
	CapConnInfo
	// CapStateIn accepts a state section in IN.
	CapStateIn
	// CapStateOut allows Out.State to write a state section.
	CapStateOut
	// CapOpaque declares the opaque-stream phase.
	CapOpaque
	// CapMutation allows Out.ReplaceSameLen to write a mutation section.
	CapMutation
	// CapLifecycle declares the L4 on_accept/on_close hooks.
	CapLifecycle
	_ // bit 9 is reserved for spans
	_ // bit 10 is reserved for header operations
	// CapOverlap accepts the already-forwarded body prefix in IN.
	CapOverlap Caps = 1 << 11
	// CapRateCounters asks for the kernel rate-limiter snapshot.
	CapRateCounters Caps = 1 << 12
	// CapSSEEvents declares one event per text/event-stream event.
	CapSSEEvents Caps = 1 << 13
	// CapBodyReplace allows Out.ReplaceBody to write section 11.
	CapBodyReplace Caps = 1 << 14
)

// CapHTTPHeaders is the pair required by request- and response-header phases.
const CapHTTPHeaders = CapHeaderIndex | CapStartLine

// Has reports whether every bit of need is set.
func (c Caps) Has(need Caps) bool { return c&need == need }

// Phase is the pipeline stage of one on_event call.
type Phase uint32

const (
	// PhaseRequestHeaders is phase 1.
	PhaseRequestHeaders Phase = 1
	// PhaseRequestBody is phase 2.
	PhaseRequestBody Phase = 2
	// PhaseResponseHeaders is phase 3.
	PhaseResponseHeaders Phase = 3
	// PhaseResponseBody is phase 4.
	PhaseResponseBody Phase = 4
	// PhaseOpaqueStream is phase 5.
	PhaseOpaqueStream Phase = 5
	// PhaseSSEEvent is phase 6, one complete text/event-stream event.
	PhaseSSEEvent Phase = 6
)

// Valid reports whether the phase is defined by ABI v4.
func (p Phase) Valid() bool { return p >= PhaseRequestHeaders && p <= PhaseSSEEvent }

// Flags describes event boundaries, truncation and opaque-stream direction.
type Flags uint32

const (
	// FlagFirst marks the first unit of a message or stream.
	FlagFirst Flags = 1 << iota
	// FlagLast marks the last unit of a message or stream.
	FlagLast
	// FlagTruncated means the host could not deliver the complete unit.
	FlagTruncated
	// FlagClientToServer marks client-to-server opaque bytes.
	FlagClientToServer
	// FlagServerToClient marks server-to-client opaque bytes.
	FlagServerToClient
)

// allFlags is the set of flag bits the ABI defines. Unknown bits are rejected
// by the dispatch entry point, matching the Rust SDK.
const allFlags = FlagFirst | FlagLast | FlagTruncated | FlagClientToServer | FlagServerToClient

// Has reports whether every bit of other is set.
func (f Flags) Has(other Flags) bool { return f&other == other }

// First reports the first unit of a message or stream.
func (f Flags) First() bool { return f.Has(FlagFirst) }

// Last reports the last unit of a message or stream.
func (f Flags) Last() bool { return f.Has(FlagLast) }

// Truncated reports that the host could not deliver the complete unit.
func (f Flags) Truncated() bool { return f.Has(FlagTruncated) }

// ClientToServer reports client-to-server opaque bytes.
func (f Flags) ClientToServer() bool { return f.Has(FlagClientToServer) }

// ServerToClient reports server-to-client opaque bytes.
func (f Flags) ServerToClient() bool { return f.Has(FlagServerToClient) }

// Verdict is the low 32 bits of the value a policy returns.
//
// Zero allows, one denies, and two plus n routes to route_pools[n]. Lifecycle
// hooks treat any nonzero value as deny.
type Verdict int32

const (
	// VerdictAllow forwards the event unchanged.
	VerdictAllow Verdict = 0
	// VerdictDeny closes the connection.
	VerdictDeny Verdict = 1
)

// Route returns a verdict that selects route_pools[index] before dial.
func Route(index uint16) Verdict { return Verdict(2 + int32(index)) }

// Code returns the raw low-32-bit verdict the host expects.
func (v Verdict) Code() int32 { return int32(v) }

// IsAllow reports VerdictAllow.
func (v Verdict) IsAllow() bool { return v == VerdictAllow }

// IsDeny reports VerdictDeny.
func (v Verdict) IsDeny() bool { return v == VerdictDeny }

// RouteIndex returns the route index of a routing verdict.
func (v Verdict) RouteIndex() (uint16, bool) {
	if v < 2 {
		return 0, false
	}
	return uint16(v - 2), true
}
