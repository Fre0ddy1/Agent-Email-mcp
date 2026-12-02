package demo

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// SentRecord captures an email received by the mock SMTP sink.
type SentRecord struct {
	From string
	To   []string
	Data []byte
	At   time.Time
}

// MockMailServer runs an in-process IMAP (imapmemserver + optional 163 ID-required proxy)
// and an in-process SMTP sink for tests and demo mode.
type MockMailServer struct {
	mem                *imapmemserver.Server
	imapSrv            *imapserver.Server
	imapLn             net.Listener
	proxyLn            net.Listener
	smtpSrv            *smtp.Server
	smtpLn             net.Listener
	requireID            bool
	hideIdleInGreeting   bool
	delayGreetingMs      int
	dropPreGreetingCmd   bool
	corruptBodyStructure bool
	rejectEnvelopeFetch  bool

	mu      sync.Mutex
	users   map[string]*imapmemserver.User
	conns   map[net.Conn]struct{}
	sent    []SentRecord
	closed  bool
}

// MockOptions configures MockMailServer behavior.
type MockOptions struct {
	RequireID            bool // Enforce NetEase 163-style RFC 2971 ID before SELECT
	HideIdleInGreeting   bool // Omit IDLE/MOVE/UIDPLUS from initial greeting (mirrors QQ Mail / iCloud)
	DelayGreetingMs      int  // Delay sending initial "* OK" greeting (mirrors QQ Mail ~500ms delay)
	DropPreGreetingCmd   bool // Silently discard any command sent before greeting (mirrors QQ Mail)
	CorruptBodyStructure bool // Corrupt BODYSTRUCTURE in FETCH replies to test literal-only fallback
	RejectEnvelopeFetch  bool // Reject any FETCH requesting ENVELOPE (mirrors QQ Mail malformed ENVELOPE)
}

// NewMockMailServer starts a local in-memory IMAP + SMTP server on ephemeral 127.0.0.1 ports.
func NewMockMailServer(opts MockOptions) (*MockMailServer, error) {
	mem := imapmemserver.New()
	m := &MockMailServer{
		mem:                  mem,
		requireID:            opts.RequireID,
		hideIdleInGreeting:   opts.HideIdleInGreeting,
		delayGreetingMs:      opts.DelayGreetingMs,
		dropPreGreetingCmd:   opts.DropPreGreetingCmd,
		corruptBodyStructure: opts.CorruptBodyStructure,
		rejectEnvelopeFetch:  opts.RejectEnvelopeFetch,
		users:                make(map[string]*imapmemserver.User),
		conns:                make(map[net.Conn]struct{}),
	}

	caps := imap.CapSet{
		imap.CapIMAP4rev1: {},
		imap.CapIdle:      {},
		imap.CapMove:      {},
		imap.CapUIDPlus:   {},
		imap.CapSpecialUse: {},
	}
	m.imapSrv = imapserver.New(&imapserver.Options{
		NewSession: func(_ *imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:         caps,
		InsecureAuth: true,
	})

	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	// Wrap listener to track connections so tests can kick clients on demand
	m.imapLn = &trackingListener{Listener: rawLn, server: m}
	go func() {
		_ = m.imapSrv.Serve(m.imapLn)
	}()

	if opts.RequireID || opts.HideIdleInGreeting || opts.DelayGreetingMs > 0 || opts.DropPreGreetingCmd || opts.CorruptBodyStructure || opts.RejectEnvelopeFetch {
		pln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			_ = m.Close()
			return nil, err
		}
		m.proxyLn = pln
		go m.serveIDProxy(pln, rawLn.Addr().String())
	}

	// Start in-process SMTP sink
	smtpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = m.Close()
		return nil, err
	}
	m.smtpLn = smtpLn
	m.smtpSrv = smtp.NewServer(&mockSMTPBackend{srv: m})
	m.smtpSrv.Domain = "localhost"
	m.smtpSrv.AllowInsecureAuth = true
	go func() {
		_ = m.smtpSrv.Serve(smtpLn)
	}()

	return m, nil
}

