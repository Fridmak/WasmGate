package httpinspect

import (
	"bytes"
	"context"
	"testing"

	"wasmgate/internal/config"
	abi4 "wasmgate/internal/plugin/abi4/engine"
)

type recordedEvent struct {
	phase abi4.Phase
	flags abi4.Flags
	event abi4.Event
}

type recordingEngine struct {
	plan  abi4.Plan
	calls []recordedEvent
}

func (e *recordingEngine) Plan() abi4.Plan { return e.plan }

func (e *recordingEngine) Caps() abi4.Caps { return 0 }

func (e *recordingEngine) OnEventResult(_ context.Context, _ uint64, phase abi4.Phase, flags abi4.Flags, event abi4.Event) (abi4.EventResult, error) {
	e.calls = append(e.calls, recordedEvent{phase: phase, flags: flags, event: event})
	return abi4.EventResult{Verdict: abi4.VerdictAllow}, nil
}

// TestPreDialMetaDoesNotAffectFraming pins the P5/P2a seam: the request-header
// event block carries the metadata payload, while Content-Length framing and
// the response event use the raw head only.
func TestPreDialMetaDoesNotAffectFraming(t *testing.T) {
	engine := &recordingEngine{plan: abi4.InspectRequestHeaders | abi4.InspectResponseHeaders}
	x := NewExchange(engine, 1, config.PluginConfig{}, false, nil)
	meta := abi4.PreDialMeta{Payload: []byte("sni-alpn")}
	x.SetPreDialMeta(meta)

	head := []byte("POST / HTTP/1.1\r\nHost: example.test\r\nContent-Length: 5\r\n\r\n")
	if _, err := x.PrepareRequest(context.Background(), head, nil); err != nil {
		t.Fatalf("PrepareRequest: %v", err)
	}
	if x.request.left != 5 {
		t.Fatalf("request framing length = %d, want 5", x.request.left)
	}
	if len(engine.calls) != 1 || engine.calls[0].phase != abi4.PhaseRequestHeaders {
		t.Fatalf("request header calls = %+v", engine.calls)
	}
	wantBlock := append(append([]byte(nil), head...), meta.Payload...)
	if got := engine.calls[0].event.Block; !bytes.Equal(got, wantBlock) {
		t.Fatalf("request header block = %q, want head+meta %q", got, wantBlock)
	}
	if engine.calls[0].event.Conn != nil || engine.calls[0].event.Counters != nil {
		t.Fatal("request header event carries unexpected ConnInfo or counters")
	}

	respHead := []byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	if err := x.PrepareResponse(context.Background(), respHead); err != nil {
		t.Fatalf("PrepareResponse: %v", err)
	}
	if x.response.left != 0 {
		t.Fatalf("response framing length = %d, want 0", x.response.left)
	}
	if len(engine.calls) != 2 || engine.calls[1].phase != abi4.PhaseResponseHeaders {
		t.Fatalf("response header calls = %+v", engine.calls)
	}
	if got := engine.calls[1].event.Block; !bytes.Equal(got, respHead) {
		t.Fatalf("response header block = %q, want raw head %q", got, respHead)
	}
}
