package admission

import (
	"context"
	"testing"
	"time"
)

func TestPassthroughAdmitsEverything(t *testing.T) {
	c := NewPassthrough()
	defer c.Close()
	for i := 0; i < 1000; i++ {
		release, ok, reason := c.Admit(context.Background(), Low)
		if !ok || reason != ReasonNone {
			t.Fatalf("passthrough rejected request %d (reason=%q)", i, reason)
		}
		release(Outcome{})
	}
	if c.BreakerState() != Closed {
		t.Fatalf("passthrough breaker should always be closed")
	}
}

func TestHomeostaticShedsLowFirst(t *testing.T) {
	cfg := DefaultHomeostaticConfig()
	cfg.ControlInterval = time.Hour // freeze the AIMD loop for a deterministic test
	cfg.InitialLimit = 2
	cfg.HighHeadroom = 2 // high allowed up to limit*2 == 4
	c := NewHomeostatic(cfg)
	defer c.Close()

	// Fill to the limit with two in-flight low-priority requests.
	r1, ok1, _ := c.Admit(context.Background(), Low)
	r2, ok2, _ := c.Admit(context.Background(), Low)
	if !ok1 || !ok2 {
		t.Fatalf("expected first two low requests to be admitted")
	}

	// A third low request is over the limit and must be shed.
	if _, ok, reason := c.Admit(context.Background(), Low); ok || reason != ReasonLimit {
		t.Fatalf("expected low request to be shed by limit, got ok=%v reason=%q", ok, reason)
	}

	// A high-priority request still fits within the protected headroom.
	r3, ok3, _ := c.Admit(context.Background(), High)
	if !ok3 {
		t.Fatalf("expected high request to be admitted within headroom")
	}

	r1(Outcome{Latency: 0.01})
	r2(Outcome{Latency: 0.01})
	r3(Outcome{Latency: 0.01})
}

func TestBreakerOpensAndRecovers(t *testing.T) {
	now := time.Now()
	b := newBreaker(2*time.Second, 500*time.Millisecond, 0.5, 10, 3)

	// Feed enough failures to cross the threshold.
	for i := 0; i < 20; i++ {
		ok, _ := b.allow(now)
		if !ok {
			break
		}
		b.record(now, true, false)
	}
	if b.currentState(now) != Open {
		t.Fatalf("breaker should be open after a burst of failures")
	}

	// While open it fails fast.
	if ok, _ := b.allow(now); ok {
		t.Fatalf("breaker should fail fast while open")
	}

	// After the refractory period it half-opens and admits probes.
	later := now.Add(600 * time.Millisecond)
	if b.currentState(later) != HalfOpen {
		t.Fatalf("breaker should be half-open after the refractory period")
	}
	for i := 0; i < 3; i++ {
		ok, probe := b.allow(later)
		if !ok || !probe {
			t.Fatalf("expected probe %d to be allowed in half-open", i)
		}
		b.record(later, false, true) // successful probes
	}
	if b.currentState(later) != Closed {
		t.Fatalf("breaker should close after successful probes")
	}
}

func TestBreakerReopensOnFailedProbe(t *testing.T) {
	now := time.Now()
	b := newBreaker(2*time.Second, 500*time.Millisecond, 0.5, 10, 2)
	for i := 0; i < 20; i++ {
		if ok, _ := b.allow(now); ok {
			b.record(now, true, false)
		}
	}
	later := now.Add(600 * time.Millisecond)
	_ = b.currentState(later) // transition to half-open
	for i := 0; i < 2; i++ {
		if ok, probe := b.allow(later); ok && probe {
			b.record(later, true, true) // probes fail
		}
	}
	if b.currentState(later) != Open {
		t.Fatalf("breaker should reopen after a failed probe")
	}
}
