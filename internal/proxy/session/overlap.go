package session

import abi4 "wasmgate/internal/plugin/abi4/engine"

// overlapState keeps the last configured number of fresh body bytes of one
// direction. It is a fixed array so a connection never allocates for overlap;
// the configured limit may be lower than the ABI maximum.
//
// The buffer slides over the whole direction stream, not over one unit: after
// a unit that is larger than the limit only its tail survives, and the next
// unit appends to that tail. That is what lets a three-way split be reassembled
// when the overlap is large enough.
type overlapState struct {
	buf   [abi4.MaxOverlap]byte
	n     int
	limit int
}

// reset drops the retained bytes at a message boundary.
func (o *overlapState) reset() { o.n = 0 }

// bytes returns the retained prefix. It is valid until the next push.
func (o *overlapState) bytes() []byte { return o.buf[:o.n] }

// push appends fresh bytes and keeps only the last limit bytes. A non-positive
// limit disables retention.
func (o *overlapState) push(fresh []byte) {
	if o.limit <= 0 || len(fresh) == 0 {
		return
	}
	if len(fresh) >= o.limit {
		copy(o.buf[:o.limit], fresh[len(fresh)-o.limit:])
		o.n = o.limit
		return
	}
	drop := o.n + len(fresh) - o.limit
	if drop > 0 {
		copy(o.buf[:], o.buf[drop:o.n])
		o.n -= drop
	}
	copy(o.buf[o.n:o.limit], fresh)
	o.n += len(fresh)
}

// resetOverlap clears both direction buffers at the end of a session so a
// reused Session object cannot expose bytes from a previous connection.
func (s *Session) resetOverlap() {
	for i := range s.overlap {
		s.overlap[i].reset()
	}
}
