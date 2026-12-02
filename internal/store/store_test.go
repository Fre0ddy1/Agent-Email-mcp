package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	p := filepath.Join(t.TempDir(), "test.db")
	st, err := Open(context.Background(), p)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestStoreSearchChineseTrigramAndShortLike(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	if err := st.UpsertAccount(ctx, Account{
		ID: "qq-main", Email: "u@qq.com", Preset: "qq",
		IMAPHost: "imap.qq.com", IMAPPort: 993, IMAPTLS: "tls",
		SMTPHost: "smtp.qq.com", SMTPPort: 465, SMTPTLS: "tls",
		Username: "u@qq.com", SecretEnc: "v1:abc", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	folder, err := st.UpsertFolder(ctx, Folder{AccountID: "qq-main", Name: "INBOX", SpecialUse: provider.SpecialInbox})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	_, inserted, err := st.UpsertMessage(ctx, "qq-main", folder.ID, provider.MessageMeta{
		UID: 10, UIDValidity: 100, Folder: "INBOX",
		Subject: "电子发票通知：2026年12月云服务账单",
		From:    provider.Address{Name: "财务中心", Address: "billing@invoice.example.com"},
		To:      []provider.Address{{Address: "u@qq.com"}},
		Date:    now,
		Snippet: "您的本月发票已开具，请在附件查看明细。",
		BodyText: "尊敬的用户，您的2026年12月云服务器电子发票已生成，金额合计 299 元。",
		Flags:   []string{},
		HasAttachments: true,
		Attachments: []provider.AttachmentMeta{{PartID: "2", Filename: "invoice.pdf", ContentType: "application/pdf", Size: 12345}},
	})
	if err != nil || !inserted {
		t.Fatalf("UpsertMessage: inserted=%v err=%v", inserted, err)
	}

	// Duplicate upsert should not insert a second row
	_, inserted2, err := st.UpsertMessage(ctx, "qq-main", folder.ID, provider.MessageMeta{
		UID: 10, UIDValidity: 100, Folder: "INBOX",
		Subject: "电子发票通知：2026年12月云服务账单",
		From:    provider.Address{Name: "财务中心", Address: "billing@invoice.example.com"},
		Date:    now,
		Flags:   []string{`\Seen`},
	})
	if err != nil || inserted2 {
		t.Fatalf("expected duplicate upsert inserted=false, got %v err=%v", inserted2, err)
	}

	// 2-char Chinese query ("发票") -> LIKE fallback
	res2, _, err := st.SearchMessages(ctx, MessageSearchFilter{Query: "发票"})
	if err != nil {
		t.Fatalf("2-char search failed: %v", err)
	}
	if len(res2) != 1 {
		t.Fatalf("2-char query '发票': expected 1 result, got %d", len(res2))
	}

	// 3+ char Chinese query ("云服务器") -> FTS5 trigram on body_text
	res3, _, err := st.SearchMessages(ctx, MessageSearchFilter{Query: "云服务器"})
	if err != nil {
		t.Fatalf("3+-char FTS search failed: %v", err)
	}
	if len(res3) != 1 {
		t.Fatalf("FTS query '云服务器': expected 1 result, got %d", len(res3))
	}
	if res3[0].IsUnread {
		t.Fatalf("expected second upsert to update Seen flag -> IsUnread=false")
	}

	// Non-matching query
	resNone, _, err := st.SearchMessages(ctx, MessageSearchFilter{Query: "完全不存在的词"})
	if err != nil || len(resNone) != 0 {
		t.Fatalf("expected 0 results, got %d err=%v", len(resNone), err)
	}
}

func TestStoreEventsDedupeAndCursor(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	seq1, created1, err := st.InsertEvent(ctx, EventRecord{
		EventID: "evt_1", DedupeKey: "acc1:1:10:1", Type: "mail.received", AccountID: "acc1", PayloadJSON: `{"a":1}`,
	})
	if err != nil || !created1 || seq1 != 1 {
		t.Fatalf("InsertEvent 1: seq=%d created=%v err=%v", seq1, created1, err)
	}

	// Same dedupe key ignored
	seqDup, createdDup, err := st.InsertEvent(ctx, EventRecord{
		EventID: "evt_1_dup", DedupeKey: "acc1:1:10:1", Type: "mail.received", AccountID: "acc1", PayloadJSON: `{"a":1}`,
	})
	if err != nil || createdDup || seqDup != seq1 {
		t.Fatalf("expected dedupe: seq=%d created=%v err=%v", seqDup, createdDup, err)
	}

	seq2, created2, err := st.InsertEvent(ctx, EventRecord{
		EventID: "evt_2", DedupeKey: "acc2:1:10:2", Type: "mail.received", AccountID: "acc2", PayloadJSON: `{"a":2}`,
	})
	if err != nil || !created2 || seq2 <= seq1 {
		t.Fatalf("InsertEvent 2: seq=%d created=%v err=%v", seq2, created2, err)
	}

	list, err := st.ListEventsSince(ctx, 1, []string{"acc2"}, 10)
	if err != nil || len(list) != 1 || list[0].EventID != "evt_2" {
		t.Fatalf("ListEventsSince: got %+v err=%v", list, err)
	}
}
