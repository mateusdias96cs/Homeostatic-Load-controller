// Package forward holds the forwarding core shared by both proxy modes.
//
// This code is identical regardless of the admission controller in use: it
// reads the priority, asks the controller to Admit, and either fast-fails with
// 503 or forwards to the backend and reports the Outcome back. Keeping the
// forwarding logic here guarantees the only thing that differs between the
// naive and homeostatic runs is the injected Controller.
package forward

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/homeostatic-load-controller/internal/admission"
	"github.com/homeostatic-load-controller/internal/metrics"
)

// Forwarder is the shared reverse-proxy handler.
type Forwarder struct {
	target    *url.URL
	client    *http.Client
	ctrl      admission.Controller
	mx        *metrics.Proxy
	sla       time.Duration // end-to-end latency SLA used to count goodput
	backendTO time.Duration // per-request timeout when calling the backend
}

// New builds a Forwarder for the given backend target.
func New(target *url.URL, ctrl admission.Controller, mx *metrics.Proxy, sla, backendTimeout time.Duration) *Forwarder {
	return &Forwarder{
		target:    target,
		ctrl:      ctrl,
		mx:        mx,
		sla:       sla,
		backendTO: backendTimeout,
		client: &http.Client{
			Timeout: backendTimeout,
			Transport: &http.Transport{
				MaxIdleConns:        0,
				MaxIdleConnsPerHost: 1024,
				IdleConnTimeout:     90 * time.Second,
			},
		},
	}
}

func (f *Forwarder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	priority := admission.ParsePriority(r.Header.Get("X-Priority"))

	release, admitted, reason := f.ctrl.Admit(r.Context(), priority)
	if !admitted {
		f.mx.Shed.WithLabelValues(priority.String(), string(reason)).Inc()
		f.mx.Latency.Observe(time.Since(start).Seconds())
		w.Header().Set("X-Shed-Reason", string(reason))
		http.Error(w, "shed: "+string(reason), http.StatusServiceUnavailable)
		return
	}
	f.mx.Admitted.Inc()

	status, failed := f.proxy(w, r)
	elapsed := time.Since(start)
	release(admission.Outcome{Latency: elapsed.Seconds(), Failed: failed})

	f.mx.Latency.Observe(elapsed.Seconds())
	// Goodput is the honest measure: a successful response that also met the
	// end-to-end latency SLA. Slow successes do not count.
	if status >= 200 && status < 300 && elapsed <= f.sla {
		f.mx.Goodput.Inc()
	}
}

// proxy forwards the request to the backend and streams the response back. It
// returns the upstream status code and whether the call should be treated as a
// failure (transport error, timeout, or 5xx) for the breaker.
func (f *Forwarder) proxy(w http.ResponseWriter, r *http.Request) (status int, failed bool) {
	ctx, cancel := context.WithTimeout(r.Context(), f.backendTO)
	defer cancel()

	outURL := *f.target
	outURL.Path = r.URL.Path
	outURL.RawQuery = r.URL.RawQuery

	req, err := http.NewRequestWithContext(ctx, r.Method, outURL.String(), r.Body)
	if err != nil {
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return http.StatusBadGateway, true
	}
	copyHeaders(req.Header, r.Header)

	resp, err := f.client.Do(req)
	if err != nil {
		// Transport error or timeout: this is what the breaker watches for.
		http.Error(w, "upstream error", http.StatusGatewayTimeout)
		return http.StatusGatewayTimeout, true
	}
	defer resp.Body.Close()

	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
	return resp.StatusCode, resp.StatusCode >= 500
}

func copyHeaders(dst, src http.Header) {
	for k, vs := range src {
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}
