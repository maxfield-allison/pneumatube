# Pneumatube - Makefile

.PHONY: all build test test-scripts fuzz soak lint lint-python security notices check-notices deno-notices check-deno-notices check-monty-notices tools deno monty docker dev fake clean help

GOLANGCI_LINT_VERSION := v2.13.2
GOVULNCHECK_VERSION := v1.8.0
# Use the same Go for installing the linter and for the packages it loads.
GO_TOOLCHAIN := $(shell awk '$$1 == "toolchain" { print $$2 }' go.mod)
GO_ENV := GOTOOLCHAIN=$(GO_TOOLCHAIN)
GO := $(GO_ENV) go
GO_BIN = $(shell bin=$$($(GO) env GOBIN) && \
	if [ -n "$$bin" ]; then printf '%s' "$$bin"; \
	else gopath=$$($(GO) env GOPATH) && printf '%s/bin' "$${gopath%%:*}"; fi)
BINARY_NAME := pneumatube
CMD_PATH := ./cmd/pneumatube
# The version script reads internal/version and identifies development checkouts.
VERSION ?= $(shell sh scripts/version.sh)
ifeq ($(strip $(VERSION)),)
$(error could not resolve a build version)
endif
LDFLAGS := -ldflags "-s -w -X github.com/maxfield-allison/pneumatube/internal/version.Version=$(VERSION)"
IMAGE_PREFIX ?= pneumatube
IMAGE_TAG ?= dev
# How long `make fuzz` runs each fuzz target, as a go test -fuzztime value.
FUZZTIME ?= 10s
# The soak run: how long, with how many client sessions, and how many scripts may run at once
# (empty means as many as there are sessions).
DURATION ?= 2m
SESSIONS ?= 16
SLOTS ?=

# Deno runs the TypeScript and JavaScript scripts. The version is pinned because the sandbox
# behavior was verified against it, and each archive is checked against the SHA-256 recorded
# here. To move the pin: change the version, download the four archives from the official
# release page, record their hashes below, update the Linux notices (docs/release.md),
# and rerun the escape tests in internal/runner.
DENO_VERSION := 2.9.8
DENO_URL := https://github.com/denoland/deno/releases/download/v$(DENO_VERSION)
DENO_BIN := .tools/deno
DENO_PLATFORM := $(shell uname -s)-$(shell uname -m)
ifeq ($(DENO_PLATFORM),Linux-x86_64)
DENO_TARGET := x86_64-unknown-linux-gnu
DENO_SHA256 := e890975bc2549807bbcc0b584ffafda72cc7c93349dd99c80483dd784f6c4609
else ifeq ($(DENO_PLATFORM),Linux-aarch64)
DENO_TARGET := aarch64-unknown-linux-gnu
DENO_SHA256 := d49596c20b9788cf8f5d8ddf644103d4bde56ed239753f0bdb92ba9361d51905
else ifeq ($(DENO_PLATFORM),Darwin-x86_64)
DENO_TARGET := x86_64-apple-darwin
DENO_SHA256 := 4b2f5edd2639b7470f034238b321d7002d8dfb4726d8558f52c17afac370eb2c
else ifeq ($(DENO_PLATFORM),Darwin-arm64)
DENO_TARGET := aarch64-apple-darwin
DENO_SHA256 := 9f0bf660393da2eaff044cdc7444cb08c73f235849b61d224d825a194ce7c98e
endif

# Monty runs the Python scripts, hosted by a small Python program. The version is pinned for the
# same reason as Deno. requirements-monty.txt holds the exact pin and the SHA-256 of every file
# pip may install; a test keeps this version, that file and the Go constant equal. To move the
# pin, follow the header of requirements-monty.txt.
MONTY_VERSION := 1.7.0
MONTY_VENV := .tools/monty-venv
MONTY_PYTHON := $(MONTY_VENV)/bin/python
# The interpreter that creates the environment: any CPython 3.11 or newer.
PYTHON ?= python3
RUFF_VERSION := 0.16.5