// IMAPHostPort returns the host and port clients should connect to (the ID proxy if RequireID is true).
func (m *MockMailServer) IMAPHostPort() (string, int) {
	addr := m.imapLn.Addr().(*net.TCPAddr)
	if m.proxyLn != nil {
		addr = m.proxyLn.Addr().(*net.TCPAddr)
	}
	return addr.IP.String(), addr.Port
}

// SMTPHostPort returns the mock SMTP sink host and port.
func (m *MockMailServer) SMTPHostPort() (string, int) {
	addr := m.smtpLn.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

// AddUser creates a mock mailbox user with standard folders (INBOX, Sent, Trash, Junk, Archive).
func (m *MockMailServer) AddUser(email, password string) *imapmemserver.User {
	u := imapmemserver.NewUser(email, password)
	_ = u.Create("INBOX", nil)
	_ = u.Create("Sent", &imap.CreateOptions{SpecialUse: []imap.MailboxAttr{imap.MailboxAttrSent}})
	_ = u.Create("Trash", &imap.CreateOptions{SpecialUse: []imap.MailboxAttr{imap.MailboxAttrTrash}})
	_ = u.Create("Junk", &imap.CreateOptions{SpecialUse: []imap.MailboxAttr{imap.MailboxAttrJunk}})
	_ = u.Create("Archive", &imap.CreateOptions{SpecialUse: []imap.MailboxAttr{imap.MailboxAttrArchive}})
	m.mem.AddUser(u)

	m.mu.Lock()
	m.users[strings.ToLower(email)] = u
	m.mu.Unlock()
	return u
}

// AppendRaw delivers a raw RFC5322 email into user's folder (triggers IMAP IDLE EXISTS immediately!).
func (m *MockMailServer) AppendRaw(email, folder string, raw []byte, flags ...imap.Flag) error {
	m.mu.Lock()
	u, ok := m.users[strings.ToLower(email)]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("mock user %q not found", email)
	}
	_, err := u.Append(folder, bytes.NewReader(raw), &imap.AppendOptions{
		Flags: flags,
		Time:  time.Now(),
	})
	return err
}

// RecreateFolder deletes and recreates a mailbox to force a new UIDVALIDITY (for UIDVALIDITY rebaseline tests).
func (m *MockMailServer) RecreateFolder(email, folder string) error {
	m.mu.Lock()
	u, ok := m.users[strings.ToLower(email)]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("mock user %q not found", email)
	}
	// imapmemserver prevents deleting INBOX directly; use a non-INBOX or swap user?
	// Check if Delete works; if INBOX cannot be deleted, recreate the user with fresh mailboxes!
	if err := u.Delete(folder); err != nil {
		return err
	}
	return u.Create(folder, nil)
}

// KickAllConnections forcefully closes all active IMAP TCP connections (simulating network drops).
func (m *MockMailServer) KickAllConnections() {
	m.mu.Lock()
	list := make([]net.Conn, 0, len(m.conns))
	for c := range m.conns {
		list = append(list, c)
	}
	m.conns = make(map[net.Conn]struct{})
	m.mu.Unlock()
	for _, c := range list {
		_ = c.Close()
	}
}

// SentMessages returns a snapshot of all emails received by the SMTP sink.
func (m *MockMailServer) SentMessages() []SentRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]SentRecord, len(m.sent))
	copy(cp, m.sent)
	return cp
}

// AccountConfig builds a ready-to-use provider.AccountConfig targeting this mock server.
func (m *MockMailServer) AccountConfig(id, email, password, preset string) provider.AccountConfig {
	ih, ip := m.IMAPHostPort()
	sh, sp := m.SMTPHostPort()
	return provider.AccountConfig{
		ID:              id,
		Email:           email,
		DisplayName:     id,
		Kind:            "imap",
		Preset:          preset,
		AuthMethod:      provider.AuthPassword,
		IMAPHost:        ih,
		IMAPPort:        ip,
		IMAPTLS:         provider.TLSPlain,
		SMTPHost:        sh,
		SMTPPort:        sp,
		SMTPTLS:         provider.TLSPlain,
		Username:        email,
		Password:        password,
		AllowSend:       true,
		AllowDelete:     true,
		IdleRefreshSec:  60,
		PollIntervalSec: 300,
	}
}

