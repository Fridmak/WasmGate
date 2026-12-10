// Package session inspects HTTP/1 messages over one keep-alive connection.
//
// It owns the connection, the per-message handoff between the request and
// response directions, and the engine calls. Framing and unit production are
// delegated to a BodyAdapter, so a new body mechanism (chunked, buffered) is a
// new adapter rather than a second session loop.
package session

import (
	"context"
	"errors"
	"fmt"
	"time"

	"wasmgate/internal/observe"
	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
	"wasmgate/internal/proxy/redact"
	"wasmgate/internal/proxy/relay"
)

// HeadPolicy selects how many request heads of one connection are inspected.
type HeadPolicy uint8

const (
	// HeadFirst inspects only the first request head. It is the compatibility
	// mode: without a body policy the connection is handed to relay.Join after
	// that head, which keeps the splice fast path available.
	HeadFirst HeadPolicy = iota
	// HeadEach inspects every request head of the connection.
	HeadEach
)

// StateScope selects the lifetime of a direction's plugin state.
type StateScope uint8

const (
	// ScopeMessage resets a direction's state at each head of that direction.
	ScopeMessage StateScope = iota
	// ScopeConnection keeps state until the connection closes.
	ScopeConnection
)

// StateModel selects who owns plugin state between calls.
type StateModel uint8

const (
	// StateEnvelope carries state in the IN and OUT state sections. The guest
	// instance returns to the pool after every call, so isolation does not
	// depend on the pool being correct.
	StateEnvelope StateModel = iota
	// StatePinned keeps one guest instance for the whole connection; the guest
	// stores state in its own memory. The instance is destroyed at connection
	// end and never reused.
	StatePinned
)

// BodyPolicy selects which directions carry body events.
type BodyPolicy uint8

const (
	// BodyNone inspects headers only; bodies are forwarded uninspected.
	BodyNone BodyPolicy = iota
	// BodyRequest inspects request bodies.
	BodyRequest
	// BodyResponse inspects response headers and bodies.
	BodyResponse
	// BodyBoth inspects request and response bodies.
	BodyBoth
)

// MutationMode selects whether body events may change payload bytes.
type MutationMode uint8

const (
	// MutationNone refuses every body effect.
	MutationNone MutationMode = iota
	// MutationReplace allows same-length replacements.
	MutationReplace
	// MutationRedact allows span records that mask fresh payload bytes in
	// place. It never accepts replacement bytes, so the wire length and every
	// byte outside the named spans are preserved.
	MutationRedact
)

// BodyMode selects how an inspected message body is framed and delivered.
type BodyMode uint8

const (
	// BodyFramed streams bounded units through the framed adapter. It is the
	// default and keeps the pre-P2d byte-for-byte behaviour.
	BodyFramed BodyMode = iota
	// BodyBuffered accumulates the whole message body, dispatches one body
	// event, and forwards nothing before the verdict. It requires a body
	// policy and supports identity framing only.
	BodyBuffered
)

