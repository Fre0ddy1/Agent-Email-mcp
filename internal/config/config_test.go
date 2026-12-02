package config

import (
	"path/filepath"
	"testing"
)

func TestLoadDefaults(t *testing.T) {
	t.Setenv("MAILMCP_DATA_DIR", "")
	t.Setenv("MAILMCP_MCP_ADDR", "")
	t.Setenv("MAILMCP_ADMIN_ADDR", "")
	t.Setenv("MAILMCP_CACHE_MAX_BYTES", "")
	t.Setenv("MAILMCP_TRUST_PROXY", "")

	cfg := Load()
	if cfg.DataDir != "./data" {
		t.Fatalf("unexpected DataDir: %q", cfg.DataDir)
	}
	if cfg.MCPAddr != ":8080" || cfg.AdminAddr != ":8081" {
		t.Fatalf("unexpected addrs: mcp=%q admin=%q", cfg.MCPAddr, cfg.AdminAddr)
	}
	if cfg.CacheMaxBytes != DefaultCacheMaxBytes {
		t.Fatalf("unexpected CacheMaxBytes: %d", cfg.CacheMaxBytes)
	}
	if !cfg.TrustProxy {
		t.Fatalf("expected TrustProxy default true")
	}
	if cfg.DBPath() != filepath.Join("./data", "mailmcp.db") {
		t.Fatalf("unexpected DBPath: %q", cfg.DBPath())
	}
}

func TestLoadOverrides(t *testing.T) {
	t.Setenv("MAILMCP_DATA_DIR", "/tmp/mm")
	t.Setenv("MAILMCP_MCP_ADDR", "127.0.0.1:18080")
	t.Setenv("MAILMCP_ADMIN_ADDR", "127.0.0.1:18081")
	t.Setenv("MAILMCP_PUBLIC_BASE_URL", "https://mail.example.com/")
	t.Setenv("MAILMCP_CACHE_MAX_BYTES", "1048576")
	t.Setenv("MAILMCP_TRUST_PROXY", "false")

	cfg := Load()
	if cfg.PublicBaseURL != "https://mail.example.com" {
		t.Fatalf("expected trailing slash trimmed, got %q", cfg.PublicBaseURL)
	}
	if cfg.CacheMaxBytes != 1048576 {
		t.Fatalf("unexpected CacheMaxBytes: %d", cfg.CacheMaxBytes)
	}
	if cfg.TrustProxy {
		t.Fatalf("expected TrustProxy false")
	}
}
