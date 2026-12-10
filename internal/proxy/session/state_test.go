package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	abi4 "wasmgate/internal/plugin/abi4/engine"
)

// readRequests reads exactly n requests (head plus declared body) and returns
// their concatenation. It lets a test backend finish without waiting for a
// connection close that belongs to the session under test.
func readRequests(c net.Conn, n int) ([]byte, error) {
	var out []byte
	for i := 0; i < n; i++ {
		req, err := readOneRequest(c)
		if err != nil {
			return out, err
		}
		out = append(out, req...)
	}
	return out, nil
}

func responseWithBody(body string) string {
	return "HTTP/1.1 200 OK\r\nContent-Length: " + itoa(len(body)) + "\r\n\r\n" + body
}

func itoa(n int) string {
	var b [20]byte
	i := len(b)
	if n == 0 {
		return "0"
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestSessionStateScopes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		scope     StateScope
		wantHead2 string
		wantBody2 string
	}{
		{"message", ScopeMessage, "", ""},
		{"connection", ScopeConnection, "ab", "ab"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req1 := "POST /one HTTP/1.1\r\nHost: example.test\r\nContent-Length: 2\r\n\r\nab"
			req2 := "POST /two HTTP/1.1\r\nHost: example.test\r\nContent-Length: 2\r\n\r\ncd"
			resp := responseWithBody("ok")
			eng := &fakeEngine{
				plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody,
				caps: abi4.CapStateIn | abi4.CapStateOut,
			}
			var accumulated []byte
			eng.handle = func(c fakeCall) (abi4.EventResult, error) {
				if c.phase == abi4.PhaseRequestBody {
					accumulated = append(append([]byte(nil), c.state...), c.block...)
					return abi4.EventResult{Verdict: abi4.VerdictAllow, State: accumulated, StatePresent: true}, nil
				}
				return allowResult(), nil
			}
			h := newHarness(t, eng, Options{HeadPolicy: HeadEach, StateScope: tc.scope, Body: BodyRequest}, headOnly([]byte(req1)), []byte(req1+req2), nil)
			h.closeWrite(t)
			go func() {
				for i := 0; i < 2; i++ {
					if _, err := readOneRequest(h.backend); err != nil {
						return
					}
					if _, err := h.backend.Write([]byte(resp)); err != nil {
						return
					}
				}
			}()
			if _, err := io.ReadAll(h.client); err != nil {
				t.Fatalf("client read: %v", err)
			}
			if out := h.wait(t); out.err != nil {
				t.Fatalf("session error = %v", out.err)
			}
			var heads, bodies int
			for _, call := range eng.recorded() {
				switch call.phase {
				case abi4.PhaseRequestHeaders:
					heads++
					if heads == 2 && string(call.state) != tc.wantHead2 {
						t.Fatalf("second head state = %q, want %q", call.state, tc.wantHead2)
					}
				case abi4.PhaseRequestBody:
					bodies++
					if bodies == 2 && string(call.state) != tc.wantBody2 {
						t.Fatalf("second body state = %q, want %q", call.state, tc.wantBody2)
					}
				case abi4.PhaseResponseHeaders, abi4.PhaseResponseBody,
					abi4.PhaseOpaqueStream, abi4.PhaseSSEEvent:
					// Request phases are the ones asserted here.
				}
			}
			if heads != 2 || bodies != 2 {
				t.Fatalf("events = %d heads, %d bodies, want 2 and 2", heads, bodies)
			}
		})
	}
}

