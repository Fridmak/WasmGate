package session

import (
	"context"
	"fmt"
	"io"
	"testing"

	abi4 "wasmgate/internal/plugin/abi4/engine"
	"wasmgate/internal/proxy/framer"
	"wasmgate/internal/proxy/relay"
)

// BenchmarkFramedHoldback measures the per-byte framed relay cost of the
// holdback tail: 4 KiB and 64 KiB identity bodies read in 2 KiB units, with
// holdback_bytes 0 and 32. The engine accepts every event without recording
// and the destination discards bytes, so the loop touches no guest, socket or
// file. This is only the A50 harness; the numbers that matter, including the
// tail latency, are collected on the stand.
func BenchmarkFramedHoldback(b *testing.B) {
	const unitSize = 2048
	for _, size := range []int{4 * 1024, 64 * 1024} {
		body := make([]byte, size)
		// The last Read serves whatever remains after the listed steps: for
		// these exact multiples of unitSize there is no remainder.
		steps := make([]int, size/unitSize)
		for i := range steps {
			steps[i] = unitSize
		}
		for _, hold := range []int{0, 32} {
			b.Run(fmt.Sprintf("size=%dKiB/hold=%d", size/1024, hold), func(b *testing.B) {
				o := Options{
					HeadPolicy: HeadEach,
					Body:       BodyRequest,
					Mutation:   MutationNone,
					Holdback:   hold,
				}
				defaults(&o)
				sess, err := New(context.Background(),
					zeroEngine{plan: abi4.InspectRequestHeaders | abi4.InspectRequestBody}, o, 1, nil)
				if err != nil {
					b.Fatal(err)
				}
				defer func() { _ = sess.Close() }()
				ctx := context.Background()
				framing := framer.Framing{Kind: framer.Identity, Length: int64(len(body))}
				buf := make([]byte, relay.IdleBufferSize)
				touch := func() {}
				var total int64
				b.ReportAllocs()
				b.SetBytes(int64(len(body)))
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					// The session carries only policy; the tail lives in the
					// adapter, which relayBody creates per call. The request head
					// is already on the wire in the framed path.
					rd := newConnReader(&chunkReader{data: body, steps: steps}, nil, nil)
					total = 0
					err := sess.relayBody(ctx, dirRequest, nil, nil, true, rd, framing, io.Discard, buf, &total, touch)
					if err != nil {
						b.Fatal(err)
					}
					if total != int64(len(body)) {
						b.Fatalf("forwarded %d bytes, want %d", total, len(body))
					}
				}
			})
		}
	}
}
