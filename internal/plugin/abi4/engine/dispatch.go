package engine

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// EventResult is the validated result of one event. Mutation, BodyReplace,
// Spans, HeaderOps and State, if present, are owned by the caller and do not
// alias guest memory. The presence flags distinguish an explicitly empty
// section from an omitted section. HeaderOps cannot be combined with Mutation,
// Spans or BodyReplace; Mutation and BodyReplace are mutually exclusive, and
// Spans cannot be combined with either of them in one event
// (output.ParseOutput enforces these rules).
type EventResult struct {
	Verdict            Verdict
	Mutation           []byte
	MutationPresent    bool
	BodyReplace        []byte
	BodyReplacePresent bool
	// Spans is a host-owned copy of OUT section 9: raw little-endian {off u32,
	// len u32} records of eight bytes each. Record validation belongs to the
	// redaction layer.
	Spans []byte
	// HeaderOps is a host-owned copy of OUT section 10: raw little-endian {op
	// u8, reserved u8, index u16} records of four bytes each. Record validation
	// belongs to the header-ops layer.
	HeaderOps        []byte
	SpansPresent     bool
	HeaderOpsPresent bool
	State            []byte
	StatePresent     bool
	// Elapsed is the guest execution time of the on_event call. It excludes
	// the time spent waiting to borrow an instance and is zero when no guest
	// call was made.
	Elapsed time.Duration
}

// PinnedEngine is one guest instance reserved by a caller. Every call is
// serialized by the owning connection, and Close destroys the instance so
// guest memory can never carry state into another connection.
type PinnedEngine interface {
	OnEventResult(ctx context.Context, connID uint64, phase Phase, flags Flags, ev Event) (EventResult, error)
	Plan() Plan
	Caps() Caps
	Close() error
}

// OnEvent is the read-only entry point: it rejects effects that this caller
// has no policy for, rather than silently dropping successful guest output.
func (e *Engine) OnEvent(ctx context.Context, connID uint64, phase Phase, flags Flags, ev Event) (Verdict, error) {
	result, err := e.OnEventResult(ctx, connID, phase, flags, ev)
	if err == nil && (result.MutationPresent || result.StatePresent || result.BodyReplacePresent ||
		result.SpansPresent || result.HeaderOpsPresent) {
		return VerdictDeny, errors.New("abi4: effects are not enabled for this event")
	}
	return result.Verdict, err
}