// Options is the immutable per-connection session policy. It is resolved from
// the listener configuration before the first event; the loop never reads
// configuration strings.
type Options struct {
	// HeadPolicy selects first-only or per-message head inspection.
	HeadPolicy HeadPolicy
	// HeaderOps applies OUT section 10 mask and drop operations to request and
	// response heads. It is resolved from header_ops and requires HeadEach:
	// the one-head compatibility path has no per-message rebuild. An operation
	// that is not enabled is refused instead of silently dropped.
	HeaderOps bool
	// StateScope selects the state lifetime; StatePinned only supports
	// ScopeConnection.
	StateScope StateScope
	// StateModel selects envelope or pinned state ownership.
	StateModel StateModel
	// Body selects the inspected body directions.
	Body BodyPolicy
	// Mutation selects whether allowed body events may replace payload bytes
	// or mask fresh bytes in place. MutationRedact requires a body policy and
	// is refused with SSE event inspection: span records cover fresh body
	// payload, not event units.
	Mutation MutationMode
	// BodyMode selects framed streaming or whole-message buffering.
	BodyMode BodyMode
	// Overlap is the number of already-seen body bytes prepended to each body
	// event. It is zero or 1..MaxOverlap, requires a body policy, and is not
	// available with BodyBuffered.
	Overlap int
	// Holdback is the number of trailing identity unit bytes withheld from the
	// peer until the next unit is read and the guest has decided. It is zero
	// or 1..MaxHoldback, requires a body policy, and requires the framed
	// identity path: body_mode buffered, chunked decoding, sse events and
	// head_policy first are refused.
	Holdback int
	// Chunked accepts Transfer-Encoding: chunked bodies and inspects their
	// decoded payload. It is resolved from the listener's chunked key.
	Chunked bool
	// SSE inspects a text/event-stream response body as phase 6 events. It
	// is resolved from the listener's sse key and requires a framed body.
	SSE bool
	// MaxBufferedBody bounds one buffered message body in bytes and one
	// replacement body. It is zero unless BodyMode is BodyBuffered.
	MaxBufferedBody int64
	// MaxHeader bounds one request or response head in bytes.
	MaxHeader int
	// MaxBody bounds one message body in bytes, per direction and message.
	MaxBody int64
	// InspectTimeout bounds one head read once its first byte arrived. A
	// connection idle between keep-alive messages is not cut by it.
	InspectTimeout time.Duration
	// IdleTimeout closes a connection that is silent in both directions.
	// Zero disables the watchdog.
	IdleTimeout time.Duration
}

// CloseReason categorises why a session ended.
type CloseReason uint8

const (
	// CloseEOF means the peer closed cleanly between messages.
	CloseEOF CloseReason = iota
	// CloseReset means a socket error ended the session.
	CloseReset
	// CloseDenied means a guest verdict rejected a message.
	CloseDenied
	// CloseFraming means the HTTP/1 framing was invalid or unsupported.
	CloseFraming
	// CloseIdle means the idle watchdog fired.
	CloseIdle
)

// Result reports the bytes relayed in each direction and the observed close.
type Result struct {
	// Rx is the number of response bytes written to the client.
	Rx int64
	// Tx is the number of request bytes written to the upstream.
	Tx int64
	// Close is the reason the session stopped.
	Close CloseReason
}

// Engine is the subset of the ABI v4 engine a session needs. It is an
// interface so a budget decorator or a test fake can stand in.
type Engine interface {
	// OnEventResult dispatches one event and returns its validated effects.
	OnEventResult(ctx context.Context, connID uint64, phase abi4.Phase, flags abi4.Flags, ev abi4.Event) (abi4.EventResult, error)
	// Plan returns the phases this listener inspects.
	Plan() abi4.Plan
	// Caps returns the guest capability bits.
	Caps() abi4.Caps
}

// PinnedEngine is one guest instance reserved for a connection. It satisfies
// Engine, so the loop dispatches through the same interface. The alias keeps
// the engine package and the budget decorator able to implement Pinner with an
// identical method signature.
type PinnedEngine = abi4.PinnedEngine

// Pinner reserves a guest instance for a connection. The ABI v4 engine and the
// budget decorator implement it; a fake may implement it in tests. It is
// required only for StatePinned.
type Pinner interface {
	// Pin reserves one instance. It blocks while the instance budget is
	// exhausted and fails when ctx ends first.
	Pin(ctx context.Context) (PinnedEngine, error)
}

// Preread owns the bytes read from the client before the upstream dial. The
// first headLen bytes are a complete request head that the caller already
// inspected; the rest may hold request body bytes and pipelined messages.
type Preread struct {
	prefix  []byte
	headLen int
}

