package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config holds process-level runtime configuration loaded from environment variables.
type Config struct {
	DataDir        string
	MasterKeyB64   string
	AdminPassword  string
	MCPAddr        string
	AdminAddr      string
	PublicBaseURL  string
	CacheMaxBytes  int64
	TrustProxy     bool
	LogLevel       string
	DemoMode       bool
	DemoIntervalMs int
}

const (
	DefaultMCPAddr       = ":8080"
	DefaultAdminAddr     = ":8081"
	DefaultCacheMaxBytes = 500 * 1024 * 1024 // 500 MiB
	DefaultIndexDays     = 90
	DefaultIdleRefreshS  = 540 // 9 minutes
	DefaultInboxPollS    = 60  // 60 seconds fallback when server lacks IDLE (e.g. 126/163)
	DefaultPollIntervalS = 600 // 10 minutes
	DefaultRetentionDays = 30
)

// Load reads Config from environment variables with sensible defaults.
func Load() Config {
	dataDir := getEnv("MAILMCP_DATA_DIR", "./data")
	cacheMax := int64(DefaultCacheMaxBytes)
	if v := strings.TrimSpace(os.Getenv("MAILMCP_CACHE_MAX_BYTES")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			cacheMax = n
		}
	}
	trustProxy := true
	if v := strings.TrimSpace(os.Getenv("MAILMCP_TRUST_PROXY")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			trustProxy = b
		}
	}
	return Config{
		DataDir:       dataDir,
		MasterKeyB64:  strings.TrimSpace(os.Getenv("MAILMCP_MASTER_KEY")),
		AdminPassword: os.Getenv("MAILMCP_ADMIN_PASSWORD"),
		MCPAddr:       getEnv("MAILMCP_MCP_ADDR", DefaultMCPAddr),
		AdminAddr:     getEnv("MAILMCP_ADMIN_ADDR", DefaultAdminAddr),
		PublicBaseURL: strings.TrimRight(strings.TrimSpace(os.Getenv("MAILMCP_PUBLIC_BASE_URL")), "/"),
		CacheMaxBytes: cacheMax,
		TrustProxy:    trustProxy,
		LogLevel:      strings.ToLower(getEnv("MAILMCP_LOG_LEVEL", "info")),
	}
}

// DBPath returns the SQLite database file path.
func (c Config) DBPath() string {
	return filepath.Join(c.DataDir, "mailmcp.db")
}

// CacheDir returns the attachment disk cache directory.
func (c Config) CacheDir() string {
	return filepath.Join(c.DataDir, "cache")
}

// MasterKeyPath returns the fallback master key file path.
func (c Config) MasterKeyPath() string {
	return filepath.Join(c.DataDir, "master.key")
}

func getEnv(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
