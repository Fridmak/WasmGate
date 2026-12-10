package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/redact"
)

// headerOp builds one raw OUT section 10 record for the given operation and
// header index.
func headerOp(op redact.Op, index int) []byte {
	return []byte{byte(op), 0, byte(index), byte(index >> 8)}
}

// headerIndex returns the position of name in the event header index.
func headerIndex(t *testing.T, c fakeCall, name string) int {
	t.Helper()
	for i, ent := range c.index {
		got := c.block[ent.NameOff : ent.NameOff+uint32(ent.NameLen)]
		if bytes.EqualFold(got, []byte(name)) {
			return i
		}
	}
	t.Fatalf("header %q is not in the event index", name)
	return -1
}

// TestSessionHeaderOpsOptions pins the session-side policy: header ops need one
// head per message because the one-head compatibility path cannot rebuild it.
func TestSessionHeaderOpsOptions(t *testing.T) {
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders}
	o := Options{HeadPolicy: HeadEach, HeaderOps: true}
	defaults(&o)
	s, err := New(context.Background(), eng, o, 1, nil)
	if err != nil {
		t.Fatalf("header ops with head_policy each: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	o.HeadPolicy = HeadFirst
	if _, err := New(context.Background(), eng, o, 1, nil); !errors.Is(err, errHeaderOpsFirst) {
		t.Fatalf("header ops with head_policy first = %v, want %v", err, errHeaderOpsFirst)
	}
}

// TestSessionHeaderOpsMaskResponseHead proves that a mask operation rewrites
// the response head without changing its length and leaves every other byte
// untouched, while the guest still sees the original head.
func TestSessionHeaderOpsMaskResponseHead(t *testing.T) {
	const (
		req      = "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"
		respHead = "HTTP/1.1 200 OK\r\nX-Secret: token\r\nContent-Length: 0\r\n\r\n"
		want     = "HTTP/1.1 200 OK\r\nX-Secret: *****\r\nContent-Length: 0\r\n\r\n"
	)
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase != abi4.PhaseResponseHeaders {
			return allowResult(), nil
		}
		return abi4.EventResult{
			Verdict:          abi4.VerdictAllow,
			HeaderOps:        headerOp(redact.OpMask, headerIndex(t, c, "X-Secret")),
			HeaderOpsPresent: true,
		}, nil
	}
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, HeaderOps: true}, []byte(req), []byte(req), nil)
	h.closeWrite(t)
	go func() {
		_, _ = readOneRequest(h.backend)
		_, _ = io.WriteString(h.backend, respHead)
	}()
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != want {
		t.Fatalf("client received %q, want %q", clientBytes, want)
	}
	if len(clientBytes) != len(respHead) {
		t.Fatalf("masked head length = %d, want %d", len(clientBytes), len(respHead))
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
	calls := eng.recorded()
	if len(calls) != 2 || string(calls[1].block) != respHead {
		t.Fatalf("guest block = %q, want the original head %q", calls[len(calls)-1].block, respHead)
	}
}

// TestSessionHeaderOpsDropRequestHead proves that a drop operation removes the
// whole header line before the request reaches the backend and keeps the rest
// of the head.
func TestSessionHeaderOpsDropRequestHead(t *testing.T) {
	const (
		req  = "GET / HTTP/1.1\r\nHost: example.test\r\nX-Remove: secret\r\nContent-Length: 0\r\n\r\n"
		want = "GET / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 0\r\n\r\n"
		resp = "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"
	)
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase == abi4.PhaseRequestHeaders && bytes.Contains(c.block, []byte("X-Remove")) {
			return abi4.EventResult{
				Verdict:          abi4.VerdictAllow,
				HeaderOps:        headerOp(redact.OpDrop, headerIndex(t, c, "X-Remove")),
				HeaderOpsPresent: true,
			}, nil
		}
		return allowResult(), nil
	}
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, HeaderOps: true}, []byte(req), []byte(req), nil)
	h.closeWrite(t)
	gotBackend := make(chan []byte, 1)
	go func() {
		got, err := readOneRequest(h.backend)
		if err == nil {
			_, err = io.WriteString(h.backend, resp)
		}
		if err != nil {
			got = nil
		}
		gotBackend <- got
	}()
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != resp {
		t.Fatalf("client received %q, want %q", clientBytes, resp)
	}
	if got := <-gotBackend; string(got) != want {
		t.Fatalf("backend received %q, want %q", got, want)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
}