// validateEvent checks everything that does not require a borrowed instance.
func (e *Engine) validateEvent(ctx context.Context, phase Phase, flags Flags, ev Event) error {
	if !e.plan.Has(phase) {
		return fmt.Errorf("abi4: phase %d is not in the inspection plan", phase)
	}
	if flags&^(FlagFirst|FlagLast|FlagTruncated|FlagClientToServer|FlagServerToClient) != 0 {
		return fmt.Errorf("abi4: unknown event flags %b", flags)
	}
	if flags&(FlagClientToServer|FlagServerToClient) == (FlagClientToServer | FlagServerToClient) {
		return errors.New("abi4: event cannot carry both directions")
	}
	if len(ev.Block) == 0 && len(ev.Overlap) == 0 && !allowedEmptyEvent(phase, flags) {
		return errors.New("abi4: empty event")
	}
	if len(ev.Overlap) != 0 {
		if phase != PhaseRequestBody && phase != PhaseResponseBody {
			return errors.New("abi4: overlap requires a body phase")
		}
		if len(ev.Overlap) > MaxOverlap {
			return fmt.Errorf("abi4: overlap is %d bytes, maximum is %d", len(ev.Overlap), MaxOverlap)
		}
		if ev.Index != nil || ev.Start != nil || ev.Conn != nil {
			return errors.New("abi4: overlap cannot be combined with HTTP metadata")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if ev.State != nil && !e.caps.Has(CapStateIn) {
		return errors.New("abi4: input state requires CapStateIn")
	}
	if len(ev.Overlap) != 0 && !e.caps.Has(CapOverlap) {
		return errors.New("abi4: overlap requires CapOverlap")
	}
	return nil
}

// allowedEmptyEvent reports whether an event with no payload bytes is
// meaningful. A body or SSE stream ends with a zero-length Last unit: the
// terminating chunk of a chunked body, or the end of an event stream. That
// unit carries the message boundary, not bytes, and the guest needs it to close
// its state. Every other empty event is a caller bug.
func allowedEmptyEvent(phase Phase, flags Flags) bool {
	if flags&FlagLast == 0 {
		return false
	}
	switch phase {
	case PhaseRequestBody, PhaseResponseBody, PhaseSSEEvent:
		return true
	case PhaseRequestHeaders, PhaseResponseHeaders, PhaseOpaqueStream:
		return false
	}
	return false
}

// OnEventResult invokes on_event and, when the module opted into output caps,
// validates and returns the bounded OUT envelope. The host does not apply a
// mutation automatically; callers commit it only after an allow verdict.
func (e *Engine) OnEventResult(ctx context.Context, connID uint64, phase Phase, flags Flags, ev Event) (EventResult, error) {
	deny := func(err error) (EventResult, error) {
		return EventResult{Verdict: VerdictDeny}, err
	}
	if e == nil {
		return EventResult{Verdict: VerdictAllow}, nil
	}
	if err := e.validateEvent(ctx, phase, flags, ev); err != nil {
		return deny(err)
	}
	inst, err := e.borrow(ctx)
	if err != nil {
		return deny(err)
	}
	result, keep, err := e.invoke(ctx, inst, connID, phase, flags, ev)
	if keep {
		e.release(inst)
	} else {
		e.discard(inst)
	}
	return result, err
}

// invoke runs one validated event on a borrowed instance and reports whether
// the instance may return to the pool. A false keep means the caller must
// destroy it: a trap, timeout, malformed OUT envelope or memory violation
// leaves guest memory in an unknown state.
func (e *Engine) invoke(ctx context.Context, inst *instance, connID uint64, phase Phase, flags Flags, ev Event) (EventResult, bool, error) {
	deny := func(err error) (EventResult, bool, error) {
		return EventResult{Verdict: VerdictDeny}, false, err
	}
	// Pre-dial metadata is advisory: a guest that did not declare the matching
	// capability never receives the section. Dropping instead of denying keeps
	// older guests working when the listener gained new metadata.
	e.dropUndeclared(&ev)
	truncatedBody := (phase == PhaseRequestBody || phase == PhaseResponseBody) &&
		flags&(FlagLast|FlagTruncated) == FlagLast|FlagTruncated
	win, ok := inst.mem.Read(inst.bufPtr, e.inCap)
	if !ok {
		return deny(errors.New("abi4: IN window out of bounds"))
	}
	total, err := Write(win, ev)
	if err != nil {
		return EventResult{Verdict: VerdictDeny}, true, err
	}
	if inst.outLen != 0 {
		out, outputOK := inst.mem.Read(inst.outPtr, e.outCap)
		if !outputOK {
			return deny(errors.New("abi4: OUT window out of bounds"))
		}
		clear(out)
	}

	inst.stack[0] = connID
	inst.stack[1] = uint64(phase)
	inst.stack[2] = uint64(flags)
	inst.stack[3] = uint64(inst.bufPtr)
	inst.stack[4] = uint64(total) // #nosec G115 -- Write validated a nonnegative envelope size
	callCtx, cancel := context.WithTimeout(ctx, e.timeout)
	start := time.Now()
	callErr := inst.onEvent.CallWithStack(callCtx, inst.stack[:])
	elapsed := time.Since(start)
	cancel()
	if callErr != nil {
		return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, callErr
	}
	v := Verdict(int32(uint32(inst.stack[0]))) // #nosec G115 -- low i32 is the verdict
	if err := ValidateVerdict(v, e.routePools); err != nil {
		return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, true, err
	}
	result := EventResult{Verdict: v, Elapsed: elapsed}
	if inst.outLen != 0 {
		// A guest can grow its memory during the call, invalidating the old view.
		out, ok := inst.mem.Read(inst.outPtr, e.outCap)
		if !ok {
			return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, errors.New("abi4: OUT window out of bounds after on_event")
		}
		// The window is zeroed before the call and a valid envelope starts with
		// the OUT magic, so a zero first word means the guest wrote nothing.
		// Parsing only a touched window keeps the hot path O(1) instead of
		// scanning the whole OUT buffer on every allowed event.
		if binary.LittleEndian.Uint32(out) != 0 {
			parsed, parseErr := ParseOutput(out)
			if parseErr != nil {
				return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, parseErr
			}
			if parsed.MutationPresent && !inst.caps.Has(CapMutation) {
				return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, errors.New("abi4: output mutation requires CapMutation")
			}
			if parsed.BodyReplacePresent && !inst.caps.Has(CapBodyReplace) {
				return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, errors.New("abi4: output body replacement requires CapBodyReplace")
			}
			if parsed.SpansPresent && !inst.caps.Has(CapSpans) {
				return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, errors.New("abi4: output spans require CapSpans")
			}
			if parsed.SpansPresent && !e.allowSpans {
				return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, errors.New("abi4: output spans are not allowed by policy")
			}
			if parsed.SpansPresent && phase != PhaseRequestBody && phase != PhaseResponseBody {
				return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, errors.New("abi4: output spans require a body phase")
			}
			if parsed.HeaderOpsPresent && !inst.caps.Has(CapHeaderOps) {
				return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, errors.New("abi4: output header ops require CapHeaderOps")
			}
			if parsed.HeaderOpsPresent && !e.allowHeaderOps {
				return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, errors.New("abi4: output header ops are not allowed by policy")
			}
			if parsed.HeaderOpsPresent && phase != PhaseRequestHeaders && phase != PhaseResponseHeaders {
				return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, errors.New("abi4: output header ops require a head phase")
			}
			if parsed.BodyReplacePresent && e.plan&InspectBodyReplace == 0 {
				return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, errors.New("abi4: output body replacement is not in the inspection plan")
			}
			if parsed.StatePresent && !inst.caps.Has(CapStateOut) {
				return EventResult{Verdict: VerdictDeny, Elapsed: elapsed}, false, errors.New("abi4: output state requires CapStateOut")
			}
			if v == VerdictAllow && !truncatedBody {
				// Copy while the instance is still exclusively held by this call.
				// Do not clone empty views: they can still reference guest memory.
				result.Mutation = append([]byte(nil), parsed.Mutation...)
				result.MutationPresent = parsed.MutationPresent
				result.BodyReplace = append([]byte(nil), parsed.BodyReplace...)
				result.BodyReplacePresent = parsed.BodyReplacePresent
				result.Spans = append([]byte(nil), parsed.Spans...)
				result.SpansPresent = parsed.SpansPresent
				result.HeaderOps = append([]byte(nil), parsed.HeaderOps...)
				result.HeaderOpsPresent = parsed.HeaderOpsPresent
				result.State = append([]byte(nil), parsed.State...)
				result.StatePresent = parsed.StatePresent
			}
		}
	}
	return result, true, nil
}

// dropUndeclared clears pre-dial metadata that the guest did not opt into.
// ConnInfo and counters are advisory sections, so a missing capability drops
// them instead of denying an event that the guest can still process.
func (e *Engine) dropUndeclared(ev *Event) {
	if ev.Conn != nil && !e.caps.Has(CapConnInfo) {
		ev.Conn = nil
	}
	if ev.Counters != nil && !e.caps.Has(CapRateCounters) {
		ev.Counters = nil
	}
}

// OnRequestBody dispatches an opt-in request-body event and returns validated
// host-owned effects when the guest allows it.
func (e *Engine) OnRequestBody(ctx context.Context, connID uint64, flags Flags, ev Event) (EventResult, error) {
	return e.OnEventResult(ctx, connID, PhaseRequestBody, flags, ev)
}

// OnResponseHeaders dispatches an opt-in response-header event.
func (e *Engine) OnResponseHeaders(ctx context.Context, connID uint64, flags Flags, ev Event) (EventResult, error) {
	return e.OnEventResult(ctx, connID, PhaseResponseHeaders, flags, ev)
}

// OnResponseBody dispatches an opt-in response-body event and returns validated
// host-owned effects when the guest allows it.
func (e *Engine) OnResponseBody(ctx context.Context, connID uint64, flags Flags, ev Event) (EventResult, error) {
	return e.OnEventResult(ctx, connID, PhaseResponseBody, flags, ev)
}
