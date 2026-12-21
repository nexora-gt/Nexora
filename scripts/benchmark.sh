#!/usr/bin/env bash
# Lightweight local process/health sampler for Nexora or Nexora Relay on Linux.
# Usage:
#   ./scripts/benchmark.sh
#   BASE_URL=http://127.0.0.1:19090 PROCESS_NAME=nexora-relay ./scripts/benchmark.sh
#   PIDS="123 456" PROCESS_NAME=postgres ./scripts/benchmark.sh
set -euo pipefail

BASE_URL="${BASE_URL:-http://127.0.0.1:18080}"
HEALTH_PATH="${HEALTH_PATH:-/healthz}"
PROCESS_NAME="${PROCESS_NAME:-nexora}"
DURATION="${DURATION:-30}"
INTERVAL="${INTERVAL:-1}"
TIMEOUT="${TIMEOUT:-5}"

if ! command -v curl >/dev/null 2>&1; then
  echo "curl is required" >&2
  exit 1
fi
if [ ! -r /proc/self/stat ]; then
  echo "This script reads /proc and targets Linux. Use scripts/benchmark.ps1 on Windows." >&2
  exit 1
fi
if ! awk -v d="$DURATION" -v i="$INTERVAL" 'BEGIN { exit !(d >= 1 && i >= 0.1) }'; then
  echo "DURATION must be >= 1 and INTERVAL must be >= 0.1" >&2
  exit 1
fi

URL="${BASE_URL%/}${HEALTH_PATH}"

resolve_pids() {
  if [ -n "${PIDS:-}" ]; then
    # shellcheck disable=SC2086
    printf '%s\n' $PIDS
  else
    pgrep -x "$PROCESS_NAME" 2>/dev/null || true
  fi
}

# Prints: "<process count> <total RSS kB> <total CPU ticks>"
process_stats() {
  local rss_kb=0 ticks=0 count=0 pid status_file stat_file p_rss p_ticks
  while IFS= read -r pid; do
    [ -n "$pid" ] || continue
    status_file="/proc/$pid/status"
    stat_file="/proc/$pid/stat"
    [ -r "$status_file" ] && [ -r "$stat_file" ] || continue
    p_rss=$(awk '/^VmRSS:/ { print $2; exit }' "$status_file" 2>/dev/null || echo 0)
    # Field 14/15 are utime/stime. The comm field may contain spaces, so strip
    # through the final ')' before splitting the remaining fields.
    p_ticks=$(awk '{ sub(/^.*\) /, ""); print $12 + $13 }' "$stat_file" 2>/dev/null || echo 0)
    if [ -z "$p_rss" ]; then p_rss=0; fi
    if [ -z "$p_ticks" ]; then p_ticks=0; fi
    rss_kb=$((rss_kb + p_rss))
    ticks=$((ticks + p_ticks))
    count=$((count + 1))
  done < <(resolve_pids)
  printf '%s %s %s\n' "$count" "$rss_kb" "$ticks"
}

CLK_TCK=$(getconf CLK_TCK 2>/dev/null || echo 100)
read -r initial_count initial_rss initial_ticks < <(process_stats)
if [ "$initial_count" -eq 0 ]; then
  echo "No process named '$PROCESS_NAME' found. Set PIDS=<space-separated pids> or check PROCESS_NAME." >&2
  exit 1
fi

lat_file=$(mktemp)
rss_file=$(mktemp)
trap 'rm -f "$lat_file" "$rss_file"' EXIT

ok=0
failed=0
samples=0
started=$(date +%s)
deadline=$((started + DURATION))
last_ticks=$initial_ticks

while :; do
  now=$(date +%s)
  [ "$now" -lt "$deadline" ] || break

  result=$(curl -sS -o /dev/null -w '%{http_code} %{time_total}' --max-time "$TIMEOUT" "$URL" 2>/dev/null || printf '000 0')
  status=${result%% *}
  seconds=${result#* }
  if [ "$status" -ge 200 ] 2>/dev/null && [ "$status" -lt 400 ]; then
    ok=$((ok + 1))
    awk -v s="$seconds" 'BEGIN { printf "%.3f\n", s * 1000 }' >> "$lat_file"
  else
    failed=$((failed + 1))
  fi

  read -r count rss_kb ticks < <(process_stats)
  if [ "$count" -gt 0 ]; then
    awk -v kb="$rss_kb" 'BEGIN { printf "%.1f\n", kb / 1024 }' >> "$rss_file"
    last_ticks=$ticks
    samples=$((samples + 1))
  fi

  now=$(date +%s)
  sleep_until=$((now + 1))
  if [ "$INTERVAL" != "1" ]; then
    sleep "$INTERVAL"
  elif [ "$sleep_until" -le "$deadline" ]; then
    sleep 1
  else
    sleep 0.2
    break
  fi
done

finished=$(date +%s)
wall=$((finished - started))
if [ "$wall" -lt 1 ]; then wall=1; fi
cpu_delta=$(awk -v a="$initial_ticks" -v b="$last_ticks" -v hz="$CLK_TCK" 'BEGIN { d = (b - a) / hz; if (d < 0) d = 0; printf "%.3f", d }')
cpu_avg=$(awk -v d="$cpu_delta" -v w="$wall" 'BEGIN { printf "%.4f", d / w }')

summarize() {
  local file=$1
  awk 'NR == 1 { min = $1; max = $1 } { sum += $1; if ($1 < min) min = $1; if ($1 > max) max = $1 } END { if (NR == 0) { print "min=0 avg=0 max=0" } else { printf "min=%.2f avg=%.2f max=%.2f\n", min, sum / NR, max } }' "$file"
}

latency_summary=$(summarize "$lat_file")
rss_summary=$(summarize "$rss_file")

echo "Nexora benchmark (Linux /proc sample)"
echo "URL: $URL"
echo "Process: $PROCESS_NAME (matched $initial_count initially)"
echo "Duration: ${wall}s, samples: $samples"
echo "Health requests: $ok ok, $failed failed"
echo "Health latency ms (client-side curl, same-host test): $latency_summary"
echo "Resident memory MB (RSS): $rss_summary"
echo "CPU seconds: delta=$cpu_delta avg_cores=$cpu_avg"
echo ""
echo "Note: this script measures idle/light health traffic only. For load results, record the load generator, concurrency, dataset and hardware."