// NewPreread copies prefix and marks its first headLen bytes as an already
// inspected request head. It panics when headLen is outside prefix: a caller
// error at this boundary would otherwise corrupt the message stream.
func NewPreread(prefix []byte, headLen int) Preread {
	if headLen < 0 || headLen > len(prefix) {
		panic("session: preread head length outside prefix")
	}
	return Preread{prefix: append([]byte(nil), prefix...), headLen: headLen}
}

// Bytes returns the owned preread prefix. The caller must not modify it and
// must not retain it beyond the session call that received it.
func (p Preread) Bytes() []byte { return p.prefix }

// HeadLen returns the length of the already inspected request head.
func (p Preread) HeadLen() int { return p.headLen }

// Unit is one body unit produced by a BodyAdapter.
type Unit struct {
	// Wire holds the bytes to forward, valid until the next Next call.
	Wire []byte
	// Payload is the inspected part of Wire. For identity framing it equals
	// Wire; a buffered adapter may report a different view.
	Payload []byte
	// Read is the number of new bytes read from the source for this unit. It
	// excludes the tail prepended by holdback, so the session charges the
	// declared body remainder once. A truncated or empty unit may carry zero.
	Read int
	// Flags carries First, Last and Truncated in the ABI v4 encoding.
	Flags abi4.Flags
}

// Decision is the guest decision a body adapter may apply to the last unit.
type Decision struct {
	// Mutation is a same-length replacement for the last unit's payload.
	Mutation []byte
	// MutationPresent distinguishes an empty replacement from no replacement.
	MutationPresent bool
	// BodyReplace is the complete replacement body of a buffered message.
	BodyReplace []byte
	// BodyReplacePresent distinguishes an empty replacement body from none.
	BodyReplacePresent bool
}

// wholeMessageAdapter is implemented by an adapter that owns the final body
// bytes and rewrites the message head. A buffered replacement can change the
// body length, so the session must ask the adapter for the bytes after Replace.
type wholeMessageAdapter interface {
	// Head returns the head to forward. It is called after Replace.
	Head() []byte
	// Body returns the current body bytes. It is called after Replace.
	Body() []byte
}

// BodyAdapter produces the body units of one message direction. Session never
// reads the wire for a body directly: the adapter owns framing and decides
// which bytes of the last unit may be forwarded.
type BodyAdapter interface {
	// Next returns the next unit, or io.EOF at the end of the message. A
	// non-EOF error means no further unit can be produced. The unit aliases
	// dst and is invalid after the next call.
	Next(dst []byte) (Unit, error)
	// FreshMapping returns the mapping of the last unit's payload to its wire
	// bytes. It covers Unit.Payload exactly once in payload order, while its
	// wire runs may be separated by framing bytes that are not payload. The
	// mapping is valid until the next Next call. An adapter for an uninspected
	// direction returns nil.
	FreshMapping() []framer.WireSpan
	// Confirmed reports how many prefix bytes of the last unit may be
	// forwarded. It is zero when the adapter is still withholding bytes.
	Confirmed() int
	// Replace applies a guest decision to the last unit. An adapter that
	// cannot replace returns an error instead of dropping the decision.
	Replace(decision Decision) error
}

var (
	errHeaderMutation   = errors.New("proxy: header mutations are not supported")
	errHeaderOpsPolicy  = errors.New("proxy: header ops are not enabled for this listener")
	errHeaderOpsFirst   = errors.New("proxy: header ops require head_policy each")
	errDenied           = errors.New("proxy: message rejected by wasm on_event hook")
	errEventEffects     = errors.New("proxy: effects are not enabled for this event")
	errPinnedModel      = errors.New("proxy: state_model pinned requires a pinning engine")
	errPinnedScope      = errors.New("proxy: state_model pinned requires state_scope connection")
	errSSEBuffered      = errors.New("proxy: sse events cannot be combined with body_mode buffered")
	errSSEMutation      = errors.New("proxy: sse events cannot be combined with mutation_policy replace")
	errChunkedBuffer    = errors.New("proxy: chunked decoding cannot be combined with body_mode buffered")
	errOverlapPolicy    = errors.New("proxy: overlap requires a body policy")
	errOverlapBuffer    = errors.New("proxy: overlap cannot be combined with body_mode buffered")
	errHoldbackPolicy   = errors.New("proxy: body holdback requires a body policy")
	errHoldbackBuffered = errors.New("proxy: body holdback cannot be combined with body_mode buffered")
	errHoldbackSSE      = errors.New("proxy: body holdback cannot be combined with sse events")
	errHoldbackChunked  = errors.New("proxy: body holdback cannot be combined with chunked decoding")
	errHoldbackFirst    = errors.New("proxy: body holdback requires head_policy each")
	errSpansPolicy      = errors.New("proxy: body spans require mutation_policy redact")
	errSpansSSE         = errors.New("proxy: body spans cannot be combined with sse events")
)

