package framer

import (
	"errors"
	"fmt"
	"io"
	"math"

	"wasmgate/internal/plugin/abi4/plan"
)

// This file implements the strict Transfer-Encoding: chunked decoder of P3.
//
// The decoder forwards the original wire bytes and exposes the decoded payload
// only for inspection (I3.1). It never re-encodes a chunk: a Piece carries the
// exact bytes read from the peer, and Payload is the data part inside them.
//
// The grammar is deliberately narrower than RFC 7230:
//   - the size line is 1..16 hexadecimal digits followed by CRLF;
//   - a bare LF, a chunk extension, a trailing space or a plus sign is refused;
//   - the chunk data must be followed by CRLF;
//   - the last-chunk must be followed by exactly CRLF: trailers are refused;
//   - the declared chunk size and the decoded total are bounded by MaxBody.
//
// Every refusal is a framing error (ErrFraming) except a size above MaxBody,
// which is ErrTooLarge, matching the identity adapter.

// maxChunkSizeDigits is the largest accepted number of hexadecimal digits in a
// chunk-size line. Sixteen digits always fit uint64, so the check precedes any
// arithmetic that could overflow.
const maxChunkSizeDigits = 16

// maxChunkLine bounds one chunk-size line including its CRLF.
const maxChunkLine = maxChunkSizeDigits + 2

// Piece is one raw segment of a chunked body together with the decoded payload
// inside it.
//
// Wire is valid until the next call that reuses the caller buffer. Payload is
// Wire[PayloadOff:PayloadOff+PayloadLen]; a zero PayloadLen marks framing-only
// bytes, such as the terminating chunk, that carry no body data.
type Piece struct {
	// Wire holds the bytes to forward, including chunk framing.
	Wire []byte
	// PayloadOff is the offset of the decoded payload inside Wire.
	PayloadOff int
	// PayloadLen is the decoded payload length in bytes.
	PayloadLen int
	// Flags carries First, Last and Truncated in the ABI v4 encoding. Last is
	// set on the terminal piece that carries the last-chunk.
	Flags plan.Flags
}

// Payload returns the decoded payload view of the piece.
func (p Piece) Payload() []byte {
	return p.Wire[p.PayloadOff : p.PayloadOff+p.PayloadLen]
}

// ChunkedDecoder decodes one Transfer-Encoding: chunked body direction.
//
// A ChunkedDecoder value is not safe for concurrent use. The caller supplies the
// buffer for each piece; Wire aliases that buffer until the next call.
type ChunkedDecoder struct {
	r   io.Reader
	lim Limits
	// line stages the current chunk-size line and any bytes read past it.
	line [maxChunkLine]byte
	// staged aliases line and holds bytes already read but not yet consumed.
	staged    []byte
	remaining int64
	total     int64
	started   bool
	head      []byte
	done      bool
	err       error
}

var errChunkBuffer = fmt.Errorf("%w: chunk framing does not fit the body buffer", ErrFraming)

// NewChunked binds a chunked body reader to its bounds. MaxBody must be
// positive and bounds both one chunk and the decoded total; a caller that has
// no cumulative limit (SSE events) passes math.MaxInt64 explicitly.
func NewChunked(r io.Reader, lim Limits) (*ChunkedDecoder, error) {
	if r == nil {
		return nil, errors.New("framer: chunked body requires a reader")
	}
	if lim.MaxBody <= 0 {
		return nil, fmt.Errorf("%w: chunked body requires a positive max body", ErrFraming)
	}
	return &ChunkedDecoder{r: r, lim: lim}, nil
}

