package session

import (
	"bytes"
	"errors"
	"io"
	"testing"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
	"wasmgate/internal/proxy/redact"
)

// framedRun is one unit as the session loop sees it: the wire bytes copied
// before the next Next, its payload and flags, and the confirmed prefix.
type framedRun struct {
	wire      []byte
	payload   []byte
	flags     abi4.Flags
	confirmed int
}

// runFramed drains a to EOF. hook, when non-nil, is called with each unit
// before Confirmed, so a test can mask the wire as the session span step does.
func runFramed(t *testing.T, a *framedAdapter, dst []byte, hook func(Unit)) []framedRun {
	t.Helper()
	var runs []framedRun
	for {
		unit, err := a.Next(dst)
		if err == io.EOF {
			return runs
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if hook != nil {
			hook(unit)
		}
		runs = append(runs, framedRun{
			wire:      append([]byte(nil), unit.Wire...),
			payload:   append([]byte(nil), unit.Payload...),
			flags:     unit.Flags,
			confirmed: a.Confirmed(),
		})
	}
}

// confirmedStream concatenates the confirmed prefix of every run, exactly as
// the session loop forwards it.
func confirmedStream(runs []framedRun) []byte {
	var out []byte
	for _, run := range runs {
		out = append(out, run.wire[:run.confirmed]...)
	}
	return out
}

// newTestFramed builds a framed adapter over body with a reader that returns at
// most step bytes per Read.
func newTestFramed(t *testing.T, body string, step, hold int) *framedAdapter {
	t.Helper()
	r := newConnReader(&shortReader{data: []byte(body), n: step}, nil, nil)
	a, err := newFramedAdapter(r,
		framer.Framing{Kind: framer.Identity, Length: int64(len(body))},
		framer.Limits{MaxBody: 1 << 20}, false, hold)
	if err != nil {
		t.Fatalf("adapter: %v", err)
	}
	return a
}

// checkFramedRuns asserts the full shape of a drained adapter: every unit's
// wire, confirmed prefix and flags, and the concatenated forwarded stream.
func checkFramedRuns(t *testing.T, runs []framedRun, stream string, wantWires []string, wantConfirmed []int) {
	t.Helper()
	if len(runs) != len(wantWires) || len(runs) != len(wantConfirmed) {
		t.Fatalf("units = %d, want %d", len(runs), len(wantWires))
	}
	for i, run := range runs {
		if got := string(run.wire); got != wantWires[i] {
			t.Fatalf("unit %d wire = %q, want %q", i, got, wantWires[i])
		}
		if got := string(run.payload); got != wantWires[i] {
			t.Fatalf("unit %d payload = %q, want %q", i, got, wantWires[i])
		}
		wantFlags := abi4.Flags(0)
		if i == 0 {
			wantFlags |= abi4.FlagFirst
		}
		if i == len(runs)-1 {
			wantFlags |= abi4.FlagLast
		}
		if run.flags != wantFlags {
			t.Fatalf("unit %d flags = %b, want %b", i, run.flags, wantFlags)
		}
		if run.confirmed != wantConfirmed[i] {
			t.Fatalf("unit %d confirmed = %d, want %d", i, run.confirmed, wantConfirmed[i])
		}
	}
	if got := confirmedStream(runs); string(got) != stream {
		t.Fatalf("forwarded stream = %q, want %q", got, stream)
	}
}

// TestFramedHoldbackStream is the I4d.1/I4d.2 check on a step reader: the
// first three units confirm only the bytes whose next hold bytes are buffered,
// the final unit releases the whole tail, and the forwarded stream equals the
// body exactly once.
func TestFramedHoldbackStream(t *testing.T) {
	const body = "abcdefghij"
	a := newTestFramed(t, body, 3, 4)
	runs := runFramed(t, a, make([]byte, 32), nil)
	checkFramedRuns(t, runs,
		body,
		[]string{"abc", "abcdef", "cdefghi", "fghij"},
		[]int{0, 2, 3, 5})
}

// TestFramedHoldbackBoundaries covers a unit shorter than the holdback, a unit
// exactly as long as it, one byte longer, and a whole body shorter than it.
// A single Last unit confirms its full length because no later read can
// release a tail.
func TestFramedHoldbackBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name          string
		body          string
		step          int
		hold          int
		wantWires     []string
		wantConfirmed []int
	}{
		{
			name: "unit shorter than hold", body: "abcdef", step: 2, hold: 4,
			wantWires: []string{"ab", "abcd", "abcdef"}, wantConfirmed: []int{0, 0, 6},
		},
		{
			name: "unit exactly hold", body: "abcdefgh", step: 4, hold: 4,
			wantWires: []string{"abcd", "abcdefgh"}, wantConfirmed: []int{0, 8},
		},
		{
			name: "hold plus one", body: "abcde", step: 4, hold: 4,
			wantWires: []string{"abcd", "abcde"}, wantConfirmed: []int{0, 5},
		},
		{
			name: "body shorter than hold", body: "abc", step: 8, hold: 4,
			wantWires: []string{"abc"}, wantConfirmed: []int{3},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestFramed(t, tc.body, tc.step, tc.hold)
			runs := runFramed(t, a, make([]byte, 32), nil)
			checkFramedRuns(t, runs, tc.body, tc.wantWires, tc.wantConfirmed)
		})
	}
}

