package redact

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"math/rand"
	"testing"

	"wasmgate/internal/proxy/framer"
)

// records encodes {off, len} pairs as a raw OUT section 9 payload.
func records(pairs ...[2]uint32) []byte {
	out := make([]byte, 0, len(pairs)*spanRecordSize)
	for _, p := range pairs {
		out = binary.LittleEndian.AppendUint32(out, p[0])
		out = binary.LittleEndian.AppendUint32(out, p[1])
	}
	return out
}

// identity returns a fresh mapping whose payload and wire are the same buffer.
func identity(n int) []framer.WireSpan {
	return []framer.WireSpan{{Wire: 0, Payload: 0, Len: n}}
}

func TestApplySpansIdentity(t *testing.T) {
	buf := []byte("secret-token")
	if err := ApplySpans(buf, identity(len(buf)), records([2]uint32{7, 5})); err != nil {
		t.Fatalf("ApplySpans: %v", err)
	}
	if got, want := string(buf), "secret-*****"; got != want {
		t.Fatalf("wire = %q, want %q", got, want)
	}
}

func TestApplySpansMultipleRecords(t *testing.T) {
	buf := []byte("0123456789")
	recs := records([2]uint32{2, 4}, [2]uint32{4, 3}, [2]uint32{9, 1})
	if err := ApplySpans(buf, identity(len(buf)), recs); err != nil {
		t.Fatalf("ApplySpans: %v", err)
	}
	if got, want := string(buf), "01*****78*"; got != want {
		t.Fatalf("wire = %q, want %q", got, want)
	}
}

func TestApplySpansWireGap(t *testing.T) {
	buf := []byte("abcdef")
	fresh := []framer.WireSpan{
		{Wire: 0, Payload: 0, Len: 2},
		{Wire: 4, Payload: 2, Len: 2},
	}
	// Payload "abcd" is carried by wire[0:2] and wire[4:6]; wire[2:4] is
	// chunk framing. Masking payload[1:3] ("bc") touches both runs.
	if err := ApplySpans(buf, fresh, records([2]uint32{1, 2})); err != nil {
		t.Fatalf("ApplySpans: %v", err)
	}
	if got, want := string(buf), "a*cd*f"; got != want {
		t.Fatalf("wire = %q, want %q", got, want)
	}
}

func TestApplySpansAcrossSegments(t *testing.T) {
	buf := []byte("0123456789")
	fresh := []framer.WireSpan{
		{Wire: 0, Payload: 0, Len: 2},
		{Wire: 4, Payload: 2, Len: 2},
		{Wire: 8, Payload: 4, Len: 2},
	}
	// The record starts inside the first segment and ends inside the third.
	if err := ApplySpans(buf, fresh, records([2]uint32{1, 3})); err != nil {
		t.Fatalf("ApplySpans: %v", err)
	}
	if got, want := string(buf), "0*23**6789"; got != want {
		t.Fatalf("wire = %q, want %q", got, want)
	}
}

func TestApplySpansLimits(t *testing.T) {
	t.Run("128 records", func(t *testing.T) {
		buf := bytes.Repeat([]byte{'x'}, 256)
		pairs := make([][2]uint32, maxSpanRecords)
		for i := range pairs {
			pairs[i] = [2]uint32{uint32(i), 1}
		}
		if err := ApplySpans(buf, identity(len(buf)), records(pairs...)); err != nil {
			t.Fatalf("ApplySpans: %v", err)
		}
		for i, b := range buf {
			want := byte('x')
			if i < maxSpanRecords {
				want = MaskByte
			}
			if b != want {
				t.Fatalf("wire[%d] = %q, want %q", i, b, want)
			}
		}
	})

	t.Run("1024-byte record at the end", func(t *testing.T) {
		buf := bytes.Repeat([]byte{'x'}, 2048)
		if err := ApplySpans(buf, identity(len(buf)), records([2]uint32{1024, 1024})); err != nil {
			t.Fatalf("ApplySpans: %v", err)
		}
		if !bytes.Equal(buf[:1024], bytes.Repeat([]byte{'x'}, 1024)) {
			t.Fatal("bytes before the record changed")
		}
		if !bytes.Equal(buf[1024:], bytes.Repeat([]byte{MaskByte}, 1024)) {
			t.Fatal("record bytes were not masked")
		}
	})
}

func TestApplySpansEmptyRecords(t *testing.T) {
	buf := []byte("abcdef")
	before := string(buf)
	for _, recs := range [][]byte{nil, {}} {
		if err := ApplySpans(buf, identity(len(buf)), recs); err != nil {
			t.Fatalf("ApplySpans: %v", err)
		}
		if got := string(buf); got != before {
			t.Fatalf("wire = %q, want %q", got, before)
		}
	}
	// Empty records stay a no-op even when fresh is malformed.
	if err := ApplySpans(buf, []framer.WireSpan{{Wire: 9, Len: -1}}, nil); err != nil {
		t.Fatalf("ApplySpans with empty records: %v", err)
	}
	if got := string(buf); got != before {
		t.Fatalf("wire = %q, want %q", got, before)
	}
}

