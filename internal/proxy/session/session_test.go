package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
)

// fakeCall is one recorded engine call. block and state are owned copies.
type fakeCall struct {
	connID   uint64
	phase    abi4.Phase
	flags    abi4.Flags
	block    []byte
	overlap  []byte
	state    []byte
	index    []abi4.Ent
	start    abi4.StartLine
	hasStart bool
	conn     *abi4.ConnInfo
	counters *abi4.Counters
}

// fakeEngine is a deterministic stand-in for the ABI v4 engine. handle runs
// under the engine mutex so a test can accumulate state without races between
// the request and response goroutines.
type fakeEngine struct {
	plan   abi4.Plan
	caps   abi4.Caps
	handle func(fakeCall) (abi4.EventResult, error)

	mu    sync.Mutex
	calls []fakeCall
	pin   func(context.Context) (PinnedEngine, error)
}

func (f *fakeEngine) Plan() abi4.Plan { return f.plan }

func (f *fakeEngine) Caps() abi4.Caps { return f.caps }

func (f *fakeEngine) OnEventResult(_ context.Context, connID uint64, phase abi4.Phase, flags abi4.Flags, ev abi4.Event) (abi4.EventResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := fakeCall{
		connID:   connID,
		phase:    phase,
		flags:    flags,
		block:    append([]byte(nil), ev.Block...),
		overlap:  append([]byte(nil), ev.Overlap...),
		state:    append([]byte(nil), ev.State...),
		index:    append([]abi4.Ent(nil), ev.Index...),
		conn:     ev.Conn,
		counters: ev.Counters,
	}
	if ev.Start != nil {
		call.start = *ev.Start
		call.hasStart = true
	}
	f.calls = append(f.calls, call)
	if f.handle != nil {
		return f.handle(call)
	}
	return allowResult(), nil
}

func (f *fakeEngine) Pin(ctx context.Context) (PinnedEngine, error) {
	if f.pin == nil {
		return nil, errors.New("fake engine does not pin")
	}
	return f.pin(ctx)
}

func (f *fakeEngine) recorded() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCall(nil), f.calls...)
}

func allowResult() abi4.EventResult { return abi4.EventResult{Verdict: abi4.VerdictAllow} }

// tcpPair returns two connected loopback sockets. The test owns both ends; a
// deadline makes a broken assertion fail instead of hanging the suite.
func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			accepted <- nil
			return
		}
		accepted <- c
	}()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		_ = ln.Close()
		t.Fatalf("dial: %v", err)
	}
	server := <-accepted
	_ = ln.Close()
	if server == nil {
		_ = client.Close()
		t.Fatal("accept failed")
	}
	deadline := time.Now().Add(10 * time.Second)
	for _, c := range []net.Conn{client, server} {
		_ = c.SetDeadline(deadline)
	}
	return client, server
}

type runOut struct {
	result Result
	err    error
}

type harness struct {
	sess    *Session
	client  net.Conn
	backend net.Conn
	out     <-chan runOut
}

// newHarness prepares one session over the supplied first head and preread and
// starts it. wrap, when non-nil, decorates the session-side client connection.
func newHarness(t *testing.T, eng Engine, o Options, first, prefix []byte, wrap func(net.Conn) net.Conn) *harness {
	t.Helper()
	defaults(&o)
	sess, err := New(context.Background(), eng, o, 1, nil)
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	verdict, err := sess.PrepareRequest(context.Background(), first, prefix[len(first):])
	if err != nil {
		t.Fatalf("prepare request: %v", err)
	}
	if verdict != abi4.VerdictAllow {
		t.Fatalf("prepare request verdict = %d", verdict)
	}
	return startHarness(t, sess, NewPreread(prefix, len(first)), wrap)
}

// startHarness wires one prepared session to a client and a backend loopback
// pair and runs it. The caller owns the session and must Close it; the harness
// cleanup closes the test sockets.
func startHarness(t *testing.T, sess *Session, pre Preread, wrap func(net.Conn) net.Conn) *harness {
	t.Helper()
	cliSess, cliTest := tcpPair(t)
	srvSess, srvTest := tcpPair(t)
	runClient := cliSess
	if wrap != nil {
		runClient = wrap(cliSess)
	}
	ch := make(chan runOut, 1)
	go func() {
		res, err := sess.Run(context.Background(), pre, runClient, srvSess)
		ch <- runOut{result: res, err: err}
	}()
	t.Cleanup(func() {
		_ = sess.Close()
		_ = cliTest.Close()
		_ = srvTest.Close()
	})
	return &harness{sess: sess, client: cliTest, backend: srvTest, out: ch}
}

