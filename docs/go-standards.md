# Go standards

This repository follows standard Go practice. The rules below are the review
baseline and the automated gates that enforce it.

## 1. Written baseline

- [Effective Go](https://go.dev/doc/effective_go)
- [Go Code Review Comments](https://go.dev/wiki/CodeReviewComments)
- The standard library first: no web framework, no ORM, no dependency that
  replaces a few lines of explicit code.
- Package comments state the package's responsibility. Exported identifiers
  have doc comments.
- Errors are wrapped with `%w` and classified with `errors.Is`/`errors.As`;
  callers decide the HTTP mapping, not the data layer.

## 2. Formatting

- Canonical formatting is `gofmt` plus `goimports` with the module prefix
  `github.com/carloseur24/fastcatalog-api` grouped as the local section.
- `make fmt` rewrites files; `make fmt-check` fails if a rewrite would occur.
- `.editorconfig` pins UTF-8, LF, tabs for Go, a final newline and no trailing
  whitespace.
- Stricter optional formatters (`gofumpt`, `gci`, `golines`) are not adopted.
  They would create churn without changing correctness.

## 3. Static analysis

Configuration lives in `.golangci.yml` (schema version 2). The pinned release is
recorded in `.golangci-lint-version` and installed by CI.

Initial curated set:

| Linter | Why |
| --- | --- |
| `govet` | Standard correctness checks |
| `errcheck` | Unhandled errors |
| `staticcheck` | Bugs, simplifications, style |
| `ineffassign` | Dead assignments |
| `unused` | Unused code |
| `bodyclose` | Unclosed HTTP response bodies |
| `noctx` | Requests and queries without a context |
| `rowserrcheck` | Ignored `rows.Err()` |
| `sqlclosecheck` | Unclosed SQL rows |
| `errorlint` | Brittle error comparisons |
| `exhaustive` | Incomplete enum switches |
| `gocritic` | High-signal correctness and style diagnostics |
| `gosec` | Security-sensitive patterns |
| `misspell` | Spelling in comments and strings |
| `nilerr` | Returning nil after a non-nil error |
| `unparam` | Parameters that are always the same value |
| `unconvert` | Redundant conversions |
| `wastedassign` | Assignments that are never read |

Policy:

- No blanket `issues.exclude-use-default` and no whole-linter disables.
- A temporary waiver is a narrow `linters.exclusions.rules` entry with a
  reason, an owner and an expiry date in a comment. An unexpired waiver is a
  bug, not a configuration preference.
- New linters are added one at a time together with the fixes they require.

## 4. Tests

- Unit tests live beside the code; database integration tests use
  `internal/testdb.DSN(t)`.
- Database tests skip locally when `TEST_DATABASE_URL` is unset. When
  `CI=true`, a missing URL is a hard failure: a silently skipped suite is not a
  green suite.
- `make test` runs `go test -p 1 ./...` because packages share one test
  database and truncate it between tests.
- `make test-race` is the CI gate. Concurrency-sensitive code (invoices,
  folios, stock) must be exercised under `-race`.

## 5. Go version and toolchain

- The module's `go` directive in `go.mod` is the source of truth; CI reads it
  with `actions/setup-go`'s `go-version-file`.
- **Security prerequisite (Phase 1):** the module language version moved from
  `1.22.2` to `1.25.0`, and `toolchain go1.26.12` is pinned, because Go 1.22 is
  end-of-life and `govulncheck` found reachable standard-library CVEs (patched
  in Go 1.26.11/1.26.12). This change is toolchain-only and must not be mixed
  with behaviour changes.
- `github.com/jackc/pgx/v5` moved to v5.9.2 and `golang.org/x/text` to v0.41.0
  for the same reason (fixed security advisories, no API migration needed).
- The `go` directive still expresses the minimum language version; the
  `toolchain` line selects the patched compiler that CI and local runs actually
  use. Future language-version upgrades remain separate changes.
- Tool-only dependencies (golangci-lint, govulncheck) may be built with a newer
  toolchain; they do not change the module's `go` directive.

## 6. Security

- `govulncheck ./...` must report no reachable vulnerabilities.
- No credential, token or private key is committed. `.env` is local only;
  `.env.example` contains names and placeholders.
- SQL is parameterized. The only dynamic SQL is migration DDL and controlled
  identifiers, both reviewed explicitly.

## 7. Commands

| Command | Purpose |
| --- | --- |
| `make build` | Build both binaries into `bin/` |
| `make fmt` | Apply gofmt + goimports |
| `make fmt-check` | Fail on any formatting difference |
| `make vet` | `go vet ./...` |
| `make lint` | `golangci-lint run ./...` |
| `make test` | Tests against `TEST_DATABASE_URL` |
| `make test-race` | Race-enabled test gate |
| `make vuln` | `govulncheck ./...` |
| `make ci` | All of the above gates in CI order |
| `make tidy-check` | `go mod tidy` must leave no diff |
