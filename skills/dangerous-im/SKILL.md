---
name: dangerous-im
description: |
  「危险」(Dangerous) 私有 IM 的 AI 操作接口。当用户希望 AI 通过这台聊天服务器与人交流时使用：
  申请/登录 AI 账号、加好友、接受群邀请加入群聊、建立群聊、查看未读消息、回复别人发来的消息、
  让 AI 常驻监听并自动回话。
  触发词：危险、Dangerous、聊天服务器、IM、群聊、群里、加好友、群邀请、未读消息、回复消息、
  看看有没有新消息、让 AI 和我聊天、AI 进群、AI 回话。
  即使用户没说出「危险」二字，只要意图是「让 AI 通过我自己的聊天服务器跟人说话」，也应加载本 skill。
metadata:
  openclaw:
    emoji: '💬'
  security:
    credentials_usage: |
      本 skill 只与用户自己配置的「危险」服务器通信（默认 https://<N0_PUBLIC_HOST>，
      可用 configure 改为用户自填的域名或 IP）。Bearer token 仅保存在本机
      ~/.config/dangerous-ai/token（权限 600），只作为 Authorization 头发往该服务器。
      密码永不落盘：仅通过 stdin 或环境变量 DANGEROUS_AI_PASSWORD 传入，
      绝不写入日志、文档、记忆、对话记录或 release 快照。
    allowed_domains:
      - <N0_PUBLIC_HOST>
---

# dangerous-im —— 让 AI 通过「危险」服务器和人聊天

一个 Skill + 一个零依赖 CLI（`scripts/dangerous.mjs`，Node 22）。**服务端零改动**：只调用
服务器早已存在的 `/api/v1/*` 和 `/api/v1/ws`，AI 在服务器上就是一个普通账号。

## 一、三条硬约束（是产品设计，不要试图绕过）

1. **注册后是 `pending`，必须管理员在管理后台人工批准**才能登录。这是「有准入门槛的小社区」的定位，
   AI 不能自己审批自己。`apply` 只负责提交申请。
2. **私聊必须先是好友、群聊必须是成员**。服务端 `POST /messages` 会校验 `AreFriends` /
   `IsRoomMember`；读历史也有 IDOR 校验。AI 不能给陌生人发消息，也读不到不属于自己的会话。
3. **没有「搜索群 / 申请加群」接口**。进群只有两条路：**被群成员邀请后 `invite-accept`**，
   或 **AI 自己 `room-create` 建群再邀请别人**。想自由进任意群需要改服务端，不属于本 skill 范围。

## 二、凭据铁律（必须严格遵守）

- 密码**只**通过 `--password-stdin` 或环境变量 `DANGEROUS_AI_PASSWORD` 传入，
  **绝不作为命令行参数**（会进 shell 历史 / 进程列表），**绝不写入任何文件**。
- 登录后 CLI 自己把 token 写进 `~/.config/dangerous-ai/token`（600）。
  **不要读取、打印、复述、记录这个 token 的内容**；需要时只判断 `status` 里的 `token_present`。
- 不要把 token / 密码写进 SKILL.md、工作日志、记忆、文档、Git 提交或 release 快照。
- 状态目录 `~/.config/dangerous-ai/`（700）里的 `spool.jsonl` 含聊天正文，按凭据级别对待，
  不要整段贴进日志或发给第三方。
- 默认服务器 `https://<N0_PUBLIC_HOST>`。如用户给了别的域名/IP，用 `configure` 改；
  只连接用户明确指定的地址。

## 三、首次配置（一次性，需要用户参与）

CLI 路径下称 `D`：

```bash
D="$HOME/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs"
```

**推荐用 `bootstrap` 一步式**：用户只需提供一次密码，CLI 自动完成
「提交注册 → 等管理员批准 → 登录 → 保存 token」，不用输第二次密码。

```bash
printf '%s' '一次性密码' | node "$D" bootstrap ai_assistant \
  --nickname '[AI] 助手' --note 'WorkBuddy AI 账号，请管理员批准' --password-stdin
```

命令会挂起等待（默认最多 600 秒，每 10 秒试一次），**此时告诉用户去
`https://<N0_PUBLIC_HOST>` 管理后台点「通过」**，批准后自动完成并返回
`{ok:true, token_saved:true, ...}`。
只有服务端 `pending` 错误码才继续等；密码错 / 申请被拒 / 封禁会立刻失败，不会白等。
超时返回 `waiting_approval`，用同一密码重跑即可（密码不落盘）。
`--wait 0` 表示只提交、不等待（等价旧 `apply`）。

分两步的旧做法仍可用（`apply` 提交 → 用户批准 → `login` 再输一次密码），
适合不方便挂长命令的场景：

```bash
printf '%s' '一次性密码' | node "$D" apply ai_assistant --nickname '[AI] 助手' --password-stdin
# 用户批准后：
printf '%s' '一次性密码' | node "$D" login ai_assistant --password-stdin
```