// defaults fills the options a test does not care about.
func defaults(o *Options) {
	if o.MaxHeader == 0 {
		o.MaxHeader = 4096
	}
	if o.MaxBody == 0 {
		o.MaxBody = 1 << 20
	}
	if o.InspectTimeout == 0 {
		o.InspectTimeout = time.Second
	}
}

// wait returns the session result, failing the test if the session does not
// finish within the socket deadline.
func (h *harness) wait(t *testing.T) runOut {
	t.Helper()
	select {
	case out := <-h.out:
		return out
	case <-time.After(10 * time.Second):
		t.Fatal("session did not finish")
		return runOut{}
	}
}

func (h *harness) closeWrite(t *testing.T) {
	t.Helper()
	if tc, ok := h.client.(*net.TCPConn); ok {
		if err := tc.CloseWrite(); err != nil {
			t.Fatalf("close write: %v", err)
		}
		return
	}
	t.Fatal("client is not a TCP connection")
}

func readOneRequest(c net.Conn) ([]byte, error) {
	var buf []byte
	tmp := make([]byte, 4096)
	for {
		if idx := bytes.Index(buf, []byte("\r\n\r\n")); idx >= 0 {
			headEnd := idx + 4
			total := headEnd + declaredLength(buf[:headEnd])
			for len(buf) < total {
				n, err := c.Read(tmp)
				buf = append(buf, tmp[:n]...)
				if err != nil {
					return buf, err
				}
			}
			return buf[:total], nil
		}
		n, err := c.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			return buf, err
		}
	}
}

func declaredLength(head []byte) int {
	for _, line := range strings.Split(string(head), "\r\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			continue
		}
		n, _ := strconv.Atoi(strings.TrimSpace(value))
		return n
	}
	return 0
}

// headOnly returns the head of a complete request or response, including the
// terminating CRLFCRLF.
func headOnly(msg []byte) []byte {
	if i := bytes.Index(msg, []byte("\r\n\r\n")); i >= 0 {
		return msg[:i+4]
	}
	return msg
}

func TestSessionVerdictPerMessage(t *testing.T) {
	req1 := "GET /one HTTP/1.1\r\nHost: example.test\r\n\r\n"
	req2 := "GET /two HTTP/1.1\r\nHost: example.test\r\n\r\n"
	resp1 := "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase == abi4.PhaseRequestHeaders && bytes.Contains(c.block, []byte("/two")) {
			return abi4.EventResult{Verdict: abi4.VerdictDeny}, nil
		}
		return allowResult(), nil
	}
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach}, []byte(req1), []byte(req1+req2), nil)
	h.closeWrite(t)

	type backendResult struct {
		raw []byte
		err error
	}
	gotBackend := make(chan backendResult, 1)
	go func() {
		first, err := readOneRequest(h.backend)
		if err == nil {
			_, err = h.backend.Write([]byte(resp1))
		}
		rest, readErr := io.ReadAll(h.backend)
		if err == nil {
			err = readErr
		}
		gotBackend <- backendResult{raw: append(first, rest...), err: err}
	}()

	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	backend := <-gotBackend
	if backend.err != nil {
		t.Fatalf("backend: %v", backend.err)
	}
	if string(clientBytes) != resp1 {
		t.Fatalf("client received %q, want %q", clientBytes, resp1)
	}
	if string(backend.raw) != req1 {
		t.Fatalf("backend received %q, want exactly the first request", backend.raw)
	}
	out := h.wait(t)
	if !errors.Is(out.err, errDenied) {
		t.Fatalf("session error = %v, want deny", out.err)
	}
	if out.result.Close != CloseDenied {
		t.Fatalf("close reason = %d, want denied", out.result.Close)
	}
	calls := eng.recorded()
	var heads int
	for _, call := range calls {
		if call.phase == abi4.PhaseRequestHeaders {
			heads++
		}
	}
	if heads != 2 {
		t.Fatalf("request head events = %d, want 2", heads)
	}
}

func TestSessionEarlyResponseDrainsPrereadBody(t *testing.T) {
	const body = "hello"
	head := "POST /drain HTTP/1.1\r\nHost: example.test\r\nContent-Length: 5\r\n\r\n"
	req := head + body
	resp := "HTTP/1.1 413 Payload Too Large\r\nContent-Length: 2\r\n\r\nno"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest}, []byte(head), []byte(req), nil)
	h.closeWrite(t)

	gotBackend := make(chan []byte, 1)
	go func() {
		// Read exactly the head, leaving any body bytes in the socket. The
		// backend must answer before reading the body.
		requestHead := make([]byte, len(head))
		if _, err := io.ReadFull(h.backend, requestHead); err != nil {
			gotBackend <- nil
			return
		}
		if _, err := h.backend.Write([]byte(resp)); err != nil {
			gotBackend <- nil
			return
		}
		rest, _ := io.ReadAll(h.backend)
		combined := make([]byte, 0, len(requestHead)+len(rest))
		combined = append(combined, requestHead...)
		combined = append(combined, rest...)
		gotBackend <- combined
	}()

	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != resp {
		t.Fatalf("client received %q, want the early response", clientBytes)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
	if got := <-gotBackend; string(got) != req {
		t.Fatalf("backend received %q, want the whole request including the preread body", got)
	}
}

