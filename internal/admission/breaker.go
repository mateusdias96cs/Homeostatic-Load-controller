package admission

import (
	"sync"
	"time"
)

// breaker is the circuit breaker with a refractory period — the vagal brake on
// the positive feedback loop.
//
// It tracks the backend error/timeout rate over a sliding window. When the
// rate crosses a threshold it opens: the proxy then fails fast without calling
// the backend, giving the backend time to recover and breaking the retry loop.
// After a refractory period it moves to half-open and lets a few probe
// requests through; if they succeed it closes, otherwise it reopens.
type breaker struct {
	mu sync.Mutex

	window     time.Duration
	threshold  float64 // failure ratio that trips the breaker
	minSamples int     // do not trip on tiny samples
	refractory time.Duration
	maxProbes  int

	state     BreakerState
	openedAt  time.Time
	probes    int // probes currently allowed/in flight in half-open
	probeOK   int
	probeDone int

	events []event // sliding window of recent outcomes
}

type event struct {
	at     time.Time
	failed bool
}

func newBreaker(window, refractory time.Duration, threshold float64, minSamples, maxProbes int) *breaker {
	return &breaker{
		window:     window,
		threshold:  threshold,
		minSamples: minSamples,
		refractory: refractory,
		maxProbes:  maxProbes,
		state:      Closed,
	}
}

// allow reports whether a request may proceed. probe is true when the request
// is a half-open trial that must be reported back via record.
func (b *breaker) allow(now time.Time) (ok bool, probe bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	switch b.state {
	case Open:
		if now.Sub(b.openedAt) >= b.refractory {
			b.toHalfOpen()
		} else {
			return false, false
		}
		fallthrough
	case HalfOpen:
		if b.probes < b.maxProbes {
			b.probes++
			return true, true
		}
		return false, false
	default: // Closed
		return true, false
	}
}

// record feeds an outcome back into the breaker.
func (b *breaker) record(now time.Time, failed, probe bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if probe && b.state == HalfOpen {
		b.probeDone++
		if !failed {
			b.probeOK++
		}
		// Decide once all the probes have reported.
		if b.probeDone >= b.maxProbes {
			if b.probeOK == b.probeDone {
				b.close()
			} else {
				b.open(now)
			}
		}
		return
	}

	b.events = append(b.events, event{at: now, failed: failed})
	b.trim(now)

	if b.state != Closed {
		return
	}
	total := len(b.events)
	if total < b.minSamples {
		return
	}
	failures := 0
	for _, e := range b.events {
		if e.failed {
			failures++
		}
	}
	if float64(failures)/float64(total) >= b.threshold {
		b.open(now)
	}
}

func (b *breaker) trim(now time.Time) {
	cutoff := now.Add(-b.window)
	i := 0
	for i < len(b.events) && b.events[i].at.Before(cutoff) {
		i++
	}
	if i > 0 {
		b.events = b.events[i:]
	}
}

func (b *breaker) open(now time.Time) {
	b.state = Open
	b.openedAt = now
	b.probes, b.probeOK, b.probeDone = 0, 0, 0
}

func (b *breaker) toHalfOpen() {
	b.state = HalfOpen
	b.probes, b.probeOK, b.probeDone = 0, 0, 0
}

func (b *breaker) close() {
	b.state = Closed
	b.events = nil
	b.probes, b.probeOK, b.probeDone = 0, 0, 0
}

func (b *breaker) currentState(now time.Time) BreakerState {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == Open && now.Sub(b.openedAt) >= b.refractory {
		b.toHalfOpen()
	}
	return b.state
}
