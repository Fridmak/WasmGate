package engine

import (
	"context"
	"fmt"
)

// PreDialMeta carries optional metadata attached to the first, pre-dial event
// of a connection. Payload holds host-owned bytes appended after the event
// block; Conn offsets must be relative to the extended block, which is what
// connInfoPayload returns. Post-dial events never carry this metadata.
type PreDialMeta struct {
	Conn     *ConnInfo
	Counters *Counters
	Payload  []byte
}

// Block returns the event block with Payload appended. Without a payload it
// returns block itself and allocates nothing; otherwise it returns a fresh
// slice so the caller's buffer is never mutated or aliased.
func (m PreDialMeta) Block(block []byte) []byte {
	if len(m.Payload) == 0 {
		return block
	}
	out := make([]byte, 0, len(block)+len(m.Payload))
	out = append(out, block...)
	return append(out, m.Payload...)
}

// OnRequestHeaders is the typed request-header entry point. It validates and
// indexes the complete request head before dispatching the event.
// The header index is pooled and bounded by Options.HeaderIndexCap;
// SplitHeaders rejects overlong or malformed requests instead of silently
// truncating the index.
func (e *Engine) OnRequestHeaders(ctx context.Context, connID uint64, block []byte) (Verdict, error) {
	return e.OnRequestHeadersMeta(ctx, connID, block, PreDialMeta{})
}

// IndexRequestHead builds the request-head event for block. It is the single
// definition of how a head becomes an event, shared by the engine adapter and
// by any decorator that has to dispatch through its own gate. index must have
// room for the head's fields; the returned Event borrows it.
func IndexRequestHead(block []byte, meta PreDialMeta, index []Ent) (Event, error) {
	n, start, err := SplitHeaders(block, index)
	if err != nil {
		return Event{}, err
	}
	return Event{
		Block: meta.Block(block), Index: index[:n], Start: &start,
		Conn: meta.Conn, Counters: meta.Counters,
	}, nil
}

// OnRequestHeadersMeta is OnRequestHeaders with pre-dial metadata. The head is
// still indexed without the metadata payload so the trailing SNI and ALPN
// bytes cannot be mistaken for a body; the event block carries the extended
// blob described by PreDialMeta.Conn.
func (e *Engine) OnRequestHeadersMeta(ctx context.Context, connID uint64, block []byte, meta PreDialMeta) (Verdict, error) {
	if e == nil {
		return VerdictAllow, nil
	}
	buf, _ := e.idxPool.Get().(*[]Ent)
	if buf == nil {
		b := make([]Ent, e.headerCap)
		buf = &b
	}
	defer e.idxPool.Put(buf)
	ev, err := IndexRequestHead(block, meta, *buf)
	if err != nil {
		return VerdictDeny, err
	}
	return e.OnEvent(ctx, connID, PhaseRequestHeaders, FlagFirst|FlagLast, ev)
}

// OnOpaqueFirst is the pre-dial opaque first client-to-server chunk entry point.
func (e *Engine) OnOpaqueFirst(ctx context.Context, connID uint64, chunk []byte) (Verdict, error) {
	return e.OnOpaqueFirstMeta(ctx, connID, chunk, PreDialMeta{})
}

// OnOpaqueFirstMeta is OnOpaqueFirst with pre-dial metadata.
func (e *Engine) OnOpaqueFirstMeta(ctx context.Context, connID uint64, chunk []byte, meta PreDialMeta) (Verdict, error) {
	return e.OnEvent(ctx, connID, PhaseOpaqueStream, FlagFirst|FlagClientToServer, Event{
		Block: meta.Block(chunk), Conn: meta.Conn, Counters: meta.Counters,
	})
}

// OnOpaqueChunk is the direction-aware opaque entry point. dir 0 is
// client-to-server, dir 1 is server-to-client. The direction is encoded into
// Flags; an event carrying both directions is rejected. It is post-dial and
// therefore never carries connection metadata.
func (e *Engine) OnOpaqueChunk(ctx context.Context, connID uint64, dir int32, flags Flags, chunk []byte) (Verdict, error) {
	switch dir {
	case 0:
		flags |= FlagClientToServer
	case 1:
		flags |= FlagServerToClient
	default:
		return VerdictDeny, fmt.Errorf("abi4: invalid opaque direction %d", dir)
	}
	return e.OnEvent(ctx, connID, PhaseOpaqueStream, flags, Event{Block: chunk})
}

// OnStream is the post-dial client-to-server opaque chunk entry point. Use
// OnOpaqueChunk when the host needs direction-aware stream inspection.
func (e *Engine) OnStream(ctx context.Context, connID uint64, chunk []byte) (Verdict, error) {
	return e.OnOpaqueChunk(ctx, connID, 0, 0, chunk)
}
