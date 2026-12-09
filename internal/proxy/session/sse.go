package session

import (
	"errors"
	"fmt"
	"io"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
)

// sseAdapter produces one unit per complete text/event-stream event. The wire
// bytes are forwarded unchanged; the decoded event bytes are dispatched as
// phase 6 events. An event that spans several chunks is reassembled from the
// piece mapping, which covers every payload byte exactly once.
type sseAdapter struct {
	src     *connReader
	dec     *framer.ChunkedDecoder
	left    int64
	split   *framer.Splitter
	mutate  bool
	last    Unit
	spans   []framer.WireSpan
	done    bool
	pending error
}

// newSSEAdapter binds an SSE event adapter to an identity or chunked response
// body. f.Kind must be framer.SSE; f.SSEChunked selects the chunked reader.
func newSSEAdapter(r *connReader, f framer.Framing, lim framer.Limits, mutate bool) (*sseAdapter, error) {
	if f.Kind != framer.SSE {
		return nil, fmt.Errorf("%w: SSE adapter requires kind SSE", framer.ErrFraming)
	}
	split, err := framer.NewSplitter(lim.MaxUnit)
	if err != nil {
		return nil, err
	}
	a := &sseAdapter{src: r, left: f.Length, split: split, mutate: mutate}
	if f.SSEChunked {
		// SSE has only a per-event bound, not a cumulative body limit.
		dec, err := framer.NewChunked(r, framer.Limits{MaxBody: maxBodyUnlimited})
		if err != nil {
			return nil, err
		}
		a.dec = dec
		a.left = 0
	} else if f.Length < 0 {
		return nil, fmt.Errorf("%w: negative SSE body length", framer.ErrFraming)
	}
	return a, nil
}

// maxBodyUnlimited lets the chunked decoder accept a stream of any length when
// the caller has a per-event bound instead of a message bound.
const maxBodyUnlimited = int64(^uint64(0) >> 1)

// Next returns the next complete event, then the remaining wire bytes after the
// body ends. dst is the read buffer for the underlying framing.
func (a *sseAdapter) Next(dst []byte) (Unit, error) {
	if a.pending != nil {
		err := a.pending
		a.pending = nil
		return Unit{}, err
	}
	for {
		if unit, ok, err := a.takeEvent(); err != nil {
			return Unit{}, err
		} else if ok {
			return unit, nil
		}
		if a.dec == nil && a.left == 0 {
			return a.finishOrEOF()
		}
		if a.done {
			return a.finishOrEOF()
		}
		if a.dec != nil {
			piece, err := a.dec.Next(dst)
			if err == io.EOF {
				a.done = true
				continue
			}
			if err != nil {
				return Unit{}, err
			}
			if err := a.split.Push(piece.Wire, piece.PayloadOff, piece.PayloadLen); err != nil {
				return Unit{}, err
			}
			continue
		}
		if len(dst) == 0 {
			return Unit{}, errEmptyBodyRead
		}
		n := len(dst)
		if int64(n) > a.left {
			n = int(a.left)
		}
		read, err := a.src.Read(dst[:n])
		if read > 0 {
			a.left -= int64(read)
			if pushErr := a.split.Push(dst[:read], 0, read); pushErr != nil {
				return Unit{}, pushErr
			}
			if err != nil && a.left > 0 {
				a.pending = fmt.Errorf("%w: incomplete SSE body: %w", framer.ErrFraming, err)
			}
			continue
		}
		if err == nil {
			continue
		}
		a.pending = fmt.Errorf("%w: incomplete SSE body: %w", framer.ErrFraming, err)
		return Unit{}, a.pending
	}
}

// takeEvent extracts one complete event. The final event of a length-delimited
// body carries Last when it consumes the last declared byte.
func (a *sseAdapter) takeEvent() (Unit, bool, error) {
	unit, ok, err := a.split.Event()
	if err != nil || !ok {
		return Unit{}, false, err
	}
	out := Unit{Wire: unit.Wire, Payload: unit.Payload, Read: len(unit.Wire), Flags: abi4.Flags(unit.Flags)}
	if a.dec == nil && a.left == 0 && a.split.Empty() {
		out.Flags |= abi4.FlagLast
	}
	a.last = out
	a.spans = a.split.EventSpans()
	return out, true, nil
}

// finishOrEOF returns the wire tail that did not form a complete event, or
// io.EOF when the body ended exactly at an event boundary.
func (a *sseAdapter) finishOrEOF() (Unit, error) {
	unit, ok, err := a.split.Finish()
	if err != nil {
		return Unit{}, err
	}
	if ok {
		out := Unit{Wire: unit.Wire, Payload: unit.Payload, Read: len(unit.Wire), Flags: abi4.Flags(unit.Flags)}
		a.last = out
		a.spans = a.split.EventSpans()
		return out, nil
	}
	return Unit{}, io.EOF
}

// Confirmed reports the whole event wire: SSE framing has no withheld tail.
func (a *sseAdapter) Confirmed() int { return len(a.last.Wire) }

// FreshMapping returns the payload-to-wire mapping of the last event. An event
// without payload bytes returns nil.
func (a *sseAdapter) FreshMapping() []framer.WireSpan { return a.spans }

// Replace copies a same-length replacement into the event wire through the
// payload mapping. A whole-body replacement is not an SSE mechanism.
func (a *sseAdapter) Replace(decision Decision) error {
	if decision.BodyReplacePresent || len(decision.BodyReplace) != 0 {
		return errBodyReplacePolicy
	}
	if !decision.MutationPresent {
		return nil
	}
	if !a.mutate {
		return errMutationPolicy
	}
	if len(decision.Mutation) != len(a.last.Payload) {
		return errMutationLength
	}
	pos := 0
	for _, sp := range a.spans {
		copy(a.last.Wire[sp.Wire:sp.Wire+sp.Len], decision.Mutation[pos:pos+sp.Len])
		pos += sp.Len
	}
	if pos != len(decision.Mutation) {
		return errors.New("proxy: SSE payload mapping does not cover the event")
	}
	return nil
}

// Close releases the chunked decoder.
func (a *sseAdapter) Close() {
	if a.dec != nil {
		a.dec.Close()
	}
}
