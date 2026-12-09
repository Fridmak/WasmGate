package engine

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestEmptyTerminalBodyEvent pins the rule that a zero-length Last unit is
// meaningful in a body phase. A chunked body ends with the terminating chunk,
// which carries no payload, and the session still dispatches it so the guest
// sees the end of the message. The same unit without Last, or an empty head
// event, stays invalid.
func TestEmptyTerminalBodyEvent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join("..", "..", "..", "..", "plugins", "rust", "examples", "http_body_guard", "http_body_guard.wasm")
	e, err := LoadFile(ctx, path, Options{
		Plan:    InspectRequestHeaders | InspectRequestBody | InspectResponseHeaders | InspectResponseBody,
		Timeout: time.Second,
	})
	if err != nil {
		t.Fatalf("load guest: %v", err)
	}
	defer e.Close(ctx)

	if _, err := e.OnEventResult(ctx, 1, PhaseRequestBody, FlagLast, Event{}); err != nil {
		t.Fatalf("zero-length Last body event rejected: %v", err)
	}
	if _, err := e.OnEventResult(ctx, 1, PhaseResponseBody, FlagLast|FlagTruncated, Event{}); err != nil {
		t.Fatalf("zero-length truncated body event rejected: %v", err)
	}
	if _, err := e.OnEventResult(ctx, 1, PhaseRequestBody, 0, Event{}); err == nil {
		t.Fatal("empty body event without Last was accepted")
	}
	if _, err := e.OnEventResult(ctx, 1, PhaseRequestHeaders, FlagFirst|FlagLast, Event{}); err == nil {
		t.Fatal("empty head event was accepted")
	}
}
