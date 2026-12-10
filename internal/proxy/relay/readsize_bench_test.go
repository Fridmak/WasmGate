package relay

import (
	"context"
	"fmt"
	"io"
	"net"
	"sort"
	"testing"
	"time"
)

// readSizeHist counts successful Reads by their byte length. A relay read can
// never exceed IdleBufferSize, so an exact array covers every size without an
// allocation in the timed loop.
type readSizeHist [IdleBufferSize + 1]int

// add records one read of n bytes, clamping a value above the relay buffer.
func (h *readSizeHist) add(n int) {
	if n > IdleBufferSize {
		n = IdleBufferSize
	}
	h[n]++
}

// log prints the per-size distribution and its min/p50/p90/max summary. Sizes
// with a zero count are omitted; there are at most a handful in practice.
func (h *readSizeHist) log(b *testing.B, transferBytes int) {
	var reads int
	minSize, maxSize := -1, 0
	for size, count := range h {
		if count == 0 {
			continue
		}
		if minSize < 0 {
			minSize = size
		}
		maxSize = size
		reads += count
	}
	if reads == 0 {
		b.Log("read-size histogram: no reads")
		return
	}
	pick := func(pct int) int {
		target := reads * pct / 100
		seen := 0
		for size := minSize; size <= maxSize; size++ {
			seen += h[size]
			if seen > target {
				return size
			}
		}
		return maxSize
	}
	b.Logf("read-size histogram: %d reads, %d bytes per transfer (p50=%d p90=%d min=%d max=%d)",
		reads, transferBytes, pick(50), pick(90), minSize, maxSize)
	sizes := make([]int, 0, maxSize-minSize+1)
	for size := minSize; size <= maxSize; size++ {
		if h[size] != 0 {
			sizes = append(sizes, size)
		}
	}
	sort.Ints(sizes)
	for _, size := range sizes {
		b.Logf("  size=%6d count=%6d share=%5.1f%%", size, h[size], 100*float64(h[size])/float64(reads))
	}
}

// countingConn wraps a connection and records the size of every successful
// Read. It is the A5 instrumentation: the relay's reads are counted on the
// proxy side of a real loopback TCP pair, and the production path is untouched.
type countingConn struct {
	net.Conn
	hist *readSizeHist
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.hist.add(n)
	}
	return n, err
}

// discardConn is the relay destination for the read-size benchmark. Only Write
// is reached: the benchmark calls copyInspected directly, not the full Join.
type discardConn struct{}

func (discardConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (discardConn) Write(p []byte) (int, error)      { return len(p), nil }
func (discardConn) Close() error                     { return nil }
func (discardConn) LocalAddr() net.Addr              { return discardAddr{} }
func (discardConn) RemoteAddr() net.Addr             { return discardAddr{} }
func (discardConn) SetDeadline(time.Time) error      { return nil }
func (discardConn) SetReadDeadline(time.Time) error  { return nil }
func (discardConn) SetWriteDeadline(time.Time) error { return nil }

type discardAddr struct{}

func (discardAddr) Network() string { return "discard" }
func (discardAddr) String() string  { return "discard" }

// BenchmarkReadSizes records the read-size histogram that sizes the stream
// event and therefore the P0 budget default (measurement protocol, A5).
//
// Each sub-benchmark relays one buffer of total bytes over a loopback TCP pair
// at a fixed client write size and counts the Reads of the relay's own source
// connection through copyInspected. The inspector allows immediately, so this
// is the size distribution with no guest time in the loop: a real guest delays
// the next read and can only make reads larger, never smaller. Run it with -v
// to see the histogram. The ns/op row covers one whole transfer including the
// loopback setup, so it is a probe, not a throughput row; no bytes or
// allocations are reported.
func BenchmarkReadSizes(b *testing.B) {
	const total = 1 << 20
	for _, writeSize := range []int{4 << 10, 64 << 10} {
		b.Run(fmt.Sprintf("write=%d", writeSize), func(b *testing.B) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				b.Fatalf("listen: %v", err)
			}
			defer ln.Close()

			var hist readSizeHist
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				relayReadSizes(b, ln, writeSize, total, &hist)
			}
			b.StopTimer()
			hist.log(b, total)
		})
	}
}

// relayReadSizes performs one loopback transfer of total bytes and records the
// relay read sizes. It fails the benchmark on any short or failed transfer, so
// a broken run cannot be reported as a valid measurement.
func relayReadSizes(b *testing.B, ln net.Listener, writeSize, total int, hist *readSizeHist) {
	b.Helper()
	peer, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		b.Fatalf("dial: %v", err)
	}
	src, err := ln.Accept()
	if err != nil {
		_ = peer.Close()
		b.Fatalf("accept: %v", err)
	}
	defer src.Close()
	defer peer.Close()

	writeErr := make(chan error, 1)
	go func() {
		chunk := make([]byte, writeSize)
		for left := total; left > 0; {
			n := min(len(chunk), left)
			if _, err := peer.Write(chunk[:n]); err != nil {
				writeErr <- err
				return
			}
			left -= n
		}
		writeErr <- peer.Close()
	}()

	_ = src.SetReadDeadline(time.Now().Add(30 * time.Second))
	counted := &countingConn{Conn: src, hist: hist}
	got, err := copyInspected(context.Background(), discardConn{}, counted, 0, allowInspect, nil, 1, 0)
	if err != nil {
		b.Fatalf("relay: %v", err)
	}
	if got != int64(total) {
		b.Fatalf("relayed %d bytes, want %d", got, total)
	}
	if err := <-writeErr; err != nil {
		b.Fatalf("write: %v", err)
	}
}

// allowInspect is the pass-through inspector: read sizes are the measured
// value, not the guest cost.
func allowInspect(context.Context, uint64, int32, []byte) (int32, error) { return 0, nil }
