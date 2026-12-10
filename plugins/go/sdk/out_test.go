package wg

import "testing"

func TestOutReplaceBodyEncodesSection11(t *testing.T) {
	window := make([]byte, 64)
	ctx := NewCtx(Event{Block: []byte("abc")}, PhaseRequestBody, FlagFirst|FlagLast, 1, window, CapBodyReplace)
	out := ctx.Out()
	if err := out.ReplaceBody([]byte("xy")); err != nil {
		t.Fatalf("ReplaceBody: %v", err)
	}
	if got := out.Written(); got != 48 {
		t.Fatalf("written = %d", got)
	}
	if magic, _ := u32At(window, 0); magic != magicOut {
		t.Fatalf("magic = %#x", magic)
	}
	if kind, _ := u16At(window, headerLen); kind != secBodyReplace {
		t.Fatalf("section kind = %d", kind)
	}
	if got := string(window[40:42]); got != "xy" {
		t.Fatalf("payload = %q", got)
	}
}

func TestOutReplaceSameLenSplicesAndChecks(t *testing.T) {
	window := make([]byte, 64)
	ctx := NewCtx(Event{Block: []byte("abcdef")}, PhaseRequestBody, FlagFirst|FlagLast, 1, window, CapMutation)
	out := ctx.Out()
	if err := out.ReplaceSameLen(1, 3, []byte("XY")); err != nil {
		t.Fatalf("ReplaceSameLen: %v", err)
	}
	if kind, _ := u16At(window, headerLen); kind != secMutation {
		t.Fatalf("section kind = %d", kind)
	}
	if got := string(window[40:46]); got != "aXYdef" {
		t.Fatalf("payload = %q", got)
	}
	if err := out.ReplaceSameLen(1, 3, []byte("X")); err != OutLengthMismatch {
		t.Fatalf("short replacement = %v", err)
	}
	if err := out.ReplaceSameLen(5, 7, []byte("XY")); err != OutSpanOutOfRange {
		t.Fatalf("out-of-range span = %v", err)
	}
}

func TestOutRequiresCapabilities(t *testing.T) {
	window := make([]byte, 64)
	ctx := NewCtx(Event{Block: []byte("abc")}, PhaseRequestBody, 0, 1, window, Caps(0))
	out := ctx.Out()
	if err := out.ReplaceBody([]byte("x")); err != OutMissingCap {
		t.Fatalf("ReplaceBody = %v", err)
	}
	if err := out.ReplaceSameLen(0, 1, []byte("x")); err != OutMissingCap {
		t.Fatalf("ReplaceSameLen = %v", err)
	}
	if err := out.State([]byte("x")); err != OutMissingCap {
		t.Fatalf("State = %v", err)
	}
	if out.Written() != 0 {
		t.Fatalf("written = %d", out.Written())
	}
}

func TestOutStatePreservesExplicitEmpty(t *testing.T) {
	window := make([]byte, 64)
	ctx := NewCtx(Event{}, PhaseRequestHeaders, 0, 1, window, CapStateOut)
	out := ctx.Out()
	if err := out.State(nil); err != nil {
		t.Fatalf("State: %v", err)
	}
	if got := out.Written(); got != 40 {
		t.Fatalf("written = %d", got)
	}
	if kind, _ := u16At(window, headerLen); kind != secState {
		t.Fatalf("section kind = %d", kind)
	}
	if length, _ := u32At(window, headerLen+8); length != 0 {
		t.Fatalf("section length = %d", length)
	}
}

func TestOutWindowAndScratchLimits(t *testing.T) {
	small := make([]byte, 41)
	ctx := NewCtx(Event{Block: []byte("abc")}, PhaseRequestBody, 0, 1, small, CapBodyReplace)
	if err := ctx.Out().ReplaceBody([]byte("xy")); err != OutWindowTooSmall {
		t.Fatalf("window error = %v", err)
	}

	bigBody := make([]byte, OutCap+1)
	window := make([]byte, 2*OutCap)
	ctx = NewCtx(Event{Block: bigBody}, PhaseRequestBody, 0, 1, window, CapMutation)
	if err := ctx.Out().ReplaceSameLen(0, 0, nil); err != OutScratchTooSmall {
		t.Fatalf("scratch error = %v", err)
	}
}

func TestOutAllowAndDeny(t *testing.T) {
	ctx := NewCtx(Event{}, PhaseRequestHeaders, 0, 1, nil, 0)
	if ctx.Out().Allow() != VerdictAllow {
		t.Fatal("Allow did not return allow")
	}
	if ctx.Out().Deny() != VerdictDeny {
		t.Fatal("Deny did not return deny")
	}
}
