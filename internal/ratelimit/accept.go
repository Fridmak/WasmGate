package ratelimit

import (
	"math"
	"sync/atomic"
	"time"
)

// tokenScale is the fixed-point unit of one admission. Keeping fractional
// tokens in nanounits lets an elapsed interval shorter than one token
// accumulate instead of being discarded on every refill.
const tokenScale = int64(time.Second)

// Accept is a lock-free token bucket for the global accept rate. Tokens are
// whole admissions: the bucket is refilled at rate tokens per second and holds
// at most burst tokens.
//
// Allow takes the current time as an argument, so tests can inject a fake
// clock. The zero value is a disabled limiter.
type Accept struct {
	rate   atomic.Int64
	burst  atomic.Int64
	tokens atomic.Int64 // fixed-point nanounits; tokenScale == one admission
	last   atomic.Int64 // UnixNano of the last refill; 0 means "not started"
}

// NewAccept returns a limiter that admits perSecond connections per second
// with back-to-back bursts of up to burst connections. A non-positive rate or
// burst disables the limiter. The bucket starts full.
func NewAccept(perSecond, burst int) *Accept {
	a := &Accept{}
	a.Update(perSecond, burst)
	return a
}

// Update changes the rate and burst in place, so callers that hold the limiter
// (the accept loop) observe the new values on the next admission. State is
// kept and clamped to the new burst; changing from disabled to enabled starts
// a full bucket, and raising the burst tops the bucket up to the new capacity
// so that a reload admits again even when the clock has not advanced since the
// previous refusal. It is called on the cold reload path.
func (a *Accept) Update(perSecond, burst int) {
	if a == nil {
		return
	}
	if perSecond < 0 {
		perSecond = 0
	}
	if burst < 0 {
		burst = 0
	}
	burstUnits := int64(burst)
	if burstUnits > math.MaxInt64/tokenScale {
		burstUnits = math.MaxInt64 / tokenScale
	}
	oldBurst := a.burst.Load()
	a.rate.Store(int64(perSecond))
	a.burst.Store(burstUnits)
	if burst == 0 || perSecond == 0 {
		a.tokens.Store(0)
		return
	}
	full := burstUnits * tokenScale
	if oldBurst == 0 || oldBurst < burstUnits {
		a.tokens.Store(full)
		return
	}
	for {
		tokens := a.tokens.Load()
		if tokens <= full {
			return
		}
		if a.tokens.CompareAndSwap(tokens, full) {
			return
		}
	}
}

// Allow reports whether one admission fits at now, consuming one token when
// it does. A disabled limiter always admits.
func (a *Accept) Allow(now time.Time) bool {
	if a == nil {
		return true
	}
	rate := a.rate.Load()
	burst := a.burst.Load()
	if rate <= 0 || burst <= 0 {
		return true
	}
	a.refill(rate, burst, now.UnixNano())
	for {
		tokens := a.tokens.Load()
		if tokens < tokenScale {
			return false
		}
		if a.tokens.CompareAndSwap(tokens, tokens-tokenScale) {
			return true
		}
	}
}

// refill credits the bucket for the elapsed interval. The CAS on last makes
// each interval belong to exactly one goroutine, so concurrent callers cannot
// credit it twice. Fractional tokens survive in the fixed-point balance.
func (a *Accept) refill(rate, burst, nowNano int64) {
	for {
		last := a.last.Load()
		if last == 0 {
			if a.last.CompareAndSwap(0, nowNano) {
				return
			}
			continue
		}
		if nowNano <= last {
			return
		}
		if !a.last.CompareAndSwap(last, nowNano) {
			continue
		}
		delta := nowNano - last
		var add int64
		if delta > math.MaxInt64/rate {
			add = burst * tokenScale
		} else {
			add = delta * rate
		}
		if add <= 0 {
			return
		}
		limit := burst * tokenScale
		for {
			tokens := a.tokens.Load()
			next := tokens + add
			if next > limit {
				next = limit
			}
			if a.tokens.CompareAndSwap(tokens, next) {
				return
			}
		}
	}
}
