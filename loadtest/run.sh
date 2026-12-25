#!/usr/bin/env bash
# Runs a load test on this computer, against its own new database and API. See README.md.
# Usage: [DELAY_MS=5] [COPIES=3] loadtest/run.sh visits|summary <duration> <rate per second>...
set -euo pipefail
cd "$(dirname "$0")/.."

script=${1:?visits or summary} duration=${2:?duration, for example 30s} rates=("${@:3}")
delay=${DELAY_MS:-0} copies=${COPIES:-1}
db_port=54337 delay_port=54338 api_port=18081

fail() {
  echo "$1" >&2
  exit 1
}
[[ $script =~ ^(visits|summary)$ ]] || fail "choose visits or summary"
[ ${#rates[@]} -gt 0 ] || fail "name at least one rate"
# Tests and load would slow each other down, and use up this computer's ports.
if pgrep -f 'go test|\.test ' >/dev/null; then fail "tests are running; wait until they are done"; fi
for port in $db_port $delay_port $(seq $api_port $((api_port + copies - 1))); do
  if lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null; then fail "port $port is in use"; fi
done

dir=$(mktemp -d /tmp/loadtest.XXXXXX)
pids=()
stop() {
  if [ ${#pids[@]} -gt 0 ]; then
    kill "${pids[@]}" 2>/dev/null || true
    wait "${pids[@]}" 2>/dev/null || true
  fi
  LC_ALL=C pg_ctl -D "$dir/db" -m fast -w stop >/dev/null 2>&1 || true
  rm -rf "$dir"
}
trap stop EXIT

export LC_ALL=C
initdb -D "$dir/db" -U owner -A trust >/dev/null
pg_ctl -D "$dir/db" -l "$dir/db.log" -w start \
  -o "-p $db_port -c listen_addresses=127.0.0.1 -c unix_socket_directories=''" >/dev/null
owner="postgres://owner@127.0.0.1:$db_port/postgres?sslmode=disable"
sql() { psql "$owner" -qAt -v ON_ERROR_STOP=1 "$@"; }
go run github.com/pressly/goose/v3/cmd/goose@v3.30.2 -dir migrations postgres "$owner" up >"$dir/goose.log" 2>&1 ||
  fail "the migrations failed"
sql -c "ALTER ROLE counter_api LOGIN" -f loadtest/data.sql

go build -o "$dir/server" ./cmd/server
go build -o "$dir/delay" ./loadtest/delay
api_db=$db_port
if [ "$delay" -gt 0 ]; then
  "$dir/delay" -listen 127.0.0.1:$delay_port -to 127.0.0.1:$db_port -delay "${delay}ms" &
  pids+=($!)
  api_db=$delay_port
fi

VISITOR_HASH_KEY=$(openssl rand -hex 32)
export VISITOR_HASH_KEY DATABASE_URL="postgres://counter_api@127.0.0.1:$api_db/postgres?sslmode=disable"
urls=""
for ((n = 0; n < copies; n++)); do
  PORT=$((api_port + n)) "$dir/server" >"$dir/server-$n.log" 2>&1 &
  pids+=($!)
  url=http://127.0.0.1:$((api_port + n))
  curl -s --retry 10 --retry-connrefused --retry-delay 1 -o /dev/null "$url/health"
  urls+=${urls:+,}$url
done

# visit sends one visit from a new visitor and prints how many milliseconds it took.
visit() {
  curl -sf -o /dev/null -w '%{time_total}' -X POST "${urls%%,*}/v1/sites/load-test/visits" \
    -H "Origin: https://load-test.example" -H "X-Vercel-Forwarded-For: 192.0.2.$1" -A "Mozilla/5.0 Firefox/140.0" |
    awk '{ printf "%d", $1 * 1000 }'
}
visit 1 >/dev/null # opens the connection
took=$(visit 2)
echo "One new visitor took $took ms, with $delay ms added to each database trip."
# A visit needs about 9 trips. If it is faster, the delay is not where we think it is.
[ "$took" -ge $((9 * delay)) ] || fail "the delay does not work"

# totals prints every number that must rise by one for each visit.
totals() {
  sql -c "SELECT total_views FROM sites
          UNION ALL SELECT sum(total_views)::bigint FROM daily_totals"
  if [ "$(sql -c "SELECT to_regclass('daily_breakdown') IS NOT NULL")" = t ]; then
    sql -c "SELECT coalesce(sum(b.total_views), 0)::bigint
            FROM (VALUES ('country'), ('device'), ('referrer')) AS d (dimension)
            LEFT JOIN daily_breakdown b USING (dimension) GROUP BY dimension ORDER BY dimension"
  fi
}

run=0
for rate in "${rates[@]}"; do
  run=$((run + 1))
  before=$(totals)
  passed=true
  k6 run --quiet --no-usage-report --log-output=none -e URLS="$urls" -e RUN=$run -e RATE="$rate" \
    -e DURATION="$duration" -e ANSWERED="$dir/answered" "loadtest/$script.js" || passed=false
  [ -s "$dir/answered" ] || fail "k6 did not run"
  want=0
  if [ "$script" = visits ]; then want=$(cat "$dir/answered"); fi
  rises=$(paste <(echo "$before") <(totals) | awk '{ print $2 - $1 }' | xargs)
  for rise in $rises; do
    [ "$rise" = "$want" ] || fail "WRONG COUNTS: $want visits were answered, but the totals rose by $rises"
  done
  echo "  counts are right: each of $(wc -w <<<"$rises" | xargs) totals rose by $want"
  $passed || fail "Stopped at $rate/s, because a pass mark failed."
  rm "$dir/answered"
done
