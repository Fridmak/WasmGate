package redact

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"wasmgate/internal/plugin/abi4/envelope"
	"wasmgate/internal/plugin/abi4/output"
)

// ErrHeaderOps reports an invalid header-ops payload, an invalid header index,
// a forbidden header name or a rebuilt head that does not re-parse.
// ApplyHeaderOps returns it without modifying the input head.
var ErrHeaderOps = errors.New("redact: invalid header ops")

// Op is a header operation code from OUT section 10.
type Op uint8

const (
	// OpMask overwrites the bytes of one header value with MaskByte and keeps
	// the head length unchanged.
	OpMask Op = 1
	// OpDrop removes one complete header line, name through value and CRLF.
	OpDrop Op = 2
)

// HeaderOp is one decoded OUT section 10 record. Index addresses an entry of
// the header index built from the head that the operation applies to.
type HeaderOp struct {
	Op    Op
	Index uint16
}

// headerOpRecordSize is the encoded size of one {op u8, reserved u8, index u16}
// record.
const headerOpRecordSize = 4

// dropForbiddenNames lists the framing and hop-by-hop field names that cannot
// be dropped: removing them would desynchronize the HTTP/1 framing or the
// connection state of the upstream and downstream peers. The list is stored in
// lowercase because field names compare case-insensitively.
var dropForbiddenNames = [][]byte{
	[]byte("content-length"),
	[]byte("transfer-encoding"),
	[]byte("connection"),
	[]byte("upgrade"),
	[]byte("expect"),
	[]byte("keep-alive"),
	[]byte("te"),
	[]byte("trailer"),
	[]byte("proxy-connection"),
}

// maskForbiddenNames lists the framing field names that cannot be masked: their
// value must stay readable to both HTTP/1 parsers.
var maskForbiddenNames = [][]byte{
	[]byte("content-length"),
	[]byte("transfer-encoding"),
}

// ParseHeaderOps decodes the raw OUT section 10 payload into header operations
// in guest order.
//
// records is a sequence of little-endian {op u8, reserved u8, index u16}
// records of four bytes each. It validates the record structure only: whether
// an index fits a particular head and whether its name may be dropped or masked
// are decided by ApplyHeaderOps. An empty records slice returns nil, nil.
//
// It returns ErrHeaderOps when records is not a whole number of four-byte
// records, holds more than output.MaxHeaderOps records, sets a reserved byte,
// or names an operation other than OpMask or OpDrop. The returned slice is nil
// on error. ParseHeaderOps allocates; it serves development and conformance
// tooling, not the data path.
func ParseHeaderOps(records []byte) ([]HeaderOp, error) {
	if len(records) == 0 {
		return nil, nil
	}
	if len(records)%headerOpRecordSize != 0 {
		return nil, fmt.Errorf("%w: %d bytes is not a whole number of records", ErrHeaderOps, len(records))
	}
	if len(records)/headerOpRecordSize > output.MaxHeaderOps {
		return nil, fmt.Errorf("%w: %d records exceed %d", ErrHeaderOps, len(records)/headerOpRecordSize, output.MaxHeaderOps)
	}
	ops := make([]HeaderOp, 0, len(records)/headerOpRecordSize)
	for i := 0; i < len(records); i += headerOpRecordSize {
		op := Op(records[i])
		if records[i+1] != 0 {
			return nil, fmt.Errorf("%w: record %d has a non-zero reserved byte", ErrHeaderOps, i/headerOpRecordSize)
		}
		if op != OpMask && op != OpDrop {
			return nil, fmt.Errorf("%w: record %d has unknown op %d", ErrHeaderOps, i/headerOpRecordSize, op)
		}
		ops = append(ops, HeaderOp{Op: op, Index: binary.LittleEndian.Uint16(records[i+2:])})
	}
	return ops, nil
}

