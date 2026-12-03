package policy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
)

// Error codes returned to MCP clients.
const (
	CodePermissionDenied = "permission_denied"
	CodeRateLimited      = "rate_limited"
	CodeNotFound         = "not_found"
	CodeUpstreamError    = "upstream_error"
	CodeInvalidArgument  = "invalid_argument"
)

// Error represents a structured policy/MCP error with a stable code.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// NewError creates a structured Error.
func NewError(code, msg string) *Error {
	return &Error{Code: code, Message: msg}
}

// ErrorCode extracts the error code if err is a *policy.Error.
func ErrorCode(err error) string {
	var pe *Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// ToolCategory maps MCP tool names to broad permission scopes.
var ToolCategory = map[string]string{
	"list_accounts":   "read",
	"list_folders":    "read",
	"search_messages": "read",
	"get_message":     "read",
	"get_attachment":  "read",
	"get_events":      "read",
	"wait_for_mail":   "read",
	"mark_messages":   "manage",
	"move_messages":   "manage",
	"delete_messages": "delete",
	"send_message":    "send",
	"reply_message":   "send",
}

// GenerateToken generates a new raw API token ("mm_<hex>"), its display prefix, and SHA-256 hash.
func GenerateToken() (plaintext, prefix, hash string, err error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", "", "", err
	}
	plaintext = "mm_" + hex.EncodeToString(b)
	prefix = plaintext[:11]
	hash = HashToken(plaintext)
	return plaintext, prefix, hash, nil
}

// HashToken returns the lowercase SHA-256 hex digest of a raw token.
func HashToken(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// Engine enforces token scopes ∩ account switches, send rate limiting, and recipient allowlists.
type Engine struct {
	mu      sync.Mutex
	buckets map[string]*hourlyBucket
	nowFn   func() time.Time
}

type hourlyBucket struct {
	timestamps []time.Time
}

// NewEngine creates a policy Engine.
func NewEngine() *Engine {
	return &Engine{
		buckets: make(map[string]*hourlyBucket),
		nowFn:   time.Now,
	}
}

// CanAccessAccount checks whether the token is allowed to view/operate on accountID.
func (e *Engine) CanAccessAccount(tok store.TokenRecord, accountID string) bool {
	if !tok.Enabled {
		return false
	}
	for _, a := range tok.Accounts {
		if a == "*" || a == accountID {
			return true
		}
	}
	return false
}

// FilterAccountIDs intersects allAccounts with the token's allowed accounts.
func (e *Engine) FilterAccountIDs(tok store.TokenRecord, allAccounts []string) []string {
	var out []string
	for _, id := range allAccounts {
		if e.CanAccessAccount(tok, id) {
			out = append(out, id)
		}
	}
	return out
}

// CanUseTool checks whether tok has permission to invoke toolName (with optional permanentDelete flag).
func (e *Engine) CanUseTool(tok store.TokenRecord, toolName string, permanentDelete bool) bool {
	if !tok.Enabled {
		return false
	}
	if permanentDelete {
		hasPerm := false
		for _, sc := range tok.Tools {
			if sc == "*" || sc == "delete_permanent" {
				hasPerm = true
				break
			}
		}
		if !hasPerm {
			return false
		}
	}
	cat := ToolCategory[toolName]
	for _, sc := range tok.Tools {
		if sc == "*" || sc == toolName || (cat != "" && sc == cat) {
			return true
		}
		// delete_permanent also implies delete
		if cat == "delete" && sc == "delete_permanent" {
			return true
		}
	}
	return false
}

// AuthorizeAccountTool enforces token scope ∩ account switches.
func (e *Engine) AuthorizeAccountTool(tok store.TokenRecord, acc store.Account, toolName string, permanentDelete bool) error {
	if !e.CanAccessAccount(tok, acc.ID) {
		return NewError(CodePermissionDenied, fmt.Sprintf("token does not have access to account %q", acc.ID))
	}
	if !e.CanUseTool(tok, toolName, permanentDelete) {
		return NewError(CodePermissionDenied, fmt.Sprintf("token is not permitted to call %q", toolName))
	}
	cat := ToolCategory[toolName]
	if cat == "send" && !acc.AllowSend {
		return NewError(CodePermissionDenied, fmt.Sprintf("sending is disabled on account %q", acc.ID))
	}
	if cat == "delete" && !acc.AllowDelete {
		return NewError(CodePermissionDenied, fmt.Sprintf("deleting is disabled on account %q", acc.ID))
	}
	return nil
}

// CheckRecipients validates recipient address syntax and enforces optional recipient allowlist
// (glob patterns like "*@example.com" or "bob@qq.com").
func (e *Engine) CheckRecipients(tok store.TokenRecord, recipients []string) error {
	for _, rcpt := range recipients {
		raw := strings.TrimSpace(rcpt)
		if raw == "" {
			continue
		}
		if strings.ContainsAny(raw, "\r\n") {
			return NewError(CodeInvalidArgument, fmt.Sprintf("recipient %q contains invalid control characters", rcpt))
		}
		parsed, err := mail.ParseAddress(raw)
		if err != nil || strings.TrimSpace(parsed.Address) == "" {
			return NewError(CodeInvalidArgument, fmt.Sprintf("invalid recipient email address %q", rcpt))
		}
		if len(tok.RecipientAllowlist) == 0 {
			continue
		}
		addr := strings.ToLower(strings.TrimSpace(parsed.Address))
		allowed := false
		for _, pat := range tok.RecipientAllowlist {
			p := strings.ToLower(strings.TrimSpace(pat))
			if p == "" {
				continue
			}
			// Allow bare domain shorthand ("example.com" -> "*@example.com")
			if !strings.Contains(p, "@") && !strings.Contains(p, "*") {
				p = "*@" + p
			}
			if ok, _ := path.Match(p, addr); ok {
				allowed = true
				break
			}
		}
		if !allowed {
			return NewError(CodePermissionDenied, fmt.Sprintf("recipient %q is not in token allowlist", rcpt))
		}
	}
	return nil
}

// ConsumeSendQuota checks and records a send action against the token's hourly sliding window limit.
func (e *Engine) ConsumeSendQuota(tok store.TokenRecord) error {
	limit := tok.SendRatePerHour
	if limit <= 0 {
		limit = 20
	}
	now := e.nowFn()
	cutoff := now.Add(-time.Hour)

	e.mu.Lock()
	defer e.mu.Unlock()

	b, ok := e.buckets[tok.ID]
	if !ok {
		b = &hourlyBucket{}
		e.buckets[tok.ID] = b
	}
	kept := b.timestamps[:0]
	for _, ts := range b.timestamps {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	b.timestamps = kept
	if len(b.timestamps) >= limit {
		return NewError(CodeRateLimited, fmt.Sprintf("send rate limit exceeded (%d/hour)", limit))
	}
	b.timestamps = append(b.timestamps, now)
	return nil
}
