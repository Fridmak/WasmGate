package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
	"wasmgate/internal/proxy/redact"
)

// spanRecords encodes OUT section 9 records: consecutive little-endian
// {off u32, len u32} pairs. pairs alternates offsets and lengths.
func spanRecords(pairs ...uint32) []byte {
	if len(pairs)%2 != 0 {
		panic("spanRecords requires offset/length pairs")
	}
	out := make([]byte, 0, 4*len(pairs))
	for _, v := range pairs {
		out = binary.LittleEndian.AppendUint32(out, v)
	}
	return out
}

// readBackendRequestAndReply reads one declared-length request at the backend,
// writes resp back, and returns the exact request bytes.
func readBackendRequestAndReply(t *testing.T, h *harness, resp string) []byte {
	t.Helper()
	req, err := readOneRequest(h.backend)
	if err != nil {
		t.Fatalf("backend read: %v", err)
	}
	if _, err := h.backend.Write([]byte(resp)); err != nil {
		t.Fatalf("backend write: %v", err)
	}
	return req
}

// TestSessionRedactFramedBody masks a fresh request range in place: the backend
// sees the same body length with only the named bytes changed.
func TestSessionRedactFramedBody(t *testing.T) {
	const (
		head = "POST /redact HTTP/1.1\r\nHost: example.test\r\nContent-Length: 32\r\n\r\n"
		body = "secret = hunter2; keep = visible"
		resp = "HTTP/1.1 204 No Content\r\n\r\n"
	)
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase == abi4.PhaseRequestBody {
			return abi4.EventResult{Verdict: abi4.VerdictAllow, Spans: spanRecords(9, 7), SpansPresent: true}, nil
		}
		return allowResult(), nil
	}
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest, Mutation: MutationRedact},
		[]byte(head), []byte(head+body), nil)
	h.closeWrite(t)

	got := readBackendRequestAndReply(t, h, resp)
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != resp {
		t.Fatalf("client received %q, want %q", clientBytes, resp)
	}
	if want := head + "secret = *******; keep = visible"; string(got) != want {
		t.Fatalf("backend request\n got %q\nwant %q", got, want)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
}

// TestSessionRedactChunkedBody masks decoded payload bytes only: chunk-size
// lines and CRLF stay intact, so the forwarded body is still valid chunked.
func TestSessionRedactChunkedBody(t *testing.T) {
	const (
		head = "POST /up HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\n"
		body = "4\r\nabcd\r\n3\r\nefg\r\n0\r\n\r\n"
		resp = "HTTP/1.1 204 No Content\r\n\r\n"
	)
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase == abi4.PhaseRequestBody && len(c.block) > 0 {
			return abi4.EventResult{
				Verdict:      abi4.VerdictAllow,
				Spans:        spanRecords(0, uint32(len(c.block))),
				SpansPresent: true,
			}, nil
		}
		return allowResult(), nil
	}
	h := newHarness(t, eng, Options{
		HeadPolicy: HeadEach, Body: BodyRequest, Chunked: true, Mutation: MutationRedact,
	}, []byte(head), []byte(head), nil)

	backend := make(chan []byte, 1)
	go func() {
		raw, err := readUntil(h.backend, "0\r\n\r\n")
		if err != nil {
			backend <- nil
			return
		}
		backend <- raw
		_, _ = h.backend.Write([]byte(resp))
	}()

	if _, err := io.WriteString(h.client, body); err != nil {
		t.Fatalf("client write: %v", err)
	}
	h.closeWrite(t)
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != resp {
		t.Fatalf("client received %q, want %q", clientBytes, resp)
	}
	got := <-backend
	if want := head + "4\r\n****\r\n3\r\n***\r\n0\r\n\r\n"; string(got) != want {
		t.Fatalf("backend request\n got %q\nwant %q", got, want)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
}

