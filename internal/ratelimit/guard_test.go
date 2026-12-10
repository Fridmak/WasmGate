package ratelimit

import (
	"net"
	"testing"
)

func BenchmarkGuardAcquireRelease(b *testing.B) {
	g := NewGuard(1<<30, 1<<30, 64, 56)
	ip := net.ParseIP("192.0.2.1")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if !g.Acquire(ip) {
			b.Fatal("limit reached")
		}
		g.Release(ip)
	}
}

func TestGuardConcurrentSnapshot(t *testing.T) {
	g := NewGuard(2, 4, 0, 0)
	ip := net.ParseIP("192.0.2.1")
	if got := g.Concurrent(ip); got != 0 {
		t.Fatalf("initial Concurrent = %d, want 0", got)
	}
	if !g.Acquire(ip) {
		t.Fatal("first Acquire refused")
	}
	if got := g.Concurrent(ip); got != 1 {
		t.Fatalf("Concurrent = %d, want 1", got)
	}
	g.Release(ip)
	if got := g.Concurrent(ip); got != 0 {
		t.Fatalf("Concurrent after Release = %d, want 0", got)
	}
	if got := g.Concurrent(net.ParseIP("192.0.2.2")); got != 0 {
		t.Fatalf("Concurrent for an unknown ip = %d, want 0", got)
	}
}

func TestGuardSubnetConcurrent(t *testing.T) {
	g := NewGuard(0, 10, 0, 0)
	first := net.ParseIP("192.0.2.1")
	second := net.ParseIP("192.0.2.2")
	if !g.Acquire(first) || !g.Acquire(second) {
		t.Fatal("subnet Acquire refused")
	}
	defer g.Release(first)
	defer g.Release(second)
	if got := g.SubnetConcurrent(first); got != 2 {
		t.Fatalf("SubnetConcurrent = %d, want 2", got)
	}
	if got := g.Concurrent(first); got != 0 {
		t.Fatalf("Concurrent with the host limit disabled = %d, want 0", got)
	}
	if got := g.SubnetConcurrent(net.ParseIP("198.51.100.1")); got != 0 {
		t.Fatalf("SubnetConcurrent for another subnet = %d, want 0", got)
	}
}
