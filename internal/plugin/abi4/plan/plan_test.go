package plan

import "testing"

func TestPlanValidate(t *testing.T) {
	valid := []Plan{
		InspectRequestHeaders,
		InspectRequestHeaders | InspectRequestBody,
		InspectRequestHeaders | InspectResponseHeaders,
		InspectRequestHeaders | InspectResponseHeaders | InspectResponseBody,
		InspectRequestHeaders | InspectRequestBody | InspectBodyReplace,
		InspectRequestHeaders | InspectResponseHeaders | InspectResponseBody | InspectBodyReplace,
		InspectResponseHeaders | InspectSSEEvents,
		InspectRequestHeaders | InspectResponseHeaders | InspectSSEEvents,
		InspectRequestHeaders | InspectRequestBody | InspectResponseHeaders | InspectSSEEvents,
		InspectOpaqueStream,
		InspectLifecycle,
	}
	for _, p := range valid {
		if err := p.Validate(); err != nil {
			t.Fatalf("plan %b rejected: %v", p, err)
		}
	}
	invalid := []Plan{
		0,
		InspectOpaqueStream | InspectRequestHeaders,
		InspectOpaqueStream | InspectSSEEvents,
		InspectRequestBody,
		InspectResponseBody,
		InspectLifecycle | (1 << 7),
		InspectSSEEvents,
		InspectRequestHeaders | InspectSSEEvents,
		InspectRequestHeaders | InspectResponseHeaders | InspectResponseBody | InspectSSEEvents,
		InspectRequestHeaders | InspectResponseHeaders | InspectSSEEvents | InspectBodyReplace,
	}
	for _, p := range invalid {
		if err := p.Validate(); err == nil {
			t.Fatalf("plan %b accepted", p)
		}
	}
}

func TestPlanRequiredCaps(t *testing.T) {
	p := InspectRequestHeaders | InspectResponseHeaders | InspectRequestBody
	got := p.RequiredCaps()
	want := CapBlob | CapHeaderIndex | CapStartLine
	if got != want {
		t.Fatalf("caps = %b, want %b", got, want)
	}
	if (CapBlob | CapHeaderIndex).Has(got) {
		t.Fatal("Has reported capabilities that are not present")
	}
	if got := (p | InspectLifecycle).RequiredCaps(); got != want|CapLifecycle {
		t.Fatalf("combined plan requires %#x", got)
	}
	if got := (p | InspectBodyReplace).RequiredCaps(); got != want|CapBodyReplace {
		t.Fatalf("buffered plan requires %#x", got)
	}
	sse := InspectResponseHeaders | InspectSSEEvents
	if got := sse.RequiredCaps(); got != CapBlob|CapHeaderIndex|CapStartLine|CapSSEEvents {
		t.Fatalf("SSE plan requires %#x", got)
	}
}

func TestCapSpans(t *testing.T) {
	if CapSpans != 1<<9 {
		t.Fatalf("CapSpans = %#x, want %#x", CapSpans, Caps(1<<9))
	}
	p := InspectRequestHeaders | InspectRequestBody | InspectResponseHeaders | InspectResponseBody | InspectBodyReplace
	if p.RequiredCaps().Has(CapSpans) {
		t.Fatal("RequiredCaps implied CapSpans from a plan bit")
	}
}

func TestCapHeaderOps(t *testing.T) {
	if CapHeaderOps != 1<<10 {
		t.Fatalf("CapHeaderOps = %#x, want %#x", CapHeaderOps, Caps(1<<10))
	}
	p := InspectRequestHeaders | InspectResponseHeaders
	if p.RequiredCaps().Has(CapHeaderOps) {
		t.Fatal("RequiredCaps implied CapHeaderOps from a plan bit")
	}
}

func TestKnownCaps(t *testing.T) {
	if !KnownCaps.Has(CapSpans | CapBodyReplace | CapSSEEvents | CapRateCounters | CapOverlap) {
		t.Fatalf("KnownCaps = %#x misses a defined bit", KnownCaps)
	}
	if !KnownCaps.Has(CapHeaderOps) {
		t.Fatalf("KnownCaps = %#x misses CapHeaderOps", KnownCaps)
	}
}

func TestValidateVerdict(t *testing.T) {
	if err := ValidateVerdict(VerdictAllow, 0); err != nil {
		t.Fatalf("allow: %v", err)
	}
	if err := ValidateVerdict(VerdictDeny, 0); err != nil {
		t.Fatalf("deny: %v", err)
	}
	if err := ValidateVerdict(3, 2); err != nil {
		t.Fatalf("route 1: %v", err)
	}
	if err := ValidateVerdict(4, 2); err == nil {
		t.Fatal("out-of-range route accepted")
	}
	if err := ValidateVerdict(2, 0); err == nil {
		t.Fatal("route without pools accepted")
	}
	if err := ValidateVerdict(-1, 0); err == nil {
		t.Fatal("negative verdict accepted")
	}
}

func TestPhasePlan(t *testing.T) {
	p := InspectRequestHeaders | InspectResponseHeaders
	if !p.Has(PhaseRequestHeaders) || !p.Has(PhaseResponseHeaders) {
		t.Fatal("plan misses a declared phase")
	}
	if p.Has(PhaseRequestBody) || p.Has(PhaseOpaqueStream) {
		t.Fatal("plan reports an undeclared phase")
	}
	if p.Has(PhaseSSEEvent) {
		t.Fatal("plan reports phase 6 without InspectSSEEvents")
	}
	sse := InspectResponseHeaders | InspectSSEEvents
	if !sse.Has(PhaseSSEEvent) || !sse.HasEventPhases() {
		t.Fatal("SSE plan does not report phase 6")
	}
	if PhaseSSEEvent != 6 || InspectSSEEvents != 64 || CapSSEEvents != 1<<13 {
		t.Fatalf("ABI constants moved: phase=%d plan=%d cap=%d", PhaseSSEEvent, InspectSSEEvents, CapSSEEvents)
	}
}
