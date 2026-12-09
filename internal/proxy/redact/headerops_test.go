package redact

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"wasmgate/internal/plugin/abi4/envelope"
)

const (
	requestHead = "GET /path?q=1 HTTP/1.1\r\n" +
		"Host: example.com\r\n" +
		"X-Secret: hunter2\r\n" +
		"Content-Length: 5\r\n" +
		"Connection: keep-alive\r\n" +
		"\r\n"

	responseHead = "HTTP/1.1 200 OK\r\n" +
		"Content-Type: text/plain\r\n" +
		"X-Token: abc123\r\n" +
		"Content-Length: 0\r\n" +
		"\r\n"
)

// forbiddenHeaderNames are the names that cannot be dropped; the first two
// also cannot be masked.
var forbiddenHeaderNames = []string{
	"Content-Length",
	"Transfer-Encoding",
	"Connection",
	"Upgrade",
	"Expect",
	"Keep-Alive",
	"TE",
	"Trailer",
	"Proxy-Connection",
}

// encodeHeaderOps serializes operations as a raw OUT section 10 payload.
func encodeHeaderOps(ops ...HeaderOp) []byte {
	out := make([]byte, 0, len(ops)*headerOpRecordSize)
	for _, op := range ops {
		out = append(out, byte(op.Op), 0)
		out = binary.LittleEndian.AppendUint16(out, op.Index)
	}
	return out
}

// splitHeadIdx parses a request or response head and returns its header index.
// ApplyHeaderOps reuses this slice as scratch, so tests must split again after
// a successful call or copy the entries they need first.
func splitHeadIdx(t *testing.T, head []byte, request bool) []envelope.Ent {
	t.Helper()
	idx := make([]envelope.Ent, 64)
	var (
		n   int
		err error
	)
	if request {
		n, _, err = envelope.SplitHeaders(head, idx)
	} else {
		n, _, err = envelope.SplitResponseHeaders(head, idx)
	}
	if err != nil {
		t.Fatalf("split head: %v", err)
	}
	return idx[:n]
}

// applyHeaderOps runs ApplyHeaderOps with a fresh index and fails the test on
// error.
func applyHeaderOps(t *testing.T, head []byte, request bool, ops ...HeaderOp) []byte {
	t.Helper()
	out, err := ApplyHeaderOps(head, splitHeadIdx(t, head, request), encodeHeaderOps(ops...), request)
	if err != nil {
		t.Fatalf("ApplyHeaderOps: %v", err)
	}
	return out
}

// forbiddenHead builds a head with a Host header followed by one header per
// name. Header i+1 carries names[i].
func forbiddenHead(t *testing.T, names []string) ([]byte, []envelope.Ent) {
	t.Helper()
	var b strings.Builder
	b.WriteString("GET / HTTP/1.1\r\nHost: example.com\r\n")
	for i, name := range names {
		fmt.Fprintf(&b, "%s: v%d\r\n", name, i)
	}
	b.WriteString("\r\n")
	head := []byte(b.String())
	return head, splitHeadIdx(t, head, true)
}

