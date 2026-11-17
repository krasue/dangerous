# CodeBuddy 接管机器人大脑 —— 部署与交接（v0.60.0）

> 现状：**已全部部署并切换完成**。本文留作机制说明与运维手册。
> 机器人 `<BOT_ACCOUNT>`(472) 的大脑已从 DeepSeek 换成 <N2_MACHINE> 上的 CodeBuddy，
> 通过受保护的 HTTPS 桥接口调用。两端 IM（n0 树莓派 / n1 阿里云）无需装 CodeBuddy。

## 一、这个方案是什么 / 不是什么

**是**：保留机器人现有的收发消息、人设、联邦复制、推送那套，只把"回答问题时调谁"从
DeepSeek HTTP API 换成"调一次 CodeBuddy"。用户在 IM 发言 → 消息落库 → 服务端调桥接口 →
CodeBuddy 回答 → 回复照旧落库、推送、跨节点同步。

**不是**：不是让 CodeBuddy 带工具在 IM 里干活。🔴 **强制 `--tools ""` 禁用全部工具**，
因为 IM 消息是不可信输入，绝不能让一条聊天消息驱动服务器读写文件 / 执行命令 / 外联。
这条在两处硬约束：<N2_MACHINE> 桥接口 `brain.js`（服务端组装参数，客户端无法覆盖）+ Go Provider
请求体字段白名单（守卫测试 + 变异验证）。换大脑后机器人只是"用 CodeBuddy 背后模型回答"
的文本客服，跟你在终端里用的编程 Agent 不是一回事。

## 二、为什么要有桥接口（架构）

- 机器人的大脑在**收到消息的节点**本地触发（`messages.go` 的旁路），n0 / n1 都可能触发。
- CodeBuddy CLI 装在第三台机器 **<N2_MACHINE>**（Gentoo，`192.0.2.200`，域名
  `<N2_PUBLIC_HOST>`），IM 节点 `exec` 不到它。
- 因此：两端通过 HTTPS 调 <N2_MACHINE> 的 `/api/brain`，桥接口内部再 `codebuddy -p`。

```
用户 IM 消息 ──▶ n0/n1 服务端 ──HTTPS(Bearer)──▶ <N2_PUBLIC_HOST>/api/brain
                                                        │
                                                        ▼
                                          brain.js: codebuddy -p
                                                        --tools ""  (禁工具)
                                                        --output-format json
                                                        正文走 stdin
                                                        │
                                        解析 JSON 数组 type=result → 答案
                                                        │
答案 ◀──HTTP {ok,result}───────────────────────────────┘
```

## 三、<N2_MACHINE> 侧的桥接口（已部署）

- 模块：`/opt/gentoo-panel/brain.js`（仓库源 `deploy/<N2_MACHINE>-brain/brain.js`）。
- 接线：`/opt/gentoo-panel/server.js` 在 `/api/brain` 处 require 它（在面板 cookie 会话检查之前，
  走独立 Bearer token）。原 server.js 备份为 `server.js.bak.<时间戳>`。
- token：`/etc/conf.d/gentoo-panel` 的 `BRAIN_TOKEN`（chmod 600），服务 openrc 启动时导出。
- 安全参数：Bearer token 鉴权（timing-safe 比较）、并发上限 2、body ≤128KB、prompt ≤96K 字符、
  超时 1–150s、对话正文只走 stdin、不记录正文日志、错误只回粗分类。
- 输出解析：兼容 CodeBuddy 2.185 的 JSON **数组**（取 `type=result` 的 `.result`）与旧版单对象。
  自检：`node deploy/<N2_MACHINE>-brain/selftest.js`（8 项）。

运维：
```bash
# 改 token 后重启面板
ssh <N2_HOST> 'sed -i "s/^BRAIN_TOKEN=.*/BRAIN_TOKEN=<新token>/" /etc/conf.d/gentoo-panel; rc-service gentoo-panel restart'
# 回滚 server.js（去掉桥接口）
ssh <N2_HOST> 'cp /opt/gentoo-panel/server.js.bak.<时间戳> /opt/gentoo-panel/server.js; rc-service gentoo-panel restart'
# 无 token 应 401，带 token 应回 {ok:true,result:...}
```

## 四、切换机器人到 CodeBuddy 大脑

用 `deploy/use-codebuddy-brain.sh`（默认 dry-run，`--apply` 才执行）。它走**管理 API**
（`PUT /api/v1/admin/bots/{id}/slots/{slot}`），token 由服务端用 KEK 加密写入 `api_key_cipher`，
脚本不碰明文落库；切换前用 psql 把原槽位存进备份表。

```bash
# 在能连到 IM 服务 + 有 admin 凭证的机器上（如 n0）跑
bash deploy/use-codebuddy-brain.sh \
  --base http://127.0.0.1:8080 \
  --url https://<N2_PUBLIC_HOST>/api/brain \
  --token '<BRAIN_TOKEN>' --model hy4flash --apply

# 回滚到原 DeepSeek
bash deploy/use-codebuddy-brain.sh --base http://127.0.0.1:8080 --rollback --apply
```

所需 admin 凭证：`DANGEROUS_ADMIN_USERNAME` / `DANGEROUS_ADMIN_PASSWORD`（env 文件已注入，
脚本自动读）；DSN 同理（`DANGEROUS_DB_DSN`）。切换只改 DB，**无需重启服务**。

## 五、验收（已做）

- 桥接口：本机 + 公网两路实测，无 token 401、带 token 返回正确答案（6s 量级）。
- Provider：`provider_codebuddy_bridge_test.go` 覆盖 URL 分流 / 请求体字段白名单 / token /
  响应解析 / 错误分类 / 传输错误；本机模式原有测试不回归。变异验证：给请求塞 `tools` 字段，
  白名单守卫准确红。全量 `go test ./...` 绿、前端 `tsc` 绿。
- 迁移：无新迁移（0048 已含 `codebuddy_cli` 协议族）。

## 六、并发与成本提示

- CodeBuddy 单进程约 700MB 内存，桥接口并发上限 2；更多并发返回 429，由机器人侧 failover
  处理（不阻塞真人消息）。
- 每次机器人回复消耗一次 CodeBuddy 模型额度。机器人侧有限流（`bot_settings` 运行策略）
  和槽位超时；桥接口超时 90s（可配 1–150s）。
- 机器人回复跨节点可见性由 v0.58.0 的联邦 outbox 修复保证，与本方案正交。

## 七、关键文件索引

| 位置 | 作用 |
| --- | --- |
| `server/internal/bot/provider_codebuddy_cli.go` | Provider：本机 exec / HTTP 桥接双模式 |
| `server/internal/bot/provider_codebuddy_bridge_test.go` | 桥接模式行为 + 安全守卫测试 |
| `deploy/<N2_MACHINE>-brain/brain.js` | <N2_MACHINE> 桥接口模块（部署到 `/opt/gentoo-panel/`） |
| `deploy/<N2_MACHINE>-brain/selftest.js` | 输出解析自检 |
| `deploy/use-codebuddy-brain.sh` | 槽位切换 / 回滚脚本 |
