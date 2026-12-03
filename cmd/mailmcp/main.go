package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/admin"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/attach"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/config"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/demo"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/events"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/logbuf"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/mcpserver"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/notify"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/policy"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
	_ "github.com/Fre0ddy1/Agent-Email-mcp/internal/provider/imapsmtp"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/secret"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/syncer"
)

var version = "0.1.0-dev"

func main() {
	if len(os.Args) < 2 {
		runServe(false)
		return
	}
	switch os.Args[1] {
	case "serve":
		runServe(false)
	case "demo":
		runServe(true)
	case "check-account":
		os.Exit(runCheckAccount(os.Args[2:]))
	case "healthcheck":
		os.Exit(runHealthcheck(os.Args[2:]))
	case "version", "-v", "--version":
		fmt.Printf("mailmcp %s\n", version)
	default:
		fmt.Fprintf(os.Stderr, "Usage: mailmcp <serve|demo|check-account|healthcheck|version>\n")
		os.Exit(2)
	}
}

func runServe(isDemo bool) {
	cfg := config.Load()
	if isDemo {
		cfg.DemoMode = true
		if os.Getenv("MAILMCP_DATA_DIR") == "" {
			cfg.DataDir = "./.demo-data"
		}
		if os.Getenv("MAILMCP_MCP_ADDR") == "" {
			cfg.MCPAddr = ":18080"
		}
		if os.Getenv("MAILMCP_ADMIN_ADDR") == "" {
			cfg.AdminAddr = ":18081"
		}
		if cfg.AdminPassword == "" {
			cfg.AdminPassword = demo.DemoAdminPassword
		}
	}

	logRing := logbuf.New(300)
	logger := slog.New(logRing.Wrap(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: parseLogLevel(cfg.LogLevel)})))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sealer, generatedKey, err := secret.LoadOrGenerate(cfg.MasterKeyB64, cfg.MasterKeyPath())
	if err != nil {
		logger.Error("failed to initialize master key", "err", err)
		os.Exit(1)
	}
	if generatedKey {
		logger.Warn("MAILMCP_MASTER_KEY not set; generated local key file (BACK UP THIS KEY WITH YOUR DATA!)", "path", cfg.MasterKeyPath())
	}

	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		logger.Error("failed to open sqlite store", "path", cfg.DBPath(), "err", err)
		os.Exit(1)
	}
	defer st.Close()

	cache, err := attach.NewDiskCache(cfg.CacheDir(), cfg.CacheMaxBytes)
	if err != nil {
		logger.Error("failed to initialize attachment cache", "err", err)
		os.Exit(1)
	}
	signer := attach.NewSigner(sealer.SigningKey())
	bus := events.NewBus(st)
	pol := policy.NewEngine()
	sy := syncer.NewManager(st, sealer, bus, logger)

	var adm *admin.Server
	disp := notify.NewDispatcher(st, sealer, bus, logger, notify.WithOnUpdate(func(rec store.DeliveryRecord) {
		if adm != nil {
			adm.NotifyDeliveryUpdate(rec)
		}
	}))
	adm = admin.New(cfg, st, sealer, sy, bus, disp, logger)
	adm.SetLogBuffer(logRing)
	adm.StartLiveBridge(ctx)

	if isDemo {
		adm.SetDemoWebhookSecret(demo.DemoWebhookSecret)
		seedRes, err := demo.Bootstrap(ctx, st, sealer, cfg.AdminAddr, logger)
		if err != nil {
			logger.Error("demo bootstrap failed", "err", err)
			os.Exit(1)
		}
		defer seedRes.MockServer.Close()

		interval := 45 * time.Second
		demo.StartPeriodicMailGenerator(ctx, seedRes.MockServer, interval, logger)

		logger.Info("==================================================")
		logger.Info("MailMCP DEMO MODE READY (isolated data dir)", "data_dir", cfg.DataDir)
		logger.Info("Admin UI", "url", "http://localhost"+portPart(cfg.AdminAddr), "username", "admin", "password", seedRes.AdminPassword)
		logger.Info("MCP Endpoint", "url", "http://localhost"+portPart(cfg.MCPAddr)+"/mcp")
		if seedRes.GrokBotToken != "" {
			logger.Info("Demo Agent Token (gorkbot - full)", "token", seedRes.GrokBotToken)
			logger.Info("Demo Agent Token (muse - read-only)", "token", seedRes.MuseToken)
		}
		logger.Info("==================================================")
	}

	pwd, generatedPwd, err := adm.EnsureAdminPassword(ctx, cfg.AdminPassword)
	if err != nil {
		logger.Error("failed to initialize admin password", "err", err)
		os.Exit(1)
	}
	if generatedPwd {
		logger.Warn("MAILMCP_ADMIN_PASSWORD not set; generated initial admin password (change in Settings)", "password", pwd)
	}

	go disp.Run(ctx)
	if err := sy.Start(ctx); err != nil {
		logger.Error("syncer start failed", "err", err)
		os.Exit(1)
	}
	defer sy.Stop()

	mcpSrv := mcpserver.New(cfg, st, sy, bus, pol, signer, cache, logger)
	mcpSrv.StartNotifications(ctx)

	mcpHTTP := &http.Server{
		Addr:              cfg.MCPAddr,
		Handler:           mcpSrv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}
	adminHTTP := &http.Server{
		Addr:              cfg.AdminAddr,
		Handler:           adm.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() {
		logger.Info("MCP HTTP server listening", "addr", cfg.MCPAddr)
		if err := mcpHTTP.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("mcp server: %w", err)
		}
	}()
	go func() {
		logger.Info("Admin HTTP server listening", "addr", cfg.AdminAddr)
		if err := adminHTTP.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("admin server: %w", err)
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutting down gracefully...")
	case err := <-errCh:
		logger.Error("server error", "err", err)
		stop()
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = mcpHTTP.Shutdown(shutCtx)
	_ = adminHTTP.Shutdown(shutCtx)
}

