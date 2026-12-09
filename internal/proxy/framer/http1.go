package framer

import (
	"bytes"
	"fmt"
	"io"
	"strconv"

	"wasmgate/internal/plugin/abi4/envelope"
	"wasmgate/internal/plugin/abi4/plan"
)

// ContentLength reads the identity framing of one parsed head. A missing
// Content-Length and a declared zero length are different and reported
// separately.
//
// The header index must come from envelope.SplitHeaders or
// envelope.SplitResponseHeaders for block. ContentLength returns ErrFraming
// for Transfer-Encoding, Upgrade, Expect, a duplicate Content-Length or a
// value that is not a decimal int64.
func ContentLength(block []byte, headers []envelope.Ent) (length int64, present bool, err error) {
	length, present, chunked, err := bodyHeaders(block, headers)
	if err != nil {
		return 0, false, err
	}
	if chunked {
		return 0, false, fmt.Errorf("%w: transfer-encoding is not supported", ErrFraming)
	}
	return length, present, nil
}

// bodyHeaders digests the framing headers of one head. It refuses Upgrade,
// Expect, a duplicate Content-Length and a transfer coding other than one
// chunked token. Transfer-Encoding together with Content-Length is a framing
// error in both directions (I3.3), regardless of whether the caller accepts
// chunked.
func bodyHeaders(block []byte, headers []envelope.Ent) (length int64, present, chunked bool, err error) {
	for _, ent := range headers {
		name := block[ent.NameOff : ent.NameOff+uint32(ent.NameLen)]
		switch {
		case bytes.EqualFold(name, []byte("transfer-encoding")):
			if chunked {
				return 0, false, false, fmt.Errorf("%w: duplicate transfer-encoding", ErrFraming)
			}
			v := bytes.Trim(block[ent.ValOff:ent.ValOff+uint32(ent.ValLen)], " \t")
			if !bytes.EqualFold(v, []byte("chunked")) {
				return 0, false, false, fmt.Errorf("%w: unsupported transfer-encoding %q", ErrFraming, v)
			}
			chunked = true
		case bytes.EqualFold(name, []byte("upgrade")), bytes.EqualFold(name, []byte("expect")):
			return 0, false, false, fmt.Errorf("%w: upgrade and expect are not supported", ErrFraming)
		case bytes.EqualFold(name, []byte("content-length")):
			if present {
				return 0, false, false, fmt.Errorf("%w: duplicate content-length", ErrFraming)
			}
			v := bytes.Trim(block[ent.ValOff:ent.ValOff+uint32(ent.ValLen)], " \t")
			for _, c := range v {
				if c < '0' || c > '9' {
					return 0, false, false, fmt.Errorf("%w: invalid content-length", ErrFraming)
				}
			}
			length, err = strconv.ParseInt(string(v), 10, 64)
			if err != nil {
				return 0, false, false, fmt.Errorf("%w: invalid content-length", ErrFraming)
			}
			present = true
		}
	}
	if chunked && present {
		return 0, false, false, fmt.Errorf("%w: both transfer-encoding and content-length", ErrFraming)
	}
	return length, present, chunked, nil
}

// RequestFraming derives body framing from one request head and its parsed
// header index. It returns ErrTooLarge when the declared length is above
// lim.MaxBody. Transfer-Encoding: chunked is accepted only when
// lim.AllowChunked is set; otherwise it is a framing error.
//
// RequestFraming makes no plugin decision: the caller still refuses CONNECT,
// reads the head and applies verdicts.
func RequestFraming(head []byte, headers []envelope.Ent, lim Limits) (Framing, error) {
	length, _, chunked, err := bodyHeaders(head, headers)
	if err != nil {
		return Framing{}, err
	}
	if chunked {
		if !lim.AllowChunked {
			return Framing{}, fmt.Errorf("%w: transfer-encoding is not supported", ErrFraming)
		}
		return Framing{Kind: Chunked}, nil
	}
	if length > lim.MaxBody {
		return Framing{}, fmt.Errorf("%w: request content-length %d", ErrTooLarge, length)
	}
	return Framing{Kind: Identity, Length: length}, nil
}

// ResponseFraming derives body framing from one response head, its parsed
// header index, the status code and whether the request was HEAD.
// It returns ErrFraming for informational responses, a Content-Length on a
// 204 response, a non-zero Content-Length on a 205 response, Transfer-Encoding
// together with Content-Length, and a body-bearing response without
// Content-Length or chunked framing. It returns ErrTooLarge when the effective
// body length is above lim.MaxBody.
//
// HEAD, 204, 205 and 304 responses carry no body: any declared length describes
// a representation and is reported as Framing.Length zero. A text/event-stream
// response is reported as Kind SSE when lim.AllowSSE is set; it may be chunked
// even when lim.AllowChunked is false, and its declared length is not bounded
// by MaxBody because SSE has only a per-event bound.
func ResponseFraming(head []byte, headers []envelope.Ent, status int, headReq bool, lim Limits) (Framing, error) {
	length, present, chunked, err := bodyHeaders(head, headers)
	if err != nil {
		return Framing{}, err
	}
	switch {
	case status < 200:
		return Framing{}, fmt.Errorf("%w: informational responses are not supported", ErrFraming)
	case status == 204 && (present || chunked), status == 205 && (chunked || length != 0):
		return Framing{}, fmt.Errorf("%w: unexpected content-length for status %d", ErrFraming, status)
	}
	if headReq || status == 204 || status == 205 || status == 304 {
		if chunked && !lim.AllowChunked {
			return Framing{}, fmt.Errorf("%w: transfer-encoding is not supported", ErrFraming)
		}
		// Content-Length on HEAD/304 describes a representation, not a body.
		return Framing{Kind: Identity, HeadReq: headReq}, nil
	}
	if eventStream(head, headers, lim) {
		if chunked {
			return Framing{Kind: SSE, SSEChunked: true, HeadReq: headReq}, nil
		}
		if !present {
			return Framing{}, fmt.Errorf("%w: response requires content-length", ErrFraming)
		}
		return Framing{Kind: SSE, Length: length, HeadReq: headReq}, nil
	}
	if chunked {
		if !lim.AllowChunked {
			return Framing{}, fmt.Errorf("%w: transfer-encoding is not supported", ErrFraming)
		}
		return Framing{Kind: Chunked, HeadReq: headReq}, nil
	}
	if !present {
		return Framing{}, fmt.Errorf("%w: response requires content-length", ErrFraming)
	}
	if length > lim.MaxBody {
		return Framing{}, fmt.Errorf("%w: response content-length %d", ErrTooLarge, length)
	}
	return Framing{Kind: Identity, Length: length, HeadReq: headReq}, nil
}

