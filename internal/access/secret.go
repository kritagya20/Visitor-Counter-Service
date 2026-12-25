// Package access decides who owns a site and who may read its analytics.
package access

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"regexp"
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

// keyHeader is the form in which a key arrives. The scheme's letters may be small or capital.
var keyHeader = regexp.MustCompile(`^(?i:bearer) (` + keyPrefix + `[0-9A-Za-z_-]{43})$`)

// KeyHash returns the hash of the key in a request's Authorization headers, or nil without exactly one key.
func KeyHash(authorization []string) []byte {
	if len(authorization) != 1 {
		return nil
	}
	parts := keyHeader.FindStringSubmatch(authorization[0])
	if parts == nil {
		return nil
	}
	return Hash(parts[1])
}

// Hash is the form in which codes and keys are stored. They are random, so nobody can guess one from its hash.
func Hash(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}
