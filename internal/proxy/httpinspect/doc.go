// Package httpinspect reads one bounded HTTP/1 request head from a peeked
// connection before the upstream dial. Framing, body inspection and plugin
// dispatch now live in the framer and session packages.
package httpinspect
