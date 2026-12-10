package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
)

// shortReader returns at most n bytes per Read.
type shortReader struct {
	data []byte
	n    int
}

func (r *shortReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	if len(p) > r.n {
		p = p[:r.n]
	}
	if len(p) > len(r.data) {
		p = p[:len(r.data)]
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// encodeChunks splits payload into random chunk sizes.
func encodeChunks(payload []byte, next func(int) int) []byte {
	var out bytes.Buffer
	for len(payload) > 0 {
		n := next(9) + 1
		if n > len(payload) {
			n = len(payload)
		}
		fmt.Fprintf(&out, "%x\r\n", n)
		out.Write(payload[:n])
		out.WriteString("\r\n")
		payload = payload[n:]
	}
	out.WriteString("0\r\n\r\n")
	return out.Bytes()
}

// TestChunkedPayloadMapping proves I3.1 for the chunked adapter: every payload
// byte maps to exactly one wire byte, and a same-length replacement changes
// only the mapped payload bytes. Chunk sizes are never rewritten.
func TestChunkedPayloadMapping(t *testing.T) {
	rng := uint64(0xc0ffee)
	next := func(n int) int {
		rng = rng*6364136223846793005 + 1442695040888963407
		return int((rng >> 33) % uint64(n))
	}
	for iter := 0; iter < 200; iter++ {
		size := next(300)
		payload := make([]byte, size)
		for i := range payload {
			payload[i] = byte(next(256))
		}
		wireIn := encodeChunks(payload, next)
		readSize := next(7) + 1
		bufSize := next(57) + 8
		src := &shortReader{data: append([]byte(nil), wireIn...), n: readSize}
		adapter, err := newChunkedAdapter(newConnReader(src, nil, nil), framer.Limits{MaxBody: 1 << 20, MaxUnit: bufSize}, true)
		if err != nil {
			t.Fatalf("iter %d: adapter: %v", iter, err)
		}
		buf := make([]byte, bufSize)
		var (
			wireOut    []byte
			payloadOut []byte
			mapping    []int
		)
		for {
			unit, err := adapter.Next(buf)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("iter %d: next: %v", iter, err)
			}
			off := adapter.PayloadOffset()
			if off < 0 || off+len(unit.Payload) > len(unit.Wire) {
				t.Fatalf("iter %d: payload view outside wire", iter)
			}
			if !bytes.Equal(unit.Payload, unit.Wire[off:off+len(unit.Payload)]) {
				t.Fatalf("iter %d: payload is not the wire sub-slice", iter)
			}
			if len(unit.Payload) > 0 {
				if err := adapter.Replace(Decision{Mutation: upperASCII(unit.Payload), MutationPresent: true}); err != nil {
					t.Fatalf("iter %d: replace: %v", iter, err)
				}
			}
			if unit.Flags&abi4.FlagTruncated != 0 {
				t.Fatalf("iter %d: unexpected truncated unit", iter)
			}
			wireBase := len(wireOut)
			for i := range unit.Payload {
				mapping = append(mapping, wireBase+off+i)
			}
			wireOut = append(wireOut, unit.Wire...)
			payloadOut = append(payloadOut, unit.Payload...)
		}
		if len(mapping) != len(payload) {
			t.Fatalf("iter %d: mapping covers %d payload bytes, want %d", iter, len(mapping), len(payload))
		}
		for i, w := range mapping {
			if w < 0 || w >= len(wireOut) {
				t.Fatalf("iter %d: mapping %d outside wire", iter, w)
			}
			if i > 0 && mapping[i] <= mapping[i-1] {
				t.Fatalf("iter %d: mapping is not strictly increasing", iter)
			}
			if wireOut[w] != upperASCII(payloadOut[i : i+1])[0] {
				t.Fatalf("iter %d: mapped wire byte %d does not hold the replacement", iter, w)
			}
		}
		// Every byte outside the mapped payload positions must be the exact
		// input byte: chunk size lines and CRLF are never rewritten.
		mapped := make(map[int]bool, len(mapping))
		for _, w := range mapping {
			mapped[w] = true
		}
		if len(wireOut) != len(wireIn) {
			t.Fatalf("iter %d: wire length changed: %d != %d", iter, len(wireOut), len(wireIn))
		}
		for i := range wireIn {
			if mapped[i] {
				if wireOut[i] != upperASCII(wireIn[i : i+1])[0] {
					t.Fatalf("iter %d: payload byte %d not replaced", iter, i)
				}
				continue
			}
			if wireOut[i] != wireIn[i] {
				t.Fatalf("iter %d: framing byte %d changed", iter, i)
			}
		}
		if !bytes.Equal(payloadOut, upperASCII(payload)) {
			t.Fatalf("iter %d: decoded payload differs", iter)
		}
	}
}

// readUntil reads from c until marker appears in the accumulated bytes.
func readUntil(c net.Conn, marker string) ([]byte, error) {
	var buf []byte
	tmp := make([]byte, 4096)
	for !bytes.Contains(buf, []byte(marker)) {
		n, err := c.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			return buf, err
		}
	}
	return buf, nil
}

