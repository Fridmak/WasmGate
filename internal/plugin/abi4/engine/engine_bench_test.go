package engine

import (
	"context"
	"testing"
)

func benchmarkEvent() Event {
	block := []byte("GET /v1/items?q=1 HTTP/1.1\r\nHost: example.test\r\nUser-Agent: bench\r\nAccept: */*\r\nX-Test: one\r\n\r\n")
	idx := make([]Ent, 16)
	n, start, err := SplitHeaders(block, idx)
	if err != nil {
		panic(err)
	}
	return Event{Block: block, Index: idx[:n], Start: &start}
}

func BenchmarkSplitHeaders(b *testing.B) {
	ev := benchmarkEvent()
	idx := make([]Ent, 128)
	b.ReportAllocs()
	b.SetBytes(int64(len(ev.Block)))
	for i := 0; i < b.N; i++ {
		if _, _, err := SplitHeaders(ev.Block, idx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWriteEnvelope(b *testing.B) {
	ev := benchmarkEvent()
	dst := make([]byte, DefaultInCap)
	b.ReportAllocs()
	b.SetBytes(int64(len(ev.Block)))
	for i := 0; i < b.N; i++ {
		if _, err := Write(dst, ev); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkOnEventNoop measures the per-event kernel cost of one opaque chunk
// through a noop guest: envelope write, call, verdict validation. The chunk is
// 32 KiB, the relay read buffer size, and the IN window is DefaultInCap so the
// envelope of a full chunk fits. Compare the result with the stream-path cost
// in proxy BenchmarkHeadersBody to get the share of per-event overhead
// (measurement protocol, P0 A2 and A4).
func BenchmarkOnEventNoop(b *testing.B) {
	ctx := context.Background()
	caps := uint64(CapBlob | CapOpaque)
	e, err := New(ctx, module([]byte{0x00, 0x42, 0x00, 0x0b}, 0x0400, caps, 4096, 49152),
		Options{Plan: InspectOpaqueStream, InCap: DefaultInCap, OutCap: 1024})
	if err != nil {
		b.Fatal(err)
	}
	defer e.Close(ctx)
	chunk := make([]byte, 32<<10)
	b.ReportAllocs()
	b.SetBytes(int64(len(chunk)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if v, err := e.OnOpaqueChunk(ctx, 1, 0, 0, chunk); err != nil || v != VerdictAllow {
			b.Fatalf("event = (%v, %v)", v, err)
		}
	}
}

func BenchmarkOnRequestHeaders(b *testing.B) {
	ctx := context.Background()
	e, err := New(ctx, allowModule(), Options{Plan: InspectRequestHeaders, InCap: 4096, OutCap: 1024})
	if err != nil {
		b.Fatal(err)
	}
	defer e.Close(ctx)
	ev := benchmarkEvent()
	b.ReportAllocs()
	b.SetBytes(int64(len(ev.Block)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if v, err := e.OnRequestHeaders(ctx, uint64(i), ev.Block); err != nil || v != VerdictAllow {
			b.Fatalf("event = (%v, %v)", v, err)
		}
	}
}
