package events

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
)

func TestBusWaitForMailReturnsEarly(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "ev.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	bus := NewBus(st)

	start := time.Now()
	done := make(chan []Event, 1)
	go func() {
		evs, _, err := bus.WaitForMail(ctx, 0, []string{"qq-main"}, 5*time.Second)
		if err != nil {
			t.Errorf("WaitForMail: %v", err)
		}
		done <- evs
	}()

	time.Sleep(80 * time.Millisecond)
	_, created, err := bus.Publish(ctx, "k1", 1, Event{
		Type:    TypeMailReceived,
		Account: AccountSummary{ID: "qq-main", Email: "u@qq.com", Provider: "qq"},
		Message: &MessageSummary{
			ID: "m_1", Folder: "INBOX", Subject: "即时通知",
			From: provider.Address{Address: "a@b.com"},
		},
	})
	if err != nil || !created {
		t.Fatalf("Publish: created=%v err=%v", created, err)
	}

	select {
	case evs := <-done:
		if len(evs) != 1 || evs[0].Message.Subject != "即时通知" {
			t.Fatalf("unexpected events: %+v", evs)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("WaitForMail took too long: %v", time.Since(start))
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("WaitForMail did not wake up on new event")
	}
}

func TestBusEmptyAllowedAccountsFailClosed(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "ev_acl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	bus := NewBus(st)
	_, _, err = bus.Publish(ctx, "k-acl", 1, Event{
		Type:    TypeMailReceived,
		Account: AccountSummary{ID: "qq-main", Email: "u@qq.com", Provider: "qq"},
		Message: &MessageSummary{ID: "m_1", Folder: "INBOX", Subject: "Secret"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Empty slice MUST fail closed and return 0 events
	evs, err := bus.ListSince(ctx, 0, []string{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 0 {
		t.Fatalf("empty allowedAccounts leaked %d events", len(evs))
	}
	evs2, _, err := bus.WaitForMail(ctx, 0, []string{}, 200*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs2) != 0 {
		t.Fatalf("WaitForMail with empty allowedAccounts leaked %d events", len(evs2))
	}

	// Explicit wildcard "*" must still receive events
	all, err := bus.ListSince(ctx, 0, []string{"*"}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("expected 1 event for wildcard '*', got %d", len(all))
	}
}