func TestParseHeaderOps(t *testing.T) {
	got, err := ParseHeaderOps(encodeHeaderOps(
		HeaderOp{Op: OpMask, Index: 0},
		HeaderOp{Op: OpDrop, Index: 3},
		HeaderOp{Op: OpMask, Index: 65535},
	))
	if err != nil {
		t.Fatalf("ParseHeaderOps: %v", err)
	}
	want := []HeaderOp{{Op: OpMask, Index: 0}, {Op: OpDrop, Index: 3}, {Op: OpMask, Index: 65535}}
	if len(got) != len(want) {
		t.Fatalf("ops = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ops[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestParseHeaderOpsEmpty(t *testing.T) {
	for _, records := range [][]byte{nil, {}} {
		ops, err := ParseHeaderOps(records)
		if err != nil {
			t.Fatalf("ParseHeaderOps(%v): %v", records, err)
		}
		if ops != nil {
			t.Fatalf("ops = %v, want nil", ops)
		}
	}
}

func TestParseHeaderOpsErrors(t *testing.T) {
	tooMany := make([]HeaderOp, 0, 129)
	for i := 0; i < 129; i++ {
		tooMany = append(tooMany, HeaderOp{Op: OpMask, Index: 0})
	}
	tests := []struct {
		name    string
		records []byte
	}{
		{"size not multiple of four", []byte{byte(OpMask), 0, 0}},
		{"more than 128 records", encodeHeaderOps(tooMany...)},
		{"reserved byte set", []byte{byte(OpMask), 1, 0, 0}},
		{"unknown op zero", []byte{0, 0, 0, 0}},
		{"unknown op three", []byte{3, 0, 0, 0}},
		{"unknown op 255", []byte{255, 0, 0, 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ops, err := ParseHeaderOps(tt.records)
			if !errors.Is(err, ErrHeaderOps) {
				t.Fatalf("err = %v, want ErrHeaderOps", err)
			}
			if ops != nil {
				t.Fatalf("ops = %v, want nil on error", ops)
			}
		})
	}
}

func TestApplyHeaderOpsDropOne(t *testing.T) {
	head := []byte(requestHead)
	before := append([]byte(nil), head...)

	out := applyHeaderOps(t, head, true, HeaderOp{Op: OpDrop, Index: 1})

	want := "GET /path?q=1 HTTP/1.1\r\n" +
		"Host: example.com\r\n" +
		"Content-Length: 5\r\n" +
		"Connection: keep-alive\r\n" +
		"\r\n"
	if got := string(out); got != want {
		t.Fatalf("head = %q, want %q", got, want)
	}
	if len(out) != len(head)-len("X-Secret: hunter2\r\n") {
		t.Fatalf("length = %d, want one header line less", len(out))
	}
	if &out[0] == &head[0] {
		t.Fatal("drop returned the input slice")
	}
	if !bytes.Equal(head, before) {
		t.Fatalf("input head changed: %q -> %q", before, head)
	}
	idx := splitHeadIdx(t, out, true)
	if len(idx) != 3 {
		t.Fatalf("re-parsed headers = %d, want 3", len(idx))
	}
}

func TestApplyHeaderOpsDropMany(t *testing.T) {
	out := applyHeaderOps(t, []byte(requestHead), true,
		HeaderOp{Op: OpDrop, Index: 1},
		HeaderOp{Op: OpDrop, Index: 0},
	)
	want := "GET /path?q=1 HTTP/1.1\r\n" +
		"Content-Length: 5\r\n" +
		"Connection: keep-alive\r\n" +
		"\r\n"
	if got := string(out); got != want {
		t.Fatalf("head = %q, want %q", got, want)
	}
}

func TestApplyHeaderOpsDropAll(t *testing.T) {
	head := []byte("GET / HTTP/1.1\r\nA: one\r\nB: two\r\n\r\n")
	out := applyHeaderOps(t, head, true,
		HeaderOp{Op: OpDrop, Index: 0},
		HeaderOp{Op: OpDrop, Index: 1},
	)
	if got, want := string(out), "GET / HTTP/1.1\r\n\r\n"; got != want {
		t.Fatalf("head = %q, want %q", got, want)
	}
	if idx := splitHeadIdx(t, out, true); len(idx) != 0 {
		t.Fatalf("re-parsed headers = %d, want 0", len(idx))
	}
}

func TestApplyHeaderOpsMask(t *testing.T) {
	head := []byte(requestHead)
	before := append([]byte(nil), head...)
	idx := splitHeadIdx(t, head, true)
	e := idx[1]

	out := applyHeaderOps(t, head, true, HeaderOp{Op: OpMask, Index: 1})

	want := "GET /path?q=1 HTTP/1.1\r\n" +
		"Host: example.com\r\n" +
		"X-Secret: *******\r\n" +
		"Content-Length: 5\r\n" +
		"Connection: keep-alive\r\n" +
		"\r\n"
	if got := string(out); got != want {
		t.Fatalf("head = %q, want %q", got, want)
	}
	if len(out) != len(head) {
		t.Fatalf("length = %d, want %d", len(out), len(head))
	}
	if &out[0] == &head[0] {
		t.Fatal("mask aliases the input head")
	}
	valOff, valLen := int(e.ValOff), int(e.ValLen)
	if !bytes.Equal(out[:valOff], head[:valOff]) {
		t.Fatal("bytes before the value changed")
	}
	if !bytes.Equal(out[valOff+valLen:], head[valOff+valLen:]) {
		t.Fatal("bytes after the value changed")
	}
	if want := bytes.Repeat([]byte{MaskByte}, valLen); !bytes.Equal(out[valOff:valOff+valLen], want) {
		t.Fatalf("value = %q, want %q", out[valOff:valOff+valLen], want)
	}
	if !bytes.Equal(head, before) {
		t.Fatalf("input head changed: %q -> %q", before, head)
	}
}

func TestApplyHeaderOpsMaskEmptyValue(t *testing.T) {
	head := []byte("GET / HTTP/1.1\r\nX-Empty:\r\n\r\n")
	out := applyHeaderOps(t, head, true, HeaderOp{Op: OpMask, Index: 0})
	if !bytes.Equal(out, head) {
		t.Fatalf("head = %q, want %q", out, head)
	}
	if len(out) != len(head) {
		t.Fatalf("length = %d, want %d", len(out), len(head))
	}
}

func TestApplyHeaderOpsResponse(t *testing.T) {
	head := []byte(responseHead)
	out, err := ApplyHeaderOps(head, splitHeadIdx(t, head, false), encodeHeaderOps(
		HeaderOp{Op: OpDrop, Index: 0},
		HeaderOp{Op: OpMask, Index: 1},
	), false)
	if err != nil {
		t.Fatalf("ApplyHeaderOps: %v", err)
	}
	want := "HTTP/1.1 200 OK\r\n" +
		"X-Token: ******\r\n" +
		"Content-Length: 0\r\n" +
		"\r\n"
	if got := string(out); got != want {
		t.Fatalf("head = %q, want %q", got, want)
	}
	if idx := splitHeadIdx(t, out, false); len(idx) != 2 {
		t.Fatalf("re-parsed headers = %d, want 2", len(idx))
	}
}

func TestApplyHeaderOpsDirectionMismatch(t *testing.T) {
	request := []byte(requestHead)
	response := []byte(responseHead)
	tests := []struct {
		name    string
		head    []byte
		request bool
	}{
		{"response head parsed as request", response, true},
		{"request head parsed as response", request, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := append([]byte(nil), tt.head...)
			out, err := ApplyHeaderOps(tt.head, splitHeadIdx(t, tt.head, !tt.request),
				encodeHeaderOps(HeaderOp{Op: OpMask, Index: 1}), tt.request)
			if !errors.Is(err, ErrHeaderOps) {
				t.Fatalf("err = %v, want ErrHeaderOps", err)
			}
			if out != nil {
				t.Fatalf("out = %q, want nil", out)
			}
			if !bytes.Equal(tt.head, before) {
				t.Fatalf("input head changed: %q -> %q", before, tt.head)
			}
		})
	}
}

func TestApplyHeaderOpsForbiddenDrop(t *testing.T) {
	head, idx := forbiddenHead(t, forbiddenHeaderNames)
	for i, name := range forbiddenHeaderNames {
		t.Run(name, func(t *testing.T) {
			before := append([]byte(nil), head...)
			out, err := ApplyHeaderOps(head, append([]envelope.Ent(nil), idx...), encodeHeaderOps(
				HeaderOp{Op: OpDrop, Index: uint16(i + 1)},
			), true)
			if !errors.Is(err, ErrHeaderOps) {
				t.Fatalf("err = %v, want ErrHeaderOps", err)
			}
			if out != nil {
				t.Fatalf("out = %q, want nil", out)
			}
			if !bytes.Equal(head, before) {
				t.Fatalf("input head changed: %q -> %q", before, head)
			}
		})
	}
}

func TestApplyHeaderOpsForbiddenMask(t *testing.T) {
	head, idx := forbiddenHead(t, forbiddenHeaderNames)
	for _, i := range []int{1, 2} {
		name := forbiddenHeaderNames[i-1]
		t.Run(name, func(t *testing.T) {
			before := append([]byte(nil), head...)
			out, err := ApplyHeaderOps(head, append([]envelope.Ent(nil), idx...), encodeHeaderOps(
				HeaderOp{Op: OpMask, Index: uint16(i)},
			), true)
			if !errors.Is(err, ErrHeaderOps) {
				t.Fatalf("err = %v, want ErrHeaderOps", err)
			}
			if out != nil {
				t.Fatalf("out = %q, want nil", out)
			}
			if !bytes.Equal(head, before) {
				t.Fatalf("input head changed: %q -> %q", before, head)
			}
		})
	}
}

func TestApplyHeaderOpsMaskAllowedHopByHop(t *testing.T) {
	head, idx := forbiddenHead(t, forbiddenHeaderNames)
	// Connection, Upgrade, Expect, Keep-Alive, TE, Trailer, Proxy-Connection
	// may be masked even though they cannot be dropped.
	for i := 2; i < len(forbiddenHeaderNames); i++ {
		name := forbiddenHeaderNames[i]
		t.Run(name, func(t *testing.T) {
			e := idx[i+1]
			out := applyHeaderOps(t, head, true, HeaderOp{Op: OpMask, Index: uint16(i + 1)})
			if len(out) != len(head) {
				t.Fatalf("length = %d, want %d", len(out), len(head))
			}
			valOff, valLen := int(e.ValOff), int(e.ValLen)
			if !bytes.Equal(out[:valOff], head[:valOff]) || !bytes.Equal(out[valOff+valLen:], head[valOff+valLen:]) {
				t.Fatal("bytes outside the value changed")
			}
			if want := bytes.Repeat([]byte{MaskByte}, valLen); !bytes.Equal(out[valOff:valOff+valLen], want) {
				t.Fatalf("value = %q, want %q", out[valOff:valOff+valLen], want)
			}
		})
	}
}

func TestApplyHeaderOpsForbiddenCaseInsensitive(t *testing.T) {
	names := []string{
		"content-length", "TRANSFER-ENCODING", "CoNnEcTiOn", "uPgRaDe",
		"ExPeCt", "keep-alive", "te", "TrAiLeR", "proxy-connection",
	}
	head, idx := forbiddenHead(t, names)
	for i := range names {
		index := uint16(i + 1)
		t.Run(names[i], func(t *testing.T) {
			if _, err := ApplyHeaderOps(head, append([]envelope.Ent(nil), idx...), encodeHeaderOps(
				HeaderOp{Op: OpDrop, Index: index},
			), true); !errors.Is(err, ErrHeaderOps) {
				t.Fatalf("drop err = %v, want ErrHeaderOps", err)
			}
			if i == 0 || i == 1 {
				if _, err := ApplyHeaderOps(head, append([]envelope.Ent(nil), idx...), encodeHeaderOps(
					HeaderOp{Op: OpMask, Index: index},
				), true); !errors.Is(err, ErrHeaderOps) {
					t.Fatalf("mask err = %v, want ErrHeaderOps", err)
				}
			}
		})
	}
	// A mixed-case allowed name is matched, not skipped. CoNnEcTiOn carries
	// value v2.
	out := applyHeaderOps(t, head, true, HeaderOp{Op: OpMask, Index: 3})
	if bytes.Contains(out, []byte("v2")) {
		t.Fatal("mixed-case Connection value was not masked")
	}
}

func TestApplyHeaderOpsInvalidRecords(t *testing.T) {
	head := []byte(requestHead)
	idx := splitHeadIdx(t, head, true)
	tooMany := make([]HeaderOp, 0, 129)
	for i := 0; i < 129; i++ {
		tooMany = append(tooMany, HeaderOp{Op: OpMask, Index: 0})
	}
	tests := []struct {
		name    string
		records []byte
	}{
		{"index out of range", encodeHeaderOps(HeaderOp{Op: OpMask, Index: uint16(len(idx))})},
		{"size not multiple of four", []byte{byte(OpMask), 0, 0}},
		{"more than 128 records", encodeHeaderOps(tooMany...)},
		{"reserved byte set", []byte{byte(OpMask), 1, 0, 0}},
		{"unknown op", []byte{0, 0, 0, 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := append([]byte(nil), head...)
			out, err := ApplyHeaderOps(head, idx, tt.records, true)
			if !errors.Is(err, ErrHeaderOps) {
				t.Fatalf("err = %v, want ErrHeaderOps", err)
			}
			if out != nil {
				t.Fatalf("out = %q, want nil", out)
			}
			if !bytes.Equal(head, before) {
				t.Fatalf("input head changed: %q -> %q", before, head)
			}
		})
	}
}

func TestApplyHeaderOpsInvalidIndexEntry(t *testing.T) {
	tests := []struct {
		name string
		head []byte
		idx  envelope.Ent
	}{
		{"zero entry", []byte(requestHead), envelope.Ent{}},
		{"name beyond the head", []byte(requestHead), envelope.Ent{NameOff: 100, NameLen: 3, ValOff: 200, ValLen: 1}},
		{"name does not end at a colon", []byte(requestHead), envelope.Ent{NameOff: 0, NameLen: 3, ValOff: 5, ValLen: 1}},
		{"value beyond the head", []byte(requestHead), envelope.Ent{NameOff: 16, NameLen: 4, ValOff: 21, ValLen: 100}},
		{"drop line has no CRLF", []byte("GET / HTTP/1.1\r\nX-A: b"), envelope.Ent{NameOff: 16, NameLen: 3, ValOff: 21, ValLen: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := append([]byte(nil), tt.head...)
			out, err := ApplyHeaderOps(tt.head, []envelope.Ent{tt.idx}, encodeHeaderOps(
				HeaderOp{Op: OpDrop, Index: 0},
			), true)
			if !errors.Is(err, ErrHeaderOps) {
				t.Fatalf("err = %v, want ErrHeaderOps", err)
			}
			if out != nil {
				t.Fatalf("out = %q, want nil", out)
			}
			if !bytes.Equal(tt.head, before) {
				t.Fatalf("input head changed: %q -> %q", before, tt.head)
			}
		})
	}
}

func TestApplyHeaderOpsOverlappingMaskAndDrop(t *testing.T) {
	// The second entry claims a value that starts inside header A and reaches
	// into dropped header B. A would mask across the removed range, so the
	// rebuild is refused instead of writing out of bounds.
	head := []byte("GET / HTTP/1.1\r\nA: b\r\nB: c\r\n\r\n")
	before := append([]byte(nil), head...)
	idx := []envelope.Ent{
		{NameOff: 22, NameLen: 1, ValOff: 25, ValLen: 1},  // B: c
		{NameOff: 16, NameLen: 1, ValOff: 19, ValLen: 10}, // A: b plus the B line
	}
	out, err := ApplyHeaderOps(head, idx, encodeHeaderOps(
		HeaderOp{Op: OpDrop, Index: 0},
		HeaderOp{Op: OpMask, Index: 1},
	), true)
	if !errors.Is(err, ErrHeaderOps) {
		t.Fatalf("err = %v, want ErrHeaderOps", err)
	}
	if out != nil {
		t.Fatalf("out = %q, want nil", out)
	}
	if !bytes.Equal(head, before) {
		t.Fatalf("input head changed: %q -> %q", before, head)
	}
}

func TestApplyHeaderOpsReparseFailure(t *testing.T) {
	// The index claims a value that reaches into the final CRLF, so the drop
	// swallows the empty line and leaves a head without a terminator.
	head := []byte("GET / HTTP/1.1\r\nA:b\r\n\r\n")
	before := append([]byte(nil), head...)
	idx := []envelope.Ent{{NameOff: 16, NameLen: 1, ValOff: 18, ValLen: 3}}
	out, err := ApplyHeaderOps(head, idx, encodeHeaderOps(HeaderOp{Op: OpDrop, Index: 0}), true)
	if !errors.Is(err, ErrHeaderOps) {
		t.Fatalf("err = %v, want ErrHeaderOps", err)
	}
	if out != nil {
		t.Fatalf("out = %q, want nil", out)
	}
	if !bytes.Equal(head, before) {
		t.Fatalf("input head changed: %q -> %q", before, head)
	}
}

func TestApplyHeaderOpsDuplicateIndex(t *testing.T) {
	head := []byte(requestHead)
	dropped := "GET /path?q=1 HTTP/1.1\r\n" +
		"Host: example.com\r\n" +
		"Content-Length: 5\r\n" +
		"Connection: keep-alive\r\n" +
		"\r\n"
	masked := "GET /path?q=1 HTTP/1.1\r\n" +
		"Host: example.com\r\n" +
		"X-Secret: *******\r\n" +
		"Content-Length: 5\r\n" +
		"Connection: keep-alive\r\n" +
		"\r\n"
	tests := []struct {
		name string
		ops  []HeaderOp
		want string
	}{
		{"mask then drop", []HeaderOp{{Op: OpMask, Index: 1}, {Op: OpDrop, Index: 1}}, dropped},
		{"drop then mask", []HeaderOp{{Op: OpDrop, Index: 1}, {Op: OpMask, Index: 1}}, dropped},
		{"drop twice", []HeaderOp{{Op: OpDrop, Index: 1}, {Op: OpDrop, Index: 1}}, dropped},
		{"mask twice", []HeaderOp{{Op: OpMask, Index: 1}, {Op: OpMask, Index: 1}}, masked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := applyHeaderOps(t, head, true, tt.ops...)
			if got := string(out); got != tt.want {
				t.Fatalf("head = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyHeaderOpsAtomicOnError(t *testing.T) {
	head := []byte(requestHead)
	withReserved := encodeHeaderOps(
		HeaderOp{Op: OpMask, Index: 1},
		HeaderOp{Op: OpMask, Index: 1},
	)
	withReserved[len(withReserved)-3] = 1
	tests := []struct {
		name    string
		records []byte
	}{
		{"valid mask then forbidden drop", encodeHeaderOps(
			HeaderOp{Op: OpMask, Index: 1}, HeaderOp{Op: OpDrop, Index: 2})},
		{"valid drop then bad index", encodeHeaderOps(
			HeaderOp{Op: OpDrop, Index: 1}, HeaderOp{Op: OpDrop, Index: 9})},
		{"valid mask then reserved record", withReserved},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := append([]byte(nil), head...)
			out, err := ApplyHeaderOps(head, splitHeadIdx(t, head, true), tt.records, true)
			if !errors.Is(err, ErrHeaderOps) {
				t.Fatalf("err = %v, want ErrHeaderOps", err)
			}
			if out != nil {
				t.Fatalf("out = %q, want nil", out)
			}
			if !bytes.Equal(head, before) {
				t.Fatalf("input head changed: %q -> %q", before, head)
			}
		})
	}
}

func TestApplyHeaderOpsEmptyRecords(t *testing.T) {
	head := []byte(requestHead)
	for _, records := range [][]byte{nil, {}} {
		out, err := ApplyHeaderOps(head, splitHeadIdx(t, head, true), records, true)
		if err != nil {
			t.Fatalf("ApplyHeaderOps(%v): %v", records, err)
		}
		if &out[0] != &head[0] {
			t.Fatal("empty records returned a different slice")
		}
	}
}

func TestApplyHeaderOpsProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(0x4ead))
	pool := append([]string{"Host", "X-Secret", "Content-Type", "User-Agent", "X-Extra"}, forbiddenHeaderNames...)
	dropForbidden := make(map[string]bool, len(forbiddenHeaderNames))
	for _, name := range forbiddenHeaderNames {
		dropForbidden[strings.ToLower(name)] = true
	}
	maskForbidden := map[string]bool{"content-length": true, "transfer-encoding": true}

	for iter := 0; iter < 500; iter++ {
		request := iter%2 == 0
		head := randomHead(rng, pool, request)
		idx := splitHeadIdx(t, head, request)

		// Build the legal operation pool for this head, then sample from it.
		legal := make([]HeaderOp, 0, 2*len(idx))
		for i, e := range idx {
			name := strings.ToLower(string(head[e.NameOff : e.NameOff+uint32(e.NameLen)]))
			if !dropForbidden[name] {
				legal = append(legal, HeaderOp{Op: OpDrop, Index: uint16(i)})
			}
			if !maskForbidden[name] {
				legal = append(legal, HeaderOp{Op: OpMask, Index: uint16(i)})
			}
		}
		count := 0
		if len(legal) > 0 {
			count = rng.Intn(len(legal) + 1)
		}
		ops := make([]HeaderOp, count)
		for i := range ops {
			ops[i] = legal[rng.Intn(len(legal))]
		}

		dropped := make([]bool, len(idx))
		masked := make([]bool, len(idx))
		for _, op := range ops {
			if op.Op == OpDrop {
				dropped[op.Index] = true
			}
		}
		for _, op := range ops {
			if op.Op == OpMask && !dropped[op.Index] {
				masked[op.Index] = true
			}
		}

		var want []byte
		if len(idx) == 0 {
			want = append([]byte(nil), head...)
		} else {
			want = append(want, head[:idx[0].NameOff]...)
			for i, e := range idx {
				lineEnd := int(e.ValOff) + int(e.ValLen) + 2
				if dropped[i] {
					continue
				}
				line := append([]byte(nil), head[e.NameOff:lineEnd]...)
				if masked[i] {
					lo := int(e.ValOff - e.NameOff)
					for j := lo; j < lo+int(e.ValLen); j++ {
						line[j] = MaskByte
					}
				}
				want = append(want, line...)
			}
			last := idx[len(idx)-1]
			want = append(want, head[int(last.ValOff)+int(last.ValLen)+2:]...)
		}

		before := append([]byte(nil), head...)
		out, err := ApplyHeaderOps(head, idx, encodeHeaderOps(ops...), request)
		if err != nil {
			t.Fatalf("iteration %d: ApplyHeaderOps(%q, %+v): %v", iter, before, ops, err)
		}
		if !bytes.Equal(head, before) {
			t.Fatalf("iteration %d: input head changed: %q -> %q", iter, before, head)
		}
		if !bytes.Equal(out, want) {
			t.Fatalf("iteration %d: head = %q, want %q (ops %+v)", iter, out, want, ops)
		}
		if len(dropped) > 0 && !anyTrue(dropped) && len(out) != len(head) {
			t.Fatalf("iteration %d: mask-only length = %d, want %d", iter, len(out), len(head))
		}
		// Forbidden names survive: mask only changes value bytes, which the
		// model above already proves, and drop was never generated for them.
		for i, e := range idx {
			name := strings.ToLower(string(head[e.NameOff : e.NameOff+uint32(e.NameLen)]))
			if dropForbidden[name] && dropped[i] {
				t.Fatalf("iteration %d: generated a drop for forbidden %q", iter, name)
			}
		}
		if request {
			if _, _, err := envelope.SplitHeaders(out, make([]envelope.Ent, 64)); err != nil {
				t.Fatalf("iteration %d: rebuilt head does not re-parse: %v", iter, err)
			}
		} else if _, _, err := envelope.SplitResponseHeaders(out, make([]envelope.Ent, 64)); err != nil {
			t.Fatalf("iteration %d: rebuilt response head does not re-parse: %v", iter, err)
		}
	}
}

// anyTrue reports whether flags contains a true value.
func anyTrue(flags []bool) bool {
	for _, f := range flags {
		if f {
			return true
		}
	}
	return false
}

// randomHead builds a request or response head with one to six distinct
// headers drawn from names.
func randomHead(rng *rand.Rand, names []string, request bool) []byte {
	var b strings.Builder
	if request {
		b.WriteString("GET /items HTTP/1.1\r\n")
	} else {
		b.WriteString("HTTP/1.1 200 OK\r\n")
	}
	perm := rng.Perm(len(names))
	count := 1 + rng.Intn(6)
	for _, i := range perm[:count] {
		fmt.Fprintf(&b, "%s: v-%d\r\n", names[i], rng.Intn(100))
	}
	b.WriteString("\r\n")
	return []byte(b.String())
}
