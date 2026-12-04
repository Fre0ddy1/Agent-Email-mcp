package imapsmtp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/mailparse"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	mail "github.com/wneessen/go-mail"
)

func init() {
	provider.Register("imap", func(cfg provider.AccountConfig) (provider.Provider, error) {
		return New(cfg)
	})
}

// Provider implements provider.Provider over standard IMAP4 + SMTP.
type Provider struct {
	cfg provider.AccountConfig
}

// New constructs an IMAP/SMTP Provider.
func New(cfg provider.AccountConfig) (*Provider, error) {
	if cfg.IMAPHost == "" || cfg.IMAPPort <= 0 {
		return nil, errors.New("imapsmtp: imap host and port are required")
	}
	if cfg.IdleRefreshSec <= 0 {
		cfg.IdleRefreshSec = 540
	}
	if cfg.ClientName == "" {
		cfg.ClientName = "mailmcp"
	}
	if cfg.ClientVersion == "" {
		cfg.ClientVersion = "1.0.0"
	}
	return &Provider{cfg: cfg}, nil
}

func (p *Provider) Kind() string { return "imap" }

func (p *Provider) dialAndLogin(ctx context.Context, unilateral *imapclient.UnilateralDataHandler) (*imapclient.Client, error) {
	addr := net.JoinHostPort(p.cfg.IMAPHost, fmt.Sprintf("%d", p.cfg.IMAPPort))
	tlsCfg := &tls.Config{
		ServerName:         p.cfg.IMAPHost,
		InsecureSkipVerify: p.cfg.InsecureSkipVerify,
		MinVersion:         tls.VersionTLS12,
	}
	dialer := &net.Dialer{
		Timeout:   25 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	opts := &imapclient.Options{
		TLSConfig:             tlsCfg,
		WordDecoder:           mailparse.WordDecoder(),
		Dialer:                dialer,
		UnilateralDataHandler: unilateral,
	}

	var (
		c   *imapclient.Client
		err error
	)
	type dialRes struct {
		c   *imapclient.Client
		err error
	}
	ch := make(chan dialRes, 1)
	go func() {
		var cli *imapclient.Client
		var derr error
		switch p.cfg.IMAPTLS {
		case provider.TLSStartTLS:
			cli, derr = imapclient.DialStartTLS(addr, opts)
		case provider.TLSPlain:
			cli, derr = imapclient.DialInsecure(addr, opts)
		default:
			cli, derr = imapclient.DialTLS(addr, opts)
		}
		ch <- dialRes{cli, derr}
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-ch:
		c, err = r.c, r.err
	}
	if err != nil {
		return nil, fmt.Errorf("imap dial %s: %w", addr, err)
	}

	// Ensure context cancellation or timeout interrupts WaitGreeting/Login/ID/Capability
	// immediately by closing the underlying socket (go-imap/v2 Wait() calls do not accept ctx).
	handshakeDone := make(chan struct{})
	defer close(handshakeDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = c.Close()
		case <-handshakeDone:
		}
	}()

	// Wait for the server's initial "* OK" greeting BEFORE sending LOGIN.
	// Servers like QQ Mail (XMIMAP4Server) take ~500ms to emit the greeting and
	// silently discard any command sent before it, causing Login().Wait() to hang forever.
	if err := c.WaitGreeting(); err != nil {
		_ = c.Close()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("imap greeting timeout: %w", ctx.Err())
		}
		return nil, fmt.Errorf("imap greeting: %w", err)
	}

	user := p.cfg.Username
	if user == "" {
		user = p.cfg.Email
	}
	if err := c.Login(user, p.cfg.Password).Wait(); err != nil {
		_ = c.Close()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("imap login timeout: %w", ctx.Err())
		}
		if isAuthError(err) {
			return nil, fmt.Errorf("%w: %v", provider.ErrAuthFailed, err)
		}
		return nil, fmt.Errorf("imap login: %w", err)
	}

	// Send RFC 2971 ID after login and before SELECT whenever server advertises ID
	// (required by NetEase 163/126 to avoid "Unsafe Login").
	idPayload := &imap.IDData{
		Name:       p.cfg.ClientName,
		Version:    p.cfg.ClientVersion,
		Vendor:     "mailmcp",
		SupportURL: "https://github.com/Fre0ddy1/Agent-Email-mcp",
	}
	caps := c.Caps()
	idSent := false
	if (caps != nil && caps.Has(imap.CapID)) || p.cfg.Preset == "163" || p.cfg.Preset == "126" {
		if _, err := c.ID(idPayload).Wait(); err != nil {
			// Ignore only if server explicitly doesn't support ID when preset forced it
			if caps != nil && caps.Has(imap.CapID) {
				_ = c.Close()
				return nil, fmt.Errorf("imap ID: %w", err)
			}
		} else {
			idSent = true
		}
	}

	// Refresh post-login capabilities (RFC 3501): servers like QQ Mail and iCloud
	// omit IDLE/MOVE/UIDPLUS in their pre-login greeting, and go-imap/v2 does not
	// automatically re-issue CAPABILITY after LOGIN.
	if postCaps, err := c.Capability().Wait(); err == nil && postCaps != nil {
		caps = postCaps
	}
	if !idSent && caps != nil && caps.Has(imap.CapID) {
		_, _ = c.ID(idPayload).Wait()
	}

	return c, nil
}

