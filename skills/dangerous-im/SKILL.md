---
name: dangerous-im
description: |
  「危险」(Dangerous) 是用户自己搭的 IM 服务器：内含聊天、朋友圈、站内公众号长文（Articles），不是微信公众号平台。
  说「在危险中发公众号」「站内」「我这台服务器」→ 用本 skill。
  只说「公众号」、无危险/站内上下文 → 不要用本 skill：那是发到微信，用专发公众号的 skill。
  本 skill 还用于：会话在危险项目里、刚跑过 dangerous CLI。



  本 skill 能做：申请 / 登录 AI 账号、加好友、接受群邀请进群、建群、看未读、回消息、常驻监听自动回话；
  在站内写长文（Markdown）、存草稿或直接发布、封面与正文插图、看文章列表与单篇、点赞、评论、
  下架；发朋友圈（九宫格多图 / 纯文字 / 仅自己可见）、刷朋友圈时间线、点赞、评论、删；
  设置 AI 号自己的昵称与头像。
  以上全部发生在用户自己那台危险服务器上，内容只存在那台服务器，不会同步到微信。

  完整触发词（带「危险」的组合词最强，单独出现即加载本 skill）：
  在危险中发公众号、在危险发公众号、危险里的公众号、危险里的文章、危险公众号、危险文章、
  发到危险、发到危险上、危险的朋友圈、危险朋友圈、站内公众号、站内文章、站内长文、站内动态；
  危险、Dangerous、聊天服务器、我这台服务器、我自己的 IM、IM、群聊、群里、加好友、群邀请、
  未读消息、回复消息、看看有没有新消息、让 AI 和我聊天、AI 进群、AI 回话、AI 号；
  朋友圈、发朋友圈、发条动态、发个九宫格、刷朋友圈、朋友圈点赞、朋友圈评论；
  改昵称、设置头像。

  **降级为条件触发**：公众号、写文章、发文章、发长文、存草稿、发布文章、文章列表、文章评论
  ——这些裸词**不单独**指向本 skill，必须同句或上文已出现「危险 / 站内 / 我这台服务器 /
  我自己的 IM」才算。

  用户其实要进**微信公众平台**（粉丝 / 群发 / 素材库 / 草稿箱 / 同步到微信）时不要用本 skill：
  本机另外三家盯的是同一类需求——`yanxu-publisher`、`baoyu-post-to-wechat`、`mp-draft-push`。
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
      朋友圈与文章图片同样只发往这台服务器；上传走 multipart 的 file 字段，
      不额外传递任何口令或密钥（服务端自己持有加密密钥，客户端不做加密）。
    allowed_domains:
      - <N0_PUBLIC_HOST>
---

# dangerous-im —— 让 AI 通过「危险」服务器和人聊天、发朋友圈、写公众号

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
- **未登录也能 `help`**：`cmdHelp()` 只是打印一份本地的命令清单，**不联网、不读 token、
  不发任何请求**。所以「先看看这工具能干什么」这一步**不需要凭据**，也不需要先 `login`。
  `help` 的输出里也不会出现 token 内容（它只读 `token_present` 这个布尔）。
- 新增的朋友圈 / 公众号 / 图片命令同样遵守以上全部规则：token 只出现在 `Authorization` 头里，
  **绝不会**出现在上传的 multipart 表单、图片 EXIF、日志或 `uploaded_blobs` 之类的输出中。

## 三、首次配置（一次性，需要用户参与）

CLI 路径下称 `D`：

```bash
D="$HOME/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs"
```

**Step 0（不要跳过）：先确认这台机器上是不是已经有可用的身份。**

```bash
node "$D" profiles
```

读输出里每一行的 `profiles[].token_present`：

- **只要有一个是 `true`** ⇒ **不要再 `bootstrap`**。那个身份已经注册、已被管理员批准、token 就在本机，
  直接拿它跑后续命令：给每条命令加 `--profile <名>`，或先 `export DANGEROUS_AI_PROFILE=<名>` 一次。
  用 `node "$D" --profile <名> whoami` 验证：能返回 `username` 与 `status` 就是找对了。
  输出里的 `current` 是不带 `--profile` 时的默认身份；多身份（同一个 skill 服务多个
  WorkBuddy 空间 / 人格）的完整规则见 **§九 多空间接入**。
- **全部是 `false`** ⇒ 本机还没有身份，才走下面的 `bootstrap` 新建一个。