// Session is one HTTP/1 connection under inspection. It is created before the
// upstream dial so the first head can be inspected and routed, then Run drives
// the connection until both directions finish.
type Session struct {
	eng     Engine
	call    Engine // pinned engine when StateModel is StatePinned
	pinned  PinnedEngine
	o       Options
	connID  uint64
	metrics *observe.Metrics
	states  *states
	pre     abi4.PreDialMeta
	first   firstRequest
	ready   bool
	closed  bool
	overlap [numDirections]overlapState
}

type firstRequest struct {
	head []byte
	// headLen is the length of the inspected head in the preread prefix. It
	// differs from len(head) when a drop operation rebuilt the forwarded head.
	headLen int
	headReq bool
	framing framer.Framing
	// bodyLen is the number of request body bytes that PrepareRequest already
	// inspected before the dial. They are replayed from the preread, not read
	// again by the request loop.
	bodyLen int
}

// New validates the options and prepares the per-connection state. It pins a
// guest instance for StatePinned before the first event; Close releases it.
//
// A nil metrics is allowed and disables the per-connection counters.
func New(ctx context.Context, eng Engine, o Options, connID uint64, metrics *observe.Metrics) (*Session, error) {
	if eng == nil {
		return nil, errors.New("proxy: session requires an engine")
	}
	if o.HeadPolicy != HeadFirst && o.HeadPolicy != HeadEach {
		return nil, fmt.Errorf("proxy: invalid head policy %d", o.HeadPolicy)
	}
	if o.HeaderOps && o.HeadPolicy != HeadEach {
		return nil, errHeaderOpsFirst
	}
	if o.StateScope != ScopeMessage && o.StateScope != ScopeConnection {
		return nil, fmt.Errorf("proxy: invalid state scope %d", o.StateScope)
	}
	if o.StateModel != StateEnvelope && o.StateModel != StatePinned {
		return nil, fmt.Errorf("proxy: invalid state model %d", o.StateModel)
	}
	if o.StateModel == StatePinned && o.StateScope != ScopeConnection {
		return nil, errPinnedScope
	}
	if o.Body > BodyBoth {
		return nil, fmt.Errorf("proxy: invalid body policy %d", o.Body)
	}
	if o.Mutation != MutationNone && o.Mutation != MutationReplace && o.Mutation != MutationRedact {
		return nil, fmt.Errorf("proxy: invalid mutation mode %d", o.Mutation)
	}
	if o.Mutation != MutationNone && o.Body == BodyNone {
		return nil, errors.New("proxy: body mutation requires a body policy")
	}
	if o.BodyMode != BodyFramed && o.BodyMode != BodyBuffered {
		return nil, fmt.Errorf("proxy: invalid body mode %d", o.BodyMode)
	}
	if o.Overlap < 0 || o.Overlap > abi4.MaxOverlap {
		return nil, fmt.Errorf("proxy: invalid overlap %d, maximum is %d", o.Overlap, abi4.MaxOverlap)
	}
	if o.Overlap > 0 && o.Body == BodyNone {
		return nil, errOverlapPolicy
	}
	if o.Overlap > 0 && o.BodyMode == BodyBuffered {
		return nil, errOverlapBuffer
	}
	if o.Holdback < 0 || o.Holdback > MaxHoldback {
		return nil, fmt.Errorf("%w: %d, want 0..%d", errHoldbackRange, o.Holdback, MaxHoldback)
	}
	if o.Holdback > 0 {
		if o.Body == BodyNone {
			return nil, errHoldbackPolicy
		}
		if o.BodyMode == BodyBuffered {
			return nil, errHoldbackBuffered
		}
		if o.SSE {
			return nil, errHoldbackSSE
		}
		if o.Chunked {
			return nil, errHoldbackChunked
		}
		if o.HeadPolicy == HeadFirst {
			return nil, errHoldbackFirst
		}
	}
	if o.SSE && o.BodyMode == BodyBuffered {
		return nil, errSSEBuffered
	}
	if o.SSE && o.Mutation == MutationReplace {
		return nil, errSSEMutation
	}
	if o.SSE && o.Mutation == MutationRedact {
		return nil, errSpansSSE
	}
	if o.Chunked && o.BodyMode == BodyBuffered {
		return nil, errChunkedBuffer
	}
	if o.BodyMode == BodyBuffered {
		if o.Body == BodyNone {
			return nil, errBufferedPolicy
		}
		if o.Mutation == MutationReplace {
			return nil, errBufferedMutation
		}
		if o.MaxBufferedBody <= 0 {
			return nil, errBufferedMax
		}
	} else if o.MaxBufferedBody != 0 {
		return nil, errBufferedMaxPolicy
	}
	if o.MaxHeader <= 0 {
		return nil, fmt.Errorf("proxy: invalid max_header_bytes %d", o.MaxHeader)
	}
	if o.MaxBody <= 0 {
		return nil, fmt.Errorf("proxy: invalid max_body_bytes %d", o.MaxBody)
	}
	if o.InspectTimeout <= 0 {
		return nil, fmt.Errorf("proxy: invalid inspect timeout %s", o.InspectTimeout)
	}
	s := &Session{eng: eng, call: eng, o: o, connID: connID, metrics: metrics}
	for i := range s.overlap {
		s.overlap[i].limit = o.Overlap
	}
	st, err := newStates(eng, o)
	if err != nil {
		return nil, err
	}
	s.states = st
	if o.StateModel == StatePinned {
		pinner, ok := eng.(Pinner)
		if !ok {
			return nil, errPinnedModel
		}
		pinned, err := pinner.Pin(ctx)
		if err != nil {
			return nil, err
		}
		s.pinned = pinned
		s.call = pinned
	}
	return s, nil
}

