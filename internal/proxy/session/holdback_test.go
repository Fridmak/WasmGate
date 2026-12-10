package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
	"wasmgate/internal/proxy/redact"
)

// chunkReader serves one listed step size per Read and then the rest in one
// read. A step larger than the remaining data serves only the remainder.
type chunkReader struct {
	data  []byte
	steps []int
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := len(p)
	if len(r.steps) > 0 {
		n = r.steps[0]
		r.steps = r.steps[1:]
	}
	if n > len(r.data) {
		n = len(r.data)
	}
	if n > len(p) {
		n = len(p)
	}
	n = copy(p[:n], r.data)
	r.data = r.data[n:]
	return n, nil
}

// holdbackOptions is the framed redaction policy the split tests exercise.
func holdbackOptions(hold int) Options {
	return Options{HeadPolicy: HeadEach, Body: BodyRequest, Mutation: MutationRedact, Holdback: hold}
}

// runHoldbackRelay builds one session and runs relayBody over body on dir. It
// returns the forwarded bytes and the request remainder after the relay, so a
// test can assert both the wire stream and the exchange accounting.
func runHoldbackRelay(t *testing.T, eng *fakeEngine, o Options, dir direction, body []byte, src io.Reader) ([]byte, int64, error) {
	t.Helper()
	defaults(&o)
	s, err := New(context.Background(), eng, o, 1, nil)
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	defer s.Close()
	var ex *exchange
	if dir == dirRequest {
		ex = &exchange{}
		ex.reqLeft.Store(int64(len(body)))
	}
	var (
		out   bytes.Buffer
		total int64
	)
	rd := newConnReader(src, nil, nil)
	err = s.relayBody(context.Background(), dir, ex, nil, false, rd,
		framer.Framing{Kind: framer.Identity, Length: int64(len(body))},
		&out, make([]byte, 4096), &total, func() {})
	left := int64(0)
	if ex != nil {
		left = ex.reqLeft.Load()
	}
	return append([]byte(nil), out.Bytes()...), left, err
}

// holdbackBody builds prefix+pattern+suffix. The pattern bytes are all above
// 0x80 and distinct, the prefix and suffix bytes are below 0x10, so the pattern
// occurs exactly once in the body.
func holdbackBody(t *testing.T, l int) (body, pattern []byte) {
	t.Helper()
	prefix := []byte{0x01, 0x02, 0x03}
	suffix := []byte{0x04, 0x05, 0x06}
	pattern = make([]byte, l)
	for i := range pattern {
		pattern[i] = byte(0x80 + (i*13+7)%0x40)
	}
	body = append(append(append([]byte(nil), prefix...), pattern...), suffix...)
	if got := bytes.Count(body, pattern); got != 1 {
		t.Fatalf("pattern length %d occurs %d times in the test body", l, got)
	}
	return body, pattern
}

// spanGuest masks every full occurrence of pattern in a body event block. An
// occurrence split across events stays invisible to the guest and is not named
// in any span record.
func spanGuest(pattern []byte) func(fakeCall) (abi4.EventResult, error) {
	return func(c fakeCall) (abi4.EventResult, error) {
		if c.phase != abi4.PhaseRequestBody && c.phase != abi4.PhaseResponseBody {
			return allowResult(), nil
		}
		var pairs []uint32
		for off := 0; off+len(pattern) <= len(c.block); {
			idx := bytes.Index(c.block[off:], pattern)
			if idx < 0 {
				break
			}
			pos := off + idx
			pairs = append(pairs, uint32(pos), uint32(len(pattern)))
			off = pos + 1
		}
		if len(pairs) == 0 {
			return allowResult(), nil
		}
		return abi4.EventResult{
			Verdict:      abi4.VerdictAllow,
			Spans:        spanRecords(pairs...),
			SpansPresent: true,
		}, nil
	}
}

// maskedPattern returns a copy of body with the single pattern occurrence
// replaced by mask bytes.
func maskedPattern(t *testing.T, body, pattern []byte) []byte {
	t.Helper()
	idx := bytes.Index(body, pattern)
	if idx < 0 {
		t.Fatalf("pattern %q not found in the test body", pattern)
	}
	out := append([]byte(nil), body...)
	for i := idx; i < idx+len(pattern); i++ {
		out[i] = redact.MaskByte
	}
	return out
}