// eventStream reports whether one response is an unambiguous text/event-stream
// body that the listener opted into. Exactly one Content-Type header is
// required; the media type is compared without parameters.
func eventStream(block []byte, headers []envelope.Ent, lim Limits) bool {
	if !lim.AllowSSE {
		return false
	}
	count := 0
	event := false
	for _, ent := range headers {
		name := block[ent.NameOff : ent.NameOff+uint32(ent.NameLen)]
		if !bytes.EqualFold(name, []byte("content-type")) {
			continue
		}
		count++
		v := bytes.Trim(block[ent.ValOff:ent.ValOff+uint32(ent.ValLen)], " \t")
		if i := bytes.IndexByte(v, ';'); i >= 0 {
			v = bytes.TrimRight(v[:i], " \t")
		}
		event = bytes.EqualFold(v, []byte("text/event-stream"))
	}
	return count == 1 && event
}

// Cursor produces the identity units of one transport read. It owns no buffer:
// Unit.Wire and Unit.Payload alias the data passed to NewCursor, including for
// a short read whose final unit is empty.
//
// A Cursor is a value-like cursor and is not safe for concurrent use. It is
// bound to one read: a caller that splits a message across reads creates one
// Cursor per read and carries Remaining and Started forward.
type Cursor struct {
	data           []byte
	rest           []byte
	left           int64
	started        bool
	maxUnit        int
	truncated      bool
	emptyTruncated bool
	done           bool
}

var _ Framer = (*Cursor)(nil)

// NewCursor starts a cursor over one transport read. remaining is the declared
// body length still outstanding before the read; started reports whether an
// earlier body event was already delivered in this direction; readErr is the
// error returned with the read, or nil for a clean read.
//
// NewCursor returns ErrFraming when data exceeds remaining or remaining is
// negative. A read shorter than remaining accompanied by readErr is marked
// truncated; its units still carry the read bytes so a plugin can observe
// them, and Remaining and Started stay uncommitted by the caller.
//
// A zero lim.MaxUnit disables splitting; a negative one is an error.
func NewCursor(data []byte, remaining int64, started bool, readErr error, lim Limits) (*Cursor, error) {
	if remaining < 0 {
		return nil, fmt.Errorf("%w: negative body length", ErrFraming)
	}
	if int64(len(data)) > remaining {
		return nil, fmt.Errorf("%w: bytes beyond content-length", ErrFraming)
	}
	if lim.MaxUnit < 0 {
		return nil, fmt.Errorf("%w: negative max unit", ErrFraming)
	}
	truncated := readErr != nil && int64(len(data)) < remaining
	return &Cursor{
		data:           data,
		rest:           data,
		left:           remaining,
		started:        started,
		maxUnit:        lim.MaxUnit,
		truncated:      truncated,
		emptyTruncated: truncated && len(data) == 0,
	}, nil
}

// Next returns the next unit of the read, or io.EOF when the read is
// exhausted. A truncated read yields one final unit with FlagTruncated; if the
// read carried no bytes, that unit is empty to preserve the legacy final event.
func (c *Cursor) Next() (Unit, error) {
	if c.done {
		return Unit{}, io.EOF
	}
	if len(c.rest) == 0 {
		if c.emptyTruncated {
			c.emptyTruncated = false
			flags := plan.FlagLast | plan.FlagTruncated
			if !c.started {
				flags |= plan.FlagFirst
			}
			return Unit{Wire: c.data[:0], Payload: c.data[:0], Flags: flags}, nil
		}
		c.done = true
		return Unit{}, io.EOF
	}
	n := len(c.rest)
	if c.maxUnit > 0 && n > c.maxUnit {
		n = c.maxUnit
	}
	chunk := c.rest[:n]
	c.rest = c.rest[n:]
	last := len(c.rest) == 0
	var flags plan.Flags
	if !c.started {
		flags |= plan.FlagFirst
	}
	if int64(len(chunk)) == c.left || (last && c.truncated) {
		flags |= plan.FlagLast
	}
	if last && c.truncated {
		flags |= plan.FlagTruncated
	}
	c.left -= int64(len(chunk))
	c.started = true
	return Unit{Wire: chunk, Payload: chunk, Flags: flags}, nil
}

// Close releases nothing: a Cursor aliases caller memory. It exists so Cursor
// satisfies Framer, and it is safe to call twice.
func (c *Cursor) Close() {}

// Remaining returns the declared body length still outstanding after the units
// already returned.
func (c *Cursor) Remaining() int64 { return c.left }

// Started reports whether a non-empty unit was already returned.
func (c *Cursor) Started() bool { return c.started }

// Truncated reports whether the read ended before the declared body length.
// For a truncated read the caller must inspect every unit but forward none.
func (c *Cursor) Truncated() bool { return c.truncated }
