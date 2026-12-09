package wg

import "testing"

func TestCtxExposesPayloadViews(t *testing.T) {
	event := Event{Block: []byte("abcdef"), OverlapLen: 2}
	ctx := NewCtx(event, PhaseRequestBody, FlagFirst|FlagLast, 7, make([]byte, 64), 0)
	if ctx.ConnID() != 7 || ctx.Phase() != PhaseRequestBody || !ctx.Flags().First() {
		t.Fatalf("metadata = %d/%d/%v", ctx.ConnID(), ctx.Phase(), ctx.Flags())
	}
	if string(ctx.Overlap()) != "ab" || ctx.OverlapLen() != 2 {
		t.Fatalf("overlap = %q/%d", ctx.Overlap(), ctx.OverlapLen())
	}
	if string(ctx.Body()) != "cdef" || string(ctx.Fresh()) != "cdef" {
		t.Fatalf("body = %q fresh = %q", ctx.Body(), ctx.Fresh())
	}
	if string(ctx.WholeBody()) != "abcdef" {
		t.Fatalf("whole body = %q", ctx.WholeBody())
	}
}

func TestCtxHeadersStateAndMetadata(t *testing.T) {
	event := Event{
		Block:        []byte("head"),
		Headers:      PairsHeaders([]Header{{Name: []byte("Host"), Value: []byte("example.test")}}),
		Start:        StartLine{MethodOrReason: []byte("GET"), PathOrStatus: []byte("/"), Version: []byte("HTTP/1.1")},
		HasStart:     true,
		State:        []byte{},
		StatePresent: true,
		Conn:         ConnInfo{Flags: ConnFlagSNI, SNI: []byte("example.test")},
		HasConn:      true,
		Counters:     Counters{IPWindow: 3},
		HasCounters:  true,
	}
	ctx := NewCtx(event, PhaseRequestHeaders, FlagFirst|FlagLast, 1, make([]byte, 64), CapHTTPHeaders)
	if _, ok := ctx.Headers().First([]byte("host")); !ok {
		t.Fatal("host header is absent")
	}
	line, ok := ctx.RequestLine()
	if !ok || string(line.Method) != "GET" || string(line.Target) != "/" {
		t.Fatalf("request line = %+v (%v)", line, ok)
	}
	state, present := ctx.State()
	if !present || state == nil || len(state) != 0 {
		t.Fatalf("state = %v present = %v", state, present)
	}
	conn, ok := ctx.Conn()
	if !ok || string(conn.SNI) != "example.test" || !conn.SNIPresent() {
		t.Fatalf("conn = %+v (%v)", conn, ok)
	}
	counters, ok := ctx.Counters()
	if !ok || counters.IPWindow != 3 {
		t.Fatalf("counters = %+v (%v)", counters, ok)
	}
}

func TestCtxResponseLine(t *testing.T) {
	event := Event{
		Start:    StartLine{MethodOrReason: []byte("OK"), PathOrStatus: []byte("204"), Version: []byte("HTTP/1.1")},
		HasStart: true,
	}
	ctx := NewCtx(event, PhaseResponseHeaders, 0, 1, nil, 0)
	line, ok := ctx.ResponseLine()
	if !ok || line.Status != 204 || string(line.Reason) != "OK" {
		t.Fatalf("response line = %+v (%v)", line, ok)
	}

	event.Start.PathOrStatus = []byte("20")
	ctx = NewCtx(event, PhaseResponseHeaders, 0, 1, nil, 0)
	if _, ok := ctx.ResponseLine(); ok {
		t.Fatal("accepted a two-digit status")
	}
}

func TestRunCallsPolicy(t *testing.T) {
	event := Event{Block: []byte("x")}
	if got := Run(nil, event, PhaseRequestBody, 0, 1, nil, 0); got != VerdictDeny {
		t.Fatalf("nil policy = %v", got)
	}
	policy := func(ctx *Ctx) Verdict {
		if string(ctx.Body()) == "x" {
			return VerdictAllow
		}
		return VerdictDeny
	}
	if got := Run(policy, event, PhaseRequestBody, 0, 1, nil, 0); got != VerdictAllow {
		t.Fatalf("policy = %v", got)
	}
}