func isAuthError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	// Never classify transient server throttling / busy / temporary errors as permanent auth_error.
	for _, transient := range []string{"unavailable", "busy", "try again", "too many", "frequency", "rate limit", "temporarily", "timeout", "overquota"} {
		if strings.Contains(msg, transient) {
			return false
		}
	}
	var imapErr *imap.Error
	if errors.As(err, &imapErr) {
		switch imapErr.Code {
		case imap.ResponseCodeUnavailable, imap.ResponseCodeOverQuota, imap.ResponseCodeTryCreate, imap.ResponseCodeServerBug:
			return false
		case imap.ResponseCodeAuthenticationFailed, imap.ResponseCodeAuthorizationFailed, imap.ResponseCodeExpired:
			return true
		}
		if imapErr.Type == imap.StatusResponseTypeNo {
			return true
		}
	}
	return strings.Contains(msg, "auth") ||
		strings.Contains(msg, "login") ||
		strings.Contains(msg, "invalid credentials") ||
		strings.Contains(msg, "password") ||
		strings.Contains(msg, "authentication failed")
}

// Connect opens an operations IMAP session.
func (p *Provider) Connect(ctx context.Context) (provider.Session, error) {
	c, err := p.dialAndLogin(ctx, nil)
	if err != nil {
		return nil, err
	}
	return &imapSession{prov: p, client: c, cfg: p.cfg}, nil
}

// TestConnection verifies IMAP login + INBOX select (and checks SMTP dialability if configured).
func (p *Provider) TestConnection(ctx context.Context) error {
	sess, err := p.Connect(ctx)
	if err != nil {
		return err
	}
	defer sess.Close()

	statusDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = sess.Close()
		case <-statusDone:
		}
	}()
	_, statusErr := sess.FolderStatus(ctx, "INBOX")
	close(statusDone)
	if statusErr != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("imap INBOX status timeout: %w", ctx.Err())
		}
		return fmt.Errorf("imap INBOX status failed: %w", statusErr)
	}
	if p.cfg.SMTPHost != "" && p.cfg.SMTPPort > 0 {
		addr := net.JoinHostPort(p.cfg.SMTPHost, fmt.Sprintf("%d", p.cfg.SMTPPort))
		d := &net.Dialer{Timeout: 10 * time.Second}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return fmt.Errorf("smtp tcp dial %s failed: %w", addr, err)
		}
		_ = conn.Close()
	}
	return nil
}

// Watch keeps a dedicated IMAP IDLE connection on folder and invokes h on mailbox changes.
// Returns provider.ErrIDLEUnsupported if the server does not advertise IDLE.
func (p *Provider) Watch(ctx context.Context, folder string, h provider.ChangeHandler) error {
	if folder == "" {
		folder = "INBOX"
	}
	notifyCh := make(chan provider.ChangeEvent, 32)
	unilateral := &imapclient.UnilateralDataHandler{
		Mailbox: func(data *imapclient.UnilateralDataMailbox) {
			if data == nil {
				return
			}
			var num uint32
			if data.NumMessages != nil {
				num = *data.NumMessages
			}
			select {
			case notifyCh <- provider.ChangeEvent{Kind: "exists", Folder: folder, NumMessages: num}:
			default:
			}
		},
		Expunge: func(_ uint32) {
			select {
			case notifyCh <- provider.ChangeEvent{Kind: "expunge", Folder: folder}:
			default:
			}
		},
	}

	c, err := p.dialAndLogin(ctx, unilateral)
	if err != nil {
		return err
	}
	defer func() {
		_ = c.Close()
	}()

	caps := c.Caps()
	if caps != nil && !caps.Has(imap.CapIdle) && !caps.Has(imap.CapIMAP4rev2) {
		return fmt.Errorf("%w (caps: %s)", provider.ErrIDLEUnsupported, formatCaps(caps))
	}

	selectDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = c.Close()
		case <-selectDone:
		}
	}()
	_, selErr := c.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait()
	close(selectDone)
	if selErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("imap watch select %s: %w", folder, selErr)
	}

	// Forward unilateral events to handler on a separate goroutine so IMAP reader is never blocked.
	evDone := make(chan struct{})
	go func() {
		defer close(evDone)
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-notifyCh:
				if !ok {
					return
				}
				if h != nil {
					h(ev)
				}
			}
		}
	}()

	refresh := time.Duration(p.cfg.IdleRefreshSec) * time.Second
	if refresh < 30*time.Second {
		refresh = 30 * time.Second
	}

	notifiedIdle := false
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		idleCmd, err := c.Idle()
		if err != nil {
			return fmt.Errorf("imap IDLE start: %w", err)
		}
		if !notifiedIdle {
			notifiedIdle = true
			select {
			case notifyCh <- provider.ChangeEvent{Kind: "idle_started", Folder: folder}:
			default:
			}
		}

		waitCh := make(chan error, 1)
		go func() {
			waitCh <- idleCmd.Wait()
		}()

		timer := time.NewTimer(refresh)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = idleCmd.Close()
			select {
			case <-waitCh:
			case <-time.After(5 * time.Second):
				_ = c.Close()
			}
			return ctx.Err()
		case werr := <-waitCh:
			timer.Stop()
			if werr != nil {
				return fmt.Errorf("imap IDLE dropped: %w", werr)
			}
			// Server ended IDLE cleanly; loop to re-enter IDLE
		case <-timer.C:
			if err := idleCmd.Close(); err != nil {
				return fmt.Errorf("imap IDLE refresh close: %w", err)
			}
			// Guard against half-open NAT sockets where server never acknowledges DONE.
			select {
			case werr := <-waitCh:
				if werr != nil {
					return fmt.Errorf("imap IDLE refresh wait: %w", werr)
				}
			case <-ctx.Done():
				_ = c.Close()
				return ctx.Err()
			case <-time.After(20 * time.Second):
				_ = c.Close()
				return errors.New("imap IDLE refresh timed out (half-open connection)")
			}
		}
	}
}

