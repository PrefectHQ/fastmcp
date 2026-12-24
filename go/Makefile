# Every CI job runs one of these targets. `make check` runs all of them
# except `conformance`, `interop`, and `build-pinned`, which need Node, uv,
# or the network, so `make check` passing locally means the other CI jobs
# pass too. The test matrix in ../.github/workflows/go-ci.yml runs `go test` with
# TEST_FLAGS in a bash loop because the Windows runners have no make.

SHELL := bash
.SHELLFLAGS := -euo pipefail -c
.DEFAULT_GOAL := help

# The modules in this repository, as directories. `go ... ./...` never
# crosses into a nested module, even with a go.work file, so every Go target
# runs once in each of these directories and stops at the first that fails.
# The NESTED_MODULES variable in ../.github/workflows/go-ci.yml repeats the
# nested part of this list. `make modules-check` fails when they differ or
# when a go.mod outside tools/ is missing. tools/ holds only tool pins.
MODULES := . oauth otel openapi store/redis
NESTED_MODULES := $(filter-out .,$(MODULES))

# Each nested module reaches the root through a replace directive, not a
# go.work file. Turning workspaces off makes a local run see what CI sees,
# so a developer's go.work cannot hide a broken replace.
export GOWORK := off
# The interop tests run Python scripts that pin their own dependencies. Keep
# uv from applying the repository root's Python settings (pyproject.toml,
# .python-version) to them; the URL vectors need Python 3.13 or newer.
export UV_NO_CONFIG := 1
export UV_PYTHON ?= >=3.13

# each runs the shell commands in $(1) in every module directory, printing
# the module before its output.
each = for mod in $(MODULES); do echo "==> $$mod"; (cd "$$mod" && $(1)); done

# Go-based tools are pinned in tools/go.mod. A separate module keeps their
# dependencies out of the requirements that consumers of this library see.
# The path is absolute so that the tools run from inside nested modules.
TOOL := go tool -modfile=$(CURDIR)/tools/go.mod

TEST_FLAGS := -race -shuffle=on -count=1

# The store/redis tests need a Redis server: the one FASTMCP_TEST_REDIS_URL
# names, or one their TestMain starts with docker. With neither, outside
# CI, they skip, and REDIS_TESTS tells `cover` not to gate that module.
REDIS_TESTS := $(if $(or $(FASTMCP_TEST_REDIS_URL),$(CI),$(shell command -v docker)),run,skip)

# Minimum total statement coverage, in percent, across library packages,
# gated separately in each module. A module with no statements yet, such as
# a package skeleton, passes.
COVER_MIN := 100
# Each module writes its profile to this file in its own directory.
COVER_PROFILE := coverage.out

# Packages left out of the coverage total, as directories under a module
# root; each covers its subdirectories too. Every entry needs a reason here
# and a reviewer's approval.
#   examples: runnable programs that document the API. They are built and
#     vetted, and their own tests run, but they are not library code.
#   internal/conformance/cmd: a main that only starts the conformance
#     server and stops it on a signal. The server it starts is covered
#     through internal/conformance.
#   conformance/agent: the program that ../conformance runs, whose cases are
#     its tests.
COVER_EXCLUDE := examples internal/conformance/cmd conformance/agent

MODULE := github.com/PrefectHQ/fastmcp/go
empty :=
space := $(empty) $(empty)
comma := ,
# COVER_EXCLUDE as an alternation; each module's own path is put in front
# of it when its packages are listed.
COVER_EXCLUDE_ALT := ($(subst $(space),|,$(strip $(COVER_EXCLUDE))))(/|$$)

# typos is a Rust binary, so it cannot be a Go tool. It is downloaded into
# .bin/ at this version.
# renovate: datasource=github-releases depName=crate-ci/typos
TYPOS_VERSION := v1.53.0
TYPOS := .bin/typos-$(TYPOS_VERSION)

