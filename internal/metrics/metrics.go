// Package metrics holds the Prometheus collectors shared by the binaries.
//
// The proxy collectors are deliberately identical for every admission
// controller: the naive and homeostatic modes emit exactly the same metric
// names so a single Grafana dashboard can compare them side by side. Keeping
// the collectors here (instead of inside each command) guarantees that.
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Serve registers the /metrics handler on mux for the given registry.
func Serve(mux *http.ServeMux, reg *prometheus.Registry) {
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{Registry: reg}))
}

// Backend collects the signals exposed by the capacity-limited backend.
type Backend struct {
	Received prometheus.Counter
	InFlight prometheus.Gauge
	Rejected prometheus.Counter
	Latency  prometheus.Histogram
	Degraded prometheus.Gauge
}

// NewBackend builds and registers the backend collectors on reg.
func NewBackend(reg *prometheus.Registry) *Backend {
	f := promauto.With(reg)
	return &Backend{
		Received: f.NewCounter(prometheus.CounterOpts{
			Name: "backend_requests_received_total",
			Help: "Total number of requests received by the backend.",
		}),
		InFlight: f.NewGauge(prometheus.GaugeOpts{
			Name: "backend_requests_in_flight",
			Help: "Number of requests currently being processed by the backend.",
		}),
		Rejected: f.NewCounter(prometheus.CounterOpts{
			Name: "backend_requests_rejected_total",
			Help: "Total number of requests rejected because the waiting queue was full.",
		}),
		Latency: f.NewHistogram(prometheus.HistogramOpts{
			Name:    "backend_processing_latency_seconds",
			Help:    "Processing latency observed inside the backend.",
			Buckets: prometheus.ExponentialBuckets(0.005, 2, 12),
		}),
		Degraded: f.NewGauge(prometheus.GaugeOpts{
			Name: "backend_degraded",
			Help: "1 while a fault-injection degrade window is active, 0 otherwise.",
		}),
	}
}

// Proxy collects the signals exposed by the reverse proxy. The collector set
// is identical for every admission controller.
type Proxy struct {
	Admitted       prometheus.Counter
	Shed           *prometheus.CounterVec
	Goodput        prometheus.Counter
	AdmissionLimit prometheus.Gauge
	BreakerState   prometheus.Gauge
	Latency        prometheus.Histogram
}

// NewProxy builds and registers the proxy collectors on reg. The mode label is
// attached as a constant so dashboards can keep one panel per metric while
// still telling the two runs apart.
func NewProxy(reg *prometheus.Registry, mode string) *Proxy {
	f := promauto.With(reg)
	labels := prometheus.Labels{"mode": mode}
	return &Proxy{
		Admitted: f.NewCounter(prometheus.CounterOpts{
			Name:        "proxy_requests_admitted_total",
			Help:        "Total number of requests admitted and forwarded to the backend.",
			ConstLabels: labels,
		}),
		Shed: f.NewCounterVec(prometheus.CounterOpts{
			Name:        "proxy_requests_shed_total",
			Help:        "Total number of requests rejected by the admission controller, by priority class.",
			ConstLabels: labels,
		}, []string{"priority", "reason"}),
		Goodput: f.NewCounter(prometheus.CounterOpts{
			Name:        "proxy_goodput_total",
			Help:        "Total number of successful responses that met the end-to-end latency SLA.",
			ConstLabels: labels,
		}),
		AdmissionLimit: f.NewGauge(prometheus.GaugeOpts{
			Name:        "proxy_admission_limit",
			Help:        "Current concurrency admission limit of the controller.",
			ConstLabels: labels,
		}),
		BreakerState: f.NewGauge(prometheus.GaugeOpts{
			Name:        "proxy_breaker_state",
			Help:        "Circuit-breaker state: 0 closed, 1 open, 2 half-open.",
			ConstLabels: labels,
		}),
		Latency: f.NewHistogram(prometheus.HistogramOpts{
			Name:        "proxy_end_to_end_latency_seconds",
			Help:        "End-to-end latency observed at the proxy, including shed responses.",
			Buckets:     prometheus.ExponentialBuckets(0.005, 2, 12),
			ConstLabels: labels,
		}),
	}
}

// Loadgen collects the signals exposed by the load generator.
type Loadgen struct {
	Offered   prometheus.Counter
	Goodput   prometheus.Counter
	Retries   prometheus.Counter
	Successes prometheus.Counter
	Timeouts  prometheus.Counter
	Errors    prometheus.Counter
	Latency   prometheus.Histogram
	Phase     *prometheus.GaugeVec
}

// NewLoadgen builds and registers the load generator collectors on reg.
func NewLoadgen(reg *prometheus.Registry) *Loadgen {
	f := promauto.With(reg)
	return &Loadgen{
		Offered: f.NewCounter(prometheus.CounterOpts{
			Name: "loadgen_offered_total",
			Help: "Total number of logical requests offered (excludes retries).",
		}),
		Goodput: f.NewCounter(prometheus.CounterOpts{
			Name: "loadgen_goodput_total",
			Help: "Total number of requests that succeeded on the first try within the latency SLA. The honest measure of useful work.",
		}),
		Retries: f.NewCounter(prometheus.CounterOpts{
			Name: "loadgen_retries_total",
			Help: "Total number of retry attempts issued after a timeout.",
		}),
		Successes: f.NewCounter(prometheus.CounterOpts{
			Name: "loadgen_successes_total",
			Help: "Total number of logical requests that eventually succeeded (with or without retries).",
		}),
		Timeouts: f.NewCounter(prometheus.CounterOpts{
			Name: "loadgen_timeouts_total",
			Help: "Total number of per-attempt timeouts.",
		}),
		Errors: f.NewCounter(prometheus.CounterOpts{
			Name: "loadgen_errors_total",
			Help: "Total number of logical requests that gave up after exhausting retries.",
		}),
		Latency: f.NewHistogram(prometheus.HistogramOpts{
			Name:    "loadgen_request_latency_seconds",
			Help:    "End-to-end latency of successful logical requests as seen by the client.",
			Buckets: prometheus.ExponentialBuckets(0.005, 2, 12),
		}),
		Phase: f.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loadgen_phase",
			Help: "1 for the active experiment phase, 0 otherwise.",
		}, []string{"phase"}),
	}
}
