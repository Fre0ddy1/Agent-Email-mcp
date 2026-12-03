package events

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
)

const (
	TypeMailReceived        = "mail.received"
	TypeAccountStatusChange = "account.status_changed"
	ContentTrustUntrusted   = "untrusted_external"
)

// AccountSummary is included in event payloads.
type AccountSummary struct {
	ID       string `json:"id"`
	Email    string `json:"email"`
	Provider string `json:"provider"`
}

// AttachmentSummary is included in mail.received payloads.
type AttachmentSummary struct {
	ID          string `json:"id"`
	PartID      string `json:"part_id"`
	Filename    string `json:"filename"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
}

// MessageSummary is the bounded summary payload for mail.received.
type MessageSummary struct {
	ID             string              `json:"id"`
	MessageID      string              `json:"message_id"`
	Folder         string              `json:"folder"`
	From           provider.Address    `json:"from"`
	To             []provider.Address  `json:"to"`
	Subject        string              `json:"subject"`
	Date           string              `json:"date"`
	Snippet        string              `json:"snippet"`
	HasAttachments bool                `json:"has_attachments"`
	Attachments    []AttachmentSummary `json:"attachments"`
	Flags          []string            `json:"flags"`
	Tags           []string            `json:"tags,omitempty"`
}

// StatusChangePayload is attached to account.status_changed events.
type StatusChangePayload struct {
	OldStatus string `json:"old_status"`
	NewStatus string `json:"new_status"`
	Error     string `json:"error,omitempty"`
}

// Event is the canonical event envelope shared across EventBus, Rules, Webhooks, and MCP.
type Event struct {
	EventID      string               `json:"event_id"`
	Seq          int64                `json:"seq"`
	Type         string               `json:"type"`
	OccurredAt   string               `json:"occurred_at"`
	Account      AccountSummary       `json:"account"`
	Message      *MessageSummary      `json:"message,omitempty"`
	StatusChange *StatusChangePayload `json:"status_change,omitempty"`
	MatchedRules []string             `json:"matched_rules,omitempty"`
	ContentTrust string               `json:"content_trust"`
	Hint         string               `json:"hint,omitempty"`
}

// Bus persists events to SQLite and fans them out to in-process subscribers.
type Bus struct {
	store *store.Store
	mu    sync.RWMutex
	subs  map[uint64]chan Event
	next  uint64
}

// NewBus constructs an Event Bus backed by Store.
func NewBus(st *store.Store) *Bus {
	return &Bus{
		store: st,
		subs:  make(map[uint64]chan Event),
	}
}

// NewEventID generates a unique opaque event identifier ("evt_<hex>").
func NewEventID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "evt_" + hex.EncodeToString(b)
}

// Publish persists an event (deduplicated by dedupeKey) and broadcasts it if newly inserted.
func (b *Bus) Publish(ctx context.Context, dedupeKey string, msgRowID int64, ev Event) (Event, bool, error) {
	if ev.EventID == "" {
		ev.EventID = NewEventID()
	}
	if ev.OccurredAt == "" {
		ev.OccurredAt = time.Now().UTC().Format(time.RFC3339)
	}
	if ev.ContentTrust == "" {
		ev.ContentTrust = ContentTrustUntrusted
	}
	if dedupeKey == "" {
		dedupeKey = ev.EventID
	}

	raw, err := json.Marshal(ev)
	if err != nil {
		return Event{}, false, fmt.Errorf("events: marshal: %w", err)
	}
	seq, created, err := b.store.InsertEvent(ctx, store.EventRecord{
		EventID:     ev.EventID,
		DedupeKey:   dedupeKey,
		Type:        ev.Type,
		AccountID:   ev.Account.ID,
		MessageID:   msgRowID,
		PayloadJSON: string(raw),
		OccurredAt:  ev.OccurredAt,
	})
	if err != nil {
		return Event{}, false, err
	}
	ev.Seq = seq
	if !created {
		return ev, false, nil
	}

	// Update stored payload with final seq so cursor consumers see exact seq
	if updatedRaw, err := json.Marshal(ev); err == nil {
		_, _ = b.store.DB().ExecContext(ctx, `UPDATE events SET payload_json=? WHERE seq=?`, string(updatedRaw), seq)
	}

	b.broadcast(ev)
	return ev, true, nil
}

func (b *Bus) broadcast(ev Event) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, ch := range b.subs {
		select {
		case ch <- ev:
		default:
			// Drop for slow subscriber rather than blocking mail ingestion;
			// cursor-based consumers recover via SQLite.
		}
	}
}

// Subscribe returns a channel receiving live events and an unsubscribe function.
func (b *Bus) Subscribe(buf int) (<-chan Event, func()) {
	if buf <= 0 {
		buf = 64
	}
	ch := make(chan Event, buf)
	b.mu.Lock()
	b.next++
	id := b.next
	b.subs[id] = ch
	b.mu.Unlock()

	unsub := func() {
		b.mu.Lock()
		if c, ok := b.subs[id]; ok {
			delete(b.subs, id)
			close(c)
		}
		b.mu.Unlock()
	}
	return ch, unsub
}

// ListSince returns persisted events with seq > cursor filtered by allowedAccounts.
// An empty allowedAccounts slice denies all accounts (fail-closed); include "*" for all accounts.
func (b *Bus) ListSince(ctx context.Context, cursor int64, allowedAccounts []string, limit int) ([]Event, error) {
	if len(allowedAccounts) == 0 {
		return []Event{}, nil
	}
	var accFilter []string
	for _, a := range allowedAccounts {
		if a == "*" {
			accFilter = nil
			break
		}
		accFilter = append(accFilter, a)
	}
	recs, err := b.store.ListEventsSince(ctx, cursor, accFilter, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Event, 0, len(recs))
	for _, r := range recs {
		var ev Event
		if err := json.Unmarshal([]byte(r.PayloadJSON), &ev); err != nil {
			continue
		}
		ev.Seq = r.Seq
		out = append(out, ev)
	}
	return out, nil
}

// WaitForMail blocks until at least one event after cursor matching allowedAccounts arrives or timeout/ctx expires.
func (b *Bus) WaitForMail(ctx context.Context, cursor int64, allowedAccounts []string, timeout time.Duration) ([]Event, int64, error) {
	if len(allowedAccounts) == 0 {
		return []Event{}, cursor, nil
	}
	if timeout <= 0 || timeout > 60*time.Second {
		timeout = 60 * time.Second
	}
	// Subscribe BEFORE checking DB to avoid race window.
	ch, unsub := b.Subscribe(32)
	defer unsub()

	existing, err := b.ListSince(ctx, cursor, allowedAccounts, 50)
	if err != nil {
		return nil, cursor, err
	}
	if len(existing) > 0 {
		return existing, existing[len(existing)-1].Seq, nil
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, cursor, ctx.Err()
		case <-timer.C:
			return []Event{}, cursor, nil
		case ev, ok := <-ch:
			if !ok {
				return []Event{}, cursor, nil
			}
			if ev.Seq <= cursor {
				continue
			}
			if !accountAllowed(ev.Account.ID, allowedAccounts) {
				continue
			}
			// Drain any additional persisted events since cursor
			evs, err := b.ListSince(ctx, cursor, allowedAccounts, 50)
			if err != nil {
				return []Event{ev}, ev.Seq, nil
			}
			if len(evs) == 0 {
				return []Event{ev}, ev.Seq, nil
			}
			return evs, evs[len(evs)-1].Seq, nil
		}
	}
}

func accountAllowed(accountID string, allowed []string) bool {
	if len(allowed) == 0 {
		return false
	}
	for _, a := range allowed {
		if a == "*" || a == accountID {
			return true
		}
	}
	return false
}