# Make recipes opt in to the pinned development engines when present. An explicit
# environment setting takes precedence, and direct CLI invocations use normal discovery.
export PNEUMATUBE_DENO ?= $(if $(wildcard $(DENO_BIN)),$(abspath $(DENO_BIN)))
export PNEUMATUBE_PYTHON ?= $(if $(wildcard $(MONTY_PYTHON)),$(abspath $(MONTY_PYTHON)))

## all: Run lint, test and build (default target)
all: lint test build

## build: Compile the binary
build:
	$(GO) build -buildvcs=false $(LDFLAGS) -o $(BINARY_NAME) $(CMD_PATH)

## test: Run unit tests with the race detector
test:
	$(GO) test -race ./...

## test-scripts: Run the release and packaging script tests
test-scripts:
	$(PYTHON) -m unittest discover -s scripts

## fuzz: Run every fuzz target for FUZZTIME each (default 10s); a failing input is saved under testdata/fuzz
fuzz:
	@set -e; \
	pkgs=$$($(GO) list -buildvcs=false ./...); \
	for pkg in $$pkgs; do \
		listing=$$($(GO) test -list '^Fuzz' $$pkg); \
		for name in $$(printf '%s\n' "$$listing" | grep '^Fuzz' || true); do \
			echo "== $$pkg $$name"; \
			$(GO) test -run '^$$' -fuzz "^$$name\$$" -fuzztime $(FUZZTIME) $$pkg; \
		done; \
	done

## soak: Drive serve with SESSIONS client sessions for DURATION and report latency, errors and leaks (Linux; needs Deno)
soak:
	PNEUMATUBE_SOAK=1 PNEUMATUBE_SOAK_DURATION=$(DURATION) PNEUMATUBE_SOAK_SESSIONS=$(SESSIONS) $(if $(SLOTS),PNEUMATUBE_SOAK_SLOTS=$(SLOTS)) \
		$(GO) test -count=1 -timeout 0 -run '^TestSoak' -v ./cmd/pneumatube/

## lint: Run golangci-lint
lint:
	$(GO_ENV) "$(GO_BIN)/golangci-lint" run ./...

# The Python files `make lint-python` checks.
PYTHON_SOURCES := internal/runner/runner.py internal/runner/cpython/guest.py scripts

## lint-python: Check the Python runner programs with ruff (needs uvx or pipx)
lint-python:
	@if command -v uvx >/dev/null 2>&1; then runner="uvx ruff@$(RUFF_VERSION)"; \
	elif command -v pipx >/dev/null 2>&1; then runner="pipx run ruff==$(RUFF_VERSION)"; \
	else echo "lint-python needs uvx or pipx to run ruff $(RUFF_VERSION)" >&2; exit 1; fi; \
	set -e; $$runner format --check $(PYTHON_SOURCES); \
	$$runner check $(PYTHON_SOURCES)

## security: Run govulncheck
security:
	$(GO_ENV) "$(GO_BIN)/govulncheck" ./...

## notices: Generate THIRD_PARTY_NOTICES from linked Go and reviewed image components
notices:
	$(GO_ENV) $(PYTHON) scripts/notices.py

## check-notices: Reject stale notices or components whose licenses need review
check-notices: check-deno-notices check-monty-notices
	$(GO_ENV) $(PYTHON) scripts/notices.py --check

## deno-notices: Refresh the Linux Deno Cargo notices from the pinned upstream tag
deno-notices:
	$(PYTHON) scripts/deno_notices.py --generate

## check-deno-notices: Check committed Deno notices against the Linux pins offline
check-deno-notices:
	$(PYTHON) scripts/deno_notices.py

## check-monty-notices: Check committed Monty notices against the image inputs offline
check-monty-notices:
	$(PYTHON) scripts/monty_notices.py