// Next returns the next piece of the chunked body, or io.EOF after the
// terminating chunk. A non-EOF error means the framing is invalid and no
// further piece can be produced.
//
// The returned Wire is dst[:n]. The terminal piece has an empty payload and
// carries the last-chunk bytes, so a caller can forward the exact input while
// dispatching a final Last event.
func (c *ChunkedDecoder) Next(dst []byte) (Piece, error) {
	if c.err != nil {
		return Piece{}, c.err
	}
	if c.done {
		return Piece{}, io.EOF
	}
	if c.remaining == 0 {
		size, line, err := c.readSize()
		if err != nil {
			c.err = err
			return Piece{}, err
		}
		if size == 0 {
			return c.terminator(dst, line)
		}
		if size > c.lim.MaxBody || c.total > c.lim.MaxBody-size {
			c.err = fmt.Errorf("%w: chunked body exceeds max_body_bytes", ErrTooLarge)
			return Piece{}, c.err
		}
		c.remaining = size
		c.head = line
	}
	head := c.head
	c.head = nil
	if len(dst) < len(head)+3 {
		c.err = errChunkBuffer
		return Piece{}, c.err
	}
	copy(dst, head)
	maxData := len(dst) - len(head) - 2
	if int64(maxData) > c.remaining {
		maxData = int(c.remaining)
	}
	n, readErr := c.readSome(dst[len(head) : len(head)+maxData])
	if n == 0 && readErr == nil {
		// A reader that keeps returning (0, nil) makes no progress; refuse it
		// instead of looping forever.
		c.err = io.ErrNoProgress
		return Piece{}, c.err
	}
	if n == 0 {
		c.err = chunkReadError(0, readErr)
		return Piece{}, c.err
	}
	c.total += int64(n)
	c.remaining -= int64(n)
	flags := plan.Flags(0)
	if !c.started {
		flags |= plan.FlagFirst
		c.started = true
	}
	if readErr != nil {
		c.err = chunkReadError(n, readErr)
		return Piece{
			Wire:       dst[:len(head)+n],
			PayloadOff: len(head),
			PayloadLen: n,
			Flags:      flags | plan.FlagLast | plan.FlagTruncated,
		}, nil
	}
	wireEnd := len(head) + n
	if c.remaining > 0 {
		return Piece{
			Wire:       dst[:wireEnd],
			PayloadOff: len(head),
			PayloadLen: n,
			Flags:      flags,
		}, nil
	}
	// The chunk data is complete: its CRLF is part of the same wire unit.
	crlf := dst[wireEnd : wireEnd+2]
	if err := c.readFull(crlf); err != nil || crlf[0] != '\r' || crlf[1] != '\n' {
		c.err = fmt.Errorf("%w: chunk data is not followed by CRLF", ErrFraming)
		return Piece{
			Wire:       dst[:wireEnd],
			PayloadOff: len(head),
			PayloadLen: n,
			Flags:      flags | plan.FlagLast | plan.FlagTruncated,
		}, nil
	}
	return Piece{
		Wire:       dst[:wireEnd+2],
		PayloadOff: len(head),
		PayloadLen: n,
		Flags:      flags,
	}, nil
}

// terminator consumes the bytes after the last-chunk and returns them as the
// terminal piece. Only exactly CRLF is accepted: a trailer section is a
// framing error.
func (c *ChunkedDecoder) terminator(dst []byte, line []byte) (Piece, error) {
	if len(dst) < len(line)+2 {
		c.err = errChunkBuffer
		return Piece{}, c.err
	}
	copy(dst, line)
	end := dst[len(line) : len(line)+2]
	if err := c.readFull(end); err != nil || end[0] != '\r' || end[1] != '\n' {
		c.err = fmt.Errorf("%w: chunked trailers are not supported", ErrFraming)
		return Piece{}, c.err
	}
	c.done = true
	c.releaseStaged()
	flags := plan.FlagLast
	if !c.started {
		flags |= plan.FlagFirst
	}
	return Piece{Wire: dst[:len(line)+2], Flags: flags}, nil
}

