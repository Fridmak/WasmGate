// Package framer turns HTTP/1 message bodies into units: bounded slices of
// wire bytes carrying the First, Last and Truncated flags of ABI v4.
//
// The package makes framing decisions from an already parsed head and cuts
// already read bytes; it does not read sockets, call plugins or touch
// deadlines. A caller owns the transport, the plugin decisions and the
// lifetime of every byte in a Unit.
package framer

import (
	"errors"

	"wasmgate/internal/plugin/abi4/plan"
)

// Kind identifies the body framing of one HTTP/1 message direction.
type Kind uint8

const (
	// Identity is Content-Length framing with a known decoded length.
	Identity Kind = iota + 1
	// Chunked is Transfer-Encoding: chunked. The adapter is planned for P3.
	Chunked
	// SSE is text/event-stream event framing. The adapter is planned for P3.
	SSE
)

// Framing is the body framing decision derived from one parsed head.
type Framing struct {
	// Kind selects the body adapter. Identity is the only implemented kind.
	Kind Kind
	// Length is the declared body length in bytes. It is zero when the head
	// declares no body and is never negative or above Limits.MaxBody.
	Length int64
	// HeadReq reports that the request method was HEAD, so the response has
	// no body regardless of its Content-Length.
	HeadReq bool
}

// Unit is one bounded piece of a message body.
type Unit struct {
	// Wire holds the bytes to forward. It aliases memory owned by the caller
	// and is valid only until that memory is reused or released.
	Wire []byte
	// Payload is the decoded body inside Wire. For Identity it equals Wire.
	Payload []byte
	// Flags carries First, Last and Truncated in the ABI v4 encoding.
	Flags plan.Flags
}

// Limits bounds one body direction.
type Limits struct {
	// MaxHead is the largest accepted header block in bytes. Head processing
	// enforces it; the body adapters do not read heads.
	MaxHead int
	// MaxUnit is the largest body unit in bytes. Zero disables splitting.
	MaxUnit int
	// MaxBody is the largest declared body length in bytes.
	MaxBody int64
}

// ErrFraming reports an unsupported or invalid HTTP/1 body framing.
var ErrFraming = errors.New("proxy: unsupported or invalid HTTP/1 body framing")

// ErrTooLarge reports a declared body length above Limits.MaxBody.
var ErrTooLarge = errors.New("proxy: body exceeds max_body_bytes")

// Framer produces the body units of one message direction.
type Framer interface {
	// Next returns the next unit. It returns io.EOF after the final unit.
	// A non-EOF error means no further unit can be produced.
	Next() (Unit, error)
	// Close releases resources owned by the framer. It is safe to call twice.
	Close()
}
