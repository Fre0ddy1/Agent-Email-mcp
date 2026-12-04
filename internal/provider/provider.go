package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// AuthMethod defines how an account authenticates to its upstream mail provider.
type AuthMethod string

const (
	AuthPassword AuthMethod = "password"
	// AuthOAuth2 is reserved for future providers (Gmail / Outlook).
	AuthOAuth2 AuthMethod = "oauth2"
)

// TLSMode defines transport security mode for IMAP/SMTP.
type TLSMode string

const (
	TLSImplicit TLSMode = "tls"
	TLSStartTLS TLSMode = "starttls"
	TLSPlain    TLSMode = "plain" // only for local mock / test servers
)

// Special-use folder constants (RFC 6154).
const (
	SpecialInbox   = `\Inbox`
	SpecialSent    = `\Sent`
	SpecialTrash   = `\Trash`
	SpecialJunk    = `\Junk`
	SpecialArchive = `\Archive`
	SpecialDrafts  = `\Drafts`
)

// ErrAuthFailed wraps upstream authentication failures so syncer can back off cleanly.
var ErrAuthFailed = errors.New("provider authentication failed")

// ErrIDLEUnsupported indicates the server does not advertise IMAP IDLE.
var ErrIDLEUnsupported = errors.New("provider does not support IDLE")

// AccountConfig holds the decrypted runtime configuration for an account.
type AccountConfig struct {
	ID                 string
	Email              string
	DisplayName        string
	Kind               string // "imap"
	Preset             string // "qq", "163", "126", "icloud", "aliyun", "custom"
	AuthMethod         AuthMethod
	IMAPHost           string
	IMAPPort           int
	IMAPTLS            TLSMode
	SMTPHost           string
	SMTPPort           int
	SMTPTLS            TLSMode
	Username           string
	Password           string
	SaveSentCopy       bool
	AllowSend          bool
	AllowDelete        bool
	PollFolders        []string
	IdleRefreshSec     int
	PollIntervalSec    int
	InsecureSkipVerify bool
	ClientName         string
	ClientVersion      string
}

// Folder describes a mailbox folder.
type Folder struct {
	Name       string   `json:"name"`
	Delimiter  string   `json:"delimiter"`
	Attributes []string `json:"attributes,omitempty"`
	SpecialUse string   `json:"special_use,omitempty"`
}

// Status holds mailbox folder status counters.
type Status struct {
	UIDValidity   uint32
	UIDNext       uint32
	NumMessages   uint32
	NumUnseen     uint32
	HighestModSeq uint64
}

// Address represents an email participant.
type Address struct {
	Name    string `json:"name,omitempty"`
	Address string `json:"address"`
}

