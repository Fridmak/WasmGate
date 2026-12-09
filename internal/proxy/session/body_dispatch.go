package session

import (
	"context"
	"fmt"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
)

// dispatchBodyUnit sends one body unit to the guest and refuses anything but an
// allow verdict. It is the single dispatch point shared by the streaming
// adapters and the one-exchange compatibility path, so the verdict rule and the
// discard metric cannot drift between the two modes. phase is the body phase of
// the unit: request body, response body, or an SSE event.
//
// Truncated units are dispatched as well: the guest sees the bytes it was
// given, but the caller must not apply effects from them.
func (s *Session) dispatchBodyUnit(ctx context.Context, phase abi4.Phase, dir direction, payload []byte, flags abi4.Flags) (abi4.EventResult, error) {
	result, err := s.call.OnEventResult(ctx, s.connID, phase, flags, abi4.Event{
		Block: payload, State: s.states.bytes(dir),
	})
	if err != nil {
		s.metrics.PluginDiscard()
		return abi4.EventResult{}, err
	}
	if result.Verdict != abi4.VerdictAllow {
		return abi4.EventResult{}, errDenied
	}
	return result, nil
}

// checkBodyMutation validates a same-length replacement before anything is
// applied. Both framed paths use it, so the policy and length rules have one
// definition. A whole-body replacement is not a mutation and is refused here.
func (s *Session) checkBodyMutation(payloadLen int, result abi4.EventResult) error {
	if result.BodyReplacePresent || len(result.BodyReplace) != 0 {
		return errBodyReplacePolicy
	}
	if !result.MutationPresent {
		return nil
	}
	if s.o.Mutation != MutationReplace {
		return errMutationPolicy
	}
	if len(result.Mutation) != payloadLen {
		return errMutationLength
	}
	return nil
}

// checkBodyReplace validates a whole-body replacement against the buffered
// policy. The engine already refuses a guest without CapBodyReplace or without
// the plan bit; this is the message-size gate before anything is forwarded.
func (s *Session) checkBodyReplace(result abi4.EventResult) error {
	if result.MutationPresent || len(result.Mutation) != 0 {
		return errBufferedMutation
	}
	if !result.BodyReplacePresent {
		if len(result.BodyReplace) != 0 {
			return errBodyReplacePolicy
		}
		return nil
	}
	if int64(len(result.BodyReplace)) > s.o.MaxBufferedBody {
		return fmt.Errorf("%w: replacement %d exceeds max_buffered_body %d", framer.ErrTooLarge, len(result.BodyReplace), s.o.MaxBufferedBody)
	}
	return nil
}

// commitBodyState applies the state returned with an allowed body unit. Callers
// decide whether effects may be applied at all; a truncated unit must not.
func (s *Session) commitBodyState(dir direction, result abi4.EventResult) error {
	if !result.StatePresent {
		return nil
	}
	return s.states.commit(dir, result.State)
}
