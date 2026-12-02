package mailparse

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"net/mail"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
	"github.com/emersion/go-message"
	"github.com/emersion/go-message/charset"
	"github.com/k3a/html2text"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/transform"
)

const (
	DefaultSnippetRunes = 500
	DefaultFTSMaxBytes  = 16 * 1024
)

func init() {
	registerCharsets()
}

func registerCharsets() {
	charsets := map[string]encoding.Encoding{
		"gbk":          simplifiedchinese.GBK,
		"gb2312":       simplifiedchinese.GB18030,
		"gb18030":      simplifiedchinese.GB18030,
		"gb_2312":      simplifiedchinese.GB18030,
		"gb_2312-80":   simplifiedchinese.GB18030,
		"hz-gb-2312":   simplifiedchinese.HZGB2312,
		"big5":         traditionalchinese.Big5,
		"big5-hkscs":   traditionalchinese.Big5,
		"shift_jis":    japanese.ShiftJIS,
		"shift-jis":    japanese.ShiftJIS,
		"sjis":         japanese.ShiftJIS,
		"euc-jp":       japanese.EUCJP,
		"iso-2022-jp":  japanese.ISO2022JP,
		"euc-kr":       korean.EUCKR,
		"ks_c_5601":    korean.EUCKR,
		"windows-1252": charmap.Windows1252,
		"iso-8859-1":   charmap.ISO8859_1,
		"latin1":       charmap.ISO8859_1,
	}
	for name, enc := range charsets {
		charset.RegisterEncoding(name, enc)
	}
}

// WordDecoder returns a mime.WordDecoder supporting UTF-8, GBK, GB18030, Big5, and common charsets.
func WordDecoder() *mime.WordDecoder {
	return &mime.WordDecoder{
		CharsetReader: charset.Reader,
	}
}

// DecodeHeader decodes RFC 2047 encoded words in an email header value.
func DecodeHeader(s string) string {
	if s == "" || !strings.Contains(s, "=?") {
		return s
	}
	dec, err := WordDecoder().DecodeHeader(s)
	if err != nil {
		return s
	}
	return dec
}

// DecodeCharset converts bytes from a named charset to UTF-8.
func DecodeCharset(cs string, data []byte) string {
	cs = strings.ToLower(strings.TrimSpace(cs))
	if cs == "" || cs == "utf-8" || cs == "utf8" || cs == "us-ascii" || cs == "ascii" {
		return string(data)
	}
	r, err := charset.Reader(cs, bytes.NewReader(data))
	if err != nil {
		// Try GB18030 fallback if data is not valid UTF-8
		if !utf8.Valid(data) {
			if out, _, err2 := transform.Bytes(simplifiedchinese.GB18030.NewDecoder(), data); err2 == nil {
				return string(out)
			}
		}
		return string(data)
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return string(data)
	}
	return string(b)
}

// HTMLToText converts HTML content to readable plain text.
func HTMLToText(htmlStr string) string {
	if strings.TrimSpace(htmlStr) == "" {
		return ""
	}
	return strings.TrimSpace(html2text.HTML2Text(htmlStr))
}

// MakeSnippet compacts whitespace and truncates text to at most maxRunes runes.
func MakeSnippet(text string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = DefaultSnippetRunes
	}
	fields := strings.Fields(text)
	clean := strings.Join(fields, " ")
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	return string(runes[:maxRunes])
}

// TruncateUTF8 truncates s so its byte length is at most maxBytes without splitting a UTF-8 rune.
func TruncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

