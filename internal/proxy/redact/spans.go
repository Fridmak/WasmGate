package redact

import (
	"encoding/binary"
	"errors"
	"math"

	"wasmgate/internal/proxy/framer"
)

// MaskByte is the byte written over every masked position. Masking replaces
// bytes one for one, so the wire length is preserved.
const MaskByte byte = '*'

// ErrSpans reports an invalid span record payload or an invalid fresh payload
// mapping. ApplySpans returns it without modifying the wire buffer.
var ErrSpans = errors.New("redact: invalid spans")

// Span is one decoded OUT section 9 record. Off is the byte offset in the
// fresh payload and Len is the byte length. ParseSpans validates the record
// structure only; whether [Off, Off+Len) fits a particular body is decided by
// ApplySpans.
type Span struct {
	Off uint32
	Len uint32
}

const (
	// spanRecordSize is the encoded size of one {off u32, len u32} record.
	spanRecordSize = 8
	// maxSpanRecords bounds the records in one OUT section 9 payload.
	maxSpanRecords = 128
	// maxSpanLen bounds one record length in bytes.
	maxSpanLen = 1024
)

// ApplySpans masks the fresh payload ranges named by records in wire.
//
// records is the raw payload of OUT section 9: consecutive little-endian
// {off u32, len u32} pairs. Offsets and lengths are in fresh payload space,
// not in wire or overlap space. fresh maps payload runs to wire offsets; its
// segments cover every payload byte exactly once, in order, while their wire
// runs may be separated by framing bytes that are not payload.
//
// ApplySpans validates every record and the whole fresh mapping before the
// first write, so an invalid input leaves wire byte for byte unchanged. A
// record may cross several fresh segments: each touched payload run is masked
// at its own wire offset and the bytes between runs are left alone. An empty
// records slice is a no-op that returns nil, whatever fresh holds.
//
// It returns ErrSpans when records is not a sequence of 8-byte records, holds
// more than 128 records, or contains a record that is empty, longer than 1024
// bytes, wraps uint32, or reaches past the fresh payload; and when fresh
// contains a negative offset or length, a run outside wire, a payload that
// does not start at zero or is not contiguous, or wire runs that overlap or go
// backwards.
//
// A successful call does not allocate and preserves len(wire).
func ApplySpans(wire []byte, fresh []framer.WireSpan, records []byte) error {
	if len(records) == 0 {
		return nil
	}
	freshLen, err := validateFresh(wire, fresh)
	if err != nil {
		return err
	}
	// The first walk validates every record against the payload without
	// touching wire, so a late invalid record cannot leave a partial mask.
	if err := walkSpans(records, func(off, length uint32) error {
		if uint64(off)+uint64(length) > uint64(freshLen) { //nolint:gosec // freshLen is a validated non-negative length
			return ErrSpans
		}
		return nil
	}); err != nil {
		return err
	}
	return walkSpans(records, func(off, length uint32) error {
		maskFresh(wire, fresh, int(off), int(off+length))
		return nil
	})
}

// ParseSpans decodes the raw OUT section 9 payload into spans in guest order.
//
// It validates the record structure only: the payload size and count bounds, a
// non-zero length within maxSpanLen, and a range that does not wrap uint32. It
// does not know the body, so whether a span fits the fresh payload is checked
// only by ApplySpans. An empty records slice returns nil, nil.
//
// It returns ErrSpans when records is not a whole number of 8-byte records,
// holds more than 128 records, or contains an invalid record. The returned
// slice is nil on error. ParseSpans allocates; it serves development and
// conformance tooling, not the data path.
func ParseSpans(records []byte) ([]Span, error) {
	if len(records) == 0 {
		return nil, nil
	}
	spans := make([]Span, 0, len(records)/spanRecordSize)
	if err := walkSpans(records, func(off, length uint32) error {
		spans = append(spans, Span{Off: off, Len: length})
		return nil
	}); err != nil {
		return nil, err
	}
	return spans, nil
}

// walkSpans checks the record payload structure and calls fn for every record
// in order. It enforces the whole-record size, count, length and uint32 range
// rules shared by ApplySpans and ParseSpans; bounds against a concrete fresh
// payload belong to the caller. fn must not be nil. It returns ErrSpans for an
// invalid payload and otherwise the first error fn returns.
func walkSpans(records []byte, fn func(off, length uint32) error) error {
	if len(records)%spanRecordSize != 0 || len(records)/spanRecordSize > maxSpanRecords {
		return ErrSpans
	}
	for i := 0; i < len(records); i += spanRecordSize {
		off := binary.LittleEndian.Uint32(records[i:])
		length := binary.LittleEndian.Uint32(records[i+4:])
		if length == 0 || length > maxSpanLen || uint64(off)+uint64(length) > math.MaxUint32 {
			return ErrSpans
		}
		if err := fn(off, length); err != nil {
			return err
		}
	}
	return nil
}

// validateFresh checks the payload and wire ordering of the fresh mapping and
// returns the fresh payload length. The mapping must start at payload zero,
// cover payload without gaps or overlaps, and never leave wire.
func validateFresh(wire []byte, fresh []framer.WireSpan) (int, error) {
	wireLen := len(wire)
	payload, wireEnd := 0, 0
	for _, sp := range fresh {
		// Len >= 0 first keeps the subtraction from overflowing; Wire is then
		// compared against the room left in wire.
		if sp.Len < 0 || sp.Wire < 0 || sp.Wire > wireLen-sp.Len {
			return 0, ErrSpans
		}
		if sp.Wire < wireEnd || sp.Payload != payload {
			return 0, ErrSpans
		}
		if sp.Len > wireLen-payload {
			return 0, ErrSpans
		}
		payload += sp.Len
		wireEnd = sp.Wire + sp.Len
	}
	return payload, nil
}

// maskFresh overwrites the wire bytes that carry payload range [off, end). It
// walks only the segments the range touches, so framing bytes between wire
// runs are not modified.
func maskFresh(wire []byte, fresh []framer.WireSpan, off, end int) {
	for _, sp := range fresh {
		segEnd := sp.Payload + sp.Len
		if segEnd <= off {
			continue
		}
		if sp.Payload >= end {
			break
		}
		lo, hi := off, end
		if lo < sp.Payload {
			lo = sp.Payload
		}
		if hi > segEnd {
			hi = segEnd
		}
		w := sp.Wire + (lo - sp.Payload)
		for i := w; i < w+(hi-lo); i++ {
			wire[i] = MaskByte
		}
	}
}
