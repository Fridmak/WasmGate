// Package budget bounds the guest execution time of plugin hooks.
//
// Two independent limits are enforced:
//
//   - ConnBudget bounds the total guest time charged to one connection.
//   - Listener bounds the guest time charged to one listener with a token
//     bucket refilled at a configured rate.
//
// The Engine decorator gates on_event calls on both limits. Lifecycle hooks
// (on_accept and on_close) always run and are only charged, never gated.
package budget

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"sync/atomic"
	"time"

	"wasmgate/internal/observe"
	abi4 "wasmgate/internal/plugin/abi4/engine"
)

// ConnBudget tracks the guest execution time charged to one connection.
//
// Charge is safe for concurrent use: in stream mode the two copy goroutines
// may call the guest at the same time. Exhausted is a pre-call check, so a call
// that was already in flight when the limit was crossed still completes; the
// overshoot is at most one event per concurrent caller.
type ConnBudget struct {
	limit int64 // nanoseconds; 0 disables the budget
	used  atomic.Int64
}

// NewConnBudget returns a per-connection budget with the given limit. A limit
// of zero or less disables the budget, which is reserved for tests and
// programmatic configurations; production validation requires a positive
// value for every plugin listener.
func NewConnBudget(limit time.Duration) *ConnBudget {
	b := &ConnBudget{}
	if limit > 0 {
		b.limit = int64(limit)
	}
	return b
}

// Exhausted reports whether the charged guest time reached the limit. A nil
// budget or a disabled budget is never exhausted.
func (b *ConnBudget) Exhausted() bool {
	return b != nil && b.limit > 0 && b.used.Load() >= b.limit
}

// Charge adds d to the charged guest time. Non-positive durations are ignored.
func (b *ConnBudget) Charge(d time.Duration) {
	if b == nil || d <= 0 {
		return
	}
	b.used.Add(int64(d))
}

// Used returns the guest time charged so far. It is intended for tests and
// diagnostics, not for control flow.
func (b *ConnBudget) Used() time.Duration {
	if b == nil {
		return 0
	}
	return time.Duration(b.used.Load())
}

type listenerConfig struct {
	rate  int64 // nanoseconds of guest time per second
	burst int64 // bucket capacity in nanoseconds
}

func newListenerConfig(perSecond, burst time.Duration) *listenerConfig {
	if perSecond <= 0 || burst <= 0 {
		return &listenerConfig{}
	}
	return &listenerConfig{rate: int64(perSecond), burst: int64(burst)}
}

// Listener is a token bucket that bounds guest execution time per listener.
// Tokens are nanoseconds of guest time: the bucket is refilled at perSecond
// and holds at most burst.
//
// All methods are safe for concurrent use. Allow and Charge use the injected
// time only for refill accounting; they do not sleep or block.
type Listener struct {
	cfg    atomic.Pointer[listenerConfig]
	tokens atomic.Int64
	last   atomic.Int64 // UnixNano of the last refill; 0 means "not started"
}

// NewListener returns a listener budget refilled at perSecond with a capacity
// of burst. A non-positive rate or burst disables the budget. The bucket
// starts full, so the first burst worth of guest time is admitted before any
// refill.
func NewListener(perSecond, burst time.Duration) *Listener {
	l := &Listener{}
	cfg := newListenerConfig(perSecond, burst)
	l.cfg.Store(cfg)
	l.tokens.Store(cfg.burst)
	return l
}

// Update changes the refill rate and capacity in place. State accumulated in
// the bucket is kept and clamped to the new capacity; an increased rate also
// applies to the interval since the last refill, so a reload may hand out up
// to one full bucket of back-dated credit. A disabled configuration stops all
// accounting. It is called on the cold reload path and may race with in-flight
// Allow and Charge calls.
func (l *Listener) Update(perSecond, burst time.Duration) {
	if l == nil {
		return
	}
	old := l.cfg.Load()
	cfg := newListenerConfig(perSecond, burst)
	l.cfg.Store(cfg)
	if cfg.burst == 0 {
		l.tokens.Store(0)
		return
	}
	if old == nil || old.burst == 0 {
		// The budget was disabled: start a full bucket so the first reload
		// does not depend on a refill interval.
		l.tokens.Store(cfg.burst)
		return
	}
	for {
		tokens := l.tokens.Load()
		if tokens <= cfg.burst {
			return
		}
		if l.tokens.CompareAndSwap(tokens, cfg.burst) {
			return
		}
	}
}

func (l *Listener) enabled() (*listenerConfig, bool) {
	if l == nil {
		return nil, false
	}
	cfg := l.cfg.Load()
	if cfg == nil || cfg.rate <= 0 || cfg.burst <= 0 {
		return nil, false
	}
	return cfg, true
}

