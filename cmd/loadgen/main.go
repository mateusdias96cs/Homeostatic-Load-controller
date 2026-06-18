// Command loadgen is the open-loop client that creates the metastable retry
// storm. It is written in Go (not an off-the-shelf tool) precisely because the
// retry behaviour — the positive feedback loop — must be controlled exactly.
//
// The experiment runs in three phases: a warmup below capacity, a spike above
// the announced capacity for a bounded window, and a cooldown back to the safe
// rate. The signature of metastability is goodput staying on the floor during
// cooldown in naive mode, even though the offered load is already safe again.
package main

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"log"
	"math/rand"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/homeostatic-load-controller/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
)

func main() {
	cfg := loadConfig()

	reg := prometheus.NewRegistry()
	mx := metrics.NewLoadgen(reg)

	mux := http.NewServeMux()
	metrics.Serve(mux, reg)
	metricsSrv := &http.Server{Addr: cfg.metricsAddr, Handler: mux}
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("loadgen metrics: %v", err)
		}
	}()

	g := &generator{
		cfg: cfg,
		mx:  mx,
		rng: rand.New(rand.NewSource(time.Now().UnixNano())),
		client: &http.Client{
			Timeout:   cfg.timeout,
			Transport: &http.Transport{MaxIdleConnsPerHost: 2048, IdleConnTimeout: 90 * time.Second},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
		<-stop
		log.Println("loadgen: shutdown requested")
		cancel()
	}()

	if cfg.csvPath != "" {
		w, err := newCSVWriter(cfg.csvPath, &g.counters)
		if err != nil {
			log.Fatalf("loadgen: csv: %v", err)
		}
		defer w.close()
		go w.run(ctx)
	}

	log.Printf("loadgen starting against %s (warmup=%.0f spike=%.0f cooldown=%.0f rps)",
		cfg.target, cfg.warmupRate, cfg.spikeRate, cfg.cooldownRate)

	phases := []phase{
		{"warmup", cfg.warmupRate, cfg.warmupDur},
		{"spike", cfg.spikeRate, cfg.spikeDur},
		{"cooldown", cfg.cooldownRate, cfg.cooldownDur},
	}
	for _, p := range phases {
		if ctx.Err() != nil {
			break
		}
		g.runPhase(ctx, p)
	}

	g.wg.Wait()
	log.Printf("loadgen finished: offered=%d goodput=%d successes=%d retries=%d timeouts=%d errors=%d",
		g.counters.offered.Load(), g.counters.goodput.Load(), g.counters.successes.Load(),
		g.counters.retries.Load(), g.counters.timeouts.Load(), g.counters.errors.Load())

	ctxSh, cancelSh := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelSh()
	_ = metricsSrv.Shutdown(ctxSh)
}

type phase struct {
	name string
	rate float64
	dur  time.Duration
}

// counters mirror the Prometheus metrics with atomics so the optional CSV can
// sample them cheaply without scraping.
type counters struct {
	offered   atomic.Int64
	goodput   atomic.Int64
	successes atomic.Int64
	retries   atomic.Int64
	timeouts  atomic.Int64
	errors    atomic.Int64
}

type generator struct {
	cfg      config
	mx       *metrics.Loadgen
	client   *http.Client
	wg       sync.WaitGroup
	counters counters

	mu  sync.Mutex
	rng *rand.Rand
}

// runPhase fires requests at the configured rate for the phase duration. Each
// tick spawns an independent request goroutine (open-loop), so a slow backend
// does not slow the offered rate — that decoupling is what lets the storm build.
func (g *generator) runPhase(ctx context.Context, p phase) {
	g.mx.Phase.WithLabelValues(p.name).Set(1)
	defer g.mx.Phase.WithLabelValues(p.name).Set(0)

	log.Printf("phase=%s rate=%.0f rps duration=%s", p.name, p.rate, p.dur)

	interval := time.Duration(float64(time.Second) / p.rate)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	deadline := time.After(p.dur)

	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline:
			return
		case <-ticker.C:
			g.wg.Add(1)
			go g.fire(ctx)
		}
	}
}

// fire issues one logical request, retrying on timeout up to maxRetries. The
// retries are the positive feedback that turns a transient capacity dip into a
// sustained collapse.
func (g *generator) fire(ctx context.Context) {
	defer g.wg.Done()

	g.mx.Offered.Inc()
	g.counters.offered.Add(1)

	priority := "low"
	if g.randFloat() < g.cfg.highRatio {
		priority = "high"
	}

	start := time.Now()
	for attempt := 0; attempt <= g.cfg.maxRetries; attempt++ {
		if attempt > 0 {
			g.mx.Retries.Inc()
			g.counters.retries.Add(1)
		}

		ok, timedOut := g.attempt(ctx, priority)
		if ok {
			elapsed := time.Since(start)
			g.mx.Successes.Inc()
			g.counters.successes.Add(1)
			g.mx.Latency.Observe(elapsed.Seconds())
			// Goodput: succeeded on the first try AND within the SLA. A success
			// that needed a retry, or that was slow, is not useful work.
			if attempt == 0 && elapsed <= g.cfg.slaLatency {
				g.mx.Goodput.Inc()
				g.counters.goodput.Add(1)
			}
			return
		}
		if timedOut {
			g.mx.Timeouts.Inc()
			g.counters.timeouts.Add(1)
		}
		if ctx.Err() != nil {
			return
		}
	}
	// Retries exhausted without success.
	g.mx.Errors.Inc()
	g.counters.errors.Add(1)
}

// attempt performs a single HTTP attempt. It returns whether it succeeded and
// whether it failed specifically due to a timeout (vs a 5xx/shed response).
func (g *generator) attempt(ctx context.Context, priority string) (ok, timedOut bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.cfg.target, nil)
	if err != nil {
		return false, false
	}
	req.Header.Set("X-Priority", priority)

	resp, err := g.client.Do(req)
	if err != nil {
		return false, isTimeout(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode >= 200 && resp.StatusCode < 300, false
}

func (g *generator) randFloat() float64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.rng.Float64()
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// csvWriter periodically samples the atomic counters and writes per-second rows
// so the run can be analysed offline, distinct from the live Prometheus scrape.
type csvWriter struct {
	f *os.File
	w *csv.Writer
	c *counters
}

func newCSVWriter(path string, c *counters) (*csvWriter, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	w := csv.NewWriter(f)
	_ = w.Write([]string{"elapsed_s", "offered", "goodput", "successes", "retries", "timeouts", "errors"})
	w.Flush()
	return &csvWriter{f: f, w: w, c: c}, nil
}

func (cw *csvWriter) run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	start := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = cw.w.Write([]string{
				strconv.FormatInt(int64(time.Since(start).Seconds()), 10),
				strconv.FormatInt(cw.c.offered.Load(), 10),
				strconv.FormatInt(cw.c.goodput.Load(), 10),
				strconv.FormatInt(cw.c.successes.Load(), 10),
				strconv.FormatInt(cw.c.retries.Load(), 10),
				strconv.FormatInt(cw.c.timeouts.Load(), 10),
				strconv.FormatInt(cw.c.errors.Load(), 10),
			})
			cw.w.Flush()
		}
	}
}

func (cw *csvWriter) close() {
	cw.w.Flush()
	_ = cw.f.Close()
}