// TestSessionRedactBufferedBody masks the single First|Last unit without
// rewriting Content-Length: a span mask preserves the buffered body length.
func TestSessionRedactBufferedBody(t *testing.T) {
	const (
		head = "POST /buffered HTTP/1.1\r\nHost: example.test\r\nContent-Length: 10\r\n\r\n"
		body = "top-secret"
		resp = "HTTP/1.1 204 No Content\r\n\r\n"
	)
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase == abi4.PhaseRequestBody {
			return abi4.EventResult{Verdict: abi4.VerdictAllow, Spans: spanRecords(0, 3), SpansPresent: true}, nil
		}
		return allowResult(), nil
	}
	h := newHarness(t, eng, Options{
		HeadPolicy: HeadEach, Body: BodyRequest, BodyMode: BodyBuffered,
		MaxBufferedBody: 1024, Mutation: MutationRedact,
	}, []byte(head), []byte(head+body), nil)
	h.closeWrite(t)

	got := readBackendRequestAndReply(t, h, resp)
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != resp {
		t.Fatalf("client received %q, want %q", clientBytes, resp)
	}
	if want := head + "***-secret"; string(got) != want {
		t.Fatalf("backend request\n got %q\nwant %q", got, want)
	}
	var bodyCalls int
	for _, call := range eng.recorded() {
		if call.phase == abi4.PhaseRequestBody {
			bodyCalls++
			if call.flags != abi4.FlagFirst|abi4.FlagLast {
				t.Fatalf("buffered body flags = %b, want First|Last", call.flags)
			}
		}
	}
	if bodyCalls != 1 {
		t.Fatalf("buffered body events = %d, want 1", bodyCalls)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
}

// TestSessionRedactFirstPathBody checks the one-exchange path: spans mask the
// request bytes already read before the dial, so the backend only sees the
// masked body.
func TestSessionRedactFirstPathBody(t *testing.T) {
	const (
		head = "POST /first HTTP/1.1\r\nHost: example.test\r\nContent-Length: 10\r\n\r\n"
		body = "top-secret"
		resp = "HTTP/1.1 204 No Content\r\n\r\n"
	)
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase == abi4.PhaseRequestBody {
			if string(c.block) != body {
				t.Errorf("guest body = %q, want the unmasked unit %q", c.block, body)
			}
			return abi4.EventResult{
				Verdict:      abi4.VerdictAllow,
				Spans:        spanRecords(0, uint32(len(c.block))),
				SpansPresent: true,
			}, nil
		}
		return allowResult(), nil
	}
	h := newHarness(t, eng, Options{HeadPolicy: HeadFirst, Body: BodyRequest, Mutation: MutationRedact},
		[]byte(head), []byte(head+body), nil)
	h.closeWrite(t)

	got := readBackendRequestAndReply(t, h, resp)
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if string(clientBytes) != resp {
		t.Fatalf("client received %q, want %q", clientBytes, resp)
	}
	if want := head + "**********"; string(got) != want {
		t.Fatalf("backend request\n got %q\nwant %q", got, want)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
}

// TestSessionSpansRequireRedactPolicy proves that span records outside
// mutation_policy redact close the connection before any body byte and never
// mask a payload.
func TestSessionSpansRequireRedactPolicy(t *testing.T) {
	const (
		head = "POST /policy HTTP/1.1\r\nHost: example.test\r\nContent-Length: 10\r\n\r\n"
		body = "top-secret"
	)
	for _, tc := range []struct {
		name     string
		mutation MutationMode
	}{
		{"none", MutationNone},
		{"replace", MutationReplace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
			eng.handle = func(c fakeCall) (abi4.EventResult, error) {
				if c.phase == abi4.PhaseRequestBody {
					return abi4.EventResult{Verdict: abi4.VerdictAllow, Spans: spanRecords(0, 3), SpansPresent: true}, nil
				}
				return allowResult(), nil
			}
			h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest, Mutation: tc.mutation},
				[]byte(head), []byte(head+body), nil)
			h.closeWrite(t)
			backend := readBackendUntilClose(h)
			clientBytes, err := io.ReadAll(h.client)
			if err != nil {
				t.Fatalf("client read: %v", err)
			}
			if len(clientBytes) != 0 {
				t.Fatalf("client received %d bytes of a refused message", len(clientBytes))
			}
			if got := <-backend; string(got) != head {
				t.Fatalf("backend received %q, want only the allowed head", got)
			}
			if out := h.wait(t); !errors.Is(out.err, errSpansPolicy) {
				t.Fatalf("session error = %v, want %v", out.err, errSpansPolicy)
			}
		})
	}
}

