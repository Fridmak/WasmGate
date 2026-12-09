package framer

import (
	"bytes"
	"io"
	"testing"
)

// FuzzChunked checks the decoder against arbitrary bytes. On success the
// forwarded wire bytes must be a prefix of the input (the decoder pushes
// trailing pipelined bytes back) and every payload view must lie inside its
// wire piece. A body the strict decoder accepts must also be accepted by
// net/http with the same decoded bytes: the strict grammar is a subset of the
// reference one.
func FuzzChunked(f *testing.F) {
	for _, seed := range []struct {
		body    string
		maxBody int
		buf     int
	}{
		{"0\r\n\r\n", 1 << 20, 64},
		{"5\r\nhello\r\n0\r\n\r\n", 1 << 20, 64},
		{"1\r\na\r\n2\r\nbc\r\n0\r\n\r\n", 1 << 20, 8},
		{"A\r\n0123456789\r\n0\r\n\r\n", 1 << 20, 16},
		{"0000000000000005\r\nhello\r\n0\r\n\r\n", 1 << 20, 64},
		{"5;ext\r\nhello\r\n0\r\n\r\n", 1 << 20, 64},
		{"5\r\nhello\r\n0\r\nX: y\r\n\r\n", 1 << 20, 64},
		{"5\nhello\n0\n\n", 1 << 20, 64},
		{"5\r\nhelloXX0\r\n\r\n", 1 << 20, 64},
		{"1\r\nA\r\n0\r\n\r\nNEXT", 1 << 20, 64},
		{"ffffffffffffffff\r\n", 1 << 20, 64},
	} {
		f.Add([]byte(seed.body), uint32(seed.maxBody), uint8(seed.buf))
	}
	f.Fuzz(func(t *testing.T, body []byte, maxBody uint32, bufSize uint8) {
		limit := int64(maxBody%(1<<20)) + 1
		size := int(bufSize%120) + 4
		dec, err := NewChunked(bytes.NewReader(body), Limits{MaxBody: limit})
		if err != nil {
			return
		}
		buf := make([]byte, size)
		var wire, payload []byte
		for {
			piece, err := dec.Next(buf)
			if err == io.EOF {
				break
			}
			if err != nil {
				return
			}
			if piece.PayloadOff < 0 || piece.PayloadLen < 0 || piece.PayloadOff+piece.PayloadLen > len(piece.Wire) {
				t.Fatalf("payload view [%d,%d) outside wire %d", piece.PayloadOff, piece.PayloadOff+piece.PayloadLen, len(piece.Wire))
			}
			if len(piece.Wire) > size {
				t.Fatalf("piece wire %d exceeds buffer %d", len(piece.Wire), size)
			}
			wire = append(wire, piece.Wire...)
			payload = append(payload, piece.Payload()...)
		}
		if !bytes.HasPrefix(body, wire) {
			t.Fatalf("forwarded wire is not a prefix of the input")
		}
		if int64(len(payload)) > limit {
			t.Fatalf("decoded %d bytes above max body %d", len(payload), limit)
		}
		ref, refErr := decodeNetHTTP(string(body))
		if refErr != nil {
			t.Fatalf("strict decoder accepted a body net/http refuses: %v", refErr)
		}
		if !bytes.Equal(ref, payload) {
			t.Fatalf("decoded payload differs from net/http: %q vs %q", payload, ref)
		}
	})
}
