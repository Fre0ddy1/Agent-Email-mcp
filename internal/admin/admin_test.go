package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/admin"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/config"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/demo"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/events"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/notify"
	_ "github.com/Fre0ddy1/Agent-Email-mcp/internal/provider/imapsmtp"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/secret"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/syncer"
)

func TestAdminAuthCSRFAccountsTokensRulesTargets(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmp := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(tmp, "admin.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sealer, err := secret.New(bytes.Repeat([]byte("a"), 32))
	if err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus(st)
	disp := notify.NewDispatcher(st, sealer, bus, nil)
	sy := syncer.NewManager(st, sealer, bus, nil)
	_ = sy.Start(ctx)
	defer sy.Stop()

	cfg := config.Config{DataDir: tmp, DemoMode: true, TrustProxy: true}
	adm := admin.New(cfg, st, sealer, sy, bus, disp, nil)
	if _, gen, err := adm.EnsureAdminPassword(ctx, "secret123456"); err != nil || gen {
		t.Fatalf("EnsureAdminPassword: gen=%v err=%v", gen, err)
	}

	ts := httptest.NewServer(adm.Handler())
	defer ts.Close()

	jar, _ := cookiejar.New(nil)
	cli := &http.Client{Jar: jar}

	// 1. Unauthenticated overview -> 401
	resp, err := cli.Get(ts.URL + "/api/admin/overview")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 before login, got %d", resp.StatusCode)
	}

	// 2. Wrong password -> 401
	resp, err = cli.Post(ts.URL+"/api/admin/login", "application/json", strings.NewReader(`{"password":"wrong"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong password, got %d", resp.StatusCode)
	}

	// 3. Valid login -> 200 + csrf_token
	resp, err = cli.Post(ts.URL+"/api/admin/login", "application/json", strings.NewReader(`{"password":"secret123456"}`))
	if err != nil {
		t.Fatal(err)
	}
	var loginRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&loginRes)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on login, got %d", resp.StatusCode)
	}
	csrf := loginRes["csrf_token"].(string)
	if csrf == "" {
		t.Fatalf("expected csrf_token")
	}

	// 4. Write without CSRF header -> 403
	reqNoCSRF, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/tokens", strings.NewReader(`{"name":"bot"}`))
	resp, _ = cli.Do(reqNoCSRF)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF token, got %d", resp.StatusCode)
	}

	// 5. Create token with CSRF -> 201 + plaintext returned once
	reqTok, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/tokens", strings.NewReader(`{"name":"gorkbot","accounts":["*"],"tools":["read","send"],"enabled":true}`))
	reqTok.Header.Set("X-CSRF-Token", csrf)
	resp, err = cli.Do(reqTok)
	if err != nil {
		t.Fatal(err)
	}
	var tokRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&tokRes)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || !strings.HasPrefix(tokRes["token_plaintext"].(string), "mm_") {
		t.Fatalf("create token failed: status=%d res=%+v", resp.StatusCode, tokRes)
	}

	// 6. Save rules via YAML + test sample evaluation
	yamlPayload := map[string]any{
		"yaml": "- name: 发票\n  match:\n    subject_any: [\"发票\"]\n  actions:\n    route: [\"hook-1\"]\n    tag: [\"finance\"]\n",
	}
	yb, _ := json.Marshal(yamlPayload)
	reqRule, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/admin/rules", bytes.NewReader(yb))
	reqRule.Header.Set("X-CSRF-Token", csrf)
	resp, _ = cli.Do(reqRule)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save rules YAML failed: %d", resp.StatusCode)
	}

	testRuleBody := `{"sample":{"account_id":"qq","folder":"INBOX","from_address":"a@b.com","subject":"电子发票"}}`
	reqRuleTest, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/rules/test", strings.NewReader(testRuleBody))
	reqRuleTest.Header.Set("X-CSRF-Token", csrf)
	resp, _ = cli.Do(reqRuleTest)
	var rtRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&rtRes)
	_ = resp.Body.Close()
	resultObj := rtRes["result"].(map[string]any)
	targets := resultObj["targets"].([]any)
	if len(targets) != 1 || targets[0] != "hook-1" {
		t.Fatalf("rule test unexpected result: %+v", rtRes)
	}

	// 7. Create & test webhook target against /demo/webhook-inbox
	tBody, _ := json.Marshal(map[string]any{
		"id": "demo-hook", "name": "Demo Hook", "kind": "generic",
		"url": ts.URL + "/demo/webhook-inbox", "secret": "s123", "enabled": true,
	})
	reqTgt, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/targets", bytes.NewReader(tBody))
	reqTgt.Header.Set("X-CSRF-Token", csrf)
	resp, _ = cli.Do(reqTgt)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save target failed: %d", resp.StatusCode)
	}

	reqTgtTest, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/targets/demo-hook/test", nil)
	reqTgtTest.Header.Set("X-CSRF-Token", csrf)
	resp, _ = cli.Do(reqTgtTest)
	var ttRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&ttRes)
	_ = resp.Body.Close()
	if ttRes["ok"] != true {
		t.Fatalf("target test failed: %+v", ttRes)
	}

	// 8. Test mock account creation + test connection
	mockSrv, err := demo.NewMockMailServer(demo.MockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer mockSrv.Close()
	mockSrv.AddUser("test@qq.com", "pw")
	ih, ip := mockSrv.IMAPHostPort()
	sh, sp := mockSrv.SMTPHostPort()
	accBody, _ := json.Marshal(map[string]any{
		"id": "qq-1", "email": "test@qq.com", "preset": "qq",
		"imap_host": ih, "imap_port": ip, "imap_tls": "plain",
		"smtp_host": sh, "smtp_port": sp, "smtp_tls": "plain",
		"username": "test@qq.com", "password": "pw", "enabled": true,
	})
	reqAcc, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/accounts", bytes.NewReader(accBody))
	reqAcc.Header.Set("X-CSRF-Token", csrf)
	resp, _ = cli.Do(reqAcc)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create account failed: %d", resp.StatusCode)
	}

	reqAccTest, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/accounts/qq-1/test", nil)
	reqAccTest.Header.Set("X-CSRF-Token", csrf)
	resp, _ = cli.Do(reqAccTest)
	var atRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&atRes)
	_ = resp.Body.Close()
	if atRes["ok"] != true {
		t.Fatalf("account test connection failed: %+v", atRes)
	}
}
