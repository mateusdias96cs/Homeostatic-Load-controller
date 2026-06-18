package main

import (
	"flag"
	"os"
	"strconv"
	"time"
)

type config struct {
	target       string
	metricsAddr  string
	warmupRate   float64
	spikeRate    float64
	cooldownRate float64
	warmupDur    time.Duration
	spikeDur     time.Duration
	cooldownDur  time.Duration
	timeout      time.Duration
	maxRetries   int
	highRatio    float64
	slaLatency   time.Duration
	csvPath      string
}

func loadConfig() config {
	c := config{}
	flag.StringVar(&c.target, "target", envOr("LOADGEN_TARGET", "http://localhost:8080/work"), "proxy work endpoint")
	flag.StringVar(&c.metricsAddr, "metrics-addr", envOr("LOADGEN_METRICS_ADDR", ":8082"), "address for the /metrics endpoint")
	flag.Float64Var(&c.warmupRate, "warmup-rate", envFloat("LOADGEN_WARMUP_RATE", 120), "offered requests/sec during warmup (~60% of capacity)")
	flag.Float64Var(&c.spikeRate, "spike-rate", envFloat("LOADGEN_SPIKE_RATE", 300), "offered requests/sec during the spike (~150% of capacity)")
	flag.Float64Var(&c.cooldownRate, "cooldown-rate", envFloat("LOADGEN_COOLDOWN_RATE", 120), "offered requests/sec during cooldown (back to safe)")
	warmup := flag.Int("warmup-s", envInt("LOADGEN_WARMUP_S", 20), "warmup duration in seconds")
	spike := flag.Int("spike-s", envInt("LOADGEN_SPIKE_S", 30), "spike duration in seconds")
	cooldown := flag.Int("cooldown-s", envInt("LOADGEN_COOLDOWN_S", 40), "cooldown duration in seconds")
	timeout := flag.Int("timeout-ms", envInt("LOADGEN_TIMEOUT_MS", 200), "per-request timeout in milliseconds")
	flag.IntVar(&c.maxRetries, "max-retries", envInt("LOADGEN_MAX_RETRIES", 3), "maximum retries after a timeout (the positive feedback loop)")
	flag.Float64Var(&c.highRatio, "high-ratio", envFloat("LOADGEN_HIGH_RATIO", 0.25), "fraction of requests sent with X-Priority: high")
	sla := flag.Int("sla-ms", envInt("LOADGEN_SLA_MS", 200), "latency SLA in milliseconds used to count goodput")
	flag.StringVar(&c.csvPath, "csv", envOr("LOADGEN_CSV", ""), "optional path to write a per-second CSV summary")
	flag.Parse()

	c.warmupDur = time.Duration(*warmup) * time.Second
	c.spikeDur = time.Duration(*spike) * time.Second
	c.cooldownDur = time.Duration(*cooldown) * time.Second
	c.timeout = time.Duration(*timeout) * time.Millisecond
	c.slaLatency = time.Duration(*sla) * time.Millisecond
	return c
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

func envFloat(key string, def float64) float64 {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			return n
		}
	}
	return def
}
