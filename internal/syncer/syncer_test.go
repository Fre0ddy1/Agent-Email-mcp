package syncer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/demo"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/events"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/notify"
	_ "github.com/Fre0ddy1/Agent-Email-mcp/internal/provider/imapsmtp"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/secret"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/syncer"
)

func setupTestEnv(t *testing.T, opts demo.MockOptions) (*demo.MockMailServer, *store.Store, *secret.Sealer, *events.Bus) {
	t.Helper()
	srv, err := demo.NewMockMailServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "syncer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sealer, err := secret.New(bytes.Repeat([]byte("k"), 32))
	if err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus(st)
	return srv, st, sealer, bus
}

func addMockAccount(t *testing.T, st *store.Store, sealer *secret.Sealer, srv *demo.MockMailServer, id, email, pass, preset string, pollFolders []string) {
	t.Helper()
	ih, ip := srv.IMAPHostPort()
	sh, sp := srv.SMTPHostPort()
	enc, err := sealer.Seal(pass)
	if err != nil {
		t.Fatal(err)
	}
	err = st.UpsertAccount(context.Background(), store.Account{
		ID: id, Email: email, DisplayName: id, Kind: "imap", Preset: preset,
		IMAPHost: ih, IMAPPort: ip, IMAPTLS: "plain",
		SMTPHost: sh, SMTPPort: sp, SMTPTLS: "plain",
		Username: email, SecretEnc: enc,
		AllowSend: true, AllowDelete: true, PollFolders: pollFolders,
		IdleRefreshSec: 60, PollIntervalSec: 300, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func waitForAccountStatus(t *testing.T, st *store.Store, id, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		acc, err := st.GetAccount(context.Background(), id)
		if err == nil && acc.Status == want {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	acc, _ := st.GetAccount(context.Background(), id)
	t.Fatalf("account %s status=%q, want %q", id, acc.Status, want)
}

func TestSyncerRealtimeAppendToSignedWebhookUnder2s(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, st, sealer, bus := setupTestEnv(t, demo.MockOptions{})
	srv.AddUser("u@qq.com", "pw123")
	addMockAccount(t, st, sealer, srv, "qq-main", "u@qq.com", "pw123", "qq", nil)

	type hookHit struct {
		ev   events.Event
		sig  string
		idem string
		body []byte
		at   time.Time
	}
	hitCh := make(chan hookHit, 4)
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var ev events.Event
		_ = json.Unmarshal(b, &ev)
		hitCh <- hookHit{
			ev:   ev,
			sig:  r.Header.Get("X-MailMCP-Signature"),
			idem: r.Header.Get("Idempotency-Key"),
			body: b,
			at:   time.Now(),
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	encSec, _ := sealer.Seal("wh_live_secret")
	if err := st.UpsertWebhookTarget(ctx, store.WebhookTarget{
		ID: "gorkbot", Name: "GrokBot", Kind: "generic", URL: hookSrv.URL, SecretEnc: encSec, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertRule(ctx, store.RuleRecord{
		ID: "r1", Name: "All", Priority: 10, Enabled: true,
		MatchJSON: `{}`, ActionsJSON: `{"route":["gorkbot"]}`,
	}); err != nil {
		t.Fatal(err)
	}

	disp := notify.NewDispatcher(st, sealer, bus, nil, notify.WithPollPeriod(50*time.Millisecond))
	go disp.Run(ctx)

	mgr := syncer.NewManager(st, sealer, bus, nil)
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer mgr.Stop()

	waitForAccountStatus(t, st, "qq-main", "idle", 3*time.Second)

	// Append a brand new message and measure end-to-end delivery time
	appendAt := time.Now()
	raw := demo.BuildSampleEmail("老板", "boss@corp.com", "u@qq.com", "实时告警测试", "请立即查看系统状态。", "", "", nil)
	if err := srv.AppendRaw("u@qq.com", "INBOX", raw); err != nil {
		t.Fatal(err)
	}

	select {
	case h := <-hitCh:
		latency := h.at.Sub(appendAt)
		if latency > 2*time.Second {
			t.Fatalf("webhook latency %v exceeded 2s budget", latency)
		}
		if h.idem != h.ev.EventID || h.ev.EventID == "" {
			t.Fatalf("Idempotency-Key=%q event_id=%q", h.idem, h.ev.EventID)
		}
		if !notify.VerifySignature("wh_live_secret", h.sig, h.body, time.Now(), 5*time.Minute) {
			t.Fatalf("HMAC signature invalid: %q", h.sig)
		}
		if h.ev.Message == nil || h.ev.Message.Subject != "实时告警测试" {
			t.Fatalf("unexpected event message: %+v", h.ev.Message)
		}
		if h.ev.ContentTrust != events.ContentTrustUntrusted {
			t.Fatalf("missing untrusted content trust marker")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out (>2s) waiting for real-time webhook")
	}
}

func TestSyncerBaseline50MailsZeroEvents(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, st, sealer, bus := setupTestEnv(t, demo.MockOptions{})
	srv.AddUser("u@qq.com", "pw123")
	for i := 1; i <= 50; i++ {
		raw := demo.BuildSampleEmail("Sender", "s@example.com", "u@qq.com", fmt.Sprintf("历史邮件 #%d", i), "历史正文内容", "", "", nil)
		if err := srv.AppendRaw("u@qq.com", "INBOX", raw); err != nil {
			t.Fatal(err)
		}
	}
	addMockAccount(t, st, sealer, srv, "qq-main", "u@qq.com", "pw123", "qq", nil)

	mgr := syncer.NewManager(st, sealer, bus, nil)
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer mgr.Stop()

	waitForAccountStatus(t, st, "qq-main", "idle", 5*time.Second)

	msgs, _, err := st.SearchMessages(ctx, store.MessageSearchFilter{AccountIDs: []string{"qq-main"}, Limit: 50})
	if err != nil || len(msgs) != 50 {
		t.Fatalf("expected 50 baselined messages, got %d err=%v", len(msgs), err)
	}
	evs, err := st.ListRecentEvents(ctx, "qq-main", events.TypeMailReceived, 100)
	if err != nil || len(evs) != 0 {
		t.Fatalf("expected 0 mail.received events on baseline, got %d", len(evs))
	}
}

func TestSyncerDisconnectReconnectNoLossNoDup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, st, sealer, bus := setupTestEnv(t, demo.MockOptions{})
	srv.AddUser("u@qq.com", "pw123")
	addMockAccount(t, st, sealer, srv, "qq-main", "u@qq.com", "pw123", "qq", nil)

	evCh, unsub := bus.Subscribe(32)
	defer unsub()

	mgr := syncer.NewManager(st, sealer, bus, nil, func(o *syncer.Options) {
		o.BackoffMin = 50 * time.Millisecond
		o.BackoffMax = 200 * time.Millisecond
	})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer mgr.Stop()

	waitForAccountStatus(t, st, "qq-main", "idle", 3*time.Second)

	// Force disconnect and immediately append a message while disconnected
	srv.KickAllConnections()
	raw := demo.BuildSampleEmail("DropTest", "drop@example.com", "u@qq.com", "断线期间新邮件", "不能丢也不能重", "", "", nil)
	if err := srv.AppendRaw("u@qq.com", "INBOX", raw); err != nil {
		t.Fatal(err)
	}

	var received []events.Event
	var mu sync.Mutex
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case ev := <-evCh:
			if ev.Type == events.TypeMailReceived {
				mu.Lock()
				received = append(received, ev)
				mu.Unlock()
			}
		case <-time.After(100 * time.Millisecond):
		}
		mu.Lock()
		n := len(received)
		mu.Unlock()
		if n >= 1 {
			break
		}
	}
	// Give extra time to verify no duplicate arrives after reconnect
	time.Sleep(300 * time.Millisecond)
	evs, _ := st.ListRecentEvents(ctx, "qq-main", events.TypeMailReceived, 20)
	if len(evs) != 1 {
		t.Fatalf("expected exactly 1 mail.received event after reconnect, got %d", len(evs))
	}
}

func TestSyncerUIDValidityRebaselineNoStorm(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, st, sealer, bus := setupTestEnv(t, demo.MockOptions{})
	u := srv.AddUser("u@qq.com", "pw123")
	_ = u.Create("Work", nil)
	raw1 := demo.BuildSampleEmail("A", "a@example.com", "u@qq.com", "旧Work邮件", "body1", "", "", nil)
	if err := srv.AppendRaw("u@qq.com", "Work", raw1); err != nil {
		t.Fatal(err)
	}
	addMockAccount(t, st, sealer, srv, "qq-main", "u@qq.com", "pw123", "qq", []string{"Work"})

	mgr := syncer.NewManager(st, sealer, bus, nil)
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer mgr.Stop()

	waitForAccountStatus(t, st, "qq-main", "idle", 3*time.Second)

	// Simulate UIDVALIDITY change by forcing stored uidvalidity to an old value,
	// then appending 5 messages and triggering sync — rebaseline must emit 0 events!
	folderRec, err := st.GetFolderByName(ctx, "qq-main", "Work")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateFolderSyncState(ctx, folderRec.ID, folderRec.UIDValidity+999, folderRec.LastUID, folderRec.UIDNext, folderRec.NumMessages, folderRec.NumUnseen, true); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		raw := demo.BuildSampleEmail("B", "b@example.com", "u@qq.com", fmt.Sprintf("重建邮件 %d", i), "body", "", "", nil)
		_ = srv.AppendRaw("u@qq.com", "Work", raw)
	}

	// Reload account triggers initialAndCatchupSync which inspects Work and detects UIDVALIDITY mismatch
	if err := mgr.ReloadAccount(ctx, "qq-main"); err != nil {
		t.Fatal(err)
	}
	waitForAccountStatus(t, st, "qq-main", "idle", 3*time.Second)

	evs, _ := st.ListRecentEvents(ctx, "qq-main", events.TypeMailReceived, 50)
	if len(evs) != 0 {
		t.Fatalf("expected 0 mail.received events after UIDVALIDITY rebaseline, got %d", len(evs))
	}
	msgs, _, _ := st.SearchMessages(ctx, store.MessageSearchFilter{AccountIDs: []string{"qq-main"}, Folder: "Work", Limit: 50})
	if len(msgs) != 6 {
		t.Fatalf("expected 6 messages indexed after rebaseline, got %d", len(msgs))
	}
}

func TestSyncerAuthFailureStatusAndEvent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, st, sealer, bus := setupTestEnv(t, demo.MockOptions{})
	srv.AddUser("u@qq.com", "correct-password")
	addMockAccount(t, st, sealer, srv, "qq-bad", "u@qq.com", "wrong-password", "qq", nil)

	mgr := syncer.NewManager(st, sealer, bus, nil, func(o *syncer.Options) {
		o.AuthRetryDelay = 10 * time.Second
	})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer mgr.Stop()

	waitForAccountStatus(t, st, "qq-bad", "auth_error", 3*time.Second)

	evs, _ := st.ListRecentEvents(ctx, "qq-bad", events.TypeAccountStatusChange, 10)
	if len(evs) == 0 {
		t.Fatalf("expected account.status_changed event on auth_error")
	}
}
