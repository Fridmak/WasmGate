package session

import (
	"errors"

	abi4 "wasmgate/internal/plugin/abi4/engine"
)

// direction indexes the two independent state slots of a connection.
type direction uint8

const (
	dirRequest direction = iota
	dirResponse
	numDirections
)

// stateWithMutation bounds the state slot when a same-length replacement also
// has to fit the default OUT window. The constant mirrors the one-exchange
// headers path: a mutating event carries the replacement and the returned state
// together.
const stateWithMutation = abi4.DefaultOutCap - 2048 - 64

// slotFactory allocates one state slot. It is a variable so the isolation test
// can install a deliberately broken allocator and prove the assertion detects
// a slot shared across connections (acceptance A18b). Production code never
// replaces it.
var slotFactory = abi4.NewStateSlot

// states owns the plugin state of one connection.
//
// In the envelope model every direction has a host-owned slot whose contents
// travel in the state section, and the guest instance returns to the pool after
// every call. In the pinned model the guest owns its memory and the host keeps
// no slot; the connection holds one instance instead.
type states struct {
	scope StateScope
	model StateModel
	slots [numDirections]*abi4.StateSlot
}

// newStates allocates the state storage allowed by the guest capabilities. A
// guest without both state capabilities gets no slots: passing nil state keeps
// the engine's capability gate authoritative.
func newStates(eng Engine, o Options) (*states, error) {
	s := &states{scope: o.StateScope, model: o.StateModel}
	if o.StateModel == StatePinned || !eng.Caps().Has(abi4.CapStateIn|abi4.CapStateOut) {
		return s, nil
	}
	capacity := abi4.DefaultOutCap
	if o.Mutation == MutationReplace {
		capacity = stateWithMutation
	}
	for dir := range s.slots {
		slot, err := slotFactory(capacity)
		if err != nil {
			return nil, err
		}
		s.slots[dir] = slot
	}
	return s, nil
}

// begin starts a new head of dir. Message scope resets the direction's slot so
// no state crosses a message boundary; connection scope keeps it.
func (s *states) begin(dir direction) {
	if s == nil || s.model == StatePinned || s.scope != ScopeMessage {
		return
	}
	s.slots[dir].Reset()
}

// bytes returns the current state view of dir for the IN section. Nil means
// the guest sees no state section.
func (s *states) bytes(dir direction) []byte {
	if s == nil {
		return nil
	}
	return s.slots[dir].Bytes()
}

// commit stores state returned by an allowed event. A guest without slots that
// nevertheless emits state is refused: the kernel cannot honour its contract.
func (s *states) commit(dir direction, next []byte) error {
	if s == nil || s.slots[dir] == nil {
		return errors.New("proxy: state output without a state slot")
	}
	return s.slots[dir].Commit(next)
}

// reset drops every slot at connection end so no state survives a reused
// session object. The slots are per connection and never shared; this is a
// defence against a caller retaining the session, not a correctness gate.
func (s *states) reset() {
	if s == nil {
		return
	}
	for _, slot := range s.slots {
		slot.Reset()
	}
}