// Send dispatches an outgoing email over SMTP using go-mail.
func (p *Provider) Send(ctx context.Context, out provider.OutgoingMessage) (provider.SentResult, error) {
	if p.cfg.SMTPHost == "" || p.cfg.SMTPPort <= 0 {
		return provider.SentResult{}, errors.New("imapsmtp: smtp host and port are required")
	}

	m := mail.NewMsg()
	fromAddr := out.From.Address
	if fromAddr == "" {
		fromAddr = p.cfg.Email
	}
	if out.From.Name != "" {
		if err := m.FromFormat(out.From.Name, fromAddr); err != nil {
			return provider.SentResult{}, fmt.Errorf("smtp from: %w", err)
		}
	} else {
		if err := m.From(fromAddr); err != nil {
			return provider.SentResult{}, fmt.Errorf("smtp from: %w", err)
		}
	}

	for _, to := range out.To {
		if to.Name != "" {
			if err := m.AddToFormat(to.Name, to.Address); err != nil {
				return provider.SentResult{}, fmt.Errorf("smtp to %s: %w", to.Address, err)
			}
		} else if err := m.AddTo(to.Address); err != nil {
			return provider.SentResult{}, fmt.Errorf("smtp to %s: %w", to.Address, err)
		}
	}
	for _, cc := range out.Cc {
		if err := m.AddCc(cc.Address); err != nil {
			return provider.SentResult{}, fmt.Errorf("smtp cc %s: %w", cc.Address, err)
		}
	}
	for _, bcc := range out.Bcc {
		if err := m.AddBcc(bcc.Address); err != nil {
			return provider.SentResult{}, fmt.Errorf("smtp bcc %s: %w", bcc.Address, err)
		}
	}

	msgID := generateMessageID(fromAddr)
	m.SetMessageIDWithValue(strings.Trim(msgID, "<>"))
	m.Subject(out.Subject)
	if out.InReplyTo != "" {
		m.SetGenHeader("In-Reply-To", out.InReplyTo)
	}
	if len(out.References) > 0 {
		m.SetGenHeader("References", strings.Join(out.References, " "))
	}

	if out.TextBody != "" && out.HTMLBody != "" {
		m.SetBodyString(mail.TypeTextPlain, out.TextBody)
		m.AddAlternativeString(mail.TypeTextHTML, out.HTMLBody)
	} else if out.HTMLBody != "" {
		m.SetBodyString(mail.TypeTextHTML, out.HTMLBody)
	} else {
		m.SetBodyString(mail.TypeTextPlain, out.TextBody)
	}

	for _, att := range out.Attachments {
		if err := m.AttachReader(att.Filename, bytes.NewReader(att.Data)); err != nil {
			return provider.SentResult{}, fmt.Errorf("smtp attach %s: %w", att.Filename, err)
		}
	}

	var rawBuf bytes.Buffer
	_, _ = m.WriteTo(&rawBuf)

	user := p.cfg.Username
	if user == "" {
		user = p.cfg.Email
	}
	opts := []mail.Option{
		mail.WithPort(p.cfg.SMTPPort),
		mail.WithTimeout(25 * time.Second),
	}
	if user != "" && p.cfg.Password != "" && p.cfg.SMTPTLS != provider.TLSPlain {
		// Use AutoDiscover so SMTP servers preferring LOGIN or PLAIN (QQ/163/126/iCloud/Aliyun) all work.
		opts = append(opts,
			mail.WithSMTPAuth(mail.SMTPAuthAutoDiscover),
			mail.WithUsername(user),
			mail.WithPassword(p.cfg.Password),
		)
	} else if user != "" && p.cfg.Password != "" && p.cfg.SMTPTLS == provider.TLSPlain {
		// Allow plain auth without TLS for local mock SMTP servers
		opts = append(opts,
			mail.WithSMTPAuth(mail.SMTPAuthPlainNoEnc),
			mail.WithUsername(user),
			mail.WithPassword(p.cfg.Password),
		)
	}

	tlsCfg := &tls.Config{
		ServerName:         p.cfg.SMTPHost,
		InsecureSkipVerify: p.cfg.InsecureSkipVerify,
		MinVersion:         tls.VersionTLS12,
	}
	switch p.cfg.SMTPTLS {
	case provider.TLSStartTLS:
		opts = append(opts, mail.WithTLSPolicy(mail.TLSMandatory), mail.WithTLSConfig(tlsCfg))
	case provider.TLSPlain:
		opts = append(opts, mail.WithTLSPolicy(mail.NoTLS))
	default: // TLSImplicit (e.g. port 465)
		opts = append(opts, mail.WithSSLPort(false), mail.WithTLSConfig(tlsCfg))
	}

	cli, err := mail.NewClient(p.cfg.SMTPHost, opts...)
	if err != nil {
		return provider.SentResult{}, fmt.Errorf("smtp client init: %w", err)
	}
	if err := cli.DialAndSendWithContext(ctx, m); err != nil {
		return provider.SentResult{}, fmt.Errorf("smtp send: %w", err)
	}
	return provider.SentResult{
		MessageID: msgID,
		Raw:       rawBuf.Bytes(),
	}, nil
}

