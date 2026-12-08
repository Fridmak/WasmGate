package httpinspect

import (
	"context"
	"errors"
	"fmt"
	"io"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
	"wasmgate/internal/proxy/relay"
)

// accept checks the whole read before forwarding any of it. It never clips
// a read that crosses the declared boundary. A short transport delivers a
// terminal truncation notification but neither its bytes nor its OUT effects.
func (b *bodyFlow) accept(ctx context.Context, data []byte, readErr error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	maxUnit := relay.IdleBufferSize
	if b.replace {
		maxUnit = httpMutationChunk
	}
	c, err := framer.NewCursor(data, b.left, b.started, readErr, framer.Limits{MaxUnit: maxUnit})
	if err != nil {
		return err
	}
	if b.engine == nil {
		// No plugin observes this direction, but the declared length must
		// still advance exactly as a forwarded read would.
		for {
			if _, err := c.Next(); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return err
			}
		}
		b.left = c.Remaining()
	} else {
		for {
			u, err := c.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			if err := b.inspect(ctx, u); err != nil {
				return err
			}
			if u.Flags&abi4.FlagTruncated == 0 {
				b.left, b.started = c.Remaining(), c.Started()
			}
		}
	}
	if c.Truncated() {
		if errors.Is(readErr, io.EOF) {
			readErr = io.ErrUnexpectedEOF
		}
		return fmt.Errorf("%w: incomplete body: %w", errBodyFraming, readErr)
	}
	return nil
}

func (b *bodyFlow) inspect(ctx context.Context, u framer.Unit) error {
	r, err := b.engine.OnEventResult(ctx, b.connID, b.phase, u.Flags, abi4.Event{Block: u.Payload, State: b.state.Bytes()})
	if err != nil {
		b.metrics.PluginDiscard()
		return err
	}
	if r.Verdict != abi4.VerdictAllow {
		return errPluginDenied
	}
	if u.Flags&abi4.FlagTruncated != 0 {
		return nil
	}
	if r.MutationPresent {
		if !b.replace {
			return errBodyMutationPolicy
		}
		if len(r.Mutation) != len(u.Payload) {
			return errBodyMutation
		}
	}
	if r.StatePresent {
		if err := b.state.Commit(r.State); err != nil {
			return err
		}
	}
	if r.MutationPresent {
		copy(u.Payload, r.Mutation)
	}
	return nil
}
