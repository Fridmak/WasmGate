package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
)

var (
	errBufferedPolicy    = errors.New("proxy: body_mode buffered requires a body policy")
	errBufferedMutation  = errors.New("proxy: body_mode buffered cannot combine with mutation_policy replace")
	errBufferedMax       = errors.New("proxy: body_mode buffered requires max_buffered_body")
	errBufferedMaxPolicy = errors.New("proxy: max_buffered_body requires body_mode buffered")
	errBodyReplacePolicy = errors.New("proxy: whole-body replacement requires body_mode buffered")
	errBufferedNoLength  = fmt.Errorf("%w: buffered body without Content-Length", framer.ErrFraming)
	// errBufferedTooLarge is both the pre-read refusal of a declared length and
	// the post-dispatch refusal of a replacement above max_buffered_body.
	errBufferedTooLarge = fmt.Errorf("%w: body exceeds max_buffered_body", framer.ErrTooLarge)
)

// bufferedAdapter accumulates one complete identity body, produces it as one
// First|Last unit, and rewrites Content-Length after the guest replacement.
//
// The adapter never forwards an original body byte before the session has
// dispatched the single body event and applied its decision (I2d.1). A declared
// length above max_buffered_body is refused in the constructor, before a body
// read and before the head is written.
type bufferedAdapter struct {
	src     *connReader
	head    []byte
	left    int64
	max     int64
	clStart int
	clEnd   int
	body    []byte
	wire    []byte
	mapping [1]framer.WireSpan
	started bool
	done    bool
	pending error
}

// newBufferedAdapter binds the reader and head to one buffered message. head
// is the exact head that will be forwarded; its single Content-Length line is
// located now so Head can splice the replacement length later. A body longer
// than maxBytes is refused here.
func newBufferedAdapter(head []byte, r *connReader, f framer.Framing, maxBytes int64) (*bufferedAdapter, error) {
	if f.Kind != framer.Identity {
		return nil, fmt.Errorf("%w: framing kind %d", framer.ErrFraming, f.Kind)
	}
	if maxBytes <= 0 {
		return nil, errBufferedMax
	}
	if f.Length < 0 {
		return nil, fmt.Errorf("%w: declared body length %d", framer.ErrFraming, f.Length)
	}
	if f.Length > maxBytes {
		return nil, fmt.Errorf("%w: declared buffered body %d exceeds max_buffered_body %d", framer.ErrTooLarge, f.Length, maxBytes)
	}
	a := &bufferedAdapter{src: r, head: head, left: f.Length, max: maxBytes, clStart: -1, clEnd: -1}
	if f.Length > 0 {
		start, end, ok := contentLengthSpan(head)
		if !ok {
			return nil, errBufferedNoLength
		}
		a.clStart, a.clEnd = start, end
	}
	return a, nil
}

// Next buffers the complete body and returns it as one unit. dst is unused:
// a buffered body may exceed the relay buffer, so the adapter owns one message
// buffer bounded by max_buffered_body. A short read is a framing error and no
// unit is produced.
func (a *bufferedAdapter) Next([]byte) (Unit, error) {
	if a.pending != nil {
		err := a.pending
		a.pending = nil
		return Unit{}, err
	}
	if a.done {
		return Unit{}, io.EOF
	}
	if a.left == 0 {
		a.done = true
		return Unit{}, io.EOF
	}
	if a.left > int64(maxInt()) {
		return Unit{}, errBufferedTooLarge
	}
	body := make([]byte, int(a.left))
	if _, err := io.ReadFull(a.src, body); err != nil {
		a.pending = fmt.Errorf("%w: incomplete body: %w", framer.ErrFraming, err)
		return Unit{}, a.pending
	}
	a.body, a.wire = body, body
	a.left = 0
	a.done = true
	a.started = true
	return Unit{Wire: a.wire, Payload: a.body, Read: len(a.wire), Flags: abi4.FlagFirst | abi4.FlagLast}, nil
}

// Confirmed reports the whole replacement body (or the original body when the
// guest did not replace it). It is valid after the single unit was produced.
func (a *bufferedAdapter) Confirmed() int { return len(a.wire) }

// FreshMapping returns the identity mapping of the current body: a buffered
// unit has no framing bytes inside its wire. It is valid after the single unit
// was produced and follows the body length of an applied replacement.
func (a *bufferedAdapter) FreshMapping() []framer.WireSpan {
	if len(a.wire) == 0 {
		return nil
	}
	a.mapping[0] = framer.WireSpan{Wire: 0, Payload: 0, Len: len(a.wire)}
	return a.mapping[:1]
}

// Body returns the current body bytes after an applied replacement.
func (a *bufferedAdapter) Body() []byte { return a.wire }

// Replace applies a whole-body replacement. Same-length mutation is not a
// buffered mechanism, so a mutation decision is refused rather than dropped.
func (a *bufferedAdapter) Replace(decision Decision) error {
	if decision.MutationPresent || len(decision.Mutation) != 0 {
		return errBufferedMutation
	}
	if !decision.BodyReplacePresent {
		if len(decision.BodyReplace) != 0 {
			return errBodyReplacePolicy
		}
		return nil
	}
	if !a.started {
		return errBodyReplacePolicy
	}
	if int64(len(decision.BodyReplace)) > a.max {
		return fmt.Errorf("%w: replacement %d exceeds max_buffered_body %d", framer.ErrTooLarge, len(decision.BodyReplace), a.max)
	}
	a.wire = decision.BodyReplace
	return nil
}

// Head returns the message head with Content-Length recomputed to the final
// body length. Every other head byte is returned unchanged; an equal length
// returns the original slice without a copy.
func (a *bufferedAdapter) Head() []byte {
	if a.clStart < 0 || len(a.wire) == len(a.body) {
		return a.head
	}
	out := make([]byte, 0, len(a.head)+20)
	out = append(out, a.head[:a.clStart]...)
	out = strconv.AppendInt(out, int64(len(a.wire)), 10)
	out = append(out, a.head[a.clEnd:]...)
	return out
}

// contentLengthSpan locates the value bytes of the single Content-Length line
// between the start line and the terminating empty line. The returned span
// excludes optional whitespace around the value.
func contentLengthSpan(head []byte) (start, end int, ok bool) {
	name := []byte("content-length")
	lineEnd := bytes.Index(head, []byte("\r\n"))
	if lineEnd < 0 {
		return 0, 0, false
	}
	pos := lineEnd + 2
	for pos < len(head) {
		next := bytes.Index(head[pos:], []byte("\r\n"))
		if next < 0 {
			return 0, 0, false
		}
		next += pos
		if next == pos {
			return 0, 0, false
		}
		colon := bytes.IndexByte(head[pos:next], ':')
		if colon >= 0 {
			field := head[pos : pos+colon]
			if bytes.EqualFold(field, name) {
				valueStart := pos + colon + 1
				for valueStart < next && (head[valueStart] == ' ' || head[valueStart] == '\t') {
					valueStart++
				}
				valueEnd := next
				for valueEnd > valueStart && (head[valueEnd-1] == ' ' || head[valueEnd-1] == '\t') {
					valueEnd--
				}
				return valueStart, valueEnd, true
			}
		}
		pos = next + 2
	}
	return 0, 0, false
}

// maxInt is the largest int value on the target platform. It keeps the body
// allocation conversion safe on 32-bit builds.
func maxInt() int {
	return int(^uint(0) >> 1)
}