// SetPreDialMeta attaches connection metadata to the first request-head event.
// It must be called before PrepareRequest; later heads never carry it.
func (s *Session) SetPreDialMeta(meta abi4.PreDialMeta) {
	s.pre = meta
}

// PrepareRequest parses and inspects the first request head before the dial.
// It records the head and its framing for Run. A returned error or deny means
// the connection must not be dialed.
//
// body holds the bytes already read past the head. A first-only session with a
// body policy inspects them before the dial, so a body verdict is applied
// before any byte reaches the upstream; the caller must pass the same bytes,
// with any replacement applied, as the preread of Run. Other sessions ignore
// body here and consume it from the preread.
func (s *Session) PrepareRequest(ctx context.Context, head, body []byte) (abi4.Verdict, error) {
	if s.ready {
		return abi4.VerdictDeny, errors.New("proxy: request already prepared")
	}
	headReq, outHead, f, verdict, err := s.prepareHead(ctx, head, true)
	if err != nil {
		return abi4.VerdictDeny, err
	}
	bodyLen := 0
	if verdict != abi4.VerdictDeny && s.firstMode() {
		if _, _, err := s.acceptFirstBody(ctx, dirRequest, body, f.Length, false, nil); err != nil {
			return abi4.VerdictDeny, err
		}
		bodyLen = len(body)
	}
	s.first = firstRequest{head: append([]byte(nil), outHead...), headLen: len(head), headReq: headReq, framing: f, bodyLen: bodyLen}
	s.ready = true
	return verdict, nil
}

