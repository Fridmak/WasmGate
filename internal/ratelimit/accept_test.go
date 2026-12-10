package ratelimit

import (
	"testing"
	"time"
)

// TestAcceptBucketArithmetic covers acceptance A8 with an injected clock: at
// one instant exactly burst admissions are available, and after an elapsed
// interval exactly rate*elapsed more.
func TestAcceptBucketArithmetic(t *testing.T) {
	a := NewAccept(10, 5)
	now := time.Unix(1000, 0)

	for i := 0; i < 5; i++ {
		if !a.Allow(now) {
			t.Fatalf("admission %d denied inside the burst", i+1)
		}
	}
	if a.Allow(now) {
		t.Fatal("admission accepted after the burst was spent")
	}

	now = now.Add(100 * time.Millisecond)
	if !a.Allow(now) {
		t.Fatal("refilled token was not admitted")
	}
	if a.Allow(now) {
		t.Fatal("more than rate*elapsed was admitted")
	}

	now = now.Add(time.Second)
	for i := 0; i < 5; i++ {
		if !a.Allow(now) {
			t.Fatalf("admission %d denied after a one-second refill", i+1)
		}
	}
	if a.Allow(now) {
		t.Fatal("bucket exceeded the burst capacity after a one-second refill")
	}

	now = now.Add(time.Hour)
	for i := 0; i < 5; i++ {
		if !a.Allow(now) {
			t.Fatalf("admission %d denied after a long idle interval", i+1)
		}
	}
	if a.Allow(now) {
		t.Fatal("bucket exceeded the burst capacity after a long idle interval")
	}
}

func TestAcceptDisabledAndUpdate(t *testing.T) {
	a := NewAccept(0, 0)
	now := time.Unix(1000, 0)
	for i := 0; i < 100; i++ {
		if !a.Allow(now) {
			t.Fatal("disabled limiter denied")
		}
	}

	// Update is in place: the same pointer sees the new rate.
	a.Update(10, 2)
	if !a.Allow(now) {
		t.Fatal("updated limiter denied its first burst token")
	}
	if !a.Allow(now) {
		t.Fatal("updated limiter denied its second burst token")
	}
	if a.Allow(now) {
		t.Fatal("updated limiter admitted past its burst")
	}

	now = now.Add(50 * time.Millisecond) // 10/s * 50ms = 0.5 token
	if a.Allow(now) {
		t.Fatal("fractional refill was admitted")
	}
	now = now.Add(50 * time.Millisecond)
	if !a.Allow(now) {
		t.Fatal("whole refilled token was not admitted")
	}

	a.Update(0, 0)
	if !a.Allow(now) {
		t.Fatal("limiter stayed active after being disabled")
	}
}

func TestAcceptClampsToNewBurst(t *testing.T) {
	a := NewAccept(100, 10)
	now := time.Unix(1000, 0)
	for i := 0; i < 7; i++ {
		if !a.Allow(now) {
			t.Fatal("initial burst denied")
		}
	}
	a.Update(100, 3) // shrink the bucket below the current balance of 3
	if !a.Allow(now) {
		t.Fatal("shrunk burst dropped its first token")
	}
	if !a.Allow(now) {
		t.Fatal("shrunk burst dropped its second token")
	}
	if !a.Allow(now) {
		t.Fatal("shrunk burst dropped its third token")
	}
	if a.Allow(now) {
		t.Fatal("shrunk burst kept more than three tokens")
	}
}

// TestAcceptUpdateRaisesBurstAdmitsAgain pins the reload contract: a higher
// burst admits on the same clock tick, even though the previous admission spent
// the last token and refill has no elapsed time to credit yet.
func TestAcceptUpdateRaisesBurstAdmitsAgain(t *testing.T) {
	a := NewAccept(1, 1)
	now := time.Unix(1000, 0)
	if !a.Allow(now) {
		t.Fatal("initial token denied")
	}
	if a.Allow(now) {
		t.Fatal("second admission admitted")
	}
	a.Update(1_000_000, 1_000_000)
	if !a.Allow(now) {
		t.Fatal("raised burst did not admit on the same tick")
	}
}

func TestAcceptNil(t *testing.T) {
	var a *Accept
	if !a.Allow(time.Now()) {
		t.Fatal("nil limiter denied")
	}
	a.Update(1, 1)
}
