package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
)

// bufferedOptions returns the session policy of one buffered body direction.
func bufferedOptions(body BodyPolicy, maxBytes int64) Options {
	return Options{HeadPolicy: HeadEach, Body: body, BodyMode: BodyBuffered, MaxBufferedBody: maxBytes}
}

// readBackendUntilClose reads the backend side until the session closes it.
func readBackendUntilClose(h *harness) <-chan []byte {
	ch := make(chan []byte, 1)
	go func() {
		raw, _ := io.ReadAll(h.backend)
		ch <- raw
	}()
	return ch
}

// TestBufferedDenyForwardsNothing is the I2d.1 wire check: a denied body leaves
// zero bytes, including the head, at the backend and at the client.
func TestBufferedDenyForwardsNothing(t *testing.T) {
	const body = "top-secret"
	head := "POST /redact HTTP/1.1\r\nHost: example.test\r\nContent-Length: 10\r\n\r\n"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectBodyReplace}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase == abi4.PhaseRequestBody {
			return abi4.EventResult{Verdict: abi4.VerdictDeny}, nil
		}
		return allowResult(), nil
	}
	h := newHarness(t, eng, bufferedOptions(BodyRequest, 1024), []byte(head), []byte(head+body), nil)
	h.closeWrite(t)
	backend := readBackendUntilClose(h)
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if len(clientBytes) != 0 {
		t.Fatalf("client received %d bytes of a denied message", len(clientBytes))
	}
	if got := <-backend; len(got) != 0 {
		t.Fatalf("backend received %d bytes of a denied message: %q", len(got), got)
	}
	out := h.wait(t)
	if !errors.Is(out.err, errDenied) || out.result.Close != CloseDenied {
		t.Fatalf("session = (%v, %v), want deny", out.err, out.result.Close)
	}
	if out.result.Tx != 0 || out.result.Rx != 0 {
		t.Fatalf("counted rx=%d tx=%d for a denied message", out.result.Rx, out.result.Tx)
	}
}

// TestBufferedOversizeForwardsNothing checks the declared-length refusal: a
// body above max_buffered_body is rejected before a body read and before the
// head is written.
func TestBufferedOversizeForwardsNothing(t *testing.T) {
	const limit = 64
	body := strings.Repeat("x", limit+1)
	head := "POST /large HTTP/1.1\r\nHost: example.test\r\nContent-Length: 65\r\n\r\n"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectBodyReplace}
	h := newHarness(t, eng, bufferedOptions(BodyRequest, limit), []byte(head), []byte(head+body), nil)
	h.closeWrite(t)
	backend := readBackendUntilClose(h)
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if len(clientBytes) != 0 {
		t.Fatalf("client received %d bytes of an oversize message", len(clientBytes))
	}
	if got := <-backend; len(got) != 0 {
		t.Fatalf("backend received %d bytes of an oversize message: %q", len(got), got)
	}
	out := h.wait(t)
	if !errors.Is(out.err, framer.ErrTooLarge) || out.result.Close != CloseFraming {
		t.Fatalf("session = (%v, %v), want framing oversize", out.err, out.result.Close)
	}
	for _, call := range eng.recorded() {
		if call.phase == abi4.PhaseRequestBody {
			t.Fatal("oversize body was dispatched to the guest")
		}
	}
}

