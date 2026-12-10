package wg

// OutError is a failed effect write.
type OutError uint8

const (
	// OutMissingCap means the policy did not declare the capability the
	// method requires.
	OutMissingCap OutError = iota + 1
	// OutSpanOutOfRange means the requested span is not inside the event body.
	OutSpanOutOfRange
	// OutLengthMismatch means a same-length replacement changed the length.
	OutLengthMismatch
	// OutScratchTooSmall means the SDK scratch buffer cannot hold the effect.
	OutScratchTooSmall
	// OutWindowTooSmall means the OUT window cannot hold the encoded envelope.
	OutWindowTooSmall
)

// Error implements error.
func (e OutError) Error() string {
	switch e {
	case OutMissingCap:
		return "wg: effect requires an undeclared capability"
	case OutSpanOutOfRange:
		return "wg: effect span is outside the event body"
	case OutLengthMismatch:
		return "wg: same-length replacement changed the length"
	case OutScratchTooSmall:
		return "wg: effect does not fit the SDK scratch buffer"
	case OutWindowTooSmall:
		return "wg: effect does not fit the OUT window"
	default:
		return "wg: unknown effect error"
	}
}

// Out writes one ABI effect per call over the OUT window.
//
// Each method maps to one OUT section and one capability bit:
//
//	State          section 5   CapStateOut
//	ReplaceSameLen section 6   CapMutation
//	ReplaceBody    section 11  CapBodyReplace
//
// A call rewrites the whole OUT window, so the last successful effect wins.
// The ABI allows state and mutation in one envelope, but no current policy
// needs both; the SDK keeps one effect per call, like the Rust SDK.
//
// The writer uses a static scratch buffer, so a method never allocates. The
// policy must not call two methods and expect both effects to survive.
type Out struct {
	body    []byte
	window  []byte
	caps    Caps
	written int
}

// Written returns the encoded length of the last successful effect, or zero.
func (o *Out) Written() int { return o.written }

// Body returns the fresh body this writer rewrites.
func (o *Out) Body() []byte { return o.body }

// State writes raw state bytes through OUT section 5.
//
// Requires CapStateOut. An empty slice is a present, empty state section; a
// policy that does not call this method keeps the previous state.
func (o *Out) State(state []byte) error {
	if !o.caps.Has(CapStateOut) {
		return OutMissingCap
	}
	if len(state) > len(scratch) {
		return OutScratchTooSmall
	}
	copy(scratch[:], state)
	return o.emit(secState, scratch[:len(state)])
}

// ReplaceSameLen replaces one span with bytes of the same length through OUT
// section 6.
//
// Requires CapMutation and a listener with mutation_policy: replace. The ABI
// mutation section carries the complete chunk, so the SDK copies the body into
// the scratch buffer, applies the span and writes the whole chunk.
func (o *Out) ReplaceSameLen(start, end int, replacement []byte) error {
	if !o.caps.Has(CapMutation) {
		return OutMissingCap
	}
	if start < 0 || end < start || end > len(o.body) {
		return OutSpanOutOfRange
	}
	if len(replacement) != end-start {
		return OutLengthMismatch
	}
	if len(o.body) > len(scratch) {
		return OutScratchTooSmall
	}
	copy(scratch[:], o.body)
	copy(scratch[start:end], replacement)
	return o.emit(secMutation, scratch[:len(o.body)])
}

// ReplaceBody replaces the complete body through OUT section 11.
//
// Requires CapBodyReplace and a listener with body_mode: buffered. The
// replacement may differ in length; the kernel recomputes Content-Length.
func (o *Out) ReplaceBody(body []byte) error {
	if !o.caps.Has(CapBodyReplace) {
		return OutMissingCap
	}
	if len(body) > len(scratch) {
		return OutScratchTooSmall
	}
	copy(scratch[:], body)
	return o.emit(secBodyReplace, scratch[:len(body)])
}

// Allow returns VerdictAllow.
func (o *Out) Allow() Verdict { return VerdictAllow }

// Deny returns VerdictDeny.
func (o *Out) Deny() Verdict { return VerdictDeny }

// emit writes a one-section OUT envelope carrying payload.
func (o *Out) emit(kind uint16, payload []byte) error {
	const tableEnd = headerLen + sectionStride
	need := tableEnd + len(payload)
	total := (need + 7) &^ 7
	if total > len(o.window) {
		return OutWindowTooSmall
	}
	dst := o.window[:total]
	clear(dst[:tableEnd])
	putU32(dst, 0, magicOut)
	putU16(dst, 4, 1)
	putU16(dst, 6, headerLen)
	putU32(dst, 8, uint32(total)) // #nosec G115 -- total is bounded by the OUT window
	putU16(dst, 12, 1)
	putU16(dst, 14, sectionStride)
	putU32(dst, 16, tableEnd)
	putU32(dst, 20, uint32(len(payload))) // #nosec G115 -- payload is bounded by the OUT window
	putU16(dst, headerLen, kind)
	putU16(dst, headerLen+2, 0)
	putU32(dst, headerLen+4, tableEnd)
	putU32(dst, headerLen+8, uint32(len(payload))) // #nosec G115 -- payload is bounded by the OUT window
	putU32(dst, headerLen+12, 0)
	copy(dst[tableEnd:], payload)
	o.written = total
	return nil
}

func putU16(dst []byte, off int, value uint16) {
	dst[off] = byte(value)
	dst[off+1] = byte(value >> 8)
}

func putU32(dst []byte, off int, value uint32) {
	dst[off] = byte(value)
	dst[off+1] = byte(value >> 8)
	dst[off+2] = byte(value >> 16)
	dst[off+3] = byte(value >> 24)
}
