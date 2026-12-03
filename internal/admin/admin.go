package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/config"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/events"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/logbuf"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/notify"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/policy"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/rules"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/secret"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/syncer"
	"github.com/Fre0ddy1/Agent-Email-mcp/web"
	"golang.org/x/crypto/bcrypt"
)

const (
	sessionCookieName = "mailmcp_session"
	sessionTTL        = 24 * time.Hour
	settingPwdHash    = "admin_password_hash"
)

// DemoWebhookItem stores a webhook received by /demo/webhook-inbox in demo mode.
type DemoWebhookItem struct {
	ReceivedAt     string            `json:"received_at"`
	Method         string            `json:"method"`
	Headers        map[string]string `json:"headers"`
	Body           string            `json:"body"`
	EventID        string            `json:"event_id,omitempty"`
	SignatureValid *bool             `json:"signature_valid,omitempty"`
}

// Server serves the Admin REST API, SSE live stream, and embedded Vue SPA.
type Server struct {
	cfg        config.Config
	store      *store.Store
	sealer     *secret.Sealer
	syncer     *syncer.Manager
	bus        *events.Bus
	dispatcher *notify.Dispatcher
	logger     *slog.Logger
	logBuf     *logbuf.Buffer
	startedAt  time.Time

	loginMu   sync.Mutex
	loginHits map[string][]time.Time

	sseMu   sync.RWMutex
	sseSubs map[uint64]chan sseMsg
	sseNext uint64

	demoMu       sync.Mutex
	demoInbox    []DemoWebhookItem
	demoWhSecret string
}

type sseMsg struct {
	event string
	data  string
}

// New creates an Admin Server.
func New(
	cfg config.Config,
	st *store.Store,
	sealer *secret.Sealer,
	sy *syncer.Manager,
	bus *events.Bus,
	disp *notify.Dispatcher,
	logger *slog.Logger,
) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		cfg:       cfg,
		store:     st,
		sealer:    sealer,
		syncer:    sy,
		bus:       bus,
		dispatcher: disp,
		logger:    logger,
		startedAt: time.Now(),
		loginHits: make(map[string][]time.Time),
		sseSubs:   make(map[uint64]chan sseMsg),
	}
}

// SetDemoWebhookSecret sets the secret used to verify signatures in /demo/webhook-inbox.
func (s *Server) SetDemoWebhookSecret(sec string) {
	s.demoMu.Lock()
	s.demoWhSecret = sec
	s.demoMu.Unlock()
}

// SetLogBuffer attaches an in-memory log ring buffer so the Admin UI can display recent runtime logs.
func (s *Server) SetLogBuffer(buf *logbuf.Buffer) {
	s.logBuf = buf
}

// EnsureAdminPassword initializes the admin password hash if not yet set.
// Returns (generatedPlaintext, wasGenerated, error).
func (s *Server) EnsureAdminPassword(ctx context.Context, configuredPwd string) (string, bool, error) {
	if _, err := s.store.GetSetting(ctx, settingPwdHash); err == nil {
		return "", false, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", false, err
	}

	pwd := strings.TrimSpace(configuredPwd)
	generated := false
	if pwd == "" {
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		pwd = hex.EncodeToString(b)[:16]
		generated = true
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pwd), bcrypt.DefaultCost)
	if err != nil {
		return "", false, err
	}
	if err := s.store.SetSetting(ctx, settingPwdHash, string(hash)); err != nil {
		return "", false, err
	}
	return pwd, generated, nil
}

// StartLiveBridge forwards EventBus, Syncer status, and Dispatcher delivery updates to Admin SSE subscribers.
func (s *Server) StartLiveBridge(ctx context.Context) {
	if s.syncer != nil {
		s.syncer.SetStatusCallback(func(accountID, status, lastErr string) {
			b, _ := json.Marshal(map[string]string{
				"account_id": accountID,
				"status":     status,
				"last_error": lastErr,
			})
			s.broadcastSSE("account_status", string(b))
		})
		s.syncer.SetProgressCallback(func(p syncer.SyncProgress) {
			b, _ := json.Marshal(p)
			s.broadcastSSE("sync_progress", string(b))
		})
	}
	if s.bus != nil {
		ch, unsub := s.bus.Subscribe(64)
		go func() {
			defer unsub()
			for {
				select {
				case <-ctx.Done():
					return
				case ev, ok := <-ch:
					if !ok {
						return
					}
					b, _ := json.Marshal(ev)
					s.broadcastSSE("event", string(b))
				}
			}
		}()
	}
}

// NotifyDeliveryUpdate broadcasts a webhook delivery update over Admin SSE.
func (s *Server) NotifyDeliveryUpdate(rec store.DeliveryRecord) {
	b, _ := json.Marshal(rec)
	s.broadcastSSE("delivery", string(b))
}

func (s *Server) broadcastSSE(evName, data string) {
	s.sseMu.RLock()
	defer s.sseMu.RUnlock()
	for _, ch := range s.sseSubs {
		select {
		case ch <- sseMsg{event: evName, data: data}:
		default:
		}
	}
}