func generateMessageID(fromAddr string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	domain := "mailmcp.local"
	if parts := strings.Split(fromAddr, "@"); len(parts) == 2 && parts[1] != "" {
		domain = parts[1]
	}
	return fmt.Sprintf("<%d.%s@%s>", time.Now().UnixNano(), hex.EncodeToString(b), domain)
}

// ---------------- Session ----------------

type imapSession struct {
	mu       sync.Mutex
	prov     *Provider
	client   *imapclient.Client
	cfg      provider.AccountConfig
	selected string
	readOnly bool
	closed   bool
}

func (s *imapSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	cli := s.client
	s.client = nil
	s.mu.Unlock()
	if cli != nil {
		return cli.Close()
	}
	return nil
}

func (s *imapSession) reconnectLocked(ctx context.Context, folder string, readOnly bool) error {
	if s.prov == nil {
		return errors.New("imap reconnect unavailable")
	}
	if s.client != nil {
		_ = s.client.Close()
		s.client = nil
	}
	s.selected = ""
	cli, err := s.prov.dialAndLogin(ctx, nil)
	if err != nil {
		return err
	}
	s.client = cli
	_, err = s.ensureSelected(folder, readOnly)
	return err
}

func (s *imapSession) ensureSelected(folder string, readOnly bool) (*imap.SelectData, error) {
	if s.selected == folder && (readOnly || !s.readOnly) {
		return s.client.Select(folder, &imap.SelectOptions{ReadOnly: readOnly}).Wait()
	}
	sel, err := s.client.Select(folder, &imap.SelectOptions{ReadOnly: readOnly}).Wait()
	if err != nil {
		return nil, err
	}
	s.selected = folder
	s.readOnly = readOnly
	return sel, nil
}

func (s *imapSession) bindCancel(ctx context.Context) func() {
	if ctx == nil || ctx.Done() == nil {
		return func() {}
	}
	cli := s.client
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			if cli != nil {
				_ = cli.Close()
			}
		case <-done:
		}
	}()
	return func() { close(done) }
}

func (s *imapSession) Ping(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.client == nil {
		return errors.New("imap session closed")
	}
	defer s.bindCancel(ctx)()
	if err := s.client.Noop().Wait(); err != nil {
		return fmt.Errorf("imap NOOP: %w", err)
	}
	return nil
}

func (s *imapSession) ListFolders(ctx context.Context) ([]provider.Folder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.bindCancel(ctx)()

	listCmd := s.client.List("", "*", nil)
	mboxes, err := listCmd.Collect()
	if err != nil {
		return nil, fmt.Errorf("imap LIST: %w", err)
	}
	out := make([]provider.Folder, 0, len(mboxes))
	for _, mb := range mboxes {
		var attrs []string
		special := ""
		for _, a := range mb.Attrs {
			as := string(a)
			attrs = append(attrs, as)
			switch a {
			case imap.MailboxAttrSent:
				special = provider.SpecialSent
			case imap.MailboxAttrTrash:
				special = provider.SpecialTrash
			case imap.MailboxAttrJunk:
				special = provider.SpecialJunk
			case imap.MailboxAttrArchive:
				special = provider.SpecialArchive
			case imap.MailboxAttrDrafts:
				special = provider.SpecialDrafts
			}
		}
		if strings.EqualFold(mb.Mailbox, "INBOX") {
			special = provider.SpecialInbox
		}
		delim := ""
		if mb.Delim != 0 {
			delim = string(mb.Delim)
		}
		out = append(out, provider.Folder{
			Name:       mb.Mailbox,
			Delimiter:  delim,
			Attributes: attrs,
			SpecialUse: special,
		})
	}
	return out, nil
}

func (s *imapSession) FolderStatus(ctx context.Context, folder string) (provider.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.bindCancel(ctx)()

	// RFC 3501 §6.3.10 warns against issuing STATUS on the currently selected mailbox;
	// Coremail (NetEase 126/163) can return stale counts/UIDNEXT on a selected folder.
	// Use NOOP + fresh ReadOnly SELECT to obtain up-to-date snapshot counters.
	if strings.EqualFold(s.selected, folder) {
		_ = s.client.Noop().Wait()
		sel, err := s.client.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait()
		if err != nil {
			return provider.Status{}, fmt.Errorf("imap SELECT status %s: %w", folder, err)
		}
		s.selected = folder
		s.readOnly = true
		return provider.Status{
			UIDValidity: sel.UIDValidity,
			UIDNext:     uint32(sel.UIDNext),
			NumMessages: sel.NumMessages,
		}, nil
	}

	data, err := s.client.Status(folder, &imap.StatusOptions{
		NumMessages: true,
		NumUnseen:   true,
		UIDNext:     true,
		UIDValidity: true,
	}).Wait()
	if err != nil {
		return provider.Status{}, fmt.Errorf("imap STATUS %s: %w", folder, err)
	}
	st := provider.Status{
		UIDValidity: data.UIDValidity,
		UIDNext:     uint32(data.UIDNext),
	}
	if data.NumMessages != nil {
		st.NumMessages = *data.NumMessages
	}
	if data.NumUnseen != nil {
		st.NumUnseen = *data.NumUnseen
	}
	return st, nil
}