// TestBufferedReplacementRewritesContentLength covers shorter, equal and
// longer replacements. Every non-Content-Length head byte must survive.
func TestBufferedReplacementRewritesContentLength(t *testing.T) {
	const head = "POST /json HTTP/1.1\r\nHost: example.test\r\nX-Keep: yes\r\nContent-Length: 5\r\n\r\n"
	const original = "hello"
	resp := "HTTP/1.1 204 No Content\r\n\r\n"
	for _, tc := range []struct {
		name string
		body string
	}{
		{"shorter", "bye"},
		{"equal", "HELLO"},
		{"longer", `{"masked":"value"}`},
		{"empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectBodyReplace}
			eng.handle = func(c fakeCall) (abi4.EventResult, error) {
				if c.phase == abi4.PhaseRequestBody {
					return abi4.EventResult{Verdict: abi4.VerdictAllow, BodyReplace: []byte(tc.body), BodyReplacePresent: true}, nil
				}
				return allowResult(), nil
			}
			h := newHarness(t, eng, bufferedOptions(BodyRequest, 1024), []byte(head), []byte(head+original), nil)
			h.closeWrite(t)
			gotReq, err := readOneRequest(h.backend)
			if err != nil {
				t.Fatalf("backend read: %v", err)
			}
			if _, err := h.backend.Write([]byte(resp)); err != nil {
				t.Fatalf("backend write: %v", err)
			}
			clientBytes, err := io.ReadAll(h.client)
			if err != nil {
				t.Fatalf("client read: %v", err)
			}
			if string(clientBytes) != resp {
				t.Fatalf("client received %q", clientBytes)
			}
			if out := h.wait(t); out.err != nil {
				t.Fatalf("session: %v", out.err)
			}
			wantHead := "POST /json HTTP/1.1\r\nHost: example.test\r\nX-Keep: yes\r\nContent-Length: " +
				strconv.Itoa(len(tc.body)) + "\r\n\r\n"
			want := append([]byte(wantHead), tc.body...)
			if !bytes.Equal(gotReq, want) {
				t.Fatalf("backend request\n got %q\nwant %q", gotReq, want)
			}
		})
	}
}

// TestBufferedEmptyAndBodilessMessages covers an empty request body and
// responses that cannot carry a body (HEAD, 204, 205, 304).
func TestBufferedEmptyAndBodilessMessages(t *testing.T) {
	for _, tc := range []struct {
		name   string
		req    string
		resp   string
		client string
	}{
		{
			name:   "empty request body",
			req:    "POST /empty HTTP/1.1\r\nHost: example.test\r\nContent-Length: 0\r\n\r\n",
			resp:   "HTTP/1.1 204 No Content\r\n\r\n",
			client: "HTTP/1.1 204 No Content\r\n\r\n",
		},
		{
			name:   "head response",
			req:    "HEAD /head HTTP/1.1\r\nHost: example.test\r\n\r\n",
			resp:   "HTTP/1.1 200 OK\r\nContent-Length: 99\r\n\r\n",
			client: "HTTP/1.1 200 OK\r\nContent-Length: 99\r\n\r\n",
		},
		{
			name:   "not modified",
			req:    "GET /cached HTTP/1.1\r\nHost: example.test\r\n\r\n",
			resp:   "HTTP/1.1 304 Not Modified\r\nContent-Length: 99\r\n\r\n",
			client: "HTTP/1.1 304 Not Modified\r\nContent-Length: 99\r\n\r\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectResponseHeaders | abi4.InspectResponseBody | abi4.InspectBodyReplace}
			h := newHarness(t, eng, bufferedOptions(BodyBoth, 1024), []byte(tc.req), []byte(tc.req), nil)
			h.closeWrite(t)
			gotReq, err := readOneRequest(h.backend)
			if err != nil {
				t.Fatalf("backend read: %v", err)
			}
			if string(gotReq) != tc.req {
				t.Fatalf("backend request %q, want %q", gotReq, tc.req)
			}
			if _, err := h.backend.Write([]byte(tc.resp)); err != nil {
				t.Fatalf("backend write: %v", err)
			}
			clientBytes, err := io.ReadAll(h.client)
			if err != nil {
				t.Fatalf("client read: %v", err)
			}
			if string(clientBytes) != tc.client {
				t.Fatalf("client received %q, want %q", clientBytes, tc.client)
			}
			if out := h.wait(t); out.err != nil {
				t.Fatalf("session: %v", out.err)
			}
			for _, call := range eng.recorded() {
				if call.phase == abi4.PhaseRequestBody || call.phase == abi4.PhaseResponseBody {
					t.Fatalf("body event emitted for an empty body: %+v", call)
				}
			}
		})
	}
}

