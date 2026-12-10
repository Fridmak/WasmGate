package framer

import (
	"errors"
	"fmt"

	"wasmgate/internal/plugin/abi4/plan"
)

// This file implements SSE event splitting for P3 (I3.4).
//
// The splitter consumes decoded payload pieces together with the exact wire
// bytes they came from and cuts the stream at event boundaries: an empty line
// ends an event. It never splits one event across units: an event above the
// bound is a framing error. The caller forwards the raw wire bytes unchanged.
//
// An event may span several pieces (chunk boundaries of a chunked response),
// so the decoded payload is not always one contiguous slice of the wire. A
// WireSpan records where each run of payload bytes sits in the wire buffer;
// together the spans cover every payload byte exactly once, in order.

// WireSpan maps a run of decoded payload bytes to the wire bytes that carried
// them. Wire and Payload are offsets into the event's Unit.Wire and
// Unit.Payload.
type WireSpan struct {
	// Wire is the offset of the run in the unit wire buffer.
	Wire int
	// Payload is the offset of the run in the unit payload buffer.
	Payload int
	// Len is the run length in bytes.
	Len int
}

// Splitter assembles text/event-stream events from decoded payload pieces.
//
// A Splitter is not safe for concurrent use. Push copies the pieces, so their
// buffers may be reused after the call. A Unit returned by Event aliases the
// splitter buffers until the next Push, Event or Finish call.
type Splitter struct {
	max   int
	wire  []byte
	pay   []byte
	spans []WireSpan
	// lineStart and scan are payload offsets of the current line start and of
	// the next byte to examine.
	lineStart int
	scan      int
	first     bool
	ready     bool
	eventEnd  int
	// taken marks an event returned by Event whose bytes must be compacted
	// before the buffers are reused.
	taken      bool
	takenWire  int
	takenPay   int
	eventSpans []WireSpan
}

// NewSplitter creates an event splitter whose complete event, including the
// terminating empty line, may not exceed maxUnit bytes. A non-positive bound is
// rejected: an unbounded event would defeat the unit contract.
func NewSplitter(maxUnit int) (*Splitter, error) {
	if maxUnit <= 0 {
		return nil, errors.New("framer: SSE event bound must be positive")
	}
	return &Splitter{max: maxUnit, first: true}, nil
}

// Push appends one decoded piece. wire is the raw bytes read from the peer,
// payOff and payLen select the decoded payload inside wire. A complete event
// may be retrieved with Event.
func (s *Splitter) Push(wire []byte, payOff, payLen int) error {
	if payOff < 0 || payLen < 0 || payOff+payLen > len(wire) {
		return errors.New("framer: SSE payload view is outside the wire buffer")
	}
	s.compact()
	wireBase := len(s.wire)
	payBase := len(s.pay)
	s.wire = append(s.wire, wire...)
	s.pay = append(s.pay, wire[payOff:payOff+payLen]...)
	if payLen > 0 {
		s.spans = append(s.spans, WireSpan{Wire: wireBase + payOff, Payload: payBase, Len: payLen})
	}
	return s.scanEvent()
}

// Event returns the next complete event, or false when no empty line has been
// seen yet. The returned payload ends with the event's terminating empty line.
func (s *Splitter) Event() (Unit, bool, error) {
	if s.taken {
		s.compact()
	}
	if err := s.scanEvent(); err != nil {
		return Unit{}, false, err
	}
	if !s.ready {
		return Unit{}, false, nil
	}
	end := s.eventEnd
	wireEnd, err := s.wireOffset(end)
	if err != nil {
		return Unit{}, false, err
	}
	flags := plan.Flags(0)
	if s.first {
		flags |= plan.FlagFirst
		s.first = false
	}
	unit := Unit{Wire: s.wire[:wireEnd], Payload: s.pay[:end], Flags: flags}
	s.eventSpans = clipSpans(s.spans, end)
	s.taken, s.takenWire, s.takenPay = true, wireEnd, end
	s.ready = false
	return unit, true, nil
}

