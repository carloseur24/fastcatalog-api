# ADR 0005: Go version and tooling

Status: accepted (2026-11-07)

## Context

The module started on Go 1.22.2. By November 2026 that toolchain is
end-of-life and `govulncheck` reported reachable standard-library CVEs. The
project also had no formatter, linter or CI gate.

## Decision

- Language version: `go 1.25.0`; toolchain pinned with
  `toolchain go1.26.12` (standard-library security patch level).
- `github.com/jackc/pgx/v5` v5.9.2 and `golang.org/x/text` v0.41.0 for their
  security fixes.
- Formatting: `gofmt` + `goimports` with local prefix
  `github.com/carloseur24/fastcatalog-api`, run via golangci-lint v2.15.0.
- Linting: curated set in `.golangci.yml`; no blanket exclusions. Temporary
  waivers must be narrow, commented, owned and expiring.
- CI: PostgreSQL 16 service, `go mod tidy` diff check, formatting, vet, lint,
  race tests, `govulncheck`.
- A toolchain upgrade is a separate prerequisite change, never mixed with
  behaviour changes.

## Consequences

- The repository is green on a supported toolchain.
- `make ci` reproduces the CI gate locally.
- The `go` directive stays the minimum language version; the `toolchain` line
  selects the patched compiler.
