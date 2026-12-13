package secret

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"testing"
)

func TestGenerateNamedKeyPairs(t *testing.T) {
	for _, r := range []string{"ed25519", "ED25519:pem", "p256", "rsa"} {
		v, err := GenerateNamed("SIGNING_KEY", r)
		if err != nil {
			t.Fatalf("%s: %v", r, err)
		}
		b, _ := pem.Decode([]byte(v["SIGNING_KEY"]))
		if b == nil || b.Type != "PRIVATE KEY" {
			t.Fatalf("%s: private %q", r, v["SIGNING_KEY"])
		}
		if _, err := x509.ParsePKCS8PrivateKey(b.Bytes); err != nil {
			t.Fatalf("%s: %v", r, err)
		}
		p, _ := pem.Decode([]byte(v["SIGNING_KEY_PUBLIC"]))
		if p == nil || p.Type != "PUBLIC KEY" {
			t.Fatalf("%s: public %q", r, v["SIGNING_KEY_PUBLIC"])
		}
	}
	v, err := GenerateNamed("K", "ed25519:base64")
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := base64.StdEncoding.DecodeString(v["K"])
	pub, _ := base64.StdEncoding.DecodeString(v["K_PUBLIC"])
	if len(seed) != 32 || !ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey).Equal(ed25519.PublicKey(pub)) {
		t.Fatal("ed25519:base64 seed and public key don't match")
	}
	if v, err := GenerateNamed("S", "hex:16"); err != nil || len(v) != 1 || len(v["S"]) != 16 {
		t.Fatalf("hex: %v %v", v, err)
	}
	for _, bad := range []string{"rsa:1024", "ed25519:der", "nope"} {
		if _, err := GenerateNamed("X", bad); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
	if !IsKeyPair("Ed25519") || IsKeyPair("hex:64") {
		t.Fatal("IsKeyPair")
	}
}
