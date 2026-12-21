BINARY := agenthub-server
WEB := web
STATIC := backend/static

# Build stamping: /healthz and the console report "version@commit", e.g.
# v0.2.0@1a2b3c4. Both are vars so the linker can overwrite them.
# VERSION is the git tag verbatim (prefix included); COMMIT is the seven
# character revision. "dev" / "unknown" are the last-resort fallbacks when git
# metadata is unavailable, so an unstamped build is always obvious.
VERSION ?= $(shell git describe --tags --abbrev=0 --always 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse HEAD 2>/dev/null | cut -c1-7)
ifeq ($(COMMIT),)
COMMIT := unknown
endif
# How far HEAD sits after the tag: 0 means the build is exactly at the tag, so a
# "+n" in the console shows a binary that has not been released yet.
DISTANCE ?= $(shell if [ -n "$(shell git describe --tags --abbrev=0 2>/dev/null)" ]; then \
                     git rev-list --count $(shell git describe --tags --abbrev=0 2>/dev/null)..HEAD 2>/dev/null || echo 0; \
                   else echo 0; fi)
# "true" when the tree carried uncommitted changes, so a local build can never
# be mistaken for a reproducible release.
DIRTY ?= $(shell if [ -n "$$(git status --porcelain 2>/dev/null)" ]; then echo true; else echo false; fi)
# Companion runtime versions shown next to the hub stamp in the console. They
# describe external components, so git metadata cannot derive them: the build
# passes them in, and "dev" means the build was not stamped for a release.
AGENT_VERSION ?= dev
DSH_VERSION ?= dev
LDFLAGS := -s -w \
	-X agenthub/internal/config.Version=$(VERSION) \
	-X agenthub/internal/config.Commit=$(COMMIT) \
	-X agenthub/internal/config.Distance=$(DISTANCE) \
	-X agenthub/internal/config.Dirty=$(DIRTY) \
	-X agenthub/internal/config.AgentVersion=$(AGENT_VERSION) \
	-X agenthub/internal/config.DshVersion=$(DSH_VERSION)
export VERSION
export COMMIT
export DISTANCE
export DIRTY
export AGENT_VERSION
export DSH_VERSION

# Image build: the Dockerfile fetches npm packages and Go modules, so it needs
# outbound network. BUILD_PROXY defaults to whatever the shell already exports
# ($HTTP_PROXY) — with --network=host the build container can then reach a
# host-side proxy on 127.0.0.1. Leave it empty for a direct connection.
BUILD_PROXY ?= $(HTTP_PROXY)
GOPROXY ?= https://goproxy.cn,direct
# Empty leaves the Dockerfile's default (the Alpine CDN) in place; set it when
# that host is unreachable, e.g. ALPINE_MIRROR=https://mirrors.aliyun.com
ALPINE_MIRROR ?=

# Local dev only: Postgres publishes 5434 to the host so a host-run server
# (make run) reaches it at localhost:5434. Keep POSTGRES_PORT in sync with
# docker-compose.yml's postgres command/ports. The host-run server's DSN is set
# INLINE in the `run` target below — deliberately NOT exported, because an
# exported DATABASE_URL=localhost:5434 would leak into `make up`'s
# `docker compose up` and override the .env file's DATABASE_URL (postgres:5434),
# breaking the containerized deploy with a "connection refused".
POSTGRES_PORT ?= 5434

.PHONY: run build test test-integration test-cover test-cover-offline require-database-url vet fmt version up down ports \
        docker-build compose-build \
        db-up db-down db-migrate db-psql \
        web-install web-dev web-build web-test web-test-watch web-audit clean \
        docs-md

# web-build is a dependency on purpose: the service serves the console from
# backend/static, so starting it without rebuilding hands out whatever bundle
# was last built - often weeks old, and silently missing whole features. The
# cost is ~2s of bun install + vite build; use web-dev (5173, HMR) when the
# bundle is what you are actually iterating on.
run: db-up web-build
	# Host-run server: reach the postgres container on the published host port.
	# Set inline so it does NOT leak into `make up` (see POSTGRES_PORT note).
	DATABASE_URL=postgres://agenthub:agenthub@localhost:$(POSTGRES_PORT)/agenthub \
		go run -ldflags="$(LDFLAGS)" ./cmd/$(BINARY)

build: web-build
	go build -trimpath -ldflags="$(LDFLAGS)" -o bin/$(BINARY) ./cmd/$(BINARY)