// Finish returns the remaining wire bytes once the underlying body ended.
// Bytes that do not form a complete event are forwarded without a payload:
// the SSE contract discards an incomplete trailing event, but the proxy must
// still relay its bytes. A trailing bare CR that closes an empty line is a
// complete event even though the scanner cannot know it is final before EOF.
// Finish returns false when nothing remains.
func (s *Splitter) Finish() (Unit, bool, error) {
	if s.taken {
		s.compact()
	}
	if !s.ready && len(s.pay) > 0 && s.pay[len(s.pay)-1] == '\r' && s.lineStart == len(s.pay)-1 {
		if len(s.pay) > s.max {
			return Unit{}, false, fmt.Errorf("%w: SSE event exceeds the unit bound", ErrFraming)
		}
		s.ready, s.eventEnd = true, len(s.pay)
	}
	if s.ready {
		return s.Event()
	}
	if len(s.wire) == 0 {
		return Unit{}, false, nil
	}
	flags := plan.FlagLast
	if s.first {
		flags |= plan.FlagFirst
		s.first = false
	}
	unit := Unit{Wire: s.wire, Flags: flags}
	s.wire, s.pay, s.spans = nil, nil, nil
	s.lineStart, s.scan, s.ready, s.eventEnd = 0, 0, false, 0
	s.eventSpans = nil
	return unit, true, nil
}

// Empty reports whether the event returned by the last Event call consumed all
// buffered bytes. It is used to mark the final event of a length-delimited SSE
// body with Last without waiting for a byte that does not exist.
func (s *Splitter) Empty() bool {
	return s.taken && s.takenWire == len(s.wire) && s.takenPay == len(s.pay)
}

// EventSpans returns the payload-to-wire mapping of the last event. The spans
// cover Event().Payload exactly once and stay valid until the next call.
func (s *Splitter) EventSpans() []WireSpan {
	return s.eventSpans
}

// compact drops the event returned by the last Event call and shifts the
// remaining bytes and spans to the front of the buffers.
func (s *Splitter) compact() {
	if !s.taken {
		return
	}
	wireRest := copy(s.wire, s.wire[s.takenWire:])
	s.wire = s.wire[:wireRest]
	payRest := copy(s.pay, s.pay[s.takenPay:])
	s.pay = s.pay[:payRest]
	kept := s.spans[:0]
	for _, sp := range s.spans {
		if sp.Payload+sp.Len <= s.takenPay {
			continue
		}
		next := sp
		next.Wire -= s.takenWire
		next.Payload -= s.takenPay
		if next.Payload < 0 {
			next.Wire -= next.Payload
			next.Len += next.Payload
			next.Payload = 0
		}
		kept = append(kept, next)
	}
	s.spans = kept
	s.lineStart, s.scan = 0, 0
	s.ready, s.eventEnd = false, 0
	s.taken = false
	s.takenWire, s.takenPay = 0, 0
}

// scanEvent advances the line scanner. A complete event is recorded in ready
// and eventEnd; an event above the bound is a framing error.
func (s *Splitter) scanEvent() error {
	if s.ready {
		return nil
	}
	for s.scan < len(s.pay) {
		i := s.scan
		switch s.pay[i] {
		case '\r', '\n':
			term := 1
			if s.pay[i] == '\r' && i+1 == len(s.pay) {
				// A trailing CR may be half of a CRLF: wait for the next byte.
				return nil
			}
			if s.pay[i] == '\r' && s.pay[i+1] == '\n' {
				term = 2
			}
			if i == s.lineStart {
				end := i + term
				if end > s.max {
					return fmt.Errorf("%w: SSE event exceeds the unit bound", ErrFraming)
				}
				s.ready, s.eventEnd = true, end
				return nil
			}
			s.lineStart = i + term
			s.scan = s.lineStart
		default:
			for i < len(s.pay) && s.pay[i] != '\r' && s.pay[i] != '\n' {
				i++
			}
			s.scan = i
		}
	}
	if len(s.pay) > s.max && !s.ready {
		return fmt.Errorf("%w: SSE event exceeds the unit bound", ErrFraming)
	}
	return nil
}

// wireOffset maps a payload offset to the corresponding wire offset.
func (s *Splitter) wireOffset(pay int) (int, error) {
	if pay == 0 {
		return 0, nil
	}
	for _, sp := range s.spans {
		if pay > sp.Payload && pay <= sp.Payload+sp.Len {
			return sp.Wire + (pay - sp.Payload), nil
		}
	}
	return 0, errors.New("framer: SSE payload offset has no wire mapping")
}

// clipSpans returns the spans of one event, clipped to end payload bytes.
func clipSpans(spans []WireSpan, end int) []WireSpan {
	var out []WireSpan
	for _, sp := range spans {
		if sp.Payload >= end {
			break
		}
		next := sp
		if next.Payload+next.Len > end {
			next.Len = end - next.Payload
		}
		out = append(out, next)
	}
	return out
}