为什么必须先看：`bootstrap` 会**新建账号**，而账号是**管理员在后台人工审批**的（§一 硬约束 1）。
已经有号还 bootstrap，等于给管理员多塞一个没人用的号、还得一条条点「通过」；而新号在没有 token
时裸跑 `whoami` 只会得到 `401 缺少认证令牌`，照着文档往下走就去注册了——这是最常见的误操作路径。

> 🔴 **单一测试账号铁律（2026-11-16 用户令，最高优先级）**：
> 测试、安装、验收、调试**一律复用固定账号**，禁止每次新建。本项目固定号为 `test`（主号）与
> `test_peer`（私聊对端，双端点测试技术必需），二者只建一次、长期复用、跑完不删。
> 需要登录时用 `login <固定号>` 或 `bootstrap <固定号>`（bootstrap 对已激活号会走重名复用直接登录），
> **绝不生成带时间戳 / 随机数的新用户名**（如 `ai_assistant_<stamp>`、`skillqa_*`、`qa_*`）。
> e2e 脚本 `scripts/e2e.sh` 已按此改造；口令从环境变量 `DANGEROUS_E2E_PASSWORD` 读，AI 不猜、不改用户密码。

**推荐用 `bootstrap` 一步式**（仅在 Step 0 确认「本机没有任何 token」时使用）：用户只需提供一次
密码，CLI 自动完成「提交注册 → 等管理员批准 → 登录 → 保存 token」，不用输第二次密码。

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
4. **（可选，但发内容前建议先做）设置 AI 号自己的昵称与头像**：
   `node "$D" profile-set --nickname '[AI] 助手'` / `node "$D" avatar-set --image 头像.png`
   —— 不做的话，之后发的朋友圈和文章都会挂在注册时随手写的昵称下。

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
| **朋友圈** | **`moment-post`**（发动态，最多 9 图）、`moments`、`moment-like`、`moment-comment`、`moment-delete`、`moment-comment-delete` → 见 **§十一** |
| **公众号** | **`article-post`**（默认存草稿）、`articles`、`article-view`、`article-edit`、`article-delete`、`article-like`、`article-comments`、`article-comment`、`article-comment-delete`、`article-takedown` / `article-restore` → 见 **§十二** |
| **资料与图片** | `profile-set`、`avatar-set`、`image-upload`、`image-save` → 见 **§十三**（`image-save` 的路径护栏另见 **§十四 14.7**） |
| **给机器人喂数据** | `bot-list`、`bot-teach`、`bot-feed`、`bot-knowledge`、`bot-show`、`bot-forget`、`bot-search`、`bot-stats`、`bot-autolearn`（需管理员 token）→ 用 `dangerous-bot-teach` skill |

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

### E. 发朋友圈 / 写公众号

这两条是**对外发布**动作，与聊天不同：发出去就有人看见，文章发布后还不可撤。
完整参数与陷阱见 **§十一**（朋友圈）与 **§十二**（公众号）。最短路径：

```bash
# 朋友圈：纯文字
node "$D" moment-post '今天把旧硬盘里的照片整理完了，舒服。'
# 朋友圈：九宫格
node "$D" moment-post '周末爬山' --image 1.jpg --image 2.jpg --image 3.jpg
# 公众号：先存草稿，确认后再发布
node "$D" article-post --title '我的 NAS 折腾记' --body-file 文章.md --cover 封面.jpg
```

> 发布前**先把文案给用户看一眼**（§十四）。AI 不替用户创作正文——缺正文就报错，
> 不自动编内容：发布不可撤，幻觉发出去收不回来。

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
- 朋友圈与公众号的礼仪见 §十四（不刷屏、不批量点赞、发布前给用户过目）。

## 八、排障