# Schema first: internal/store owns the migrations and its DB-backed cases call
# Migrate on Open, so running that package alone provisions the database. Without
# it the dump engines in internal/backup query a fresh database before any
# migrator has created a table and die with "no application tables found" — the
# same ordering ci.yml pins with this step. `-count=1` is required: a cached
# result would skip the migration and provision nothing. Without DATABASE_URL
# every case here skips, so the target is free on an offline machine.
db-migrate:
	go test -race -count=1 -p 1 ./internal/store/

# Unit + integration: integration cases skip themselves when DATABASE_URL is unset.
test: db-migrate
	go test -race ./...

# Integration only, against the compose database (or $DATABASE_URL).
test-integration: db-migrate
	go test -race -count=1 -run Integration ./tests/...

# Coverage refuses to measure without a database. internal/store and the DB-gated
# cases in internal/backup / internal/hub / internal/handlers / tests skip without
# DATABASE_URL, so the number would describe the offline subset while looking like
# the product — and a skipped package is indistinguishable from an uncovered one in
# the output. Failing here with the fix named keeps that number honest; use
# test-cover-offline to measure the subset on purpose.
require-database-url:
	@if [ -z "$$DATABASE_URL" ]; then \
		echo "test-cover: DATABASE_URL is unset."; \
		echo "  internal/store, internal/backup and tests/ would report their offline subset only."; \
		echo "  Run 'make db-up' and export DATABASE_URL, or 'make test-cover-offline' to measure that subset deliberately."; \
		exit 1; \
	fi

# Per package coverage, with the schema in place first: the coverage run also
# reaches internal/backup's dump engines, which need the tables to exist.
test-cover: require-database-url db-migrate
	go test -count=1 -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1
	@printf '\nper package:\n'
	@go test -count=1 -cover ./... | grep -v 'no test files' || true

# The same measurement without a database, labelled as the subset it is: the
# packages below report what ran, not what is covered.
test-cover-offline:
	@printf 'NOTE: DATABASE_URL is unset. These packages measure their offline subset only:\n'
	@printf '      internal/store, internal/backup, internal/hub, internal/handlers, tests/\n\n'
	go test -count=1 -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1
	@printf '\nper package:\n'
	@go test -count=1 -cover ./... | grep -v 'no test files' || true

# User-facing E2E suites against an already running agenthub (see e2e/README.md).
# They only test: BASE_URL selects the target, nothing is started or stopped.
# The API suite needs bun >= 1.4.4; the UI suite additionally needs the exact
# Chromium revision pinned by e2e/@playwright/test
# (`cd e2e && bun x playwright install chromium`) plus the shared libraries on
# a bare Ubuntu/WSL2 (`bun x playwright install-deps chromium`). A newer browser
# cached by another Playwright version does not satisfy the pinned revision.
.PHONY: e2e e2e-api e2e-ui e2e-coverage e2e-compose

e2e-api:
	cd e2e && bun run api/index.js

e2e-coverage:
	cd e2e && bun run api/index.js --coverage-only

e2e-ui:
	cd e2e && bun x playwright test --config playwright.config.js

e2e: e2e-api e2e-ui

# Deploy the documented standalone stack — docker compose, environment taken
# from .env.example — and run the suites against that container. Unlike `e2e`,
# this starts and stops its own project: isolated container names, volumes,
# image tag (agenthub-server:e2e) and host ports (3510/5440), and it never reads
# or writes the deployment's .env. See scripts/e2e-compose.sh for the switches.
e2e-compose:
	E2E_COMPOSE_SCOPE=$(or $(E2E_COMPOSE_SCOPE),all) ./scripts/e2e-compose.sh

vet:
	go vet ./...

fmt:
	gofmt -w ./cmd ./internal ./tests

# Show the build string the next binary will carry, e.g.
# "v0.2.0@1a2b3c4 +2 dirty | agent 1.20.0 | dsh 0.2.2-rc.2".
version:
	@printf '%s@%s' "$(VERSION)" "$(COMMIT)"; \
	if [ "$(DISTANCE)" != "0" ]; then printf ' +%s' "$(DISTANCE)"; fi; \
	if [ "$(DIRTY)" = "true" ]; then printf ' dirty'; fi; \
	printf ' | agent %s | dsh %s' "$(AGENT_VERSION)" "$(DSH_VERSION)"; \
	echo

