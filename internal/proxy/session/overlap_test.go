package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	abi4 "wasmgate/internal/plugin/abi4/engine"
)

// overlapSecret returns a distinctive L-byte secret for the exhaustive split
// matrix. Repeating ASCII letters keeps the fixture readable and makes an
// accidental substring match impossible.
func overlapSecret(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte('A' + i%26)
	}
	return out
}

// detectOverlap runs one chunk sequence through dispatchBodyUnit with a fake
// guest that denies when the concatenation of overlap and fresh contains
// secret. It reports whether the guest denied and the bytes the session would
// forward before the deny (the fresh blocks, never the overlap).
func detectOverlap(t *testing.T, secret []byte, overlap int, parts []int) (bool, []byte) {
	t.Helper()
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		combined := make([]byte, 0, len(c.overlap)+len(c.block))
		combined = append(combined, c.overlap...)
		combined = append(combined, c.block...)
		if bytes.Contains(combined, secret) {
			return abi4.EventResult{Verdict: abi4.VerdictDeny}, nil
		}
		return allowResult(), nil
	}
	o := Options{HeadPolicy: HeadEach, Body: BodyRequest, Overlap: overlap, InspectTimeout: time.Second}
	defaults(&o)
	sess, err := New(context.Background(), eng, o, 1, nil)
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	var forwarded []byte
	pos := 0
	detected := false
	for i, size := range parts {
		flags := abi4.Flags(0)
		if i == 0 {
			flags |= abi4.FlagFirst
		}
		if i == len(parts)-1 {
			flags |= abi4.FlagLast
		}
		_, err := sess.dispatchBodyUnit(context.Background(), abi4.PhaseRequestBody, dirRequest, secret[pos:pos+size], flags)
		if errors.Is(err, errDenied) {
			detected = true
			break
		}
		if err != nil {
			t.Fatalf("dispatch: %v", err)
		}
		forwarded = append(forwarded, secret[pos:pos+size]...)
		pos += size
	}
	if !detected && pos != len(secret) {
		t.Fatalf("missed case forwarded %d of %d bytes", pos, len(secret))
	}
	return detected, forwarded
}

// overlapMissModel predicts a miss from the matrix shape: the guest sees the
// whole secret only when the window covers every earlier byte, so a split is
// detected exactly when overlap >= len(secret) - len(lastPart).
func overlapMissModel(secretLen, overlap, lastPart int) bool {
	return overlap < secretLen-lastPart
}

// TestOverlapExhaustiveSplitDetection covers every 2-way and 3-way split of
// secrets of 8, 16, 24 and 32 bytes at overlap 0, L-1, L and the ABI maximum.
// It asserts complete detection once overlap >= L-1, the exact miss count of
// the model below that bound, and that only fresh bytes are forwarded.
func TestOverlapExhaustiveSplitDetection(t *testing.T) {
	totalCases, totalMisses := 0, 0
	missesByOverlap := make(map[int]int)
	for _, length := range []int{8, 16, 24, 32} {
		secret := overlapSecret(length)
		for _, overlap := range []int{0, length - 1, length, abi4.MaxOverlap} {
			cases, misses := 0, 0
			check := func(parts ...int) {
				cases++
				lastPart := parts[len(parts)-1]
				wantMiss := overlapMissModel(length, overlap, lastPart)
				detected, forwarded := detectOverlap(t, secret, overlap, parts)
				if detected == wantMiss {
					t.Fatalf("L=%d overlap=%d parts=%v: detected=%v, model miss=%v", length, overlap, parts, detected, wantMiss)
				}
				if wantMiss {
					misses++
					if !bytes.Equal(forwarded, secret) {
						t.Fatalf("L=%d overlap=%d parts=%v: forwarded %q, want the whole secret", length, overlap, parts, forwarded)
					}
				}
			}
			for first := 1; first < length; first++ {
				check(first, length-first)
			}
			for first := 1; first < length; first++ {
				for second := 1; first+second < length; second++ {
					check(first, second, length-first-second)
				}
			}
			wantMisses := 0
			for last := 1; last < length; last++ {
				if overlapMissModel(length, overlap, last) {
					wantMisses++
				}
			}
			for first := 1; first < length; first++ {
				for second := 1; first+second < length; second++ {
					if overlapMissModel(length, overlap, length-first-second) {
						wantMisses++
					}
				}
			}
			if overlap >= length-1 && misses != 0 {
				t.Fatalf("L=%d overlap=%d: %d misses with a sufficient window", length, overlap, misses)
			}
			if misses != wantMisses {
				t.Fatalf("L=%d overlap=%d: misses=%d, model=%d (cases=%d)", length, overlap, misses, wantMisses, cases)
			}
			totalCases += cases
			totalMisses += misses
			missesByOverlap[overlap] += misses
		}
	}
	if totalCases != 3680 {
		t.Fatalf("matrix cases = %d, want 3680", totalCases)
	}
	if got := missesByOverlap[0]; got != 920 {
		t.Fatalf("overlap 0 misses = %d, want 920", got)
	}
	if got := missesByOverlap[7] + missesByOverlap[15] + missesByOverlap[23] + missesByOverlap[31]; got != 0 {
		t.Fatalf("L-1 overlap misses = %d, want 0", got)
	}
	if got := missesByOverlap[8] + missesByOverlap[16] + missesByOverlap[24] + missesByOverlap[32]; got != 0 {
		t.Fatalf("L overlap misses = %d, want 0", got)
	}
	if got := missesByOverlap[abi4.MaxOverlap]; got != 0 {
		t.Fatalf("maximum overlap misses = %d, want 0", got)
	}
	t.Logf("exhaustive matrix: %d cases, %d misses (all at overlap_bytes=0)", totalCases, totalMisses)
}

