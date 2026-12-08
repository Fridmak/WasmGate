package session

import (
	"context"
	"errors"
	"fmt"
	"io"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
	"wasmgate/internal/proxy/relay"
)

// This file implements the one-exchange compatibility path of head_policy
// first with a body policy. It keeps the wire contract of data_mode headers:
// one transport read is inspected as a whole before any of its bytes are
// forwarded, a read that crosses the declared body length is refused, and the
// connection ends after the first final response. Bytes already read from the
// client before the dial are inspected before the dial, so a denied body never
// reaches the upstream.

// acceptFirstBody inspects one complete transport read against the body length
// still outstanding. It never clips a read at the declared boundary: a read
// that crosses it is a framing error and none of its bytes may be forwarded
// (I2b.2, the deny-on-extra-bytes rule of the headers path). When the body
// phase is not planned the read is still framed but no event is dispatched.
//
// data is inspected and, on replacement, modified in place. readErr is the
// transport error returned with the read, or nil. It returns the remaining
// length and whether a non-empty unit was already delivered.
func (s *Session) acceptFirstBody(ctx context.Context, dir direction, data []byte, remaining int64, started bool, readErr error) (int64, bool, error) {
	if err := ctx.Err(); err != nil {
		return remaining, started, err
	}
	maxUnit := relay.IdleBufferSize
	if s.o.Mutation == MutationReplace {
		maxUnit = mutationUnit
	}
	c, err := framer.NewCursor(data, remaining, started, readErr, framer.Limits{MaxUnit: maxUnit})
	if err != nil {
		return remaining, started, err
	}
	inspect := s.eng.Plan().Has(phaseFor(dir))
	for {
		u, err := c.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return remaining, started, err
		}
		if inspect {
			if err := s.inspectFirstUnit(ctx, dir, u); err != nil {
				return remaining, started, err
			}
		}
		if u.Flags&abi4.FlagTruncated == 0 {
			remaining, started = c.Remaining(), c.Started()
		}
	}
	if c.Truncated() {
		if errors.Is(readErr, io.EOF) {
			readErr = io.ErrUnexpectedEOF
		}
		return remaining, started, fmt.Errorf("%w: incomplete body: %w", framer.ErrFraming, readErr)
	}
	return remaining, started, nil
}

// inspectFirstUnit dispatches one body unit of the one-exchange path, refuses
// an unauthorized or length-changing replacement, commits state on allow and
// applies an allowed replacement in place.
func (s *Session) inspectFirstUnit(ctx context.Context, dir direction, u framer.Unit) error {
	r, err := s.call.OnEventResult(ctx, s.connID, phaseFor(dir), u.Flags, abi4.Event{
		Block: u.Payload, State: s.states.bytes(dir),
	})
	if err != nil {
		s.metrics.PluginDiscard()
		return err
	}
	if r.Verdict != abi4.VerdictAllow {
		return errDenied
	}
	if u.Flags&abi4.FlagTruncated != 0 {
		return nil
	}
	if r.MutationPresent {
		if s.o.Mutation != MutationReplace {
			return errMutationPolicy
		}
		if len(r.Mutation) != len(u.Payload) {
			return errMutationLength
		}
	}
	if r.StatePresent {
		if err := s.states.commit(dir, r.State); err != nil {
			return err
		}
	}
	if r.MutationPresent {
		copy(u.Payload, r.Mutation)
	}
	return nil
}

// relayFirstBody forwards one message body, one transport read at a time. A
// read is inspected before any of its bytes are written; a read crossing the
// declared end closes the connection with nothing forwarded. ex, when non-nil,
// tracks the request bytes still outstanding for an early final response.
func (s *Session) relayFirstBody(ctx context.Context, dir direction, ex *exchange, src io.Reader, left int64, started bool, dst io.Writer, buf []byte, total *int64, touch func()) error {
	for left > 0 {
		n, readErr := src.Read(buf)
		if n > 0 {
			touch()
		}
		var err error
		left, started, err = s.acceptFirstBody(ctx, dir, buf[:n], left, started, readErr)
		if err != nil {
			return err
		}
		if n > 0 {
			if err := writeAll(dst, buf[:n], total, touch); err != nil {
				return err
			}
			if ex != nil {
				ex.reqLeft.Add(-int64(n))
			}
		}
	}
	return nil
}