func TestSessionEarlyResponseClosesUnfinishedUpload(t *testing.T) {
	head := "POST /upload HTTP/1.1\r\nHost: example.test\r\nContent-Length: 10\r\n\r\n"
	prefix := head + "abc"
	resp := "HTTP/1.1 413 Payload Too Large\r\nContent-Length: 2\r\n\r\nno"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}

	type backendResult struct {
		raw []byte
		err error
	}
	gotBackend := make(chan backendResult, 1)
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest}, []byte(head), []byte(prefix), nil)
	go func() {
		requestHead := make([]byte, len(head))
		if _, err := io.ReadFull(h.backend, requestHead); err != nil {
			gotBackend <- backendResult{err: err}
			return
		}
		if _, err := h.backend.Write([]byte(resp)); err != nil {
			gotBackend <- backendResult{err: err}
			return
		}
		rest, readErr := io.ReadAll(h.backend)
		combined := make([]byte, 0, len(requestHead)+len(rest))
		combined = append(combined, requestHead...)
		combined = append(combined, rest...)
		gotBackend <- backendResult{raw: combined, err: readErr}
	}()

	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != resp {
		t.Fatalf("client received %q, want the early response", clientBytes)
	}
	out := h.wait(t)
	if out.err == nil {
		t.Fatal("session accepted an upload aborted by an early response")
	}
	backend := <-gotBackend
	if backend.err != nil && !errors.Is(backend.err, net.ErrClosed) {
		t.Fatalf("backend error: %v", backend.err)
	}
	// The three bytes already read from the client are forwarded; the rest of
	// the declared body would need another client read and is aborted.
	if want := head + "abc"; string(backend.raw) != want {
		t.Fatalf("backend received %q, want %q", backend.raw, want)
	}
}

type writeSignalConn struct {
	net.Conn
	once  sync.Once
	wrote chan struct{}
}

func newWriteSignalConn(c net.Conn) *writeSignalConn {
	return &writeSignalConn{Conn: c, wrote: make(chan struct{})}
}

func (c *writeSignalConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.once.Do(func() { close(c.wrote) })
	}
	return n, err
}

func TestSessionHoldsPipelinedBytes(t *testing.T) {
	req1 := "GET /one HTTP/1.1\r\nHost: example.test\r\n\r\n"
	req2 := "GET /two HTTP/1.1\r\nHost: example.test\r\n\r\n"
	resp1 := "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
	resp2 := "HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\ntwo"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders}
	written := make(chan *writeSignalConn, 1)
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach}, []byte(req1), []byte(req1+req2), func(c net.Conn) net.Conn {
		wrapped := newWriteSignalConn(c)
		written <- wrapped
		return wrapped
	})
	signal := <-written
	h.closeWrite(t)

	order := make(chan bool, 1)
	go func() {
		if _, err := readOneRequest(h.backend); err != nil {
			order <- false
			return
		}
		if _, err := h.backend.Write([]byte(resp1)); err != nil {
			order <- false
			return
		}
		if _, err := readOneRequest(h.backend); err != nil {
			order <- false
			return
		}
		select {
		case <-signal.wrote:
			order <- true
		default:
			order <- false
		}
		_, _ = h.backend.Write([]byte(resp2))
	}()

	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != resp1+resp2 {
		t.Fatalf("client received %q, want both responses", clientBytes)
	}
	if ok := <-order; !ok {
		t.Fatal("the second request reached the backend before the first response was forwarded")
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
}

func TestSessionHeadResponseFraming(t *testing.T) {
	cases := []struct {
		name     string
		request  string
		response string
	}{
		{
			name:     "HEAD with declared representation length",
			request:  "HEAD /h HTTP/1.1\r\nHost: example.test\r\n\r\n",
			response: "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\n",
		},
		{
			name:     "204",
			request:  "GET /c HTTP/1.1\r\nHost: example.test\r\n\r\n",
			response: "HTTP/1.1 204 No Content\r\n\r\n",
		},
		{
			name:     "304 with representation length",
			request:  "GET /n HTTP/1.1\r\nHost: example.test\r\n\r\n",
			response: "HTTP/1.1 304 Not Modified\r\nContent-Length: 99\r\n\r\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req2 := "GET /next HTTP/1.1\r\nHost: example.test\r\n\r\n"
			resp2 := "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
			eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectResponseBody}
			h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyBoth}, []byte(tc.request), []byte(tc.request+req2), nil)
			h.closeWrite(t)
			go func() {
				if _, err := readOneRequest(h.backend); err != nil {
					return
				}
				if _, err := h.backend.Write([]byte(tc.response)); err != nil {
					return
				}
				if _, err := readOneRequest(h.backend); err != nil {
					return
				}
				_, _ = h.backend.Write([]byte(resp2))
			}()
			clientBytes, err := io.ReadAll(h.client)
			if err != nil {
				t.Fatalf("client read: %v", err)
			}
			if string(clientBytes) != tc.response+resp2 {
				t.Fatalf("client received %q, want %q", clientBytes, tc.response+resp2)
			}
			if out := h.wait(t); out.err != nil {
				t.Fatalf("session error = %v", out.err)
			}
		})
	}
}