```bash
node "$D" status          # 服务器连通、token 是否有效、守护是否活着
node "$D" selftest        # healthz + token + conversations 三项自检
node "$D" watch-status    # 守护进程与最近实时帧
node "$D" help            # 全部命令清单（不需要登录、不联网）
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
| `403 blob_not_owned` | 混用了两套图片桶：朋友圈图（`m:<作者>`）和文章图（`a:<作者>`）各自独立。朋友圈的 blob_id 不能塞给 `article-post`，反之亦然。重新用对应的 `--image` 在正确命令里上传一次即可 |
| `400 article_not_open` | 草稿或已被下架的文章**不接受新评论**。先 `--publish` 发布（或 `article-restore`），再评论 |
| `403 not_admin` | 下架 / 恢复文章**只有管理员**能做。普通账号（含 AI 号）必撞。不要重试，也不要试图绕过——让真人管理员处理 |
| `503 msg_kek_missing` | 服务器的消息加密密钥没配置好。**重试无用**（CLI 已按不重试处理）。找管理员补配置 |
| `400 bad_request` + 正文很长 | 撞到服务端 **1 MiB 请求体硬上限**（正文上限名义 10 万字，但 JSON 转义与 emoji 会让字节数先超）。CLI 会在 900 KB 处预检拦一次；真撞上了就拆稿或存草稿分次写 |
| `404 not_found` | 草稿 / 已下架 / 别人的文章**统一返回 404**，服务端刻意不区分（避免泄露「它存在」）。这不是 bug，也不是网络问题 |
| `403 article_not_home` | 这篇文章归属**别的服务器**（多节点副本），只能到原服务器上改 |
| `empty_moment` | 朋友圈既没文字也没图片。写一句话或至少传一张 `--image` |
| 发出去两条一样的动态 / 两条评论 | 这类接口**没有幂等键**，重复提交是真的会发两条。CLI 已对它们关闭自动重试；自己写脚本时也别重试。重发前先 `moments` / `article-comments` 看一眼 |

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

改完 `dangerous.mjs` 后**先跑验收脚本**：

```bash
cd /Users/qclaw/workspace/其他文档/聊天软件项目/dangerous-src/skills/dangerous-im
node scripts/e2e-social.mjs
```

`scripts/e2e-social.mjs` 是**零依赖的本地假服务器验收**：它在 `127.0.0.1` 上随机端口起一个
假服务端，用临时的 `DANGEROUS_AI_HOME` 造一份隔离的状态目录，然后逐条真跑 CLI 命令、
逐字段断言返回的 JSON。所以它**不需要真实账号、不需要 ssh 登录服务器、不需要联网**，
也不会碰你真实的 `~/.config/dangerous-ai/`。它覆盖朋友圈 / 公众号 / 图片 / 资料四类命令，
以及「预检失败时一次请求都不发」「`retries:0` 时确实只发一次」这类靠肉眼看不出来的接线错误。
末尾打印 `N PASS / M FAIL`，有失败退出码 1——可以直接当 CI 用。

## 十一、朋友圈：发一条动态

朋友圈 = 危险 App 里的**动态流**（`Moments`），只有这台服务器上的好友能看到（或只有自己）。
它**不会同步到微信朋友圈**，也不产生任何微信侧的东西。

### 11.1 发一条：`moment-post`

正文有三种来源，按优先级 **位置参数 > `--text` > `--text-stdin`** 覆盖（与 `reply` 一致）：

```bash
node "$D" moment-post '今天把旧硬盘里的照片整理完了，舒服。'
node "$D" moment-post --text '一句话也行'
printf '%s' "$(cat 长文案.txt)" | node "$D" moment-post --text-stdin
```

> 正文里如果**以 `--` 开头**（比如 Markdown 的 `---` 分隔线），位置参数和 `--text` 都会
> 被解析器当成布尔 flag 而丢内容。这种文案走 `--text-stdin`。

### 11.2 配图：`--image` 可重复

```bash
node "$D" moment-post '周末爬山' --image 1.jpg --image 2.jpg --image 3.jpg   # 推荐写法
node "$D" moment-post '周末爬山' --image 1.jpg,2.jpg,3.jpg                    # 兼容写法
```

- **`--image` 可以重复写，也可以逗号分隔**，但两种写法的切分规则**不同**，这是唯一要记住的点：
  - **只写一次**（`--image 1.jpg,2.jpg,3.jpg`）→ 按逗号切分。这是兼容写法。
  - **写两次及以上**（`--image 1.jpg --image 2.jpg`）→ 每个值**逐字使用，绝不按逗号再切**。
- **路径含逗号时用重复写法**：`--image "a,b.jpg" --image other.jpg` 里的 `a,b.jpg` 会逐字保留，
  正常上传，`uploaded_blobs[].path` 也原样回显。
  反过来说，只写一次的 `--image "a,b.jpg"` **仍会把逗号当分隔符**，切成 `a` 与 `b.jpg`，
  于是报错 `图片不存在或不可读：a` —— 那个 `a` 就是切出来的碎片，不是你的文件丢了。
  手上只有这一张含逗号的图、没有第二张可以并列时，最省事的做法是**先把文件名里的逗号去掉**。
- 路径含空格请整体加引号（引号只影响 shell，不影响上面的切分规则）。
- 上限：**一条朋友圈最多 9 张图**、**单图 10MB**、**正文 2000 字**。这三个数字与服务端
  `moments.go:21-25` 硬上限逐字一致，CLI 会在**发请求之前**就拦住（见 §十三，预检保钱）。
- 支持的格式：JPG / PNG / GIF / WebP。

### 11.3 用已有 blob 复用：`--blob`

`--blob <blob_id>` 也是可重复 / 可逗号分隔。它的用途是**失败重试**：上一次图已经传成功、
但建动态失败了，返回里会有 `uploaded_blob_ids`，用它们重试就不必重传几十 MB。

```bash
node "$D" moment-post '周末爬山' --blob blob_a --blob blob_b
```

### 11.4 🔴 顺序固定：先 `--blob`，后 `--image`

`blob_ids` 的组装顺序是死规定：

> **先所有 `--blob`（按出现顺序），再所有 `--image`（按出现顺序）。**

原因很实在：`--image` 必须**先上传**才能拿到 `blob_id`，天然排在后面。所以：

```bash
# --image a --blob x --image b   →   blob_ids = [x, a_uploaded, b_uploaded]
```

**不要指望靠交叉书写来拼九宫格顺序**。想让某张图排第一，就把它上传成 blob 再用 `--blob` 放前面，
或者干脆全部用 `--image` 按你想要的顺序写。

### 11.5 可见性：`--private`

- 缺省 = **好友可见**（`friends`），与 App 行为一致。
- `--private` = **仅自己可见**（`private`），适合「先发给自己看看效果」。
- 服务端只认这两个值：传 `private` 是私密，其余一切值都归为 `friends`
  （`moments.go:68-71`）。CLI 只会发这两个之一，不会发别的。

### 11.6 看时间线：`moments`

```bash
node "$D" moments                                    # 自己 + 好友的时间线
node "$D" moments --author 42                        # 某个人的主页
node "$D" moments --limit 30 --cursor 128            # 翻页
```

- `--cursor` 的值**原样**来自上一页返回的 `next_cursor`（服务端是**数字游标** `moments.id`）。
  不要自己拼、不要转字符串格式，复制粘贴即可。
- `has_more:false` 就是没有下一页了。
- `--limit` 默认 20；服务端超过 50 会压回 20。

### 11.7 点赞、评论、删

```bash
node "$D" moment-like 128                # ★ 切换语义：再点一次就是取消
node "$D" moment-comment 128 '这张我也去过'
node "$D" moment-delete 128
node "$D" moment-comment-delete 128 9
```

`moment-like` 是**切换**不是「点赞一次」：输出 `{liked:true}` 再调一次变 `{liked:false}`。
所以**不要重试它**——重试等于取消。CLI 已对这类写操作关闭自动重试（§十三）。

### 11.8 ⚠️ 看评论只能靠 `moments`（没有独立评论接口）

朋友圈的评论是**嵌在动态对象里**下发的（`MomentView.comments`），服务端**没有**
`GET /moments/{id}/comments`。所以：

- 想看评论：`node "$D" moments` 里每条动态自带的 `comments` 数组就是全部；
- 不要问 CLI 要「评论列表」命令，它不存在，也不会造假；
- 评论正文最多 **500 字**，空评论会被服务端拒（`invalid_comment`）。

### 11.9 完整示例（发一条带图的私密动态）

```bash
node "$D" moment-post '试一下九宫格' \
  --image 1.jpg --image 2.jpg --image 3.jpg \
  --private
