package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"sync"
	"testing"
)

func TestEngineEnvelopeTooLarge(t *testing.T) {
	ctx := context.Background()
	e, err := New(ctx, allowModule(), Options{Plan: InspectRequestHeaders, InCap: 4096, OutCap: 1024})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	block := []byte("GET / HTTP/1.1\r\nX: " + strings.Repeat("a", 4096) + "\r\n\r\n")
	if v, err := e.OnRequestHeaders(ctx, 1, block); err == nil || v != VerdictDeny {
		t.Fatalf("oversized event = (%v, %v), want deny/error", v, err)
	}
}

// outputStores emits i32.store instructions that the guest executes inside
// on_event, after the host clears OUT. The envelope writer itself is tested
// independently in output_test.go.
func outputStores(win []byte) (body []byte) {
	for off := 0; off < len(win); off += 4 {
		body = append(body, 0x41) // i32.const (guest address)
		body = append(body, sleb(int32(testOutPtr+off))...)
		body = append(body, 0x41) // i32.const (word)
		body = append(body, sleb(int32(binary.LittleEndian.Uint32(win[off:])))...)
		body = append(body, 0x36, 0x02, 0x00) // i32.store align=4 offset=0
	}
	return body
}

func outputEvent(t *testing.T, out Output, v Verdict) []byte {
	t.Helper()
	var win [1024]byte
	n, err := WriteOutput(win[:], out)
	if err != nil {
		t.Fatal(err)
	}
	body := append([]byte{0x00}, outputStores(win[:n])...)
	return append(body, 0x42, byte(v), 0x0b) // return verdict
}

const headerCaps = CapBlob | CapHeaderIndex | CapStartLine

func TestEngineRejectsUndeclaredOutput(t *testing.T) {
	for _, tc := range []struct {
		name string
		caps Caps
		plan Plan
		out  Output
	}{
		{"CapMutation", headerCaps | CapStateIn | CapStateOut, InspectRequestHeaders | InspectRequestBody, Output{MutationPresent: true}},
		{"CapStateOut", headerCaps | CapMutation, InspectRequestHeaders, Output{State: []byte("state")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			e, err := New(ctx, outputModule(outputEvent(t, tc.out, VerdictAllow), tc.caps), Options{Plan: tc.plan, InCap: 4096, OutCap: 1024})
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close(ctx)
			result, err := e.OnEventResult(ctx, 1, PhaseRequestHeaders, FlagFirst|FlagLast, testEngineEvent())
			if err == nil || !strings.Contains(err.Error(), tc.name) || result.Verdict != VerdictDeny || result.StatePresent || result.MutationPresent {
				t.Fatalf("result = (%+v, %v), want deny/%s", result, err, tc.name)
			}
		})
	}
}

func TestEngineOwnsOutputAfterReturningInstance(t *testing.T) {
	ctx := context.Background()
	const caps = headerCaps | CapMutation | CapStateOut
	body := outputEvent(t, Output{Mutation: []byte("new"), State: []byte("state")}, VerdictAllow)
	// Grow once before writing OUT to exercise reacquiring the memory view.
	body = append([]byte{0x00, 0x41, 0x01, 0x40, 0x00, 0x1a}, body[1:]...)
	e, err := New(ctx, outputModule(body, caps), Options{Plan: InspectRequestHeaders, InCap: 4096, OutCap: 1024})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close(ctx)
	inst := <-e.pool
	e.pool <- inst
	result, err := e.OnEventResult(ctx, 1, PhaseRequestHeaders, FlagFirst|FlagLast, testEngineEvent())
	if err != nil || result.Verdict != VerdictAllow || !result.MutationPresent || !result.StatePresent {
		t.Fatalf("result = (%+v, %v)", result, err)
	}
	// Simulate the next caller clearing this instance's OUT window.
	out, ok := inst.mem.Read(testOutPtr, e.outCap)
	if !ok {
		t.Fatal("fixture lost OUT window")
	}
	clear(out)
	if string(result.Mutation) != "new" || string(result.State) != "state" {
		t.Fatalf("result aliases guest memory: %+v", result)
	}
}

