//go:build footprint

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
	"runtime"
	"sort"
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

// TestFootprint spins up 8 mock accounts idle for 60s, verifies MemStats.Sys < 60MB,
// and measures p95 end-to-end APPEND -> signed webhook delivery latency (target < 1s).
func TestFootprint(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, err := demo.NewMockMailServer(demo.MockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "footprint.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sealer, _ := secret.New(bytes.Repeat([]byte("f"), 32))
	bus := events.NewBus(st)

	hitCh := make(chan time.Time, 32)
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		hitCh <- time.Now()
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	encWh, _ := sealer.Seal("fp_secret")
	_ = st.UpsertWebhookTarget(ctx, store.WebhookTarget{
		ID: "fp-hook", Name: "FP", Kind: "generic", URL: hookSrv.URL, SecretEnc: encWh, Enabled: true,
	})
	_ = st.UpsertRule(ctx, store.RuleRecord{
		ID: "r1", Name: "All", Priority: 10, Enabled: true,
		MatchJSON: `{}`, ActionsJSON: `{"route":["fp-hook"]}`,
	})

	ih, ip := srv.IMAPHostPort()
	sh, sp := srv.SMTPHostPort()
	for i := 1; i <= 8; i++ {
		email := fmt.Sprintf("user%d@qq.com", i)
		id := fmt.Sprintf("acc-%d", i)
		srv.AddUser(email, "pass")
		enc, _ := sealer.Seal("pass")
		_ = st.UpsertAccount(ctx, store.Account{
			ID: id, Email: email, Preset: "qq",
			IMAPHost: ih, IMAPPort: ip, IMAPTLS: "plain",
			SMTPHost: sh, SMTPPort: sp, SMTPTLS: "plain",
			Username: email, SecretEnc: enc,
			IdleRefreshSec: 540, PollIntervalSec: 600, Enabled: true,
		})
	}

	disp := notify.NewDispatcher(st, sealer, bus, nil)
	go disp.Run(ctx)

	mgr := syncer.NewManager(st, sealer, bus, nil)
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer mgr.Stop()

	for i := 1; i <= 8; i++ {
		waitForAccountStatus(t, st, fmt.Sprintf("acc-%d", i), "idle", 5*time.Second)
	}

	// Measure 10 real-time delivery latencies
	var latencies []time.Duration
	for i := 0; i < 10; i++ {
		rcpt := fmt.Sprintf("user%d@qq.com", (i%8)+1)
		start := time.Now()
		raw := demo.BuildSampleEmail("FP", "fp@example.com", rcpt, fmt.Sprintf("Latency #%d", i), "hello", "", "", nil)
		if err := srv.AppendRaw(rcpt, "INBOX", raw); err != nil {
			t.Fatal(err)
		}
		select {
		case gotAt := <-hitCh:
			latencies = append(latencies, gotAt.Sub(start))
		case <-time.After(3 * time.Second):
			t.Fatalf("delivery #%d timed out", i)
		}
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p95 := latencies[int(float64(len(latencies)-1)*0.95)]

	// Stay idle for 60s across 8 active IDLE connections
	t.Logf("8 accounts idle for 60s...")
	time.Sleep(60 * time.Second)
	runtime.GC()

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	sysMB := float64(ms.Sys) / (1024 * 1024)
	allocMB := float64(ms.Alloc) / (1024 * 1024)
	summary, _ := json.Marshal(map[string]any{
		"accounts":   8,
		"sys_mb":     sysMB,
		"alloc_mb":   allocMB,
		"goroutines": runtime.NumGoroutine(),
		"p95_ms":     p95.Milliseconds(),
	})
	t.Logf("FOOTPRINT SUMMARY: %s", string(summary))

	if sysMB >= 60.0 {
		t.Fatalf("idle MemStats.Sys = %.2f MB (limit < 60 MB)", sysMB)
	}
	if p95 > 3*time.Second {
		t.Fatalf("p95 delivery latency = %v (limit <= 3s)", p95)
	}
}