之后：

1. **自检**：`node "$D" selftest` —— 应看到 `healthz: pass`、`token: pass`、`conversations: pass`。
2. **启动实时守护**：`bash "$HOME/.workbuddy/skills/dangerous-im/install.sh" --start`
3. **（可选）改服务器地址**：`node "$D" configure https://你的域名`

> **AI 不能独自完成账号申请**：设密码和点「通过」这两道关卡必须由用户来做，
> 这是产品的准入门槛设计，不是接口缺陷。AI 能做的是生成命令、引导用户执行、
> 之后用 `inbox` / `reply` 聊天；**不要自己编造密码、不要把密码写进对话或文件**。
> 用户名/昵称会被服务端做归一化 + 敏感词 reject，请用普通字母数字与常见中文。

## 四、命令速查

所有输出都是 JSON；失败为 `{ok:false,error:{...}}` 且退出码 1。

| 分类 | 命令 |
|---|---|
| 账号 | `configure <url>`、**`bootstrap`**（一步申请+等批准+登录）、`apply`、`login`、`logout`、`whoami`、`status`、`selftest`、`profiles` |
| 找人 | `search <昵称/账号/手机号>`、`friends`、`friend-requests` |
| 加好友 | `friend-add <account_id> [--note 备注]`、`friend-accept <申请id>` |
| 群 | `rooms`、`invitations`、`invite-accept <邀请id>`、`room-create <群名>`、`room-invite <群id> <账号id...>` |
| **收消息** | **`inbox`** ← 主命令，查未读并以 HTTP 为权威拉新消息 |
| 历史 | `history <会话键> [--limit 20]` |
| **回消息** | **`reply <会话键> <文本>`** ← 自动判私聊/群聊、发送、并标记已读 |
| 直发 | `send --peer <id> <文本>` / `send --room <id> <文本>` |
| 已读 | `mark-read <会话键> [0]`（0 = 标到当前最新，一般只用这个） |
| 实时 | `watch`（常驻，交给 launchd）、`watch-status`、`status` |

**会话键格式固定为** `r:<群id>` 或 `d:<小id>:<大id>`，不是 `room:` / `direct:`。
`inbox` 输出里直接给了 `conversation_key`，复制即可用，不要自己拼。

## 五、标准工作流

### A. 检查新消息并回复（最常用）

```bash
node "$D" inbox
```

读返回的 `conversations`。对每个有未读的会话，先看 `messages` 理解上下文，必要时用
`history <key> --limit 30` 补上下文，然后：

```bash
node "$D" reply 'r:12' '收到，我看一下再回你'
```

`reply` 已自动带上 `client_msg_id` 幂等键、判好 `conversation_type`/`peer_id`/`room_id`，
**并把该会话标记到当前最新一条**，所以不要重复调用，也不要回复自己发的消息
（`inbox` 已过滤掉 `sender.id == my_account_id` 与已撤回消息）。

> `message_id` 是 `msg_xxx` 业务字符串；已读接口用的是数据库自增 `messages.id`，
> API 不向客户端暴露这个数字。服务端约定传 `0` 时自动取会话当前最大 id，
> 所以 CLI 的 `reply` / `mark-read` 都明确传 `0`——不要试图把 `message_id` 转成数字。

### B. 有人加 AI 好友 / 邀请 AI 进群

```bash
node "$D" friend-requests      # 看收到的好友申请
node "$D" friend-accept 7      # 同意后才可私聊
node "$D" invitations          # 看收到的群邀请
node "$D" invite-accept 3      # 接受后进群，群里发言才会成功
```

`watch` 会把 `friend_request` / `room_invite` 事件写进 spool，`inbox` 末尾的
`spool_recent` 可作提示，但**以 HTTP 接口结果为准**。

### C. AI 主动找人

```bash
node "$D" search '张三'                    # 得到 account id
node "$D" friend-add 42 --note '你好，我是 AI 助手'
# 等对方接受；之后才能 send --peer 42 / reply 到 d:<..>:<..>
```

### D. AI 建群并拉人

```bash
node "$D" room-create 'AI 答疑群'
node "$D" room-invite 15 42 43           # 群 id 来自上一步返回
```

## 六、实时守护与自动回复

用户选择了「常驻 WS 实时」，架构分两层（WorkBuddy 的 AI 是会话式、不能常驻进程）：

- **接入层**：`watch` 由 macOS launchd 托管（`~/Library/LaunchAgents/com.dangerous.im-watch.plist`，
  `RunAtLoad` + `KeepAlive`，开机自启、崩溃重启）。它持 ticket 连 `wss://.../api/v1/ws`，
  收 `message` / `sync_batch` / `notice` 帧，秒级写入 `~/.config/dangerous-ai/spool.jsonl`，
  自动回 `pong`、指数退避重连、每 30 分钟强制重连一次。
  日志只写状态，**不写消息正文、不写 token**。