func TestSessionBodyDeniedForwardsNoBody(t *testing.T) {
	head := "POST /deny HTTP/1.1\r\nHost: example.test\r\nContent-Length: 5\r\n\r\n"
	req := head + "hello"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase == abi4.PhaseRequestBody {
			return abi4.EventResult{Verdict: abi4.VerdictDeny}, nil
		}
		return allowResult(), nil
	}
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest}, []byte(head), []byte(req), nil)
	h.closeWrite(t)
	got := make(chan []byte, 1)
	go func() {
		raw, _ := io.ReadAll(h.backend)
		got <- raw
	}()
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if len(clientBytes) != 0 {
		t.Fatalf("client received %q, want nothing", clientBytes)
	}
	// The head was allowed and forwarded; the denied body unit must leave no
	// bytes at the backend (I2b.2).
	if backend := <-got; string(backend) != head {
		t.Fatalf("backend received %q, want only the allowed head", backend)
	}
	if out := h.wait(t); !errors.Is(out.err, errDenied) {
		t.Fatalf("session error = %v, want deny", out.err)
	}
}

func TestSessionIncompleteHeadCloses(t *testing.T) {
	req1 := "GET /one HTTP/1.1\r\nHost: example.test\r\n\r\n"
	partial := "GET /two HTTP/1.1\r\nHost: example.test"
	resp1 := "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders}
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach}, []byte(req1), []byte(req1+partial), nil)
	h.closeWrite(t)
	go func() {
		if _, err := readOneRequest(h.backend); err != nil {
			return
		}
		_, _ = h.backend.Write([]byte(resp1))
	}()
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != resp1 {
		t.Fatalf("client received %q, want the first response", clientBytes)
	}
	if out := h.wait(t); !errors.Is(out.err, framer.ErrFraming) {
		t.Fatalf("session error = %v, want a framing error", out.err)
	}
}

func TestSessionHeadFirstStopsAfterOneExchange(t *testing.T) {
	req1 := "GET /one HTTP/1.1\r\nHost: example.test\r\n\r\n"
	req2 := "GET /two HTTP/1.1\r\nHost: example.test\r\n\r\n"
	resp1 := "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectResponseBody}
	h := newHarness(t, eng, Options{HeadPolicy: HeadFirst, Body: BodyBoth}, []byte(req1), []byte(req1), nil)
	h.closeWrite(t)
	gotBackend := make(chan []byte, 1)
	go func() {
		first, _ := readOneRequest(h.backend)
		_, _ = h.backend.Write([]byte(resp1))
		rest, _ := io.ReadAll(h.backend)
		gotBackend <- append(first, rest...)
	}()
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != resp1 {
		t.Fatalf("client received %q, want one response", clientBytes)
	}
	// The connection is closed after the first exchange; a later request can
	// only disappear with the closed socket, never reach the backend.
	// A refused write is the expected outcome of the closed connection; the
	// assertion below proves the request never reached the backend.
	_, _ = io.WriteString(h.client, req2)
	if got := <-gotBackend; string(got) != req1 {
		t.Fatalf("backend received %q, want only the first request", got)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
}

func TestSessionIncompleteBodyForwardsNoTail(t *testing.T) {
	head := "POST /short HTTP/1.1\r\nHost: example.test\r\nContent-Length: 5\r\n\r\n"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest}, []byte(head), []byte(head+"hi"), nil)
	h.closeWrite(t)
	got := make(chan []byte, 1)
	go func() {
		raw, _ := io.ReadAll(h.backend)
		got <- raw
	}()
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if len(clientBytes) != 0 {
		t.Fatalf("client received %q, want nothing", clientBytes)
	}
	if backend := <-got; string(backend) != head+"hi" {
		t.Fatalf("backend received %q, want head plus the bytes already read", backend)
	}
	if out := h.wait(t); out.err == nil {
		t.Fatal("session accepted a short body")
	}
}
