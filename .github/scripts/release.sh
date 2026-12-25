#!/usr/bin/env bash
# Puts a new version live, but only after a copy without the live address has answered correctly.
# Everyone can read this log, so it shows no answers and no messages from Vercel.
set -euo pipefail

: "${VERCEL_TOKEN:?must be set}" "${VERCEL_ORG_ID:?must be set}" "${VERCEL_PROJECT_ID:?must be set}"
: "${CHECK_ORIGIN:?must be set to the origin of the site that is checked}"

live=https://visitor-counter-service.vercel.app
summary=/v1/sites/portfolio/summary

vercel() { npx --yes vercel@69.10.0 "$@"; }

fail() {
  echo "$1" >&2
  exit 1
}

# check reads the summary with the given command, throws the answer away and wants status 200.
check() {
  local status
  status=$("$@" --header "Origin: $CHECK_ORIGIN" --silent --max-time 15 --output /dev/null \
    --write-out '%{http_code}' 2>/dev/null) || return 1
  [ "$status" = 200 ]
}

# Download it first. If that fails, the reason is shown.
vercel --version

echo "Building the new version."
url=$(vercel deploy --prod --skip-domain --yes 2>/dev/null) ||
  fail "The build failed. The old version stays live. Vercel shows the reason."
[[ $url =~ ^https://[a-z0-9-]+\.vercel\.app$ ]] ||
  fail "Vercel did not answer with one address. The old version stays live."

echo "Checking it."
check vercel curl "$url$summary" ||
  fail "The new version does not answer correctly. The old version stays live."

echo "Making it live."
vercel promote "$url" --yes >/dev/null 2>&1 ||
  fail "It is not clear whether the new version is live. Look at Vercel."

echo "Checking the live address."
check curl "$live$summary" ||
  fail "The new version is live, but the live address does not answer correctly. Look first, then roll back in Vercel."
echo "The new version is live."