// Close shuts down the mock IMAP and SMTP servers.
func (m *MockMailServer) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	m.mu.Unlock()

	if m.proxyLn != nil {
		_ = m.proxyLn.Close()
	}
	if m.imapSrv != nil {
		_ = m.imapSrv.Close()
	}
	if m.smtpSrv != nil {
		_ = m.smtpSrv.Close()
	}
	m.KickAllConnections()
	return nil
}

type trackingListener struct {
	net.Listener
	server *MockMailServer
}

func (l *trackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.server.mu.Lock()
	l.server.conns[c] = struct{}{}
	l.server.mu.Unlock()
	return &trackedConn{Conn: c, server: l.server}, nil
}

type trackedConn struct {
	net.Conn
	server *MockMailServer
}

func (c *trackedConn) Close() error {
	c.server.mu.Lock()
	delete(c.server.conns, c.Conn)
	c.server.mu.Unlock()
	return c.Conn.Close()
}

// ---------------- 163 ID-required TCP line proxy ----------------

var literalSuffixRe = regexp.MustCompile(`\{(\d+)\+?\}$`)

func (m *MockMailServer) serveIDProxy(ln net.Listener, upstreamAddr string) {
	for {
		clientConn, err := ln.Accept()
		if err != nil {
			return
		}
		m.mu.Lock()
		m.conns[clientConn] = struct{}{}
		m.mu.Unlock()
		go m.handleIDProxyConn(clientConn, upstreamAddr)
	}
}

