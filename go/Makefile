# Every CI job runs one of these targets. `make check` runs all of them
# except `conformance` and `interop`, which need Node and uv, so `make check`
# passing locally means the other CI jobs pass too. The test matrix in
# .github/workflows/ci.yml runs `go test` with TEST_FLAGS directly, because
# the Windows runners have no make.

SHELL := bash
.SHELLFLAGS := -euo pipefail -c
.DEFAULT_GOAL := help

# Go-based tools are pinned in tools/go.mod. A separate module keeps their
# dependencies out of the requirements that consumers of this library see.
TOOL := go tool -modfile=tools/go.mod

TEST_FLAGS := -race -shuffle=on -count=1

# Minimum total statement coverage, in percent, across library packages.
COVER_MIN := 100
COVER_PROFILE := coverage.out

# Packages left out of the coverage total, as directories under the module
# root; each covers its subdirectories too. Every entry needs a reason here
# and a reviewer's approval.
#   examples: runnable programs that document the API. They are built and
#     vetted, and their own tests run, but they are not library code.
#   internal/conformance/cmd: a main that only starts the conformance
#     server and stops it on a signal. The server it starts is covered
#     through internal/conformance.
COVER_EXCLUDE := examples internal/conformance/cmd

MODULE := github.com/prefectlabs/fastmcp-go
empty :=
space := $(empty) $(empty)
COVER_EXCLUDE_RE := ^$(MODULE)/($(subst $(space),|,$(strip $(COVER_EXCLUDE))))(/|$$)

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
check: lint build test cover vuln tidy-check actionlint spell ## Run every check CI runs

.PHONY: fmt
fmt: ## Format Go code with gofumpt and goimports
	$(TOOL) golangci-lint fmt ./...

.PHONY: lint
lint: ## Run golangci-lint and fail on unformatted code
	$(TOOL) golangci-lint run ./...
	$(TOOL) golangci-lint fmt --diff ./...

.PHONY: build
build: ## Build and vet every package, including examples
	go build ./...
	go vet ./...

.PHONY: test
test: ## Run tests with the race detector in random order
	go test $(TEST_FLAGS) ./...

.PHONY: cover
cover: ## Run tests with coverage and fail below COVER_MIN
	@# -coverpkg instruments every library package in every test binary, so
	@# a test in one package counts toward the packages it drives, and a
	@# package with no tests counts as uncovered instead of being skipped.
	pkgs=$$(go list ./... | grep -v -E '$(COVER_EXCLUDE_RE)' | paste -sd, -); \
	go test $(TEST_FLAGS) -covermode=atomic -coverpkg="$$pkgs" -coverprofile=$(COVER_PROFILE) ./...
	@$(MAKE) --no-print-directory cover-gate

.PHONY: cover-gate
cover-gate: ## Fail if the coverage in COVER_PROFILE is below COVER_MIN
	@# The gate counts statements from the profile and compares integers,
	@# because `go tool cover -func` rounds its total to one decimal place
	@# and would report 99.95% as 100.0%. The packages in
	@# COVER_EXCLUDE are not instrumented, so they are not in the profile.
	@awk -v min="$(COVER_MIN)" ' \
		NR == 1 { next } \
		{ stmts[$$1] = $$2; if ($$3 > 0) hit[$$1] = 1 } \
		END { \
			for (b in stmts) { total += stmts[b]; if (b in hit) covered += stmts[b] } \
			if (total == 0) { print "no statements in the coverage profile"; exit 1 } \
			printf "total coverage: %d of %d statements (%.3f%%, minimum %s%%)\n", covered, total, 100 * covered / total, min; \
			if (covered * 100 < min * total) { print "coverage is below the minimum"; exit 1 } \
		}' $(COVER_PROFILE)

.PHONY: cover-html
cover-html: cover ## Open the coverage report in a browser
	go tool cover -html=$(COVER_PROFILE)

.PHONY: vuln
vuln: ## Scan for known vulnerabilities in reachable code
	$(TOOL) govulncheck ./...

.PHONY: tidy
tidy: ## Tidy both go.mod files
	go mod tidy
	cd tools && go mod tidy

.PHONY: tidy-check
tidy-check: ## Fail if either go.mod or go.sum is untidy
	go mod tidy -diff
	cd tools && go mod tidy -diff

.PHONY: actionlint
actionlint: ## Lint the GitHub Actions workflows
	$(TOOL) actionlint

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
conformance: ## Run the MCP conformance suite against internal/conformance
	go build -o .bin/conformance-server ./internal/conformance/cmd
	conformance/run.sh .bin/conformance-server @modelcontextprotocol/conformance@$(CONFORMANCE_VERSION) conformance/expected-failures.yml

# The interop tests start Python FastMCP with `uv run --script`, which
# installs the version pinned in interop/testdata/skills_python.py. They
# need uv and network access, so they are behind the interop build tag and
# `check` does not run them; CI runs them as their own job.
.PHONY: interop
interop: ## Run the skills interop tests against Python FastMCP (needs uv)
	go test -tags interop -race -count=1 ./interop/...

.PHONY: clean
clean: ## Remove build and coverage output
	rm -rf .bin $(COVER_PROFILE)
