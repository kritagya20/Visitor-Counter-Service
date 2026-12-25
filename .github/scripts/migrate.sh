#!/usr/bin/env bash
# Brings the live database up to date. Everyone can read this log, and goose prints file names, the database's
# user and its host, so its output is hidden.
set -euo pipefail

: "${ADMIN_DATABASE_URL:?must be set}"
export GOOSE_DRIVER=postgres GOOSE_DBSTRING=$ADMIN_DATABASE_URL
goose() { go run github.com/pressly/goose/v3/cmd/goose@v3.30.2 -dir migrations "$@"; }

# Download and build it first. If that fails, the reason is shown, and it has not seen the database.
goose -version

if ! goose up >/dev/null 2>&1; then
  echo "The migrations did not finish. The old version keeps running." >&2
  echo "A table may have been busy: run this job again. If that does not help, run goose status on your own computer." >&2
  exit 1
fi
echo "The database is up to date."