// Handler builds the HTTP router for Admin API, SSE stream, demo inbox, and embedded Vue SPA.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Auth endpoints (public)
	mux.HandleFunc("POST /api/admin/login", s.handleLogin)
	mux.HandleFunc("POST /api/admin/logout", s.handleLogout)
	mux.HandleFunc("GET /api/admin/me", s.handleMe)

	// Protected API endpoints
	mux.Handle("GET /api/admin/overview", s.requireAuth(s.handleOverview))
	mux.Handle("GET /api/admin/presets", s.requireAuth(s.handlePresets))

	mux.Handle("GET /api/admin/accounts", s.requireAuth(s.handleListAccounts))
	mux.Handle("POST /api/admin/accounts", s.requireAuth(s.handleSaveAccount))
	mux.Handle("PUT /api/admin/accounts/{id}", s.requireAuth(s.handleSaveAccount))
	mux.Handle("DELETE /api/admin/accounts/{id}", s.requireAuth(s.handleDeleteAccount))
	mux.Handle("POST /api/admin/accounts/{id}/test", s.requireAuth(s.handleTestAccount))
	mux.Handle("POST /api/admin/accounts/test-draft", s.requireAuth(s.handleTestDraftAccount))
	mux.Handle("POST /api/admin/accounts/{id}/sync", s.requireAuth(s.handleTriggerSync))
	mux.Handle("POST /api/admin/accounts/{id}/rebaseline", s.requireAuth(s.handleRebaselineAccount))
	mux.Handle("GET /api/admin/accounts/{id}/folders", s.requireAuth(s.handleAccountFolders))
	mux.Handle("POST /api/admin/accounts/{id}/test-send", s.requireAuth(s.handleTestSendAccount))

	mux.Handle("GET /api/admin/messages", s.requireAuth(s.handleListMessages))
	mux.Handle("GET /api/admin/messages/{id}", s.requireAuth(s.handleGetMessage))

	mux.Handle("GET /api/admin/logs", s.requireAuth(s.handleListLogs))
	mux.Handle("POST /api/admin/maintenance/cleanup", s.requireAuth(s.handleMaintenanceCleanup))

	mux.Handle("GET /api/admin/tokens", s.requireAuth(s.handleListTokens))
	mux.Handle("POST /api/admin/tokens", s.requireAuth(s.handleCreateToken))
	mux.Handle("PUT /api/admin/tokens/{id}", s.requireAuth(s.handleUpdateToken))
	mux.Handle("DELETE /api/admin/tokens/{id}", s.requireAuth(s.handleDeleteToken))

	mux.Handle("GET /api/admin/targets", s.requireAuth(s.handleListTargets))
	mux.Handle("POST /api/admin/targets", s.requireAuth(s.handleSaveTarget))
	mux.Handle("PUT /api/admin/targets/{id}", s.requireAuth(s.handleSaveTarget))
	mux.Handle("DELETE /api/admin/targets/{id}", s.requireAuth(s.handleDeleteTarget))
	mux.Handle("POST /api/admin/targets/{id}/test", s.requireAuth(s.handleTestTarget))

	mux.Handle("GET /api/admin/rules", s.requireAuth(s.handleGetRules))
	mux.Handle("PUT /api/admin/rules", s.requireAuth(s.handleSaveRules))
	mux.Handle("POST /api/admin/rules/test", s.requireAuth(s.handleTestRules))

	mux.Handle("GET /api/admin/events", s.requireAuth(s.handleListEvents))
	mux.Handle("GET /api/admin/deliveries", s.requireAuth(s.handleListDeliveries))
	mux.Handle("POST /api/admin/deliveries/{id}/redeliver", s.requireAuth(s.handleRedeliver))
	mux.Handle("GET /api/admin/audit", s.requireAuth(s.handleListAudit))

	mux.Handle("GET /api/admin/settings", s.requireAuth(s.handleGetSettings))
	mux.Handle("PUT /api/admin/settings", s.requireAuth(s.handleSaveSettings))
	mux.Handle("POST /api/admin/password", s.requireAuth(s.handleChangePassword))

	mux.Handle("GET /api/admin/stream", s.requireAuth(s.handleSSEStream))

	// Demo webhook receiver & viewer
	if s.cfg.DemoMode {
		mux.HandleFunc("POST /demo/webhook-inbox", s.handleDemoWebhookInbox)
		mux.Handle("GET /api/admin/demo/inbox", s.requireAuth(s.handleListDemoInbox))
	}

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// Embedded Vue SPA static handler
	mux.Handle("/", s.spaHandler())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	})
}

// ---------------- Auth & CSRF Middleware ----------------

