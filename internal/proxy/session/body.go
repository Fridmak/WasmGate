package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"time"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
)

var (
	errHeadTooLarge   = fmt.Errorf("%w: HTTP header block exceeds max_header_bytes", framer.ErrFraming)
	errHTTP2Preface   = errors.New("proxy: HTTP/2 preface on an HTTP/1 inspection listener")
	errEmptyBodyRead  = errors.New("proxy: empty body buffer")
	errMutationPolicy = errors.New("proxy: body mutation requires mutation_policy replace")
	errMutationLength = errors.New("proxy: body mutation changed chunk length")
	errHoldbackRange  = errors.New("proxy: body holdback out of range")
	errHoldbackBuffer = errors.New("proxy: body unit buffer too small for the holdback tail")
)

// MaxHoldback is the kernel ceiling of holdback_bytes: the number of trailing
// unit bytes a framed adapter withholds from the peer until the next unit is
// read and the guest has decided. Configuration validates against it.
const MaxHoldback = abi4.MaxHoldback

var (
	headerTerminator = []byte("\r\n\r\n")
	http2Preface     = []byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")
)

// readChunk bounds one socket read while looking for a head terminator. It is
// small enough to keep an over-read of a pipelined message bounded by the head
// limit, and large enough to avoid a syscall per byte.
const readChunk = 4096

// connReader is the read side of one direction. It owns bytes read past the
// current boundary: body bytes coalesced with a head, and pipelined messages.
// Bytes past the declared length of one message are never read until the
// response of the current message permits the next head (Q5).
type connReader struct {
	src     io.Reader
	pending []byte
	headBuf []byte
	// chunk bounds one read while looking for a head terminator. A wide
	// reader uses the relay buffer size instead, so body bytes coalesced with
	// a response head are taken in one block (the one-exchange contract).
	chunk int
	wide  bool
	touch func()
}

// newConnReader wraps src with prefix already read from it. prefix aliases
// caller memory and must not be used elsewhere after this call. touch is
// called after every successful read and may be nil.
func newConnReader(src io.Reader, prefix []byte, touch func()) *connReader {
	if touch == nil {
		touch = func() {}
	}
	return &connReader{src: src, pending: prefix, chunk: readChunk, touch: touch}
}

// Read serves buffered bytes first, then reads from the underlying source. The
// caller must never pass a buffer larger than the current message remainder:
// that is what keeps pipelined bytes out of the session.
func (r *connReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.pending) > 0 {
		n := copy(p, r.pending)
		r.pending = r.pending[n:]
		r.touch()
		return n, nil
	}
	n, err := r.src.Read(p)
	if n > 0 {
		r.touch()
	}
	return n, err
}

// readHead reads one complete HTTP/1 head. It bounds the block by max bytes
// and rejects the HTTP/2 preface. timeout starts at the first byte of the head
// and is absolute until the head is complete, so a kept-alive connection may
// idle between messages without being cut by the inspection window.
func (r *connReader) readHead(maxBytes int, timeout time.Duration) ([]byte, error) {
	if maxBytes <= 0 {
		return nil, errHeadTooLarge
	}
	var deadlineSet bool
	defer func() {
		if deadlineSet {
			_ = r.setReadDeadline(time.Time{})
		}
	}()
	for {
		data := r.pending
		ambiguous := len(data) < len(http2Preface) && bytes.HasPrefix(http2Preface, data)
		if !ambiguous && bytes.HasPrefix(data, http2Preface) {
			return nil, errHTTP2Preface
		}
		if !ambiguous {
			if idx := bytes.Index(data, headerTerminator); idx >= 0 {
				end := idx + len(headerTerminator)
				if end > maxBytes {
					return nil, errHeadTooLarge
				}
				return r.takeHead(end), nil
			}
		}
		if len(data) >= maxBytes {
			return nil, errHeadTooLarge
		}
		if !deadlineSet && timeout > 0 && len(data) > 0 {
			if err := r.setReadDeadline(time.Now().Add(timeout)); err != nil {
				return nil, err
			}
			deadlineSet = true
		}
		free := maxBytes - len(data)
		if r.wide {
			free = r.chunk
		} else if free > r.chunk {
			free = r.chunk
		}
		n, err := r.fill(free)
		if n > 0 {
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(r.pending) > 0 {
				return nil, fmt.Errorf("%w: incomplete head: %w", framer.ErrFraming, err)
			}
			return nil, err
		}
	}
}

// takeHead copies the next end bytes out of the pending buffer and advances
// past them. The copy is returned until the next readHead call.
func (r *connReader) takeHead(end int) []byte {
	if cap(r.headBuf) < end {
		r.headBuf = make([]byte, end)
	}
	r.headBuf = r.headBuf[:end]
	copy(r.headBuf, r.pending[:end])
	r.pending = r.pending[end:]
	return r.headBuf
}

