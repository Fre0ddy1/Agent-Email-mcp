package mailparse

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestParseRawGBKAndRFC2047AndAttachment(t *testing.T) {
	gbkEnc := simplifiedchinese.GBK.NewEncoder()
	gbkSubject, err := gbkEnc.Bytes([]byte("紧急：2026年电子发票"))
	if err != nil {
		t.Fatal(err)
	}
	gbkBody, err := gbkEnc.Bytes([]byte("您好，您的云服务器电子发票已开具，请查收附件明细。"))
	if err != nil {
		t.Fatal(err)
	}
	subjHeader := fmt.Sprintf("=?GBK?B?%s?=", base64.StdEncoding.EncodeToString(gbkSubject))
	bodyB64 := base64.StdEncoding.EncodeToString(gbkBody)
	attB64 := base64.StdEncoding.EncodeToString([]byte("col1,col2\n1,299\n"))

	raw := strings.Join([]string{
		"From: =?UTF-8?B?6LSi5Yqh5Lit5b+D?= <billing@invoice.example.com>",
		"To: user@qq.com",
		"Subject: " + subjHeader,
		"Message-Id: <inv-001@invoice.example.com>",
		"Date: Wed, 02 Dec 2026 17:00:00 +0800",
		"MIME-Version: 1.0",
		`Content-Type: multipart/mixed; boundary="BOUND123"`,
		"",
		"--BOUND123",
		`Content-Type: text/plain; charset="gbk"`,
		"Content-Transfer-Encoding: base64",
		"",
		bodyB64,
		"--BOUND123",
		`Content-Type: text/csv; name="bill.csv"`,
		`Content-Disposition: attachment; filename="bill.csv"`,
		"Content-Transfer-Encoding: base64",
		"",
		attB64,
		"--BOUND123--",
		"",
	}, "\r\n")

	pm, attData, err := ParseRaw([]byte(raw))
	if err != nil {
		t.Fatalf("ParseRaw: %v", err)
	}
	if pm.Meta.Subject != "紧急：2026年电子发票" {
		t.Fatalf("unexpected decoded subject: %q", pm.Meta.Subject)
	}
	if pm.Meta.From.Name != "财务中心" || pm.Meta.From.Address != "billing@invoice.example.com" {
		t.Fatalf("unexpected from: %+v", pm.Meta.From)
	}
	if !strings.Contains(pm.TextBody, "云服务器电子发票已开具") {
		t.Fatalf("GBK body not decoded properly: %q", pm.TextBody)
	}
	if len(pm.Attachments) != 1 || pm.Attachments[0].Filename != "bill.csv" {
		t.Fatalf("unexpected attachments: %+v", pm.Attachments)
	}
	pid := pm.Attachments[0].PartID
	if string(attData[pid]) != "col1,col2\n1,299\n" {
		t.Fatalf("unexpected attachment bytes: %q", string(attData[pid]))
	}
}

func TestHTMLOnlyEmailSnippet(t *testing.T) {
	raw := "From: test@example.com\r\nTo: u@163.com\r\nSubject: HTML Mail\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<html><body><h1>Hello</h1><p>Order <b>#888</b> shipped!</p></body></html>"
	pm, _, err := ParseRaw([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pm.TextBody, "Order") || !strings.Contains(pm.TextBody, "#888") {
		t.Fatalf("HTMLToText failed: %q", pm.TextBody)
	}
	if pm.Meta.Snippet == "" {
		t.Fatalf("expected non-empty snippet")
	}
}

func TestParseRawTruncatedBase64AndGBKFilenameAndLegacyDate(t *testing.T) {
	// 1) Truncated base64 body (simulating IMAP BODY.PEEK[]<0.24576> cutting mid-block)
	longChinese := strings.Repeat("这是一封很长的测试邮件内容，用于验证部分抓取截断后依然能保留正文摘要。", 8)
	b64 := base64.StdEncoding.EncodeToString([]byte(longChinese))
	// Cut cleanly mid-base64 (not multiple of 4, missing padding) so io.ReadAll(ent.Body) returns partial bytes + error
	cutLen := len(b64) - 5
	if cutLen%4 == 0 {
		cutLen--
	}
	truncatedRaw := strings.Join([]string{
		"From: sender@126.com",
		"To: me@126.com",
		"Subject: 截断测试",
		"Date: 2026-12-02 18:30:00 +0800",
		"MIME-Version: 1.0",
		`Content-Type: text/plain; charset="utf-8"`,
		"Content-Transfer-Encoding: base64",
		"",
		b64[:cutLen],
	}, "\r\n")

	pm, _, err := ParseRaw([]byte(truncatedRaw))
	if err != nil {
		t.Fatalf("ParseRaw truncated: %v", err)
	}
	if !strings.Contains(pm.TextBody, "这是一封很长的测试邮件内容") {
		t.Fatalf("truncated base64 body lost: %q", pm.TextBody)
	}
	if pm.Meta.Snippet == "" {
		t.Fatalf("expected non-empty snippet for truncated base64 body")
	}
	if pm.Meta.Date.IsZero() || pm.Meta.Date.Year() != 2026 {
		t.Fatalf("legacy date failed to parse: %v", pm.Meta.Date)
	}

	// 2) RFC 2231 non-UTF8 filename (GBK percent-encoded)
	gbkEnc := simplifiedchinese.GBK.NewEncoder()
	gbkName, err := gbkEnc.Bytes([]byte("发票.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	var pct strings.Builder
	for _, b := range gbkName {
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '.' {
			pct.WriteByte(b)
		} else {
			fmt.Fprintf(&pct, "%%%02X", b)
		}
	}
	attRaw := strings.Join([]string{
		"From: billing@qq.com",
		"To: me@qq.com",
		"Subject: GBK Attachment",
		"MIME-Version: 1.0",
		`Content-Type: multipart/mixed; boundary="B99"`,
		"",
		"--B99",
		"Content-Type: text/plain; charset=utf-8",
		"",
		"See attached.",
		"--B99",
		"Content-Type: application/pdf",
		"Content-Disposition: attachment; filename*=GBK''" + pct.String(),
		"Content-Transfer-Encoding: base64",
		"",
		base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 mock")),
		"--B99--",
		"",
	}, "\r\n")

	pm2, _, err := ParseRaw([]byte(attRaw))
	if err != nil {
		t.Fatalf("ParseRaw GBK filename: %v", err)
	}
	if len(pm2.Attachments) != 1 || pm2.Attachments[0].Filename != "发票.pdf" {
		t.Fatalf("expected decoded GBK RFC2231 filename '发票.pdf', got: %+v", pm2.Attachments)
	}
}