// TestNewHoldbackValidation pins the load-time rules of holdback_bytes: the
// range, the body policy requirement, and the framed identity restrictions.
func TestNewHoldbackValidation(t *testing.T) {
	eng := &fakeEngine{}
	base := func() Options {
		return Options{HeadPolicy: HeadEach, Body: BodyRequest, Mutation: MutationRedact}
	}
	for _, tc := range []struct {
		name string
		opts func() Options
		want error
	}{
		{
			name: "valid framed redact",
			opts: func() Options { o := base(); o.Holdback = 4; return o },
		},
		{
			name: "valid zero",
			opts: func() Options { o := base(); o.Holdback = 0; return o },
		},
		{
			name: "requires body policy",
			opts: func() Options {
				o := base()
				o.Body = BodyNone
				o.Mutation = MutationNone
				o.Holdback = 4
				return o
			},
			want: errHoldbackPolicy,
		},
		{
			name: "buffered",
			opts: func() Options {
				o := base()
				o.BodyMode = BodyBuffered
				o.MaxBufferedBody = 1024
				o.Mutation = MutationNone
				o.Holdback = 4
				return o
			},
			want: errHoldbackBuffered,
		},
		{
			name: "sse",
			opts: func() Options {
				o := base()
				o.SSE = true
				o.Mutation = MutationNone
				o.Holdback = 4
				return o
			},
			want: errHoldbackSSE,
		},
		{
			name: "chunked",
			opts: func() Options {
				o := base()
				o.Chunked = true
				o.Mutation = MutationNone
				o.Holdback = 4
				return o
			},
			want: errHoldbackChunked,
		},
		{
			name: "head first",
			opts: func() Options {
				o := base()
				o.HeadPolicy = HeadFirst
				o.Holdback = 4
				return o
			},
			want: errHoldbackFirst,
		},
		{
			name: "negative",
			opts: func() Options { o := base(); o.Holdback = -1; return o },
			want: errHoldbackRange,
		},
		{
			name: "above ceiling",
			opts: func() Options { o := base(); o.Holdback = 257; return o },
			want: errHoldbackRange,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := tc.opts()
			defaults(&o)
			s, err := New(context.Background(), eng, o, 1, nil)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("New = %v, want nil", err)
				}
				_ = s.Close()
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("New = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestSessionHoldbackKeepsReqLeft proves the exchange charges only fresh bytes:
// the prepended tail is not subtracted a second time, so the declared body
// remainder reaches exactly zero.
func TestSessionHoldbackKeepsReqLeft(t *testing.T) {
	body := []byte("abcdefghij")
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	out, left, err := runHoldbackRelay(t, eng, holdbackOptions(4), dirRequest, body,
		&shortReader{data: body, n: 3})
	if err != nil {
		t.Fatalf("relay body: %v", err)
	}
	if left != 0 {
		t.Fatalf("reqLeft = %d, want 0", left)
	}
	if !bytes.Equal(out, body) {
		t.Fatalf("forwarded body = %q, want %q", out, body)
	}
}

// TestSessionHoldbackSplitMatrix cuts every pattern at every position with a
// holdback of L-1 and of the ceiling. No occurrence may reach the peer
// unmasked, the forwarded length must be preserved, and only the occurrence
// may change.
func TestSessionHoldbackSplitMatrix(t *testing.T) {
	const prefixLen = 3
	for _, l := range []int{8, 16, 24, 32, 64} {
		l := l
		t.Run(fmt.Sprintf("L%d", l), func(t *testing.T) {
			body, pattern := holdbackBody(t, l)
			want := maskedPattern(t, body, pattern)
			for _, hold := range []int{l - 1, MaxHoldback} {
				hold := hold
				for cut := 1; cut < l; cut++ {
					cut := cut
					t.Run(fmt.Sprintf("hold%d_cut%d", hold, cut), func(t *testing.T) {
						eng := &fakeEngine{
							plan:   abi4.InspectRequestHeaders | abi4.InspectRequestBody,
							handle: spanGuest(pattern),
						}
						// The first read ends cut bytes into the pattern, so
						// the occurrence is split at exactly that position.
						steps := []int{prefixLen + cut, len(body)}
						out, left, err := runHoldbackRelay(t, eng, holdbackOptions(hold), dirRequest, body,
							&chunkReader{data: body, steps: steps})
						if err != nil {
							t.Fatalf("relay body: %v", err)
						}
						if left != 0 {
							t.Fatalf("reqLeft = %d, want 0", left)
						}
						if bytes.Contains(out, pattern) {
							t.Fatalf("forwarded body %q contains the unmasked pattern", out)
						}
						if !bytes.Equal(out, want) {
							t.Fatalf("forwarded body = %q, want %q", out, want)
						}
						calls := eng.recorded()
						if len(calls) == 0 {
							t.Fatal("guest saw no body event")
						}
						if calls[0].flags&abi4.FlagFirst == 0 {
							t.Fatalf("first event flags = %b, want First", calls[0].flags)
						}
						if last := calls[len(calls)-1]; last.flags&abi4.FlagLast == 0 {
							t.Fatalf("last event flags = %b, want Last", last.flags)
						}
					})
				}
				// One-byte reads force many units shorter than the holdback.
				t.Run(fmt.Sprintf("hold%d_bytewise", hold), func(t *testing.T) {
					eng := &fakeEngine{
						plan:   abi4.InspectRequestHeaders | abi4.InspectRequestBody,
						handle: spanGuest(pattern),
					}
					steps := make([]int, len(body))
					for i := range steps {
						steps[i] = 1
					}
					out, left, err := runHoldbackRelay(t, eng, holdbackOptions(hold), dirRequest, body,
						&chunkReader{data: body, steps: steps})
					if err != nil {
						t.Fatalf("relay body: %v", err)
					}
					if left != 0 {
						t.Fatalf("reqLeft = %d, want 0", left)
					}
					if bytes.Contains(out, pattern) {
						t.Fatalf("forwarded body %q contains the unmasked pattern", out)
					}
					if !bytes.Equal(out, want) {
						t.Fatalf("forwarded body = %q, want %q", out, want)
					}
				})
			}
		})
	}
}

// TestSessionHoldbackZeroLeakModel pins the other side of the guarantee: with
// holdback 0 an occurrence split between two events leaks, and an occurrence
// that fits one event is masked. The output therefore contains the pattern
// exactly where no event saw it whole.
func TestSessionHoldbackZeroLeakModel(t *testing.T) {
	const prefixLen = 3
	for _, l := range []int{8, 16, 24, 32, 64} {
		l := l
		t.Run(fmt.Sprintf("L%d", l), func(t *testing.T) {
			body, pattern := holdbackBody(t, l)
			eng := &fakeEngine{
				plan:   abi4.InspectRequestHeaders | abi4.InspectRequestBody,
				handle: spanGuest(pattern),
			}
			// A split one byte into the pattern: no event sees it whole.
			out, left, err := runHoldbackRelay(t, eng, holdbackOptions(0), dirRequest, body,
				&chunkReader{data: body, steps: []int{prefixLen + 1, len(body)}})
			if err != nil {
				t.Fatalf("relay body: %v", err)
			}
			if left != 0 {
				t.Fatalf("reqLeft = %d, want 0", left)
			}
			if !bytes.Contains(out, pattern) {
				t.Fatalf("forwarded body %q does not contain the pattern, want the model leak", out)
			}
			if !bytes.Equal(out, body) {
				t.Fatalf("forwarded body = %q, want the unchanged %q", out, body)
			}
			// The same body read whole is one event, so the model masks it.
			eng = &fakeEngine{
				plan:   abi4.InspectRequestHeaders | abi4.InspectRequestBody,
				handle: spanGuest(pattern),
			}
			out, left, err = runHoldbackRelay(t, eng, holdbackOptions(0), dirRequest, body,
				&chunkReader{data: body})
			if err != nil {
				t.Fatalf("relay whole body: %v", err)
			}
			if left != 0 {
				t.Fatalf("reqLeft = %d, want 0", left)
			}
			if want := maskedPattern(t, body, pattern); !bytes.Equal(out, want) {
				t.Fatalf("forwarded body = %q, want the masked %q", out, want)
			}
		})
	}
}

// TestSessionHoldbackDenyFinal proves a deny on the last unit forwards no tail
// byte: the peer keeps only the prefix confirmed before the final unit.
func TestSessionHoldbackDenyFinal(t *testing.T) {
	const body = "abcdefghij"
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	eng.handle = func(c fakeCall) (abi4.EventResult, error) {
		if c.phase != abi4.PhaseRequestBody {
			return allowResult(), nil
		}
		if c.flags&abi4.FlagLast != 0 {
			return abi4.EventResult{Verdict: abi4.VerdictDeny}, nil
		}
		return allowResult(), nil
	}
	out, _, err := runHoldbackRelay(t, eng, holdbackOptions(4), dirRequest, []byte(body),
		&shortReader{data: []byte(body), n: 3})
	if !errors.Is(err, errDenied) {
		t.Fatalf("relay body = %v, want %v", err, errDenied)
	}
	if want := body[:5]; string(out) != want {
		t.Fatalf("forwarded before deny = %q, want %q", out, want)
	}
}

// TestSessionHoldbackZeroIdentity proves holdback 0 keeps the plain framed
// stream: the forwarded bytes equal the body and the remainder reaches zero.
func TestSessionHoldbackZeroIdentity(t *testing.T) {
	body := []byte("abcdefghij")
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}
	out, left, err := runHoldbackRelay(t, eng, holdbackOptions(0), dirRequest, body,
		&shortReader{data: body, n: 3})
	if err != nil {
		t.Fatalf("relay body: %v", err)
	}
	if left != 0 {
		t.Fatalf("reqLeft = %d, want 0", left)
	}
	if !bytes.Equal(out, body) {
		t.Fatalf("forwarded body = %q, want %q", out, body)
	}
}

// TestSessionHoldbackConcurrentTails runs two sessions in two goroutines with
// distinct bodies and directions. Each adapter must own its tail: a shared
// buffer would corrupt at least one forwarded body under the race detector.
func TestSessionHoldbackConcurrentTails(t *testing.T) {
	dirs := [2]direction{dirRequest, dirResponse}
	bodies := [2][]byte{
		[]byte("1111-aaaa-shared-2222"),
		[]byte("3333-bbbb-shared-4444"),
	}
	const rounds = 8
	errs := make(chan error, rounds*2)
	var wg sync.WaitGroup
	for i := 0; i < rounds; i++ {
		for j := 0; j < 2; j++ {
			body, dir := bodies[j], dirs[j]
			wg.Add(1)
			go func() {
				defer wg.Done()
				o := holdbackOptions(4)
				o.Body = BodyBoth
				defaults(&o)
				eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders |
					abi4.InspectRequestBody | abi4.InspectResponseBody}
				s, err := New(context.Background(), eng, o, 1, nil)
				if err != nil {
					errs <- fmt.Errorf("new session: %w", err)
					return
				}
				defer s.Close()
				var ex *exchange
				if dir == dirRequest {
					ex = &exchange{}
					ex.reqLeft.Store(int64(len(body)))
				}
				var (
					out   bytes.Buffer
					total int64
				)
				steps := make([]int, len(body))
				for k := range steps {
					steps[k] = 2
				}
				rd := newConnReader(&chunkReader{data: body, steps: steps}, nil, nil)
				err = s.relayBody(context.Background(), dir, ex, nil, false, rd,
					framer.Framing{Kind: framer.Identity, Length: int64(len(body))},
					&out, make([]byte, 4096), &total, func() {})
				if err != nil {
					errs <- fmt.Errorf("relay body: %w", err)
					return
				}
				if ex != nil && ex.reqLeft.Load() != 0 {
					errs <- fmt.Errorf("reqLeft = %d, want 0", ex.reqLeft.Load())
					return
				}
				if !bytes.Equal(out.Bytes(), body) {
					errs <- fmt.Errorf("forwarded body = %q, want %q", out.Bytes(), body)
				}
			}()
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
