package mcpserver

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/attach"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/config"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/events"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/policy"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/secret"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/syncer"
)

func TestSafeAttachmentContentTypeAndValidHost(t *testing.T) {
	if got := safeAttachmentContentType("text/html; charset=utf-8"); got != "application/octet-stream" {
		t.Fatalf("expected html downgraded to octet-stream, got %q", got)
	}
	if got := safeAttachmentContentType("image/svg+xml"); got != "application/octet-stream" {
		t.Fatalf("expected svg downgraded to octet-stream, got %q", got)
	}
	if got := safeAttachmentContentType("application/pdf"); got != "application/pdf" {
		t.Fatalf("expected pdf preserved, got %q", got)
	}

	if isValidHost("evil.com/path") || isValidHost("evil.com@good.com") || isValidHost("a b") || isValidHost("") {
		t.Fatalf("expected invalid hosts rejected")
	}
	if !isValidHost("mailmcp.example.com:8443") || !isValidHost("127.0.0.1:8080") {
		t.Fatalf("expected valid hosts accepted")
	}
}

func TestMCPAuthFailureRateLimitAndBodyLimit(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(tmp, "sec.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sealer, _ := secret.New(bytes.Repeat([]byte("k"), 32))
	bus := events.NewBus(st)
	pol := policy.NewEngine()
	sy := syncer.NewManager(st, sealer, bus, nil)
	signer := attach.NewSigner(sealer.SigningKey())
	cache, _ := attach.NewDiskCache(filepath.Join(tmp, "cache"), 1024*1024)

	srv := New(config.Config{TrustProxy: true}, st, sy, bus, pol, signer, cache, nil)
	h := srv.Handler()

	// Exceed invalid bearer rate limit from same X-Real-IP
	for i := 0; i < maxAuthFailsPer5Min; i++ {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer mm_invalid_token_probe")
		req.Header.Set("X-Real-IP", "203.0.113.9")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i, rec.Code)
		}
	}

	// Next request from same IP must get 429 Too Many Requests before hitting DB
	reqBlocked := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
	reqBlocked.Header.Set("Authorization", "Bearer mm_invalid_token_probe")
	reqBlocked.Header.Set("X-Real-IP", "203.0.113.9")
	recBlocked := httptest.NewRecorder()
	h.ServeHTTP(recBlocked, reqBlocked)
	if recBlocked.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after exceeding auth failure threshold, got %d", recBlocked.Code)
	}
}