func (s *imapSession) FetchSince(ctx context.Context, folder string, afterUID uint32, opt provider.FetchOpt) ([]provider.MessageMeta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sel, err := s.ensureSelected(folder, true)
	if err != nil {
		return nil, fmt.Errorf("imap SELECT %s: %w", folder, err)
	}
	if sel.NumMessages == 0 {
		return nil, nil
	}

	var uidSet imap.UIDSet
	uidSet.AddRange(imap.UID(afterUID+1), 0) // 0 means "*"

	return s.fetchUIDSet(ctx, folder, sel.UIDValidity, uidSet, afterUID, opt)
}

func (s *imapSession) FetchRecent(ctx context.Context, folder string, since time.Time, opt provider.FetchOpt) ([]provider.MessageMeta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sel, err := s.ensureSelected(folder, true)
	if err != nil {
		return nil, fmt.Errorf("imap SELECT %s: %w", folder, err)
	}
	if sel.NumMessages == 0 {
		return nil, nil
	}

	var uids []imap.UID
	searchCtx, searchCancel := context.WithTimeout(ctx, 45*time.Second)
	unbindSearch := s.bindCancel(searchCtx)
	criteria := &imap.SearchCriteria{}
	if !since.IsZero() {
		criteria.Since = since
	}
	searchData, err := s.client.UIDSearch(criteria, nil).Wait()
	unbindSearch()
	searchCancel()
	if err == nil {
		uids = searchData.AllUIDs()
	}

	// Fallback: if UID SEARCH returned 0 (or errored on Coremail) while mailbox has messages:
	// - for full history (since.IsZero()), fetch by sequence range 1:NumMessages in batches;
	// - for date-bounded sync, fetch the latest 50 messages by sequence number so the mailbox is never left empty.
	if len(uids) == 0 && sel.NumMessages > 0 {
		startSeq := uint32(1)
		if !since.IsZero() && sel.NumMessages > 50 {
			startSeq = sel.NumMessages - 49
		}
		batchSize := opt.BatchSize
		if batchSize <= 0 {
			batchSize = 50
		}
		total := int(sel.NumMessages - startSeq + 1)
		var all []provider.MessageMeta
		processed := 0
		// Fetch newest-first so latest messages appear immediately
		for end := sel.NumMessages; end >= startSeq; {
			bStart := startSeq
			if end >= uint32(batchSize) && end-uint32(batchSize)+1 > startSeq {
				bStart = end - uint32(batchSize) + 1
			}
			var seqSet imap.SeqSet
			seqSet.AddRange(bStart, end)
			batchCtx, batchCancel := context.WithTimeout(ctx, 45*time.Second)
			batch, ferr := s.fetchNumSet(batchCtx, folder, sel.UIDValidity, seqSet, 0, opt)
			batchCancel()
			if ferr != nil {
				return all, ferr
			}
			processed += int(end - bStart + 1)
			if opt.OnBatch != nil {
				if cerr := opt.OnBatch(batch, processed, total); cerr != nil {
					return nil, cerr
				}
			} else {
				all = append(all, batch...)
			}
			if bStart == startSeq {
				break
			}
			end = bStart - 1
		}
		return all, nil
	}
	if len(uids) == 0 {
		return nil, nil
	}
	if opt.MaxMessages > 0 && len(uids) > opt.MaxMessages {
		uids = uids[len(uids)-opt.MaxMessages:]
	}

	// Filter out already-indexed UIDs when rebaselining/resuming
	if len(opt.SkipUIDs) > 0 {
		filtered := make([]imap.UID, 0, len(uids))
		for _, u := range uids {
			if _, ok := opt.SkipUIDs[uint32(u)]; !ok {
				filtered = append(filtered, u)
			}
		}
		uids = filtered
	}
	if len(uids) == 0 {
		return nil, nil
	}

	batchSize := opt.BatchSize
	if batchSize <= 0 {
		batchSize = 50
	}
	total := len(uids)
	processed := 0
	var all []provider.MessageMeta
	// Fetch newest-first (tail batches first) so recent emails become searchable immediately
	for end := len(uids); end > 0; end -= batchSize {
		if ctx.Err() != nil {
			return all, ctx.Err()
		}
		start := end - batchSize
		if start < 0 {
			start = 0
		}
		var set imap.UIDSet
		set.AddNum(uids[start:end]...)
		batchCtx, batchCancel := context.WithTimeout(ctx, 45*time.Second)
		batch, err := s.fetchNumSet(batchCtx, folder, sel.UIDValidity, set, 0, opt)
		batchCancel()
		if err != nil {
			return all, err
		}
		processed += end - start
		if opt.OnBatch != nil {
			if cerr := opt.OnBatch(batch, processed, total); cerr != nil {
				return nil, cerr
			}
		} else {
			all = append(all, batch...)
		}
	}
	return all, nil
}