// InspectFirstHead dispatches the read-only first request-head event of a
// head-only connection without allocating a full session. It is used where the
// connection is handed to relay.Join after the head, so no state slot or pinned
// guest instance may be reserved.
//
// The event is read-only: state, mutation and header ops are refused, matching
// the one-head entry point that has no policy to apply them.
func InspectFirstHead(ctx context.Context, eng Engine, o Options, connID uint64, head []byte, meta abi4.PreDialMeta, metrics *observe.Metrics) (abi4.Verdict, error) {
	if eng == nil {
		return abi4.VerdictDeny, errors.New("proxy: head inspection requires an engine")
	}
	if o.HeadPolicy != HeadFirst || o.Body != BodyNone || o.Mutation != MutationNone || o.HeaderOps {
		return abi4.VerdictDeny, errors.New("proxy: head inspection requires head_policy first, no body policy and no header ops")
	}
	s := &Session{eng: eng, call: eng, o: o, connID: connID, metrics: metrics, pre: meta}
	var index [abi4.DefaultHeaderIndexCap]abi4.Ent
	n, line, err := abi4.SplitHeaders(head, index[:])
	if err != nil {
		return abi4.VerdictDeny, err
	}
	verdict, _, err := s.inspectHead(ctx, dirRequest, abi4.PhaseRequestHeaders, head, index[:n], &line, meta, true)
	return verdict, err
}

// firstMode reports whether the session runs the one-exchange compatibility
// path: only the first request is inspected, and a framed body policy frames
// it. Buffered bodies always use the per-message loop, which delays the head
// until the body verdict. Chunked and SSE bodies also use the loop because
// their units are decoded from a stream and cannot be replayed from a single
// pre-dial read.
func (s *Session) firstMode() bool {
	return s.o.HeadPolicy == HeadFirst && s.o.Body != BodyNone && s.o.BodyMode == BodyFramed &&
		!s.o.Chunked && !s.o.SSE
}

// Close releases the pinned instance, if any. It is safe to call twice and is
// required when a connection is abandoned before Run.
func (s *Session) Close() error {
	if s == nil || s.closed {
		return nil
	}
	s.closed = true
	if s.pinned != nil {
		return s.pinned.Close()
	}
	return nil
}

// prepareHead parses one request head, derives its framing and dispatches the
// request-header event. first selects the pre-dial metadata and the one
// allowed route verdict. outHead is the head to forward: the input head, or the
// head rebuilt by the header ops of the event. Framing is derived from the
// input head because header ops never touch the framing names.
func (s *Session) prepareHead(ctx context.Context, head []byte, first bool) (headReq bool, outHead []byte, f framer.Framing, verdict abi4.Verdict, err error) {
	var index [abi4.DefaultHeaderIndexCap]abi4.Ent
	n, line, err := abi4.SplitHeaders(head, index[:])
	if err != nil {
		return false, nil, framer.Framing{}, abi4.VerdictDeny, err
	}
	if string(head[:line.MethodLen]) == "CONNECT" {
		return false, nil, framer.Framing{}, abi4.VerdictDeny, fmt.Errorf("%w: CONNECT is not supported", framer.ErrFraming)
	}
	f, err = framer.RequestFraming(head, index[:n], s.limits())
	if err != nil {
		return false, nil, framer.Framing{}, abi4.VerdictDeny, err
	}
	meta := abi4.PreDialMeta{}
	if first {
		meta = s.pre
	}
	verdict, outHead, err = s.inspectHead(ctx, dirRequest, abi4.PhaseRequestHeaders, head, index[:n], &line, meta, false)
	if err != nil {
		return false, nil, framer.Framing{}, abi4.VerdictDeny, err
	}
	return string(head[:line.MethodLen]) == "HEAD", outHead, f, verdict, nil
}

