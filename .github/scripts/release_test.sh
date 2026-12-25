#!/usr/bin/env bash
# Checks release.sh with stand-ins for npx and curl. Contacts nobody.
set -euo pipefail

release=$(cd "$(dirname "$0")" && pwd)/release.sh
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT

fail() {
  echo "FAIL: $1" >&2
  cat "$dir/output" >&2
  exit 1
}

# Each stand-in writes down its step. BREAK names the step that goes wrong, and how.
cat >"$dir/npx" <<'S'
#!/usr/bin/env bash
[[ "$1 $2" =~ ^--yes\ vercel@[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 1 # always one exact version
shift 2
# Without --skip-domain, the new version would be live before anyone has checked it.
[ "$1" != deploy ] || [ "$*" = "deploy --prod --skip-domain --yes" ] || exit 1
echo "$1" >>"$DIR/steps"
echo "secret-message" >&2
case "$1:$BREAK" in
deploy:build) echo "https://secret-host.vercel.app"; exit 1 ;;
curl:staged | promote:promote | --version:install) exit 1 ;;
deploy:address) echo '{"url":"https://secret-host.vercel.app"}' ;;
deploy:two) printf 'https://a.vercel.app\nhttps://b.vercel.app\n' ;;
deploy:*) echo "https://secret-host.vercel.app" ;;
curl:*)
  [ "$2" = https://secret-host.vercel.app/v1/sites/portfolio/summary ] || exit 1
  "$DIR/answer" staged "${@:3}"
  ;;
promote:*) [ "$2" = https://secret-host.vercel.app ] && echo "secret-message" ;;
esac
S
cat >"$dir/curl" <<'S'
#!/usr/bin/env bash
echo live >>"$DIR/steps"
[ "$1" = https://visitor-counter-service.vercel.app/v1/sites/portfolio/summary ] || exit 1
[ "$BREAK" != live ] || exit 1
"$DIR/answer" live "${@:2}"
S
cat >"$dir/answer" <<'S'
#!/usr/bin/env bash
# Behaves like curl: the answer is shown unless it is sent to /dev/null.
case " $* " in *" --max-time "*) ;; *) exit 1 ;; esac # a check must not wait for ever
case " $* " in *" --output /dev/null "*) ;; *) echo '{"totalViews":987654}' ;; esac
case " $* " in *" --header Origin: https://site.example "*) status=200 ;; *) status=403 ;; esac
[ "$BREAK" != "$1-503" ] || status=503
printf %s "$status"
S
chmod +x "$dir/npx" "$dir/curl" "$dir/answer"

# run <step to break> <exit code> <steps that must run>
run() {
  : >"$dir/steps"
  local code=0
  env DIR="$dir" BREAK="$1" PATH="$dir:$PATH" VERCEL_TOKEN=secret-token VERCEL_ORG_ID=secret-org \
    VERCEL_PROJECT_ID=secret-project CHECK_ORIGIN="${ORIGIN-https://site.example}" \
    "$release" >"$dir/output" 2>&1 || code=$?
  [ "$code" = "$2" ] || fail "$1: exit code $code, want $2"
  # Not xargs: on Linux it runs an echo that answers "--version" with its own version.
  local steps
  steps=$(paste -s -d ' ' "$dir/steps")
  [ "$steps" = "$3" ] || fail "$1: steps $steps, want $3"
  # The first step only shows the tool's version, so its message may be seen.
  if sed 1d "$dir/output" | grep -qE 'secret|987654'; then fail "$1: private text in the output"; fi
}

run nothing 0 "--version deploy curl promote live"
run install 1 "--version"
run build 1 "--version deploy"
run address 1 "--version deploy"
run two 1 "--version deploy"
run staged 1 "--version deploy curl"
run staged-503 1 "--version deploy curl"
run promote 1 "--version deploy curl promote"
run live 1 "--version deploy curl promote live"
run live-503 1 "--version deploy curl promote live"
ORIGIN=https://other.example run nothing 1 "--version deploy curl"
ORIGIN="" run nothing 1 ""

echo "release.sh works."
