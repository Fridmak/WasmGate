// Package plan contains the stable building blocks for the WasmGate ABI v4
// event-oriented plugin protocol: the versioned envelope, the inspection plan,
// capability bits and the lifecycle and on_event engine.
package plan

import (
	"errors"
	"fmt"
)

// MaxHoldback is the kernel ceiling of holdback_bytes: the number of trailing
// framed body bytes the kernel withholds from the peer until the next unit is
// read and the guest has decided. It is a kernel buffering limit, not an ABI
// capability: the guest sees the withheld bytes prepended to the next unit and
// never a separate holdback section.
const MaxHoldback = 256

// Phase identifies the HTTP or opaque pipeline stage carried by one on_event call.
type Phase uint32

const (
	// PhaseRequestHeaders carries one complete request head and its index.
	PhaseRequestHeaders Phase = 1
	// PhaseRequestBody carries one unit of a request body.
	PhaseRequestBody Phase = 2
	// PhaseResponseHeaders carries one complete response head and its index.
	PhaseResponseHeaders Phase = 3
	// PhaseResponseBody carries one unit of a response body.
	PhaseResponseBody Phase = 4
	// PhaseOpaqueStream carries one opaque read in either direction; the
	// direction is encoded in Flags.
	PhaseOpaqueStream Phase = 5
	// PhaseSSEEvent carries one complete text/event-stream event from the
	// response direction. It is emitted only for a listener that opts into
	// sse: events and a guest that declares CapSSEEvents.
	PhaseSSEEvent Phase = 6
)

// Flags describes event boundaries, truncation, and opaque-stream direction.
type Flags uint32

const (
	// FlagFirst marks the first unit of one message or of one opaque sequence.
	FlagFirst Flags = 1 << iota
	// FlagLast marks the final unit of a message.
	FlagLast
	// FlagTruncated marks a unit produced by a short read. The guest sees the
	// bytes, but its effects are never applied and nothing of the unit is
	// forwarded.
	FlagTruncated
	// FlagClientToServer marks an opaque unit read from the client.
	FlagClientToServer
	// FlagServerToClient marks an opaque unit read from the upstream. The
	// direction bits are part of Flags so the envelope needs no second field.
	FlagServerToClient
)

// Plan is the set of phases a listener wants to inspect. A plan is resolved
// once when a snapshot is built; the data path must not parse mode strings.
type Plan uint8

const (
	// InspectRequestHeaders dispatches phase 1 for every inspected request head.
	InspectRequestHeaders Plan = 1 << iota
	// InspectRequestBody dispatches phase 2 for request body units.
	InspectRequestBody
	// InspectResponseHeaders dispatches phase 3 for response heads.
	InspectResponseHeaders
	// InspectResponseBody dispatches phase 4 for response body units.
	InspectResponseBody
	// InspectOpaqueStream dispatches phase 5 for opaque reads.
	InspectOpaqueStream
	// InspectLifecycle enables the L4 on_accept/on_close hooks. It is valid
	// alone for a connection-level listener; it does not use the envelope.
	InspectLifecycle
	// InspectSSEEvents dispatches one event per text/event-stream event of the
	// response body. It requires InspectResponseHeaders and excludes
	// InspectResponseBody and whole-body replacement.
	InspectSSEEvents Plan = 1 << 6
	// InspectBodyReplace allows a guest to return the complete replacement
	// body of the current message. It requires a body phase, is valid only
	// with body_mode buffered, and occupies bit 7 (128), the last bit of the
	// uint8 plan.
	InspectBodyReplace Plan = 1 << 7
)

// HasLifecycle reports whether the plan enables L4 lifecycle hooks.
func (p Plan) HasLifecycle() bool { return p&InspectLifecycle != 0 }

// HasEventPhases reports whether the plan enables any on_event phase.
func (p Plan) HasEventPhases() bool {
	return p&(InspectRequestHeaders|InspectRequestBody|InspectResponseHeaders|InspectResponseBody|InspectOpaqueStream|InspectSSEEvents) != 0
}

// Has reports whether the plan contains phase.
func (p Plan) Has(phase Phase) bool {
	switch phase {
	case PhaseRequestHeaders:
		return p&InspectRequestHeaders != 0
	case PhaseRequestBody:
		return p&InspectRequestBody != 0
	case PhaseResponseHeaders:
		return p&InspectResponseHeaders != 0
	case PhaseResponseBody:
		return p&InspectResponseBody != 0
	case PhaseOpaqueStream:
		return p&InspectOpaqueStream != 0
	case PhaseSSEEvent:
		return p&InspectSSEEvents != 0
	default:
		return false
	}
}

