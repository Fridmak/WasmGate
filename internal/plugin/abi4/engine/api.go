package engine

import (
	"wasmgate/internal/plugin/abi4/envelope"
	"wasmgate/internal/plugin/abi4/output"
	"wasmgate/internal/plugin/abi4/plan"
	"wasmgate/internal/plugin/abi4/state"
)

// The engine package is the convenient runtime entry point. Wire-level types
// remain implemented in focused subpackages, while these aliases keep normal
// engine call sites from having to import every ABI layer separately.
type (
	Phase     = plan.Phase
	Flags     = plan.Flags
	Plan      = plan.Plan
	Caps      = plan.Caps
	Verdict   = plan.Verdict
	Event     = envelope.Event
	Ent       = envelope.Ent
	StartLine = envelope.StartLine
	ConnInfo  = envelope.ConnInfo
	Counters  = envelope.Counters
	Parsed    = envelope.Parsed
	Layout    = envelope.Layout
	Output    = output.Output
	StateSlot = state.Slot
)

// Aliases of the plan package constants. Their meaning is documented there;
// they exist so an engine caller needs one import.
const (
	PhaseRequestHeaders  = plan.PhaseRequestHeaders
	PhaseRequestBody     = plan.PhaseRequestBody
	PhaseResponseHeaders = plan.PhaseResponseHeaders
	PhaseResponseBody    = plan.PhaseResponseBody
	PhaseOpaqueStream    = plan.PhaseOpaqueStream
	PhaseSSEEvent        = plan.PhaseSSEEvent

	FlagFirst          = plan.FlagFirst
	FlagLast           = plan.FlagLast
	FlagTruncated      = plan.FlagTruncated
	FlagClientToServer = plan.FlagClientToServer
	FlagServerToClient = plan.FlagServerToClient

	InspectRequestHeaders  = plan.InspectRequestHeaders
	InspectRequestBody     = plan.InspectRequestBody
	InspectResponseHeaders = plan.InspectResponseHeaders
	InspectResponseBody    = plan.InspectResponseBody
	InspectOpaqueStream    = plan.InspectOpaqueStream
	InspectLifecycle       = plan.InspectLifecycle
	InspectSSEEvents       = plan.InspectSSEEvents
	InspectBodyReplace     = plan.InspectBodyReplace

	CapBlob        = plan.CapBlob
	CapHeaderIndex = plan.CapHeaderIndex
	CapStartLine   = plan.CapStartLine
	CapConnInfo    = plan.CapConnInfo
	CapStateIn     = plan.CapStateIn
	CapStateOut    = plan.CapStateOut
	CapOpaque      = plan.CapOpaque
	CapMutation    = plan.CapMutation
	CapLifecycle   = plan.CapLifecycle

	CapOverlap      = plan.CapOverlap
	CapRateCounters = plan.CapRateCounters
	CapSSEEvents    = plan.CapSSEEvents
	CapBodyReplace  = plan.CapBodyReplace
	CapSpans        = plan.CapSpans
	CapHeaderOps    = plan.CapHeaderOps

	// KnownCaps is every capability bit this kernel defines; unknown bits are
	// rejected at load.
	KnownCaps = plan.KnownCaps

	VerdictAllow = plan.VerdictAllow
	VerdictDeny  = plan.VerdictDeny

	MaxStateSlot = state.MaxStateSlot
	MaxOverlap   = plan.MaxOverlap
	MaxHoldback  = plan.MaxHoldback
)

// Write encodes ev into dst in the IN envelope layout and returns its size.
func Write(dst []byte, ev Event) (int, error) { return envelope.Write(dst, ev) }

// BufferedWindow returns the IN and OUT window sizes for a buffered message
// body of maxBufferedBody bytes.
func BufferedWindow(maxBufferedBody int64) (inCap, outCap int) {
	return plan.BufferedWindow(maxBufferedBody)
}

// Parse decodes and bounds-checks an IN envelope. A malformed window is an
// error, never a partial event.
func Parse(win []byte) (*Parsed, error) { return envelope.Parse(win) }

// SplitHeaders indexes a request head into idx and returns the field count and
// start line. It rejects a malformed or oversized head.
func SplitHeaders(block []byte, idx []Ent) (int, StartLine, error) {
	return envelope.SplitHeaders(block, idx)
}

// SplitResponseHeaders indexes a response head into idx.
func SplitResponseHeaders(block []byte, idx []Ent) (int, StartLine, error) {
	return envelope.SplitResponseHeaders(block, idx)
}

// WriteOutput encodes out into dst in the OUT envelope layout.
func WriteOutput(dst []byte, out Output) (int, error) { return output.WriteOutput(dst, out) }

// ParseOutput decodes and validates an OUT envelope returned by a guest.
func ParseOutput(win []byte) (Output, error) { return output.ParseOutput(win) }

// NewStateSlot allocates a state slot with the given capacity, bounded by
// MaxStateSlot.
func NewStateSlot(capacity int) (*StateSlot, error) { return state.NewStateSlot(capacity) }

// ValidateVerdict rejects unknown verdict values and route indices outside the
// listener's route_pools table.
func ValidateVerdict(v Verdict, routePools int) error { return plan.ValidateVerdict(v, routePools) }
