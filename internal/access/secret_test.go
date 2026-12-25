package access

import (
	"bytes"
	"crypto/sha256"
	"regexp"
	"strings"
	"testing"
)

func TestCodesAreRandomAndHashed(t *testing.T) {
	first, second := NewCode(), NewCode()
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(first) || first == second {
		t.Errorf("codes = %q and %q, want two different ones of 32 bytes", first, second)
	}
	if want := sha256.Sum256([]byte(first)); !bytes.Equal(Hash(first), want[:]) {
		t.Error("the hash is not the SHA-256 of the whole text")
	}
	first, second = NewKey(), NewKey()
	if !regexp.MustCompile(`^vck_[0-9A-Za-z_-]{43}$`).MatchString(first) || first == second {
		t.Errorf("keys = %q and %q, want two different ones of 32 bytes", first, second)
	}
}

func TestHostToCheck(t *testing.T) {
	for origin, want := range map[string]string{
		"https://example.com":      "example.com",
		"https://www.example.com":  "www.example.com",
		"https://example.com:8443": "",
		"http://localhost":         "",
		"http://localhost:5173":    "",
	} {
		if got, err := HostToCheck(origin); got != want || (err == nil) != (want != "") {
			t.Errorf("HostToCheck(%q) = %q, %v, want %q", origin, got, err, want)
		}
	}
}

func TestKeyHash(t *testing.T) {
	key := "vck_" + strings.Repeat("aZ9_-", 9)[:43]
	for _, headers := range [][]string{{"Bearer " + key}, {"bearer " + key}, {"BEARER " + key}} {
		if !bytes.Equal(KeyHash(headers), Hash(key)) {
			t.Errorf("KeyHash(%q) is not the hash of the key", headers)
		}
	}
	if key := NewKey(); !bytes.Equal(KeyHash([]string{"Bearer " + key}), Hash(key)) {
		t.Errorf("a new key %q was not accepted", key)
	}
	for _, headers := range [][]string{
		nil, {""}, {key}, {"Bearer"}, {"Bearer "}, {"Basic " + key}, {"Bearer  " + key}, {" Bearer " + key}, {"Bearer " + key + " "},
		{"Bearer " + key + "a"}, {"Bearer " + key[:46]}, {"Bearer " + strings.ToUpper(key)}, {"Bearer VCK_" + key[4:]}, {"Bearer " + key[:46] + "+"},
		{"Bearer " + key + "\n"}, {"Bearer " + key + ", Bearer " + key}, {"Bearer " + key, "Bearer " + key},
	} {
		if KeyHash(headers) != nil {
			t.Errorf("KeyHash(%q) accepted them", headers)
		}
	}
}
