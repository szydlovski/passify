package secret

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"strconv"
	"strings"
)

// Key pair formats. A key pair fills two values: NAME holds the private
// key and NAME_PUBLIC the public key, so the private key never has to
// leave the server for the public half to be shared.
const (
	FormatEd25519 = "ed25519" // PEM: PKCS#8 private key, SPKI public key
	FormatRSA     = "rsa"     // PEM, 2048 bits unless rsa:3072 or rsa:4096
	FormatP256    = "p256"    // ECDSA P-256 (ES256), PEM
)

// PublicSuffix names the variable that holds a key pair's public half.
const PublicSuffix = "_PUBLIC"

// KeyFormats lists the key pair formats.
var KeyFormats = []string{FormatEd25519, FormatRSA, FormatP256}

// RecipeHelp says what a recipe can be, for error hints.
const RecipeHelp = "use token, hex, base64 or alphanumeric with an optional :length (8-512), e.g. hex:64; " +
	"or a key pair: ed25519, ed25519:base64, p256, rsa, rsa:4096 (NAME gets the private key, NAME_PUBLIC the public key)"

// IsKeyPair reports whether recipe makes a key pair (two values).
func IsKeyPair(recipe string) bool {
	f, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(recipe)), ":")
	for _, k := range KeyFormats {
		if f == k {
			return true
		}
	}
	return false
}

// GenerateNamed makes the values a recipe stands for, keyed by variable
// name: one value for random strings, NAME and NAME_PUBLIC for key pairs.
func GenerateNamed(name, recipe string) (map[string]string, error) {
	if IsKeyPair(recipe) {
		priv, pub, err := KeyPair(recipe)
		if err != nil {
			return nil, err
		}
		return map[string]string{name: priv, name + PublicSuffix: pub}, nil
	}
	format, length, err := ParseRecipe(recipe)
	if err != nil {
		return nil, err
	}
	v, err := Generate(format, length)
	if err != nil {
		return nil, err
	}
	return map[string]string{name: v}, nil
}

// KeyPair makes a key pair: "ed25519" (PEM; "ed25519:base64" gives the
// raw 32-byte seed and public key in base64), "p256" or "rsa[:bits]".
func KeyPair(recipe string) (priv, pub string, err error) {
	f, opt, _ := strings.Cut(strings.ToLower(strings.TrimSpace(recipe)), ":")
	switch f {
	case FormatEd25519:
		pk, sk, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return "", "", err
		}
		switch opt {
		case "", "pem":
			return pemPair(sk, pk)
		case "base64":
			return base64.StdEncoding.EncodeToString(sk.Seed()), base64.StdEncoding.EncodeToString(pk), nil
		}
		return "", "", fmt.Errorf("ed25519 comes as pem (default) or base64, not %q", opt)
	case FormatP256:
		if opt != "" && opt != "pem" {
			return "", "", fmt.Errorf("p256 comes as pem only")
		}
		sk, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return "", "", err
		}
		return pemPair(sk, &sk.PublicKey)
	case FormatRSA:
		bits := 2048
		if opt != "" {
			if bits, err = strconv.Atoi(opt); err != nil || (bits != 2048 && bits != 3072 && bits != 4096) {
				return "", "", fmt.Errorf("rsa takes 2048, 3072 or 4096 bits, not %q", opt)
			}
		}
		sk, err := rsa.GenerateKey(rand.Reader, bits)
		if err != nil {
			return "", "", err
		}
		return pemPair(sk, &sk.PublicKey)
	}
	return "", "", fmt.Errorf("unknown key pair %q (use %s)", f, strings.Join(KeyFormats, ", "))
}

func pemPair(sk, pk any) (string, string, error) {
	p8, err := x509.MarshalPKCS8PrivateKey(sk)
	if err != nil {
		return "", "", err
	}
	spki, err := x509.MarshalPKIXPublicKey(pk)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: p8})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: spki})), nil
}