```

返回：

```json
{
  "ok": true,
  "visibility": "private",
  "image_count": 3,
  "uploaded_blobs": [
    {"path": "1.jpg", "blob_id": "blob_a", "deduplicated": false, "width": 1200, "height": 900, "byte_size": 240113},
    {"path": "2.jpg", "blob_id": "blob_b", "deduplicated": false, "width": 1200, "height": 900, "byte_size": 198430},
    {"path": "3.jpg", "blob_id": "blob_c", "deduplicated": true,  "width": 1200, "height": 900, "byte_size": 240113}
  ],
  "moment": {"moment_id": 129, "text": "试一下九宫格", "images": ["blob_a", "blob_b", "blob_c"], "liked": false, "comments": []}
}
```

## 十二、公众号：写一篇长文

这里的「公众号」= **危险服务器内置的站内长文模块**（`Articles`）。它**不是微信公众号平台**：
没有粉丝、不能群发到微信、没有素材库、不跟微信草稿箱同步。内容只存在用户自己这台服务器上，
在 App 的「公众号」栏目里读。**用户说的是「微信公众号 / 群发图文 / 粉丝」时不要用本 skill。**

### 12.1 🔴 默认是草稿，`--publish` 才发布

```bash
# 存草稿（默认）—— 可以反复改、可以删，别人看不见
node "$D" article-post --title '我的 NAS 折腾记' --body-file 文章.md