// fill appends up to n bytes from the source to the pending buffer. It
// returns (0, nil) only when the source did so; the caller loops or reports.
func (r *connReader) fill(n int) (int, error) {
	if n <= 0 {
		return 0, nil
	}
	start := len(r.pending)
	if cap(r.pending)-start < n {
		grown := make([]byte, start, start+n)
		copy(grown, r.pending)
		r.pending = grown
	}
	r.pending = r.pending[:start+n]
	read, err := r.src.Read(r.pending[start:])
	if read > 0 {
		r.touch()
	}
	r.pending = r.pending[:start+read]
	return read, err
}

// Unread returns bytes read past the current message boundary to the head
// stream. The chunked decoder over-reads a chunk-size line and uses this to
// keep a pipelined message intact. p is owned by the caller.
func (r *connReader) Unread(p []byte) {
	if len(p) == 0 {
		return
	}
	if len(r.pending) == 0 {
		r.pending = p
		return
	}
	buf := make([]byte, 0, len(p)+len(r.pending))
	buf = append(buf, p...)
	buf = append(buf, r.pending...)
	r.pending = buf
}

// setReadDeadline applies t when the source supports deadlines. In-memory
// readers used by tests simply ignore it.
func (r *connReader) setReadDeadline(t time.Time) error {
	if d, ok := r.src.(interface{ SetReadDeadline(time.Time) error }); ok {
		return d.SetReadDeadline(t)
	}
	return nil
}

// framedAdapter produces inspected identity units. The unit is one socket
// read, capped by the message remainder, so a unit never crosses a message
// boundary and its Payload aliases the caller's buffer for in-place mutation.
// With holdback, every unit after the first starts with the withheld tail of
// the previous unit, and every unit but the last withholds its own trailing
// hold bytes until the next read.
type framedAdapter struct {
	src      *connReader
	left     int64
	started  bool
	mutate   bool
	hold     int
	lastWire []byte
	lastPay  []byte
	tail     [MaxHoldback]byte
	tailN    int
	mapping  [1]framer.WireSpan
	pending  error
}

// newFramedAdapter binds the reader to an identity framing decision. mutate
// enables same-length replacement in Replace. hold withholds the trailing hold
// bytes of every unit but the last; it is zero or 1..MaxHoldback.
func newFramedAdapter(r *connReader, f framer.Framing, lim framer.Limits, mutate bool, hold int) (*framedAdapter, error) {
	if f.Length < 0 || f.Length > lim.MaxBody {
		return nil, fmt.Errorf("%w: declared body length %d", framer.ErrTooLarge, f.Length)
	}
	if hold < 0 || hold > MaxHoldback {
		return nil, fmt.Errorf("%w: %d, want 0..%d", errHoldbackRange, hold, MaxHoldback)
	}
	return &framedAdapter{src: r, left: f.Length, mutate: mutate, hold: hold}, nil
}

// captureTail copies the last hold bytes of the previous unit into the
// dedicated tail buffer. It must run before dst is overwritten: lastWire
// aliases dst, so a unit that starts with the tail would otherwise erase it.
func (a *framedAdapter) captureTail() {
	n := len(a.lastWire)
	if n > a.hold {
		n = a.hold
	}
	copy(a.tail[:n], a.lastWire[len(a.lastWire)-n:])
	a.tailN = n
}

// Next reads the next unit. With holdback the unit starts with the withheld
// tail of the previous unit, followed by fresh bytes from the reader. A
// transport error after partial data yields one final unit carrying
// FlagTruncated; the session forwards nothing from it and reads the terminal
// error on the next call.
func (a *framedAdapter) Next(dst []byte) (Unit, error) {
	if a.pending != nil {
		err := a.pending
		a.pending = nil
		return Unit{}, err
	}
	if a.left == 0 {
		return Unit{}, io.EOF
	}
	if len(dst) == 0 {
		return Unit{}, errEmptyBodyRead
	}
	if a.hold > 0 {
		a.captureTail()
	}
	if a.tailN > len(dst) {
		return Unit{}, fmt.Errorf("%w: unit buffer %d bytes, tail %d", errHoldbackBuffer, len(dst), a.tailN)
	}
	if len(dst)-a.tailN == 0 {
		return Unit{}, fmt.Errorf("%w: no room after the %d-byte tail", errHoldbackBuffer, a.tailN)
	}
	copy(dst[:a.tailN], a.tail[:a.tailN])
	p := dst[a.tailN:]
	if int64(len(p)) > a.left {
		p = p[:a.left]
	}
	var (
		n   int
		err error
	)
	for {
		n, err = a.src.Read(p)
		if n > 0 || err != nil {
			break
		}
	}
	if n == 0 {
		a.pending = fmt.Errorf("%w: incomplete body: %w", framer.ErrFraming, err)
		flags := abi4.FlagLast | abi4.FlagTruncated
		if !a.started {
			flags |= abi4.FlagFirst
		}
		a.lastWire, a.lastPay = dst[:0], dst[:0]
		return Unit{Wire: a.lastWire, Payload: a.lastPay, Flags: flags}, nil
	}
	a.left -= int64(n)
	unit := dst[:a.tailN+n]
	a.lastWire, a.lastPay = unit, unit
	flags := abi4.Flags(0)
	if !a.started {
		flags |= abi4.FlagFirst
	}
	a.started = true
	if a.left == 0 || err != nil {
		flags |= abi4.FlagLast
	}
	if err != nil {
		flags |= abi4.FlagTruncated
		a.pending = fmt.Errorf("%w: incomplete body: %w", framer.ErrFraming, err)
	}
	return Unit{Wire: unit, Payload: unit, Read: n, Flags: flags}, nil
}