func (s *Server) checkLoginRateLimit(r *http.Request) bool {
	ip := clientIP(r, s.cfg.TrustProxy)
	now := time.Now()
	cutoff := now.Add(-5 * time.Minute)

	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	if len(s.loginHits) > 512 {
		for k, v := range s.loginHits {
			if len(v) == 0 || !v[len(v)-1].After(cutoff) {
				delete(s.loginHits, k)
			}
		}
	}
	hits := s.loginHits[ip]
	kept := hits[:0]
	for _, ts := range hits {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= 10 {
		s.loginHits[ip] = kept
		return false
	}
	s.loginHits[ip] = append(kept, now)
	return true
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.checkLoginRateLimit(r) {
		writeError(w, http.StatusTooManyRequests, "登录尝试过于频繁，请稍后再试")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	hash, err := s.store.GetSetting(r.Context(), settingPwdHash)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "admin password not initialized")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)); err != nil {
		writeError(w, http.StatusUnauthorized, "密码错误")
		return
	}

	rawSess := randomHex(32)
	csrf := randomHex(24)
	sessID := sha256Hex(rawSess)
	now := time.Now().UTC()
	if err := s.store.CreateAdminSession(r.Context(), store.AdminSession{
		ID:        sessID,
		CSRFToken: csrf,
		ExpiresAt: now.Add(sessionTTL),
		CreatedAt: now,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	secure := r.TLS != nil || (s.cfg.TrustProxy && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    rawSess,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"csrf_token":    csrf,
		"demo_mode":     s.cfg.DemoMode,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		_ = s.store.DeleteAdminSession(r.Context(), sha256Hex(c.Value))
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.getSession(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "not authenticated")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"csrf_token":    sess.CSRFToken,
		"demo_mode":     s.cfg.DemoMode,
	})
}

func (s *Server) getSession(r *http.Request) (store.AdminSession, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return store.AdminSession{}, false
	}
	sess, err := s.store.GetAdminSession(r.Context(), sha256Hex(c.Value))
	if err != nil {
		return store.AdminSession{}, false
	}
	return sess, true
}

func (s *Server) requireAuth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := s.getSession(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if r.Header.Get("X-CSRF-Token") != sess.CSRFToken {
				writeError(w, http.StatusForbidden, "invalid CSRF token")
				return
			}
		}
		next(w, r)
	})
}

// ---------------- Overview & Presets ----------------

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	accs, err := s.store.ListAccounts(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	stats, _ := s.store.Stats24h(r.Context())
	dbStats, _ := s.store.DBStats(r.Context())
	progress := map[string]syncer.SyncProgress{}
	if s.syncer != nil {
		progress = s.syncer.GetProgress()
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts":      accs,
		"stats":         stats,
		"db_stats":      dbStats,
		"sync_progress": progress,
		"demo_mode":     s.cfg.DemoMode,
		"runtime": map[string]any{
			"alloc_mb":   float64(ms.Alloc) / (1024 * 1024),
			"sys_mb":     float64(ms.Sys) / (1024 * 1024),
			"goroutines": runtime.NumGoroutine(),
			"uptime_sec": int64(time.Since(s.startedAt).Seconds()),
		},
	})
}

func (s *Server) handlePresets(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"presets": provider.Presets})
}

// ---------------- Accounts ----------------

type accountPayload struct {
	ID                 string   `json:"id"`
	Email              string   `json:"email"`
	DisplayName        string   `json:"display_name"`
	Preset             string   `json:"preset"`
	IMAPHost           string   `json:"imap_host"`
	IMAPPort           int      `json:"imap_port"`
	IMAPTLS            string   `json:"imap_tls"`
	SMTPHost           string   `json:"smtp_host"`
	SMTPPort           int      `json:"smtp_port"`
	SMTPTLS            string   `json:"smtp_tls"`
	Username           string   `json:"username"`
	Password           string   `json:"password"` // optional on edit
	SaveSentCopy       bool     `json:"save_sent_copy"`
	AllowSend          bool     `json:"allow_send"`
	AllowDelete        bool     `json:"allow_delete"`
	PollFolders        []string `json:"poll_folders"`
	IdleRefreshSec     int      `json:"idle_refresh_sec"`
	PollIntervalSec    int      `json:"poll_interval_sec"`
	InsecureSkipVerify bool     `json:"insecure_skip_verify"`
	Enabled            bool     `json:"enabled"`
}

func (s *Server) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	accs, err := s.store.ListAccounts(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	progress := map[string]syncer.SyncProgress{}
	if s.syncer != nil {
		progress = s.syncer.GetProgress()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts":      accs,
		"sync_progress": progress,
	})
}