// refill credits the bucket for the time elapsed since the last update. The
// CAS on last makes the elapsed interval belong to exactly one goroutine, so
// concurrent callers cannot credit the same interval twice.
func (l *Listener) refill(cfg *listenerConfig, nowNano int64) {
	for {
		last := l.last.Load()
		if last == 0 {
			if l.last.CompareAndSwap(0, nowNano) {
				return
			}
			continue
		}
		if nowNano <= last {
			return
		}
		if !l.last.CompareAndSwap(last, nowNano) {
			continue
		}
		delta := nowNano - last
		var add int64
		if delta > math.MaxInt64/cfg.rate {
			add = cfg.burst
		} else {
			add = delta * cfg.rate / int64(time.Second)
		}
		if add <= 0 {
			return
		}
		for {
			tokens := l.tokens.Load()
			next := tokens + add
			if next > cfg.burst {
				next = cfg.burst
			}
			if l.tokens.CompareAndSwap(tokens, next) {
				return
			}
		}
	}
}

// Allow reports whether the listener budget has a positive token balance at
// now. It does not consume tokens: Charge debits the measured guest time after
// the call, so concurrent calls can all pass before their charges land. An
// unlimited or nil listener always allows.
func (l *Listener) Allow(now time.Time) bool {
	cfg, ok := l.enabled()
	if !ok {
		return true
	}
	l.refill(cfg, now.UnixNano())
	return l.tokens.Load() > 0
}

// Charge debits d from the listener budget at now. The balance is clamped at
// zero, so concurrent charges cannot make it negative. Non-positive durations
// and unlimited listeners are no-ops.
func (l *Listener) Charge(now time.Time, d time.Duration) {
	cfg, ok := l.enabled()
	if !ok || d <= 0 {
		return
	}
	l.refill(cfg, now.UnixNano())
	for {
		tokens := l.tokens.Load()
		if tokens == 0 {
			return
		}
		next := tokens - int64(d)
		if next < 0 {
			next = 0
		}
		if l.tokens.CompareAndSwap(tokens, next) {
			return
		}
	}
}

