package session

import (
	"context"

	abi4 "wasmgate/internal/plugin/abi4/engine"
)

// dispatchBodyUnit sends one body unit to the guest and refuses anything but an
// allow verdict. It is the single dispatch point shared by the streaming
// adapters and the one-exchange compatibility path, so the verdict rule and the
// discard metric cannot drift between the two modes.
//
// Truncated units are dispatched as well: the guest sees the bytes it was
// given, but the caller must not apply effects from them.
func (s *Session) dispatchBodyUnit(ctx context.Context, dir direction, payload []byte, flags abi4.Flags) (abi4.EventResult, error) {
	result, err := s.call.OnEventResult(ctx, s.connID, phaseFor(dir), flags, abi4.Event{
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

// checkBodyMutation validates a replacement before anything is applied. Both
// body modes use it, so the policy and length rules have one definition.
func (s *Session) checkBodyMutation(payloadLen int, result abi4.EventResult) error {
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

// commitBodyState applies the state returned with an allowed body unit. Callers
// decide whether effects may be applied at all; a truncated unit must not.
func (s *Session) commitBodyState(dir direction, result abi4.EventResult) error {
	if !result.StatePresent {
		return nil
	}
	return s.states.commit(dir, result.State)
}
