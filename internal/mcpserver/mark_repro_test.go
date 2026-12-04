package mcpserver_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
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
)

// staleConnProxy simulates NAT/QQ/126 silently blackholing previously established TCP connections
// (half-open sockets with no FIN/RST) while allowing newly dialed connections to succeed normally.
type staleConnProxy struct {
	ln     net.Listener
	target string
	gen    atomic.Int64
	mu     sync.Mutex
	conns  []net.Conn
}

func newStaleConnProxy(t *testing.T, target string) *staleConnProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &staleConnProxy{ln: ln, target: target}
	go p.serve()
	t.Cleanup(func() {
		_ = ln.Close()
		p.mu.Lock()
		for _, c := range p.conns {
			_ = c.Close()
		}
		p.mu.Unlock()
	})
	return p
}

func (p *staleConnProxy) hostPort() (string, int) {
	a := p.ln.Addr().(*net.TCPAddr)
	return a.IP.String(), a.Port
}

// blackholeExisting silently freezes all connections opened before this call.
func (p *staleConnProxy) blackholeExisting() {
	p.gen.Add(1)
}

func (p *staleConnProxy) serve() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		u, err := net.DialTimeout("tcp", p.target, 3*time.Second)
		if err != nil {
			_ = c.Close()
			continue
		}
		myGen := p.gen.Load()
		p.mu.Lock()
		p.conns = append(p.conns, c, u)
		p.mu.Unlock()
		go p.pipe(c, u, myGen)
		go p.pipe(u, c, myGen)
	}
}

func (p *staleConnProxy) pipe(src, dst net.Conn, myGen int64) {
	buf := make([]byte, 4096)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if p.gen.Load() > myGen {
				// Silently drop bytes on stale half-open sockets
				continue
			}
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			if err != io.EOF {
				return
			}
			return
		}
	}
}

func TestMarkMessagesRecoversFromStaleHalfOpenSocket(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mockSrv, err := demo.NewMockMailServer(demo.MockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer mockSrv.Close()
	mockSrv.AddUser("a@qq.com", "pw")
	_ = mockSrv.AppendRaw("a@qq.com", "INBOX", demo.BuildSampleEmail("Alice", "s@example.com", "a@qq.com", "待标记已读", "hello", "", "", nil))

	ih, ip := mockSrv.IMAPHostPort()
	proxy := newStaleConnProxy(t, fmt.Sprintf("%s:%d", ih, ip))
	ph, pp := proxy.hostPort()
	sh, sp := mockSrv.SMTPHostPort()

	tmp := t.TempDir()
	st, _ := store.Open(ctx, filepath.Join(tmp, "mark.db"))
	defer st.Close()
	sealer, _ := secret.New(bytes.Repeat([]byte("m"), 32))
	enc, _ := sealer.Seal("pw")
	_ = st.UpsertAccount(ctx, store.Account{
		ID: "acc-a", Email: "a@qq.com", DisplayName: "A", Kind: "imap", Preset: "qq",
		IMAPHost: ph, IMAPPort: pp, IMAPTLS: "plain",
		SMTPHost: sh, SMTPPort: sp, SMTPTLS: "plain",
		Username: "a@qq.com", SecretEnc: enc, AllowSend: true, AllowDelete: true, Enabled: true,
	})

	bus := events.NewBus(st)
	sy := syncer.NewManager(st, sealer, bus, nil)
	_ = sy.Start(ctx)
	defer sy.Stop()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a, _ := st.GetAccount(ctx, "acc-a")
		if a.Status == "idle" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	tokPlain, tokPref, tokHash, _ := policy.GenerateToken()
	_ = st.CreateToken(ctx, store.TokenRecord{
		ID: "tok-a", Name: "AgentA", TokenPrefix: tokPref, TokenHash: tokHash,
		Accounts: []string{"acc-a"}, Tools: []string{"read", "manage"}, Enabled: true,
	})

	mcpSrv := mcpserver.New(config.Config{DataDir: tmp}, st, sy, bus, policy.NewEngine(), attach.NewSigner(sealer.SigningKey()), nil, nil)
	httpSrv := httptest.NewServer(mcpSrv.Handler())
	defer httpSrv.Close()

	sess := connectMCPClient(t, httpSrv.URL+"/mcp", tokPlain)
	_, searchData := callToolJSON(t, sess, "search_messages", map[string]any{})
	msgID := searchData["messages"].([]any)[0].(map[string]any)["id"].(string)

	// 1. Mark read on healthy pooled session
	res1, out1 := callToolJSON(t, sess, "mark_messages", map[string]any{"ids": []string{msgID}, "seen": true})
	if res1.IsError || int(out1["updated"].(float64)) != 1 {
		t.Fatalf("mark_messages seen=true failed: res=%+v out=%+v", res1, out1)
	}

	// 2. Silently blackhole the existing pooled ops TCP socket (simulating NAT/QQ/126 idle drop)
	proxy.blackholeExisting()

	// mark_messages must detect the stale socket via fast NOOP ping (~3s), reconnect transparently, and SUCCEED!
	start := time.Now()
	res2, out2 := callToolJSON(t, sess, "mark_messages", map[string]any{"ids": []string{msgID}, "seen": false})
	elapsed := time.Since(start)
	if res2.IsError || int(out2["updated"].(float64)) != 1 {
		t.Fatalf("mark_messages failed after stale socket recovery: res=%+v out=%+v", res2, out2)
	}
	if elapsed > 8*time.Second {
		t.Fatalf("mark_messages took too long to recover from stale socket: %v", elapsed)
	}

	// Verify local SQLite flag updated to unread
	rowID, _ := store.ParseMessageID(msgID)
	m, err := st.GetMessage(ctx, rowID)
	if err != nil || !m.IsUnread {
		t.Fatalf("expected message marked unread in store, got is_unread=%v err=%v", m.IsUnread, err)
	}
}
