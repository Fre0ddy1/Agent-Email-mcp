package rules

import (
	"testing"

	"github.com/Fre0ddy1/Agent-Email-mcp/internal/events"
	"github.com/Fre0ddy1/Agent-Email-mcp/internal/provider"
)

func TestRulesDropRouteStopOrder(t *testing.T) {
	yamlSrc := `
- name: 丢弃广告
  match:
    from_regex: "(newsletter|promo)@"
    subject_any: ["退订", "促销"]
  actions:
    drop: true
    stop: true
- name: 发票给 muse
  match:
    accounts: ["qq-main"]
    from: ["*@invoice.*"]
    subject_any: ["发票", "invoice"]
    folder: "INBOX"
    has_attachment: true
  actions:
    route: ["muse-hook"]
    tag: ["finance"]
- name: 默认
  match: {}
  actions:
    route: ["gorkbot-hook"]
`
	compiled, err := ParseYAML(yamlSrc)
	if err != nil {
		t.Fatalf("ParseYAML: %v", err)
	}

	// 1. Promo email should be dropped and stop before default rule
	promoEv := events.Event{
		Type:    events.TypeMailReceived,
		Account: events.AccountSummary{ID: "qq-main", Email: "u@qq.com"},
		Message: &events.MessageSummary{
			Folder:  "INBOX",
			From:    provider.Address{Address: "promo@shop.example.com"},
			Subject: "双十二大促销！点击退订",
		},
	}
	res := Evaluate(compiled, promoEv)
	if !res.Dropped || len(res.Targets) != 0 {
		t.Fatalf("expected dropped with 0 targets, got %+v", res)
	}
	if len(res.MatchedRules) != 1 || res.MatchedRules[0] != "丢弃广告" {
		t.Fatalf("unexpected matched rules: %+v", res.MatchedRules)
	}

	// 2. Invoice email should match both rule 2 (no stop) and default rule
	invEv := events.Event{
		Type:    events.TypeMailReceived,
		Account: events.AccountSummary{ID: "qq-main", Email: "u@qq.com"},
		Message: &events.MessageSummary{
			Folder:         "INBOX",
			From:           provider.Address{Address: "billing@invoice.aliyun.com"},
			Subject:        "您的电子发票已开具",
			HasAttachments: true,
		},
	}
	res2 := Evaluate(compiled, invEv)
	if res2.Dropped {
		t.Fatalf("expected not dropped")
	}
	if len(res2.Targets) != 2 || res2.Targets[0] != "muse-hook" || res2.Targets[1] != "gorkbot-hook" {
		t.Fatalf("unexpected targets: %+v", res2.Targets)
	}
	if len(res2.Tags) != 1 || res2.Tags[0] != "finance" {
		t.Fatalf("unexpected tags: %+v", res2.Tags)
	}

	// 3. Account mismatch skips invoice rule and hits default only
	otherEv := events.Event{
		Type:    events.TypeMailReceived,
		Account: events.AccountSummary{ID: "163-main", Email: "u@163.com"},
		Message: &events.MessageSummary{
			Folder:  "INBOX",
			From:    provider.Address{Address: "friend@example.com"},
			Subject: "周末聚餐",
		},
	}
	res3 := Evaluate(compiled, otherEv)
	if len(res3.Targets) != 1 || res3.Targets[0] != "gorkbot-hook" {
		t.Fatalf("expected default target only, got %+v", res3)
	}
}