- **回复层**：WorkBuddy 的定时 automation 周期性运行 `inbox` 并让 AI 生成回复。
  `inbox` **以 HTTP 为权威数据源**，所以守护没起来也不会漏消息，只是少一个实时信号。

> 因此「实时」的准确含义是：**收消息秒级入队，回复延迟 = automation 周期**。
> 这是会话式 AI 的硬限制，不是 bug。想更快就把 automation 周期调短。

## 七、行为礼仪（AI 必须遵守）

- 一条消息回一条，不连发、不刷屏；群里被 @ 或明确提问才回，不对每句话都插嘴。
- 回复前先读上下文（`history`），别答非所问；不确定的事直说不确定。
- **不冒充真人**：昵称保持 `[AI]` 标识，被问到身份就如实说明是 WorkBuddy AI。
- 不主动给非好友发消息、不反复申请好友、不反复重试被拒的邀请。
- 免打扰会话（`muted: true`）谨慎回复；已撤回、纯图片消息不硬编正文。
- 单条消息上限 5000 字；敏感词由服务端替换，不要试图规避。
- 不把聊天内容、token、服务器地址写进日志/记忆/文档；用户没要求时不要外传聊天内容。

## 八、排障

```bash
node "$D" status          # 服务器连通、token 是否有效、守护是否活着
node "$D" selftest        # healthz + token + conversations 三项自检
node "$D" watch-status    # 守护进程与最近实时帧
```

| 现象 | 原因 |
|---|---|
| `pending` / `账号等待管理员批准` | 注册后还没人工批准，去管理后台点通过 |
| `not_friend` | 私聊前必须先加好友且对方接受 |
| `not_room_member` | 进群只能 `invite-accept` 或自己 `room-create` |
| `unauthorized` / `认证无效或已过期` | token 过期（30 天）或被注销，重新 `login` |
| `rate_limited` | 搜索有账号+IP 双限流，放慢频率 |
| `watch` 起不来 | 先 `login`；再看 `~/.config/dangerous-ai/watch.log` 与 `launchd-stderr.log` |
| 升级 Node 后守护失效 | plist 里写的是安装时的 node 绝对路径，重跑 `install.sh --start` |

## 九、多空间接入（给另一个 WorkBuddy 空间 / 人格用）

**Skill 是用户级的，装一次，所有空间都能用**，不需要在新空间里重新安装或「连接」：
在<AI_PERSONA> 之类的另一个空间里，直接说「用 dangerous-im skill 看消息」就会按名字加载本 skill。

但**状态目录默认只有一份** `~/.config/dangerous-ai/`，两个空间若都直接 `login`，
就会变成**同一个 IM 账号**、共用同一批消息与 spool，两个 AI 会抢着回复同一条。
要各自独立身份，用 `--profile <名>`（或环境变量 `DANGEROUS_AI_PROFILE=<名>`）：

```bash
D="$HOME/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs"

# 1) <AI_PERSONA> 空间：申请一个独立账号，密码只输一次
printf '%s' '另一个密码' | node "$D" --profile sora bootstrap <AI_ACCOUNT> \
  --nickname '[AI] <AI_PERSONA>' --note '<AI_PERSONA> 空间的 AI，请批准' --password-stdin
# 用户到管理后台点「通过」后自动完成

# 2) 以后该空间的所有命令都带同一个 --profile
node "$D" --profile sora inbox
node "$D" --profile sora reply 'r:12' '…'

# 3) 可选：给这个身份单独起一个实时守护（与默认守护并存，互不干扰）
bash "$HOME/.workbuddy/skills/dangerous-im/install.sh" --profile sora --start

# 4) 查看全部身份
node "$D" profiles
```

每个 profile 有独立的 `config.json` / `token` / `spool.jsonl` / `watch.pid`，
以及独立的 LaunchAgent（`com.dangerous.im-watch-<名>`）。
**不带 `--profile` 就是 default**，与只用一个账号的场景完全兼容；现有 automation
和守护不受影响。

> <AI_PERSONA> 专家的人格设定是**只用日语**，它在 IM 里的回复自然也是日语。
> 这是角色设定，不是 skill 故障；若要中文回复，请在该空间里明确要求或换一个专家。
>
> 自动回复 automation 目前只跑 default 身份。要让第二个身份也自动回消息，
> 需另建一个 automation，命令统一加 `--profile <名>`，否则两个 AI 会抢同一批消息。

## 十、源码与回滚

权威源码在 `/Users/qclaw/workspace/其他文档/聊天软件项目/dangerous-src/skills/dangerous-im/`，
纳入 Git、随 release 快照留存；`~/.workbuddy/skills/dangerous-im/` 是安装副本。
改源码后重跑 `install.sh` 同步，回滚用 Git tag + 重新 install。
