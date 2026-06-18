// Command backend is the capacity-limited service that the proxy protects.
//
// It models an organ with finite capacity: a fixed number of worker slots
// (concurrency C) and a bounded waiting room (the queue). Requests beyond C
// wait for a slot; when the waiting room is full new requests are rejected.
// Under enough offered load the queue saturates, processing latency climbs
// past the client timeout, and the resulting client retries are what feed the
// metastable retry storm.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/homeostatic-load-controller/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
)

type config struct {
	addr        string
	concurrency int
	queueMax    int
	baseLatency time.Duration
}

func loadConfig() config {
	c := config{}
	flag.StringVar(&c.addr, "addr", envOr("BACKEND_ADDR", ":8081"), "listen address")
	flag.IntVar(&c.concurrency, "concurrency", envInt("BACKEND_CONCURRENCY", 20), "maximum number of requests processed in parallel (capacity C)")
	flag.IntVar(&c.queueMax, "queue-max", envInt("BACKEND_QUEUE_MAX", 200), "maximum number of requests allowed to wait for a worker slot")
	base := flag.Int("base-latency-ms", envInt("BACKEND_BASE_LATENCY_MS", 100), "base processing latency in milliseconds")
	flag.Parse()
	c.baseLatency = time.Duration(*base) * time.Millisecond
	return c
}

// tissue holds the runtime state of the backend.
type tissue struct {
	cfg   config
	work  chan struct{} // worker slots: capacity == concurrency C
	queue chan struct{} // waiting room: capacity == queueMax
	mx    *metrics.Backend

	extraLatency atomic.Int64 // nanoseconds of injected latency during a degrade window
	held         chan struct{}
}

func newTissue(cfg config, mx *metrics.Backend) *tissue {
	return &tissue{
		cfg:   cfg,
		work:  make(chan struct{}, cfg.concurrency),
		queue: make(chan struct{}, cfg.queueMax),
		mx:    mx,
	}
}

func (t *tissue) handleWork(w http.ResponseWriter, r *http.Request) {
	t.mx.Received.Inc()

	// Try to enter the waiting room. A full waiting room means the tissue is
	// already saturated, so we reject fast.
	select {
	case t.queue <- struct{}{}:
	default:
		t.mx.Rejected.Inc()
		http.Error(w, "queue full", http.StatusServiceUnavailable)
		return
	}

	// Block until a worker slot frees up.
	t.work <- struct{}{}
	<-t.queue // left the waiting room, now actively processed
	defer func() { <-t.work }()

	t.mx.InFlight.Inc()
	defer t.mx.InFlight.Dec()

	start := time.Now()
	latency := t.cfg.baseLatency + time.Duration(t.extraLatency.Load())

	// Work is committed: the request is processed to completion even if the
	// client has already given up and timed out. This wasted work is exactly
	// what lets the retry storm become metastable — the tissue keeps burning
	// capacity on requests nobody is waiting for anymore.
	time.Sleep(latency)

	t.mx.Latency.Observe(time.Since(start).Seconds())
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

// handleDegrade injects a fault window. extra_latency_ms adds processing
// latency; conc_drop temporarily removes worker slots (reduced effective
// capacity). Both recover automatically after duration_s. This is the trigger
// that simulates a transient loss of capacity.
func (t *tissue) handleDegrade(w http.ResponseWriter, r *http.Request) {
	extra := queryInt(r, "extra_latency_ms", 200)
	duration := queryInt(r, "duration_s", 30)
	concDrop := queryInt(r, "conc_drop", 0)

	t.extraLatency.Store(int64(time.Duration(extra) * time.Millisecond))
	t.mx.Degraded.Set(1)

	if concDrop > 0 {
		go t.holdSlots(concDrop, time.Duration(duration)*time.Second)
	}

	go func() {
		time.Sleep(time.Duration(duration) * time.Second)
		t.extraLatency.Store(0)
		t.mx.Degraded.Set(0)
	}()

	log.Printf("degrade: extra_latency=%dms conc_drop=%d duration=%ds", extra, concDrop, duration)
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write([]byte("degrading\n"))
}

// holdSlots removes n worker slots for the given duration, lowering effective
// concurrency without changing the metric set.
func (t *tissue) holdSlots(n int, d time.Duration) {
	acquired := 0
	deadline := time.After(d)
	for i := 0; i < n; i++ {
		select {
		case t.work <- struct{}{}:
			acquired++
		case <-deadline:
			goto release
		}
	}
release:
	<-deadline
	for i := 0; i < acquired; i++ {
		<-t.work
	}
}

func main() {
	cfg := loadConfig()
	reg := prometheus.NewRegistry()
	mx := metrics.NewBackend(reg)
	t := newTissue(cfg, mx)

	mux := http.NewServeMux()
	mux.HandleFunc("/work", t.handleWork)
	mux.HandleFunc("/admin/degrade", t.handleDegrade)
	metrics.Serve(mux, reg)

	srv := &http.Server{Addr: cfg.addr, Handler: mux}

	go func() {
		log.Printf("backend listening on %s (C=%d queue=%d base=%s)", cfg.addr, cfg.concurrency, cfg.queueMax, cfg.baseLatency)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("backend: %v", err)
		}
	}()

	waitForShutdown(srv)
}

func waitForShutdown(srv *http.Server) {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	log.Println("backend stopped")
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func queryInt(r *http.Request, key string, def int) int {
	if v := r.URL.Query().Get(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
