package wg

// Ctx is one event call: phase, flags, payload views and the effect writer.
//
// The host serializes calls per instance, so a Ctx and its static OUT window
// are reused between calls. Read the body and headers before calling Out.
type Ctx struct {
	connID uint64
	phase  Phase
	flags  Flags
	event  Event
	out    Out
}

// NewCtx builds a Ctx from an event. The dispatch entry uses it for a live
// call; a native test builds an Event by hand and calls the policy directly.
// window is the OUT buffer the policy may write effects to.
func NewCtx(event Event, phase Phase, flags Flags, connID uint64, window []byte, caps Caps) Ctx {
	return Ctx{
		connID: connID,
		phase:  phase,
		flags:  flags,
		event:  event,
		out:    Out{body: event.Fresh(), window: window, caps: caps},
	}
}

// Run calls policy with a Ctx built over event. It is the native test harness:
// it performs no allocation and touches no host state.
func Run(policy func(*Ctx) Verdict, event Event, phase Phase, flags Flags, connID uint64, window []byte, caps Caps) Verdict {
	if policy == nil {
		return VerdictDeny
	}
	ctx := NewCtx(event, phase, flags, connID, window, caps)
	return policy(&ctx)
}

// ConnID returns the connection identifier.
func (c *Ctx) ConnID() uint64 { return c.connID }

// Phase returns the event phase. Match it exhaustively: a new ABI phase is a
// new Phase constant, and the SDK rejects unknown values before dispatch.
func (c *Ctx) Phase() Phase { return c.phase }

// Flags returns the event flags.
func (c *Ctx) Flags() Flags { return c.flags }

// Block returns the raw IN blob, including any connection metadata the host
// appended after the payload.
func (c *Ctx) Block() []byte { return c.event.Block }

// Body returns the fresh payload of the event: the bytes the proxy forwards
// after an allow verdict, without the already-inspected overlap prefix and
// without appended SNI or ALPN metadata.
func (c *Ctx) Body() []byte { return c.event.Fresh() }

// Fresh is an alias of Body, kept for parity with the Rust SDK.
func (c *Ctx) Fresh() []byte { return c.event.Fresh() }

// Overlap returns the already-inspected prefix of a body event.
//
// The prefix is the tail of the inspected stream: exactly the bytes the guest
// saw at the end of the previous unit. A replacement or a span applied to an
// earlier unit changes what the peer receives, never these bytes, so detection
// must not depend on the guest's own effects. The current event's effects apply
// to the fresh tail only, so a match that touches the prefix can only be
// denied.
func (c *Ctx) Overlap() []byte { return c.event.Overlap() }

// OverlapLen returns the number of already-inspected bytes.
func (c *Ctx) OverlapLen() int { return c.event.OverlapLen }

// WholeBody returns the complete buffered body of a buffered body event, or
// the blob without metadata for other phases.
func (c *Ctx) WholeBody() []byte { return c.event.WholeBody() }

// Headers returns the indexed event headers.
func (c *Ctx) Headers() Headers { return c.event.Headers }

// StartLine returns the request or response start line of a header event.
func (c *Ctx) StartLine() (StartLine, bool) { return c.event.Start, c.event.HasStart }

// RequestLine returns the request start line on request-header events.
func (c *Ctx) RequestLine() (RequestLine, bool) {
	if !c.event.HasStart {
		return RequestLine{}, false
	}
	return c.event.Start.Request(), true
}

// ResponseLine returns the response start line on response-header events.
func (c *Ctx) ResponseLine() (ResponseLine, bool) {
	if !c.event.HasStart {
		return ResponseLine{}, false
	}
	return c.event.Start.Response()
}

// State returns the raw state section. None means the host sent no state; a
// present, empty slice is a state the host sent empty.
func (c *Ctx) State() ([]byte, bool) { return c.event.State, c.event.StatePresent }

// Conn returns connection metadata on pre-dial events.
func (c *Ctx) Conn() (ConnInfo, bool) { return c.event.Conn, c.event.HasConn }

// Counters returns the kernel rate-limiter snapshot on pre-dial events.
func (c *Ctx) Counters() (Counters, bool) { return c.event.Counters, c.event.HasCounters }

// Out returns the effect writer. The writer borrows the Ctx, so read the body
// before creating it.
func (c *Ctx) Out() *Out { return &c.out }