func (m *MockMailServer) handleIDProxyConn(clientConn net.Conn, upstreamAddr string) {
	defer func() {
		m.mu.Lock()
		delete(m.conns, clientConn)
		m.mu.Unlock()
		_ = clientConn.Close()
	}()

	upConn, err := net.Dial("tcp", upstreamAddr)
	if err != nil {
		return
	}
	defer upConn.Close()

	var writeMu sync.Mutex
	writeClient := func(b []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_, err := clientConn.Write(b)
		return err
	}

	// Server -> Client: adjust greeting/CAPABILITY lines according to mock options
	var greetingSent atomic.Bool
	doneS2C := make(chan struct{})
	go func() {
		defer close(doneS2C)
		r := bufio.NewReader(upConn)
		firstLine := true
		for {
			line, err := r.ReadString('\n')
			if len(line) > 0 {
				mod := line
				if firstLine {
					if m.delayGreetingMs > 0 {
						time.Sleep(time.Duration(m.delayGreetingMs) * time.Millisecond)
					}
					if m.hideIdleInGreeting && strings.HasPrefix(mod, "* OK ") {
						// Mirror QQ Mail / iCloud: initial greeting omits IDLE/MOVE/UIDPLUS
						mod = "* OK [CAPABILITY IMAP4rev1 ID AUTH=PLAIN] Mock Mail Ready\r\n"
					} else if m.requireID {
						mod = injectIDCap(mod)
					}
					firstLine = false
					if werr := writeClient([]byte(mod)); werr != nil {
						return
					}
					greetingSent.Store(true)
				} else {
					if m.requireID {
						mod = injectIDCap(mod)
					}
					if m.corruptBodyStructure && strings.Contains(mod, "BODYSTRUCTURE (") {
						mod = strings.Replace(mod, "BODYSTRUCTURE (", "BODYSTRUCTURE (broken a ", 1)
					}
					if werr := writeClient([]byte(mod)); werr != nil {
						return
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// Client -> Server: inspect command lines; answer ID locally; optionally block SELECT/EXAMINE until ID seen
	cr := bufio.NewReader(clientConn)
	idSeen := false
	inIdle := false

	for {
		line, err := cr.ReadString('\n')
		if err != nil {
			break
		}
		if m.dropPreGreetingCmd && !greetingSent.Load() {
			// Mirror QQ Mail XMIMAP4Server: silently discard any command sent before "* OK" greeting
			continue
		}
		trimmed := strings.TrimRight(line, "\r\n")

		if inIdle {
			if strings.EqualFold(strings.TrimSpace(trimmed), "DONE") {
				inIdle = false
			}
			if _, werr := upConn.Write([]byte(line)); werr != nil {
				break
			}
			continue
		}

		fields := strings.Fields(trimmed)
		if len(fields) >= 2 {
			tag := fields[0]
			cmd := strings.ToUpper(fields[1])

			if cmd == "ID" {
				idSeen = true
				resp := fmt.Sprintf("* ID (\"name\" \"163-mock\")\r\n%s OK ID completed\r\n", tag)
				if werr := writeClient([]byte(resp)); werr != nil {
					break
				}
				continue
			}
			if m.requireID && (cmd == "SELECT" || cmd == "EXAMINE") && !idSeen {
				resp := fmt.Sprintf("%s NO Unsafe Login: please send IMAP ID first\r\n", tag)
				if werr := writeClient([]byte(resp)); werr != nil {
					break
				}
				continue
			}
			if m.rejectEnvelopeFetch && (cmd == "FETCH" || cmd == "UID") && strings.Contains(strings.ToUpper(trimmed), "ENVELOPE") {
				resp := fmt.Sprintf("* 1 FETCH (ENVELOPE (\"Mon\" \"subj\" ((\"x\" NIL \"a\" \"b\")a)))\r\n%s OK FETCH completed\r\n", tag)
				if werr := writeClient([]byte(resp)); werr != nil {
					break
				}
				continue
			}
			if cmd == "IDLE" {
				inIdle = true
			}
		}

		if _, werr := upConn.Write([]byte(line)); werr != nil {
			break
		}

		// If command ends with a literal {N} or {N+}, copy exact N literal bytes transparently
		if match := literalSuffixRe.FindStringSubmatch(trimmed); len(match) == 2 {
			if n, perr := strconv.ParseInt(match[1], 10, 64); perr == nil && n > 0 {
				if _, cerr := io.CopyN(upConn, cr, n); cerr != nil {
					break
				}
			}
		}
	}

	_ = upConn.Close()
	<-doneS2C
}

func injectIDCap(line string) string {
	if strings.Contains(line, "CAPABILITY ") && !strings.Contains(line, " ID") {
		if idx := strings.Index(line, "CAPABILITY "); idx >= 0 {
			// Insert ID right after "CAPABILITY "
			pos := idx + len("CAPABILITY ")
			return line[:pos] + "ID " + line[pos:]
		}
	}
	return line
}

// ---------------- Mock SMTP Sink ----------------

type mockSMTPBackend struct {
	srv *MockMailServer
}

func (b *mockSMTPBackend) NewSession(_ *smtp.Conn) (smtp.Session, error) {
	return &mockSMTPSession{srv: b.srv}, nil
}

type mockSMTPSession struct {
	srv  *MockMailServer
	from string
	to   []string
}

func (s *mockSMTPSession) AuthMechanisms() []string { return []string{sasl.Plain} }
func (s *mockSMTPSession) Auth(_ string) (sasl.Server, error) {
	return sasl.NewPlainServer(func(_, _, _ string) error { return nil }), nil
}
func (s *mockSMTPSession) Mail(from string, _ *smtp.MailOptions) error {
	s.from = from
	return nil
}
func (s *mockSMTPSession) Rcpt(to string, _ *smtp.RcptOptions) error {
	s.to = append(s.to, to)
	return nil
}
func (s *mockSMTPSession) Data(r io.Reader) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	rec := SentRecord{
		From: s.from,
		To:   append([]string(nil), s.to...),
		Data: raw,
		At:   time.Now().UTC(),
	}
	s.srv.mu.Lock()
	s.srv.sent = append(s.srv.sent, rec)
	s.srv.mu.Unlock()

	// Also deliver into recipient's mock INBOX if that user exists locally!
	for _, rcpt := range s.to {
		_ = s.srv.AppendRaw(rcpt, "INBOX", raw)
	}
	return nil
}
func (s *mockSMTPSession) Reset() {
	s.from = ""
	s.to = nil
}
func (s *mockSMTPSession) Logout() error { return nil }

// ---------------- Sample Email Builders ----------------

// BuildSampleEmail creates a UTF-8 email with optional attachment.
func BuildSampleEmail(fromName, fromAddr, toAddr, subject, body string, attName, attType string, attBytes []byte) []byte {
	encSubj := fmt.Sprintf("=?UTF-8?B?%s?=", base64.StdEncoding.EncodeToString([]byte(subject)))
	encFrom := fromAddr
	if fromName != "" {
		encFrom = fmt.Sprintf("=?UTF-8?B?%s?= <%s>", base64.StdEncoding.EncodeToString([]byte(fromName)), fromAddr)
	}
	msgID := fmt.Sprintf("<%d@demo.mailmcp.local>", time.Now().UnixNano())
	date := time.Now().UTC().Format(time.RFC1123Z)

	if len(attBytes) == 0 {
		return []byte(strings.Join([]string{
			"From: " + encFrom,
			"To: " + toAddr,
			"Subject: " + encSubj,
			"Message-Id: " + msgID,
			"Date: " + date,
			"MIME-Version: 1.0",
			`Content-Type: text/plain; charset="utf-8"`,
			"Content-Transfer-Encoding: base64",
			"",
			base64.StdEncoding.EncodeToString([]byte(body)),
			"",
		}, "\r\n"))
	}

	boundary := "MAILMCP_BOUNDARY_001"
	return []byte(strings.Join([]string{
		"From: " + encFrom,
		"To: " + toAddr,
		"Subject: " + encSubj,
		"Message-Id: " + msgID,
		"Date: " + date,
		"MIME-Version: 1.0",
		fmt.Sprintf(`Content-Type: multipart/mixed; boundary="%s"`, boundary),
		"",
		"--" + boundary,
		`Content-Type: text/plain; charset="utf-8"`,
		"Content-Transfer-Encoding: base64",
		"",
		base64.StdEncoding.EncodeToString([]byte(body)),
		"--" + boundary,
		fmt.Sprintf(`Content-Type: %s; name="%s"`, attType, attName),
		fmt.Sprintf(`Content-Disposition: attachment; filename="%s"`, attName),
		"Content-Transfer-Encoding: base64",
		"",
		base64.StdEncoding.EncodeToString(attBytes),
		"--" + boundary + "--",
		"",
	}, "\r\n"))
}

// BuildGBKSampleEmail creates a GBK-encoded Chinese email (like legacy Chinese banks/bills).
func BuildGBKSampleEmail(fromAddr, toAddr, subject, body string) ([]byte, error) {
	enc := simplifiedchinese.GBK.NewEncoder()
	gbkSubj, err := enc.Bytes([]byte(subject))
	if err != nil {
		return nil, err
	}
	gbkBody, err := enc.Bytes([]byte(body))
	if err != nil {
		return nil, err
	}
	return []byte(strings.Join([]string{
		"From: " + fromAddr,
		"To: " + toAddr,
		fmt.Sprintf("Subject: =?GBK?B?%s?=", base64.StdEncoding.EncodeToString(gbkSubj)),
		fmt.Sprintf("Message-Id: <%d@gbk.local>", time.Now().UnixNano()),
		"Date: " + time.Now().UTC().Format(time.RFC1123Z),
		"MIME-Version: 1.0",
		`Content-Type: text/plain; charset="gbk"`,
		"Content-Transfer-Encoding: base64",
		"",
		base64.StdEncoding.EncodeToString(gbkBody),
		"",
	}, "\r\n")), nil
}

// ErrMockUnsupported is a helper sentinel.
var ErrMockUnsupported = errors.New("unsupported in mock")
