package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const keySize = 32

// Sealer encrypts and decrypts sensitive strings using AES-256-GCM.
type Sealer struct {
	aead cipher.AEAD
	raw  []byte
}

// New creates a Sealer from a raw 32-byte key.
func New(key []byte) (*Sealer, error) {
	if len(key) != keySize {
		return nil, fmt.Errorf("secret: master key must be %d bytes, got %d", keySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secret: aes init: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secret: gcm init: %w", err)
	}
	cp := make([]byte, len(key))
	copy(cp, key)
	return &Sealer{aead: aead, raw: cp}, nil
}

// LoadOrGenerate loads the 32-byte master key from envB64 if set,
// otherwise loads or generates keyPath (chmod 0600).
// Returns (sealer, generatedNewFile, error).
func LoadOrGenerate(envB64, keyPath string) (*Sealer, bool, error) {
	if s := strings.TrimSpace(envB64); s != "" {
		raw, err := decodeKey(s)
		if err != nil {
			return nil, false, fmt.Errorf("secret: decode MAILMCP_MASTER_KEY: %w", err)
		}
		sealer, err := New(raw)
		return sealer, false, err
	}

	if data, err := os.ReadFile(keyPath); err == nil {
		raw, err := decodeKey(strings.TrimSpace(string(data)))
		if err != nil {
			return nil, false, fmt.Errorf("secret: decode %s: %w", keyPath, err)
		}
		sealer, err := New(raw)
		return sealer, false, err
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("secret: read %s: %w", keyPath, err)
	}

	raw := make([]byte, keySize)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return nil, false, fmt.Errorf("secret: rand: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return nil, false, fmt.Errorf("secret: mkdir: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(raw) + "\n"
	if err := os.WriteFile(keyPath, []byte(encoded), 0o600); err != nil {
		return nil, false, fmt.Errorf("secret: write %s: %w", keyPath, err)
	}
	sealer, err := New(raw)
	return sealer, true, err
}

func decodeKey(s string) ([]byte, error) {
	if raw, err := base64.StdEncoding.DecodeString(s); err == nil && len(raw) == keySize {
		return raw, nil
	}
	if raw, err := base64.RawStdEncoding.DecodeString(s); err == nil && len(raw) == keySize {
		return raw, nil
	}
	if raw, err := base64.URLEncoding.DecodeString(s); err == nil && len(raw) == keySize {
		return raw, nil
	}
	if raw, err := base64.RawURLEncoding.DecodeString(s); err == nil && len(raw) == keySize {
		return raw, nil
	}
	return nil, errors.New("expected base64-encoded 32-byte key")
}

// Seal encrypts plaintext and returns a versioned base64 string ("v1:<b64>").
func (s *Sealer) Seal(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("secret: nonce: %w", err)
	}
	ct := s.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return "v1:" + base64.StdEncoding.EncodeToString(ct), nil
}

// Open decrypts a string produced by Seal.
func (s *Sealer) Open(sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	if !strings.HasPrefix(sealed, "v1:") {
		return "", errors.New("secret: unsupported ciphertext version")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, "v1:"))
	if err != nil {
		return "", fmt.Errorf("secret: base64 decode: %w", err)
	}
	ns := s.aead.NonceSize()
	if len(raw) < ns {
		return "", errors.New("secret: ciphertext too short")
	}
	pt, err := s.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", fmt.Errorf("secret: decrypt failed: %w", err)
	}
	return string(pt), nil
}

// SigningKey returns a copy of the 32-byte key for HMAC signing (e.g. attachment tokens).
func (s *Sealer) SigningKey() []byte {
	cp := make([]byte, len(s.raw))
	copy(cp, s.raw)
	return cp
}
