package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
)

// newTestSession builds a session with the default limits filled in. The test
// owns it and it is closed at cleanup.
func newTestSession(t *testing.T, eng Engine, o Options) *Session {
	t.Helper()
	defaults(&o)
	s, err := New(context.Background(), eng, o, 1, nil)
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// TestFirstResponseBodyFraming is the Session counterpart of the former
// Exchange response-framing table.
func TestFirstResponseBodyFraming(t *testing.T) {
	const fields = "X-Test: test\r\n"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectResponseBody}
	s := newTestSession(t, eng, Options{HeadPolicy: HeadFirst, Body: BodyBoth})
	for _, tc := range []struct {
		name, head string
		headMethod bool
		length     int64
		invalid    bool
	}{
		{name: "explicit zero", head: "200 OK\r\nContent-Length: 0\r\n"},
		{name: "has length", head: "200 Everything Fine\r\nContent-Length: 28\r\n", length: 28},
		{name: "HEAD", head: "200 OK\r\nContent-Length: 99\r\n", headMethod: true},
		{name: "no content", head: "204 No Content\r\n"},
		{name: "reset content", head: "205 Reset Content\r\n"},
		{name: "not modified", head: "304 Not Modified\r\nContent-Length: 99\r\n"},
		{name: "missing length", head: "200 OK\r\n", invalid: true},
		{name: "informational unsupported", head: "103 Early Hints\r\n", invalid: true},
		{name: "no content with length", head: "204 No Content\r\nContent-Length: 0\r\n", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, f, err := s.prepareResponse(context.Background(), []byte("HTTP/1.1 "+tc.head+fields+"\r\n"), tc.headMethod)
			if (err != nil) != tc.invalid || (!tc.invalid && f.Length != tc.length) {
				t.Fatalf("response length = (%d, %v)", f.Length, err)
			}
		})
	}
}

// TestFirstBodyLengthLimit is the Session counterpart of the former Exchange
// max_body_bytes boundary test.
func TestFirstBodyLengthLimit(t *testing.T) {
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectResponseHeaders | abi4.InspectResponseBody}
	o := Options{HeadPolicy: HeadFirst, Body: BodyBoth, MaxBody: 10}

	s := newTestSession(t, eng, o)
	if _, err := s.PrepareRequest(context.Background(),
		[]byte("POST / HTTP/1.1\r\nContent-Length: 11\r\n\r\n"), nil); !errors.Is(err, framer.ErrTooLarge) {
		t.Fatalf("oversized request = %v, want %v", err, framer.ErrTooLarge)
	}

	s = newTestSession(t, eng, o)
	if _, _, err := s.prepareResponse(context.Background(),
		[]byte("HTTP/1.1 200 OK\r\nContent-Length: 11\r\n\r\n"), false); !errors.Is(err, framer.ErrTooLarge) {
		t.Fatalf("oversized response = %v, want %v", err, framer.ErrTooLarge)
	}

	s = newTestSession(t, eng, o)
	_, f, err := s.prepareResponse(context.Background(),
		[]byte("HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\n"), false)
	if err != nil {
		t.Fatalf("boundary response: %v", err)
	}
	if f.Length != 10 {
		t.Fatalf("boundary response length = %d, want 10", f.Length)
	}
}

// TestFirstReplacementRejectedBeforeStateCommit proves that an invalid
// same-length replacement leaves the body, the state and the remaining length
// untouched (the former bodyFlow test).
func TestFirstReplacementRejectedBeforeStateCommit(t *testing.T) {
	eng := &fakeEngine{
		plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody,
		caps: abi4.CapStateIn | abi4.CapStateOut,
	}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase == abi4.PhaseRequestBody {
			return abi4.EventResult{
				Verdict:         abi4.VerdictAllow,
				Mutation:        []byte("longer"),
				MutationPresent: true,
				State:           []byte("new"),
				StatePresent:    true,
			}, nil
		}
		return allowResult(), nil
	}
	s := newTestSession(t, eng, Options{HeadPolicy: HeadFirst, Body: BodyRequest, Mutation: MutationReplace})
	if err := s.states.commit(dirRequest, []byte("old")); err != nil {
		t.Fatal(err)
	}
	data := []byte("hello")
	left, started, err := s.acceptFirstBody(context.Background(), dirRequest, data, 5, false, nil)
	if !errors.Is(err, errMutationLength) {
		t.Fatalf("replacement = %v, want %v", err, errMutationLength)
	}
	if string(data) != "hello" || string(s.states.bytes(dirRequest)) != "old" || left != 5 || started {
		t.Fatalf("rejected event changed the body or its state: %q, %q, %d, %v", data, s.states.bytes(dirRequest), left, started)
	}
}

