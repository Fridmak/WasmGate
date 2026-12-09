package wg

import "testing"

// resetDispatch clears the package registration between tests. Tests in this
// package do not run in parallel.
func resetDispatch() {
	eventPolicy = nil
	eventCaps = 0
	acceptHandler = nil
	closeHandler = nil
	eventCtx = Ctx{}
	clear(inWindow[:])
	clear(outWindow[:])
	clear(scratch[:])
}

func TestOnEventDispatchesAndWritesState(t *testing.T) {
	defer resetDispatch()
	sawPhase := Phase(0)
	Handle(func(ctx *Ctx) Verdict {
		sawPhase = ctx.Phase()
		if ctx.ConnID() != 7 {
			return VerdictDeny
		}
		if value, ok := ctx.Headers().First([]byte("host")); !ok || string(value) != "example" {
			return VerdictDeny
		}
		if err := ctx.Out().State([]byte("state")); err != nil {
			return VerdictDeny
		}
		return VerdictAllow
	}, WithCaps(CapStateOut))

	raw := headerEnvelope()
	copy(inWindow[:], raw[:152])
	verdict := OnEvent(7, int32(PhaseRequestHeaders), int32(FlagFirst|FlagLast), BufPtr(), 152)
	if verdict != int64(VerdictAllow) {
		t.Fatalf("verdict = %d", verdict)
	}
	if sawPhase != PhaseRequestHeaders {
		t.Fatalf("phase = %d", sawPhase)
	}
	if magic, _ := u32At(outWindow[:], 0); magic != magicOut {
		t.Fatalf("OUT magic = %#x", magic)
	}
	if kind, _ := u16At(outWindow[:], headerLen); kind != secState {
		t.Fatalf("OUT section = %d", kind)
	}
	if got := string(outWindow[40:45]); got != "state" {
		t.Fatalf("OUT payload = %q", got)
	}
}

func TestOnEventRejectsBadCalls(t *testing.T) {
	defer resetDispatch()
	Handle(func(ctx *Ctx) Verdict { return VerdictAllow })
	raw := headerEnvelope()
	copy(inWindow[:], raw[:152])
	cases := []struct {
		name   string
		phase  int32
		flags  int32
		ptr    int32
		length int32
	}{
		{"pointer", int32(PhaseRequestHeaders), 0, BufPtr() + 1, 152},
		{"phase", 99, 0, BufPtr(), 152},
		{"flags", int32(PhaseRequestHeaders), 32, BufPtr(), 152},
		{"length", int32(PhaseRequestHeaders), 0, BufPtr(), InCap + 1},
		{"truncated", int32(PhaseRequestHeaders), 0, BufPtr(), 24},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := OnEvent(1, tc.phase, tc.flags, tc.ptr, tc.length); got != int64(VerdictDeny) {
				t.Fatalf("verdict = %d", got)
			}
		})
	}
}

func TestOnEventWithoutPolicyDenies(t *testing.T) {
	defer resetDispatch()
	if got := OnEvent(1, int32(PhaseRequestHeaders), 0, BufPtr(), 0); got != int64(VerdictDeny) {
		t.Fatalf("verdict = %d", got)
	}
}

// TestOnEventDoesNotAllocate guards the hot-path promise: the dispatch entry
// parses the envelope, matches a header and returns a verdict without a heap
// allocation.
func TestOnEventDoesNotAllocate(t *testing.T) {
	defer resetDispatch()
	Handle(func(ctx *Ctx) Verdict {
		if _, ok := ctx.Headers().First([]byte("host")); !ok {
			return VerdictDeny
		}
		return VerdictAllow
	})
	raw := headerEnvelope()
	copy(inWindow[:], raw[:152])
	allocs := testing.AllocsPerRun(1000, func() {
		if got := OnEvent(7, int32(PhaseRequestHeaders), int32(FlagFirst|FlagLast), BufPtr(), 152); got != int64(VerdictAllow) {
			t.Fatalf("verdict = %d", got)
		}
	})
	if allocs != 0 {
		t.Fatalf("allocations per call = %v", allocs)
	}
}

func TestLifecycleHooks(t *testing.T) {
	defer resetDispatch()
	var closed CloseInfo
	OnAccept(func(info AcceptInfo) Verdict {
		ipv4, ok := info.IPv4()
		if !ok || info.Port != 1234 {
			return VerdictAllow
		}
		if ipv4[3] == 99 {
			return VerdictDeny
		}
		return VerdictAllow
	})
	OnClose(func(info CloseInfo) { closed = info })

	if caps := DeclaredCaps(); Caps(caps).Has(CapLifecycle) == false {
		t.Fatalf("caps = %#x", caps)
	}

	lo := int64(0x0000ffff7f000063) // 127.0.0.99
	if got := Accept(0, lo, 1234); got != int32(VerdictDeny) {
		t.Fatalf("deny verdict = %d", got)
	}
	lo = int64(0x0000ffff7f000001) // 127.0.0.1
	if got := Accept(0, lo, 1234); got != int32(VerdictAllow) {
		t.Fatalf("allow verdict = %d", got)
	}
	if got := Accept(0, 1, 443); got != int32(VerdictAllow) {
		t.Fatalf("IPv6 verdict = %d", got)
	}

	CloseEx(42, 0, lo, 100, 200)
	if closed.ConnID != 42 || closed.RxBytes != 100 || closed.TxBytes != 200 {
		t.Fatalf("close info = %+v", closed)
	}
	ipv4, ok := closed.IPv4()
	if !ok || ipv4 != [4]byte{127, 0, 0, 1} {
		t.Fatalf("close IPv4 = %v (%v)", ipv4, ok)
	}
	Close(0, lo, 1, 2)
	if closed.ConnID != 0 {
		t.Fatalf("on_close set a connection id: %+v", closed)
	}
}