# SHA-256 of each typos release archive at TYPOS_VERSION. When TYPOS_VERSION
# changes, replace these with the digests GitHub reports for the new assets:
#   gh api repos/crate-ci/typos/releases/tags/<version> --jq '.assets[] | "\(.name) \(.digest)"'
TYPOS_SHA256_x86_64-unknown-linux-musl := e9f7ad767336661a22b4977e929bdb8fef3d3d1ddb630e0cace651058e762681
TYPOS_SHA256_aarch64-unknown-linux-musl := 836dc050ba38f728ec8ed35ecb6d47d2959a8a6a9f22003c2dac0e08e605f7e6
TYPOS_SHA256_x86_64-apple-darwin := 5324d78ad8e0ee0579e515fdfb473c5730b5c76ebbc3da99832f5c48bd08e3b2
TYPOS_SHA256_aarch64-apple-darwin := a4877e9ec7062dcd4115a65184c31452dbdc59f06e42c81e13a2230710d92717

.PHONY: help
help: ## List the targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F ':.*## ' '{printf "  %-12s %s\n", $$1, $$2}'

.PHONY: check
check: modules-check lint build test cover vuln tidy-check spell ## Run every check CI runs

.PHONY: modules-check
modules-check: ## Fail unless MODULES and CI list every module
	@# A module missing from MODULES is skipped by every target, and the
	@# root's ./... skips it too, so nothing would build or test it.
	@found=$$(find . \( -path './.*' -o -path ./tools -o -name node_modules \) -prune -o -name go.mod -print \
		| sed -E 's|^\./||; s|/?go\.mod$$||; s|^$$|.|' | sort | paste -sd' ' -); \
	listed=$$(printf '%s\n' $(MODULES) | sort | paste -sd' ' -); \
	ci=$$(sed -n -E 's/^  NESTED_MODULES: (.*)$$/. \1/p' ../.github/workflows/go-ci.yml | tr ' ' '\n' | sort | paste -sd' ' -); \
	if [ "$$found" != "$$listed" ] || [ "$$ci" != "$$listed" ]; then \
		echo "modules with a go.mod: $$found"; \
		echo "MODULES in the Makefile: $$listed"; \
		echo "modules in ci.yml: $$ci"; \
		exit 1; \
	fi

.PHONY: fmt
fmt: ## Format Go code with gofumpt and goimports, in every module
	$(call each,$(TOOL) golangci-lint fmt ./...)

.PHONY: lint
lint: ## Run golangci-lint and fail on unformatted code, in every module
	$(call each,$(TOOL) golangci-lint run ./... && $(TOOL) golangci-lint fmt --diff ./...)

.PHONY: build
build: ## Build and vet every package of every module, including examples
	$(call each,go build ./... && go vet ./...)

.PHONY: test
test: ## Run tests with the race detector in random order, in every module
	$(call each,go test $(TEST_FLAGS) ./...)

.PHONY: cover
cover: ## Run tests with coverage and fail below COVER_MIN in any module
	@# -coverpkg instruments every library package in every test binary, so
	@# a test in one package counts toward the packages it drives, and a
	@# package with no tests counts as uncovered instead of being skipped.
	@# Coverage is per module: a root package that only a nested module's
	@# tests reach does not count toward the root's gate.
	@# Without a Redis server the store/redis tests skip, so its gate is
	@# skipped too, with a message; see REDIS_TESTS.
	$(call each,mod_path=$$(go list -m); \
		pkgs=$$(go list ./... | { grep -v -E "^$$mod_path/$(COVER_EXCLUDE_ALT)" || true; } | paste -sd$(comma) -); \
		go test $(TEST_FLAGS) -covermode=atomic -coverpkg="$$pkgs" -coverprofile=$(COVER_PROFILE) ./... && \
		if [ "$$mod" = store/redis ] && [ "$(REDIS_TESTS)" = skip ]; then \
			echo "$$mod_path: coverage not gated: its tests skipped without FASTMCP_TEST_REDIS_URL or docker"; \
		else \
			$(MAKE) --no-print-directory -f $(CURDIR)/Makefile cover-gate COVER_MODULE="$$mod_path"; \
		fi)

