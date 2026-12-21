GO ?= go
GOLANGCI_LINT ?= golangci-lint
GOVULNCHECK ?= govulncheck

# Throwaway cluster used by `make test`. Never point this at production.
TEST_DATABASE_URL ?= postgres://postgres@/fastcatalog_test?host=/tmp/opencode/pgsock&port=55432

.PHONY: build fmt fmt-check vet lint test test-race vuln ci tidy-check \
	migrate-up migrate-down migrate-status run

build:
	$(GO) build -o bin/fastcatalogd ./cmd/fastcatalogd
	$(GO) build -o bin/fastcatalog-migrate ./cmd/fastcatalog-migrate

fmt:
	$(GOLANGCI_LINT) fmt

# Fail if any file would change under gofmt/goimports.
fmt-check:
	$(GOLANGCI_LINT) fmt --diff

vet:
	$(GO) vet ./...

lint:
	$(GOLANGCI_LINT) run ./...

test:
	TEST_DATABASE_URL="$(TEST_DATABASE_URL)" $(GO) test -p 1 ./...

test-race:
	TEST_DATABASE_URL="$(TEST_DATABASE_URL)" $(GO) test -race -p 1 ./...

vuln:
	$(GOVULNCHECK) ./...

cover:
	TEST_DATABASE_URL="$(TEST_DATABASE_URL)" bash scripts/coverage-gate.sh

# CI also runs `go mod tidy` and fails on a diff; this target reproduces that
# check locally without leaving the module dirty.
tidy-check:
	$(GO) mod tidy
	git diff --exit-code go.mod go.sum

ci: fmt-check vet lint test-race vuln cover

migrate-up:
	bash -c 'set -a; [ -f .env ] && . .env; set +a; $(GO) run ./cmd/fastcatalog-migrate up'

migrate-down:
	bash -c 'set -a; [ -f .env ] && . .env; set +a; $(GO) run ./cmd/fastcatalog-migrate down'

migrate-status:
	bash -c 'set -a; [ -f .env ] && . .env; set +a; $(GO) run ./cmd/fastcatalog-migrate status'

run:
	bash -c 'set -a; [ -f .env ] && . .env; set +a; $(GO) run ./cmd/fastcatalogd'
