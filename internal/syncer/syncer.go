package syncer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/config"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/events"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/secret"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
)

// Options tunes supervisor timings (defaults are production-ready; tests can shorten intervals).
type Options struct {
	BackoffMin       time.Duration
	BackoffMax       time.Duration
	AuthRetryDelay   time.Duration
	IdleFallbackPoll time.Duration
	OpsIdleTimeout   time.Duration
	CleanupInterval  time.Duration
}

func defaultOptions() Options {
	return Options{
		BackoffMin:       2 * time.Second,
		BackoffMax:       5 * time.Minute,
		AuthRetryDelay:   30 * time.Minute,
		IdleFallbackPoll: 0, // 0 => dynamically read settings["inbox_poll_seconds"] (default 60s)
		OpsIdleTimeout:   60 * time.Second,
		CleanupInterval:  24 * time.Hour,
	}
}

// SyncProgress reports live batch-sync / historical rebaseline progress for an account.
type SyncProgress struct {
	AccountID string `json:"account_id"`
	Folder    string `json:"folder"`
	Running   bool   `json:"running"`
	Mode      string `json:"mode"` // "baseline" | "rebaseline"
	Processed int    `json:"processed"`
	Total     int    `json:"total"`
	Indexed   int    `json:"indexed"`
	Error     string `json:"error,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// Manager supervises all enabled mail accounts, maintains pooled ops connections, and runs cleanup.
type Manager struct {
	store  *store.Store
	sealer *secret.Sealer
	bus    *events.Bus
	logger *slog.Logger
	opts   Options

	mu         sync.Mutex
	rootCtx    context.Context
	cancel     context.CancelFunc
	workers    map[string]*accountWorker
	onStatus   func(accountID, status, lastErr string)
	onProgress func(SyncProgress)
	progress   map[string]SyncProgress
}

// NewManager creates a syncer Manager.
func NewManager(st *store.Store, sealer *secret.Sealer, bus *events.Bus, logger *slog.Logger, opts ...func(*Options)) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	o := defaultOptions()
	for _, fn := range opts {
		fn(&o)
	}
	return &Manager{
		store:    st,
		sealer:   sealer,
		bus:      bus,
		logger:   logger,
		opts:     o,
		workers:  make(map[string]*accountWorker),
		progress: make(map[string]SyncProgress),
	}
}

// SetStatusCallback sets an optional callback notified on account status transitions (e.g. Admin SSE).
func (m *Manager) SetStatusCallback(fn func(accountID, status, lastErr string)) {
	m.mu.Lock()
	m.onStatus = fn
	m.mu.Unlock()
}

// SetProgressCallback sets an optional callback notified on batch sync/rebaseline progress updates.
func (m *Manager) SetProgressCallback(fn func(SyncProgress)) {
	m.mu.Lock()
	m.onProgress = fn
	m.mu.Unlock()
}

// GetProgress returns a snapshot of current/recent sync progress keyed by account ID.
func (m *Manager) GetProgress() map[string]SyncProgress {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]SyncProgress, len(m.progress))
	for k, v := range m.progress {
		out[k] = v
	}
	return out
}

func (m *Manager) emitProgress(p SyncProgress) {
	p.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	m.mu.Lock()
	m.progress[p.AccountID] = p
	cb := m.onProgress
	m.mu.Unlock()
	if cb != nil {
		cb(p)
	}
}

// Start launches supervisors for all enabled accounts and the daily cleanup loop.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	m.rootCtx, m.cancel = context.WithCancel(ctx)
	rootCtx := m.rootCtx
	m.mu.Unlock()

	accounts, err := m.store.ListAccounts(rootCtx)
	if err != nil {
		return err
	}
	for _, acc := range accounts {
		if acc.Enabled {
			m.startWorker(acc)
		} else {
			_ = m.store.UpdateAccountStatus(rootCtx, acc.ID, "disabled", "", false)
		}
	}

	go m.cleanupLoop(rootCtx)
	return nil
}

// Stop cancels all account supervisors and closes pooled ops connections.
func (m *Manager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	workers := make([]*accountWorker, 0, len(m.workers))
	for _, w := range m.workers {
		workers = append(workers, w)
	}
	m.workers = make(map[string]*accountWorker)
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	for _, w := range workers {
		w.stop()
	}
}

// ReloadAccount restarts (or stops) the supervisor for accountID after config changes.
func (m *Manager) ReloadAccount(ctx context.Context, accountID string) error {
	m.RemoveAccount(accountID)
	acc, err := m.store.GetAccount(ctx, accountID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	if !acc.Enabled {
		_ = m.store.UpdateAccountStatus(ctx, accountID, "disabled", "", false)
		return nil
	}
	_ = m.store.UpdateAccountStatus(ctx, accountID, "starting", "", false)
	acc.Status = "starting"
	m.startWorker(acc)
	return nil
}

// RemoveAccount stops and removes the supervisor for accountID.
func (m *Manager) RemoveAccount(accountID string) {
	m.mu.Lock()
	w, ok := m.workers[accountID]
	if ok {
		delete(m.workers, accountID)
	}
	m.mu.Unlock()
	if ok {
		w.stop()
	}
}

// TriggerSync performs an immediate incremental sync of INBOX (plus configured PollFolders) for accountID.
func (m *Manager) TriggerSync(ctx context.Context, accountID string) error {
	m.mu.Lock()
	w, ok := m.workers[accountID]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("account %q is not active", accountID)
	}
	if err := w.syncFolder(ctx, "INBOX", false); err != nil {
		return err
	}
	for _, pf := range w.acc.PollFolders {
		if strings.EqualFold(pf, "INBOX") || strings.TrimSpace(pf) == "" {
			continue
		}
		_ = w.syncFolder(ctx, pf, false)
	}
	return nil
}

// TriggerRebaseline starts an asynchronous historical backfill for accountID.
// days == 0 uses the configured index_days setting; days < 0 backfills ALL history; days > 0 backfills the last N days.
// Historical messages are persisted in streaming batches WITHOUT emitting webhook notifications.
func (m *Manager) TriggerRebaseline(_ context.Context, accountID string, days int, folders []string) error {
	m.mu.Lock()
	w, ok := m.workers[accountID]
	if ok && m.progress[accountID].Running {
		m.mu.Unlock()
		return fmt.Errorf("account %q already has a sync job running", accountID)
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("account %q is not active", accountID)
	}

	targetFolders := make([]string, 0, 1+len(w.acc.PollFolders))
	if len(folders) > 0 {
		for _, f := range folders {
			if strings.TrimSpace(f) != "" {
				targetFolders = append(targetFolders, strings.TrimSpace(f))
			}
		}
	} else {
		targetFolders = append(targetFolders, "INBOX")
		for _, pf := range w.acc.PollFolders {
			if !strings.EqualFold(pf, "INBOX") && strings.TrimSpace(pf) != "" {
				targetFolders = append(targetFolders, strings.TrimSpace(pf))
			}
		}
	}

	m.emitProgress(SyncProgress{
		AccountID: accountID,
		Folder:    targetFolders[0],
		Running:   true,
		Mode:      "rebaseline",
	})

	go func() {
		var lastErr string
		totalIndexed := 0
		for _, fn := range targetFolders {
			if w.ctx.Err() != nil {
				lastErr = "canceled"
				break
			}
			n, err := w.syncFolderWithDays(w.ctx, fn, true, days, "rebaseline")
			totalIndexed += n
			if err != nil {
				lastErr = err.Error()
				m.logger.Warn("syncer: historical rebaseline folder failed",
					"account", accountID, "folder", fn, "days", days, "err", err)
			}
		}
		m.emitProgress(SyncProgress{
			AccountID: accountID,
			Folder:    strings.Join(targetFolders, ", "),
			Running:   false,
			Mode:      "rebaseline",
			Indexed:   totalIndexed,
			Error:     lastErr,
		})
	}()
	return nil
}

// BuildAccountConfig loads and decrypts provider.AccountConfig for accountID.
func (m *Manager) BuildAccountConfig(ctx context.Context, accountID string) (provider.AccountConfig, store.Account, error) {
	acc, err := m.store.GetAccount(ctx, accountID)
	if err != nil {
		return provider.AccountConfig{}, store.Account{}, err
	}
	cfg, err := m.toProviderConfig(acc)
	return cfg, acc, err
}

func (m *Manager) toProviderConfig(acc store.Account) (provider.AccountConfig, error) {
	pwd := ""
	if acc.SecretEnc != "" && m.sealer != nil {
		dec, err := m.sealer.Open(acc.SecretEnc)
		if err != nil {
			return provider.AccountConfig{}, fmt.Errorf("decrypt secret for %s: %w", acc.ID, err)
		}
		pwd = dec
	}
	return provider.AccountConfig{
		ID:                 acc.ID,
		Email:              acc.Email,
		DisplayName:        acc.DisplayName,
		Kind:               acc.Kind,
		Preset:             acc.Preset,
		AuthMethod:         provider.AuthMethod(acc.AuthMethod),
		IMAPHost:           acc.IMAPHost,
		IMAPPort:           acc.IMAPPort,
		IMAPTLS:            provider.TLSMode(acc.IMAPTLS),
		SMTPHost:           acc.SMTPHost,
		SMTPPort:           acc.SMTPPort,
		SMTPTLS:            provider.TLSMode(acc.SMTPTLS),
		Username:           acc.Username,
		Password:           pwd,
		SaveSentCopy:       acc.SaveSentCopy,
		AllowSend:          acc.AllowSend,
		AllowDelete:        acc.AllowDelete,
		PollFolders:        acc.PollFolders,
		IdleRefreshSec:     acc.IdleRefreshSec,
		PollIntervalSec:    acc.PollIntervalSec,
		InsecureSkipVerify: acc.InsecureSkipVerify,
	}, nil
}

// WithSession runs fn with the account's pooled, serialized ops IMAP session.
// If ctx carries no deadline, a 30-second safety deadline is automatically applied so callers never hang indefinitely.
func (m *Manager) WithSession(ctx context.Context, accountID string, fn func(provider.Session) error) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	m.mu.Lock()
	w, ok := m.workers[accountID]
	m.mu.Unlock()
	if ok {
		return w.withOpsSession(ctx, fn)
	}
	// Account not running as worker (e.g., disabled or one-shot CLI): open temporary session
	cfg, _, err := m.BuildAccountConfig(ctx, accountID)
	if err != nil {
		return err
	}
	prov, err := provider.Build(cfg)
	if err != nil {
		return err
	}
	sess, err := prov.Connect(ctx)
	if err != nil {
		return err
	}
	defer sess.Close()
	return fn(sess)
}

// ProviderFor constructs a Provider for one-shot actions like SMTP Send.
func (m *Manager) ProviderFor(ctx context.Context, accountID string) (provider.Provider, provider.AccountConfig, error) {
	cfg, _, err := m.BuildAccountConfig(ctx, accountID)
	if err != nil {
		return nil, provider.AccountConfig{}, err
	}
	prov, err := provider.Build(cfg)
	return prov, cfg, err
}

func (m *Manager) indexDays(ctx context.Context) int {
	if v, err := m.store.GetSetting(ctx, "index_days"); err == nil {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return config.DefaultIndexDays
}

func (m *Manager) retentionDays(ctx context.Context) int {
	if v, err := m.store.GetSetting(ctx, "events_retention_days"); err == nil {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return config.DefaultRetentionDays
}

func (m *Manager) inboxPollInterval(ctx context.Context) time.Duration {
	// Tests may inject a shorter custom IdleFallbackPoll directly via Options.
	if m.opts.IdleFallbackPoll > 0 {
		return m.opts.IdleFallbackPoll
	}
	sec := config.DefaultInboxPollS
	if v, err := m.store.GetSetting(ctx, "inbox_poll_seconds"); err == nil {
		if n, err := strconv.Atoi(v); err == nil && n >= 30 && n <= 600 {
			sec = n
		}
	}
	return time.Duration(sec) * time.Second
}

func (m *Manager) cleanupLoop(ctx context.Context) {
	interval := m.opts.CleanupInterval
	if interval <= 0 {
		interval = 24 * time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := m.store.CleanupOldData(ctx, m.indexDays(ctx), m.retentionDays(ctx)); err != nil {
				m.logger.Warn("syncer: daily cleanup failed", "err", err)
			}
		}
	}
}

func (m *Manager) startWorker(acc store.Account) {
	m.mu.Lock()
	if m.rootCtx == nil {
		m.mu.Unlock()
		return
	}
	wCtx, cancel := context.WithCancel(m.rootCtx)
	w := &accountWorker{
		mgr:        m,
		acc:        acc,
		ctx:        wCtx,
		cancel:     cancel,
		doneCh:     make(chan struct{}),
		syncKickCh: make(chan struct{}, 1),
		opsSem:     make(chan struct{}, 1),
		lastStatus: acc.Status,
	}
	m.workers[acc.ID] = w
	m.mu.Unlock()

	go w.run()
}

// ---------------- Per-account Supervisor ----------------

type accountWorker struct {
	mgr    *Manager
	acc    store.Account
	ctx    context.Context
	cancel context.CancelFunc
	doneCh chan struct{}

	syncKickCh chan struct{}

	opsSem     chan struct{} // capacity-1 context-cancellable semaphore protecting opsSess/opsProv
	opsSess    provider.Session
	opsLastUse time.Time
	opsProv    provider.Provider

	sessRefMu  sync.Mutex
	activeSess provider.Session

	statusMu   sync.Mutex
	lastStatus string
}

func (w *accountWorker) stop() {
	w.cancel()
	// Immediately close any in-flight ops IMAP socket so ReloadAccount/RemoveAccount never blocks
	// waiting for a stalled upstream read.
	w.sessRefMu.Lock()
	active := w.activeSess
	w.sessRefMu.Unlock()
	if active != nil {
		_ = active.Close()
	}
	<-w.doneCh
	w.closeOpsSession()
}

func (w *accountWorker) closeOpsSession() {
	w.opsSem <- struct{}{}
	sess := w.opsSess
	w.opsSess = nil
	<-w.opsSem
	w.sessRefMu.Lock()
	w.activeSess = nil
	w.sessRefMu.Unlock()
	if sess != nil {
		_ = sess.Close()
	}
}

func (w *accountWorker) ensureOpsProviderLocked() (provider.Provider, error) {
	if w.opsProv != nil {
		return w.opsProv, nil
	}
	cfg, err := w.mgr.toProviderConfig(w.acc)
	if err != nil {
		return nil, err
	}
	prov, err := provider.Build(cfg)
	if err != nil {
		return nil, err
	}
	w.opsProv = prov
	return prov, nil
}

// withDedicatedSession opens a fresh temporary IMAP session independent of w.opsSem so
// long-running historical rebaselines never block interactive MCP tool calls (e.g. mark_messages).
func (w *accountWorker) withDedicatedSession(ctx context.Context, fn func(provider.Session) error) error {
	cfg, err := w.mgr.toProviderConfig(w.acc)
	if err != nil {
		return err
	}
	prov, err := provider.Build(cfg)
	if err != nil {
		return err
	}
	sess, err := prov.Connect(ctx)
	if err != nil {
		return err
	}
	defer sess.Close()
	return fn(sess)
}

func (w *accountWorker) withOpsSession(ctx context.Context, fn func(provider.Session) error) error {
	select {
	case w.opsSem <- struct{}{}:
		defer func() { <-w.opsSem }()
	case <-ctx.Done():
		return fmt.Errorf("account %s IMAP session busy: %w", w.acc.ID, ctx.Err())
	}

	prov, err := w.ensureOpsProviderLocked()
	if err != nil {
		return err
	}

	reused := false
	if w.opsSess != nil {
		// Fast liveness probe before reusing a pooled socket so half-open NAT/server drops
		// recover in <=3s instead of hanging until the full operation deadline.
		pingCtx, pingCancel := context.WithTimeout(ctx, 3*time.Second)
		pingErr := w.opsSess.Ping(pingCtx)
		pingCancel()
		if pingErr != nil {
			_ = w.opsSess.Close()
			w.opsSess = nil
			w.sessRefMu.Lock()
			w.activeSess = nil
			w.sessRefMu.Unlock()
		} else {
			reused = true
		}
	}

	if w.opsSess == nil {
		sess, derr := prov.Connect(ctx)
		if derr != nil {
			return derr
		}
		w.opsSess = sess
		w.sessRefMu.Lock()
		w.activeSess = sess
		w.sessRefMu.Unlock()
	}

	w.opsLastUse = time.Now()
	err = fn(w.opsSess)
	if err != nil {
		// Drop session on error so next call establishes a fresh connection
		_ = w.opsSess.Close()
		w.opsSess = nil
		w.sessRefMu.Lock()
		w.activeSess = nil
		w.sessRefMu.Unlock()

		// If the reused socket died mid-command while ctx still has budget, transparently reconnect & retry once.
		if reused && ctx.Err() == nil && !errors.Is(err, provider.ErrAuthFailed) {
			sess, derr := prov.Connect(ctx)
			if derr != nil {
				return err
			}
			w.opsSess = sess
			w.sessRefMu.Lock()
			w.activeSess = sess
			w.sessRefMu.Unlock()
			w.opsLastUse = time.Now()
			if retryErr := fn(w.opsSess); retryErr != nil {
				_ = w.opsSess.Close()
				w.opsSess = nil
				w.sessRefMu.Lock()
				w.activeSess = nil
				w.sessRefMu.Unlock()
				return retryErr
			}
			return nil
		}
	}
	return err
}

func (w *accountWorker) setStatus(status, errMsg string, synced bool) {
	w.statusMu.Lock()
	old := w.lastStatus
	w.lastStatus = status
	w.statusMu.Unlock()

	_ = w.mgr.store.UpdateAccountStatus(w.ctx, w.acc.ID, status, errMsg, synced)
	w.mgr.mu.Lock()
	cb := w.mgr.onStatus
	w.mgr.mu.Unlock()
	if cb != nil {
		cb(w.acc.ID, status, errMsg)
	}

	if old != "" && old != status && (status == "auth_error" || old == "auth_error" || status == "idle") {
		ev := events.Event{
			Type: events.TypeAccountStatusChange,
			Account: events.AccountSummary{
				ID:       w.acc.ID,
				Email:    w.acc.Email,
				Provider: w.acc.Preset,
			},
			StatusChange: &events.StatusChangePayload{
				OldStatus: old,
				NewStatus: status,
				Error:     errMsg,
			},
		}
		dedupe := fmt.Sprintf("status:%s:%s:%d", w.acc.ID, status, time.Now().UnixNano())
		_, _, _ = w.mgr.bus.Publish(w.ctx, dedupe, 0, ev)
	}
}

func (w *accountWorker) run() {
	defer close(w.doneCh)

	cfg, err := w.mgr.toProviderConfig(w.acc)
	if err != nil {
		w.setStatus("auth_error", err.Error(), false)
		return
	}
	prov, err := provider.Build(cfg)
	if err != nil {
		w.setStatus("auth_error", err.Error(), false)
		return
	}
	w.opsSem <- struct{}{}
	w.opsProv = prov
	<-w.opsSem

	// Background goroutine to close idle ops session after OpsIdleTimeout
	go w.opsReaperLoop()
	// Background goroutine to poll non-INBOX folders
	go w.otherFoldersPollLoop()
	// Background goroutine to serialize INBOX incremental sync kicks
	go w.inboxSyncLoop()

	backoff := w.mgr.opts.BackoffMin
	for {
		if w.ctx.Err() != nil {
			return
		}

		// Step 1: Ensure folders and INBOX are synced/baselined
		if err := w.initialAndCatchupSync(w.ctx); err != nil {
			if w.ctx.Err() != nil {
				return
			}
			if errors.Is(err, provider.ErrAuthFailed) {
				w.mgr.logger.Warn("syncer: auth failed", "account", w.acc.ID, "err", err)
				w.setStatus("auth_error", err.Error(), false)
				if !sleepCtx(w.ctx, w.mgr.opts.AuthRetryDelay) {
					return
				}
				continue
			}
			w.mgr.logger.Warn("syncer: sync error, backing off", "account", w.acc.ID, "err", err, "backoff", backoff)
			w.setStatus("reconnecting", err.Error(), false)
			if !sleepCtx(w.ctx, jitter(backoff)) {
				return
			}
			backoff = nextBackoff(backoff, w.mgr.opts.BackoffMax)
			continue
		}

		// Sync succeeded; reset backoff
		backoff = w.mgr.opts.BackoffMin
		w.setStatus("connected", "", true)

		// Step 2: Watch INBOX with IDLE
		watchErr := prov.Watch(w.ctx, "INBOX", func(ev provider.ChangeEvent) {
			switch ev.Kind {
			case "idle_started":
				w.setStatus("idle", "", true)
			case "exists", "flags":
				w.kickInboxSync()
			}
		})
		if w.ctx.Err() != nil {
			return
		}
		if errors.Is(watchErr, provider.ErrIDLEUnsupported) {
			w.mgr.logger.Info("syncer: server lacks IDLE, falling back to polling", "account", w.acc.ID, "detail", watchErr.Error())
			w.setStatus("polling", "", true)
			w.pollInboxFallback()
			continue
		}
		if errors.Is(watchErr, provider.ErrAuthFailed) {
			w.setStatus("auth_error", watchErr.Error(), false)
			if !sleepCtx(w.ctx, w.mgr.opts.AuthRetryDelay) {
				return
			}
			continue
		}

		w.mgr.logger.Warn("syncer: IDLE watch dropped, reconnecting", "account", w.acc.ID, "err", watchErr)
		w.setStatus("reconnecting", errString(watchErr), false)
		w.closeOpsSession()
		if !sleepCtx(w.ctx, jitter(backoff)) {
			return
		}
		backoff = nextBackoff(backoff, w.mgr.opts.BackoffMax)
	}
}

func (w *accountWorker) kickInboxSync() {
	select {
	case w.syncKickCh <- struct{}{}:
	default:
	}
}

func (w *accountWorker) inboxSyncLoop() {
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-w.syncKickCh:
			if err := w.syncFolder(w.ctx, "INBOX", false); err != nil && w.ctx.Err() == nil {
				w.mgr.logger.Warn("syncer: incremental INBOX sync failed", "account", w.acc.ID, "err", err)
			}
		}
	}
}

func (w *accountWorker) pollInboxFallback() {
	for {
		interval := w.mgr.inboxPollInterval(w.ctx)
		timer := time.NewTimer(interval)
		select {
		case <-w.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			if err := w.syncFolder(w.ctx, "INBOX", false); err != nil {
				if errors.Is(err, provider.ErrAuthFailed) {
					w.setStatus("auth_error", err.Error(), false)
					return
				}
				w.mgr.logger.Warn("syncer: INBOX fallback poll error", "account", w.acc.ID, "err", err)
			} else {
				_ = w.mgr.store.UpdateAccountStatus(w.ctx, w.acc.ID, "polling", "", true)
			}
		}
	}
}

func (w *accountWorker) otherFoldersPollLoop() {
	interval := time.Duration(w.acc.PollIntervalSec) * time.Second
	if interval <= 0 {
		interval = 10 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-ticker.C:
			for _, f := range w.acc.PollFolders {
				if strings.EqualFold(f, "INBOX") || strings.TrimSpace(f) == "" {
					continue
				}
				if err := w.syncFolder(w.ctx, f, false); err != nil && w.ctx.Err() == nil {
					w.mgr.logger.Warn("syncer: folder poll error", "account", w.acc.ID, "folder", f, "err", err)
				}
			}
		}
	}
}

func (w *accountWorker) opsReaperLoop() {
	timeout := w.mgr.opts.OpsIdleTimeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	check := timeout / 2
	if check < time.Second {
		check = time.Second
	}
	ticker := time.NewTicker(check)
	defer ticker.Stop()
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-ticker.C:
			select {
			case w.opsSem <- struct{}{}:
				if w.opsSess != nil && time.Since(w.opsLastUse) >= timeout {
					sess := w.opsSess
					w.opsSess = nil
					w.sessRefMu.Lock()
					w.activeSess = nil
					w.sessRefMu.Unlock()
					<-w.opsSem
					_ = sess.Close()
				} else {
					<-w.opsSem
				}
			default:
				// Ops session is actively in use; skip reap this tick
			}
		}
	}
}

func (w *accountWorker) initialAndCatchupSync(ctx context.Context) error {
	// Refresh folder list with bounded per-op timeout
	var folders []provider.Folder
	listCtx, listCancel := context.WithTimeout(ctx, 30*time.Second)
	err := w.withOpsSession(listCtx, func(sess provider.Session) error {
		var lerr error
		folders, lerr = sess.ListFolders(listCtx)
		return lerr
	})
	listCancel()
	if err != nil {
		return err
	}
	for _, f := range folders {
		_, _ = w.mgr.store.UpsertFolder(ctx, store.Folder{
			AccountID:  w.acc.ID,
			Name:       f.Name,
			Delimiter:  f.Delimiter,
			SpecialUse: f.SpecialUse,
			Attributes: f.Attributes,
		})
	}

	if err := w.syncFolder(ctx, "INBOX", false); err != nil {
		return err
	}
	for _, pf := range w.acc.PollFolders {
		if strings.EqualFold(pf, "INBOX") || strings.TrimSpace(pf) == "" {
			continue
		}
		_ = w.syncFolder(ctx, pf, false)
	}
	return nil
}

func (w *accountWorker) syncFolder(ctx context.Context, folderName string, forceRebaseline bool) error {
	_, err := w.syncFolderWithDays(ctx, folderName, forceRebaseline, 0, "baseline")
	return err
}

// syncFolderWithDays performs baseline/rebaseline or incremental sync for one folder.
// daysOverride: 0 => configured index_days; < 0 => all history (zero since); > 0 => last N days.
func (w *accountWorker) syncFolderWithDays(ctx context.Context, folderName string, forceRebaseline bool, daysOverride int, mode string) (int, error) {
	folderRec, err := w.mgr.store.GetFolderByName(ctx, w.acc.ID, folderName)
	if errors.Is(err, store.ErrNotFound) {
		folderRec, err = w.mgr.store.UpsertFolder(ctx, store.Folder{
			AccountID: w.acc.ID,
			Name:      folderName,
		})
	}
	if err != nil {
		return 0, err
	}

	var status provider.Status
	statusCtx, statusCancel := context.WithTimeout(ctx, 25*time.Second)
	err = w.withOpsSession(statusCtx, func(sess provider.Session) error {
		var serr error
		status, serr = sess.FolderStatus(statusCtx, folderName)
		return serr
	})
	statusCancel()
	if err != nil {
		return 0, err
	}

	needBaseline := forceRebaseline || !folderRec.Baselined
	uidValidityChanged := folderRec.Baselined && folderRec.UIDValidity != 0 && status.UIDValidity != 0 && status.UIDValidity != folderRec.UIDValidity
	if uidValidityChanged {
		// UIDVALIDITY changed: clear local folder cache and re-establish baseline WITHOUT emitting events
		w.mgr.logger.Warn("syncer: UIDVALIDITY changed, rebaselining folder",
			"account", w.acc.ID, "folder", folderName, "old", folderRec.UIDValidity, "new", status.UIDValidity)
		if err := w.mgr.store.ClearFolderMessages(ctx, folderRec.ID); err != nil {
			return 0, err
		}
		needBaseline = true
		folderRec.LastUID = 0
	}

	opt := provider.FetchOpt{
		IncludeSnippet:  true,
		MaxSnippetBytes: 16 * 1024,
		BatchSize:       50,
	}

	if needBaseline {
		var since time.Time
		switch {
		case daysOverride < 0:
			since = time.Time{} // full history
		case daysOverride > 0:
			since = time.Now().UTC().AddDate(0, 0, -daysOverride)
		default:
			since = time.Now().UTC().AddDate(0, 0, -w.mgr.indexDays(ctx))
		}

		// Skip UIDs already stored in SQLite (same UIDVALIDITY) so historical rebaseline only fetches missing mail
		if !uidValidityChanged && folderRec.UIDValidity != 0 && (status.UIDValidity == 0 || status.UIDValidity == folderRec.UIDValidity) {
			if existing, uerr := w.mgr.store.ListFolderUIDs(ctx, folderRec.ID); uerr == nil && len(existing) > 0 {
				opt.SkipUIDs = existing
			}
		}

		maxUID := folderRec.LastUID
		indexedNew := 0
		opt.OnBatch = func(batch []provider.MessageMeta, processed, total int) error {
			for _, meta := range batch {
				if _, inserted, uerr := w.mgr.store.UpsertMessage(ctx, w.acc.ID, folderRec.ID, meta); uerr != nil {
					w.mgr.logger.Warn("syncer: baseline upsert message failed", "uid", meta.UID, "err", uerr)
				} else if inserted {
					indexedNew++
				}
				if meta.UID > maxUID {
					maxUID = meta.UID
				}
			}
			w.mgr.emitProgress(SyncProgress{
				AccountID: w.acc.ID,
				Folder:    folderName,
				Running:   true,
				Mode:      mode,
				Processed: processed,
				Total:     total,
				Indexed:   indexedNew,
			})
			return nil
		}

		// Per-batch timeouts (45s each) are enforced inside FetchRecent; allow generous overall budget for large mailboxes.
		// Historical rebaseline uses a dedicated session so interactive MCP calls (mark_messages/get_message) are never blocked.
		fetchCtx, fetchCancel := context.WithTimeout(ctx, 20*time.Minute)
		runFetch := w.withOpsSession
		if mode == "rebaseline" {
			runFetch = w.withDedicatedSession
		}
		err := runFetch(fetchCtx, func(sess provider.Session) error {
			metas, ferr := sess.FetchRecent(fetchCtx, folderName, since, opt)
			// Backwards-compatible fallback if a custom Provider ignores OnBatch and returns metas directly
			if len(metas) > 0 && indexedNew == 0 {
				_ = opt.OnBatch(metas, len(metas), len(metas))
			}
			return ferr
		})
		fetchCancel()
		if err != nil {
			// Save partial progress even if interrupted midway, keeping baselined unchanged if first run
			if maxUID > folderRec.LastUID && folderRec.Baselined {
				_ = w.mgr.store.UpdateFolderSyncState(ctx, folderRec.ID, status.UIDValidity, maxUID, status.UIDNext, status.NumMessages, status.NumUnseen, true)
			}
			return indexedNew, err
		}
		if status.UIDNext > 1 && status.UIDNext-1 > maxUID {
			maxUID = status.UIDNext - 1
		}
		w.mgr.logger.Info("syncer: folder baseline completed",
			"account", w.acc.ID, "folder", folderName, "mode", mode,
			"server_messages", status.NumMessages, "indexed", indexedNew,
			"uidvalidity", status.UIDValidity, "last_uid", maxUID, "uidnext", status.UIDNext)
		if mode == "baseline" {
			w.mgr.emitProgress(SyncProgress{
				AccountID: w.acc.ID,
				Folder:    folderName,
				Running:   false,
				Mode:      mode,
				Indexed:   indexedNew,
			})
		}
		return indexedNew, w.mgr.store.UpdateFolderSyncState(ctx, folderRec.ID, status.UIDValidity, maxUID, status.UIDNext, status.NumMessages, status.NumUnseen, true)
	}

	// Incremental sync: fetch UIDs > LastUID
	if status.UIDNext > 0 && status.UIDNext <= folderRec.LastUID+1 && status.NumMessages == folderRec.NumMessages {
		return 0, nil
	}

	var metas []provider.MessageMeta
	incCtx, incCancel := context.WithTimeout(ctx, 60*time.Second)
	err = w.withOpsSession(incCtx, func(sess provider.Session) error {
		var ferr error
		metas, ferr = sess.FetchSince(incCtx, folderName, folderRec.LastUID, opt)
		return ferr
	})
	incCancel()
	if err != nil {
		return 0, err
	}

	maxUID := folderRec.LastUID
	insertedCount := 0
	for _, meta := range metas {
		msgID, inserted, err := w.mgr.store.UpsertMessage(ctx, w.acc.ID, folderRec.ID, meta)
		if err != nil {
			w.mgr.logger.Warn("syncer: upsert new message failed", "uid", meta.UID, "err", err)
			continue
		}
		if meta.UID > maxUID {
			maxUID = meta.UID
		}
		if !inserted {
			continue
		}
		insertedCount++
		w.emitMailReceived(ctx, folderRec.ID, msgID, meta)
	}
	if insertedCount > 0 {
		w.mgr.logger.Info("syncer: new messages synced",
			"account", w.acc.ID, "folder", folderName,
			"fetched", len(metas), "inserted", insertedCount,
			"last_uid", maxUID, "uidnext", status.UIDNext)
	}
	if status.UIDNext > 1 && status.UIDNext-1 > maxUID {
		maxUID = status.UIDNext - 1
	}
	if err := w.mgr.store.UpdateFolderSyncState(ctx, folderRec.ID, status.UIDValidity, maxUID, status.UIDNext, status.NumMessages, status.NumUnseen, true); err != nil {
		return insertedCount, err
	}
	_ = w.mgr.store.UpdateAccountStatus(ctx, w.acc.ID, w.currentStatus(), "", true)
	return insertedCount, nil
}

func (w *accountWorker) currentStatus() string {
	w.statusMu.Lock()
	defer w.statusMu.Unlock()
	if w.lastStatus == "" {
		return "idle"
	}
	return w.lastStatus
}

func (w *accountWorker) emitMailReceived(ctx context.Context, folderID, msgRowID int64, meta provider.MessageMeta) {
	atts, _ := w.mgr.store.ListAttachments(ctx, msgRowID)
	attSummaries := make([]events.AttachmentSummary, 0, len(atts))
	for _, a := range atts {
		attSummaries = append(attSummaries, events.AttachmentSummary{
			ID:          a.ExternalID,
			PartID:      a.PartID,
			Filename:    a.Filename,
			Size:        a.Size,
			ContentType: a.ContentType,
		})
	}
	dateStr := meta.Date.UTC().Format(time.RFC3339)
	if meta.Date.IsZero() {
		dateStr = time.Now().UTC().Format(time.RFC3339)
	}
	to := meta.To
	if to == nil {
		to = []provider.Address{}
	}
	flags := meta.Flags
	if flags == nil {
		flags = []string{}
	}
	ev := events.Event{
		EventID:    events.NewEventID(),
		Type:       events.TypeMailReceived,
		OccurredAt: time.Now().UTC().Format(time.RFC3339),
		Account: events.AccountSummary{
			ID:       w.acc.ID,
			Email:    w.acc.Email,
			Provider: w.acc.Preset,
		},
		Message: &events.MessageSummary{
			ID:             store.FormatMessageID(msgRowID),
			MessageID:      meta.MessageID,
			Folder:         meta.Folder,
			From:           meta.From,
			To:             to,
			Subject:        meta.Subject,
			Date:           dateStr,
			Snippet:        meta.Snippet,
			HasAttachments: meta.HasAttachments || len(attSummaries) > 0,
			Attachments:    attSummaries,
			Flags:          flags,
		},
		ContentTrust: events.ContentTrustUntrusted,
		Hint:         "Call MCP tool get_message with id to read full body.",
	}
	dedupeKey := fmt.Sprintf("mail:%s:%d:%d:%d", w.acc.ID, folderID, meta.UIDValidity, meta.UID)
	if _, _, err := w.mgr.bus.Publish(ctx, dedupeKey, msgRowID, ev); err != nil {
		w.mgr.logger.Warn("syncer: publish mail.received failed", "err", err)
	}
}

func nextBackoff(cur, max time.Duration) time.Duration {
	cur *= 2
	if cur > max {
		return max
	}
	return cur
}

func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	// +/- 20% jitter
	f := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(d) * f)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