func TestApplySpansErrors(t *testing.T) {
	wire16 := make([]byte, 16)
	wire256 := make([]byte, 256)
	wire2048 := make([]byte, 2048)
	tooMany := records(consecutiveRecords(maxSpanRecords + 1)...)
	tests := []struct {
		name    string
		wire    []byte
		fresh   []framer.WireSpan
		records []byte
	}{
		{"size not multiple of eight", wire16, identity(16), make([]byte, 7)},
		{"more than 128 records", wire256, identity(256), tooMany},
		{"zero length", wire16, identity(16), records([2]uint32{0, 0})},
		{"length above maximum", wire2048, identity(2048), records([2]uint32{0, 1025})},
		{"range beyond fresh", wire16, identity(8), records([2]uint32{7, 2})},
		{"negative segment length", wire16, []framer.WireSpan{{Wire: 0, Payload: 0, Len: -1}}, records([2]uint32{0, 1})},
		{"negative wire offset", wire16, []framer.WireSpan{{Wire: -1, Payload: 0, Len: 1}}, records([2]uint32{0, 1})},
		{"segment beyond wire", wire16, []framer.WireSpan{{Wire: 15, Payload: 0, Len: 2}}, records([2]uint32{0, 1})},
		{"payload does not start at zero", wire16, []framer.WireSpan{{Wire: 0, Payload: 1, Len: 2}}, records([2]uint32{0, 1})},
		{"payload gap", wire16, []framer.WireSpan{{Wire: 0, Payload: 0, Len: 2}, {Wire: 4, Payload: 3, Len: 2}}, records([2]uint32{0, 1})},
		{"payload overlap", wire16, []framer.WireSpan{{Wire: 0, Payload: 0, Len: 2}, {Wire: 4, Payload: 1, Len: 2}}, records([2]uint32{0, 1})},
		{"wire overlap", wire16, []framer.WireSpan{{Wire: 0, Payload: 0, Len: 2}, {Wire: 1, Payload: 2, Len: 2}}, records([2]uint32{0, 1})},
		{"wire out of order", wire16, []framer.WireSpan{{Wire: 4, Payload: 0, Len: 2}, {Wire: 0, Payload: 2, Len: 2}}, records([2]uint32{0, 1})},
		{"record with empty fresh", wire16, nil, records([2]uint32{0, 1})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := append([]byte(nil), tt.wire...)
			if err := ApplySpans(tt.wire, tt.fresh, tt.records); !errors.Is(err, ErrSpans) {
				t.Fatalf("err = %v, want ErrSpans", err)
			}
			if !bytes.Equal(tt.wire, before) {
				t.Fatalf("wire changed on error: %x -> %x", before, tt.wire)
			}
		})
	}
}

func TestApplySpansAtomicOnError(t *testing.T) {
	buf := []byte("abcdef")
	before := string(buf)
	// The first record is valid and would mask "ab"; the second one is out of
	// bounds, so nothing may be written.
	err := ApplySpans(buf, identity(len(buf)), records([2]uint32{0, 2}, [2]uint32{5, 4}))
	if !errors.Is(err, ErrSpans) {
		t.Fatalf("err = %v, want ErrSpans", err)
	}
	if got := string(buf); got != before {
		t.Fatalf("wire = %q, want %q", got, before)
	}
}

func TestApplySpansDoesNotAllocate(t *testing.T) {
	buf := bytes.Repeat([]byte{'x'}, 256)
	fresh := identity(len(buf))
	recs := records([2]uint32{0, 16}, [2]uint32{64, 32}, [2]uint32{128, 128})
	allocs := testing.AllocsPerRun(100, func() {
		if err := ApplySpans(buf, fresh, recs); err != nil {
			t.Fatalf("ApplySpans: %v", err)
		}
	})
	if allocs != 0 {
		t.Fatalf("ApplySpans allocated %v times per run, want 0", allocs)
	}
}