// limits returns the framing bounds and the framing policy shared by both
// directions. MaxUnit is the relay buffer size, which bounds one body unit and
// one SSE event.
func (s *Session) limits() framer.Limits {
	return framer.Limits{
		MaxHead:      s.o.MaxHeader,
		MaxUnit:      relay.IdleBufferSize,
		MaxBody:      s.o.MaxBody,
		AllowChunked: s.o.Chunked,
		AllowSSE:     s.o.SSE,
	}
}

// inspectHead dispatches one head event, refuses header mutation, applies the
// returned header ops and commits returned state on allow. Header ops that the
// listener did not enable are refused instead of dropped: a guest that believes
// it rewrote the head must never see the original forwarded. readOnly refuses
// every effect, matching the opaque/one-head entry points that have no policy
// to apply it.
//
// It returns the verdict and the head to forward: the input head unchanged, or
// a rebuilt head when the event carried header ops. State is committed only
// after a successful rebuild.
func (s *Session) inspectHead(ctx context.Context, dir direction, phase abi4.Phase, block []byte, index []abi4.Ent, line *abi4.StartLine, meta abi4.PreDialMeta, readOnly bool) (abi4.Verdict, []byte, error) {
	s.states.begin(dir)
	r, err := s.call.OnEventResult(ctx, s.connID, phase, abi4.FlagFirst|abi4.FlagLast, abi4.Event{
		Block: meta.Block(block), Index: index, Start: line,
		State: s.states.bytes(dir), Conn: meta.Conn, Counters: meta.Counters,
	})
	if err != nil {
		s.metrics.PluginDiscard()
		return abi4.VerdictDeny, nil, err
	}
	if readOnly {
		if r.MutationPresent || r.StatePresent || r.HeaderOpsPresent {
			return abi4.VerdictDeny, nil, errEventEffects
		}
		return r.Verdict, block, nil
	}
	if r.MutationPresent {
		return abi4.VerdictDeny, nil, errHeaderMutation
	}
	out := block
	if r.HeaderOpsPresent {
		if !s.o.HeaderOps {
			return abi4.VerdictDeny, nil, errHeaderOpsPolicy
		}
		out, err = redact.ApplyHeaderOps(block, index, r.HeaderOps, dir == dirRequest)
		if err != nil {
			return abi4.VerdictDeny, nil, err
		}
	}
	if r.StatePresent {
		if err := s.states.commit(dir, r.State); err != nil {
			return abi4.VerdictDeny, nil, err
		}
	}
	return r.Verdict, out, nil
}

// bodyAdapter builds the adapter for one direction. Inspected directions use
// the framed, buffered, chunked or SSE adapter; uninspected ones use head-only
// for identity framing or the chunked adapter without dispatched events. Every
// adapter still enforces the declared framing, so the next message starts at
// the same byte.
func (s *Session) bodyAdapter(inspect bool, head []byte, r *connReader, f framer.Framing) (BodyAdapter, error) {
	mutate := inspect && s.o.Mutation == MutationReplace
	switch f.Kind {
	case framer.Identity:
		if inspect {
			if s.o.BodyMode == BodyBuffered {
				return newBufferedAdapter(head, r, f, s.o.MaxBufferedBody)
			}
			return newFramedAdapter(r, f, s.limits(), mutate, s.o.Holdback)
		}
		return newHeadOnlyAdapter(r, f, s.limits())
	case framer.Chunked:
		return newChunkedAdapter(r, s.limits(), mutate)
	case framer.SSE:
		return newSSEAdapter(r, f, s.limits(), mutate)
	default:
		return nil, fmt.Errorf("%w: framing kind %d", framer.ErrFraming, f.Kind)
	}
}
