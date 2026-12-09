package output

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"wasmgate/internal/plugin/abi4/wire"
)

func TestOutputRoundTrip(t *testing.T) {
	dst := make([]byte, 256)
	n, err := WriteOutput(dst, Output{
		Mutation:        []byte("rewritten"),
		MutationPresent: true,
		State:           []byte("next-state"),
		StatePresent:    true,
	})
	if err != nil {
		t.Fatalf("WriteOutput: %v", err)
	}
	out, err := ParseOutput(dst[:n])
	if err != nil {
		t.Fatalf("ParseOutput: %v", err)
	}
	if !out.MutationPresent || !bytes.Equal(out.Mutation, []byte("rewritten")) {
		t.Fatalf("mutation = (%v, %q)", out.MutationPresent, out.Mutation)
	}
	if !out.StatePresent || !bytes.Equal(out.State, []byte("next-state")) {
		t.Fatalf("state = (%v, %q)", out.StatePresent, out.State)
	}
}

func TestOutputBodyReplace(t *testing.T) {
	dst := make([]byte, 256)
	n, err := WriteOutput(dst, Output{
		BodyReplace:        []byte("masked-body"),
		BodyReplacePresent: true,
		State:              []byte("next-state"),
		StatePresent:       true,
	})
	if err != nil {
		t.Fatalf("WriteOutput: %v", err)
	}
	out, err := ParseOutput(dst[:n])
	if err != nil {
		t.Fatalf("ParseOutput: %v", err)
	}
	if !out.BodyReplacePresent || !bytes.Equal(out.BodyReplace, []byte("masked-body")) {
		t.Fatalf("body replace = (%v, %q)", out.BodyReplacePresent, out.BodyReplace)
	}
	if out.MutationPresent {
		t.Fatal("body replacement reported as a mutation")
	}
	if !out.StatePresent || !bytes.Equal(out.State, []byte("next-state")) {
		t.Fatalf("state = (%v, %q)", out.StatePresent, out.State)
	}
	if _, err := WriteOutput(dst, Output{BodyReplace: []byte("x"), Mutation: []byte("y")}); !errors.Is(err, errOutputEffects) {
		t.Fatalf("mutation and replacement accepted: %v", err)
	}
}

func TestOutputBodyReplaceEmptyIsPresent(t *testing.T) {
	dst := make([]byte, 128)
	n, err := WriteOutput(dst, Output{BodyReplacePresent: true})
	if err != nil {
		t.Fatalf("WriteOutput: %v", err)
	}
	out, err := ParseOutput(dst[:n])
	if err != nil {
		t.Fatalf("ParseOutput: %v", err)
	}
	if !out.BodyReplacePresent || len(out.BodyReplace) != 0 {
		t.Fatalf("empty replacement = %+v", out)
	}
}

func TestOutputEmptySectionsAreRepresentable(t *testing.T) {
	dst := make([]byte, 128)
	n, err := WriteOutput(dst, Output{StatePresent: true, MutationPresent: true})
	if err != nil {
		t.Fatalf("WriteOutput: %v", err)
	}
	out, err := ParseOutput(dst[:n])
	if err != nil {
		t.Fatalf("ParseOutput: %v", err)
	}
	if !out.StatePresent || !out.MutationPresent || len(out.State) != 0 || len(out.Mutation) != 0 {
		t.Fatalf("empty output = %+v", out)
	}
}

func TestOutputSpansRoundTrip(t *testing.T) {
	spans := testSpanPayload()
	dst := make([]byte, 256)
	n, err := WriteOutput(dst, Output{
		State:        []byte("next-state"),
		StatePresent: true,
		Spans:        spans,
		SpansPresent: true,
	})
	if err != nil {
		t.Fatalf("WriteOutput: %v", err)
	}
	if got := outputKinds(t, dst[:n]); !slices.Equal(got, []int{wire.SectionState, wire.SectionSpans}) {
		t.Fatalf("section kinds = %v", got)
	}
	out, err := ParseOutput(dst[:n])
	if err != nil {
		t.Fatalf("ParseOutput: %v", err)
	}
	if !out.SpansPresent || !bytes.Equal(out.Spans, spans) {
		t.Fatalf("spans = (%v, %x)", out.SpansPresent, out.Spans)
	}
	if !out.StatePresent || !bytes.Equal(out.State, []byte("next-state")) {
		t.Fatalf("state = (%v, %q)", out.StatePresent, out.State)
	}
	rawOut, err := ParseOutput(rawOutputEnvelope(t,
		testSection{kind: wire.SectionState, payload: []byte("next-state")},
		testSection{kind: wire.SectionSpans, payload: spans},
	))
	if err != nil {
		t.Fatalf("ParseOutput raw: %v", err)
	}
	if !rawOut.SpansPresent || !bytes.Equal(rawOut.Spans, spans) {
		t.Fatalf("raw spans = (%v, %x)", rawOut.SpansPresent, rawOut.Spans)
	}
}