func TestSessionStateAcrossUnits(t *testing.T) {
	const total = 3000
	body := bytes.Repeat([]byte("x"), total)
	head := "POST /chunks HTTP/1.1\r\nHost: example.test\r\nContent-Length: " + itoa(total) + "\r\n\r\n"
	req := append([]byte(head), body...)
	eng := &fakeEngine{
		plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody,
		caps: abi4.CapStateIn | abi4.CapStateOut,
	}
	var (
		units   []int
		carried []byte
	)
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase != abi4.PhaseRequestBody {
			return allowResult(), nil
		}
		units = append(units, len(c.block))
		// Carry a bounded view of the previous unit through the state section:
		// the guest must see the bytes of the previous chunk on the next call.
		if len(carried) > 0 && !bytes.Equal(c.state, carried) {
			t.Errorf("state at unit %d = %q, want %q", len(units), c.state, carried)
		}
		carried = append([]byte(nil), c.block[:min(len(c.block), 8)]...)
		return abi4.EventResult{Verdict: abi4.VerdictAllow, State: carried, StatePresent: true}, nil
	}
	h := newHarness(t, eng, Options{
		HeadPolicy: HeadEach, Body: BodyRequest, Mutation: MutationReplace,
	}, []byte(head), req, nil)
	h.closeWrite(t)
	go func() {
		_, _ = readRequests(h.backend, 1)
		_, _ = h.backend.Write([]byte(responseWithBody("ok")))
	}()
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != responseWithBody("ok") {
		t.Fatalf("client received %q", clientBytes)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
	if len(units) < 2 {
		t.Fatalf("body arrived in %d units, want at least 2", len(units))
	}
	sum := 0
	for _, n := range units {
		if n > 2048 {
			t.Fatalf("unit of %d bytes exceeds the 2 KiB mutation bound", n)
		}
		sum += n
	}
	if sum != total {
		t.Fatalf("units cover %d bytes, want %d", sum, total)
	}
}

func TestSessionMutation(t *testing.T) {
	head := "POST /mut HTTP/1.1\r\nHost: example.test\r\nContent-Length: 8\r\n\r\n"
	req := head + "abcdefgh"
	t.Run("same length", func(t *testing.T) {
		eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
		eng.handle = func(c fakeCall) (abi4.EventResult, error) {
			if c.phase == abi4.PhaseRequestBody {
				return abi4.EventResult{
					Verdict:         abi4.VerdictAllow,
					Mutation:        []byte("WXYZABCD"),
					MutationPresent: true,
				}, nil
			}
			return allowResult(), nil
		}
		h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest, Mutation: MutationReplace}, headOnly([]byte(head)), []byte(req), nil)
		h.closeWrite(t)
		got := make(chan []byte, 1)
		go func() {
			request, err := readOneRequest(h.backend)
			if err == nil {
				_, _ = h.backend.Write([]byte(responseWithBody("ok")))
			}
			rest, _ := io.ReadAll(h.backend)
			got <- append(request, rest...)
		}()
		_, _ = io.ReadAll(h.client)
		if backend := <-got; !bytes.HasSuffix(backend, []byte("WXYZABCD")) {
			t.Fatalf("backend received %q, want the replacement body", backend)
		}
		if out := h.wait(t); out.err != nil {
			t.Fatalf("session error = %v", out.err)
		}
	})
	t.Run("length mismatch closes", func(t *testing.T) {
		eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
		eng.handle = func(c fakeCall) (abi4.EventResult, error) {
			if c.phase == abi4.PhaseRequestBody {
				return abi4.EventResult{
					Verdict:         abi4.VerdictAllow,
					Mutation:        []byte("short"),
					MutationPresent: true,
				}, nil
			}
			return allowResult(), nil
		}
		h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest, Mutation: MutationReplace}, headOnly([]byte(head)), []byte(req), nil)
		h.closeWrite(t)
		got := make(chan []byte, 1)
		go func() {
			raw, _ := io.ReadAll(h.backend)
			got <- raw
		}()
		_, _ = io.ReadAll(h.client)
		if backend := <-got; string(backend) != head {
			t.Fatalf("backend received %q, want only the head", backend)
		}
		if out := h.wait(t); !errors.Is(out.err, errMutationLength) {
			t.Fatalf("session error = %v, want mutation length", out.err)
		}
	})
}

// TestSessionStateIsolation proves I2b.9 for the envelope model: three
// connections share one engine instance slot (max_instances: 1) and the guest
// instance memory is wiped before every call, so any state a connection reads
// must have arrived in its own state section. A shared slot shows up as a
// guest-visible id mismatch and is counted as a violation.
func TestSessionStateIsolation(t *testing.T) {
	if got := runIsolation(t, false); got != 0 {
		t.Fatalf("state leaked across connections: %d violations", got)
	}
}