.PHONY: cover-gate
cover-gate: ## Fail if the coverage in COVER_PROFILE is below COVER_MIN
	@# The gate counts statements from the profile and compares integers,
	@# because `go tool cover -func` rounds its total to one decimal place
	@# and would report 99.95% as 100.0%. The packages in
	@# COVER_EXCLUDE are not instrumented, so they are not in the profile.
	@# A module with no statements, such as a skeleton of doc.go files,
	@# passes, and the line says so.
	@awk -v min="$(COVER_MIN)" -v mod="$(or $(COVER_MODULE),$(MODULE))" ' \
		NR == 1 { next } \
		{ stmts[$$1] = $$2; if ($$3 > 0) hit[$$1] = 1 } \
		END { \
			for (b in stmts) { total += stmts[b]; if (b in hit) covered += stmts[b] } \
			if (total == 0) { printf "%s: total coverage: 0 of 0 statements (no code yet)\n", mod; exit 0 } \
			printf "%s: total coverage: %d of %d statements (%.3f%%, minimum %s%%)\n", mod, covered, total, 100 * covered / total, min; \
			if (covered * 100 < min * total) { \
				for (b in stmts) if (!(b in hit)) printf "uncovered: %s (%d statements)\n", b, stmts[b]; \
				print mod ": coverage is below the minimum"; exit 1 \
			} \
		}' $(COVER_PROFILE)

.PHONY: cover-html
cover-html: cover ## Open the root module's coverage report in a browser
	go tool cover -html=$(COVER_PROFILE)

.PHONY: vuln
vuln: ## Scan for known vulnerabilities in reachable code, in every module
	$(call each,$(TOOL) govulncheck ./...)

.PHONY: tidy
tidy: ## Tidy the go.mod file of every module and of tools/
	$(call each,go mod tidy)
	cd tools && go mod tidy

.PHONY: tidy-check
tidy-check: ## Fail if the go.mod or go.sum of any module or of tools/ is untidy
	$(call each,go mod tidy -diff)
	cd tools && go mod tidy -diff

# The version a nested module requires of the root before the root has a
# release that holds the packages it imports. Its replace directive is what
# builds it until then.
ROOT_PLACEHOLDER := v0.0.0-00010101000000-000000000000

# Each nested module's replace directive points at the root in this
# checkout, so the other targets build it against the root as it is now.
# Consumers ignore replace directives and get the root version the nested
# go.mod requires. This target builds a copy of each nested module with its
# replace dropped, so the requirement is checked as consumers see it. It
# downloads modules, so `check` does not run it; CI runs it as its own job.
.PHONY: build-pinned
build-pinned: ## Build each nested module against the root version it requires
	@# A module that requires the root at the placeholder version, which
	@# names no release, builds only through its replace directive, so it
	@# is skipped until the root is tagged and its require names that tag.
	tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	for mod in $(NESTED_MODULES); do \
		if (cd "$$mod" && go mod edit -print) | grep -Eq '^[[:space:]]*(require[[:space:]]+)?$(subst .,\.,$(MODULE)) $(ROOT_PLACEHOLDER)$$'; then \
			echo "skipping $$mod: requires unreleased root"; continue; \
		fi; \
		echo "==> $$mod (root as required)"; \
		mkdir -p "$$tmp/$$mod"; cp -R "$$mod/." "$$tmp/$$mod"; \
		(cd "$$tmp/$$mod" && go mod edit -dropreplace=$(MODULE) && GOFLAGS=-mod=mod go build ./...); \
	done

.PHONY: spell
spell: $(TYPOS) ## Check spelling in code and prose
	$(TYPOS)

