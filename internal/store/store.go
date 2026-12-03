package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a requested record does not exist.
var ErrNotFound = errors.New("store: not found")

// Store wraps SQLite persistence and FTS5 search.
type Store struct {
	db *sql.DB
}

// Open opens (or creates) the SQLite database at path with WAL mode and runs migrations.
func Open(ctx context.Context, path string) (*Store, error) {
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("store: mkdir: %w", err)
		}
	}
	dsn := path
	if path != ":memory:" && !strings.Contains(path, "?") {
		dsn = path + "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}
	// SQLite handles concurrent readers best with limited write pool; keeping MaxOpenConns(1) avoids SQLITE_BUSY under heavy writes while remaining very fast.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000;`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: pragma: %w", err)
	}
	if path != ":memory:" {
		_, _ = db.ExecContext(ctx, `PRAGMA journal_mode = WAL; PRAGMA synchronous = NORMAL;`)
	}
	if err := runMigrations(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

// DB exposes the underlying *sql.DB for advanced queries/tests.
func (s *Store) DB() *sql.DB {
	return s.db
}

func nowStr() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// ---------------- Accounts ----------------

func (s *Store) UpsertAccount(ctx context.Context, a Account) error {
	now := nowStr()
	if a.CreatedAt == "" {
		a.CreatedAt = now
	}
	a.UpdatedAt = now
	if a.Kind == "" {
		a.Kind = "imap"
	}
	if a.AuthMethod == "" {
		a.AuthMethod = string(provider.AuthPassword)
	}
	if a.Status == "" {
		a.Status = "starting"
	}
	if a.IdleRefreshSec <= 0 {
		a.IdleRefreshSec = 540
	}
	if a.PollIntervalSec <= 0 {
		a.PollIntervalSec = 600
	}
	if a.PollFolders == nil {
		a.PollFolders = []string{}
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO accounts (
	id, email, display_name, kind, preset, auth_method,
	imap_host, imap_port, imap_tls, smtp_host, smtp_port, smtp_tls,
	username, secret_enc, save_sent_copy, allow_send, allow_delete,
	poll_folders_json, idle_refresh_sec, poll_interval_sec, insecure_skip_verify,
	enabled, status, last_error, last_sync_at, created_at, updated_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
	email=excluded.email,
	display_name=excluded.display_name,
	kind=excluded.kind,
	preset=excluded.preset,
	auth_method=excluded.auth_method,
	imap_host=excluded.imap_host,
	imap_port=excluded.imap_port,
	imap_tls=excluded.imap_tls,
	smtp_host=excluded.smtp_host,
	smtp_port=excluded.smtp_port,
	smtp_tls=excluded.smtp_tls,
	username=excluded.username,
	secret_enc=CASE WHEN excluded.secret_enc='' THEN accounts.secret_enc ELSE excluded.secret_enc END,
	save_sent_copy=excluded.save_sent_copy,
	allow_send=excluded.allow_send,
	allow_delete=excluded.allow_delete,
	poll_folders_json=excluded.poll_folders_json,
	idle_refresh_sec=excluded.idle_refresh_sec,
	poll_interval_sec=excluded.poll_interval_sec,
	insecure_skip_verify=excluded.insecure_skip_verify,
	enabled=excluded.enabled,
	updated_at=excluded.updated_at
`,
		a.ID, a.Email, a.DisplayName, a.Kind, a.Preset, a.AuthMethod,
		a.IMAPHost, a.IMAPPort, a.IMAPTLS, a.SMTPHost, a.SMTPPort, a.SMTPTLS,
		a.Username, a.SecretEnc, boolToInt(a.SaveSentCopy), boolToInt(a.AllowSend), boolToInt(a.AllowDelete),
		mustJSON(a.PollFolders), a.IdleRefreshSec, a.PollIntervalSec, boolToInt(a.InsecureSkipVerify),
		boolToInt(a.Enabled), a.Status, a.LastError, a.LastSyncAt, a.CreatedAt, a.UpdatedAt,
	)
	return err
}

func scanAccount(row interface{ Scan(...any) error }) (Account, error) {
	var a Account
	var saveSent, allowSend, allowDel, insecure, enabled int
	var pollJSON string
	err := row.Scan(
		&a.ID, &a.Email, &a.DisplayName, &a.Kind, &a.Preset, &a.AuthMethod,
		&a.IMAPHost, &a.IMAPPort, &a.IMAPTLS, &a.SMTPHost, &a.SMTPPort, &a.SMTPTLS,
		&a.Username, &a.SecretEnc, &saveSent, &allowSend, &allowDel,
		&pollJSON, &a.IdleRefreshSec, &a.PollIntervalSec, &insecure,
		&enabled, &a.Status, &a.LastError, &a.LastSyncAt, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		return Account{}, err
	}
	a.SaveSentCopy = saveSent != 0
	a.AllowSend = allowSend != 0
	a.AllowDelete = allowDel != 0
	a.InsecureSkipVerify = insecure != 0
	a.Enabled = enabled != 0
	a.HasSecret = a.SecretEnc != ""
	_ = json.Unmarshal([]byte(pollJSON), &a.PollFolders)
	if a.PollFolders == nil {
		a.PollFolders = []string{}
	}
	return a, nil
}

const accountSelectCols = `id, email, display_name, kind, preset, auth_method,
	imap_host, imap_port, imap_tls, smtp_host, smtp_port, smtp_tls,
	username, secret_enc, save_sent_copy, allow_send, allow_delete,
	poll_folders_json, idle_refresh_sec, poll_interval_sec, insecure_skip_verify,
	enabled, status, last_error, last_sync_at, created_at, updated_at`

func (s *Store) GetAccount(ctx context.Context, id string) (Account, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+accountSelectCols+` FROM accounts WHERE id = ?`, id)
	a, err := scanAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	return a, err
}

func (s *Store) ListAccounts(ctx context.Context) ([]Account, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+accountSelectCols+` FROM accounts ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Account, 0)
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	counts := map[string]int{}
	cRows, err := s.db.QueryContext(ctx, `SELECT account_id, COUNT(*) FROM messages GROUP BY account_id`)
	if err == nil {
		defer cRows.Close()
		for cRows.Next() {
			var id string
			var cnt int
			if cRows.Scan(&id, &cnt) == nil {
				counts[id] = cnt
			}
		}
	}
	serverCounts := map[string]int{}
	sRows, err := s.db.QueryContext(ctx, `SELECT account_id, COALESCE(SUM(num_messages), 0) FROM folders WHERE baselined=1 OR UPPER(name)='INBOX' GROUP BY account_id`)
	if err == nil {
		defer sRows.Close()
		for sRows.Next() {
			var id string
			var cnt int
			if sRows.Scan(&id, &cnt) == nil {
				serverCounts[id] = cnt
			}
		}
	}
	for i := range out {
		out[i].MessageCount = counts[out[i].ID]
		out[i].ServerMessages = serverCounts[out[i].ID]
	}
	return out, nil
}

func (s *Store) DeleteAccount(ctx context.Context, id string) error {
	// Also clean up FTS entries belonging to this account's messages.
	_, _ = s.db.ExecContext(ctx, `DELETE FROM messages_fts WHERE rowid IN (SELECT id FROM messages WHERE account_id = ?)`, id)
	res, err := s.db.ExecContext(ctx, `DELETE FROM accounts WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpdateAccountStatus(ctx context.Context, id, status, lastErr string, synced bool) error {
	now := nowStr()
	if synced {
		_, err := s.db.ExecContext(ctx, `UPDATE accounts SET status=?, last_error=?, last_sync_at=?, updated_at=? WHERE id=?`,
			status, lastErr, now, now, id)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE accounts SET status=?, last_error=?, updated_at=? WHERE id=?`,
		status, lastErr, now, id)
	return err
}

// ---------------- Folders ----------------

func (s *Store) UpsertFolder(ctx context.Context, f Folder) (Folder, error) {
	now := nowStr()
	if f.Attributes == nil {
		f.Attributes = []string{}
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO folders(account_id, name, delimiter, special_use, attributes_json, uidvalidity, last_uid, uidnext, num_messages, num_unseen, baselined, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(account_id, name) DO UPDATE SET
	delimiter=excluded.delimiter,
	special_use=CASE WHEN excluded.special_use='' THEN folders.special_use ELSE excluded.special_use END,
	attributes_json=excluded.attributes_json,
	updated_at=excluded.updated_at
`, f.AccountID, f.Name, f.Delimiter, f.SpecialUse, mustJSON(f.Attributes),
		f.UIDValidity, f.LastUID, f.UIDNext, f.NumMessages, f.NumUnseen, boolToInt(f.Baselined), now)
	if err != nil {
		return Folder{}, err
	}
	return s.GetFolderByName(ctx, f.AccountID, f.Name)
}

func scanFolder(row interface{ Scan(...any) error }) (Folder, error) {
	var f Folder
	var attrsJSON string
	var baselined int
	err := row.Scan(&f.ID, &f.AccountID, &f.Name, &f.Delimiter, &f.SpecialUse, &attrsJSON,
		&f.UIDValidity, &f.LastUID, &f.UIDNext, &f.NumMessages, &f.NumUnseen, &baselined, &f.UpdatedAt)
	if err != nil {
		return Folder{}, err
	}
	f.Baselined = baselined != 0
	_ = json.Unmarshal([]byte(attrsJSON), &f.Attributes)
	if f.Attributes == nil {
		f.Attributes = []string{}
	}
	return f, nil
}

func (s *Store) GetFolderByName(ctx context.Context, accountID, name string) (Folder, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, account_id, name, delimiter, special_use, attributes_json,
       uidvalidity, last_uid, uidnext, num_messages, num_unseen, baselined, updated_at
FROM folders WHERE account_id=? AND name=?`, accountID, name)
	f, err := scanFolder(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Folder{}, ErrNotFound
	}
	return f, err
}

func (s *Store) ListFolders(ctx context.Context, accountID string) ([]Folder, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, account_id, name, delimiter, special_use, attributes_json,
       uidvalidity, last_uid, uidnext, num_messages, num_unseen, baselined, updated_at
FROM folders WHERE account_id=? ORDER BY CASE WHEN UPPER(name)='INBOX' THEN 0 ELSE 1 END, name ASC`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Folder, 0)
	for rows.Next() {
		f, err := scanFolder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	counts := map[int64]int{}
	cRows, err := s.db.QueryContext(ctx, `SELECT folder_id, COUNT(*) FROM messages WHERE account_id=? GROUP BY folder_id`, accountID)
	if err == nil {
		defer cRows.Close()
		for cRows.Next() {
			var fid int64
			var cnt int
			if cRows.Scan(&fid, &cnt) == nil {
				counts[fid] = cnt
			}
		}
	}
	for i := range out {
		out[i].IndexedCount = counts[out[i].ID]
	}
	return out, nil
}

// ListFolderUIDs returns the set of already-indexed UIDs in a folder so historical rebaseline can skip them.
func (s *Store) ListFolderUIDs(ctx context.Context, folderID int64) (map[uint32]struct{}, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT uid FROM messages WHERE folder_id=?`, folderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[uint32]struct{})
	for rows.Next() {
		var u uint32
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out[u] = struct{}{}
	}
	return out, rows.Err()
}

func (s *Store) UpdateFolderSyncState(ctx context.Context, folderID int64, uidValidity, lastUID, uidNext, numMsgs, numUnseen uint32, baselined bool) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE folders SET uidvalidity=?, last_uid=?, uidnext=?, num_messages=?, num_unseen=?, baselined=?, updated_at=?
WHERE id=?`, uidValidity, lastUID, uidNext, numMsgs, numUnseen, boolToInt(baselined), nowStr(), folderID)
	return err
}

// ClearFolderMessages deletes all cached messages and FTS entries for a folder (used on UIDVALIDITY reset).
func (s *Store) ClearFolderMessages(ctx context.Context, folderID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM messages_fts WHERE rowid IN (SELECT id FROM messages WHERE folder_id = ?)`, folderID); err != nil {
		_ = tx.Rollback()
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE folder_id = ?`, folderID); err != nil {
		_ = tx.Rollback()
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE folders SET last_uid=0, baselined=0, updated_at=? WHERE id=?`, nowStr(), folderID); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// ---------------- Messages & FTS ----------------

// UpsertMessage inserts or updates a message and its FTS/attachments.
// Returns (messageRowID, insertedNew, error).
func (s *Store) UpsertMessage(ctx context.Context, accountID string, folderID int64, meta provider.MessageMeta) (int64, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	isUnread := true
	isFlagged := false
	for _, fl := range meta.Flags {
		if strings.EqualFold(fl, `\Seen`) {
			isUnread = false
		}
		if strings.EqualFold(fl, `\Flagged`) {
			isFlagged = true
		}
	}
	dateStr := meta.Date.UTC().Format(time.RFC3339)
	if meta.Date.IsZero() {
		dateStr = time.Now().UTC().Format(time.RFC3339)
	}
	if meta.To == nil {
		meta.To = []provider.Address{}
	}
	if meta.Cc == nil {
		meta.Cc = []provider.Address{}
	}
	if meta.Flags == nil {
		meta.Flags = []string{}
	}
	if meta.References == nil {
		meta.References = []string{}
	}

	var existingID int64
	err = tx.QueryRowContext(ctx, `
SELECT id FROM messages WHERE account_id=? AND folder_id=? AND uidvalidity=? AND uid=?`,
		accountID, folderID, meta.UIDValidity, meta.UID).Scan(&existingID)
	inserted := false
	var msgID int64

	if errors.Is(err, sql.ErrNoRows) {
		res, err := tx.ExecContext(ctx, `
INSERT INTO messages (
	account_id, folder_id, folder_name, uidvalidity, uid,
	message_id_hdr, in_reply_to, references_json,
	from_name, from_addr, to_json, cc_json,
	subject, date, snippet, flags_json, is_unread, is_flagged, has_att, size, created_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			accountID, folderID, meta.Folder, meta.UIDValidity, meta.UID,
			meta.MessageID, meta.InReplyTo, mustJSON(meta.References),
			meta.From.Name, meta.From.Address, mustJSON(meta.To), mustJSON(meta.Cc),
			meta.Subject, dateStr, meta.Snippet, mustJSON(meta.Flags),
			boolToInt(isUnread), boolToInt(isFlagged), boolToInt(meta.HasAttachments || len(meta.Attachments) > 0), meta.Size, nowStr(),
		)
		if err != nil {
			return 0, false, fmt.Errorf("store: insert message: %w", err)
		}
		msgID, err = res.LastInsertId()
		if err != nil {
			return 0, false, err
		}
		inserted = true
	} else if err != nil {
		return 0, false, err
	} else {
		msgID = existingID
		_, err = tx.ExecContext(ctx, `
UPDATE messages SET
	flags_json=?, is_unread=?, is_flagged=?,
	snippet=CASE WHEN ?='' THEN snippet ELSE ? END,
	has_att=CASE WHEN ?=1 THEN 1 ELSE has_att END
WHERE id=?`,
			mustJSON(meta.Flags), boolToInt(isUnread), boolToInt(isFlagged),
			meta.Snippet, meta.Snippet, boolToInt(meta.HasAttachments || len(meta.Attachments) > 0), msgID)
		if err != nil {
			return 0, false, err
		}
	}

	// Update FTS index (preserve existing body_text on metadata/flag-only updates)
	fromText := strings.TrimSpace(meta.From.Name + " " + meta.From.Address)
	var toParts []string
	for _, addr := range meta.To {
		toParts = append(toParts, strings.TrimSpace(addr.Name+" "+addr.Address))
	}
	toText := strings.Join(toParts, " ")
	bodyForFTS := meta.BodyText
	if bodyForFTS == "" {
		bodyForFTS = meta.Snippet
	}
	if !inserted && bodyForFTS == "" {
		_ = tx.QueryRowContext(ctx, `SELECT body_text FROM messages_fts WHERE rowid=?`, msgID).Scan(&bodyForFTS)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM messages_fts WHERE rowid=?`, msgID); err != nil {
		return 0, false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO messages_fts(rowid, subject, from_text, to_text, body_text) VALUES (?,?,?,?,?)`,
		msgID, meta.Subject, fromText, toText, bodyForFTS); err != nil {
		return 0, false, fmt.Errorf("store: fts insert: %w", err)
	}

	// Upsert attachments metadata
	for _, att := range meta.Attachments {
		_, err := tx.ExecContext(ctx, `
INSERT INTO attachments_meta(message_id, part_id, filename, content_type, size, content_id, is_inline)
VALUES (?,?,?,?,?,?,?)
ON CONFLICT(message_id, part_id) DO UPDATE SET
	filename=excluded.filename, content_type=excluded.content_type, size=excluded.size`,
			msgID, att.PartID, att.Filename, att.ContentType, att.Size, att.ContentID, boolToInt(att.Inline))
		if err != nil {
			return 0, false, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	tx = nil
	return msgID, inserted, nil
}

func scanMessage(row interface{ Scan(...any) error }) (Message, error) {
	var m Message
	var refJSON, toJSON, ccJSON, flagsJSON, dateStr string
	var unread, flagged, hasAtt int
	err := row.Scan(
		&m.ID, &m.AccountID, &m.FolderID, &m.FolderName, &m.UIDValidity, &m.UID,
		&m.MessageIDHdr, &m.InReplyTo, &refJSON,
		&m.From.Name, &m.From.Address, &toJSON, &ccJSON,
		&m.Subject, &dateStr, &m.Snippet, &flagsJSON,
		&unread, &flagged, &hasAtt, &m.Size, &m.CreatedAt,
	)
	if err != nil {
		return Message{}, err
	}
	m.ExternalID = FormatMessageID(m.ID)
	m.IsUnread = unread != 0
	m.IsFlagged = flagged != 0
	m.HasAttachments = hasAtt != 0
	if t, err := time.Parse(time.RFC3339, dateStr); err == nil {
		m.Date = t
	}
	_ = json.Unmarshal([]byte(refJSON), &m.References)
	_ = json.Unmarshal([]byte(toJSON), &m.To)
	_ = json.Unmarshal([]byte(ccJSON), &m.Cc)
	_ = json.Unmarshal([]byte(flagsJSON), &m.Flags)
	if m.To == nil {
		m.To = []provider.Address{}
	}
	if m.Flags == nil {
		m.Flags = []string{}
	}
	return m, nil
}

const msgSelectCols = `m.id, m.account_id, m.folder_id, m.folder_name, m.uidvalidity, m.uid,
	m.message_id_hdr, m.in_reply_to, m.references_json,
	m.from_name, m.from_addr, m.to_json, m.cc_json,
	m.subject, m.date, m.snippet, m.flags_json,
	m.is_unread, m.is_flagged, m.has_att, m.size, m.created_at`

func (s *Store) GetMessage(ctx context.Context, id int64) (Message, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+msgSelectCols+` FROM messages m WHERE m.id=?`, id)
	m, err := scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	atts, err := s.ListAttachments(ctx, id)
	if err == nil {
		m.Attachments = atts
	}
	return m, nil
}

func (s *Store) ListAttachments(ctx context.Context, messageID int64) ([]AttachmentRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, message_id, part_id, filename, content_type, size, content_id, is_inline
FROM attachments_meta WHERE message_id=? ORDER BY id ASC`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AttachmentRecord, 0)
	for rows.Next() {
		var a AttachmentRecord
		var inl int
		if err := rows.Scan(&a.ID, &a.MessageID, &a.PartID, &a.Filename, &a.ContentType, &a.Size, &a.ContentID, &inl); err != nil {
			return nil, err
		}
		a.ExternalID = FormatAttachmentID(a.ID)
		a.Inline = inl != 0
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetAttachmentByPart(ctx context.Context, messageID int64, partID string) (AttachmentRecord, error) {
	var a AttachmentRecord
	var inl int
	err := s.db.QueryRowContext(ctx, `
SELECT id, message_id, part_id, filename, content_type, size, content_id, is_inline
FROM attachments_meta WHERE message_id=? AND part_id=?`, messageID, partID).Scan(
		&a.ID, &a.MessageID, &a.PartID, &a.Filename, &a.ContentType, &a.Size, &a.ContentID, &inl)
	if errors.Is(err, sql.ErrNoRows) {
		return AttachmentRecord{}, ErrNotFound
	}
	if err != nil {
		return AttachmentRecord{}, err
	}
	a.ExternalID = FormatAttachmentID(a.ID)
	a.Inline = inl != 0
	return a, nil
}

// UpsertAttachments persists newly discovered attachment parts (e.g. after full FetchBody on servers
// whose BODYSTRUCTURE failed to parse) and marks the parent message has_att=1.
func (s *Store) UpsertAttachments(ctx context.Context, messageID int64, atts []provider.AttachmentMeta) error {
	if len(atts) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()
	for _, att := range atts {
		_, err := tx.ExecContext(ctx, `
INSERT INTO attachments_meta(message_id, part_id, filename, content_type, size, content_id, is_inline)
VALUES (?,?,?,?,?,?,?)
ON CONFLICT(message_id, part_id) DO UPDATE SET
	filename=excluded.filename, content_type=excluded.content_type, size=excluded.size`,
			messageID, att.PartID, att.Filename, att.ContentType, att.Size, att.ContentID, boolToInt(att.Inline))
		if err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE messages SET has_att=1 WHERE id=?`, messageID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	tx = nil
	return nil
}

func (s *Store) UpdateMessageFlags(ctx context.Context, id int64, flags []string) error {
	isUnread := true
	isFlagged := false
	for _, fl := range flags {
		if strings.EqualFold(fl, `\Seen`) {
			isUnread = false
		}
		if strings.EqualFold(fl, `\Flagged`) {
			isFlagged = true
		}
	}
	_, err := s.db.ExecContext(ctx, `UPDATE messages SET flags_json=?, is_unread=?, is_flagged=? WHERE id=?`,
		mustJSON(flags), boolToInt(isUnread), boolToInt(isFlagged), id)
	return err
}

func (s *Store) DeleteMessageLocal(ctx context.Context, id int64) error {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM messages_fts WHERE rowid=?`, id)
	_, err := s.db.ExecContext(ctx, `DELETE FROM messages WHERE id=?`, id)
	return err
}

// SearchMessages queries local SQLite metadata + FTS5 trigram index.
// Queries shorter than 3 runes automatically fall back to LIKE on subject/from/snippet
// because SQLite FTS5 trigram requires at least 3 characters.
func (s *Store) SearchMessages(ctx context.Context, f MessageSearchFilter) ([]Message, int64, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	var joins []string
	var where []string
	var args []any

	q := strings.TrimSpace(f.Query)
	if q != "" {
		if utf8.RuneCountInString(q) < 3 {
			like := "%" + escapeLike(q) + "%"
			where = append(where, `(m.subject LIKE ? ESCAPE '\' OR m.from_name LIKE ? ESCAPE '\' OR m.from_addr LIKE ? ESCAPE '\' OR m.snippet LIKE ? ESCAPE '\')`)
			args = append(args, like, like, like, like)
		} else {
			joins = append(joins, `JOIN messages_fts fts ON fts.rowid = m.id`)
			// Quote the phrase safely for FTS5 trigram
			ftsQuery := `"` + strings.ReplaceAll(q, `"`, `""`) + `"`
			where = append(where, `messages_fts MATCH ?`)
			args = append(args, ftsQuery)
		}
	}

	if len(f.AccountIDs) > 0 {
		ph := make([]string, len(f.AccountIDs))
		for i, id := range f.AccountIDs {
			ph[i] = "?"
			args = append(args, id)
		}
		where = append(where, `m.account_id IN (`+strings.Join(ph, ",")+`)`)
	}
	if f.Folder != "" {
		where = append(where, `LOWER(m.folder_name) = LOWER(?)`)
		args = append(args, f.Folder)
	}
	if f.From != "" {
		like := "%" + escapeLike(f.From) + "%"
		where = append(where, `(m.from_addr LIKE ? ESCAPE '\' OR m.from_name LIKE ? ESCAPE '\')`)
		args = append(args, like, like)
	}
	if f.To != "" {
		like := "%" + escapeLike(f.To) + "%"
		where = append(where, `m.to_json LIKE ? ESCAPE '\'`)
		args = append(args, like)
	}
	if f.Since != nil {
		where = append(where, `m.date >= ?`)
		args = append(args, f.Since.UTC().Format(time.RFC3339))
	}
	if f.Until != nil {
		where = append(where, `m.date <= ?`)
		args = append(args, f.Until.UTC().Format(time.RFC3339))
	}
	if f.UnreadOnly {
		where = append(where, `m.is_unread = 1`)
	}
	if f.HasAttachment != nil {
		where = append(where, `m.has_att = ?`)
		args = append(args, boolToInt(*f.HasAttachment))
	}
	if f.CursorID > 0 {
		where = append(where, `m.id < ?`)
		args = append(args, f.CursorID)
	}

	query := `SELECT ` + msgSelectCols + ` FROM messages m ` + strings.Join(joins, " ")
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	query += ` ORDER BY m.date DESC, m.id DESC LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: search messages: %w", err)
	}
	defer rows.Close()

	out := make([]Message, 0, limit)
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	var nextCursor int64
	if len(out) > limit {
		out = out[:limit]
		nextCursor = out[len(out)-1].ID
	}
	return out, nextCursor, nil
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// CleanupOldData removes FTS bodies older than indexDays and events/deliveries older than retentionDays.
func (s *Store) CleanupOldData(ctx context.Context, indexDays, retentionDays int) error {
	if indexDays > 0 {
		cutoff := time.Now().UTC().AddDate(0, 0, -indexDays).Format(time.RFC3339)
		if _, err := s.db.ExecContext(ctx, `
UPDATE messages_fts SET body_text = '' WHERE rowid IN (SELECT id FROM messages WHERE date < ?)`, cutoff); err != nil {
			return err
		}
	}
	if retentionDays > 0 {
		cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays).Format(time.RFC3339)
		if _, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE occurred_at < ?`, cutoff); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM deliveries WHERE created_at < ? AND status IN ('delivered','dead','failed')`, cutoff); err != nil {
			return err
		}
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE expires_at < ?`, time.Now().UTC().Format(time.RFC3339))
	return nil
}

// DBStats reports SQLite database size, reclaimable free bytes, and key table counts.
func (s *Store) DBStats(ctx context.Context) (DBStats, error) {
	var st DBStats
	var pageCount, pageSize, freeList int64
	_ = s.db.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&pageCount)
	_ = s.db.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&pageSize)
	_ = s.db.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&freeList)
	st.DBBytes = pageCount * pageSize
	st.FreeBytes = freeList * pageSize
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages`).Scan(&st.MessagesCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events`).Scan(&st.EventsCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM deliveries`).Scan(&st.DeliveriesCount)
	return st, nil
}

// Vacuum checkpoints WAL and compacts the SQLite file to reclaim freed pages.
func (s *Store) Vacuum(ctx context.Context) error {
	_, _ = s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	_, err := s.db.ExecContext(ctx, `VACUUM`)
	return err
}

// ---------------- Events ----------------

// InsertEvent persists an event with dedupe_key uniqueness.
// Returns (seq, createdNew, error). If dedupe_key already exists, returns (existingSeq, false, nil).
func (s *Store) InsertEvent(ctx context.Context, ev EventRecord) (int64, bool, error) {
	if ev.OccurredAt == "" {
		ev.OccurredAt = time.Now().UTC().Format(time.RFC3339)
	}
	res, err := s.db.ExecContext(ctx, `
INSERT OR IGNORE INTO events(event_id, dedupe_key, type, account_id, message_id, payload_json, occurred_at)
VALUES (?,?,?,?,?,?,?)`,
		ev.EventID, ev.DedupeKey, ev.Type, ev.AccountID, ev.MessageID, ev.PayloadJSON, ev.OccurredAt)
	if err != nil {
		return 0, false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		var seq int64
		_ = s.db.QueryRowContext(ctx, `SELECT seq FROM events WHERE dedupe_key=?`, ev.DedupeKey).Scan(&seq)
		return seq, false, nil
	}
	seq, err := res.LastInsertId()
	return seq, true, err
}

func (s *Store) ListEventsSince(ctx context.Context, afterSeq int64, accountIDs []string, limit int) ([]EventRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var where []string
	var args []any
	where = append(where, `seq > ?`)
	args = append(args, afterSeq)
	if len(accountIDs) > 0 {
		ph := make([]string, len(accountIDs))
		for i, id := range accountIDs {
			ph[i] = "?"
			args = append(args, id)
		}
		where = append(where, `account_id IN (`+strings.Join(ph, ",")+`)`)
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, `
SELECT seq, event_id, dedupe_key, type, account_id, message_id, payload_json, occurred_at
FROM events WHERE `+strings.Join(where, " AND ")+` ORDER BY seq ASC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EventRecord, 0)
	for rows.Next() {
		var e EventRecord
		if err := rows.Scan(&e.Seq, &e.EventID, &e.DedupeKey, &e.Type, &e.AccountID, &e.MessageID, &e.PayloadJSON, &e.OccurredAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) ListRecentEvents(ctx context.Context, accountID, evType string, limit int) ([]EventRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var where []string
	var args []any
	if accountID != "" {
		where = append(where, `account_id=?`)
		args = append(args, accountID)
	}
	if evType != "" {
		where = append(where, `type=?`)
		args = append(args, evType)
	}
	q := `SELECT seq, event_id, dedupe_key, type, account_id, message_id, payload_json, occurred_at FROM events`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY seq DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EventRecord, 0)
	for rows.Next() {
		var e EventRecord
		if err := rows.Scan(&e.Seq, &e.EventID, &e.DedupeKey, &e.Type, &e.AccountID, &e.MessageID, &e.PayloadJSON, &e.OccurredAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) LatestEventSeq(ctx context.Context) (int64, error) {
	var seq int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&seq)
	return seq, err
}

// ---------------- Webhook Targets ----------------

func (s *Store) UpsertWebhookTarget(ctx context.Context, t WebhookTarget) error {
	now := nowStr()
	if t.CreatedAt == "" {
		t.CreatedAt = now
	}
	t.UpdatedAt = now
	if t.Kind == "" {
		t.Kind = "generic"
	}
	if t.ConfigJSON == "" {
		t.ConfigJSON = "{}"
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO webhook_targets(id, name, kind, url, secret_enc, config_json, enabled, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
	name=excluded.name,
	kind=excluded.kind,
	url=excluded.url,
	secret_enc=CASE WHEN excluded.secret_enc='' THEN webhook_targets.secret_enc ELSE excluded.secret_enc END,
	config_json=excluded.config_json,
	enabled=excluded.enabled,
	updated_at=excluded.updated_at`,
		t.ID, t.Name, t.Kind, t.URL, t.SecretEnc, t.ConfigJSON, boolToInt(t.Enabled), t.CreatedAt, t.UpdatedAt)
	return err
}

func (s *Store) GetWebhookTarget(ctx context.Context, id string) (WebhookTarget, error) {
	var t WebhookTarget
	var enabled int
	err := s.db.QueryRowContext(ctx, `
SELECT id, name, kind, url, secret_enc, config_json, enabled, created_at, updated_at
FROM webhook_targets WHERE id=?`, id).Scan(
		&t.ID, &t.Name, &t.Kind, &t.URL, &t.SecretEnc, &t.ConfigJSON, &enabled, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return WebhookTarget{}, ErrNotFound
	}
	if err != nil {
		return WebhookTarget{}, err
	}
	t.Enabled = enabled != 0
	t.HasSecret = t.SecretEnc != ""
	return t, nil
}

func (s *Store) ListWebhookTargets(ctx context.Context) ([]WebhookTarget, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, kind, url, secret_enc, config_json, enabled, created_at, updated_at
FROM webhook_targets ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WebhookTarget, 0)
	for rows.Next() {
		var t WebhookTarget
		var enabled int
		if err := rows.Scan(&t.ID, &t.Name, &t.Kind, &t.URL, &t.SecretEnc, &t.ConfigJSON, &enabled, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		t.Enabled = enabled != 0
		t.HasSecret = t.SecretEnc != ""
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) DeleteWebhookTarget(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM webhook_targets WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------- Rules ----------------

func (s *Store) UpsertRule(ctx context.Context, r RuleRecord) error {
	now := nowStr()
	if r.CreatedAt == "" {
		r.CreatedAt = now
	}
	r.UpdatedAt = now
	if r.MatchJSON == "" {
		r.MatchJSON = "{}"
	}
	if r.ActionsJSON == "" {
		r.ActionsJSON = "{}"
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO rules(id, name, priority, enabled, match_json, actions_json, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
	name=excluded.name,
	priority=excluded.priority,
	enabled=excluded.enabled,
	match_json=excluded.match_json,
	actions_json=excluded.actions_json,
	updated_at=excluded.updated_at`,
		r.ID, r.Name, r.Priority, boolToInt(r.Enabled), r.MatchJSON, r.ActionsJSON, r.CreatedAt, r.UpdatedAt)
	return err
}

func (s *Store) ReplaceRules(ctx context.Context, list []RuleRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM rules`); err != nil {
		_ = tx.Rollback()
		return err
	}
	now := nowStr()
	for i, r := range list {
		if r.CreatedAt == "" {
			r.CreatedAt = now
		}
		if r.Priority == 0 {
			r.Priority = (i + 1) * 10
		}
		if r.MatchJSON == "" {
			r.MatchJSON = "{}"
		}
		if r.ActionsJSON == "" {
			r.ActionsJSON = "{}"
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO rules(id, name, priority, enabled, match_json, actions_json, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?)`,
			r.ID, r.Name, r.Priority, boolToInt(r.Enabled), r.MatchJSON, r.ActionsJSON, r.CreatedAt, now); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListRules(ctx context.Context) ([]RuleRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, priority, enabled, match_json, actions_json, created_at, updated_at
FROM rules ORDER BY priority ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RuleRecord, 0)
	for rows.Next() {
		var r RuleRecord
		var enabled int
		if err := rows.Scan(&r.ID, &r.Name, &r.Priority, &enabled, &r.MatchJSON, &r.ActionsJSON, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Enabled = enabled != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) DeleteRule(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM rules WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------- Tokens ----------------

func (s *Store) CreateToken(ctx context.Context, t TokenRecord) error {
	now := nowStr()
	if t.CreatedAt == "" {
		t.CreatedAt = now
	}
	t.UpdatedAt = now
	if t.Accounts == nil {
		t.Accounts = []string{"*"}
	}
	if t.Tools == nil {
		t.Tools = []string{"read"}
	}
	if t.RecipientAllowlist == nil {
		t.RecipientAllowlist = []string{}
	}
	if t.SendRatePerHour <= 0 {
		t.SendRatePerHour = 20
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO tokens(id, name, token_prefix, token_hash, accounts_json, tools_json, webhook_target_id, send_rate_per_hour, recipient_allowlist_json, enabled, last_used_at, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.ID, t.Name, t.TokenPrefix, t.TokenHash, mustJSON(t.Accounts), mustJSON(t.Tools),
		t.WebhookTargetID, t.SendRatePerHour, mustJSON(t.RecipientAllowlist), boolToInt(t.Enabled), t.LastUsedAt, t.CreatedAt, t.UpdatedAt)
	return err
}

func (s *Store) UpdateToken(ctx context.Context, t TokenRecord) error {
	t.UpdatedAt = nowStr()
	if t.Accounts == nil {
		t.Accounts = []string{}
	}
	if t.Tools == nil {
		t.Tools = []string{}
	}
	if t.RecipientAllowlist == nil {
		t.RecipientAllowlist = []string{}
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE tokens SET name=?, accounts_json=?, tools_json=?, webhook_target_id=?, send_rate_per_hour=?, recipient_allowlist_json=?, enabled=?, updated_at=?
WHERE id=?`,
		t.Name, mustJSON(t.Accounts), mustJSON(t.Tools), t.WebhookTargetID, t.SendRatePerHour,
		mustJSON(t.RecipientAllowlist), boolToInt(t.Enabled), t.UpdatedAt, t.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func scanToken(row interface{ Scan(...any) error }) (TokenRecord, error) {
	var t TokenRecord
	var accJSON, toolsJSON, allowJSON string
	var enabled int
	err := row.Scan(
		&t.ID, &t.Name, &t.TokenPrefix, &t.TokenHash, &accJSON, &toolsJSON,
		&t.WebhookTargetID, &t.SendRatePerHour, &allowJSON, &enabled, &t.LastUsedAt, &t.CreatedAt, &t.UpdatedAt,
	)
	if err != nil {
		return TokenRecord{}, err
	}
	t.Enabled = enabled != 0
	_ = json.Unmarshal([]byte(accJSON), &t.Accounts)
	_ = json.Unmarshal([]byte(toolsJSON), &t.Tools)
	_ = json.Unmarshal([]byte(allowJSON), &t.RecipientAllowlist)
	if t.Accounts == nil {
		t.Accounts = []string{}
	}
	if t.Tools == nil {
		t.Tools = []string{}
	}
	if t.RecipientAllowlist == nil {
		t.RecipientAllowlist = []string{}
	}
	return t, nil
}

const tokenSelectCols = `id, name, token_prefix, token_hash, accounts_json, tools_json, webhook_target_id, send_rate_per_hour, recipient_allowlist_json, enabled, last_used_at, created_at, updated_at`

func (s *Store) GetTokenByHash(ctx context.Context, hash string) (TokenRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+tokenSelectCols+` FROM tokens WHERE token_hash=?`, hash)
	t, err := scanToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenRecord{}, ErrNotFound
	}
	return t, err
}

func (s *Store) GetToken(ctx context.Context, id string) (TokenRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+tokenSelectCols+` FROM tokens WHERE id=?`, id)
	t, err := scanToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenRecord{}, ErrNotFound
	}
	return t, err
}

func (s *Store) ListTokens(ctx context.Context) ([]TokenRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+tokenSelectCols+` FROM tokens ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TokenRecord, 0)
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) DeleteToken(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM tokens WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) TouchTokenUsed(ctx context.Context, id string) {
	_, _ = s.db.ExecContext(ctx, `UPDATE tokens SET last_used_at=? WHERE id=?`, nowStr(), id)
}

// ---------------- Deliveries ----------------

func (s *Store) EnqueueDelivery(ctx context.Context, d DeliveryRecord) (int64, bool, error) {
	now := nowStr()
	if d.NextAttemptAt == "" {
		d.NextAttemptAt = now
	}
	if d.Status == "" {
		d.Status = "pending"
	}
	res, err := s.db.ExecContext(ctx, `
INSERT OR IGNORE INTO deliveries(event_seq, event_id, target_id, status, attempts, next_attempt_at, last_status_code, last_error, response_snippet, payload_json, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		d.EventSeq, d.EventID, d.TargetID, d.Status, d.Attempts, d.NextAttemptAt,
		d.LastStatusCode, d.LastError, d.ResponseSnippet, d.PayloadJSON, now, now)
	if err != nil {
		return 0, false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return 0, false, nil
	}
	id, err := res.LastInsertId()
	return id, true, err
}

func (s *Store) ListDueDeliveries(ctx context.Context, now time.Time, limit int) ([]DeliveryRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, event_seq, event_id, target_id, status, attempts, next_attempt_at, last_status_code, last_error, response_snippet, payload_json, created_at, updated_at
FROM deliveries WHERE status='pending' AND next_attempt_at <= ? ORDER BY next_attempt_at ASC, id ASC LIMIT ?`,
		now.UTC().Format(time.RFC3339Nano), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DeliveryRecord, 0)
	for rows.Next() {
		var d DeliveryRecord
		if err := rows.Scan(&d.ID, &d.EventSeq, &d.EventID, &d.TargetID, &d.Status, &d.Attempts,
			&d.NextAttemptAt, &d.LastStatusCode, &d.LastError, &d.ResponseSnippet, &d.PayloadJSON, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) UpdateDelivery(ctx context.Context, d DeliveryRecord) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE deliveries SET status=?, attempts=?, next_attempt_at=?, last_status_code=?, last_error=?, response_snippet=?, updated_at=?
WHERE id=?`, d.Status, d.Attempts, d.NextAttemptAt, d.LastStatusCode, d.LastError, d.ResponseSnippet, nowStr(), d.ID)
	return err
}

func (s *Store) GetDelivery(ctx context.Context, id int64) (DeliveryRecord, error) {
	var d DeliveryRecord
	err := s.db.QueryRowContext(ctx, `
SELECT id, event_seq, event_id, target_id, status, attempts, next_attempt_at, last_status_code, last_error, response_snippet, payload_json, created_at, updated_at
FROM deliveries WHERE id=?`, id).Scan(&d.ID, &d.EventSeq, &d.EventID, &d.TargetID, &d.Status, &d.Attempts,
		&d.NextAttemptAt, &d.LastStatusCode, &d.LastError, &d.ResponseSnippet, &d.PayloadJSON, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return DeliveryRecord{}, ErrNotFound
	}
	return d, err
}

func (s *Store) ListDeliveries(ctx context.Context, status, targetID string, limit int) ([]DeliveryRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	var where []string
	var args []any
	if status != "" {
		where = append(where, `status=?`)
		args = append(args, status)
	}
	if targetID != "" {
		where = append(where, `target_id=?`)
		args = append(args, targetID)
	}
	q := `SELECT id, event_seq, event_id, target_id, status, attempts, next_attempt_at, last_status_code, last_error, response_snippet, payload_json, created_at, updated_at FROM deliveries`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DeliveryRecord, 0)
	for rows.Next() {
		var d DeliveryRecord
		if err := rows.Scan(&d.ID, &d.EventSeq, &d.EventID, &d.TargetID, &d.Status, &d.Attempts,
			&d.NextAttemptAt, &d.LastStatusCode, &d.LastError, &d.ResponseSnippet, &d.PayloadJSON, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) ResetDeliveryForRetry(ctx context.Context, id int64) error {
	now := nowStr()
	res, err := s.db.ExecContext(ctx, `UPDATE deliveries SET status='pending', next_attempt_at=?, updated_at=? WHERE id=?`, now, now, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------------- Audit Log ----------------

func (s *Store) InsertAudit(ctx context.Context, a AuditRecord) error {
	if a.CreatedAt == "" {
		a.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO audit_log(token_id, token_name, tool, account_id, args_summary, result_status, error_code, created_at)
VALUES (?,?,?,?,?,?,?,?)`,
		a.TokenID, a.TokenName, a.Tool, a.AccountID, a.ArgsSummary, a.ResultStatus, a.ErrorCode, a.CreatedAt)
	return err
}

func (s *Store) ListAuditLogs(ctx context.Context, tokenID, tool string, limit int) ([]AuditRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	var where []string
	var args []any
	if tokenID != "" {
		where = append(where, `token_id=?`)
		args = append(args, tokenID)
	}
	if tool != "" {
		where = append(where, `tool=?`)
		args = append(args, tool)
	}
	q := `SELECT id, token_id, token_name, tool, account_id, args_summary, result_status, error_code, created_at FROM audit_log`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AuditRecord, 0)
	for rows.Next() {
		var a AuditRecord
		if err := rows.Scan(&a.ID, &a.TokenID, &a.TokenName, &a.Tool, &a.AccountID, &a.ArgsSummary, &a.ResultStatus, &a.ErrorCode, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---------------- Admin Sessions & Settings ----------------

func (s *Store) CreateAdminSession(ctx context.Context, sess AdminSession) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO admin_sessions(id, csrf_token, expires_at, created_at) VALUES (?,?,?,?)`,
		sess.ID, sess.CSRFToken, sess.ExpiresAt.UTC().Format(time.RFC3339), sess.CreatedAt.UTC().Format(time.RFC3339))
	return err
}

func (s *Store) GetAdminSession(ctx context.Context, id string) (AdminSession, error) {
	var sess AdminSession
	var exp, cr string
	err := s.db.QueryRowContext(ctx, `SELECT id, csrf_token, expires_at, created_at FROM admin_sessions WHERE id=?`, id).
		Scan(&sess.ID, &sess.CSRFToken, &exp, &cr)
	if errors.Is(err, sql.ErrNoRows) {
		return AdminSession{}, ErrNotFound
	}
	if err != nil {
		return AdminSession{}, err
	}
	sess.ExpiresAt, _ = time.Parse(time.RFC3339, exp)
	sess.CreatedAt, _ = time.Parse(time.RFC3339, cr)
	if time.Now().UTC().After(sess.ExpiresAt) {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE id=?`, id)
		return AdminSession{}, ErrNotFound
	}
	return sess, nil
}

func (s *Store) DeleteAdminSession(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE id=?`, id)
	return err
}

func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return v, err
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO settings(key, value, updated_at) VALUES (?,?,?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
		key, value, nowStr())
	return err
}

func (s *Store) AllSettings(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// ---------------- Overview Stats ----------------

// Stats24h holds 24-hour overview counters for the Admin dashboard.
type Stats24h struct {
	Events24h            int `json:"events_24h"`
	DeliveriesDelivered  int `json:"deliveries_delivered_24h"`
	DeliveriesFailedDead int `json:"deliveries_failed_24h"`
	DeliveriesPending    int `json:"deliveries_pending"`
	TotalMessages        int `json:"total_messages"`
}

func (s *Store) Stats24h(ctx context.Context) (Stats24h, error) {
	since := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
	var st Stats24h
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE occurred_at >= ?`, since).Scan(&st.Events24h)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM deliveries WHERE created_at >= ? AND status='delivered'`, since).Scan(&st.DeliveriesDelivered)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM deliveries WHERE created_at >= ? AND status IN ('failed','dead')`, since).Scan(&st.DeliveriesFailedDead)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM deliveries WHERE status='pending'`).Scan(&st.DeliveriesPending)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages`).Scan(&st.TotalMessages)
	return st, nil
}