# Build the image with the same stamp (see the VERSION / COMMIT / DISTANCE /
# DIRTY args in Dockerfile). Images are built from a clean checkout by CI, so
# DISTANCE / DIRTY default to 0 / false there.
# --network=host is what lets BUILD_PROXY's 127.0.0.1 resolve to the host.
docker-build:
	docker build --network=host \
	  --build-arg BUILD_PROXY=$(BUILD_PROXY) --build-arg GOPROXY=$(GOPROXY) \
	  --build-arg ALPINE_MIRROR=$(ALPINE_MIRROR) \
	  --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) \
	  --build-arg DISTANCE=$(DISTANCE) --build-arg DIRTY=$(DIRTY) \
	  --build-arg AGENT_VERSION=$(AGENT_VERSION) --build-arg DSH_VERSION=$(DSH_VERSION) \
	  -t agenthub:$(VERSION) .

# Same image, built through compose, with the git stamp forwarded (compose itself
# cannot read git metadata). The build runs on the bridge network, where a
# host-side BUILD_PROXY (127.0.0.1) does not resolve; the Dockerfile falls back
# to a direct download in that case, so this succeeds with or without a proxy.
compose-build:
	VERSION=$(VERSION) COMMIT=$(COMMIT) DISTANCE=$(DISTANCE) DIRTY=$(DIRTY) \
	AGENT_VERSION=$(AGENT_VERSION) DSH_VERSION=$(DSH_VERSION) \
	BUILD_PROXY=$(BUILD_PROXY) GOPROXY=$(GOPROXY) ALPINE_MIRROR=$(ALPINE_MIRROR) \
	docker compose build agenthub

# Start the composed stack and report what each published port answers. Compose
# has no post-up hook, so the summary is printed right after `up -d`
# (scripts/compose-ports.sh); `make ports` prints the same table later, and
# `docker compose up` (attached) shows it in the server log instead.
up:
	# --force-recreate so edits to .env always reach the container (Compose does
	# not reliably detect env_file content changes). NB: this target must NOT run
	# with DATABASE_URL exported — the top of this Makefile deliberately does not
	# export it, so `docker compose up` uses the .env file's DATABASE_URL
	# (postgres:5434) instead of a leaked localhost:5434.
	docker compose up -d --build --force-recreate
	@scripts/compose-ports.sh

# Port map of an already running stack: service → host → container → purpose.
ports:
	@scripts/compose-ports.sh

# Stop without losing data: everything lives in the agenthub-pgdata volume.
down:
	docker compose down

db-up:
	docker compose up -d postgres
	@echo "waiting for postgres on localhost:$(POSTGRES_PORT) (container + published port)"
	@for i in $$(seq 1 30); do \
		pg=0; hp=0; \
		docker compose exec -T postgres pg_isready -q -U agenthub -p $(POSTGRES_PORT) >/dev/null 2>&1 && pg=1; \
		bash -c 'exec 3<>/dev/tcp/127.0.0.1/$(POSTGRES_PORT)' 2>/dev/null && hp=1; \
		if [ "$$pg" = 1 ] && [ "$$hp" = 1 ]; then echo "postgres ready on localhost:$(POSTGRES_PORT)"; exit 0; fi; \
		sleep 1; \
	done; \
	echo "postgres not reachable on localhost:$(POSTGRES_PORT) after 30s"; \
	echo "container pg_isready=$$pg, host port=$$hp (hp=0 means the compose port publish is missing)"; \
	docker compose ps postgres; exit 1

db-down:
	docker compose down

db-psql:
	docker compose exec postgres psql -U agenthub -d agenthub -p $(POSTGRES_PORT)

web-install:
	cd $(WEB) && bun install

web-dev:
	cd $(WEB) && bun run dev

web-build: web-install
	cd $(WEB) && bun run build
	mkdir -p $(STATIC)

web-test: web-install
	cd $(WEB) && bunx vitest run

web-test-watch:
	cd $(WEB) && bunx vitest

# Source-level rendering/slop check (no browser needed). web-install keeps
# `bun x` on the lockfile-pinned devDependency instead of fetching @latest.
# The element-level pass (contrast, tiny-text) needs a running dev server plus
# a local Chrome/Edge: `cd web && bun run dev`, then `bun run audit:live`.
web-audit: web-install
	cd $(WEB) && bun run audit

# The /docs screen and docs/*.md are two renderings of the same two modules, so
# the markdown is generated rather than maintained by hand: move an endpoint in
# handlers.go, update docs-content.js, run this, and both views stay in step.
docs-md:
	bun scripts/gen-docs-md.mjs

clean:
	rm -rf bin $(STATIC) $(WEB)/dist coverage.out