// Engine decorates an abi4.Engine with the connection and listener budgets.
// It exposes the abi4.Engine method set (Plan, Caps, Retain, Release, and the
// typed event entry points), so it satisfies the Plan/Caps/OnEventResult
// engine shape used by the HTTP session.
//
// Every on_event entry point is overridden, not merely the embedded
// OnEventResult: the embedded adapter methods call the inner engine directly
// and would bypass the gate.
type Engine struct {
	*abi4.Engine
	// Budget is the per-connection budget; nil means unlimited.
	Budget *ConnBudget
	// Listen is the per-listener budget; nil means unlimited.
	Listen *Listener
	// Metrics receives budget denials and per-phase verdict counters; nil
	// disables the counters.
	Metrics *observe.Metrics
	// Listener is the configured listener name used as the budget-denied
	// metric label. It is never guest-supplied.
	Listener string
	// Now is the clock used for listener refill accounting. Nil selects
	// time.Now. Tests inject a fake clock through this field.
	Now func() time.Time
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Plan returns the inspection plan of the decorated engine.
func (e *Engine) Plan() abi4.Plan {
	if e == nil || e.Engine == nil {
		return 0
	}
	return e.Engine.Plan()
}

// Caps returns the capability bits of the decorated engine.
func (e *Engine) Caps() abi4.Caps {
	if e == nil || e.Engine == nil {
		return 0
	}
	return e.Engine.Caps()
}

func (e *Engine) denyBudget() (abi4.EventResult, error) {
	e.Metrics.BudgetDenied(e.Listener)
	return abi4.EventResult{Verdict: abi4.VerdictDeny}, nil
}

// OnEventResult gates the call on the per-connection budget and then the
// listener bucket, invokes the guest, and charges only the measured guest
// span. A denied call does not reach the guest and returns a deny verdict with
// a nil error, so callers apply the normal fail-closed path and do not count a
// discarded instance.
func (e *Engine) OnEventResult(ctx context.Context, connID uint64, phase abi4.Phase, flags abi4.Flags, ev abi4.Event) (abi4.EventResult, error) {
	if e == nil || e.Engine == nil {
		return abi4.EventResult{Verdict: abi4.VerdictAllow}, nil
	}
	if e.Budget != nil && e.Budget.Exhausted() {
		return e.denyBudget()
	}
	now := e.now()
	if e.Listen != nil && !e.Listen.Allow(now) {
		return e.denyBudget()
	}
	result, err := e.Engine.OnEventResult(ctx, connID, phase, flags, ev)
	e.Budget.Charge(result.Elapsed)
	if e.Listen != nil {
		e.Listen.Charge(e.now(), result.Elapsed)
	}
	e.Metrics.PluginEventVerdict(classify(result.Verdict, err))
	return result, err
}

// OnEvent is the read-only event entry point. It rejects effects, matching
// abi4.Engine.OnEvent.
func (e *Engine) OnEvent(ctx context.Context, connID uint64, phase abi4.Phase, flags abi4.Flags, ev abi4.Event) (abi4.Verdict, error) {
	result, err := e.OnEventResult(ctx, connID, phase, flags, ev)
	if err == nil && (result.MutationPresent || result.StatePresent) {
		return abi4.VerdictDeny, errors.New("abi4: effects are not enabled for this event")
	}
	return result.Verdict, err
}

// Pinned is a budget-decorated pinned instance. Every event goes through the
// same per-connection and per-listener gate as the pooled engine, so a pinned
// connection cannot escape the budget that bounds every other connection.
type Pinned struct {
	inner abi4.PinnedEngine
	owner *Engine
}

var _ abi4.PinnedEngine = (*Pinned)(nil)

// Pin reserves a pinned guest instance and returns it behind the budget gate.
// The caller must Close the result; Close destroys the underlying instance.
func (e *Engine) Pin(ctx context.Context) (abi4.PinnedEngine, error) {
	if e == nil || e.Engine == nil {
		return nil, errors.New("budget: nil engine")
	}
	inner, err := e.Engine.Pin(ctx)
	if err != nil {
		return nil, err
	}
	return &Pinned{inner: inner, owner: e}, nil
}

// Plan returns the decorated engine's inspection plan.
func (p *Pinned) Plan() abi4.Plan { return p.owner.Plan() }

// Caps returns the decorated engine's guest capabilities.
func (p *Pinned) Caps() abi4.Caps { return p.owner.Caps() }

// OnEventResult gates the call on both budgets, invokes the pinned guest and
// charges only the measured guest span.
func (p *Pinned) OnEventResult(ctx context.Context, connID uint64, phase abi4.Phase, flags abi4.Flags, ev abi4.Event) (abi4.EventResult, error) {
	e := p.owner
	if e.Budget != nil && e.Budget.Exhausted() {
		return e.denyBudget()
	}
	now := e.now()
	if e.Listen != nil && !e.Listen.Allow(now) {
		return e.denyBudget()
	}
	result, err := p.inner.OnEventResult(ctx, connID, phase, flags, ev)
	e.Budget.Charge(result.Elapsed)
	if e.Listen != nil {
		e.Listen.Charge(e.now(), result.Elapsed)
	}
	e.Metrics.PluginEventVerdict(classify(result.Verdict, err))
	return result, err
}

// Close destroys the pinned instance. It is safe to call twice.
func (p *Pinned) Close() error { return p.inner.Close() }

// OnOpaqueFirst dispatches the pre-dial first client-to-server chunk.
func (e *Engine) OnOpaqueFirst(ctx context.Context, connID uint64, chunk []byte) (abi4.Verdict, error) {
	return e.OnOpaqueFirstMeta(ctx, connID, chunk, abi4.PreDialMeta{})
}

// OnOpaqueFirstMeta is OnOpaqueFirst with pre-dial metadata. The embedded
// adapter would call OnEvent on the inner engine and bypass the gate, so the
// decorator builds the event itself.
func (e *Engine) OnOpaqueFirstMeta(ctx context.Context, connID uint64, chunk []byte, meta abi4.PreDialMeta) (abi4.Verdict, error) {
	return e.OnEvent(ctx, connID, abi4.PhaseOpaqueStream, abi4.FlagFirst|abi4.FlagClientToServer, abi4.Event{
		Block: meta.Block(chunk), Conn: meta.Conn, Counters: meta.Counters,
	})
}

// OnRequestHeaders dispatches a complete request head through the gate.
func (e *Engine) OnRequestHeaders(ctx context.Context, connID uint64, block []byte) (abi4.Verdict, error) {
	return e.OnRequestHeadersMeta(ctx, connID, block, abi4.PreDialMeta{})
}

// OnRequestHeadersMeta is OnRequestHeaders with pre-dial metadata. The head is
// indexed here from block alone, so trailing SNI and ALPN bytes cannot be
// mistaken for a body, and the event then goes through the ordinary gate.
func (e *Engine) OnRequestHeadersMeta(ctx context.Context, connID uint64, block []byte, meta abi4.PreDialMeta) (abi4.Verdict, error) {
	if e == nil || e.Engine == nil {
		return abi4.VerdictAllow, nil
	}
	var index [abi4.DefaultHeaderIndexCap]abi4.Ent
	ev, err := abi4.IndexRequestHead(block, meta, index[:])
	if err != nil {
		return abi4.VerdictDeny, err
	}
	return e.OnEvent(ctx, connID, abi4.PhaseRequestHeaders, abi4.FlagFirst|abi4.FlagLast, ev)
}

// OnOpaqueChunk dispatches one opaque chunk. dir 0 is client-to-server and
// dir 1 is server-to-client; any other value is denied without a guest call.
func (e *Engine) OnOpaqueChunk(ctx context.Context, connID uint64, dir int32, flags abi4.Flags, chunk []byte) (abi4.Verdict, error) {
	switch dir {
	case 0:
		flags |= abi4.FlagClientToServer
	case 1:
		flags |= abi4.FlagServerToClient
	default:
		return abi4.VerdictDeny, fmt.Errorf("abi4: invalid opaque direction %d", dir)
	}
	return e.OnEvent(ctx, connID, abi4.PhaseOpaqueStream, flags, abi4.Event{Block: chunk})
}

// OnStream dispatches a post-dial client-to-server opaque chunk.
func (e *Engine) OnStream(ctx context.Context, connID uint64, chunk []byte) (abi4.Verdict, error) {
	return e.OnOpaqueChunk(ctx, connID, 0, 0, chunk)
}

// OnRequestBody dispatches an opt-in request-body event through the gate.
func (e *Engine) OnRequestBody(ctx context.Context, connID uint64, flags abi4.Flags, ev abi4.Event) (abi4.EventResult, error) {
	return e.OnEventResult(ctx, connID, abi4.PhaseRequestBody, flags, ev)
}

// OnResponseHeaders dispatches an opt-in response-header event through the
// gate.
func (e *Engine) OnResponseHeaders(ctx context.Context, connID uint64, flags abi4.Flags, ev abi4.Event) (abi4.EventResult, error) {
	return e.OnEventResult(ctx, connID, abi4.PhaseResponseHeaders, flags, ev)
}

// OnResponseBody dispatches an opt-in response-body event through the gate.
func (e *Engine) OnResponseBody(ctx context.Context, connID uint64, flags abi4.Flags, ev abi4.Event) (abi4.EventResult, error) {
	return e.OnEventResult(ctx, connID, abi4.PhaseResponseBody, flags, ev)
}

// DispatchWithState sends the current state slot and commits returned state
// only on an allowing result. It mirrors abi4.Engine.DispatchWithState.
func (e *Engine) DispatchWithState(ctx context.Context, connID uint64, phase abi4.Phase, flags abi4.Flags, ev abi4.Event, slot *abi4.StateSlot) (abi4.EventResult, error) {
	if slot == nil {
		return e.OnEventResult(ctx, connID, phase, flags, ev)
	}
	ev.State = slot.Bytes()
	result, err := e.OnEventResult(ctx, connID, phase, flags, ev)
	if err != nil || result.Verdict != abi4.VerdictAllow {
		return result, err
	}
	if result.StatePresent {
		if err := slot.Commit(result.State); err != nil {
			return abi4.EventResult{Verdict: abi4.VerdictDeny}, err
		}
	}
	return result, nil
}

// OnAccept invokes on_accept and charges its guest span. The call is never
// gated by either budget.
func (e *Engine) OnAccept(ctx context.Context, ip net.IP, port int) (abi4.Verdict, time.Duration, error) {
	if e == nil || e.Engine == nil {
		return abi4.VerdictAllow, 0, nil
	}
	verdict, elapsed, err := e.Engine.OnAccept(ctx, ip, port)
	e.Budget.Charge(elapsed)
	if e.Listen != nil {
		e.Listen.Charge(e.now(), elapsed)
	}
	e.Metrics.PluginAcceptVerdict(classify(verdict, err))
	return verdict, elapsed, err
}

// OnCloseConn invokes on_close or on_close_ex and charges its guest span. The
// call is never gated, so it runs even for a connection whose budget is
// exhausted.
func (e *Engine) OnCloseConn(ctx context.Context, connID uint64, ip net.IP, rxBytes, txBytes int64) (time.Duration, error) {
	if e == nil || e.Engine == nil {
		return 0, nil
	}
	elapsed, err := e.Engine.OnCloseConn(ctx, connID, ip, rxBytes, txBytes)
	e.Budget.Charge(elapsed)
	if e.Listen != nil {
		e.Listen.Charge(e.now(), elapsed)
	}
	verdict := observe.PluginAllow
	if err != nil {
		verdict = observe.PluginError
	}
	e.Metrics.PluginCloseVerdict(verdict)
	return elapsed, err
}

func classify(v abi4.Verdict, err error) observe.PluginVerdict {
	if err != nil {
		return observe.PluginError
	}
	if v == abi4.VerdictDeny {
		return observe.PluginDeny
	}
	return observe.PluginAllow
}
