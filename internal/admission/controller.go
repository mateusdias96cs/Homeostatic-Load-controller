// Package admission defines the pluggable admission control used by the proxy.
//
// The whole experiment hinges on this interface: the naive and homeostatic
// proxy paths share every other line of code (forwarding, metrics, backend,
// load generator) and differ ONLY in which Controller is plugged in. That is
// what makes the A/B comparison honest.
package admission

import "context"

// Priority is the request class read from the X-Priority header.
type Priority int

const (
	// Low priority traffic is shed first under scarcity.
	Low Priority = iota
	// High priority traffic is protected (the critical path).
	High
)

// ParsePriority maps the X-Priority header value to a Priority. Anything that
// is not explicitly "high" is treated as low.
func ParsePriority(header string) Priority {
	if header == "high" {
		return High
	}
	return Low
}

func (p Priority) String() string {
	if p == High {
		return "high"
	}
	return "low"
}

// BreakerState mirrors the circuit-breaker states for observability.
type BreakerState int

const (
	Closed   BreakerState = iota // normal: traffic flows
	Open                         // failing fast, backend is shielded
	HalfOpen                     // probing whether the backend recovered
)

// Outcome describes what happened to an admitted request. The controller uses
// it to drive its feedback loops (latency set-point and error rate).
type Outcome struct {
	Latency float64 // end-to-end latency in seconds
	Failed  bool    // true for backend errors or timeouts
}

// RejectReason explains why a request was not admitted, for metrics.
type RejectReason string

const (
	ReasonLimit   RejectReason = "limit"   // over the concurrency admission limit
	ReasonBreaker RejectReason = "breaker" // circuit breaker is open
	ReasonNone    RejectReason = ""        // admitted
)

// Controller decides whether a request may reach the backend.
//
// Admit is called before forwarding. When admitted is false the proxy replies
// 503 immediately without touching the backend. When admitted is true the
// proxy forwards the request and must call release exactly once with the
// observed Outcome.
type Controller interface {
	Admit(ctx context.Context, p Priority) (release func(Outcome), admitted bool, reason RejectReason)

	// AdmissionLimit and BreakerState feed the shared proxy gauges so both
	// modes expose the exact same metric set.
	AdmissionLimit() float64
	BreakerState() BreakerState

	// Close stops any background goroutines.
	Close()
}
