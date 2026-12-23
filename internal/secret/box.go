// Package secret encrypts data at rest with a key kept next to the database.
// Specs hold env vars, build secrets and database passwords, so they are
// stored sealed rather than as plain JSON.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

const prefix = "pfy1:"

type Box struct {
	aead cipher.AEAD
	mac  []byte // key for Fingerprint, derived from the master key
}

// Open loads the key at path, creating it (0600) on first run.
func Open(path string) (*Box, error) {
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, key, 0o600); err != nil {
			return nil, fmt.Errorf("write master key: %w", err)
		}
	} else if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("master key %s: want 32 bytes, got %d", path, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	mk := sha256.Sum256(append([]byte("passify fingerprint\x00"), key...))
	return &Box{aead: aead, mac: mk[:]}, nil
}

func (b *Box) Seal(plain []byte) string {
	nonce := make([]byte, b.aead.NonceSize())
	_, _ = rand.Read(nonce)
	return prefix + base64.StdEncoding.EncodeToString(b.aead.Seal(nonce, nonce, plain, nil))
}

func (b *Box) Unseal(s string) ([]byte, error) {
	if !strings.HasPrefix(s, prefix) {
		return nil, errors.New("not a sealed value")
	}
	raw, err := base64.StdEncoding.DecodeString(s[len(prefix):])
	if err != nil {
		return nil, err
	}
	n := b.aead.NonceSize()
	if len(raw) < n {
		return nil, errors.New("sealed value too short")
	}
	return b.aead.Open(nil, raw[:n], raw[n:], nil)
}

// Fingerprint is a short keyed hash of a value: equal values share a
// fingerprint, but it reveals nothing about the value without the master key.
func (b *Box) Fingerprint(v []byte) string {
	h := hmac.New(sha256.New, b.mac)
	h.Write(v)
	return hex.EncodeToString(h.Sum(nil)[:4])
}

// Hex returns n random bytes in hex.
func Hex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// Token returns a random URL-safe string, for generated passwords. It never
// starts with a dash, which programs take for an option.
func Token(n int) string {
	buf := make([]byte, n)
	for {
		_, _ = rand.Read(buf)
		if s := base64.RawURLEncoding.EncodeToString(buf)[:n]; !strings.HasPrefix(s, "-") {
			return s
		}
	}
}