// ApplyHeaderOps rebuilds an HTTP/1 head with the mask and drop operations in
// records and returns the rebuilt head.
//
// idx is the header index of head as produced by envelope.SplitHeaders for a
// request or envelope.SplitResponseHeaders for a response; request selects
// which splitter re-parses the rebuilt head. records is the raw OUT section 10
// payload accepted by ParseHeaderOps.
//
// A mask overwrites the value bytes head[ValOff:ValOff+ValLen] with MaskByte and
// changes no other byte, so the head length stays the same. A drop removes the
// whole header line, name through value and CRLF; the order of the remaining
// headers is preserved. When records name the same index more than once, a drop
// wins over a mask and over another drop.
//
// Drop is refused for Content-Length, Transfer-Encoding, Connection, Upgrade,
// Expect, Keep-Alive, TE, Trailer and Proxy-Connection; mask is refused for
// Content-Length and Transfer-Encoding. Names compare case-insensitively.
//
// Every record, index and name is validated before the output is written, so
// head is never modified and stays intact on error. A non-empty records payload
// always returns a newly allocated slice; an empty payload returns head itself.
// idx is reused as scratch space by the re-parse, so after the call it no
// longer describes the input head and must not be read as a result.
//
// It returns an error wrapping ErrHeaderOps when records is malformed, an index
// is not below len(idx), an index entry does not fit head or does not point at a
// colon, a drop target does not end in CRLF, a name is forbidden for the
// requested operation, index entries overlap, or the rebuilt head fails to
// re-parse.
func ApplyHeaderOps(head []byte, idx []envelope.Ent, records []byte, request bool) ([]byte, error) {
	if len(records) == 0 {
		return head, nil
	}
	ops, err := ParseHeaderOps(records)
	if err != nil {
		return nil, err
	}
	var buf [output.MaxHeaderOps]headerLine
	drops := buf[:0]
	for i, op := range ops {
		line, err := checkHeaderOp(head, idx, op)
		if err != nil {
			return nil, err
		}
		if op.Op != OpDrop || hasDrop(ops[:i], op.Index) {
			continue
		}
		drops = append(drops, line)
	}
	slices.SortFunc(drops, func(a, b headerLine) int { return a.start - b.start })
	for i := 1; i < len(drops); i++ {
		if drops[i].start < drops[i-1].end {
			return nil, fmt.Errorf("%w: header index entries overlap", ErrHeaderOps)
		}
	}
	// A mask target must survive the rebuild. Overlapping index entries could
	// place it inside or across a dropped line even though the target index
	// itself is not dropped.
	for _, op := range ops {
		if op.Op != OpMask || hasDrop(ops, op.Index) {
			continue
		}
		e := idx[op.Index]
		if rangeOverlaps(drops, int(e.ValOff), int(e.ValOff)+int(e.ValLen)) {
			return nil, fmt.Errorf("%w: masked value overlaps a dropped header line", ErrHeaderOps)
		}
	}

	total := len(head)
	for _, r := range drops {
		total -= r.end - r.start
	}
	out := make([]byte, total)
	dst, prev := 0, 0
	for _, r := range drops {
		dst += copy(out[dst:], head[prev:r.start])
		prev = r.end
	}
	copy(out[dst:], head[prev:])

	for _, op := range ops {
		if op.Op != OpMask || hasDrop(ops, op.Index) {
			continue
		}
		e := idx[op.Index]
		off := int(e.ValOff) - droppedBefore(drops, int(e.ValOff))
		end := off + int(e.ValLen)
		for i := off; i < end; i++ {
			out[i] = MaskByte
		}
	}

	if err := splitHead(out, idx, request); err != nil {
		return nil, fmt.Errorf("%w: rebuilt head: %v", ErrHeaderOps, err)
	}
	return out, nil
}

// headerLine is the byte range [start, end) of one complete header line in a
// head, CRLF included.
type headerLine struct {
	start, end int
}

// checkHeaderOp validates one operation against head and idx and returns the
// byte range of its header line. It writes nothing. It returns an error
// wrapping ErrHeaderOps when the index is out of range, the index entry does
// not describe a header line of head, or the name is forbidden for the
// operation.
func checkHeaderOp(head []byte, idx []envelope.Ent, op HeaderOp) (headerLine, error) {
	if int(op.Index) >= len(idx) {
		return headerLine{}, fmt.Errorf("%w: header index %d is not below %d", ErrHeaderOps, op.Index, len(idx))
	}
	e := idx[op.Index]
	nameOff, nameLen := uint64(e.NameOff), uint64(e.NameLen)
	valOff, valLen := uint64(e.ValOff), uint64(e.ValLen)
	nameEnd := nameOff + nameLen
	if nameLen == 0 || nameEnd+1 > valOff || valOff+valLen > uint64(len(head)) || head[nameEnd] != ':' {
		return headerLine{}, fmt.Errorf("%w: header index %d does not describe a header line", ErrHeaderOps, op.Index)
	}
	name := head[nameOff:nameEnd]
	lineEnd := int(valOff + valLen) //nolint:gosec // bounded by the len(head) check above
	switch op.Op {
	case OpMask:
		if hasNameFold(name, maskForbiddenNames) {
			return headerLine{}, fmt.Errorf("%w: header %q cannot be masked", ErrHeaderOps, name)
		}
	case OpDrop:
		if hasNameFold(name, dropForbiddenNames) {
			return headerLine{}, fmt.Errorf("%w: header %q cannot be dropped", ErrHeaderOps, name)
		}
		if lineEnd+2 > len(head) || head[lineEnd] != '\r' || head[lineEnd+1] != '\n' {
			return headerLine{}, fmt.Errorf("%w: header index %d does not end in CRLF", ErrHeaderOps, op.Index)
		}
	}
	return headerLine{start: int(nameOff), end: lineEnd + 2}, nil //nolint:gosec // nameOff is below len(head) by the check above
}

// hasNameFold reports whether name equals one of the lowercase names under the
// case-insensitive comparison HTTP uses for field names.
func hasNameFold(name []byte, names [][]byte) bool {
	for _, want := range names {
		if bytes.EqualFold(name, want) {
			return true
		}
	}
	return false
}

// hasDrop reports whether ops contains a drop operation for index.
func hasDrop(ops []HeaderOp, index uint16) bool {
	for _, op := range ops {
		if op.Op == OpDrop && op.Index == index {
			return true
		}
	}
	return false
}

// rangeOverlaps reports whether [start, end) intersects one of the sorted,
// disjoint drop ranges.
func rangeOverlaps(drops []headerLine, start, end int) bool {
	for _, r := range drops {
		if start < r.end && r.start < end {
			return true
		}
	}
	return false
}

// droppedBefore returns the number of head bytes removed by drop ranges that
// end at or before off. drops must be sorted by start and disjoint.
func droppedBefore(drops []headerLine, off int) int {
	removed := 0
	for _, r := range drops {
		if r.end > off {
			break
		}
		removed += r.end - r.start
	}
	return removed
}

// splitHead re-parses a rebuilt head into idx, which must be at least as long
// as the header count. request selects the request or response grammar.
func splitHead(head []byte, idx []envelope.Ent, request bool) error {
	if request {
		_, _, err := envelope.SplitHeaders(head, idx)
		return err
	}
	_, _, err := envelope.SplitResponseHeaders(head, idx)
	return err
}
