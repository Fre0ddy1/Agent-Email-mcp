package store

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
)

// FormatMessageID encodes an integer rowid to an opaque external message ID ("m_<id>").
func FormatMessageID(id int64) string {
	return fmt.Sprintf("m_%d", id)
}

// ParseMessageID decodes "m_<id>" (or plain numeric id) to an integer rowid.
func ParseMessageID(s string) (int64, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "m_")
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid message id %q", s)
	}
	return id, nil
}

// FormatAttachmentID encodes an attachment rowid as "a_<id>".
func FormatAttachmentID(id int64) string {
	return fmt.Sprintf("a_%d", id)
}

// ParseAttachmentID decodes "a_<id>" to an integer rowid.
func ParseAttachmentID(s string) (int64, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "a_")
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid attachment id %q", s)
	}
	return id, nil
}

// Account is the persisted representation of a mail account.
type Account struct {
	ID                 string   `json:"id"`
	Email              string   `json:"email"`
	DisplayName        string   `json:"display_name"`
	Kind               string   `json:"kind"`
	Preset             string   `json:"preset"`
	AuthMethod         string   `json:"auth_method"`
	IMAPHost           string   `json:"imap_host"`
	IMAPPort           int      `json:"imap_port"`
	IMAPTLS            string   `json:"imap_tls"`
	SMTPHost           string   `json:"smtp_host"`
	SMTPPort           int      `json:"smtp_port"`
	SMTPTLS            string   `json:"smtp_tls"`
	Username           string   `json:"username"`
	SecretEnc          string   `json:"-"`
	HasSecret          bool     `json:"has_secret"`
	SaveSentCopy       bool     `json:"save_sent_copy"`
	AllowSend          bool     `json:"allow_send"`
	AllowDelete        bool     `json:"allow_delete"`
	PollFolders        []string `json:"poll_folders"`
	IdleRefreshSec     int      `json:"idle_refresh_sec"`
	PollIntervalSec    int      `json:"poll_interval_sec"`
	InsecureSkipVerify bool     `json:"insecure_skip_verify"`
	Enabled            bool     `json:"enabled"`
	Status             string   `json:"status"`
	LastError          string   `json:"last_error"`
	LastSyncAt         string   `json:"last_sync_at"`
	MessageCount       int      `json:"message_count"`
	ServerMessages     int      `json:"server_messages"`
	CreatedAt          string   `json:"created_at"`
	UpdatedAt          string   `json:"updated_at"`
}

// Folder is the persisted representation of an IMAP folder.
type Folder struct {
	ID           int64    `json:"id"`
	AccountID    string   `json:"account_id"`
	Name         string   `json:"name"`
	Delimiter    string   `json:"delimiter"`
	SpecialUse   string   `json:"special_use"`
	Attributes   []string `json:"attributes"`
	UIDValidity  uint32   `json:"uidvalidity"`
	LastUID      uint32   `json:"last_uid"`
	UIDNext      uint32   `json:"uidnext"`
	NumMessages  uint32   `json:"num_messages"`
	NumUnseen    uint32   `json:"num_unseen"`
	IndexedCount int      `json:"indexed_count"`
	Baselined    bool     `json:"baselined"`
	UpdatedAt    string   `json:"updated_at"`
}

// DBStats summarizes SQLite database size and table row counts.
type DBStats struct {
	DBBytes         int64 `json:"db_bytes"`
	FreeBytes       int64 `json:"free_bytes"`
	MessagesCount   int64 `json:"messages_count"`
	EventsCount     int64 `json:"events_count"`
	DeliveriesCount int64 `json:"deliveries_count"`
}

