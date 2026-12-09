package framer

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// This file is the P3 differential oracle: the strict chunked decoder is
// compared with net/http over a generated corpus. The strict subset requires
// identical accept/reject decisions and identical decoded bodies.
//
// net/http is deliberately laxer than this decoder in three places. It accepts
// chunk extensions, a trailer section, and trailing whitespace in the size
// line; I3.2 refuses all three. Those cases are asserted as documented
// divergences, not silently skipped.

type diffCase struct {
	name   string
	body   string
	strict bool
}

// buildDiffCases returns at least 500 cases: generated valid chunkings, strict
// malformed classes that both sides refuse, and the three documented
// divergences.
func buildDiffCases() []diffCase {
	rng := uint64(0x5eed)
	next := func(n int) int {
		rng = rng*6364136223846793005 + 1442695040888963407
		return int((rng >> 33) % uint64(n))
	}
	payload := func(n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			b.WriteByte(byte(next(256)))
		}
		return b.String()
	}
	chunked := func(data string, chunk int) string {
		var b strings.Builder
		for len(data) > 0 {
			n := chunk
			if n <= 0 || n > len(data) {
				n = len(data)
			}
			fmt.Fprintf(&b, "%x\r\n%s\r\n", n, data[:n])
			data = data[n:]
		}
		b.WriteString("0\r\n\r\n")
		return b.String()
	}

	var cases []diffCase
	add := func(name, body string, strict bool) {
		cases = append(cases, diffCase{name: name, body: body, strict: strict})
	}

	// Hand-written valid cases.
	for _, tc := range []struct {
		name, payload string
		chunk         int
	}{
		{name: "empty", payload: "", chunk: 1},
		{name: "one", payload: "A", chunk: 1},
		{name: "wiki", payload: "Wikipedia", chunk: 4},
		{name: "binary", payload: "\x00\r\n\xff\x80", chunk: 2},
		{name: "large", payload: strings.Repeat("0123456789abcdef", 64), chunk: 37},
		{name: "single chunk", payload: strings.Repeat("x", 300), chunk: 300},
		{name: "one byte chunks", payload: "abcdefghij", chunk: 1},
	} {
		add("valid "+tc.name, chunked(tc.payload, tc.chunk), true)
	}
	add("valid uppercase size", "A\r\n0123456789\r\n0\r\n\r\n", true)
	add("valid leading zero size", "0005\r\nhello\r\n0\r\n\r\n", true)
	add("valid 16 digit size", "0000000000000005\r\nhello\r\n0\r\n\r\n", true)

	// Strict malformed classes: both decoders refuse them.
	add("malformed 17 digits", "00000000000000000\r\n\r\n", true)
	add("malformed huge size", "ffffffffffffffff\r\n", true)
	add("malformed bare LF size", "5\nhello\n0\n\n", true)
	add("malformed CR without LF", "5\rXhello\r\n0\r\n\r\n", true)
	add("malformed empty size", "\r\nhello\r\n0\r\n\r\n", true)
	add("malformed leading space", " 5\r\nhello\r\n0\r\n\r\n", true)
	add("malformed plus", "+5\r\nhello\r\n0\r\n\r\n", true)
	add("malformed non hex", "g\r\nhello\r\n0\r\n\r\n", true)
	add("malformed missing data CRLF", "5\r\nhelloXX0\r\n\r\n", true)
	add("malformed bare LF after data", "5\r\nhello\n0\r\n\r\n", true)
	add("malformed missing last CRLF", "5\r\nhello\r\n0\r\n", true)
	add("malformed truncated data", "5\r\nhel", true)
	add("malformed truncated size", "5\r", true)

	// Documented divergences: net/http accepts, the strict decoder refuses.
	add("divergence extension", "5;foo=bar\r\nhello\r\n0\r\n\r\n", false)
	add("divergence trailer", "5\r\nhello\r\n0\r\nX-Foo: bar\r\n\r\n", false)
	add("divergence trailing space", "5 \r\nhello\r\n0\r\n\r\n", false)

	// Generated valid chunkings: random payloads and random chunk sizes.
	for i := 0; i < 350; i++ {
		data := payload(next(200))
		chunk := next(17) + 1
		add(fmt.Sprintf("generated valid %d", i), chunked(data, chunk), true)
	}

	// Generated malformed variants of valid bodies: both sides must refuse.
	for i := 0; i < 180; i++ {
		data := payload(next(120) + 1)
		body := chunked(data, next(13)+1)
		switch i % 4 {
		case 0:
			body = strings.Replace(body, "\r\n", "\n", 1)
		case 1:
			body = strings.TrimSuffix(body, "\r\n")
		case 2:
			body = " " + body
		case 3:
			body = strings.Replace(body, "\r\n", "\rX", 1)
		}
		add(fmt.Sprintf("generated malformed %d", i), body, true)
	}
	return cases
}

// decodeStrict runs the strict decoder over one body and returns the joined
// decoded payload.
func decodeStrict(t *testing.T, body string) ([]byte, error) {
	t.Helper()
	dec, err := NewChunked(strings.NewReader(body), Limits{MaxBody: 1 << 20})
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 4096)
	var payload []byte
	for {
		piece, err := dec.Next(buf)
		if err == io.EOF {
			return payload, nil
		}
		if err != nil {
			return payload, err
		}
		payload = append(payload, piece.Payload()...)
	}
}

// decodeNetHTTP runs net/http over the same body.
func decodeNetHTTP(body string) ([]byte, error) {
	raw := "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n" + body
	resp, err := http.ReadResponse(bufio.NewReader(strings.NewReader(raw)), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func TestChunkedDifferential(t *testing.T) {
	cases := buildDiffCases()
	if len(cases) < 500 {
		t.Fatalf("corpus has %d cases, want at least 500", len(cases))
	}
	strict, divergences, mismatches := 0, 0, 0
	for _, tc := range cases {
		ours, oursErr := decodeStrict(t, tc.body)
		ref, refErr := decodeNetHTTP(tc.body)
		if !tc.strict {
			divergences++
			if oursErr == nil || refErr != nil {
				mismatches++
				t.Errorf("%s: documented divergence changed: ours=%v ref=%v", tc.name, oursErr, refErr)
			}
			continue
		}
		strict++
		if (oursErr == nil) != (refErr == nil) {
			mismatches++
			t.Errorf("%s: accept/reject mismatch: ours=%v ref=%v body=%q", tc.name, oursErr, refErr, tc.body)
			continue
		}
		if oursErr == nil && !bytes.Equal(ours, ref) {
			mismatches++
			t.Errorf("%s: decoded bytes differ: ours=%q ref=%q", tc.name, ours, ref)
		}
	}
	t.Logf("differential: %d strict cases, %d documented divergences, %d mismatches", strict, divergences, mismatches)
	if mismatches != 0 {
		t.Fatalf("differential mismatches = %d", mismatches)
	}
}
