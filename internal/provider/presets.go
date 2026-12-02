package provider

import "strings"

// Preset defines pre-configured IMAP/SMTP settings for common mail providers.
type Preset struct {
	ID           string  `json:"id"`
	Label        string  `json:"label"`
	Domains      []string `json:"domains"`
	IMAPHost     string  `json:"imap_host"`
	IMAPPort     int     `json:"imap_port"`
	IMAPTLS      TLSMode `json:"imap_tls"`
	SMTPHost     string  `json:"smtp_host"`
	SMTPPort     int     `json:"smtp_port"`
	SMTPTLS      TLSMode `json:"smtp_tls"`
	SaveSentCopy bool    `json:"save_sent_copy"`
	IdleRefreshS int     `json:"idle_refresh_sec"`
	Note         string  `json:"note"`
}

// Presets lists all built-in mail provider presets.
var Presets = []Preset{
	{
		ID:           "qq",
		Label:        "QQ 邮箱",
		Domains:      []string{"qq.com", "foxmail.com"},
		IMAPHost:     "imap.qq.com",
		IMAPPort:     993,
		IMAPTLS:      TLSImplicit,
		SMTPHost:     "smtp.qq.com",
		SMTPPort:     465,
		SMTPTLS:      TLSImplicit,
		SaveSentCopy: false,
		IdleRefreshS: 540,
		Note:         "需在 QQ 邮箱设置 -> 账户中开启 IMAP/SMTP 并生成授权码。",
	},
	{
		ID:           "163",
		Label:        "网易 163 邮箱",
		Domains:      []string{"163.com"},
		IMAPHost:     "imap.163.com",
		IMAPPort:     993,
		IMAPTLS:      TLSImplicit,
		SMTPHost:     "smtp.163.com",
		SMTPPort:     465,
		SMTPTLS:      TLSImplicit,
		SaveSentCopy: false,
		IdleRefreshS: 540,
		Note:         "使用客户端授权密码；服务登录后会自动发送 IMAP ID 避免 Unsafe Login。",
	},
	{
		ID:           "126",
		Label:        "网易 126 邮箱",
		Domains:      []string{"126.com"},
		IMAPHost:     "imap.126.com",
		IMAPPort:     993,
		IMAPTLS:      TLSImplicit,
		SMTPHost:     "smtp.126.com",
		SMTPPort:     465,
		SMTPTLS:      TLSImplicit,
		SaveSentCopy: false,
		IdleRefreshS: 540,
		Note:         "使用客户端授权密码；服务登录后会自动发送 IMAP ID 避免 Unsafe Login。",
	},
	{
		ID:           "icloud",
		Label:        "iCloud 邮箱",
		Domains:      []string{"icloud.com", "me.com", "mac.com"},
		IMAPHost:     "imap.mail.me.com",
		IMAPPort:     993,
		IMAPTLS:      TLSImplicit,
		SMTPHost:     "smtp.mail.me.com",
		SMTPPort:     587,
		SMTPTLS:      TLSStartTLS,
		SaveSentCopy: false,
		IdleRefreshS: 540,
		Note:         "用户名填完整 Apple ID 邮箱，密码使用 Apple ID 的 App 专用密码。",
	},
	{
		ID:           "aliyun",
		Label:        "阿里云邮箱",
		Domains:      []string{"aliyun.com"},
		IMAPHost:     "imap.aliyun.com",
		IMAPPort:     993,
		IMAPTLS:      TLSImplicit,
		SMTPHost:     "smtp.aliyun.com",
		SMTPPort:     465,
		SMTPTLS:      TLSImplicit,
		SaveSentCopy: false,
		IdleRefreshS: 540,
		Note:         "使用邮箱密码或第三方客户端专用密码。",
	},
	{
		ID:           "custom",
		Label:        "自定义 IMAP/SMTP",
		Domains:      nil,
		IMAPHost:     "",
		IMAPPort:     993,
		IMAPTLS:      TLSImplicit,
		SMTPHost:     "",
		SMTPPort:     465,
		SMTPTLS:      TLSImplicit,
		SaveSentCopy: true,
		IdleRefreshS: 540,
		Note:         "手动填写 IMAP/SMTP 服务器地址与端口。",
	},
}

// PresetByID looks up a preset by its ID.
func PresetByID(id string) (Preset, bool) {
	id = strings.ToLower(strings.TrimSpace(id))
	for _, p := range Presets {
		if p.ID == id {
			return p, true
		}
	}
	return Preset{}, false
}

// DetectPreset guesses a preset from an email address domain.
func DetectPreset(email string) Preset {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(email)), "@")
	if len(parts) == 2 {
		domain := parts[1]
		for _, p := range Presets {
			for _, d := range p.Domains {
				if domain == d {
					return p
				}
			}
		}
	}
	p, _ := PresetByID("custom")
	return p
}
