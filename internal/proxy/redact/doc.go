// Package redact applies length-preserving masking to wire buffers.
//
// It implements the kernel side of secret masking (capability C1): a guest
// names fresh payload ranges to hide, and the package overwrites the wire
// bytes that carry them with MaskByte. Nothing outside those ranges is
// written, and the wire length never changes.
package redact