func (s *imapSession) fetchUIDSet(ctx context.Context, folder string, uidValidity uint32, uidSet imap.UIDSet, minExclusiveUID uint32, opt provider.FetchOpt) ([]provider.MessageMeta, error) {
	return s.fetchNumSet(ctx, folder, uidValidity, uidSet, minExclusiveUID, opt)
}

func (s *imapSession) fetchNumSet(ctx context.Context, folder string, uidValidity uint32, numSet imap.NumSet, minExclusiveUID uint32, opt provider.FetchOpt) ([]provider.MessageMeta, error) {
	maxSnippet := opt.MaxSnippetBytes
	if maxSnippet <= 0 {
		maxSnippet = mailparse.DefaultFTSMaxBytes
	}

	// Avoid requesting IMAP ENVELOPE because Chinese mail servers (QQ/163/126) frequently
	// emit non-RFC-compliant ENVELOPE S-expressions on malformed/spam mail that break strict
	// imapwire parsing. Instead always fetch raw RFC 5322 headers/prefix as a binary literal
	// and parse metadata tolerantly with mailparse.ParseRaw.
	var bodySec *imap.FetchItemBodySection
	if opt.IncludeSnippet {
		bodySec = &imap.FetchItemBodySection{
			Peek: true,
			Partial: &imap.SectionPartial{
				Offset: 0,
				Size:   int64(maxSnippet + 8192), // headers + up to 16KB text
			},
		}
	} else {
		bodySec = &imap.FetchItemBodySection{
			Specifier: imap.PartSpecifierHeader,
			Peek:      true,
		}
	}

	fetchOpts := &imap.FetchOptions{
		UID:           true,
		Flags:         true,
		InternalDate:  true,
		RFC822Size:    true,
		BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
		BodySection:   []*imap.FetchItemBodySection{bodySec},
	}

	defer s.bindCancel(ctx)()
	bufs, err := s.client.Fetch(numSet, fetchOpts).Collect()
	if err != nil && strings.Contains(err.Error(), "imapwire:") {
		// Fallback for servers emitting malformed BODYSTRUCTURE on poison/spam messages:
		// reconnect (stream may be desynced) and retry with literal-only FETCH items.
		if rerr := s.reconnectLocked(ctx, folder, true); rerr == nil {
			defer s.bindCancel(ctx)()
			fallbackOpts := &imap.FetchOptions{
				UID:          true,
				Flags:        true,
				InternalDate: true,
				RFC822Size:   true,
				BodySection:  []*imap.FetchItemBodySection{bodySec},
			}
			bufs, err = s.client.Fetch(numSet, fallbackOpts).Collect()
		}
	}
	if err != nil {
		return nil, fmt.Errorf("imap FETCH %s: %w", folder, err)
	}

	out := make([]provider.MessageMeta, 0, len(bufs))
	for _, buf := range bufs {
		if uint32(buf.UID) <= minExclusiveUID {
			continue
		}
		meta := buildMessageMeta(folder, uidValidity, buf, bodySec)
		out = append(out, meta)
	}
	return out, nil
}

func buildMessageMeta(folder string, uidValidity uint32, buf *imapclient.FetchMessageBuffer, bodySec *imap.FetchItemBodySection) provider.MessageMeta {
	meta := provider.MessageMeta{
		UID:         uint32(buf.UID),
		UIDValidity: uidValidity,
		Folder:      folder,
		Size:        buf.RFC822Size,
		Date:        buf.InternalDate.UTC(),
	}
	for _, fl := range buf.Flags {
		meta.Flags = append(meta.Flags, string(fl))
	}

	if buf.BodyStructure != nil {
		atts := extractAttachmentsFromBS(buf.BodyStructure, "")
		if len(atts) > 0 {
			meta.Attachments = atts
			meta.HasAttachments = true
		}
	}

	if bodySec != nil {
		if raw := buf.FindBodySection(bodySec); len(raw) > 0 {
			if pm, _, err := mailparse.ParseRaw(raw); err == nil {
				if pm.Meta.Subject != "" {
					meta.Subject = pm.Meta.Subject
				}
				if pm.Meta.MessageID != "" {
					meta.MessageID = pm.Meta.MessageID
				}
				if pm.Meta.InReplyTo != "" {
					meta.InReplyTo = pm.Meta.InReplyTo
				}
				if len(pm.Meta.References) > 0 {
					meta.References = pm.Meta.References
				}
				if pm.Meta.From.Address != "" {
					meta.From = pm.Meta.From
				}
				if len(pm.Meta.To) > 0 {
					meta.To = pm.Meta.To
				}
				if len(pm.Meta.Cc) > 0 {
					meta.Cc = pm.Meta.Cc
				}
				if !pm.Meta.Date.IsZero() {
					meta.Date = pm.Meta.Date.UTC()
				}
				meta.Snippet = pm.Meta.Snippet
				meta.BodyText = pm.Meta.BodyText
				if len(pm.Attachments) > 0 && len(meta.Attachments) == 0 {
					meta.Attachments = pm.Attachments
					meta.HasAttachments = true
				}
			}
		}
	}
	return meta
}