// TestOverlapPartialWindowModel checks every overlap value for 8-byte secrets,
// not only the four reportable settings. It is the same per-case prediction and
// proves the model counts partial windows correctly.
func TestOverlapPartialWindowModel(t *testing.T) {
	const length = 8
	secret := overlapSecret(length)
	for overlap := 0; overlap <= length+1; overlap++ {
		cases, misses := 0, 0
		check := func(parts ...int) {
			cases++
			wantMiss := overlapMissModel(length, overlap, parts[len(parts)-1])
			detected, _ := detectOverlap(t, secret, overlap, parts)
			if detected == wantMiss {
				t.Fatalf("overlap=%d parts=%v: detected=%v, model miss=%v", overlap, parts, detected, wantMiss)
			}
			if wantMiss {
				misses++
			}
		}
		for first := 1; first < length; first++ {
			check(first, length-first)
		}
		for first := 1; first < length; first++ {
			for second := 1; first+second < length; second++ {
				check(first, second, length-first-second)
			}
		}
		if overlap >= length-1 && misses != 0 {
			t.Fatalf("overlap=%d: %d misses with a sufficient window", overlap, misses)
		}
		t.Logf("overlap=%d: %d/%d cases missed", overlap, misses, cases)
	}
}

func TestOverlapStateSlidesOverTheStream(t *testing.T) {
	var st overlapState
	st.limit = 4
	st.push([]byte("ab"))
	st.push([]byte("cdef"))
	if got := string(st.bytes()); got != "cdef" {
		t.Fatalf("window = %q, want cdef", got)
	}
	st.push([]byte("gh"))
	if got := string(st.bytes()); got != "efgh" {
		t.Fatalf("window = %q, want efgh", got)
	}
	st.reset()
	if len(st.bytes()) != 0 {
		t.Fatalf("reset left %q", st.bytes())
	}
}

