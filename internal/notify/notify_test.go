package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/events"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/secret"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
)

func TestWebhookRetryAndRestartRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dbPath := filepath.Join(t.TempDir(), "notify.db")
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sealer, err := secret.New(bytes.Repeat([]byte("s"), 32))
	if err != nil {
		t.Fatal(err)
	}
	encSec, _ := sealer.Seal("whsec_test_123")

	var attempts atomic.Int32
	var lastSig, lastIdem string
	var lastBody []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		b, _ := io.ReadAll(r.Body)
		lastBody = b
		lastSig = r.Header.Get("X-MailMCP-Signature")
		lastIdem = r.Header.Get("Idempotency-Key")
		if n <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("temporary failure"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	if err := st.UpsertWebhookTarget(ctx, store.WebhookTarget{
		ID: "agent-1", Name: "Agent 1", Kind: "generic", URL: srv.URL, SecretEnc: encSec, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertRule(ctx, store.RuleRecord{
		ID: "r1", Name: "Default", Priority: 10, Enabled: true,
		MatchJSON: `{}`, ActionsJSON: `{"route":["agent-1"]}`,
	}); err != nil {
		t.Fatal(err)
	}

	bus := events.NewBus(st)
	fastBackoffs := []time.Duration{40 * time.Millisecond, 40 * time.Millisecond, 40 * time.Millisecond}
	disp := NewDispatcher(st, sealer, bus, nil, WithBackoffs(fastBackoffs), WithPollPeriod(30*time.Millisecond))

	runCtx, runCancel := context.WithCancel(ctx)
	go disp.Run(runCtx)

	ev, created, err := bus.Publish(ctx, "dedupe-1", 1, events.Event{
		EventID: "evt_retry_001",
		Type:    events.TypeMailReceived,
		Account: events.AccountSummary{ID: "qq-main", Email: "u@qq.com", Provider: "qq"},
		Message: &events.MessageSummary{
			ID: "m_1", Folder: "INBOX", Subject: "测试重试",
			From: provider.Address{Name: "张三", Address: "zs@example.com"},
		},
	})
	if err != nil || !created {
		t.Fatalf("Publish: created=%v err=%v", created, err)
	}

	// Wait for 1st attempt to fail, then simulate restart by canceling and creating a brand new Dispatcher!
	deadline := time.Now().Add(3 * time.Second)
	for attempts.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	runCancel()
	time.Sleep(50 * time.Millisecond)

	// Restart dispatcher against same SQLite store
	disp2 := NewDispatcher(st, sealer, bus, nil, WithBackoffs(fastBackoffs), WithPollPeriod(30*time.Millisecond))
	runCtx2, runCancel2 := context.WithCancel(ctx)
	defer runCancel2()
	go disp2.Run(runCtx2)

	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := st.ListDeliveries(ctx, "", "agent-1", 10)
		if len(list) == 1 && list[0].Status == "delivered" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	list, err := st.ListDeliveries(ctx, "", "agent-1", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 delivery, got %+v err=%v", list, err)
	}
	if list[0].Status != "delivered" || list[0].Attempts < 3 {
		t.Fatalf("expected delivered after 3 attempts, got status=%s attempts=%d", list[0].Status, list[0].Attempts)
	}
	if lastIdem != ev.EventID {
		t.Fatalf("Idempotency-Key=%q, want %q", lastIdem, ev.EventID)
	}
	if !VerifySignature("whsec_test_123", lastSig, lastBody, time.Now(), 5*time.Minute) {
		t.Fatalf("HMAC signature verification failed: sig=%q", lastSig)
	}
}

func TestOpenClawAndCustomTemplates(t *testing.T) {
	ev := events.Event{
		EventID: "evt_tmpl_1",
		Type:    events.TypeMailReceived,
		Account: events.AccountSummary{ID: "qq-main", Email: "u@qq.com", Provider: "qq"},
		Message: &events.MessageSummary{
			ID: "m_9", Folder: "INBOX",
			From:    provider.Address{Name: "Boss", Address: "boss@corp.com"},
			Subject: `Quote "Test"`,
			Snippet: "Hello world",
		},
	}

	// OpenClaw template
	ocReq, err := BuildRequest(context.Background(), store.WebhookTarget{
		Kind: "openclaw", URL: "http://127.0.0.1:18789/hooks/agent",
		ConfigJSON: `{"agent_id":"muse","deliver":true}`,
	}, "oc_secret", ev, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if ocReq.Header.Get("Authorization") != "Bearer oc_secret" {
		t.Fatalf("missing Bearer auth: %q", ocReq.Header.Get("Authorization"))
	}
	if ocReq.Header.Get("Idempotency-Key") != "evt_tmpl_1" {
		t.Fatalf("missing Idempotency-Key")
	}
	var ocBody map[string]any
	if err := json.NewDecoder(ocReq.Body).Decode(&ocBody); err != nil {
		t.Fatal(err)
	}
	if ocBody["agentId"] != "muse" || ocBody["deliver"] != true {
		t.Fatalf("unexpected openclaw body: %+v", ocBody)
	}

	// Custom template with json escaping
	cReq, err := BuildRequest(context.Background(), store.WebhookTarget{
		Kind: "custom", URL: "http://example.com/hook",
		ConfigJSON: `{"method":"POST","headers_template":{"X-Custom":"evt-{{.EventID}}"},"body_template":"{\"subj\":{{json .Message.Subject}},\"id\":{{json .Message.ID}}}"}`,
	}, "", ev, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if cReq.Header.Get("X-Custom") != "evt-evt_tmpl_1" {
		t.Fatalf("unexpected custom header: %q", cReq.Header.Get("X-Custom"))
	}
	var cBody map[string]string
	if err := json.NewDecoder(cReq.Body).Decode(&cBody); err != nil {
		t.Fatalf("custom json escaped improperly: %v", err)
	}
	if cBody["subj"] != `Quote "Test"` {
		t.Fatalf("unexpected subj: %q", cBody["subj"])
	}
}

func TestWebhookDoesNotFollowRedirects(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "redir.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var leaked atomic.Bool
	evilDest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer evilDest.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evilDest.URL, http.StatusFound)
	}))
	defer redirSrv.Close()

	sealer, _ := secret.New(bytes.Repeat([]byte("r"), 32))
	encSec, _ := sealer.Seal("top-secret-token")
	bus := events.NewBus(st)
	disp := NewDispatcher(st, sealer, bus, nil)

	code, _, err := disp.SendNow(ctx, store.WebhookTarget{
		ID: "t1", Kind: "openclaw", URL: redirSrv.URL, SecretEnc: encSec, Enabled: true,
	}, events.Event{EventID: "evt_redir_1", Type: events.TypeMailReceived})
	if err != nil {
		t.Fatalf("SendNow error: %v", err)
	}
	if code != http.StatusFound {
		t.Fatalf("expected 302 (no redirect followed), got %d", code)
	}
	if leaked.Load() {
		t.Fatalf("webhook dispatcher followed HTTP redirect and leaked request!")
	}
}
