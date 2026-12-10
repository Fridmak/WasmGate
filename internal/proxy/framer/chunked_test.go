package framer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"wasmgate/internal/plugin/abi4/envelope"
	"wasmgate/internal/plugin/abi4/plan"
)

// chunkReader returns at most n bytes per Read so a test can force any
// segmentation of one body.
type chunkReader struct {
	data []byte
	n    int
}

func (r *chunkReader) Read(p []byte) (int, error) {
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

// pushbackReader records bytes returned through Unread.
type pushbackReader struct {
	chunkReader
	pushed []byte
}

func (r *pushbackReader) Unread(p []byte) { r.pushed = append(r.pushed, p...) }

type chunkResult struct {
	wire    []byte
	payload []byte
	first   int
	last    int
	terms   int
}

// decodeChunked consumes one body and returns the joined wire and payload. A
// readSize of zero uses one read per request; any other value forces short
// reads.
func decodeChunked(t *testing.T, body string, lim Limits, readSize int) (chunkResult, error) {
	t.Helper()
	var src io.Reader = strings.NewReader(body)
	if readSize > 0 {
		src = &chunkReader{data: []byte(body), n: readSize}
	}
	dec, err := NewChunked(src, lim)
	if err != nil {
		return chunkResult{}, err
	}
	var out chunkResult
	buf := make([]byte, 64)
	for {
		piece, err := dec.Next(buf)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		if len(piece.Wire) > len(buf) {
			t.Fatalf("piece wire %d exceeds buffer %d", len(piece.Wire), len(buf))
		}
		if piece.PayloadLen < 0 || piece.PayloadOff+piece.PayloadLen > len(piece.Wire) {
			t.Fatalf("payload view [%d,%d) outside wire %d", piece.PayloadOff, piece.PayloadOff+piece.PayloadLen, len(piece.Wire))
		}
		out.wire = append(out.wire, piece.Wire...)
		out.payload = append(out.payload, piece.Payload()...)
		if piece.Flags&plan.FlagFirst != 0 {
			out.first++
			if len(out.wire) != len(piece.Wire) {
				t.Fatalf("First on a later piece")
			}
		}
		if piece.Flags&plan.FlagLast != 0 {
			out.last++
			if piece.PayloadLen != 0 && piece.Flags&plan.FlagTruncated == 0 {
				t.Fatalf("Last on a complete piece with %d payload bytes", piece.PayloadLen)
			}
			if piece.PayloadLen == 0 {
				out.terms++
			}
		}
		if piece.PayloadLen == 0 && piece.Flags&plan.FlagLast == 0 {
			t.Fatalf("empty piece without Last")
		}
	}
}

func TestChunkedValid(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		payload string
		read    int
	}{
		{name: "empty", body: "0\r\n\r\n"},
		{name: "single", body: "5\r\nhello\r\n0\r\n\r\n", payload: "hello"},
		{name: "multi", body: "1\r\na\r\n2\r\nbc\r\n3\r\ndef\r\n0\r\n\r\n", payload: "abcdef"},
		{name: "uppercase hex", body: "A\r\n0123456789\r\n0\r\n\r\n", payload: "0123456789"},
		{name: "leading zeros", body: "0000000000000005\r\nhello\r\n0\r\n\r\n", payload: "hello"},
		{name: "zero length middle", body: "0\r\n\r\n"},
		{name: "binary payload", body: "4\r\n\x00\r\n\xff\r\n0\r\n\r\n", payload: "\x00\r\n\xff"},
		{name: "one byte reads", body: "3\r\nabc\r\n2\r\nde\r\n0\r\n\r\n", payload: "abcde", read: 1},
		{name: "two byte reads", body: "5\r\nhello\r\n0\r\n\r\n", payload: "hello", read: 2},
		{name: "seven byte reads", body: "a\r\n0123456789\r\n0\r\n\r\n", payload: "0123456789", read: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := decodeChunked(t, tc.body, Limits{MaxBody: 1 << 20}, tc.read)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if string(res.wire) != tc.body {
				t.Fatalf("wire = %q, want the exact input %q", res.wire, tc.body)
			}
			if string(res.payload) != tc.payload {
				t.Fatalf("payload = %q, want %q", res.payload, tc.payload)
			}
			if res.first != 1 || res.last != 1 {
				t.Fatalf("First=%d Last=%d, want 1 and 1", res.first, res.last)
			}
			if res.terms != 1 {
				t.Fatalf("terminal pieces = %d, want 1", res.terms)
			}
		})
	}
}

