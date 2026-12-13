package secret

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

// Formats of generated values.
const (
	FormatToken        = "token"        // URL-safe base64 letters (A-Z a-z 0-9 - _), the default
	FormatHex          = "hex"          // 0-9 a-f, e.g. for imgproxy keys
	FormatBase64       = "base64"       // standard base64 of random bytes, with padding
	FormatAlphanumeric = "alphanumeric" // A-Z a-z 0-9 only
)

// Formats lists the formats Generate accepts.
var Formats = []string{FormatToken, FormatHex, FormatBase64, FormatAlphanumeric}

// DefaultLength is the length of a generated value when none is given:
// characters for token, hex and alphanumeric, random bytes for base64.
const DefaultLength = 32

// Generate returns a random value. length counts characters, except for
// base64, where it counts the random bytes encoded (32 → 44 characters).
func Generate(format string, length int) (string, error) {
	if length == 0 {
		length = DefaultLength
	}
	if length < 8 || length > 512 {
		return "", fmt.Errorf("length must be between 8 and 512, not %d", length)
	}
	switch strings.ToLower(format) {
	case "", FormatToken:
		return Token(length), nil
	case FormatHex:
		buf := make([]byte, (length+1)/2)
		_, _ = rand.Read(buf)
		return hex.EncodeToString(buf)[:length], nil
	case FormatBase64:
		buf := make([]byte, length)
		_, _ = rand.Read(buf)
		return base64.StdEncoding.EncodeToString(buf), nil
	case FormatAlphanumeric:
		const chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		out := make([]byte, 0, length)
		buf := make([]byte, 64)
		for len(out) < length {
			_, _ = rand.Read(buf)
			for _, b := range buf {
				if b < 248 && len(out) < length { // 248 = 4*62: no bias
					out = append(out, chars[int(b)%len(chars)])
				}
			}
		}
		return string(out), nil
	}
	return "", fmt.Errorf("unknown format %q (use %s)", format, strings.Join(Formats, ", "))
}

// ParseRecipe reads "hex", "hex:64", "64" or "" into a format and length.
func ParseRecipe(s string) (format string, length int, err error) {
	s = strings.TrimSpace(s)
	f, n, has := strings.Cut(s, ":")
	if !has {
		if v, err := strconv.Atoi(s); err == nil {
			return FormatToken, v, nil
		}
	}
	if has {
		if length, err = strconv.Atoi(strings.TrimSpace(n)); err != nil {
			return "", 0, fmt.Errorf("%q: the length after : must be a number", s)
		}
	}
	format = strings.ToLower(strings.TrimSpace(f))
	if format == "" {
		format = FormatToken
	}
	if _, err := Generate(format, length); err != nil {
		return "", 0, err
	}
	return format, length, nil
}