// TestBufferedResponseReplacement exercises the response direction.
func TestBufferedResponseReplacement(t *testing.T) {
	req := "GET /download HTTP/1.1\r\nHost: example.test\r\n\r\n"
	resp := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 5\r\n\r\nhello"
	wantResp := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 6\r\n\r\nbye---"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectResponseBody | abi4.InspectBodyReplace}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase == abi4.PhaseResponseBody {
			return abi4.EventResult{Verdict: abi4.VerdictAllow, BodyReplace: []byte("bye---"), BodyReplacePresent: true}, nil
		}
		return allowResult(), nil
	}
	h := newHarness(t, eng, bufferedOptions(BodyResponse, 1024), []byte(req), []byte(req), nil)
	h.closeWrite(t)
	gotReq, err := readOneRequest(h.backend)
	if err != nil {
		t.Fatalf("backend read: %v", err)
	}
	if string(gotReq) != req {
		t.Fatalf("backend request %q", gotReq)
	}
	if _, err := h.backend.Write([]byte(resp)); err != nil {
		t.Fatalf("backend write: %v", err)
	}
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != wantResp {
		t.Fatalf("client received %q, want %q", clientBytes, wantResp)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session: %v", out.err)
	}
}

// TestBufferedRejectsMutationAndBadReplacement covers policy errors that must
// close before the head is written.
func TestBufferedRejectsMutationAndBadReplacement(t *testing.T) {
	head := "POST /bad HTTP/1.1\r\nHost: example.test\r\nContent-Length: 4\r\n\r\n"
	for _, tc := range []struct {
		name   string
		result abi4.EventResult
		want   error
	}{
		{"same-length mutation", abi4.EventResult{Verdict: abi4.VerdictAllow, Mutation: []byte("xxxx"), MutationPresent: true}, errBufferedMutation},
		{"oversize replacement", abi4.EventResult{Verdict: abi4.VerdictAllow, BodyReplace: []byte(strings.Repeat("y", 65)), BodyReplacePresent: true}, framer.ErrTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectBodyReplace}
			eng.handle = func(c fakeCall) (abi4.EventResult, error) {
				if c.phase == abi4.PhaseRequestBody {
					return tc.result, nil
				}
				return allowResult(), nil
			}
			h := newHarness(t, eng, bufferedOptions(BodyRequest, 64), []byte(head), []byte(head+"body"), nil)
			h.closeWrite(t)
			backend := readBackendUntilClose(h)
			clientBytes, _ := io.ReadAll(h.client)
			if len(clientBytes) != 0 {
				t.Fatalf("client received %d bytes", len(clientBytes))
			}
			if got := <-backend; len(got) != 0 {
				t.Fatalf("backend received %d bytes: %q", len(got), got)
			}
			if out := h.wait(t); !errors.Is(out.err, tc.want) {
				t.Fatalf("session error = %v, want %v", out.err, tc.want)
			}
		})
	}
}

