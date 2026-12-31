package crypto

import (
	"bytes"
	"strings"
	"testing"
)

func TestRoundTripAndTampering(t *testing.T) {
	c, err := New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := c.Encrypt("s3cret")
	b, _ := c.Encrypt("s3cret")
	if a == b || strings.Contains(a, "s3cret") {
		t.Fatal("ciphertext must be randomized and opaque")
	}
	if got, err := c.Decrypt(a); err != nil || got != "s3cret" {
		t.Fatalf("got %q, %v", got, err)
	}
	flipped := []byte(a)
	flipped[len(flipped)-6] ^= 1
	other, _ := New(bytes.Repeat([]byte{8}, 32))
	for name, fn := range map[string]func() (string, error){
		"tampered":  func() (string, error) { return c.Decrypt(string(flipped)) },
		"wrong key": func() (string, error) { return other.Decrypt(a) },
		"no prefix": func() (string, error) { return c.Decrypt("plain") },
		"too short": func() (string, error) { return c.Decrypt("v1:AAAA") },
	} {
		if _, err := fn(); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := New([]byte("short")); err == nil {
		t.Error("a short key must be rejected")
	}
}