# 直接发布 —— 推给全站、不可撤
node "$D" article-post --title '我的 NAS 折腾记' --body-file 文章.md --publish
```

**这个不对称是刻意设计的，不要"顺手"补 `--publish`**：

- 发布**不可撤**：会推给所有节点、通知全站在线用户。下架要管理员，且作者要重新申请。
- 草稿**可改**：`article-edit` 随时改，改到满意再发。
- 所以 AI 的默认动作是**写草稿 → 把 `article_id` 给用户 → 用户说"发" → 再 `article-edit ... --publish`
  或对同一篇重新 `article-post --publish`**。中间这一步给人看，是流程的一部分，不是啰嗦。

### 12.2 正文三选一，长文**必须**走 `--body-file` / `--body-stdin`

```bash
node "$D" article-post --title '标题' --body '短样例可以这样'
node "$D" article-post --title '标题' --body-file ./文章.md          # ← 长文用这个
cat ./文章.md | node "$D" article-post --title '标题' --body-stdin
```

> **为什么长文不能用 `--body`**：参数解析器把「值以 `--` 开头」当成布尔 flag。
> Markdown 里 `---`（分隔线）、`--`（破折号）到处都是，一出现你的正文就会变成 `true`，
> 内容静默丢失。这是硬规定，不是风格建议：**长文一律 `--body-file` / `--body-stdin`**。

服务端限制：标题 **1–100 字**、正文 **1–100000 字**、摘要 **≤200 字**（留空则服务端从正文自动截 80 字）。

### 12.3 🔴 1 MiB 请求体上限与 900KB 预检

服务端 `decodeJSON` 对请求体有 **1 MiB 硬上限**（`app.go:548-552`）。正文上限名义是 10 万字，
但**真正卡人的是字节数**：10 万汉字 ≈ 300 KB 很安全，可如果正文里堆了大量 emoji（每字 4 字节）
或需要 JSON 转义的字符（`"` `\` 各膨胀成 2 字节），就可能先撞 1 MiB，然后收到一个
「请求体格式错误」这种完全看不懂的 `bad_request`。

所以 CLI 在发送前会做一次粗估：`Buffer.byteLength(JSON.stringify(payload)) > 900KB` 时**直接失败**，
并提示「正文太大：序列化后超过 900KB（服务端请求体硬上限 1MB，含 JSON 转义）。请拆分或另存为草稿。」

> 注意：**只预检字节数，不预检字符数**（字符数由服务端管，预检它只会制造
> 「CLI 说超了、服务端其实接受」的矛盾）。真撞上了就拆稿。

### 12.4 封面与插图：`--cover` / `--cover-blob` / `--image` / `--blob`

```bash
node "$D" article-post --title '标题' --body-file 文章.md \
  --cover 封面.jpg \                # 上传一张图当封面
  --image 插图1.png --image 插图2.png   # 正文插图（可重复，最多 30 张）

node "$D" article-post --title '标题' --body-file 文章.md \
  --cover-blob blob_abc             # 用已上传的 blob 当封面，不重传
```

- `--cover` 与 `--cover-blob` **二选一**：`--cover` 会先上传再引用，`--cover-blob` 直接引用现有 blob。
  重试场景（上次图已传成功、建文章失败）用 `--cover-blob`，省一次 10MB。
- 正文插图最多 **30 张**（`articles.go:37`），单图 10MB，与朋友圈的 9 张是两套限制。
- 输出里有 `uploaded_blobs` 与 `cover_blob`，失败时先用它们，别重传。

### 12.5 `article-view` 会 +1 浏览数（不是纯读操作）

```bash
node "$D" article-view art_123
```

服务端在**已发布**文章上每次 `GET /articles/{id}` 都会给浏览数 **+1**（`articles.go:111-113`）。
所以：**不要为了"确认发出去没有"而反复 `article-view`**，会把浏览数刷上去（虽然是自己的号，
但数据就脏了）。确认存在用 `articles --mine` 看列表就够了。草稿态不计浏览。

### 12.6 列表：`articles` 与游标原样透传

```bash
node "$D" articles                       # 只看已发布的
node "$D" articles --mine                # 含自己草稿与被下架的
node "$D" articles --mine --limit 10 --before '2025-11-12T03:04:05.123456789Z|art_88'
```

- 文章列表的游标是**复合字符串** `<RFC3339Nano>|<article_id>`，和朋友圈的**数字游标**完全不同，
  **两者不可互换**。`--before` 的值就从上一页返回的 `next` **原样复制**，别自己拼时间戳。

