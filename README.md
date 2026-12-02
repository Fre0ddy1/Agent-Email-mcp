# MailMCP

部署在飞牛 fnOS / NAS 上的低占用、单二进制第三方邮件聚合 **MCP（Streamable HTTP）** 服务 + **新邮件实时通知 Agent** 引擎。

## 核心特性

- **低占用单二进制**：Go 静态编译（`CGO_ENABLED=0`），内置 Vue 3 + Naive UI 管理后台与纯 Go SQLite（WAL + FTS5 trigram），8 账号空闲常驻内存 ~30–50 MB。
- **多邮箱聚合与中文兼容**：内置 QQ / 163 / 126 / iCloud / 阿里云预设；支持 RFC 2971 `ID` 命令（兼容网易邮箱）、GBK/GB18030/Big5 解码、SPECIAL-USE 文件夹映射。
- **秒级实时推送 + 拉取兜底**：INBOX 独立 IMAP IDLE 长连接 → 持久化事件总线 → YAML/表单规则分流 → HMAC 签名 Webhook（Generic / OpenClaw `/hooks/agent` / 自定义 Go 模板）+ 指数退避重试；同时提供 MCP `wait_for_mail` / `get_events` / 资源订阅作为无入站 Webhook 的 Agent 兜底通道。
- **细粒度安全与权限**：每 Agent 独立 Bearer Token（`账号开关 ∩ Token 权限`）、发信速率限制、可选收件人白名单、删信默认移入回收站、全量写操作审计、邮件内容标记 `untrusted_external`。

## 快速体验（隔离演示模式）

```bash
go run ./cmd/mailmcp demo
# 或: npm --prefix web run preview:ui
```

- 管理后台：`http://localhost:18081`（密码：`demo123456`）
- MCP 端点：`http://localhost:18080/mcp`（演示 Token 打印在启动日志中）
- 数据保存在 `./.demo-data`（已 gitignore），内置模拟 IMAP/SMTP 服务与 3 个演示邮箱，每 45 秒自动生成一封新邮件并推送至内置 Demo Webhook 收件箱。

## 部署与文档

- NAS Docker 部署指南：[deploy/README.md](deploy/README.md)
- 雷池 SafeLine WAF 反代配置：[deploy/safeline.md](deploy/safeline.md)
- Agent Skill 文档（MCP 工具与 Webhook 签名校验）：[skills/mailmcp/SKILL.md](skills/mailmcp/SKILL.md)
