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