// TestFirstReplacementRequiresHostPolicy is the Session counterpart of the
// former Exchange policy refusal.
func TestFirstReplacementRequiresHostPolicy(t *testing.T) {
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase == abi4.PhaseRequestBody {
			return abi4.EventResult{Verdict: abi4.VerdictAllow, Mutation: []byte("HELLO"), MutationPresent: true}, nil
		}
		return allowResult(), nil
	}
	s := newTestSession(t, eng, Options{HeadPolicy: HeadFirst, Body: BodyRequest})
	body := []byte("hello")
	_, err := s.PrepareRequest(context.Background(), []byte("POST / HTTP/1.1\r\nContent-Length: 5\r\n\r\n"), body)
	if !errors.Is(err, errMutationPolicy) || string(body) != "hello" {
		t.Fatalf("no mutation policy: body=%q, err=%v", body, err)
	}
}

// TestFirstBodyFlags is the Session counterpart of the former bodyFlow flag
// table. Every unit of one read must carry the same First, Last and Truncated
// bits as the headers path produced.
func TestFirstBodyFlags(t *testing.T) {
	for _, tc := range []struct {
		name    string
		left    int64
		started bool
		chunk   string
		readErr error
		flags   abi4.Flags
	}{
		{"single", 2, false, "ab", nil, abi4.FlagFirst | abi4.FlagLast},
		{"first", 6, false, "ab", nil, abi4.FlagFirst},
		{"middle", 4, true, "cd", nil, 0},
		{"last", 2, true, "ef", io.EOF, abi4.FlagLast},
		{"data and EOF", 3, false, "ab", io.EOF, abi4.FlagFirst | abi4.FlagLast | abi4.FlagTruncated},
		{"empty EOF", 2, true, "", io.EOF, abi4.FlagLast | abi4.FlagTruncated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, phase := range []abi4.Phase{abi4.PhaseRequestBody, abi4.PhaseResponseBody} {
				dir := dirRequest
				if phase == abi4.PhaseResponseBody {
					dir = dirResponse
				}
				eng := &fakeEngine{
					plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectResponseHeaders | abi4.InspectResponseBody,
					caps: abi4.CapStateIn | abi4.CapStateOut,
				}
				eng.handle = func(fakeCall) (abi4.EventResult, error) {
					return abi4.EventResult{Verdict: abi4.VerdictAllow, State: []byte("next"), StatePresent: true}, nil
				}
				s := newTestSession(t, eng, Options{HeadPolicy: HeadFirst, Body: BodyBoth})
				_, _, err := s.acceptFirstBody(context.Background(), dir, []byte(tc.chunk), tc.left, tc.started, tc.readErr)
				calls := eng.recorded()
				if len(calls) != 1 || calls[0].flags != tc.flags {
					t.Fatalf("phase %d flags = %+v, want %d", phase, calls, tc.flags)
				}
				if tc.flags&abi4.FlagTruncated != 0 {
					if !errors.Is(err, io.ErrUnexpectedEOF) || len(s.states.bytes(dir)) != 0 {
						t.Fatalf("phase %d truncation = (%v, state %q)", phase, err, s.states.bytes(dir))
					}
				} else if err != nil || string(s.states.bytes(dir)) != "next" {
					t.Fatalf("phase %d flags = (%v, state %q)", phase, err, s.states.bytes(dir))
				}
			}
		})
	}
}