func extractAttachmentsFromBS(bs imap.BodyStructure, prefix string) []provider.AttachmentMeta {
	switch v := bs.(type) {
	case *imap.BodyStructureMultiPart:
		var out []provider.AttachmentMeta
		for i, child := range v.Children {
			pid := fmt.Sprintf("%d", i+1)
			if prefix != "" {
				pid = prefix + "." + pid
			}
			out = append(out, extractAttachmentsFromBS(child, pid)...)
		}
		return out
	case *imap.BodyStructureSinglePart:
		pid := prefix
		if pid == "" {
			pid = "1"
		}
		disp := v.Disposition()
		isAtt := false
		filename := ""
		inline := false
		if disp != nil {
			if strings.EqualFold(disp.Value, "attachment") {
				isAtt = true
			}
			if strings.EqualFold(disp.Value, "inline") {
				inline = true
			}
			if fn := disp.Params["filename"]; fn != "" {
				filename = mailparse.DecodeHeader(fn)
			}
		}
		if filename == "" && v.Params != nil {
			if fn := v.Params["name"]; fn != "" {
				filename = mailparse.DecodeHeader(fn)
			}
		}
		mt := strings.ToLower(v.Type + "/" + v.Subtype)
		if !isAtt && filename != "" && mt != "text/plain" && mt != "text/html" {
			isAtt = true
		}
		if !isAtt {
			return nil
		}
		if filename == "" {
			filename = "attachment-" + pid
		}
		return []provider.AttachmentMeta{{
			PartID:      pid,
			Filename:    filename,
			ContentType: mt,
			Size:        int64(v.Size),
			ContentID:   strings.Trim(v.ID, "<> "),
			Inline:      inline,
		}}
	}
	return nil
}

func (s *imapSession) FetchBody(ctx context.Context, ref provider.MsgRef) (*provider.ParsedMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.bindCancel(ctx)()

	raw, flags, err := s.fetchRawMessageLocked(ref)
	if err != nil {
		return nil, err
	}
	pm, _, err := mailparse.ParseRaw(raw)
	if err != nil {
		return nil, err
	}
	pm.Meta.UID = ref.UID
	pm.Meta.UIDValidity = ref.UIDValidity
	pm.Meta.Folder = ref.Folder
	pm.Meta.Flags = flags
	return pm, nil
}

func (s *imapSession) OpenAttachment(ctx context.Context, ref provider.MsgRef, partID string) (io.ReadCloser, provider.AttachmentMeta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.bindCancel(ctx)()

	raw, _, err := s.fetchRawMessageLocked(ref)
	if err != nil {
		return nil, provider.AttachmentMeta{}, err
	}
	pm, attData, err := mailparse.ParseRaw(raw)
	if err != nil {
		return nil, provider.AttachmentMeta{}, err
	}
	data, ok := attData[partID]
	if !ok {
		return nil, provider.AttachmentMeta{}, fmt.Errorf("attachment part %q not found", partID)
	}
	var meta provider.AttachmentMeta
	for _, a := range pm.Attachments {
		if a.PartID == partID {
			meta = a
			break
		}
	}
	return io.NopCloser(bytes.NewReader(data)), meta, nil
}

func (s *imapSession) fetchRawMessageLocked(ref provider.MsgRef) ([]byte, []string, error) {
	if _, err := s.ensureSelected(ref.Folder, true); err != nil {
		return nil, nil, fmt.Errorf("imap SELECT %s: %w", ref.Folder, err)
	}
	sec := &imap.FetchItemBodySection{Peek: true}
	uidSet := imap.UIDSetNum(imap.UID(ref.UID))
	bufs, err := s.client.Fetch(uidSet, &imap.FetchOptions{
		UID:         true,
		Flags:       true,
		BodySection: []*imap.FetchItemBodySection{sec},
	}).Collect()
	if err != nil {
		return nil, nil, fmt.Errorf("imap FETCH body uid=%d: %w", ref.UID, err)
	}
	if len(bufs) == 0 {
		return nil, nil, fmt.Errorf("message uid=%d not found in %s", ref.UID, ref.Folder)
	}
	raw := bufs[0].FindBodySection(sec)
	var flags []string
	for _, fl := range bufs[0].Flags {
		flags = append(flags, string(fl))
	}
	return raw, flags, nil
}

func (s *imapSession) Search(ctx context.Context, folder string, c provider.SearchCriteria) ([]uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.bindCancel(ctx)()

	if _, err := s.ensureSelected(folder, true); err != nil {
		return nil, fmt.Errorf("imap SELECT %s: %w", folder, err)
	}
	crit := &imap.SearchCriteria{}
	if c.Query != "" {
		crit.Text = []string{c.Query}
	}
	if c.From != "" {
		crit.Header = append(crit.Header, imap.SearchCriteriaHeaderField{Key: "From", Value: c.From})
	}
	if c.To != "" {
		crit.Header = append(crit.Header, imap.SearchCriteriaHeaderField{Key: "To", Value: c.To})
	}
	if c.Subject != "" {
		crit.Header = append(crit.Header, imap.SearchCriteriaHeaderField{Key: "Subject", Value: c.Subject})
	}
	if c.Since != nil {
		crit.Since = *c.Since
	}
	if c.Until != nil {
		crit.Before = *c.Until
	}
	if c.UnreadOnly {
		crit.NotFlag = []imap.Flag{imap.FlagSeen}
	}

	res, err := s.client.UIDSearch(crit, nil).Wait()
	if err != nil && strings.Contains(strings.ToUpper(err.Error()), "BADCHARSET") {
		// NetEase 126/163 rejects CHARSET UTF-8 on IMAP SEARCH; retry date/flag criteria only if present.
		asciiCrit := &imap.SearchCriteria{
			Since:   crit.Since,
			Before:  crit.Before,
			NotFlag: crit.NotFlag,
		}
		res, err = s.client.UIDSearch(asciiCrit, nil).Wait()
	}
	if err != nil {
		return nil, fmt.Errorf("imap UID SEARCH: %w", err)
	}
	uids := res.AllUIDs()
	out := make([]uint32, len(uids))
	for i, u := range uids {
		out[i] = uint32(u)
	}
	return out, nil
}

