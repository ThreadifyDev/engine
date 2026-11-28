#!/usr/bin/env bash
# Reproducible 1-Engine + 2-Engine multi-instance code-rulebook benchmark (PostgreSQL + ThreadMirror + NATS).
set -euo pipefail
engine_dir="$(cd "$(dirname "$0")/.." && pwd)"
default_name="rulebooks-postgres-$(date +%Y-%m-%d).json"
output="${1:-$engine_dir/docs/performance/$default_name}"
mkdir -p "$(dirname "$output")"
output="$(cd "$(dirname "$output")" && pwd)/$(basename "$output")"
work="$(mktemp -d "${TMPDIR:-/tmp}/threadify-rb-perf.XXXXXX")"
pg_name="threadify-rb-perf-pg-$$"
cleanup() {
  docker rm -f -v "$pg_name" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

cd "$engine_dir"
echo "Building threadify-engine..."
CGO_ENABLED=0 go build -o "$work/threadify-engine" ./cmd/server

echo "Starting disposable PostgreSQL 16..."
docker run -d --name "$pg_name" -e POSTGRES_PASSWORD=integration-only -e POSTGRES_DB=threadify_test -p 127.0.0.1::5432 postgres:16-alpine >/dev/null
for _ in $(seq 1 60); do
  if docker exec "$pg_name" pg_isready -U postgres >/dev/null 2>&1; then break; fi
  sleep 0.5
done
pg_port="$(docker port "$pg_name" 5432/tcp | head -n 1)"

echo "Running 1-Engine + 2-Engine multi-instance code-rulebook benchmark..."
THREADIFY_SMOKE_BINARY="$work/threadify-engine" \
THREADIFY_SMOKE_POSTGRES_URL="postgres://postgres:integration-only@$pg_port/threadify_test?sslmode=disable" \
THREADIFY_RULEBOOK_PERF_OUTPUT="$output" \
go test ./cmd/server -run '^TestRulebookBenchmark$' -count=1 -v -timeout=10m | tee "$output.log"
