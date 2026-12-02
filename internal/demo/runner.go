package demo

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/policy"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/secret"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/store"
)

const (
	DemoWebhookSecret = "demo_whsec_mailmcp_2026"
	DemoAdminPassword = "demo123456"
)

// DemoSeedResult summarizes demo credentials printed at startup.
type DemoSeedResult struct {
	MockServer    *MockMailServer
	GrokBotToken  string
	MuseToken     string
	AdminPassword string
}

// Bootstrap creates an isolated in-memory IMAP/SMTP mock server, seeds 3 accounts
// (qq-demo, 163-demo, icloud-demo), sample Chinese/GBK/attachment emails, demo targets,
// demo rules, and 2 Agent tokens (gorkbot, muse).
func Bootstrap(ctx context.Context, st *store.Store, sealer *secret.Sealer, adminAddr string, logger *slog.Logger) (*DemoSeedResult, error) {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Debug("demo: bootstrapping mock IMAP/SMTP server")
	mockSrv, err := NewMockMailServer(MockOptions{RequireID: false})
	if err != nil {
		return nil, err
	}

	demoAccounts := []struct {
		id     string
		email  string
		name   string
		preset string
		pass   string
	}{
		{"qq-demo", "alice@qq.com", "QQ 演示邮箱", "qq", "demo-qq-code"},
		{"163-demo", "bob@163.com", "网易 163 演示邮箱", "163", "demo-163-code"},
		{"icloud-demo", "carol@icloud.com", "iCloud 演示邮箱", "icloud", "demo-icloud-app-pwd"},
	}

	ih, ip := mockSrv.IMAPHostPort()
	sh, sp := mockSrv.SMTPHostPort()

	for _, da := range demoAccounts {
		mockSrv.AddUser(da.email, da.pass)
		enc, err := sealer.Seal(da.pass)
		if err != nil {
			_ = mockSrv.Close()
			return nil, err
		}
		if err := st.UpsertAccount(ctx, store.Account{
			ID:              da.id,
			Email:           da.email,
			DisplayName:     da.name,
			Kind:            "imap",
			Preset:          da.preset,
			IMAPHost:        ih,
			IMAPPort:        ip,
			IMAPTLS:         "plain",
			SMTPHost:        sh,
			SMTPPort:        sp,
			SMTPTLS:         "plain",
			Username:        da.email,
			SecretEnc:       enc,
			SaveSentCopy:    false,
			AllowSend:       true,
			AllowDelete:     true,
			PollFolders:     []string{"Archive"},
			IdleRefreshSec:  120,
			PollIntervalSec: 300,
			Enabled:         true,
		}); err != nil {
			_ = mockSrv.Close()
			return nil, err
		}
	}

	// Seed rich baseline sample emails (UTF-8 Chinese, GBK legacy bank notice, CSV attachment)
	_ = mockSrv.AppendRaw("alice@qq.com", "INBOX", BuildSampleEmail(
		"云服务账单中心", "billing@invoice.cloud.example", "alice@qq.com",
		"2026年12月电子发票已开具",
		"您好，您的 2026 年 12 月云服务器电子发票已生成，金额 ¥299.00，明细见附件 CSV。",
		"invoice-202612.csv", "text/csv", []byte("item,amount\nNAS Backup,99.00\nCloud VPS,200.00\n"),
	))
	if gbkRaw, err := BuildGBKSampleEmail("notice@bank.example", "bob@163.com", "信用卡对账单通知（GBK编码）", "尊敬的客户，您本期账单金额为 1,280.00 元，请于还款日前核对。"); err == nil {
		_ = mockSrv.AppendRaw("bob@163.com", "INBOX", gbkRaw)
	}
	_ = mockSrv.AppendRaw("carol@icloud.com", "INBOX", BuildSampleEmail(
		"Apple 团队", "noreply@apple.example", "carol@icloud.com",
		"您的 iCloud 储存空间月度报告",
		"当前已使用 42 GB / 200 GB，备份状态正常。",
		"", "", nil,
	))

	// Seed demo webhook target -> local /demo/webhook-inbox
	inboxURL := fmt.Sprintf("http://127.0.0.1%s/demo/webhook-inbox", normalizeAddrPort(adminAddr))
	encWhSec, _ := sealer.Seal(DemoWebhookSecret)
	_ = st.UpsertWebhookTarget(ctx, store.WebhookTarget{
		ID:        "demo-inbox",
		Name:      "Demo Webhook 收件箱 (内置)",
		Kind:      "generic",
		URL:       inboxURL,
		SecretEnc: encWhSec,
		Enabled:   true,
	})

	// Seed default routing rules if none exist
	if existingRules, _ := st.ListRules(ctx); len(existingRules) == 0 {
		_ = st.UpsertRule(ctx, store.RuleRecord{
			ID: "rule-drop-promo", Name: "过滤促销广告", Priority: 10, Enabled: true,
			MatchJSON:   `{"from_regex":"(newsletter|promo)@","subject_any":["退订","促销"]}`,
			ActionsJSON: `{"drop":true,"stop":true}`,
		})
		_ = st.UpsertRule(ctx, store.RuleRecord{
			ID: "rule-invoice", Name: "发票打标签并推送", Priority: 20, Enabled: true,
			MatchJSON:   `{"subject_any":["发票","账单","invoice"]}`,
			ActionsJSON: `{"route":["demo-inbox"],"tag":["finance"]}`,
		})
		_ = st.UpsertRule(ctx, store.RuleRecord{
			ID: "rule-default", Name: "默认推送至 Demo 收件箱", Priority: 30, Enabled: true,
			MatchJSON:   `{}`,
			ActionsJSON: `{"route":["demo-inbox"]}`,
		})
	}

	// Seed demo Agent tokens
	res := &DemoSeedResult{
		MockServer:    mockSrv,
		AdminPassword: DemoAdminPassword,
	}
	existingTokens, _ := st.ListTokens(ctx)
	if len(existingTokens) == 0 {
		gPlain, gPref, gHash, _ := policy.GenerateToken()
		_ = st.CreateToken(ctx, store.TokenRecord{
			ID: "tok-gorkbot", Name: "gorkbot (演示)", TokenPrefix: gPref, TokenHash: gHash,
			Accounts: []string{"*"}, Tools: []string{"read", "manage", "send", "delete"},
			WebhookTargetID: "demo-inbox", SendRatePerHour: 20, Enabled: true,
		})
		mPlain, mPref, mHash, _ := policy.GenerateToken()
		_ = st.CreateToken(ctx, store.TokenRecord{
			ID: "tok-muse", Name: "muse (只读演示)", TokenPrefix: mPref, TokenHash: mHash,
			Accounts: []string{"qq-demo", "icloud-demo"}, Tools: []string{"read"},
			WebhookTargetID: "demo-inbox", SendRatePerHour: 10, Enabled: true,
		})
		res.GrokBotToken = gPlain
		res.MuseToken = mPlain
	}

	return res, nil
}