// TestSessionStateIsolationDetectsSharedSlot is the A18b detector check: with
// a deliberately shared state slot the same scenario must report a violation.
// It is opt-in because the broken allocator shares a non-thread-safe slot.
func TestSessionStateIsolationDetectsSharedSlot(t *testing.T) {
	if os.Getenv("WASMGATE_VERIFY_A18B") != "1" {
		t.Skip("set WASMGATE_VERIFY_A18B=1 to verify that a shared state slot is detected")
	}
	if got := runIsolation(t, true); got == 0 {
		t.Fatal("a shared state slot went undetected")
	}
}

// guestID returns the connection id from a "POST /<id> HTTP/1.1" head.
func guestID(head []byte) string {
	const prefix = "POST /"
	line, _, _ := bytes.Cut(head, []byte("\r\n"))
	if !bytes.HasPrefix(line, []byte(prefix)) {
		return ""
	}
	rest := line[len(prefix):]
	if i := bytes.IndexByte(rest, ' '); i >= 0 {
		return string(rest[:i])
	}
	return string(rest)
}

func runIsolation(t *testing.T, sharedSlot bool) int64 {
	t.Helper()
	restore := slotFactory
	if sharedSlot {
		slot, err := abi4.NewStateSlot(abi4.DefaultOutCap)
		if err != nil {
			t.Fatal(err)
		}
		slotFactory = func(int) (*abi4.StateSlot, error) {
			// Every connection and both directions get the same slot: the
			// deliberate break of I2b.9 used by A18b.
			return slot, nil
		}
	}
	t.Cleanup(func() { slotFactory = restore })

	eng := &fakeEngine{
		plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody,
		caps: abi4.CapStateIn | abi4.CapStateOut,
	}
	var violations atomic.Int64
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		id := guestID(c.block)
		if id == "" && c.phase == abi4.PhaseRequestBody {
			id = string(c.block)
		}
		if id == "" {
			return allowResult(), nil
		}
		// The instance is new for this call: the envelope is the only state
		// channel. State may legitimately be empty (message scope, first call).
		if len(c.state) > 0 && string(c.state) != id {
			violations.Add(1)
			return abi4.EventResult{Verdict: abi4.VerdictDeny}, nil
		}
		return abi4.EventResult{Verdict: abi4.VerdictAllow, State: []byte(id), StatePresent: true}, nil
	}

	const conns = 3
	type conn struct {
		h  *harness
		id string
	}
	list := make([]conn, 0, conns)
	for i := 0; i < conns; i++ {
		id := string(rune('a' + i))
		req := "POST /" + id + " HTTP/1.1\r\nHost: example.test\r\nContent-Length: 1\r\n\r\n" + id
		head := req[:strings.Index(req, "\r\n\r\n")+4]
		o := Options{HeadPolicy: HeadEach, Body: BodyRequest, StateScope: ScopeConnection}
		defaults(&o)
		sess, err := New(context.Background(), eng, o, uint64(i+1), nil)
		if err != nil {
			t.Fatalf("new session: %v", err)
		}
		verdict, err := sess.PrepareRequest(context.Background(), []byte(head), []byte(req[len(head):]))
		if err != nil || verdict != abi4.VerdictAllow {
			// A deny here is the detector firing: the first event already read
			// state that belongs to another connection.
			violations.Add(1)
			_ = sess.Close()
			continue
		}
		h := startHarness(t, sess, NewPreread([]byte(req), len(head)), nil)
		list = append(list, conn{h: h, id: id})
	}
	for _, c := range list {
		go func(c conn) {
			if tc, ok := c.h.client.(*net.TCPConn); ok {
				_ = tc.CloseWrite()
			}
			for i := 0; i < 2; i++ {
				if _, err := readOneRequest(c.h.backend); err != nil {
					return
				}
				if _, err := c.h.backend.Write([]byte(responseWithBody(c.id))); err != nil {
					return
				}
			}
			_, _ = io.ReadAll(c.h.client)
		}(c)
	}
	for _, c := range list {
		out := c.h.wait(t)
		if out.err == nil {
			continue
		}
		if sharedSlot {
			// A started session that saw foreign state is also a detection.
			violations.Add(1)
			continue
		}
		t.Fatalf("session error = %v", out.err)
	}
	return violations.Load()
}