func TestParseSpans(t *testing.T) {
	tests := []struct {
		name    string
		records []byte
		want    []Span
	}{
		{
			name:    "two records keep their order",
			records: records([2]uint32{2, 3}, [2]uint32{100, 1}),
			want:    []Span{{Off: 2, Len: 3}, {Off: 100, Len: 1}},
		},
		{
			name:    "128 records are accepted",
			records: records(consecutiveRecords(maxSpanRecords)...),
			want:    consecutiveSpans(maxSpanRecords),
		},
		{
			name:    "range ending at the uint32 maximum",
			records: records([2]uint32{math.MaxUint32 - 1024, 1024}),
			want:    []Span{{Off: math.MaxUint32 - 1024, Len: 1024}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseSpans(tt.records)
			if err != nil {
				t.Fatalf("ParseSpans: %v", err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("spans = %v, want %v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Fatalf("spans[%d] = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestParseSpansEmpty(t *testing.T) {
	for _, recs := range [][]byte{nil, {}} {
		spans, err := ParseSpans(recs)
		if err != nil {
			t.Fatalf("ParseSpans(%v): %v", recs, err)
		}
		if spans != nil {
			t.Fatalf("spans = %v, want nil", spans)
		}
	}
}

func TestParseSpansErrors(t *testing.T) {
	tests := []struct {
		name    string
		records []byte
	}{
		{"size not multiple of eight", make([]byte, 7)},
		{"more than 128 records", records(consecutiveRecords(maxSpanRecords + 1)...)},
		{"zero length", records([2]uint32{0, 0})},
		{"length above maximum", records([2]uint32{0, 1025})},
		{"range overflows uint32", records([2]uint32{math.MaxUint32, 1})},
		{"maximum length overflows uint32", records([2]uint32{math.MaxUint32 - 1023, 1024})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spans, err := ParseSpans(tt.records)
			if !errors.Is(err, ErrSpans) {
				t.Fatalf("err = %v, want ErrSpans", err)
			}
			if spans != nil {
				t.Fatalf("spans = %v, want nil on error", spans)
			}
		})
	}
}

// consecutiveSpans returns n one-byte spans at consecutive offsets, matching
// consecutiveRecords.
func consecutiveSpans(n int) []Span {
	spans := make([]Span, n)
	for i := range spans {
		spans[i] = Span{Off: uint32(i), Len: 1}
	}
	return spans
}

func TestApplySpansProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(0x5eed))
	for iter := 0; iter < 800; iter++ {
		wire := make([]byte, rng.Intn(201))
		for i := range wire {
			wire[i] = byte(rng.Intn(256))
		}
		fresh := randomFresh(rng, len(wire))
		freshLen := 0
		for _, sp := range fresh {
			freshLen += sp.Len
		}
		recs := randomRecords(rng, freshLen)

		// Independent model: mark the union of record ranges in payload space
		// and map every marked byte to its wire offset.
		masked := make([]bool, freshLen)
		for i := 0; i < len(recs); i += spanRecordSize {
			off := int(binary.LittleEndian.Uint32(recs[i:]))
			length := int(binary.LittleEndian.Uint32(recs[i+4:]))
			for j := off; j < off+length; j++ {
				masked[j] = true
			}
		}
		want := append([]byte(nil), wire...)
		for _, sp := range fresh {
			for j := 0; j < sp.Len; j++ {
				if masked[sp.Payload+j] {
					want[sp.Wire+j] = MaskByte
				}
			}
		}

		before := append([]byte(nil), wire...)
		if err := ApplySpans(wire, fresh, recs); err != nil {
			t.Fatalf("iteration %d: ApplySpans(%x, %+v, %x): %v", iter, before, fresh, recs, err)
		}
		if len(wire) != len(before) {
			t.Fatalf("iteration %d: length = %d, want %d", iter, len(wire), len(before))
		}
		if !bytes.Equal(wire, want) {
			t.Fatalf("iteration %d: wire = %x, want %x (fresh %+v, records %x)", iter, wire, want, fresh, recs)
		}
	}
}

// consecutiveRecords returns n consecutive one-byte {off, len} pairs.
func consecutiveRecords(n int) [][2]uint32 {
	pairs := make([][2]uint32, n)
	for i := range pairs {
		pairs[i] = [2]uint32{uint32(i), 1}
	}
	return pairs
}

// randomFresh builds a valid mapping of one to five runs. Wire runs may have
// gaps between them; payload runs are contiguous.
func randomFresh(rng *rand.Rand, wireLen int) []framer.WireSpan {
	if wireLen == 0 {
		return []framer.WireSpan{{}}
	}
	limit := 5
	if wireLen < limit {
		limit = wireLen
	}
	count := 1 + rng.Intn(limit)
	fresh := make([]framer.WireSpan, 0, count)
	pos, payload := 0, 0
	for remaining := count; remaining > 0; remaining-- {
		maxGap := wireLen - pos - remaining
		if maxGap > 0 {
			pos += rng.Intn(maxGap + 1)
		}
		maxLen := wireLen - pos - (remaining - 1)
		length := 1 + rng.Intn(maxLen)
		fresh = append(fresh, framer.WireSpan{Wire: pos, Payload: payload, Len: length})
		pos += length
		payload += length
	}
	return fresh
}

// randomRecords builds up to 128 valid records for the given fresh length.
func randomRecords(rng *rand.Rand, freshLen int) []byte {
	if freshLen == 0 {
		return nil
	}
	count := rng.Intn(maxSpanRecords + 1)
	if count == 0 {
		return nil
	}
	recs := make([]byte, 0, count*spanRecordSize)
	maxLen := freshLen
	if maxLen > maxSpanLen {
		maxLen = maxSpanLen
	}
	for i := 0; i < count; i++ {
		length := 1 + rng.Intn(maxLen)
		off := rng.Intn(freshLen - length + 1)
		recs = binary.LittleEndian.AppendUint32(recs, uint32(off))
		recs = binary.LittleEndian.AppendUint32(recs, uint32(length))
	}
	return recs
}
