package output

import (
	"errors"

	"wasmgate/internal/plugin/abi4/wire"
)

// Output is the bounded result envelope written by a guest into the OUT
// window. A mutation replaces the input block; BodyReplace replaces the whole
// message body; state is the next slot value. No effect is applied until the
// caller has validated the allow result. Mutation and BodyReplace are
// mutually exclusive in one event, and Spans cannot be combined with either.
type Output struct {
	Mutation    []byte
	State       []byte
	BodyReplace []byte
	// Spans is the raw payload of OUT section 9: little-endian {off u32, len
	// u32} records of eight bytes each. Record semantics (fresh bounds, at most
	// 128 records, 1 <= len <= 1024) belong to the redaction layer and are not
	// enforced here; the codec only requires a size divisible by eight.
	Spans              []byte
	MutationPresent    bool
	StatePresent       bool
	BodyReplacePresent bool
	SpansPresent       bool
}

const magicOut uint32 = 0x5747344f

func align4(n int) int { return (n + 3) &^ 3 }
func align8(n int) int { return (n + 7) &^ 7 }

var (
	errOutputCorrupt      = errors.New("output envelope: corrupt")
	errOutputFull         = errors.New("output envelope: window too small")
	errOutputTooLarge     = errors.New("output envelope: payload too large")
	errOutputEffects      = errors.New("output envelope: mutation and body replacement are mutually exclusive")
	errOutputSpansSize    = errors.New("output envelope: spans payload is not a sequence of 8-byte records")
	errOutputSpansEffects = errors.New("output envelope: spans and mutation or body replacement are mutually exclusive")
)

// WriteOutput serializes a bounded OUT envelope, zeroing its padding and
// reserved fields. Empty output is represented by a valid zero-section
// envelope. Mutation and BodyReplace cannot both be present, and Spans cannot
// be combined with either of them.
func WriteOutput(dst []byte, out Output) (int, error) {
	mutation := out.MutationPresent || len(out.Mutation) != 0
	replace := out.BodyReplacePresent || len(out.BodyReplace) != 0
	spans := out.SpansPresent || len(out.Spans) != 0
	if mutation && replace {
		return 0, errOutputEffects
	}
	if spans && (mutation || replace) {
		return 0, errOutputSpansEffects
	}
	if spans && len(out.Spans)%8 != 0 {
		return 0, errOutputSpansSize
	}
	if len(out.State) > wire.MaxPayload ||
		len(out.Spans) > wire.MaxPayload-len(out.State) ||
		len(out.Mutation) > wire.MaxPayload-len(out.State)-len(out.Spans) ||
		len(out.BodyReplace) > wire.MaxPayload-len(out.State)-len(out.Spans)-len(out.Mutation) {
		return 0, errOutputTooLarge
	}
	var sections [4]wire.SectionView
	n := 0
	if out.StatePresent || len(out.State) != 0 {
		sections[n] = wire.SectionView{Kind: wire.SectionState, Size: len(out.State)}
		n++
	}
	if out.MutationPresent || len(out.Mutation) != 0 {
		sections[n] = wire.SectionView{Kind: wire.SectionMutation, Size: len(out.Mutation)}
		n++
	}
	if spans {
		sections[n] = wire.SectionView{Kind: wire.SectionSpans, Size: len(out.Spans)}
		n++
	}
	if replace {
		sections[n] = wire.SectionView{Kind: wire.SectionBodyReplace, Size: len(out.BodyReplace)}
		n++
	}
	arena := align8(wire.HeaderLen + n*wire.SectionStride)
	end := arena
	for i := range n {
		sections[i].Off = align4(end)
		end = sections[i].Off + sections[i].Size
	}
	total := align8(end)
	if total > len(dst) {
		return 0, errOutputFull
	}
	clear(dst[:total])
	wire.WriteEnvelopeHeader(dst, magicOut, total, n, arena, end-arena)
	for i, s := range sections[:n] {
		wire.WriteSection(dst, i, s.Kind, s.Off, s.Size, 0)
		payload := out.State
		switch s.Kind {
		case wire.SectionMutation:
			payload = out.Mutation
		case wire.SectionSpans:
			payload = out.Spans
		case wire.SectionBodyReplace:
			payload = out.BodyReplace
		}
		copy(s.Bytes(dst), payload)
	}
	return total, nil
}

// ParseOutput validates one OUT envelope and returns zero-copy payload views.
// Callers must consume the views before the guest instance is reused.
func ParseOutput(win []byte) (Output, error) {
	table, ok := wire.ReadSectionTable(win, magicOut)
	if !ok {
		return Output{}, errOutputCorrupt
	}
	out := Output{}
	for _, s := range table.Sections[:table.N] {
		if s.Count != 0 || s.Off < table.ArenaOff || s.Off+s.Size > table.ArenaEnd {
			return Output{}, errOutputCorrupt
		}
		switch s.Kind {
		case wire.SectionState:
			out.State = s.Bytes(win)
			out.StatePresent = true
		case wire.SectionMutation:
			out.Mutation = s.Bytes(win)
			out.MutationPresent = true
		case wire.SectionSpans:
			if s.Size%8 != 0 {
				return Output{}, errOutputSpansSize
			}
			out.Spans = s.Bytes(win)
			out.SpansPresent = true
		case wire.SectionBodyReplace:
			out.BodyReplace = s.Bytes(win)
			out.BodyReplacePresent = true
		default:
			return Output{}, errOutputCorrupt
		}
	}
	if out.SpansPresent && (out.MutationPresent || out.BodyReplacePresent) {
		return Output{}, errOutputSpansEffects
	}
	if out.MutationPresent && out.BodyReplacePresent {
		return Output{}, errOutputEffects
	}
	return out, nil
}