## tools: Install the pinned linter, vulnerability scanner, Deno and Monty
tools: deno monty
	$(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	$(GO) install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

## deno: Download the pinned Deno into .tools/, verifying its checksum
deno:
	@if [ -x $(DENO_BIN) ] && $(DENO_BIN) --version 2>/dev/null | head -n 1 | grep -q '^deno $(DENO_VERSION) '; then \
		echo "$(DENO_BIN) is already deno $(DENO_VERSION)"; \
	elif [ -z "$(DENO_TARGET)" ]; then \
		echo "no pinned Deno archive for $(DENO_PLATFORM); install deno $(DENO_VERSION) and set PNEUMATUBE_DENO" >&2; exit 1; \
	else \
		set -e; \
		mkdir -p .tools; \
		curl --fail --silent --show-error --location --output .tools/deno.zip "$(DENO_URL)/deno-$(DENO_TARGET).zip"; \
		if command -v sha256sum >/dev/null 2>&1; then sum=$$(sha256sum .tools/deno.zip | cut -d ' ' -f 1); else sum=$$(shasum -a 256 .tools/deno.zip | cut -d ' ' -f 1); fi; \
		if [ "$$sum" != "$(DENO_SHA256)" ]; then rm -f .tools/deno.zip; echo "deno archive checksum mismatch: got $$sum, want $(DENO_SHA256)" >&2; exit 1; fi; \
		unzip -o -q .tools/deno.zip deno -d .tools; \
		rm -f .tools/deno.zip; \
		chmod 0755 $(DENO_BIN); \
		echo "installed $(DENO_BIN): $$($(DENO_BIN) --version | head -n 1)"; \
	fi

## monty: Install the pinned pydantic-monty into .tools/monty-venv, checking every file's hash
monty:
	@if [ -x $(MONTY_PYTHON) ] && [ "$$($(MONTY_PYTHON) -I -c 'import pydantic_monty; print(pydantic_monty.__version__)' 2>/dev/null)" = "$(MONTY_VERSION)" ]; then \
		echo "$(MONTY_VENV) already has pydantic-monty $(MONTY_VERSION)"; \
	else \
		set -e; \
		if ! $(PYTHON) -c 'import sys, venv; sys.exit(sys.version_info < (3, 11))' 2>/dev/null; then \
			echo "make monty needs Python 3.11 or newer with the venv module; set PYTHON to one" >&2; exit 1; \
		fi; \
		$(PYTHON) -m venv --clear $(MONTY_VENV); \
		$(MONTY_PYTHON) -m pip install --quiet --disable-pip-version-check --require-hashes --only-binary :all: -r requirements-monty.txt; \
		echo "installed $(MONTY_VENV): pydantic-monty $$($(MONTY_PYTHON) -I -c 'import pydantic_monty; print(pydantic_monty.__version__)')"; \
	fi

## docker: Build the runners, dispatcher and fake upstream images (IMAGE_PREFIX and IMAGE_TAG name them)
docker:
	docker build --target runner --build-arg VERSION=$(VERSION) --tag $(IMAGE_PREFIX)-runner:$(IMAGE_TAG) .
	docker build --target runner-python --build-arg VERSION=$(VERSION) --tag $(IMAGE_PREFIX)-runner-python:$(IMAGE_TAG) .
	docker build --file deploy/cpython/Dockerfile --target runner-cpython --build-arg VERSION=$(VERSION) --tag $(IMAGE_PREFIX)-runner-cpython:$(IMAGE_TAG) .
	docker build --target dispatcher --build-arg VERSION=$(VERSION) --tag $(IMAGE_PREFIX)-dispatcher:$(IMAGE_TAG) .
	docker build --target fake-upstream --build-arg VERSION=$(VERSION) --tag $(IMAGE_PREFIX)-fake-upstream:$(IMAGE_TAG) .

## dev: Run from source
dev:
	$(GO) run -buildvcs=false $(LDFLAGS) $(CMD_PATH)

## fake: Serve the bundled fake MCP server on 127.0.0.1:8099 for trying inspect and run
fake:
	$(GO) run ./cmd/fakemcp

## clean: Remove build artifacts
clean:
	rm -f $(BINARY_NAME) coverage.out

## help: Show available targets
help:
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/^## //'