// TestChunkedMutationIntegration exercises a chunked upload and download with
// body_policy both and mutation_policy replace: the peer sees the exact input
// except the replaced payload bytes.
func TestChunkedMutationIntegration(t *testing.T) {
	reqHead := "POST /up HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\n"
	reqBody := "4\r\nabcd\r\n3\r\nefg\r\n0\r\n\r\n"
	respHead := "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n"
	respBody := "5\r\nhello\r\n0\r\n\r\n"

	eng := &fakeEngine{
		plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody |
			abi4.InspectResponseHeaders | abi4.InspectResponseBody,
		handle: func(call fakeCall) (abi4.EventResult, error) {
			if call.phase == abi4.PhaseRequestBody || call.phase == abi4.PhaseResponseBody {
				return abi4.EventResult{
					Verdict:         abi4.VerdictAllow,
					Mutation:        upperASCII(call.block),
					MutationPresent: true,
				}, nil
			}
			return allowResult(), nil
		},
	}
	h := newHarness(t, eng, Options{
		HeadPolicy: HeadEach,
		Body:       BodyBoth,
		Chunked:    true,
		Mutation:   MutationReplace,
	}, []byte(reqHead), []byte(reqHead), nil)

	backend := make(chan []byte, 1)
	go func() {
		raw, err := readUntil(h.backend, "0\r\n\r\n")
		if err != nil {
			backend <- nil
			return
		}
		backend <- raw
		_, _ = h.backend.Write([]byte(respHead + respBody))
	}()

	if _, err := h.client.Write([]byte(reqBody)); err != nil {
		t.Fatalf("client write: %v", err)
	}
	h.closeWrite(t)
	gotClient, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	gotBackend := <-backend
	if want := reqHead + "4\r\nABCD\r\n3\r\nEFG\r\n0\r\n\r\n"; string(gotBackend) != want {
		t.Fatalf("backend received %q, want %q", gotBackend, want)
	}
	if want := respHead + "5\r\nHELLO\r\n0\r\n\r\n"; string(gotClient) != want {
		t.Fatalf("client received %q, want %q", gotClient, want)
	}
	out := h.wait(t)
	if out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
	var reqBodyEvents, respBodyEvents int
	for _, call := range eng.recorded() {
		switch call.phase {
		case abi4.PhaseRequestBody:
			reqBodyEvents++
		case abi4.PhaseResponseBody:
			respBodyEvents++
		case abi4.PhaseRequestHeaders, abi4.PhaseResponseHeaders,
			abi4.PhaseOpaqueStream, abi4.PhaseSSEEvent:
			// Not counted here.
		}
	}
	if reqBodyEvents == 0 || respBodyEvents == 0 {
		t.Fatalf("body events = %d request, %d response, want both", reqBodyEvents, respBodyEvents)
	}
}

// TestChunkedTerminatorReachesRealEngine replays a chunked request through a
// real abi4.Engine. The terminal zero-length Last unit is meaningful and must
// not be rejected as an empty event; the fakeEngine used by the other chunked
// tests accepts anything, which is exactly how that regression stayed hidden.
func TestChunkedTerminatorReachesRealEngine(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join("..", "..", "..", "plugins", "rust", "examples", "http_body_guard", "http_body_guard.wasm")
	eng, err := abi4.LoadFile(ctx, path, abi4.Options{
		Plan:    abi4.InspectRequestHeaders | abi4.InspectRequestBody | abi4.InspectResponseHeaders | abi4.InspectResponseBody,
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("load guest: %v", err)
	}
	defer eng.Close(ctx)

	head := "POST /up HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\n"
	body := "5\r\nhello\r\n0\r\n\r\n"
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest, Chunked: true}, []byte(head), []byte(head), nil)

	backend := make(chan []byte, 1)
	go func() {
		raw, _ := readUntil(h.backend, "0\r\n\r\n")
		backend <- raw
		_, _ = h.backend.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"))
	}()

	if _, err := h.client.Write([]byte(body)); err != nil {
		t.Fatalf("client write: %v", err)
	}
	h.closeWrite(t)
	if _, err := io.ReadAll(h.client); err != nil {
		t.Fatalf("client read: %v", err)
	}
	if got := <-backend; string(got) != head+body {
		t.Fatalf("backend received %q, want %q", got, head+body)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}
}

// TestChunkedTeWithContentLengthRejected checks I3.3 at the session boundary:
// both directions refuse the ambiguous framing before a dial or a body read.
func TestChunkedTeWithContentLengthRejected(t *testing.T) {
	req := "POST / HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\nContent-Length: 4\r\n\r\n"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders}
	sess, err := New(context.Background(), eng, Options{
		HeadPolicy: HeadEach, MaxHeader: 4096, MaxBody: 1 << 20,
		InspectTimeout: time.Second, Chunked: true,
	}, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	verdict, err := sess.PrepareRequest(context.Background(), []byte(req), nil)
	if !errors.Is(err, framer.ErrFraming) {
		t.Fatalf("PrepareRequest = %d, %v; want ErrFraming", verdict, err)
	}
}

// upperASCII uppercases ASCII letters byte by byte. bytes.ToUpper decodes
// UTF-8 and can change the length of arbitrary binary payloads.
func upperASCII(p []byte) []byte {
	out := append([]byte(nil), p...)
	for i, c := range out {
		if c >= 'a' && c <= 'z' {
			out[i] = c - 'a' + 'A'
		}
	}
	return out
}