// TestSessionHeaderOpsRefusedWhenDisabled pins the fail-closed rule: a guest
// that returns header ops on a listener without header_ops is denied and the
// connection closes before the rebuilt head could be written.
func TestSessionHeaderOpsRefusedWhenDisabled(t *testing.T) {
	const (
		req  = "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"
		resp = "HTTP/1.1 200 OK\r\nX-Secret: token\r\nContent-Length: 0\r\n\r\n"
	)
	t.Run("response", func(t *testing.T) {
		eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders}
		eng.handle = func(c fakeCall) (abi4.EventResult, error) {
			if c.phase != abi4.PhaseResponseHeaders {
				return allowResult(), nil
			}
			return abi4.EventResult{
				Verdict:          abi4.VerdictAllow,
				HeaderOps:        headerOp(redact.OpDrop, headerIndex(t, c, "X-Secret")),
				HeaderOpsPresent: true,
			}, nil
		}
		h := newHarness(t, eng, Options{HeadPolicy: HeadEach}, []byte(req), []byte(req), nil)
		h.closeWrite(t)
		go func() {
			_, _ = readOneRequest(h.backend)
			_, _ = io.WriteString(h.backend, resp)
		}()
		clientBytes, err := io.ReadAll(h.client)
		if err != nil {
			t.Fatalf("client read: %v", err)
		}
		if len(clientBytes) != 0 {
			t.Fatalf("refused response forwarded %q", clientBytes)
		}
		if out := h.wait(t); !errors.Is(out.err, errHeaderOpsPolicy) {
			t.Fatalf("session error = %v, want %v", out.err, errHeaderOpsPolicy)
		}
	})
	t.Run("request", func(t *testing.T) {
		eng := &fakeEngine{plan: abi4.InspectRequestHeaders}
		eng.handle = func(c fakeCall) (abi4.EventResult, error) {
			return abi4.EventResult{
				Verdict:          abi4.VerdictAllow,
				HeaderOps:        headerOp(redact.OpDrop, headerIndex(t, c, "X-Secret")),
				HeaderOpsPresent: true,
			}, nil
		}
		head := []byte("GET / HTTP/1.1\r\nHost: example.test\r\nX-Secret: token\r\n\r\n")
		s := newTestSession(t, eng, Options{HeadPolicy: HeadEach})
		if _, err := s.PrepareRequest(context.Background(), head, nil); !errors.Is(err, errHeaderOpsPolicy) {
			t.Fatalf("PrepareRequest = %v, want %v", err, errHeaderOpsPolicy)
		}
	})
}

// TestPrepareHeadHeaderOpsKeepFraming proves that prepareHead forwards the
// rebuilt head and still derives framing from the original head.
func TestPrepareHeadHeaderOpsKeepFraming(t *testing.T) {
	head := []byte("POST / HTTP/1.1\r\nHost: example.test\r\nX-Secret: token\r\nContent-Length: 5\r\n\r\n")
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		return abi4.EventResult{
			Verdict:          abi4.VerdictAllow,
			HeaderOps:        headerOp(redact.OpMask, headerIndex(t, c, "X-Secret")),
			HeaderOpsPresent: true,
		}, nil
	}
	s := newTestSession(t, eng, Options{HeadPolicy: HeadEach, HeaderOps: true})
	headReq, outHead, f, verdict, err := s.prepareHead(context.Background(), head, true)
	if err != nil {
		t.Fatalf("prepare head: %v", err)
	}
	if headReq || verdict != abi4.VerdictAllow {
		t.Fatalf("prepare head = (headReq %v, verdict %d)", headReq, verdict)
	}
	if f.Length != 5 {
		t.Fatalf("framing length = %d, want 5 from the original head", f.Length)
	}
	want := "POST / HTTP/1.1\r\nHost: example.test\r\nX-Secret: *****\r\nContent-Length: 5\r\n\r\n"
	if string(outHead) != want {
		t.Fatalf("forwarded head = %q, want %q", outHead, want)
	}
	if got := "POST / HTTP/1.1\r\nHost: example.test\r\nX-Secret: token\r\nContent-Length: 5\r\n\r\n"; string(head) != got {
		t.Fatalf("input head changed to %q", head)
	}
}