// readSize reads one chunk-size line and returns its value and its bytes. The
// bytes after the CRLF stay staged for the data read.
func (c *ChunkedDecoder) readSize() (int64, []byte, error) {
	n := copy(c.line[:], c.staged)
	c.staged = nil
	idle := 0
	for {
		end, err := chunkLineEnd(c.line[:n])
		if err != nil {
			return 0, nil, err
		}
		if end > 0 {
			size, err := parseChunkSize(c.line[:end-2])
			if err != nil {
				return 0, nil, err
			}
			c.staged = c.line[end:n]
			return size, c.line[:end], nil
		}
		if n == len(c.line) {
			return 0, nil, fmt.Errorf("%w: chunk size line exceeds %d hex digits", ErrFraming, maxChunkSizeDigits)
		}
		m, err := c.r.Read(c.line[n:])
		if m > 0 {
			n += m
			idle = 0
			continue
		}
		if err == nil {
			idle++
			if idle > 100 {
				return 0, nil, fmt.Errorf("%w: chunk size line made no progress", ErrFraming)
			}
			continue
		}
		return 0, nil, fmt.Errorf("%w: incomplete chunk size line: %w", ErrFraming, err)
	}
}

// chunkLineEnd finds the CRLF of a size line. A bare LF and a lone CR followed
// by a non-LF byte are framing errors. Zero means the terminator is not in b
// yet.
func chunkLineEnd(b []byte) (int, error) {
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '\n':
			return 0, fmt.Errorf("%w: bare LF in chunk size line", ErrFraming)
		case '\r':
			if i+1 == len(b) {
				return 0, nil
			}
			if b[i+1] != '\n' {
				return 0, fmt.Errorf("%w: CR without LF in chunk size line", ErrFraming)
			}
			return i + 2, nil
		}
	}
	return 0, nil
}

// parseChunkSize validates 1..16 hexadecimal digits and converts them.
func parseChunkSize(digits []byte) (int64, error) {
	if len(digits) == 0 || len(digits) > maxChunkSizeDigits {
		return 0, fmt.Errorf("%w: chunk size must be 1 to %d hex digits", ErrFraming, maxChunkSizeDigits)
	}
	var v uint64
	for _, d := range digits {
		var nibble uint64
		switch {
		case d >= '0' && d <= '9':
			nibble = uint64(d - '0')
		case d >= 'a' && d <= 'f':
			nibble = uint64(d-'a') + 10
		case d >= 'A' && d <= 'F':
			nibble = uint64(d-'A') + 10
		default:
			return 0, fmt.Errorf("%w: invalid byte in chunk size", ErrFraming)
		}
		v = v<<4 | nibble
	}
	if v > math.MaxInt64 {
		return 0, fmt.Errorf("%w: chunk size overflows int64", ErrTooLarge)
	}
	return int64(v), nil
}

// readSome reads at least one byte unless the reader fails, preferring staged
// bytes from the size-line read.
func (c *ChunkedDecoder) readSome(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(c.staged) > 0 {
		n := copy(p, c.staged)
		c.staged = c.staged[n:]
		return n, nil
	}
	return c.r.Read(p)
}

// readFull fills p from staged bytes and the reader.
func (c *ChunkedDecoder) readFull(p []byte) error {
	for len(p) > 0 {
		n, err := c.readSome(p)
		p = p[n:]
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrNoProgress
		}
	}
	return nil
}

// chunkReadError classifies a transport failure inside a chunk. A clean EOF
// before the chunk ends is an incomplete message, not a reset.
func chunkReadError(read int, err error) error {
	if errors.Is(err, io.EOF) {
		if read == 0 {
			return fmt.Errorf("%w: incomplete chunked body", ErrFraming)
		}
		return fmt.Errorf("%w: incomplete chunked body: %w", ErrFraming, io.ErrUnexpectedEOF)
	}
	return fmt.Errorf("%w: chunked body read: %w", ErrFraming, err)
}

// releaseStaged returns bytes read past the end of the chunked body to a reader
// that supports pushback, so a pipelined message is not lost. A reader without
// pushback (in-memory tests) simply drops the overread.
func (c *ChunkedDecoder) releaseStaged() {
	if len(c.staged) == 0 {
		return
	}
	staged := append([]byte(nil), c.staged...)
	c.staged = nil
	if u, ok := c.r.(interface{ Unread([]byte) }); ok {
		u.Unread(staged)
	}
}

// Close releases the decoder. It is safe to call twice.
func (c *ChunkedDecoder) Close() {
	c.done = true
	c.releaseStaged()
}
