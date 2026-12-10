package budget

import (
	"context"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wasmgate/internal/observe"
	abi4 "wasmgate/internal/plugin/abi4/engine"
)

func TestConnBudgetConcurrentCharge(t *testing.T) {
	b := NewConnBudget(time.Second)
	const workers = 8
	const rounds = 1000
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < rounds; j++ {
				b.Charge(time.Microsecond)
			}
		}()
	}
	wg.Wait()
	if got, want := b.Used(), time.Duration(workers*rounds)*time.Microsecond; got != want {
		t.Fatalf("used = %s, want %s", got, want)
	}
	if b.Exhausted() {
		t.Fatal("budget exhausted before reaching its limit")
	}
	b.Charge(time.Second)
	if !b.Exhausted() {
		t.Fatal("budget not exhausted after exceeding its limit")
	}
}

func TestConnBudgetDisabled(t *testing.T) {
	b := NewConnBudget(0)
	b.Charge(time.Hour)
	if b.Exhausted() {
		t.Fatal("disabled budget reported exhausted")
	}
	var nilBudget *ConnBudget
	nilBudget.Charge(time.Hour)
	if nilBudget.Exhausted() {
		t.Fatal("nil budget reported exhausted")
	}
}

// TestListenerTokenBucket covers acceptance A8: at one instant exactly burst
// admissions are available, and after an elapsed interval exactly
// rate*elapsed more. The clock is injected.
func TestListenerTokenBucket(t *testing.T) {
	l := NewListener(10*time.Millisecond, 5*time.Millisecond)
	now := time.Unix(1000, 0)

	for i := 0; i < 5; i++ {
		if !l.Allow(now) {
			t.Fatalf("admission %d denied inside the burst", i+1)
		}
		l.Charge(now, time.Millisecond)
	}
	if l.Allow(now) {
		t.Fatal("admission accepted after the burst was spent")
	}

	// 100 ms at 10 ms/s refills exactly 1 ms, enough for one 1 ms call.
	now = now.Add(100 * time.Millisecond)
	if !l.Allow(now) {
		t.Fatal("refilled token was not admitted")
	}
	l.Charge(now, time.Millisecond)
	if l.Allow(now) {
		t.Fatal("more than the refilled amount was admitted")
	}

	// A long idle interval fills the bucket only up to burst.
	now = now.Add(time.Hour)
	for i := 0; i < 5; i++ {
		if !l.Allow(now) {
			t.Fatalf("admission %d denied after a full refill", i+1)
		}
		l.Charge(now, time.Millisecond)
	}
	if l.Allow(now) {
		t.Fatal("bucket exceeded the burst capacity")
	}
}

func TestListenerDisabledAndUpdate(t *testing.T) {
	l := NewListener(0, 0)
	if !l.Allow(time.Now()) {
		t.Fatal("disabled listener denied")
	}
	l.Update(10*time.Millisecond, 2*time.Millisecond)
	now := time.Unix(1000, 0)
	if !l.Allow(now) {
		t.Fatal("updated listener denied the initial burst")
	}
	l.Charge(now, 2*time.Millisecond)
	if l.Allow(now) {
		t.Fatal("updated listener admitted past its burst")
	}
	l.Update(0, 0)
	if !l.Allow(now) {
		t.Fatal("listener stayed limited after being disabled")
	}
}

// TestEngineGatesOnEvent proves I1.1/A7: an exhausted connection budget
// refuses the next event without a guest call, and the denial is counted.
func TestEngineGatesOnEvent(t *testing.T) {
	eng := loadStreamGuard(t)
	defer eng.Release()

	metrics := observe.NewMetrics()
	b := NewConnBudget(time.Nanosecond)
	b.Charge(time.Second) // simulate a guest that already spent the budget
	e := &Engine{Engine: eng, Budget: b, Metrics: metrics, Listener: "edge"}

	result, err := e.OnEventResult(context.Background(), 1, abi4.PhaseOpaqueStream,
		abi4.FlagFirst|abi4.FlagClientToServer, abi4.Event{Block: []byte("hello")})
	if err != nil {
		t.Fatalf("exhausted budget returned error %v, want a plain deny", err)
	}
	if result.Verdict != abi4.VerdictDeny {
		t.Fatalf("exhausted verdict = %d, want deny", result.Verdict)
	}
	if got := metrics.Snapshot().BudgetDenied["edge"]; got != 1 {
		t.Fatalf("budget denied metric = %d, want 1", got)
	}
	// The guest was never called, so no verdict was counted.
	if got := metrics.Snapshot().PluginEventAllow; got != 0 {
		t.Fatalf("guest allow count = %d, want 0", got)
	}

	fresh := &Engine{Engine: eng, Budget: NewConnBudget(time.Second), Metrics: metrics, Listener: "edge"}
	if verdict, err := fresh.OnEvent(context.Background(), 1, abi4.PhaseOpaqueStream,
		abi4.FlagFirst|abi4.FlagClientToServer, abi4.Event{Block: []byte("hello")}); err != nil || verdict != abi4.VerdictAllow {
		t.Fatalf("fresh budget event = (%v, %v), want allow", verdict, err)
	}
	if got := metrics.Snapshot().PluginEventAllow; got != 1 {
		t.Fatalf("guest allow count = %d, want 1", got)
	}
}