func (s *Server) handleSaveAccount(w http.ResponseWriter, r *http.Request) {
	var p accountPayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if pathID := r.PathValue("id"); pathID != "" {
		p.ID = pathID
	}
	p.ID = strings.TrimSpace(p.ID)
	if p.ID == "" {
		p.ID = slugify(p.Email)
	}
	if p.Email == "" || p.IMAPHost == "" || p.IMAPPort <= 0 {
		writeError(w, http.StatusBadRequest, "email, imap_host, and imap_port are required")
		return
	}
	if p.Username == "" {
		p.Username = p.Email
	}
	var secEnc string
	if p.Password != "" {
		enc, err := s.sealer.Seal(p.Password)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		secEnc = enc
	}

	acc := store.Account{
		ID:                 p.ID,
		Email:              strings.TrimSpace(p.Email),
		DisplayName:        strings.TrimSpace(p.DisplayName),
		Kind:               "imap",
		Preset:             p.Preset,
		AuthMethod:         string(provider.AuthPassword),
		IMAPHost:           strings.TrimSpace(p.IMAPHost),
		IMAPPort:           p.IMAPPort,
		IMAPTLS:            nonEmpty(p.IMAPTLS, "tls"),
		SMTPHost:           strings.TrimSpace(p.SMTPHost),
		SMTPPort:           p.SMTPPort,
		SMTPTLS:            nonEmpty(p.SMTPTLS, "tls"),
		Username:           strings.TrimSpace(p.Username),
		SecretEnc:          secEnc,
		SaveSentCopy:       p.SaveSentCopy,
		AllowSend:          p.AllowSend,
		AllowDelete:        p.AllowDelete,
		PollFolders:        p.PollFolders,
		IdleRefreshSec:     p.IdleRefreshSec,
		PollIntervalSec:    p.PollIntervalSec,
		InsecureSkipVerify: p.InsecureSkipVerify,
		Enabled:            p.Enabled,
	}
	if err := s.store.UpsertAccount(r.Context(), acc); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.syncer != nil {
		_ = s.syncer.ReloadAccount(r.Context(), acc.ID)
	}
	saved, _ := s.store.GetAccount(r.Context(), acc.ID)
	writeJSON(w, http.StatusOK, map[string]any{"account": saved})
}