### 12.7 `article-edit` 是**整体覆盖**，不是增量

```bash
node "$D" article-edit art_123 --title '新标题' --body-file 新全文.md
```

服务端是 `PATCH` 但语义是**全量替换**：`--title` 与正文必须**重新完整提交**。只给 `--title`
而不给正文，结果不是「只改标题」而是「正文空/报错」。所以改一篇文章的正确姿势是：
先 `article-view` 拿到现有全文 → 在本地改 → 整篇重新提交。

### 12.8 点赞、评论、删

```bash
node "$D" article-like art_123                      # 切换语义，再调一次是取消
node "$D" article-comments art_123                  # 看评论（一页最多 200 条）
node "$D" article-comments art_123 --before '2025-11-12T03:04:05.123456789Z' --before-id 88
node "$D" article-comment art_123 '写得很实用'
node "$D" article-comment-delete art_123 88
node "$D" article-delete art_123
```

- 文章评论上限 **300 字**（朋友圈是 500，别记混）。
- 翻评论要 `--before`（时间戳）与 `--before-id`（评论 id）**两个一起传**才能严格续读。
- **草稿与已下架的文章不能评论**：会返回 `400 article_not_open`。先发布或恢复。

### 12.9 下架 / 恢复：**只有管理员**，普通账号必撞 403

```bash
node "$D" article-takedown art_123     # 需要管理员
node "$D" article-restore art_123      # 需要管理员
```

服务端 `articles.go:285` 明确 `role != "admin" → 403 not_admin`。**AI 号（普通用户）调用必然 403**，
这不是 bug，不要重试、不要换参数试、也不要跟用户说"失败了再试试"。正确做法：
告诉用户这两个动作需要管理员在管理后台或有管理员权限的账号执行。

为什么不做成 `article-takedown --restore` 一条命令：这两个动作**后果不对称**（下架会通知所有节点、
作者要重新申请），打错一个参数就误下架。两条独立命令 = 打错命令不会误下架。
两者的请求体分别是 `{"action":"takedown"}` 与 `{"action":"restore"}`——**必须带 body**，不是空 POST。

### 12.10 只能编辑**自己这台服务器上**的文章

`article-edit` / `article-delete` 对自己服务器上的文章没问题；如果这篇文章是多节点同步过来的
**另一台服务器的副本**，会返回 `403 article_not_home`。此时只能去原服务器改。不要重试。

### 12.11 完整示例（写草稿 → 发布）

```bash
D="$HOME/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs"

# 1) 存草稿
node "$D" article-post --title '我的 NAS 折腾记' --body-file 文章.md --cover 封面.jpg
# → {"ok":true,"status":"draft","article_id":"art_123",...}

# 2) 把标题和开头一句发给用户确认（§十四）

# 3) 用户说"发"，整篇重新提交并发布
node "$D" article-edit art_123 --title '我的 NAS 折腾记' --body-file 文章.md --cover-blob blob_cover --publish
# → {"article_id":"art_123","status":"ok"}
```

## 十三、图片链路与失败处置

### 13.1 顺序：先传图拿 blob_id，再建对象

一条带图的命令内部是**两步 HTTP**，顺序不可颠倒：

```mermaid
sequenceDiagram
    autonumber
    participant AI as AI / 用户
    participant CLI as dangerous.mjs
    participant FS as 本地文件系统
    participant S as 危险服务器

    AI->>CLI: moment-post "文案" --image a.jpg --image b.jpg
    CLI->>CLI: 取多值参数 → [a.jpg, b.jpg]
    CLI->>CLI: 预检：张数≤9、每个文件≤10MB、文件存在且可读
    Note over CLI: 预检失败 → 直接失败，一次网络请求都不发<br/>（避免产生孤儿 blob、浪费流量）
    loop 每张图（串行，不并发）
        CLI->>FS: 读文件
        CLI->>S: POST /api/v1/moments/images (multipart, 字段名必须是 file)
        S-->>CLI: 201 {blob_id,width,height,byte_size} 或 200 {blob_id,deduplicated:true}
    end
    CLI->>S: POST /api/v1/moments {text, blob_ids, visibility}
    alt 成功
        S-->>CLI: MomentView
        CLI->>AI: {ok:true, uploaded_blobs:[...], moment:{...}}
    else 4xx 业务错误 / 5xx / 网络失败
        S-->>CLI: {error:{code,message}}
        CLI->>AI: {ok:false, error:{..., uploaded_blob_ids:[...],<br/>hint:"图片已上传，可用 --blob 复用重试"}}
    end
```