// ParseRaw parses a raw RFC 5322/MIME email into a ParsedMessage plus attachment byte slices keyed by part_id.
func ParseRaw(raw []byte) (*provider.ParsedMessage, map[string][]byte, error) {
	// Capture raw header block before body separator
	rawHeaders := extractRawHeaders(raw)

	ent, err := message.Read(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) {
		// Fallback to stdlib net/mail if go-message fails on malformed headers
		return parseFallbackStdlib(raw, rawHeaders)
	}

	pm := &provider.ParsedMessage{
		RawHeaders: rawHeaders,
	}
	attData := make(map[string][]byte)

	// Parse top-level standard headers
	h := ent.Header
	pm.Meta.Subject = DecodeHeader(h.Get("Subject"))
	pm.Meta.MessageID = strings.TrimSpace(h.Get("Message-Id"))
	pm.Meta.InReplyTo = strings.TrimSpace(h.Get("In-Reply-To"))
	if refs := strings.Fields(h.Get("References")); len(refs) > 0 {
		pm.Meta.References = refs
	}
	if fromList := parseAddressList(h.Get("From")); len(fromList) > 0 {
		pm.Meta.From = fromList[0]
	}
	pm.Meta.To = parseAddressList(h.Get("To"))
	pm.Meta.Cc = parseAddressList(h.Get("Cc"))
	if dateStr := h.Get("Date"); dateStr != "" {
		if dt, ok := parseDateFlexible(dateStr); ok {
			pm.Meta.Date = dt.UTC()
		}
	}
	pm.Meta.Size = int64(len(raw))

	walkEntity(ent, "", pm, attData)

	if pm.TextBody == "" && pm.HTMLBody != "" {
		pm.TextBody = HTMLToText(pm.HTMLBody)
	}
	pm.Meta.Snippet = MakeSnippet(pm.TextBody, DefaultSnippetRunes)
	pm.Meta.BodyText = TruncateUTF8(pm.TextBody, DefaultFTSMaxBytes)
	pm.Meta.Attachments = pm.Attachments
	pm.Meta.HasAttachments = len(pm.Attachments) > 0
	return pm, attData, nil
}

func walkEntity(ent *message.Entity, partPrefix string, pm *provider.ParsedMessage, attData map[string][]byte) {
	if ent == nil {
		return
	}
	mr := ent.MultipartReader()
	if mr != nil {
		idx := 0
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			idx++
			pid := fmt.Sprintf("%d", idx)
			if partPrefix != "" {
				pid = partPrefix + "." + pid
			}
			walkEntity(part, pid, pm, attData)
		}
		return
	}

	pid := partPrefix
	if pid == "" {
		pid = "1"
	}

	mediaType, params, err := ent.Header.ContentType()
	if err != nil || mediaType == "" {
		mediaType = "text/plain"
	}
	mediaType = strings.ToLower(mediaType)

	disp, dispParams, _ := ent.Header.ContentDisposition()
	disp = strings.ToLower(disp)

	filename := extractFilename(ent.Header, dispParams, params)

	bodyBytes, err := io.ReadAll(ent.Body)
	if err != nil && len(bodyBytes) == 0 {
		return
	}

	isAttachment := disp == "attachment" || (filename != "" && mediaType != "text/plain" && mediaType != "text/html")
	if isAttachment {
		if filename == "" {
			filename = fmt.Sprintf("attachment-%s", pid)
		}
		att := provider.AttachmentMeta{
			PartID:      pid,
			Filename:    filename,
			ContentType: mediaType,
			Size:        int64(len(bodyBytes)),
			ContentID:   strings.Trim(ent.Header.Get("Content-Id"), "<> "),
			Inline:      disp == "inline",
		}
		pm.Attachments = append(pm.Attachments, att)
		attData[pid] = bodyBytes
		return
	}

	// Non-attachment body parts
	switch mediaType {
	case "text/plain":
		txt := ensureUTF8(params["charset"], bodyBytes)
		if pm.TextBody == "" {
			pm.TextBody = txt
		} else {
			pm.TextBody += "\n" + txt
		}
	case "text/html":
		htmlStr := ensureUTF8(params["charset"], bodyBytes)
		if pm.HTMLBody == "" {
			pm.HTMLBody = htmlStr
		} else {
			pm.HTMLBody += "\n" + htmlStr
		}
	default:
		// Treat unknown inline/binary leaf parts with content as attachments
		if len(bodyBytes) > 0 && disp != "" {
			if filename == "" {
				filename = fmt.Sprintf("part-%s", pid)
			}
			att := provider.AttachmentMeta{
				PartID:      pid,
				Filename:    filename,
				ContentType: mediaType,
				Size:        int64(len(bodyBytes)),
				ContentID:   strings.Trim(ent.Header.Get("Content-Id"), "<> "),
				Inline:      disp == "inline",
			}
			pm.Attachments = append(pm.Attachments, att)
			attData[pid] = bodyBytes
		}
	}
}