$(TYPOS):
	@mkdir -p .bin
	@case "$$(uname -s)-$$(uname -m)" in \
		Linux-x86_64) target=x86_64-unknown-linux-musl; want=$(TYPOS_SHA256_x86_64-unknown-linux-musl) ;; \
		Linux-aarch64 | Linux-arm64) target=aarch64-unknown-linux-musl; want=$(TYPOS_SHA256_aarch64-unknown-linux-musl) ;; \
		Darwin-x86_64) target=x86_64-apple-darwin; want=$(TYPOS_SHA256_x86_64-apple-darwin) ;; \
		Darwin-arm64) target=aarch64-apple-darwin; want=$(TYPOS_SHA256_aarch64-apple-darwin) ;; \
		*) echo "no typos build for $$(uname -s)-$$(uname -m); install typos $(TYPOS_VERSION) yourself" >&2; exit 1 ;; \
	esac; \
	url=https://github.com/crate-ci/typos/releases/download/$(TYPOS_VERSION)/typos-$(TYPOS_VERSION)-$$target.tar.gz; \
	archive=.bin/typos-$(TYPOS_VERSION)-$$target.tar.gz; \
	echo "downloading $$url"; \
	curl -fsSL -o "$$archive" "$$url"; \
	if command -v sha256sum >/dev/null; then got=$$(sha256sum "$$archive" | cut -d' ' -f1); \
	else got=$$(shasum -a 256 "$$archive" | cut -d' ' -f1); fi; \
	if [ "$$got" != "$$want" ]; then \
		echo "checksum mismatch for $$archive: got $$got, want $$want" >&2; rm -f "$$archive"; exit 1; \
	fi; \
	tar -xzf "$$archive" -C .bin ./typos; \
	rm -f "$$archive"; \
	mv .bin/typos $@

# The MCP conformance suite runs with npx at this version. It needs Node and
# network access, so `check` does not run it; CI runs it as its own job.
# renovate: datasource=npm depName=@modelcontextprotocol/conformance
CONFORMANCE_VERSION := 0.2.0-alpha.12

.PHONY: conformance
conformance: conformance-authorization ## Run the MCP conformance suite against internal/conformance and oauth
	go build -o .bin/conformance-server ./internal/conformance/cmd
	conformance/run.sh .bin/conformance-server @modelcontextprotocol/conformance@$(CONFORMANCE_VERSION) conformance/expected-failures.yml

# The suite's authorization server scenarios,
# authorization-server-metadata-endpoint and authorization-code-grant, run
# against an in-memory oauth.Provider. Both must pass.
.PHONY: conformance-authorization
conformance-authorization: ## Run the conformance suite's authorization server scenarios against oauth
	cd oauth && go run ./internal/conformance/cmd @modelcontextprotocol/conformance@$(CONFORMANCE_VERSION)

# The interop tests start Python FastMCP with `uv run --script`, which
# installs the versions pinned in interop/testdata/skills_python.py,
# interop/testdata/store_python.py, oauth/testdata/vectors.py,
# openapi/testdata/golden.py, and otel/testdata/otel_python.py. They need
# uv and network access, and
# the store/redis ones a Redis server, so they are behind the interop build
# tag and `check` does not run them; CI runs them as their own job.
.PHONY: interop
interop: ## Run the interop tests against Python FastMCP (needs uv and Redis or docker)
	go test -tags interop -race -count=1 ./interop/...
	cd store/redis && go test -tags interop -race -count=1 -run Python ./...
	cd oauth && go test -tags interop -race -count=1 -run Python ./...
	cd otel && go test -tags interop -race -count=1 -run Python ./...
	cd openapi && go test -tags interop -race -count=1 -run LivePython ./...

.PHONY: clean
clean: ## Remove build and coverage output
	rm -rf .bin
	$(call each,rm -f $(COVER_PROFILE))
