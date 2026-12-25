#!/usr/bin/env bash
# Encrypts an export, so that only the owner of the private key can read it.
# Usage: encrypt.sh <file> <encrypted file> [certificate]
set -euo pipefail

in=${1:?name the file to encrypt}
out=${2:?name the encrypted file}
certificate=${3:-backup-cert.pem}

fail() {
  echo "encrypt: $1" >&2
  exit 1
}

[ -s "$certificate" ] || fail "the certificate $(basename "$certificate") is missing, so nothing can be encrypted"
# OpenSSL encrypts an empty file or a folder without an error, and the backup would be empty.
[ -f "$in" ] && [ -s "$in" ] || fail "there is nothing to encrypt"

if ! openssl cms -encrypt -binary -aes-256-gcm -in "$in" -outform DER -out "$out" \
  -recip "$certificate" -keyopt rsa_padding_mode:oaep; then
  rm -f "$out"
  fail "OpenSSL failed"
fi
echo "Encrypted."
