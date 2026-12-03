package attach

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	DefaultTTL        = 10 * time.Minute
	MaxInlineBytes    = 1 * 1024 * 1024 // 1 MiB
	MaxTextBytes      = 512 * 1024      // 512 KiB
)

var (
	ErrInvalidToken = errors.New("attach: invalid or tampered token")
	ErrExpiredToken = errors.New("attach: token expired")
)

// TokenPayload is encoded and HMAC-signed inside temporary attachment download URLs.
type TokenPayload struct {
	MsgID   int64  `json:"m"`
	PartID  string `json:"p"`
	TokenID string `json:"t"`
	Exp     int64  `json:"e"`
}

// Signer creates and verifies HMAC-SHA256 signed temporary attachment tokens.
type Signer struct {
	key   []byte
	nowFn func() time.Time
}

// NewSigner creates a Signer using a 32-byte signing key.
func NewSigner(key []byte) *Signer {
	cp := make([]byte, len(key))
	copy(cp, key)
	return &Signer{key: cp, nowFn: time.Now}
}

// Sign creates a URL-safe token: base64url(json_payload) + "." + base64url(hmac).
func (s *Signer) Sign(msgID int64, partID, tokenID string, ttl time.Duration) (string, time.Time, error) {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	exp := s.nowFn().UTC().Add(ttl)
	p := TokenPayload{
		MsgID:   msgID,
		PartID:  partID,
		TokenID: tokenID,
		Exp:     exp.Unix(),
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", time.Time{}, err
	}
	body := base64.RawURLEncoding.EncodeToString(raw)
	sig := s.computeMAC(body)
	return body + "." + base64.RawURLEncoding.EncodeToString(sig), exp, nil
}

// Verify checks signature and expiration, returning the decoded TokenPayload.
func (s *Signer) Verify(tok string) (TokenPayload, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 2 {
		return TokenPayload{}, ErrInvalidToken
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return TokenPayload{}, ErrInvalidToken
	}
	expected := s.computeMAC(parts[0])
	if !hmac.Equal(sig, expected) {
		return TokenPayload{}, ErrInvalidToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return TokenPayload{}, ErrInvalidToken
	}
	var p TokenPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return TokenPayload{}, ErrInvalidToken
	}
	if s.nowFn().UTC().Unix() > p.Exp {
		return TokenPayload{}, ErrExpiredToken
	}
	return p, nil
}

func (s *Signer) computeMAC(body string) []byte {
	mac := hmac.New(sha256.New, s.key)
	_, _ = mac.Write([]byte("mailmcp-att-v1:" + body))
	return mac.Sum(nil)
}

// DiskCache is a bounded disk LRU cache for fetched attachment files.
type DiskCache struct {
	dir      string
	maxBytes int64
	mu       sync.Mutex
}

// NewDiskCache initializes a disk LRU cache in dir bounded by maxBytes.
func NewDiskCache(dir string, maxBytes int64) (*DiskCache, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		maxBytes = 500 * 1024 * 1024
	}
	return &DiskCache{dir: dir, maxBytes: maxBytes}, nil
}

func (c *DiskCache) keyPath(msgID int64, partID string) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%d:%s", msgID, partID)))
	return filepath.Join(c.dir, fmt.Sprintf("%x.bin", h[:16]))
}

// Open returns a cached file if present and updates its access timestamp.
func (c *DiskCache) Open(msgID int64, partID string) (*os.File, bool) {
	p := c.keyPath(msgID, partID)
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	now := time.Now()
	_ = os.Chtimes(p, now, now)
	return f, true
}

// TeeAndStore streams src to dst while simultaneously caching it to disk, then evicts old entries if over maxBytes.
// Uses unique temp files to avoid concurrent download races and skips disk caching if a single file exceeds maxBytes.
func (c *DiskCache) TeeAndStore(msgID int64, partID string, src io.Reader, dst io.Writer) (int64, error) {
	p := c.keyPath(msgID, partID)
	f, err := os.CreateTemp(c.dir, "att-*.tmp")
	if err != nil {
		// Fall back to direct streaming without cache
		return io.Copy(dst, src)
	}
	tmp := f.Name()
	_ = f.Chmod(0o600)

	cacheLimit := c.maxBytes
	if cacheLimit > 100*1024*1024 {
		cacheLimit = 100 * 1024 * 1024
	}
	lim := &cappedWriter{w: f, max: cacheLimit}
	n, copyErr := io.Copy(io.MultiWriter(dst, lim), src)
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || lim.exceeded {
		_ = os.Remove(tmp)
		if copyErr != nil {
			return n, copyErr
		}
		if closeErr != nil {
			return n, closeErr
		}
		return n, nil
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
	} else {
		go c.evictIfNeeded()
	}
	return n, nil
}

type cappedWriter struct {
	w        io.Writer
	written  int64
	max      int64
	exceeded bool
}

func (cw *cappedWriter) Write(p []byte) (int, error) {
	if cw.exceeded {
		return len(p), nil
	}
	if cw.max > 0 && cw.written+int64(len(p)) > cw.max {
		cw.exceeded = true
		return len(p), nil
	}
	n, err := cw.w.Write(p)
	cw.written += int64(n)
	return n, err
}

// Put writes a byte slice into cache atomically using a unique temp file.
func (c *DiskCache) Put(msgID int64, partID string, data []byte) error {
	if c.maxBytes > 0 && int64(len(data)) > c.maxBytes {
		return nil
	}
	p := c.keyPath(msgID, partID)
	f, err := os.CreateTemp(c.dir, "att-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_ = f.Chmod(0o600)
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp)
		if werr != nil {
			return werr
		}
		return cerr
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	c.evictIfNeeded()
	return nil
}

func (c *DiskCache) evictIfNeeded() {
	c.mu.Lock()
	defer c.mu.Unlock()

	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	type fileInfo struct {
		path    string
		size    int64
		modTime time.Time
	}
	var files []fileInfo
	var total int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".bin") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, fileInfo{
			path:    filepath.Join(c.dir, e.Name()),
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		total += info.Size()
	}
	if total <= c.maxBytes {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime.Before(files[j].modTime)
	})
	for _, f := range files {
		if total <= c.maxBytes {
			break
		}
		if err := os.Remove(f.path); err == nil {
			total -= f.size
		}
	}
}

// IsTextConvertible reports whether an attachment content-type/filename supports mode="text".
func IsTextConvertible(contentType, filename string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	if strings.HasPrefix(ct, "text/") || ct == "message/rfc822" || ct == "application/json" || ct == "application/xml" {
		return true
	}
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".txt", ".csv", ".html", ".htm", ".eml", ".md", ".log", ".json", ".xml", ".yaml", ".yml":
		return true
	}
	return false
}