func ensureUTF8(cs string, b []byte) string {
	if len(b) == 0 {
		return ""
	}
	// go-message already decodes registered charsets in ent.Body;
	// if bytes are valid UTF-8, return directly.
	if utf8.Valid(b) {
		return string(b)
	}
	// Partial IMAP fetches (e.g. BODY.PEEK[]<0.24576>) can truncate a multi-byte UTF-8 rune
	// at the very end of the slice. Trim up to 3 trailing incomplete bytes if the prefix is valid UTF-8.
	if len(b) > 3 {
		for trim := 1; trim <= 3 && trim < len(b); trim++ {
			if utf8.Valid(b[:len(b)-trim]) {
				return string(b[:len(b)-trim])
			}
		}
	}
	return DecodeCharset(cs, b)
}

// extractFilename resolves attachment filenames from Content-Disposition / Content-Type,
// including RFC 2047 encoded words and RFC 2231 non-UTF8 parameters (e.g. filename*=GBK''%B7%A2%C6%B1.pdf)
// that Go's stdlib mime.ParseMediaType silently drops.
func extractFilename(h message.Header, dispParams, typeParams map[string]string) string {
	if fn := dispParams["filename"]; fn != "" {
		return ensureUTF8("", []byte(DecodeHeader(fn)))
	}
	if fn := parseRFC2231Param(h.Get("Content-Disposition"), "filename"); fn != "" {
		return fn
	}
	if fn := typeParams["name"]; fn != "" {
		return ensureUTF8("", []byte(DecodeHeader(fn)))
	}
	if fn := parseRFC2231Param(h.Get("Content-Type"), "name"); fn != "" {
		return fn
	}
	return ""
}

func parseRFC2231Param(headerVal, paramName string) string {
	if headerVal == "" {
		return ""
	}
	target := strings.ToLower(paramName)
	parts := strings.Split(headerVal, ";")

	// Collect both single extended param (filename*=...) and continuation segments (filename*0*=..., filename*1*=...)
	type seg struct {
		idx int
		val string
		ext bool
	}
	var segs []seg
	for _, rawPart := range parts[1:] {
		eq := strings.IndexByte(rawPart, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(rawPart[:eq]))
		v := strings.TrimSpace(rawPart[eq+1:])
		v = strings.Trim(v, `"`)
		if k == target+"*" {
			return decodeRFC2231Value(v)
		}
		prefix := target + "*"
		if strings.HasPrefix(k, prefix) {
			rest := k[len(prefix):]
			ext := strings.HasSuffix(rest, "*")
			rest = strings.TrimSuffix(rest, "*")
			if idx, err := strconv.Atoi(rest); err == nil {
				segs = append(segs, seg{idx: idx, val: v, ext: ext})
			}
		}
	}
	if len(segs) == 0 {
		return ""
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i].idx < segs[j].idx })
	var joined strings.Builder
	anyExt := false
	for _, s := range segs {
		joined.WriteString(s.val)
		if s.ext {
			anyExt = true
		}
	}
	if anyExt {
		return decodeRFC2231Value(joined.String())
	}
	return ensureUTF8("", []byte(DecodeHeader(joined.String())))
}

func decodeRFC2231Value(v string) string {
	q1 := strings.IndexByte(v, '\'')
	if q1 < 0 {
		if unesc, err := url.PathUnescape(v); err == nil {
			return ensureUTF8("", []byte(unesc))
		}
		return v
	}
	q2 := strings.IndexByte(v[q1+1:], '\'')
	if q2 < 0 {
		return v
	}
	cs := strings.TrimSpace(v[:q1])
	encoded := v[q1+1+q2+1:]
	rawBytes, err := percentDecodeBytes(encoded)
	if err != nil {
		return DecodeHeader(encoded)
	}
	return DecodeCharset(cs, rawBytes)
}