func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.syncer != nil {
		s.syncer.RemoveAccount(id)
	}
	if err := s.store.DeleteAccount(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "account not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTestAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.syncer == nil {
		writeError(w, http.StatusServiceUnavailable, "syncer unavailable")
		return
	}
	prov, _, err := s.syncer.ProviderFor(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	tCtx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := prov.TestConnection(tCtx); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTestDraftAccount(w http.ResponseWriter, r *http.Request) {
	var p accountPayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	pwd := p.Password
	if pwd == "" && p.ID != "" {
		if existing, err := s.store.GetAccount(r.Context(), p.ID); err == nil && existing.SecretEnc != "" {
			if dec, err := s.sealer.Open(existing.SecretEnc); err == nil {
				pwd = dec
			}
		}
	}
	prov, err := provider.Build(provider.AccountConfig{
		ID:                 p.ID,
		Email:              p.Email,
		Kind:               "imap",
		Preset:             p.Preset,
		IMAPHost:           p.IMAPHost,
		IMAPPort:           p.IMAPPort,
		IMAPTLS:            provider.TLSMode(nonEmpty(p.IMAPTLS, "tls")),
		SMTPHost:           p.SMTPHost,
		SMTPPort:           p.SMTPPort,
		SMTPTLS:            provider.TLSMode(nonEmpty(p.SMTPTLS, "tls")),
		Username:           nonEmpty(p.Username, p.Email),
		Password:           pwd,
		InsecureSkipVerify: p.InsecureSkipVerify,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	tCtx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := prov.TestConnection(tCtx); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleTriggerSync(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.syncer == nil {
		writeError(w, http.StatusServiceUnavailable, "syncer unavailable")
		return
	}
	if err := s.syncer.TriggerSync(r.Context(), id); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleRebaselineAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.syncer == nil {
		writeError(w, http.StatusServiceUnavailable, "syncer unavailable")
		return
	}
	var req struct {
		Days    int      `json:"days"`    // 0 = configured index_days, -1 = all history, >0 = N days
		Folders []string `json:"folders"` // optional subset; empty = INBOX + PollFolders
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
	}
	if err := s.syncer.TriggerRebaseline(r.Context(), id, req.Days, req.Folders); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "started": true})
}

func (s *Server) handleAccountFolders(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.store.GetAccount(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "account not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	refresh := r.URL.Query().Get("refresh") == "1" || r.URL.Query().Get("refresh") == "true"
	folders, err := s.store.ListFolders(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if (refresh || len(folders) == 0) && s.syncer != nil {
		fCtx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		var live []provider.Folder
		if serr := s.syncer.WithSession(fCtx, id, func(sess provider.Session) error {
			var lerr error
			live, lerr = sess.ListFolders(fCtx)
			return lerr
		}); serr == nil {
			for _, lf := range live {
				_, _ = s.store.UpsertFolder(r.Context(), store.Folder{
					AccountID:  id,
					Name:       lf.Name,
					Delimiter:  lf.Delimiter,
					SpecialUse: lf.SpecialUse,
					Attributes: lf.Attributes,
				})
			}
			if reloaded, lerr := s.store.ListFolders(r.Context(), id); lerr == nil {
				folders = reloaded
			}
		} else if refresh {
			writeError(w, http.StatusBadGateway, "刷新文件夹失败: "+serr.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": folders})
}

func (s *Server) handleTestSendAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.syncer == nil {
		writeError(w, http.StatusServiceUnavailable, "syncer unavailable")
		return
	}
	var req struct {
		To string `json:"to"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	}
	prov, accCfg, err := s.syncer.ProviderFor(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "account not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	toAddr := strings.TrimSpace(req.To)
	if toAddr == "" {
		toAddr = accCfg.Email
	}
	sendCtx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	sent, err := prov.Send(sendCtx, provider.OutgoingMessage{
		From:     provider.Address{Name: accCfg.DisplayName, Address: accCfg.Email},
		To:       []provider.Address{{Address: toAddr}},
		Subject:  "[MailMCP] SMTP 发信实测通知",
		TextBody: fmt.Sprintf("这是一封来自 MailMCP 管理后台的 SMTP 发信测试邮件。\n\n账号：%s (%s)\n时间：%s\n\n收到本邮件说明 SMTP 发信链路正常。", accCfg.ID, accCfg.Email, time.Now().Format(time.RFC3339)),
	})
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message_id": sent.MessageID, "to": toAddr})
}

// ---------------- Indexed Messages Browser ----------------

func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var accIDs []string
	if aid := strings.TrimSpace(q.Get("account_id")); aid != "" {
		accIDs = []string{aid}
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 50 {
		limit = 30
	}
	var cursorID int64
	if cur := strings.TrimSpace(q.Get("cursor")); cur != "" {
		if id, err := store.ParseMessageID(cur); err == nil {
			cursorID = id
		}
	}
	var hasAtt *bool
	if q.Get("has_attachment") == "1" || q.Get("has_attachment") == "true" {
		v := true
		hasAtt = &v
	}
	filter := store.MessageSearchFilter{
		Query:         strings.TrimSpace(q.Get("q")),
		AccountIDs:    accIDs,
		Folder:        strings.TrimSpace(q.Get("folder")),
		From:          strings.TrimSpace(q.Get("from")),
		UnreadOnly:    q.Get("unread") == "1" || q.Get("unread") == "true",
		HasAttachment: hasAtt,
		Limit:         limit,
		CursorID:      cursorID,
	}
	msgs, nextCursor, err := s.store.SearchMessages(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	nextStr := ""
	if nextCursor > 0 {
		nextStr = store.FormatMessageID(nextCursor)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"messages":    msgs,
		"next_cursor": nextStr,
	})
}

func (s *Server) handleGetMessage(w http.ResponseWriter, r *http.Request) {
	rowID, err := store.ParseMessageID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	msg, err := s.store.GetMessage(r.Context(), rowID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "message not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	atts, _ := s.store.ListAttachments(r.Context(), msg.ID)

	resp := map[string]any{
		"message":     msg,
		"attachments": atts,
		"text_body":   msg.Snippet,
		"html_body":   "",
		"raw_headers": "",
	}
	if s.syncer != nil {
		fCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		var parsed *provider.ParsedMessage
		if ferr := s.syncer.WithSession(fCtx, msg.AccountID, func(sess provider.Session) error {
			var perr error
			parsed, perr = sess.FetchBody(fCtx, provider.MsgRef{
				Folder:      msg.FolderName,
				UIDValidity: msg.UIDValidity,
				UID:         msg.UID,
			})
			return perr
		}); ferr == nil && parsed != nil {
			resp["text_body"] = parsed.TextBody
			resp["html_body"] = parsed.HTMLBody
			resp["raw_headers"] = parsed.RawHeaders
			if len(atts) == 0 && len(parsed.Attachments) > 0 {
				if uerr := s.store.UpsertAttachments(r.Context(), msg.ID, parsed.Attachments); uerr == nil {
					if reloaded, rerr := s.store.ListAttachments(r.Context(), msg.ID); rerr == nil && len(reloaded) > 0 {
						resp["attachments"] = reloaded
					}
				}
			}
		} else if ferr != nil {
			resp["body_error"] = ferr.Error()
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// ---------------- Runtime Logs & Maintenance ----------------

func (s *Server) handleListLogs(w http.ResponseWriter, r *http.Request) {
	if s.logBuf == nil {
		writeJSON(w, http.StatusOK, map[string]any{"entries": []logbuf.Entry{}})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 300 {
		limit = 150
	}
	entries := s.logBuf.List(q.Get("level"), q.Get("q"), limit)
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleMaintenanceCleanup(w http.ResponseWriter, r *http.Request) {
	all, _ := s.store.AllSettings(r.Context())
	idxDays := parseIntOr(all["index_days"], config.DefaultIndexDays)
	retDays := parseIntOr(all["events_retention_days"], config.DefaultRetentionDays)
	if err := s.store.CleanupOldData(r.Context(), idxDays, retDays); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.store.Vacuum(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	dbStats, _ := s.store.DBStats(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "db_stats": dbStats})
}

// ---------------- Tokens ----------------

type tokenPayload struct {
	Name               string   `json:"name"`
	Accounts           []string `json:"accounts"`
	Tools              []string `json:"tools"`
	WebhookTargetID    string   `json:"webhook_target_id"`
	SendRatePerHour    int      `json:"send_rate_per_hour"`
	RecipientAllowlist []string `json:"recipient_allowlist"`
	Enabled            bool     `json:"enabled"`
}

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListTokens(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": list})
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	var p tokenPayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(p.Name) == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	plain, prefix, hash, err := policy.GenerateToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rec := store.TokenRecord{
		ID:                 "tok_" + randomHex(8),
		Name:               strings.TrimSpace(p.Name),
		TokenPrefix:        prefix,
		TokenHash:          hash,
		Accounts:           p.Accounts,
		Tools:              p.Tools,
		WebhookTargetID:    strings.TrimSpace(p.WebhookTargetID),
		SendRatePerHour:    p.SendRatePerHour,
		RecipientAllowlist: p.RecipientAllowlist,
		Enabled:            p.Enabled,
	}
	if len(rec.Accounts) == 0 {
		rec.Accounts = []string{"*"}
	}
	if len(rec.Tools) == 0 {
		rec.Tools = []string{"read"}
	}
	if err := s.store.CreateToken(r.Context(), rec); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	saved, _ := s.store.GetToken(r.Context(), rec.ID)
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":           saved,
		"token_plaintext": plain, // shown ONCE
	})
}

func (s *Server) handleUpdateToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var p tokenPayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rec := store.TokenRecord{
		ID:                 id,
		Name:               strings.TrimSpace(p.Name),
		Accounts:           p.Accounts,
		Tools:              p.Tools,
		WebhookTargetID:    strings.TrimSpace(p.WebhookTargetID),
		SendRatePerHour:    p.SendRatePerHour,
		RecipientAllowlist: p.RecipientAllowlist,
		Enabled:            p.Enabled,
	}
	if err := s.store.UpdateToken(r.Context(), rec); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "token not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	saved, _ := s.store.GetToken(r.Context(), id)
	writeJSON(w, http.StatusOK, map[string]any{"token": saved})
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteToken(r.Context(), r.PathValue("id")); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "token not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------------- Webhook Targets ----------------

type targetPayload struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	URL        string `json:"url"`
	Secret     string `json:"secret"` // optional on edit
	ConfigJSON string `json:"config_json"`
	Enabled    bool   `json:"enabled"`
}

func (s *Server) handleListTargets(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListWebhookTargets(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": list})
}

func (s *Server) handleSaveTarget(w http.ResponseWriter, r *http.Request) {
	var p targetPayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if pathID := r.PathValue("id"); pathID != "" {
		p.ID = pathID
	}
	p.ID = strings.TrimSpace(p.ID)
	if p.ID == "" {
		p.ID = slugify(p.Name)
	}
	if p.Name == "" || p.URL == "" {
		writeError(w, http.StatusBadRequest, "name and url are required")
		return
	}
	var secEnc string
	if p.Secret != "" {
		enc, err := s.sealer.Seal(p.Secret)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		secEnc = enc
	}
	t := store.WebhookTarget{
		ID:         p.ID,
		Name:       strings.TrimSpace(p.Name),
		Kind:       nonEmpty(p.Kind, "generic"),
		URL:        strings.TrimSpace(p.URL),
		SecretEnc:  secEnc,
		ConfigJSON: nonEmpty(p.ConfigJSON, "{}"),
		Enabled:    p.Enabled,
	}
	if err := s.store.UpsertWebhookTarget(r.Context(), t); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	saved, _ := s.store.GetWebhookTarget(r.Context(), t.ID)
	writeJSON(w, http.StatusOK, map[string]any{"target": saved})
}

func (s *Server) handleDeleteTarget(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteWebhookTarget(r.Context(), r.PathValue("id")); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "target not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTestTarget(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	target, err := s.store.GetWebhookTarget(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "target not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	sampleEv := events.Event{
		EventID:    events.NewEventID(),
		Seq:        0,
		Type:       events.TypeMailReceived,
		OccurredAt: time.Now().UTC().Format(time.RFC3339),
		Account:    events.AccountSummary{ID: "test-account", Email: "demo@qq.com", Provider: "qq"},
		Message: &events.MessageSummary{
			ID:             "m_test",
			MessageID:      "<test@mailmcp.local>",
			Folder:         "INBOX",
			From:           provider.Address{Name: "MailMCP 测试", Address: "noreply@mailmcp.local"},
			To:             []provider.Address{{Address: "demo@qq.com"}},
			Subject:        "Webhook 连通性测试邮件",
			Date:           time.Now().UTC().Format(time.RFC3339),
			Snippet:        "这是一条来自 MailMCP 管理后台的测试推送，用于验证目标地址与签名。",
			HasAttachments: false,
			Attachments:    []events.AttachmentSummary{},
			Flags:          []string{},
		},
		MatchedRules: []string{"manual-test"},
		ContentTrust: events.ContentTrustUntrusted,
		Hint:         "Call MCP tool get_message with id to read full body.",
	}
	statusCode, snippet, err := s.dispatcher.SendNow(r.Context(), target, sampleEv)
	ok := err == nil && statusCode >= 200 && statusCode < 300
	errStr := ""
	if err != nil {
		errStr = err.Error()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               ok,
		"status_code":      statusCode,
		"response_snippet": snippet,
		"error":            errStr,
	})
}

// ---------------- Rules ----------------

func (s *Server) handleGetRules(w http.ResponseWriter, r *http.Request) {
	recs, err := s.store.ListRules(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	compiled, err := rules.FromStoreRecords(recs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	yamlStr, _ := rules.MarshalYAML(compiled)
	writeJSON(w, http.StatusOK, map[string]any{
		"rules": compiled,
		"yaml":  yamlStr,
	})
}

func (s *Server) handleSaveRules(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Rules []rules.Rule `json:"rules"`
		YAML  string       `json:"yaml"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var list []rules.Rule
	var err error
	if strings.TrimSpace(req.YAML) != "" {
		list, err = rules.ParseYAML(req.YAML)
	} else {
		list, err = rules.Compile(req.Rules)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	recs, err := rules.ToStoreRecords(list)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.ReplaceRules(r.Context(), recs); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	yamlStr, _ := rules.MarshalYAML(list)
	writeJSON(w, http.StatusOK, map[string]any{
		"rules": list,
		"yaml":  yamlStr,
	})
}

func (s *Server) handleTestRules(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Rules  []rules.Rule `json:"rules"`
		YAML   string       `json:"yaml"`
		Sample struct {
			AccountID     string `json:"account_id"`
			Email         string `json:"email"`
			Folder        string `json:"folder"`
			FromName      string `json:"from_name"`
			FromAddress   string `json:"from_address"`
			Subject       string `json:"subject"`
			Snippet       string `json:"snippet"`
			HasAttachment bool   `json:"has_attachment"`
		} `json:"sample"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var compiled []rules.Rule
	var err error
	if strings.TrimSpace(req.YAML) != "" {
		compiled, err = rules.ParseYAML(req.YAML)
	} else if len(req.Rules) > 0 {
		compiled, err = rules.Compile(req.Rules)
	} else {
		recs, lerr := s.store.ListRules(r.Context())
		if lerr != nil {
			writeError(w, http.StatusInternalServerError, lerr.Error())
			return
		}
		compiled, err = rules.FromStoreRecords(recs)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ev := events.Event{
		Type:    events.TypeMailReceived,
		Account: events.AccountSummary{ID: req.Sample.AccountID, Email: req.Sample.Email},
		Message: &events.MessageSummary{
			Folder:         nonEmpty(req.Sample.Folder, "INBOX"),
			From:           provider.Address{Name: req.Sample.FromName, Address: req.Sample.FromAddress},
			Subject:        req.Sample.Subject,
			Snippet:        req.Sample.Snippet,
			HasAttachments: req.Sample.HasAttachment,
		},
	}
	res := rules.Evaluate(compiled, ev)
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

// ---------------- Events, Deliveries, Audit ----------------

func (s *Server) handleListEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	list, err := s.store.ListRecentEvents(r.Context(), q.Get("account_id"), q.Get("type"), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": list})
}

func (s *Server) handleListDeliveries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	list, err := s.store.ListDeliveries(r.Context(), q.Get("status"), q.Get("target_id"), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": list})
}

func (s *Server) handleRedeliver(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid delivery id")
		return
	}
	if err := s.dispatcher.Redeliver(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "delivery not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	list, err := s.store.ListAuditLogs(r.Context(), q.Get("token_id"), q.Get("tool"), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit_logs": list})
}

// ---------------- Settings & Password ----------------

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	all, err := s.store.AllSettings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	dbStats, _ := s.store.DBStats(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"settings": map[string]int{
			"index_days":            parseIntOr(all["index_days"], config.DefaultIndexDays),
			"idle_refresh_seconds":  parseIntOr(all["idle_refresh_seconds"], config.DefaultIdleRefreshS),
			"inbox_poll_seconds":    parseIntOr(all["inbox_poll_seconds"], config.DefaultInboxPollS),
			"poll_interval_seconds": parseIntOr(all["poll_interval_seconds"], config.DefaultPollIntervalS),
			"events_retention_days": parseIntOr(all["events_retention_days"], config.DefaultRetentionDays),
		},
		"db_stats": dbStats,
	})
}

func (s *Server) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IndexDays           int `json:"index_days"`
		IdleRefreshSeconds  int `json:"idle_refresh_seconds"`
		InboxPollSeconds    int `json:"inbox_poll_seconds"`
		PollIntervalSeconds int `json:"poll_interval_seconds"`
		EventsRetentionDays int `json:"events_retention_days"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.IndexDays > 0 {
		_ = s.store.SetSetting(r.Context(), "index_days", strconv.Itoa(req.IndexDays))
	}
	if req.IdleRefreshSeconds >= 30 {
		_ = s.store.SetSetting(r.Context(), "idle_refresh_seconds", strconv.Itoa(req.IdleRefreshSeconds))
	}
	if req.InboxPollSeconds >= 30 && req.InboxPollSeconds <= 600 {
		_ = s.store.SetSetting(r.Context(), "inbox_poll_seconds", strconv.Itoa(req.InboxPollSeconds))
	}
	if req.PollIntervalSeconds >= 60 {
		_ = s.store.SetSetting(r.Context(), "poll_interval_seconds", strconv.Itoa(req.PollIntervalSeconds))
	}
	if req.EventsRetentionDays > 0 {
		_ = s.store.SetSetting(r.Context(), "events_retention_days", strconv.Itoa(req.EventsRetentionDays))
	}
	s.handleGetSettings(w, r)
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.NewPassword) < 8 {
		writeError(w, http.StatusBadRequest, "新密码长度至少 8 位")
		return
	}
	hash, err := s.store.GetSetting(r.Context(), settingPwdHash)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.CurrentPassword)); err != nil {
		writeError(w, http.StatusUnauthorized, "当前密码不正确")
		return
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.store.SetSetting(r.Context(), settingPwdHash, string(newHash)); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------------- SSE Live Stream ----------------

func (s *Server) handleSSEStream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan sseMsg, 32)
	s.sseMu.Lock()
	s.sseNext++
	id := s.sseNext
	s.sseSubs[id] = ch
	s.sseMu.Unlock()
	defer func() {
		s.sseMu.Lock()
		delete(s.sseSubs, id)
		s.sseMu.Unlock()
	}()

	_, _ = fmt.Fprint(w, ": connected\n\n")
	fl.Flush()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case msg := <-ch:
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", msg.event, msg.data)
			fl.Flush()
		}
	}
}

// ---------------- Demo Webhook Inbox ----------------

func (s *Server) handleDemoWebhookInbox(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 256*1024))
	hdrs := map[string]string{}
	for _, k := range []string{"Content-Type", "Idempotency-Key", "X-MailMCP-Event-Id", "X-MailMCP-Signature", "Authorization"} {
		if v := r.Header.Get(k); v != "" {
			hdrs[k] = v
		}
	}
	item := DemoWebhookItem{
		ReceivedAt: time.Now().UTC().Format(time.RFC3339),
		Method:     r.Method,
		Headers:    hdrs,
		Body:       string(body),
		EventID:    r.Header.Get("X-MailMCP-Event-Id"),
	}
	s.demoMu.Lock()
	if s.demoWhSecret != "" && r.Header.Get("X-MailMCP-Signature") != "" {
		valid := notify.VerifySignature(s.demoWhSecret, r.Header.Get("X-MailMCP-Signature"), body, time.Now(), 5*time.Minute)
		item.SignatureValid = &valid
	}
	s.demoInbox = append([]DemoWebhookItem{item}, s.demoInbox...)
	if len(s.demoInbox) > 50 {
		s.demoInbox = s.demoInbox[:50]
	}
	s.demoMu.Unlock()

	b, _ := json.Marshal(item)
	s.broadcastSSE("demo_webhook", string(b))
	writeJSON(w, http.StatusOK, map[string]any{"received": true, "event_id": item.EventID})
}

func (s *Server) handleListDemoInbox(w http.ResponseWriter, _ *http.Request) {
	s.demoMu.Lock()
	cp := append([]DemoWebhookItem(nil), s.demoInbox...)
	s.demoMu.Unlock()
	if cp == nil {
		cp = []DemoWebhookItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": cp})
}

// ---------------- Embedded SPA ----------------

func (s *Server) spaHandler() http.Handler {
	if !web.HasBuiltIndex() {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>MailMCP</title></head><body style="font-family:sans-serif;padding:40px"><h2>MailMCP 管理后台前端未构建</h2><p>请运行 <code>npm --prefix web run build</code> 后重新编译二进制。</p></body></html>`))
		})
	}
	distFS, err := web.DistFS()
	if err != nil {
		return http.NotFoundHandler()
	}
	fileSrv := http.FileServer(http.FS(distFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if clean == "" || clean == "." {
			clean = "index.html"
		}
		if _, err := fs.Stat(distFS, clean); err == nil {
			fileSrv.ServeHTTP(w, r)
			return
		}
		// SPA client-side route fallback -> index.html
		indexBytes, err := fs.ReadFile(distFS, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(indexBytes)
	})
}

// ---------------- Utilities ----------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			return xri
		}
		// Use the rightmost entry appended by the trusted reverse proxy (e.g. SafeLine/Nginx)
		// rather than the leftmost client-supplied value which can be spoofed.
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				if p := strings.TrimSpace(parts[i]); p != "" {
					return p
				}
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if r == '@' || r == '.' || r == '-' || r == '_' || r == ' ' {
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "item-" + randomHex(4)
	}
	return out
}

func nonEmpty(v, def string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func parseIntOr(s string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n > 0 {
		return n
	}
	return def
}