// TestFramedHoldbackZeroIdentity proves holdback_bytes 0 keeps the pre-holdback
// path: one fully confirmed unit per read, identical to a framer.Cursor that
// splits the same body at the same unit size.
func TestFramedHoldbackZeroIdentity(t *testing.T) {
	const (
		body = "abcdefghij"
		step = 4
	)
	a := newTestFramed(t, body, step, 0)
	runs := runFramed(t, a, make([]byte, 16), nil)

	cursor, err := framer.NewCursor([]byte(body), int64(len(body)), false, nil, framer.Limits{MaxUnit: step})
	if err != nil {
		t.Fatalf("cursor: %v", err)
	}
	for i := 0; ; i++ {
		want, err := cursor.Next()
		if err == io.EOF {
			if i != len(runs) {
				t.Fatalf("adapter produced %d units, want %d", len(runs), i)
			}
			break
		}
		if err != nil {
			t.Fatalf("cursor Next: %v", err)
		}
		if i >= len(runs) {
			t.Fatalf("adapter produced %d units, cursor has more", len(runs))
		}
		run := runs[i]
		if !bytes.Equal(run.wire, want.Wire) || !bytes.Equal(run.payload, want.Payload) || run.flags != want.Flags {
			t.Fatalf("unit %d = (%q, %q, %b), want (%q, %q, %b)",
				i, run.wire, run.payload, run.flags, want.Wire, want.Payload, want.Flags)
		}
		if run.confirmed != len(want.Wire) {
			t.Fatalf("unit %d confirmed = %d, want the whole %d-byte unit", i, run.confirmed, len(want.Wire))
		}
	}
	if got := confirmedStream(runs); string(got) != body {
		t.Fatalf("forwarded stream = %q, want %q", got, body)
	}
}

// TestFramedHoldbackTailAfterMask masks bytes through the span path after the
// guest decision and before the next Next. The next unit must start with the
// masked tail and must not forward its prefix twice.
func TestFramedHoldbackTailAfterMask(t *testing.T) {
	const body = "abcdefghij"
	a := newTestFramed(t, body, 4, 4)
	unit := 0
	runs := runFramed(t, a, make([]byte, 32), func(u Unit) {
		switch unit {
		case 0:
			// Mask payload offsets 1..2. The whole first unit is the tail the
			// next unit prepends, so both bytes must survive in the tail.
			if err := redact.ApplySpans(u.Wire, a.FreshMapping(), spanRecords(1, 2)); err != nil {
				t.Fatalf("mask unit 0: %v", err)
			}
		case 1:
			// Mask one byte of the tail the second unit withholds.
			if err := redact.ApplySpans(u.Wire, a.FreshMapping(), spanRecords(6, 1)); err != nil {
				t.Fatalf("mask unit 1: %v", err)
			}
		}
		unit++
	})
	checkFramedRuns(t, runs,
		"a**def*hij",
		[]string{"a**d", "a**def*h", "ef*hij"},
		[]int{0, 4, 6})
}

