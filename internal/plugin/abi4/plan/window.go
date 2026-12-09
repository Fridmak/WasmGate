package plan

// Window bounds shared by the engine and the configuration validator.
//
// A guest exposes one IN window for events and, when it declares an OUT
// capability, one separate OUT window. The engine reads at most InCap and
// OutCap bytes from them; the guest's exports must be at least that large.
const (
	// MaxOverlap is the largest number of already-seen body bytes the kernel
	// may prepend to one body event. It bounds both the guest view and the
	// per-connection overlap storage (two directions).
	MaxOverlap = 64
	// DefaultInWindow is the engine's default IN window. It fits one 32 KiB
	// relay unit plus the envelope, which is what opaque and framed body
	// events use.
	DefaultInWindow = 40 * 1024
	// DefaultOutWindow is the engine's default OUT window. It bounds a state
	// slot plus a same-length mutation chunk.
	DefaultOutWindow = 4 * 1024
	// BufferedOutputOverhead bounds the OUT envelope around a replacement:
	// the 24-byte header, a small section table and alignment.
	BufferedOutputOverhead = 128
	// BufferedEnvelopeOverhead bounds the IN envelope around a whole buffered
	// body besides the body itself: the output overhead plus one default state
	// slot. State travels in IN, so it must fit even when no replacement is
	// returned.
	BufferedEnvelopeOverhead = DefaultOutWindow + BufferedOutputOverhead
)

// BufferedWindow returns the IN and OUT window sizes a buffered listener needs
// for one message body of maxBufferedBody bytes. The IN window carries the body
// and the current state slot and never shrinks below DefaultInWindow, because
// request-header events use the same window. The OUT window carries a
// replacement of the same bound and any state returned with it. The guest must
// export wg_buf_len >= inCap+outCap and wg_out_len >= outCap. A non-positive
// maxBufferedBody returns the engine defaults.
func BufferedWindow(maxBufferedBody int64) (inCap, outCap int) {
	if maxBufferedBody <= 0 {
		return DefaultInWindow, DefaultOutWindow
	}
	outCap = int(maxBufferedBody + BufferedEnvelopeOverhead)
	inCap = outCap
	if inCap < DefaultInWindow {
		inCap = DefaultInWindow
	}
	return inCap, outCap
}