// Validate rejects an empty or contradictory plan.
func (p Plan) Validate() error {
	const known = InspectRequestHeaders | InspectRequestBody | InspectResponseHeaders | InspectResponseBody | InspectOpaqueStream | InspectLifecycle | InspectSSEEvents | InspectBodyReplace
	if p == 0 {
		return errors.New("abi4: inspection plan is empty")
	}
	if p&^known != 0 {
		return errors.New("abi4: inspection plan contains unknown bits")
	}
	if p&InspectBodyReplace != 0 && p&(InspectRequestBody|InspectResponseBody) == 0 {
		return errors.New("abi4: whole-body replacement requires a body phase")
	}
	if p&InspectOpaqueStream != 0 &&
		p&(InspectRequestHeaders|InspectRequestBody|InspectResponseHeaders|InspectResponseBody|InspectSSEEvents) != 0 {
		return errors.New("abi4: opaque stream cannot be combined with HTTP phases")
	}
	if p&InspectSSEEvents != 0 && p&InspectResponseHeaders == 0 {
		return errors.New("abi4: SSE events require response headers")
	}
	if p&InspectSSEEvents != 0 && p&InspectResponseBody != 0 {
		return errors.New("abi4: SSE events exclude the response body phase")
	}
	if p&InspectSSEEvents != 0 && p&InspectBodyReplace != 0 {
		return errors.New("abi4: SSE events exclude whole-body replacement")
	}
	if p&InspectRequestBody != 0 && p&InspectRequestHeaders == 0 {
		return errors.New("abi4: request body requires request headers")
	}
	if p&InspectResponseBody != 0 && p&InspectResponseHeaders == 0 {
		return errors.New("abi4: response body requires response headers")
	}
	return nil
}

// RequiredCaps returns the features needed for the requested phases. State
// and mutation are independent, optional capabilities, not part of framing.
func (p Plan) RequiredCaps() Caps {
	var c Caps
	if p.HasEventPhases() {
		c |= CapBlob
	}
	if p&InspectRequestHeaders != 0 || p&InspectResponseHeaders != 0 {
		c |= CapHeaderIndex | CapStartLine
	}
	if p&InspectOpaqueStream != 0 {
		c |= CapOpaque
	}
	if p.HasLifecycle() {
		c |= CapLifecycle
	}
	if p&InspectSSEEvents != 0 {
		c |= CapSSEEvents
	}
	if p&InspectBodyReplace != 0 {
		c |= CapBodyReplace
	}
	return c
}

// Caps is the guest capability bitset returned by wg_caps().
type Caps uint64

const (
	// CapBlob declares the IN blob section: the event bytes the guest sees.
	CapBlob Caps = 1 << iota
	// CapHeaderIndex declares the IN header index section.
	CapHeaderIndex
	// CapStartLine declares the IN start-line section.
	CapStartLine
	// CapConnInfo declares the IN connection-info section, sent on pre-dial
	// events only.
	CapConnInfo
	// CapStateIn declares that the guest accepts the IN state section.
	CapStateIn
	// CapStateOut declares that the guest may return the OUT state section.
	CapStateOut
	// CapOpaque declares that the guest inspects opaque stream chunks.
	CapOpaque
	// CapMutation allows a guest to return an OUT mutation envelope. It is
	// never implied by a phase; the module and host must opt in explicitly.
	CapMutation
	// CapLifecycle declares the L4 lifecycle exports used by InspectLifecycle.
	CapLifecycle
	// CapSpans declares OUT section 9, the fresh body ranges a guest asks the
	// kernel to mask in place. It applies to body events only and is never
	// implied by a plan bit.
	CapSpans Caps = 1 << 9
	// CapHeaderOps declares OUT section 10, the header operations a guest asks
	// the kernel to apply to one request or response head. It applies to head
	// phases in http mode only and is never implied by a plan bit.
	CapHeaderOps Caps = 1 << 10
	// CapOverlap allows IN section 7, the already-seen body prefix prepended to
	// a body event. It is opt-in through the listener's overlap_bytes key.
	CapOverlap Caps = 1 << 11
	// CapRateCounters enables IN section 8, the pre-dial rate-limiter snapshot.
	CapRateCounters Caps = 1 << 12
	// CapSSEEvents enables phase 6, one event per text/event-stream event of
	// the response body. The listener must also opt into sse: events.
	CapSSEEvents Caps = 1 << 13
	// CapBodyReplace allows the guest to return OUT section 11, the complete
	// replacement body of one buffered message. It is independent of
	// CapMutation: whole-body replacement is neither a same-length mutation nor
	// combinable with one.
	CapBodyReplace Caps = 1 << 14
)

// KnownCaps is every capability bit this kernel defines. Bits outside this set
// are rejected at load: a guest must not declare a feature the kernel cannot
// enforce.
const KnownCaps = CapBlob | CapHeaderIndex | CapStartLine | CapConnInfo |
	CapStateIn | CapStateOut | CapOpaque | CapMutation | CapLifecycle |
	CapSpans | CapHeaderOps | CapOverlap | CapRateCounters | CapSSEEvents | CapBodyReplace

// Has reports whether all bits in need are present.
func (c Caps) Has(need Caps) bool { return c&need == need }

// Verdict is the low 32 bits of the on_event result: 0 allow, 1 deny, >=2 a
// route index into route_pools[v-2].
type Verdict int32

const (
	// VerdictAllow accepts the event; the unit is forwarded as inspected.
	VerdictAllow Verdict = 0
	// VerdictDeny rejects the event; the connection closes with nothing of the
	// failing unit forwarded.
	VerdictDeny Verdict = 1
)

// ValidateVerdict rejects unknown values. 0 and 1 are allow/deny; values >=2
// are route indices into route_pools[v-2]. A negative value is a guest bug and
// is rejected instead of being silently treated as deny.
func ValidateVerdict(v Verdict, routePools int) error {
	if v == VerdictAllow || v == VerdictDeny {
		return nil
	}
	if v < 2 {
		return fmt.Errorf("abi4: invalid verdict %d", v)
	}
	idx := int(v) - 2
	if idx < 0 || idx >= routePools {
		return fmt.Errorf("abi4: route verdict %d is outside %d route pools", v, routePools)
	}
	return nil
}
