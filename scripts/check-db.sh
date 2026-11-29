#!/bin/sh
# Runs the Go tests against a temporary PostgreSQL of the version used by Compose.
set -eu
cd "$(dirname "$0")/.."
. scripts/postgres.sh

start_postgres -c max_connections=400
go test -race -count=1 "$@" ./internal/...
