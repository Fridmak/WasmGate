package redact

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"wasmgate/internal/plugin/abi4/envelope"
	"wasmgate/internal/proxy/framer"
)

// BenchmarkApplySpans measures span redaction on a 4 KiB and a 64 KiB framed
// wire with 16 records of 32 bytes each (A30). The payload is carried in four
// runs separated by eight framing bytes, so records near a run boundary walk
// several segments. The wire is transformed in place and later iterations run
// on already-masked bytes: ApplySpans never reads a wire byte and stores
// MaskByte unconditionally, so every iteration executes the same validation and
// stores as the first one. A per-iteration copy would add a buffer copy that
// production does not make, because the wire is already in the relay buffer.
func BenchmarkApplySpans(b *testing.B) {
	for _, size := range []int{4 * 1024, 64 * 1024} {
		b.Run(fmt.Sprintf("wire=%dKiB", size/1024), func(b *testing.B) {
			wire, fresh, records := spanBenchWire(size)
			b.ReportAllocs()
			b.SetBytes(int64(len(wire)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := ApplySpans(wire, fresh, records); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// spanBenchWire returns a size-byte wire whose payload is split into four runs
// with eight framing bytes between them, the fresh mapping of that wire, and 16
// evenly spread 32-byte records. The records stay inside the payload.
func spanBenchWire(size int) (wire []byte, fresh []framer.WireSpan, records []byte) {
	const (
		runs      = 4
		framing   = 8
		spanCount = 16
		spanLen   = 32
	)
	wire = bytes.Repeat([]byte{'x'}, size)
	payload := size - (runs-1)*framing
	runLen := payload / runs
	fresh = make([]framer.WireSpan, 0, runs)
	wireOff, payloadOff := 0, 0
	for i := 0; i < runs; i++ {
		length := runLen
		if i == runs-1 {
			length = payload - payloadOff
		}
		fresh = append(fresh, framer.WireSpan{Wire: wireOff, Payload: payloadOff, Len: length})
		wireOff += length + framing
		payloadOff += length
	}
	step := payload / spanCount
	for i := 0; i < spanCount; i++ {
		records = binary.LittleEndian.AppendUint32(records, uint32(i*step))
		records = binary.LittleEndian.AppendUint32(records, spanLen)
	}
	return wire, fresh, records
}

// BenchmarkApplyHeaderOps measures a request head of 4 KiB with 32 headers
// where eight values are masked and eight header lines are dropped (A33). The
// index is rebuilt with envelope.SplitHeaders on every iteration because
// ApplyHeaderOps reuses it as scratch for the re-parse; that split is the
// caller-side per-head work and is part of the measured cost. The rebuilt head
// is allocated on every call, so allocs/op includes it.
func BenchmarkApplyHeaderOps(b *testing.B) {
	head := headerBenchHead(4 * 1024)
	records := headerBenchOps()
	idx := make([]envelope.Ent, 64)
	b.ReportAllocs()
	b.SetBytes(int64(len(head)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		n, _, err := envelope.SplitHeaders(head, idx)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := ApplyHeaderOps(head, idx[:n], records, true); err != nil {
			b.Fatal(err)
		}
	}
}

// headerBenchHead builds a request head of exactly size bytes with 32
// X-Bench-NN headers. The value length is chosen so the fixed parts add up to
// size; the remainder pads the first value.
func headerBenchHead(size int) []byte {
	const (
		count        = 32
		prefix       = "GET /bench HTTP/1.1\r\nHost: example.test\r\n"
		lineOverhead = len("X-Bench-00: \r\n")
	)
	remaining := size - len(prefix) - len("\r\n") - count*lineOverhead
	valueLen := remaining / count
	extra := remaining - valueLen*count
	var b strings.Builder
	b.Grow(size)
	b.WriteString(prefix)
	for i := 0; i < count; i++ {
		fmt.Fprintf(&b, "X-Bench-%02d: ", i)
		n := valueLen
		if i == 0 {
			n += extra
		}
		for j := 0; j < n; j++ {
			b.WriteByte(byte('a' + i%26))
		}
		b.WriteString("\r\n")
	}
	b.WriteString("\r\n")
	return []byte(b.String())
}

// headerBenchOps returns 16 records: a mask and a drop for every fourth
// header, so the rebuild touches eight values and removes eight lines.
func headerBenchOps() []byte {
	ops := make([]HeaderOp, 0, 16)
	for i := 0; i < 8; i++ {
		ops = append(ops, HeaderOp{Op: OpMask, Index: uint16(4 * i)})
		ops = append(ops, HeaderOp{Op: OpDrop, Index: uint16(4*i + 1)})
	}
	return encodeHeaderOps(ops...)
}
