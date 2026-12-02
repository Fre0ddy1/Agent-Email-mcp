package attach

import (
	"bytes"
	"testing"
	"time"
)

func TestSignerValidExpiredTampered(t *testing.T) {
	key := bytes.Repeat([]byte("k"), 32)
	s := NewSigner(key)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	s.nowFn = func() time.Time { return now }

	tok, _, err := s.Sign(42, "2.1", "tok-1", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Verify(tok)
	if err != nil {
		t.Fatalf("Verify valid: %v", err)
	}
	if p.MsgID != 42 || p.PartID != "2.1" || p.TokenID != "tok-1" {
		t.Fatalf("unexpected payload: %+v", p)
	}

	// Tamper last char
	tampered := tok[:len(tok)-1] + "X"
	if tampered == tok {
		tampered = tok[:len(tok)-1] + "Y"
	}
	if _, err := s.Verify(tampered); err != ErrInvalidToken {
		t.Fatalf("expected ErrInvalidToken, got %v", err)
	}

	// Expired
	now = now.Add(11 * time.Minute)
	if _, err := s.Verify(tok); err != ErrExpiredToken {
		t.Fatalf("expected ErrExpiredToken, got %v", err)
	}
}

func TestDiskCacheLRU(t *testing.T) {
	c, err := NewDiskCache(t.TempDir(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Put(1, "1", bytes.Repeat([]byte("a"), 60)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Millisecond)
	if err := c.Put(2, "1", bytes.Repeat([]byte("b"), 60)); err != nil {
		t.Fatal(err)
	}
	// Item 1 should have been evicted to stay <= 100 bytes
	if f, ok := c.Open(1, "1"); ok {
		_ = f.Close()
		t.Fatalf("expected oldest item 1 to be evicted")
	}
	if f, ok := c.Open(2, "1"); !ok {
		t.Fatalf("expected item 2 to remain in cache")
	} else {
		_ = f.Close()
	}
}