func runCheckAccount(args []string) int {
	fs := flag.NewFlagSet("check-account", flag.ExitOnError)
	email := fs.String("email", "", "Account email address")
	preset := fs.String("preset", "", "Provider preset (qq|163|126|icloud|aliyun|custom)")
	imapHost := fs.String("imap-host", "", "IMAP host override")
	imapPort := fs.Int("imap-port", 0, "IMAP port override")
	imapTLS := fs.String("imap-tls", "", "IMAP TLS mode (tls|starttls|plain)")
	smtpHost := fs.String("smtp-host", "", "SMTP host override")
	smtpPort := fs.Int("smtp-port", 0, "SMTP port override")
	smtpTLS := fs.String("smtp-tls", "", "SMTP TLS mode (tls|starttls|plain)")
	user := fs.String("user", "", "Username (defaults to email)")
	pass := fs.String("password", "", "Authorization code / app-specific password")
	_ = fs.Parse(args)

	if *email == "" || *pass == "" {
		fmt.Fprintln(os.Stderr, "Usage: mailmcp check-account --email you@163.com --password <auth-code> [--preset 163]")
		return 2
	}
	p := provider.DetectPreset(*email)
	if *preset != "" {
		if found, ok := provider.PresetByID(*preset); ok {
			p = found
		}
	}
	cfg := provider.AccountConfig{
		ID:       "cli-check",
		Email:    *email,
		Kind:     "imap",
		Preset:   p.ID,
		IMAPHost: p.IMAPHost,
		IMAPPort: p.IMAPPort,
		IMAPTLS:  p.IMAPTLS,
		SMTPHost: p.SMTPHost,
		SMTPPort: p.SMTPPort,
		SMTPTLS:  p.SMTPTLS,
		Username: *email,
		Password: *pass,
	}
	if *user != "" {
		cfg.Username = *user
	}
	if *imapHost != "" {
		cfg.IMAPHost = *imapHost
	}
	if *imapPort > 0 {
		cfg.IMAPPort = *imapPort
	}
	if *imapTLS != "" {
		cfg.IMAPTLS = provider.TLSMode(*imapTLS)
	}
	if *smtpHost != "" {
		cfg.SMTPHost = *smtpHost
	}
	if *smtpPort > 0 {
		cfg.SMTPPort = *smtpPort
	}
	if *smtpTLS != "" {
		cfg.SMTPTLS = provider.TLSMode(*smtpTLS)
	}

	prov, err := provider.Build(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := prov.TestConnection(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: %v\n", err)
		return 1
	}
	fmt.Printf("OK: %s (%s:%d IMAP + %s:%d SMTP) connected successfully.\n", cfg.Email, cfg.IMAPHost, cfg.IMAPPort, cfg.SMTPHost, cfg.SMTPPort)
	return 0
}

func runHealthcheck(args []string) int {
	fs := flag.NewFlagSet("healthcheck", flag.ExitOnError)
	cfg := config.Load()
	url := fs.String("url", "http://127.0.0.1"+portPart(cfg.MCPAddr)+"/healthz", "Healthcheck URL")
	_ = fs.Parse(args)

	cli := &http.Client{Timeout: 5 * time.Second}
	resp, err := cli.Get(*url)
	if err != nil {
		fmt.Fprintf(os.Stderr, "unhealthy: %v\n", err)
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "unhealthy: status %d\n", resp.StatusCode)
		return 1
	}
	return 0
}

func parseLogLevel(lvl string) slog.Level {
	switch lvl {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func portPart(addr string) string {
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			return addr[i:]
		}
	}
	return ":8080"
}
