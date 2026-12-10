package session

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
)

// TestSSEIdentityEvents checks event splitting over Content-Length framing and
// that the final event carries Last.
func TestSSEIdentityEvents(t *testing.T) {
	body := "data: a\n\ndata: b\n\n"
	adapter, err := newSSEAdapter(
		newConnReader(strings.NewReader(body), nil, nil),
		framer.Framing{Kind: framer.SSE, Length: int64(len(body))},
		framer.Limits{MaxUnit: 64},
		false,
	)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	var events []string
	var wire []byte
	var lastFlags abi4.Flags
	for {
		unit, err := adapter.Next(buf)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("next: %v", err)
		}
		wire = append(wire, unit.Wire...)
		events = append(events, string(unit.Payload))
		lastFlags = unit.Flags
		if len(unit.Payload) > 0 && unit.Flags&abi4.FlagLast != 0 && len(events) != 2 {
			t.Fatalf("Last on event %d, want the last event", len(events)-1)
		}
	}
	if len(events) == 0 || lastFlags&abi4.FlagLast == 0 {
		t.Fatalf("last event flags = %b, want Last", lastFlags)
	}
	if string(wire) != body {
		t.Fatalf("wire = %q, want %q", wire, body)
	}
	if len(events) != 2 || events[0] != "data: a\n\n" || events[1] != "data: b\n\n" {
		t.Fatalf("events = %q", events)
	}
}

// TestSSEHandshakeDoesNotBuffer is acceptance A24. The backend sends event 1,
// then blocks on a channel that the test closes only after the client has read
// event 1, and only then sends event 2. The test fails on a timeout if the
// proxy buffers event 1 waiting for the next chunk header. No sleeps are used.
func TestSSEHandshakeDoesNotBuffer(t *testing.T) {
	req := "GET /events HTTP/1.1\r\nHost: example.test\r\n\r\n"
	respHead := "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n"
	event1 := "b\r\ndata: one\n\n\r\n"
	event2 := "b\r\ndata: two\n\n\r\n0\r\n\r\n"

	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectSSEEvents}
	h := newHarness(t, eng, Options{
		HeadPolicy: HeadEach,
		Body:       BodyResponse,
		Chunked:    true,
		SSE:        true,
	}, []byte(req), []byte(req), nil)

	clientRead := make(chan struct{})
	backendErr := make(chan error, 1)
	go func() {
		if _, err := readOneRequest(h.backend); err != nil {
			backendErr <- err
			return
		}
		if _, err := h.backend.Write([]byte(respHead + event1)); err != nil {
			backendErr <- err
			return
		}
		select {
		case <-clientRead:
		case <-time.After(5 * time.Second):
			backendErr <- errors.New("client did not receive the first event")
			return
		}
		_, err := h.backend.Write([]byte(event2))
		backendErr <- err
	}()

	var got []byte
	tmp := make([]byte, 1024)
	for !bytes.Contains(got, []byte("data: one\n\n")) {
		n, err := h.client.Read(tmp)
		got = append(got, tmp[:n]...)
		if err != nil {
			t.Fatalf("client read before the first event: %v (got %q)", err, got)
		}
	}
	close(clientRead)
	h.closeWrite(t)
	rest, err := io.ReadAll(h.client)
	if err != nil {
		t.Fatalf("client read: %v", err)
	}
	if want := respHead + event1 + event2; string(append(got, rest...)) != want {
		t.Fatalf("client received %q, want %q", append(got, rest...), want)
	}
	if err := <-backendErr; err != nil {
		t.Fatalf("backend: %v", err)
	}
	if out := h.wait(t); out.err != nil {
		t.Fatalf("session error = %v", out.err)
	}

	var events []string
	for _, call := range eng.recorded() {
		if call.phase == abi4.PhaseSSEEvent {
			events = append(events, string(call.block))
		}
	}
	if len(events) < 2 || events[0] != "data: one\n\n" || events[1] != "data: two\n\n" {
		t.Fatalf("phase 6 events = %q", events)
	}
}

// TestSSEEventTooLargeCloses checks I3.4 at the session boundary: an event above
// the unit bound is a framing error and no bytes of it reach the client.
func TestSSEEventTooLargeCloses(t *testing.T) {
	req := "GET /events HTTP/1.1\r\nHost: example.test\r\n\r\n"
	respHead := "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n"
	// 32 KiB is the unit bound; a chunk of 40 KiB is one event above it.
	body := strings.Repeat("x", 40*1024)
	eng := &fakeEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders | abi4.InspectSSEEvents}
	h := newHarness(t, eng, Options{
		HeadPolicy: HeadEach,
		Body:       BodyResponse,
		Chunked:    true,
		SSE:        true,
	}, []byte(req), []byte(req), nil)
	go func() {
		if _, err := readOneRequest(h.backend); err != nil {
			return
		}
		_, _ = h.backend.Write([]byte(respHead + "a000\r\n" + body + "\r\n0\r\n\r\n"))
	}()
	got, _ := io.ReadAll(h.client)
	// The head is held until the response head verdict, then written; the body
	// unit is never confirmed, so no event byte reaches the client.
	if bytes.Contains(got, []byte("xxx")) {
		t.Fatalf("client received event bytes of an oversize event: %d bytes", len(got))
	}
	out := h.wait(t)
	if out.err == nil {
		t.Fatal("session accepted an oversize SSE event")
	}
	if !errors.Is(out.err, framer.ErrFraming) {
		t.Fatalf("session error = %v, want a framing error", out.err)
	}
}