// TestSessionRedactRefusesFramedEffects covers the framed path exclusivity:
// mutation_policy redact accepts spans only.
func TestSessionRedactRefusesFramedEffects(t *testing.T) {
	const (
		head = "POST /effects HTTP/1.1\r\nHost: example.test\r\nContent-Length: 10\r\n\r\n"
		body = "top-secret"
	)
	for _, tc := range []struct {
		name   string
		result abi4.EventResult
		want   error
	}{
		{
			"mutation",
			abi4.EventResult{Verdict: abi4.VerdictAllow, Mutation: []byte("TOP-SECRET"), MutationPresent: true},
			errMutationPolicy,
		},
		{
			"body replace",
			abi4.EventResult{Verdict: abi4.VerdictAllow, BodyReplace: []byte("x"), BodyReplacePresent: true},
			errBodyReplacePolicy,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
			eng.handle = func(c fakeCall) (abi4.EventResult, error) {
				if c.phase == abi4.PhaseRequestBody {
					return tc.result, nil
				}
				return allowResult(), nil
			}
			h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest, Mutation: MutationRedact},
				[]byte(head), []byte(head+body), nil)
			h.closeWrite(t)
			backend := readBackendUntilClose(h)
			clientBytes, err := io.ReadAll(h.client)
			if err != nil {
				t.Fatalf("client read: %v", err)
			}
			if len(clientBytes) != 0 {
				t.Fatalf("client received %d bytes of a refused message", len(clientBytes))
			}
			if got := <-backend; string(got) != head {
				t.Fatalf("backend received %q, want only the allowed head", got)
			}
			if out := h.wait(t); !errors.Is(out.err, tc.want) {
				t.Fatalf("session error = %v, want %v", out.err, tc.want)
			}
		})
	}
}

// TestSessionRedactRefusesBufferedEffects covers the buffered path exclusivity:
// no replacement of either kind is applied and the withheld head stays
// unsent.
func TestSessionRedactRefusesBufferedEffects(t *testing.T) {
	const (
		head = "POST /buffered HTTP/1.1\r\nHost: example.test\r\nContent-Length: 10\r\n\r\n"
		body = "top-secret"
	)
	for _, tc := range []struct {
		name   string
		result abi4.EventResult
		want   error
	}{
		{
			"mutation",
			abi4.EventResult{Verdict: abi4.VerdictAllow, Mutation: []byte("TOP-SECRET"), MutationPresent: true},
			errBufferedMutation,
		},
		{
			"body replace",
			abi4.EventResult{Verdict: abi4.VerdictAllow, BodyReplace: []byte("x"), BodyReplacePresent: true},
			errBodyReplacePolicy,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
			eng.handle = func(c fakeCall) (abi4.EventResult, error) {
				if c.phase == abi4.PhaseRequestBody {
					return tc.result, nil
				}
				return allowResult(), nil
			}
			h := newHarness(t, eng, Options{
				HeadPolicy: HeadEach, Body: BodyRequest, BodyMode: BodyBuffered,
				MaxBufferedBody: 1024, Mutation: MutationRedact,
			}, []byte(head), []byte(head+body), nil)
			h.closeWrite(t)
			backend := readBackendUntilClose(h)
			clientBytes, err := io.ReadAll(h.client)
			if err != nil {
				t.Fatalf("client read: %v", err)
			}
			if len(clientBytes) != 0 {
				t.Fatalf("client received %d bytes of a refused message", len(clientBytes))
			}
			if got := <-backend; len(got) != 0 {
				t.Fatalf("backend received %d bytes of a refused message: %q", len(got), got)
			}
			if out := h.wait(t); !errors.Is(out.err, tc.want) {
				t.Fatalf("session error = %v, want %v", out.err, tc.want)
			}
		})
	}
}

// TestSessionRedactEmptySpansAllow proves that an allow result without span
// records passes the original body through unchanged.
func TestSessionRedactEmptySpansAllow(t *testing.T) {
	const (
		head = "POST /plain HTTP/1.1\r\nHost: example.test\r\nContent-Length: 10\r\n\r\n"
		body = "top-secret"
		resp = "HTTP/1.1 204 No Content\r\n\r\n"
	)
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest, Mutation: MutationRedact},
		[]byte(head), []byte(head+body), nil)
	h.closeWrite(t)

	got := readBackendRequestAndReply(t, h, resp)
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if want := head + body; string(got) != want {
		t.Fatalf("backend request\n got %q\nwant %q", got, want)
	}
	if string(clientBytes) != resp {
		t.Fatalf("client received %q, want %q", clientBytes, resp)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
}

