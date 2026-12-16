# ColdTrace developer commands. Run `make help` for the list.
#
# Recipes load .env (if present) so the Go binaries and the SvelteKit dev
# server see the same COLDTRACE_* variables as Docker Compose.

SHELL := /usr/bin/env bash
.SHELLFLAGS := -euo pipefail -c
.DEFAULT_GOAL := help

GO            ?= go
NPM           ?= npm
DOCKER        ?= docker
GOLANGCI_LINT ?= golangci-lint
SQLC          ?= sqlc

LOAD_ENV := set -a; if [ -f .env ]; then . ./.env; fi; set +a;

VERSION := $(shell cat VERSION)
LDFLAGS := -X main.version=$(VERSION)

.PHONY: help
help: ## List the available targets
	@grep -hE '^[a-z][a-z-]*:.*## ' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*## "}; {printf "  %-18s %s\n", $$1, $$2}'

## ---- Local stack ---------------------------------------------------------

.PHONY: dev
dev: infra migrate seed run ## Start Compose, migrate, seed demo accounts, then run the API and dashboard

.env:
	@echo "No .env found: copy .env.example to .env and set POSTGRES_PASSWORD." >&2
	@exit 1

.PHONY: infra
infra: .env ## Start TimescaleDB and Mosquitto and wait until healthy
	$(DOCKER) compose up -d --wait

.PHONY: infra-down
infra-down: ## Stop the Compose stack (data volumes are kept)
	$(DOCKER) compose down

.PHONY: migrate
migrate: ## Apply pending database migrations
	@$(LOAD_ENV) $(GO) run ./cmd/migrate up

.PHONY: seed
seed: ## Load the fictional demo organizations and accounts (COLDTRACE_DEMO_PASSWORD)
	@$(LOAD_ENV) $(GO) run ./cmd/seed

.PHONY: migrate-status
migrate-status: ## Show which migrations are applied
	@$(LOAD_ENV) $(GO) run ./cmd/migrate status

.PHONY: run
run: web-deps ## Run the API and the dashboard dev server (Ctrl-C stops both)
	@$(LOAD_ENV) \
	$(GO) build -ldflags '$(LDFLAGS)' -o bin/coldtrace-api ./cmd/api; \
	trap 'kill $$(jobs -p) 2>/dev/null || true' EXIT INT TERM; \
	bin/coldtrace-api & \
	(cd web && exec node_modules/.bin/vite dev) & \
	wait -n

.PHONY: api
api: ## Run only the Go API
	@$(LOAD_ENV) $(GO) run ./cmd/api

.PHONY: ingest
ingest: ## Run the MQTT ingestor (readings -> TimescaleDB)
	@$(LOAD_ENV) $(GO) run ./cmd/ingestor

.PHONY: evaluate
evaluate: ## Run the rule evaluator (readings -> evaluations, alerts, outbox)
	@$(LOAD_ENV) $(GO) run ./cmd/evaluator

.PHONY: alert
alert: ## Run the alerter (escalate unacknowledged alerts, send notifications from the outbox)
	@$(LOAD_ENV) $(GO) run ./cmd/alerter

SIM_FLEET   ?= .sim/fleet.json
SIM_DEVICES ?= 20
SIM_ARGS    ?= -ticks 120 -duplicates 0.02 -reorder 0.02 -gaps 0.002 -skewed-devices 1

.PHONY: sim-register
sim-register: ## Register SIM_DEVICES simulated sensors as the demo device admin (credentials in .sim/)
	@$(LOAD_ENV) $(GO) run ./cmd/simulator register -api "$${COLDTRACE_API_URL:-http://127.0.0.1:8080}" -devices $(SIM_DEVICES) -fleet $(SIM_FLEET)

.PHONY: simulate
simulate: ## Publish simulated readings with faults (SIM_ARGS) through the broker
	@$(LOAD_ENV) $(GO) run ./cmd/simulator run -fleet $(SIM_FLEET) -mqtt "$${COLDTRACE_MQTT_URL:-tcp://127.0.0.1:1883}" $(SIM_ARGS)

.PHONY: web
web: web-deps ## Run only the SvelteKit dev server
	@$(LOAD_ENV) cd web && $(NPM) run dev

## ---- Demo and release ----------------------------------------------------

DEMO_DIR     ?= .demo
DEMO_DEVICES ?= 8
DEMO_SEED    ?= 2026
DEMO_ARGS    ?= -ticks 180 -seed $(DEMO_SEED) -duplicates 0.02 -reorder 0.02 -gaps 0.002 -skewed-devices 1 -door-open 0.01

.PHONY: demo
demo: migrate seed ## Run the API, ingestor, evaluator and alerter with a simulated fleet (DEMO_SEED fixes the stream)
	@$(LOAD_ENV) \
	DEMO_DIR='$(DEMO_DIR)' DEMO_DEVICES='$(DEMO_DEVICES)' DEMO_ARGS='$(DEMO_ARGS)' \
	GO='$(GO)' LDFLAGS='$(LDFLAGS)' deploy/demo/demo.sh

.PHONY: demo-smoke
demo-smoke: ## Outside-in check of a deployed dashboard (DEMO_WEB_URL, DEMO_SMOKE_PASSWORD; docs/operations/public-demo.md)
	$(GO) run ./tools/demosmoke

.PHONY: changelog
changelog: ## Rewrite CHANGELOG.md from the merges on main (next version from VERSION)
	$(GO) run ./tools/changelog -o CHANGELOG.md

## ---- Checks (the same ones CI runs) --------------------------------------

.PHONY: check
check: vet lint test sqlc-check web-check web-test ## Run every check except integration tests

.PHONY: vet
vet: ## go vet, including integration-tagged files
	$(GO) vet ./...
	$(GO) vet -tags integration ./...

.PHONY: lint
lint: ## golangci-lint (config in .golangci.yml)
	$(GOLANGCI_LINT) run ./...

.PHONY: fmt
fmt: ## Format Go code with gofmt and goimports
	$(GOLANGCI_LINT) fmt ./...

.PHONY: test
test: ## Go unit tests
	$(GO) test ./...

.PHONY: test-race
test-race: ## Go unit tests with the race detector (needs cgo)
	CGO_ENABLED=1 $(GO) test -race ./...

.PHONY: test-integration
test-integration: ## Store tests on TimescaleDB (Docker, or COLDTRACE_TEST_DATABASE_URL); broker tests need COLDTRACE_TEST_MQTT_URL
	$(GO) test -tags integration -count=1 ./internal/store/... ./internal/broker/...

.PHONY: sqlc
sqlc: ## Regenerate internal/store/db from the SQL queries
	$(SQLC) generate

.PHONY: sqlc-check
sqlc-check: ## Fail if internal/store/db is out of date
	$(SQLC) diff

## ---- Dashboard -----------------------------------------------------------

.PHONY: web-deps
web-deps:
	@if [ ! -d web/node_modules ]; then cd web && $(NPM) ci; fi

.PHONY: web-check
web-check: web-deps ## svelte-check with warnings as errors
	cd web && $(NPM) run check

.PHONY: web-test
web-test: web-deps ## Vitest
	cd web && $(NPM) test

.PHONY: web-build
web-build: web-deps ## Production build of the dashboard
	cd web && $(NPM) run build
