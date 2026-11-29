#!/bin/sh
# Runs the scenarios of the interface in real browsers against the built service and a
# temporary PostgreSQL of the version used by Compose.
set -eu
cd "$(dirname "$0")/.."
. scripts/postgres.sh

start_postgres
cd web
node check-ui.mjs "$@"
