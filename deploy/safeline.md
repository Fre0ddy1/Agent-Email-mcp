# 雷池（SafeLine WAF）反向代理配置指南

MailMCP 仅在局域网监听 HTTP（`:8080` 为 MCP / 附件接口，`:8081` 为管理后台），对外 HTTPS 建议统一交由雷池 WAF 反代处理。为保证 MCP Streamable HTTP 长连接（SSE）与邮件 HTML 内容正常通行，请按以下要点配置。

## 1. 站点与端口规划

- **MCP 站点**（例：`https://mailmcp.yourdomain.com`）→ 上游指向 `http://<fnOS内网IP>:8080`
  - 仅代理 `/mcp`、`/attachments/`、`/healthz`
  - 请在 `docker-compose.yml` 中配置 `MAILMCP_PUBLIC_BASE_URL=https://mailmcp.yourdomain.com`，确保生成的临时附件签名链接使用正确域名与 HTTPS。
- **管理后台**（`:8081`）建议仅在局域网或 Tailscale/ZeroTier 内访问；如需通过雷池暴露，务必开启雷池人机/身份认证或独立子域名。

## 2. 必须关闭代理缓冲并拉长读超时（SSE 长连接）

`/mcp`（Streamable HTTP 独立 SSE 流与 `wait_for_mail` 长轮询）以及 `/api/admin/stream` 都是长连接。服务端已主动下发 `X-Accel-Buffering: no` 与 15 秒心跳，但仍需在雷池自定义 Nginx 配置中确保：

```nginx
proxy_buffering off;
proxy_cache off;
proxy_http_version 1.1;
proxy_set_header Connection "";
proxy_read_timeout 180s;
proxy_send_timeout 180s;
proxy_set_header Host $host;
proxy_set_header X-Real-IP $remote_addr;
proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
proxy_set_header X-Forwarded-Proto $scheme;
proxy_set_header X-Forwarded-Host $host;
```

> `proxy_read_timeout` 请至少设为 **120 秒以上**（建议 180 秒），因为 `wait_for_mail` 单次最长阻塞 60 秒。

## 3. 避免邮件 HTML 触发 WAF 误拦截

Agent 调用 `get_message` / `search_messages` / `send_message` 时，JSON 载荷中会包含真实邮件里的 HTML 标签、链接、样式片段，容易被 WAF 的 XSS / SQLi 规则误判拦截。

推荐做法：
1. 在雷池该站点的「防护配置」中，针对路径 `/mcp` 与 `/attachments/` 新增自定义放行规则，将防护模式调为 **仅观察** 或 **加白名单**；
2. 认证与权限边界由 MailMCP 内置的每 Agent 独立 Bearer Token、收件人白名单与发信速率限制保障，附件下载则由 10 分钟有效的 HMAC 签名链接保护。

## 4. 连通性自检

```bash
# 健康检查
curl -i https://mailmcp.yourdomain.com/healthz

# 未携带 Token 访问 /mcp 应返回 401 且响应头包含 X-Accel-Buffering: no
curl -i https://mailmcp.yourdomain.com/mcp
```
