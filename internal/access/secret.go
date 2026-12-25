// Package access decides who owns a site and who may read its analytics.
package access

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
)

// NewCode returns a random code that only the owner of a site can publish there.
func NewCode() string {
	code := make([]byte, 32)
	_, _ = rand.Read(code) // it never fails
	return hex.EncodeToString(code)
}

// keyPrefix lets tools that search for leaked secrets recognise a key.
const keyPrefix = "vck_"

// NewKey returns a random key for reading a site's analytics.
func NewKey() string {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // it never fails
	return keyPrefix + base64.RawURLEncoding.EncodeToString(key)
}

// Hash is the form in which codes and keys are stored. They are random, so nobody can guess one from its hash.
func Hash(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}