// TestFirstResponseReplayUsesIndexedHeadersAndMutatedBody is the Session
// counterpart of the former Exchange response replay: the head event carries a
// start line and an indexed header, its state reaches the body event, and the
// body replacement reaches the client.
func TestFirstResponseReplayUsesIndexedHeadersAndMutatedBody(t *testing.T) {
	const (
		head = "HTTP/1.1 200 Everything Fine\r\nX-Test: yes\r\nContent-Length: 5\r\n\r\n"
		req  = "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"
	)
	eng := &fakeEngine{
		plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectResponseBody,
		caps: abi4.CapStateIn | abi4.CapStateOut,
	}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		switch c.phase {
		case abi4.PhaseResponseHeaders:
			if !c.hasStart {
				t.Error("response head event has no start line")
			} else if got := string(c.block[c.start.PathOff : c.start.PathOff+uint32(c.start.PathLen)]); got != "200" {
				t.Errorf("start line status = %q, want 200", got)
			}
			found := false
			for _, ent := range c.index {
				name := c.block[ent.NameOff : ent.NameOff+uint32(ent.NameLen)]
				if bytes.EqualFold(name, []byte("X-Test")) {
					found = true
					if got := string(c.block[ent.ValOff : ent.ValOff+uint32(ent.ValLen)]); got != "yes" {
						t.Errorf("X-Test value = %q, want yes", got)
					}
				}
			}
			if !found {
				t.Error("response head index is missing X-Test")
			}
			return abi4.EventResult{Verdict: abi4.VerdictAllow, State: []byte("R"), StatePresent: true}, nil
		case abi4.PhaseResponseBody:
			if string(c.state) != "R" {
				t.Errorf("body event state = %q, want R", c.state)
			}
			return abi4.EventResult{Verdict: abi4.VerdictAllow, Mutation: []byte("HELLO"), MutationPresent: true}, nil
		case abi4.PhaseRequestHeaders, abi4.PhaseRequestBody,
			abi4.PhaseOpaqueStream, abi4.PhaseSSEEvent:
			// Not part of this exchange.
		}
		return allowResult(), nil
	}
	h := newHarness(t, eng, Options{HeadPolicy: HeadFirst, Body: BodyResponse, Mutation: MutationReplace},
		[]byte(req), []byte(req), nil)
	h.closeWrite(t)
	go func() {
		_, _ = io.WriteString(h.backend, head[:len(head)-2])
		_, _ = io.WriteString(h.backend, head[len(head)-2:]+"hello")
	}()
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if want := head + "HELLO"; string(clientBytes) != want {
		t.Fatalf("response = %q, want %q", clientBytes, want)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
}

// TestFirstResponseRejectionDoesNotForwardPrefix is the Session counterpart of
// the former Exchange rule: a refused, malformed or over-long response head
// plus coalesced body leaves zero bytes at the client.
func TestFirstResponseRejectionDoesNotForwardPrefix(t *testing.T) {
	for _, tc := range []struct {
		name, length, body string
		deny               bool
	}{
		{name: "missing length", body: "hello"},
		{name: "coalesced surplus", length: "Content-Length: 4\r\n", body: "hello"},
		{name: "denied head", length: "Content-Length: 5\r\n", body: "hello", deny: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectResponseBody}
			if tc.deny {
				eng.handle = func(c fakeCall) (abi4.EventResult, error) {
					if c.phase == abi4.PhaseResponseHeaders {
						return abi4.EventResult{Verdict: abi4.VerdictDeny}, nil
					}
					return allowResult(), nil
				}
			}
			const req = "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"
			h := newHarness(t, eng, Options{HeadPolicy: HeadFirst, Body: BodyResponse, MaxHeader: 256},
				[]byte(req), []byte(req), nil)
			h.closeWrite(t)
			go func() {
				_, _ = io.WriteString(h.backend, "HTTP/1.1 200 OK\r\n")
				_, _ = io.WriteString(h.backend, tc.length+"\r\n"+tc.body)
			}()
			clientBytes, err := io.ReadAll(h.client)
			if err != nil {
				t.Fatalf("client read: %v", err)
			}
			if len(clientBytes) != 0 {
				t.Fatalf("rejected response forwarded %q", clientBytes)
			}
			if out := h.wait(t); out.err == nil {
				t.Fatal("session accepted a rejected response")
			}
		})
	}
}

