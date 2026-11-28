#!/usr/bin/env bash
# Runs the multi-engine PostgreSQL live-state parity suite against 2 live
# threadify-engine instances backed by disposable PostgreSQL 16.
set -euo pipefail
engine_dir="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/threadify-pg-parity.XXXXXX")"
pg_name="threadify-pg-parity-$$"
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

echo "Running 2-Engine PostgreSQL live-state parity suite..."
THREADIFY_PG_PARITY=1 \
THREADIFY_SMOKE_BINARY="$work/threadify-engine" \
THREADIFY_SMOKE_POSTGRES_URL="postgres://postgres:integration-only@$pg_port/threadify_test?sslmode=disable" \
go test ./cmd/server -run '^TestPostgresMultiEngineParity$' -count=1 -v -timeout=5m
