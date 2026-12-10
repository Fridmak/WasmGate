package framer

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"wasmgate/internal/plugin/abi4/plan"
)

// eventRun is the result of splitting one body.
type eventRun struct {
	wire   string
	events []string
	tail   string
	first  int
	last   int
}

// splitStream pushes every decoded piece of a chunked body into a splitter.
func splitStream(t *testing.T, body string, maxBytes int) (eventRun, error) {
	t.Helper()
	dec, err := NewChunked(strings.NewReader(body), Limits{MaxBody: 1 << 20})
	if err != nil {
		return eventRun{}, err
	}
	sp, err := NewSplitter(maxBytes)
	if err != nil {
		return eventRun{}, err
	}
	var run eventRun
	buf := make([]byte, 64)
	for {
		piece, err := dec.Next(buf)
		if err == io.EOF {
			break
		}
		if err != nil {
			return run, err
		}
		if err := sp.Push(piece.Wire, piece.PayloadOff, piece.PayloadLen); err != nil {
			return run, err
		}
		for {
			unit, ok, err := sp.Event()
			if err != nil {
				return run, err
			}
			if !ok {
				break
			}
			run.wire += string(unit.Wire)
			run.events = append(run.events, string(unit.Payload))
			if unit.Flags&plan.FlagFirst != 0 {
				run.first++
			}
			if unit.Flags&plan.FlagLast != 0 {
				run.last++
			}
		}
	}
	for {
		unit, ok, err := sp.Finish()
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		run.wire += string(unit.Wire)
		if len(unit.Payload) > 0 {
			run.events = append(run.events, string(unit.Payload))
		} else {
			run.tail += string(unit.Wire)
		}
		if unit.Flags&plan.FlagFirst != 0 {
			run.first++
		}
		if unit.Flags&plan.FlagLast != 0 {
			run.last++
		}
	}
	return run, nil
}

func TestSSEEvents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		events []string
		max    int
	}{
		{name: "one LF event", body: "9\r\ndata: 1\n\n\r\n0\r\n\r\n", events: []string{"data: 1\n\n"}, max: 64},
		{name: "one CRLF event", body: "b\r\ndata: 1\r\n\r\n\r\n0\r\n\r\n", events: []string{"data: 1\r\n\r\n"}, max: 64},
		{name: "two events in one chunk", body: "12\r\ndata: 1\n\ndata: 2\n\n\r\n0\r\n\r\n", events: []string{"data: 1\n\n", "data: 2\n\n"}, max: 64},
		{name: "comment event", body: "d\r\n: keepalive\n\n\r\n0\r\n\r\n", events: []string{": keepalive\n\n"}, max: 64},
		{name: "event spanning chunks", body: "4\r\ndata\r\n5\r\n: 1\n\n\r\n0\r\n\r\n", events: []string{"data: 1\n\n"}, max: 64},
		{name: "CR only", body: "9\r\ndata: 1\r\r\r\n0\r\n\r\n", events: []string{"data: 1\r\r"}, max: 64},
		{name: "mixed terminators", body: "a\r\ndata: 1\r\n\n\r\n0\r\n\r\n", events: []string{"data: 1\r\n\n"}, max: 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run, err := splitStream(t, tc.body, tc.max)
			if err != nil {
				t.Fatalf("split: %v", err)
			}
			if run.wire != tc.body {
				t.Fatalf("wire = %q, want the exact input", run.wire)
			}
			if len(run.events) != len(tc.events) {
				t.Fatalf("events = %q, want %q", run.events, tc.events)
			}
			for i := range run.events {
				if run.events[i] != tc.events[i] {
					t.Fatalf("event %d = %q, want %q", i, run.events[i], tc.events[i])
				}
			}
		})
	}
}

func TestSSEEventTooLarge(t *testing.T) {
	body := "9\r\ndata: 1234\n\n\r\n0\r\n\r\n"
	if _, err := splitStream(t, body, 8); !errors.Is(err, ErrFraming) {
		t.Fatalf("error = %v, want ErrFraming", err)
	}
}

func TestSSEIncompleteTail(t *testing.T) {
	run, err := splitStream(t, "6\r\ndata: \r\n0\r\n\r\n", 64)
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	if len(run.events) != 0 {
		t.Fatalf("events = %q, want none", run.events)
	}
	if run.tail != "6\r\ndata: \r\n0\r\n\r\n" {
		t.Fatalf("tail = %q", run.tail)
	}
}

// TestSSEWireSpans covers the payload-to-wire mapping: an event spanning two
// chunks must map every payload byte exactly once, and an in-place replacement
// must only touch payload bytes.
func TestSSEWireSpans(t *testing.T) {
	body := "4\r\ndata\r\n5\r\n: 1\n\n\r\n0\r\n\r\n"
	dec, err := NewChunked(strings.NewReader(body), Limits{MaxBody: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	sp, err := NewSplitter(64)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	var unit Unit
	var spans []WireSpan
	for {
		piece, err := dec.Next(buf)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := sp.Push(piece.Wire, piece.PayloadOff, piece.PayloadLen); err != nil {
			t.Fatal(err)
		}
		if u, ok, err := sp.Event(); err != nil {
			t.Fatal(err)
		} else if ok {
			unit, spans = u, sp.EventSpans()
			break
		}
	}
	if string(unit.Payload) != "data: 1\n\n" {
		t.Fatalf("payload = %q", unit.Payload)
	}
	if len(spans) != 2 {
		t.Fatalf("spans = %+v, want two runs", spans)
	}
	seq := make([]int, len(unit.Payload))
	pos := 0
	for _, sp := range spans {
		for i := 0; i < sp.Len; i++ {
			seq[pos] = sp.Wire + i
			pos++
		}
	}
	if pos != len(unit.Payload) {
		t.Fatalf("mapping covers %d payload bytes, want %d", pos, len(unit.Payload))
	}
	for i := 1; i < len(seq); i++ {
		if seq[i] <= seq[i-1] {
			t.Fatalf("wire mapping is not strictly increasing: %v", seq)
		}
	}
	for i, w := range seq {
		if unit.Wire[w] != unit.Payload[i] {
			t.Fatalf("payload byte %d does not match wire byte %d", i, w)
		}
	}
	// A same-length replacement must change only the mapped wire bytes.
	replacement := bytes.ToUpper(unit.Payload)
	want := append([]byte(nil), unit.Wire...)
	for i, w := range seq {
		want[w] = replacement[i]
	}
	for _, sp := range spans {
		copy(unit.Wire[sp.Wire:sp.Wire+sp.Len], replacement[sp.Payload:sp.Payload+sp.Len])
	}
	if !bytes.Equal(unit.Wire, want) {
		t.Fatalf("replacement touched unmapped wire bytes")
	}
	if string(unit.Wire[:3]) != "4\r\n" || string(unit.Wire[9:12]) != "5\r\n" {
		t.Fatalf("replacement changed a chunk size line: %q", unit.Wire)
	}
}