func TestEngineConcurrentOwnedOutput(t *testing.T) {
	ctx := context.Background()
	const caps = headerCaps | CapMutation | CapStateOut
	// The guest uses a different payload for each connection while the host
	// keeps earlier results alive across many instance reuse cycles.
	var win [128]byte
	n, err := WriteOutput(win[:], Output{State: []byte{0}, Mutation: []byte{0}})
	if err != nil {
		t.Fatal(err)
	}
	body := append([]byte{0}, outputStores(win[:n])...)
	for _, i := range []int{0, 1} {
		off := binary.LittleEndian.Uint32(win[hdrLen+i*secStride+4:])
		body = append(body, 0x41)
		body = append(body, sleb(testOutPtr+int32(off))...)
		body = append(body, 0x20, 0x00, 0xa7, 0x3a, 0x00, 0x00) // i32.store8 of local.get connID
	}
	wasm := outputModule(append(body, 0x42, 0x00, 0x0b), caps)
	e, err := New(ctx, wasm, Options{Plan: InspectRequestHeaders | InspectRequestBody})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close(ctx)
	const events = 64
	var results [events]EventResult
	var wg sync.WaitGroup
	for i := range events {
		wg.Go(func() {
			var err error
			results[i], err = e.OnRequestBody(ctx, uint64(i+1), FlagFirst|FlagLast, Event{Block: []byte{1}})
			if err != nil {
				t.Errorf("event %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	for i, r := range results {
		want := string([]byte{byte(i + 1)})
		if string(r.State) != want || string(r.Mutation) != want {
			t.Fatalf("event %d lost host-owned bytes: %+v", i, r)
		}
	}
}

func TestEngineBodyReplace(t *testing.T) {
	ctx := context.Background()
	plan := InspectRequestHeaders | InspectRequestBody | InspectBodyReplace
	body := outputEvent(t, Output{BodyReplace: []byte("new-body"), BodyReplacePresent: true}, VerdictAllow)
	for _, tc := range []struct {
		name    string
		caps    Caps
		plan    Plan
		loadErr string
		wantErr string
	}{
		{name: "accepted", caps: headerCaps | CapBodyReplace, plan: plan},
		{name: "cap missing", caps: headerCaps, plan: plan, loadErr: "requires caps"},
		{name: "plan missing", caps: headerCaps | CapBodyReplace, plan: InspectRequestHeaders | InspectRequestBody, wantErr: "inspection plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err := New(ctx, outputModule(body, tc.caps), Options{Plan: tc.plan, InCap: 4096, OutCap: 1024})
			if tc.loadErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.loadErr) {
					t.Fatalf("load = %v, want %s", err, tc.loadErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close(ctx)
			result, err := e.OnRequestBody(ctx, 1, FlagFirst|FlagLast, Event{Block: []byte("old")})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || result.Verdict != VerdictDeny {
					t.Fatalf("result = (%+v, %v), want deny/%s", result, err, tc.wantErr)
				}
				return
			}
			if err != nil || result.Verdict != VerdictAllow {
				t.Fatalf("result = (%+v, %v)", result, err)
			}
			if !result.BodyReplacePresent || string(result.BodyReplace) != "new-body" || result.MutationPresent {
				t.Fatalf("replacement = (%v, %q), mutation=%v", result.BodyReplacePresent, result.BodyReplace, result.MutationPresent)
			}
		})
	}
}

func TestEngineBodyReplaceNeedsOutWindow(t *testing.T) {
	ctx := context.Background()
	// A module that declares CapBodyReplace but exports no OUT window must not
	// load: otherwise the host would never read the replacement.
	wasm := module([]byte{0x00, 0x42, 0x00, 0x0b}, 0x0400, uint64(headerCaps|CapBodyReplace), 4096, 49152)
	_, err := New(ctx, wasm, Options{Plan: InspectRequestHeaders | InspectRequestBody | InspectBodyReplace})
	if err == nil || !strings.Contains(err.Error(), "wg_out_ptr") {
		t.Fatalf("load = %v, want missing OUT window", err)
	}
}

func TestEngineNonAllowDoesNotReturnOutput(t *testing.T) {
	for _, v := range []Verdict{VerdictDeny, 2} {
		ctx := context.Background()
		e, err := New(ctx, outputModule(outputEvent(t, Output{StatePresent: true, Mutation: []byte("new")}, v), headerCaps|CapMutation|CapStateOut), Options{
			Plan: InspectRequestHeaders, RoutePools: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = e.Close(ctx) })
		result, err := e.OnEventResult(ctx, 1, PhaseRequestHeaders, FlagFirst|FlagLast, testEngineEvent())
		if err != nil || result.Verdict != v || result.StatePresent || result.MutationPresent {
			t.Fatalf("result = (%+v, %v), want verdict %d without output", result, err, v)
		}
	}
}

// spanRecord builds one raw OUT section 9 record: {off u32, len u32}.
func spanRecord(off, length uint32) []byte {
	var rec [8]byte
	binary.LittleEndian.PutUint32(rec[0:], off)
	binary.LittleEndian.PutUint32(rec[4:], length)
	return rec[:]
}

func TestEngineAcceptsSpans(t *testing.T) {
	ctx := context.Background()
	spans := spanRecord(1, 4)
	e, err := New(ctx, outputModule(outputEvent(t, Output{Spans: spans, SpansPresent: true}, VerdictAllow), headerCaps|CapSpans), Options{
		Plan:         InspectRequestHeaders | InspectRequestBody,
		RequiredCaps: CapSpans,
		AllowSpans:   true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	result, err := e.OnRequestBody(ctx, 1, FlagFirst|FlagLast, Event{Block: []byte("fresh-body")})
	if err != nil || result.Verdict != VerdictAllow {
		t.Fatalf("result = (%+v, %v)", result, err)
	}
	if !result.SpansPresent || !bytes.Equal(result.Spans, spans) {
		t.Fatalf("spans = (%v, %x), want (true, %x)", result.SpansPresent, result.Spans, spans)
	}
}

func TestEngineOwnsSpansAfterReturningInstance(t *testing.T) {
	ctx := context.Background()
	spans := spanRecord(2, 6)
	// Grow once before writing OUT to exercise reacquiring the memory view.
	event := outputEvent(t, Output{Spans: spans, SpansPresent: true}, VerdictAllow)
	body := make([]byte, 0, 6+len(event)-1)
	body = append(body, 0x00, 0x41, 0x01, 0x40, 0x00, 0x1a)
	body = append(body, event[1:]...)
	e, err := New(ctx, outputModule(body, headerCaps|CapSpans), Options{
		Plan:         InspectRequestHeaders | InspectRequestBody,
		RequiredCaps: CapSpans,
		AllowSpans:   true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	inst := <-e.pool
	e.pool <- inst
	result, err := e.OnRequestBody(ctx, 1, FlagFirst|FlagLast, Event{Block: []byte("fresh-body")})
	if err != nil || result.Verdict != VerdictAllow || !result.SpansPresent {
		t.Fatalf("result = (%+v, %v)", result, err)
	}
	// Simulate the next caller clearing this instance's OUT window.
	out, ok := inst.mem.Read(testOutPtr, e.outCap)
	if !ok {
		t.Fatal("fixture lost OUT window")
	}
	clear(out)
	if !bytes.Equal(result.Spans, spans) {
		t.Fatalf("result aliases guest memory: %x, want %x", result.Spans, spans)
	}
}

func TestEngineSpansRequirePolicy(t *testing.T) {
	ctx := context.Background()
	e, err := New(ctx, outputModule(outputEvent(t, Output{Spans: spanRecord(0, 1), SpansPresent: true}, VerdictAllow), headerCaps|CapSpans), Options{
		Plan: InspectRequestHeaders | InspectRequestBody,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	result, err := e.OnRequestBody(ctx, 1, FlagFirst|FlagLast, Event{Block: []byte("fresh")})
	if err == nil || !strings.Contains(err.Error(), "policy") || result.Verdict != VerdictDeny || result.SpansPresent {
		t.Fatalf("result = (%+v, %v), want deny/policy error", result, err)
	}
}

func TestEngineSpansRequireBodyPhase(t *testing.T) {
	ctx := context.Background()
	e, err := New(ctx, outputModule(outputEvent(t, Output{Spans: spanRecord(0, 1), SpansPresent: true}, VerdictAllow), headerCaps|CapSpans), Options{
		Plan:         InspectRequestHeaders,
		RequiredCaps: CapSpans,
		AllowSpans:   true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	result, err := e.OnEventResult(ctx, 1, PhaseRequestHeaders, FlagFirst|FlagLast, testEngineEvent())
	if err == nil || !strings.Contains(err.Error(), "body phase") || result.Verdict != VerdictDeny || result.SpansPresent {
		t.Fatalf("result = (%+v, %v), want deny/body phase error", result, err)
	}
}

func TestEngineReadOnlyRejectsSpans(t *testing.T) {
	ctx := context.Background()
	e, err := New(ctx, outputModule(outputEvent(t, Output{Spans: spanRecord(0, 1), SpansPresent: true}, VerdictAllow), headerCaps|CapSpans), Options{
		Plan:         InspectRequestHeaders | InspectRequestBody,
		RequiredCaps: CapSpans,
		AllowSpans:   true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	v, err := e.OnEvent(ctx, 1, PhaseRequestBody, FlagFirst|FlagLast, Event{Block: []byte("fresh")})
	if err == nil || !strings.Contains(err.Error(), "effects are not enabled") || v != VerdictDeny {
		t.Fatalf("OnEvent = (%v, %v), want deny/effects error", v, err)
	}
}

func TestEngineTruncatedBodyDropsSpans(t *testing.T) {
	ctx := context.Background()
	e, err := New(ctx, outputModule(outputEvent(t, Output{Spans: spanRecord(0, 1), SpansPresent: true}, VerdictAllow), headerCaps|CapSpans), Options{
		Plan:         InspectRequestHeaders | InspectRequestBody,
		RequiredCaps: CapSpans,
		AllowSpans:   true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	result, err := e.OnRequestBody(ctx, 1, FlagFirst|FlagLast|FlagTruncated, Event{Block: []byte("fresh")})
	if err != nil || result.Verdict != VerdictAllow || result.SpansPresent || len(result.Spans) != 0 {
		t.Fatalf("result = (%+v, %v), want allow without spans", result, err)
	}
}

// headerOpRecord builds one raw OUT section 10 record: {op u8, reserved u8,
// index u16}.
func headerOpRecord(op byte, index uint16) []byte {
	rec := []byte{op, 0, 0, 0}
	binary.LittleEndian.PutUint16(rec[2:], index)
	return rec
}

func TestEngineAcceptsHeaderOps(t *testing.T) {
	ctx := context.Background()
	ops := headerOpRecord(1, 2)
	e, err := New(ctx, outputModule(outputEvent(t, Output{HeaderOps: ops, HeaderOpsPresent: true}, VerdictAllow), headerCaps|CapHeaderOps), Options{
		Plan:           InspectRequestHeaders,
		RequiredCaps:   CapHeaderOps,
		AllowHeaderOps: true,
		OutCap:         1024,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	inst := <-e.pool
	e.pool <- inst
	result, err := e.OnEventResult(ctx, 1, PhaseRequestHeaders, FlagFirst|FlagLast, testEngineEvent())
	if err != nil || result.Verdict != VerdictAllow {
		t.Fatalf("result = (%+v, %v)", result, err)
	}
	if !result.HeaderOpsPresent || !bytes.Equal(result.HeaderOps, ops) {
		t.Fatalf("header ops = (%v, %x), want (true, %x)", result.HeaderOpsPresent, result.HeaderOps, ops)
	}
	// Simulate the next caller clearing this instance's OUT window.
	out, ok := inst.mem.Read(testOutPtr, e.outCap)
	if !ok {
		t.Fatal("fixture lost OUT window")
	}
	clear(out)
	if !bytes.Equal(result.HeaderOps, ops) {
		t.Fatalf("result aliases guest memory: %x, want %x", result.HeaderOps, ops)
	}
}

func TestEngineHeaderOpsRequirePolicy(t *testing.T) {
	ctx := context.Background()
	e, err := New(ctx, outputModule(outputEvent(t, Output{HeaderOps: headerOpRecord(1, 2), HeaderOpsPresent: true}, VerdictAllow), headerCaps|CapHeaderOps), Options{
		Plan:         InspectRequestHeaders,
		RequiredCaps: CapHeaderOps,
		OutCap:       1024,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	result, err := e.OnEventResult(ctx, 1, PhaseRequestHeaders, FlagFirst|FlagLast, testEngineEvent())
	if err == nil || !strings.Contains(err.Error(), "policy") || result.Verdict != VerdictDeny || result.HeaderOpsPresent {
		t.Fatalf("result = (%+v, %v), want deny/policy error", result, err)
	}
}

func TestEngineHeaderOpsRequireGuestCap(t *testing.T) {
	ctx := context.Background()
	_, err := New(ctx, outputModule(outputEvent(t, Output{HeaderOps: headerOpRecord(1, 2), HeaderOpsPresent: true}, VerdictAllow), headerCaps), Options{
		Plan:           InspectRequestHeaders,
		RequiredCaps:   CapHeaderOps,
		AllowHeaderOps: true,
	})
	if err == nil || !strings.Contains(err.Error(), "requires caps") {
		t.Fatalf("New = %v, want requires caps load error", err)
	}
}

func TestEngineHeaderOpsRequireHeadPhase(t *testing.T) {
	ctx := context.Background()
	e, err := New(ctx, outputModule(outputEvent(t, Output{HeaderOps: headerOpRecord(1, 2), HeaderOpsPresent: true}, VerdictAllow), headerCaps|CapHeaderOps), Options{
		Plan:           InspectRequestHeaders | InspectRequestBody,
		RequiredCaps:   CapHeaderOps,
		AllowHeaderOps: true,
		OutCap:         1024,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	result, err := e.OnRequestBody(ctx, 1, FlagFirst|FlagLast, Event{Block: []byte("fresh")})
	if err == nil || !strings.Contains(err.Error(), "head phase") || result.Verdict != VerdictDeny || result.HeaderOpsPresent {
		t.Fatalf("result = (%+v, %v), want deny/head phase error", result, err)
	}
}

func TestEngineReadOnlyRejectsHeaderOps(t *testing.T) {
	ctx := context.Background()
	e, err := New(ctx, outputModule(outputEvent(t, Output{HeaderOps: headerOpRecord(1, 2), HeaderOpsPresent: true}, VerdictAllow), headerCaps|CapHeaderOps), Options{
		Plan:           InspectRequestHeaders,
		RequiredCaps:   CapHeaderOps,
		AllowHeaderOps: true,
		OutCap:         1024,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Close(ctx)
	v, err := e.OnEvent(ctx, 1, PhaseRequestHeaders, FlagFirst|FlagLast, testEngineEvent())
	if err == nil || !strings.Contains(err.Error(), "effects are not enabled") || v != VerdictDeny {
		t.Fatalf("OnEvent = (%v, %v), want deny/effects error", v, err)
	}
}

func TestEngineAllowHeaderOpsRequiresCap(t *testing.T) {
	ctx := context.Background()
	_, err := New(ctx, allowModule(), Options{Plan: InspectRequestHeaders, AllowHeaderOps: true})
	if err == nil || !strings.Contains(err.Error(), "AllowHeaderOps") || !strings.Contains(err.Error(), "CapHeaderOps") {
		t.Fatalf("New = %v, want AllowHeaderOps/CapHeaderOps load error", err)
	}
}

func TestEngineAllowSpansRequiresCap(t *testing.T) {
	ctx := context.Background()
	_, err := New(ctx, allowModule(), Options{Plan: InspectRequestHeaders, AllowSpans: true})
	if err == nil || !strings.Contains(err.Error(), "AllowSpans") || !strings.Contains(err.Error(), "CapSpans") {
		t.Fatalf("New = %v, want AllowSpans/CapSpans load error", err)
	}
}

func TestEngineSpansRequireGuestCap(t *testing.T) {
	ctx := context.Background()
	_, err := New(ctx, outputModule(outputEvent(t, Output{Spans: spanRecord(0, 1), SpansPresent: true}, VerdictAllow), headerCaps), Options{
		Plan:         InspectRequestHeaders | InspectRequestBody,
		RequiredCaps: CapSpans,
		AllowSpans:   true,
	})
	if err == nil || !strings.Contains(err.Error(), "requires caps") {
		t.Fatalf("New = %v, want requires caps load error", err)
	}
}

func TestEngineRejectsUnknownCaps(t *testing.T) {
	ctx := context.Background()
	wasm := module([]byte{0x00, 0x42, 0x00, 0x0b}, 0x0400, uint64(headerCaps)|1<<15, 4096, 49152)
	_, err := New(ctx, wasm, Options{Plan: InspectRequestHeaders})
	if err == nil || !strings.Contains(err.Error(), "unknown capability bits") {
		t.Fatalf("New = %v, want unknown capability bits error", err)
	}
}
