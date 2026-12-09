// Package redact applies kernel-side redaction effects to wire buffers and
// HTTP/1 heads.
//
// It implements the kernel side of secret masking (capability C1): a guest
// names fresh payload ranges to hide, and the package overwrites the wire
// bytes that carry them with MaskByte. It also implements header ops
// (capability C2): a guest names header index entries to mask or drop, and the
// package rebuilds the head and re-parses the result. Header masking preserves
// the head length; a drop removes the whole header line.
package redact