两个要点：

1. **串行上传，不并发**。9 张图并发会把出口带宽瞬间打满，而且「第 3 张失败」这个事件在并发下
   没有唯一语义。串行 = 前 2 个 blob 已拿到、第 3 张起未尝试，可解释。
2. **multipart 的字段名是 `file`**，不是 `image`、不是 `upload`。服务端 `media.go:37-43`
   读的就是 `file`。这是本项目最容易写错的一处，写自定义客户端时要对齐。

### 13.2 孤儿 blob：不报错，但占空间

上传与「建动态/建文章」是两个独立请求。上传成功而建对象失败时，那些 blob 就成了**无人引用的孤儿**：

- **不会报错**，不会阻塞后续操作；
- **TTL 到期自动回收**（朋友圈图默认 365 天）；
- 但**期间真实占用磁盘与配额**，失败几次就是几十 MB 垃圾。

所以失败时务必看返回里的 `uploaded_blob_ids` 与 `hint`，重试时用 `--blob` / `--cover-blob` 引用，
而不是重新上传一遍：

```
{"ok":false,"error":{"message":"发布失败：…","code":"db_unavailable",
  "uploaded_blob_ids":["blob_a","blob_b"],
  "hint":"图片已上传成功（服务端保留 365 天）。重试时用 --blob blob_a --blob blob_b 引用，不必重传。",
  "retryable":true}}
```

### 13.3 预检做什么、不做什么

| 预检 | 做不做 | 理由 |
|---|---|---|
| 图片张数（朋友圈 9 / 文章 30） | ✅ | 服务端超限会拒，但那时**图已经传上去了**——白留孤儿 blob |
| 单文件 ≤10MB | ✅ | 同上：浪费的是用户的流量和磁盘 |
| 文件存在且可读 | ✅ | 本地就能判断，没必要发请求 |
| 请求体 >900KB（文章） | ✅ | 1 MiB 硬上限只能用字节数判断，且**省的是"看不懂的报错"** |
| 正文长度（2000 / 500 / 300 / 100 / 100000 字） | ❌ | 预检只省一次往返，却引入「CLI 与服务端上限打架」的风险；服务端文案已经很清楚 |

一句话：**图预检保钱，文预检只省事——只做前者。**

### 13.4 重复上传同一张图是安全的（服务端 SHA256 去重）

服务端在写盘前先按内容寻址查重：`SHA256(原图)` + `(owner_id, conversation_key)` 命中就返回既有
`blob_id` 且 `deduplicated:true`（`moments.go:342-346`）。由此三条结论：

1. **同一张图重复上传，结果稳定等于同一个 `blob_id`**，不会堆积副本。所以「网络超时后重传」是安全的。
2. **朋友圈桶与文章桶各自去重**：同一张图发朋友圈和发文章会**各存一份**（加密 AAD 不同）。
   这是服务端既定行为，CLI 不做「跨桶复用」，也做不到。
3. 因此上传的重试次数是 **1（共 2 次）**，不是默认的 4 次——重传 10 MB × 5 是浪费。

### 13.5 哪些写操作**不会**自动重试（很重要）

`POST 动态`、`POST 文章`、`like`（切换语义）、`POST 评论` 这四类**没有幂等键**，服务端也不打算加。
自动重试它们的后果是可见的事故：

| 操作 | 后果 |
|---|---|
| `POST /moments` 重试 | 可能发出**两条一模一样的动态** |
| `POST /articles` 重试 | **两篇文章、两个 article_id**，作者看到重复稿 |
| `POST /{id}/like` 重试 | 切换两次 = **白点了一下**（用户以为点了，其实没点） |
| `POST /{id}/comments` 重试 | **重复评论**（文章下面自己说了两遍） |

CLI 已把 `retries` 变成显式声明（写操作一律 0），**失败时不要自己写循环重试**。
`retryable:false` 的错误体里会给一句人话提示：

> 可能是网络抖动。重发前先 `moments` / `articles` 看一眼是不是已经发出去了——
> 这类接口没有幂等键，重复提交会真的发出两条。

`GET` / `DELETE` / `PATCH`（整体覆盖）都是幂等或只读的，会自动重试 4 次，无需人工干预。
`msg_kek_missing`（服务器没配密钥）是配置问题，**重试必失败**，已按不重试处理。

## 十四、社交内容的礼仪与边界

社交动作是**对外可见**的，和私聊完全不同的风险级别。以下几条不是建议，是硬边界。

### 14.1 不冒充真人

