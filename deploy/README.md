# 飞牛 fnOS Docker 部署指南

## 1. 准备工作

1. 仓库地址：`https://github.com/Fre0ddy1/Agent-Email-mcp`。
2. 推送到 `main` 分支或打 `v*` 标签后，GitHub Actions（`.github/workflows/release.yml`）会自动构建 `linux/amd64` 与 `linux/arm64` 双架构镜像并推送至 `ghcr.io/fre0ddy1/agent-email-mcp:latest`。
   - 如仓库为私有，在 fnOS 上拉取镜像前需先执行 `docker login ghcr.io`（使用带 `read:packages` 权限的 GitHub PAT）。
   - 或在 GitHub Package 设置中将该镜像设为 Public。

## 2. 在 fnOS 上启动服务

1. 复制 `deploy/docker-compose.yml` 到 fnOS（如 `/vol1/1000/docker/mailmcp/docker-compose.yml`），镜像已预设为 `ghcr.io/fre0ddy1/agent-email-mcp:latest`。
2. （可选）生成固定加密主密钥（32 字节 Base64）并写入同目录 `.env` 文件；`MAILMCP_PUBLIC_BASE_URL` 默认留空即可（自动沿用反代域名），`PUID`/`PGID` 默认 `1000:1000` 适配飞牛 NAS 宿主机挂载目录权限：

```bash
cat <<EOF > .env
MAILMCP_MASTER_KEY=$(openssl rand -base64 32)
MAILMCP_ADMIN_PASSWORD=请替换为强密码
MAILMCP_PUBLIC_BASE_URL=https://mailmcp.yourdomain.com
EOF
```

> **重要提醒：主密钥备份**
> 所有邮箱授权码与 Webhook 密钥均通过 `MAILMCP_MASTER_KEY` 进行 AES-256-GCM 加密后存入 `/data/mailmcp.db`。
> 如果未配置该环境变量，首次启动时会自动在 `/data/master.key` 生成密钥。**备份 `./data` 目录时必须同时备份主密钥**，否则恢复数据库后无法解密已保存的邮箱凭据。

3. 启动容器：

```bash
docker compose up -d
docker compose logs -f
```

## 3. 配置邮箱与验证连通性

1. 局域网访问 `http://<fnOS-IP>:8081`，使用管理员密码登录后台。
2. 在「邮箱账号」页点击「添加邮箱账号」，输入邮箱地址后会自动识别预设（QQ / 163 / 126 / iCloud / 阿里云）：
   - **QQ / 163 / 126**：请到网页邮箱设置中开启 IMAP/SMTP 并填写**客户端授权码**（不要填登录密码）。网易邮箱登录后服务会自动发送 RFC 2971 `ID` 命令避免 `Unsafe Login`。
   - **iCloud**：用户名填完整 Apple ID 邮箱，密码使用 Apple ID 生成的 **App 专用密码**，SMTP 端口为 `587`（STARTTLS）。
3. 点击「测试连接」验证 IMAP/SMTP；也可以直接在容器内使用 CLI 自检：

```bash
docker exec -it mailmcp /mailmcp check-account --email you@163.com --password <授权码>
```

4. 在「Webhook 目标」添加你的 Agent 接收地址（支持通用 HMAC 签名 JSON、OpenClaw `/hooks/agent`、自定义 Go 模板）。
5. 在「路由规则」按需配置分流与广告过滤规则。
6. 在「Agent 与 Token」为 `gorkbot`、`muse` 等分别创建 Token（限定可见账号与发信/删信权限）。
7. 配置雷池 WAF 反代（参见 [safeline.md](./safeline.md)）。