// TestFirstSplitResponseHeadUsesInspectDeadline is the Session counterpart of
// the former Exchange deadline test.
func TestFirstSplitResponseHeadUsesInspectDeadline(t *testing.T) {
	up, writer := net.Pipe()
	defer up.Close()
	defer writer.Close()
	go func() { _, _ = io.WriteString(writer, "HTTP/1.1 200 OK\r\n") }()
	_, err := newConnReader(up, nil, nil).readHead(128, 20*time.Millisecond)
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("response head read = %v, want inspect_timeout", err)
	}
}

// TestFirstBodyDoesNotReadTheNextMessage is the Session counterpart of the
// former bodyFlow boundary test: a read that reaches past the declared body is
// refused whole, and a clean read never consumes the next message.
func TestFirstBodyDoesNotReadTheNextMessage(t *testing.T) {
	const next = "GET /next HTTP/1.1\r\nHost: example.test\r\n\r\n"
	ctx := context.Background()
	for _, coalesced := range []bool{false, true} {
		reads := []string{"hello", next}
		if coalesced {
			reads = []string{"hello" + next}
		}
		src := &scriptedReader{reads: reads}
		var dst bytes.Buffer
		eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
		s := newTestSession(t, eng, Options{HeadPolicy: HeadFirst, Body: BodyRequest})
		var total int64
		err := s.relayFirstBody(ctx, dirRequest, nil, src, 5, false, &dst, make([]byte, 128), &total, func() {})
		if coalesced {
			if !errors.Is(err, framer.ErrFraming) || dst.Len() != 0 {
				t.Fatalf("read crossing the boundary forwarded %q or returned wrong error: %v", dst.String(), err)
			}
		} else if err != nil || dst.String() != "hello" || len(src.reads) != 1 || src.reads[0] != next {
			t.Fatalf("request boundary missed: %q, remaining %v, %v", dst.String(), src.reads, err)
		}
	}
}

// scriptedReader makes fragmentation deterministic without relying on how the
// kernel segments a TCP write.
type scriptedReader struct {
	reads []string
}

func (r *scriptedReader) Read(p []byte) (int, error) {
	if len(r.reads) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.reads[0])
	r.reads[0] = r.reads[0][n:]
	if r.reads[0] == "" {
		r.reads = r.reads[1:]
	}
	return n, nil
}

// TestFirstExchangeRelaysResponse is the Session counterpart of the former
// Exchange.Join relay test.
func TestFirstExchangeRelaysResponse(t *testing.T) {
	const (
		req      = "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"
		response = "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"
	)
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectResponseBody}
	h := newHarness(t, eng, Options{HeadPolicy: HeadFirst, Body: BodyBoth}, []byte(req), []byte(req), nil)
	h.closeWrite(t)
	go func() {
		_, _ = readOneRequest(h.backend)
		_, _ = io.WriteString(h.backend, response)
	}()
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != response {
		t.Fatalf("client received %q, want %q", clientBytes, response)
	}
	out := h.wait(t)
	if out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
	if want := requestBytes(req); out.result.Tx != int64(len(want)) || out.result.Rx != int64(len(response)) {
		t.Fatalf("counts = (%d, %d), want (%d, %d)", out.result.Tx, out.result.Rx, len(want), len(response))
	}
}

// requestBytes returns the bytes of the single request a first-mode session
// forwards: its head and declared body, which for a GET is the head alone.
func requestBytes(req string) []byte { return headOnly([]byte(req)) }

// TestSessionHandoffInspectsHeadWithoutFraming proves the head-only path: it
// dispatches the head event even for framing the body path refuses, and it
// allocates no state slot.
func TestSessionHandoffInspectsHeadWithoutFraming(t *testing.T) {
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders}
	head := []byte("POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\n")
	verdict, err := InspectFirstHead(context.Background(), eng, Options{HeadPolicy: HeadFirst}, 1, head, abi4.PreDialMeta{}, nil)
	if err != nil || verdict != abi4.VerdictAllow {
		t.Fatalf("handoff = (%d, %v), want allow", verdict, err)
	}
	calls := eng.recorded()
	if len(calls) != 1 || calls[0].phase != abi4.PhaseRequestHeaders || !bytes.Equal(calls[0].block, head) {
		t.Fatalf("head event = %+v", calls)
	}
}