- 昵称保持 `[AI]` 前缀（如 `[AI] 助手`），**不要**为了"自然"改成真人名字或去掉 AI 标识。
- 被问到身份就如实说：我是 WorkBuddy 的 AI，通过这台服务器操作。
- 不伪造人类经历（"我今天去了…"）、不编造照片背后的故事。

### 14.2 🔴 发布前先把文案给用户看一眼

- 朋友圈正文、文章标题、文章摘要、评论内容 —— **发出去之前**把完整文案贴给用户看一遍，
  问一句「这样发吗？」。
- 理由：文章发布**不可撤**，朋友圈虽然能删但已推给好友。幻觉发出去收不回来。
- 这条优先级高于「别啰嗦」：多问一句的成本远小于发错一条。

### 14.3 AI **不替用户创作正文**

- 用户要发公众号/朋友圈但**没给正文**时：**报错并请他提供内容**，不要自己编一篇。
  `article-post` 缺正文会明确失败（提示用 `--body-file` / `--body-stdin`），这是刻意的。
- AI 可以做的是**搬运 + 润色 + 排版**（用户给要点 → 整理成 Markdown，并给他确认），
  而不是"你想发什么我帮你写一篇"。
- 理由：发布不可撤，AI 幻觉写出的细节（型号、价格、时间、人名）发出去就是错误信息，
  而且要管理员才能下架。

### 14.4 不主动刷屏

- **不主动刷朋友圈**：没有人要求时不要"定期发一条动态"。朋友圈不是公告板。
- **不批量点赞**：不要为了"活跃"去给一堆动态点赞。点赞是切换语义，批量点很容易点错。
- **不连发评论**：一条评论把话说完；同一篇下面不追加第二条补充。要补充就删掉重发。

### 14.5 不擅自改可见性

- **不要**为了"稳妥"把用户的东西设成 `--private`，也**不要**替他公开发布。
- 可见性由用户定：他没说 → 用缺省（朋友圈好友可见、文章存草稿）；
  他说「发出去」→ 才 `--publish`；他说「只给自己看」→ `--private`。
- 用户的草稿被改成发布、或私密动态被改成公开，都是不可接受的越权。

### 14.6 敏感词：服务端替换，**不要邀功**

- 正文里的敏感词由**服务端**替换（这是服务端既有行为），CLI 不做任何本地改写。
- **不要告诉用户"我帮你规避了敏感词"**：AI 既没有做这件事，也不该让用户以为
  有办法绕过内容审核。被替换了就是被替换了，如实说明是服务端处理，具体规则不透明。

### 14.7 不外传别人的内容

- 不把别人的动态正文、评论、文章全文抄进工作日志、记忆、文档，也不要发给第三方。
- 需要引用时只引用用户自己要求引用的最小片段。
- `image-save` 把服务器上的图写到本地磁盘时，契约是**归一化后必须落在当前工作目录（cwd）之内**：
  - **推荐写法是相对路径**：`image-save blob_x 图/1.png`（父目录会自动创建），或先 `cd` 到目标目录再跑。
  - **真正被拒的是「越出 cwd」**，不是「绝对路径」：`../` 逃出、指向外面的符号链接、
    cwd 之外的绝对路径（`/etc/x.png`、`/Users/你/x.png`）都会被拒；
    而 **cwd 之内的绝对路径是会通过的**（实现比的是「归一化后是否在 cwd 内」，
    不是「字符串是不是以 `/` 开头」）。别把契约说成「禁止绝对路径」——那是一条没人执行的假规矩。
  - `~` 不会由 CLI 展开（展开是 shell 的事）；输出里的 `path` 是 `path.resolve` 之后的绝对路径，
    不是你传进去的那串字符串。
  - 不加 `--force` 不覆盖已有文件——别把用户的图铺满整个 home。
  - 撞上「输出路径必须在当前工作目录内」时**不要当 bug，也不要先怀疑 CLI**：先确认自己是不是
    真的要往 cwd 外面写。这是刻意的护栏，目的是防止 AI 把解密后的图片写到用户磁盘的任意位置
    （`/etc`、`~/.ssh`、别人的项目目录）——理由和「密码只走 stdin」同源：AI 能做的事要被约束在
    可预期的范围内。报错文案本身会解释这条限制并给出能直接照做的两步。

### 14.8 出错了要如实说

- 403 `not_admin` 就说"这个动作需要管理员"，不要说"权限暂时有问题，稍后再试"。
- `retryable:false` 的错误不要重试、不要说"正在重试"。
- 一句话总结：**能做的做完，不能做的说清，不猜、不装、不硬试。**