// AttachmentRecord is a persisted attachment metadata row.
type AttachmentRecord struct {
	ID          int64  `json:"-"`
	ExternalID  string `json:"id"`
	MessageID   int64  `json:"-"`
	PartID      string `json:"part_id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	ContentID   string `json:"content_id,omitempty"`
	Inline      bool   `json:"inline,omitempty"`
}

// Message is a persisted indexed message metadata row.
type Message struct {
	ID             int64              `json:"-"`
	ExternalID     string             `json:"id"`
	AccountID      string             `json:"account_id"`
	FolderID       int64              `json:"-"`
	FolderName     string             `json:"folder"`
	UIDValidity    uint32             `json:"uidvalidity"`
	UID            uint32             `json:"uid"`
	MessageIDHdr   string             `json:"message_id"`
	InReplyTo      string             `json:"in_reply_to,omitempty"`
	References     []string           `json:"references,omitempty"`
	From           provider.Address   `json:"from"`
	To             []provider.Address `json:"to"`
	Cc             []provider.Address `json:"cc,omitempty"`
	Subject        string             `json:"subject"`
	Date           time.Time          `json:"date"`
	Snippet        string             `json:"snippet"`
	Flags          []string           `json:"flags"`
	IsUnread       bool               `json:"is_unread"`
	IsFlagged      bool               `json:"is_flagged"`
	HasAttachments bool               `json:"has_attachments"`
	Size           int64              `json:"size"`
	Attachments    []AttachmentRecord `json:"attachments,omitempty"`
	CreatedAt      string             `json:"created_at,omitempty"`
}

// MessageSearchFilter defines filters for local SQLite/FTS search.
type MessageSearchFilter struct {
	AccountIDs    []string
	Folder        string
	Query         string
	From          string
	To            string
	Since         *time.Time
	Until         *time.Time
	UnreadOnly    bool
	HasAttachment *bool
	Limit         int
	CursorID      int64 // pagination: return rows with id < CursorID
}

// EventRecord is a persisted event bus entry.
type EventRecord struct {
	Seq         int64  `json:"seq"`
	EventID     string `json:"event_id"`
	DedupeKey   string `json:"dedupe_key"`
	Type        string `json:"type"`
	AccountID   string `json:"account_id"`
	MessageID   int64  `json:"message_id,omitempty"`
	PayloadJSON string `json:"payload_json"`
	OccurredAt  string `json:"occurred_at"`
}

// WebhookTarget is a configured webhook destination.
type WebhookTarget struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"` // generic | openclaw | custom
	URL        string `json:"url"`
	SecretEnc  string `json:"-"`
	HasSecret  bool   `json:"has_secret"`
	ConfigJSON string `json:"config_json"`
	Enabled    bool   `json:"enabled"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

// RuleRecord is a persisted routing/filtering rule.
type RuleRecord struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Priority    int    `json:"priority"`
	Enabled     bool   `json:"enabled"`
	MatchJSON   string `json:"match_json"`
	ActionsJSON string `json:"actions_json"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// TokenRecord represents an Agent API token (only SHA-256 hash stored).
type TokenRecord struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	TokenPrefix        string   `json:"token_prefix"`
	TokenHash          string   `json:"-"`
	Accounts           []string `json:"accounts"`
	Tools              []string `json:"tools"`
	WebhookTargetID    string   `json:"webhook_target_id"`
	SendRatePerHour    int      `json:"send_rate_per_hour"`
	RecipientAllowlist []string `json:"recipient_allowlist"`
	Enabled            bool     `json:"enabled"`
	LastUsedAt         string   `json:"last_used_at"`
	CreatedAt          string   `json:"created_at"`
	UpdatedAt          string   `json:"updated_at"`
}

// DeliveryRecord tracks webhook delivery attempts and retries.
type DeliveryRecord struct {
	ID              int64  `json:"id"`
	EventSeq        int64  `json:"event_seq"`
	EventID         string `json:"event_id"`
	TargetID        string `json:"target_id"`
	Status          string `json:"status"` // pending | delivered | failed | dead
	Attempts        int    `json:"attempts"`
	NextAttemptAt   string `json:"next_attempt_at"`
	LastStatusCode  int    `json:"last_status_code"`
	LastError       string `json:"last_error"`
	ResponseSnippet string `json:"response_snippet"`
	PayloadJSON     string `json:"payload_json"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

// AuditRecord tracks MCP write actions.
type AuditRecord struct {
	ID           int64  `json:"id"`
	TokenID      string `json:"token_id"`
	TokenName    string `json:"token_name"`
	Tool         string `json:"tool"`
	AccountID    string `json:"account_id"`
	ArgsSummary  string `json:"args_summary"`
	ResultStatus string `json:"result_status"`
	ErrorCode    string `json:"error_code"`
	CreatedAt    string `json:"created_at"`
}

// AdminSession is a persisted admin login session.
type AdminSession struct {
	ID        string
	CSRFToken string
	ExpiresAt time.Time
	CreatedAt time.Time
}