// TestEngineGatesPreDialMeta covers the entry points that carry pre-dial
// metadata. The embedded adapters call the inner engine directly, so a missing
// override would let once mode and header inspection spend guest time outside
// both budgets.
func TestEngineGatesPreDialMeta(t *testing.T) {
	ctx := context.Background()

	opaque := loadStreamGuard(t)
	defer opaque.Release()
	metrics := observe.NewMetrics()
	spent := NewConnBudget(time.Nanosecond)
	spent.Charge(time.Second)
	e := &Engine{Engine: opaque, Budget: spent, Metrics: metrics, Listener: "edge"}

	verdict, err := e.OnOpaqueFirstMeta(ctx, 1, []byte("hello"), abi4.PreDialMeta{})
	if err != nil {
		t.Fatalf("exhausted budget returned error %v, want a plain deny", err)
	}
	if verdict != abi4.VerdictDeny {
		t.Fatalf("OnOpaqueFirstMeta verdict = %d, want deny", verdict)
	}
	if got := metrics.Snapshot().BudgetDenied["edge"]; got != 1 {
		t.Fatalf("budget denied metric = %d, want 1", got)
	}

	headers := loadExample(t, "http_guard", abi4.InspectRequestHeaders)
	defer headers.Release()
	he := &Engine{Engine: headers, Budget: spent, Metrics: metrics, Listener: "edge"}
	head := []byte("GET / HTTP/1.1\r\nHost: example.test\r\n\r\n")
	if v, err := he.OnRequestHeadersMeta(ctx, 1, head, abi4.PreDialMeta{}); err != nil || v != abi4.VerdictDeny {
		t.Fatalf("OnRequestHeadersMeta = (%v, %v), want deny", v, err)
	}
	if got := metrics.Snapshot().BudgetDenied["edge"]; got != 2 {
		t.Fatalf("budget denied metric = %d, want 2", got)
	}

	fresh := &Engine{Engine: opaque, Budget: NewConnBudget(time.Second), Metrics: metrics, Listener: "edge"}
	if v, err := fresh.OnOpaqueFirstMeta(ctx, 2, []byte("hello"), abi4.PreDialMeta{}); err != nil || v != abi4.VerdictAllow {
		t.Fatalf("fresh OnOpaqueFirstMeta = (%v, %v), want allow", v, err)
	}
}

// TestEnginePinnedBudget covers the pinned state model: a reserved instance
// goes through the same gate as pooled calls and cannot escape the budget.
func TestEnginePinnedBudget(t *testing.T) {
	eng := loadStreamGuard(t)
	defer eng.Release()

	metrics := observe.NewMetrics()
	b := NewConnBudget(time.Second)
	e := &Engine{Engine: eng, Budget: b, Metrics: metrics, Listener: "edge"}
	pinned, err := e.Pin(context.Background())
	if err != nil {
		t.Fatalf("Pin: %v", err)
	}
	defer pinned.Close()

	flags := abi4.FlagFirst | abi4.FlagClientToServer
	event := abi4.Event{Block: []byte("hello")}
	if result, err := pinned.OnEventResult(context.Background(), 1, abi4.PhaseOpaqueStream, flags, event); err != nil || result.Verdict != abi4.VerdictAllow {
		t.Fatalf("pinned event = (%+v, %v), want allow", result, err)
	}
	if got := metrics.Snapshot().PluginEventAllow; got != 1 {
		t.Fatalf("guest allow count = %d, want 1", got)
	}

	b.Charge(time.Second)
	result, err := pinned.OnEventResult(context.Background(), 1, abi4.PhaseOpaqueStream, flags, event)
	if err != nil || result.Verdict != abi4.VerdictDeny {
		t.Fatalf("exhausted pinned event = (%+v, %v), want a plain deny", result, err)
	}
	if got := metrics.Snapshot().BudgetDenied["edge"]; got != 1 {
		t.Fatalf("budget denied metric = %d, want 1", got)
	}
}