// TestPrepareResponseHeaderOpsKeepFraming proves that a drop shortens the
// forwarded head while the framing length still comes from the original head.
func TestPrepareResponseHeaderOpsKeepFraming(t *testing.T) {
	head := []byte("HTTP/1.1 200 OK\r\nX-Secret: token\r\nContent-Length: 7\r\n\r\n")
	eng := &fakeEngine{plan: abi4.InspectResponseHeaders}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		return abi4.EventResult{
			Verdict:          abi4.VerdictAllow,
			HeaderOps:        headerOp(redact.OpDrop, headerIndex(t, c, "X-Secret")),
			HeaderOpsPresent: true,
		}, nil
	}
	s := newTestSession(t, eng, Options{HeadPolicy: HeadEach, HeaderOps: true})
	outHead, f, err := s.prepareResponse(context.Background(), head, false)
	if err != nil {
		t.Fatalf("prepare response: %v", err)
	}
	if f.Length != 7 {
		t.Fatalf("framing length = %d, want 7 from the original head", f.Length)
	}
	if want := "HTTP/1.1 200 OK\r\nContent-Length: 7\r\n\r\n"; string(outHead) != want {
		t.Fatalf("forwarded head = %q, want %q", outHead, want)
	}
	if want := "HTTP/1.1 200 OK\r\nX-Secret: token\r\nContent-Length: 7\r\n\r\n"; string(head) != want {
		t.Fatalf("input head changed to %q", head)
	}
}

// TestInspectHeaderOpsForbiddenNames pins the integration of the redaction
// refusal: a forbidden framing or hop-by-hop name fails the event instead of
// reaching the peer.
func TestInspectHeaderOpsForbiddenNames(t *testing.T) {
	tests := []struct {
		name       string
		request    bool
		head       string
		op         redact.Op
		forbidden  string
		chunkedOpt bool
	}{
		{
			name: "request drop content-length", request: true,
			head: "POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 0\r\n\r\n",
			op:   redact.OpDrop, forbidden: "Content-Length",
		},
		{
			name: "request mask transfer-encoding", request: true, chunkedOpt: true,
			head: "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\n",
			op:   redact.OpMask, forbidden: "Transfer-Encoding",
		},
		{
			name: "response drop content-length",
			head: "HTTP/1.1 200 OK\r\nX-Test: yes\r\nContent-Length: 4\r\n\r\n",
			op:   redact.OpDrop, forbidden: "Content-Length",
		},
		{
			name: "response mask transfer-encoding", chunkedOpt: true,
			head: "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n",
			op:   redact.OpMask, forbidden: "Transfer-Encoding",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders}
			eng.handle = func(c fakeCall) (abi4.EventResult, error) {
				return abi4.EventResult{
					Verdict:          abi4.VerdictAllow,
					HeaderOps:        headerOp(tc.op, headerIndex(t, c, tc.forbidden)),
					HeaderOpsPresent: true,
				}, nil
			}
			s := newTestSession(t, eng, Options{HeadPolicy: HeadEach, HeaderOps: true, Chunked: tc.chunkedOpt})
			var err error
			if tc.request {
				_, err = s.PrepareRequest(context.Background(), []byte(tc.head), nil)
			} else {
				_, _, err = s.prepareResponse(context.Background(), []byte(tc.head), false)
			}
			if !errors.Is(err, redact.ErrHeaderOps) {
				t.Fatalf("event error = %v, want %v", err, redact.ErrHeaderOps)
			}
		})
	}
}

// TestSessionHeaderOpsPerMessage proves that the operations of one message do
// not leak into the next message of the same keep-alive connection.
func TestSessionHeaderOpsPerMessage(t *testing.T) {
	const (
		req1 = "GET /one HTTP/1.1\r\nHost: example.test\r\nX-One: a\r\n\r\n"
		req2 = "GET /two HTTP/1.1\r\nHost: example.test\r\nX-Two: b\r\n\r\n"
		resp = "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"
	)
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		for _, name := range []string{"X-One", "X-Two"} {
			if bytes.Contains(c.block, []byte(name+":")) {
				return abi4.EventResult{
					Verdict:          abi4.VerdictAllow,
					HeaderOps:        headerOp(redact.OpDrop, headerIndex(t, c, name)),
					HeaderOpsPresent: true,
				}, nil
			}
		}
		return allowResult(), nil
	}
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, HeaderOps: true},
		[]byte(req1), []byte(req1+req2), nil)
	h.closeWrite(t)
	gotBackend := make(chan [2][]byte, 1)
	go func() {
		var got [2][]byte
		for i := range got {
			head, err := readOneRequest(h.backend)
			if err != nil {
				gotBackend <- got
				return
			}
			got[i] = head
			if _, err := io.WriteString(h.backend, resp); err != nil {
				gotBackend <- got
				return
			}
		}
		gotBackend <- got
	}()
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if want := resp + resp; string(clientBytes) != want {
		t.Fatalf("client received %q, want %q", clientBytes, want)
	}
	got := <-gotBackend
	if want := "GET /one HTTP/1.1\r\nHost: example.test\r\n\r\n"; string(got[0]) != want {
		t.Fatalf("first request = %q, want %q", got[0], want)
	}
	if want := "GET /two HTTP/1.1\r\nHost: example.test\r\n\r\n"; string(got[1]) != want {
		t.Fatalf("second request = %q, want %q", got[1], want)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
}
