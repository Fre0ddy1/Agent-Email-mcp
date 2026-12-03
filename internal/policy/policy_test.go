package policy

import (
	"testing"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
)

func TestAuthorizeIntersectionAndAllowlist(t *testing.T) {
	eng := NewEngine()
	acc := store.Account{ID: "qq-main", AllowSend: false, AllowDelete: true, Enabled: true}
	tok := store.TokenRecord{
		ID:                 "tok-1",
		Accounts:           []string{"qq-main"},
		Tools:              []string{"read", "send", "delete"},
		SendRatePerHour:    20,
		RecipientAllowlist: []string{"*@trusted.com", "alice@qq.com"},
		Enabled:            true,
	}

	// Token allows send, but account disables send -> permission_denied
	if err := eng.AuthorizeAccountTool(tok, acc, "send_message", false); ErrorCode(err) != CodePermissionDenied {
		t.Fatalf("expected permission_denied when account AllowSend=false, got %v", err)
	}

	// Account allows delete, token allows delete -> ok for trash
	if err := eng.AuthorizeAccountTool(tok, acc, "delete_messages", false); err != nil {
		t.Fatalf("expected trash delete allowed, got %v", err)
	}
	// Permanent delete requires delete_permanent
	if err := eng.AuthorizeAccountTool(tok, acc, "delete_messages", true); ErrorCode(err) != CodePermissionDenied {
		t.Fatalf("expected permission_denied for permanent delete, got %v", err)
	}

	// Token cannot access other account
	accOther := store.Account{ID: "163-main", AllowSend: true, Enabled: true}
	if err := eng.AuthorizeAccountTool(tok, accOther, "list_folders", false); ErrorCode(err) != CodePermissionDenied {
		t.Fatalf("expected permission_denied for other account, got %v", err)
	}

	// Recipient allowlist
	if err := eng.CheckRecipients(tok, []string{"bob@trusted.com", "alice@qq.com"}); err != nil {
		t.Fatalf("expected allowlisted recipients allowed, got %v", err)
	}
	if err := eng.CheckRecipients(tok, []string{"evil@outside.com"}); ErrorCode(err) != CodePermissionDenied {
		t.Fatalf("expected non-allowlisted recipient denied, got %v", err)
	}
}

func TestSendRateLimit(t *testing.T) {
	eng := NewEngine()
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	eng.nowFn = func() time.Time { return now }

	tok := store.TokenRecord{ID: "tok-rate", SendRatePerHour: 20, Enabled: true}
	for i := 0; i < 20; i++ {
		if err := eng.ConsumeSendQuota(tok); err != nil {
			t.Fatalf("send #%d should succeed: %v", i+1, err)
		}
	}
	// 21st send must be rate limited
	if err := eng.ConsumeSendQuota(tok); ErrorCode(err) != CodeRateLimited {
		t.Fatalf("expected rate_limited on 21st send, got %v", err)
	}
	// After 61 minutes, quota resets
	now = now.Add(61 * time.Minute)
	if err := eng.ConsumeSendQuota(tok); err != nil {
		t.Fatalf("expected quota reset after 1 hour, got %v", err)
	}
}

func TestCheckRecipientsRejectsCRLFAndNormalizesDisplayName(t *testing.T) {
	eng := NewEngine()
	tok := store.TokenRecord{
		Enabled:            true,
		RecipientAllowlist: []string{"*@company.com"},
	}
	if err := eng.CheckRecipients(tok, []string{"Alice <alice@company.com>"}); err != nil {
		t.Fatalf("expected display-name allowlisted recipient accepted, got %v", err)
	}
	if err := eng.CheckRecipients(tok, []string{"Alice <evil@outside.com>"}); ErrorCode(err) != CodePermissionDenied {
		t.Fatalf("expected non-allowlisted display-name recipient denied, got %v", err)
	}
	if err := eng.CheckRecipients(tok, []string{"alice@company.com\r\nBcc: spy@evil.com"}); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected CRLF recipient rejected, got %v", err)
	}
	if err := eng.CheckRecipients(tok, []string{"not-an-email"}); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected malformed address rejected, got %v", err)
	}
}