// TestEngineOvershootAtMostOneCall covers A7 from the other side: the call
// that crosses the limit is allowed to finish (overshoot one call), and the
// next call is refused without reaching the guest.
func TestEngineOvershootAtMostOneCall(t *testing.T) {
	eng := loadStreamGuard(t)
	defer eng.Release()

	metrics := observe.NewMetrics()
	b := NewConnBudget(2 * time.Millisecond)
	b.Charge(time.Millisecond)
	e := &Engine{Engine: eng, Budget: b, Metrics: metrics, Listener: "edge"}
	ctx := context.Background()
	event := abi4.Event{Block: []byte("hello")}
	flags := abi4.FlagFirst | abi4.FlagClientToServer

	if verdict, err := e.OnEvent(ctx, 1, abi4.PhaseOpaqueStream, flags, event); err != nil || verdict != abi4.VerdictAllow {
		t.Fatalf("call below the limit = (%v, %v), want allow", verdict, err)
	}
	b.Charge(time.Millisecond) // the call that crosses the limit
	if !b.Exhausted() {
		t.Fatal("budget not exhausted after crossing the limit")
	}
	if verdict, err := e.OnEvent(ctx, 1, abi4.PhaseOpaqueStream, flags, event); err != nil || verdict != abi4.VerdictDeny {
		t.Fatalf("call after the limit = (%v, %v), want deny", verdict, err)
	}
	if got := metrics.Snapshot().PluginEventAllow; got != 1 {
		t.Fatalf("guest allow count = %d, want 1 (the overshoot call only)", got)
	}
	if got := metrics.Snapshot().BudgetDenied["edge"]; got != 1 {
		t.Fatalf("budget denied = %d, want 1", got)
	}
}

// TestEngineNeverGatesLifecycle proves I1.7: on_accept and on_close still run
// when the connection budget is already exhausted, and on_close is charged but
// not refused.
func TestEngineNeverGatesLifecycle(t *testing.T) {
	eng := loadIPGuard(t)
	defer eng.Release()

	metrics := observe.NewMetrics()
	b := NewConnBudget(time.Nanosecond)
	b.Charge(time.Second)
	e := &Engine{Engine: eng, Budget: b, Metrics: metrics, Listener: "edge"}
	ctx := context.Background()

	if verdict, _, err := e.OnAccept(ctx, net.IPv4(127, 0, 0, 1), 1234); err != nil || verdict != abi4.VerdictAllow {
		t.Fatalf("on_accept with exhausted budget = (%v, %v), want allow", verdict, err)
	}
	if _, err := e.OnCloseConn(ctx, 1, net.IPv4(127, 0, 0, 1), 10, 20); err != nil {
		t.Fatalf("on_close with exhausted budget: %v", err)
	}
	s := metrics.Snapshot()
	if s.PluginAcceptAllow != 1 || s.PluginCloseOK != 1 {
		t.Fatalf("lifecycle counters = accept allow %d, close ok %d", s.PluginAcceptAllow, s.PluginCloseOK)
	}
	if s.BudgetDenied["edge"] != 0 {
		t.Fatalf("budget denied = %d, want 0", s.BudgetDenied["edge"])
	}
}

func TestEngineListenerBudgetGatesEvent(t *testing.T) {
	eng := loadStreamGuard(t)
	defer eng.Release()

	now := time.Unix(1000, 0)
	listen := NewListener(10*time.Millisecond, time.Millisecond)
	listen.Charge(now, time.Millisecond) // spend the initial burst
	metrics := observe.NewMetrics()
	e := &Engine{
		Engine: eng, Budget: NewConnBudget(time.Hour), Listen: listen,
		Metrics: metrics, Listener: "edge", Now: func() time.Time { return now },
	}
	if verdict, err := e.OnEventResult(context.Background(), 1, abi4.PhaseOpaqueStream,
		abi4.FlagFirst|abi4.FlagClientToServer, abi4.Event{Block: []byte("hello")}); err != nil || verdict.Verdict != abi4.VerdictDeny {
		t.Fatalf("listener-exhausted event = (%v, %v), want a plain deny", verdict.Verdict, err)
	}
	if got := metrics.Snapshot().BudgetDenied["edge"]; got != 1 {
		t.Fatalf("budget denied metric = %d, want 1", got)
	}
}

func loadStreamGuard(t *testing.T) *abi4.Engine {
	t.Helper()
	return loadExample(t, "stream_guard", abi4.InspectOpaqueStream)
}

func loadIPGuard(t *testing.T) *abi4.Engine {
	t.Helper()
	return loadExample(t, "ipguard", abi4.InspectLifecycle)
}

func loadExample(t *testing.T, name string, plan abi4.Plan) *abi4.Engine {
	t.Helper()
	path := filepath.Join("..", "..", "..", "plugins", "rust", "examples", name, name+".wasm")
	eng, err := abi4.LoadFile(context.Background(), path, abi4.Options{Plan: plan, Timeout: time.Second})
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return eng
}