func TestChunkedRefuses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		maxBody int64
		want    error
	}{
		{name: "17 hex digits", body: "00000000000000000\r\n\r\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "size above max body", body: "11\r\n0123456789abcdef\r\n0\r\n\r\n", maxBody: 16, want: ErrTooLarge},
		{name: "total above max body", body: "9\r\n012345678\r\n9\r\n012345678\r\n0\r\n\r\n", maxBody: 10, want: ErrTooLarge},
		{name: "huge size", body: "ffffffffffffffff\r\n", maxBody: 1 << 20, want: ErrTooLarge},
		{name: "bare LF in size", body: "5\nhello\n0\n\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "CR without LF", body: "5\rXhello\r\n0\r\n\r\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "chunk extension", body: "5;foo=bar\r\nhello\r\n0\r\n\r\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "trailing space", body: "5 \r\nhello\r\n0\r\n\r\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "leading space", body: " 5\r\nhello\r\n0\r\n\r\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "plus sign", body: "+5\r\nhello\r\n0\r\n\r\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "empty size", body: "\r\nhello\r\n0\r\n\r\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "non hex", body: "g\r\nhello\r\n0\r\n\r\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "missing data CRLF", body: "5\r\nhelloXX0\r\n\r\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "bare LF after data", body: "5\r\nhello\n0\r\n\r\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "missing last CRLF", body: "5\r\nhello\r\n0\r\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "trailer", body: "5\r\nhello\r\n0\r\nX-Foo: bar\r\n\r\n", maxBody: 1 << 20, want: ErrFraming},
		{name: "truncated data", body: "5\r\nhel", maxBody: 1 << 20, want: ErrFraming},
		{name: "truncated size", body: "5\r", maxBody: 1 << 20, want: ErrFraming},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeChunked(t, tc.body, Limits{MaxBody: tc.maxBody}, 0); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestChunkedRejectsSmallBuffer(t *testing.T) {
	dec, err := NewChunked(strings.NewReader("5\r\nhello\r\n0\r\n\r\n"), Limits{MaxBody: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dec.Next(make([]byte, 4)); !errors.Is(err, ErrFraming) {
		t.Fatalf("error = %v, want ErrFraming", err)
	}
}

func TestChunkedPushesBackPipelinedBytes(t *testing.T) {
	src := &pushbackReader{chunkReader: chunkReader{data: []byte("1\r\nA\r\n0\r\n\r\nNEXT"), n: 64}}
	dec, err := NewChunked(src, Limits{MaxBody: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	var payload []byte
	for {
		piece, err := dec.Next(buf)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		payload = append(payload, piece.Payload()...)
	}
	if string(payload) != "A" {
		t.Fatalf("payload = %q", payload)
	}
	if string(src.pushed) != "NEXT" {
		t.Fatalf("pushed back %q, want NEXT", src.pushed)
	}
}

func TestChunkedFramingDecision(t *testing.T) {
	split := func(head string) ([]byte, []envelope.Ent) {
		var index [8]envelope.Ent
		n, _, err := envelope.SplitHeaders([]byte(head), index[:])
		if err != nil {
			t.Fatalf("split head: %v", err)
		}
		return []byte(head), index[:n]
	}
	request := func(head string, allow bool) (Framing, error) {
		block, index := split(head)
		return RequestFraming(block, index, Limits{MaxBody: 1 << 20, AllowChunked: allow})
	}
	response := func(head string, allowChunked, allowSSE bool) (Framing, error) {
		block := []byte(head)
		var index [8]envelope.Ent
		n, line, err := envelope.SplitResponseHeaders(block, index[:])
		if err != nil {
			t.Fatalf("split head: %v", err)
		}
		status := 0
		for _, c := range block[line.PathOff : line.PathOff+uint32(line.PathLen)] {
			status = status*10 + int(c-'0')
		}
		return ResponseFraming(block, index[:n], status, false, Limits{MaxBody: 1 << 20, AllowChunked: allowChunked, AllowSSE: allowSSE})
	}

	if f, err := request("POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n", false); !errors.Is(err, ErrFraming) {
		t.Fatalf("chunked request without the key: %+v, %v", f, err)
	}
	if f, err := request("POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n", true); err != nil || f.Kind != Chunked || f.Length != 0 {
		t.Fatalf("chunked request = %+v, %v", f, err)
	}
	if _, err := request("POST / HTTP/1.1\r\nTransfer-Encoding: chunked\r\nContent-Length: 4\r\n\r\n", true); !errors.Is(err, ErrFraming) {
		t.Fatalf("TE+CL request error = %v, want ErrFraming", err)
	}
	if f, err := response("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n", true, false); err != nil || f.Kind != Chunked {
		t.Fatalf("chunked response = %+v, %v", f, err)
	}
	if _, err := response("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nContent-Length: 4\r\n\r\n", true, false); !errors.Is(err, ErrFraming) {
		t.Fatalf("TE+CL response error = %v, want ErrFraming", err)
	}
	if f, err := response("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream; charset=utf-8\r\nTransfer-Encoding: chunked\r\n\r\n", false, true); err != nil || f.Kind != SSE || !f.SSEChunked {
		t.Fatalf("SSE response = %+v, %v", f, err)
	}
	if f, err := response("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Length: 99\r\n\r\n", false, true); err != nil || f.Kind != SSE || f.Length != 99 {
		t.Fatalf("SSE identity response = %+v, %v", f, err)
	}
	if _, err := response("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n", false, true); !errors.Is(err, ErrFraming) {
		t.Fatalf("close-delimited SSE error = %v, want ErrFraming", err)
	}
	if _, err := response("HTTP/1.1 204 No Content\r\nTransfer-Encoding: chunked\r\n\r\n", true, true); !errors.Is(err, ErrFraming) {
		t.Fatalf("204 chunked error = %v, want ErrFraming", err)
	}
}

// TestChunkedWireEqualsInput is the I3.1 identity check: for random payloads
// and random chunkings, the forwarded bytes are the exact input.
func TestChunkedWireEqualsInput(t *testing.T) {
	rng := uint64(1)
	randByte := func() byte {
		rng = rng*6364136223846793005 + 1442695040888963407
		return byte(rng >> 33)
	}
	for iter := 0; iter < 200; iter++ {
		size := int(randByte() % 200)
		payload := make([]byte, size)
		for i := range payload {
			payload[i] = randByte()
		}
		var body bytes.Buffer
		for left := payload; len(left) > 0; {
			n := int(randByte()%9) + 1
			if n > len(left) {
				n = len(left)
			}
			fmt.Fprintf(&body, "%x\r\n", n)
			body.Write(left[:n])
			body.WriteString("\r\n")
			left = left[n:]
		}
		body.WriteString("0\r\n\r\n")
		res, err := decodeChunked(t, body.String(), Limits{MaxBody: 1 << 20}, int(randByte()%7))
		if err != nil {
			t.Fatalf("iter %d: decode: %v", iter, err)
		}
		if !bytes.Equal(res.wire, body.Bytes()) {
			t.Fatalf("iter %d: wire differs from input", iter)
		}
		if !bytes.Equal(res.payload, payload) {
			t.Fatalf("iter %d: payload differs", iter)
		}
	}
}