// TestSessionHandoffRefusesEffects pins the read-only contract of the handoff
// head: a guest that returns state, mutation or header ops is denied.
func TestSessionHandoffRefusesEffects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result abi4.EventResult
	}{
		{"state", abi4.EventResult{Verdict: abi4.VerdictAllow, State: []byte("x"), StatePresent: true}},
		{"mutation", abi4.EventResult{Verdict: abi4.VerdictAllow, Mutation: []byte("x"), MutationPresent: true}},
		{"header ops", abi4.EventResult{Verdict: abi4.VerdictAllow, HeaderOps: []byte{2, 0, 0, 0}, HeaderOpsPresent: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{plan: abi4.InspectRequestHeaders}
			eng.handle = func(fakeCall) (abi4.EventResult, error) { return tc.result, nil }
			verdict, err := InspectFirstHead(context.Background(), eng, Options{HeadPolicy: HeadFirst}, 1,
				[]byte("GET / HTTP/1.1\r\nHost: example.test\r\nX-Test: yes\r\n\r\n"), abi4.PreDialMeta{}, nil)
			if !errors.Is(err, errEventEffects) || verdict != abi4.VerdictDeny {
				t.Fatalf("handoff = (%d, %v), want an effect refusal", verdict, err)
			}
		})
	}
}

// TestPreDialMetaDoesNotAffectFraming is the Session counterpart of the former
// Exchange metadata test: the request-head block carries the metadata payload,
// while Content-Length framing and the response event use the raw head.
func TestPreDialMetaDoesNotAffectFraming(t *testing.T) {
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders}
	s := newTestSession(t, eng, Options{HeadPolicy: HeadFirst})
	meta := abi4.PreDialMeta{Payload: []byte("sni-alpn")}
	s.SetPreDialMeta(meta)

	head := []byte("POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 5\r\n\r\n")
	if _, err := s.PrepareRequest(context.Background(), head, nil); err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	if s.first.framing.Length != 5 {
		t.Fatalf("request framing length = %d, want 5", s.first.framing.Length)
	}
	calls := eng.recorded()
	if len(calls) != 1 || calls[0].phase != abi4.PhaseRequestHeaders {
		t.Fatalf("request header calls = %+v", calls)
	}
	wantBlock := append(append([]byte(nil), head...), meta.Payload...)
	if got := calls[0].block; !bytes.Equal(got, wantBlock) {
		t.Fatalf("request header block = %q, want head+meta %q", got, wantBlock)
	}
	if calls[0].conn != nil || calls[0].counters != nil {
		t.Fatal("request header event carries unexpected ConnInfo or counters")
	}

	respHead := []byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	_, f, err := s.prepareResponse(context.Background(), respHead, false)
	if err != nil {
		t.Fatalf("prepareResponse: %v", err)
	}
	if f.Length != 0 {
		t.Fatalf("response framing length = %d, want 0", f.Length)
	}
	calls = eng.recorded()
	if len(calls) != 2 || calls[1].phase != abi4.PhaseResponseHeaders {
		t.Fatalf("response header calls = %+v", calls)
	}
	if got := calls[1].block; !bytes.Equal(got, respHead) {
		t.Fatalf("response header block = %q, want raw head %q", got, respHead)
	}
}

// TestWatchIdleExpiresAndTouchExtends is the Session counterpart of the former
// watchHTTPIdle test.
func TestWatchIdleExpiresAndTouchExtends(t *testing.T) {
	expired := make(chan struct{}, 1)
	touch, stop := watchIdle(30*time.Millisecond, func() { expired <- struct{}{} })
	defer stop()
	touch()
	select {
	case <-expired:
		t.Fatal("idle watchdog fired immediately after touch")
	case <-time.After(10 * time.Millisecond):
	}
	select {
	case <-expired:
	case <-time.After(time.Second):
		t.Fatal("idle watchdog did not fire")
	}
}

// TestWriteAllDetectsShortWrite is the Session counterpart of the former
// writeHTTP test.
func TestWriteAllDetectsShortWrite(t *testing.T) {
	var total int64
	if err := writeAll(shortWriter{}, []byte("data"), &total, func() {}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write error = %v", err)
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }
