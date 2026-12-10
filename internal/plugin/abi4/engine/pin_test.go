package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestEnginePinIsExclusive(t *testing.T) {
	ctx := context.Background()
	e, err := New(ctx, allowModule(), Options{Plan: InspectRequestHeaders, MaxInstances: 1, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close(ctx)

	pinned, err := e.Pin(ctx)
	if err != nil {
		t.Fatalf("Pin: %v", err)
	}
	busy, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := e.Pin(busy); err == nil {
		t.Fatal("a second Pin succeeded while the only instance was reserved")
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second Pin error = %v, want the context deadline", err)
	}

	result, err := pinned.OnEventResult(ctx, 1, PhaseRequestHeaders, FlagFirst|FlagLast, Event{Block: []byte("GET / HTTP/1.1\r\n\r\n")})
	if err != nil || result.Verdict != VerdictAllow {
		t.Fatalf("pinned event = (%+v, %v), want allow", result, err)
	}

	if err := pinned.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := pinned.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if _, err := pinned.OnEventResult(ctx, 1, PhaseRequestHeaders, FlagFirst|FlagLast, Event{Block: []byte("x")}); err == nil {
		t.Fatal("a closed pinned instance accepted an event")
	}
	again, err := e.Pin(ctx)
	if err != nil {
		t.Fatalf("Pin after Close: %v", err)
	}
	if err := again.Close(); err != nil {
		t.Fatalf("close second pin: %v", err)
	}
}

func TestEnginePinRefusesCancelledContext(t *testing.T) {
	ctx := context.Background()
	e, err := New(ctx, allowModule(), Options{Plan: InspectRequestHeaders, MaxInstances: 1, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close(ctx)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := e.Pin(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Pin error = %v, want cancelled", err)
	}
}
