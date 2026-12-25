#!/usr/bin/env bash
# Checks encrypt.sh with throwaway keys. Needs OpenSSL 3.
set -euo pipefail

encrypt=$(cd "$(dirname "$0")" && pwd)/encrypt.sh
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
cd "$dir"

fail() {
  echo "FAIL: $1" >&2
  exit 1
}

for name in right other; do
  openssl req -x509 -newkey rsa:2048 -noenc -keyout $name-key.pem -out $name-cert.pem -days 1 -subj "/CN=test" 2>/dev/null
done
decrypt() {
  openssl cms -decrypt -binary -inform DER -in "$1" -inkey right-key.pem -out opened 2>/dev/null
}

openssl rand -base64 300000 >plain
"$encrypt" plain good.cms right-cert.pem
decrypt good.cms || fail "an intact file does not open"
cmp plain opened || fail "the opened file is different"
if grep -qaF "$(head -1 plain)" good.cms; then fail "the encrypted file holds readable text"; fi

size=$(wc -c <good.cms)
head -c $((size - 1)) good.cms >short.cms
if decrypt short.cms; then fail "a file that lost its last byte opens"; fi

# Swap one byte in the middle for another value.
middle=$((size / 2))
old=$(od -An -tu1 -j $middle -N 1 good.cms | tr -d ' ')
{
  head -c $middle good.cms
  printf "\\$(printf %03o $(((old + 1) % 256)))"
  tail -c +$((middle + 2)) good.cms
} >changed.cms
[ "$(wc -c <changed.cms)" = "$size" ] || fail "the changed file has another size"
if decrypt changed.cms; then fail "a changed file opens"; fi

"$encrypt" plain other.cms other-cert.pem
if decrypt other.cms; then fail "a file for another certificate opens"; fi

: >empty
echo "no certificate" >bad-cert.pem
refuse() {
  if "$encrypt" "$1" refused.cms "$2" 2>message; then fail "encrypted $1 with $2"; fi
  [ ! -e refused.cms ] || fail "left a file behind for $1 with $2"
}
refuse empty right-cert.pem
refuse missing right-cert.pem
refuse plain missing-cert.pem
grep -q "missing-cert.pem is missing" message || fail "a missing certificate is not explained"
refuse plain bad-cert.pem
mkdir folder
refuse folder right-cert.pem
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -noenc -keyout /dev/null -out ec-cert.pem -days 1 \
  -subj "/CN=test" 2>/dev/null
refuse plain ec-cert.pem # the wrong kind of key

echo "encrypt.sh works."
