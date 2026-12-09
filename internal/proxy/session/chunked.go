package session

import (
	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
)

// chunkedAdapter produces inspected units from a Transfer-Encoding: chunked
// body. The decoder forwards the original wire bytes and exposes the decoded
// payload as a sub-slice of them, so a same-length replacement never rewrites a
// chunk size line (I3.1).
type chunkedAdapter struct {
	dec     *framer.ChunkedDecoder
	mutate  bool
	last    framer.Piece
	mapping [1]framer.WireSpan
	pending error
}

// newChunkedAdapter binds the chunked decoder to one direction. mutate enables
// same-length replacement of the decoded payload.
func newChunkedAdapter(r *connReader, lim framer.Limits, mutate bool) (*chunkedAdapter, error) {
	dec, err := framer.NewChunked(r, lim)
	if err != nil {
		return nil, err
	}
	return &chunkedAdapter{dec: dec, mutate: mutate}, nil
}

// Next returns the next wire piece with its decoded payload.
func (a *chunkedAdapter) Next(dst []byte) (Unit, error) {
	if a.pending != nil {
		err := a.pending
		a.pending = nil
		return Unit{}, err
	}
	piece, err := a.dec.Next(dst)
	if err != nil {
		return Unit{}, err
	}
	a.last = piece
	return Unit{Wire: piece.Wire, Payload: piece.Payload(), Read: len(piece.Wire), Flags: abi4.Flags(piece.Flags)}, nil
}

// Confirmed reports the whole piece: chunked framing has no withheld tail.
func (a *chunkedAdapter) Confirmed() int { return len(a.last.Wire) }

// FreshMapping maps the decoded payload inside the last wire piece. The wire
// run starts after the chunk-size line, so masking never touches framing bytes.
func (a *chunkedAdapter) FreshMapping() []framer.WireSpan {
	if a.last.PayloadLen == 0 {
		return nil
	}
	a.mapping[0] = framer.WireSpan{Wire: a.last.PayloadOff, Payload: 0, Len: a.last.PayloadLen}
	return a.mapping[:1]
}

// PayloadOffset reports where the last payload starts inside the last wire
// piece. It exists for the mapping property test.
func (a *chunkedAdapter) PayloadOffset() int { return a.last.PayloadOff }

// Replace copies a same-length replacement over the decoded payload in place.
func (a *chunkedAdapter) Replace(decision Decision) error {
	if decision.BodyReplacePresent || len(decision.BodyReplace) != 0 {
		return errBodyReplacePolicy
	}
	if !decision.MutationPresent {
		return nil
	}
	if !a.mutate {
		return errMutationPolicy
	}
	payload := a.last.Payload()
	if len(decision.Mutation) != len(payload) {
		return errMutationLength
	}
	copy(payload, decision.Mutation)
	return nil
}

// Close releases the decoder.
func (a *chunkedAdapter) Close() { a.dec.Close() }
