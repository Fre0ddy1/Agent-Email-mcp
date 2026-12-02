package imapsmtp_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/demo"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider/imapsmtp"
	"github.com/emersion/go-imap/v2/imapclient"
)

func TestIMAP163IDRequiredPositiveAndNegative(t *testing.T) {
	srv, err := demo.NewMockMailServer(demo.MockOptions{RequireID: true})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	srv.AddUser("alice@163.com", "authcode123")
	raw := demo.BuildSampleEmail("网易账单", "bill@163.com", "alice@163.com", "163 电子账单", "本月账单详情", "", "", nil)
	if err := srv.AppendRaw("alice@163.com", "INBOX", raw); err != nil {
		t.Fatal(err)
	}

	// Negative check: raw imapclient skipping ID must fail SELECT with NO Unsafe Login
	ih, ip := srv.IMAPHostPort()
	rawCli, err := imapclient.DialInsecure(fmt.Sprintf("%s:%d", ih, ip), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rawCli.Close()
	if err := rawCli.Login("alice@163.com", "authcode123").Wait(); err != nil {
		t.Fatalf("raw login: %v", err)
	}
	if _, err := rawCli.Select("INBOX", nil).Wait(); err == nil {
		t.Fatalf("expected SELECT without ID to fail on 163 ID-required mock")
	}

	// Positive check: imapsmtp provider sends ID automatically and SELECT/Fetch succeeds!
	cfg := srv.AccountConfig("163-main", "alice@163.com", "authcode123", "163")
	p, err := imapsmtp.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := p.Connect(context.Background())
	if err != nil {
		t.Fatalf("imapsmtp Connect: %v", err)
	}
	defer sess.Close()

	msgs, err := sess.FetchSince(context.Background(), "INBOX", 0, provider.FetchOpt{IncludeSnippet: true})
	if err != nil {
		t.Fatalf("FetchSince: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Subject != "163 电子账单" {
		t.Fatalf("unexpected msgs: %+v", msgs)
	}
}

func TestIMAPIDLEAndFullOperations(t *testing.T) {
	srv, err := demo.NewMockMailServer(demo.MockOptions{RequireID: false})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	srv.AddUser("u@qq.com", "pass123")
	srv.AddUser("friend@qq.com", "pass456")

	cfg := srv.AccountConfig("qq-main", "u@qq.com", "pass123", "qq")
	p, err := imapsmtp.New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Start Watch (IDLE) and append a new message -> must receive ChangeEvent within 1s
	watchCtx, cancelWatch := context.WithCancel(context.Background())
	defer cancelWatch()

	gotEv := make(chan provider.ChangeEvent, 4)
	go func() {
		_ = p.Watch(watchCtx, "INBOX", func(ev provider.ChangeEvent) {
			gotEv <- ev
		})
	}()

	time.Sleep(150 * time.Millisecond)
	attContent := []byte("id,amount\n1,99.5\n")
	raw := demo.BuildSampleEmail("财务", "fin@corp.com", "u@qq.com", "实时发票通知", "请查收附件 CSV。", "bill.csv", "text/csv", attContent)
	if err := srv.AppendRaw("u@qq.com", "INBOX", raw); err != nil {
		t.Fatal(err)
	}

	select {
	case ev := <-gotEv:
		if ev.Kind == "idle_started" {
			// Wait for the actual EXISTS event
			select {
			case ev = <-gotEv:
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for IDLE exists notification")
			}
		}
		if ev.Kind != "exists" {
			t.Fatalf("unexpected IDLE event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for IDLE notification")
	}
	cancelWatch()

	// Ops session: FetchSince, FetchBody, OpenAttachment, SetFlags, Move, Send
	ctx := context.Background()
	sess, err := p.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	folders, err := sess.ListFolders(ctx)
	if err != nil || len(folders) < 2 {
		t.Fatalf("ListFolders: %+v err=%v", folders, err)
	}
	if trash := provider.ResolveSpecialFolder(folders, provider.SpecialTrash); trash != "Trash" {
		t.Fatalf("ResolveSpecialFolder Trash = %q", trash)
	}

	metas, err := sess.FetchSince(ctx, "INBOX", 0, provider.FetchOpt{IncludeSnippet: true})
	if err != nil || len(metas) != 1 {
		t.Fatalf("FetchSince: len=%d err=%v", len(metas), err)
	}
	ref := provider.MsgRef{Folder: "INBOX", UIDValidity: metas[0].UIDValidity, UID: metas[0].UID}

	pm, err := sess.FetchBody(ctx, ref)
	if err != nil || !strings.Contains(pm.TextBody, "请查收附件") {
		t.Fatalf("FetchBody: %+v err=%v", pm, err)
	}
	if len(pm.Attachments) != 1 {
		t.Fatalf("expected 1 attachment, got %+v", pm.Attachments)
	}
	rc, attMeta, err := sess.OpenAttachment(ctx, ref, pm.Attachments[0].PartID)
	if err != nil {
		t.Fatalf("OpenAttachment: %v", err)
	}
	attBytes, _ := io.ReadAll(rc)
	_ = rc.Close()
	if attMeta.Filename != "bill.csv" || string(attBytes) != string(attContent) {
		t.Fatalf("attachment mismatch: meta=%+v body=%q", attMeta, string(attBytes))
	}

	if err := sess.SetFlags(ctx, []provider.MsgRef{ref}, []string{`\Seen`, `\Flagged`}, nil); err != nil {
		t.Fatalf("SetFlags: %v", err)
	}
	if err := sess.Move(ctx, []provider.MsgRef{ref}, "Archive"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	stArchive, err := sess.FolderStatus(ctx, "Archive")
	if err != nil || stArchive.NumMessages != 1 {
		t.Fatalf("Archive status after move: %+v err=%v", stArchive, err)
	}

	// Send via SMTP -> delivered to friend@qq.com
	sent, err := p.Send(ctx, provider.OutgoingMessage{
		From:     provider.Address{Name: "Me", Address: "u@qq.com"},
		To:       []provider.Address{{Address: "friend@qq.com"}},
		Subject:  "SMTP 测试",
		TextBody: "你好世界",
	})
	if err != nil || sent.MessageID == "" {
		t.Fatalf("Send: %+v err=%v", sent, err)
	}
	if len(srv.SentMessages()) != 1 {
		t.Fatalf("expected 1 sent message in SMTP sink, got %d", len(srv.SentMessages()))
	}
}

func TestIMAPPostLoginCapabilityRefreshEnablesIDLE(t *testing.T) {
	// Mirror real QQ Mail / iCloud behavior: greeting omits IDLE/MOVE/UIDPLUS,
	// full capabilities only appear when CAPABILITY is queried after login.
	srv, err := demo.NewMockMailServer(demo.MockOptions{HideIdleInGreeting: true})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	srv.AddUser("qq@qq.com", "authcode")
	p, err := imapsmtp.New(srv.AccountConfig("qq-real", "qq@qq.com", "authcode", "qq"))
	if err != nil {
		t.Fatal(err)
	}

	watchCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	idleReady := make(chan struct{}, 1)
	gotExists := make(chan struct{}, 1)
	watchErrCh := make(chan error, 1)

	go func() {
		watchErrCh <- p.Watch(watchCtx, "INBOX", func(ev provider.ChangeEvent) {
			if ev.Kind == "idle_started" {
				select {
				case idleReady <- struct{}{}:
				default:
				}
			}
			if ev.Kind == "exists" {
				select {
				case gotExists <- struct{}{}:
				default:
				}
			}
		})
	}()

	select {
	case <-idleReady:
	case err := <-watchErrCh:
		t.Fatalf("Watch exited early (likely false ErrIDLEUnsupported): %v", err)
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for IDLE to start")
	}

	raw := demo.BuildSampleEmail("QQTest", "s@example.com", "qq@qq.com", "QQ IDLE 测试", "实时到达", "", "", nil)
	if err := srv.AppendRaw("qq@qq.com", "INBOX", raw); err != nil {
		t.Fatal(err)
	}

	select {
	case <-gotExists:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for IDLE EXISTS after post-login CAPABILITY refresh")
	}
}

func TestIMAPQQDelayedGreetingDropsPreGreetingLogin(t *testing.T) {
	// Mirror live imap.qq.com:993: greeting arrives after ~150ms, any command sent
	// before greeting is silently discarded, and greeting omits IDLE/MOVE/UIDPLUS.
	srv, err := demo.NewMockMailServer(demo.MockOptions{
		HideIdleInGreeting: true,
		DelayGreetingMs:    150,
		DropPreGreetingCmd: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	srv.AddUser("qq@qq.com", "authcode")

	// Positive check: imapsmtp waits for greeting, TestConnection succeeds cleanly within 2s
	p, err := imapsmtp.New(srv.AccountConfig("qq-delayed", "qq@qq.com", "authcode", "qq"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := p.TestConnection(ctx); err != nil {
		t.Fatalf("TestConnection failed on delayed-greeting QQ mock: %v", err)
	}
}

func TestIMAPFetchAvoidsEnvelopeAndFallsBackOnCorruptBodyStructure(t *testing.T) {
	// Mirror QQ Mail / 163 malformed ENVELOPE and corrupted BODYSTRUCTURE on spam/legacy emails.
	srv, err := demo.NewMockMailServer(demo.MockOptions{
		RejectEnvelopeFetch:  true,
		CorruptBodyStructure: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	srv.AddUser("qq@qq.com", "authcode")
	raw := demo.BuildSampleEmail("财务", "fin@corp.com", "qq@qq.com", "免 ENVELOPE 同步测试", "正文摘要正常提取", "inv.txt", "text/plain", []byte("ok"))
	if err := srv.AppendRaw("qq@qq.com", "INBOX", raw); err != nil {
		t.Fatal(err)
	}

	p, err := imapsmtp.New(srv.AccountConfig("qq-malformed", "qq@qq.com", "authcode", "qq"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := p.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	metas, err := sess.FetchSince(ctx, "INBOX", 0, provider.FetchOpt{IncludeSnippet: true})
	if err != nil {
		t.Fatalf("FetchSince failed despite literal fallback: %v", err)
	}
	if len(metas) != 1 {
		t.Fatalf("expected 1 message, got %d", len(metas))
	}
	m := metas[0]
	if m.Subject != "免 ENVELOPE 同步测试" || m.From.Address != "fin@corp.com" || m.MessageID == "" {
		t.Fatalf("metadata not parsed from raw literal: %+v", m)
	}
	if !strings.Contains(m.Snippet, "正文摘要正常提取") || !m.HasAttachments {
		t.Fatalf("snippet/attachments missing after fallback: %+v", m)
	}
}