// TestFramedHoldbackFinalDeny simulates a deny on the final unit: the loop
// writes nothing from it, so no byte of the tail reaches the peer at the
// message end. The full deny path is covered by the P4d.1b session test.
func TestFramedHoldbackFinalDeny(t *testing.T) {
	const body = "abcdefghij"
	a := newTestFramed(t, body, 3, 4)
	var forwarded []byte
	for {
		unit, err := a.Next(make([]byte, 32))
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		n := a.Confirmed()
		if unit.Flags&abi4.FlagLast != 0 {
			if n != len(unit.Wire) {
				t.Fatalf("final Confirmed = %d, want the whole %d-byte unit", n, len(unit.Wire))
			}
			continue
		}
		forwarded = append(forwarded, unit.Wire[:n]...)
	}
	if want := body[:5]; string(forwarded) != want {
		t.Fatalf("forwarded before deny = %q, want %q", forwarded, want)
	}
}

// TestFramedHoldbackUnitBufferTooSmall proves a buffer that cannot hold the
// tail plus fresh room is a fail-fast error, not a panic, and leaves the unit
// pending so a later call with a larger buffer still produces it.
func TestFramedHoldbackUnitBufferTooSmall(t *testing.T) {
	a := newTestFramed(t, "abcdefgh", 4, 4)
	if _, err := a.Next(make([]byte, 8)); err != nil {
		t.Fatalf("first Next: %v", err)
	}
	if _, err := a.Next(make([]byte, 3)); !errors.Is(err, errHoldbackBuffer) {
		t.Fatalf("buffer 3 = %v, want %v", err, errHoldbackBuffer)
	}
	if _, err := a.Next(make([]byte, 4)); !errors.Is(err, errHoldbackBuffer) {
		t.Fatalf("buffer 4 = %v, want %v", err, errHoldbackBuffer)
	}
	unit, err := a.Next(make([]byte, 8))
	if err != nil {
		t.Fatalf("larger Next: %v", err)
	}
	if string(unit.Wire) != "abcdefgh" || unit.Flags != abi4.FlagLast || a.Confirmed() != 8 {
		t.Fatalf("unit = (%q, %b), confirmed %d", unit.Wire, unit.Flags, a.Confirmed())
	}
}

// TestFramedHoldbackBounds pins the kernel ceiling: -1 and 257 are refused,
// 256 is accepted.
func TestFramedHoldbackBounds(t *testing.T) {
	if MaxHoldback != 256 {
		t.Fatalf("MaxHoldback = %d, want 256", MaxHoldback)
	}
	newReader := func() *connReader {
		return newConnReader(bytes.NewReader([]byte("x")), nil, nil)
	}
	for _, hold := range []int{-1, 257} {
		_, err := newFramedAdapter(newReader(),
			framer.Framing{Kind: framer.Identity, Length: 1},
			framer.Limits{MaxBody: 16}, false, hold)
		if !errors.Is(err, errHoldbackRange) {
			t.Fatalf("hold %d = %v, want %v", hold, err, errHoldbackRange)
		}
	}
	a, err := newFramedAdapter(newReader(),
		framer.Framing{Kind: framer.Identity, Length: 1},
		framer.Limits{MaxBody: 16}, false, 256)
	if err != nil {
		t.Fatalf("hold 256: %v", err)
	}
	if a.hold != 256 {
		t.Fatalf("hold = %d, want 256", a.hold)
	}
}