func TestOverlapResetsAtMessageBoundary(t *testing.T) {
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	o := Options{HeadPolicy: HeadEach, Body: BodyRequest, Overlap: 16, InspectTimeout: time.Second}
	defaults(&o)
	sess, err := New(context.Background(), eng, o, 1, nil)
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	ctx := context.Background()
	if _, err := sess.dispatchBodyUnit(ctx, abi4.PhaseRequestBody, dirRequest, []byte("first"), abi4.FlagFirst); err != nil {
		t.Fatalf("first unit: %v", err)
	}
	if _, err := sess.dispatchBodyUnit(ctx, abi4.PhaseRequestBody, dirRequest, []byte("second"), abi4.FlagLast); err != nil {
		t.Fatalf("second unit: %v", err)
	}
	if _, err := sess.dispatchBodyUnit(ctx, abi4.PhaseRequestBody, dirRequest, []byte("next"), abi4.FlagFirst); err != nil {
		t.Fatalf("next message: %v", err)
	}
	calls := eng.recorded()
	if len(calls) != 3 {
		t.Fatalf("calls = %d, want 3", len(calls))
	}
	if len(calls[1].overlap) != len("first") || string(calls[1].overlap) != "first" {
		t.Fatalf("second unit overlap = %q, want first", calls[1].overlap)
	}
	if len(calls[2].overlap) != 0 {
		t.Fatalf("next message overlap = %q, want empty", calls[2].overlap)
	}
}

func TestOverlapOptionsValidated(t *testing.T) {
	cases := []struct {
		name string
		o    Options
	}{
		{"negative", Options{HeadPolicy: HeadEach, Body: BodyRequest, Overlap: -1}},
		{"above maximum", Options{HeadPolicy: HeadEach, Body: BodyRequest, Overlap: abi4.MaxOverlap + 1}},
		{"no body policy", Options{HeadPolicy: HeadEach, Overlap: 8}},
		{"buffered", Options{HeadPolicy: HeadEach, Body: BodyBoth, BodyMode: BodyBuffered,
			MaxBufferedBody: 4096, Overlap: 8}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := tc.o
			defaults(&o)
			if _, err := New(context.Background(), &fakeEngine{}, o, 1, nil); err == nil {
				t.Fatal("invalid overlap options accepted")
			}
		})
	}
}

// limitedReadConn caps one socket read, which makes the session produce
// several body units without relying on TCP segmentation or a sleep.
type limitedReadConn struct {
	net.Conn
	n int
}

func (c *limitedReadConn) Read(p []byte) (int, error) {
	if len(p) > c.n {
		p = p[:c.n]
	}
	return c.Conn.Read(p)
}

// TestOverlapForwardedBytesAreFresh is A27: the backend receives exactly the
// original body, and the guest-visible overlap is a prefix of bytes already
// forwarded, never a second copy in the stream.
func TestOverlapForwardedBytesAreFresh(t *testing.T) {
	body := []byte(`{"password":"hunter2"}`)
	head := "POST /overlap HTTP/1.1\r\nHost: example.test\r\nContent-Length: " +
		strconv.Itoa(len(body)) + "\r\n\r\n"
	resp := "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	h := newHarness(t, eng, Options{HeadPolicy: HeadEach, Body: BodyRequest, Overlap: 7},
		[]byte(head), []byte(head), func(c net.Conn) net.Conn {
			return &limitedReadConn{Conn: c, n: 5}
		})

	backendDone := make(chan []byte, 1)
	go func() {
		raw, err := readOneRequest(h.backend)
		if err != nil {
			backendDone <- nil
			return
		}
		_, _ = h.backend.Write([]byte(resp))
		backendDone <- raw
	}()

	if _, err := h.client.Write(body); err != nil {
		t.Fatalf("client write: %v", err)
	}
	h.closeWrite(t)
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
	raw := <-backendDone
	if raw == nil {
		t.Fatal("backend read failed")
	}
	headEnd := bytes.Index(raw, []byte("\r\n\r\n"))
	if headEnd < 0 || !bytes.Equal(raw[headEnd+4:], body) {
		t.Fatalf("backend received %q, want head plus exactly %q", raw, body)
	}

	calls := eng.recorded()
	var forwarded []byte
	var previous []byte
	units := 0
	for _, call := range calls {
		if call.phase != abi4.PhaseRequestBody {
			continue
		}
		units++
		if len(call.overlap) > 0 {
			if !bytes.HasSuffix(previous, call.overlap) {
				t.Fatalf("unit %d overlap %q is not a suffix of previously forwarded %q", units, call.overlap, previous)
			}
		}
		forwarded = append(forwarded, call.block...)
		previous = append(previous, call.block...)
	}
	if units < 2 {
		t.Fatalf("body was inspected in %d units, want at least 2", units)
	}
	if !bytes.Equal(forwarded, body) {
		t.Fatalf("guest blocks concatenate to %q, want %q", forwarded, body)
	}
}