// TestSessionRedactInvalidSpansClose proves that redact.ApplySpans errors are
// returned by the session and no masked or unmasked body byte is forwarded.
func TestSessionRedactInvalidSpansClose(t *testing.T) {
	const (
		head = "POST /bad-span HTTP/1.1\r\nHost: example.test\r\nContent-Length: 10\r\n\r\n"
		body = "top-secret"
	)
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase == abi4.PhaseRequestBody {
			return abi4.EventResult{Verdict: abi4.VerdictAllow, Spans: spanRecords(9, 2), SpansPresent: true}, nil
		}
		return allowResult(), nil
	}
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest, Mutation: MutationRedact},
		[]byte(head), []byte(head+body), nil)
	h.closeWrite(t)
	backend := readBackendUntilClose(h)
	clientBytes, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if len(clientBytes) != 0 {
		t.Fatalf("client received %d bytes of a refused message", len(clientBytes))
	}
	if got := <-backend; string(got) != head {
		t.Fatalf("backend received %q, want only the allowed head", got)
	}
	if out := h.wait(t); !errors.Is(out.err, redact.ErrSpans) {
		t.Fatalf("session error = %v, want %v", out.err, redact.ErrSpans)
	}
}

// TestNewRedactValidation pins the load-time rules of mutation_policy redact:
// a body policy is required and SSE events cannot carry span records.
func TestNewRedactValidation(t *testing.T) {
	eng := &fakeEngine{}
	t.Run("requires body policy", func(t *testing.T) {
		o := Options{HeadPolicy: HeadEach, Mutation: MutationRedact}
		defaults(&o)
		if _, err := New(context.Background(), eng, o, 1, nil); err == nil {
			t.Fatal("New accepted mutation_policy redact without a body policy")
		}
	})
	t.Run("sse", func(t *testing.T) {
		o := Options{HeadPolicy: HeadEach, Body: BodyResponse, Mutation: MutationRedact, SSE: true}
		defaults(&o)
		if _, err := New(context.Background(), eng, o, 1, nil); !errors.Is(err, errSpansSSE) {
			t.Fatalf("New = %v, want %v", err, errSpansSSE)
		}
	})
}

// TestAdaptersFreshMapping covers the payload-to-wire mapping each adapter
// reports after one unit. It is the contract span masking is built on.
func TestAdaptersFreshMapping(t *testing.T) {
	t.Run("framed", func(t *testing.T) {
		a, err := newFramedAdapter(newConnReader(bytes.NewReader([]byte("hello")), nil, nil),
			framer.Framing{Kind: framer.Identity, Length: 5}, framer.Limits{MaxBody: 16}, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		unit, err := a.Next(make([]byte, 8))
		if err != nil {
			t.Fatal(err)
		}
		want := []framer.WireSpan{{Wire: 0, Payload: 0, Len: len(unit.Payload)}}
		if got := a.FreshMapping(); len(got) != 1 || got[0] != want[0] {
			t.Fatalf("framed mapping = %+v, want %+v", got, want)
		}
	})
	t.Run("head only", func(t *testing.T) {
		a, err := newHeadOnlyAdapter(newConnReader(bytes.NewReader([]byte("hello")), nil, nil),
			framer.Framing{Kind: framer.Identity, Length: 5}, framer.Limits{MaxBody: 16})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Next(make([]byte, 8)); err != nil {
			t.Fatal(err)
		}
		if got := a.FreshMapping(); got != nil {
			t.Fatalf("head-only mapping = %+v, want nil", got)
		}
	})
	t.Run("buffered", func(t *testing.T) {
		const head = "POST / HTTP/1.1\r\nContent-Length: 5\r\n\r\n"
		a, err := newBufferedAdapter([]byte(head),
			newConnReader(bytes.NewReader([]byte("hello")), nil, nil),
			framer.Framing{Kind: framer.Identity, Length: 5}, 16)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Next(nil); err != nil {
			t.Fatal(err)
		}
		want := framer.WireSpan{Wire: 0, Payload: 0, Len: 5}
		if got := a.FreshMapping(); len(got) != 1 || got[0] != want {
			t.Fatalf("buffered mapping = %+v, want %+v", got, want)
		}
	})
	t.Run("chunked", func(t *testing.T) {
		const wire = "5\r\nhello\r\n0\r\n\r\n"
		a, err := newChunkedAdapter(newConnReader(bytes.NewReader([]byte(wire)), nil, nil),
			framer.Limits{MaxBody: 64, MaxUnit: 64}, false)
		if err != nil {
			t.Fatal(err)
		}
		unit, err := a.Next(make([]byte, 64))
		if err != nil {
			t.Fatal(err)
		}
		want := framer.WireSpan{Wire: a.PayloadOffset(), Payload: 0, Len: len(unit.Payload)}
		if got := a.FreshMapping(); len(got) != 1 || got[0] != want {
			t.Fatalf("chunked mapping = %+v, want %+v", got, want)
		}
	})
}