// TestBufferedAdapterBoundaries checks the memory boundary and the head
// rewriter directly, including a reader that must not be touched.
func TestBufferedAdapterBoundaries(t *testing.T) {
	const head = "POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 4\r\n\r\n"
	reader := &countReader{data: []byte("body")}
	r := newConnReader(reader, nil, nil)
	a, err := newBufferedAdapter([]byte(head), r, framer.Framing{Kind: framer.Identity, Length: 4}, 4)
	if err != nil {
		t.Fatalf("adapter: %v", err)
	}
	unit, err := a.Next(nil)
	if err != nil || string(unit.Wire) != "body" || unit.Flags != abi4.FlagFirst|abi4.FlagLast {
		t.Fatalf("unit = (%q, %b, %v)", unit.Wire, unit.Flags, err)
	}
	if _, err := a.Next(nil); err != io.EOF {
		t.Fatalf("second Next = %v, want EOF", err)
	}
	if err := a.Replace(Decision{BodyReplace: []byte("12345"), BodyReplacePresent: true}); !errors.Is(err, framer.ErrTooLarge) {
		t.Fatalf("oversize replacement = %v", err)
	}

	// A larger limit allows a longer replacement; only the Content-Length
	// value changes in the forwarded head.
	r = newConnReader(bytes.NewReader([]byte("body")), nil, nil)
	a, err = newBufferedAdapter([]byte(head), r, framer.Framing{Kind: framer.Identity, Length: 4}, 64)
	if err != nil {
		t.Fatalf("adapter: %v", err)
	}
	if _, err := a.Next(nil); err != nil {
		t.Fatalf("Next: %v", err)
	}
	if err := a.Replace(Decision{BodyReplace: []byte("longer body"), BodyReplacePresent: true}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if got := string(a.Body()); got != "longer body" {
		t.Fatalf("body = %q", got)
	}
	if got := a.Head(); !bytes.Contains(got, []byte("Content-Length: 11\r\n")) {
		t.Fatalf("head = %q", got)
	}

	// One byte above the limit is refused before any read.
	touched := &countReader{}
	r = newConnReader(touched, nil, nil)
	if _, err := newBufferedAdapter([]byte(head), r, framer.Framing{Kind: framer.Identity, Length: 5}, 4); !errors.Is(err, framer.ErrTooLarge) {
		t.Fatalf("oversize adapter = %v", err)
	}
	if touched.reads != 0 {
		t.Fatalf("oversize adapter read %d times", touched.reads)
	}

	// A short body is a framing error and produces no unit.
	r = newConnReader(bytes.NewReader([]byte("bo")), nil, nil)
	a, err = newBufferedAdapter([]byte(head), r, framer.Framing{Kind: framer.Identity, Length: 4}, 4)
	if err != nil {
		t.Fatalf("adapter: %v", err)
	}
	if _, err := a.Next(nil); !errors.Is(err, framer.ErrFraming) {
		t.Fatalf("short body = %v", err)
	}
}

func TestContentLengthSpan(t *testing.T) {
	for _, tc := range []struct {
		name      string
		head      string
		wantValue string
		wantOK    bool
	}{
		{name: "plain", head: "POST / HTTP/1.1\r\nContent-Length: 12\r\n\r\n", wantValue: "12", wantOK: true},
		{name: "case and spaces", head: "POST / HTTP/1.1\r\ncontent-length:   7  \r\n\r\n", wantValue: "7", wantOK: true},
		{name: "missing", head: "GET / HTTP/1.1\r\nHost: x\r\n\r\n", wantOK: false},
		{name: "partial match", head: "POST / HTTP/1.1\r\nX-Content-Length: 4\r\n\r\n", wantOK: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start, end, ok := contentLengthSpan([]byte(tc.head))
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if got := tc.head[start:end]; got != tc.wantValue {
				t.Fatalf("value = %q, want %q", got, tc.wantValue)
			}
		})
	}
}

type countReader struct {
	data  []byte
	reads int
}

func (r *countReader) Read(p []byte) (int, error) {
	r.reads++
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// BenchmarkBufferedBody measures the accumulate-and-replace step at the three
// sizes used by the P2d cost table. It isolates the adapter; the engine call and
// the socket round trip are measured by the proxy benchmarks.
func BenchmarkBufferedBody(b *testing.B) {
	for _, size := range []int{4 << 10, 32 << 10, 256 << 10} {
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			head := "POST /bench HTTP/1.1\r\nHost: example.test\r\nContent-Length: " +
				strconv.Itoa(size) + "\r\n\r\n"
			body := bytes.Repeat([]byte("a"), size)
			replacement := bytes.Repeat([]byte("b"), size)
			b.ReportAllocs()
			b.SetBytes(int64(size))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				r := newConnReader(bytes.NewReader(body), nil, nil)
				a, err := newBufferedAdapter([]byte(head), r, framer.Framing{Kind: framer.Identity, Length: int64(size)}, int64(size))
				if err != nil {
					b.Fatal(err)
				}
				unit, err := a.Next(nil)
				if err != nil || len(unit.Wire) != size {
					b.Fatalf("Next = (%d, %v)", len(unit.Wire), err)
				}
				if err := a.Replace(Decision{BodyReplace: replacement, BodyReplacePresent: true}); err != nil {
					b.Fatal(err)
				}
				if got := a.Head(); !bytes.Contains(got, []byte(strconv.Itoa(size))) {
					b.Fatalf("head = %q", got)
				}
			}
		})
	}
}
