# CodeBuddy CLI 接管机器人大脑 —— 部署与交接（v0.59.0）

> 本文 answering：把机器人的"大脑"从 DeepSeek 换成服务器上的 CodeBuddy CLI（`codebuddy -p`）。
> 收发消息、人设、联邦复制、推送那套全部保留，只换 Provider。

## 一、这个方案是什么 / 不是什么

**是**：机器人每次要回答时，服务端 fork 一个 `codebuddy -p`，把人设（`--system-prompt`）
和对话（stdin）交给它，取回 `.result` 当作回复，照旧落库、推送、跨节点复制。

**不是**：
- 不是让 CodeBuddy 连进 IM 当客户端（那是另一种形态）；
- **不放开任何工具**（`--tools ""` 强制禁用）。IM 消息是不可信输入，绝不能借 CodeBuddy
  的 Bash / Edit / WebFetch 驱动服务器干活或外联。想要"机器人能执行任务"是另一回事，
  需要单独的权限/隔离设计，本次不做。
- 换大脑后机器人就是一个"用 CodeBuddy 账号背后模型回答"的文本客服，跟你平时在
  终端里用的编程 Agent 不是一回事——它的工具被关了，只剩对话能力。

## 二、🔴 机器人跑在哪个节点，CLI 就必须装在哪

Provider 是**本机 fork 进程**，不是 HTTP 上游，跨节点调不到。

- 当前 `<BOT_ACCOUNT>`(id=472) 的 `home_node=0` → 机器人在 **n0 树莓派**。
- 所以 CLI 要装在 **n0**，不在 n1 阿里云。
- n0 是 aarch64、无 Node/npm → 用**原生安装器**（官方脚本已确认支持 `aarch64→arm64`）。

## 三、需要你（本人）做的一步：拿 API Key

服务器无浏览器，走 API Key 免交互登录。**这一步只能你做**（用你的 CodeBuddy 账号）：

1. 打开中国站 profile：<https://copilot.tencent.com/profile/>，创建并复制 API Key。
2. 把 Key 交给运维注入到 n0 的服务环境（见下），**不要写进 Git / CHANGELOG / 任何文档**。

## 四、在 n0 上装 CLI + 登录（拿到 Key 后）

```bash
# 1) 装（原生安装器，无需 Node；已装可跳过）
curl -fsSL https://copilot.tencent.com/cli/install.sh | bash
codebuddy --version            # 验证

# 2) 免交互登录：把 Key 注入服务运行环境（systemd user 环境）
#    Key 由你提供，这里用占位符，实际执行时替换成真值
mkdir -p ~/.config/systemd/user/dangerous.service.d
cat > ~/.config/systemd/user/dangerous.service.d/codebuddy.conf <<'EOF'
[Service]
Environment="CODEBUDDY_API_KEY=你的Key"
Environment="CODEBUDDY_INTERNET_ENVIRONMENT=internal"
EOF
systemctl --user daemon-reload

# 3) 验证登录态（用服务同样环境变量跑一次探针）
set -a; source ~/.config/systemd/user/dangerous.service.d/codebuddy.conf 2>/dev/null || true
export $(grep -oE 'CODEBUDDY_[A-Z_]+=.*' ~/.config/systemd/user/dangerous.service.d/codebuddy.conf | xargs -n1 2>/dev/null) || true
echo "请只回复两个字：正常" | codebuddy -p --output-format json --tools "" | head -c 300
#   能返回 JSON 且 result="正常" 即登录成功
```

> `CODEBUDDY_INTERNET_ENVIRONMENT=internal` 是**中国版必须项**，漏了会认证失败或连错端点。
> 海外版不设；iOA / 专享版设别的值，见 <https://www.codebuddy.cn/docs/cli/iam>。

## 五、切换机器人到 CodeBuddy 大脑

CLI 装好并验证登录后，在 n0 上跑（默认 dry-run，`--apply` 才落库）：

```bash
cd ~/dangerous/current                        # 或 release 快照目录
# 先看计划（不改库）
bash deploy/use-codebuddy-brain.sh --bot 472 --slot 1
# 真切换（bin 留空 = PATH 里的 codebuddy；model 留空 = CLI 默认）
bash deploy/use-codebuddy-brain.sh --bot 472 --slot 1 --apply
# 回滚到原 DeepSeek
bash deploy/use-codebuddy-brain.sh --bot 472 --slot 1 --rollback --apply
```

切换**只改 DB 一行、无需重启**（槽位每次调用实时读库）。脚本会先把原值备份到
`bot_model_slots_cbcli_bak` 表，`--rollback` 精确恢复。

## 六、验收

1. 在 IM 里给 <BOT_ACCOUNT> 发一条消息，确认它回复（不再走 DeepSeek）。
2. 看调用日志 `bot_call_logs` 里该次 `outcome=ok`、`slot` 正确。
3. 换节点登录，确认回复跨节点可见（v0.58.0 已修的联邦复制）。
4. 安全抽查：确认进程命令行里有 `--tools ""`（守护测试的同一条红线）。

## 七、并发与成本提示

- CodeBuddy CLI 是订阅/积分制，不是按 token 给 Key 计费；`bot_call_logs` 的 token
  列可能为空（CLI 报的 usage 字段随版本变动，能读就记、读不到不阻塞）。
- 每次回答 fork 一个 CLI 进程（冷启动秒级）。机器人的 `rate_per_min` 默认 10，
  并发由 bot 的单 worker + 限流兜着，不会把服务器打爆；但别把限流调太高。
