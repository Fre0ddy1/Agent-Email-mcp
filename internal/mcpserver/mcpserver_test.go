package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/attach"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/config"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/demo"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/events"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/mcpserver"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/policy"
	_ "github.com/Fre0ddy1/Agent-Email-mcp/internal/provider/imapsmtp"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/secret"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/syncer"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerRoundTripper struct {
	base  http.RoundTripper
	token string
}

func (b *bearerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(clone)
}

func connectMCPClient(t *testing.T, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	cli := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1.0"}, nil)
	httpClient := &http.Client{
		Transport: &bearerRoundTripper{base: http.DefaultTransport, token: token},
	}
	transport := &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
	}
	sess, err := cli.Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("MCP Connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func callToolJSON(t *testing.T, sess *mcp.ClientSession, name string, args map[string]any) (*mcp.CallToolResult, map[string]any) {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool %s protocol error: %v", name, err)
	}
	var parsed map[string]any
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			_ = json.Unmarshal([]byte(tc.Text), &parsed)
		}
	}
	return res, parsed
}

func TestMCPEndToEndPermissionsRateLimitAttachmentsWaitAndSessionIsolation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mockSrv, err := demo.NewMockMailServer(demo.MockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer mockSrv.Close()

	mockSrv.AddUser("a@qq.com", "pwA")
	mockSrv.AddUser("b@163.com", "pwB")

	bigAtt := bytes.Repeat([]byte("X"), attach.MaxInlineBytes+128)
	rawA := demo.BuildSampleEmail("财务", "fin@corp.com", "a@qq.com", "十月发票", "请查看附件明细。", "big.bin", "application/octet-stream", bigAtt)
	rawA2 := demo.BuildSampleEmail("同事", "col@corp.com", "a@qq.com", "CSV报告", "看附件CSV", "data.csv", "text/csv", []byte("a,b\n1,2\n"))
	rawB := demo.BuildSampleEmail("私密", "sec@corp.com", "b@163.com", "B账号机密邮件", "只有B能看", "", "", nil)
	_ = mockSrv.AppendRaw("a@qq.com", "INBOX", rawA)
	_ = mockSrv.AppendRaw("a@qq.com", "INBOX", rawA2)
	_ = mockSrv.AppendRaw("b@163.com", "INBOX", rawB)

	tmp := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(tmp, "mcp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sealer, err := secret.New(bytes.Repeat([]byte("m"), 32))
	if err != nil {
		t.Fatal(err)
	}
	encA, _ := sealer.Seal("pwA")
	encB, _ := sealer.Seal("pwB")
	ih, ip := mockSrv.IMAPHostPort()
	sh, sp := mockSrv.SMTPHostPort()

	_ = st.UpsertAccount(ctx, store.Account{
		ID: "acc-a", Email: "a@qq.com", Preset: "qq",
		IMAPHost: ih, IMAPPort: ip, IMAPTLS: "plain",
		SMTPHost: sh, SMTPPort: sp, SMTPTLS: "plain",
		Username: "a@qq.com", SecretEnc: encA,
		AllowSend: true, AllowDelete: true, Enabled: true,
	})
	_ = st.UpsertAccount(ctx, store.Account{
		ID: "acc-b", Email: "b@163.com", Preset: "163",
		IMAPHost: ih, IMAPPort: ip, IMAPTLS: "plain",
		SMTPHost: sh, SMTPPort: sp, SMTPTLS: "plain",
		Username: "b@163.com", SecretEnc: encB,
		AllowSend: true, AllowDelete: true, Enabled: true,
	})

	bus := events.NewBus(st)
	sy := syncer.NewManager(st, sealer, bus, nil)
	if err := sy.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer sy.Stop()

	// Wait for both accounts to finish baseline
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		a, _ := st.GetAccount(ctx, "acc-a")
		b, _ := st.GetAccount(ctx, "acc-b")
		if a.Status == "idle" && b.Status == "idle" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Create Token A (acc-a only, read+manage+delete, NO send) and Token B (acc-b only, read+send rate=20)
	tokAPlain, tokAPref, tokAHash, _ := policy.GenerateToken()
	tokBPlain, tokBPref, tokBHash, _ := policy.GenerateToken()
	_ = st.CreateToken(ctx, store.TokenRecord{
		ID: "tok-a", Name: "AgentA", TokenPrefix: tokAPref, TokenHash: tokAHash,
		Accounts: []string{"acc-a"}, Tools: []string{"read", "manage", "delete"}, SendRatePerHour: 20, Enabled: true,
	})
	_ = st.CreateToken(ctx, store.TokenRecord{
		ID: "tok-b", Name: "AgentB", TokenPrefix: tokBPref, TokenHash: tokBHash,
		Accounts: []string{"acc-b"}, Tools: []string{"read", "send"}, SendRatePerHour: 20, Enabled: true,
	})

	pol := policy.NewEngine()
	signer := attach.NewSigner(sealer.SigningKey())
	cache, _ := attach.NewDiskCache(filepath.Join(tmp, "cache"), 10*1024*1024)
	cfg := config.Config{DataDir: tmp, TrustProxy: true}

	mcpSrv := mcpserver.New(cfg, st, sy, bus, pol, signer, cache, nil)
	mcpSrv.StartNotifications(ctx)

	httpSrv := httptest.NewServer(mcpSrv.Handler())
	defer httpSrv.Close()

	// Verify X-Accel-Buffering: no header on /mcp and 401 without token
	unauthResp, err := http.Get(httpSrv.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token, got %d", unauthResp.StatusCode)
	}
	if unauthResp.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("expected X-Accel-Buffering: no on /mcp")
	}

	sessA := connectMCPClient(t, httpSrv.URL+"/mcp", tokAPlain)
	sessB := connectMCPClient(t, httpSrv.URL+"/mcp", tokBPlain)

	// 1. Token A isolation: list_accounts only returns acc-a
	res, data := callToolJSON(t, sessA, "list_accounts", map[string]any{})
	if res.IsError {
		t.Fatalf("list_accounts error: %+v", res.Content)
	}
	accs := data["accounts"].([]any)
	if len(accs) != 1 || accs[0].(map[string]any)["id"] != "acc-a" {
		t.Fatalf("Token A should only see acc-a, got %+v", accs)
	}

	// Token A cannot access acc-b folders
	resDenied, _ := callToolJSON(t, sessA, "list_folders", map[string]any{"account_id": "acc-b"})
	if !resDenied.IsError || !strings.Contains(resDenied.Content[0].(*mcp.TextContent).Text, policy.CodePermissionDenied) {
		t.Fatalf("expected permission_denied for acc-b, got %+v", resDenied)
	}

	// 2. Token A has no send permission -> permission_denied
	resSendDenied, _ := callToolJSON(t, sessA, "send_message", map[string]any{
		"account_id": "acc-a", "to": []string{"b@163.com"}, "subject": "hi", "text_body": "nope",
	})
	if !resSendDenied.IsError || !strings.Contains(resSendDenied.Content[0].(*mcp.TextContent).Text, policy.CodePermissionDenied) {
		t.Fatalf("expected permission_denied on send without scope, got %+v", resSendDenied)
	}

	// 3. Token B rate limit: 20 sends succeed, 21st returns rate_limited
	for i := 1; i <= 20; i++ {
		r, _ := callToolJSON(t, sessB, "send_message", map[string]any{
			"account_id": "acc-b", "to": []string{"ext@example.com"}, "subject": "batch", "text_body": "ok",
		})
		if r.IsError {
			t.Fatalf("send #%d failed unexpectedly: %+v", i, r.Content)
		}
	}
	r21, _ := callToolJSON(t, sessB, "send_message", map[string]any{
		"account_id": "acc-b", "to": []string{"ext@example.com"}, "subject": "batch21", "text_body": "over",
	})
	if !r21.IsError || !strings.Contains(r21.Content[0].(*mcp.TextContent).Text, policy.CodeRateLimited) {
		t.Fatalf("expected rate_limited on 21st send, got %+v", r21)
	}

	// 4. Attachments: >1MB inline rejected; signed link works; tampered/expired URL returns 403; text mode works on CSV
	_, searchData := callToolJSON(t, sessA, "search_messages", map[string]any{"query": "发票"})
	msgs := searchData["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message for '发票', got %+v", msgs)
	}
	bigMsgID := msgs[0].(map[string]any)["id"].(string)
	_, msgDetail := callToolJSON(t, sessA, "get_message", map[string]any{"id": bigMsgID})
	atts := msgDetail["attachments"].([]any)
	bigPartID := atts[0].(map[string]any)["part_id"].(string)

	resInlineBig, _ := callToolJSON(t, sessA, "get_attachment", map[string]any{
		"message_id": bigMsgID, "part_id": bigPartID, "mode": "inline",
	})
	if !resInlineBig.IsError {
		t.Fatalf("expected inline >1MB to be rejected")
	}

	resLink, linkData := callToolJSON(t, sessA, "get_attachment", map[string]any{
		"message_id": bigMsgID, "part_id": bigPartID, "mode": "link",
	})
	if resLink.IsError {
		t.Fatalf("get_attachment link failed: %+v", resLink.Content)
	}
	dlURL := linkData["download_url"].(string)
	dlResp, err := http.Get(dlURL)
	if err != nil {
		t.Fatal(err)
	}
	dlBytes, _ := io.ReadAll(dlResp.Body)
	_ = dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK || len(dlBytes) != len(bigAtt) {
		t.Fatalf("download failed: status=%d len=%d want=%d", dlResp.StatusCode, len(dlBytes), len(bigAtt))
	}

	// Tampered attachment URL -> 403
	tamperedResp, _ := http.Get(dlURL + "tamper")
	_ = tamperedResp.Body.Close()
	if tamperedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for tampered attachment URL, got %d", tamperedResp.StatusCode)
	}

	// Text mode on CSV
	_, csvSearch := callToolJSON(t, sessA, "search_messages", map[string]any{"query": "CSV报告"})
	csvMsgID := csvSearch["messages"].([]any)[0].(map[string]any)["id"].(string)
	_, csvDetail := callToolJSON(t, sessA, "get_message", map[string]any{"id": csvMsgID})
	csvPartID := csvDetail["attachments"].([]any)[0].(map[string]any)["part_id"].(string)
	resText, textData := callToolJSON(t, sessA, "get_attachment", map[string]any{
		"message_id": csvMsgID, "part_id": csvPartID, "mode": "text",
	})
	if resText.IsError || !strings.Contains(textData["text"].(string), "a,b") {
		t.Fatalf("text attachment mode failed: %+v", textData)
	}

	// 5. delete_messages moves to Trash by default (and permanent fails without scope)
	resPermDel, _ := callToolJSON(t, sessA, "delete_messages", map[string]any{"ids": []string{csvMsgID}, "permanent": true})
	if !resPermDel.IsError || !strings.Contains(resPermDel.Content[0].(*mcp.TextContent).Text, policy.CodePermissionDenied) {
		t.Fatalf("expected permanent delete denied without delete_permanent scope")
	}
	resDel, _ := callToolJSON(t, sessA, "delete_messages", map[string]any{"ids": []string{csvMsgID}})
	if resDel.IsError {
		t.Fatalf("trash delete failed: %+v", resDel.Content)
	}
	// Check via mock IMAP session directly
	provA, _, _ := sy.ProviderFor(ctx, "acc-a")
	sA, _ := provA.Connect(ctx)
	stTrash, _ := sA.FolderStatus(ctx, "Trash")
	_ = sA.Close()
	if stTrash.NumMessages != 1 {
		t.Fatalf("expected 1 message in Trash after delete_messages, got %d", stTrash.NumMessages)
	}

	// 6. wait_for_mail returns early when a new mail arrives
	curSeq, _ := st.LatestEventSeq(ctx)
	waitDone := make(chan map[string]any, 1)
	waitStart := time.Now()
	go func() {
		_, wd := callToolJSON(t, sessA, "wait_for_mail", map[string]any{"cursor": curSeq, "timeout_seconds": 10})
		waitDone <- wd
	}()
	time.Sleep(120 * time.Millisecond)
	_ = mockSrv.AppendRaw("a@qq.com", "INBOX", demo.BuildSampleEmail("Wake", "w@x.com", "a@qq.com", "长轮询唤醒", "wake up", "", "", nil))
	select {
	case wd := <-waitDone:
		evs := wd["events"].([]any)
		if len(evs) == 0 {
			t.Fatalf("wait_for_mail returned 0 events")
		}
		if time.Since(waitStart) > 3*time.Second {
			t.Fatalf("wait_for_mail took too long: %v", time.Since(waitStart))
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("wait_for_mail timed out")
	}

	// 7. Cross-token session hijacking check: initialize session with Token A, then reuse Mcp-Session-Id with Token B -> rejected (403)
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`
	req1, _ := http.NewRequest(http.MethodPost, httpSrv.URL+"/mcp", strings.NewReader(initBody))
	req1.Header.Set("Authorization", "Bearer "+tokAPlain)
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Accept", "application/json, text/event-stream")
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	sid := resp1.Header.Get("Mcp-Session-Id")
	_ = resp1.Body.Close()
	if sid == "" {
		t.Fatalf("expected Mcp-Session-Id from initialize response")
	}

	req2, _ := http.NewRequest(http.MethodPost, httpSrv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`))
	req2.Header.Set("Authorization", "Bearer "+tokBPlain)
	req2.Header.Set("Mcp-Session-Id", sid)
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Accept", "application/json, text/event-stream")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden && resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 403/401 when Token B reuses Token A session, got %d", resp2.StatusCode)
	}
}
