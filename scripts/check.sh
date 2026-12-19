#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

echo "==> go test ./..."
go test ./...

if [ -d web/node_modules ]; then
  echo "==> npm run build"
  (cd web && npm run build)
else
  echo "==> skipping frontend build (run: cd web && npm install)" >&2
fi

if [ -n "${NEXORA_TEST_DATABASE_URL:-}" ]; then
  echo "==> integration tests"
  go test -count=1 -tags=integration ./tests -v
else
  echo "==> skipping integration tests (set NEXORA_TEST_DATABASE_URL)" >&2
fi
