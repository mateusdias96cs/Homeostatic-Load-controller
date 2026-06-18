// Command proxy is the reverse proxy that sits in front of the backend with a
// pluggable admission controller. MODE selects the controller:
//
//	MODE=naive       -> PassthroughController (control group, no protection)
//	MODE=homeostatic -> HomeostaticController (baroreceptor + shedding + breaker)
//
// Both modes share the same forwarding core and emit the same metric set, so a
// single Grafana dashboard compares them directly.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/homeostatic-load-controller/internal/admission"
	"github.com/homeostatic-load-controller/internal/forward"
	"github.com/homeostatic-load-controller/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
)

func main() {
	addr := flag.String("addr", envOr("PROXY_ADDR", ":8080"), "listen address")
	backend := flag.String("backend", envOr("PROXY_BACKEND", "http://localhost:8081"), "backend base URL")
	mode := flag.String("mode", envOr("MODE", "naive"), "admission mode: naive or homeostatic")
	slaMS := flag.Int("sla-ms", envInt("PROXY_SLA_MS", 200), "end-to-end latency SLA in milliseconds for goodput")
	backendTOMS := flag.Int("backend-timeout-ms", envInt("PROXY_BACKEND_TIMEOUT_MS", 250), "per-request backend timeout in milliseconds")
	setPointMS := flag.Int("latency-set-point-ms", envInt("HOMEO_SET_POINT_MS", 150), "homeostatic latency set-point in milliseconds")
	flag.Parse()

	target, err := url.Parse(*backend)
	if err != nil {
		log.Fatalf("proxy: invalid backend url: %v", err)
	}

	reg := prometheus.NewRegistry()
	mx := metrics.NewProxy(reg, *mode)

	ctrl := buildController(*mode, time.Duration(*setPointMS)*time.Millisecond)
	defer ctrl.Close()

	fwd := forward.New(target, ctrl, mx,
		time.Duration(*slaMS)*time.Millisecond,
		time.Duration(*backendTOMS)*time.Millisecond)

	mux := http.NewServeMux()
	mux.Handle("/work", fwd)
	metrics.Serve(mux, reg)

	// Continuously mirror the controller state into the shared gauges so both
	// modes populate the same panels.
	stopGauges := make(chan struct{})
	go func() {
		t := time.NewTicker(200 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stopGauges:
				return
			case <-t.C:
				mx.AdmissionLimit.Set(ctrl.AdmissionLimit())
				mx.BreakerState.Set(float64(ctrl.BreakerState()))
			}
		}
	}()

	srv := &http.Server{Addr: *addr, Handler: mux}
	go func() {
		log.Printf("proxy listening on %s mode=%s backend=%s", *addr, *mode, *backend)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("proxy: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	close(stopGauges)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	log.Println("proxy stopped")
}

func buildController(mode string, setPoint time.Duration) admission.Controller {
	switch mode {
	case "homeostatic":
		cfg := admission.DefaultHomeostaticConfig()
		cfg.LatencySetPoint = setPoint
		return admission.NewHomeostatic(cfg)
	case "naive":
		return admission.NewPassthrough()
	default:
		log.Fatalf("proxy: unknown mode %q (use naive or homeostatic)", mode)
		return nil
	}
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
