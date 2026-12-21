#!/usr/bin/env bash
set -e
cd "$(dirname "$0")"

if [ -f .env ]; then
  set -a
  source .env
  set +a
fi

# Clean up any previous fastcatalogd process if still running
pkill -f 'bin/fastcatalogd|cmd/fastcatalogd' 2>/dev/null || true
sleep 0.5

echo "🚀 Starting fastcatalogd on ${FC_HTTP_ADDR:-127.0.0.1:8080}..."
go run ./cmd/fastcatalogd