// StartPeriodicMailGenerator injects one new email every interval into a random demo account.
func StartPeriodicMailGenerator(ctx context.Context, srv *MockMailServer, interval time.Duration, logger *slog.Logger) {
	if interval <= 0 {
		interval = 45 * time.Second
	}
	recipients := []string{"alice@qq.com", "bob@163.com", "carol@icloud.com"}
	templates := []struct {
		fromName string
		fromAddr string
		subject  string
		body     string
		attName  string
		attBody  string
	}{
		{"财务提醒", "billing@invoice.example.com", "电子发票开具成功 #%d", "您有一张新的电子发票已生成，可通过 MCP get_message 查看详情。", "receipt.txt", "Invoice OK\nAmount: 188.00\n"},
		{"GitHub 通知", "notifications@github.example", "[mailmcp] 新的 Issue 评论 #%d", "有开发者在仓库提交了新的讨论，建议 Agent 自动汇总要点。", "", ""},
		{"快递驿站", "express@delivery.example", "取件码通知 #%d", "您的包裹已到达丰巢 3 号柜，取件码 842916。", "", ""},
		{"监控告警", "alerts@nas.local", "飞牛 NAS 存储池健康周报 #%d", "RAID 状态健康，硬盘温度 36°C，无坏道告警。", "", ""},
	}

	go func() {
		// Send one quick initial live mail 4 seconds after startup so UI immediately shows real-time delivery!
		first := time.NewTimer(4 * time.Second)
		defer first.Stop()
		seq := 1
		emit := func() {
			rcpt := recipients[rand.IntN(len(recipients))]
			tmpl := templates[(seq-1)%len(templates)]
			var attBytes []byte
			if tmpl.attName != "" {
				attBytes = []byte(tmpl.attBody)
			}
			raw := BuildSampleEmail(tmpl.fromName, tmpl.fromAddr, rcpt, fmt.Sprintf(tmpl.subject, seq), tmpl.body, tmpl.attName, "text/plain", attBytes)
			if err := srv.AppendRaw(rcpt, "INBOX", raw); err != nil {
				logger.Warn("demo: inject mail failed", "err", err)
			} else {
				logger.Info("demo: injected new sample email", "to", rcpt, "seq", seq)
			}
			seq++
		}

		select {
		case <-ctx.Done():
			return
		case <-first.C:
			emit()
		}

		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				emit()
			}
		}
	}()
}

func normalizeAddrPort(addr string) string {
	if len(addr) > 0 && addr[0] == ':' {
		return addr
	}
	// If host:port like 127.0.0.1:18081, extract :port
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			return addr[i:]
		}
	}
	return ":18081"
}