// zeroEngine accepts every event without recording it, so the benchmark
// isolates the session's overlap bookkeeping from the fake engine's copies.
type zeroEngine struct{ plan abi4.Plan }

func (e zeroEngine) Plan() abi4.Plan { return e.plan }
func (e zeroEngine) Caps() abi4.Caps { return 0 }
func (e zeroEngine) OnEventResult(context.Context, uint64, abi4.Phase, abi4.Flags, abi4.Event) (abi4.EventResult, error) {
	return allowResult(), nil
}

// BenchmarkOverlapBody reports the per-byte cost of carrying the maximum
// overlap against no overlap on the same 32 KiB unit stream.
func BenchmarkOverlapBody(b *testing.B) {
	const unitSize = 32 * 1024
	unit := bytes.Repeat([]byte("x"), unitSize)
	for _, overlap := range []int{0, abi4.MaxOverlap} {
		b.Run(fmt.Sprintf("overlap=%d", overlap), func(b *testing.B) {
			o := Options{HeadPolicy: HeadEach, Body: BodyRequest, Overlap: overlap, InspectTimeout: time.Second}
			defaults(&o)
			sess, err := New(context.Background(), zeroEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}, o, 1, nil)
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = sess.Close() }()
			ctx := context.Background()
			b.ReportAllocs()
			b.SetBytes(unitSize)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				flags := abi4.Flags(0)
				if i == 0 {
					flags = abi4.FlagFirst
				}
				if _, err := sess.dispatchBodyUnit(ctx, abi4.PhaseRequestBody, dirRequest, unit, flags); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// readCapConn limits one Read so a test can control body unit boundaries.
type readCapConn struct {
	net.Conn
	max int
}

// Read caps p to the configured size before delegating.
func (c readCapConn) Read(p []byte) (int, error) {
	if len(p) > c.max {
		p = p[:c.max]
	}
	return c.Conn.Read(p)
}

// TestOverlapHoldsInspectedBytesAfterMutation pins the contract: the overlap
// window stores the payload stream the guest inspects, not the bytes after a
// same-length replacement. A replacement is applied after the verdict, so the
// next unit must see what the guest saw last time; anything else would make the
// two sides of a boundary describe different streams.
func TestOverlapHoldsInspectedBytesAfterMutation(t *testing.T) {
	eng := &fakeEngine{
		plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody,
		caps: abi4.CapOverlap | abi4.CapMutation,
		handle: func(call fakeCall) (abi4.EventResult, error) {
			if call.phase == abi4.PhaseRequestBody && call.flags&abi4.FlagFirst != 0 {
				return abi4.EventResult{Verdict: abi4.VerdictAllow, Mutation: bytes.ToUpper(call.block), MutationPresent: true}, nil
			}
			return allowResult(), nil
		},
	}
	head := "POST /m HTTP/1.1\r\nHost: example.test\r\nContent-Length: 8\r\n\r\n"
	h := newHarness(t, eng, Options{
		HeadPolicy: HeadEach, Body: BodyRequest, Mutation: MutationReplace, Overlap: 4,
	}, []byte(head), []byte(head), func(c net.Conn) net.Conn { return readCapConn{Conn: c, max: 4} })

	go func() {
		_, _ = readUntil(h.backend, "EFGH")
		_, _ = h.backend.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"))
		if tc, ok := h.backend.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	if _, err := h.client.Write([]byte("abcdEFGH")); err != nil {
		t.Fatalf("client write: %v", err)
	}
	h.closeWrite(t)
	if _, err := io.ReadAll(h.client); err != nil {
		t.Fatalf("client read: %v", err)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}

	var bodies []fakeCall
	for _, call := range eng.recorded() {
		if call.phase == abi4.PhaseRequestBody {
			bodies = append(bodies, call)
		}
	}
	if len(bodies) < 2 {
		t.Fatalf("body events = %d, want at least 2", len(bodies))
	}
	if got := string(bodies[1].overlap); got != "abcd" {
		t.Fatalf("second unit overlap = %q, want the inspected prefix %q", got, "abcd")
	}
}
