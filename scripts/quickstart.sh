#!/usr/bin/env bash
# Build and run Nexora natively (without Docker).
#
# Requirements:
#   - Go 1.27+, Node.js 24+/npm, Git, and a reachable PostgreSQL database.
#   - Existing PostgreSQL role/database (defaults: nexora/nexora @ localhost:5432/nexora_dev).
#     Create them with:
#       psql -U postgres -c "CREATE USER nexora WITH PASSWORD 'nexora' CREATEDB;"
#       psql -U postgres -c "CREATE DATABASE nexora_dev OWNER nexora;"
#
# Environment overrides:
#   NEXORA_DATABASE_URL  postgres://nexora:nexora@127.0.0.1:5432/nexora_dev?sslmode=disable
#   NEXORA_EXTERNAL_URL  http://localhost:8080
#   NEXORA_LISTEN_ADDR   127.0.0.1:8080
#   NEXORA_DATA_DIR      ./data
#   NEXORA_CONFIG        path to a JSON config (defaults to configs/nexora.local.json if present)
#
# Usage:
#   ./scripts/quickstart.sh                 # build and start
#   ./scripts/quickstart.sh --build-only    # build UI + binary only
set -euo pipefail

cd "$(dirname "$0")/.."

BUILD_ONLY=0
for arg in "$@"; do
  case "$arg" in
    --build-only) BUILD_ONLY=1 ;;
    -h|--help)
      sed -n '1,22p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "Unknown option: $arg (try --help)" >&2
      exit 2
      ;;
  esac
done

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "Missing required command: $1" >&2
    exit 1
  fi
}

need go
need node
need npm
need git

if [ ! -d web/node_modules ]; then
  echo "==> Installing frontend dependencies (npm ci)"
  (cd web && npm ci --no-audit --no-fund)
fi

echo "==> Building frontend"
(cd web && npm run build)

mkdir -p bin
BIN="bin/nexora"
case "$(uname -s 2>/dev/null || echo unknown)" in
  MINGW*|MSYS*|CYGWIN*) BIN="bin/nexora.exe" ;;
esac

echo "==> Building Nexora binary ($BIN)"
go build -trimpath -o "$BIN" ./cmd/nexora

if [ "$BUILD_ONLY" -eq 1 ]; then
  echo "Built $BIN"
  exit 0
fi

export NEXORA_EXTERNAL_URL="${NEXORA_EXTERNAL_URL:-http://localhost:8080}"
export NEXORA_LISTEN_ADDR="${NEXORA_LISTEN_ADDR:-127.0.0.1:8080}"
export NEXORA_DATA_DIR="${NEXORA_DATA_DIR:-./data}"
export NEXORA_DATABASE_URL="${NEXORA_DATABASE_URL:-postgres://nexora:nexora@127.0.0.1:5432/nexora_dev?sslmode=disable}"
mkdir -p "$NEXORA_DATA_DIR"

CONFIG="${NEXORA_CONFIG:-configs/nexora.local.json}"
if [ -f "$CONFIG" ]; then
  echo "==> Using config: $CONFIG (environment variables override file values)"
  START_ARGS=(--config "$CONFIG")
else
  echo "==> No config file at $CONFIG; using environment variables and defaults"
  START_ARGS=()
fi

cat <<EOF
==> Starting Nexora
    URL:        $NEXORA_EXTERNAL_URL
    Listen:     $NEXORA_LISTEN_ADDR
    Data dir:   $NEXORA_DATA_DIR
    Database:   ${NEXORA_DATABASE_URL%%\?*}
EOF

set +e
"$BIN" "${START_ARGS[@]}"
code=$?
set -e
if [ "$code" -ne 0 ]; then
  cat >&2 <<'EOF'

Nexora exited with an error.
Checklist:
  - Is PostgreSQL running and reachable?
  - Does NEXORA_DATABASE_URL point to an existing database/user?
  - Is Git installed with git-http-backend in `git --exec-path`?
If you prefer an all-in-one local setup with PostgreSQL:
  docker compose up --build -d
EOF
fi
exit "$code"
