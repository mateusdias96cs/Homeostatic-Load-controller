# Homeostatic Load Controller — orchestration.
#
# Typical demo:
#   make run-naive        # bring the stack up in the control-group mode
#   make attack           # drive the retry storm and inject the capacity dip
#   ... observe Grafana, then ...
#   make run-homeostatic  # same stack, only the controller changes
#   make attack           # observe the difference
#
# MODE selects the admission controller for the proxy (naive | homeostatic).
MODE ?= naive
COMPOSE ?= docker compose
COMPOSE_FILE := deploy/docker-compose.yml
DC := $(COMPOSE) -f $(COMPOSE_FILE)

# Backend degrade window: injected during the spike to model lost capacity.
DEGRADE_DELAY_S ?= 20
DEGRADE_EXTRA_MS ?= 150
DEGRADE_DUR_S ?= 30

.PHONY: build up down run-naive run-homeostatic attack trigger demo logs ps test fmt vet

## build: compile all binaries locally.
build:
	go build ./...

## test: run unit tests.
test:
	go test ./...

fmt:
	gofmt -w .

vet:
	go vet ./...

## up: build images and start backend, proxy, prometheus and grafana.
up:
	MODE=$(MODE) $(DC) up -d --build backend proxy prometheus grafana
	@echo "Grafana:    http://localhost:3000 (dashboard: Homeostatic Load Controller)"
	@echo "Prometheus: http://localhost:9090"
	@echo "Proxy mode: $(MODE)"

## down: stop everything and remove volumes.
down:
	$(DC) --profile attack down -v

## run-naive: (re)start the proxy in the control-group mode.
run-naive:
	$(MAKE) up MODE=naive

## run-homeostatic: (re)start the proxy with the homeostatic controller.
run-homeostatic:
	$(MAKE) up MODE=homeostatic

## trigger: inject the backend capacity dip that seeds the storm.
trigger:
	curl -fsS -X POST "http://localhost:8081/admin/degrade?extra_latency_ms=$(DEGRADE_EXTRA_MS)&duration_s=$(DEGRADE_DUR_S)" && echo

## attack: run the phased load generator and inject the dip during the spike.
attack:
	@echo "starting load generator; injecting degrade after $(DEGRADE_DELAY_S)s"
	@( sleep $(DEGRADE_DELAY_S); $(MAKE) -s trigger ) &
	$(DC) --profile attack up --build --abort-on-container-exit --exit-code-from loadgen loadgen
	$(DC) --profile attack rm -fsv loadgen

## demo: full end-to-end run for the current MODE (up + attack).
demo:
	$(MAKE) up MODE=$(MODE)
	@echo "waiting for the stack to settle..."
	@sleep 5
	$(MAKE) attack
	@echo "run complete for MODE=$(MODE). Inspect Grafana, then try the other mode."

logs:
	$(DC) logs -f --tail=100

ps:
	$(DC) ps