func (s *imapSession) SetFlags(ctx context.Context, refs []provider.MsgRef, add, remove []string) error {
	if len(refs) == 0 || (len(add) == 0 && len(remove) == 0) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.bindCancel(ctx)()

	byFolder := groupRefsByFolder(refs)
	for folder, uidSet := range byFolder {
		if _, err := s.ensureSelected(folder, false); err != nil {
			return fmt.Errorf("imap SELECT %s: %w", folder, err)
		}
		if len(add) > 0 {
			flags := toIMAPFlags(add)
			if err := s.client.Store(uidSet, &imap.StoreFlags{
				Op:     imap.StoreFlagsAdd,
				Silent: true,
				Flags:  flags,
			}, nil).Close(); err != nil {
				return fmt.Errorf("imap STORE +FLAGS: %w", err)
			}
		}
		if len(remove) > 0 {
			flags := toIMAPFlags(remove)
			if err := s.client.Store(uidSet, &imap.StoreFlags{
				Op:     imap.StoreFlagsDel,
				Silent: true,
				Flags:  flags,
			}, nil).Close(); err != nil {
				return fmt.Errorf("imap STORE -FLAGS: %w", err)
			}
		}
	}
	return nil
}

func (s *imapSession) Move(ctx context.Context, refs []provider.MsgRef, dest string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.bindCancel(ctx)()

	byFolder := groupRefsByFolder(refs)
	for folder, uidSet := range byFolder {
		if strings.EqualFold(folder, dest) {
			continue
		}
		if _, err := s.ensureSelected(folder, false); err != nil {
			return fmt.Errorf("imap SELECT %s: %w", folder, err)
		}
		// go-imap/v2 Client.Move automatically falls back to COPY + STORE \Deleted + EXPUNGE when MOVE is unsupported.
		if _, err := s.client.Move(uidSet, dest).Wait(); err != nil {
			return fmt.Errorf("imap MOVE %s -> %s: %w", folder, dest, err)
		}
	}
	return nil
}

func (s *imapSession) PermanentDelete(ctx context.Context, refs []provider.MsgRef) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.bindCancel(ctx)()

	byFolder := groupRefsByFolder(refs)
	caps := s.client.Caps()
	hasUIDPlus := caps != nil && (caps.Has(imap.CapUIDPlus) || caps.Has(imap.CapIMAP4rev2))

	for folder, uidSet := range byFolder {
		if _, err := s.ensureSelected(folder, false); err != nil {
			return fmt.Errorf("imap SELECT %s: %w", folder, err)
		}
		if err := s.client.Store(uidSet, &imap.StoreFlags{
			Op:     imap.StoreFlagsAdd,
			Silent: true,
			Flags:  []imap.Flag{imap.FlagDeleted},
		}, nil).Close(); err != nil {
			return fmt.Errorf("imap STORE \\Deleted: %w", err)
		}
		if hasUIDPlus {
			if err := s.client.UIDExpunge(uidSet).Close(); err != nil {
				// Some servers advertise UIDPLUS but fail UID EXPUNGE on specific folders; fall back to EXPUNGE.
				if expErr := s.client.Expunge().Close(); expErr != nil {
					return fmt.Errorf("imap UID EXPUNGE (%v) and EXPUNGE fallback: %w", err, expErr)
				}
			}
		} else {
			if err := s.client.Expunge().Close(); err != nil {
				return fmt.Errorf("imap EXPUNGE: %w", err)
			}
		}
	}
	return nil
}

func (s *imapSession) Append(ctx context.Context, folder string, raw []byte, flags []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.bindCancel(ctx)()

	cmd := s.client.Append(folder, int64(len(raw)), &imap.AppendOptions{
		Flags: toIMAPFlags(flags),
		Time:  time.Now(),
	})
	if _, err := cmd.Write(raw); err != nil {
		return fmt.Errorf("imap APPEND write: %w", err)
	}
	if err := cmd.Close(); err != nil {
		return fmt.Errorf("imap APPEND close: %w", err)
	}
	if _, err := cmd.Wait(); err != nil {
		return fmt.Errorf("imap APPEND wait: %w", err)
	}
	return nil
}

func groupRefsByFolder(refs []provider.MsgRef) map[string]imap.UIDSet {
	m := make(map[string]imap.UIDSet)
	for _, r := range refs {
		set := m[r.Folder]
		set.AddNum(imap.UID(r.UID))
		m[r.Folder] = set
	}
	return m
}

func toIMAPFlags(flags []string) []imap.Flag {
	out := make([]imap.Flag, len(flags))
	for i, f := range flags {
		out[i] = imap.Flag(f)
	}
	return out
}

func formatCaps(caps imap.CapSet) string {
	names := make([]string, 0, len(caps))
	for c := range caps {
		names = append(names, string(c))
	}
	sort.Strings(names)
	return strings.Join(names, " ")
}