func TestSessionPinnedModel(t *testing.T) {
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	var pins atomic.Int64
	eng.pin = func(context.Context) (PinnedEngine, error) {
		pins.Add(1)
		return &pinnedFake{eng: eng}, nil
	}
	req := "POST /pinned HTTP/1.1\r\nHost: example.test\r\nContent-Length: 2\r\n\r\nab"
	head := req[:strings.Index(req, "\r\n\r\n")+4]
	h := newHarness(t, eng, Options{
		HeadPolicy: HeadEach, Body: BodyRequest, StateModel: StatePinned, StateScope: ScopeConnection,
	}, []byte(head), []byte(req), nil)
	h.closeWrite(t)
	go func() {
		_, _ = readRequests(h.backend, 1)
		_, _ = h.backend.Write([]byte(responseWithBody("ok")))
	}()
	if _, err := io.ReadAll(h.client); err != nil {
		t.Fatalf("client read: %v", err)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
	if pins.Load() != 1 {
		t.Fatalf("pinned instances = %d, want 1", pins.Load())
	}
	if err := h.sess.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// Every event went through the pinned instance and carried no state
	// section: the guest owns its memory in this model.
	for _, call := range eng.recorded() {
		if call.state != nil {
			t.Fatalf("pinned event carried state %q", call.state)
		}
	}
}

// pinnedFake keeps state in its own memory, as a pinned guest does. It
// serializes calls like the real engine's pinned instance.
type pinnedFake struct {
	eng    *fakeEngine
	mu     sync.Mutex
	mem    []byte
	closed bool
}

func (p *pinnedFake) Plan() abi4.Plan { return p.eng.Plan() }

func (p *pinnedFake) Caps() abi4.Caps { return p.eng.Caps() }

func (p *pinnedFake) OnEventResult(_ context.Context, connID uint64, phase abi4.Phase, flags abi4.Flags, ev abi4.Event) (abi4.EventResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return abi4.EventResult{Verdict: abi4.VerdictDeny}, errors.New("pinned fake closed")
	}
	p.mem = append(p.mem, ev.Block...)
	p.eng.mu.Lock()
	p.eng.calls = append(p.eng.calls, fakeCall{connID: connID, phase: phase, flags: flags, block: append([]byte(nil), ev.Block...), state: append([]byte(nil), ev.State...)})
	p.eng.mu.Unlock()
	return allowResult(), nil
}

func (p *pinnedFake) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.mem = nil
	return nil
}

func TestSessionPinnedRequiresConnectionScope(t *testing.T) {
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders}
	_, err := New(context.Background(), eng, Options{
		StateModel: StatePinned, StateScope: ScopeMessage,
		MaxHeader: 1024, MaxBody: 1024, InspectTimeout: time.Second,
	}, 1, nil)
	if !errors.Is(err, errPinnedScope) {
		t.Fatalf("New error = %v, want pinned scope refusal", err)
	}
}

func TestSessionPinnedRequiresPinner(t *testing.T) {
	eng := plainEngine{plan: abi4.InspectRequestHeaders}
	_, err := New(context.Background(), eng, Options{
		StateModel: StatePinned, StateScope: ScopeConnection,
		MaxHeader: 1024, MaxBody: 1024, InspectTimeout: time.Second,
	}, 1, nil)
	if !errors.Is(err, errPinnedModel) {
		t.Fatalf("New error = %v, want missing pinner refusal", err)
	}
}

// plainEngine satisfies Engine but has no Pin method. It proves that the
// pinned model fails fast instead of silently falling back to pooled
// instances.
type plainEngine struct {
	plan abi4.Plan
}

func (p plainEngine) Plan() abi4.Plan { return p.plan }

func (p plainEngine) Caps() abi4.Caps { return 0 }

func (p plainEngine) OnEventResult(context.Context, uint64, abi4.Phase, abi4.Flags, abi4.Event) (abi4.EventResult, error) {
	return allowResult(), nil
}