// Confirmed reports the prefix of the last unit that may be forwarded.
// Identity framing with holdback withholds the trailing hold bytes until the
// last unit of the message arrives; the final unit confirms its whole length,
// so the tail is released only after the guest has seen it with FlagLast.
func (a *framedAdapter) Confirmed() int {
	if a.hold == 0 || a.left == 0 {
		return len(a.lastWire)
	}
	if n := len(a.lastWire) - a.hold; n > 0 {
		return n
	}
	return 0
}

// FreshMapping returns the identity mapping of the last payload: a framed unit
// carries its payload at wire offset zero with no framing bytes around it.
// With holdback the payload starts with the tail prepended to the fresh read,
// so a span may cover bytes withheld from the previous unit.
func (a *framedAdapter) FreshMapping() []framer.WireSpan {
	if len(a.lastPay) == 0 {
		return nil
	}
	a.mapping[0] = framer.WireSpan{Wire: 0, Payload: 0, Len: len(a.lastPay)}
	return a.mapping[:1]
}

// Replace copies a same-length replacement into the last unit in place. With
// holdback the replacement covers the prepended tail too, so the next unit
// starts with the replaced bytes.
func (a *framedAdapter) Replace(decision Decision) error {
	if decision.BodyReplacePresent || len(decision.BodyReplace) != 0 {
		return errBodyReplacePolicy
	}
	if !decision.MutationPresent {
		return nil
	}
	if !a.mutate {
		return errMutationPolicy
	}
	if len(decision.Mutation) != len(a.lastPay) {
		return errMutationLength
	}
	copy(a.lastPay, decision.Mutation)
	return nil
}

// headOnlyAdapter forwards an uninspected body. It still enforces the declared
// length so the next head starts at the correct byte, but it produces no
// payload events and no mutation.
type headOnlyAdapter struct {
	src  *connReader
	left int64
	last int
}

// newHeadOnlyAdapter binds the reader to an identity framing decision.
func newHeadOnlyAdapter(r *connReader, f framer.Framing, lim framer.Limits) (*headOnlyAdapter, error) {
	if f.Length < 0 || f.Length > lim.MaxBody {
		return nil, fmt.Errorf("%w: declared body length %d", framer.ErrTooLarge, f.Length)
	}
	return &headOnlyAdapter{src: r, left: f.Length}, nil
}

// Next reads the next uninspected chunk. A short transport is a framing error
// and none of its bytes are forwarded.
func (a *headOnlyAdapter) Next(dst []byte) (Unit, error) {
	if a.left == 0 {
		return Unit{}, io.EOF
	}
	if len(dst) == 0 {
		return Unit{}, errEmptyBodyRead
	}
	p := dst
	if int64(len(p)) > a.left {
		p = p[:a.left]
	}
	var (
		n   int
		err error
	)
	for {
		n, err = a.src.Read(p)
		if n > 0 || err != nil {
			break
		}
	}
	if err != nil {
		return Unit{}, fmt.Errorf("%w: incomplete body: %w", framer.ErrFraming, err)
	}
	a.left -= int64(n)
	a.last = n
	return Unit{Wire: dst[:n], Payload: dst[:n], Read: n}, nil
}

// Confirmed reports the whole chunk.
func (a *headOnlyAdapter) Confirmed() int { return a.last }

// FreshMapping returns nil: an uninspected direction has no payload mapping.
func (a *headOnlyAdapter) FreshMapping() []framer.WireSpan { return nil }

// Replace refuses a replacement: an uninspected direction has no payload
// contract to apply it to.
func (a *headOnlyAdapter) Replace(Decision) error { return errMutationPolicy }
