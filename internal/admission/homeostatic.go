package admission

import (
	"context"
	"math"
	"sort"
	"sync"
	"time"
)

// HomeostaticConfig holds the tunable parameters of the homeostatic path.
type HomeostaticConfig struct {
	// Baroreceptor / AIMD set-point regulation.
	LatencySetPoint time.Duration // target p99 the loop regulates toward
	MinLimit        float64       // floor for the admission limit
	MaxLimit        float64       // ceiling for the admission limit
	InitialLimit    float64       // starting admission limit
	AdditiveStep    float64       // slow additive increase per control tick
	Multiplicative  float64       // fast multiplicative decrease factor (vasoconstriction)
	ControlInterval time.Duration // how often the AIMD loop runs
	EWMAAlpha       float64       // smoothing factor for the observed p99

	// Priority shedding (circulatory shunting).
	HighHeadroom float64 // high-priority traffic is admitted up to limit*HighHeadroom

	// Circuit breaker (vagal brake).
	BreakerWindow     time.Duration
	BreakerRefractory time.Duration
	BreakerThreshold  float64
	BreakerMinSamples int
	BreakerProbes     int
}

// DefaultHomeostaticConfig returns sane defaults calibrated for the demo.
func DefaultHomeostaticConfig() HomeostaticConfig {
	return HomeostaticConfig{
		LatencySetPoint:   150 * time.Millisecond,
		MinLimit:          5,
		MaxLimit:          100,
		InitialLimit:      20,
		AdditiveStep:      2,
		Multiplicative:    0.7,
		ControlInterval:   250 * time.Millisecond,
		EWMAAlpha:         0.3,
		HighHeadroom:      1.25,
		BreakerWindow:     2 * time.Second,
		BreakerRefractory: 3 * time.Second,
		BreakerThreshold:  0.5,
		BreakerMinSamples: 20,
		BreakerProbes:     5,
	}
}

// HomeostaticController is the WITH-treatment path. It combines three
// physiology-inspired flow-control mechanisms:
//
//  1. Baroreceptor + negative feedback (set-point regulation): an AIMD loop
//     keeps observed p99 latency near a set-point.
//  2. Priority load shedding (circulatory shunting): low priority is shed
//     first so the critical path survives scarcity.
//  3. Circuit breaker with a refractory period (vagal brake): fail fast to let
//     the backend recover and break the retry loop.
type HomeostaticController struct {
	cfg HomeostaticConfig

	mu          sync.Mutex
	limit       float64
	inFlight    int
	observedP99 float64 // EWMA of the p99 latency, in seconds
	latencyRing []float64
	ringIdx     int
	ringFilled  bool

	br   *breaker
	now  func() time.Time
	quit chan struct{}
}

// NewHomeostatic builds the controller and starts its AIMD control loop.
func NewHomeostatic(cfg HomeostaticConfig) *HomeostaticController {
	c := &HomeostaticController{
		cfg:         cfg,
		limit:       cfg.InitialLimit,
		latencyRing: make([]float64, 256),
		br: newBreaker(cfg.BreakerWindow, cfg.BreakerRefractory, cfg.BreakerThreshold,
			cfg.BreakerMinSamples, cfg.BreakerProbes),
		now:  time.Now,
		quit: make(chan struct{}),
	}
	go c.controlLoop()
	return c
}

func (c *HomeostaticController) Admit(_ context.Context, p Priority) (func(Outcome), bool, RejectReason) {
	now := c.now()

	// Mechanism 3: the vagal brake fires before anything else. If the breaker
	// is open we fail fast without touching the backend.
	allowed, probe := c.br.allow(now)
	if !allowed {
		return nil, false, ReasonBreaker
	}

	// A half-open probe is a deliberate health check: it bypasses the
	// concurrency limit so its real backend outcome (and only that) decides
	// whether the breaker re-closes. Counting a limit-rejection as a probe
	// failure would keep the breaker stuck open forever.
	if !probe {
		// Mechanisms 1 + 2: compare in-flight concurrency against the AIMD
		// limit, shedding low priority first by giving high priority headroom.
		c.mu.Lock()
		limit := c.limit
		cap := limit
		if p == High {
			cap = limit * c.cfg.HighHeadroom // protect the critical path
		}
		if float64(c.inFlight) >= cap {
			c.mu.Unlock()
			return nil, false, ReasonLimit
		}
		c.inFlight++
		c.mu.Unlock()
	} else {
		c.mu.Lock()
		c.inFlight++
		c.mu.Unlock()
	}

	var once sync.Once
	release := func(o Outcome) {
		once.Do(func() {
			c.mu.Lock()
			c.inFlight--
			c.recordLatency(o.Latency)
			c.mu.Unlock()
			c.br.record(c.now(), o.Failed, probe)
		})
	}
	return release, true, ReasonNone
}

// recordLatency stores a latency sample in the ring buffer. Caller holds mu.
func (c *HomeostaticController) recordLatency(seconds float64) {
	c.latencyRing[c.ringIdx] = seconds
	c.ringIdx++
	if c.ringIdx == len(c.latencyRing) {
		c.ringIdx = 0
		c.ringFilled = true
	}
}

// controlLoop is the baroreceptor reflex. On every tick it estimates the
// observed p99, smooths it, and nudges the admission limit with AIMD: additive
// increase when latency is below the set-point, multiplicative decrease when
// it is above (the analogue of reflex vasoconstriction).
func (c *HomeostaticController) controlLoop() {
	ticker := time.NewTicker(c.cfg.ControlInterval)
	defer ticker.Stop()
	setPoint := c.cfg.LatencySetPoint.Seconds()

	for {
		select {
		case <-c.quit:
			return
		case <-ticker.C:
			p99 := c.snapshotP99()
			c.mu.Lock()
			// No fresh latency sample this tick (e.g. the system is idle) means
			// the baroreceptor has no signal to react to: hold the limit steady
			// instead of drifting it toward MaxLimit on silence.
			if p99 > 0 {
				if c.observedP99 == 0 {
					c.observedP99 = p99
				} else {
					a := c.cfg.EWMAAlpha
					c.observedP99 = a*p99 + (1-a)*c.observedP99
				}
				if c.observedP99 > setPoint {
					c.limit *= c.cfg.Multiplicative
				} else {
					c.limit += c.cfg.AdditiveStep
				}
				c.limit = clamp(c.limit, c.cfg.MinLimit, c.cfg.MaxLimit)
			}
			c.mu.Unlock()
		}
	}
}

// snapshotP99 computes the 99th percentile over the latency ring buffer.
func (c *HomeostaticController) snapshotP99() float64 {
	c.mu.Lock()
	n := len(c.latencyRing)
	if !c.ringFilled {
		n = c.ringIdx
	}
	if n == 0 {
		c.mu.Unlock()
		return 0
	}
	samples := make([]float64, n)
	copy(samples, c.latencyRing[:n])
	c.mu.Unlock()

	sort.Float64s(samples)
	idx := int(math.Ceil(0.99*float64(n))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return samples[idx]
}

func (c *HomeostaticController) AdmissionLimit() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.limit
}

func (c *HomeostaticController) BreakerState() BreakerState {
	return c.br.currentState(c.now())
}

func (c *HomeostaticController) Close() { close(c.quit) }

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