func TestOutputSectionOrder(t *testing.T) {
	dst := make([]byte, 256)
	for _, tc := range []struct {
		name string
		out  Output
		want []int
	}{
		{"state and spans", Output{StatePresent: true, SpansPresent: true, Spans: testSpanPayload()}, []int{wire.SectionState, wire.SectionSpans}},
		{"state and mutation", Output{StatePresent: true, MutationPresent: true}, []int{wire.SectionState, wire.SectionMutation}},
		{"state and header ops", Output{StatePresent: true, HeaderOpsPresent: true, HeaderOps: testHeaderOpsPayload()}, []int{wire.SectionState, wire.SectionHeaderOps}},
		{"state and replacement", Output{StatePresent: true, BodyReplacePresent: true}, []int{wire.SectionState, wire.SectionBodyReplace}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, err := WriteOutput(dst, tc.out)
			if err != nil {
				t.Fatalf("WriteOutput: %v", err)
			}
			if got := outputKinds(t, dst[:n]); !slices.Equal(got, tc.want) {
				t.Fatalf("section kinds = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOutputSpansExcludeEffects(t *testing.T) {
	spans := testSpanPayload()
	dst := make([]byte, 256)
	for _, tc := range []struct {
		name string
		out  Output
		raw  []testSection
	}{
		{
			"mutation",
			Output{Spans: spans, SpansPresent: true, Mutation: []byte("x"), MutationPresent: true},
			[]testSection{{kind: wire.SectionMutation, payload: []byte("x")}, {kind: wire.SectionSpans, payload: spans}},
		},
		{
			"body replacement",
			Output{Spans: spans, SpansPresent: true, BodyReplace: []byte("x"), BodyReplacePresent: true},
			[]testSection{{kind: wire.SectionSpans, payload: spans}, {kind: wire.SectionBodyReplace, payload: []byte("x")}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := WriteOutput(dst, tc.out); !errors.Is(err, errOutputSpansEffects) {
				t.Fatalf("WriteOutput error = %v", err)
			}
			if _, err := ParseOutput(rawOutputEnvelope(t, tc.raw...)); !errors.Is(err, errOutputSpansEffects) {
				t.Fatalf("ParseOutput error = %v", err)
			}
		})
	}
}

func TestOutputSpansRecordSize(t *testing.T) {
	dst := make([]byte, 128)
	if _, err := WriteOutput(dst, Output{SpansPresent: true, Spans: make([]byte, 5)}); !errors.Is(err, errOutputSpansSize) {
		t.Fatalf("WriteOutput error = %v", err)
	}
	raw := rawOutputEnvelope(t, testSection{kind: wire.SectionSpans, payload: make([]byte, 5)})
	if _, err := ParseOutput(raw); !errors.Is(err, errOutputSpansSize) {
		t.Fatalf("ParseOutput error = %v", err)
	}
}

func TestOutputHeaderOpsRoundTrip(t *testing.T) {
	ops := testHeaderOpsPayload()
	dst := make([]byte, 256)
	n, err := WriteOutput(dst, Output{
		State:            []byte("next-state"),
		StatePresent:     true,
		HeaderOps:        ops,
		HeaderOpsPresent: true,
	})
	if err != nil {
		t.Fatalf("WriteOutput: %v", err)
	}
	if got := outputKinds(t, dst[:n]); !slices.Equal(got, []int{wire.SectionState, wire.SectionHeaderOps}) {
		t.Fatalf("section kinds = %v", got)
	}
	out, err := ParseOutput(dst[:n])
	if err != nil {
		t.Fatalf("ParseOutput: %v", err)
	}
	if !out.HeaderOpsPresent || !bytes.Equal(out.HeaderOps, ops) {
		t.Fatalf("header ops = (%v, %x)", out.HeaderOpsPresent, out.HeaderOps)
	}
	if !out.StatePresent || !bytes.Equal(out.State, []byte("next-state")) {
		t.Fatalf("state = (%v, %q)", out.StatePresent, out.State)
	}
	rawOut, err := ParseOutput(rawOutputEnvelope(t,
		testSection{kind: wire.SectionState, payload: []byte("next-state")},
		testSection{kind: wire.SectionHeaderOps, payload: ops},
	))
	if err != nil {
		t.Fatalf("ParseOutput raw: %v", err)
	}
	if !rawOut.HeaderOpsPresent || !bytes.Equal(rawOut.HeaderOps, ops) {
		t.Fatalf("raw header ops = (%v, %x)", rawOut.HeaderOpsPresent, rawOut.HeaderOps)
	}
}

func TestOutputHeaderOpsRecordSize(t *testing.T) {
	dst := make([]byte, 128)
	if _, err := WriteOutput(dst, Output{HeaderOpsPresent: true, HeaderOps: make([]byte, 5)}); !errors.Is(err, errOutputHeaderOpsSize) {
		t.Fatalf("WriteOutput error = %v", err)
	}
	raw := rawOutputEnvelope(t, testSection{kind: wire.SectionHeaderOps, payload: make([]byte, 5)})
	if _, err := ParseOutput(raw); !errors.Is(err, errOutputHeaderOpsSize) {
		t.Fatalf("ParseOutput error = %v", err)
	}
}

func TestOutputHeaderOpsRecordCount(t *testing.T) {
	dst := make([]byte, 1024)
	full := make([]byte, MaxHeaderOps*4)
	n, err := WriteOutput(dst, Output{HeaderOpsPresent: true, HeaderOps: full})
	if err != nil {
		t.Fatalf("WriteOutput at the limit: %v", err)
	}
	out, err := ParseOutput(dst[:n])
	if err != nil {
		t.Fatalf("ParseOutput at the limit: %v", err)
	}
	if !out.HeaderOpsPresent || len(out.HeaderOps) != len(full) {
		t.Fatalf("header ops at the limit = (%v, %d)", out.HeaderOpsPresent, len(out.HeaderOps))
	}
	tooMany := make([]byte, (MaxHeaderOps+1)*4)
	if _, err := WriteOutput(dst, Output{HeaderOpsPresent: true, HeaderOps: tooMany}); !errors.Is(err, errOutputHeaderOpsCount) {
		t.Fatalf("WriteOutput error = %v", err)
	}
	raw := rawOutputEnvelope(t, testSection{kind: wire.SectionHeaderOps, payload: tooMany})
	if _, err := ParseOutput(raw); !errors.Is(err, errOutputHeaderOpsCount) {
		t.Fatalf("ParseOutput error = %v", err)
	}
}

func TestOutputHeaderOpsExcludeEffects(t *testing.T) {
	ops := testHeaderOpsPayload()
	dst := make([]byte, 256)
	for _, tc := range []struct {
		name string
		out  Output
		raw  []testSection
	}{
		{
			"mutation",
			Output{HeaderOps: ops, HeaderOpsPresent: true, Mutation: []byte("x"), MutationPresent: true},
			[]testSection{{kind: wire.SectionMutation, payload: []byte("x")}, {kind: wire.SectionHeaderOps, payload: ops}},
		},
		{
			"spans",
			Output{HeaderOps: ops, HeaderOpsPresent: true, Spans: testSpanPayload(), SpansPresent: true},
			[]testSection{{kind: wire.SectionSpans, payload: testSpanPayload()}, {kind: wire.SectionHeaderOps, payload: ops}},
		},
		{
			"body replacement",
			Output{HeaderOps: ops, HeaderOpsPresent: true, BodyReplace: []byte("x"), BodyReplacePresent: true},
			[]testSection{{kind: wire.SectionHeaderOps, payload: ops}, {kind: wire.SectionBodyReplace, payload: []byte("x")}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := WriteOutput(dst, tc.out); !errors.Is(err, errOutputHeaderOpsEffects) {
				t.Fatalf("WriteOutput error = %v", err)
			}
			if _, err := ParseOutput(rawOutputEnvelope(t, tc.raw...)); !errors.Is(err, errOutputHeaderOpsEffects) {
				t.Fatalf("ParseOutput error = %v", err)
			}
		})
	}
}

func TestOutputHeaderOpsEmptyIsPresent(t *testing.T) {
	dst := make([]byte, 128)
	n, err := WriteOutput(dst, Output{HeaderOpsPresent: true})
	if err != nil {
		t.Fatalf("WriteOutput: %v", err)
	}
	out, err := ParseOutput(dst[:n])
	if err != nil {
		t.Fatalf("ParseOutput: %v", err)
	}
	if !out.HeaderOpsPresent || len(out.HeaderOps) != 0 {
		t.Fatalf("empty header ops = %+v", out)
	}
}

func TestOutputSpansEmptyIsPresent(t *testing.T) {
	dst := make([]byte, 128)
	n, err := WriteOutput(dst, Output{SpansPresent: true})
	if err != nil {
		t.Fatalf("WriteOutput: %v", err)
	}
	out, err := ParseOutput(dst[:n])
	if err != nil {
		t.Fatalf("ParseOutput: %v", err)
	}
	if !out.SpansPresent || len(out.Spans) != 0 {
		t.Fatalf("empty spans = %+v", out)
	}
}

// parseOldOutput simulates a kernel that predates OUT section 9: it knows the
// state and mutation sections and rejects every other kind (fail-closed).
func parseOldOutput(win []byte) bool {
	table, ok := wire.ReadSectionTable(win, magicOut)
	if !ok {
		return false
	}
	for _, s := range table.Sections[:table.N] {
		switch s.Kind {
		case wire.SectionState, wire.SectionMutation:
		default:
			return false
		}
	}
	return true
}

func TestOutputSpansOldKernelRejects(t *testing.T) {
	dst := make([]byte, 256)
	n, err := WriteOutput(dst, Output{StatePresent: true, MutationPresent: true})
	if err != nil {
		t.Fatalf("WriteOutput: %v", err)
	}
	if !parseOldOutput(dst[:n]) {
		t.Fatal("old-kernel parser rejected a legacy envelope")
	}
	n, err = WriteOutput(dst, Output{StatePresent: true, SpansPresent: true, Spans: testSpanPayload()})
	if err != nil {
		t.Fatalf("WriteOutput: %v", err)
	}
	if parseOldOutput(dst[:n]) {
		t.Fatal("old-kernel parser accepted OUT section 9")
	}
}

func testHeaderOpsPayload() []byte {
	return []byte{
		1, 0, 3, 0, // {op: 1, reserved: 0, index: 3}
		2, 0, 5, 0, // {op: 2, reserved: 0, index: 5}
	}
}

func testSpanPayload() []byte {
	return []byte{
		2, 0, 0, 0, 3, 0, 0, 0, // {off: 2, len: 3}
		8, 0, 0, 0, 2, 0, 0, 0, // {off: 8, len: 2}
	}
}

type testSection struct {
	kind    int
	payload []byte
}

// rawOutputEnvelope builds an OUT envelope by hand so ParseOutput can be fed
// section combinations that WriteOutput refuses to produce.
func rawOutputEnvelope(t *testing.T, sections ...testSection) []byte {
	t.Helper()
	views := make([]wire.SectionView, len(sections))
	arena := align8(wire.HeaderLen + len(sections)*wire.SectionStride)
	end := arena
	for i, s := range sections {
		views[i] = wire.SectionView{Kind: s.kind, Size: len(s.payload)}
		views[i].Off = align4(end)
		end = views[i].Off + views[i].Size
	}
	total := align8(end)
	buf := make([]byte, total)
	wire.WriteEnvelopeHeader(buf, magicOut, total, len(views), arena, end-arena)
	for i, view := range views {
		wire.WriteSection(buf, i, view.Kind, view.Off, view.Size, 0)
		copy(view.Bytes(buf), sections[i].payload)
	}
	return buf
}

func outputKinds(t *testing.T, win []byte) []int {
	t.Helper()
	table, ok := wire.ReadSectionTable(win, magicOut)
	if !ok {
		t.Fatal("output is not a valid OUT envelope")
	}
	kinds := make([]int, table.N)
	for i, s := range table.Sections[:table.N] {
		kinds[i] = s.Kind
	}
	return kinds
}

func TestOutputRejectsCorruptionAndCapacity(t *testing.T) {
	dst := make([]byte, 8)
	if _, err := WriteOutput(dst, Output{Mutation: []byte("too large")}); !errors.Is(err, errOutputFull) {
		t.Fatalf("capacity error = %v", err)
	}
	if _, err := ParseOutput([]byte("bad")); err == nil {
		t.Fatal("short output accepted")
	}

	full := make([]byte, 128)
	n, err := WriteOutput(full, Output{Mutation: []byte("x"), MutationPresent: true})
	if err != nil {
		t.Fatal(err)
	}
	full[0] ^= 0xff
	if _, err := ParseOutput(full[:n]); err == nil {
		t.Fatal("corrupt output accepted")
	}
}

func FuzzParseOutput(f *testing.F) {
	dst := make([]byte, 128)
	n, _ := WriteOutput(dst, Output{Mutation: []byte("seed"), MutationPresent: true})
	f.Add(dst[:n])
	f.Add([]byte{})
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = ParseOutput(data)
	})
}