func percentDecodeBytes(s string) ([]byte, error) {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			v, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
			if err == nil {
				out = append(out, byte(v))
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	return out, nil
}

// parseDateFlexible parses RFC 5322 Date headers plus common non-standard Chinese/legacy formats.
func parseDateFlexible(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if dt, err := mail.ParseDate(s); err == nil {
		return dt, true
	}
	// Strip trailing parenthetical comment such as "(CST)" or "(GMT+08:00)"
	clean := s
	if idx := strings.IndexByte(clean, '('); idx > 0 {
		clean = strings.TrimSpace(clean[:idx])
	}
	clean = strings.Join(strings.Fields(clean), " ")
	layouts := []string{
		"Mon, 2 Jan 2006 15:04:05 -0700",
		"Mon, 02 Jan 2006 15:04:05 -0700",
		"2 Jan 2006 15:04:05 -0700",
		"Mon, 2 Jan 2006 15:04:05 MST",
		"2006-01-02 15:04:05 -0700",
		"2006-01-02 15:04:05",
		"2006/01/02 15:04:05 -0700",
		"2006/01/02 15:04:05",
		time.RFC3339,
	}
	for _, layout := range layouts {
		if dt, err := time.Parse(layout, clean); err == nil {
			return dt, true
		}
	}
	return time.Time{}, false
}

func parseAddressList(raw string) []provider.Address {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parser := mail.AddressParser{WordDecoder: WordDecoder()}
	addrs, err := parser.ParseList(raw)
	if err != nil {
		// Fallback single address
		if a, err2 := parser.Parse(raw); err2 == nil {
			return []provider.Address{{Name: DecodeHeader(a.Name), Address: a.Address}}
		}
		return []provider.Address{{Address: DecodeHeader(raw)}}
	}
	out := make([]provider.Address, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, provider.Address{
			Name:    DecodeHeader(a.Name),
			Address: a.Address,
		})
	}
	return out
}

func extractRawHeaders(raw []byte) string {
	if idx := bytes.Index(raw, []byte("\r\n\r\n")); idx >= 0 {
		return string(raw[:idx])
	}
	if idx := bytes.Index(raw, []byte("\n\n")); idx >= 0 {
		return string(raw[:idx])
	}
	return TruncateUTF8(string(raw), 4096)
}

func parseFallbackStdlib(raw []byte, rawHeaders string) (*provider.ParsedMessage, map[string][]byte, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return &provider.ParsedMessage{
			RawHeaders: rawHeaders,
			TextBody:   string(raw),
		}, map[string][]byte{}, nil
	}
	body, _ := io.ReadAll(msg.Body)
	pm := &provider.ParsedMessage{
		RawHeaders: rawHeaders,
		TextBody:   ensureUTF8("", body),
	}
	pm.Meta.Subject = DecodeHeader(msg.Header.Get("Subject"))
	pm.Meta.MessageID = strings.TrimSpace(msg.Header.Get("Message-Id"))
	if fromList := parseAddressList(msg.Header.Get("From")); len(fromList) > 0 {
		pm.Meta.From = fromList[0]
	}
	pm.Meta.To = parseAddressList(msg.Header.Get("To"))
	if dateStr := msg.Header.Get("Date"); dateStr != "" {
		if dt, ok := parseDateFlexible(dateStr); ok {
			pm.Meta.Date = dt.UTC()
		}
	}
	pm.Meta.Snippet = MakeSnippet(pm.TextBody, DefaultSnippetRunes)
	pm.Meta.BodyText = TruncateUTF8(pm.TextBody, DefaultFTSMaxBytes)
	pm.Meta.Size = int64(len(raw))
	return pm, map[string][]byte{}, nil
}