// AttachmentMeta describes an email attachment without its raw bytes.
type AttachmentMeta struct {
	PartID      string `json:"part_id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	ContentID   string `json:"content_id,omitempty"`
	Inline      bool   `json:"inline,omitempty"`
}

// MessageMeta holds indexed metadata + short body excerpt for FTS/snippet.
type MessageMeta struct {
	UID            uint32
	UIDValidity    uint32
	Folder         string
	MessageID      string
	InReplyTo      string
	References     []string
	Subject        string
	From           Address
	To             []Address
	Cc             []Address
	Date           time.Time
	Flags          []string
	Size           int64
	Snippet        string
	BodyText       string // truncated plain text for FTS indexing (up to 16KB)
	HasAttachments bool
	Attachments    []AttachmentMeta
}

// ParsedMessage holds full message content retrieved on demand.
type ParsedMessage struct {
	Meta        MessageMeta
	TextBody    string
	HTMLBody    string
	RawHeaders  string
	Attachments []AttachmentMeta
}

// MsgRef uniquely addresses a message inside an account.
type MsgRef struct {
	Folder      string
	UIDValidity uint32
	UID         uint32
}

// FetchOpt tunes metadata fetch behavior.
type FetchOpt struct {
	IncludeSnippet  bool
	MaxSnippetBytes int
	BatchSize       int
	MaxMessages     int
	// SkipUIDs omits already-indexed UIDs before issuing IMAP FETCH (used for incremental rebaseline).
	SkipUIDs map[uint32]struct{}
	// OnBatch, if set, is invoked after each fetched batch so callers can persist progressively
	// without buffering thousands of messages in memory. When set, FetchRecent may return nil metas.
	OnBatch func(batch []MessageMeta, processed, total int) error
}

// SearchCriteria specifies remote IMAP SEARCH filters.
type SearchCriteria struct {
	Query      string
	From       string
	To         string
	Subject    string
	Since      *time.Time
	Until      *time.Time
	UnreadOnly bool
}

// OutgoingAttachment is an attachment to include in an outgoing SMTP email.
type OutgoingAttachment struct {
	Filename    string
	ContentType string
	Data        []byte
}

// OutgoingMessage describes an email to send via SMTP.
type OutgoingMessage struct {
	From        Address
	To          []Address
	Cc          []Address
	Bcc         []Address
	Subject     string
	TextBody    string
	HTMLBody    string
	InReplyTo   string
	References  []string
	Attachments []OutgoingAttachment
}

// SentResult holds the outcome of a Send call.
type SentResult struct {
	MessageID string
	Raw       []byte
}

// ChangeEvent represents a mailbox notification from IDLE/Watch.
type ChangeEvent struct {
	Kind        string // "exists", "expunge", "flags"
	Folder      string
	NumMessages uint32
}

// ChangeHandler receives real-time mailbox change notifications.
type ChangeHandler func(ChangeEvent)

// Provider abstracts a mail backend (IMAP/SMTP in Phase 1; OAuth/Gmail/Graph later).
type Provider interface {
	Kind() string
	Connect(ctx context.Context) (Session, error)
	Watch(ctx context.Context, folder string, h ChangeHandler) error
	Send(ctx context.Context, msg OutgoingMessage) (SentResult, error)
	TestConnection(ctx context.Context) error
}

// Session represents an active mail operations connection.
type Session interface {
	Ping(ctx context.Context) error
	ListFolders(ctx context.Context) ([]Folder, error)
	FolderStatus(ctx context.Context, folder string) (Status, error)
	FetchSince(ctx context.Context, folder string, afterUID uint32, opt FetchOpt) ([]MessageMeta, error)
	FetchRecent(ctx context.Context, folder string, since time.Time, opt FetchOpt) ([]MessageMeta, error)
	FetchBody(ctx context.Context, ref MsgRef) (*ParsedMessage, error)
	OpenAttachment(ctx context.Context, ref MsgRef, partID string) (io.ReadCloser, AttachmentMeta, error)
	Search(ctx context.Context, folder string, c SearchCriteria) ([]uint32, error)
	SetFlags(ctx context.Context, refs []MsgRef, add, remove []string) error
	Move(ctx context.Context, refs []MsgRef, dest string) error
	PermanentDelete(ctx context.Context, refs []MsgRef) error
	Append(ctx context.Context, folder string, raw []byte, flags []string) error
	Close() error
}

// Factory constructs a Provider from AccountConfig.
type Factory func(cfg AccountConfig) (Provider, error)

var (
	regMu     sync.RWMutex
	factories = map[string]Factory{}
)

// Register registers a provider factory under a kind name (e.g. "imap").
func Register(kind string, f Factory) {
	regMu.Lock()
	defer regMu.Unlock()
	factories[strings.ToLower(kind)] = f
}

// Build instantiates a registered Provider for cfg.
func Build(cfg AccountConfig) (Provider, error) {
	kind := strings.ToLower(cfg.Kind)
	if kind == "" {
		kind = "imap"
	}
	regMu.RLock()
	f, ok := factories[kind]
	regMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("provider: unknown kind %q", kind)
	}
	return f(cfg)
}

// ResolveSpecialFolder finds the mailbox name matching a special-use role.
// It checks RFC 6154 SpecialUse attributes first, then falls back to known provider folder names.
func ResolveSpecialFolder(folders []Folder, want string) string {
	for _, f := range folders {
		if strings.EqualFold(f.SpecialUse, want) {
			return f.Name
		}
		for _, a := range f.Attributes {
			if strings.EqualFold(a, want) {
				return f.Name
			}
		}
	}
	var candidates []string
	switch want {
	case SpecialInbox:
		candidates = []string{"INBOX"}
	case SpecialSent:
		candidates = []string{"Sent", "Sent Messages", "Sent Items", "已发送", "已发邮件"}
	case SpecialTrash:
		candidates = []string{"Trash", "Deleted Messages", "Deleted Items", "Bin", "已删除", "回收站", "废纸篓"}
	case SpecialJunk:
		candidates = []string{"Junk", "Spam", "Bulk Mail", "垃圾邮件"}
	case SpecialArchive:
		candidates = []string{"Archive", "Archives", "All Mail", "归档", "已归档"}
	case SpecialDrafts:
		candidates = []string{"Drafts", "Draft", "草稿箱", "草稿"}
	}
	for _, cand := range candidates {
		for _, f := range folders {
			if strings.EqualFold(f.Name, cand) {
				return f.Name
			}
		}
	}
	return ""
}
