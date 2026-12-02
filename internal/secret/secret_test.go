package secret

import (
	"crypto/rand"
	"encoding/base64"
	"path/filepath"
	"testing"
)

func TestSealOpenRoundTrip(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	sealer, err := New(key)
	if err != nil {
		t.Fatal(err)
	}

	plain := "my-qq-auth-code-123456!@#"
	enc1, err := sealer.Seal(plain)
	if err != nil {
		t.Fatal(err)
	}
	enc2, err := sealer.Seal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if enc1 == enc2 {
		t.Fatalf("expected different ciphertexts due to random nonce")
	}
	dec, err := sealer.Open(enc1)
	if err != nil {
		t.Fatal(err)
	}
	if dec != plain {
		t.Fatalf("want %q, got %q", plain, dec)
	}

	// Tampered ciphertext must fail
	tampered := enc1[:len(enc1)-2] + "AA"
	if tampered == enc1 {
		tampered = enc1[:len(enc1)-2] + "BB"
	}
	if _, err := sealer.Open(tampered); err == nil {
		t.Fatalf("expected error on tampered ciphertext")
	}
}

func TestLoadOrGenerate(t *testing.T) {
	dir := t.TempDir()
	kp := filepath.Join(dir, "master.key")

	s1, gen1, err := LoadOrGenerate("", kp)
	if err != nil {
		t.Fatal(err)
	}
	if !gen1 {
		t.Fatalf("expected generated=true on first call")
	}
	enc, err := s1.Seal("hello")
	if err != nil {
		t.Fatal(err)
	}

	// Reload from file
	s2, gen2, err := LoadOrGenerate("", kp)
	if err != nil {
		t.Fatal(err)
	}
	if gen2 {
		t.Fatalf("expected generated=false on reload")
	}
	dec, err := s2.Open(enc)
	if err != nil || dec != "hello" {
		t.Fatalf("reload decrypt failed: %q err=%v", dec, err)
	}

	// From env
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	s3, gen3, err := LoadOrGenerate(base64.StdEncoding.EncodeToString(raw), kp)
	if err != nil || gen3 {
		t.Fatalf("env load failed: gen=%v err=%v", gen3, err)
	}
	if _, err := s3.Open(enc); err == nil {
		t.Fatalf("different key should not decrypt")
	}
}
