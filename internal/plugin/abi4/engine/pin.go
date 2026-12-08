package engine

import (
	"context"
	"errors"
	"sync"
)

// Pinned is one guest instance reserved for a single owner. Calls are
// serialized because a Wasm instance is not reentrant; Close destroys the
// instance instead of returning it to the pool, so guest memory cannot carry
// state into another connection.
type Pinned struct {
	e      *Engine
	mu     sync.Mutex
	inst   *instance
	closed bool
}

var _ PinnedEngine = (*Pinned)(nil)

// Pin reserves one instance from the engine's concurrency budget. It blocks
// while every instance is in use and fails when ctx ends first. The caller
// must Close the result.
func (e *Engine) Pin(ctx context.Context) (PinnedEngine, error) {
	if e == nil {
		return nil, errors.New("abi4: nil engine")
	}
	inst, err := e.borrow(ctx)
	if err != nil {
		return nil, err
	}
	return &Pinned{e: e, inst: inst}, nil
}

// Plan returns the immutable inspection plan.
func (p *Pinned) Plan() Plan {
	if p == nil || p.e == nil {
		return 0
	}
	return p.e.Plan()
}

// Caps returns the guest capability bits.
func (p *Pinned) Caps() Caps {
	if p == nil || p.e == nil {
		return 0
	}
	return p.e.Caps()
}

// OnEventResult dispatches one event on the reserved instance. A call that
// leaves the instance unusable closes it; every later call is refused.
func (p *Pinned) OnEventResult(ctx context.Context, connID uint64, phase Phase, flags Flags, ev Event) (EventResult, error) {
	if p == nil || p.e == nil {
		return EventResult{Verdict: VerdictDeny}, errors.New("abi4: nil pinned engine")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.inst == nil {
		return EventResult{Verdict: VerdictDeny}, errors.New("abi4: pinned instance is closed")
	}
	if err := p.e.validateEvent(ctx, phase, flags, ev); err != nil {
		return EventResult{Verdict: VerdictDeny}, err
	}
	result, keep, err := p.e.invoke(ctx, p.inst, connID, phase, flags, ev)
	if !keep {
		p.e.discard(p.inst)
		p.inst = nil
		p.closed = true
	}
	return result, err
}

// Close destroys the reserved instance. It is safe to call twice and waits
// for an in-flight event to finish.
func (p *Pinned) Close() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inst == nil {
		return nil
	}
	p.e.discard(p.inst)
	p.inst = nil
	p.closed = true
	return nil
}
