#!/usr/bin/env bash
# Coverage gate: every listed context must keep at least 70% statement coverage.
# Clients live in the billing context (internal/billing), so there is no
# separate internal/clients package.
set -euo pipefail

threshold="${COVERAGE_THRESHOLD:-70}"
packages=(
  ./internal/product
  ./internal/billing
  ./internal/stock
  ./internal/auth
  ./internal/settings
  ./internal/audit
  ./internal/jobs
  ./internal/catalog
  ./internal/sync
)

fail=0
for pkg in "${packages[@]}"; do
  output="$(go test -cover "$pkg" 2>&1 | tail -1)"
  pct="$(printf '%s' "$output" | sed -n 's/.*coverage: \([0-9.]*\)%.*/\1/p')"
  if [[ -z "$pct" ]]; then
    echo "FAIL $pkg (no coverage reported)"
    fail=1
    continue
  fi
  if awk -v got="$pct" -v want="$threshold" 'BEGIN { exit !(got < want) }'; then
    echo "FAIL $pkg ${pct}% < ${threshold}%"
    fail=1
  else
    echo "ok   $pkg ${pct}%"
  fi
done

exit "$fail"
