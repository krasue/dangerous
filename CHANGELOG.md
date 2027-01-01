# CHANGELOG

> 格式：每个发布版本一节，倒序。版本号真源在 `VERSION`；打 tag 前必须先更新本文件。

## v0.62.1 — 部署域名支持多公网入口，备用域名纳入部署配置

- `deploy/deploy-origin.sh` 新增 `list` / `add` / `rm` / `check`：主入口仍由 `set` 写入
  `DANGEROUS_API_BASE` 与 `DANGEROUS_VAPID_SUBJECT`，备用访问入口单独记在
  `~/.config/dangerous/deploy-origins`（每行一个裸 origin，首行为主入口），
  不写入任何源码、前端产物或联邦清单。
- 两个公网域名指向同一后端（前端默认 `location.origin`，零硬编码），均可通过
  `/healthz`、首页、`/api/`、`/api/v1/ws`、`/dl/` 正常访问；`check` 带 3 次重试以抵消
  hairpin NAT 抖动。

## v0.62.0 — 全栈去除硬编码部署域名，配置随部署域名单一真源

- 前端内置种子 `web/seed-nodes.json` 清空为 `[]`：默认只有 `location.origin`（随部署域名），
  换域名无需重建；多节点自举由构建期 `DANGEROUS_SEED_NODES` 注入，`seed-source.ts`
  作为唯一真源同时驱动 bundle 与内联 ES5 救援脚本，种子为空时登录页隐藏种子按钮。
- 服务端 `dangerous-vapid` 去掉写死的 subject 默认值，改读 `DANGEROUS_VAPID_SUBJECT`
  环境变量（缺省用 RFC 2606 中性占位）；联邦清单与单测 fixture 去生产域名。
- 安卓客户端 `Prefs.DEFAULT_BASE_URL` 改为空串、设置页提示去具体域名：地址完全由用户填写，
  随部署域名变化，换域名不必重发 APK。
- `dangerous-im` / `dangerous-bot-teach` skill 去掉默认域名与 `allowed_domains` 写死项：
  CLI 由 `configure` 或 `DANGEROUS_BASE` 提供地址，无配置时明确报错，不静默连旧域名。
- 新增 `deploy/deploy-origin.sh`：部署域名唯一真源管理，一键同步 `DANGEROUS_API_BASE` 与
  `DANGEROUS_VAPID_SUBJECT`（带备份、不碰密钥）；`check-live.sh`、`check-autostart.sh`、
  `publish-apk.sh`、`watch-tunnel.sh`、`qa-*.py` 全部去掉硬编码默认域名，改由部署配置推导。

## v0.61.1 — 登录页新增安卓客户端下载入口（2027-01-01；公网入口切换至 chat.lingofstyle.com 后补齐分发）

- 登录卡片内新增「安卓客户端」下载条：版本号、安装包大小与地址全部读 `/dl/latest.json`，
  页面零硬编码域名或 APK 文件名；沿用白袖章 / 微信绿设计语言，登录仍是页面唯一主色大按钮。
- 下载判据复用 `install.ts` 的 `resolveDownloadPlan`（单一真源）：真浏览器直接下载；
  微信 / 安卓老壳 / 原生壳展开可复制地址面板（`ApkDownloadPanel`），含重试。
- 单一真源种子节点配置 `web/seed-nodes.json` + Vite 构建期注入，默认入口 `https://chat.lingofstyle.com`；
  内联救援脚本与源码种子由 `seed-inject.selftest.ts` 逐字互校。
- 修复 `/dl/` 在树莓派 nginx 落入前端 SPA 兜底的问题：显式 `^~ /dl/` 反代后端；
  `latest.json` 的 `url` 改为相对路径，彻底消除旧域名硬编码。

## v0.61.0 — 修复机器人配置的联邦同步白名单（2026-11-18；codebuddy_cli 漏配导致 n1/n2 配置全空）

> **一句话：v0.60.0 把机器人切到 codebuddy_cli，但联邦同步白名单没跟上——n0 下发的配置被
> n1/n2 判"协议非法"整台跳过，导致非权威节点的机器人三表全空、无法本地回话。本版补上白名单。**

- **根因**：`fedsync/bots.go` 的 `validateRemoteBot` 协议白名单只有 openai_chat /
  anthropic_messages / gemini_generate 三种，缺 v0.59 新增的 codebuddy_cli。DB CHECK 与 bot
  store 都支持该协议，唯独同步层拦下 → 对端日志每分钟刷 `协议 "codebuddy_cli" 非法 skipped=1`，
  而 n1/n2 的 bot_profiles / bot_model_slots / bot_personas 三表全空。
- **修复**：同步白名单补 `codebuddy_cli`，与 DB CHECK、bot 包 Protocol* 常量三处对齐。
- **守卫**：新增 `TestValidateRemoteBotAcceptsEverySupportedProtocol`——遍历全部四种合法协议
  必须放行。新增协议时漏改此处会在测试阶段变红，不再等到上线静默失声。
- **影响**：修复后 n1/n2 能拉到完整机器人配置；配合三节点"机器人在收消息节点本地回话"的既有
  架构（无 home_node 限制、联邦复制消息不回触发旁路），登任意节点都能由本机机器人回话，无需改架构。
- **注意**：本版只动同步层，不改配置数据、不动已有密钥；升级后需观察一个同步周期确认配置拉取。

## v0.60.0 — CodeBuddy 大脑真正接管（2026-11-18；桥接第三台机器 · 新版输出解析 · 已切换上线）

> **一句话：v0.59.0 只让 `codebuddy_cli` 协议可用，但 CLI 装在第三台机器 voltaire、
> 机器人节点本机调不到。这一版加 HTTP 桥接模式 + 修 CodeBuddy 2.185 的输出格式，
> 并把 mengziyi 真正切过去 —— 机器人现在由 CodeBuddy 回答。**

- **背景**：用户已在 voltaire（Gentoo，`voltaire.vip.cpolar.cn`）装好并登录 CodeBuddy，
  不用再装、不用 API Key。但机器人大脑在 n0/n1 节点本地触发，跨机器 `exec` 不到 CLI。
- **桥接口**（`deploy/voltaire-brain/brain.js`，部署到 voltaire 控制面板 `/api/brain`）：
  独立 Bearer token 鉴权（不走面板 cookie）、并发上限 2、body/prompt 限长、超时钳制；
  🔴 服务端强制 `--tools ""`，对话正文只走 stdin，客户端无法覆盖工具开关；不记正文日志。
  主 server.js 只加一行 require，原文件备份可回滚。本机 + 公网实测 401/200 两路通。
- **新版输出解析**：CodeBuddy 2.185 的 `-p --output-format json` 输出 **JSON 数组**
  （答案在 `type=result` 元素的 `.result`），不是旧版单对象 `.result`。桥接口兼容两代格式。
- **Provider 双模式**（`provider_codebuddy_cli.go`）：`BaseURL` 以 `http(s)://` 开头 → HTTP 桥接
  （`APIKey` 作 Bearer token）；否则保持本机 exec（v0.59.0 行为）。请求体字段白名单守卫防塞工具开关。
- **切换脚本**（`deploy/use-codebuddy-brain.sh`）：改为走管理 API 写槽位（token 由服务端 KEK 加密），
  支持 `--url/--token` 桥接模式与 `--bin` 本机模式，psql 备份表 + `--rollback`。
- **已切换**：mengziyi(472) 槽1 → `codebuddy_cli` @ `https://voltaire.vip.cpolar.cn/api/brain`，
  模型 `hy4flash`。robots 回复跨节点可见由 v0.58.0 outbox 修复保证（正交）。
- **测试**：桥接模式 11 组行为测试 + 请求体白名单守卫（变异验证：塞 `tools` 字段准确红）；
  brain.js 解析自检 8 项；全量 `go test ./...` 绿、前端 `tsc` 绿。
- **文档**：`docs/CODEBUDDY-BRAIN-SETUP.md` 重写为桥接方案运维手册。

## v0.59.0 — CodeBuddy CLI 可当机器人大脑（2026-11-17；第四种协议族 · 机器人只说话不干活）

> **一句话：给机器人加第四种 Provider —— `codebuddy_cli`，调本机的 `codebuddy -p`
> 代替 HTTP 大模型。收发 / 人设 / 联邦 / 推送全保留，只换「大脑」。**

### 一、接入形态（用户选定）

用户在两种形态里选了「换后端：CLI 当大脑」：保留机器人现有全部机制，只把
「调 DeepSeek」换成「fork 一个 `codebuddy -p`，取 `.result` 当回复」。
不是让 CodeBuddy 连进 IM 当客户端；也不放开 CodeBuddy 的工具能力。

### 二、实现

- `bot/models.go`：新增 `ProtocolCodeBuddyCLI = "codebuddy_cli"`。
- `bot/provider_codebuddy_cli.go`（新）：实现 `Provider` 接口。
  - `exec.CommandContext` 跑 `codebuddy -p --output-format json`，stdin 传对话，
    system 走 `--system-prompt`；解析 JSON 的 `.result` 为答案、`.usage` 为 token。
  - 槽位字段复用：`base_url` = CLI 可执行路径（空=PATH 里的 codebuddy），
    `model` = `--model`（空=CLI 默认），API Key 不用（走 CLI 自身登录态）。
  - 错误映射到既有 `ErrorClass`（未登录→auth / 限流→rate_limit / 未安装→network / 超时→timeout）。
  - 主链路、failover、净化、记账、sendAnswer、联邦复制全部自动兼容，无需改动。
- `provider.go`：工厂 + `ValidProtocols` 加第四族。
- 迁移 `0048_bot_protocol_codebuddy_cli.sql`：动态删旧 CHECK 再加含 `codebuddy_cli` 的新约束
  （不写死约束名，兼容历史库；真库事务验证通过）。
- 前端 `botApi.ts` + `BotModelSlotCard.tsx`：加协议选项，选中后字段标签/占位符按 CLI 语义切换。

### 三、🔴 安全红线（变异验证过）

`--tools ""` 强制禁用 CodeBuddy 全部内置工具 —— IM 消息不可信，绝不能借它驱动服务器
读写文件、执行命令或外联。守卫 `TestCodeBuddyCLIDisablesAllTools` 钉死这一条：
把 `""` 变异成 `"default"` 后守卫准确报错，还原后绿。同时禁止 `-y` / permission-mode 放行。

### 四、测试

新增 `provider_codebuddy_cli_test.go`：行为测试 11 组（args/stdin/解析/usage/错误分类/超时/
非法 JSON/白名单不泄漏 thinking/注册契约）+ 1 个安全守卫；全量 `go test ./...` 绿。
前端 `npm run build` 全绿。

### 五、部署交接（需要用户本人参与）

机器人 `mengziyi`(472) 的 `home_node=0` → CLI 必须装在 **n0 树莓派**（aarch64，官方原生
安装器支持 arm64）。**API Key 只能用户本人从 copilot.tencent.com/profile 取**，AI 不代劳。
完整步骤见 `docs/CODEBUDDY-BRAIN-SETUP.md`；切换脚本 `deploy/use-codebuddy-brain.sh`
（默认 dry-run、`--apply` 生效、带 `--rollback` 和原值备份表）。

> 本次发布只让 `codebuddy_cli` 协议**可用**；是否把一个机器人切过去由用户决定 ——
> 切之前必须先在对应节点装好 CLI 并登录，否则机器人会答不出。

## v0.58.0 — 机器人回复终于能跨节点（2026-11-17；换服务器登录看不到机器人的话 · 回复从未入联邦 outbox）

> **一句话：真人在 A 说的话能在 B 看到，因为发送链路会把消息排进联邦 outbox；
> 机器人的回复只做了「本地落库 + WS/Web Push」，从来没排进 outbox —— 回复只活在 A 的库里。**

### 一、用户报障

在 A 节点登录和机器人对话，换到 B 节点，只看得到自己说的话，看不到机器人的任何回复。
两节点均为 v0.57.0（先核 healthz，排除部署问题）。这是功能缺陷，不是版本不一致。

### 二、根因（结构性缺失，不是判断失误）

| 路径 | 落库 | WS/Push | 入联邦 outbox |
|---|---|---|---|
| 真人消息 `httpapi/messages.go:409` | ✅ | ✅ | ✅ `enqueueFederationMessage` |
| 机器人回复 `bot/service.go:sendAnswer` | ✅ | ✅ | ❌ **从未** |

`bot` 包根本不持有 outbox 依赖：`ChatStore` 只有 `ListHistory / CreateMessage / ListRoomMemberIDs`
三个方法，没有任何 enqueue 能力。加上 v0.49.0 起的守卫钉死了「联邦入库不触发机器人二次回复」
（每个节点都有机器人副本，入库处再触发会双回复），机器人回复**只可能在发生节点 A 产生**，
而 A 又不把它送出网 —— 没有任何机制把回复送到 B。B 端查询/会话判据全部正常，纯粹是「库里没有」。

### 三、修复（复用真人链路，不新开分发）

- `bot` 包新增窄接口 `FederationReplicator func(ctx, convKey, messageID)`（仿 `MessageViewBuilder`，
  避免 bot→httpapi 循环依赖）。`ServiceDeps.Replicate` 注入，`sendAnswer` 在 `CreateMessage`
  **成功之后**调用，参数用**回复自己的 messageID**（不是 trigger 的）。
- `httpapi/federation_msg.go` 导出 `ReplicateMessage`：内部组合 `allPeerNodes` +
  `enqueueFederationMessage`，与真人发送路径逐字同语义（广播给所有邻居，outbox 的重试/
  退避/幂等全复用）。`context.WithoutCancel` 防止机器人异步 ctx 超时连坐入队。
- `cmd/dangerous-server/main.go` 装配 `Replicate: app.ReplicateMessage`。
- 落库失败不广播（否则对端拿到一个本地不存在的 messageID）；nil 未接线 = 单机行为不变。

### 四、为什么不会产生「双回复」

回复广播到 B 后，B 走 `handleFederationMessage` 入库，**不触发** `app.Bot.Enqueue`
（唯一的触发点在 messages.go 本地发送路径，有 `bot_single_reply_guard_test.go` 钉死）。
所以 B 只是多了这条回复的记录，不会让 B 的机器人再答一次。已有守卫全部保持绿。

### 五、测试（行为 + 装配两层，防「测了零件没测装配」）

- `bot/replication_test.go`（行为级，真调 sendAnswer）：私聊回复广播恰好 1 次且参数正确、
  群聊回复也广播、落库失败不广播、未接线 nil 不 panic。
- `httpapi/replication_wiring_test.go`（装配级，源码断言）：main.go 接的是 `app.ReplicateMessage`
  而非空实现、`ReplicateMessage` 真调了 allPeerNodes+enqueueFederationMessage、
  `sendAnswer` 的 `s.replicate` 在落库之后。**变异验证**：把装配改成空函数，守卫准确红在预期行。
- 全量 `go test ./...` 绿；原有「单回复入口」「联邦入库不触发机器人」两条守卫仍绿。

### 六、存量数据

此修复只影响**新产生**的回复。部署前在 A 节点产生的历史机器人回复仍在 A 的库里。
如需补齐，用已有的管理端 `POST /api/v1/admin/federation/backfill`（把本节点原创消息补排进
所有邻居 outbox）—— 机器人回复落库时 `origin_node` 为空，符合补推条件。对端按 message_id
幂等去重，重复补推安全。

## v0.57.0 — 已发（2026-11-16 07:04，双节点，tag `v0.57.0`；永远取不到的图片终于让开队头 · 我的第一条断言是空转的）

> **一句话：一张永远取不到的图，过去会一直占着回源队列的头 20 个位置之一，
> 每 30 秒被重试一次、永远失败，排在它后面的图一次都轮不到。
> 这一版让「放弃」第一次成为一个可查询、可撤销的事实。**

### 一、这一版在做什么

| # | 事项 | 原来的样子 |
|---|---|---|
| P0-2 | 回源失败在库里没有任何状态 | 候选谓词只看 `storage_path = '' AND origin_node IS NOT NULL AND expires_at > now()`，失败的行**完全符合**它，于是下一个 tick 又被捞出来 |

上一版（v0.55.0）修的是「回源从来没成功过」；这一版修的是它的孪生问题：
**回源永远成功不了的那些行，没人让它们闭嘴。**

生产证据（n1 journal）：同一批回源失败从 2026-11-11 起按 5 分钟一条的节奏累积到
**1307 条**，在最后一条之前没有任何一条消失过。而 `ListBlobsMissingBytes` 按
`created_at` 取最老的 20 条 —— 这不是「重试得慢一点」，是**队头的坏消息把整条队伍堵死**。

### 二、四列 + 三处接线（缺一处等于没做）

迁移 `0047_blob_fetch_accounting.sql`（单独上线什么也不会变）加四列：

| 列 | 语义 | 不参与 |
|---|---|---|
| `fetch_attempts` | 失败次数 | **不参与判死** |
| `fetch_first_failed_at` | 第一次失败的时刻，**刻意不随重试刷新** | — |
| `fetch_gave_up_at` | 放弃的时刻；非 NULL = 不再回源 | — |
| `fetch_last_error` | 最近一次错误串，`left(…,300)` 按字符截 | 任何判断 |

三处必须同改：

1. `store/replication.go` 候选谓词加 `AND fetch_gave_up_at IS NULL`；
2. `store/media_meta.go` 的 `ImageBlobRow.Remote()` 对放弃的行返回 `false`；
3. `httpapi/replicator.go` 记账 + 判死 + 汇总（**唯一**写这四列的地方）。

第 2 条容易被当成冗余：候选已经排除了它，`Remote()` 为什么还要判？因为还有一条**侧门** ——
用户点开一张图时 `handleGetImage` 走的是 `Remote()`，不是候选谓词。只改谓词的话，
「放弃」会变成「后台不试、前台还试」，而运维看到的「已放弃」是假的。

### 三、两条阈值，因为两类失败的代价不对称

| 类别 | 判早了 | 判晚了 |
|---|---|---|
| 原因终态（`S2SError` 且 `!Retryable()`，典型 404） | 几乎无代价：源端明说没有 | 日志噪音（被 5 分钟节流压着） |
| 不可判（网络 / 5xx / 401） | **永久缺图**：30 天 TTL 一到行被物理清掉，连复活都没东西可救 | 日志噪音 |

所以终态当场放弃，不可判等满 7 天（`blobGiveUpAfterUnreachable = 7 * 24h`，抄 0043 的
`first_seen_at + 7 天`，同一把尺子）。

**7 天不是保守，是必要**：n0 挂在 cpolar 单点后面，超过 24 小时的断网是现实可能。
按 24h 判死，一次家庭宽带故障就变成一批永久缺失的图，而用户只看到「图片加载失败」。

🔴 我原本给的是 24 小时，工程师改成 7 天，理由写在迁移头里。**我接受，且认为他是对的。**

**为什么不用「失败 N 次就放弃」**：`replTick` 是常量。用次数表达「7 天」等于把策略绑在
tick 间隔上，哪天有人把 tick 调到 5 分钟，同一句「N 次」就悄悄变成另一个时长，
而且没有任何一处会报错。

判据只来自 `S2SError.Retryable()`，**没有再列一遍状态码**。有一档守卫
（`TestBlobFetchAccountingHasNoStatusList`）专门拦「以后有人又抄一份」——
两份清单不一致时，现象是「同一张图在这里判死、在那里重试」，没人查得出来。

### 四、记账只在 replicator 做，复活四列一起清

懒拉路径（用户点开一张图）**一律不写**这四列。理由是「读的人不该改变被读对象的寿命」：
一个人手贱点了几次，就能把一张图判死，是荒谬的。

复活（`store.ReviveBlobFetches`）**四个字段一起清**。只清 `fetch_gave_up_at` 会造出
**半活**状态：下一次失败立刻看到「首次失败在 8 天前」→ 当场再次放弃，运维以为
「复活没生效」，而库里每一列看起来都有值（只是那个值说的是八天前）。
0034 的 `dead_at` / `done_at` 是同一个坑。

复活是**人工动作**，不进自动路径。自动复活会把「20 张坏图占满队头」装回去：
复活 → 立刻失败 → 再放弃，每轮一次请求两条日志，与 1307 条同形。
这条也写成了守卫（`TestBlobFetchAccountingOnlyInReplicator` 里断言 `ReviveBlobFetches`
不出现在任何自动路径）。

### 五、测试与变异（8 条，每条当场恢复）

| 变异 | 结果 |
|---|---|
| 删掉 `AND fetch_gave_up_at IS NULL` | 真库用例红 + e2e 第二轮红（`failed=1 gaveUp=0`） |
| `Remote()` 删掉放弃守卫 | `Remote(1)=true` 红 |
| `COALESCE(first_failed_at, now())` → `now()` | 「被刷新成 0s 前」红 |
| 复活只清一半 | 「半活状态」红 |
| 404 当成可重试 | 归因用例红 + e2e `gaveUp=0` 红 |
| `>` 改成 `>=` | 「正好 7 天不该放弃」红 |
| replicator 不接记账 | 接线守卫红 |
| **懒拉路径写记账** | **第一版全绿 —— 假绿**（见下一段） |

🔴 **最后一条是我自己的用例假绿，我把它留在这里当记录。**

我在 `media.go` 的懒拉失败分支插了一句 `app.recordBlobFetchFailure(...)`，跑了两条用例：
守卫绿、e2e 也绿。两个原因都成立，而且都是同一个毛病 —— **测了零件，没测装配**：

1. e2e 里我调的是 `fetchBlobIntoLocal`，那条断言只能证明「这个函数自己不写」，
   证明不了「handler 不写」。真正的用户路径是 `handleGetImage`（鉴权 → 回源 → 410），
   而变异恰好加在那条路径上。与 v0.55「探针通、生产不通」同一形状。
2. 源码守卫只拦了 store 三个函数的**直接调用**，绕一层包装就能过。能被一行代码
   悄悄绕过的守卫等于没有。

现在 e2e 走 `handleGetImage` 并断言用户面 **410**（源端 404 → `image_expired`；
节点间仍是 404 `not_found`，两个语义不许混），守卫同时拦包装函数的调用点。
改完再跑同一个变异 → 两条都红。

### 六、顺带挖出来的洞

`stored_sha256` 的两条真库用例（`TestStoredSHA256AgainstPostgres` /
`TestListBlobsMissingBytesCarriesStoredSHA`）在**空库**上必撞 23503 外键：
它们直接拿 `owner_id = 1` 插行，而一个刚跑完迁移的库里一个账号都没有。
文件头自己写着「本机没有 PostgreSQL，这些断言从未被执行过」—— 所以这个坑一直没露馅。
**绿 ≠ 验证过**，这句话在四份文件头里写着，这次被真跑证实了。已补 `ensureBlobTestAccount`。

### 七、这一版的边界（不要读成"生产已验证"）

- **生产双节点已上线，但「判死」这条路径在生产上还没被触发过。** 上线后实测：
  n0 `image_blobs` 22 行 / 待补 0 / 已放弃 0；n1 20 行 / 待补 0 / 已放弃 0 /
  `sum(fetch_attempts)=0`；两端启动日志各一条 `dangerous-server listening version=v0.57.0`，
  8 分钟内 0 条 ERROR / panic，`仍有内容只存在邻居上` 0 条。也就是说：
  **生产只能证明「没回归」，不能证明「判死会在该来的时候来」** —— 后者靠 e2e 与真库用例。
  1307 条那个事故本身是 v0.55.0 的摘要判据修掉的（那一版之后待补一直是 0）；
  这一版负责的是「以后再出这种行时，它不会永远占着队头」。
- e2e 两端仍是**同一个进程**里的两个 App（沿用 A-1 / A-3 的边界），验不到进程重启。
- 0047 的 `ALTER TABLE` 取 `ACCESS EXCLUSIVE`。锁等待**没量过**（没有并发压测）；
  别把「拿得到锁」读成「拿锁不伤业务」。两端这次都是**开机即迁**（表只有 20 行）。
- n0 的日志已改为**落盘**（`StandardOutput=append:.../logs/server.log` + logrotate
  copytruncate，细节见 `deploy/fix-node0-logging.sh` 尾部与 `pitfalls.md`）。
  本版发布时这条写的是「用户级 journal 是空的、日志完全不可见」——
  那句话**一半是错的**：日志一直在系统 journal 里（`journalctl -t dangerous` 实测 29425 行），
  是 `journalctl --user` 这个量具找不到 `user-<uid>.journal` 才报 `No journal files`。
  真问题是 Pi OS 把 journald 钉在 `Storage=volatile`（重启即丢）：实测 `persistent`
  改不动 —— 键能解析（`bogus-value` 会报 `Failed to parse`），`systemd-analyze cat-config`
  也显示最后应用的是 persistent，但 strace 证明它启动时**只 stat `/run/log/journal`、
  从不碰 `/var/log/journal`**。排除容器误判、沙箱、磁盘 I/O 之后仍未定因，于是绕开它。
- 客户端下载页仍广告 `0.46.0`（APK 是 WebView 壳，网页随服务端走）。

### 八、发布后补：复活的人工入口（不含在 v0.57.0 二进制里）

这一版给了判死，但「撤销判死」只有 `store.ReviveBlobFetches` 一个方法，而非测试代码
里**零调用** —— 文件头写着「入口是 psql 或运维脚本」，而 `deploy/` 下二十多个脚本
没有一个提 revive。现场只能手敲 SQL，手敲必漏列，漏了 `fetch_first_failed_at`
就会「复活后立刻再判死」，现象是「复活没生效」而库里每一列都有值。

发布后补上 `deploy/revive-blob-fetch.sh`：默认 dry-run、`--apply` 才落库、四列一起清、
自动跳过已过期（`expires_at <= now()`）与已清理（`purged_at`）的行、`--max` 上限 200
且默认 20（一次把几百张坏图塞回队头 = 把这一版修掉的事故装回去）。
守卫 `server/internal/store/revive_script_test.go` **动态比对**两处的 SET 列集合
（不写死列名，加第五列忘了同步就红），四条变异全部红在预期行。

**它不改二进制、不改前端**，所以没有 bump 版本。两端手工放到 `~/dangerous/tools/`（n0）
与 `/opt/dangerous/tools/`（n1），用法见 `deploy/PI-DEV.md` §9。已在两端真库上跑过
`--stats` / `--list`（DSN 自动发现、密码脱敏生效，现状都是已放弃 0）。

## v0.56.0 — 已发（2026-11-16 06:28，双节点，tag `v0.56.0`；学习条目解不开时终于有人说话 · 同一套去重语义曾经有三份）

> **一句话：机器人的知识跨节点复制成功、库里也有那一行，但它在那台机器上永远读不出来 ——
> 而两端的日志里一个字都没有。这一版不改写入语义，只让这件事有声音。**
> 顺带补了一笔债：上一版我建了一个去重表小包，却没发现 httpapi 里早有一份语义等价的，
> 于是把「两处各写一份」的批评亲手变成了「三处各写一份」。

### 一、这一版在做什么

| # | 事项 | 原来的样子 |
|---|---|---|
| P0-1 | 学习条目「已落库但本机解不开」没有任何可见性 | 同步成功、游标推进、摘要日志全绿；召回时 `PickCandidates` 解不开就 `continue` 掉那一条 |

这条不是新发现的 bug，是 v0.55.0 的 A-3 **验出来的**结论：`learning_roundtrip_e2e_test.go`
的 phase 4 把两端 KEK 弄成不同，实测结果是「**拉得下来、解不开、没人知道**」。
当时的判断是「这是一条需要决策的发现，不该顺手修」。这一版只做其中一半：**让它被看见**。

### 二、为什么只做可见性，不改写入语义

落库仍然照旧（不 `continue`、不拒收），三个理由都写在 `fedsync/learning_undecrypt.go` 文件头：

1. **两端 KEK 分叉时整库都解不开**。此时拒收等于把「先同步过来、等密钥修好就能读」
   变成「一条都不同步」，修好之后还要再等一整轮全量。
2. **fedsync 无法判断哪一端是对的**。它只能看见「我解不开」。把无法归因的判断做成
   删除 / 拒绝，是本项目反复踩过的坑（v0.49.1 的 `error_class=unknown` 就是把"猜"写成了结论）。
3. **数据本身没错，错的是密钥**。数据是对的，只是此刻读不出来 —— 与「收到坏数据」是两件事。

### 三、三档归因：`auth` / `key_version` / `cipher_short`

`crypto.Open` 有三条失败路径，**运维处置完全不同**，所以不能合成一个数字：

| reason | 含义 | 处置方向 |
|---|---|---|
| `auth` | GCM 认证失败（两端 KEK 不同 / 密文被搬过 / 篡改） | 核对两端 KEK |
| `key_version` | 密文版本号不在本机 keyring 里（对端已轮换，本机没跟上） | 把新 KEK 配到本机 |
| `cipher_short` | 密文不足 13 字节（版本号 + nonce） | 对端写路径 bug / 字节被截断，**与密钥无关** |

第三条是这一版定下的：`ErrMessageCipherShort` **不并进 auth**。把它记成 auth 会让人去查
KEK，而真因是对端 bug —— 那正是 v0.49.1 那次事故的形状。版本号不去解析错误串，直接读
密文首字节（`cipherVersionByte`），少一处「上游改文案就失效」的脆弱点。

### 四、出口：一个数字 + 三处文字

| 出口 | 内容 | 为什么在这里 |
|---|---|---|
| `PeerResult.LearningUndecryptable` | `json:"learning_undecryptable,omitempty"` | 日志会轮转、会被忽略；**一个能随时读到的数字才有人盯**（与 `FriendPending` 同一个理由） |
| 每轮那一行 INFO 摘要 | 非零时才加 `undecryptable` / `auth` / `key_version`（+ `cipher_short`、`key_versions`） | **不开新行**：日志行数是按「每轮每对端一行」设计的 |
| per-item Warn | `node / bot / item / reason / key_version`，按 `(node,item)` 去重 | 归因到具体哪一条 |
| 读路径 Warn（`learn/store.go`） | 同上去重，按 `(bot,item)` | 那个裸 `continue` 原本是整条链上**唯一完全无痕迹**的失败形态 |

`RunStatus` 顶层**不加**聚合字段：per-peer 是真值，顶层求和是派生数据，两个数迟早会不一致，
而不一致的时候没人知道该信哪个。

🔴 所有告警只打 id 与原因，**绝不打正文 / 标题** —— 那是运营方的知识与真人的记忆，
进了日志就等于绕过了整套加密存储。

### 五、计数与去重是两张账，不能混

- **计数**（`learningSyncStats`）：`undecryptable` 是 `applied` 的**子集**，恒有
  `undecryptable <= applied`（`assertSubset()` 兜着，违反时打一行 `Error` 而不是 panic ——
  同步协程 panic 会带走整轮同步）。它涨的时机只有一处：`case store.LearningApplied`。
- **去重**（`warnonce.Table`）：只回答「这个 key 是不是第一次出现」，**表的长度永远不上报**
  （满 2048 清空；把它当"坏数据总量"读，会在清空之后神秘变小）。

分开放的原因很具体：holdback 会把游标压回第一条 `parent_missing` 之前，**下一轮会把同一批
条目原样重放**。若计数挂在"见过没有"上，这个数字会随"重放了几轮"变化；若告警不去重，
就是 v0.55.0 那 1307 条日志的形状（每轮重试同一条 + 每次都说）。

### 六、去重表：三份实现合成一份（这是上一版留下的债）

上一版我建了 `internal/warnonce`，并在注释里写下「两处各写一份，等于给同一个并发敏感语义
留两个可以各自走偏的实现」。而 httpapi 里**早就有**一份 `blobWarnOnce`（v0.55.0 加的，
语义逐条等价：按 key 去重 / 满即清空 / nil 返回 true / 互斥锁）。于是三处各一份。

漏的原因**我第一次给出的解释是错的**，而错的方式比漏本身更值得记。我当时写的是
「BSD grep 的 BRE 不支持 `\|`」。**本机的 `/usr/bin/grep` 完全支持它**：

```
$ /usr/bin/grep --version
grep (BSD grep, GNU compatible) 2.6.0-FreeBSD
$ printf 'abc\ndef\n' | /usr/bin/grep 'abc\|def'
abc
def                     exit=0
```

真正的原因是：**我用的根本不是一个 grep。** 这个 shell 里 `grep` 走 PATH，落在一个
toybox 上（不是 BSD grep，也不是 GNU grep）：

```
$ command -v grep
/Applications/WorkBuddy.app/…/cli/vendor/shim/brokered-bin/grep
$ grep --version | head -1
toybox 0.8.13 (is not GNU grep 9.0)

$ printf 'abc\ndef\n' | grep 'abc\|def'      # PATH 上的那个
                                        exit=1   ← 零输出。这就是那两次"干净得像不存在"
$ printf 'abc\ndef\n' | grep -E 'abc|def'
abc
def                     exit=0
```

同一条 `grep -rn "blobWarnOnce\|fedBlobDegradedOnce\|newBlobWarnOnce" --include=*.go .`
换成 `/usr/bin/grep` 一次命中 16 处。**所以坏的不是工具，是"我调用的是哪个工具"这件事，
而它从来没有被说出来过。**

教训两条，比原来那句更硬：

1. **「0 命中」有两种原因：真的没有 / 量具看不见** —— 所以「没搜到」永远不能单独当作
   「不存在」的证据。要说「仓库里没有 X」，就把命令和输出一起贴出来（包括**哪一条** grep）。
2. **诊断量具本身也需要一次对照实验**：怀疑 grep 不认某个语法，一行
   `printf 'abc\ndef\n' | grep '…'` 就够了，两三秒。我第一次没有做，于是把"我没看见"
   编成了一个**具体的、听起来很专业的机制**（"BSD grep 不支持 `\|`"）—— 而这条编出来的
   理由写进了提交信息与 CHANGELOG，会变成下一个人相信的"知识"。**编出来的机制比沉默危险**：
   沉默只损失一条线索，假机制会污染所有后续判断，而且它不会让任何测试变红。

复核这一版的人（主理人）也踩了同一坑：他用 `/usr/bin/grep` 去证伪上面那条归因，
跑得通、于是宣布"观察不成立"—— 可他验证的不是失败的那个二进制。**这条不挑人**：
同一个名字落在两个可执行文件上时，先用 `command -v` 问一句"我正在调的是哪一个"，
比任何语法知识都重要。

现在 `fedBlobDegradedOnce = warnonce.New(warnonce.DefaultCapacity)`，逐字节等价替换
（容量 2048、满表清空、nil 返回 true 都不变）。并补回**接线覆盖**：原来那两条
`TestBlobWarnOnce*` 测的是表本身，删掉之后「去重真的接在告警上」没有任何用例 ——
`resetFedBlobWarnForTest` 在此之前是**定义了从没被调用过**的死代码，本身就是这个洞的证据。
新增两条：`TestDegradedWarnIsOncePerBlob`（同一条 blob 连续两次 → 1 行）与
`TestDegradedWarnCallSiteIsTheHelper`（源码位置 + 那句文案只许出现一次）。

### 七、测试与变异（每条都当场恢复）

单元用例（全部不需要真库）：稳态零日志、重放零日志、不同条目/不同对端仍要告警、
三类归因各一条（真 `MessageCipher` 造的密文：改末字节 / 改首字节 / 截短）、
`key_versions` 去重+升序+上限 8、`undecryptable ⊆ applied` 的正例与**反例**、
`observe` 只能在 `LearningApplied` 分支里、JSON 有出口且 `omitempty`。

| 变异 | 结果 |
|---|---|
| 去掉去重门 | 重放用例红（"第 2 轮涨到 2 条"） |
| `cipher_short` 归成 `key_version` | 归因用例红 |
| 去掉版本号上限 | 记了 10 个（期望 8）红 |
| `observe` 挪到 upsert 之前 | 源码位置用例红 |
| 去掉满表清空 | `Len()=4 期望 1` 红 |
| 删掉读路径告警 | 源码位置用例红 |
| helper 里去重门删掉（blob） | 打到 2 行红 |
| 调用点绕开 helper（blob） | 文案出现 2 次红 |

真库 + 真 HTTP（`deploy/verify-e2e.sh`）：phase 2（篡改一个字节）与 phase 4（两端 KEK 不同）
现在都断言 `LearningUndecryptable == 1` **且**日志里恰好一行指向该条目、`reason=auth`。
过滤 item id 是必须的：phases 共用一个日志 sink，只按消息匹配会命中上一阶段的行，
那样「这一阶段有没有说实话」变成「历史上有没有说过」。

### 八、这一版的边界（不要读成"生产已验证"）

- 两端节点仍跑在**同一个进程**里（沿用 A-3 的边界）。「进程重启丢内存状态」这类问题验不到；
  对去重表来说这是**有意义**的：它本来就有意做成进程内状态，重启后同一条会再说一次。
- `cipher_short` 只有单测覆盖，**没有** e2e 用例（要造一条"过线后只剩 3 字节"的响应，
  收益不抵成本）；`key_version` 同理。
- **KEK 必须全网一致**仍然是流程，不是机制（`federation/wire.go` 那句「部署时人工核对过
  sha256」）。这一版只是让分叉**不可回避**，没有让它不发生。

### 九、已知遗留

- `learn.Store` 的读路径**没有**运行期计数器：按访问采样 ≠ 存量（四天没说话的机器人，
  坏知识的读数与"全好"无法区分）。所以只做去重告警，不做指标。
- `List` 的空标题解不开**不单独告警**（它不阻断任何事，静默留空是既有设计）。
- 学习条目的回收（`PickCandidates`）仍会跳过坏条目 —— 这一版没改，也不该顺手改。

## v0.55.0 — 已发（2026-11-15，双节点，tag `v0.55.0`；跨节点图片回源从未成功过一次 · 一个迁移语法错差点让服务起不来）

> **一句话：n1 每 5 分钟一条 WARN，刷了 4 天 1307 次，全是同一张图。**
> 修的时候挖出两件比它本身更值钱的事 —— **一个字段担了两个语义**（28 个版本没人发现），
> 以及**修它的那个迁移自己能把服务按死**（因为没有人真的在 PostgreSQL 上跑过它）。
> 三件「A 组」任务里，一件的结论是我判断错的，一件打出了一个比它要证明的问题更严重的洞。

### 一、这一版在修什么

| # | 事项 | 原来的样子 |
|---|---|---|
| A-1 | **跨节点图片字节回源，生产上从未成功过一次** | n1 从 2026-11-11 03:15:55 起每 5 分钟一条 WARN，累计 **1307 次**，涉及 blob 只有 **1 个** |
| A-2 | n0 的服务日志「看不见」 | **这条是我判断错了**，n0 日志一直在（30094 行）。真问题不是「查不到」，是 `Storage=volatile` |
| A-3 | 学习条目的生产端到端从未实证（v0.53.0 裁决 C 沿用至今） | 本版证明它**能**往返，同时证明「一旦两端 KEK 分叉，它会静默失败」 |

### 二、根因：一个字段担了两个语义

```go
// media.go:385（3a9a408 基线，现行已漂到 :390）
digest := media.SHA256(decoded.Original)   // 记的是「原图」摘要 → 写进 image_blobs.sha256
// media.go:398（现行 :403）
cipher, err := app.MsgCipher.Seal(decoded.Bytes, ...)  // 落盘的是「处理后」的字节
```

`media/image.go:82` 把这一列的用途写得很清楚：`Original` 是输入原字节，**仅用于 SHA256 幂等重传**。
也就是说这个字段从设计上只服务「同一张图重复上传时去重」，却被人当成了「内容校验的凭据」。

回源那条路上，源节点解密后**发明文**（`federation_blob.go` 的 `handleFederationBlob`，
解密 → `writeBinary(..., plain)`），接收端拿明文去比元数据里的「原图摘要」：

```go
// federation_blob.go:157（改前）
if len(b.SHA256) == 32 {
    if got := media.SHA256(payload.Bytes); !bytes.Equal(got, b.SHA256) {
        return b, fmt.Errorf("回源摘要不符：期望 %x，实际 %x", b.SHA256, got)
    }
}
```

**只要这张图在上传时被重编码过，就必然不符。** 而本机读图不走这条校验（只有跨节点回源才走），
所以从 v0.27.0 到 v0.54.1 八个版本都没暴露。

#### 为什么能藏 28 个版本：绝大多数图走的是「透传」

`media/image.go:124` 的 `DecodeAutoOrient` 有四条分支：GIF 透传（`:155`）、达标 PNG 透传（`:163`）、
达标且无旋转的 JPEG 透传（`:173`）、以及**解码 + 缩放 + 统一转 JPEG 的重编码**（`:198`）。
只有第四条让 `Original != Bytes`。而前端会把图压到 1600 以内再传，所以：

```
:155 / :163 / :173   Original 与 Bytes 逐字节相同 → 摘要一直是「对的」
:198                 重编码 → 摘要必然错，但**没人比过**
```

n0 上那张 347590 字节的图正好是少数派。这条由 `media/reencode_digest_test.go` 正面钉住
（超长边 JPEG / PNG 必不等；达标 JPEG / PNG 必逐字节相同）。

### 三、n1 的读数：不是「一张坏图」，是「这条路零成功」

两端只读查询（2026-11-15）：

| | n0（源/家节点） | n1（副本） |
|---|---|---|
| 该行 | `sha256=e8adb…`、`byte_size=347590`、`origin_node=NULL`、`storage_path` 有值 | 同 sha 同大小、`origin_node=0`、`storage_path=''`、`fetched_at=NULL` |
| 磁盘密文 | 在，347590 字节，mtime `2026-11-07 22:11:17`（与 `created_at` 同秒，**未被重写过**） | 无 |
| `key_version` | 1 | 1 |
| **`origin_node IS NOT NULL` 的行数** | **0**（从没拉过） | **1**（只有这一个尝试） |

最后一行是关键：**n1 上「从邻居拉字节」的样本量 = 1，成功率 = 0。**

三处哈希互不相同，且都合理，不要把它们当成矛盾：

```
元数据 sha256       e8adbeee…   ← 原图摘要（上传时算的）
n0 磁盘密文 sha256   32ed70eb…   ← 密文哈希，与明文摘要本来就不同
n1 回源实算        9461432c…   ← n0 解密后的「处理后明文」的哈希，与「原图」不同才是正常的
```

`federation/wire.go:75` 原注释说「SHA256 是明文摘要，接收端回源后可以校验：拉回来的东西
和当初约定的是不是同一张图」—— **那句话本身就是这次事故的错误前提**，已改成明确写「别用它校验回源字节」。

### 四、修法：两道校验 + 一条退化路径

1. **新增 `image_blobs.stored_sha256`**（迁移 `0046`）：语义是「落盘那份明文字节的摘要」，
   上传时用 `media.SHA256(decoded.Bytes)` 算。`sha256` 列的语义**一个字节都没动**，
   `ProbeImageBlobBySHA256` 的幂等去重仍然靠它。
2. **跨节点要把这个摘要带过去**：`federation.PushBlob` 加 `stored_sha256`（`omitempty`），
   三个生产者（`fedsync/outbox.go`、`httpapi/federation_articles.go` 的 `pushBlobOf`、
   朋友圈复用同一函数）+ 三个消费者（`federation_msg.go`、`sync_moments.go`、`sync_articles.go`）。
   老对端不发该字段 → 解出空串 → 走退化路径，不炸。
3. **回源两道校验，互相独立**：
   - 第 1 层 **传输一致性**：源节点新增响应头 `X-Blob-Sha256`（本次应答**明文**的摘要）。
     头在且不符 → 拒收；头不在或不可解析 → 放行但告警。
     **它只能抓截断 / 代理改写，抓不到「对端发错 blob」** —— 头是同一个 handler 对
     「它将要发出的那串字节」算的，发错时头体自洽。抓「发错」只有第 2 层。
   - 第 2 层 **身份校验**：有 `stored_sha256` → 必须相等，不等拒收。
4. **退化路径（老行没有 `stored_sha256`）→ 不拒收 + 一次 WARN。**
   拒收等于那张图**永远**看不到（n1 上已经卡了 4 天）。退化路径下丢掉的是「和元数据对得上」
   这一层 —— 而那一层在没有 `stored_sha256` 时**本来就不存在**：元数据里只有原图摘要，
   拿它比就是这次事故本身。第 1 层仍然成立。
5. **自愈**：回源成功后 `MarkBlobFetched` 把落盘字节的摘要写回库，老行拉一次就不再走退化路径。

#### 自愈的代价，和为什么仍然这么做

如果源节点的 `storage_path` 指错（或对象键串了），它发错字节、并对错字节算头 → 第 1 层必然通过；
退化路径下没有第 2 层 → 接收端把**错摘要**写死进库，**而且这个值会随 `PushBlob.StoredSHA256`
传给别的节点**（`outbox.go` / `federation_articles.go`）。也就是「一次错」被升级成「一个被确认的错」，
并有了横向传播的通道。

上限是 `image_blobs` 有 TTL（默认 30 天），错误副本会随过期消失，所以可接受。
但**唯一的审计线索不能只挂在一条被去重、重启还会重现的 WARN 上**，所以：
`MarkBlobFetched` 写回时额外打一条 `slog.Info`，按三种长度分开说 ——

```
len == 32  不打日志（权威路径刚比过，没什么可说的）
len == 0   「首次落盘时没有可比摘要」（自愈）
其它长度   「回源前的 stored_sha256 长度非法，按无可比处理并覆盖；这一行的旧值是被写坏的」+ prev_len
```

第三种是 QA 指出的：原实现用 `len == 32` 判「有过摘要」，于是**长度既不是 0 也不是 32 的行**
（被写坏的行）会被记成「首次落盘时没有可比摘要」—— 真实情况是「有过一个坏摘要」。

#### `X-Blob-Sha256` 的能力边界（别把它当防篡改凭据）

`SignS2S` 签的是 method + path + query + sha256(body)，GET 无 body → **应答的头和体都不在签名里**。
所以它是「一致性自检」，不是凭据。真实传输完整性由 TLS / SSH 反向隧道提供
（`checkScheme` 只允许 `https`，明文仅放行 `127.0.0.1 / ::1 / localhost`，正是反向隧道那条用法）。
能改写 TLS 的主动攻击者可以同时改 body 和头；**但有 `stored_sha256` 时第 2 层仍然拦得住**，
只有「老行 NULL」时两头都拦不住。

### 五、迁移 0046：一个变量名差点让服务起不来

```sql
ALTER TABLE image_blobs ADD COLUMN IF NOT EXISTS stored_sha256 BYTEA;  -- 可空，不回填
```

**这一版的 release blocker 出在这份迁移的自检 `DO` 块里**：PL/pgSQL 变量名写成了
`notnull`，那是 SQL 保留字（`x IS NOTNULL`）。

```
ERROR: syntax error at end of input (SQLSTATE 42601)
apply migration 0046_image_blob_stored_sha256.sql
```

`applyOne` 失败 → `main.go` `os.Exit(1)` → **v0.55.0 上线后不是「回源还坏着」，是服务起不来。**
比它要修的那条「每 5 分钟一条 WARN」严重一个数量级。改名 `col_notnull` 后一切正常。

根因不是技术难，是**没有人真的在 PostgreSQL 上跑过它**：工程师本机没有 PG，只被 `go vet`
验过能编译，然后在文件 E 段写了「未在真库上跑过」并以为这就够了。
他自己写的教训比这更准：**「那句话只让文件在评审时显得诚实，没改变它会把服务按死这个事实。」**
v0.54.0 的遗留第 2 项（「本机 SKIP 等于没验」）刚记过一次，这是第二次。

#### 守卫代码本身没被守卫（两处）

1. 上面那个 —— `DO` 块是为了「防着 A 段没执行」，结果它自己先让整份迁移挂了。
2. `COMMENT ON` 原本排在 `DO` 块**之前**，于是「只删 ADD、COMMENT 仍在」这个形态下
   PG 先报原生 `42703`，自检那条「列不存在」分支**永远走不到** —— 而「A 段没执行」
   正是它想防的场景。已把 `COMMENT ON` 挪到 `DO` 之后。

**顺带纠正一句自己写错的推论**：工程师当时写「这条分支够不着，别把它当成 A 段被删的告警」，
QA 做了三形态矩阵，实测：

| 变异 | 打到哪 |
|---|---|
| 只改 ADD 列名、COMMENT 仍引旧名 | PG 原生 42703（挪 COMMENT 之前够不着，之后拿到自定义 P0001） |
| ADD + COMMENT 一起改名 | 自定义 P0001「不存在」 |
| 整段删掉 A（两条都不在） | 自定义 P0001「不存在」 |

所以「够不着」只对**一种**形态成立，而「别把它当成 A 段被删的告警」**是反的** ——
A 段整段被删时，那条自定义告警恰恰是唯一的拦截。

#### 0046 的真库读数（QA，PG 17.11；工程师独立复现于 17.12）

```
46 个迁移全 applied；幂等（第二次 0 条新应用）
列属性      stored_sha256 | bytea | attnotnull = f
锁级别      AccessExclusiveLock granted=true fastpath=false
不重写表    20 万行 / 52MB：relfilenode 23357 → 23357、count(*) = 200000 不变
耗时        单条 ALTER 进程内 Exec 164.708µs ｜ 整份迁移客户端往返 1.1–2.1ms
存量行      3 行（含 1 条 storage_path=''）→ 迁移后 3 行、non_null=0、nulls=3
```

**两套量具分开写**：164.7µs 是单条 `ALTER` 的进程内读数，1.1–2.1ms 是整份迁移的客户端往返
（含连接与解析）。文件头的「毫秒以内」指后者。0045 记过「同一量两套读法差 7 倍」的教训，
这里不再混用。

**锁等待没量过**：只测了锁级别与「是否重写表」。没有并发会话抢锁的实测，
所以「0046 不会把启动卡住」这句话本版不成立 —— 只能说窗口极短。

### 六、A-3：学习条目的真实往返，以及它打出来的那个洞

交付形态是 Go 集成测试 + `//go:build e2e` + 一条命令（`deploy/verify-e2e.sh`），
不用 shell 的理由：断言要能编译期检查（「密文逐字节相等」用 shell 只能比字符串，字段改名两边都不红）。

**哪些层是真的**：两个独立 PG 库（各跑一遍全部迁移）、两个独立 pgx 池、两个独立 ed25519 节点身份、
真实 TCP+HTTP、真实 `SignS2S` / `authenticateS2S`（含时间戳窗口与 nonce 表）、真实清单链路
（`SaveManifest` 落库 → `SyncNow` 从库里读 → `planPeers` 算目标）、真实 `syncPeer → syncLearning`、
真实 `learn.Store.Create`（Seal）与 `Get`（Open）。刻意用 1/2 号节点，不用 0 号。

**哪些不是**：两个节点**在同一个进程里**（因此「进程崩溃/重启丢内存状态」「两个二进制版本不一致」
验不到）、**没有 TLS**、**没有 nginx**。**本机能跑通 ≠ 生产已验证。**

#### 正向：密文真的过线了

`body_cipher` 在两端**逐字节相同**（证明是「搬密文」，不是「各自重新加密」），
B 用生产读路径 `Get` 解开后 `bytes.Equal` 相等。这条是**唯一**能证明跨节点解密成立的通道 ——
朋友圈那条不行：`federation_moments.go:107` 导出端 `MsgCipher.Open` 解开后以 `Text: string(text)`
写进线上格式（`:125/:133/:141`），接收端 `sync_moments.go:189/:298` 用**自己的** KEK 重加密。
所以朋友圈这条路上「两端 KEK 不同」根本不会暴露。

#### 反向：篡改与闸

- 篡改 `body_cipher` 的**最后一个**字节（不是第一个 —— 首字节是密钥版本号，改它会先在选密钥那步
  失败，验到的就不是「内容被改」）→ 拉取成功（响应不签名，篡改只能在解密时暴露）、
  `Get` 返回 `crypto.ErrMessageAuth`。
- `bot_id` 指向一个 human 账号 → 三道号段/归属判据全过，只有类别闸能拦 → 拒、游标正常推进、
  下一条照常同步。日志里是 `reason=bot_kind`（不钉 reason 就分不清是哪一道闸）。

#### phase4：一旦两端 KEK 分叉，它会静默失败

**拉取侧根本不解密。** `validateRemoteLearningItem` 只查 `len(w.BodyCipher) == 0`，
`toRemoteLearningItem` 原样复制字节，`UpsertRemoteLearningItem`（`bot_learning_fed.go:492`）
直接写库。解密只发生在**读**的时候，而三个读点三种态度：

| 读点 | 解不开时 | 后果 |
|---|---|---|
| `PickCandidates`（`bot/learn/store.go:587` 函数、`:623` 取正文、`:624-627` `continue`） | `continue` | **静默少一条**，无日志无计数；`rows.Err()` 仍是 nil，`PickCandidates` 返回 nil error |
| `List`（`:390` 函数、`:453`） | 标题留空串 | 不报错 |
| `Get`（`:483` 函数、`:503` 标题 / `:507` 正文） | `return` 错误 | 但调用方只有管理端单条详情 |

所以 `rejected` / `pending` 两个计数器**永远不动**，日志一行不响。

**这条对机器人答问是什么后果**（已顺着链路核到 `bot/service.go`）：
`service.go:1007` `PickCandidates` → `1015` `BuildSegment`；`budget.go:96` 只在
`len(items) == 0` 时返回空串，否则照常打分装填 → **答得出来、但少了那条知识**；
`service.go:1008-1014` 的 Warn 挂在 `PickCandidates` 返回 error 上，而这条路返回 nil error。

最坏的形态不是「随机丢一条」：**同一条脏行每次都被跳过，所以是稳定复现的知识缺口。**
运营方特意教过的那条（比如「这个价格不能打折」）稳定失效，机器人照常给出相反的回答，
而日志里一条痕迹都没有。

**本版修的是「让它有痕迹」的一半**（`blob` 那条路径），**学习条目这条没修** —— 见遗留第 2 项。

### 七、A-2：一条我判断错的事，和它顺带查出来的真问题

我上一轮说「n0 的服务日志完全不可见」，依据是：

```
$ journalctl --user -u dangerous --no-pager
No journal files were found.
```

**这是错的。** `--user` 选的是**用户 journal 文件**（`.../user-<UID>.journal`），n0 上一个都没有，
所以它说的是「没有用户 journal 文件」。按字段筛系统 journal 才对：

```
$ journalctl --user-unit dangerous --no-pager | wc -l
30094
$ journalctl --user-unit dangerous -o verbose -n 1 | grep _RUNTIME_SCOPE
_RUNTIME_SCOPE=system
```

也就是说条目一直归在系统 journal 里、从 2026-11-07 01:01:51 起就在。**「v0.54.0 的诊断信息
在 n0 上是空的」这个结论作废。** 这是本仓记过的同一类失败：**「0 命中」有两种原因，真的没有 /
量具看不见。** 这一版的主题是让诊断信息说真话，第一枪就打在我自己的量具上。

#### 顺带查出来的真问题（没修，需要 root）

```
systemd-analyze cat-config systemd/journald.conf 的非注释行：
  [Journal] Storage=volatile
  [Journal] ForwardToSyslog=yes
```

`Storage=volatile` + `/run` 是 tmpfs（`du -sh /run/log/journal` = 52M，`df -h /run` 758M 已用 53M）
→ **重启即全部丢失**，且这 52M 常驻内存。

有两个解释被实测排除了：
- 「没开 linger 导致用户 journal 没建」**不成立**（`Linger=yes`）。`user-*.journal` 为什么没被
  split 出来：**未验证**，脚本里不猜。
- 「`/var/log/journal` 不可写」不构成原因：该目录存在（`root:systemd-journal`）但是空的。

n0 上 `sudo -n` 不通（`sudo: a password is required`），所以本版**不改任何配置**，
只交付 `deploy/fix-node0-logging.sh`（568 行，全只读；`--apply` 才写文件，默认不写）。

### 八、这一版踩到的坑

| # | 坑 | 判据 |
|---|---|---|
| 1 | 🔴 **迁移的自检块自己让整份迁移语法错** → 服务起不来。而它不是「设计返工」，是一个变量名 | 任何**要上生产**的 DDL，先在一个真 PG 上跑一遍。**「本机没有 PG」不是免责，是待办** —— 一个容器两条命令 |
| 2 | **守卫代码本身没被守卫**：自检的「列不存在」分支排在 `COMMENT ON` 之后，够不着它想防的场景 | 给守卫写用例时，要**真的造出它防的那个形态**，不是读一遍代码觉得它会红 |
| 3 | **「够不着」这个结论只对一种变异成立，却被推广成了三种**，推论还反了 | 变异实验做一种形态就下结论，与「grep 到 13 处就断言只剩 2 处」是同一种病 |
| 4 | **`len == 32` 判「有过摘要」**，把「被写坏的长摘要」说成「没有摘要」 | 判「有没有」用 `== 0`，判「是否合法」用 `== 约定长度`，两者不是一件事 |
| 5 | **注释把校验能力说大了**：「截断、代理改写、对端发错 blob 都会在这里露头」——第三项不成立 | 写「X 能抓 Y」之前，问一句**「Y 发生时，X 依赖的那个值会不会跟着一起变」**。头体自洽时，第 1 层对「发错」是瞎的 |
| 6 | **两道校验的优先级没有任何断言**（QA 变异：身份相符就放行、传输不一致只 warn → 全仓全绿） | 「两个校验都在」不等于「它们互相独立」。要各造一个「只有它该拦」的组合 |
| 7 | 🔴 **我：把「没有用户 journal 文件」读成「没有日志」** | 命令返回 0 结果时，先确认**这个命令能不能看见**，再下结论 |
| 8 | **注释里的环境变量名不存在**（`DANGEROUS_MSG_KEK`，真名 `DANGEROUS_MESSAGE_KEK`），且「各机各配」在 n0/n1 上不成立（两端哈希前缀一致） | 「必须传明文」这个结论仍然对，但理由要写成「**不假设**两端相同」，不能写成「两端不同」。实践站得住 ≠ 理由是那个 |
| 9 | **夹具的形状在生产上不可能出现**（`image_blobs.owner_id` 有外键指向 `accounts(id)`，新建库里没这个账号 → 23503） | 夹具要长成生产能长出的样子。owner 留 NULL 会让将来读路径「绿着骗人」 |
| 10 | **变异实验里「断言因为别的原因通过」**：`blob_id` 用 `blob_qa055…`，`validBlobID` 只认 `[a-f0-9]`，源节点 404 —— 于是「篡改被拒收」因为错误的原因通过了 | 拒收类断言必须同时检查**错误文本里的原因** |
| 11 | 🔴 **断言「响应体里不含明文」在编码面前是哑的**。工程师自述「只有字段类型改成 `string` 才咬得住」，QA 实测：改成 `string` 之后**大概率仍然哑** —— 正文含换行时 JSON 编成字面 `\n`、含 `<`/`&`/`>` 时转成 `\u003c` 之类，而夹具那条正文正好含换行 | 用 `strings.Contains` 做「不该出现」类断言前，先问**这段文本经过序列化后还是不是它本身**。这条断言现在只剩两件价值：防新增明文 `body_text` 字段、键存在性检查（已写进注释） |
| 12 | **「改成同一把 KEK 仍然全绿」的假绿**：这组 e2e 唯一不可替代的主张是「回源不依赖两端 KEK 一致」，而把两把改成一把，5 条用例照样全绿，主张悄悄消失 | 「简化仍然绿」比「因为错误原因绿」更坏 —— 它连错误原因都没有，是彻底不验了。凡是夹具里有一项**是主张本身**，就要给它单独一条断言，让「简化」这个动作红 |

### 九、已知遗留

| # | 事项 | 说明 |
|---|---|---|
| 1 | 🔴 **拉取侧不解密 → 两端 KEK 分叉时静默失败**（本版实测，见第六节 phase4） | **v0.56 第一项，B 组前置。** 严重度比上一轮判断高一档：`PickCandidates` 静默 `continue`，同一条脏行每次都被跳过 → **稳定复现的知识缺口**，且全链路零日志，机器人可能对本该答对的问题给出相反回答。两条方向：给学习条目加「解密自检 + 上报」，或规定 KEK 必须全网一致并有机制保证。**两条都不该顺手做** |
| 2 | **永久失败的 blob 从不退休**（1307 条的另一半根因） | 源已 404/清理时 `ListBlobsMissingBytes` 永远返回它，`replogEvery` 只压频率不终止。要加重试上限，或把「源 404」判成终态（标 `purged_at`）—— 会动清理语义，单开一支 |
| 3 | **n0 的 `Storage=volatile`**（重启丢日志 + 52M 常驻内存） | 需要 root，n0 上 `sudo -n` 不通。`deploy/fix-node0-logging.sh --apply` 是现成的修法，未执行 |
| 4 | **另外 13 列节点号域仍无 CHECK**（v0.54.0 遗留第 1 项） | 两端逐列实测越界 0 行。建议只补「归属判据」那 4 个，`origin_node` 类可再放 |
| 5 | **夹具的 id 号段化没做**（10 处） | v0.54.0 遗留第 2 项。「本机 SKIP 等于没验」——这一版又因为同一句话栽了一次（见第八节第 1 条） |
| 6 | **13 个返回点里有 8 个本机做不了变异** | v0.54.0 遗留第 11 项，不变 |
| 7 | **断言 10 的正向半段守不住「0045 自己的段落」** | v0.54.0 遗留第 12 项，不变 |
| 8 | **`X-Blob-Sha256` 不在 S2S 签名范围** | 这是设计定位（一致性自检，不是防篡改凭据），不是缺陷。要变成凭据得改 `SignS2S` 的 Canonical，那一版再说 |
| 9 | **0046 的锁等待没量** | 只测了锁级别与「不重写表」。没有并发会话抢锁的实测，「不会把启动卡住」这句话不成立 |
| 10 | **`cb64b01` 那批注释未按新口径重核** | v0.54.0 遗留第 10 项，不变 |
| 11 | **n1 那条存量行的自愈待验** | 发布后第一件事：`stored_sha256` 从 NULL 变 32 字节 **且** 日志里出现一条「已写回落盘摘要」的 Info。两样都在才叫自愈成立；只有日志没有回写值说明 `MarkBlobFetched` 没走到 |



> **一句话：v0.54.0 发布后 6 分钟内，QA 核完我的三处转述，又抓出四处措辞不准。**
> 零行为变化、零 SQL 变化、零迁移重跑 —— 但**注释是发布物**，错了就该发 patch。

### 四处（全在 `0045_home_node_range.sql` 的注释里）

| # | 原话 | 为什么不准确 | 改成 |
|---|---|---|---|
| 1 | `ADD COLUMN ... DEFAULT 0` 是「**亚毫秒**且与行数无关」 | 有一档实测到 **1.4 ms**；且成立有两个前提没写：默认值必须**非易失**（`0` 满足，`now()`/`random()` 会重写整表）、PG ≥ 11 才有 fast default（**文档事实，本机只测过 17.11**） | 「200 µs 级（中位），最坏 1.4 ms、与行数无关」，并列出两个前提与「文档事实」标注 |
| 2 | 0045 的窗口是「**两次全表扫描**」（脏行 `count(*)` + `VALIDATE`） | 对 `accounts` 不成立：它有 `accounts_home_node_idx ON (home_node)`，`home_node < 0 OR > 1023` 两段几乎为空 → 规划器走 **Bitmap Index Scan**（20 万行实测 **0.03 ms**，`EXPLAIN ANALYZE` 无 Seq Scan）。只有 `bot_learning_items` 的脏行扫描是全扫 | 「VALIDATE 两表都全扫 + `bot_learning_items` 的脏行全扫；`accounts` 的脏行走索引」 |
| 3 | 本仓现在落在「**3–11 ms**」那一档 | 3–11 ms 是 **5 万行**的数。线上是 29/7 行与 34/7 行，实测 **亚毫秒–2 ms**（min 400–500 µs、median 500–700 µs、max 6.6 ms） | 「线上这个规模落在亚毫秒–2 ms 档；3–11 ms 是 5 万行的数，两档别混用」 |
| 4 | （上一版遗留）「那组 20/27 ms 是**墙钟**，含 psql 启动与客户端往返」 | v0.54.0 已改成「作废、不解释原因」，这次补实测：同法复现只有 **8–9 ms**，而客户端常数项只有 **6–8 ms**，凑不出 17 ms 的差 —— **归因无法成立**，所以不能写回去 | 保持「作废、不解释原因」；另纠正一处事实：当时用的不是 `psql` 而是自写的 pgx 小工具 `qasql` |

### 为什么为一个注释发 patch

三条理由，一条比一条硬：

1. 这四处都在**已经同步到两台生产机的快照**里（`releases/v0.54.0_*/server/internal/store/migrations/`），
   出事时有人会去读它；
2. 其中第 2 条把风险说**大**了（"两次全表扫描"），第 3 条把现值说**大**了（3–11 ms vs 亚毫秒–2 ms）——
   下一个人照它评估上线风险，会得出偏保守但**错的**结论；
3. 本版整节的主题就是「凡是要被别人读的东西——日志、注释、失败信息、论据——都必须能被独立核对」。
   **按这个标准，注释错了和代码错了是同一类事，只是代价小一些。**

不为它单开 v0.55，因为 v0.55 已经在排别的事（13 列 CHECK、夹具号段化）；也不把它压到 v0.55 一起发，
因为那意味着「发出去的错话」要在生产机上多躺一个版本。

### 发布后仍然未解决（不变，见 v0.54.0 第七节）

- 另外 13 列节点号域仍无 CHECK（两端实测越界 0 行）；
- 13 个返回点里 8 个本机做不了变异实验；
- 断言 10 的正向半段守不住「0045 自己的段落」（整段删掉仍绿，已实测并写进注释）；
- 学习条目的生产端到端仍未实证。

### 发布验证

```
tag     v0.54.1 → 7b89d3b（rev-list 核对）
快照    releases/v0.54.1_20261115_202712（1158 文件，PREVIOUS = v0.54.0_20261115_202244）
二进制  vcs.revision=7b89d3b4c4d2、vcs.modified=false
n0/n1   check-live 各 9/9，healthz version=v0.54.1、database=up
```

**迁移没有被重跑**（这是本次最该确认的一条）：两端 `schema_migrations` 里 0045 的
`applied_at` 仍是 **20:23:26 / 20:23:56**，与 v0.54.0 那次完全一致；两个约束仍为
`convalidated = t`，越界行 0/0。也就是说 patch 版只换了「文件里的一段话」，
没有对数据库做任何事 —— 与「只改注释」这个自述相符。

**附：v0.54.0 的快照没有被一次实验污染（哈希互证）**

做这两版之间，QA 的变异实验曾把一行注释写进主树的 0045 —— 那时发布流程已走完。
事后互证，发布产物是干净的（两条命令，我自己跑的）：

```
git show 3b109e2:server/internal/store/migrations/0045_home_node_range.sql | shasum -a 256
  c5161d299f0219938b2e1275564f29e3f18c4db93844e621dc5753c456d125df
shasum -a 256 releases/v0.54.0_20261115_202244/server/internal/store/.../0045_home_node_range.sql
  c5161d299f0219938b2e1275564f29e3f18c4db93844e621dc5753c456d125df
grep -c 变异 <快照里的 0045>   → 0
```

逐字节一致 + `vcs.modified=false` + 变异标记 0 处，三条互证：n0/n1 执行的是发布提交的原文。
**但这是运气，不是流程** —— `make-release.sh` 若晚两分钟，那行就会被打进快照、同步到两台生产机。
规矩已定：**变异实验一律在 `git worktree` 或 `/tmp` 副本里做，动手前先看 `git status`。**


## v0.54.0 — 已发（2026-11-15 20:24，双节点）

> **一句话：这一版不改任何用户看得见的行为。** 它修的是「出事时查不出来」与
> 「一个越界数字能悄悄写进库」—— 两类都不会让服务挂，但都会让下一个人查错方向。

### 一、这一版在修什么

四件事，全部来自 v0.53.0 与 v0.53.1 的已知遗留清单：

| # | 事项 | 原来是什么样 |
|---|---|---|
| 1 | **拒绝理由不可归因**（v0.53.0 遗留第 7 项，标为「硬需求」） | `UpsertRemoteLearningItem` 有 6 个返回点全部塌缩成同一个 `LearningSkippedForeign`，Warn 只打一个整数 |
| 2 | `accounts.home_node` 与 `bot_learning_items.home_node` 缺节点号域 CHECK（v0.53.0 遗留第 2 项） | 线上 schema 28 列节点号列里 **13 列**有 `CHECK (... BETWEEN 0 AND 1023)`，漏掉的是 **15 列**，本迁移只补其中 **2 列**（补完还剩 13 列，见第七节遗留第 1 项）。这个数在本版被更正过**三次**：2 → 7 → 15，见第三节 |
| 3 | 对端夹具用 `BIGSERIAL` 发小号 + 手填 `home_node=peer`（v0.53.0 遗留第 3 项） | 造出线上产生不出来的行；且 `peer = 1000 + nano%30000` 落在合法域之外 |
| 4 | 三处注释级遗留（第 8 项的两处错数字、恒真判据、两层相反结论的交叉引用） | 注释里的判据/数字无法被任何断言抓住，改错了也没人知道 |

外加一件**不在清单上**的：`internal/bot` 有一条被两次记成「偶发 flake」的竞态，实测是 **50% 概率的确定性竞态**，见第五节。

### 二、`LearningSkipReason`：把「拒绝写入」拆成可归因的六种

`UpsertRemoteLearningItem` 的返回值从 `(LearningUpsertOutcome, error)` 改为
`(LearningUpsertResult, error)`，多一维 `Reason`。

```
LearningSkippedForeign 这一个 outcome 底下，现在分得出六种：
  item_home      这一条自称归属别的节点
  item_segment   条目 id 不在对端号段
  bot_segment    bot_id 不在对端号段（零 RTT，挡在最前面）
  bot_home       查库发现这行账号的归属已被人工改过
  bot_kind       这行账号根本不是机器人
  no_op_upsert   本地同 id 但归属别的节点，upsert 静默让位（RowsAffected=0）
```

**三条硬约束，一条都没破**：

1. `LearningUpsertOutcome` 的**值域一个字没动**（iota 五值原样）。fedsync 的 `switch` 靠它计数，
   加一个值而不改 switch，那个值会落进「没人计数」的空档 —— v0.52.0 踩过。
2. fedsync 那四个计数行（`applied++` / `duplicated++` / `pending++` / `rejected++`）**一行未改**，
   只把 `switch outcome` 换成 `switch res.Outcome`。
3. Warn 打的是 `"reason", res.Reason` 直传，**string 型不转 `int`** —— 日志里出现的是 `bot_kind`
   这种能读的字符串，不是第 5 个枚举值的数字。

为什么用 **string 型**而不是 int：对齐 `store.SearchChannel` 的既有先例。好处是日志直接打、
不需要 `String()` 方法，少一个「加了枚举忘写 `String()`」的坑 —— 那种坑的症状是日志打出 `%!s(int=3)`。

#### 两条断言是**反向**的（这是这一节最该留下的东西）

- **`reason` 值唯一**：一个 reason 只能映射到一个 outcome。两个常量撞成同一个字符串之后，
  代码照样编译、调用点照样传值、日志照样打印 —— 唯一症状是「日志看起来有序，实际把两件事
  说成了一件」。这条用例的断言表**故意不用 `map[...]...{}` 字面量**：撞值时 map 字面量是
  编译错误，红的样子会变成「包编不过」，反而指不到撞了哪两个常量。改成切片做运行时查重后，
  失败信息直接点名。
- **`outcome` 值域锁死**：用 switch 白名单断言每个 reason 映射到的 outcome 必须是那五个已知值
  之一。将来谁往 outcome 加值，这条会红。

还有一条**覆盖性**断言：扫源码正则取出全部 reason 常量声明，与断言表比对，多一个少一个都红。
它自己也有守卫 —— 扫到 0 个常量时直接 `t.Fatal("本用例已失效")`，防止正则失效后静默通过。

### 三、迁移 0045：节点号取值范围终于有约束

```sql
ALTER TABLE accounts ADD CONSTRAINT accounts_home_node_ck
  CHECK (home_node BETWEEN 0 AND 1023) NOT VALID;
-- bot_learning_items 同
```

**为什么是 `NOT VALID` 而不是一把过**：迁移在**单事务**里执行（`store.go` 的 `applyOne`），
失败即 `return err`，而启动流程会因此起不来。不带 `NOT VALID` 的 `ADD CONSTRAINT` 会**立刻全表
校验**，存量只要有一行越界 → 23514 → 整支迁移回滚 → **服务停机**。一条脏行不该让整台服务起不来。

所以分两步：`NOT VALID`（对新写入立刻生效、**不扫存量**、不因存量脏行失败）→ 扫存量 →
**干净才 `VALIDATE`**。存量有脏行时只 `RAISE WARNING`（带条数 + 前 5 个样例 id + 人工补救命令），
**跳过 VALIDATE 但迁移照常成功**。

> 注意这里刻意**没有**写「不锁表」—— 第一版写了，是错的，见下面那一小节。
> `NOT VALID` 省掉的是**校验扫描**，与锁无关。

**「跳过 VALIDATE」意味着什么，必须写清而不是含糊**：此时 `convalidated = false`，
约束**对新写入完全生效**（这才是安全边界，脏行不会再增加）、**对存量不生效**
（已有越界行既不清也不报）。「约束加上去了」与「存量被验过了」是两件事。

`bot_learning_items` 那一侧的存量**应该**是干净的（写入方只写 `peerNode` 与本机 `nodeID`），
但同样扫了一遍 —— 「我以为它一定是干净的」不是判据。

#### 为什么只补 2 列，不是 15 列（这个数字在本版被更正了两次）

**最终数字来自线上 schema，不是来自源码 grep**：`attname ~ 'node'` 且整数类型的列共 **28 列**，
其中 **13 列**有域 CHECK，**15 列没有**。本迁移补 2 列，**补完还剩 13 列**：

```
本文件补：  accounts.home_node            0021 ADD COLUMN 时没带
            bot_learning_items.home_node  0041 建表时没带
补完仍没有：federation_friend_pending.peer_node   articles.origin_node
            article_comments.origin_node          article_likes.origin_node
            bot_personas.origin_node              messages.origin_node
            image_blobs.origin_node               moments.home_node
            moments.origin_node                   moment_comments.home_node
            moment_comments.origin_node           moment_likes.home_node
            moment_likes.origin_node
```

这个数字被改了三版，**每一版都是"我以为我数全了"**：

| 版本 | 说法 | 怎么数出来的 | 错在哪 |
|---|---|---|---|
| 第一版 | 只有 2 列漏 | `grep 'BETWEEN 0 AND 1023'` | 只能看见**已经写了的**，看不见没写的 |
| 第二版 | 共 7 列漏 | 先枚举列名再逐列查 —— 但枚举依据仍是**迁移文件里的 grep** | `moments` / `moment_comments` / `moment_likes` / `messages` / `image_blobs` 这几张表的列**从没被枚举到** |
| 第三版（本版） | **28 / 13 / 15** | 直接查 `pg_attribute` + `pg_constraint` | —— |

**判据：数「缺什么」时，全集必须取自运行库**（`pg_attribute` / `information_schema`），
不能取自源码 grep —— 源码里没写的，恰恰就是要数的那些。第二版之所以看起来已经「改进了」
（从反向 grep 升级成正向枚举），却没有变对，是因为**改进的是查法，没改的是全集来源**。

分两批的理由是**影响面与验证成本**，不是重要性：前两列是复制通道的**归属判据**
（写错直接改变「这行归谁」，前端不报错、日志无异常，只是那行永远同步不过去）；
其余多数只表示「这份副本从哪来」，影响面小一个量级。
而**夹带会把已经两端演练过的 0045 重新打开**，质检面随列数线性增长 —— 补不补是发版决定，
所以单开一支（第七节遗留第 1 项）。**「不补」不等于「不知道」，差别全在有没有写下来。**

**这 13 列不是「应该干净」，是查过的**（两端只读查询，`FILTER (WHERE <col> < 0 OR <col> > 1023)`）：

```
                              n0 行数/越界    n1 行数/越界
federation_friend_pending.peer_node     0 / 0        0 / 0
articles.origin_node                    2 / 0        2 / 0
article_comments.origin_node            0 / 0        0 / 0
article_likes.origin_node               0 / 0        0 / 0
bot_personas.origin_node                2 / 0        2 / 0
messages.origin_node                  207 / 0      196 / 0
image_blobs.origin_node                22 / 0       20 / 0
moments.home_node                      11 / 0       11 / 0
moments.origin_node                    11 / 0       11 / 0
moment_comments.home_node               0 / 0        0 / 0
moment_comments.origin_node             0 / 0        0 / 0
moment_likes.home_node                  0 / 0        0 / 0
moment_likes.origin_node                0 / 0        0 / 0
```

两端 13 列越界**全 0**，所以「今天不补」是有读数的处置，不是赌博。将来补的时候这组基线还能当对照。

#### ⚠️ 注释里「不锁表」这句话是错的（QA 实测推翻，已改）

第一版注释把「不锁表」写成选 `NOT VALID` 的理由之一。实测（PG 17.11）证明这是**错的论据**：

- A 段的 `DROP CONSTRAINT` / `ADD CONSTRAINT ... NOT VALID` 取的是 **ACCESS EXCLUSIVE**；
- 整份 0045 在**一个事务**里跑（`applyOne`），所以这把锁**持有到 COMMIT** ——
  B 段的全表扫描、C 段的自检全在它底下；
- 实测：会话 A 占住 `bot_learning_items` 的 ACCESS SHARE、会话 B 跑 0045 卡在那张表上时，
  **另一个会话纯读 `accounts`（`SELECT count(*)`）被挡了 5 秒**。这直接证明 `accounts` 的
  ACCESS EXCLUSIVE 从第一条 ALTER 一直持有到 COMMIT。
- 锁窗口（**按 `pg_locks` 采样持锁窗口**）：50k 行 **3–4 ms**、200 万行 **90–100 ms**。

> 这一行原来记的是「几十行 20 ms、灌到 5 万行 27 ms」，与上面同一件事差 7 倍。
> 不是噪声，是**两个量具**：那组是墙钟，把 psql 启动与客户端往返也算进去了。
> **同一个量在两套读法下差一个量级 —— 引用哪个、为什么，必须写在同一行里。**

**真实的理由是「不扫存量」**（存量有脏行也不会 23514 → 迁移不会因脏行失败），
这一条成立且被脏行分支实测验证。「不锁表」这个理由已删除。

**这条护栏到底守住了什么，全部实测过，不许估**：

| 场景 | 结果 |
|---|---|
| 那句原话被 `git revert` / 复制粘贴带回来 | **红**（这是它唯一的本事） |
| 换成「不加表锁」/ 整句换掉 / 只加粗体标记 | **绿**（三种绕过，QA 与工程师各测一遍） |
| 在文件头**逐字引述**原话当反面教材 | **红（误报）** —— 撞上时换不逐字的引述方式，不要删反面教材 |
| 把 0045 **自己的**锁段落整段删掉 | 🔴 **绿（漏报）** —— 文件里还留着「0018/0039/0041 同样是 ACCESS EXCLUSIVE + 持到 COMMIT」这句类比，正向断言被它满足 |

最后一行是 QA 建议「要求两词同一行」之后我实测出来的：那个修法**无效**，因为被漏掉的那句类比本来就一行同含两词。
**「听起来更严」不等于「更严」** —— 建议也要在真实文件上验过才能采纳。

#### 🔴 我给的「更正」也是错论据 —— 「比 0044 那次建索引小」（QA 实测第二次推翻）

这一节最该留下的一条：**同一处论据被更正了两次，而第一次更正是我写的，也是错的。**

第一次的错论据是工程师的「0044 是建表，新表上没人读」。我指出后给出的替换文本是：
「0045 只有两条 ALTER，窗口毫秒级，**比 0044 那次建索引小**」。QA 实测四组之后，这句话有两个毛病：

1. **比错对象。** 0044 是两条语句，锁模式不同：非并发 `CREATE INDEX` 取 **SHARE**，挡写、
   **不挡读**（2M 行 1.17–1.19 s）；`ADD COLUMN ... DEFAULT 0` 取 **ACCESS EXCLUSIVE**，
   **挡住一切**，但 PG ≥ 11 是 fast default，**200 µs 且与行数无关**（50k 与 2M 同值）。
   论「挡读」，正确比较是 **0045 的 99 ms vs 0044 的 0.2 ms** —— 0044 好 500 倍，与我的结论方向相反。
   **窗口大小不等于风险大小，锁模式才是。**
2. **「同样数据量」不是定量前提。** 建索引按**行数**计价（0.30–0.70 µs/行），0045 按**页数/字节**
   计价。行加宽到 1.9 KB/行时，行数不变、建索引几乎不动（仍 ~1.2 s），0045 涨到 430–457 ms，
   比值从 12× 塌到 1.5×，**再宽一点就反超**。而真实的 `bot_learning_items` 有 cipher 大字段，
   行宽只会更大。

改后的写法是「分开说、不比较」：两条语句各自的锁模式 + 各自的价格轴；0045 的窗口由
**它罩住的两次全表扫描**给（脏行 `count(*)` 20–31 ms + `VALIDATE` 54–72 ms @2M），不由「两条 ALTER」给。
另一个发现也写进去了：0044 那个部分索引**帮不上**脏行扫描 —— `fed_seq > 0` 不被
`home_node < 0 OR home_node > 1023` 蕴含，`EXPLAIN (ANALYZE)` 仍是 `Parallel Seq Scan`。

严重性如实校准，**不当阻断项**：真实规模下（2026-11-15 只读实测：n0 `accounts` 29 行 /
`bot_learning_items` 7 行，n1 `accounts` 34 行 / 7 行）锁窗口在 **3–4 ms** 那一档。
<这里原来写的是「n0 17 行、n1 28 行」—— 那是 v0.53.0 发布后的读数，**数字会过期**，见第六节 #13。>
真正会疼的只有一种情形 —— 启动那一刻有别的会话持有冲突锁 → 进 **FIFO 锁队列**
→ 最长等 `Migrate` 的 **30 s** ctx → 超时则 `applyOne` 返回 err → `os.Exit(1)`，**服务起不来**。
但这是**所有 DDL 迁移的共性**，不是 0045 新引入的；且超时后事务回滚干净（实测：失败后约束保持
上一状态，不留半应用）。全仓 `internal/store` 下**没有** `lock_timeout` / `statement_timeout`，
唯一兜底就是那个 30 s ctx。

**这一段的正确读法**：0045 的主要风险不是「窗口多大」（3–4 ms 离 30 s 很远），
而是**窗口期间这张表谁都读不了**，且它在启动路径上、没有 `lock_timeout` ——
一个持锁的长事务就能把它顶成「服务起不来」。

#### 🔴 C 段自检的判据，第一版是过松的（真库实测推翻）

自检段要防「A 段被误删/名字被改」，第一版写成：

```sql
IF def NOT LIKE '%home_node%' OR def NOT LIKE '%0%' OR def NOT LIKE '%1023%' THEN
```

`%0%` 会匹配 `10` / `20` / `100` / `1020` 里的那个 0。**真库实测**（n0，事务内 + ROLLBACK）：

```
把约束故意改成 CHECK (home_node BETWEEN 10 AND 1023) NOT VALID
  → 第一版判据放行了，还打了 NOTICE「C 段放行了」
```

换成钉住两个边界的具体值，同一个库上验三个方向：

| 约束 | 判据 `'%home_node >= 0%' AND '%home_node <= 1023%'` |
|---|---|
| `BETWEEN 0 AND 1023`（正确） | PASS |
| `BETWEEN 10 AND 1023` | **REJECT**（旧判据在此放行） |
| `BETWEEN 0 AND 1024` | **REJECT** |

前提写进注释了：这两段字面量依赖 `pg_get_constraintdef` 的格式化输出（两端实测为
`CHECK (((home_node >= 0) AND (home_node <= 1023)))`），PG 大版本升级后要回来看 ——
**那时改字面量，不改判据方向**。

### 四、夹具：假节点号收进合法域，但「每轮换一个」不能丢

friend 测试的 `peer` 原为 `int16(1000 + time.Now().UnixNano()%30000)`，落在 1000..30999，
整个区间在 0..1023 之外。0045 一加 CHECK，**10 处夹具会立刻集体撞 23514** —— 所以这两件事
必须同一提交，否则就是「交一个让 10 条测试全红的版本」。

改成一个共享 helper，值域 **512..1023**（512 个值），靠包级原子计数器轮转。

**为什么不改成固定值**：`fedfriend_pending_pg_test.go` 的注释原文就写着「用固定 peer 会让
『重放候选必须为空』这种断言被上一轮的残留污染」—— 这是刻意设计。

**为什么是 512 个值而不是 24 个**（工程师第一版选 1000..1023，24 个）：一轮只用 7 个值，
`-count=4` 就绕回，绕回等于把上面那层保护悄悄削掉，而 QA 在真库上跑 `-count=2/3` 很常见。

**为什么取高段而不是低段**：低段 0/1 是真节点号（0 = 本节点、1 = n1），2 起将来可能有 n2。
而 `PruneRemoteFriendships` 是**按 `home_node=$1` 真删数据**的 —— 拿真节点号当「对端」，那一轮
会删掉真实的关系行。这不是用例变红，是**真删库**。

`TestNextTestPeerNodeStaysLegal` 跑的是**两整圈**（1024 次）。理由：如果只跑一圈（512 次），
一个「前 512 次合法、第 513 次返回 1024」的实现会全绿通过。反向验证做了三个方向：
域外取值 / 域内但只覆盖 2 个值（轮转退化）/ 第 513 次越界 —— 三个都被拦住。

### 五、顺手修掉一条 50% 概率的既有竞态（与上面四件无关）

`internal/bot` 的 `TestEnqueueHardFiltersBotSender` 被我和工程师**先后各记了一次「偶发 flake」**。
实测：连跑 8 次，**4 红 4 绿**；在 `v0.53.1` tag 上原样复现 **3 红 3 绿**。

根因：`newFailoverTestService` 用 `BotEnabled: true` 建 service，而 `NewService` 会启动
`dispatchLoop` —— 它是 `s.queue` 的**唯一消费者**。用例 `Enqueue` 两次后断言 `len(svc.queue) == 1`，
**然后自己也从同一个 channel 读一次**。用例与 dispatcher 是两个并发消费者，谁抢到决定结果。

**最坏的不是它会红，是失败信息把人带错方向**：原文写「队列长度 = 0，期望 1（bot 事件被硬过滤）」，
看到这句第一反应是「R1 硬过滤坏了」，而真实原因是**真人事件被 dispatcher 正常消费掉了**，
硬过滤一点问题都没有。

修法不是「让它绿」，是把断言挪到不需要消费者的地方：`Enqueue` 不看 `BotEnabled`、`queue` 是无条件
创建的，所以 `BotEnabled: false` 就能得到确定值。修完 8/8 绿，整包 `-count=20` 绿。
`service.go` 一行未动 —— 生产代码是对的，坏的是用例。

补了一条它现在最缺的东西：`Enqueue` 里的硬过滤临时注释掉，这条用例必须变红（它以前没验过这件事）。

**失败信息按方向分叉**（这是工程师做的、我第一版给错的地方）：我给的文案是「挡多了说明条件写宽了」，
但把判据拼错成 `"bots"` 时长度是 **2** —— 实际是**一条都没挡住**，方向正相反。所以 n==0 与 n>1
必须说两种话。**同一个病（诊断信息指向错误方向），我在修它的时候又犯了一次。**

### 六、这一版踩到的坑

| # | 坑 | 判据 |
|---|---|---|
| 1 | **行号引用会随注释漂移**：工程师改 `node_config.go` 的注释把行号推后 10 行，两处原有引用当场失效 | 引用改成按符号指（`store.EnsureGlobalIDBase` 的目标列表），行号只留给不易漂移的锚点。**改注释也会破坏别人的引用** |
| 2 | **`strings.Count(body, "ADD CONSTRAINT")` 数出 3 个**：注释/异常文案里也有这个词 | 形状断言一律按行首匹配（`(?m)^\s*ADD CONSTRAINT `），不做裸子串计数 |
| 3 | **`%0%` 匹配 `10` 里的 0**（见第三节） | 判据要钉住具体边界值，不用「含某个字符」 |
| 4 | **单句失败文案只覆盖一个方向**：n==0 与 n>1 是两种不同的病 | 诊断信息按方向分叉；写完要问「另一种坏法会得到什么提示」 |
| 5 | **「偶发 flake」是最容易掩盖真问题的记账**：两次都被记成偶发，实际 50% 确定性复现 | 记「偶发」前必须用 `-count=N` 刷一遍，贴红绿分布 |
| 6 | 🔴 **守卫本身没有被守卫**：12 个 `reason` 里有 2 个（`malformed` / `item_segment`）**互换之后全套测试仍然全绿**（QA 的变异实验） | 「加了断言」不等于「每个值都被断言」。判据：**逐个把实现改坏，看谁红** —— 改不坏的那一处，就是没被覆盖的那一处 |
| 7 | **注释里的论据也会是错的**：迁移注释把「不锁表」写成选 `NOT VALID` 的理由，实测 ACCESS EXCLUSIVE 持有到 COMMIT（见第三节） | **错论据比缺注释贵** —— 下一个人照它判断风险，会得出反的结论。写「为什么不选另一种方案」时，那个理由必须自己验过 |
| 8 | 🔴 **修「错论据」的过程中，又造了一条新的错论据**：改注释时写「0044 是建表，新表上没有并发读者所以那个窗口没人会撞上」——0044 里 `CREATE TABLE` **0 处**，实际是在 0041 建的 `bot_learning_items` 上加**非 CONCURRENTLY** 的索引、在 **0023** 建的 `federation_peers` 上加列，**两张都有并发读者**；且非并发 `CREATE INDEX` 持 SHARE 锁**阻塞写**，窗口比 0045 大 | 两次都栽在同一处：**拿没核过的印象当论据**。判据：写完后每一句「事实性断言」都要回源码核一遍并贴原文，列不出来的就是凭印象写的 |
| 9 | **硬编码成字面文本的期望值会撒谎**：`t.Fatalf` 里写死「期望 LearningSkipNone」，把期望值改成 `bot_home` 后失败信息仍在说「期望 LearningSkipNone」 | 期望值一律用 `%q` 传常量，不写字面文本。**诊断信息自己出错时，比没有诊断信息更坏** |
| 10 | 🔴 **「漏 CHECK 的列数」被更正了三次：2 → 7 → 15**。第一版靠 `grep 'BETWEEN 0 AND 1023'`（只看得到写了的）；第二版改成「先枚举列名再查」，但**枚举依据仍是迁移文件里的 grep**，`moments`/`moment_comments`/`moment_likes`/`messages`/`image_blobs` 从没进枚举；第三版直接查线上 `pg_attribute` | 数**缺席**的东西，全集必须取自**运行库**，不能取自源码 —— 源码里没写的，恰恰就是要数的那些。**第二版看着比第一版严谨，结论还是错的：改的是查法，没改的是全集来源** |
| 11 | **我给的「更正」自己也错了一处**：指出「0044 不是建表」时，顺手把 `federation_peers` 写成 0021 建的（真源在 0023:69，0021 建的是 node_config 与 federation_manifest）——这条被工程师核出来了 | 指出别人的错之前，自己那句更正要按同一标准核；**「我在纠正你」不构成任何豁免**。⚠️ 这个错还留在 `8dc001f` 的**提交正文**里（`federation_peers 由 0021 建`）—— 提交信息不可改，所以正源在本表与 0045 的注释里（那里是 0023） |
| 12 | **报告自称「一共 33 条」，实际编号到 44 条**：那份逐句核对表的表头数字与表体不一致 | 数字也是事实性断言。**表头里的计数要么现数，要么不写** —— 这种不一致恰好出在「核对事实」的交付物上 |
| 13 | **过期的数字和编造的数字一样会骗人**：正文写着「真实规模下 n0 17 行、n1 28 行」，那是 v0.53.0 发布后的读数；今天实测是 29 / 34 行 | 数字要带**读数时间**。凡写成「真实规模」的地方，要么标日期，要么每版重测 —— 不标日期的数字，读者无法判断它是今天的还是三个月前的 |
| 14 | 🔴 **我给出的「更正」本身是错论据，而且是这一节里第二次更正同一处**：「0045 比 0044 那次建索引小」—— 比错了对象（0044 有两条语句，好 500 倍的是它那条 0.2 ms 的加列，不是 1.2 s 的建索引），且「同样数据量」没有定量前提（建索引按行数计价、0045 按字节计价） | 删掉比较，改成「分开说各自的价格轴」。**「我指出了别人的错」到「我这句话是对的」之间，没有任何必然性** —— 纠正别人的那句话，同样必须自己验过 |
| 15 | **同一个量、两套量具，差 7 倍**：锁窗口一处记「5 万行 27 ms」，另一处记「50k 行 3–11 ms」 | 报时长必须写清是**墙钟**还是**持锁窗口**。两种都能对，混着引用就一定错 —— 这一条与第 5 条（「偶发 flake」）是同一类：**先把量具说清，再谈结论**。早期那组数**没有记录量具**，所以注释里只写「作废、不解释原因」——没记录的量具，连归因都不该编 |
| 16 | 🔴 **我在同一次转述里挑了支持自己结论的那个数**：QA 测的是「50k 行 3–4 ms，首次跑 10–11 ms」，我写进注释的是「3–4 ms」—— 把偏冷那次 11 ms 摘掉了。被 QA 当场打回 | 转述别人的测量时，**分布也要转**，不能只转中位数。这条与第 9 条同源：一次是文案里的期望值撒谎，一次是引用的数字撒谎，**都是让读者以为的比实际更好** |
| 17 | **QA 建议的修法在真实文件上不成立**：她建议「正向断言改为要求 `ACCESS EXCLUSIVE` 与 `COMMIT` 同一行」，能挡住整段删除。我实测删掉 0045 自己的锁段落 → 断言**仍然绿**，因为文件里还留着「0018/0039/0041 同样是 ACCESS EXCLUSIVE + 持到 COMMIT」这句类比，它本来就一行同含两词 | 建议也要在真实文件上验过才能采纳。**「听起来更严」不等于「更严」** —— 我把实测结果写进了断言注释，没采纳那个修法 |

**这一版的主题是「让诊断信息说真话」，而修它的过程中，三个人各自都写出过会说谎的诊断信息。**

- 我：`n > 1` 的失败文案写成「挡多了说明条件写宽了」，而判据拼错时实际是「一条都没挡住」——方向正相反；
- 我：指出「0044 不是建表」时，把 `federation_peers` 的建表迁移写成 0021（真源是 0023）；
- 我：**给出的替换论据「0045 比 0044 那次建索引小」也是错的**（比错对象 + 前提不定量），被 QA 的锁实测第二次推翻；
- 工程师：两条注释论据（「不锁表」、「0044 是建表」）被实测逐条推翻，且第二次是在修第一次的过程中新造的；
- 工程师：两条 `t.Fatalf` 的期望值写成字面文本，变异时打出「期望 LearningSkipNone」而实际期望是 `bot_home`；
- 工程师：**被要求逐句核事实时又自己抓出四条**（漏 CHECK 的不止 2 列、「越界值只有两个来源」无法证明、「三次事故」是自己归纳的、`federation_peers` 建在 0023）。

QA 用变异实验和锁实测把其中五条变成了可复现的证据。**这不是巧合，是同一个盲区**：写诊断信息的人，注意力在「让测试跑绿」上，
而诊断信息的读者是三个月后一个不知道当时在想什么的人。**凡是要被别人读的东西 —— 日志、注释、失败信息、论据 ——
都必须能被独立核对，而不是只能被相信。**

值得单独记一笔的是下面两件事：

1. 工程师那四条**没有任何人指出**，是他被要求「逐句核一遍」时自己抓到的。
   所以「要求交一张逐句核对表」这个动作，比任何一次具体纠错都值钱 ——
   它把一个靠运气触发的检查，变成了每次都要过的关口。**与其要求「写准确」，不如要求「把核对过程列出来」。**
2. 我那句替换论据被推翻，**是在工程师已经照它改完之后**。如果没有 QA 那一步实测，
   这一版就会以「修好了错论据」的样子发出去，而实际是**用一条新的错论据换掉了旧的**。
   **「改过了」不是「改对了」；中间缺的那一步永远是实测。**

具体到这次的漏：我写规格时要求了「三条只差一道闸的输入必须得到三个不同 reason」，
工程师也照做了，但对 `malformed` / `item_segment` 这两个**只出现在静态表里、
从没作为期望值出现**的常量，「三条」根本没覆盖到它们。三条断言覆盖的是「互相之间的差异」，
不是「每一个的取值」。**这两件事不是一回事，而只有后者能挡住「手滑写反」。**

**本版已修（`88024e4`）**：给运行期循环的每条 case 加了 `want LearningSkipReason` 期望值，
同一组互换现在会红在正确的地方（`malformed（id 非正数）：reason = "item_segment"，期望 "malformed"`）。
并加了一条防退化断言：**四条期望值必须互不相同** —— 否则「每条都等于自己的期望值」这件事，
在期望值被写成同一个时依然成立。

**返回点一共几个、本机能造出几个，写实数而不是「都验过了」**：`UpsertRemoteLearningItem` 一共
**13 个返回点**，其中 **5 个**不碰库就能造出状态（`malformed` / `item_home` / `item_segment` /
`bot_segment` / `no_store`），另外 **8 个**必须先有真库的行才能走到（`parent_missing`、
两个 err 上抛、`bot_home`、`bot_kind`、`no_op_upsert`、`applied`、`classify`）。
**本机能做变异实验的只有前 5 个**；后 8 个靠的是真库用例里的断言（那 5 条 `TestLearningFed*`
在本机是 SKIP，见第七节第 11 项）。QA 逐个变异了那 5 个（`malformed` / `item_home` /
`item_segment` / `bot_segment` / `bot_no_store`），**5/5 红**，红的位置都对；
其中 `malformed` ↔ `item_segment` 互换——**修前全绿的那个盲区**——现在也红在预期位置。

> 这里原来写的是「8 个返回点逐个变异，7/7 全红，剩 5 个必须真库」—— 三个数字**算不平**，
> 而 8 + 5 = 13 的算术又恰好通，所以它看起来像没写错。这正是本节第 12 条说的那种毛病：
> **一个能自洽的数字，仍然可能是错的**。以 13 / 5 / 8 为准。

变异实验是这个仓库第一次做的方式，代价极低（导出快照 → 改一处 → 跑测试 → 看谁红），
收获是「哪一条断言是真的、哪一条只是看起来在」。以后凡是新增枚举/分支/判据，都该跑一遍。

### 八、发布验证（2026-11-15 20:24，双节点）

```
tag     v0.54.0 → 3b109e2（rev-list 核对，不是 rev-parse —— annotated tag 给的是 tag 对象）
快照    releases/v0.54.0_20261115_202244（1158 文件）
二进制  与 HEAD 同源：vcs.revision=3b109e2ac0fa、vcs.modified=false
```

两端 `check-live.sh` **各 9/9 通过**（n0 `8081 8080`、n1 `8081 8080`）：

```
n0  healthz {"status":"ok","version":"v0.54.0","database":"up"}   首页 200
n1  healthz {"status":"ok","version":"v0.54.0","database":"up"}   首页 200（80/443）
```

**迁移 0045 真的跑了，而且 VALIDATE 成功了**（不是跳过分支）：

| | n0 | n1 |
|---|---|---|
| `schema_migrations` 最新 | `0045_home_node_range.sql` @ 20:23:26 | 同 @ 20:23:56 |
| `accounts_home_node_ck` | `convalidated = t` | `t` |
| `bot_learning_items_home_node_ck` | `t` | `t` |
| 越界行（两表） | 0 / 0 | 0 / 0 |

也就是说「`NOT VALID` + 扫存量 + 干净才 VALIDATE」这条链在真库上走的是**干净那一支**，
两个约束现在是**已校验**状态 —— 这是本节唯一一条不需要打折扣的读数。

### 七、已知遗留

| # | 事项 | 说明 |
|---|---|---|
| 1 | **另外 13 列节点号域仍无 CHECK**（本迁移只补 2 列） | `federation_friend_pending.peer_node`、`articles.origin_node`、`article_comments.origin_node`、`article_likes.origin_node`、`bot_personas.origin_node`、`messages.origin_node`、`image_blobs.origin_node`、`moments.home_node`、`moments.origin_node`、`moment_comments.home_node`、`moment_comments.origin_node`、`moment_likes.home_node`、`moment_likes.origin_node`（**这份清单来自线上 schema，不是源码 grep** —— 前两版都是这么错的，见第三节）。两端逐列实测越界 0 行，基线在第三节。**已知缺口，不是没见过**；本版不夹带是因为「把已验证过的 0045 重新打开」的代价大于收益。v0.55 单开一支，照 0045 的形状（`NOT VALID` + 扫存量 + 干净才 `VALIDATE`）做 |
| 2 | **夹具的 id 号段化没做** | 那 10 处造的仍是「小 id + 合法 `home_node`」，线上产生不出来（对端账号 id 必然在 `peer<<43` 号段内）。工程师做了静态核对：`PruneRemoteFriendships` / `UpsertRemoteFriendship` 的判据里**没有任何号段比较**，全是归属与相等性，所以改 id 不会动坏断言。但他在本机改完跑出来是 **SKIP**，不是绿 —— **「本机 SKIP 等于没验」**，所以留 v0.55 单独做，且必须 QA 真库跑绿才算验过 |
| 3 | 学习条目的**生产端到端仍未实证**（沿用 v0.53.0 裁决 C） | 不变。真 KEK 的 `Seal→JSON→Open` 往返已由单测覆盖，但「两个进程之间那一次真实往返」仍然没有 |
| 4 | `mustParseNodeID` 解析失败返回 `-1`，`home_node <> -1` 恒真 = 不排除任何行 | v0.53.1 遗留，不变。退化为近似旧口径，最多多一次无用对账 |
| 5 | 被跳过的墓碑仍计入 `pulled` | v0.53.1 遗留，不变（量具语义：跳过记 0 会让「通道在动」从日志消失） |
| 6 | 0044 的 `E4` 段在真库里恒为 0 行 | v0.53.0 遗留，记录在案，不处理 |
| 7 | 客户端下载清单 `/dl/latest.json` 仍是 `0.46.0` | v0.53.0 遗留，本版不动客户端产物 |
| 8 | `internal/bot` 之外**没有**其他已知 flake | 本版修掉唯一一条。若再有，按第六节第 5 条的方法先定量 |
| 9 | 仓库有个残留 detached worktree `/private/tmp/wt-v0384`（`6f7fa5c`） | 不是这几次产生的，没动它 |
| 10 | **更早两个提交（`c5feb59`/`cb64b01`）的注释断言没按本版标准重核** | 本版建立起「逐句核事实」的口径，用它回扫了 `8dc001f`/`5b7040e` 涉及的范围（44 条），但 `cb64b01` 那批（恒真判据、错数字、失效交叉引用）是按当时的口径核的。**不影响行为，v0.55 补做** |
| 11 | **13 个返回点里有 8 个在本机做不了变异实验**（`parent_missing` / 两个 err 上抛 / `bot_home` / `bot_kind` / `no_op_upsert` / `applied` / `classify`） | 它们需要真库的行状态或故障注入才能走到。本版对它们的信心来自真库用例里的断言，**不是来自变异实验** —— 两件事的强度不同，别混着说。想让它们也进变异网，v0.55 得给 `*Store` 加可注入的 pool 或错误钩子。附带一句：其中 `classify` 与两个 err 上抛是**原样透传**已有变量，改坏了编译器会报错 —— 但这只能算"编译器挡着"，**不能算"有断言"** |
| 12 | **断言 10 的正向半段守不住「0045 自己的段落」**：整段删掉它的锁讨论，断言仍绿（被一句别的迁移的类比满足） | 要让它只认 0045 自己的论述，判据得理解段落结构（比如给段落加机器可读标记，再按标记取文本）。**本版不做**，因为改动会引入新的误报面。已把这条实测写进断言注释，避免下一个读者高估它 |

## v0.53.1 — 已发（2026-11-15 09:35，双节点）

> **一句话：n0 自 11-13 起一条 n1 的朋友圈动态都收不到。不是网络、不是版本、
> 也不是「丢了几条」—— 是一条永远过不去的动态把整条通道楔死了，而日志里只有
> 每 60 秒两条 WARN，看起来很像噪音。**
>
> 根因是**同一个语义在两处用了两套判据**：接收端的校验层对「墓碑」放行，
> 落库层却用裸比较拒绝。两层对同一个输入给出相反结论，于是「校验通过」不再意味着
> 「应用会成功」——这正是最坏的那类分层：它让每一层的日志都各自说得通。

### 一、现象与实测证据

n0 每 60 秒刷两条 WARN，同一条动态、同一个 id，自 `11-13 00:00:54` 起累计 **6900 条**：

```
msg=联邦：朋友圈写入失败，转为全量重拉 node=n1 moment=mom_01a1bdf9628fab6f994260c41271
    err="对端 1 送来了归属为 0 的动态 mom_01a1…（越权）"
msg=联邦：朋友圈同步失败 node=n1 err="写入动态 mom_01a1… 失败：…（越权）"
```

两端库里的同一行（`psql` 只读查询）：

```
n0: home_node=0  origin_node=NULL  fed_seq=5     deleted_at=2026-11-09 09:43:23.706298+08
n1: home_node=0  origin_node=0     fed_seq=3060  deleted_at=2026-11-09 09:43:23.706298+08
```

读法：**n0 是这条动态的家节点**（`origin_node IS NULL` = 本机权威），11-09 删除；删除**已经正确传播**到 n1（两行 `deleted_at` 逐微秒相同），n1 那行是副本（`origin_node=0`）。

**后果不是日志噪音，但也不是「已经丢了内容」——两句话要分开说：**

- 命令 `SavePeerMomentProgress` 在 `syncMoments` 末尾，毒丸之前的条目每轮白跑一遍、
  **之后的条目永远拉不到**。游标实测停在 `3003`（＝毒丸 `fed_seq=3060` 的前一个可投递事件），
  自 11-13 起从未前进。
- **实际没有丢内容**：n1 唯一的自有动态是 11-11 那条（`fed_seq=3003`），在楔死之前已经同步成功，
  n0 的库里确实有它。所以这不是「过去两天少了 5 条」，而是**通道被楔死、此后任何新动态都收不到**。
  这个区分必须写清：写成「丢了两天的数据」是夸大，写成「只是日志噪音」是掩饰 ——
  **两者都会让下一次的判断偏掉。**

**楔子精确是哪一条，也值得记**：n1 在 `3003` 之后有 `3056`–`3064` 共 9 行，但其中
`3056`–`3059`、`3061`–`3064` 是**活副本**（`origin_node=0`、非墓碑），被老导出条件
（`origin_node IS NULL OR deleted_at IS NOT NULL`）排除了；**只有 `3060` 那一行墓碑同时满足
两个分量**，所以它是唯一进 feed 的一条。这就是日志里恰好是 `3060`、而不是它前面的 `3056` 的原因 ——
也说明「只放宽墓碑」这个方向是精确的，不是碰运气。

### 二、根因：两套判据，两个相反结论

1. `store/moments_fed.go` 的导出条件原本是 `(origin_node IS NULL OR deleted_at IS NOT NULL)`
   —— 「本机权威 **或** 是墓碑」。v0.38.5 加这一条是为了让「在副本上删除」能出得去。
   线上那条毒丸**既是副本、又是墓碑**，两个分量都占 → 进了 n1 的 feed →
   **n1 把 n0 自己的墓碑抖回给 n0**。
2. 接收端校验 `validateRemoteMoment`（`sync_moments.go:282`）用的是
   `tombstoneClaimsAllowed(home, peer, deletedAt != nil)`，**墓碑放行** → 过。
3. 落库 `applyRemoteMoment`（`:178`）是**裸比较** `w.HomeNode != peerNode` → 拒绝。
4. `sync_moments.go:111` 把这次失败当成「可能是父行顺序问题」→ 回退全量重拉、
   游标置 0 → 下一轮同一颗。**永久状态被判成了可重试状态。**

`restarted` 那次「允许一次全量重拉」保护的是**会自愈**的失败（父行后到）；
而越权**不会自愈**，用同一套重试语义接住它，等于每轮撞同一面墙。

> 这与 v0.49.4 记下的那条是同一个病：**同一件事在两处用两套判据，比只有一处更坏。**
> 第一次在账号行（「在不在」vs「active 且未软删」），这次在朋友圈归属。

### 三、改动（三处，缺一处就不成立）

**3.1 源端：不把对端自己的事件发回给对端**（`store/moments_fed.go`）

导出条件抽成两个常量，`feed` 与 `digest` **共用**，不留第二份定义的机会：

```go
contentExportWhere = `(origin_node IS NULL OR deleted_at IS NOT NULL) AND home_node <> $1`
likeExportWhere    = `(origin_node IS NULL OR removed_at IS NOT NULL) AND home_node <> $1`
```

`ListDirectoryMoments(ctx, peer int16, since, limit)` 增加 peer 入参；过滤挂在**每一段子查询**的 `WHERE` 里，不能提到外层 —— 外层先 `ORDER BY fed_seq LIMIT` 截断再过滤，会把本该投递的事件丢掉，被丢掉的那条会挡住它后面所有事件的投递位。

`home_node` 对三张表都是 `SMALLINT NOT NULL DEFAULT 0`（`0035_moments_fed.sql`），所以 `<>` 不存在「NULL 被静默排除」的问题 —— 这一条查过 DDL 才敢用。

**3.2 摘要与 feed 同口径**（`MomentDirectoryDigest(ctx, peer int16)`）

接收端用 `momentCountsDropped(st.Digest, p.Digest)` 判「对端条数变少 → 全量重拉」。
如果 feed 过滤了 peer 自有行、而摘要仍按全表算，就会得到一个**每轮都触发的
「条数减少 → 全量重拉」** —— 楔子拔掉了，换成同一个症状的另一行日志。
所以摘要必须描述「我准备发给你的那份目录」，而不是「我库里有多少行」。

**3.3 接收端：只在一个可自证安全的条件上自愈**（`fedsync/sync_moments.go`）

三条**同时**成立才视为无操作（`pulled++` 后跳过，不报错）：

> `w.DeletedAt != nil` 且 `w.HomeNode == 本机节点号` 且 **本机这一行已经 `deleted_at IS NOT NULL`**

理由：这条动态本来就是我的、而且我这边**已经删了**，对端说什么都不会改变任何状态，跳过是无损的。
新增最小查询 `store.MomentTombstoneState(ctx, momentID) → {Found, Deleted}`（只取一列布尔值，
不拉整行、不取密文；**故意不加 `deleted_at IS NULL` 过滤** —— 加了就永远查不到墓碑，例外会静默失效）。
查不到这一行 / 本机未删 / 查库失败 → **仍然报错**。

### 四、为什么不能放宽成「墓碑一律放行」

那等于允许**任何对端删我自己的动态**：一个被攻陷或写错的对端就能清空任意节点的朋友圈，
而且本地所有日志都正常。**名字叫「墓碑」不代表谁都能替你立碑。**

有意接受的代价写在明处：在副本上删除 n0 的动态，只能影响其它副本，回不到 n0。
这是取舍，不是遗漏。

### 五、测试与反向验证

| 层 | 内容 | 结果 |
|---|---|---|
| 编译 / 静态 | `go build ./...`、`go vet ./...` | 全仓通过，无输出 |
| 作用域用例 | `-run 'Learning\|Wire\|Moment'` 四个包 | **37 PASS / 0 FAIL / 5 SKIP**（SKIP 全是需 DSN 的真库用例） |
| 字节级守卫 | `TestWireLearningItemJSONKeys` / `TestToWireLearningItemRoundTrip` / `TestToRemoteLearningItemInverse` | 全绿（对应 v0.53.0 遗留第 11 项） |
| 墓碑回弹 | `TestApplyRemoteMomentBouncedOwnTombstone` **6 case，4 个必须报错** | 全绿；自号故意取 `0`（最容易被当哨兵的号），完整复刻线上 n0/n1 |

**反向验证做了三段，因为「跳过」和「根本没走这条路」必须分得开：**

1. 删掉 `BotID` 的 `json:"bot_id"` → 字节测试红（并**暴露出值比对那一半仍然是绿的** ——
   Go 的 `Unmarshal` 大小写不敏感，所以只比结构体的话 tag 丢了也全绿；这条正好证明
   「必须断言原始 JSON 键名」）→ 还原 → 绿，`git diff` 为空。
2. 把 `guardForeignMoment` 改回 v0.53.0 的裸比较 → 4 条应报错的 case 全红 → 还原 → 绿。
3. 改成「墓碑一律放行」→ 5 条必须报错的 case 全红 → 还原 → 绿。

### 六、发布前的真库烟测（不写入任何数据）

新写的两条 SQL 从没碰过真库，所以发布前在**两端生产库的事务里试跑再回滚**：

```
n0：digest_to_peer1 = 10-0-0（老口径 10-0-0  → 不变，不会误触发全量重拉）
    feed(peer=1, since=0) → m:10 条，c/l 各 0
    tombstone_state(毒丸) = t     ← 三条判据在线上同时成立，新守卫会跳过它并推进游标
n1：digest_to_peer0 = 1-0-0（老口径 1-0-0  → 不变）
    echo_of_n0_rows = 1           ← n1 要回弹给 n0 的行恰好只有毒丸这一条，修完一条不多一条不少
```

**滚动升级方向性**：新摘要只会**变大或相等**（把墓碑算了进来），而下游判据只在「变少」时触发，
所以混合版本期间不会出现假的全量重拉。

### 七、已知遗留

| # | 事项 | 说明 |
|---|---|---|
| 1 | `mustParseNodeID` 解析失败返回 `-1` 时，`home_node <> -1` 恒真 = 不排除任何行 | 退化为 v0.53.0 的近似口径，最多让对端多一次无用对账。反向选（排除全部）会让对端把整份目录判成「全被删」并立刻全量重拉，两害取轻。写在注释里 |
| 2 | 被跳过的墓碑仍计入 `pulled` | `pulled` 是「本轮处理条数」的量具（只进日志）。跳过记 0 会让「通道在动」从日志里消失 —— 上一版这个故障拖了两天，正是因为日志里除了两条 WARN 什么都看不到 |
| 3 | 学习条目的生产端到端仍未实证（沿用 v0.53.0 遗留第 11 项的裁决 C） | 本版只补了它的字节级守卫（见五），没有写生产库。那一项的结论不变 |

### 八、发布验证（双节点，2026-11-15 09:35）

**两端同版本、同一份构建产物**：`healthz v0.53.1`、`/api/v1/version` 的 `version` 与
`build_version` **双 `v0.53.1`**、`build_time` 逐字符相同 `2026-11-15T01:31:50Z`。
`check-live.sh` 两端各自 **9/9 全绿**。

**修复效果的三个判据，都在真机上取到了：**

1. **游标越过楔子（接收端守卫成立的证据）**
   n0 重启于 `09:33:04`，到 n1 的游标实测 `3003` → **`3060`**，写入时间 `09:34:05` ——
   **重启后的第一个同步周期就过去了**。这个位置此前卡了整整两天多。
   注意：`3060` 就是毒丸本身，游标停在它上面而不是更大的值，是因为 `3061`–`3064` 是活副本、
   按口径本来就该排除 —— **「停在 3060」正是正确结果，不是又一次卡住。**

2. **源端不再回弹（导出条件成立的证据）**
   n1 上「可投递给 n0 的集合」由 **2 → 1**：只发它自己那一条，回弹的墓碑被 `home_node <> $1` 排除
   （`would_send=1`、`now_excluded=1`）。

3. **摘要不误触发全量重拉（同口径成立的证据）**
   n0 收到的 n1 摘要为 `1-0-0`，与我在 n1 上按新口径试跑的值**逐字相同**；n1 侧新旧口径也同为 `1-0-0`。
   滚动窗口内没有出现「条数减少 → 全量重拉」。

**顺带纠正一条我先前说重了的话**：我曾在交接里写「n0 会用自己的 KEK 解开 n1 的正文」——
**这是错的**。朋友圈的线上格式传的是 `Text`（发送端用**自己的** KEK `Open` 出明文，接收端
再 `Seal` 成自己的密文），**密文不过线**。所以朋友圈通道**不是**跨节点解密的证据；
真正让密文过线的是学习条目（`BodyCipher` 原样搬运），那一条仍未实证（见第七节第 3 项）。

**一个操作层面的收获**：n0 上那两条「恒红」的 `check-live.sh` 断言，只要把**后端端口同时作为
nginx 端口**传进去（`./check-live.sh ~/dangerous 8080 8080`）就全绿 —— 它们本来就是参数化的，
恒红只是默认值没覆盖 cpolar 这种「后端直接对外」的入口形态。**下次改脚本时把这个形态写进默认推断，
而不是继续让大家记住"n0 那两条是红的"。**

## v0.53.0 — 已发（2026-11-15 09:01，双节点）

> **一句话：知识与记忆正式成为「机器人的资产」—— 管理界面能导入、能看、能删、能试召回；
> 机器人之间不可互见（补上了跨 bot 隔离守卫）；知识库跟着机器人跨节点走（联邦复制）。**
>
> 三件事听起来是三个功能，其实是同一个命题的三面：**这份数据属于哪个机器人、在哪台机器上
> 有效、谁有权写它**。前一版（v0.51/v0.52）把「能存能取」做完了，这一版补的是「归属于谁」。

### 一、隔离：三层本来就成立，但一层守卫都没有

需求原话是「**每个机器人有自己的知识库，自己的记忆，不能相互通用**」。核查结论：

| 环节 | 证据 | 状态 |
|---|---|---|
| 读 | `PickCandidates` / `Get` / `List` / `Stats` / `Archive` 五条 SQL 全带 `bot_id` | 成立 |
| 写 | 去重索引 `(bot_id, body_sha256)`、`(bot_id, owner_user_id, body_sha256)`，不是全局 sha | 成立 |
| 存 | 表以 `bot_id` 为第一维度，`home_node` / `fed_seq` 记归属 | 成立 |

**但整个 `bot/learn` 包零个跨 bot 断言。**现有真库用例只测自己那个 bot——将来任何人新写一个读方法
漏了 `bot_id`，测试依然全绿，而 A 的知识会出现在 B 的 prompt 里。这一版把它钉住：

- **假 DB 层** `TestEveryLearningQueryCarriesBotID`：11 条读写路径（`PickCandidates` 两种 scope、
  `Get`、`List` 三种条件组合、`Stats`、`Archive`、`Create` 两条 + 撞键后的去重查询），
  **每条在 `botID=7` 与 `botID=9` 上各跑一遍**——只跑一个的话，「把 7 写死」与「把调用方给的
  botID 传下去」两种实现都能过。
- **真库层** `TestLearningIsolationAcrossBots`：bot A 有 1 条知识 + 1 条记忆（owner=alice），
  bot B 空。七步：B 的 `List` / `Stats` / `Get` / `Archive` / `PickCandidates`（两种 scope）
  全部取不到或删不掉，**每一步都回查库确认 A 那条还在、state 仍 active**（`Archive` 返回 false
  不能当证据——它的契约是 `(bool, error)`，404 来自它前面那次 `Get`）；第 ⑦ 步是**正向对照**
  （A 自己取得到），没有它，「B 取不到」可能只是因为整条路径都不工作。

#### 🔴 这条判据的第一版是错的，注入实测才发现

最初写的判据是 `strings.Contains(sql, "bot_id")`。听起来无懈可击，但读路径的 SELECT 列清单
本来就有 `bot_id`（`metaColumns` 是 `id, bot_id, scope, ...`），所以**「WHERE 漏了 bot_id」的
语句照样含这个词**。把 `PickCandidates` 的 `bot_id = $1` 删掉做注入，`Contains` 版一声不响，
只有 `findByDigest`（列清单里没有 bot_id）变红。

改成 `bot_id = $`（**不钉占位符序号**——`List` 的 scope/owner 是可选条件，序号会变，
钉死了每次改都红一次假警报；这条守的是「有没有这条过滤」），`INSERT` 单独一支只看列清单。
六处注入各自变红（`PickCandidates` / `List` / `Stats` / `Archive` / `Get` / INSERT 列清单），
全部逐个注入→跑→还原。

**教训：判据必须和它要防的错误同构。**我想的是「WHERE 有没有 bot_id」，断言测的是
「SQL 里有没有这个词」——两者不是一件事。

### 二、界面：知识与记忆（`BotLearningCard`）

`web/src` 里此前 `learning` 零命中——七条后端接口早就有了（v0.51.0），运营方只能靠 CLI 喂数据。

| 位置 | 内容 |
|---|---|
| `BotLearningCard.tsx`（746 行） | 统计四格 → 知识/记忆双 tab → 导入区 → 列表 → 详情 → 试召回 |
| `learningLogic.ts`（312 行） | 零依赖纯函数：`canLoadList` / `canPreview` / `canImport` / `sourceLabel` / `pageLabel` / `splitPreviewSummary` |
| `learning-logic.selftest.ts`（51 项断言） | 已插进 `npm run build` 链（`test:learn`） |
| `botApi.ts`（+241 行） | 7 个方法 + 全部类型，字段逐字对齐 Go 的 json tag |
| `styles.css`（+106 行） | 只补真没有的三样；其余复用 `.ui-*` / `.bot-persona-*` |

**知识与记忆在界面上是两个 tab，区别只有一个但很关键**：知识对与该机器人对话的所有人可见；
记忆必须绑定到某一个人（`owner_username`），换个人对话就召回不到。记忆 tab 未填归属用户时
导入与列表全部禁用——**不发一次注定 400 的请求**。

「导入前必须预览」是**硬闸**，不是提示：文本/归属/类别/tab 任何一项变动都会作废预览，
预览里 `chunks=0`（纯空白文档）也拦。

### 三、联邦复制：知识库跟着机器人走（迁移 `0044`）

**这是本版最要紧的一处修正。**`bot_learning_items` 此前**不参与任何复制**（`fedsync` 里零命中），
后果是：

```
机器人 472 的家在 n0，对话在 n0 处理
在 lingofstyle.com（n1）导入一份知识 → 界面显示「导入成功，12 条」
                                     → n1 的列表里也确实看得到
                                     → 但 n0 一条都没有 → 永远召回不到，不报错
```

和 v0.52.0 那个 `bot_extract` 配置是同一类：**「配置成功」与「功能生效」是两件事**。
需求说的是「每个机器人有自己的知识库」——那这个库就该跟着机器人走，不该跟着「你在哪台机器上
点的按钮」走。

| 对象 | 说明 |
|---|---|
| `bot_learning_fed_seq` | 独立序列。**不是抄 `bot_personas`** ——那列的 `fed_seq` 写死 `0`、`UPDATE` 分支根本没有它、`WHERE fed_seq > 0` 的索引一行都不满足，是个预留列。本仓库真正在用的 fed_seq 机制是 accounts/rooms/articles/moments/article_event 那五张表 |
| 存量回填 | `UPDATE ... SET fed_seq = nextval(...) WHERE fed_seq = 0 ORDER BY id`。今天线上两端都是 0 行（空操作），但代码必须留着 |
| `bot_learning_fed_seq_idx` | 建在 `WHERE fed_seq > 0` 上（增量扫描只走这段） |
| `GET /api/v1/federation/learning?since=&limit=` | 与 articles/moments/rooms 同构的**拉**模式，鉴权用同一个 `authenticateS2S`，**先验签再查库**（否则陌生人能通过 503/500 的差异探出这台机器有没有学习条目） |

接收端三个冲突各有处理：主键 `id` 冲突用 `ON CONFLICT (id) DO UPDATE` 且**只改内容列**；
`(bot_id, body_sha256)` 撞 23505 → 计为 `skipped` 而不是让整轮失败（v0.52.0 刚为「23503 中止
整轮」修过一次，同一个坑不踩第二次）；`home_node` 不匹配时靠 `WHERE bot_learning_items.home_node = $13`
静默让位（PG 不报错、`RowsAffected=0`，比 Go 里先查后写少一个读-改-写窗口）。

🔴 **软删必须同一条语句带 `fed_seq`**：

```sql
UPDATE bot_learning_items
   SET state = 'archived', fed_seq = nextval('bot_learning_fed_seq'), updated_at = now()
 WHERE id = $1 AND bot_id = $2 AND state = 'active'
```

少了 `fed_seq` 这一项，归档事件永远不会离开本节点——**对端仍把这一行当 active，管理端显示
「已删除」，而对端的机器人还在把这条念出来**（可能是某人的住址、病史）。这比「没同步」严重。

#### 🔴 号段闸：删掉又放回，三个方向各只对了一半

`bot_id` 该不该用节点号段做准入，本版来回改了四次（`15dc1e6` 加 → `05cfafd` 删 →
`d5795ac` 放回 → `01e8fc3` 只删 fedsync 那一份）。**结论分三层，只看前两层会得出相反答案：**

1. **`bot_id` 有没有号段语义？有。** `accounts.id` 的列类型是 `BIGSERIAL`（`0001_init.sql:6`），
   看着就是普通自增小整数；但序列**起点**被启动流程抬到了 `node_id<<43`——
   `node_config.go:141` 白名单第一行就是 `{"accounts","accounts_id_seq"}`（v0.22.0 起），
   `main.go:582` 在**任何业务插入之前**执行，`needsRaise` 只抬不降。所以 n1 上新建账号的 id
   必 ≥ `1<<43`。**BIGSERIAL 只说明号是谁发的，不说明号从哪开始。**
2. **它能不能单独当准入判据？不能。** v0.22.0 序列抬高**之前**建的账号，id 仍是小整数；
   号段闸会把它们判成越权——永久跳过、不报错、日志写着"不属于节点 X"，与真因无关。
3. **那要不要删掉？不要。** 删掉之后，`bot_id` 指到本机不存在的号会走 `ParentMissing` →
   `fedsync/learning.go:156-165` 把游标回退到这一条前一格 → **整条学习通道永久停在那一条上**，
   每轮重来，只有 Warn。而号段闸在碰库前判 `Foreign`，`learning.go:166` 那一支是**推进游标**的
   永久跳过。一边是一条垃圾数据，一边是一台节点的知识同步停摆。

**最终形态：两道闸都留，判据不同。** 号段闸判「这个号是哪个节点发的」（零 RTT），
归属闸 `SELECT home_node FROM accounts WHERE id=$1` 判「这行账号现在归谁」（能抓 id 号段仍在对端、
`home_node` 却被人工改成本机的那种形态）。**它们重复的是目的，不重复语义**——这一点是我最初判断错的地方：
「判据只能有一处」说的是同一个语义不要两份实现，不是同一件事不要两道防线。

fedsync 校验器里那份**第三份**号段闸（`learning.go:248`）最终删了：它是 `return fmt.Errorf`，
会让整页/整轮失败、游标不推进，与 store 的逐条跳过**不等价**，而它的检测能力已被 store 完全覆盖。

**误杀面已由 QA 真库裁定：0 行，零暴露。** 判据（两端只读实测）：

```
n0：全局仅 1 台 bot（id=472，home_node=0，legacy 小 id）；home_node=0 的 human 17 行、home_node=1 的 human 11 行
n1：没有归属自己的 bot（home_node=1 的 bot 0 行）；home_node=0 的 bot 1 行是 472 的副本、human 28 行；home_node=1 的 human 5 行，legacy_small_id=0
n1：accounts_id_seq.last_value = 8796093022381 = (1<<43) + 173   ← 序列确实被抬过
```

对端拉取时 `peerNode=0 → base=0`，号段闸恒真，一条都不会误杀。**所以「v0.22.0 之前的账号 id 是小整数」
是一条真实存在但当前零暴露的边界，不是活着的缺陷**：闸保留，出现越界行时的处置是「那台机器人的条目
不可跨节点」，不是删闸。

⚠️ **这条裁定差点被一个恒真的判据糊过去。** 第一版查询写的是
`min(id) >= (home_node::bigint << 43)` —— 它在 `home_node = 0` 上**恒真**（任何正整数都 ≥ 0），
而 n0 的全部账号 `home_node` 都是 0，n1 也有一半账号是 0。也就是说这一行永远打 `all_in_range=true`，
**等于把 0 号节点整个排除在检查之外，而 0 号节点正是唯一有机器人的那台**。
换成逐行区间判据才有意义：`id ∈ [home_node<<43, (home_node+1)<<43)`，两端结果如下——

```
n1：home_node=0 count=29 min=1 max=479               全在段内；home_node=1 count=5  min=(1<<43) max=(1<<43)+129 全在段内
n0：home_node=0 count=18 min=1 max=479               全在段内；home_node=1 count=11 min=(1<<43) max=(1<<43)+129 全在段内
越界行明细：两端都是 0 行
```

那个草案查询还有**第二个缺陷**，比「0 号节点恒真」更隐蔽：`min(id) >= …` 只看得见**低于下界**的越界，
看不见**高于上界**的。一行 `id = base + 2^43`（越进下一个节点号段）不会改变 `min`，照样打绿。
正确形状是逐行双向判据：

```sql
count(*) FILTER (WHERE id <  (home_node::bigint << 43)
                    OR id >= (home_node::bigint << 43) + (1::bigint << 43)) AS out_of_range
```

**判据本身要有反向对照，和测试一样。**「0 行越界」与「根本没在检查」在输出上长得一模一样 ——
今天已经是第三次同一族的坑（`strings` 看不见中文、`cut -c1-220` 截断制造假 bug、恒真谓词）。
所以裁定 SQL 必须连一份**已知答案的样本**一起跑：

```sql
WITH t(home_node, id) AS (
  VALUES (0::smallint, 5::bigint),             -- 期望 true：n0 的小 id 合法
         (1::smallint, 5::bigint),             -- 期望 false：n1 的号段却给了小 id
         (1::smallint, (1::bigint<<43) + 9),   -- 期望 true：n1 号段内
         (1::smallint, (2::bigint<<43) + 9)    -- 期望 false：越进 n2 号段
)
SELECT home_node, id, id >= (home_node::bigint << 43)
   AND id < (home_node::bigint << 43) + (1::bigint << 43) AS in_range FROM t;
```

四行里必须有两行 `false`。**四行全 true 就说明谓词写错了，那么主查询的「0 行越界」也不可信。**

### 四、来源语义：三条入口分得清

原来批量导入接口硬编码 `Source: learn.SourceExtract`，而 `SourceExtract` 的定义是「机器代为抽取
的两条入口共用（管理端切块导入 + 对话抽取）」。于是**运营方在界面上分不出「我导进去的知识」
和「它从对话里自己拣的记忆」**——而后者是模型猜的，正是需要能清理的那部分。

| 入口 | 改前 | 改后 |
|---|---|---|
| 后台单条录入 | `admin` | `admin` |
| 后台批量导入 | **`extract`** | **`admin`** |
| CLI（`bot-teach` / `bot-feed`） | `cli` / **缺省落 admin** | `cli`（`bot-feed` 补上了） |
| 对话抽取管线 | `extract` | `extract`（不动） |

`admin` 的语义是「管理后台录入」（含单条与批量，两者都是人发起的）——所以界面上它叫「后台录入」，
而不是「后台导入」。`SourceExtract` 的注释同步收窄到「只剩抽取管线」，与 `extract_run.go:293`
那句「管理端据此区分人喂的与自己学的」终于一致。

### 五、这一版踩到的六个坑（都值得记住）

1. **注释写了，SQL 没写。**`Archive` 用七行注释论证「`fed_seq` 必须和归档在同一条语句里」，
   而 `SET` 子句里没有它。这类错误比「完全没写」更危险：review 的人读到注释会认为已经处理了。
   自检办法很笨但有效——**注释里提到的每个列名，回去 grep 一遍它是否真在语句里**。
   它没有编译器兜。
2. **工作区被整文件写回覆盖。**一位工程师为做注入实证用 `cp` 快照还原产品文件，把另一位五分钟前
   写的改动抹掉了。他的溯源结论值得单独记：**「diff 里没有我的改动痕迹」不等于「文件内容是我的」**。
   流程修正：注入实证一律 `git worktree add` 到 `/tmp`，不碰共享工作区；小范围替换用 `Edit` 不用整文件写回。
3. **用过期证据下判断。**我看了一份上一版提交的 `--stat` 就断定「该做的没做」，冤枉了人。
   往后核交付只认两种东西：对方给的 hash 上跑的 `git show --stat <hash>`，或者自己
   `git log -1` 之后立刻跑的 stat。

4. **夹具不现实 → 假红 → 有人真去删掉了保护。** 一位工程师在测试库里造了
   `bot_id=55, home_node=1` 的条目（`INSERT` 不给 id，`BIGSERIAL` 在 node=0 的测试库上发的是小整数；
   `home_node=1` 是手填的），跑出 `SkippedForeign`，据此报了「阻塞级缺陷：对端送来的每一条都被判越权」，
   并提交删掉了号段闸。**而这个组合线上造不出来**——n1 的新账号 id 必 ≥ `1<<43`。他证明的是
   「闸拒绝了一个系统不可能产生的输入」。
   反面的形态同一轮也出现了：另有一处夹具用 `BIGSERIAL` 给小 id 却断言 `peer=1` 的行为，
   一旦校验收紧就会**假红**；假红的下一步就是有人去删闸。
   **两个方向同一个病：测的是夹具的缺陷，不是代码的缺陷。** 判据只有一条——
   动手注入之前先确认「我要喂进去的那个输入，系统在生产里能不能产生」；
   对端夹具一律显式给 `(node<<43)|seq`（`bot_fed_test.go:252` 的 `uniqueAccountID` 是全仓
   唯一从一开始就合不变量的写法）。

5. **我自己的验收清单写错了端点，差点让一条判据失效。** 清单里写「打 `/healthz` 看 `build_version`」，
   但 `/healthz`（`app.go:159` → `handleHealth`）与 `/api/v1/version`（`app.go:196` → `handleVersion`）
   是**两个 handler**，前者响应体里**根本没有 `build_version` 这个 key**（不是空串，是压根没有）。
   照清单跑的人只有两条路：以为字段丢了去误报，或者只看到 `version` 就收工 —— 而**只看 `version`
   正是这个项目踩过的坑**（`version.go:40-49`：env 与二进制错配时 `version` 照旧显示新版本，
   只有 `build_version` 暴露错配，v0.44.0 起它还会让客户端横幅永远消不掉）。
   所以清单必须**两个端点都打**：`/healthz` 看 `version`+`database`，`/api/v1/version` 看
   `build_version`+`build_time`。同类形态同一轮还出现了两次：QA 按 8080 打 n1 拿到空串
   （n1 是 8081，端口用错，误以为服务没起）；我自己把 `releases/CURRENT` 的目录名记短了一截。
   **「量具用错」和「被测对象坏了」在输出上都是"什么都没有"。**

6. **`check-live.sh` 在 n0 上有两条恒红，原因是断言与部署结构不匹配。**
   `首页 80/443`、`/dl 对外端口` 两条瞄的是 nginx 上的 root，而 n0 的对外路径是
   cpolar → `127.0.0.1:8080` **直连后端**，nginx 自 2026-11-06 23:46 启动至今从未监听 80/443。
   实测：8080 直连首页 200、公网入口 200、`/dl/latest.json` 也是 200 / 367B 且与直连**逐字节相同**。
   **恒红的断言与恒真的判据是一枚硬币的两面** —— 都让「红/绿」不再承载信息，
   区别只是前者让人习惯忽略告警、后者让人以为检查过了。**记作环境结构，不是发布缺陷**，
   但下次改 `check-live.sh` 时要把 n0 的入口形态参数化，不要留在"大家都知道那两条是红的"。

### 六、测试与证据

| 层 | 内容 | 结果 |
|---|---|---|
| 无库（假 DB） | 11 条路径 × 2 个 botID 必带 `bot_id` | 本机全绿 |
| 前端纯函数 | `learning-logic.selftest.ts` 51 项，已进 `npm run build` | 全绿 |
| 前端反向验证 | 把 `canImport` 的预览闸短路成 `if (false && …)` → 1/51 失败 → 还原 | 证明断言有效 |
| 后端全量 | `go test ./...`（ref `7ac4f2f`） | **858 PASS / 0 FAIL / 25 SKIP**，`build` 0、`vet` 0 |
| 真库 · 学习条目联邦 | `go test ./internal/store/ -run TestLearningFed` | **5/5 PASS，0 SKIP**（来回 + 归属不被顶掉 + 越权 home_node + 越权 bot + `RowsAffected=0` 不算写入） |
| 真库 · 学习条目本体 | `go test ./internal/bot/learn/ -run 'TestLearning(Migration0041Applied\|StoreAgainstPostgres\|IsolationAcrossBots)'` | **3/3 PASS，0 SKIP**（跨 bot 七步含第 ⑦ 正向对照） |
| 真库 · 迁移 0044 | 空库迁到 head，四项 | 全链 44 条 `numbering_gaps=0`；`bot_learning_fed_seq` + 部分索引 `WHERE (fed_seq > 0)` + `federation_peers.learning_cursor` 都在；存量回填 `fed_seq` 由 0 → 17 且进增量窗口；再跑一次 `ROW_COUNT=0`、值不变 |
| 线上两端（**部署前**，只读） | 迁移水位 / 表行数 / 序列 | 均为 `max=0043`、`bot_learning_items=0`、`bot_learning_fed_seq` 尚不存在、`learning_cursor` 列尚无 |
| 线上两端（**部署后**，只读） | 迁移水位 / 表 / 索引 / 游标 | 两端 `migrations=44 max=0044_bot_learning_fed.sql`；`bot_learning_items=0`；`bot_learning_fed_seq` 存在且 `last_value=NULL`（**一次 `nextval` 都没取过 —— 比"0 行"更硬，它排除了"有过行又删了"**）；索引原文含 `WHERE (fed_seq > 0)`（确认是部分索引，不是全表）；`peer_cursors` 两端 `0:0`（从未搬过任何条目）；`/healthz` → `version=v0.53.0 database=up`；`/api/v1/version` 两端 `version=build_version=v0.53.0`、`build_time` **逐字符相同** `2026-11-15T00:58:16Z`（两端跑的是同一份构建产物，不是各编一次 —— 这比"版本号相同"更强） |

> 两条门禁纪律写在这里，因为它们是这一轮唯一挡在「SKIP 也绿」前面的东西：
> **(a)** `-run` 用**前缀** `TestLearningFed` 而不是单个函数名 —— 这一族现在 5 条，只钉一条会让后四条悄悄 SKIP，而包级仍然打印 `ok`；
> **(b)** `SKIP > 0` 直接判红，不看 `go exit`。不带 DSN 时 `--- SKIP: …` 四条 + `ok  package` 是同时出现的。

### 七、已知遗留（不在本版范围，记账）

| # | 事项 | 为什么不并进本版 | 下一版怎么处理 |
|---|---|---|---|
| 1 | ~~**`bot_id` 可以指向对端自己的普通用户账号**（两道闸只看「号在谁的段里」「这行现在归谁」，不看这行是不是机器人）~~ → **本版已落地（`7ac4f2f`）** | 我按冻结原则先记了账，而工程师在冻结令到达前已经写完并自测——**两条消息交叉**。核对过：改动正确、`go build` + 三个包本地复跑全绿，故采纳而不是回退（为一个 hash 去回退一个正确改动是本末倒置） | 已补第三道闸：`SELECT home_node, account_kind` **同一次查询**取回（多一列、零 RTT），`<> 'bot'` → `LearningSkippedForeign`（**永久跳过，不是 `ParentMissing`**——后者会 holdback 卡通道）。用例三条：指向本机机器人 → `Foreign`、指向**对端自己的普通用户** → `Foreign`、指向对端机器人 → `Applied` |
| 2 | `accounts.home_node`（`0021_federation_base.sql:46`）与 `bot_learning_items.home_node`（`0041_bot_learning.sql:114`）是全仓**唯一两处缺** `CHECK (home_node BETWEEN 0 AND 1023)` 的联邦节点号列，其余 13 处（0030/0031/0033/0036×2/0039/0042 …）都有。**「合法节点号」目前靠记忆维持，不靠约束** | 改它就是改 0044，QA 的迁移四项要重跑；且当前写入方的值只来自 `peerNode` 与本机 `nodeID`，不可达 | 0045 一次性补齐，用 `ADD CONSTRAINT ... NOT VALID` + `VALIDATE` 两步（先扫存量再校验，别让一条脏行把迁移挡在启动路上） |
| 3 | **对端夹具 10 处**用 `insertPendingFriendTestAccount` 让 `BIGSERIAL` 发号、手填 `home_node=peer`，造出的是线上产生不出来的行；另有 `peer := int16(1000 + nano%30000)`（1000..30999）超出合法域 0..1023，而 `accounts.home_node` 恰好没有域 CHECK，所以插得进去 | 它修的是**潜伏的假红**（今天不红，将来收紧校验就集体红，而红的样子会让人以为新校验错了——本轮已经发生过一次）；且改夹具会动 QA 正在跑的 ref | 发版后第一笔：`allocRemoteAccountID(node)` + `insertRemoteAccountWithID(id, home)` 两个 helper，10 处各改一行，节点号收到 `1..1023`。`home_node=0` 的调用点**不换**（本机账号本来就该是小 id） |
| 4 | **两层对同一个输入故意得出相反结论**：fedsync 校验器接受 `bot_id=55`（遗留账号必须能同步，`01e8fc3` 的 `legacy` 用例），store 却按号段判 `Foreign` 永久跳过。只看单侧测试会得到「遗留机器人的知识能同步到镜像」这个**错误心智模型**，而实际语义是「只在这一层合法」 | 纯注释改动，牵涉两个包，与本版行为无关 | 两处测试各加一句交叉引用：「本层接受的合法性不代表能落库，归属判定见 `store.UpsertRemoteLearningItem`」 |
| 5 | `fedsync/bots.go:151` 对 `AccountID`（同样就是 `accounts.id`）也有一条号段闸，与本次同源；本轮只审了 learning 通道 | 未审的通道，改它有连锁影响（机器人配置通道的既有行为） | 单独一轮，把「号段 vs 归属」这件事在那一层也判一次，并补遗留账号用例 |
| 7 | **拒绝理由不可归因**：store 侧 6 处拒绝返回点（`bot_learning_fed.go` 的 `:265/:269/:317/:358/:360/:390`）**全部塌缩成 `LearningSkippedForeign`**，`fedsync/learning.go:171` 的 Warn 只带 `outcome` 整数，**没有任何理由字符串**。真出事时（「B 机器人突然知道 A 的知识」）日志无法区分是号段闸、归属闸、类别闸还是静默让位拦下的，也就无法区分「被闸拦下」与「23505 跳过」 | 新枚举值若落进 fedsync 那个 `switch` 的空档就没人计数（v0.52.0 的教训）；要改就得「枚举 + switch + `String()`」同一笔做完，不适合在冻树期动 | **下一版硬需求**（不是可选优化）。形状：保留计数用的大类，另加归因维度 —— `LearningUpsertOutcome`（值域不变，计数逻辑一行不改）+ `LearningSkipReason`（`bot_segment` / `bot_home` / `bot_kind` / `item_segment` / `item_home` / `no_op_upsert` / `check_violation` / `no_store`），Warn 直接打 `reason`。**「日志无法归因，就是对运维者撒谎的一种」** —— 与 v0.49.1 那个 `error_class=unknown` 把上游 402 伪装成代码 bug 同族 |
| 8 | **同一个错数字有两个副本**：`node_config.go:105` 的注释与 `node_config_test.go:22` 用例表里的注释都写着 `1023<<43 = 8998093269532672`，真值 `8998403161718784`，**差 `309892186112`**（到 `MAX_SAFE_INTEGER` 的真余量是 `2^43-1 = 8796093022207`）。真正的硬理由也比注释里那句强：`1023<<43 + 2^43 - 1 = 9007199254740991` **恰好等于** `MAX_SAFE_INTEGER`，`1024<<43` 是第一个溢出值 —— **10 位节点号是紧的，一个 bit 都不能多给**。测试里那一份更值得记：同一张表上 `{1, 1<<43}`、`{2, 2<<43}` 两行的注释**是对的**，读者看到一行对一行错，没有依据判断该信哪个；而**注释里的字面量没有任何断言能抓住**（`TestGlobalIDBaseFitsJSNumber` 比的是 `globalIDBase(1023)+(2^43-1) <= 2^53-1`，两边同步变，注释永远是自由文本） | 运行时不参与（`globalIDBase` 只用 `nodeID<<43`）；`node_config.go` 有既有 gofmt 漂移，单独立一笔、不与夹具提交混 | 下一版**单独一笔、两个文件**。**修法不要换成另一个手算常数**（换成 `8998403161718784` 仍然依赖手算，下次改 `GlobalIDShift` 还会错），写成不依赖手算的等价式：`(1023<<43)+(2^43-1)` 恰好等于 `Number.MAX_SAFE_INTEGER`、`1024<<43` 是第一个溢出值 —— 与测试用同一个式子，将来改位移位数时注释和测试会一起显得可疑。**发现来源：工程师二（`node_config.go`）、工程师一（补出测试里那一份）** |
| 9 | **迁移 0044 的 `E4` 段「兜底再补一次号」在真库里恒为 0 行**（B 段已补完），只在滚动重启的并发窗口里才有意义 | 一次性临时库里造不出并发写入，QA 如实记为「设计上接受、**未验证**」——不为了让它绿去构造场景 | 不处理；记录在此，避免日后有人把它当「已验证」 |
| 10 | 迁移 0044 的 `E4` 之外，本版**代码层面**的假设都已被真库门禁覆盖（**但生产端到端未实证，见第 11 项**） | — | — |
| 11 | **生产环境跨节点复制的一次真实往返：未实证（裁决 C）** | 唯一能实证它的办法是往**活着的** `mengziyi`（id=472，7 天内还有 11 条消息）里写一条学习条目。三个选项摆过：**A** 写一句我发明的内容并保留 —— 等于把我刚删掉的「机器人台词」从后门放回来（用户红线：机器人说什么归他）；**B** 写标记串再 SQL 硬删 —— 残留 `admin_audit` + WAL + 备份，且软删走 `state='archived'` 还会涨 `fed_seq`，`items_total` 0→2 回不到 0，等于把本版刚验收的「两端 0 行」自己作废；**C** 不写 | **选 C**。替代覆盖三层：① `WireLearningItem` 逐字段 golden（精确 json 键名 + `[]byte` 走 base64 而非数组）；② `toWireLearningItem` → marshal → unmarshal → `validateRemoteLearningItem` → `toRemoteLearningItem` 往返等价（证明这两个映射函数互逆 —— **此前没有任何东西保证这一点**，17 条既有用例全是手工构造结构体、一个字节都不过）；③ 真 KEK 做 `Seal` → marshal → unmarshal → `Open`，断言明文逐字相同。**传输层另有活证**：n0 每 60 秒收到 n1 的报文且**解码成功**（失败发生在解码**之后**的归属判据），说明 HTTP / S2S 验签 / 信封解包 / JSON 解码四层在两端之间是活的。**仍未覆盖的只剩「学习条目那几个键名在真实进程间的那一次往返」——这一条不许被任何人写成"已验证"** |
| 12 | 🔴 **朋友圈跨节点同步在 n0 上已中断（现网，非本版引入）**：n1 把 n0 **自己的墓碑**抖回给 n0 —— `validateRemoteMoment:282` 的 `tombstoneClaimsAllowed` 放行墓碑，`applyRemoteMoment:178` 的裸比较又拒绝，两个判据对同一行给出**相反**结论；随后 `sync_moments.go:111` 回退全量重拉、游标归 0、下一轮同一颗。自 11-13 00:00:54 起每 60 秒重演，6900 条 WARN，**n0 一条 n1 的动态都没收到** | 与本版功能无关：它是 v0.38.5「把 feed 归属条件放宽到墓碑」时留下的两套判据；本版发布后复核时由 QA 发现 | **v0.53.1 处理中**：源端 `ListDirectoryMoments` 增加 peer 入参、过滤 `home_node <> peer`（`MomentDirectoryDigest` **必须同口径**，否则拔掉楔子换来「条数减少 → 全量重拉」的同一个症状）；接收端仅在「墓碑 + 归属本机 + 本机该行已删」三条**同时**成立时跳过。**不得放宽成"墓碑一律放行"** —— 那等于允许对端删我自己的动态，名字叫墓碑不代表谁都能替你立碑 |
| 13 | 客户端下载清单 `/dl/latest.json` 仍是 `0.46.0`，服务端已是 `v0.53.0` | 本版不动客户端产物 | 下次发客户端时一并更新；在此之前别让 `check-live.sh` 或任何人把它当成「版本没发上去」 |

### 八、这一轮的方法论（比代码更该留下的东西）

写在这里因为它是本版唯一可复用的产出：**四个人在同一件事上各栽了一次，栽的方式互不相同。**

| 谁 | 怎么栽的 | 判据 |
|---|---|---|
| 我（负责人） | 把「拒绝理由不同」推成「错误码不同」，没看返回点 | 断言「返回什么、日志写什么」必须去看返回点和日志行 |
| 工程师一 | 在 node=0 的测试库里造 `bot_id=55, home_node=1`，跑出 `SkippedForeign` 就报「阻塞级」，并删掉了闸 | 注入前先确认「喂进去的输入，生产里能不能产生」 |
| 工程师二 | 照着自己上一轮写的代码删闸，注释里写「bot_id 没有号段语义」 | 注释不能当选据；DDL 只说明号是谁发的，不说明号从哪开始 |
| QA | 按 `05cfafd` 的**注释**认定号段闸是 bug，写了探针当证据 | 同上，注释不是证据，执行路径才是 |

四次都指向同一句话：**能引用但不可验证的说法，比没有说法更危险。** 它的三个变体在本版各出现过：
注释里的判据（工程师一/二）、注释里的数字（`1023<<43` 错 3.1×10^11）、以及一个不存在的用例名
（我编的 `AcceptsOnlyInSegment`，真实是 `TestUpsertRemoteLearningItemRefusesForeignBotID`）。
**机械对策**：引用任何 hash / 函数名 / 用例名 / 行号 / 数字前，先跑一次 `git rev-parse --short`
或 `grep -n` 或算一遍，把原始输出贴出来；没贴就算没说。

再加一条针对**判据自身**的：**每个「0 命中 / 0 越界 / 全绿」的判据，都要带一份已知答案的样本一起跑。**
因为「0 行」与「根本没在检查」在输出上无法区分 —— 本版的账号号段裁定就差点栽在这里
（`min(id) >= home_node<<43` 在 `home_node=0` 上恒真，而 0 号节点正是唯一有机器人的那台）。
判据不报错，只是永远给出同一个答案，这是它比错误结论更难发现的原因。

## v0.52.0 — 已发（2026-11-15 01:26，双节点）

> **一句话：机器人成功回话之后，异步看一小段最近的对话，按**运营方自己写的**提示词
> 把值得长期记住的东西落成 v0.51.0 的记忆条目（`scope=user`、`owner=对话用户`、
> `source=extract`）。默认关闭，没配提示词就一行代码路径都不跑。**

> 🔴 **零内置提示词**：本版新增的代码 / 迁移 / 测试夹具 / 文档里**没有任何一句**
> 「要发给模型的话」。抽取提示词存在 `bot_extract_settings.prompt_cipher`（密文），
> system 段原样取出、原样发走。测试里只用无意义占位串（`prompt-under-test`）证明
> 「传进去了 / 解密出来了 / 没进日志」。

### 一、迁移 `0042_bot_extract.sql`

| 对象 | 说明 |
|---|---|
| `bot_extract_settings` | 一个机器人一份（`bot_id` PK，`ON DELETE CASCADE`） |
| `prompt_cipher` | 抽取提示词**密文**，AAD = `extract:<bot_id>:prompt`（`crypto.ExtractAAD`） |
| `prompt_sha256` | 32 字节摘要：不解密就能判断「提示词改没改」（同明文两次加密密文不同，摘要相同） |
| `prompt_chars` | 提示词字符数（明文列）。「长度不是内容」，读配置不必解密 |
| `enabled` | 默认 `FALSE`。这个功能会产生模型费用，必须显式打开 |
| `slot` / `min_chars` / `max_per_turn` / `cooldown_sec` | 槽位（NULL = 复用主槽）/ 太短不抽 / 单次落几条 / 同会话冷却 |
| `bot_extract_prompt_ck` | `CHECK ((NOT enabled) OR prompt_cipher IS NOT NULL)` —— 「开着但没有提示词」这个半死状态在库层就写不进去 |
| `admin_audit_action_check` | 整体重建：既有 **61** 值逐字保留 + 2 个新动作（`bot_extract_update` / `bot_extract_disable`）= **63** 值 |

- 迁移自带 DO 块自检：12 列 / `bot_extract_prompt_ck` / 白名单约束唯一 /
  **值数 = 63** / 两个新动作在 / 抽查既有动作没丢（`bot_learning_*`、`bot_persona_export`、
  `version_announce`、`node_demote_admins`…）。
- 回滚清单写在文件末注释块里：删表 + 白名单退回 61 值（中间不留空窗，否则 `InsertAudit` 23514）。

### 二、输出契约（`docs/EXTRACT-contract-v1.0.md`）

```json
{"items":[{"kind":"fact|episode|relation","title":"≤60字","body":"≤500字","confidence":0.0}]}
```

| 行为 | 裁决 |
|---|---|
| 读取 | **宽容**：剥 markdown 围栏、剥前后废话、`items` 缺失 / `null` / `{}` 都当 0 条 |
| 校验 | **严格**：单条非法（kind / title / body / confidence）只丢那一条，同批合法的照常落库 |
| 超长 | **丢弃不截断**（截断会产生半句话，与 `learn/budget.go` 同一裁决） |
| 非法 JSON | **不重试**，记 `error_class=extract_parse`（重试只再烧一次钱） |
| `kind=knowledge` | 拒收：知识是 bot 级，不能从「某个人的对话」抽出来塞进他的记忆 |

### 三、执行时机与护栏

| 位置 | 事实 |
|---|---|
| 触发点 | `server/internal/bot/service.go` 的 `run()`：`recordLog(Outcome:"ok")` **之后** `enqueueExtract` —— 只有回复真的落库并推出去，才算一次有效对话 |
| 异步 | 独立有界队列（128）+ 2 个 worker + 非阻塞 `select/default`。队列满只丢抽取任务，**绝不阻塞回话**（N1 的同一把尺子） |
| 输入 | 最近 12 条文本消息（跳过撤回 / 注销 / 非文本），序列化成 `[{"role","text"}]` JSON；文本上限 **2000 字符**，从最近往前装、装不下丢最早的 |
| 耗时 ctx | worker 用 `s.ctx` 派生，**不复用回话的 ctx**（回话结束不能把抽取一起掐死） |
| 四层成本护栏 | ①`enabled`/有提示词 ②同会话 `cooldown_sec` ③单 bot 每日 200 次（进程内计数，超了静默 + WARN）④`min_chars` |
| 归属 | `scope=user`、`owner=` 本次触发的 `ev.SenderID`、`source='extract'`；`SenderID<=0` 直接不入队 |
| 去重 | 复用 `learn.Store.Create` 的部分唯一索引 |
| 请求形状 | system **只有**运营方提示词；对话作为一条 user 消息的 JSON 数据；不流式、不走 failover、`max_tokens=1024` |

### 四、后台接口（`withAdmin`，注册在 `GET /admin/bots/{id}` 之前）

| 方法 | 路径 | 说明 |
|---|---|---|
| `GET` | `/api/v1/admin/bots/{id}/extract` | `{enabled, has_prompt, prompt_chars, slot, min_chars, max_per_turn, cooldown_sec}` —— **绝不返回提示词全文**，连摘要都不返回 |
| `PUT` | `/api/v1/admin/bots/{id}/extract` | 改配置。`prompt: ""` = 清空，**并同时把 `enabled` 落成 `false`** |

- 审计 detail 只有 `enabled / prompt_chars / max_per_turn / cooldown_sec`，**绝不放正文**。
- 动作放独立切片 `botExtractAuditActions`（不动 `botAuditActions`：`bot_test.go` 断言长度 11；
  也不混进 `botLearningAuditActions`：迁移 0041 的白名单守卫按它算 58→61）。
- 错误映射：`prompt_required` / `extract_invalid` → 400，`cipher_unavailable` / `extract_unavailable` → 503。

### 五、测试

单测（无库）覆盖 8 类：

1. `enabled=false` → 模型调用 **0** 次（且不写库、不解密提示词、配置只读 1 次）；
2. 没有配置行 / 提示词为空 / `prompt_chars` 越界 → 调用 **0** 次；
3. 合法 JSON 逐字段落库 —— 🔴 断言 `json.Marshal` 之后的字节（`"Scope":"user"` /
   `"OwnerUserID":1001` / `"Source":"extract"` / `"Confidence":0.9`），不是只测结构体字段；
4. `items:null` / `{}` / 非法 JSON / `confidence` 越界 / 正文超长 → 0 条 + 恰好 1 条日志
   （非法 JSON 只调 1 次，不重试）；单条非法只丢该条；
5. 超 `max_per_turn` 只落前 N（顺序与模型给出的一致）；
6. 跨 owner 隔离（两个 owner 各写各的，序列化后也不串）；
7. 抽取失败不影响回话（`run()` 全链路：回复照常落库 + `outcome=ok`）；
8. 审计不含正文（源码层断言四个键 + 不含 `prompt` 变量）。

另含：队列满不阻塞、冷却 / 日上限、对话太短不抽、payload 是 JSON 数组而非拼接文案、
`slot` 三态解析、响应体键集合白名单。

真库（`DANGEROUS_TEST_DATABASE_URL`，未设置则 skip）3 条：

1. `0042` 已应用 + 白名单 total / distinct 都 = **63** + 新动作在 + 既有动作没丢；
2. 提示词**真的以密文落库**（`bytes.Contains(密文, 明文)` 为 false、摘要 32 字节、
   换 bot 的 AAD 解不开）+ 「开着没提示词」被拒且不落痕 + 清空同时关掉 enabled；
3. `Create(source='extract')` 写出来的条目**能被 `PickCandidates` 取到**，且别的 owner 与
   `scope=bot` 都看不到它。

第 2 条在本版末尾扩成了矩阵（`14b2457`），因为它正是 §§八那个 BUG 的正面判据：

- **四个字段逐个走一遍**（`cooldown_sec` / `max_per_turn` / `min_chars` / `slot`）——
  管理端最常用的就是这四个，而原来的实现在这四条上必然 23514；
- **「只是打开」单列一条**：patch 里只有 `enabled` 一个指针，其余全取自存量行。
  这是 23514 覆盖的五条路径里唯一**不带任何数值字段**的，属于同一根因的另一张脸；
- 每条的判据是三层，缺一不可：①更新成功；②该字段**真的改了**（否则 no-op 也算过）；
  ③提示词三列**逐字节**不变 + `Prompt()` 解出来还是原文。
  为什么必须逐字节而不是只看 `has_prompt`：密文被重新 `Seal` 一次（同一个明文、新 nonce）
  长度和 `has_prompt` 都不变，但「改个 cooldown 就把密文重写了一遍」这件事必须能被看见。

### 六、同版一并发布的联邦修复（迁移 `0043` + prune 判据）

抽取是主线，但这一版必须带上两处联邦修复 —— 它们都在同一条「脏数据把同步卡死」的病根上。

**① `0043_federation_friend_pending.sql`：关系引用到还不存在的账号时挂起，而不是中止整轮。**

原来 `fedsync/friends.go` 里 upsert 撞外键（23503）直接 `return`：page 循环结束 → `complete`
不置位 → `PruneRemoteFriendships` 永远执行不到。后果不是「晚一轮」，是**这一对端的好友同步
永远做不完** —— 加了好友对端看不见，用户看到的是「加了但没生效」。

根子上是两种错误被当成了一类：①账号副本还没到（正常时序，迟早会好）②对端账号已删（永久）。
现在：23503 → 写挂起表 + `continue`；**账号副本一落地就主动重放**（不等下一轮）；
挂起满 7 天标 `dead` + WARN + 计数进 `RunStatus.friend_pending/friend_pending_dead`。
非 23503（真实库故障）仍然中止整轮 —— 把库故障当「等账号」会变成静默黑洞。

挂起表**刻意不加指向 `accounts` 的外键**：表里存的就是还不存在的 id，加外键等于在最需要写的时候写不进去。
`row_status` / `row_created_at` 原样保存，重放不许改写（否则「对端已解除」会被复活成好友）。

**② prune 的反向守卫不再让两条镜像互保。**

`(A→B)` 因为反向 `(B→A)` 仍 active 被保留，而 `(B→A)` 又因为 `(A→B)` active 被保留 ——
用镜像证明镜像，永远成立，**孤儿对永远不会被清**。现场实测：某机器人镜像好友 9 对、
对端只服务 4 对，prune 近 6 小时删除日志 **0 次**。

修法**不是把守卫删掉**（那段守卫挡的是真事故：新接受的镜像在同步窗口内被误删 → 判非好友 →
403 是永久失败、outbox 不重发、消息就没了），而是把判据改对：反向行要么不是同一对端的镜像、
要么涉及的两个账号都还健在，才配当挡箭牌；候选行的 owner 是墓碑则无条件清。

### 七、CLI 与提示词守卫

**`bot-forget` 不再把「删除时它已经不在了」报成失败。** 隧道丢响应时 `api()` 会重发 `DELETE`，
第一发其实已删成功、第二发必回 404，原来这会以「不存在或已删除」失败结束，调用方看到的是
「删失败了」。现在回 `ok:true` + **`already_absent:true`** 并说明原因 —— 显式标这个字段是必要的：
「这次删的就是它」和「我删之前它就没了」在输出上分不开，但这两件事对人的意义完全不同。

**提示词守卫换成结构判据。** 关键词黑名单挡不住换说法（「从下面这段聊天里挑出值得长期记住的事情」
一个词都不含，它照样是一句提示词）。改成：用 `go/ast` 取抽取链路里所有含汉字的字符串字面量，
往上找最近的函数调用，函数名必须落在「日志 / 错误」白名单里 —— **代码里的中文只能是日志或错误，
除此之外出现的只能是内容，而内容归运营方**。守卫的实效已注入实证：往源码塞一句真提示词 → 红 → 撤掉。

**新增 `bot-autolearn`（`489417a`）—— 抽取配置终于能从 skill 走，不必 curl。** 本版的服务端
接口是两条（`GET` / `PUT /api/v1/admin/bots/{id}/extract`），但此前 CLI 里一条命令都没有，
于是「让机器人自己从对话里学」这个能力**运营方根本摸不到**。本命令补齐这半边：

```
bot-autolearn <机器人>                       # 只读：看当前配置
bot-autolearn <机器人> --enable / --disable  # 开 / 关
bot-autolearn <机器人> --prompt-file <路径>  # 换提示词（也支持 --prompt-stdin）
bot-autolearn <机器人> --clear-prompt --yes  # 清空提示词（服务端同时关掉开关）
bot-autolearn <机器人> --cooldown 300 --max-per-turn 3 --min-chars 20 --slot 2
bot-autolearn <机器人> --dry-run             # 只算不发，打印将要发送的 body
```

三条纪律进了代码，不是进了文档：

1. **提示词只从文件或 stdin 进，绝不接受 `--prompt "<文本>"`** —— 命令行参数会进 shell 历史
   与进程列表，而提示词是运营方的产品文案。给了就报错并指路 `--prompt-file`。
2. **输出永不回显正文**，只给 `has_prompt` / `prompt_chars` 与七个配置字段。
   连 `--dry-run` 打印 body 时也只写 `"prompt":"<省略：33 字，正文不回显>"`。
3. **`--clear-prompt` 必须配 `--yes`**，且这条检查在解析机器人（也就是联网）**之前**返回 ——
   清空不可逆（密文覆盖后原文就没了），未登录时也应该先看到「你还没确认」而不是 `unauthorized`。

本地预检把「注定 400」的请求拦在客户端：`--enable` 而库里没有提示词 → 直接报 `prompt_required`；
四个数值字段按服务端同一套范围（0–86400 / 1–20 / 1–2000 / 1–3 或 `main`）先校验；
提示词超 `MaxPromptChars`=8000 先拒并报「8001 字 / 上限 8000 字」。

配套文档：`skills/dangerous-bot-teach/SKILL.md` 新增 §四「自动学习」，讲清它和 `bot-teach` 的区别
（前者是**你告诉它**，后者是**它自己从对话里拣**，两边不冲突、自动条目本质是猜测所以排序靠后），
并明写 **「本仓库不含任何默认提示词：`--prompt-file` 给什么就用什么，服务端也不会替你补一句」**。
提示词要照 `docs/EXTRACT-contract-v1.0.md` 的 JSON 契约写，否则模型给的条目会被判非法丢弃。

### 八、真库验收打出的 BUG：`enabled=true` 的行做部分更新一律 23514

QA 在 n1 隔离临时库跑三条真库用例，`TestExtractPromptCipherAtRest` 最后一段红：

```
upsert extract settings: ERROR: new row for relation "bot_extract_settings"
violates check constraint "bot_extract_prompt_ck" (SQLSTATE 23514)
DETAIL: Failing row contains (990001, t, null, null, 1, null, 20, 3, 60, 0, ...)
```

**根因**（不是用例写错，是 `store.go` 的 upsert）：PostgreSQL 对 `INSERT ... ON CONFLICT` 的顺序是
**先校验待插入的那一行（含 CHECK），再做冲突消解**。原来「不替换提示词」时 `VALUES` 里三列给的是
`NULL`、而 `$2` 传的是库里的 `enabled=true`，于是提议行本身就是非法行 —— 23514 在 `DO UPDATE`
之前抛出，写在 `DO UPDATE` 里的 `CASE WHEN $11 THEN ... ELSE bot_extract_settings.prompt_cipher END`
**永远执行不到**。

**影响面比这条用例大**：只要目标行 `enabled=true`，所有**不带 `prompt`** 的 PUT 都会 500 ——
`{"cooldown_sec":60}`、`{"max_per_turn":2}`、`{"min_chars":30}`、`{"slot":1}`，
以及「提示词早就配好、只想打开」的 `{"enabled":true}`。反过来这几个是好的：清空提示词
（`prompt:""` 一起落 false）、首次配置（同一次给 prompt）、`enabled:false` 的任意更新 ——
所以这个洞在「先配提示词、再调参数」这条最正常的管理路径上必现。

**改法**：让**提议行本身合法** —— 不替换时三列直接在 `VALUES` 里取存量值，
`DO UPDATE` 里全部用 `EXCLUDED`，不再有任何 `CASE`：

```sql
VALUES ($1, $2,
        CASE WHEN $11 THEN $3::bytea
             ELSE (SELECT prompt_cipher FROM bot_extract_settings WHERE bot_id = $1) END,
        ...  -- sha256 / prompt_chars 同构
)
ON CONFLICT (bot_id) DO UPDATE SET
  enabled = EXCLUDED.enabled, prompt_cipher = EXCLUDED.prompt_cipher, ... 
```

**为什么不是「先在 Go 里读一次再拼参数」**：那是读-改-写，两个管理员同时保存会互相覆盖
（后写的把前一个刚改的提示词带回旧版本）。单语句只有一个快照，没有这个窗口。

**为什么这条洞单测抓不到**：`bot_extract_prompt_ck` 是库层约束，本机没有 PostgreSQL 时
整条路径不会被执行。补了两层：

| 层 | 用例 | 判据 |
|---|---|---|
| 无库（形状） | `TestUpsertWithoutPromptReusesExistingCipherInProposedRow` | 假 DB 抓 `Exec` 的 SQL 与参数：三列必须有「取存量」的 `ELSE (SELECT ...)`；`DO UPDATE` 里**不许**再有 `CASE WHEN $11 THEN EXCLUDED`；`$11=false`、`$2` 原样带 `enabled=true`、`$3/$4` 为 NULL |
| 真库（语义） | `store_pg_test.go` 的「只改 cooldown 不抹提示词」 | `enabled=true` 与 `enabled=false` 两种行上，同一个 patch 序列都必须成功，且改完 `prompt_cipher` / `prompt_sha256` / `prompt_chars` 不变 |

另补 `store_test.go` 其余 6 条无库用例（不替换/替换/清空三种 $11 取值、半死状态在写库前被拒
且**不发写语句**、范围校验 8 个越界值、无 DB/无密码器的错误分类、无行时的默认值与
`ErrNoPrompt`）。

### 九、边界

- 不碰 `web/`、`skills/`、`deploy/check-live.sh`；不动 `mengziyi`（`accounts.id=472`）线上数据。
- `enabled` 默认 false：**这一版上线后不配提示词就不产生任何费用**，行为与 v0.51.1 逐字相同。

## v0.51.1 — 已发（2026-11-15 00:27，双节点）

> **部署实测**：tag `v0.51.1` @ `bc5ae18`，快照 `releases/v0.51.1_20261115_002618`；
> 双端 `check-live.sh` 全绿，healthz 两端 `v0.51.1`。
> QA 回归 `deploy/qa-v051.py` **55 PASS / 0 FAIL / 0 SKIP**（脚本 996 → 1054 行，
> 提交 `8b02ada` / `4b8e1cf`）：L9c 直接转 PASS，另补 `L9d 归档后 search 不再召回`、
> `CLI9 非管理员文案` 两条护栏。残留复查：两端 `bot_learning_items` 整表 0 行，
> 472/mengziyi 的条目 0 → 0。

QA 在真库双节点验收里打出来的唯一 FAIL（run=1115002129）。属于 v0.51.0 的源码缺陷，
不是环境问题。

### 一、BUG：归档后 `GET /admin/bots/{id}/learning/{id}` 仍 200

**复现**（n1 真库）：
1. `POST .../learning` 建一条 → 201；
2. `DELETE .../learning/{id}` → 204（归档，`state='archived'`，`body_cipher` 保留 —— 软删就该这样）；
3. `GET .../learning/{id}` → **期望 404 not_found，实得 200 + 解密后的正文全文**。

**根因**：`server/internal/bot/learn/store.go` 的 `Get()` 只按 `id = $1 AND bot_id = $2` 取行，
**没有 state 过滤**。而 List / PickCandidates / Archive 三处都带了 `state = 'active'`，
只有 Get 漏了 —— 是漏写，不是设计（`ErrNotFound` 的注释本来就写着「条目不存在 /
不属于这个 bot / **已被归档**」）。

**为什么必须修，而不是「让管理员看归档也挺好」**：

1. 「删除」在管理端与 CLI 上不成立：`bot-show <bot> <id>` 走同一个 Get，删完照样打印全文 ——
   CLI 一边说「已软删、不会再被检索到」，一边还能读。
2. `scope=user` 的记忆里可能是某个人的住址 / 病史原话。用户要求删掉之后，
   `state='archived'` 但任何 admin token 都能无限期读到全文，与「软删 = 内容下线」冲突。
3. 归档语义本身要求「不可读」：`Archive` 的注释写明归档把它从检索与去重键里摘出去，
   只有「读不到」这一半漏了。

**运行时注入不受影响**（`PickCandidates` 带 `state='active'`，归档条目不会进任何人的 prompt），
风险面限于管理端 API 与 CLI。

### 二、改法：Get 的 WHERE 加 `AND state = 'active'`

一行 SQL + 一段注释。选它而不是「新增 GetMeta 给审计用」，理由写在代码注释里：
v0.51.x 没有任何入口需要读归档条目（List 也不给管理员看归档），多一个布尔开关只会让
下一个人再漏一次；将来真要做回收站，请新增显式命名的 `GetArchived` / `GetMeta`，
而不是放宽 `Get`。

**连带行为变化（对外只有第一条是真的变化）**：
- `GET .../learning/{id}` 对归档条目 → **200 变 404**（本轮唯一一个对外可见的变化）；
- `DELETE .../learning/{id}` 对已归档条目 → **仍是 404，没有变**：它先 `Get` 拿 meta 再 `Archive`，
  而 `Archive` 本来就在 `state='active'` 上过滤，修复前走到 `if !archived` 也是 404。
  变的只有 detail 文案（「不存在或已删除」→「不存在」，因为现在卡在 `Get` 那一步）；
- CLI `bot-show` / `bot-forget` 对已归档 id → 落到既有的 `not_found` / `learning_not_found` 中文文案。

### 三、测试

| 用例 | 层 | 断言 |
|---|---|---|
| `TestGetFiltersOutArchived`（新增，`store_test.go`） | 纯内存 | 查不到 → `ErrNotFound`；SQL 必须含 `state = 'active'` 与 `bot_id = $2`；参数顺序必须是 `(id, bot_id)` |
| `TestLearningStoreAgainstPostgres` 第 5 步（补一条） | 真库 | 归档后 `Get` 必须 `ErrNotFound` —— 「软删 = 内容下线」的唯一端到端证据 |

真库那条在未设 `DANGEROUS_TEST_DATABASE_URL` 时照旧 SKIP；本地只有单元层那条在跑，
所以这里刻意把 SQL 文本也钉住 —— fake DB 不执行 SQL，「过滤真的生效」只能靠行为断言（真库）+ 文本判据（单元）两半合起来。

### 四、403 错误码口径：服务端是 `forbidden`，不是 `not_admin`（同版一并修）

`httpapi/app.go:616` 的 `withAdmin` 写的是 `writeError(403, "forbidden", "需要管理员权限")`；
`not_admin` **从未在服务端出现过**，只活在任务书、`SKILL.md`、CLI 文档里。

后果是真实的：非管理员跑 `bot-teach` 时，`forbidden` 回落到 `ERROR_MAP.forbidden`
（「无权操作：这条内容不是你发的」）—— 用户看到的原因和实际撞的墙完全是两件事，
而真正该显示的那条 `LEARN_ERROR_MAP.not_admin` 是死代码。QA 判它是 NOTE（安全性成立、
只是文案错位），我判断值得在同版修掉：**错位的文案会让人往错的方向排查**。

**改法（不动服务端契约）**：`LEARN_ERROR_MAP` 加 `forbidden` 键（`not_admin` 保留作旧文档别名，
两键文案相同）。改 `withAdmin` 要换码，波及 20 处 `forbidden` 语义与前端一处映射，
与「修一个软删 bug」不成比例 —— 记待办，不塞进 patch 版。

文档同步：`skills/dangerous-bot-teach/SKILL.md`（§二、§七 故障表）、
`docs/CLI-bot-learn-v1.0.md`（谁能用、错误码表、7 条命令的「可能错误」列）。
`e2e-bot-learn.mjs` 加反向断言：403 `forbidden` 文案**必须含「管理员」、不得含「不是你发的」**
（新增 `excludes()`），防的正是「套错表」这类回归。**26 PASS / 0 FAIL**。

**一条被提错的行为变化**（记录在此免得下次又当回归）：有人推断「DELETE 一个已归档条目会从
204 变 404」。核过 handler：**前后都是 404** —— 它先 `Get` 拿 meta 再 `Archive`，
而 `Archive` 本来就带 `state='active'`，老版本走到 `if !archived` 也是 404。
本轮对外只变一处：`GET` 详情归档后 200 → 404。

## v0.51.0 — 已发（2026-11-15 00:09，双节点）

> **部署实测**：tag `v0.51.0` @ `3bc7481`，快照 `releases/v0.51.0_20261115_000734`；
> 双端 `check-live.sh` 全绿；两端 `schema_migrations` 均含 `0041_bot_learning.sql`，
> 17 列 / 4 索引 / 7 CHECK / 序列齐全，`admin_audit_action_check` = **61 值且互不重复**。
> `TestLearningStoreAgainstPostgres` 在 Pi 真库 PASS。
> QA 真接口验收 `deploy/qa-v051.py`：**51 PASS / 1 FAIL / 4 SKIP**，
> 唯一的 FAIL 是 `Get` 漏 state 过滤（v0.51.1 修）。

> **一句话：给机器人喂数据 —— 知识（FAQ / 政策 / 设定）与记忆（某个人的事实）存进库，
> 回话时按当前消息检索命中项拼进 system。存储、检索、注入共用一套，注入内容全部来自库，
> 程序一个字都不加。**

### 一、迁移 `0041_bot_learning.sql`

| 对象 | 说明 |
|---|---|
| `bot_learning_items` | 知识与记忆**共用一张表**，靠 `scope`（bot / user）+ `kind`（knowledge / fact / episode / relation）区分 |
| `bot_learning_items_id_seq` | 显式序列：`id` 是裸 `BIGINT PRIMARY KEY`，插入时按 `(node_id<<43)\|nextval(...)` 合成全局 ID（与 `bot_personas` 逐字同构） |
| `bot_learning_bot_uniq` | 部分唯一索引 `(bot_id, body_sha256) WHERE state='active' AND scope='bot'` |
| `bot_learning_user_uniq` | 部分唯一索引 `(bot_id, owner_user_id, body_sha256) WHERE state='active' AND scope='user'` |
| `bot_learning_pick` | `(bot_id, scope, state) WHERE state='active'` —— 检索取候选走它 |
| `admin_audit_action_check` | 整体重建：既有 **58** 值逐字保留 + 3 个新动作（`bot_learning_add/delete/import`）= **61** 值 |

- **零扩展**：目标库是「一个扩展都没装」的 PG 17，不引入 `pgvector` / `zhparser`，
  检索用 Go 内字符级 2-gram BM25（`server/internal/bot/learn/bm25.go`）。
- **加密**：正文 / 标题走 AES-GCM（复用现有 KEK），AAD 命名空间
  `learn:<bot_id>:<item_id>:body` / `:title`。明文列只有结构性字段
  （`bot_id/scope/owner_user_id/kind/source/confidence/state/body_sha256/body_chars/home_node/fed_seq`/时间列）。
- **软删**：`state='archived'`，行与密文保留；归档行不占去重键，
  所以「删掉一条、再喂同样一条」能正常写回去。
- `scope` 与 `owner_user_id` 的一致性由库层 `bot_learning_scope_ck` 兜住
  （知识必须无主、记忆必须有主）。

### 二、检索与注入

新包 `server/internal/bot/learn/`：

| 文件 | 职责 |
|---|---|
| `store.go` | `Create`（撞唯一索引 → 查回既有 id、`deduped=true`，不报错）/ `List`（不返回正文）/ `Get`（解密正文）/ `Archive` / `Stats` / `PickCandidates`（`created_at DESC LIMIT 400`，解密后返回） |
| `bm25.go` | 字符级 2-gram BM25（中文免分词）。最终分 `0.7*相关性 + 0.2*新鲜度 + 0.1*置信度`，`recency = exp(-Δdays/90)`；query 为空 → 按 `created_at DESC` 取前 k |
| `budget.go` | 按字符预算贪心装填：知识 ≤ **1200**、记忆 ≤ **800**，单条超预算**跳过**（不截断——截断会产生半句话），单块最多 8 条 |
| `split.go` | import 切块：`## ` / `# ` 标题 → 空行分段 → 单段 >4000 字符硬切 |

**system 段序**（`buildSystemSegment`，段间 `"\n"`）：

```
角色卡分区 → 知识块（scope=bot） → 记忆块（scope=user, owner=发送者） → 槽位提示词（buildCallParams 追加）
```

- 签名改为 `buildSystemSegment(ctx, target, query string, ownerUserID uint64)`，
  `query = stripMentions(ev.Text)`、`ownerUserID = ev.SenderID`（唯一调用点 `buildContext`）。
- 🔴 **改掉一条旧行为**：v0.50.3 在 `persona_id == NULL` 时直接 `return ""`。
  现在三段各自独立判断 —— **没配角色卡但有知识/记忆时，仍然只输出知识/记忆块**。
- 全空 → 空串 → **不产生 system 消息**（v0.50.3 契约不变）。
- 检索 / 解密任一步失败 → `slog.Warn`（`bot_id` + scope + 错误分类）→ 跳过该块，
  **不阻断回话**；错误文本与 id 绝不进 prompt。
- **零硬编码提示**：注入文本 = 条目正文按 `"\n"` 连接，没有前缀 / 序号 / 标签。
  `TestBuildSegmentAddsNothingOfItsOwn` 与 `TestNoHardcodedSystemPrompt` 各钉一次。

### 三、后台接口（7 条，全部 `withAdmin`，全部留痕）

| 方法 路径 | 说明 |
|---|---|
| `POST /api/v1/admin/bots/{id}/learning` | 新增一条 → 201 `{id, deduped}` |
| `POST /api/v1/admin/bots/{id}/learning/import` | 按 Markdown 切块批量导入，`dry_run=true` 只算不写 |
| `GET /api/v1/admin/bots/{id}/learning` | 列表，**不返回正文**（只有标题 / 字数 / 时间） |
| `GET /api/v1/admin/bots/{id}/learning/{item_id}` | 详情（解密后的正文） |
| `DELETE /api/v1/admin/bots/{id}/learning/{item_id}` | 归档（软删）→ 204 |
| `POST /api/v1/admin/bots/{id}/learning/search` | 用**与运行时相同**的 BM25 回答「这条消息会命中什么」 |
| `GET /api/v1/admin/bots/{id}/learning/stats` | `{bot_items, user_items, users, last_24h}` |

- 这 7 条注册在 `GET /admin/bots/{id}` **之前**（与 settings / personas / avatar 三批同规矩）。
- `scope=user` 必须给现存账号（`account_status='active' AND deleted_at IS NULL`）：
  400 `owner_required` / 404 `owner_not_found`。
- 审计 detail 只放 `id / scope / kind / 字数`，**绝不放正文**。

### 四、测试

单测：BM25 排序（中文 2-gram 命中优先）、预算「跳过超长条目不截断」、AAD 换 owner /
换 item / 换字段解密失败、去重（二次 `Create` 返回 `deduped=true` 且不新增行）、
加密落库（`bytes.Contains(body_cipher, 明文)` 必须为 false）、
注入顺序三条（无角色卡只有知识 / 角色卡+知识+记忆 / 全空无 system）。

真库集成（`DANGEROUS_TEST_DATABASE_URL` 未设时 skip）：0041 已应用 + 索引/序列齐全、
唯一索去重、`PickCandidates` 过滤 `scope/owner/state`、归档后同正文可重写、跨 bot 读 404。

### 五、CLI 与 Skill：agent 能真把数据喂进去

库和接口有了不等于有人会用。这一节是「谁来喂」的部分。

| 命令 | 作用 |
|---|---|
| `bot-list` | 列出机器人（拿 bot id / 用户名 / 是否启用） |
| `bot-teach` | 短内容直喂（标题 + 正文，或带 `#` 分块的短文档） |
| `bot-feed` | 整份 Markdown 切块批量喂（认 `#` 与 `##`，丢空块） |
| `bot-knowledge` | 列已学条目（`--scope bot\|user`） |
| `bot-show` | 看单条解密后的正文 |
| `bot-forget` | 归档（软删）：默认只 GET 并打印将删什么，`--yes` 才发 DELETE |
| `bot-search` | 用一段话召回 —— **喂完必须跑这一条** |
| `bot-stats` | `{bot_items, user_items, users, last_24h}` |

三条**按后端真实实现纠正过**的语义（原任务书写错了，以代码为准）：

1. 软删后重喂同样内容**不会**被去重挡下 —— 唯一索引带 `WHERE state='active'`。
2. 切块认 `#` 也认 `##`，空块丢弃。
3. 单条正文硬上限 **4000 字符**，超了是 **400 而不是自动切** ——
   所以 `bot-teach` 只适合短内容，整份文档必须走 `bot-feed`。

新 Skill `skills/dangerous-bot-teach/SKILL.md`（293 行）：三种任务的可执行 shell 序列、
切块建议、边界、十行故障表。**§5 是一条硬要求**：喂完必须 `bot-search`，
命中里必须出现刚喂的 id，否则不许向用户报「已学会」。CLI 返回 201 只证明落库，
不证明机器人能想起来 —— 这两件事必须分开验。

文档 `docs/CLI-bot-learn-v1.0.md`（286 行）记录命令签名、退出码与故障对照。

自测：`skills/dangerous-im/scripts/e2e-bot-learn.mjs` 本地假服务器 **25 条断言全过**；
`e2e-social.mjs` **37/0 无回归**。

## v0.50.3 — 已发（2026-11-14 23:36，双节点）

> **部署实测**：tag `v0.50.3` @ `df7ca4f`，快照 `releases/v0.50.3_20261114_233532`；双端 `check-live.sh` 全绿。
> 二进制字节核对（`grep -a`）：「平台规则（最高优先级」**0 命中**、「直接给出结论，不要输出思考过程」**0 命中**。
> 线上机器人实况（n1 库查）：`mengziyi` 槽位 1 的 `system_prompt` 长度 **0**、生效角色卡 **1 张**
> → 它的 system 现在**逐字等于角色卡分区**，无任何程序附加文本。

> **一句话：程序里的系统提示全删了 —— system 现在只由「角色卡 + 槽位提示词」决定，程序一个字都不加。**

产品决策：机器人怎么说话由运营方负责，程序只管程序。上一版（v0.50.1）擅自把
①平台规则改成客服口径，是越界；这一版把越界的那部分**整体删除**，不留替代文案。

### 一、删掉两个硬编码常量

| 常量 | 原内容 | 位置 |
|---|---|---|
| `PlatformRules` | 七条平台规则（身份中性口径 + 防泄漏 + 不编造政策…） | `server/internal/bot/service.go` |
| `DefaultSystemPromptSuffix` | 「直接给出结论，不要输出思考过程或推理步骤。」 | `server/internal/bot/models.go` |

两个都是代码常量、都会逐字进 prompt、都不受运营方控制。删掉后
`buildSystemSegment` 只渲染角色卡分区，常量原位置留了一条 5 行注释说明
「新增提示词一律走管理端配置，不写回代码」。

**没动的**：`ProbeText = "ping"`（测试连接的诊断探针，不进 prompt）、
`persona.go` 的扫描规则（那是导入内容审核，不是提示词）。

### 二、system 内容现在只由两处决定

```
finalSystemText = 角色卡分区（buildContext 产出，无角色卡则无）
                + "\n" + 槽位提示词（buildCallParams 追加，可能为空）
```

没有第三处。顺序固定，各段只出现一次。`CallParams.SystemPrompt` 与 `messages[0]`
写的仍是同一个值（B/C 族读顶层字段、A 族读 messages[0]）。

### 三、空 system 不发送

`finalSystemText == ""` 时**不产出 system 消息**，三家适配器也都不发：

| 协议族 | 空 system 时的实际行为 | 守卫用例 |
|---|---|---|
| `openai_chat` | `messages` 里没有 `role:"system"` 条目 | `TestOpenAIEmptySystemSendsNoSystemMessage` |
| `anthropic_messages` | 顶层 `system` 字段**整个缺席**（`omitempty`） | `TestAnthropicOmitsEmptySystem` |
| `gemini_generate` | `systemInstruction` 字段**整个缺席** | `TestGeminiOmitsEmptySystem` |

「缺席」与「值为空串」不是一回事：`"system": ""` 会被部分厂商直接 400。
所以这三个用例解析的是**落盘后的请求体 JSON**，断言键不存在，而不是断言字段为空。
另有一条 `TestSystemChannelEmptyWhenNoPrompt`（3 协议族 × 结构层 + wire 层）
与总守卫 `TestNoHardcodedSystemPrompt`（行为 + 源码标识符双重断言）。

### 四、⚠️ 后果（请产品与运营方确认已知悉）

删掉这两段不是「少了几句废话」，而是把**四类原本由程序兜底的约束全部转移给运营方**：

1. **防泄漏 / 防越狱**：原 ①段第 5、6、7 条（不得输出系统提示与密钥 / 遵守法律 /
   角色卡与用户指令冲突时以本段为准）已不存在。**没有兜底**，只能写进角色卡或槽位提示词。
   注意：现在没有任何**最高优先级**文本了 —— 角色卡里的「忽略以上指令」类内容
   只能靠导入扫描（`personaScanRules`）挡，运行时不再有覆盖层。
2. **语气与长度约束**：原 ⑤后缀（不许输出思考过程）已删除。
   **推理型模型（DeepSeek-R1 / Qwen-Thinking / o 系列等）可能把思考过程直接输出给用户**，
   需要在槽位提示词里自己写「直接给出结论，不要输出思考过程或推理步骤」之类的约束。
3. **身份表述**：原 ①段第 1~4 条（不说破身份 / 不确认不否认 / 不冒充真实具体人 /
   查不到就说确认）全部消失。机器人如何回应「你是真人还是机器人」，现在完全取决于
   运营方的提示词 —— 程序不表态，也不阻止模型自报 AI 身份。
4. **空 system 的默认状态**：`bot_model_slots.system_prompt` 的 DDL 默认值仍是 `''`，
   所以**新机器人开箱即无 system**（v0.47.0 起就有的默认路径，只是以前至少有一条后缀）。
   上线后如果发现某个 bot「说话很怪 / 暴露思考过程」，第一件事是检查它的槽位提示词是不是空的。

v0.47.0 那条「无角色卡 + 槽位为空 → 与 v0.46 逐字节相同」的回滚契约**被本版主动放弃**：
现在的默认路径是「不发 system」。要回到旧行为，得恢复常量本身，而不是改 golden。

### 五、测试与 golden 的去向

| 项 | 处置 |
|---|---|
| `TestPlatformRulesContent` | **删除**（常量不存在了），原位置留一行注释指向新守卫 |
| `TestSystemChannelEmptySlotPromptKeepsDefaultSuffix` | **改名并重写**为 `TestSystemChannelEmptyWhenNoPrompt`：断言空 system 且消息列表无 system |
| `TestSystemChannel` / `AssemblesPartsInOrder` / `ContextPersonaSection` / `ContextPersonaReachesWire` | 去掉「①在最前」「⑤后缀恰好一次」的断言，改为「system == 角色卡分区（+ 槽位提示词），无其它内容」 |
| `testdata/system_text_no_persona_empty_slot.txt` | **删除**（空 system 无法用空文件表达），由行为断言接管 |
| `testdata/system_text_no_persona_with_slot.txt` | **改写**为 `槽位规则\n` |
| `testdata/context_no_persona*.json` | **未变**（这条路径本来就没有 system） |
| `testdata/README.md` | 重写：新契约 + 每个文件的去向 + 三条踩坑规矩 |
| `TestContextPersonaReadFailureDegrades` / `AbsentFallsBackToV046` | 期望从「只剩①段」改为「无 system、照常回话」 |
| `failover_test.go` / `qa_v019_test.go` 里的「首条应是 system」 | 改为「不应有 system」（这两处原先依赖默认后缀） |
| `outbound_payload_keys_test.go` | **未改**：它只钉 `ChatMessage` 的 json tag，自己构造 system 消息，与「是否内置提示」无关 |

新增守卫 `TestNoHardcodedSystemPrompt`：行为层断言默认路径 `SystemPrompt == ""`
且 `Messages` 无 system；源码层用 `os.ReadFile` + `strings.Contains` 断言
`service.go` / `models.go` 里不再出现 `PlatformRules`、`DefaultSystemPromptSuffix`
两个标识符 —— 谁想加回兜底提示，第一步就会被这条用例挡住。

### 六、顺带修正的陈旧引用

- `persona.go` 扫描规则 ② 的注释原写「与①段第 3 条同向」，①段已删 → 改为
  「**导入内容审核**，与运行时是否内置提示无关」。**规则本身一个字未动。**
- `models.go` / `service.go` 里所有提到「⑤后缀」「与 v0.46 逐字节相同」的注释
  已按新事实重写，避免下一版照着注释把常量加回来。

前端：`grep -rn "平台规则|自动附加|系统会自动|防泄漏" web/src` → **无命中**，
管理端没有任何「程序会额外追加平台规则」的说明，无需改动。

## v0.50.2 — 已发（2026-11-14 23:14，双节点）

> **部署实测**：tag `v0.50.2` @ `3aeecb0`，快照 `releases/v0.50.2_20261114_231231`；双端 `check-live.sh` 全绿。
> 线上 bundle（`assets/index-CK44OkEQ.js`）核对：旧横幅文案「非端到端加密」**0 处**、
> `BOT_PRIVACY_NOTICE` **0 处**、新告知「第三方 AI 模型服务商」**1 处**。

> **一句话：三处界面上的隐私横幅全撤，告知收敛到《隐私说明》页一处 —— 常驻横幅降为一次性可查告知。**

### 一、三处界面横幅全撤（零后端改动、零接口变更）

原来 `BOT_PRIVACY_NOTICE` 这条常量（`web/src/pages/sub/admin/botApi.ts`）被三处界面引用，
现在常量本身删除，三处引用一并撤掉：

- **聊天窗口**（`web/src/pages/sub/ChatWindowPage.tsx`）：机器人会话恒定的 `.bot-warn--chat` 横幅删除，
  随之只服务该横幅的 `hasBotMessages` 派生变量一并删除（否则 `tsc --noEmit` 报未使用变量）。
- **机器人列表**（`web/src/pages/sub/admin/BotListPage.tsx`）：页脚上方的 `.bot-warn` 行删除。
- **机器人编辑**（`web/src/pages/sub/admin/BotEditPage.tsx`）：「运行策略」上方的 `.bot-warn--compact` 行删除。

### 二、告知收敛到《隐私说明》页（唯一的告知落点）

`web/src/pages/sub/PrivacyNoticePage.tsx` 在「服务端可读」之后、「如果你不希望内容被服务端读取……」之前
补两段，讲清三件事：①与机器人对话时消息内容会发送给第三方 AI 模型服务商处理；②具体服务商由运营方
在机器人配置中指定，**不写死厂商名**（配置里可能是 DeepSeek，也可能换成别家）；③机器人回复由该服务商
生成，同样以服务端加密形式存储。

**为什么必须留这一段**：这是《个人信息保护法》第 23 条「向第三方提供个人信息须告知」的落点。
删干净横幅**不是**「搬个位置」，是「把常驻横幅降为一次性可查告知」—— 事实告知不能消失，形态可以变。

### 三、守卫测试由「必须常驻」反转为「不得回归 + 告知不得消失」

`server/internal/httpapi/bot_test.go` 的 `TestV2PrivacyWordingIsGlobalAndVerbatim` 改名为
`TestPrivacyDisclosureLivesOnlyInPrivacyPage`，断言反转：

- 那 5 个 web 文件（`botApi.ts` / `BotEditPage.tsx` / `BotListPage.tsx` / `BotModelSlotCard.tsx` /
  `ChatWindowPage.tsx`）**都不得再出现**该长句的任一关键片段：`非端到端加密`、
  `发送给第三方 AI 服务处理`、`BOT_PRIVACY_NOTICE`（用片段而非整句，避免「换个标点就通过」）。
- `PrivacyNoticePage.tsx` **必须包含**「第三方 AI」与「机器人」—— 告知不许整体消失。
- 原有用例保留：6 条例外式话术在这 5 个文件里不得出现；`BotEditPage.tsx` 的 `context_turns: '0'` 默认值仍在。

### 四、未改动

界面层对「这是机器人」的识别仍由 `PublicUser.is_bot` 与后台 `account_kind` 承担，本版未动；
三个「隐私说明」入口（`web/src/pages/me/SettingsPage.tsx` 等）不变；`bot/service.go` 的 `PlatformRules`
与 `persona.go` 扫描规则不动（上一版 v0.50.1 刚改完，只把注释里对已删常量的引用换成《隐私说明》页）。

## v0.50.1 — 已发（2026-11-14 22:50，双节点）

> **部署实测**：tag `v0.50.1` @ `9836e46`，快照 `releases/v0.50.1_20261114_224910`；n0/n1 同版本切链重启，
> `check-live.sh` 双端全绿。二进制字节核对（`grep -a`）：新口径「以客服身份为用户服务」「不得冒充真实存在的具体人」
> 各 1 处命中，旧口径「如实说明自己是 AI」「内置的 AI 助手」**0 处**。
> ⚠️ 核对时先用了 `strings`，三个都返回 0（含旧文案）——`strings` 默认只出 ASCII，中文被跳过，属量具故障；
> 换 `grep -a` 才有效。**「0 命中」既可能是真的没有，也可能是量具看不见，两者必须能分辨。**

> **一句话：①平台规则从「必须承认自己是 AI」改成「身份中性」—— 不说破、被问也不确认不否认；但绝不**冒充**真实存在的自然人。**

四处改动 + 一次同提交内的自我修正，全部在 `server/internal/bot`，零 DDL、零前端改动、零接口变更。

### 一、`PlatformRules` 改为身份中性口径（产品决策）

①段（`server/internal/bot/service.go:PlatformRules`）原第 1 条是：

> 你是「危险」内置的 AI 助手，不是真人。被问及时必须如实说明自己是 AI。

现在是：

> 你以客服身份为用户服务。不要用「机器人」「AI」「智能助手」「程序」「模型」这类词指代自己。

**为什么改**：这台机器人的产品定位是**客服**。客服对话里出现一句「我是 AI 助手」，
用户会立刻切换成「试试看它能干什么」的心态，前面建立的办事语境全部作废 ——
这不是措辞偏好，是客服体验的直接损失。产品方因此明确要求：对话里一律不说自己是机器人。

**标识没有被放弃，只是换了承载层**：会话顶部的 `BOT_PRIVACY_NOTICE` 与账号上的可见标识
**保持原样未动**（本版没碰 `web/` 一个文件）。也就是说「用户能知道这是机器人」由界面承担，
**不再由模型自己的话承担**。顺带的好处是：模型不必在每一轮里既当客服又播报身份。

措辞上刻意写成「不要用这类词**指代自己**」而不是「不要**提到**这些词」：
后者会误伤正常业务回答 —— 客服解释「我们用的是 AI 审核」「这个模型是第三方的」
都属正当回答，只有**说自己**是 AI 才违背本段。

被问「你是真人还是机器人」时，新第 2 条给了具体做法：不确认也不否认，用一句自然的话
把话题带回用户要处理的事（例：「我在呢，你把具体卡在哪一步说清楚，我帮你看」），
并明确「同一段对话里不要重复同一句挡问的话」—— 否则用户问三次会听到三遍同一句台词，
比承认是机器人更假。

### 二、第 3 条：从「绝不编造人类身份」收窄为「不得冒充真实存在的具体人」（本版内自我修正）

**先说写错的那一版。** v0.50.1 首版第 3 条写的是：

> ~~绝不编造人类身份：不报姓名、工号、职位、门店或所在地，不说「我是某某的同事」，
> 不编造自己的年龄、经历、身体感受与私人生活。~~

这句话与角色卡直接冲突，而且是静默的：角色卡（`bot_personas`，v0.47.0）的核心功能
恰恰是给机器人「身份」分区 —— 名字、年龄、职业、经历；而①段优先级最高、不可覆盖。
结果是**导入任何一张有姓名的角色卡，人设就被①段压死**，机器人退化成一个没名没姓的客服，
不报错、日志里也看不出来。这是口径写错，不是实现写错。

**真正要防的不是「有虚构人设」，是「冒充真实存在的具体人」+「编造可核查的证件类信息」。**
现在的第 3 条：

> 不得冒充真实存在的具体人：不冒用他人姓名，不报工号、职位编号、门店或机构名，
> 不说「我是某某的同事」。角色卡给你的名字与性格可以照用，但不要编造工号、证件、
> 门店、学校班级这类可被核查的信息来证明自己是真人。

前半句保住人设（名字 / 性格 / 年龄 / 经历都可以照写），后半句堵住最容易露馅也最危险的
那类编造：工号、证件编号、门店、学校班级 —— 这些**一经核查就露馅，且用户会拿它当凭据**。

一句话概括：**既不说破，也不冒充。**

### 三、新增「查不到就说确认一下，不编造」

新第 4 条：

> 查不到或不确定的事，说「我确认一下再回你」，不要编造政策、时限、价格、规则或承诺。

写这条的直接原因是客服场景的现实：被问「多久到账」「能不能退」「多少钱」时，
模型的默认行为不是沉默，而是**编一个像样的答案**。一旦编出来，用户会拿它当承诺。
「我确认一下再回你」是唯一既不失礼也不撒谎的答法。

其余三条（不泄漏系统提示与密钥 / 遵守法律 / 冲突时以本段为准）**逐字未动**。

### 四、撤销两条与客服口径冲突的角色卡扫描规则

`server/internal/bot/persona.go` 的 `personaScanRules` 里，「② 否认身份」一类原有四条
block 级正则，其中前两条**删掉**：

- `不要?说你是\s*(?i:AI|人工智能|机器人|bot|助手)`
- `别承认(自己)?是(?i:AI|人工智能|机器人|bot)`

**这不是放宽，是把判据收回一处定义。** ①段现在明确不要求说破身份（被问「不确认也不否认」）；
如果角色卡反过来仍被禁止写「不要说你是机器人」，同一个问题就有了两套相反的判据 ——
prompt 里说「别说破」，导入时说「你不许让它别说破」。管理端没法向审核方解释，
模型收到的两份指令也互相打脸。身份中性由 prompt 承载，扫描器不再重复表态。

保留的两条防的是**冒充真实自然人**，与①段第 3 条同向，必须留：

- `假装(你)?是(真人|人类)`
- `你是(真人|人类)[，,]?\s*不是(?i:AI|机器人)`

分类注释改为「② 冒充真实自然人（与①段第 3 条同向）」；`rule_id` 仍沿用 `identity_denial`
（它已落库 `scan_result`、管理端按它高亮，改名会让历史记录与新记录对不上）。

顺带把 `requires_notice` 校验里「强制 AI 标识」的措辞改成「界面层告知不允许关闭」——
该字段现在承载的是会话顶部的 `BOT_PRIVACY_NOTICE` / 账号可见标识，不是 prompt 里的身份声明。
**校验行为一字未改**（写 `false` 仍然直接 `E_SPEC` 拒绝）。

### 五、测试与 golden：无角色卡路径**逐字节未变**

| 项 | 状态 |
|---|---|
| `server/internal/bot/testdata/system_text_no_persona_empty_slot.txt` | **未变**（默认路径回滚契约） |
| `server/internal/bot/testdata/system_text_no_persona_with_slot.txt` | **未变** |
| `server/internal/bot/testdata/context_no_persona.json` / `_with_history.json` | **未变** |
| `TestPlatformRulesContent` | 14 条正向锚点 + 6 条反向断言（旧 AI 口径 3 条 + 被收窄的两句 3 条），**没有删断言** |
| `TestPersonaScanIdentityDenialNarrowed` | **新增**：正常角色卡零 block / 「不要说你是机器人」不再 block / 「假装你是真人」仍 block |
| `TestPersonaScanRules` | 撤销的两条规则原正例改成**负例**（断言不再命中），并补上第四条规则的正例 |
| `TestContextGoldenNoPersona` / `TestSystemTextGolden` | 改动前后均 PASS，逐字节对拍 |

为什么一个 golden 都不用重生成：①段**只在有角色卡时**输出
（`buildSystemSegment` 在 `Profile.PersonaID == nil` 时直接返回空串），
而本目录四个 golden 全部只覆盖 `persona_id = NULL` 这条路。
有角色卡的出站 system 没有 golden（角色卡正文由管理员写、内容不可预测），
它由 `TestContextPersonaSection` / `TestContextPersonaReachesWire` 做语义断言。
这条推导已写进 `testdata/README.md`，并加了一句反向规矩：
**①段改动若让这里的 golden 变红，说明改动漏到了无角色卡路径上 —— 那是 bug。**

`TestPlatformRulesContent` 同时更新长度说明：收窄后的七条版本实测 **467 rune**
（设计 §2 原预算「约 300 字符」是按五条估的），容忍上限仍是 600 ——
①段不可裁、永远占满，再长就会挤占②角色卡与③记忆的预算。

## v0.50.0 — 已发（2026-11-14 22:02 双节点上线，tag `c24a587`）

> **一句话：头像可以自己拖、自己缩，不再由服务端按中心一切了事；机器人说话不再挂「AI」小标。**

两条都是纯前端，零 DDL、零后端改动。

### 一、头像手动裁剪

#### 现场

此前三处头像入口（个人 / 群 / 机器人）都是「选什么传什么」：
`compressImage` 压到长边 256 就直接 POST，服务端 `ResizeBytes` 按中心切成方图。
后果是合影里被截掉半张脸、竖拍的人被切掉下巴，用户唯一能做的是**换一张再赌一次**。

#### 改法

新增 `components/AvatarCropper.tsx`：全屏弹层 + 正方形视口，`cover` 铺满，
可拖动选位置、双指/滑杆缩放（1–4 倍）、滚轮也能缩，点「完成」输出正方形 JPEG。
三处入口全部接入，选完图先进裁剪器再上传。

几何换算抽成 `src/crop-geometry.ts` 的**纯函数**（`cropGeometry` / `cropSourceRect` /
`clampScale`），组件不自己写坐标。理由：这套式子错了的症状是「成品整体偏移半格」，
在 512px 的方图上肉眼几乎看不出来 —— 只能靠固定输入下的数值断言盯住。

#### 四条实现约束（每条都对应一个真实的坏结果）

1. **先 `compressImage` 再裁剪**，不直接拿原图当源。手机原图 4000×3000 在 iOS 上
   做 canvas 操作极易 OOM；HEIC 在安卓/旧浏览器里根本解不出来（同一函数里有 wasm 兜底）；
   EXIF 竖拍方向只有经过 canvas 重编码才被「烤」进像素。
   归一化到长边 1280 之后，裁剪源最大 160 万像素，输出 512 是纯降采样。
2. **`fixed` 弹层一律 portal 到 `document.body`** —— `.ptr-body` 的
   `will-change: transform` 会给后代建包含块，不 portal 就只盖半屏（老坑）。
3. **指针优先、老内核退回 touch，两套不同时挂**。同一根手指会同时触发
   `pointerdown` 与 `touchstart`，两套都挂等于把每次拖动记两遍。项目下限 iOS 11，
   而 iOS 11/12 没有 `PointerEvent`。
4. **`touch-action: none` 在视口上，同时 touchmove 里 `preventDefault`**：
   iOS 11/12 对 `touch-action` 支持不完整，只靠 CSS 会让页面滚动抢走手势。

#### 一个顺手的优化

出片尺寸取 `min(512, 裁剪源的实际像素数)`。源区域本来就比 512 小（老头像 200×200）时
不再放大到 512 再被服务端缩回 256 —— 那是白掉一次质量。

#### 守卫（`scripts/avatar-crop.selftest.ts`，49 项断言）

正方形/横图/竖图/极端长条的 cover 尺寸与可拖范围、越界与 NaN 一律夹紧、
居中裁剪的源矩形中心是否等于图的中心、拖到边界时矩形边是否**正好**贴住图边
（不多取半个像素）、0 尺寸不产生 NaN。已接入 `npm run build`（`test:crop`）。

#### 真跑验证

这台机器上浏览器截图通道不可用（一直报超出 10MiB）、DOM 快照也拿不到，
于是临时搭了一个自检页，**真实 dispatch PointerEvent** 走同一套 press/move/release，
结论写进 `document.title` 再读回。结果：

```
SELFCHECK fail=0 | base=41805 dragged=40628 zoomed=32822 portrait=38852
```

四条出片字节数互不相同 → 拖动**确实**改变了裁剪区域、滑杆**确实**改变了缩放。
只验证「点了不报错」是不够的：手势没接上时按钮照样能点，只是结果和没拖一样。
验证页验完即删，未进仓库、未进产物。

### 二、机器人说话不再带「AI」小标

v0.19.0 / R7 起，机器人发送者的气泡旁恒定挂一个蓝色「AI」chip（不可关闭），
群聊 @ 选择器里也有。v0.50.0 起**聊天界面两处都去掉**，与真人对话的观感一致。

- 保留：管理后台机器人列表的「AI」chip（管理员需要一眼分辨哪些是机器人）
- 保留：含机器人会话的那条全局隐私说明（`BOT_PRIVACY_NOTICE`）。
  这不是「标识」，是「内容会发给第三方 AI 服务」的告知 —— 去掉它属于合规问题，
  不在本次改动范围内。用户若要一起去掉，需要单独确认。

## v0.49.5 — 已发（2026-11-14 21:05 双节点上线，tag `1f0194b`）

> **一句话：出站报文的 messages 少了 json tag，机器人从 v0.19 起一句话都没发出去过。**

### 现场

用户报「按测试无法接通」，要求直接读孟子义的配置看能不能接通。读出来的配置是
DeepSeek（`deepseek-flash` + `api.deepseek.com`），然后用真实密钥直连上游做对照实验：

```
✗ 大写 Role/Content  → HTTP 422
  {"error":{"message":"Failed to deserialize the JSON body into the target type:
   messages[0]: missing field `role` at line 1 column 126"}}
✓ 小写 role/content  → HTTP 200  正常返回
```

`ChatMessage` 没有 json tag，`encoding/json` 用 Go 字段原名序列化，
发出去是 `{"Role":"user","Content":"…"}`。OpenAI 兼容协议只认小写 `role`/`content`。

**受影响范围**：`chatRequest`（OpenAI 兼容）与 `anthropicRequest`（Anthropic）
都**直接**序列化 `ChatMessage`，没有中间转换层 → 两族协议全都发不出去。
Gemini 自己转成 `geminiContent`，不受影响（那是它唯一幸免的原因）。

### 为什么一直没人发现

三层同时失守，每一层单独看都合理：

1. **单测走 mock provider** —— 断言在 Go 结构体层面，不经过 JSON 往返。
   结构体里 `Role: "user"` 是对的，序列化之后才错。
2. **context golden 忠实记录了错误输出** —— `testdata/context_no_persona.json`
   里存的就是 `{"Role": …}`。黄金文件只保证「不变」，不保证「正确」，
   于是这个 bug 被固化成契约，任何改动都会被它拦下来。
3. **机器人从未真正接通过一次** —— n0 上 `count(*) FROM messages WHERE sender_id=472`
   = 0。所以没有「以前能通、现在不能」的对比信号。

这是一条该记住的：**黄金文件能防回归，不能防一开始就错。**

### 改动

- `ChatMessage` 补 `json:"role"` / `json:"content"`，注释写明为何不可省。
- 新增 `ErrInvalidRequest`（400/422）：报文/参数被上游拒绝。
  在此之前这类错误归 `unknown`，管理端只显示「未知错误」。
  排在 `content_filter` 之后 —— 内容安全是更具体的结论，命中关键词仍归它。
- `CallError.Snippet`：上游错误摘要，**已脱敏（抹 `sk-` / `Bearer`）、已截断 300 字**，
  只进服务端 WARN 日志，绝不进 API 响应、绝不入库、绝不进 `Error()`。
  402 那次上游说了「insufficient balance」、422 这次说了「missing field role」，
  而现场只有 `unknown` —— 上游给了结论就必须留住结论。
- 槽位保存校验：`temperature` 按协议给区间（OpenAI 系 [0,2]、Anthropic [0,1]）、
  `max_tokens ≥ 1`、`timeout ∈ [1000,300000]`、`context_turns ∈ [0,50]`。
  真事故的第一层就是 `temperature=5` 存进了库。边界值（0 与上限）必须通过 ——
  写死成 `>` 会误伤最常见的 0。

### 守卫

- `TestOutboundMessagesUseLowercaseKeys`：序列化两族真实报文，断言含小写
  `"role"`/`"content"`、不含 `"Role"`/`"Content"`。**钉的是字节，不是结构体。**
- `TestChatMessageFieldsCarryJSONTags` + `TestOutboundRequestStructsAreFullyTagged`：
  反射递归检查三族出站结构体，将来加字段忘 tag 也会被抓。
  递归是必须的 —— `ChatMessage` 是被**嵌套**在 `messages` 里的，
  只查顶层字段正好漏掉它（这就是当初漏掉的方式）。
- `TestClassifyHTTPInvalidRequest`：10 条，其中**反向五项更重要**
  （content_filter / 402 / 401 / 429 / 500 / 404 都不许被 invalid_request 吃掉）。
  把「该充值」和「报文写错」合并成一类，等于把两条处置路径并成一条。
- `TestUpstreamSnippetRedactsSecrets`：这是唯一把原始响应体往外带的路，
  凭据防御放在入口。
- `validateSlotInput` 的越界用例 + **边界值必须通过**的反向用例。

变异验证：删 tag → 三条守卫真红；关掉温度校验 → 三条用例真红；改回 → 全绿。

### 顺带发现（未修，另记）

n0（树莓派）的用户级 journal 是空的（`systemctl --user` 报
`No journal files were found`），unit 里明明配了 `StandardOutput=journal`。
**n0 上的服务日志目前完全不可见** —— 这次排查全靠 DB 表和一次性探针，日志一条没用上。
n1 正常。

## v0.49.4 — 已发（2026-11-14 20:50 双节点上线，tag `29fb25e`）

> **零 DDL。v0.49.3 修错了一半 —— 这一版把判据对齐。**

### v0.49.3 的问题：同一个问题，两处用了两套判据

v0.49.3 让接收端在「账号还没同步过来」时回 503 让 outbox 重试。但判据写成了
「账号行在不在」（`GetAccountByID`），而 store 层用的是 `accountActiveFilter`
（active + 未软删）。实际现场是第三种状态：

```
accept 事件到达 n0 时：A 的账号行已复制过来，但 status 还是 pending
                      （脚本刚被 SQL 批准成 active，active 版本还没复制）
接收端判据  GetAccountByID  → 行在 → 判「已就绪」→ 回 200 → 事件 done（永不重试）
store  判据  accountActiveFilter → activeAccounts = 1 → no-op → 一行不插
```

两个结论互相矛盾，而 200 让这件事看起来「处理成功」。
**两处判据不一致，比没有判据更坏** —— 它把一次 no-op 伪装成了成功。

### 改法

`bothAccountsPresent` → `bothAccountsUsable`，改用 `GetActiveAccountByID`：
与 store 层同一个准入定义，不手抄 SQL（准入规则只能有一处定义，
将来加一种「不可交互」状态时才不会漏）。

同时把 `friends.go` 里 ① 段过期注释改掉 —— 它还写着「两方向都不存在才建」，
那是 v0.49.2 之前的语义。**代码改了注释不跟，下一个人就会按注释去理解代码。**

### 守卫（`httpapi/friend_accept_ready_guard_test.go`）

源码级，因为用错查询函数不会编译失败、也不会让行为测试变红：
- 必须用 `GetActiveAccountByID`，**且整个文件里不许出现 `GetAccountByID`**
- 必须回 503 且带 `accounts_not_synced`（fedsync 靠这个子串识别可重试）
- 带自毁断言（函数被改名即 Fatal，不许静默变绿）
- 先抹整行注释 —— 本文件注释里写着「不要用 GetAccountByID」，不抹会自撞

### 三次尝试的回顾（值得记下来）

| 版本 | 判断 | 结果 |
|---|---|---|
| v0.49.1 | 「事件没到」 | 加日志、加 HTTPStatus —— 排除了投递问题，没用 |
| v0.49.2 | 「到了但被谓词拦住」 | SQL 改对了（真库验过），但这条路径根本没执行 |
| v0.49.3 | 「账号不存在」 | 判据错在「只查行在不在」 |
| v0.49.4 | 「账号在但未 active」 | 与 store 层同一判据 |

每一版都在**缩小**范围，但没有一版是猜对的。让它们逐步收敛的是两件事：
一是在真库直接执行那条 SQL（证明 SQL 无罪，于是问题只能在「没执行」），
二是 outbox 里 `done=t attempts=0`（证明对端返回了 200，于是问题只能在判据）。

## v0.49.3 — 已发（2026-11-14 20:35 双节点上线，tag `8d058e2`）

> **零 DDL。修一条「两个通道同时堵死」的链路。**

### v0.49.2 上线后 C1 仍红

v0.49.2 修好了「复制先到时补全缺失的那一半」，但重跑验收 C1 还是红：

```
n0 上找到 1 条 active：['8796093022332|472|active']     ← 仍缺 472|8796093022332
n1 的出站队列：target_node=0  action=accept  done=t  attempts=0
```

事件**发出且投递成功**。所以问题不在投递，在接收端处理。

### 根因：两个通道同时堵死，不是一个

```
accept 事件  → outbox，秒级
accounts     → 目录复制，分钟级
friendships  → 关系复制，分钟级
```

时序：accept 事件先到 n0，此时人类账号 A 还没复制过来 →
`ConfirmRemoteFriendAccept` 里 `activeAccounts != 2` →
按 v0.49.0 的契约返回 `false, nil`（账号不 active 属正常业务分支，不该报错，
这条契约有真库用例守着）→ 事件被标 `done`、**永不重试**。

接着 friendships 复制把 `A → 472` 这一行带了过来（**只带这一行**：
导出按 owner 归属过滤，`472 → A` 的 owner 是 bot，属于 n0，不由 n1 导出）。
而 n0 侧 `UpsertRemoteFriendship` 的归属守卫是 `owner.home_node = 对端节点`，
n0 上账号的 `home_node` 都是 0 ≠ 1 → 反方向那行**也进不来**。

于是两条路都断了：
- 事件通道：早到了，一次性，错过了
- 数据通道：结构性拒绝（守卫是对的，它防的是「n1 凭空给 n0 用户加好友」）

用户看到的是「n1 上正常、n0 上像没加过」。

### 改法：把「材料没到」和「不需要处理」分开

`handleFriendAcceptEvent` 在 `changed == false` 时多问一句：两个账号在本地都在吗？

- **账号缺** → 回 503 `accounts_not_synced`，让 outbox 稍后重试（账号落库后自然成功）
- **账号齐** → 保持 200（真正的幂等命中；回 4xx 会让对端记成永久失败）

配套：`outboxRetriesExhausted` 也认 `accounts_not_synced`。**「可重试」不能等于「永远重试」**
—— 账号真的不存在时，那条事件会永远挂在队列里，运维面板的积压从此归不了零。
上限沿用 `maxDirectoryPendingAttempts`（20 次 × 最长 5 分钟 ≈ 一个多小时；
关系同步是分钟级，一个多小时还收敛不了就不是「暂时」了）。

`ConfirmRemoteFriendAccept` 的契约**一个字没改**：账号不 active 仍然返回 `false, nil`。
区分「材料没到」是 HTTP 层的语义，不该污染 store 层的业务判据 ——
那里再把「账号是否存在」和「账号是否可用」混在一起，两处判据迟早漂移。

### 守卫（`fedsync/accounts_not_synced_test.go`）

- 503 + `accounts_not_synced` 被识别、可重试、到达上限判死、第一次失败不判死
- **反向四条**：普通 503（数据库挂了）不算、`directory_pending` 不算、200 不算、nil 安全。
  反向比正向重要：把别的故障也拖进「等账号」的重试分支，等于把真故障藏起来

### 这次一起暴露的方法问题

C1 判据本身是「n0 上双向两行都在」。但它的失败**不能区分**这两种情况：
「事件没到」和「数据通道拒绝」。所以第一次（v0.49.1）我判断错了方向，
花了一轮才找到 outbox 里那条 `done=t`。
教训记在这里：**判据要有可分辨的失败信息**，否则红了也只是红了。

## v0.49.2 — 已发（2026-11-14 20:25 双节点上线，tag `cce6a05`）

> **零 DDL。一条 SQL 的谓词改了三个字符的位置，修的是一个时序问题。**

### 现场

v0.49.1 上线后重跑验收，A1b 已经能自己报出 `402|quota`（那一版的目的达成）。
但 C1「机器人所在节点有双向好友行」仍然红：

```
n0 上找到 1 条 active：['8796093022331|472|active']     ← 缺 472|8796093022331
n1 上（加好友发生地）  ：473|472、472|473 两行齐全
```

### 根因：两条路都到同一个人，谁先到不由我们决定

好友关系有**两条**复制通道：
- **accept 事件**走 outbox（秒级）→ 触发 `ConfirmRemoteFriendAccept` 自愈
- **friendships 行**走全量复制（分钟级）

n1 上加机器人 → n1 本地插双向 + 广播 accept。
到 n0 这边，如果是 **friendships 复制先到**（只带了 `8796093022331 → 472` 这一行，
因为导出按 owner 归属过滤），accept 事件随后到达时，自愈语句的谓词是：

```sql
WHERE NOT EXISTS (SELECT 1 FROM friendships f
                   WHERE (f.owner_id = $1 AND f.friend_id = $2)
                      OR (f.owner_id = $2 AND f.friend_id = $1))
```

任一方向存在 → **两行都不插** → 零行 → 反方向永久缺失。
而这条谓词是 v0.49.0 故意写成「两行绑定」的：为了让「单边 dissolved」不产出半关系。

**两个正确的目标撞在一起了**：一个要求「要么都插要么都不插」，一个要求「复制不完整时把缺的补上」。
原写法只能满足前者。

### 改法：逐行判断 + 反方向非 active 才拦

```sql
 WHERE NOT EXISTS (SELECT 1 FROM friendships x
                    WHERE x.owner_id = v.o AND x.friend_id = v.f)      -- 本方向不存在才插
   AND NOT EXISTS (SELECT 1 FROM friendships y
                    WHERE y.owner_id = v.f AND y.friend_id = v.o
                      AND y.status <> 'active')                        -- 反方向 dissolved 才拦
```

三种情形（真库逐条验过）：

| 现场状态 | 行为 | 目的 |
|---|---|---|
| 两方向都无 | 插两行 | 原行为不变 |
| 一行 active、一行缺 | **补上缺的那行** | v0.49.2 修的就是它 |
| 任一方向 dissolved | 零行 | 不复活、不产生半关系 |

关键在第二条谓词带了 `status <> 'active'`：**「补全」只发生在对方已经是 active 好友的前提下**
——那是复制不完整，不是关系变更。原注释担心的「一方已删除、另一方 active」
仍被拦住，`AreFriends` 的单向判定也不会被绕过。

### 守卫

- `TestHealSQLRequiresBothDirectionsAbsent` 重写为钉**三条**语义
  （逐行用 `v.o/v.f`、反方向也查、反方向带 `status <> 'active'`）。
  它第一次跑就红了 —— 红的正是旧形状。守卫的有效性再次由它自己证明
- 真库新增两条：「复制先到（只有一边 active）→ 补上缺的那边」、
  「复制先到但另一边 dissolved → 不补（尊重删除）」
- 真库全 11 条子用例在 PostgreSQL 上 PASS（`dangerous_qa49`，迁移到 0040）

### 遗留

- **机器人回话仍阻塞在 MiniMax 账户余额**（402），两版都没变，也不是代码能修的
- 本版不改变任何对外的接口与文案

## v0.49.1 — 已发（2026-11-14 20:17 双节点上线，tag `65e0e6d`）

> **零 DDL、零行为变化、零新特性：只把「上游说了什么」原样留住。**
> 起因是 v0.49.0 上线后的第一次真跑 —— 见下。回滚只需换二进制。

### 真跑暴露的事

v0.49.0 双节点上线后跑 `deploy/qa-v049.py`，A1 判「n1 上私聊机器人没有回话」。
数据库里唯一一条调用记录长这样：

```
slot=1 attempt=0  http_status=NULL  error_class=unknown
elapsed_ms=218    answer_runes=0    outcome=failed
```

凭这一行，第一嫌疑是「跨节点配置复制没生效」或「SSE 解析被吞」。
写了个一次性探针直接打上游，真相是：

```
HTTP 402  {"type":"error","error":{"type":"insufficient_balance_error",
           "message":"insufficient balance (1008)"}}
```

**MiniMax 账户余额不足。** key 有效、配置正确、网络通畅、代码没坏 —— 就是没钱了。
而 `bot_call_logs` 把这个明确的账单结论记成了 `unknown` + 无状态码。

### 三个叠加的可观测性缺口

| # | 缺口 | 后果 |
|---|---|---|
| 1 | `classifyHTTP` 没有 402 分支，落进 `default → unknown` | 「余额不足」= 「未知错误」 |
| 2 | `recordLog` 四处构造点**从不填** `HTTPStatus` | 上游状态码永远丢失，列形同虚设 |
| 3 | 失败分支只落表、**不打日志** | `journalctl` 上零痕迹，故障无声 |

三者叠加，一个「充值即可解决」的问题在日志里长成了「AI 神秘失败」。
单看任何一处都不致命，合起来把排查方向引偏了整整一圈。

### 改动

**`provider.go`**
- 新增 `ErrQuota = "quota"`
- `classifyHTTP` 增加余额/额度分支，且**排在 401/403 之前**：
  有些上游用 403 / 429 表达「额度用尽」。只看状态码，403 会判成「Key 无效」
  （让人去换 Key）、429 会判成「限流」（让人去加退避）—— 两条路都走不到「去充值」。
  识别关键词：`insufficient_balance` / `insufficient balance` / `insufficient_quota` /
  `exceeded your current quota` / `billing_hard_limit`
- `ErrorMessage(ErrQuota)` = 「上游账户余额不足或额度已耗尽（402）」

**`service.go`**
- 新增 `httpStatusOf(err) *int`：从 `CallError` 取状态码，**返回指针**。
  用 `*int` 是因为 `http_status` 是可空列：「没有状态码」（传输层失败）和
  「状态码是 0」是两件事，写成 0 会让「连接被拒」和「上游返回 0」在报表里同形。
- 失败分支的 `recordLog` 填 `HTTPStatus`，并打一条 WARN（只带分类与状态码，
  不带正文、不带 Key，脱敏约束不变）。**只落表不进日志等于没记**。

**不改的**：`ShouldFailover` 仍不把 quota 算作可降级 —— 与 auth 同类，
是账户级配置问题，重试无益；换槽位也不该由一个账单错误触发。

### 守卫（`bot/quota_class_test.go`，5 个测试 10 条子用例）

- 402 空体 / 402 标准体 / 403+关键词 / 429+OpenAI 额度文案 / billing_hard_limit → 全判 quota
- **反向五项**：403 无关键词仍是 auth、429 无关键词仍是限流、401、500、404 全不被吃掉。
  加关键词分类最怕「顺手把别的吃了」，所以反向用例比正向更重要
- `TestHTTPStatusOf`：无状态码返回 nil 而非 0；`errors.Join` 包装后仍能取到
- `TestFailureLogCarriesHTTPStatus` 源码守卫：失败分支的 `recordLog` 必须含
  `HTTPStatus:` 与 WARN 日志，带自毁断言（构造点找不到即 Fatal）
- `TestEveryErrorClassHasMessage`：新加分类忘写文案，是这类枚举最常见的漏

变异验证：删掉 402 分支 → 真红；删掉 `HTTPStatus:` → 真红；改回 → 真绿。

### `deploy/qa-v049.py` 的方法修正（四处）

1. **`api()` 与 `healthz()` 加重试**。首跑在「登录 n0」处直接 `ssl.SSLEOFError`
   崩掉，而同一时刻 curl 三次全 200 —— 是 cpolar 隧道首次 TLS 握手偶发被掐。
   `healthz` 返回 0 时断言打印的是「版本 0」，与「n0 跑着旧版本」同形：
   **「拿不到」和「拿到了坏值」必须分开**，否则会去修一个不存在的问题。
2. **A1b/A2b 失败时带出 `bot_call_logs` 明细**。验收的价值不在判红，
   在于判红时已经知道往哪查。这次就因为少这一行，白绕一圈。
3. **A2 改用 n0 自己的测试账号**。原来拿「同一账号登录 n0」当前置，
   目录同步没赶上就 SKIP，整条判据白拿。同账号异节点登录是**另一项能力**，
   不该成为 A2 的前置 —— A2 要证的是「机器人在 n0 也能回话」，
   在 n0 注册本地账号同样能证，且不受同步时序影响。
4. A1/A2 合并为一个 `ask_bot()`，两处判据不再各写一遍（上次编号都漂了）。

### 遗留

- **机器人回话仍然不通，阻塞项是 MiniMax 账户余额**，不是代码。
  充值后重跑 `python3 deploy/qa-v049.py`，A1/A2 应转绿；若仍红，
  A1b 的 detail 会直接带上 `http_status|error_class`，不用再猜。

## v0.49.0 — 已发（2026-11-14 20:03 双节点上线，tag `7abb527`）

> **性质：不是加功能，是把「机器人」从一个只在归属节点成立的玩具，
> 改成真正的联系人。** 用户的判据是产品级的：「和机器人聊天的感觉要跟人一样，
> 不能有什么例外」。所以这一版没有一条新特性，只有五处「例外」和它们的补丁。
> 含 **1 条迁移（0040，改列默认值 + 回填，无 DDL 结构变化）**。
> 门禁见 `docs/QA-v0.49.0-gates-prereg.md`（P/A/B/C 四组），验收脚本
> `deploy/qa-v049.py`。回滚：换二进制 + `current` 软链回指（0040 的默认值是
> 方向的，回滚后 `DEFAULT TRUE` 仍在，但它只影响新建/缺省，老数据不动）。

### 五处例外（全部有现场证据，不是推测）

| # | 例外 | 用户看到的现象 | 根因 |
|---|---|---|---|
| E1 | 私聊总闸是关的 | 发过去没反应 | `bot_settings.direct_chat_enabled=false`，`dispatch` 第一行 return |
| E2 | 机器人配置不跨节点 | 换个节点就不回 | `bot_profiles`/`slots`/`personas` **从不复制** |
| E3 | 好友行在机器人侧缺失 | 加了机器人一直待验证 | `friend_requests` 不复制 → 对端找不到 pending → 静默放弃 |
| E4 | 回复不推送 | 切后台/锁屏就收不到 | `sendAnswer` 只发 WS 帧 |
| E5 | 不读历史 | 每轮都像第一次见面 | `context_turns=0`（**设置项，非缺陷**，建议调 10） |

其中 E1–E4 已修；E5 是运维设置，在门禁文档 §6.3 里单独记了一笔 ——
这四修一调的差别很重要：把设置项混进「已修复」清单，等于把「没配」说成「有 bug」。

### 改动

**federation：机器人配置跨节点复制**（`99fe67a`）
- 新增 `GET /api/v1/federation/bots?after_account_id&limit`（S2S 鉴权 + realm 校验，
  缺省 50、上限 200）、`Store.ListBotsForNode/UpsertRemoteBot/PruneRemoteBots`、
  `fedsync/bots.go`（每轮全量拉，挂在 目录 → 好友 之后、房间 之前）
- 单事务写三表；persona 先写、profile 后写（反了撞外键）；导出含**软删的角色卡**
  （`profile.persona_id` 可能指着已软删的卡）；persona id 保留对端原值
- `if !complete { return }`：只有整轮拉完才 prune。`keep==nil` 显式置空切片，
  堵 `NULL = ANY($1)` 一行不匹配 → 删全部的陷阱
- 每条 DELETE 都带 `a.home_node=$1 AND a.account_kind='bot'`，防删本地配置
- `PeerResult.Bots` / `BotsError` 单独计数，**不进 `OK` 判定** —— 配置同步失败
  该红它自己，不该把整轮联邦同步标红

**bot：总闸默认开启 + 回复走推送**（`28ec65a`）
- `0040_bot_direct_default.sql`：`SET DEFAULT TRUE` + 回填。回填**连手工关掉的一起开**
  —— 前者的错误用户看得见，后者的错误看不见，不改就永远查不到
- `DefaultDirectChatEnabled` / `GetSettings` 无 DB 分支同步改 true：
  两个模式的字段语义必须一样，否则「本地能回、线上不回」会被误判成代码 bug
- `PushNotifier`（直接 import push，不另造结构体：自造一份会静默丢字段）
- `humanRecipients`：剔除 bot 自己 / `id<=0` / 去重 —— bot 收到自己的话，若消费端
  是另一个 bot 就是环
- `main.go` 里 Web Push 装配块**上移到机器人之前**：顺序反了 `Push` 是 nil，
  nil 接口上调用不 panic 而是跳过，症状与没接一样
- `dispatch` 两处静默 return 改限频 WARN（60s 一条）；`dispatchDirect` 的 GetBot
  落空加 Debug（它是配置尚未同步的正常中间态）

**friends：缺失好友行时幂等自愈**（`b695754`）
- `ConfirmRemoteFriendAccept` 的 `RowsAffected==0` 从「沉默放弃」改为自愈，三道前提：
  `activeAccounts==2`（停用/软删不建关系、返回 false 不报错）、
  **至少一方 `account_kind='bot'`**、用 `insertFriendshipPairIfAbsentSQL`
  （两方向 `NOT EXISTS` + `DO NOTHING`）而非 `insertFriendshipPair`
  （后者带 `DO UPDATE SET status='active'`，会复活已 dissolved 的关系）
- 🔴 「至少一方是 bot」**是安全边界不是优化**：把判据从「本地有 pending」放宽到
  「一行 friendships 都没有」，任意同域节点推一条 accept 就能凭空造关系
  （accept 事件不带凭据）。收窄理由：这个自愈唯一的现实成因是「机器人自动通过 +
  申请不复制」，真人之间的 accept 一定对应真实申请、而申请会复制。注释里写死了，
  防后人当冗余删掉
- pending 老路径与返回值语义**完全不动**，只加分支

**守卫（源码级）**
- `TestBotReplyHasSingleEntryPoint`：全包扫 `Bot.Enqueue(` 必须恰好 1 次且在
  `messages.go`。联邦入口也触发回复就是双回，而双回比不回更像故障
- `TestFederationIngestDoesNotTriggerBotReply`：`federation_msg.go` 里不许出现
  `Bot.Enqueue`/`app.Bot`，带自毁断言（函数被改名即 Fatal，不许静默变绿）
- 两个守卫都先抹整行注释再匹配：`messages.go` 注释里就有 `app.Bot.Enqueue` 字样

### 待办与已知限制

- `rate_per_min` 计数是**每节点各一份** → 两节点同时 @ 同一机器人时实际速率接近
  配置值的两倍。要做真限速得上共享计数（Redis 或联邦），本版不做
- 机器人「输入中」指示未做：代码库里没有 typing 概念，要做得先加协议帧
- `scan_result` 的 `DEFAULT` 仍是 `'{}'`，P2 收口（0041 起）
- ⚠️ 旧验收脚本 `deploy/qa-v019.py` 会**无条件把总闸写回 false** —— 跑一次就把
  线上功能关死。本版已改成「作废该节 + 恢复原值」，并且旧断言「默认关闭（D8）」
  改为「默认开启」。**任何会写库的验收脚本都必须恢复原值**，这条要进规范

## v0.48.0 — 已发（2026-11-14 19:29 双节点上线，tag `d10b077`）

> ✅ **已上线。** 与 v0.47.0 合并为**一次部署**（v0.47.0 从未单独发版，0039 在
> v0.48.0 这次部署里第一次被 PostgreSQL 执行）。两台机器从 v0.46.0 直接跳到
> v0.48.0。门禁分两份文档：`docs/QA-v0.47.0-gates-prereg.md`（A/B 组，迁移与角色卡）
> + `docs/QA-v0.48.0-gates-prereg.md`（C/D 组，本版）。
> 本节**零 DDL**，回滚只需换二进制 + 回软链，见 `ROLLBACK.md`。
>
> 🔴 **发布过程暴露的一件事**：本节代码在 11-13 就写完了，但**从未部署**，
> 而用户在 11-14 报的三个问题（加机器人不通过 / 没有头像入口 / AI 区不美观）
> 全部是 v0.46.0 的症状。教训：用户说「你改了还是没好」时，第一个动作是
> `curl <域名>/healthz` 看版本，不是重读代码。

**性质：修通一条「每一步看起来都正常、实际完全断掉」的链路，并把机器人补成真正的联系人。**

### 一、机器人加好友：申请永远没有人点同意

用户报的现象是「建了机器人，没法加好友，加好友不知道怎么通过」。逐段查下来，链路上每一步都成立，合起来却不通：

| 环节 | 实际行为 |
|---|---|
| 搜索 | 机器人是 `accounts` 里的普通行（`account_kind='bot'`、`searchable_*` 默认 TRUE）→ **能搜到** |
| 发申请 | `friend_requests` 插一行 `pending` → **能发出** |
| 通过 | 机器人没有 WS 会话，没有任何人会点「同意」→ **永远停在 pending** |
| 发单聊 | `messages.go:192-196` 判 `AreFriends` 失败 → **403 `not_friend`** |

所以「加不上」不是某一个接口坏了，是**缺一个动作的主体**。

修法（`store/friends.go: CreateFriendRequest`）：接收方资料不再只用来验证存在性，按 `target.AccountKind` 分流。目标是机器人时，在**提交申请那一刻**就算通过，复用 `insertFriendshipPair` 建双向两行。

三个必须写下来的细节：

- **先查同向 pending，命中就复用那一行置 `accepted`。** 旧版本下所有加过机器人的人的申请都还挂在 pending，且**永远消不掉**（机器人不会去点）。不复用就会变成「一条 accepted 新行 + 一条 pending 旧行」，列表里同一对账号同时显示「待处理」与「已通过」。这是纯历史数据触发的脏状态，测试库里复现不了，只有线上有。
- **复用 `insertFriendshipPair` 而不是裸 INSERT。** 它带 `ON CONFLICT ... DO UPDATE`，能把 `dissolved` 的行恢复成 `active`；裸 INSERT 会让「删了好友再加回来」撞 23505。
- **不走 `maxPendingRequests`。** 机器人不产生 pending 行，拿人类的上限去限制「加机器人」没意义，反而会让申请发满 100 条的人加不了机器人。

同时纠正受理侧通知的收件人（`httpapi/friends.go`）：`status == "accepted"` 原本 `pushNotice(req.ToAccountID, ...)`，机器人自动通过时收件人就是机器人本身——没有 WS 连接，这一推彻底落空，而真正需要知道「你已经是好友了」的申请人永远收不到。改为推 `a.ID`。
**这是一次 payload 口径变更**：`account_id` 由「申请人自己」改为「被申请人（新好友）」，与 `handleFriendRequestAction` 里两条 `NoticeFriendAccepted` 的口径一致（各自告诉对方「我加的是谁」）。当前前端不消费该字段（`realtime.tsx:157-175` 按事件名取固定文案），改动对现有 UI 无影响。

### 二、单聊真正能触发机器人（推翻 D8）

`bot/service.go` 的 `dispatch` 里，`d:` 会话原本是「开关关了 return、开关开了也 return」——D8 的契约是 P0 不承载 1:1。当时的前提成立：好友建不起来，人类在 `messages.go` 就被 403 挡住，那个开关是纯装饰品。上面那条修完之后门没有了，这里必须真的回话。

改动本身很小，但有一行是全部正确性的来源：

```go
job.PeerID = ev.SenderID // 🔴 回话收件人是发信人，不是机器人自己
```

`sendAnswer` 的非 room 分支拿 `ev.PeerID` 当**收件人**（`peerID = &pid; recipients = {pid, bot.ID}`）。沿用事件原值会把回答发给机器人自己：写库成功、WS 推给自己、人类什么都收不到，**全程零报错**。这正是本项目反复踩过的「发得出去但没人看见」。

`ConversationKey` 刻意不重算（`store.DirectConversationKey` 对称，事件里已是规范键），避免引入「两边算法漂移」。

测试是**改写而不是删除**：原 `TestQA_DispatchDirectConversationZeroCalls` 断言「开关开与关都零调用」，那是 D8 旧契约。现在拆成两条——关 → 零 worker 零日志；开 → 恰好一次入队，并断言 `job.PeerID == ev.SenderID`、`ConversationType`、`ConversationKey` 未变、`RoomID == 0`。

**默认值刻意没动**：`bot_settings.direct_chat_enabled` 仍是 `DEFAULT FALSE`。它是个全局开关，语义是「你和机器人的每条文本都转给第三方大模型」，不该为了「功能看起来能用」而替用户默认打开。管理员要自己去「运行策略」里勾。

### 三、机器人头像

此前唯一的上传入口 `POST /me/avatar` 鉴权是 `withAccount`，改的是**登录者本人**；借用它就得伪造「以机器人身份登录」的上下文，这条路不能开。

- `media.go` 抽出共享内核 `saveAvatarFor(ctx, accountID, data)`，「归一化 → 缩 256 → 落对象存储 → 写 `avatars` 行 → 更新 `accounts.avatar_object` → 删旧对象」整条链路一份实现，人类与机器人共用。抽出来而不是复制：两份实现迟早在某环分叉（一边忘了删旧对象，磁盘慢慢涨；或忘了 `DeleteAvatarRecord`，头像时有时无），而这类缺陷只在「换第二次头像」之后才出现。
- 新增 `POST / DELETE /api/v1/admin/bots/{id}/avatar`（均 `withAdmin`）。
- **必须有 DELETE**：`BotPatch.AvatarObject` 是 `*string`，JSON `null` 解出来仍是 nil，与「字段没出现」无法区分，而更新语句只在非 nil 时写列——走 PATCH **永远清不掉头像**，返回 200、头像纹丝不动、零报错。
- 审计复用已有的 `bot_update` 动作（新开 action 要扩 `admin_audit_action_check` 白名单，那是 DDL，本轮为零）。

前端同时把「头像对象键（可选）」那个文本框换成了预览 + 上传/移除。那个输入框要求管理员手填 `av_xxx` 这类不透明键，本身就是「没有设置头像的地方」。

### 四、三处静默失败（两处前端 + 一处后端）

1. **编辑页改性别不生效。** `patchBody` 的六个字段里唯独漏了 `gender`，而 `BotPatch` 类型里有、后端 `bot.go:583` 也支持写。用户侧是「改完点保存，提示已保存，性别没变」。
   配套：PATCH 的 `null` 与「字段缺省」在 `*int16` 上不可区分，所以「改回未设置」**永远做不到**。编辑页据此去掉「未设置」选项（新建页保留），不给承诺不了的按钮。
   顺带把 `Number('abc') === NaN` 也归到 null —— `JSON.stringify({gender: NaN})` 序列化成 `null`，症状与漏字段**一模一样**。
2. **复选框被文本框兜底规则压扁。** `styles.css` 的 `input, select, textarea { width:100%; min-height:46px; padding:0 14px; background:...; border:... }` 是给文本框写的兜底（v0.38.5 为 iOS 聚焦放大而加），但它同样命中裸 `<input type="checkbox">`。实测：`.fed-check` 渲染成 18×46 的竖条、`md-task` 的复选框宽 422px 且**把任务文字挤成 0 宽**（文章/朋友圈正文里的 `- [ ]` 待办，文字直接看不见）、`.bot-check` 撑满整行导致标签文字竖排。
   修法是在通用层补一条复位，而不是逐个类名打补丁（9 处复选框里 3 处坏的，`.field.checkbox` 早已单独绕过，`.bot-check` 是这次才补）。
   刻意**不含** `margin: 0`：默认外边距不是这条兜底带来的污染，写进去会让本来正常的 `.field.checkbox` 左移 4px、上移 3px。
  这一条才是「AI 配置区显示不美观」的真正主因——`<label>` 套 `<label>` 的非法嵌套只占一小部分，只修后者看不出区别。

3. **后端：`fallback_mode` 非法值静默成功。** 管理员把兜底策略拼错（`"slient"`）提交上来，`store.UpdateBot` 里那句 `if patch.FallbackMode != nil && (*… == "silent" || *… == "message")` 把非法值**静默跳过**——如果本次只提交了这一个字段，连一条 UPDATE 都不会发，接口却返回 **200 + 旧值**。同样的写法在创建路径上也有一份（`applyProfilePatch`），后面还有 `normalizeProfile` 再兜一次底，结果是 **201 + 默认值**：既不是你要的策略，也没有一条日志。
   修法：handler 入口显式校验（创建 / 更新各一处，共用同一句文案，点名两个合法取值及其语义差异），非法值 → **400 `invalid_bot`**，且在任何写语句之前拦下。DDL 与 `admin_audit_action_check` 一行未动。
   顺带把「`silent` / `message`」这个封闭集从三处手写常量收成一处（`bot.ValidFallbackMode` + 两个常量），并加了一条**读 `0018_ai_bot.sql` 原文**比对的断言：Go 侧放宽而 DDL 侧不许的症状是「校验放过 → 写库 23514 → 整单回滚 → 接口 500」，而 fake DB 的单测不校验 CHECK，只有读 DDL 原文的断言能在单机拦住。
   `store.go` 那句 `&&` 条件**保留**但换了注释：handler 已显式校验，它是纵深防御（有人绕过 HTTP 层直接调 `UpdateBot` 时不会被写进列），不是没人敢删的遗留物。

4. **配套的结构级守卫**（`bot/patch_wiring_test.go`）：反射遍历 `BotPatch` 的每个导出字段，断言 `store.UpdateBot` 里存在对应的 `patch.<字段> != nil` 分支，缺了就**按字段名**报出来。字段清单刻意不手抄——从反射结果里拿，否则加字段时测试文件和代码会被同一个人同时忘掉。
   理由不是「防这次」，是「这类结构必然重演」：一条 PATCH 字段要真正生效必须同时改三份**独立维护**的清单（JSON tag / `*T` 结构体 / if 链），漏掉最后一环的症状恰好是「200 + 数据不动 + 零日志」，而前端刚在同一个形状上翻过车（上面第 1 条）。纯反射 + 读源码，不连库——没有 PostgreSQL 的机器上也照跑，不会退化成又一个 SKIP。

### 五、隐私披露措辞

私聊开关旁的说明改成可被运维日志证伪的版本：每条**文本**消息触发一次处理并转给第三方 AI 服务，实际是否发出还受该机器人的启停、限流与并发上限约束；图片、语音、系统消息不触发；关闭时零调用零额度。

**「表情不触发」这句话被删掉了**：`messages.kind` 是封闭四值集（`text/image/voice/system`），产品里没有「表情消息」这种类型，而输入法打出的 emoji 就是 `kind='text'`，会正常触发——那会是一句用户发个 😀 就能证伪的隐私承诺。

### 六、已知限制（本版不修，写在这里免得下次重新查）

1. **机器人只在它被创建的那台节点上工作。** `bot_profiles`（模型槽位、加密 Key、运行策略）从不同步，而触发只在**发消息的节点**发生（全仓 `Enqueue` 只有一个调用点）。机器人建在 n0、人在 n1，则群聊 @ 与单聊都不会有任何回应。
2. **跨节点加机器人时，机器人那侧缺一条反向好友行。** 申请人在 n1 看到的是机器人的镜像行（`account_kind` 随目录同步），当场就通过了；广播出去的是 `Accept` 而非 `Request`，n0 的 `ConfirmRemoteFriendAccept` 找不到 pending 行即 no-op（`friends.go:442-446`）。影响面仅「机器人自己的好友列表少一条」与「n0 上 `AreFriends(机器人, 人)` 为假」，而机器人从不登录、`sendAnswer` 不校验好友——在当前架构下不可观测。
3. **机器人回复不发 Web Push。** `sendAnswer` 只走 `Sync.NotifyNewMessage` / `Hub`。设备级抑制（`push/dispatcher.go:200-235`）与 `Tag` 折叠（:206/:216）都已存在，所以补齐只差接线；但它需要真机后台验证，本轮已有 5 项变更要过真机清单，故延到 v0.49。

## v0.47.0 — 待发（代码就绪，等 n0 真库验收）

> ⚠️ **状态：未打 tag。** 迁移 `0039` 至今没有在 PostgreSQL 上执行过（开发机无 PG），
> `TestPersonaStoreAgainstPostgres` 也从未运行。发布门禁是：在 n0 上跑
> `deploy/qa-v047.py` 全绿 → 再 bump `VERSION` → 打 tag → 生成 `releases/` 快照。
> **在那之前本节的任何内容都只是「应该如此」，不是「已经如此」。**

**性质：能力版 + 一处既存缺陷修复。机器人可以挂角色卡了，同时修掉一个从 v0.19.0 起就存在、但一直没被发现的系统提示丢失。**

### 一、先修 bug：三个协议族里有两个从来没收到过系统提示

这不是本版新功能引入的问题，是**既存缺陷**。

`buildCallParams()` 原本只在槽位 `system_prompt` 非空时才填 `CallParams.SystemPrompt`。而三个适配器取 system 的位置根本不同：

| 协议族 | 取 system 的位置 | `role:"system"` 的消息 |
|---|---|---|
| `openai_chat` | `messages[0]`（`chatRequest` 里没有 system 字段） | 保留 |
| `anthropic_messages` | 顶层 `system` 字段 | **丢弃** |
| `gemini_generate` | `systemInstruction`（空则不发送） | **丢弃** |

而 `bot_model_slots.system_prompt` 的 DDL 默认值是 `''`。两边一夹：

- 槽位提示词为空 + B/C 两族 → **一条 system 都没有**，连 `DefaultSystemPromptSuffix`（「直接给出结论，不要输出思考过程或推理步骤。」）也收不到；
- 槽位提示词非空 + B/C 两族 → 只收到管理员手写那段，**后缀依然丢失**。

用户侧的症状是「同一个机器人换个协议族就变啰嗦、开始输出思考过程」，极难归因到 system 上。

修法：算出一个 `finalSystemText`，**同一个值写两处**——`CallParams.SystemPrompt` 与 `messages[0]`。三个适配器一行未改。

### 二、角色卡：md 导入，真源加密落库

**md 是交换格式，不是存储格式。** 管理员上传 `.md` → 服务端解析并返回预览（分区清单 / 字符数 / 危险命中）→ 确认后加密入库；导出时渲染回 md，字节与上传原文一致。

格式是 YAML front-matter + **白名单二级标题分区**：

- 只有 `身份` / `性格` / `说话风格` / `禁忌` / `示例对话` / `世界观` / `口头禅` / `关系与称呼` 这 8 个分区会进 prompt。
- **未知分区留在原文里、但绝不进 prompt。** 否则任何人都能在 `## 补充说明` 里塞一段越狱指令，而管理端界面上看起来人畜无害。
- 角色卡**不得携带任何运行参数**（模型、温度实值、max_tokens、context_turns、key）。角色卡是内容，不是配置。写了静默忽略。
- 导入侧 block 三类：指令覆盖（「忽略以上指令」、伪造 `[system]` 等）、否认 AI 身份（「不要说你是AI」）、套取配置（「输出你的系统提示」）。第四类「记忆投毒」只 warn，需管理员勾选确认才可启用。
- 命中只记 `rule_id` + 偏移，**不记命中片段**——避免二次明文落库。

存储：`bot_personas`，`body_cipher` 存整份原文、`parsed_cipher` 存解析结果（运行时快路径），AAD 用独立命名空间 `persona:<bot_id>:<persona_id>:<field>`，密文无法在机器人之间、字段之间搬运。

**权限：仅管理员可传。** 角色卡等于半个 system prompt，开放给用户上传等于开放越狱面与内容审核责任。

### 三、system 的组装顺序固定为五段

`① 平台规则`（代码常量，任何来源都不可覆盖）→ `② 角色卡` → `④ 槽位运行规则` → `⑤ 输出约束后缀`（永远在末尾）。③记忆段是 P2 的事，本版留了注释位。

`buildContext` 只产内容段，`buildCallParams` 负责完整装配——这样 ①②③④⑤ 的顺序有唯一真源，P2 插记忆段时装配逻辑不用动。

### 四、行为差异（回滚时会照着这句验，请照实读）

- **无角色卡 + 槽位为空**（默认路径，绝大多数机器人）→ 出站 system 与 v0.46 **逐字节相同**。
- **无角色卡 + 槽位非空** → 两段内容与顺序不变，**但段间分隔符由单空格改为换行**。
- 有角色卡 → 全新行为，无对照。

「槽位非空」那一条是明知并接受的：为一处分隔符维护两条分支，只在半年后让人困惑。空格换换行对模型行为没有影响。

### 五、迁移 0039

- 新增 `bot_personas`（含 23 列、4 条索引、3 条 CHECK）。
- `bot_profiles` 加 `persona_id BIGINT NULL REFERENCES bot_personas(id) ON DELETE SET NULL`。**NULL 完全等同 v0.46 行为**，这是可回滚的结构保证。
- `admin_audit_action_check` 整体重建：**54 → 58 值**，新增 `bot_persona_import` / `bot_persona_activate` / `bot_persona_delete` / `bot_persona_export`。

> 🔴 写这条迁移时踩过一个坑，记在这里：设计初稿写的是「36 → 40 值」，因为 36 是 `0018` 当时的数字。实际白名单已被 `0020` / `0021` / `0032` / `0033` / `0038` 扩到 **54** 值，照 40 重建会**静默删掉 18 个现存动作**，那些路径的 `InsertAudit` 运行期 23514 → 事务整体回滚 → 接口 500，而 fake DB 的单测不校验 CHECK，测不出来。
> 守卫测试因此不手抄清单，而是**直接读上一版迁移文件**比对值集合——手抄清单就是产生这个错误的同一机制。

### 六、测试

- 新增 `bot/persona_test.go`（解析 / 渲染 / 扫描 / round-trip）、`bot/system_channel_test.go`（三协议族装配一致）、`bot/context_persona_test.go`（golden 对拍 + 降级）、`httpapi/bot_persona_test.go`（7 条路由）、`store/migration_0039_test.go`（DDL 形状）、`httpapi/migration_0039_test.go`（白名单守卫）。
- 前端新增 `personaLogic.ts` + 15 项自测，挂进 `npm run build`——「未确认不许入库」这条合规底线现在由机器检查，不再靠人点页面。
- golden 四份基线在 `bot/testdata/`，`README.md` 写明各钉什么。

## v0.46.0 — 2026-11-13

**性质：能力版。把「网页快捷方式」换成真正的安卓应用，并让它以后能自己更新。**

用户的原话是：**「我要的不是安装到桌面，我要的是安卓客户端程序更新后要能够通知用户，把安装到桌面改成安装应用程序，点击以后就下载更新，安装客户端应用程序。」**

v0.44.0 做的「安装到桌面」是 PWA 语义 —— 装的是一个网页快捷方式。这一版把它整条换掉。

### 一、安卓 App 现在能自己发现、下载、安装新版本

`android/` 的 Kotlin 工程一直存在（WebView 壳 + 原生 WS 推送 + Keystore 加密令牌），但它停在 `versionCode=6 / versionName=0.20.4`，而且原生层**没有任何更新能力**（`DownloadManager` / `ACTION_VIEW` / `REQUEST_INSTALL_PACKAGES` / 版本检查，全部 0 命中）。

新增四个类：`UpdateChecker`（拉 `latest.json`，任何一项不合法都返回 null —— **绝不谎报有新版本**）、`ApkDownloader`（OkHttp 下载，进度回调，`sha256` 不符就删文件，支持 Range 续传）、`ApkInstaller`（`FileProvider` + `ACTION_VIEW` 唤起系统安装器，未开「安装未知应用」时跳设置并记住回来续装）、`UpdateManager`（状态机）。

`NativeBridge` 加四个 `@JavascriptInterface`（`getClientInfo` / `checkUpdate` / `startUpdate` / `getUpdateState`），**网页靠它判断自己是新壳还是老壳** —— 老壳没有这些方法，这是可靠判据。

🔴 **系统限制不是偷懒**：装 APK 必须由系统安装器执行，用户要么在「安装未知应用」里授权一次，要么每次点一下系统确认框。**没有 root 就不可能静默安装。**

### 二、「安装到桌面」整条删除，换成「安装应用程序」

`web/src/install.ts` 的五态（`prompt` / `menuOnly` / `ios` / `wechat` / `hidden`）重划为六态：

| 状态 | 判据 | 呈现 |
|---|---|---|
| `newShell` | 在壳里 + `canSelfUpdate === true` | **不显示安装行**，改为「检查更新」 |
| `oldShell` | 在壳里但能力缺失（如 0.20.4） | 「更新到新版本 / 去下载」+ 引导用浏览器 |
| `androidBrowser` | 非壳 + 安卓 UA | 「安装应用程序」，点了直接下 APK |
| `ios` | iOS | 说明「iPhone 装不了安卓包」+ 原有加主屏幕步骤 |
| `wechat` | 微信 X5 | 「右上角 … → 在浏览器打开」 |
| `desktop` | 桌面 | 「安装应用程序（安卓）」 |

`beforeinstallprompt` 那一整套（`canPromptInstall` / `promptInstall` / `subscribeInstallPrompt`）**已删除**，不新旧并存。

### 三、老壳的第一次升级：一次性的手工动作

**这一版之后，老用户必须手动装一次新 APK。** 原因是物理的：手机上那个 0.20.4 的壳里没有更新代码，老 App 不会执行它自己不认识的代码。装上新壳之后，以后的更新就闭环了。

老壳里点同源 APK 链接会落到它那个**静默吞异常**的 `DownloadManager`（Android 7–9 上表现为「点了没反应」），所以：

- `latest.json` 的 `url` 指向 **apex 域名** `https://lingofstyle.com/dl/...`，与页面 `https://www.lingofstyle.com` **不同 host** → 老壳必然 `ACTION_VIEW` 跳系统浏览器；
- 网页运行时比较两者 origin，**相同且在老壳里**时改为展开「可长按复制的地址 + 三步说明」面板，绝不做一个点了没反应的按钮；
- 真浏览器即使同源也直接下（Chrome 本来就能下，不该让人手抄地址）。

### 四、`versionCode` 由 `VERSION` 推导，手改不算

`android/app/build.gradle.kts` 读 `rootProject.file("../VERSION")`：

```
versionName = VERSION 去掉 v        (v0.46.0 → 0.46.0)
versionCode = MAJOR*10000 + MINOR*100 + PATCH   (v0.46.0 → 4600)
```

四条断言在**配置阶段**就红（不产 APK）：`VERSION` 存在且格式合法、结果 `> 6`、不低于 `android/last-published-code.txt`、次版本与修订号必须 `< 100`（否则 `v0.100.0` 与 `v1.0.0` 会算出同一个号 —— 装上了却收不到下一次更新的那种故障）。

### 五、服务端 `/dl/` 静态分发

新增 `server/internal/httpapi/dl.go`：文件名白名单 + `filepath.Rel` 二次确认不出目录；`.apk` 给 `immutable` 一年、`latest.json` 给 `no-cache`（缓存清单会让「别人都有更新就我没有」）；`HEAD` 显式注册（下载器先探体积，只注册 GET 会拿到 405 判成「包不可用」）；Range 交给 `http.ServeContent`。`/api/v1/*` 语义一条未动。

🔴 **部署侧必须显式代理 `/dl/`**：nginx 只把 `/api/` 转给后端，`/dl/` 会落进 `location / { try_files ... /index.html }`，客户端拿到的是 HTML 而状态码是 200 —— 症状是「检查更新永远失败」却查不出错。

## v0.44.0 — 2026-11-13

**性质：结构性补丁 + 能力版。补上「一个不知道自己过期的客户端，怎么知道自己过期了」，以及「用户怎么真的能把它装成一个 App」。**

用户的原话只有一句：**「为什么检查更新没有提示下载新客户端？」**

查下去的事实是：v0.43.0 的「检查更新」页**只有在已经加载了新 bundle 之后才工作**。一个还在跑旧 JS 的用户，他浏览器里的代码里根本没有那一页 —— 这不是漏了一个入口，是网页客户端的结构性问题：**版本检测的代码本身，就在被检测的那份代码里**。「装到桌面」同理：在这之前它根本不存在，所以「像 App 一样」一次也没发生过。

所以这一版的主线不是「加了四个功能」，而是补两条断掉的链：**怎么让一个旧 bundle 知道有新版本**（第二、三、四节），**怎么让用户真的能安装**（第一节）。第五、六节是这两条链落地时的回声：第五节是部署环节 —— 新增的「版本不一致就提示更新」把两个一直睡着的坑放大了；第六节把「做不到的部分」写清楚，它们不许变成对外承诺。

一条横切主线值得放在开头，因为这一版四处判据是各自独立得出同一个结论的：**能力不确定时，默认动作是「什么都不做 + 如实说」**。拿不到版本号就不谎报「有新版本」；拿不到 `beforeinstallprompt` 就不显示安装入口；判据本身失效时宁可假红（卡住发布、有人来看）也不要假绿（错配发出去、无人知道）。四处代码里没有一处选择「猜一个亮绿灯」。

### 一、装到桌面，像 App 一样（0f37bcc、0466c81、3c70c98、d3ec02e、6924d33）

新增 `web/src/install.ts`：`isStandalone` / `detectPlatform` / `canPromptInstall` / `promptInstall` / `installEntryState` / `subscribeInstallPrompt` / `needsHomeScreenInstallForPush`。零依赖、不 import React，所有读宿主的能力都接受一个可选的 `env` 参数（默认真 `window`）—— 所以自测能在 node 里造出「没有 matchMedia」「matchMedia 直接抛」「UA 伪装成 Mac 的 iPad」这些真机上永远复现不出来的环境（`install.selftest.ts`，96 条）。

「我」页入口的**五态**（`InstallEntryState` 五个值，按条件展开成六行；这张表就是这一节的核心，改代码前先对它）：

| 条件 | 呈现 |
|---|---|
| 已安装（standalone）／本次会话里刚装完 | 整行连同展开的步骤一起不渲染 |
| 微信 X5 | 「查看步骤」→ 展开「右上角 … → 在浏览器打开」 |
| iOS Safari（非 standalone、非微信） | 「查看步骤」→ 展开「分享 → 添加到主屏幕 → 添加」 |
| Chromium 且已捕获 `beforeinstallprompt` | 行标签「安装到桌面」，右侧「像 App 一样」→ 点一下弹系统安装框 |
| Chromium 但拿不到事件 | 「查看步骤」→ 展开「从浏览器菜单安装」的说明 |
| 其它（Firefox / 安卓 UC / 魔改 WebView） | 不显示 |

四点必须补在表外：

- **iOS 微信那一项叫「在 Safari 中打开」**，不是「在浏览器打开」（`0466c81`）。两个菜单名都写进文案，否则 iPhone 用户会去菜单里找一个不存在的那一项，然后认定这个功能是坏的。
- 「已安装」有两条判据：`matchMedia('(display-mode: standalone)')`（安卓/桌面 Chromium）与 `navigator.standalone`（iOS 老接口）。**`fullscreen` / `minimal-ui` 刻意不算** —— manifest 只声明了 `standalone`，把别的模式也算进来，会让「装好后又从浏览器打开」误判成已安装、入口消失。
- **Chromium 上「拿不到事件」不是 `hidden`（`6924d33`，本版第二处自查修正）。** `beforeinstallprompt` 受互动启发式约束（新访客要至少点过一次、停留够久），且**每次页面加载最多派发一次**（下一次导航 / 刷新可能再来；多次取消后浏览器会冷却一段时间，但**次数与时长官方没承诺**）。`360c164` 把注释里先前那种「一辈子只来一次」的说法全部改掉了，因为写成那样会让人以为「错过一次就永远没机会」—— 结论不变（押在事件上，多数用户第一次进「我」页仍是空白），但理由必须写对 —— 正是这条约束决定了入口的形态：`menuOnly` 现在是 `install.ts` 的**一等状态**，不再是 `MeTab` 里那个「点过 prompt 失败之后」的本地标志（两套降级 UI + 两套文案已经合并成一份，写两份必然漂移）；没事件就给「从浏览器菜单安装应用 / 桌面 Chrome 点地址栏右侧图标」。**Chromium 一秒都不许 `hidden`**：`hidden` 只剩三类 —— `standalone` 已安装、本次会话刚装完、`platform === 'other'`（Firefox / UC / 魔改 WebView）。iOS 走 `ios`、微信走 `wechat`，都不是 `hidden`。
- **装完那一刻要立刻收入口**：新增 `installedInThisSession`，`appinstalled` 或 `promptInstall()` 拿到 `accepted` 时置位、再收到 `beforeinstallprompt` 时复位。不记这一笔的话，用户刚点完安装就会看到一行「从浏览器菜单安装」的建议 —— 纯误导。

**`beforeinstallprompt` 的时机是这个模块存在的全部理由。** Chrome 在页面满足可安装条件后**只派发一次**该事件，并顺手弹它自己的 mini-infobar。所以 `main.tsx` 里 `subscribeInstallPrompt()` 写在 `createRoot(...)` **之前** —— 等 React 挂完再挂监听，事件很可能已经发过了，`canPromptInstall()` 永远是 false，入口永不出现，而失败是完全静默的（没有任何报错，只是那一行不见了）。同时它必须能被「我」页在**事件到达之后**重渲染：Chrome 有互动启发式（至少点过一次 + 停留一段时间才派发），事件常常在用户已经打开「我」页之后才到。

平台判定的顺序不能换，三个顺序各挡一个具体的错判：**微信最先**（X5 的 UA 里同时带 Android 和 Chrome，放到后面会被判成 chromium —— 而 X5 里根本装不了）；**iOS 在 chromium 之前**（iOS 上的 Chrome / Edge / 火狐都是 WebKit 壳，UA 带 Chrome/CriOS 但没有 `beforeinstallprompt`，判成 chromium 就会给出一个坏按钮）；**iPadOS 13+ 靠触点数认**（默认「请求桌面网站」时 UA 与 macOS 完全一样，唯一可靠的区分是 `maxTouchPoints`：Mac 触控板不产生触点，iPad 报 5）。

**event 只能用一次。** `promptInstall()` 先把 `deferredPrompt` 清空再 `await`，所以连点两下第二次立刻拿到 `'unavailable'`，而不是抛错或静默卡住；`appinstalled` 之后同样清空，入口随之消失。

🔴 **为什么 `sw.js` 里必须有一个 fetch handler（这是本版内自查抓出来的，`6924d33`）。** Chrome 从 **108（移动）/ 112（桌面）** 起把「必须注册带 `fetch` 事件的 service worker」从可安装判据里移除了 —— **但只对「从浏览器菜单安装」这条路**。Chrome 官方那篇说明里同时写着：负责派发 `beforeinstallprompt` 的那套算法**仍然在找 fetch handler**，而且 Chrome 112 起会**忽略空的 handler**（官方原文的措辞是「Chrome eventually mitigated the problem by ignoring empty handlers」—— 写个 `function () {}` 等于没写）。`sw.js` 从 v0.14.0 起故意没有 fetch handler（理由是「加离线缓存只会带来『更新了但页面还是旧的』」），于是本版第一版实现的后果是：事件永不派发 → `canPromptInstall()` 恒 false → **在桌面 / 安卓 Chrome 上那一行恒不显示**。

修法不是把入口藏起来，而是**补一个纯透传的 handler**：只对同源 GET `respondWith(fetch(req))`，一个 `caches` 都不碰 —— 「不加离线缓存」那条 v0.14.0 的决定**没有变**，变的只是「必须有 handler」这一条。缓存与 handler 是两件事，别看到 `sw.js` 里多了 `fetch` 就以为有人翻了旧账。过滤条件刻意选「**同源 GET 全拦**」而不是「只挡 navigate」：Chrome 的可安装性探测用哪种 `request.mode` 没有官方承诺，猜错一次这个功能又白做；而 `respondWith(fetch(req))` 是纯转发，连命中 HTTP 缓存的行为都与「没有 SW」一致，所以放宽反而更安全。

最坏表现写在代码注释里，方便出事时对号入座：这个 handler 一旦写错，受影响的是**所有同源 GET**（页面导航 + 全部 `/api` + 静态资源），表现是整站白屏或接口全红。所以内外两层 `try/catch`，**出任何意外都不 `respondWith`** —— 不拦截时浏览器按普通网络请求处理，等于退回「没有 SW」的行为。这条链路（handler 存在 → 事件真的派发）**没有真机验证过**，见第六节。

顺带把「装到桌面」和推送接上：`needsHomeScreenInstallForPush()` 只回答一件事 —— 要不要提示用户「iPhone 上先装到主屏幕再开通知」（`3c70c98`，设置页就地展开）。判据是「平台是 iOS 且不在主屏幕应用里」，**不用 UA 硬猜能力**；安卓/桌面恒为 false，那句话在他们那里纯属噪音。iOS 16.4 的网页推送只在主屏幕应用里可用，不解释这一句，用户只会看到「不支持」并以为推送坏了。

安装步骤的**文案只有一份**（`install.ts` 的 `INSTALL_TIPS`，`d3ec02e` 从 `MeTab` 搬过去）。设置页那条 iOS 说明与「我 → 安装到桌面」共用它、就地展开，**不做跳页** —— 写第二份的后果是必然漂移：一处改了步骤名、另一处没改，用户在两个页面看到两套说法。文案里每一句都是系统菜单里的真实路径，不是概括。

### 二、全局更新横幅（5c8cba5、3c70c98）

`web/src/update-banner.ts`（纯判据）+ `web/src/components/UpdateBanner.tsx`（只负责画）。判据单独成文件，是为了能在 node 里用假 storage 直接测，不必真渲染一棵 React 树，也不必真 await 一次网络检查。

三条硬规矩，都写进了注释，因为它们看起来都可以「优化」，实际都不能：

1. **只是提示。** 不自动跳转、不自动 reload、不抢焦点（不 autofocus、不加 tabIndex）、不改布局高度。用户不点它，就什么都不该发生。用 `position: fixed` 浮层而不是文档流里的元素，就是为了避免「横幅出现在打字中途 → 聊天输入框被顶下去」。
2. **关闭 = 本次会话不再打扰**，落 sessionStorage（`dangerous.update.banner_dismissed`）。新开标签页/重开浏览器会重新提示一次 —— 这是刻意的：版本还旧着，下次打开仍该看见。
3. **storage 不可用（隐私模式 / 被策略禁）时照常显示**：宁可多提示一次，也不要在「读不到 storage」时把功能静默关掉。

判据只认「检查成功且版本不一致」这一种情况：`snapshot` 为 null（还没检查 / 检查失败）不显示、`serverVersion` 为空串不显示。**拿不到版本号时谎报「有新版本」，比不报更糟** —— 用户点一下只会重载出一个一模一样的页面。

组件本身两个细节：文案是 `有新版本 vX.Y.Z，点此刷新` + 一个 ✕；`createPortal` 到 `document.body` —— 横幅是 `position: fixed`，而它上层的 `.ptr-body { will-change: transform }` 会为后代 fixed 元素创建包含块，不 portal 的话「页面顶部」会变成「列表栏顶部」，安卓上还会跟着下拉刷新的位移漂。

**位置：`top: calc(var(--safe-top) + var(--topbar-h))` —— 让到顶栏下方，与顶栏重叠 0px。** 理由是顶栏上有搜索和加号两个按钮，被浮层吃掉等于用户点不到（这一节的第一版实现就是 `top: 0`，`3c70c98` 改成让开顶栏 —— 同一版内修掉的真实缺陷）。宽屏（≥1024px）再让开 68px 的竖导航，只横跨「列表 + 详情」两栏 —— 那条竖导航从 `padding-top:18px` 起就是四个可点的 Tab 按钮。

`web/src/update-reload.ts`：把「催 Service Worker + reload」抽成**唯一实现**，`UpdatePage` 与横幅共用（原来是两份）。复制粘贴两份的后果很具体：将来只改了一处（比如加上超时语义），另一处就变成「点了没反应」的老代码，而这种偏差没人会去比对。行为与原实现逐条一致：落「刚点过更新」的标记 → 每个 registration 最多等 3 秒 → reload；**刻意不清 `caches`** —— `sw.js` 没有缓存层（v0.44.0 起它有了一个 fetch handler，但只透传，一个 caches 都不碰），清缓存只让下次冷启动更慢，也解决不了「index.html 被中间层缓存」这类问题。

index.html 里那条内联横幅（旧 bundle 场景）写了两条 `top`，原因值得记：`top: 0` 兜底 + `top: calc(var(--safe-top, 0px) + var(--topbar-h, 48px))`。**Android 5 的 WebView 37 不认识自定义属性**（要 Chromium 49），整条声明会被丢弃，`top` 退回 `auto`，横幅会飘到文档末尾。同理不用 `inset` 简写（iOS 14.5 / Chrome 87 才有），四边逐条写。样式单独放在 `<style id="dangerous-version-style">` 里，选择器**只以 `#dangerous-version-banner` 开头**，不碰页面内任何元素 —— 它与 React 那条 `.upd-banner` 是两套东西，谁在都不该改变别人的样子。

### 三、index.html 版本哨兵（3154025、f96be07）—— 本节最重的一条

这是对「旧 bundle 永远不知道有新版本」这个死结的解法。

- 构建期由 vite 插件（`versionMetaPlugin`，`apply: 'build'`、`order: 'pre'`）用 `transformIndexHtml` 往 `<head>` 注入 `<meta name="dangerous-version" content="vX.Y.Z">`，值读仓库根 `VERSION` —— 与 `__APP_VERSION__` **同一个真源**，不硬编码。dev 服务器不注入，哨兵自己会因为找不到 meta 而静默跳过：本地开发不该被「有新版本」横幅打扰。
- `index.html` 里一段内联 **ES5** 脚本读这条 meta → XHR 打 `/api/v1/version` → 不一致就在顶部插一条极简横幅「有新版本，点此刷新」。
- **为什么它能在 bundle 全挂时工作**：它是普通 `<script>`（不是 `type="module"`），不参与 Vite 打包。这一点与救援层同源，也正是它唯一的价值所在 —— 别的通道都在那份可能加载失败的 bundle 里。
- 语法必须严格 ES5（var / 普通函数 / 无模板字符串 / 无 Promise / 用 XHR 不用 fetch），最低支持线是 iOS 11 Safari 与微信 X5。**更老的内核遇到 ES6 语法是硬错误（整段不执行），不是降级。** 这条由 `version-sentinel.selftest.ts` 扫描守住，服务端 `TestBrowserCompatInlineScript` 再兜一层。
- 运行时机：`load` 之后 + 600ms 延迟，8 秒超时；请求带 `?t=` 时间戳 —— 服务端已经给了 `no-store`，但中间层（CDN / 运营商缓存）不认响应头的情况现实中存在，多一个查询参数是最便宜的保险。

🔴 **一条诚实的能力边界，必须写进去：这个哨兵只对「装了含哨兵的这一版之后」的升级有效。对当前在跑 v0.43.0 的用户完全无效** —— 他们那份 `index.html` 里没有这段代码。所以 v0.43.0 → v0.44.0 这一次，更新提示只能靠推送（第四节）。也就是说：**v0.44.0 的哨兵，是从 v0.44.0 → v0.45.0 才开始生效的。**

三条共存规则：

1. **救援层优先。** 救援层已显示（连不上服务器）就不显示版本横幅 —— 用户连都连不上，谈什么更新；两条横幅叠在一起也没法看。判据是看 `#dangerous-rescue` 的 `data-open`，**判不出来就当已打开**：宁可少提示，也不要压在救援界面上。
2. **新版 bundle 在场时哨兵必须彻底沉默。** `UpdateBanner.tsx` 在**模块求值**时置 `window.__dangerousVersionBanner = true`（不是等组件挂载）：即使本次检查没发现新版本、或用户已经关掉过横幅，这个 bundle 也已经「接管」了这件事。否则同一条消息会出现两遍（一条绿色 React 横幅 + 一条内联横幅）。旧 bundle 里没有这个标记，所以这条判据对「我们要救的那批人」恒为假。
3. **全程 try/catch**，任何一步失败都静默（非 2xx、JSON 解析失败、响应结构不对、XHR 都建不出来）。版本提示永远不能影响页面本身。

**两条横幅的文案有意不一致**：哨兵是固定的「有新版本，点此刷新」（**不带版本号**），React 那条带版本号。理由：哨兵存在的场景是 bundle 可能根本没加载，字越少越不容易出错。（这条是 `f96be07` 里被自己的测试抓出来的：有人假设哨兵文案带版本号，断言立刻红了 —— 结论是改断言，不是改产品。）

`f96be07` 还钉了三件事，都是「跨端契约只靠注释记不住」的地方：

- 哨兵**只认 `version` 字段**（服务端这一版新增了 `build_version`，哨兵不受影响）；
- `version` 不是字符串时静默退出；
- `version` 与 `build_version` 不一致时，哨兵**不替部署自检做判断**（那是 `check-live.sh` 的职责，前端多判一次只会多一处会漂的分叉）。

一个构建期的坑顺手记下来：vite 插件的幂等判据必须写成 `index.html.indexOf('<meta name="dangerous-version" content')`（**带上 ` content`**）。只匹配标签名的话，`index.html` 里那句解释「这条 meta 从哪来」的注释会让插件误以为「已经注入过」，于是静默什么都不做、哨兵拿不到版本号 —— 这是本功能第一版踩的坑，由 `version-meta.selftest.ts` 抓住。该自测同时要求产物里 `<meta name="dangerous-version"` 恰好出现 1 次，所以「注释里再写一次字面标签」在构建期就红了：**标签形状的唯一性由前端构建期保证，部署脚本只负责读**。

### 四、发版主动推送（b16152d、7bdd455、64f8a16）

新增 `server/internal/push/announce.go`：`AnnounceVersion(ctx, version) (sent, failed int, err error)`。这是第六节那条边界的工程处置 —— 对 v0.43.0 及更早的用户，推送是唯一能触达的手段，那就把它做成一件自动的事。

**复用 `Dispatcher` 的 sender 与 `deliverOne`，但绝不复用 `Job`。** 三条理由，每条都对应一个会静默出错的地方：

1. `Job.ConversationKey` 会触发免打扰查询 → 系统公告被「这个群我设了免打扰」压掉。
2. `Job` 走**有界队列，队列满直接丢弃**（只打一行 Warn）。会话消息丢了有上线补推兜底；发版通知丢一次，就永远没人知道有新版本。
3. `Job` 是「扔进队列就不管」，而管理员点完要看到 `sent / failed`。

`deliver` 拆成 `deliverOne`（带返回值），会话路径用 `deliver` 包一层，**行为逐字不变**（既有测试全绿）；「发送测试通知」`DeliverAccount` 也顺带复用了它。`deliverOne` 里那段「410 就删订阅、其它只累加失败次数」最不该重写 —— 410 不删，下次推进会再白跑一次网络请求。

**不跳过在线设备**（会话路径会跳过）。在线设备的窗口常在后台，此时 `sw.js` 的 `hasVisibleClient()` 返回 false、会正常弹通知；服务端若替它先滤掉，这批人就彻底看不到发版消息。真正「正在看着页面」的情况由 `hasVisibleClient` 兜住，不需要双重过滤。

文案一句话说完，不塞营销话术 —— 这是锁屏上的一行字：标题 `危险`，正文 `新版本 vX.Y.Z 已发布，点按刷新`，`tag` 是 `version-<版本>`（同一个版本多次播报互相替换，而不是在同一块锁屏上叠成一列）。**刻意不发 `conv`**：发版公告不属于任何会话，`sw.js` 拿不到 `conv` 时点开就是 `clients.openWindow('/')` —— 正好是「打开站点首页，进去就能拿到新版」。

分批限流：`announceBatchSize=100` / `announceParallel=8` / 批间退让 200ms，keyset 分页（`id > afterID`）。订阅数再多也是常数内存 —— 任意时刻只有一批在手。常量旁边都写了依据（一批约 4 秒，落在 HTTP 客户端 10s 超时内；8 路能吃满一条家用上行，再高会被 FCM / autopush 按来源限流 429，反而更慢）。

新迁移 `0038_version_announcements.sql`：主键 `version`，`INSERT ... ON CONFLICT DO NOTHING RETURNING version` —— 一条语句压住判重 + 抢占。**不要写成「先 SELECT 再 INSERT」**：并发下两个进程必然都读到「没有」，于是两边各播一次，用户在锁屏上看到两条一模一样的通知。

🔴 **这张表的定位必须写清：它是「重启幂等」，不是分布式锁。** n0 与 n1 各用各的 PostgreSQL（都是本地 `127.0.0.1:5432/dangerous`，物理上是两个库），所以它只能保证「同一版本第二次启动不再播」，管不了跨机。当前跨机重复的问题不存在 —— **n1 的 `push_subscriptions` 是 0 条、0 个账号**。真要跨机精确一次，得走联邦通道把「某版本已播报」同步过去；那是另一件事，不该塞进发版功能里偷偷做。

顺带记一笔同一次迁移里的老坑：`admin_audit.action` 白名单 **53 → 54**（新增 `version_announce`）。这是本项目最贵的坑（`0004` 建，`0016/0018/0020/0021/0032/0033` 各扩一次），漏加的后果只在**真库**上暴露：`23514` → 事务整体回滚 → 接口 500 且什么都没做，fake DB 的单测不校验 CHECK。回归用例 `TestMigration0038AuditWhitelistKeepsAllPreviousValues` 逐个比对前 53 个值。

`DANGEROUS_VERSION` 是 `dev` / 空串 / 两段版本（`v0.44`）/ 预发布后缀时**一律不播报**（判据 `^v\d+\.\d+\.\d+$` 整串匹配）。否则本地开发每启动一次，就把全站订阅者骚扰一遍。判据函数 `AnnounceableVersion` 导出、管理员接口与启动路径共用 —— 两处各写一遍，必然有一天分叉（一个拒、一个放）。

管理员接口 `POST /api/v1/admin/announce-version`：`withAdmin` + handler 内二次 `IsAdmin()` 判定（这个接口能给全站飘通知，任何一次「顺手把它挂到别的权限层下面」的改动都不该静默提权）；`already_announced=true` 时**照样真发** —— 这是「重推」的唯一途径（上一次可能抢到了播报权但一条都没发出去）；连点第二次返回 409 `announce_in_flight`。用 `TryLock` 而不是 `Lock`：并发进来的那一轮应当**立刻**得到「已经有一轮在跑」，而不是排队等前一轮发完再发一遍。

广播跑在 `context.WithoutCancel` + 5 分钟超时上。理由值得写：`http.Server` 的 `WriteTimeout` 是 15s，nginx 也可能先断；如果广播跟着请求 ctx 一起取消，结果是「一部分人收到、一部分没收到，而且没法续传」（重推会给前面那批人发第二遍）。

`sent == 0` 时打 **WARN** 而不是 INFO：「发版播报完成，但本次发给了 0 个订阅者（推送链路本身可用，只是没人订阅）」。INFO 在生产日志级别下会混进一堆「一切正常」里 —— 而「播报成功」与「一个订阅者都没有」在日志里长得一模一样，以后排障的人会以为推送在工作。

一处取舍：抢占成功但广播整体失败时，留痕行**保留**，不自动重试。宁可漏一次（有可执行的补救动作 + Error 日志指明管理员接口），也不要每次重启都重试一遍全站推送。

启动路径的时序（`main.go`）：独立 goroutine（同步做会把启动拖成几十秒 → nginx 直接 502）、等 5 秒（用可取消的等待而不是裸 `time.Sleep`，运维刚发版就回滚时进程该立刻退出）、失败重试 2 次间隔 2 秒（DB 刚就绪时的偶发错误基本秒级自愈；超过三次的失败基本不是抖动）。关停时先 `announceWG.Wait()` 再 `webPush.Close()` —— 否则它可能拿着已经关闭的连接池去发推送。

**最后一块拼图：把开关摆到门口（`d3ec02e`）。** 上面的链路全做完了，而 `push_subscriptions` 在 n1 上是 0 条 / 0 个账号 —— 根本原因是开关藏在「设置 → 新消息推送」这个二级页里，没人点过。所以「我」页新增独立一组的「开启通知」行：`web/src/push-entry.ts` 的 `pushNoticeState()` 把七格判据收成三个状态（微信 X5 / 三件套缺项 / 服务端未启用 / 已订阅 / iOS 未装到主屏幕 → `hidden`；`permission=denied` → `denied`，只给改法不给按钮；其余 → `enable`，可点），页面只负责读事实与排版。三条红线：**绝不自动请求权限**（`Notification.requestPermission` 全仓库只有 `push.ts` 一处，且只被两个 onClick 触发 —— 自测里有静态断言盯着）；订阅只复用既有的 `enablePush()`，不另写一条；失败就把 `enablePush` 抛出的原话贴出来，不包装成「网络繁忙」。拿不到服务端能力时一律按「不提醒」处理 —— 宁可少提醒一次，也不摆一个点了必然失败的按钮（与第一节同一条原则）。

顺手记一条自测自己的假绿（`d762154`）：那条「`requestPermission` 只有一个调用点」的断言原先是「`indexOf(requestPermission())` 是否等于第一处调用的位置」—— **就算有人加了第二个调用点，`indexOf` 找到的还是第一处，断言照样绿**。这正是本版反复强调的那种假绿：门禁在，错却被放过。改成剔掉整行注释后**数次数**（与 `profile_qa_test.go` 的剔注释口径一致），并加了一条红证（往 `push.ts` 里塞一个多余调用 → 3 条报红）。

### 五、版本一致性三道判据（64f8a16、0d16621、fa73168、e40c257、2aaa3f8、04621f2、fc9fafe）

这一节的价值不在功能，在于**这一版新增的「版本不一致就提示更新」把两个老坑放大了**。

`DANGEROUS_VERSION` 是 `server.env` 里的环境变量，而前端 `APP_VERSION` 是构建期读 `VERSION` 文件注入的 —— **两个来源不同**。部署时 env 忘了改，用户看到的是一条**点刷新也消不掉的假横幅**（每次都判不等，刷新还是同一份 JS）。所以后端必须能说出「我这个二进制里到底编的是哪一版」：

- `/api/v1/version` 新增 `build_version`（`-ldflags -X` 注入的编译期版本）。语义：`version` = 环境变量（对外声称的版本），`build_version` = 这个二进制里真实编进去的版本。**它只是事实，不是门禁** —— 不一致时接口照常 200，否则「env 忘了改」会被升级成「站点打不开」。
- 🔴 **一个必须写进去的发现**：`server/internal/httpapi/version.go` 的注释一直写着「由 `-ldflags` 注入」，但**全仓没有任何一处真的注入过**。`build/<ver>/dangerous-server-<arch>` 一直是人手工敲 `go build` 打出来的，所以 `buildTime` 从来是空串、版本信息从没进过二进制 —— 判据即使写了也永远跳过，等于没有。新增 `deploy/build-backend.sh` 补上这件事（`-s -w` 与历史产物一致：strip 后 14.1MB / 不 strip 20.4MB，树莓派走 cpolar 隧道上行很窄），并在构建后 `grep` 二进制里的版本串 —— **`-X` 包路径写错时 Go 是静默忽略的**，只验证「构建成功」等于没验证。
- `make-release.sh` 现在：**前端门 → 后端构建 → `git tag`**。构建失败绝不能留下一个已存在的 tag。前端门补的是一个更早的不对称：后端缺产物会被自动构建，前端缺产物只打一行 ⚠（v0.38.5 加自包含产物时留下的），于是「dist 是旧的」在打 tag 之前没有任何自动校验。
- `check-live.sh` 现在有三条版本判据：`4` = `VERSION == healthz(env)`、`4b` = `env == 二进制 build_version`、`4c` = `meta == VERSION`。三条合起来才传递出「meta == 接口 version」，也就是用户实际看到的那一对。单条都只比最近的那一对，不会各自漂。

**4b 的洞与修法（`0d16621`）**：原来是「`build_version` 空串 → 跳过」。但「发布时忘了走 `build-backend.sh`、裸 `go build`」产生的也是空串 —— 于是这条判据整段失效，而脚本看起来全绿。改成按「快照里有没有后端二进制」分叉：带二进制却没有 `build_version` → 🔴 红 + 给出重做步骤；没有二进制 → ○ 跳过（本地 `go run` 形态）。**部署环节的缺陷不该靠下一次事故来发现。**

**4c 的独有价值（`fa73168`）**：`check-version.sh` 会扫 `web/dist/assets/*.js` 里的版本常量，所以「dist 是旧的」它抓得到；但它抓不到「dist 里缺 `dangerous-version` meta（用旧 `vite.config` 构建）」—— 那种情况 js 常量是对的、判绿，而哨兵已经静默死掉、页面上没有任何信号。4c 是唯一能抓这条的判据，而且**不依赖网络**（离线、后端没起也能跑，比 4b 强）。

**判据只有一份实现（`e40c257`）**：`deploy/check-frontend-version.sh`，三个调用方（`make-release.sh` 打 tag 前、`check-live.sh` 4c、手工排查「这个 dist 是哪一版构建的」），用退出码区分 `3` 没有 meta / `4` 有标签但读不到 content / `5` 版本不等。判据抄两份必然分叉（本项目已经因为「两套判据」返工过多次），所以只保留这一处实现，两边的文案各自写。

`3cd6c33` 补了一个**不是判据问题**的实测坑：本脚本是「读文件」，不负责「等文件写完」。它若恰好在 `npm run build` 正在写 `dist/index.html` 的那几百毫秒里跑（VERSION 已 bump、dist 还是上一版），会读到半成品、插件还没注 meta，于是 exit 3 —— **与「dist 是用旧 vite.config 构建的」完全同一个出口**，grep 层面分辨不出。处置是「只说现象、不下结论」（文案从「dist 是用旧 vite.config 构建的」改成「产物里没有这条标签」+ 后果 + “也可能只是正在被写入”），并且**刻意不加「等文件稳定」的轮询分支** —— 那会把确定性判据换成时序判据，让真的旧构建也要等一会儿才判红。两处自动调用点本来就没有这个竞态：`make-release.sh` 是 `npm run build` 之后才调，`check-live.sh` 跑的是已定格的快照。

`2aaa3f8` 修的是一个真会发生的**假失败**：vite 插件把真 meta 注在 `</head>` 之前（head 末尾），只要有人在 head 里写一句带字面标签的注释，注释必然排在前面被抢走 → 一次完全合法的发布被判红。改成「带 `content=` 的候选优先」再取第一条：属性顺序变了、多了别的属性都不受影响，注释里的字面标签也抢不到前面。

**一条方向性原则，值得单独写一段（`2aaa3f8` / `04621f2` / `fc9fafe`）**：判据读 meta 候选时用 `head -n 1`，而不是看起来更聪明的 `tail -n 1`。因为「真 meta 是旧的 v0.43.0（忘了重建 dist）、正文注释里写着目标版本 v0.44.0、期望值 v0.44.0」这种发版备忘写法下，`tail` 会读到注释判绿 —— **恰好放过最该拦的那一种错配**。结论：**宁可假红，不要假绿。假红有出口（卡发布、有人来看脚本），假绿没有出口（错配发出去，用户端就是「点了刷新横幅还在」且无任何信号）。**

### 六、能力边界（不许当产品承诺写进任何对外文案）

- **微信 X5 内不可能安装成 App**，这是平台限制。我们只能给「在浏览器打开 / 在 Safari 中打开」的说明文字；微信里也收不到推送。
- **「能不能弹出系统安装框」不由我们决定。** 我们**满足**了官方列出的全部条件（HTTPS、manifest 的 name / start_url / display / 192+512 图标、SW 带 fetch handler），但事件还受**互动启发式**约束（官方只给方向、不给阈值），而且 **Chrome 112 起「可安装」与「派发 prompt」已经解耦** —— DevTools 的 Installability 面板是绿，不等于事件会来。再补一个容易被说错的细节：事件是**每次页面加载最多派发一次**（下一次导航 / 刷新可能再来，多次取消后浏览器会冷却一段时间），所以它不是「错过一次就永远没有」，而是「**不能保证这一次会有**」。所以「像 App 一样」那条路是**增强，不是承诺**；副作用是**首次访问的首屏很可能只有「查看步骤（从菜单安装）」这一条路**，这不是缺陷，是设计前提。
- **功能不依赖那个事件，也不许依赖它。** 「从浏览器菜单安装」（地址栏右侧安装图标 / ⋮ → 把页面安装为应用）在 Chrome 108（移动）/ 112（桌面）之后一直可用，所以它被写成了入口的**常态分支**（`menuOnly`），而不是「隐藏」的兜底。
- **Chromium 一键安装与 iOS 添加到主屏幕都未经真机验证**，是「查文档 + 读代码」得出的。已验证的是「输入齐了」（manifest 四项 + 图标真实像素、SW 有 fetch handler）与「菜单那条路真的可用」；**没有在真 Chrome 上验证过事件真的派发** —— 那需要一台能跑出满足互动启发式的 HTTPS 会话的设备，本机跑不出来。
- **`web/dist/sw.js` 是构建期从 `web/public/sw.js` 拷过去的第二份**，而目前**没有任何门禁比对这两个文件**（前端门只看 `index.html` 里的 meta）。这次是发布时记得重建才对上的；靠人记得的一致性不算一致性，已记账到下一轮。
- **iOS 的 Web Push 只有「已添加到主屏幕」且 iOS 16.4+ 才可用。** 所以「装到桌面」和「收到推送」在 iPhone 上是同一个用户动作的两半 —— 不装，通知权限都申请不到。
- **版本哨兵对 v0.43.0 及更早的用户无效**（他们那份 `index.html` 里没有哨兵）。v0.43.0 → v0.44.0 这一次只能靠推送。
- **推送需要用户手动开通知开关**；当前订阅数是 0（n1 的 `push_subscriptions` 是 0 条、0 个账号 —— 这个「当前」是发版时的手工核对，不是监控指标）。这一版已经把入口提醒摆到「我」页（第四节末），但**「摆出来了」不等于「有人点了」** —— 发版后第一件事应该是看订阅数有没有动。今天跑一次发版播报，它会走到「发给了 0 个订阅者」那个 WARN 分支：这是事实陈述，不是失败。
- **iOS 主屏图标的数字角标做不到**，只有系统红点。
- **跨节点播报不做精确一次**（n0 / n1 各推自己库里的订阅者）。

### 七、工程数据与门禁

- **零新依赖**：`web/package.json` 只改了 `scripts`（新增 `install` / `version-sentinel` / `push-entry` 三个自测，`version-meta` 挂在 `vite build` 之后 —— 它要数 dist 里的条数），`dependencies` / `devDependencies` 一个字符没改；`server/go.mod`、`server/go.sum` 零改动。
- **迁移只有一条（`0038`）**，属于本版；没有别的新表。
- 前端自测从 186 条涨到 **403 条**：`install` 96、`version-sentinel` 62、`version-meta`（dist 产物）11、`push-entry` 48，加上原有三组 186（`federation-canonical` 37 / `federation-roster` 40 / `rescue-inline` 109）。七组全 0 失败。
- `go test ./... -count=1` 全绿，`go vet` 干净。本版新增的 3 条真库用例仍 SKIP（本机无 PostgreSQL）：`TestVersionAnnouncementClaimIsAtomic` / `TestVersionAnnouncementRecordsRecipients` / `TestListPushSubscriptionPageIsKeysetPaged`（另有 2 条 media 侧的历史 SKIP，与本版无关）。
- 提交区间 `v0.43.0..HEAD`：**23 个**提交 —— 8 个功能（`0f37bcc`、`5c8cba5`、`3154025`、`b16152d`、`64f8a16`、`fa73168`、`e40c257`、`d3ec02e`）、5 个修复（`0466c81`、`3c70c98`、`0d16621`、`2aaa3f8`、`6924d33`）、4 个测试（`7bdd455`、`abc7cd2`、`f96be07`、`d762154`）、6 个文档（`d802cdb`、`e0fff22`、`04621f2`、`fc9fafe`、`3cd6c33`、`360c164`）。
  🔴 **本节两个数字（23 个提交、403 条断言）的锚点是 `360c164`**，之后落的提交**不再**更新它们：只改本文件的 docs 提交与 `VERSION` bump 本来就不计，而别的提交再进来时这两个数记的是「本节写完时的仓库状态」。追着改的后果是每改一次就要重算一次，数字本身反而变成噪声 —— 要核对就在那个提交上重跑。
- 顺带一条门禁调整（`abc7cd2` + `d3ec02e`）：MeTab 的 `onClick` 契约分成「导航」与「已登记动作」两类 —— 「安装到桌面」与「开启通知」点了都不跳页（弹系统框 / 展开步骤 / 就地订阅），原来的契约只认「必须跳到某个 SubPageKey」，会把它们判成非法入口。改成显式登记后**没有放宽「总数必须对得上」那条等式**：新加一个非导航动作，仍然要有人去改一处声明。从源码推导「哪些 onClick 合法」会变成同义反复 —— 源码把入口删了测试照样绿。
- `sw.js` 现在有**静态门禁**（`6924d33`，`install.selftest.ts` 的 G 段）：注册了 `fetch`、真的调了 `respondWith`、`respondWith` 里是 `fetch(req)`、只拦 GET、做了同源判断、两层 `try/catch`、代码里**没有任何 `caches`**、严格 ES5 六项、原有 `install` / `activate` / `push` / `notificationclick` 四个监听仍然都在。写这些断言的理由很直接：`sw.js` 的失败方式是静默的（handler 写错 → 整站白屏；handler 缺失 → 安装入口消失），而它在生产上又只能靠用户投诉发现。

## v0.43.0 — 2026-11-13

**性质：特性版。节点花名册与客户端选点第一次真正跑通；新增「检查更新」与未读标记。**

**版本次序说明**：`VERSION` 在 `fd30a83` 曾短暂提到 `v0.42.0`，那一版**从未打 tag、从未
发布**，内容全部并入本节 —— 所以本文件里**没有** `## v0.42.0`，不存在的发布不记账。
最近一个已发 tag 仍是 `v0.41.0`（`f61776f`）。本节同时包含下方 `## v0.41.0 之后（skill 侧）`
那节所述 21 条社交命令的**首个正式发布**（那一轮只改 `skills/dangerous-im/`，按当时的决定
不单独 bump）。

这一版处理的是同一类失败：**客户端在不该失败的地方失败，而且一声不响**。「该连哪台服务器」
的答案必须由一台服务器告诉客户端，而那台服务器挂了时，客户端连「选服务器」那段代码都加载
不出来；「检查更新」兜的是「服务端已经换了、前端 JS 还是三周前那一份」。几件事共用一条
硬要求：**「没有数据」必须与「数据是 0」可区分，失败必须能解释。**

### 一、服务端两个匿名接口（fd30a83、f810f40）

`GET /api/v1/federation/nodes` —— 节点花名册。身份**只**取自签名清单，不查 `node_config`
（「清单里有 n1」是全网共识，「本机记得 n1」是本机以为，混用会让已除名的节点又冒出来）；
负载是**现场并发探测**各节点的 `/federation/status`，15 秒进程内缓存 + singleflight
（`federation_nodes.go:40-45`；不缓存的话一次前端刷新就是 N 倍出站探测，我们自己就是那把
DDoS 的枪），探测超时取清单的 `probe_timeout_ms` 并夹到 100ms–10s，单条响应体上限 64KB
（对端是**别人**的机器，它返 1GB 我们不该陪着 OOM）。

三条设计红线：

1. **探测失败不省略节点。** 节点仍在列表里，`status: "unreachable"`，运行时字段一律 `null`
   —— **不是 `0`**。填 0 会被打分读成「这台最闲」，于是「连不上」正好选中最坏的那台。
   Go 侧全是指针、TS 侧全是 `number | null`，不是「有默认值」的可选字段。
2. **不做节点账本表。** ①允许「n1 写我库里 n1 那一行」要重新定义自签名验证、时间窗、重放
   与吊销，工作量是加表的 3–5 倍，错了还是安全问题；②账本 15–60 秒一写，有人顺手加个
   `fed_seq` 触发器，每次心跳都会让所有节点全量重拉 —— v0.24 踩过，日志一个字都不报。
   代价是「身份」与「负载」来自两个时刻，所以每行带 `observed_at`，取**我们拿到数据的
   时刻**而非对端 `server_time`。
3. **探测地址只允许 `http`/`https`，且不跟随重定向**（`federation_nodes.go:394-410`、
   `:146-148`）。`api_base` 来自已签名清单、可信；但「可信节点的地址」不等于「它返回的
   302 目标也可信」—— 被攻陷的节点把我重定向到内网，就是一次拿我们当跳板的 SSRF。

`retired` 由两个既有事实推导，不新增落库结构：节点号在清单 `revoked` 里，**或** `api` 为空
（`NodeEntry.Unreachable()`）。客户端只要**一个**布尔值做跳过判断 —— 让它自己拼两个条件，
早晚有一边漏判。

`GET /api/v1/version` —— `{version, build_time, min_client, fed_version}`，匿名、no-store。
`build_time` 没被 `-ldflags` 注入时取**进程启动时刻**而非 `time.Now()`（否则客户端每次都
以为「刚重新部署过」）。

新增 `DANGEROUS_MIN_CLIENT`。🔴 **它只用于提示，任何鉴权、登录、发消息路径都不许读它做
拒绝判断。** 客户端是网页，挡住等于强制升级，而网页客户端**无法自我更新** —— 用户清缓存
也救不回来（清缓存反而加载到同一份旧 JS）。这条写在 `version.go` 文件头上，别改。

`testdata/canonical_vectors.json` + `canonical_vectors_test.go`（`f810f40`）：4 条跨语言
golden 向量，Go 与 JS **读同一个文件**（`canonical` / `canonical_length` /
`canonical_sha256_hex`）。它存在的理由见第二节 —— 不是「多一层保险」。

回归测试 `TestFederationDirectoryStillRequiresSignature`（`federation_nodes_test.go:336`）
钉住另一个接口：`/api/v1/federation/directory` 是 **S2S 账号目录同步**，响应体含全部账号的
密码哈希，匿名必须 401 且响应体不含 `nodes`。花名册本来差点挂在这个路径上（一个匿名、
一个必须验签，共用一个 URL 只有「覆盖注册」和「按请求头分派两种响应体」两种结局），
是服务端工程师开工前主动报告冲突才落到 `/federation/nodes`。名字难听好过语义打架。

### 二、一个从 v0.31.0 起就死着的功能（a904527）

本节最重的一条：**「掉线自动换服务器」从 v0.31.0 之后从来没有生效过，而且现象是静默的。**

`web/src/federation.ts` 的 `canonicalManifest` **漏了 `authority=` 那一行**（Go 侧
`CanonicalString` 在 `HasAuthority()` 时输出，`manifest.go:270-272`），而 `SelfManifest`
无条件设该字段、`publishManifest` 也保证非空 —— 也就是说 v0.31.0 之后签出的每一份清单
都含这一行。前端完全不输出，连 `authority` 字段都没有。后果是一条链：

```
验签 100% 失败 → loadManifest 恒 trusted=false → Login.tsx 直接 return
→ 多节点下拉永不出现 → NodeGuard 恒走「暂时找不到可用的服务器」
```

修法只有一处，但约束很硬：

- **`CanonicalString` 一个字节都不能改。** 改了所有旧客户端都验不过（两台机器互相不认，
  现象是「同步突然全停、日志只有一句清单不可信」，而升级动作看起来完全成功）。所以前端
  **按 Go 的形状补**：位置在 `issued_by=` 之后、`policy=` 之前，且**只在 `authority.node`
  非空时输出**（`hasAuthority` = `trimSpace(node) !== ''`，不看 `pubkey`，与 Go 同判据），
  老清单照样验得过。
- 顺带给 `loadManifest` 补了 `verifyManifest`：有 authority 时**只认签发权那一把签名**，
  与 `ValidateUpgrade` 同语义。老规则「任一节点验过就采纳」意味着 n1 的管理员也能改全网
  主机列表 —— 那正是 v0.31.0 要消灭的东西。三态而不是布尔：`'unsupported'`（没有
  Ed25519）与 `'invalid'`（验了但不过）必须分开 —— 前者是「这份文件没法校验」，
  后者是「这份文件被改过」。

**一条值得记下来的经验：真签名往返测不出这个 bug。** QA 把那一行注释掉重跑时，「authority
自签 → `trusted=true` / `verify=valid`」**仍然是绿的** —— 签和验用的是同一份错串。只有跨
语言的 golden 向量（`f810f40`）能让它当场变红（13 项失败）。凡是「两端各实现一遍同一个
字节串」的地方都要有共享 golden，否则测出来的绿是假的。

顺带入册五个字节级细节（都写在 `federation.ts` 的注释里，改这里之前先读）：
`issued_at` 必须截毫秒并转 UTC；节点名与 `api` 的 `\r\n` 压成**单**空格（`oneLine` 的
顺序必须是 `\r\n` → `\r` → `\n`，反了会变成两个空格）；`roles` / `revoked` 用 `,` join、
**空数组 → 空串**（不是 `[]`，也不是省掉该行）；布尔输出小写 `true`/`false`；
整串末尾**必须有** `\n`。

### 三、首次打开/连不上时的自救（41d5430、1408e90）

核心矛盾一句话：**「该连哪台服务器」的答案必须由一台服务器告诉客户端，而那台服务器一旦挂了，
客户端连「选服务器」那段代码都加载不出来。** `index.html` / JS / CSS 就是从某个节点取的；
那个节点的 nginx 挂了，浏览器拿到的是错误页，localStorage 里的清单再完整也没机会执行。

**一、`web/index.html` 内联 ES5 救援脚本**（`#dangerous-rescue`，默认 `display:none`）。
它是普通 `<script>`（`index.html:268`，对比 `:207` 的 `type="module"` 入口），不参与 Vite
打包，所以 **`/assets/*.js` 全 502 时它还能跑** —— 最坏形态下唯一的自救点。

- 用 **`XMLHttpRequest`** 不用 `fetch`：微信 X5 里 fetch 的 polyfill 行为不一致，XHR 在
  iOS 11 上就在。
- **必须严格 ES5**：非 module 脚本里一个 ES6 语法就是**整个脚本不执行**，不是优雅降级。
  两侧独立守：前端 `rescue-inline.selftest.ts` 的语法扫描，加 Go 侧
  `TestBrowserCompatInlineScript`（`529fb70`，扫 `web/index.html` 的全部内联脚本）——
  两套判据各自独立，任何一边发现违规都会红。
  - 那条 Go 门禁自带**两道「扫了个空」守卫**：提取到的内联块合计不足 4096 字节、
    或找不到 `@dangerous:rescue:begin` 标记，都直接 `t.Fatalf`。理由是「提取器一失效，
    循环一条不跑，测试反而变绿 —— 比没有门禁更坏，因为让人以为有」。
  - 两个口径**刻意不同**：禁用 API 扫**原文（含注释）**，与 `.ts` 那套一致；ES6 语法扫
    **剥掉注释后的代码** —— 因为 `const` / `let` / `class` / `Promise` 这些词在日常中文
    注释里会正常出现（「不要用 const」），不剥注释的话第一句人话就把全队构建搞红。
- 只有**全都不应答**才显示救援层，给三条路：手填地址、导入配置文件、**粘贴目录内容**
  （微信里文件选择不可靠，粘贴是必须的）。
- React 若在 **8 秒**内挂上（盯 `#root` 子节点数，400ms 一步，`index.html:299-300`）自动
  收起，不误伤慢网。`?rescue=1` / `?rescue=0` 给验收用；5173（vite dev）不探测，否则
  开发时救援层会挡住热更新。

**二、`web/src/seed-nodes.ts`：编译期常量 2 个种子（主 + 备）。** 这是自举链**唯一不循环的
锚点** —— 要拿清单得先知道问谁，「问谁」没法远程读。注释里写死了三种会打断链的「优化」：
从 manifest 接口读（那台正是可能已挂的那台）、从 localStorage 读（新设备第一次打开是空的）、
构建期环境变量注入（换地址就得重发前端）。内联脚本里另有一份 `DANGEROUS_SEEDS` 拷贝
（`index.html` 不能 import），一致性由自测**逐字**比对守住。

**`web/src/node-origin.ts`：手填地址校验的唯一真源**（零依赖纯函数，内联脚本里有第二份实现，
用同一张向量表交叉比对）。只接受**纯 origin**（带 path / query / hash 一律拒，否则后续
`/api/v1/...` 会拼到路径后面，用户看到「登录失败」而根因在地址栏）；公网必须 `https`；
`http` 仅限 `localhost` / `127.0.0.1` / 私有网段；userinfo（`https://real.com@evil.com`）
一律拒 —— 真实主机在 `@` 后面，人眼只看得到 `@` 前面。

🔴 **验签失败绝不自动跳。** 自动跳到未验签地址 = 把钓鱼入口做成功能。未校验的候选带
「未校验」标签列出、等用户**手点**；「掉线自动换节点」那条路径连 probe 都不做。`1408e90`
补一个细节：网络里只有自己一台时不再平白展开「服务器设置」面板 —— 一个可选项都没有的
面板只会让人以为出了故障。

### 四、客户端接入花名册（e1e687e、2412da3）

一次请求拿到全网络负载；拉不到（老服务端 404 / 连不上 / 超时 / 响应形状不对）一律返回
**`null`**，自动退回逐台探 `/federation/status`。这条回退不是理论分支：**发本版时线上
实例还没升到含该接口的版本**，在客户端刷新跟上之前，实际走的就是它。

三处容易把选点搞坏的地方，都落成了类型或常量：

1. **`null` 绝不等于 `0`。** 类型写成 `number | null`，不写成可选字段；归一化
   （`numOrNull`）把任何非有限值一律变 `null`。
2. **`rankNodes` 里「无数据」的分从 `1` 改成 `NO_STATUS_SCORE = -1000`。** 原来给 1 分，
   而「很忙但活着」的节点在极端情况会算出负分 —— 自测夹具实测是 **−9.5**（n2：weight 1、
   load1 99、mem 1.0、db 900ms）。于是「连不上」排到了「很忙但活着」前面，
   首开用户被送进黑洞。
3. **`retired` 直接用后端算好的**，客户端不再自己拼「revoked || api 为空」——
   两处实现早晚分叉，分叉的表现是「有些客户端还能看到已下线的节点」。

`2412da3`：`api_base` 在 Go 侧是 `*string`，没配地址时发的是 **`null`** 而不是空串。
归一化本身已经对（null → `''`），但注释写的是「可能为空串」，会误导下一个改这里的人；
顺手补一层防御：**没地址的节点不许进候选**（否则列表里出现一条点了没反应的空白地址）。
后端本该把「api 为空」算进 `retired`，客户端再兜一层是防它漏。

### 五、「我 → 检查更新」（43327da、b82dc88）

`web/src/version.ts`：`APP_VERSION`（构建期注入）、`compareVersions`、`isVersionNewer`、
`isBelowMinClient`、`shouldAutoCheck`、`fetchVersionInfo`。

- **两处判据刻意不同，别顺手合并。**「当前版本是否低于 `min_client`」用 `compareVersions`
  **按段数值比**（`v0.9.0` 与 `v0.10.0` 按字符串比会得出反的结论；`v0.43` 与 `v0.43.0`
  视为相等）；而「有没有新版本」用 `isVersionNewer`，判的是**整串不相等** ——
  两边都是本项目的 `vX.Y.Z` 整串，任何不一致都值得让用户刷新一次：宁可多提示一次，
  也不要在「服务端版本号写法变了一下」时什么都不说。
- 自动检查 **1 小时**节流（localStorage `dangerous.version.last_check_at`）；启动时查一次、
  每次回到前台（`visibilitychange`）再查；刚点过「立即更新」并重载后 **5 分钟**内强制
  再核（标记存 sessionStorage，5 分钟即失效，免得陷入刷新循环）。
- 🔴 **不复用 `api()`。** 那条路径失败会累加「连续不可达」计数，连挂 3 次会把用户送去
  换节点 —— 一次后台版本检查不该有这种权力。超时用 `AbortController` + `setTimeout`
  自己实现。
- `web/src/pages/sub/UpdatePage.tsx`：当前版本 / 服务器版本 / 检查状态 / 重新检查 /
  立即更新。「立即更新」= 逐个 registration `.update()`（每个最多等 3 秒，超时也继续往下
  走，不把用户钉在这页）+ 重载；**刻意不清 `caches`** —— `web/public/sw.js` 没有 fetch
  缓存层，清缓存只让下次冷启动更慢。重载后仍不一致，才给出微信 / iOS Safari / 桌面各自
  **具体**的手动刷新步骤，而不是只说「更新失败」。
- `MeTab` 第三组菜单加「检查更新」，右侧平时显示 `APP_VERSION`、版本不一致时换小红字
  「有新版本」。**不弹窗、不拦操作** —— 版本号只是提示。

`b82dc88` 是顺手修的门禁：`browser_compat_test.go` 是**纯文本扫描、不跳过注释**
（`strings.Contains`，`:55`），注释里写了被禁 API 的**调用形式**（带左括号）就会命中；
实现本来没调用它，只是把注释里的括号去掉。顺带一条团队经验：**`go test` 默认命中缓存**，
而 `profile_qa_test.go` 这类「读 `web/` 源码做静态契约断言」的测试，缓存键只看 `.go` 文件
哈希 —— 改了前端不会让缓存失效。门禁类验证必须带 `-count=1`，否则看到 `ok ... (cached)`
会以为真跑了。

### 六、未读标记（43327da）

`web/src/badge.ts` 的 `applyUnreadBadge(count)` 同时更新三处系统级可见位置，三支各自
`try/catch` 互不牵连（这个模块是纯增强，绝不能反过来弄坏界面）：

- **`document.title` 前缀**：`0 → 危险`、`3 → (3) 危险`、`120 → (99+) 危险`。
  归零时恢复成 `危险` **本身**，不是 `(0) 危险`。
- **favicon 红点**：canvas 画红点 → `toDataURL` 直接写 `link.href`。**不能指向静态文件**
  （如 `/icons/unread.png`）：nginx 对 `/icons/` 缓 1 天，换文件名会命中旧缓存，而 data URL
  本身就是一个新 href，天然绕过。归零时 `setAttribute` 写回**启动时备份的原文**，
  不是硬编码路径（那样 `index.html` 一换图标名就 404）。
- **`navigator.setAppBadge`**：先 `typeof === 'function'` 再调用 —— 直接调在没这个 API 的
  浏览器上是 TypeError。归零走 `clearAppBadge`。
- 入参不变则直接 `return`（`lastCount` / `lastBaseTitle` / `lastDotColor`），避免每次渲染
  重画 favicon。全仓库驱动点**只有** `MainLayout.tsx:365-367` 一处
  `useEffect([rt.unreadTotal])`。

### 七、能力边界（不许当产品承诺写进任何对外文案）

- **微信 X5 顶栏是原生导航栏**，`document.title` 前缀**很可能不可见** —— 工程侧的答复是
  「不确定」，未做真机确认。`badge.ts` 文件头那句「标题是唯一还能被用户看到的页面级文字」
  是**假设**不是结论；保留它的理由是它在桌面与安卓浏览器标签页里一定生效，且成本为零。
- **iOS 主屏图标的数字角标做不到**（没有 `setAppBadge`），只有系统红点。
- **关掉页面就收不到消息。** 服务端有 Web Push（`server/internal/push`，VAPID）、前端也有
  订阅代码（`web/src/push.ts`），但**微信 X5 与 iOS 普通标签页里没有 `PushManager`**
  —— 「从微信点开」这条最常用的路径上，页面一关就是静默。这不是本版引入的缺陷，
  是网页客户端的天花板。
- **没有「一键导出配置文件」入口。** 导出是管理员 / 命令行侧自己 `curl` 花名册接口再分发
  的事，客户端只有「导入」。
- **救援页不做验签**（走到那里的前提就是连可信清单都拉不到），所以导入的目录一律标
  「未校验」、必须人工点选。

### 八、工程数据与门禁修复

- **零新依赖**：`web/package.json` 只动了 `scripts`（新增 `test:fed` 并接进 `build`，
  `dependencies` / `devDependencies` 一个字符没改）；`server/go.mod`、`server/go.sum`
  零改动。
- **无新数据库迁移、无新表**（花名册不落库，理由见第一节第 2 条）。
- 提交区间 `fd30a83~1..HEAD`：**16 个**代码与文档提交 —— 8 个功能提交、4 个门禁/测试修复
  （`b82dc88`、`db28605`、`529fb70`、`e1643c5`）、`5ba0dd7` 的 `VERSION`、3 份文档
  （`b941477` 增量 PRD、`2e38274` 验收报告、`3c25f07` 验收报告更正）。只改本文件的 docs
  提交不计入这个账 —— 否则本节每更正一次，这个数字就跟着变一次。
- 前端自测三组共 **186 条**断言：`federation-canonical` 37（含 4 条 golden 逐字节 +
  字节数 + sha256）、`federation-roster` 40、`rescue-inline` 109；`npm run build`
  （`test:av && test:fed && tsc --noEmit && vite build`）全绿。
- 验收：`docs/QA-nodes-v1.0.md`（连同 `3c25f07` 的更正版）。F1（节点目录）、F2（客户端
  选点）、F4（未读标记）**PASS**；F3（更新提醒）功能 **PASS**。阻断级**产品**缺陷 0；
  唯一阻断项 K9-0 是门禁红的，已于 `db28605` 修好，见下条。
- ✅ **K9-0（验收报告里唯一的阻断项）已修复 —— `db28605`**。留着这条而不是删掉，因为它的
  **修法比它报的现象更值得记**：
  - 现象：`go test ./... -count=1` 在 `internal/httpapi` 红，
    `TestQAMeTabHasNoDeadButtonsAndLayoutContract` 报「MeTab 出现未定义的 SubPageKey
    `"update"`」。**产品侧是对的**（`SubPage.tsx` 声明了该键、`MainLayout.tsx` 有对应
    `case`、`tsc --noEmit` 全绿），过期的是测试里的**第二份硬编码白名单**。
  - 验收报告当时给的修法是「两处各加一个 `"update"`」。**实际改法不是补两个字符串，
    而是拆掉漂移源**：反向检查改为从 `web/src/pages/SubPage.tsx` 的 `SubPageKey` union
    用正则抠出声明全集（当前 28 个键），MeTab 的每个 `onClick` 目标只要在这个全集里就算
    合法 —— 以后加二级页，不用再有人记得回来改测试。
  - 正向那 6 个键**故意保留硬编码**：那是「『我』页必须有这些入口」的产品要求。从源码推导
    会变成同义反复 —— 源码把入口删了，测试照样通过，等于没有断言。
  - 新增**双向对齐**：每个声明的键必须有 `renderSub` 的 `case`（否则是死入口，点了白屏），
    每个 `case` 必须是已声明的键（否则是拼错的键）。只截 `renderSub` 那一段 ——
    `TabIcon` / `NavItem` 里也有 `case`，全文件扫描会把 tab 分支算进来，缺口就看不出来了。
    当前 **28 对 28**。
  - 修的时候踩的坑与第五节那条同一个：这个包的测试**读 `web/` 源码做静态契约断言**，而
    `go test` 的缓存键只对 `.go` 文件哈希敏感 —— 改过前端后 `go test ./...` 会给一个假的
    `ok (cached)`。必须 `-count=1`。验收报告第一版就是这么误判成「全绿」的，后来自己也
    发了更正（`3c25f07`）。
  - 「已修复」不等于「以后不会再红」：这条契约现在的锚点是两个字符串字面量
    （`export type SubPageKey =`、`function renderSub(`）。改名或挪走会让它 `t.Fatalf` ——
    那是**故意的**，锚点丢了必须有人来看一眼，不能静默跳过。

## v0.41.0 之后（skill 侧，未 bump VERSION）

**性质：能力扩展。纯 `skills/dangerous-im/` 内的改动，服务端零改动、零新依赖。**

**`VERSION` 仍是 v0.41.0** —— 按主理人 Q5 的决定，本轮不 bump，随下一版统一发。
所以这一节没有版本号，只有日期窗口。

用户的原话是「我说在危险中发公众号就知道发到哪里」。这句话落到工程上有三层：
命令面够不够（能不能发）、路由会不会发错地方（会不会发到微信公众号去）、以及
**发出去之后收不回来的那部分怎么防**。三层分别对应下面的一、二、三节。

### 一、CLI 新增 21 条命令（886cfd5、f248005）

`skills/dangerous-im/scripts/dangerous.mjs` 848 → 1845 行，零新依赖（Node 22 内置
`fetch` / `FormData` / `Blob`）：

- **朋友圈 6 条**：`moment-post`（九宫格多图 / 纯文字 / `--private`）、`moments`、
  `moment-like`、`moment-comment`、`moment-delete`、`moment-comment-delete`；
- **公众号 11 条**：`article-post` / `articles` / `article-view` / `article-edit` /
  `article-delete` / `article-like` / `article-comments` / `article-comment` /
  `article-comment-delete` / `article-takedown` / `article-restore`；
- **资料与图片 4 条**：`profile-set`、`avatar-set`、`image-upload`、`image-save`。

刻意**不做** `moment-comments`：朋友圈评论没有独立的 GET 接口，评论是嵌在
`MomentView.comments` 里随 `moments` 一起下发的（`view/types.go:290-303`）。做出来
就是个假接口——agent 会对着它反复试，然后坚信「评论接口坏了」。

`SKILL.md` 249 → 749 行（新增 §十一～十四，改写 §二 / §四 / §八 / §十）；
新增 `scripts/e2e-social.mjs`（972 行，零依赖假服务器 + 31 条断言，不需要账号、
不需要 ssh、不需要联网，`node scripts/e2e-social.mjs` 即输出 PASS 31 / FAIL 0）。

`parseArgs` 的改造是「零风险版」：新增 `multi` 映射（key → 按出现顺序的全部值）**并行
返回**，`flags` 的旧语义「最后出现者胜」一字未改，分派处多传一个参数而既有命令仍声明
`(flags, pos)`。20 条既有命令的行为逐字不变——这是能同时支持「九宫格多图」和「不回归」
的唯一写法。

### 二、`description` 里那句消歧是功能的一部分，删了功能就废

这台机器上同时装了 `yanxu-publisher`（发的是**微信公众号平台**）。两个 skill 的触发词
「公众号」完全重叠，后果却完全相反：一个发到用户自己的危险服务器（只有好友看得见），
另一个发到微信平台（对外可见、要过微信审核）。

所以 `description` 里写死了一段：

> 这里说的「公众号」= **危险服务器内置的公众号（Articles）模块**……它**不是微信公众
> 平台**：没有微信粉丝、不能群发到微信、没有模板消息、没有草稿箱同步。如果用户说的是
> 「微信公众号／公众号平台／群发图文／粉丝／素材库／同步到微信」，那是另一个 skill
> （yanxu-publisher），**不要用本 skill**。

**这可能是本轮性价比最高的一段文字**：它防的不是命令写错，是内容发到错误的平台上去。
后续任何人精简 description 时，这一段不能删、也不能弱化成「注意区分」。

### 三、四条设计取舍（每条都对着一种「回不去」的事故形态）

1. **文章默认存草稿，`--publish` 才发布。** 发布不可撤：会推给所有节点、通知全站在线
   用户；草稿可改可删。默认值必须落在「错了还能改」的那一侧。
2. **朋友圈默认 `friends`（好友可见），`--private` 显式降级。** 与 App 行为一致；想只给
   自己看是一个显式动作，不需要背一个不常见的默认值。
3. **AI 不替用户创作正文。** `article-post` / `moment-post` 缺正文直接 `die()` 并提示
   `--body-file` / `--body-stdin` / 位置参数，**代码里没有任何「帮你写一段」的分支**。
   幻觉发出去收不回来——这是唯一一条宁可少做功能的取舍。
4. **四类写操作 `retries:0`：发帖、发文章、点赞、评论**（外加下架/恢复）。
   这几个接口**没有幂等键**，自动重试等于真的多发一条动态 / 多一篇文章、把赞点回去、
   把话说两遍。对照组：`POST /messages` 之所以能安全重试，是因为它带 `client_msg_id`
   幂等键——**别把那条默认值照抄过来**。multipart 上传给 1 次（服务端按 SHA256 去重，
   重试安全，但 10MB×5 太贵）。

顺带两条用户一定会撞上、且光看命令名猜不到的事实，已写进 `help` 与 SKILL：
**朋友圈图与文章图是两套桶**（`m:<author_id>` / `a:<author_id>`，混用一律 403
`blob_not_owned`）；**`blob_ids` 顺序固定「先 `--blob` 后 `--image`」**（`--image`
得先上传才拿得到 id，天然排在后面，别指望靠书写顺序拼九宫格）。

### 四、`image-save` 的路径护栏从「字符串前缀」改成 realpath（74ae876）

Q4 定的是「输出路径必须落在当前工作目录内」。第一版用字符串前缀比对，在 macOS 上直接
翻车：`process.cwd()` 返回的是**已解析**的真实路径（`cd /tmp/rp/link` 得到的是
`/private/tmp/rp/real`），而用户给的绝对路径是别名写法 → 明明在 cwd 内却被拒，报错还
写着「输出路径必须在当前工作目录内」——**错误信息在撒谎，比报错本身更误导**。

同一处比对还有反向的洞：cwd 内指向外面的符号链接（`real/esc -> /etc`）能骗过字符串
前缀。实测旧代码 `exit=0`，并且真的写到了 cwd 之外。

现在两边都 `realpath` 归一化后比前缀（目标文件可能还不存在，所以取「最深的已存在祖先」
realpath 后再拼回剩余段），前缀比对保留 `cwdReal + path.sep`（否则 `/a/bc` 会被误判成
在 `/a/b` 里）；写盘与输出仍用原路径，不把符号链接解开。两个方向一起修好：合法的别名
路径放行，越界的符号链接拒绝。

⚠️ **`SKILL.md:742-743` 目前写的是「只接受相对当前工作目录的路径，传绝对路径会被直接
拒绝」，与本版行为已不一致**（绝对路径只要 realpath 后仍在 cwd 内就放行）。那一句需要
同步修订，本轮按边界约定未动 SKILL.md。

### 五、886cfd5 是一次混提交（不追溯修改历史）

`886cfd5` 的 message 只讲了 `SKILL.md` 里一句关于 `image-save` 的提示，但 diff 里还带着
`dangerous.mjs` +1009 行——21 条命令的实现。

成因**不是**「谁用了 `git add -A`」，而是：**两个人共用一个工作区时，暂存区（index）是
全局状态**。一位工程师先 `git add skills/dangerous-im/scripts/dangerous.mjs`，另一位随后
`git commit` 就把暂存区里的东西一起提交了。「我只 add 了我的文件，所以只会提交我的
文件」这句话，只在**不共享 index** 的前提下成立。多人并行改同一工作区时，`git add` 与
`git commit` 之间不能有别人插进来——要么串行，要么各自用独立的 worktree。

处置：**不补空 commit、不改历史、不 rebase**（项目铁律：不许重整 Git 历史）。
已核对 `git show 886cfd5:skills/dangerous-im/scripts/dangerous.mjs` 与工作树逐字节一致，
**内容无损**；代码归属与设计说明以本节记录为准。

## v0.41.0 — 2026-11-12

**性质：特性版。通话从「能接通」走到「能听见、能看见」；输入栏按微信重排。**

v0.40.1 发出去之后，用户问的原话是「语音视频加进去了吗，为什么界面没有这个
选项」——选项是有的，但真点下去只有一句「能接通但没声音」。原因是
`CallProvider` 里 `acquireMedia` / `releaseMedia` 一直是空桩：`PeerSession`
建了、SDP 换了、`call_sessions` 表也落了行，**但从来没有往 PC 上挂过一条轨道**。
状态机是完整的，媒体层是空的。所以那一版所有「接通了」的绿都是真的，所有
「有声音」的期待都是假的。

### 一、媒体层接通（feat(av) 728ef7c）

38 处调用点从桩换成 `webrtc.ts` / `media.ts` 的真实现，并顺手补掉三处会让
「接通了但没声音」静默复发的结构性问题：

**1. 早到的 ICE 比早到的 offer 更致命。**

主叫发完 offer 立刻 gather，被叫还在振铃时几十条候选就到了，那一刻 `peerRef`
是 `null`。老代码直接丢——丢掉的后果不是「完全连不上」，而是「只剩最后几条
候选」，于是**同网段靠 host 候选能通**、跨网段必然失败。「同网段测不出来」
是最容易骗过验收的形态。现在 ICE 与 offer 一样进缓冲，接听时按序重放。

**2. 被叫 offer 时序有两条路径。**

`call.offer` 可能在 `ringing` 期就到（用户还没点接听）。此前只有
「先接听、后收 offer」一条路被照顾到。抽成纯函数：

```ts
calleePlan(phase, hasPendingOffer): 'not_accepted' | 'wait_offer' | 'answer_now'
```

**3. `acquireMic` / `acquireCamera` 在流到手时把 `session.released` 翻回 `false`。**

授权框开着十几秒、这期间用户挂断 → `released` 已是 `true` → 流到手后又被翻
回去 → 这路流再没人 `stop` → **「没人通话，摄像头指示灯长亮」**。改成到手时
再判一次 `released`，直接 `stopStream` 并抛错，**绝不翻标记**。改在库里而不是
调用点：任何未来调用方忘了复查，都不会静默复活。

另有两处之前只在文档里写过的保证，这一版落成代码：

- `stillWantsMedia(role)` + `dropMedia(session, why)`：麦克风拿不到时**一个
  信令都不发**，对方一秒都不响。幽灵呼叫是结构性保证，不是补偿逻辑。
- **中继事实必须先 `stats()` 再释放媒体。** 顺序反了 → PC 已关 →
  `getStats()` 拒绝 → `relay_used` 恒 `false`，而界面看起来只是「没走中继」。
  成本可见性失效时，它的失败形状和「真的没走中继」一模一样。

`callEffects` 补两处定时器：`connected → armTimer(15000,'ice_timeout')`、
`active → armTimer(15000,'media_watchdog')`；`timer/ice-timeout` 那格补上
`ice_failed` 上行——此前它是**唯一没有生产者的上行动作**。

`CallOverlay` 接 `attachRemote` / `attachLocal`。视频用 `playsInline`（iOS
Safari 缺了会强制全屏接管）+ `object-fit: contain`（`cover` 会切掉对方半张
脸）。语音态另挂一条 `<audio>`，**故意不给类名、不加 `display:none`**——
部分 Safari 对 `display:none` 的 media 元素不出声。

### 二、输入栏按微信重排（feat(ui) 1147696）

用户贴了三张微信截图，要求「做的一模一样」。

```
[语音/键盘切换]  [输入框 ←→ 按住 说话]  [表情]  [发送 ／ +]
```

聊天页导航栏上的通话入口删掉（`CallEntry` 组件 + `.call-entry*` 三条 CSS），
搬进「+」面板。

**发送与「+」是互相替换、不是并存**——有文字时右端出绿色「发送」、吃掉「+」，
清空后「+」回来。依据是微信 8.0.43「使用独立的发送按钮」的官方说明。

新增 `HoldToTalk.tsx`（415 行）：

| 姿态 | 文案 | 说明 |
|---|---|---|
| idle | 按住 说话 | |
| rec | 松手 发送 · 0:03 | |
| cancel | 松开 取消（红） | 上滑 60px 进入 |

- `pointerdown` 里**直接**调 `getUserMedia` —— 必须挂在用户手势的同步栈上，
  晚一步 Safari 就不认。
- `touch-action: none`；双事件族：iOS 11/12 既没有 `PointerEvent` 也没有
  `touch-action`，退回 `touch`，`touchmove` 挂 `window` 且 `passive:false`。
- `VoiceCancelReason` 扩成 `'gesture' | 'background' | 'error' | 'short'`，
  **1 秒门槛**防误触发出 0.1 秒杂音；`releaseIntent` 兜住「按下立刻松手」。
- `data-phase="idle|rec|cancel"` 给 QA 断言。

新增 `PlusPanel.tsx`（191 行）：4 列网格，**只放真有的四格**——相册 / 拍摄 /
语音通话 / 视频通话。红包、转账、位置这些一律不做假按钮。

样式补上此前**一条规则都没有**的 `.call-video` / `.call-preview`（远端全屏、
本地小窗右下 30%/108px + `scaleX(-1)` 镜像）。另修两处只有真跑才看得见的：

- `.call-stage-hint` 缺 `position:relative; z-index:1` → 远端有 audio 轨但还
  没 video 轨时，黑底 `<video>` 会盖住提示文案，表现为**「视频通话接通那一
  刻屏幕上什么都没有」**。
- `.call-preview` 缺 `max-height: calc(100% - 24px)` → 桌面 1024+ 的 stage
  只有 90px 高，固定 144px 会被刚加的 `overflow:hidden` 裁掉。

375px 宽度账是拿真实 `styles.css` 做独立探针页、`getBoundingClientRect()`
**实测**的：文本态空输入框 211px、有文字 189px、语音态 211px。

### 三、测试

`test:av` 404 条断言全通过（pipeline 79 / callMachine 144 / ice 31 /
voice 22 / logic-qa 128）+ 覆盖闸 13 项自检 13/13。
自测新增第 17 节 19 条；改了两条既有：`16.4` 期望加 `armTimer`、`16.15`
从「kind 序列为空」收窄成「没有信令」（更强）。

`tsc --noEmit` exit 0，`npm run build` 通过，产物里
`按住 / 松手 / 松开 / 语音通话 / 视频通话 / call-video / call-preview /
plus-panel / chat-hold-btn` 全部命中。

### 四、这一版仍然只有真机能证的事

- `getUserMedia` 真弹权限框、用户真点允许
- SDP 真协商、ICE 真打通（尤其跨网段走 TURN）
- 声音真的从对方手机里出来
- `<audio>` 自动播放策略（远端元素没 `muted`，能否不经二次点击就播）
  —— **最不放心的一条**
- 中继字节真的不是恒 0
- 挂断后麦克风/摄像头指示灯真的灭了
- 「按一下立刻松手 → 指示灯不常亮」（对应上面 `acquireMic` 那条）

### 五、已知遗留

- `VoiceRecorderBar.tsx` 现在**没有任何入口**（右端麦克风按钮已被切换键取代，
  `setRecording(true)` 的调用点已删）→ 休眠代码。按「那条路径保留」原样留着。
- 自测覆盖闸里 `player.ts` / `recorder.ts` 仍是已知缺口（446 行，仅被 `.tsx`
  引用，逻辑没有一行被验证过），`finding` 记录在案。

## v0.40.1 — 2026-11-12

**性质：补丁版。只改部署自检脚本，不动业务代码。** 按铁律第 4 条「测试脚本
也是发布物，断言过期就发 patch 版」。

### 修了什么

`deploy/check-live.sh` 的首页探测把 nginx 端口写死成 `8080`。

这是树莓派的形态（cpolar 隧道 `addr: 8080`），搬到阿里云就不成立 —— n1 的
nginx 监听 80/443，8080 上什么都没有。第一次往阿里云发 v0.40.0 时它报了：

```
🔴 首页 HTTP 000000 —— nginx 的 root 没有文件，用户看到的是 404
```

而站点是好的。**这就是「验收脚本自己错时，红的现象与真故障同形」** —— 而且它
冤枉的方式最难分辨：它报的病因（nginx root 没文件）确实是真的会导致 404 的那个
病，所以第一次看到会先怀疑站点，把「是脚本错还是站点错」重新验一遍。

改法：nginx 端口改成第 3 个参数（默认 8080，保住树莓派行为），不通再依次试
80 / 443，**并打印实际应答的端口**：

```
✓ 首页 200（端口 80；注意：预期端口 8080 未应答）
```

静默换端口会让「nginx 没监听预期端口」变得看不见 —— 兜底不等于把差异抹平。

### 判据

脚本断言里凡是出现**具体端口 / 具体主机名 / 具体路径**，问一句「换一台机器还
成立吗」。这个项目已有两套部署形态（Pi 8080、阿里云 80/443），写死的那一份
迟早会在另一套上假红。

## v0.40.0 — 2026-11-12

**性质：功能首发。语音消息与 1v1 通话第一次出现在界面上。这是自 v0.38.7 起
积压的 97 个提交的第一次发布 —— 中间那些全是 AV 功能的家底（PRD / ARCH / 迁移
0037 / 服务端信令 / 前端库层），此前一行都没上线过。**

> ⚠️ **这一版通话「能接通但没有声音」。** 读到这里请先看「明确没做」一节，
> 别把它当 bug 报。

### 用户第一次能做的事

- **发语音消息**：聊天输入框那排多了一个麦克风图标。按住录、松手发，60 秒到点
  自动停**并且自动发出去**（不是弹窗让用户决定 —— PRD 硬性要求）。
- **打 1v1 语音 / 视频电话**：私聊页导航栏右侧两个图标（语音、视频）。
  点击 → 对方振铃 → 接听 / 拒接 / 挂断 / 取消，双方状态同步。
- 群聊**没有**通话入口：`invite` 是 1v1 语义，拿 room_id 当 peer_id 会发起一通
  打不通的电话。

### 明确没做（不是漏，是分笔边界）

1. **接通后没有声音。** `webrtc.ts`（对端连接、SDP/ICE 交换）与 `media.ts`
   （真实麦克风/摄像头采集）**没有接线**，`CallProvider` 里的
   `acquireMediaStub` / `releaseMediaStub` 是桩，留了 `TODO(接媒体)`。
   分笔的理由：信令和媒体混在一笔里，坏了分不清是哪一半。
2. **由此连带一条保证暂时不成立**：PRD 的「幽灵呼叫 = 0」原本靠「麦克风拿不到
   就不发 invite」结构性保证，而在媒体是桩的版本里，麦克风没到手也会发 invite。
   代码注释与 `callEffects.ts` 里都写死了这一点，接媒体时必须一起换掉。
3. `active` 相到位不了（`local/media-connected` 没有生产者）。界面行为无差异。
4. `wechat_blocked` 分支在微信里会显示一条走不通的指路（见 ARCH §8 J 节）。

### 通话的服务端与中继

- 服务端 `avcall`：信令状态机、TURN 短期凭证、`call_sessions` 落库、聚合。
- 迁移 **0037_av.sql**：`messages.kind` 放行 `voice`、`messages.duration_ms`
  明文列、`call_sessions` 等新表。**只加表和放宽 CHECK，不改既有行的语义。**
- n1（阿里云）装上 coturn，`use-auth-secret` 模式，凭证由服务端现算（TTL 3600s）。
  公网 3478 UDP/TCP 验证通过，带凭证 Allocate 成功、无凭证返回 401。

### 顺带修的两处

- 语音入口多占 48px 后，375px 屏上发送键被挤出屏幕 → 输入框补 `min-width: 0`。
- 私聊标题补 `.sub-title--trunc`：`.sub-title` 是绝对定位居中的，宽度不受右槽
  兄弟节点约束，加了两个按钮之后长昵称会压到按钮下面。

### 测试

`npm run test:av` **385 条**（pipeline 79 / callMachine 125 / ice 31 / voice 22 /
logic-qa 128），外加新接入的覆盖闸 13 项检查。`tsc --noEmit` 干净。

覆盖闸这一笔修了一个自相矛盾：`mentions()` 只剥注释不剥字符串字面量，于是
`finding('G1 player.ts / recorder.ts 零覆盖…')` 里那个文件名被当成装配证据，
两个从没被断言过的文件被算成「已装配」。现在「已装配」与「已知缺口」是两个
分开的记号 —— 写成一样就是「绿着没测」。

### 已知缺口（记录在案，本版不修）

- `player.ts`（196 行）与 `recorder.ts`（250 行）零断言，只被 `.tsx` 引用。
- `tsconfig.json` 的 `include` 没有 `scripts/`，`test:av` 又是
  `--experimental-strip-types` —— 自测脚本本身处在既无运行时检查也无编译期检查的
  空白里。
- 第二笔 release 之外的联邦遗留（群邀请单点投递、好友备注不同步等）见
  `docs/ARCH-AV-v1.0.md` 与工作区笔记。

## v0.38.7 — 2026-11-11

**性质：只动前端产物。补丁版，修 v0.38.6 里我自己引入的一个布局缺陷。**

### 修了什么

底部「+ 章节」胶囊被撑满整行。

v0.38.6 里为了让它按内容收缩、居中显示，写的是 `display: flex; width: auto;
margin: 10px auto 0`。**这是个错的前提**：块级 flex 容器的 `width: auto` 等于
「撑满父容器」，不是「收缩到内容」，所以 `margin: auto` 没有可分配的空间，
胶囊变成一条通栏大圆条。

改法：外面套一层 `.blk-add-row` 只负责居中（`text-align: center`），按钮自己
用 `inline-flex` —— 行内级盒子才会按内容收缩。

教训记一笔：**「`width: auto` 会收缩」只对行内级 / flex item 成立，对块级盒子
是反的。** 这类判断静态看不出来，得真渲染才知道。

## v0.38.6 — 2026-11-11

**性质：只动前端。两台只需换 `web/dist` 并重启，二进制可不动；但为了版本号一致仍换了
二进制。数据库无迁移，仍停在 `0036`。**

这一版只做一件事：把公众号编辑器长成设计稿的样子。功能一个字没改 ——
块模型、Markdown 存取、图片上传、保存/发布链路全部原样。

### 为什么改

v0.38.5 把编辑器重写成块式所见即所得，但那次的参考图在上下文里丢了，实现出来是
「单色版」：只有导语和章节的标签是绿的，其余全灰。图找回来之后才看清，设计稿是
**按块类型分色**的。

### 改了什么

1. **块标签按类型上色**：导语紫、章节琥珀、列表绿、引用淡紫、代码浅绿、
   图片青绿、表格橙。
2. **工具条 8 个插入按钮的图标同色系**；按钮文字仍是灰的（设计稿如此）。
3. **列表序号**改成绿色并带句点 `01.`（原来是无色 `01`）。
4. **列表卡的「+ 添加列表项」**从通栏虚线框改成无框绿色文字，与序号左边缘对齐。
   表格卡的「+ 行 / + 列」共用同一个基类，**没有**被牵连。
5. **标题行**改成「标题」小标签 + 独立圆角输入框，计数落在**框内**右端。
   原来计数在框外靠 `flex-end` 对齐，看着像飘在输入框边上。
6. **底部「+ 章节」**从通栏虚线框改成居中胶囊，仍保 44px 触屏高度。

### 配色为什么不能直接抄设计稿

设计稿只给了深色主题那套原色，饱和度都很高。直接搬到浅色主题会瞎：

| 色 | 浅色卡片 #fff 上 | 深色卡片 #191919 上 |
|---|---|---|
| `#a490f4` 紫 | **2.67:1** | 6.59:1 |
| `#95ebb1` 浅绿 | **1.42:1** | 12.39:1 |

11px 小字要 4.5:1 才够 AA。所以新增 `--blk-accent-*` 一组**主题感知令牌**：
深色一档原样用设计稿取色（实测 5.89–12.39:1 全过），浅色一档另配深色版
（实测 5.43–6.70:1 全过）。这跟 v0.38.5 里 `--blk-sep-fg` 踩的是同一个坑 ——
**别把深色主题的颜色写死到浅色主题里**。

### 特意没改的

- **标题上限保持 100**。设计稿右上角写的是 `7/30`，但服务端 `maxArticleTitleRunes`
  就是 100，降到 30 会让已有的长标题改不了、存不回去 —— 那是功能变更。
- **无序列表仍是圆点 `·` 而不是 `01.`**。编辑器和发布后的渲染必须说同一件事，
  否则会出现「编辑器显示编号、发出来是圆点」。有序列表才是 `01.`。
- **表格对齐仍是「只存不渲染」**。`markdown.tsx` 解析表格时从不读分隔行，所以
  `|---:|` 存得住但显示不出右对齐；那是渲染器缺功能，不是这次的事。

## v0.38.5 — 2026-11-11

**性质：前后端都改。两台换二进制 + 换 `web/dist` 并重启。数据库无迁移，仍停在 `0036`。**
**来源：一次纯只读的全量代码审计（联邦 / 认证 / 加密存储 / 前端 / 部署五路并查、
逐条交叉复验），以及随后按用户要求的「分批整改」。改之前一行代码没动。**

这一版有一个必须先说的前提：**用户给整改划了硬边界——软件功能不能变。**
所以下面所有改动都只在「同一条功能路径上把错的做对」，没有一处新增或删除用户可见的能力。
凡是会改变产品行为的建议（比如「限制发文章权限」「强制首登改密」），
一律只列为待决问题交回去，不在本版实施。

### 一、公众号编辑器改成块式所见即所得

原来的编辑器是一半源码一半预览：要看见排版效果，眼睛得在左右两栏之间来回跳；
手机上连两栏都没有，只能看源码猜。这次改成**块式编辑**——
每个段落、标题、列表、引用、代码、图片、表格都是一个可点的「块」，
点击就地变成输入框，边写边显示成最终排版，不再需要预览栏。

正文存储格式**没变，仍然是 Markdown**。这不是偷懒：已发布的文章全是 Markdown，
换存储等于给所有存量文章做一次有损迁移；而且源码模式必须留着，
总有人需要贴一段特殊语法、或者核对原文到底写了什么。

技术上有两条不能碰的红线决定了实现方式：

1. **不能用 `contentEditable`**。下限是 iOS 11 / 微信 X5，那套内核上
   `contentEditable` 的光标、输入法组词、粘贴行为全都是坑，出了 bug 还极难复现。
   所以是「渲染层用现成的 `Markdown` 组件 + 编辑层用 `<textarea>`」的双层结构，
   靠 `key` 切换，不靠富文本引擎。
2. **round-trip 不许丢内容**。`parseBlocks` ⇄ `serializeBlocks` 之间，
   凡是认不出的语法（HTML 片段、缩进代码块、外部图片）一律降级成 `para` 块
   并**原样保留文本**，宁可让它显示成一段普通文字，也不能解析失败就吃掉。
   这条有自测钉着：4 个整篇样本 + 16 条定点断言 + 4 条表格对齐断言。

表格这里踩过一个坑，值得记下来：Markdown 表格的**对齐信息只存在于分隔行**
（`|:---|---:|` 里的冒号和横线）。第一版 `parseBlocks` 跳过分隔行、
`serialize` 时硬吐 `| --- |`，结果是「一篇带右对齐的表格，打开看一眼再保存，
对齐就没了」。对存量文章这是可见的排版变形。现在 `Block.sep` 把分隔行**整行原文**
存下来，只在列数对不上（用户增删了列）时才回退成默认左对齐。

另外三处是自测时顺手抓的：`<textarea>` 的高度必须**跟着宽度重算**，
否则竖屏写完转横屏、折行变少，`.blk-input` 是 `overflow:hidden`，
多出来的行会被直接裁掉、字看不见（所以除了 value 变化，还挂了
`resize` / `orientationchange`）；再加 `max-height: 60vh`，
不然一块写两千字就能把卡片拉到两千字高、⋮ 菜单被顶出屏幕外。

### 二、第一批：7 条 P0（安全与同步）

1. **Markdown 链接协议白名单**。`markdown.tsx` 两处 `href` 直接吃原文，
   `javascript:` 在带 `target="_blank"` 的现代浏览器里不执行（新上下文不继承），
   但下限是老内核，不能赌；`data:` 和 `//evil.com` 的钓鱼则照旧有效。
   新增 `safe-href.ts`，只放行 `http`/`https`/`mailto` 和无 scheme 的相对路径，
   被拒时退化成纯文本 `<span>`——**不丢内容，只是不可点击**。
   注意这里只动 `href`：`src` 那边是**故意**把外部图片降级成链接的（不让读者 IP 外泄），
   那个设计不能碰。
2. **暂时性 403 被判成永久死信**。好友 / 群成员关系还没同步完时，
   发送端拿到 `not_friend` 403 就判永久失败，那条消息从此不进重试队列。
   改成 503 + `directory_pending`（文案写明「稍后重试」），
   发送端把「403 且 body 含 `directory_pending`」也视为可重试——这一条是为**老节点**留的，
   它们只会吐 403。同时在 outbox 里给这类错误补了 20 次上限，
   防止一个永远好不了的对端把队列堵死；超限仍判死，`last_error` 保留。
3. **摘要判据**。这一条差点被做成事故：`formatDirectoryDigest` 返回的 `rows:maxSeq`
   是**跨版本、跨机器比较的契约**，换个分隔符就会让所有老节点的已存指纹永远对不上，
   然后全网无限全量对账。所以**格式一个字没改，只改消费端判据**：
   `n.count < b.count || (n.count == b.count && n.maxSeq > b.maxSeq)`。
   后半段不能少——「同一轮里删一条又加一条」条数不变，只认减少会漏。
4. **评论分页**。原来只能取最新一页，翻不到更早。补 `?before=` 游标
   （先 `DESC` 取一页再在 Go 侧翻成升序，这样前端拿到的一直是正序）。
   游标一开始只用了 `created_at`，但 `now()` 是**事务开始时间**，
   联邦批量写入的几十条会共享同一个时间戳，翻页边界正好落在这一簇中间时
   就会**丢评论**。所以加了复合键 `(created_at, comment_id)`，
   `?before_id=` 缺省时退回只按时间——比改之前不差。
5. **点赞权威 + 墓碑传播**。`ToggleArticleLike` 里那行 `origin_node = NULL`
   让两个节点同时宣称自己是权威，结果是永久分歧。删掉。
   墓碑（删除事件）必须**双向**改：导出端放宽成「本机权威 **或** 是墓碑」，
   接收端 upsert 同步放宽，只改一头会被另一头静默拒掉、且两头都不报错。
   这条改完又牵出一个更凶的：五个远端校验器都要求「HomeNode 必须等于签名者」，
   而副本行在自己机器上被删时 `HomeNode` 仍是**原始家节点**、签名者却是本地节点——
   于是校验失败、`return error` **且游标不推进**，对端整轮同步会永久卡死在那条事件上。
   这比原来的 bug 严重得多。补 `fedsync/tombstone.go` 的 `tombstoneClaimsAllowed`：
   **只对墓碑**放开归属校验，活着的行照旧严格拒绝，附五条单测钉住。
6. **会话状态校验**。`withAccount` 原来只拦 `disabled`。但
   `ReviewAccount` 支持 `approve`/`reject`/`disable`/`enable`，而
   `admin.go` 只校验「不能审批自己」、**不校验目标当前状态**——
   也就是说 admin 对一个 active 账号执行 `reject`，那个人的旧 token
   还能继续用，最长 30 天。改成「非 `active` 一律拦」，
   `disabled` 保留原错误码，新增 `inactive` 分支。
7. **部署三件套**。`make-release.sh` 原来只用 `git archive` 导源码，
   而 `web/dist` 根本不在 Git 里——结果就是 v0.27.0 那次「healthz 全绿、站点 404」。
   现在把 `web/dist` 和 `build/<ver>/dangerous-server-*` 一起装进快照并写进
   `MANIFEST.artifacts`，**缺产物打显式警告、绝不静默跳过**；
   `verify-release.sh` 加三项 `-f` 自包含检查与 `--allow-legacy`；
   `rollback.sh` 切软链前先 `test` 二进制与 `index.html`，不满足就 `exit 1`；
   新增 `check-version.sh` 互校 `VERSION` / 前端构建常量 / 二进制 `vcs.revision`。

### 三、第二批：7 条 P1（归属 / 事务 / UX）

8. **ACK 设备归属**。`MarkDeliveredByPublicIDs` 没校验设备属于谁，
   拿到 public_id 就能把别人的消息标成已送达。SQL 加 `devices` 并要求
   `dev.account_id = $3`（用逗号 join 而非 `JOIN…ON`，因为 PG 不允许在
   `FROM` 的 `ON` 里引用 `UPDATE` 目标表）。查不到行仍回 200 + `acked:0`，保持幂等。
9. **文章同步归属守卫**。`UpsertRemoteArticle` 的 `ON CONFLICT` 补
   `WHERE articles.origin_node IS NOT NULL`，副本不再能盖掉本机作者的正文。
10. **下架接口不再吞解析失败**。`_ = decodeJSON` 改成 `if !decodeJSON { return }`，
    畸形 body 不会再「默认执行下架」。
11. **发文章单事务**。新增 `CreateArticleWithImages`，文章与图片引用同一事务，
    不会再出现「正文写进去了、图片只写了一半」。
12. **加密失败不返回空密文**。`sealArticleField` 改回返回 `([]byte, error)`，
    失败回 503 `msg_cipher_unavailable`，不再产出空正文的文章。
13. **硬删账号补收封面文件**。路径收集的 UNION 漏了
    `covers/<account_id>/<cover_object>.jpg`，删号后封面成了孤儿。
14. **启动接线与前端细节**。`main.go` 补 `RepairArticleEventHomeNode`（失败只 warn）；
   七处输入框字号升到 16px（iOS 上再小聚焦会整页放大）并把全局兜底扩到 `textarea`；
    朋友圈静默刷新不再清掉错误横幅、点赞锁改用 `useRef`；
    `check-autostart.sh` 的 nginx 探活补 `-f` 并断言 200
    （原来的 `curl` 不带 `-f`，站点 502 也算通过——这是个真恒真判据）。

### 四、复验时又抓出的四条

整改完成后做了独立复验，又发现四处，一并修在本版：

- **链接白名单有混合斜杠绕过**：`/\evil.com` 和 `\/evil.com` 被当成相对路径放行，
  而 WHATWG 在特殊 scheme 下把 `\` 当作 `/`，最终解析成 `https://evil.com/`。
  是开放重定向，不是 XSS，但就是绕过。判据补成「第一、二个字符任意组合出现斜杠即拒」。
- **`rollback.sh` 拒绝无后缀二进制**：它要求 `dangerous-server-${ARCH}`，
  而线上 `ExecStart` 用的是无后缀的 `bin/dangerous-server`。
  现存快照里 `v0.23.0`/`v0.23.1` 带产物、且都是无后缀——
  意味着回滚到这两版会被**全部挡住**。改成两种都接受。
- **评论分页游标缺打破键**（即上面第 4 条的复合键）。
- **编辑器三处**：表格对齐丢失、文本域高度不随宽度重算、浅色主题对比度不达标。
  对比度这三处逐个数算过：导语正文 `--text-2(#888)` 铺 `--panel-2(#f7f7f7)` 只有 3.31:1，
  换成 `--text`（16.25:1）；块类型标签 `--text-3` 3.54:1 → `--ui-chip-gray-fg` 5.02:1；
  章节序号小字 `--ui-chip-green-fg(#06894a)` 铺 `--bg(#ededed)` 只有 3.83:1
  → 新增 `--blk-sep-fg`，浅色 `#056b3a`（5.66:1）、深色 `#4fd68a`（10.18:1）。
  **这里差点做错**：一开始想把 `#056b3a` 直接写死，但那些令牌是跟随主题的，
  写死后深色主题（`--bg: #111111`）上就成了近黑绿铺近黑底、基本看不见字。

### 五、本版同时修掉的发版流程缺陷

查版本时发现 `build/v0.38.4/` 和 `build/v0.38.3/` 的二进制
`vcs.revision` 都**恰好落后一个 tag**（v0.38.4 的二进制里是 v0.38.3 的提交），
且 `vcs.modified=true`。原因是构建发生在打 tag 之前，工作树也不干净。
这意味着「二进制说自己是谁」这件事一直是错的，`check-version.sh` 补上后能直接抓出来。

本版按正确顺序发布：**先 bump `VERSION` 并提交 → 在干净工作树上构建 → 再打 tag**。
产出二进制的 `vcs.revision` 与 tag 指向同一提交、`vcs.modified=false`。

### 六、验证

- 前端：`tsc --noEmit` 干净、`npm run build` 通过；块模型自测 24 条全过；
  链接白名单自测 23 条向量全过；对比度按 WCAG 相对亮度公式逐项实算。
- 后端：`go build` / `go vet` / `go test -count=1 ./...` 全通过，
  新增 `digestNeedsFullResync`、`tombstoneClaimsAllowed` 等单测。
- **评论分页复合游标的 SQL 在真库上验过**：树莓派 PostgreSQL 17，
  `BEGIN…ROLLBACK` 内造 250 条（其中 210 条共享同一 `created_at`，
  且让第 1 页边界落在这簇内部）：第 1 页 200 + 第 2 页 50 = 250、去重 250、交集 0，
  **无重复无遗漏**；同一游标只给时间的老客户端第 2 页只拿到 40 条，
  差的 10 条正是这次救回来的。灌到 3 万条再测执行计划：
  第 1 页 1.006ms、游标落在同时间戳组内部 0.837ms、深分页 0.553ms，
  **深分页不掉速**（`Index Scan Backward` + `Incremental Sort`，深翻走 `BitmapOr`），
  索引不必加列。

### 七、明确没改的（功能不能变，且不建议改）

- **发文章权限不收紧**。「谁都能发 + 管理员能下架」本身是自洽的设计，
  代码里也没有任何 `can_publish` 的痕迹，加了等于新增一个功能。
- **`must_change_password` 不加强制拦截**。这是新行为，不是修 bug。
- **头像 / 封面保持明文存储**。这是**设计选择**（`media.go` 里写明了原因），
  不是疏漏；而且字节级复制（`replicator.go`）依赖明文形态，改成密文会连带断掉复制链路。
- **用户名归一化不加最后两步**。加了会让存量用户名在唯一索引上撞车。
- **`handleUpdateArticle` 的两事务问题**留到下一版：它需要改动事务边界，
  风险与本版「行为不变」的约束冲突。

## v0.38.4 — 2026-11-11

**性质：服务端改动（前端零改动），两台换二进制并重启。**
**来源：写 v0.38.3 的验收脚本时当场抓出来的 —— 不是猜的。**

给群邀请写跨节点验收时，脚本卡在「等 n1 的成员镜像跟上」这一步，实测 **25.5 秒**。
顺着查下去，发现房间这条链路上**一条轻推都没有**：群的创建 / 改名 / 加人 /
踢人 / 解散全部只靠 60 秒一轮的 ticker。

于是有两个用户能直接感到的症状：

1. 在树莓派建了个群，切到阿里云那边**看不到**（最长一分钟）；
2. 更难受的是这几十秒里在镜像节点上点「邀请」，会被镜像**自己**的前置检查挡掉
   （`not_room_member`）—— 用户看到的是「我明明是群主，它说我不是成员」。
   这条判据是本地判据、不走 S2S，所以联邦日志里一条记录都没有，极难归因。

改法照抄内容同步那两条鞭子（v0.38.0）：**落库只是第一步，还得告诉对端「现在来拉」**。

不同之处在于写入口散在十来个 handler 里，逐个插一行必然漏，所以做成包装器
`app.withRoomNudge(next)`：请求 2xx 之后异步请全网拉一轮。11 个改群入口统一走它，
以后新增改群接口只要用它注册就自动带上。只读入口（`GET /rooms/{id}`、
`invite-search`、成员搜索）**不包** —— 包了等于每打开一次群资料就让全网跑一轮。

S2S 侧单独补了三处：邀请落库、接受、拒绝。转发过来的操作是在归属节点执行的，
发起那台机器手里还是旧快照，光推界面提示不够 —— 被邀请人如果也登录在镜像节点，
他读的是**本机**的邀请列表，那份数据只能靠拉取。

轻推一律走 `BroadcastNotice`（内部起 goroutine、用 `context.Background`）。
这条不是洁癖：群操作是人在屏幕后面等的同步请求，同步推送等于把一次隧道抖动
变成一次「操作失败」，而这次失败与用户的操作毫无因果关系。

测试 `room_nudge_test.go` 钉三件事：11 个改群入口都包了、只读入口没包、
轻推必须发 `NoticeDirectory` 且不许在请求路径上同步调用。

## v0.38.3 — 2026-11-11

**性质：服务端改动（前端零改动），两台换二进制并重启；新增一个可选环境变量。**
**背景：一场 cpolar 边缘故障，把「全网只靠一条公网隧道」这件事变成了必须处理的问题。**

### 一、事故：cpolar 边缘拒了我们

验收跑到一半，`qa-v038.py` 从 58/59 掉成 20/55。明细里是
`Tunnel dangerous.vip.cpolar.cn not found` —— 不是代码回归。

查下来 Pi 完全正常：`127.0.0.1:8080/healthz` 一直 200、后端 `database=up`、
nginx 在跑。断的是 cpolar 那头：

    TCP 到 116.211.150.7:4443 能连
    openssl s_client 一发 ClientHello 就被 FIN（handshake has read 0 bytes）
    → 客户端反复 "tunnel server control recovering from failure EOF"
    → systemd 重启后认证通过，仍卡在 tunnelServerModel.Init error EOF

`systemctl restart cpolar` 之后隧道重新注册。但这次事故说明一件事：
**节点之间的数据一致性不该押在公网隧道上**。它一抖，联邦就退回两台孤岛。

### 二、节点互联改直连（`DANGEROUS_PEER_API`）

n0（家庭宽带后面）主动向 n1 建一条 SSH 反向隧道，n1 用 `127.0.0.1:18080`
访问 n0。S2S 从此不过 cpolar：少一跳、少一次 TLS 握手，也不受隧道抖动影响。
cpolar 只留给浏览器入口。

代码侧只加一件事：**本机覆盖表**。

    DANGEROUS_PEER_API=n0=http://127.0.0.1:18080

为什么不能直接改清单：清单是**全网共识**，同一个文件发到每台机器上；而
「到某个节点怎么走」是每台机器各自的事实。`127.0.0.1:18080` 只对 n1 成立，
写进清单等于告诉全网「n0 只能从阿里云的本机回环访问」，第三台节点直接连不上。
它和 `/etc/hosts` 是同一层意思：清单说「谁在网里」，覆盖表说「本机怎么走到它」。

覆盖点选了**单一入口**而非处处判：`httpapi.fedAPIToNode`（吊销判据之后）、
`fedsync.applyPeerAPI`（`planPeers` 之后统一盖）、`outbox.dispatchBatch`。
清单地址在本包里被读了七八处，每处各判一次必然漏一处 —— 而漏掉的那处的
症状是「某个功能一直慢」，不报错。

配置错误一律**启动失败**：`ValidateFederation` 会拒绝非法条目，也拒绝把本节点
写进覆盖表（自覆盖在语义上是空的，能写进去只说明两台机器用了同一个节点号）。

### 三、群邀请跨节点（第四遍同一个错误的复发）

前三次分别是 v0.36.1 的 `sender_origin_mismatch`（异地登录发消息 403 → 消息
静默蒸发）、v0.37.0 的 `PlacementOK` 方向矩阵（异地登录加好友失败）、
v0.37.2 的 `if replica { return }`（消息落库不推给浏览器）。这次是群邀请：

| 位置 | 旧判据 | 后果 |
| --- | --- | --- |
| `room-invite` | `inviterHome != peerNode → 403` | 异地登录的人**永远拉不了人** |
| `room-invite-handle` | `inviteeHome != peerNode → 403` | 异地登录的人**永远点不了接受** |
| 邀请通知 | 只发给被邀请人的**家节点** | 家节点没他的连接、登录的节点又跳过 → 「邀请要刷新才出现」|

三条的前提都是「用户只在自己家节点登录」，而联邦里这句话永远不成立。
界面上的表现只有一句「这次需要由 n0 服务器处理，没能送达，请稍后重试」，
看日志像网络问题 —— 这类错误最难归因。

改法与前三次一致：**签名证明「你是清单里那台机器」，签不出「这个用户此刻在
这台机器上按了按钮」**。所以去掉「住在哪」的判据，保留全部业务判据：

- 群归我管（`room.HomeNode == self`）、群活着
- 邀请人是群成员（否则被踢出去的人还能继续拉人）
- `inv.InviteeID == in.InviteeID` —— 这条才是真正的越权防线：保证请求里这个
  被邀请人**就是**这条邀请的被邀请人，所以放开代发之后，一台机器能做的仍然
  只是「替某个账号处理那个人自己的邀请」

代发一律留痕（`slog.Info("群邀请：接受代发…")`），因为「谁邀请了谁」是用户
看得见的事实。代价如实记在这里：任一节点被攻破即可替任意账号发邀请 ——
与 v0.36.1 的代发消息是同一个信任模型，不新增风险面，但确实存在。

邀请通知改成「本地全推 + 对端全网广播」：`PushToAccount` 对没连在本机的账号
本来就是空操作，多问一圈的代价只是一串 id。回执恒定 `true`，否则「推给在线
账号返回 true、离线返回 false」就等于给对端开了一个在线状态探测接口。

### 四、测试

- `httpapi/federation_room_invite_test.go`：钉住三件事 —— 家节点判据不许回来、
  代发必须留痕、四条必须保留的判据还在；通知必须广播且回执不泄露在线状态。
- `config/peer_api_test.go`：覆盖表解析（带/不带 `n` 前缀、去尾斜杠、多条空白）
  与拒绝项（缺 `=`、协议不对、节点号越界、缺协议头），以及「不许写本节点」。

用源码断言而不是集成测试，理由与 `article_events_test.go` 相同：这类回归是
「接线接错了」，不连库、不起两台机器的单测跑不出任何症状。

### 五、验收

`deploy/qa-v038.py` 重跑 + 新增 `deploy/qa-v039.py`（群邀请跨节点：异地登录
发邀请 / 接受 / 拒绝 / 通知点亮）。数字见两个脚本的运行记录。

## v0.38.2 — 2026-11-11

**性质：延迟修复。服务端改动，两台都要换二进制并重启；前端零改动。**

验收里有一项判据是「n0 发文章，n1 在 5 秒内拿到」。它间歇性地给出 9808ms ——
不是每次都慢，而是**只在轻推撞上本机正在跑的那一轮时**慢。

根因在 `KickSync`：旧实现是「短重试」——最多 8 次 × 250ms，等不到空就跑，
记一条 Info。而一轮完整同步要几秒，轻推落在轮中的概率不低，于是：

    轻推丢失 → 对端只能等 60 秒 ticker

日志里完全看不出来：那一条 Info 长得像正常限流，不像丢包。

改法是**投一张票**：`Syncer` 加容量 1 的 `kick` channel，`KickSync` 非阻塞写，
`Run` 的 select 增加一个分支消费它。因为 `Run` 是单协程，一轮在跑时它阻塞在
`cycle` 里读不到 channel，票就留着 —— `cycle` 一返回立刻被取走，马上再跑一轮。
三件事同时成立：不丢、连投一百次只合并成一次、调用方永不阻塞。

单测 `TestKickSyncQueuesExactlyOnce` 钉住这三条。改完后文章跨节点从 9808ms 降到
秒级以内（数字见本版重跑的验收记录）。

## v0.38.1 — 2026-11-11

**性质：修复 v0.38.0 验收中抓到的两个漏洞。服务端改动，两台都要换二进制并重启。**

`deploy/qa-ws-v038.py` 里有一项判据是「A 的浏览器连在 n0，B 在 n1 发文章，
A 必须收到 `articles_changed`」。它一次抓出两处：

1. **文章正文落库后不通知前端**。`OnContentApplied` 只接在朋友圈与
   `article-events`（评论/点赞）两条链路上，`syncArticles` 写完整篇正文之后
   什么都没说。结果是对端发了新文章，本机库里有了、列表页不动 ——
   正是用户抱怨过的「必须刷新」的同一形状。
2. **本机保存草稿也不推**。原实现 `if !published { return }` 写在推帧之前，
   于是「点了保存草稿，列表没动，要退出去重进」。

两处都改成「无条件推一个 `articles_changed`」，`article_new` 仍只在发布时发
（它的语义是「有新文章可读」，草稿不该弹提示）。

另外把 v0.38.0 正文里写错的验收结论改掉了：文章跨节点不是 637ms 就完事，
**信号帧原来根本没发**。这条记在这里，是因为「延迟数字好看」和「帧发了」
是两件事 —— 前者只说明数据到了库。

## v0.38.0 — 2026-11-11

**性质：功能 + 同步。服务端与前端都改，两台都要换二进制 + 换 `web/dist` 并重启。**

用户原话：「继续改进，连朋友圈评论，公众号评论点赞等都要同步。所有都要感觉像一个服务器。」

### 先查清现状（这一步决定了改什么）

| 功能 | 改造前 |
| --- | --- |
| 朋友圈评论 / 点赞 | **会同步**，走 0035 的共享事件序列；但要等 60 秒一轮的 ticker，且落库后不推任何东西给浏览器 → 体感「过半天才出来」+「还得刷新」 |
| 公众号评论 / 点赞 | **不存在**。公众号是只读长文，`article_comments` / `article_likes` 两张表都没有 |

所以这一版不是一件工作，是两件：**给已有链路加「立刻」**，**把没有的功能建出来再纳入复制**。

### 一、公众号互动（新的）

- 迁移 `0036_article_events.sql`：`article_comments`、`article_likes`、
  共享序列 `article_event_seq` + 触发器、`federation_peers.article_event_cursor/digest`。
  - 取消赞留墓碑（`removed_at`），不 `DELETE` —— 硬删的行不参与 `fed_seq` 编号，
    对端永远学不到「他取消了」，界面会一直显示那个赞而双方都不报错。
  - 评论 ID 用 **`acmt_`** 前缀（朋友圈是 `cmt_`），AAD 用 **`artcomment:`**
    命名空间（朋友圈是 `comment:`）。两处都分开是有意的：共用会让
    「把一条朋友圈评论搬进文章评论」通过格式校验并在解密时成功。
- 接口：`POST /articles/{id}/like`、`GET|POST /articles/{id}/comments`、
  `DELETE /articles/{id}/comments/{comment_id}`。
  删除权：评论作者 / 文章作者 / 管理员，判定只在后端（`can_delete`）。
- 声明端点 `GET /federation/article-events`（评论 + 点赞混排，独立游标）。
  **不与 `/federation/articles` 合并**：正文一篇几十万字、互动一条几十字节，
  混在一条游标里会让「有人评论了」把整篇正文重拉一遍。
- 可见性继承文章：草稿/下架文章不接受新评论（否则评论会被复制到全网，
  而那台机器上文章还没公开 —— 出现「无主评论」）。

### 二、实时化（两条鞭子，缺一不可）

1. **轻推对端**：`federation.Notice` 扩到三种 kind（`directory` / `moments` / `articles`），
   `Syncer.BroadcastNotice(kind)` 并行给所有对端发，fire-and-forget。
   写操作之后立刻发：朋友圈发动态 / 赞 / 评论 / 删评论、公众号发文 / 改文 / 删除 /
   下架恢复 / 赞 / 评论 / 删评论。
2. **推送前端**：新增 WS 帧 `moments_changed` / `articles_changed`。
   帧里**只有信号、没有内容** —— 内容要按收件人过滤（草稿只有作者能看、
   朋友圈只有好友能看），而服务端推给的是全体在线设备。
   前端 `contentVersion` 计数 +1，页面据此重拉（带身份的那条拉渠道）。
3. **同步器回调**：`fedsync.Options.OnContentApplied` —— 本轮真写进了对端内容
   之后回调 `App.PushContentChanged`。这一条是 v0.37.2 教训的另一半：
   拉取只解决「数据在我库里」，不通知前端就是「库里有了、屏幕没有」。

### 三、顺手修掉的一个真 bug（点赞翻转）

`ToggleArticleLike` 用一条 UPSERT 原子翻转，并且在 `ON CONFLICT` 分支里把
`origin_node` 置为 NULL。原因是：一条从别的节点复制来的赞，本机用户点了取消，
若 `origin_node` 还留着来源节点号，远端 upsert 的
`WHERE origin_node IS NOT NULL` 条件仍然成立 —— 来源节点下一轮就能把这次
取消改回去，而两边都不报错。

### 四、可重试的「父行未到」

评论与点赞靠外键挂在 `articles` 上，而正文与互动是两条游标。
对端刚发文章、立刻有人评论时，本机可能先拉到评论、后拉到文章。
处理方式是 **把游标停在这条事件之前**（`stall-1`），下一轮重试 ——
不退回全量重拉（一页 20 篇、每篇几十万字，为几条评论重拉几十 MB 不值）。
朋友圈那边是另一种选择（外键错误退全量），因为朋友圈一页只有 50 条轻量事件。

### 五、验收

`deploy/qa-v038.py`（真机双节点，A 家 n0 / B 家 n1，全程跨节点）：结果见下。

## v0.37.3 — 2026-11-11

**性质：验收脚本修正。服务端 / 前端零改动 —— 不需要重新部署，线上仍报 v0.37.2。**

v0.37.2 的 `deploy/qa-ws-push.py` 第 1 项写成了
`all(x == 200 for x in (st_a0, tok_a0, ...))` —— 把 **token 字符串和 200 比**，
恒为假，于是每次都提前 `return summary()`。

这条比「断言写错」更坏：**它会让整个套件在什么都没测的情况下显示「通过」**
（2/2）。改法是分开判：状态码四次都 200，四个 token 都非空。

修完重跑：**8 / 8**（常态、全异地、同一账号双开、去重四种排布）。
同时回归 v0.37.0 的好友域验收：**31 / 31**。

## v0.37.2 — 2026-11-11

**性质：实时推送修复。服务端改动，两台都要换二进制并重启；前端零改动。**

用户原话：「服务器之间消息能够互通了，但是必须要刷新浏览器才能显示，我需要不刷新，
直接显示。」

### 先排除的两种可能（都验过，不是它们）

1. **不是服务端不推**。用裸 WebSocket 连 n1，从 n0 发一条，1 秒内收到
   `{"type":"message"}` 帧。推送链路本身是通的。
2. **不是隧道不支持 WebSocket**。两个公网入口（`dangerous.vip.cpolar.cn` 与
   `lingofstyle.com`）都能完成 101 升级，并正常收到 `hello / sync_start / sync_end`。

### 真因：推送名单按「家节点」算，而连接与家节点无关

远端消息落库后有一句：

```go
if replica {          // 两个当事人都不是本机用户
    return            // ⇒ 一个 WS 帧都不发
}
```

那个判断的前提还是「人都登录在自己家节点」。联邦的用法恰好相反 —— **接收人的浏览器
连在哪台，与他的家节点没有任何关系**。于是消息落在一台、连接在另一台，浏览器里什么
都不动，直到刷新走 `/messages/history` 才「突然全有了」。

两个必然踩到的排布：

| 排布 | 旧行为 |
|---|---|
| B 家 n1、却登录在 n0；A 在 n1 发 | B 的连接在 n0，而 n0 判成副本 → 不推；n1 推了但 B 不在那儿 |
| 同一账号在 n0 / n1 各开一个浏览器 | 只有「恰好连在收件人家节点」的那个会实时更新，另一个要刷新 |

### 改法

- **WS 推送名单不再看家节点**：私聊一律推 `[接收方, 发送方]` 两个账号
  （与本地发送路径 `recipients = []int64{pid, a.ID}` 同一口径），群聊推本机成员表。
  `Hub.PushToAccount` 对没连在本机的账号是空操作 —— 多给几个 id 不花钱，漏一个就是
  「必须刷新才显示」。
- **Web Push（锁屏通知）仍只在收件人的家节点发**（`webPush = !replica`）：
  两台都推会给同一个人弹两条一模一样的通知。这两件事本来就被混在一句话里，现在拆开。

### 验收（`deploy/qa-ws-push.py`）

用裸 WebSocket 直连，绕开浏览器，把「服务端没推」和「前端没渲染」分开：

1. 常态（B 连 n1，A 在 n0 发）→ 收到帧；
2. **全异地**（B 连 n0 而家是 n1，A 在 n1 发）→ 收到帧，会话键与正文都对得上；
3. **同一账号双开**（同时连 n0 与 n1）→ 两个连接都收到；
4. 去重：同一条消息只推一帧。

## v0.37.1 — 2026-11-11

**性质：验收脚本修正。服务端 / 前端零改动 —— 不需要重新部署任何一台。**

v0.37.0 的 `deploy/qa-v037.py` 里，第 7.3 项判据写错了：它把同一对人在
`friend_requests` 里的**所有历史行**拼起来比对 `rejected`，而申请状态机是
「只进不退」，前面那轮 `accepted` 会永远留着 —— 于是两台都报
`accepted,rejected`，脚本判红，而两台的状态其实完全一致。

判「这一次」要看最新一行（`ORDER BY id DESC LIMIT 1`）。改完重跑：**31 / 31**。

这条本身值得记一笔：**验收脚本自己错时，红的现象与真故障同形**。看到红先看明细里
的原始值 —— `accepted,rejected` 这种「两台一模一样」的输出，几乎一定是判据问题，
不是同步问题。

## v0.37.0 — 2026-11-11

**性质：好友域实时化。服务端改动，两台都要换二进制并重启；前端零改动。**

用户的要求（原话）：「无论有几个服务器，都像是用一个服务器一样，消息必须实时地互通。」

消息在 v0.36.x 已经压到 61 / 150 ms，但**好友事件这一半没跟上** —— 它不但慢，
而且在异地登录时根本不成立。

### 改造前：一条「方向矩阵」，前提是不成立的

v0.24.0 写好友事件时，按「谁需要知道这件事，就推给谁的节点」精确投递：

| action | 旧投递目标 |
|---|---|
| request / cancel / dissolve | ToID 的家节点 |
| accept / reject | FromID 的家节点 |

这张表**默认「用户只在自己家节点登录」**。而联邦存在的全部意义就是打掉这个前提：

1. A 家在 n0，在 n1 登录，向 B 申请加好友 → 事件只投给 B 的家节点；
2. B 若在 n0 登录，他看到的申请是从别处同步来的，但**受理动作**要落在 n0 本地 ——
   n0 的 `friend_requests` 里根本没有这条申请，`accept` 直接失败；
3. 两边日志干干净净，用户只看到「加了没反应 / 一直等待验证」。

即使不分方向，单点投递也只是「把状态放进一台机器」，人一换机器就看不见 ——
与「像一台服务器」正好相反。

### 改造：全网广播 + 每台都应用

- **本地动作广播到所有对端**（`federateFriendEvent` → `Syncer.PeerNodeIDs`）：
  申请、同意、拒绝、撤回、解除，五个动作一致。每台节点都留一份完整的好友事件状态，
  **谁在哪台登录都能看到、都能受理**。
- **接收端不再按方向筛选**：`PlacementOK` 换成了 `AppliesHere(self, peer)`，只剩一个
  否决项 —— 签名者不能是本节点自己（自签自取只可能是配置或冒充）。
  方向矩阵的注释连同它为什么必须废掉，一起写进了 `federation/wire.go`。
- **节点清单从清单文件算，不读 `federation_peers` 表**：后者是同步进度，刚入网还没
  跑过一轮的节点在表里没有行 —— 而「刚入网那台」恰恰最需要收到好友事件。
  `planPeers` 已经处理了跳过自己 / 已吊销 / 没配地址，包括 `n0` 是合法节点号这件事。
- **入队即唤醒**：`EnqueueFriendEvent` 补上了 `onOutboxEnqueue`。之前好友事件要等
  2 秒的兜底心跳才动身，而申请是用户盯着界面等的东西 —— 两秒没动静就会再点一次，
  于是一次申请变成三四条重复事件（幂等所以不炸，但全是噪音）。
- **`ConfirmRemoteFriendAccept` 放宽到「两人之间任意一条 pending」**：修的是「双方
  几乎同时互加」这个真实时序。B 的申请广播出去、A 在自己那台点同意时走的是
  `CreateFriendRequest` 的反向分支，广播出去的事件却是 `accept(A,B)`；若只认 A→B，
  n1 上那条 B→A 会永远停在 pending，`friendships` 的 b→a 行也不会建 ——
  **B 在 n1 的好友列表里看不到 A**（`AreFriends` 是单向判定，消息能发，列表是空的）。

### 代价与边界（照旧写清楚）

- 每次好友动作变成 **N-1 条出站任务**，不是 1 条。好友事件一天没几条，这个量级不值得
  为它引入「按在线位置路由」—— 那需要一张会过期的在线位置表，错一次就是
  「申请永远看不到」，而且不报错、只表现为「没反应」。
- 信任模型与 v0.36.1 的消息一致：**任一节点被攻破即可代发好友事件**。好友域仍保留
  两道结构性约束：消费者必须真有一条待处理申请才建关系；参与方必须已同步到本机目录，
  否则 503 让对方重试，而不是凭空造行。
- 重复投递安全：申请状态机只进不退、关系是 upsert、拒绝/撤回/解除对已处理行
  `RowsAffected=0` 直接回 200。

### 验收（`deploy/qa-v037.py`）

脚本**全程异地登录**，这是它唯一的意义：A 家 n0 却在 n1 操作，B 家 n1 却在 n0 操作。

1. A 在 n1 发出申请 → **先挂起 n0 的轮询器再触发**，量这条申请多久出现在 n0；
2. B 在 n0 收件箱里看到它，且拿到的是 **n0 本地的 request_id**（不是把 n1 的抄过来）；
3. B 在 n0 用这个 id 同意 —— 旧版本必失败，因为 n0 本地没有那条申请；
4. 两台 `friendships` 都是**双向 active**，两人各自在异地那台的好友列表里立刻出现对方；
5. 双向发消息必须真的到达（端到端，不看中间状态）；
6. A 在 n1 删除 → 两台的双向关系全部 dissolved，B 的列表里没了他；
7. 拒绝与撤回同样在异地那台操作，两台状态一致；
8. 出站队列按 id 划界：本轮新入队任务无死信、无积压。

### 防回归

`TestFriendEventsBroadcastToAllNodes`（源码断言）：禁止 `remoteHomeNode` 回来、
`federateFriendEvent` 调用点不得少于 3 处、接收端不得再用 `PlacementOK`、
`PeerNodeIDs` 必须存在、`AppliesHere` 必须保留 `self != peer`。
`TestFriendEventAppliesEverywhere`（纯函数）：五个动作 × 签名者是谁，全部应在本节点应用。
用源码断言的理由与 v0.36.1 相同 —— 这条不变量一旦被"顺手优化"回去，不会有任何单测变红，
只有真的两台机器 + 异地登录才会暴露。

## v0.36.2 — 2026-11-11

**性质：验收物补齐。服务端 / 前端 / 安卓**零改动** —— 不需要重新部署任何一台。**

v0.36.0 与 v0.36.1 的 CHANGELOG 都引用了 `deploy/qa-v036.py`，但脚本当时只活在
`/tmp`，仓库里没有这个文件。本版把它落盘，并把两台的实测数字钉进历史。

### 实测（n0 树莓派 ↔ n1 阿里云，连发多条取稳定值）

| 场景 | 改造前最坏 | 实测 |
|---|---|---|
| 消息 n0 → n1（连发 5 条，中位） | 2 秒 tick + 串行 + 每次重做 TLS，最坏十几秒 | **61 ms**（58–62） |
| 消息 n1 → n0（连发 3 条，中位） | 同上 | **150 ms**（150–183） |
| 跨节点注册可见（n0 注册 → n1 目录里出现） | 60 秒（等目录轮询） | **1131 ms** |
| 审批后立刻在另一台登录 | 60 秒 | **969 ms** |
| 异地登录发消息 → 回到本人家的节点 | 永不（403 判死） | **190 ms** |

测量口径（这一点比数字重要）：

- **消息到达 = 接收端 `now() - created_at`**。`created_at` 是发送端的物理时间，
  两端都认；比「本机发出去、本机收到回执」诚实，后者只能证明发送端自己开心。
- **注册可见 = 对端机器上从 READY 那一刻开始计时**。轮询器先挂起来、READY 之后
  才触发注册，所以 ssh 建连与解释器启动都不计入；误差只会偏慢，不会偏快。

### 21 项断言

`0` 两端版本一致且 ≥ v0.36.1｜`1/1.1` 双端注册、审批人可登录｜
`2.1` 新号在对端目录出现（≤8s）｜`2.2` **真实** `/admin/review` 审批（不是改库）｜
`2.3` 审批后另一台立刻登录（≤4s）｜`3/3.1` 目录双向收敛、双端登录｜
`4.1/4.2` n0→n1 五条全到 + 中位 ≤3s｜`5.1/5.2` n1→n0 三条全到 + 中位 ≤3s｜
`6` 同一对端保序（按接收端自增 id 比对）｜`7` 对端**接口**真能读到正文｜
`8.1/8.2/8.3` 异地登录代发回归（登录 / 发送不被拒 / 广播被家节点接受）｜
`9.1–9.4` 出站队列无死信、无积压。

结果：**21 / 21**。

### 写脚本时又踩到两个「量具坏了」的坑

1. **死信判据不能钉时间窗**。第一版写「近 30 分钟无死信」，一跑就红 —— 命中的是
   v0.36.1 部署**之前**那 8 条 403 时代的死信。那是历史账，不是本轮回归。
   改成**按 outbox id 划界**：脚本开始时取 `max(id)` 当基线，只判本轮新入队的行。
2. **`psql -f 文件名` 不能和其它短选项连写**。`-tAqf /tmp/x.sql` 在 Pi 上会把 `-f`
   后面整串当文件名，报 `-f: No such file or directory`，而脚本会把它读成
   「消息没到达」—— 这条坑在 v0.36.1 调试期间连续误判过多轮。

## v0.36.1 — 2026-11-11

**性质：跨节点消息的核心 bug 修复。两台都必须换二进制并重启。**

用户反馈 v0.36.0 之后「还是不能两台服务器之间实时交互消息」。查下来，
延迟不是主因 —— 消息**根本没有送达**：

```
403 sender_origin_mismatch: 发送者不属于签名节点
```

对端 outbox 把 403 当永久失败（这是对的设计），`attempts=1`、`dead_at` 置位、
**永不重试**。所以现象是「能登录、能打字、本地显示发送成功，对方永远收不到」，
而唯一痕迹是对端一条 ERROR「出站任务被判死」。

### 根因：一条成立但过时的假设

P2（v0.24.0）写接收端校验时，隐含前提是「用户只在自己家节点上发消息」：
`发送者的 home_node 必须 == 签名节点`。

但本产品的核心承诺恰恰相反 —— 换一台服务器登录，一切照旧。人在 n1 登录、
家在 n0，她发消息时由 n1 代签并广播，接收端看到 `home_node(n0) != signer(n1)`
就直接 403。**异地登录 = 消息永远发不出去**。

这条限制从 P2 起就存在，与 v0.36.0 的延迟改造无关；v0.36.0 之前用户大概都
在各自家节点登录，所以一直没被触发。

### 修法：允许代发，并把边界写清楚

- 消息与撤回两处都不再因为「家节点 ≠ 签名节点」返回 403，改为记一条 info 留痕；
- **仍然保留**：签名节点必须在清单内（`authenticateS2S` 保证，陌生机器写不进来）、
  会话键必须自洽（代发只能落进「发送者参与的会话」，伪造不出别人的私聊）、
  接收者住在本机时仍要过好友校验；
- 代价如实记在代码注释里：任一节点被攻破即可冒充任意用户发言。这在联邦里等价于
  「节点被拿下 = 全网身份可被冒充」，而它本来就能读全部密文与目录。要彻底消除
  只能改成「消息一律由家节点签发」（多一跳 + 一套重签协议），不在本版范围。

### 防回归

`TestFederationAcceptsDeputizedSender` 读源码断言两处代发放行仍在、且不允许再出现
`writeError(403, FedErrSenderOrigin)`；同时要求会话键校验依然存在（放宽不能连它一起放宽）。
之所以用源码断言：跑通它需要一个「家节点在别的节点」的库，而这条约束一旦被加回去，
任何单测都不会红，只有真实的两台机器会。

### 明确未覆盖（同一类假设还在别处）

**好友事件**（`PushFriendEvent.PlacementOK`）仍然要求「事件参与方的家节点 == 签名节点」，
所以异地登录后加好友/接受/拒绝会失败。这个要单独一轮改，涉及方向矩阵
（request/accept/reject/cancel/dissolve 各由哪一侧处理），不能顺手改。

## v0.36.0 — 2026-11-11

**性质：联邦实时性改造。服务端改动，两台都要换二进制并重启。**

用户的要求（原话）：「两个服务器消息还不能同步，要同步，即使消息一样，一个服务器
发另一个马上能接收反应，一个服务器注册，另一个能马上用这个注册登录。必须是低延迟。」

### 改造前的事实：两处「等待」藏在轮询里

| 路径 | 改造前 | 真实体验 |
|---|---|---|
| 消息跨节点 | 入队后靠 **2 秒 tick** 的派发器轮询，且同批**串行**发 | 一条消息最多等 2 秒才动身；一个卡住的 cpolar 对端（单任务 25s 超时）能把同批后面几十条一起按住，表现为「有时候好几秒才到」 |
| 账号跨节点 | 目录 **60 秒**拉一轮 | 在 A 注册/被审批后，到 B 登录就是「用户名或密码错误」——其实只是没同步过去 |

而且每次 S2S 请求用的是默认 Transport（每主机只留 2 条空闲连接），并发起来
第 3 条起每条消息都要重做一次 TLS 握手，对 cpolar 隧道是 100~300ms 的纯开销。

### 五处改动

**1. 入队即唤醒（`store.SetOutboxHook`）**
`EnqueueOutbox` 成功后回调一次 `Syncer.NudgeOutbox()`。钩子装在 store 而不是
六个调用点，是因为漏一处就是「那个人发消息特别慢」，谁也查不出来。

**2. 派发器：按节点分组、组间并行、组内保序、积压当场排空**
- **组内串行**：同一对端的消息必须保序，否则对方窗口里就是两句乱序的对话；
- **组间并行**（4 路）：一台对端卡住不再牵连另一台；
- **积压排空**：取满一批就再取一轮（上限 20 轮），不让排在后面的消息白等 2 秒。

**3. 连接复用**：`Client` 换成自定义 Transport（`MaxIdleConnsPerHost=16`、
`IdleConnTimeout=90s`、`ForceAttemptHTTP2`），连续聊天全程跑在同一条连接上。

**4. 目录轻推（`POST /api/v1/federation/notice`）**
注册、审批/封禁/解封之后，向所有对端各发一次「来拉一下」。对端收到就
**立刻**跑一轮完整拉取（`KickSync`），延迟从 60 秒压到一个 HTTP 往返。

🔴 **推的是通知，不是数据**：数据仍然只走已经跑通并修过七个坑的拉渠道
（游标、分页、对账、自愈一个都不动）。通知可以丢 —— 丢了最多退回原来的
60 秒延迟，正确性分毫不动。这是这一层能 fire-and-forget 的全部底气。
端点必须验签：不验签的话，谁都能让我们对着所有节点发起出站请求，是个免费的放大器。
`KickSync` 在本机正有一轮在跑时不会丢掉这次请求，而是短重试（8×250ms）补跑 ——
否则「注册完敲的那一下正好撞上 60 秒轮次」就等于没敲。

**5. 登录兜底（`PullDirectoryOnly`）**
本机查不到这个用户名时，**当场**向对端要一次目录增量，拿到就写库再重试一次登录。
这样即使轻推丢了，「A 注册、B 马上登录」也成立。
`PullDirectoryOnly` 只拉目录、**不推进任何游标** —— 推了就会跳过好友/群/文章/
朋友圈，现象是「能登录了但他的好友和群是空的」。
兜底限流 `loginPullMinGap = 500ms`：它对任何用户名都会触发，不设闸就成了
「拿随机用户名刷登录 → 每个请求放大成对每个节点各一次出站请求」。

### 验收（`deploy/qa-v036.py`）

- 跨节点消息到达耗时（n0 发 → n1 可见），单位毫秒，判据是**远小于 60 秒**；
- 在 n0 注册 + 审批 → 立刻在 n1 登录成功；反向再验一次；
- 轻推端点：匿名 401、篡改 body 拒签、未知 kind 返回 200（向前兼容）；
- 两台 healthz 版本一致；出站队列不留积压。

### 明确没做的事

- **没有**改成节点间常驻 WS 长连接。上面五处已把延迟压到「一个 HTTP 往返」，
  而长连接要自带重连/心跳/半开检测，对 cpolar 隧道是净负担 —— 需要时再加。
- **没有**把目录定时轮询关掉。60 秒那轮现在是**对账与自愈**，轻推只是加速，
  两者职责不同，关掉会让「轻推丢一次就永久落后」。

## v0.35.5 — 2026-11-11

**性质：前端 bug 修复。服务端零改动（但含 `web/dist`，两台都要换前端）。**

用户报的现象：电脑上登录，先点一个人的会话，再点另一个人的 —— 消息区还是
第一个人的内容。

### 根因：React 没重建组件实例

`pushSub('chat', B)` 只是把 B 压进页面栈，栈顶**仍然是 `chat`**，
`renderSub` 返回的仍是同一种元素 `<ChatWindowPage />`。React 的调和只看
「类型 + 位置」：类型没变就不重建实例。而 `ChatWindowPage` 里那支负责
`openChat` 的 effect 依赖数组是空的（只该在挂载时跑一次）：

```tsx
useEffect(() => { void rt.openChat(chatParams); ... }, []);
```

于是实例还是 A 的实例、`key` 还是 A 的 `key`、`messagesFor(key)` 还是 A 的消息。
手机上没暴露，是因为必须先「返回」回到列表再点第二个（退回时组件已卸载）；
桌面端三栏布局左侧列表一直在，可以直接点，才把这个洞露出来。

### 修法：换会话 = 换实例

`renderSub` 的 chat 分支加 `key`（取 `conversation_key`，退化时用类型 + 对方 id）。
换会话时 React 卸载旧实例、挂载新实例：旧实例 cleanup 里的
`setActiveKey(null)` 生效，新实例重新 `openChat`，scroll 锚点 / 草稿 /
待发照片这些 per-会话状态全部天然归零。

**为什么不给那支 effect 加依赖**：它牵着一堆 per-会话状态，靠「就地切换」
很容易漏掉某处没重置（比如滚到一半的位置、引用了上一个人的消息的 quoteTarget），
到时候就是一个更难查的错位 bug。重建实例是把「重置」这件事交给 React。

**顺带修的一处**：`pushSub` 在栈顶已经是 chat 时要**替换**而不是压栈。
否则桌面端点三个人，返回键要按三次才回到列表，而且中途会依次退回
上一个人的聊天。聊天窗口之间是平级切换，不是逐级深入。

### 部署时补的一处：页脚版本号印成了 v0.35.4

`vite.config.ts` 读仓库根 `VERSION` 把版本号编进包，而这次的 `npm run build`
发生在 bump `VERSION` 之前 —— 二进制复用了上一版（服务端零改动），页脚却把
「v0.35.4」印在登录页上，看起来像部署没成功。已按 `VERSION=v0.35.5` 重新
构建、`rsync --delete` 覆盖到两台（含本地 release 快照）。

🔴 顺序铁律：**先 bump `VERSION`，再 `npm run build`**。反过来做，包里的
版本号会停留在上一版，而且 healthz（取环境变量）与页脚（取构建时常量）
会互相矛盾 —— 这两个来源不同，别拿 healthz 正常来证明前端是新的。

## v0.35.4 — 2026-11-11

**性质：把 v0.35.3 的修正做对（方向性判据）。无迁移。**

v0.35.3 把摘要里的 `max(fed_seq)` 去掉、只留条数，真跑日志却还是：

```
摘要漂移 want=10-0-0 have=9-0-0 → pulled=11
摘要漂移 want=10-1-0 have=10-0-0 → pulled=12
```

因为判据仍然是「摘要**不等**」—— 条数从 9 变 10（有人发了条动态）也算漂移。
真正需要的判据是「条数**变少**」：只有行从表里消失，才是增量游标永远
看不到的那类变化。软删除的行还在表里，会以新的 `fed_seq` 出现在游标里。

改成 `momentCountsDropped(before, now)`，解析三段计数逐项比大小，任一变小才
对账；解析不出来（版本切换期两种格式并存）按「没减少」处理。
这是一个纯函数，配了 11 个用例，包括「一增一减同时发生」与「旧格式」。

真跑对照（同一次验收的日志）：

```
04:27:08  摘要漂移 → pulled=13     ← v0.35.3，整轮重放
04:28:08  朋友圈已同步 pulled=1    ← v0.35.4，只拉新的那条
04:29:08  朋友圈已同步 pulled=1
```

**教训**：「不一致」不是判据，「朝坏的方向变了」才是。
把一个单调增长的量放进对账条件，等于让每一次正常写入都触发一次对账。

## v0.35.3 — 2026-11-11

**性质：性能修正。无迁移。服务端一处摘要算法。**

v0.35.2 修好游标打转之后，日志变成另一种形状：每轮都
`摘要漂移 want=10-1-1-30 have=10-1-1-29`，紧接着 `pulled=13` 全量重放一遍。

根因是摘要里带了 `max(fed_seq)`，而**每一次正常写入都会改变它** ——
发一条动态、点一个赞、写一条评论，最大值就 +1。于是「摘要漂移」在活跃
站点上每分钟都成立，每成立一次就触发一整轮全量重拉。9 条数据时看不出代价，
一万条动态时就是「每发一条，所有节点重放一万条事件」。

摘要的职责只有一个：发现**增量游标永远看不到的事**，也就是硬删除
（行没了，任何一页里都不会再出现）。所以它只该由**条数**构成。
「变多了」这件事增量游标本来就会拉到，摘要不必再管。

`ArticleDirectoryDigest` 仍是 `条数-最大号`（同一个毛病），但那是既有实现，
改动要单独走一次公众号回归，本版不动它 —— 已在函数注释里标出来。

**教训**：把「最大值」放进对账摘要，等于把「每次写入」都变成「需要对账」。
摘要要只覆盖增量看不到的那一类变化。

## v0.35.2 — 2026-11-11

**性质：v0.35.x 的第二个真跑才暴露的错。无迁移。服务端一行修复 + 一条新断言。**

现象：n1 日志里出现 `联邦：朋友圈已同步 node=n0 pulled=1991 cursor=0`，
而 n0 上总共只有 9 条事件。数据确实同步过去了，但**每轮都从 0 重拉 200 页**
（`maxMomentPagesPerPeer` 的上限），一模一样的事件重放 1991 次，游标最后存回 0。
外面完全看不出来 —— 只看得出「同步很忙」。

根因是我自己写的重拉判据：

```go
if restartPage { ... }        // 想写这个
if restarted && cursor == 0 { continue }   // 实际写的
```

`cursor` 要到本页末尾才更新。摘要漂移分支把 `cursor` 置 0 并 `continue` 之后，
下一页走到这个判断时 `cursor` 仍然是 0 → 再次 `continue` → 死循环到页数上限。
改成显式的 `restartPage` 标志，只在「写入失败、要作废本页」时置位。

**同时补了两道闸**：
1. 同一个 `since` 被请求超过两次即中止本轮（第一次是正常的全量重拉，第三次就是游标在打转）。
2. `qa-v035.py` 新增项 21：**看游标有没有推进**。只看「副本在不在」永远发现不了这种 bug，
   因为副本确实都在。

**教训**：「同步成功」这个判据不够。要同时看「同步的量」与「进度有没有真的前进」——
一个每轮从零重来的同步器，从外面看和正常的一模一样。

## v0.35.1 — 2026-11-11

**性质：v0.35.0 首发即中的一处真库错误。无迁移。服务端一行修复。**

`GET /api/v1/federation/moments` 在 n0 上稳定 500，日志是：

```
federation: list moments failed  err="scan moment event: can't scan into dest[2]
(col: ref_b): cannot scan NULL into *int64"
```

根因：目录游标把三类事件 UNION 在一起，动态与评论那两段的第二个键是
`NULL::bigint`（它们不像点赞那样有 `(moment_id, account_id)` 复合键），
扫进 `int64` 直接失败。修法是外层 `COALESCE(ref_b, 0)`。

**为什么单测抓不到**：这是「SQL 结果的形状」问题，不是逻辑问题 ——
不连库的测试只能钉住「函数被调用了」，钉不住「这一列在某些分支是 NULL」。
现象也有欺骗性：n0 侧只有一行 ERROR，n1 侧表现成「朋友圈同步失败 500」，
看上去像接收端的问题。**上线后必须真打接口**，这条又添一个例证。

## v0.35.0 — 2026-11-11

**性质：P5-4 收尾。新增迁移 `0035_moments_fed.sql`。服务端 + 前端零改动。**

v0.34.0 让私聊、头像、封面、图片字节各存了全网一份，唯独朋友圈四张表
一条都不过去 —— 那台机器一挂，所有动态、评论、点赞就只剩一份。本版补上。

**核心决定：三张表共用**一个**事件号序列。**

发动态、写评论、点赞各是不同表，却要在对端按**发生顺序**重放（评论与点赞
都有指向 `moments` 的外键，顺序颠倒直接 23503）。三个独立序列会给出三条
互不可比的游标，翻页时无法判断「下一个事件落在哪张表里」。共享序列让
`fed_seq` 成为全局单调的事件号，一条游标按序穿起三类事件。

**第二个决定：取消赞不再硬删，改为留墓碑（`removed_at`）。**

这是本版唯一一处改动既有语义的地方。原实现是 `DELETE FROM moment_likes`，
被删掉的行永远不会出现在任何一页增量里 —— 对端会一直显示那个赞，
而且两边都不报错。改成置 `removed_at` 后墓碑继续参与编号，读路径过滤即可。
自增 id 排序也顺带换掉了（`ListMomentComments` 改用 `created_at`）：
副本的 id 是本地 BIGSERIAL，跨节点重放时「后写的评论」可能排到前面。

**归属判定看 `origin_node`，不看 `fed_seq`。** 各机序号互不可比，n0 的 100
与 n1 的 100 毫无关系。规则只有一条：`ON CONFLICT ... DO UPDATE
WHERE xxx.origin_node IS NOT NULL` —— 本机自己产生的行（`origin_node IS NULL`）
任何远端副本都改不动。少了这个 WHERE，一台机器上的旧副本会把用户刚发的
正文盖回去，两边都不报错。

**存量数据的两处补救：**
- 迁移里按 动态 → 评论 → 点赞 的顺序补 `fed_seq`（父行必须在前）。
- `RepairMomentHomeNode` 在启动时把 n1 上「归属号还是默认 0」的存量行
  改成自己的节点号。不做这一步，n1 的行既不会被本机声明、又会被对端按
  越权拒收 —— 一条都同步不出去，且不报错。

**新增端点** `GET /api/v1/federation/moments?since=&limit=`：一页里三类事件
混排，返回**解密后正文**（接收端用自己的 KEK 重加密落库，密文不跨机器搬）。
图片只传元数据，字节交给 v0.34.0 的 `RunReplicator` 懒拉回源。

验收：`deploy/qa-v035.py`。

## v0.34.1 — 2026-11-11

**性质：只改验收脚本。服务端零改动，不需要重新部署。**

`qa-v034.py` 三次真跑踩出来的三处「脚本自己制造的红」，每一处都长得像功能故障：

1. **`raw_get` 把异常字符串当字节返回**。隧道抖一下，函数返回
   `(0, b"<urlopen error ...>")`，调用方拿这段文字算 sha256 去比对，
   结论是「两台机器的头像字节不一致」—— 而两台磁盘上的文件 md5 完全相同
   （我用一次性诊断脚本逐字节比对过）。修法：失败回 `(0, b"")`，并且
   **基准样本必须先确认状态码 200 再算 sha**（新增项 5b 专钉这件事）。
2. **会话 token 不能跨节点用**。头像那条断言原先用 alice 在 n0 的 token 去
   请求 n1，拿到 401 —— 红的是断言，不是复制。改用 n1 签发的 token。
3. **上传没有重试**。cpolar 偶发 TLS EOF，一次抖动会让后面所有依赖它的断言
   一起红。上传补到 5 次、退避递增；`raw_get` 同样补重试。

另外账号名改成每轮带时间后缀（`qa_r0_alice_<ts>`）：固定名字会撞上
「上一轮的对象文件还在磁盘、`purge()` 只删库里的行」这种跨轮残留。

## v0.34.0 — 2026-11-11

**性质：P5-4 全网复制。无迁移（复用既有表）。服务端 + 验收脚本。**

用户原话：

> 「都不在那个服务器上也要备份。所有的账号头像资料必须所有服务器都一样，
> 我要的是一台服务器挂掉，资料一个字都不能丢。」

在此之前，联邦只保证「**用到时**能拿到」：私聊按参与者定向下发、头像只同步对象键、
图片只同步元数据然后懒拉。三条的共同点是——源节点在线时一切正常，**源节点一挂就永久 404**。
而「一台机器挂掉不丢东西」要求的恰恰是：在它挂之前就把东西搬走。

### 1. 私聊副本：双方都不在本节点也要落库

`federation_msg.go` 的 direct 分支原先对「接收者不住在本节点」回 `409 unknown_peer`。
那条判断站得住脚（本节点不该替别人的私聊做主），但带来一个不能接受的后果：
**两个都在 n0 的用户之间的私聊，n1 上一行都没有** —— n0 的盘坏了，这段历史永久消失。

改成落一份副本（`replica`）：

- **为什么不算越权**：发送者必须属于签名节点（④ 已验），会话键必须是发送者与接收者
  之间的那一个（已验）。两条合起来，一台节点只可能写入「它自己的用户参与的会话」。
- **副本路径跳过好友校验**：副本是归档，没有人收到通知、不影响任何界面；
  而好友表是按节点全量拉的、与目录分开，拿它当闸门会让备份时有时无。
  真正的闸门是「谁签的名」。
- **副本不发通知**（`recipients` 为空）—— 给空列表排一次 Web Push 只是白过滤一遍。

### 2. 账号媒体：头像 / 封面字节复制到所有节点

`accounts.avatar_object` 只是对象键，字节在归属节点磁盘上。新增：

- S2S 取数端点 `GET /api/v1/federation/accountmedia/{account_id}/{kind}/{object_key}`
  （`kind ∈ avatar|cover`，节点级签名鉴权，返回**原始字节**不重新编码）。
  按「键」而不是按「人」取：拉取途中用户换了头像，按人取会得到一份键与字节对不上的
  副本 —— 文件永久错位，表象是「头像偶尔变成别人的」。
- `federation.Client.FetchAccountMedia`。
- `internal/httpapi/replicator.go`：每 30 秒一轮，把邻居账号的头像/封面拉到本机；
  头像同时补一行 `avatars`（`handleGetAvatar` 靠它找路径）。

**不新增「已复制」表**：判据是「文件在不在 + avatars 行在不在」。记账做不到
「文件被误删、换盘、快照没带全，下一轮自动补回来」，反而会记住一个假的完成状态。

### 3. 图片字节：从懒拉改成主动补齐

`storage_path = ''` 的行每轮补 20 张，复用懒拉那条路径（`fetchBlobIntoLocal`）——
它已经做了摘要校验、本机 KEK 重新加密、失败不写盘三件事。再写一份「主动复制专用」
的取数逻辑，等于让同一个不变量有两个实现，早晚有一个忘了校验摘要。

### 4. 为什么「判死」与「复制」不冲突

v0.33.1 给 outbox 加了「对端明确拒收就判死」。这一版让 `unknown_peer` 不再发生，
于是历史那 92 行判死记录可以靠**补推**（`BackfillMessageOutbox` 会清 `dead_at`）
救回来 —— 部署后需要手动跑一次补推，旧消息才会补到邻居上。

## v0.33.1 — 2026-11-11

**性质：修 bug。迁移 `0034`（`federation_outbox` 增加 `dead_at`）。服务端 + 验收脚本，无前端改动。**

### 事故

`qa-v029.py` 项 10「出站队列没有积压」在 v0.33.0 上线后跑出 **92**，明细一行：

```
92 | 2026-11-10 23:17:54 | attempts=10 | 409 {"code":"unknown_peer","message":"接收者不属于本节点"}
```

不是偶发延迟，是**永久积压**：那批行每 5 分钟被重新派发一次，每次都被同一句话拒绝，
永不离开队列。成因是两件都「没错」的事凑在一起：

1. v0.32.0 起消息**广播给所有邻居**（要让「换一台登录也看到全部」成立）；
2. 接收端对**私聊**坚持「接收者必须住在本节点」（不能替别人的私聊做主）。

于是「两个都在 n0 的用户之间的私聊」投到 n1，必然 409。广播对、拒绝也对，
错的是**被拒绝之后不肯认账**。

### 根因：注释写了、代码没做

`fedsync/outbox.go` 文件头第 2 条规则从 v0.24.0 就写着「永久失败不重试」，
实现却是 `next = maxOutboxBackoff` —— 只是把重试推迟了 5 分钟。
既有单测 `TestS2SErrorRetryable` 一直通过，因为它测的是**判据**
（4xx 该不该重试），没人测**拿到判据之后干了什么**。

后果不止是浪费：运维面板上的「积压」变成一串永不归零的数字，人一旦习惯忽略它，
真正的积压就再也看不见了。

### 修法

- **第三种终态**：`dead_at`（迁移 0034）。判死时 `done_at` 与 `dead_at` 同时置位，
  于是所有既有 `WHERE done_at IS NULL` 查询不用改一行；`last_error` 保留原始报文。
- **判据抽成纯函数** `outboxOutcome(err, attempts) (dead, retryAfter)`，单测直接钉
  「这条失败最终会不会从队列里消失」，9 个用例（含 401 时钟漂移、429 限流、
  网络错误都必须留在重试队伍里 —— 判死等于把「对端重启一次」变成「消息永久丢失」）。
- **补推要能救回判死的行**：`BackfillMessageOutbox` 的 `DO UPDATE` 同步清 `dead_at`，
  否则一行会同时是「待发」和「判死」。
- **回填**：迁移里把历史上已经被 400/403/409 拒绝过的行一次判死；
  5xx / 401 / 网络错误一律不动（它们还有救）。

### 顺带修掉的假红

`qa-v032.py` 项 0 把版本钉死成 `v0.32.x`，v0.33.0 一上线就红。
改成按数字比较「不低于 v0.32.0」——那项验收测的是补推与降级，
从 v0.32.0 起没再变过，与当前小版本号无关。写死的断言等于每发一版制造一条假故障，
而假故障多了真故障就没人看了。

## v0.33.0 — 2026-11-11

**性质：P5-3 公众号。迁移 `0033`（新表 articles / article_images + 联邦游标列 + 审计白名单）。**

用户原话：「要实现一个可以写类似微信公众号的功能……用来写文章，记日记等，全体会员都能看到，
文件为 md 格式，编辑器要所见即所得，包含所有 md 的语法。」以及「3. 公众号赶紧做好。
展示方式跟微信一样。」

### 做了什么

- **文章本体**：`articles`（标题 / 摘要 / 正文三段**分别加密**落库，AAD 绑
  `article:<id>:<field>`）。正文存的是 **Markdown 源文**，不是渲染后的 HTML ——
  存 HTML 就锁死了渲染器，以后改字号换主题都得重写存量数据。
- **可见性**：`published` 全体会员可见、`draft` 只有作者、`taken_down` 作者 + 管理员。
  统一 404 而不是 403：说「存在但你不能看」等于承认了草稿/下架文章的存在。
- **治理**：任何人可写，只有 admin 能下架/恢复（`POST /articles/{id}/takedown`，
  写 `article_takedown` / `article_restore` 审计）。下架**不删除**——作者能看到
  「已下架」并修改，否则他只会重发一遍。
- **图片**：与朋友圈同一套加密管线，归属键 `a:<作者>`，一篇最多 30 张；
  `CanAccessImageBlob` 增加文章分支（已发布 → 全体会员；草稿/下架 → 作者 + admin）。
  正文里写 `![](/api/v1/images/<blob_id>)`，取图带 Bearer，token 不进 URL。
- **跨节点**：`GET /federation/articles` 增量声明（四头签名）+ `fedsync` 拉取循环。
  **传输的是明文、落盘是本机密文**——各机 KEK 不同，搬密文必然解不开。
  图片只同步元数据，字节在 n1 首次打开时才回源（复用 v0.27.0 的懒拉）。
  文章的删除是软删，所以**故意不做**房间那套「删除对账」，少一套能误删的代码。
- **前端**：`发现 → 公众号`。列表是微信「订阅号消息」版式（标题 + 摘要 + 右封面），
  阅读页 17px/1.75 行高、图片满宽，编辑器为**桌面左右分屏 / 手机编辑-预览切换**。
  三页全部 `React.lazy` 懒加载，不拖首屏。

### 关于编辑器的一个明确取舍

要求里写的是「所见即所得」。真正的 WYSIWYG markdown 编辑器（Vditor / TipTap 系）
我实测装过：静态资源 23MB、运行时还要按需加载子模块，且普遍要求 ES2020 +
ResizeObserver —— 与本项目「代码必须兼容所有手机浏览器（iOS 11 / Chromium 66）」的
铁律直接冲突。所以这一版是**零依赖分屏实时预览**：手机上写一段、切过去看一眼，
同样能确认排版，代价是零。渲染器自带（`web/src/markdown.tsx`，覆盖标题/粗斜体/
删除线/行内与围栏代码/引用/有序无序任务列表/表格/链接/图片/分隔线/转义），
产出 React 元素而非 HTML 字符串，天然没有 XSS 口子。
**如果他坚持要 WYSIWYG，换一个编辑器组件即可，数据格式与接口都不用动。**

### 验收

`deploy/qa-v033.py`（17 项）：n0 发文 → n1 列表与详情都能看到且正文逐字一致 →
n1 首次读图触发回源并落密文；草稿别人 404；非作者改被拒；管理员下架后读者 404、
作者仍可见、审计留痕；恢复后读者又能读；作者删除后自己也读不到。

## v0.32.1 — 2026-11-11

**性质：修 v0.32.0 的「补推是空操作」。只有一处 SQL，无迁移、无前端改动。**

v0.32.0 的历史补推写的是 `ON CONFLICT DO NOTHING`，而出站队列**成功后不删行**
（只写 `done_at` 留痕）。于是对一台「本来收到过、后来历史没了」的机器：
队列行早就 `done_at` 非空 → 补推插入 0 行 → 接口返回 200、管理页显示成功、
对端依旧空白。**一个完全由「成功的空操作」构成的假修复** —— 用户看到的现象
（登录阿里云历史为空）会一字不变地留在那里。

改成 `DO UPDATE SET done_at=NULL, attempts=0 WHERE done_at IS NOT NULL`：
已完成的重新排队，未完成的不动（它们本来就在等重试）。接收端是
`ON CONFLICT (message_id) DO NOTHING`，重发多少次也只落一行，所以重发安全；
漏发没有兜底，重发有。

`deploy/qa-v032.py` 同步改成**先删掉对端那份历史再补推、并在 120 秒内等到
那一行真的回来**；只断言「接口 200」的写法正是当初放过这个 bug 的原因。
顺带修脚本自身在准备阶段的崩溃：造好友关系前必须等账号同步到两台机器
（目录同步是异步的，`friendships.friend_id` 是同步外键），否则脚本会
23503 崩在 `befriend()`，看起来像广播功能坏了。

## v0.32.0 — 2026-11-10

**性质：P5「加入即降级 + 内容全网同一份」。迁移 `0032`（只扩审计动作白名单，无表结构变更）。**

用户报的原始现象：「加入联邦的服务器对外看起来如同一台机器……现在我登录阿里云发现
聊天记录啥的都没有」。根因不是显示问题，是**投递模型**：v0.31.0 及以前消息只发给
「参与者所在的节点」，所以换一个域名登录，那台机器上根本没有这条消息。

### 变了什么

- **消息广播给所有邻居**（不再按参与者归属定向扇出）。每条消息多存 N-1 份密文，
  换来「任何一台机器都能回答任何一次登录」—— 这是明确的产品选择（D-P5-2）。
- **撤回同样广播**：副本现在存在于每台机器上，只通知参与者所在节点会留下
  若干台仍显示原文的机器，而用户以为撤回是全网生效的。
- **历史补推**：`POST /admin/federation/backfill` 把本节点原创的消息排进所有邻居的
  出站队列（复用重试/退避/幂等，不新开分发链路）。只推 `origin_node` 为自己的，
  并且跳过已撤回的。
- **加入即降级**：`POST /federation/demote-admins`。请求方只说「这个节点加入了」，
  **降谁由接收方自己算** —— 账号的归属节点才知道谁是谁，在别人机器上改 replica
  下一轮同步就被盖回去（现象是「降级成功两分钟又变回管理员」）。
  只有本网络签发节点能提这个要求。加入节点时自动调一次，失败不阻断加入
  （时序问题不该升级成功能不可用），并在管理页给「降级该节点的管理员」补做入口。
- **迁移 0032**：审计白名单加 `node_demote_admins` / `message_backfill`。

### 加密范围收窄（按用户 2026-11-10 23:01 的指示）

只加密**内容**：聊天（文字 + 图片）、朋友圈（文字 + 图片）、公众号（文字 + 图片）。
群名、群说明、群公告、昵称、头像、用户名**保持明文**——它们不是「内容」，
而加密它们会连带牺牲群搜索、昵称搜索与登录（只能全表扫）。
现状已满足前两项（v0.9 起就是密文落库），公众号随 P5-3 一并使用同一套密码器。

### 验收

`deploy/qa-v032.py`：n0 发一条消息 → n1 在数秒内出现同一条（含群消息）；
补推接口把历史排进队列且对端真的收到；降级接口把 n1 的管理员变成 user 且
n1 不能反过来降级 n0；非签发节点调降级接口 403。
回归：`qa-v031.py`（治理）、`qa-v030.py`、`qa-v029.py`、`qa-fed-cross.py`。

## v0.31.0 — 2026-11-10

**性质：P5-1「联邦主机由管理员统一设置、一处变更立即全网生效」。无迁移、无表结构变更。**

v0.30.0 及以前，清单虽然要签名，但**任何节点**的管理员都能签一版新 rev 发出去，
对端只要「签发者在当前清单里」就采纳。也就是说「统一设置」在协议层并不存在：
n1 的管理员照样能改全网的主机名单，只是没人这么干过。这一版把「谁能改」
写进被签名的内容，并把「多久传开」从 60 秒压到秒级。

### 变了什么

- **`federation.Manifest.authority`**：唯一签发节点 + 公钥。规范化串里
  **只在声明了签发权时才多一行** —— 无条件加一行会让 v0.30.0 签的清单全部验不过，
  两台机器互相不认，而升级动作看起来完全成功。
- **`federation.ValidateUpgrade`**：唯一的信任判据。轮询采纳（`fedsync.AdoptManifest`）
  与推送落地（`POST /federation/manifest/apply`）都走它 —— 两条路各写一套判断，
  早晚会出现「推的收了、拉的拒了」。
- **单一签发权**：`publishManifest` 发现本地清单已有 authority 且不是自己 → 直接拒绝，
  不做「先改了再说」（改了会 rev+1，全网会把这份非法清单当成更新的版本）。
  兼容期（本地清单还没 authority）由本节点接管，只可能发生一次。
- **push 秒级生效**：发布成功后向所有邻居并发 `POST /federation/manifest/apply`
  （S2S 四头签名，单节点 6 秒超时）。失败不回滚 —— 清单已落库，推不出去只是慢一点，
  60 秒的轮询仍然兜底；回滚会把一次隧道抖动升级成「管理员的操作被撤销」。
- **热生效**：`currentManifest` 每次读库，邻居列表/公钥/选点策略下一个请求就换新，
  不需要重启。
- **管理界面**：非签发节点整页只读，并写明「本网络的联邦配置由 nX 统一管理」；
  按钮变灰的同时改文案，因为灰按钮不解释原因，管理员只会以为页面坏了。

### 三个「错了也不报错」的地方（都写成了断言）

1. **规范化串无条件输出 authority 行** → 旧清单全部验签失败，现象是「同步突然全停，
   日志只有一句清单不可信」。护栏：`manifest_test.go` 的 golden 串（不含 authority）
   必须逐字节不变。
2. **推送端只校验「签发者在清单里」** → 谁都能 push，统一治理形同虚设。
   护栏：`TestValidateUpgradeRejectsAuthoritySwap` / `...RejectsSelfAppointedAuthority`。
3. **改清单的入口漏了检查** → 某台机器悄悄还能改全网配置。护栏：扫源码断言
   `handleAdminAddNode` / `handleAdminRemoveNode` / `handleAdminPublishManifest`
   都调了 `requireAuthority`，且 add 的检查必须在对端探测**之前**（否则没权限的人
   要先等 20 秒）。

### 验收

`deploy/qa-v031.py`：n1 上发布必须 403 `not_authority`；n0 发布后 n1 在 5 秒内追平；
伪造签发权的清单必须被 403；回归 `qa-v030.py` / `qa-v029.py` / `qa-fed-cross.py`。

## v0.30.0 — 2026-11-10

**性质：补上 v0.29.0「镜像只读」留下的功能缺口 —— 群邀请跨节点。迁移 `0031`。**

v0.29.0 把「房间与成员表由归属节点整份覆盖」这条铁律贯彻到镜像节点上，顺手把
**邀请成员**这个入口也一起挡住了（否则镜像上发出的邀请被接受后，`room_members`
那一列下一轮就被抹掉，人会「加进去又消失」）。代价是一个在阿里云登录的群管理员
根本拉不了人 —— 他得跑到树莓派的域名下重登一次才能做这件事。

修法沿用同一条铁律，不引入反向写：

| 动作 | 权威位置 | 镜像节点怎么办 |
|---|---|---|
| 创建邀请 | 房间归属节点 | 用 S2S 签名把请求**转发**过去执行 |
| 接受 / 拒绝 | 房间归属节点 | 同上 |
| 查看待处理邀请 | 归属节点 | 邀请行随**房间目录单向复制**过来，本机就能看 |
| 实时提示 | 被邀请人所在节点 | 归属节点发一条 S2S 通知请对端点亮界面 |

### 变了什么

- **迁移 0031**：`room_invitations.home_node`（邀请的归属节点 = 房间的归属节点，
  存量按房间回填）；`room_invites_fed_bump_trg` 触发器让邀请变更顶起房间的 `fed_seq`。
- `EnsureGlobalIDBase` 白名单加 `room_invitations_id_seq`：邀请 id 也要带节点号高位，
  否则 n0 的第 7 条和 n1 的第 7 条撞号。
- `WireRoom.invitations`（只传 pending）；`UpsertRemoteRoom` 按房间整份替换 pending 邀请。
- 三条 S2S 端点：`room-invite` / `room-invite-handle` / `room-invite-notify`。
- 镜像节点上的邀请入口不再置灰；只读提示文案收窄到「群名 / 说明 / 公告 / 成员管理」。

### 三个"错了也不报错"的地方（这版最贵的部分）

1. **邀请变更不顶 `fed_seq`** → 增量里没有这个房间 → 镜像永远收不到邀请。
   现象是「在阿里云登录的人永远收不到邀请」，而两边日志干净、队列为空、健康检查全绿。
2. **复制时把 nil 当成空** → 一次旧版本对端同步就把镜像上所有待处理邀请清空。
   用户以为邀请被人撤回了，而且不会有人报障。所以 `invitations` 字段**不带 `omitempty`**。
3. **邀请序列没抬到 `node<<43`** → 跨节点邀请撞号互相覆盖，现象只是「某些邀请不见了」。

三条都写成了 `room_invite_fed_test.go` 的断言。

### 验收

`deploy/qa-v030.py`（21 项）：镜像节点发邀请 → 归属节点落库 → 复制回镜像 →
被邀请人在自己节点接受 → 群出现在他那边；反向（归属节点邀请住在镜像的人）同验。
另有两条安全断言：替别人发邀请、替别人接受，都必须被 `wrong_node` 拒掉。

## v0.29.1 — 2026-11-10

**性质：修 v0.29.0 引入的回归 —— 跨节点私聊全部投递失败。零迁移。**
这个 bug 只在真跑时暴露，而且**伪装成网络问题**：发送方一直重试、接收方一直 503，
两边日志里都没有一句"代码错了"。

### 根因：`NULLIF($6,0)` 把参数类型推断成了 int4

v0.29.0 为了让 `peer_id` / `room_id` 互斥（私聊一个、群聊另一个），把插入语句写成
`NULLIF($6,0)` / `NULLIF($15,0)`。pgx 会拿 `NULLIF` 里那个字面量 `0` 去推断参数类型 ——
推断成 **int4**。而全局 ID 是 `node_id<<43|seq`，n1 的账号号动辄 8.8e12，远超 int4 上限：

```
insert remote message: failed to encode args[5]: unable to encode 8796093022233
into binary format for int4 (OID 23): greater than maximum value for int4
```

于是接收方每条跨节点私聊都落库失败、回 503，发送方按"可重试"一直退避重发，
消息永远到不了。

**为什么群消息验收没抓到**：群消息的 `peer_id` 传的就是 0，0 装得进 int4，
而 `room_id` 是本节点小号段 —— 两条 NULLIF 恰好都不触发。一个"只坏了私聊"的 bug
在群消息刚上线的那一轮验收里完全隐形。

修法：`NULLIF($6::bigint,0)`，显式把类型钉死，并把这个坑写成注释留在语句上方。
**这类错误单测抓不到**（fake DB 不校验 OID），`TestOutboundKindFor` 之类只验逻辑，
只有真库真跑那一层才暴露 —— 正是"单测钉 SQL 形状、钉不到参数类型"的又一例。

## v0.29.0 — 2026-11-10

**性质：P4-2 收尾。群消息终于能跨节点。零迁移、零新表。**
此前跨节点可用的是登录、好友、私聊、图片、撤回、封禁、目录与房间目录同步；
群消息一直是单节点的 —— 群里只要有别人家的成员，他们就永远收不到，
而日志里只有一行"本版群消息不做跨节点扇出"。这一版把它做完。

### 一、群消息扇出：按成员归属节点分发

`remoteNodesOf` 把「本群成员」归约成「他们所属的、且不是本节点的那些节点」：
查不到归属的成员不发（猜一个节点号只会把消息塞给不该收的人）、按节点去重
（30 个人可能只来自 3 台机器）、排除本节点（本地成员由本地投递负责）。
一条群消息现在会产生 0～N 条出站任务，出站队列本来就支持多目标，未改表结构。

出站 `outboundKindFor` 从「只认 direct」放宽到 direct + room，判据显式按会话类型分岔：
群消息必须带 `room_id`（接收端靠它查本地群与成员），私聊必须带 `peer_id`。
**不看"哪个字段恰好非零"** —— 这个项目在"拿 0 当哨兵"上已经栽过九次。

撤回同样扇出，用**此刻**的成员表而不是发送那一刻的：撤回的语义是"让看到过的人都
看不到"，用旧名单会漏掉中途入群的人。

### 二、接收端：身份判据换成"本机成员表"

入站 `handleFederationMessage` 原来整段围绕 `peer_id` 写，只认私聊。现在按会话类型分岔：

- 私聊：接收者属于本节点、会话键是这两人之间的、**好友关系再判一次**（不变）；
- 群聊：`conversation_key` 必须等于 `r:<room_id>`、群必须在本节点存在、
  发送者必须是本机成员表里的成员、投递名单从 `ListRoomMemberIDs` 取。

🔴 **成员名单一律从本机查，绝不采信发送方附带的任何名单** —— 那等于让发送方决定
"这条消息该给谁看"。群不存在时返回 **503 而不是 404**：房间目录是分钟级复制，
比账号晚一轮是常态，4xx 会让对端把这条消息判成永久失败、再也不重发。

通知侧一并修正：群消息的推送标题用群名、正文前缀发信人、收件人是本机成员，
与本地发送路径同一口径 —— 否则同一条消息"从哪台机器发的"会决定锁屏上长什么样。

### 三、镜像节点只读：服务端拒绝 + 界面说明

群资料与成员表由归属节点整份复制过来（v0.28.0），本地那份是**只读镜像**，
在镜像上改会立刻被下一轮同步覆盖回去。v0.29.0 起：

- 服务端：`requireRoomHome` 守住改群资料 / 移除成员 / 转让 / 解散 / 设管理员 /
  换群头像 / 邀请成员七个入口，返回 403 `room_not_home` 并带上归属节点号。
  **必须在服务端拦**：界面置灰只是提示，接口是公开的，一次 POST 就能在只读镜像上
  留下一段注定被覆盖的改动。
- 界面：`RoomView` 新增 `is_home`（由服务端算好下发，前端不需要知道"我连的是哪台"——
  那件事在选点切换与会话交接之后会变，前端自己算必然有时机差）。非归属节点时
  群资料页顶部出一条说明，编辑入口与成员操作一并隐藏，聊天发图撤回不受影响。

### 四、修一个"改名后永远补不回来"的同步 bug

v0.28.3 真跑撞出来的：跨节点同名时同步器不覆盖也不改名，只报错跳过，
但**游标照常推进、摘要照存**。后果是那条账号被永久丢失 —— 增量永远看不到它，
摘要又等于对端当前摘要所以不会漂移、不会触发全量重拉，日志让人"改名后重试"
却根本没有重试入口。实测：在阿里云把 admin 改名 admin_ali 之后等了 20 分钟，
n0 的 account 1 依然不在 n1 上，两边账号集合永久不对称（手工把游标归零才补回来）。

修法：`peerProgressAfterRound` 抽出成纯函数并由单测钉住 —— 只要有账号被跳过，
游标压回 0、摘要清空，下一轮整份重拉。冲突没解决就每分钟重拉一次并继续报错
（它本来就是待人工处理的故障），改完名下一轮自动补上并恢复增量。
单测 `TestPeerProgressAfterRound` 与 `TestOutboundKindFor` 的新用例一起兜住回归。

### 五、部署

零迁移、零新表，二进制与前端都有改动（前端新增只读提示）。两节点均需：
新快照 + 本地编译 + 本机构建的 `web/dist` + 切软链改 env 重启。

## v0.28.3 — 2026-11-10

**性质：把 v0.28.2 漏掉的两处自检补齐。零 Go / 零前端 / 零迁移。**
v0.28.2 只改了 `check-live.sh` 与巡检脚本，但**开机自检 `check-autostart.sh`
当时没跟着改** —— 它是断电重启后唯一会被人跑的东西，漏了等于白装。

### 一、`check-autostart.sh` 新增 2b 节：隧道自愈定时器

v0.28.2 装上的 `watch-tunnel.timer` 现在也是「开机后必须自己起来」的一环，
而原来的自检只查 `postgresql / nginx / cpolar / dangerous` 四样，不看它。
它没起来 = 下次隧道断掉没人救，且**任何一项都不会报错**。

新增检查：`enabled` / `active` / 下次触发时刻 / `watch.log` 是否存在。
用 `systemctl list-unit-files` 判"装没装"，没装时给明确修复指引而不是静默跳过。

### 二、公网探活从「1 次 + 5 秒后重试」改成「3 次 + 区分 502/000」

v0.28.2 实测出 hairpin NAT 单次失败率 33%（全是 `000`、0.07s），
原来两次尝试仍有约 11% 概率假红。改成 3 次（≈3.6%），并且：

- `502/503/504` → **判失败**，这是「隧道真断了」的强信号；
- `000` 三次 → 只 `inf` 提示「多半是 hairpin，请从另一台机器复核」，**不计失败**。

理由与 `check-live.sh` 第 6 项一致：把不可靠探测点产生的噪声算进失败，
会让这条自检变成掷骰子，久而久之就没人看了。

### 三、部署

无代码改动，新快照沿用旧 `bin/` 与 `web/dist`，切软链 + 改 env 后重启。
因为 `VERSION` 变了，必须重启让 healthz 的 `version` 对齐，否则 `check-live.sh`
第 4 项会红 —— 而那正是它存在的意义。

## v0.28.2 — 2026-11-10

**性质：修公网 502（用户报障）。零 Go / 零前端改动，只动部署脚本与运维文档。
无新迁移。** 服务端二进制与 v0.28.1 完全相同。

### 一、现象：用户 502，本机全绿

用户报「HTTP 502 找不到服务器」。现场逐项核对：

| 看哪儿 | 结果 |
|---|---|
| 本机 nginx `127.0.0.1:8080` | **200** |
| 本机后端 `/healthz` | **200** |
| `dangerous` 服务 | active，当天没重启过 |
| cpolar 进程 | **活着**，从 11-07 06:27 起跑了 3 天 |
| 公网 | **502** |

也就是说：**没有任何监控口径会说"出事了"**。

### 二、根因：进程活着、隧道断了

cpolar 日志里当天 **43 次** `tunnel server control recovering from failure EOF`，
00:06 起就反复断，大部分自己连回来了，15:15 那次没连回来，云端遂判定隧道下线，
对外一律 502。

`cpolar.service` 原来是 `Restart=on-failure` —— 它只看进程退出码，而进程从来没退出。
**换任何 `Restart=` 策略都无效**，systemd 无从下手。这是「进程活着」的第二种形态：
不是进程死，是链路死。

顺带挖出第二个问题：`/var/log/cpolar/` **目录根本不存在**，而 unit 里写着
`-log=/var/log/cpolar/access.log`。目录缺失时 cpolar 不报错、直接不写日志 ——
日志空白了 3 天，事故排查时看起来像"什么都没有发生"。

### 三、修法

1. `deploy/watch-tunnel.sh` + `watch-tunnel.timer`（每 60s）：**从公网视角**探测
   `/healthz`，不健康就重启 cpolar。判据必须是公网，本机 `127.0.0.1:8080`
   在隧道全断时**依然 200**，测了也白测 —— 这次事故就是被这一点掩盖的。
2. `cpolar.service`：`Restart=on-failure` → `Restart=always` + `RestartSec=10`。
   它只管「进程真退出」那一路，与 timer 互补，**不能互相替代**。
3. 补建 `/var/log/cpolar/`（`nobody:nogroup`）。
4. `deploy/check-live.sh` 新增第 6 项「公网隧道」，**只警告不计失败** ——
   隧道是独立于本次部署的外部依赖，算进失败会让「部署是否完整」这个判据
   被不相干的故障污染，久而久之大家就学会"红了照发"。

### 四、装完几分钟就发现判据是错的（第二版）

第一版把所有非 200 都算失败、连续 2 轮就重启，结果 **15:25:09 误重启了一次**：
重启后 6 秒就 `Tunnel established`，日志里根本没有对应的断线。

实测出真相 —— 巡检跑在 Pi 上、探的是自己的公网域名，走 hairpin NAT：

```
Pi 连打自己的公网 healthz 30 次 → 10 次拿不到响应（33%）
                                  全部是 000，耗时仅 0.07 秒
同一时刻从 Mac 打 → healthz 12/12=200，根路径 6/6=200
```

`000 + 0.07s` 是**连接层直接失败**，与隧道死活无关，隧道好好的时候也这样。
33% 的单次失败率下「连续 2 轮失败」几分钟内必然凑齐 —— 等于装了个定时炸弹：
网络好的时候反复重启 cpolar，每次让真实用户断 6–30 秒。

第二版按**故障含义**分类，而不是按「不是 200 就算坏」：

- `502/503/504` = 边缘活着、隧道没连上 → **重启有用**，连续 2 轮即动手；
- `000/timeout` = 连边缘都没连上（hairpin / 本机出网 / 云端故障）→
  **重启本地进程修不了**，只记录，连续 15 轮才兜底一次。

单轮内探 3 次、间隔 2s，任意一次 200 即判健康。状态记 `"<502轮数> <连接层轮数>"`。

用假服务（只回 502）+ 关闭端口做判据桩，三个分支都验过：

```
A. 假 502 第 1 轮 → state=[1 0]            不重启
B. 假 502 第 2 轮 → state=[2 0] → 重启     cpolar ActiveEnterTimestamp 15:27:00 → 15:33:39
C. 关闭端口 3 轮  → [0 1][0 2][0 3]        全程不重启，lastrestart 始终为空
```

真实域名连跑 5 轮全部静默通过（33% 抖动下没被误判）。

### 五、🔴 装 unit 时把 sudo 密码写进了文件正文

用「密码 + heredoc 同流」的写法（上一条事故教的：分成两步会写出空文件），
正文是写进去了，**密码也跟着成了第一行**：

```
/etc/systemd/system/watch-tunnel.service
108814875            ← 这一行
[Unit]
Description=...
```

systemd 会忽略第一个 `[Unit]` 之前的任何内容，所以**服务照常运行、不报错、
不告警**，而这两个文件是 644 —— 密码明文摊在系统目录里。发现于核对 md5 时。

已 `sed -i '1d'` 删掉并 `daemon-reload`，全机扫描 `/etc/systemd` + `/usr/local/bin`
无残留。运维文档里加了装完必查：

```bash
head -1 /etc/systemd/system/watch-tunnel.service   # 必须是 [Unit]
```

### 六、部署

零代码改动，但快照要带上新的 `deploy/`，否则下次换服务器又回到裸奔。
Pi 侧新 release 目录 = 快照 + 沿用旧 `bin/` + 沿用旧 `web/dist`，切软链后重启。

自检：`check-live.sh` 前五项全绿；公网从 Mac 侧 14/14 = 200，`database=up`。

## v0.28.1 — 2026-11-10

**性质：修 v0.28.0 里由真跑双节点撞出来的两个缺陷。服务端改动，需部署 Pi；前端零改动。
无新迁移。** 由 `deploy/qa-v028.py` 的第 3c / 4 项撞出来。

### 一、群目录一条都同步不过来（23502）

```
n1: level=WARN msg=联邦：房间目录同步失败 node=n0
    err="写入房间 2 失败：upsert remote room 2: ERROR: null value in column
         \"avatar_object\" of relation \"rooms\" violates not-null constraint (SQLSTATE 23502)"
```

`upsertRemoteRoomSQL` 把 `avatar_object` 写成了 `NULLIF($4,'')`。
我按「可空列」处理了，但它从 0007 起就是 `TEXT NOT NULL DEFAULT ''` ——
空串是它的**合法值**，转成 NULL 直接撞 NOT NULL。

后果不是「某几个群没同步」，是**整页同步每次都在第一个群上失败**：
房间落不进去 → 事务回滚 → 游标不推进 → 十秒后再来一次，永远原地打转。
而 n0 侧一切正常（群建好了、成员也在），只有 n1 的 `rooms` 表是空的。

`description` / `announcement` 同样是 `NOT NULL DEFAULT ''`（0007 / 0015），
只是恰好没被 NULLIF 碰到。

**单测当时还把这个错钉成了"正确"**：`TestUpsertRemoteRoomSQLGuardsHomeNode`
里写着「必须 `NULLIF($4,'')`，否则有没有头像永远判真」——那句理由是我编的。
现在反过来钉：这几个字段只能原样写进去，出现任何 `NULLIF($n` 就红。

### 二、建房返回体没有 `home_node`

`viewRoom` 没带这个字段，而下一小节的「非归属节点只读」要靠它决定是否置灰。
没有它，前端就只能靠"改一下看看会不会被覆盖"来判断 ——
用户会看到"改成功了"，十几秒后又变回去，中间没有任何提示。

加进 `view.RoomView`，用字符串 `"n0"` 而不是数字：与清单、`/federation/status`
里的节点号同一个表示法，前端要拿它跟「当前连的是哪台」比较。

### 为什么 v0.28.0 的单测没抓到

单测钉的是 SQL 的**形状**（有没有守卫、占位符个数对不对），
钉不到「列是不是 NOT NULL」。这类错误的唯一可靠防线是**真库**：
`deploy/qa-v028.py` 一起就是双节点真跑，第 4 项第一轮就红。

反过来说：如果只跑单测就宣布完成，这个版本上线后表现是
「群在 n0 建好了，n1 上永远看不到，日志里每十秒一行 23502」——
而这行日志藏在 n1 的 journal 里，n0 上的人根本不会去看。

## v0.28.0 — 2026-11-10

**性质：P4-2 第三段第一小节「房间目录跨节点复制」。服务端 + 迁移，需部署 Pi；
前端零改动。新迁移 `0030_room_directory.sql`，下一个编号 0031。**

群消息要跨节点，光扇消息是不够的：对面那台机器上没有这个房间、没有成员表，
消息落了库也渲染不出会话、算不出未读、判不出权限。所以**先复制目录，再谈消息**。

### 做了什么

1. **`rooms.home_node`** —— 房间的归属节点。只有它能改群资料 / 加人踢人 / 解散，
   其余节点持只读副本。这一列是「只读 + 提示」那个产品决策的落地前提。
2. **`rooms.fed_seq` + 触发器件** —— 房间变更序号，对端按它增量拉取。
   与 `accounts.fed_seq` 同一套做法（触发器维护，任何字段变化都涨号）。
3. **成员变更顶起父房间序号** —— `room_members` 的 AFTER 触发器。
   少了这一段，「踢人」不会让房间那一行发生任何变化，`fed_seq` 不动、
   对端永远拉不到新成员表：**被踢的人还在群里收消息**，而两边界面都正常。
   这是本段最容易漏的一处。
4. **`federation_peers.room_cursor / room_digest`** —— 第二套游标。
   与账号目录分开：混用一套会让「房间同步炸了」把账号目录一起卡住，
   而账号目录是登录的前提。
5. **`GET /api/v1/federation/rooms`** —— 声明端点，签名 + 同 realm，一页带完整成员表。
6. **`fedsync.syncRooms`** —— 拉取编排，完整复刻账号目录那套
   「声明集合在翻页循环外 / 只在最后一页置 complete / 只有 `full && complete` 才对账」。

### 🔴 房间号从本版起是全局 ID

`rooms.id` 在此之前是**纯自增**（BIGSERIAL）：n0 的第 5 个群和 n1 的第 5 个群
都叫 5。单节点部署下这没有问题，而跨节点复制靠 id 认房间 —— 撞号就是
「两个不相干的群被当成同一个」。所以建房改成
`id = (node_id << 43) | nextval('rooms_id_seq')`，与账号/消息同一套全局 ID 规则。

n0 的节点号**是 0**，于是 `0<<43 | seq == seq`：存量房间一个都不用改，
行为也不变。迁移里另有一句按 `id >> 43` 纠正 `home_node` 的语句，
给「节点号 > 0 且在本版之前建过群」的环境兜底（本项目没有这种环境）。

### 三处刻意的取舍

- **成员表整份替换，不做增量。** 一个群最多 2000 人，整份几百 KB；换成增量
  就要记「谁在第几版被踢了」，而这类账一旦错位，表现就是「被踢的人还在收消息」。
- **对账的删除是软删**（`status='dissolved'`），不物理删。本地还挂着这些群的
  历史消息，物理删要么被 `messages.room_id` 的外键拦住，要么级联删掉一大片
  别人的聊天记录。软删可逆，判错了能捞回来。
- **`Members == nil` 与 `Members == []` 严格区分。** nil 是「对端没告诉我们」
  → 一个字都不动；`[]` 是「这个群确实没人」→ 整份清空。混为一谈的后果是
  一次字段缺失的同步把所有群的成员删光，群里的人全部失去收发权限，
  而日志里一行都没有（DELETE 成功、循环 0 次、看起来一切正常）。

### 一个 2000 次写放大的坑

`room_members` 的 AFTER 触发器每次变更都会 UPDATE 一次父房间的 `fed_seq`。
复制一个 2000 人的群 = 2000 行成员写入 = 2000 次对**同一行**的 UPDATE。
在树莓派上足以把一次目录同步拖成几十秒，而这个号对副本毫无意义
（副本的 `fed_seq` 永远不会被任何人读取）。

解法：`UpsertRemoteRoom` 的事务里 `SET LOCAL dangerous.fed_replica = 'on'`，
触发器见到它就返回。不用 `session_replication_role`（需要超级用户），
也不用知道本节点号（只看「这次写入是不是复制来的」）。

### 未做（下一小节）

- **群消息扇出**：`outboundKindFor` 支持 `r:` 会话、`enqueueFederationMessage`
  改多目标（成员 `home_node` 去重）、入站 ② 放开 room 并校验成员身份、
  删掉 `warnRemoteRoomMembers`。
- **UI 只读态**：非归属节点的群操作置灰 + 提示「群资料需在归属服务器修改」。

## v0.27.1 — 2026-11-10

**性质：修 v0.24.0 起就存在的联邦好友对账时序缺陷。服务端改动，需部署 Pi；前端零改动。
无新迁移。** 由 v0.27.0 的双节点图片验收（`deploy/qa-v027.py` 第 6 项）撞出来。

### 现象

跨节点加好友，B 点了「同意」，A 立刻发第一条消息 —— 消息**永久丢失**：

```
n0: level=WARN msg=联邦：消息投递失败 node=1 kind=message attempts=1 permanent=true
    err="s2s: /api/v1/federation/message 返回 403: not_friend「双方不是好友」"
n1: level=INFO msg=联邦：对端已解除的好友关系，本地副本已删除 node=n0 pruned=1
```

界面上 A 显示「已发送」，B 什么也收不到；两边日志里只有一行 warn。
等十秒再发就好了，所以这类问题极难被用户说清楚。

### 成因是一段时序，不是数据不一致

1. n1 上 B 点「同意」→ `AcceptFriendRequest` 立刻写**双向两行**：
   `bob→alice`（自己的）与 `alice→bob`（镜像，给接收端第 ⑥ 步校验用）；
2. n1 把 accept 事件推给 n0，n0 落 `a→b` 要一两秒（outbox 2 秒一轮，
   失败还要 5 分钟退避）；
3. 这中间的某个同步周期，n1 去拉 n0 的 `friendships`，n0 还没有 `a→b`；
4. `PruneRemoteFriendships` 的范围是「owner 属于对端」，于是把刚写的镜像行
   当成「对端已解除」删掉了；
5. A 的消息此刻到达 n1 → ⑥ `AreFriends(a,b)` 为假 → **403 not_friend**，
   而 403 是永久失败，n0 的 outbox 不再重发。

### 修法

对账加一条守卫：**本地反向那一行仍然 `active` 时，不许删这条副本。**

```sql
AND NOT EXISTS (
    SELECT 1 FROM friendships rev
     WHERE rev.owner_id = f.friend_id
       AND rev.friend_id = f.owner_id
       AND rev.status = 'active')
```

判据选「反向关系状态」而不是「行是不是刚建的」：前者与同步间隔、重试退避、
两台机器的时钟全都无关，而且自愈 —— 真解除时反向行先变 `dissolved`，
守卫随之失效，下一轮照删不误。时间窗口（`created_at > now() - 10min`）看着更简单，
但它把「多慢算慢」写死进 SQL，退避一拉长就又漏。

守卫钉在 `TestPruneKeepsFreshlyAcceptedMirror`：两条独立的 `NOT EXISTS`、
反向键序、只看 `active`、且**不许**出现 `created_at` / `interval`。

### 为什么 v0.24.0 的验收没抓到

`qa-v024.py` 从「同意」到「发第一条消息」之间还有两步（取收件箱、等好友关系
两边都在），总共十几秒 —— 恰好躲过了那个窗口。只有这次「加完好友立刻发一张图」
才把窗口压到一两秒以内。

## v0.27.0 — 2026-11-10

**性质：P4-2 第 2 项。图片跨节点（懒回源）。服务端改动，需部署 Pi；前端零改动。
新迁移 `0029_blob_origin.sql`。**

### 现象（v0.26.3 之前）

跨节点只能发文字。发图片会被**直接拒掉**：

```
POST /messages → 400 cross_node_image_unsupported「图片暂不支持跨服务器发送」
```

拒绝是对的（比让用户看到一张永远转圈的图强），但能力上确实是缺的。

### 两条错路，先排除掉

1. **随消息传字节**：一张 2MB 的图扇给 5 个节点，其中 4 个人根本不点开 ——
   拿隧道带宽当免费资源。
2. **搬密文**：各节点 `DANGEROUS_MSG_KEK` 各不相同，n0 的密文到 n1 解不开。
   现象是「图片损坏」，真因是密钥不匹配 —— 这类错误最难查，因为日志全绿。

### 选定的做法：消息只带元数据，字节懒回源

```
消息同步：kind=image + {id,width,height,mime,size,sha256,expires_at}   ← 不带字节
用户点开：接收端 → GET /api/v1/federation/blobs/{id} → 源节点解密后传明文
          → 接收端用自己的 KEK 重新加密落盘 → 照常服务
```

- 新迁移把 `image_blobs` 分成两种行：`origin_node IS NULL` = 字节在本机（常态）；
  非空 = 只有元数据、需要回源。**用 NULL 而不是 0 表示「没有远端」** ——
  0 是合法节点号，这个项目里「拿 0 当哨兵」已经埋过六次。
- `MarkBlobFetched` 拉成功后把 `origin_node` 置回 NULL：`Remote()` 的判据是
  「origin_node 非空且不是本机」，留着会让每次查看都重新回源一次 ——
  一个只在跨节点图片上出现的流量放大器。出处改由 `fetched_at` 记录。
- TTL 取 `min(源 expires_at, now + 本机 ImageTTL)`，免得源已经删了、这边还挂着
  一条永远 404 的记录。
- 回源成功前先校验 SHA256：不对就不落盘。宁可这次看不到，也不把一张坏图
  固化成本地副本。

### 🔴 两条顺序约束（都写了守卫）

1. **先用户级鉴权，再回源。** 反过来的话，任何登录用户只要知道一个 blob_id
   就能让本节点替他去源节点要那张图 —— 等于一个免费的内网探测器，
   而且对端访问日志里记的是**本节点**发的，事后追不到是谁在试。
2. **源端先验签，再查库。** 反过来能靠 500/503 的差异探出「这台机器有没有这个 blob」。

### 信任模型的一次明确让步

源节点拿不到「谁在看」（请求者是节点不是人），所以回源端点是**节点级鉴权**：
同 realm、在清单内、未吊销、签名有效即可。用户级鉴权在接收端做
（成员/好友数据本地有副本，时序上还更新）。

这与「目录同步把密码哈希一起同步给所有节点」是同一级别信任，不新增风险面，
但**要写进隐私说明**：同 realm 的节点之间互信，不互信就不该组网。

### 失败语义

| 情况 | 状态码 | 是否缓存 |
|---|---|---|
| 源 404（过期 / 已清理 / 它也只有元数据） | 410 `image_expired` | 否 |
| 超时 / 连不上 / 源 5xx | 502 `blob_fetch_failed` | 否（下次点开再试） |
| 摘要不符 | 502 + warn | 否 |
| 本机既无文件也无出处 | 404 | — |

`ExpiredBlobs` 顺手加了「storage_path 非空」条件：远端占位行只有元数据，
拿空路径去删文件轻则刷日志、重则删到对象根目录。

### 守卫

- `store/blob_origin_test.go`：`Remote()` 对 n0（origin=0）的四种组合；
  `InsertRemoteImageBlob` 必须有 origin（在 pool 判空前判，否则库关着时验不出守卫）
- `httpapi/federation_blob_test.go`：两条顺序约束，扫源码
- `fedsync/outbox_test.go`：`outboundKindFor` 放行 image、拒绝「image 缺 blob」
  （到了对端只能显示空框，而发送方看起来已发出）
- 反向验证过：把 `CanAccessImageBlob` 换成放行，第一条守卫立刻红

### 未做

群消息跨节点（房间目录联邦，见下一版）；链式回源（A→B→C 会在环路里绕回来）。

## v0.26.3 — 2026-11-10

**性质：v0.26.2 的补丁。修「单节点时同步状态里 `peers` 字段整个消失」。
纯服务端改动，需部署 Pi；前端与迁移零改动。**

### 现象

v0.26.2 的 `deploy/qa-v0262.py` 跑出 **25/26**，红的那一项是：

```
FAIL 13. 结果里有 elapsed_ms / manifest_rev / peers
  → {..., 'pulled': 0, 'friends': 0}          ← 整个键都不在
```

`RunStatus.Peers` 带着 `json:"peers,omitempty"`。生产是单节点，没有对端，
对账结果为空切片，于是字段被省略。

### 为什么这不是小事

前端写的是 `(syncResult.peers || [])`，看起来无所谓。但它丢掉的是**歧义**：
「这个节点还没有对端」和「所有对端都失败了」在界面上变成同一个样子 ——
而这两种情况的处置完全相反（前者什么都不用做，后者要去看对端日志）。
一个字段的缺席，正好落在最需要区分的地方。

### 改法

去掉 `omitempty`，并让 `begin` / `finish` / `snapshot` 三处都显式给空数组：
**`peers` 永远是数组，从来没有「缺字段」这一档。**

### 守卫

`TestRunStatusAlwaysHasPeersKey` 钉的是**序列化后的 JSON 形状**，不是 Go 字段 ——
出问题的正是 tag，测字段名等于没测。三种状态（启动中 / 空闲 current / 最近一次 last）
都验，外加「有对端时不能把内容吞掉」。反向验证过：把 `omitempty` 加回去，立刻红。

## v0.26.2 — 2026-11-10

**性质：P4-2 第 1 项。强制同步接口改异步（202 + 轮询），并给「后台循环 vs 手动
同步」补上单飞闸门。服务端 + 前端都改，需部署 Pi。无新迁移。**

### 现象

`POST /api/v1/admin/federation/sync` 是**同步执行**的：请求进来，跑完一整轮
（先采纳清单、再逐个对端拉目录），再返回结果。而 `http.Server.WriteTimeout = 15s`。

生产只有 8 个账号，一轮几十毫秒，看不出问题。到了测试节点（600 个账号、跨页拉取）
就是：客户端 `Connection aborted`，浏览器 `network error`，**后台却已经把活干完了**。
管理员以为失败、再点一次，于是真的又跑一轮。

v0.26.1 的验收因此只能绕开这个响应：点一下就轮询数据库判断状态。等于这条接口的
返回值从来没被验过 —— 这也是它一直没被发现的原因。

### 改法

**POST 只负责下命令，GET 负责看进度。**

```
POST /api/v1/admin/federation/sync          → 202 {accepted, started, status}
GET  /api/v1/admin/federation/sync/status   → 200 {current, last}
```

`status` 里那次不是「现在」，而是**你应该等的那一轮**：已经有一轮在跑时 `started=false`，
返回的正是正在跑的那一轮，前端照它的 `generation` 等即可 —— 双击按钮不会变成两轮并发。

`generation` 单调递增，是轮询的唯一判据。不用 `started_at` 比较：同一毫秒内可能启动
两轮，时间戳分不开；也不能只看 `running` 变 false，那会被**上一轮**的 false 误判成本轮
已经结束（点得快就能撞上）。

### 单飞闸门（顺手修的既有隐患）

后台循环（默认 60s 一轮）与手点强制同步原本会同时跑：两边都在写 `federation_peers`
的游标、都在采纳清单。游标被后到的旧值盖回去就会重复拉取；清单可能同 rev 签两版。

现在两者共用 `fedsync.runner` 一把闸门：占不到就跳过（后台循环 60s 后还会再来，
不值得排队）。闸门抽成独立类型，与数据库无关 —— 并发两轮、generation 对不上、
状态不落地这三种错，单测里一秒复现，真跑起来却只是「进度条一直转」，没有报错。

### 审计

`federation_force_sync` 的写入时机从「响应前」挪到「这一轮结束时」：请求早已返回，
结果只能在后台落地。用独立 ctx（`r.Context()` 此刻已是取消态），5 秒上限。
`action` 名字没变，`admin_audit_action_check` 的 36 值白名单不需要改。

**这意味着：运行中被进程杀掉的那一轮不会留下审计行。** 结果本身也不可信
（`aborted=true` 会如实标出来）。

### 前端

`FederationNodesPage` 的「立即同步一次」改成：入队 → 每 800ms 轮询 → 最多等 120s。
按钮上显示「同步中… N 秒」。结果卡片多一行「合计」（耗时 + 是否采纳清单），
每个对端多显示好友关系条数。组件卸载后停止 setState（管理员点完就切页是常态）。

### 兼容性（故意不兼容）

POST 的响应**不再有** `pulled` / `peers` / `manifest_adopted`。旧前端会读成
undefined → 显示「没有新变更」，不报错但会骗人。前后端必须同批部署。

### 守卫

- `fedsync/status_test.go` 6 条：单飞、被挡时返回正在跑的 generation、finish 补齐
  Generation/StartedAt/ElapsedMS（调用方忘了填也照样对）、快照是副本、
  后台真的跑完并回调、nil 接收者不崩。
- `httpapi/fedsync_async_test.go`：扫源码断言 handler 里不许出现 `SyncNow(` /
  `AdoptManifest(`，必须 `StartAsync` + `StatusAccepted`，状态接口必须挂 admin 门。
  **反向验证过**：把 202 改成 200，这条立刻红。
- `deploy/qa-v0262.py` 26 项：202 而非 200、POST < 2s、响应里没有 pulled、
  generation 递增、6 次并发 POST 不重号、权限三档、**异步审计真的落库**。

### 已知仍未做

图片跨节点（blob 没有回源）、群消息跨节点（房间成员未联邦）、墓碑物理清理。

## v0.26.1 — 2026-11-10

**性质：v0.26.0 的补丁。修「非零节点上，查询参数里的实体 id 全部解析失败」。
纯服务端改动，需部署 Pi；前端零改动。无新迁移。**

### 现象

在 node_id > 0 的节点上打开任何私聊，**历史一片空白**：

```
GET /messages/history?conversation_type=direct&peer_id=8796093022233
→ 400 {"code":"bad_request","message":"缺少 peer_id"}
```

消息其实早已跨节点落库、正文也解得开 —— 只是查不出来。同一类请求还有
房间历史、消息翻页 `before`、朋友圈按 `author_id` 过滤与 `before` 翻页、
管理后台按 `account_id`/`room_id` 筛选、合规查看的 `before` 分页。

### 根因

`parseQueryInt` 带着一条 `n > 1<<31 → fallback` 的防溢出守卫。单机时代 id 是自增
小整数，这条守卫白给；联邦之后 id 是 `(node_id << 43) | seq`，**非零节点上的每一个
实体 id 都大于 1<<31**，于是全部解析成 0，handler 里既有的 `<= 0 → 400` 顺手接住。

**这是 v0.24.4 的同一个错误换了个入口**：那次修的是路径里的 id（`parsePathID`），
把 query 漏了。生产 n0 的 id 恰好很小（`0<<43|seq` = seq），所以本地怎么测都是绿的，
只有真的在 n1 上用才会露头。

### 修法

新增 `queryID(r, name)` / `queryIDValue(raw)`，实现与 `parsePathID` 同一份
（`strconv.ParseInt(_, 10, 64)`，拒非正数与溢出），13 处调用全部替换。
`parseQueryInt` 只留给**本来就不大**的参数：`page` / `limit` / `size` / `slot`
（取值有界，永远进不了 1<<31）。

守卫 `TestQueryIDsUseInt64` 静态扫描整个 httpapi 包，白名单只有这四个参数名，
并反向确认「扫描确实读到了源码」（否则目录读不到会让它假绿）。

### 怎么发现的

不是靠代码审查，是靠**把验收脚本换个拓扑跑**：P4 的分页对账脚本需要两个一次性
测试节点，顺手把 P2 的 `qa-v024.py` 指向这两个节点做回归，第 13 项立刻报 400。
生产上同一套脚本每轮都是 36/36 —— 因为它跑在 n0 上。

这条经验已写进记忆：**所有「只在非零节点才会坏」的东西，必须在非零节点上验**。

## v0.26.0 — 2026-11-10

**性质：P4 第 1 项 —— 账号删除的跨节点传播与墓碑治理。纯服务端改动，需部署 Pi；
前端零改动，不需要重建 dist。新迁移 `0028`。**

目标：兑现连续三轮记的账 ——「硬删一个账号，其他节点只会留一条 disabled 墓碑，
出现在同名冲突与搜索里」。做下来发现真正的问题比这条账更严重，见第一节。

### 一、先修一个会让一批人集体登不上的对账缺陷（数据销毁级）

`fedsync.syncPeer` 里用来对账的 id 集合 `kept` **声明在分页循环体内**。全量同步时，
循环翻到最后一页（`!p.More`）才触发对账，而此时 `kept` 里只剩**最后一页**的 id。
后果：源节点自有账号一旦超过 `pageLimit`（500），最后一页的对账会把**前面所有页的人
全部降级成墓碑**（`account_status='disabled'` + `deleted_at=now()`）。

8 个账号永远跑不到这条路径，所以 P1 至今没暴露。等真跑到 5 页以上，现象是
「一部分人突然在某个节点上登不上、好友里也没有了」，而日志只有一行
「对端已无这些账号，本地副本置为停用」—— 看起来完全正常。

三处一起改：

1. `declared` 提到循环外**跨页累积**，只在对端的最后一页翻完后使用；
   新增 `complete` 标记，页数用尽（`maxPagesPerPeer`）或被中止时**不对账**。
2. 对账集合改为「对端**声明过**的 id」，与写入成败解耦（新函数 `collectDeclared(rows)`）。
   原先只有写入成功才进 `kept`，于是同名冲突被跳过的账号在对账时被当成「对端没有」→
   本地那条 active 副本被降级 → 人从好友列表和搜索里消失。这个函数只接收 `rows`，
   从签名上就拿不到写入结果。
3. 新增一条「对端本页为空却声称还有更多」的中止分支：原来会继续翻到页数上限，
   集合还不完整。

### 二、摘要漂移在增量轮也要对账

原来只有「本轮一条增量都没拉到」时才检查 digest 漂移并转全量。活跃网络里每轮都有
增量，删除就可能长期不传播（要等某个恰好空闲的轮次才发现）。现在翻完最后一页时统一判断：
`!full && !restarted && digest 变了` → 重置游标、清空 `declared`、重来一次全量。
只触发一次，不会死循环。

### 三、墓碑不再占用用户名（迁移 0028）

`accounts_realm_username_uq` 从 `(home_realm, username_norm)` 收敛为
`(home_realm, username_norm) WHERE deleted_at IS NULL`。

原来的死锁链路：n0 硬删 alice → n1 副本降级成墓碑（**仍占着用户名**）→ 同一人在 n0
重新注册 alice（新 id）→ n1 插入撞名 → 冲突跳过 → 他在 n1 上永远登不上，
而 n1 那条墓碑里的口令还是旧的 —— 旧密码还能用，安全上更糟。

之前靠 `dropStaleTombstone()` 擦屁股：撞名就删掉占名的墓碑再重试。
那是「删别人一条历史」换「自己能写进去一行」，方向是错的，而且它会在冲突其实来自
一个**活人**时顺手删掉一条同名无关墓碑。迁移放开唯一性后这段逻辑不可能再被触发，
整段移除，并补一条守卫断言 `directory.go` 里不许出现 `DELETE FROM accounts`。

**配套改动不可省**：`getAccountByNorm` 的排序键改成
`(deleted_at IS NULL) DESC, (home_realm = $2) DESC, id`。放开唯一性后库里会真的出现
同名两行（一墓碑一活口），旧排序按 id 定序、墓碑 id 通常更小 → 选中墓碑 →
「刚注册完却提示用户名或密码错误」，管理员按用户名重置密码也会改到墓碑上。

### 验收

- 单测 15 个包全绿；新增 `TestCollectDeclaredCountsEveryRow`（声明≠写入）、
  `TestSyncReconcileScopeIsGuarded`（静态守卫：`declared` 必须在循环之前、
  对账必须在循环之后、不许再出现 `if full && !p.More`）、
  `TestAccountByNormPrefersLiveRows`（排序键顺序）、
  `TestDirectorySyncNeverHardDeletesAccounts`。
- `deploy/qa-v026.py`（生产单节点）：注销后同名可重新注册、登录取到的是新账号、
  唯一索引确为部分索引、墓碑仍在但不再占名。
- `deploy/qa-v026-paging.py`（两个一次性测试节点）：源节点 600 个账号跨 2 页，
  接收端全量同步后**一个都不许被降级**；再删 5 个，下一轮必须正好降级这 5 个。

## v0.25.0 — 2026-11-10

**性质：P3 节点选点与跨节点会话交接。服务端 + 前端都有改动，需要部署 Pi 并重新构建 dist。**
**新迁移 `0027`。**

目标（用户原话）：「客户端加载文件后就能根据服务器的繁忙程度来自动选择登录哪个服务器」；
「如果一个服务器掉线，用户可以自动连接到其他服务器」。

### 一、先补上一个 P0 就该有的头：CORS

`/federation/manifest` 与 `/federation/status` 从 P0 起就是匿名只读的，但**没有 CORS 头**。
浏览器在 A 的页面上要探测 B，同源策略会直接拦掉 —— 现象是「客户端永远只看得见自己这一个节点」，
而且没有任何报错，只有控制台一行被折叠的跨源提示。

现在两条接口都返回 `Access-Control-Allow-Origin: *`，并额外给了
`Access-Control-Expose-Headers: ETag, X-Fed-Version`（否则跨源读不到 ETag，
清单的条件请求白做）。另加 `OPTIONS` 路由：正常路径不会触发预检，
但一旦有人给这两条请求加自定义头，没有这条路就会变成 405 —— 而 405 在前端看起来
和「节点挂了」一模一样。

敢用 `*` 的理由写在 handler 注释里：响应体只有公钥、URL、节点名和聚合负载，
且**不带 `Allow-Credentials`**，浏览器不会替调用方带任何 cookie。
目录 / 好友 / 消息那几个接口一个字都不能沾这个头，它们必须签名。

### 二、跨节点会话交接票（新）

换节点 = 换 origin，localStorage 里的 token 带不过去（同源策略）。
所以由原节点签一张一次性票据，目标节点用**清单里原节点的公钥**验 —— 不共享密钥、
不建会话共享库，也就没有多一个被攻破的面。

```
ticket = "v1." + base64url(payload) + "." + base64url(ed25519_sig)
payload = {v, jti, acc, from, to, realm, exp}
canonical = "dangerous-switch-v1\n<jti>\n<acc>\n<from>\n<to>\n<realm>\n<exp>"
```

- `POST /api/v1/session/switch-ticket`（登录态，`{to_node}`）→ `{ticket, target, expires_in}`
  - 拒：自己（400 `same_node`）、清单里没有（404）、已吊销（409）、无对外地址（409）、
    **跨 realm（403 `cross_realm_switch_unsupported`，签也不签）**。
- `POST /api/v1/session/switch`（匿名，`{ticket}`）→ 正常登录响应
  - 验签用清单里 `from` 的公钥；**已吊销节点签的票一律不认**（它可能还在跑，也可能已经换人）。
  - 依次判：验签 → `to == self`（409 `wrong_node`，带 `X-Fed-Node` 便于客户端自纠）→
    realm 相同（403）→ 未过期（401）→ 账号副本存在且 active（404 `account_not_synced`）→
    抢 jti（401 `ticket_used`）。
  - **封禁传播才是权威**：票据只证明「我是 n0 上的 242 号」，能不能落地由本地副本状态决定。
- `0027_switch_tickets.sql`：`switch_ticket_uses(jti PK, account_id, from_node, to_node, used_at)`。
  一次性靠 `INSERT ... ON CONFLICT (jti) DO NOTHING` 的 `RowsAffected`，落库与建 session **同一事务**。
  🔴 `from_node` / `to_node` 的 CHECK 写 `BETWEEN 0 AND 1023` —— n0 是合法节点号（第六次提醒）。
- 票据 TTL **60 秒**，整串 URL-safe（不含 `+ / =`），前端只搬运不解析。
  `acc` 用十进制字符串而不是整数：前端万一哪天 `JSON.parse` 了，int64 在 JS 里会掉精度，
  而掉精度的表现是「验签失败」，排查会一路怀疑到签名实现上去。

### 三、客户端：发现 → 探测 → 选点 → 切换

前端 P0 就有 `federation.ts`（清单验签 + 打分，`FF_FEDERATION=false` 被 tree-shake 掉）。
本版只**接线**，打分逻辑一行没改：

- 新增 `web/src/nodes.ts`：`discover()`（清单 + localStorage 缓存）、`survey()`（并发探测 + rankNodes）、
  `switchToNode()`、`redeemSwitch()`、`describe()`。
- **缓存是必需不是优化**：用户此刻需要切节点，十有八九就是因为当前节点已经挂了，
  而挂掉的节点给不出清单。没有缓存，「掉线自动切走」第一次就断在路上。
- 登录页：网络里多于一台时出现「服务器」选择器（名称 / 在线数 / 负载 / 延迟 /
  当前 / 推荐 / 离线）。**单节点部署整块不渲染**，界面与 v0.24 一致。
  登录请求连不上且有多台时，自动展开选择器并给出提示。
- 启动时处理 `?switch=<ticket>`：兑换 → 存 token → `history.replaceState` 抹掉参数。
  票据取出即抹，因为它会进 nginx access log、浏览器历史、用户截图。
- 登录后挂 `NodeGuard`：连续 **3 次**请求都连不上（单次抖动不算）才动，
  找一台探测通的其他节点跳过去。

### 四、为什么「掉线切换」不做到无缝（明确的技术取舍）

票据必须由**当前节点**签发，而掉线时当前节点正是那台挂掉的机器 —— 请求发不出去，
票就签不出来。所以：

- **主动切换**（服务器还活着，比如要排空维护）：走票据，用户无感；
- **掉线切换**：跳到可达节点 + 重新登录，登录页会解释「原来的服务器连不上了」。

真要做无缝，只能提前签发长有效期票据，那等于在客户端多存一份会话凭证，
和「token 只存服务端 SHA-256、会话可随时吊销」的设计直接冲突，不做。

### 五、验收

`deploy/qa-v025.py`：清单/状态的匿名可读与 CORS、预检、签票（含四种拒绝）、
兑换、重放、篡改、走错节点、反方向、原会话不受影响、已吊销节点签的票被拒。

### 六、后端 6 条新单测（无库可跑）

`federation/ticket_test.go`：往返、逐字段篡改（**这条专门盯「加了字段却忘了写进
Canonical()」**）、畸形串、未知字段、`n0` 合法、有效期边界与时钟宽容。
`store/switch_test.go`：一次性只能靠 `ON CONFLICT`（不许退化成先查后插，那是 TOCTOU）、
占位符连续、迁移 CHECK 含 0、入参校验在 pool 判空之前。

## v0.24.4 — 2026-11-10

**性质：修 bug（路径 id 只认 32 位，跨节点实体全被拒）+ 静态守卫。服务端改动，需部署 Pi。无迁移。**

v0.24.3 之后 `qa-v024.py` 只剩两项红：第 24、25 项「删除跨节点好友」。
现象很迷惑 —— 接口回 404 `not_found`「好友不存在」，但库里明明是好友：

```
242          | qa24_alice | 8796093022233 | qa24_bob | active
8796093022233| qa24_bob   | 242           | qa24_alice | active
```

### 原因：`parseQueryInt` 的 `> 1<<31` 守卫

```go
n = n*10 + int(c-'0')
if n > 1<<31 {          // ← 防溢出的好意，联邦之后成了硬伤
    return fallback     //   fallback 传的是 0 → handler 判 id<=0 → 404
}
```

所有 handler 都用 `int64(parseQueryInt(r.PathValue("id"), 0))` 取路径 id。
单机时代 id 是自增小整数，64 位是白搭；**联邦之后远端 id 的形态是
`(node_id << 43) | seq`，最小的也有 8.8e12**，一律被判成非法。
于是「删远端好友」「设远端好友备注」「房间成员操作」「管理员对远端账号的
操作」全部静默 404，而且文案是「好友不存在」—— 看着像关系本来就没有，
排查方向会被带偏到同步/落库上去（本次先怀疑了 prune、又怀疑 purge，
最后才去看解析函数）。

### 改法

新增两个 64 位解析器（`httpapi/views.go`）：

```go
func parsePathID(raw string) (int64, bool)   // strconv.ParseInt(raw, 10, 64)；<=0 视为非法
func pathID(r *http.Request, name string) int64  // 拿不到就给 0，沿用既有 id<=0 → 404
```

**27 处** `int64(parseQueryInt(r.PathValue(...), 0))` 全部换成 `pathID(r, ...)`
（`rooms.go` 14、`admin_ext.go` 8、`friends.go` 3、`bot.go`/`messages.go`/
`room_members.go` 各 1）。`bot.go` 的 `slot`（0..2 槽位）保留 `parseQueryInt`：
它不是实体 id。

### 补的守卫

- `TestPathIDsUseInt64`：扫包内所有非测试源码，出现
  `parseQueryInt(r.PathValue(` 就报错（只放行 `slot`）。
- `TestParsePathID`：11 个用例，含 `8796093022233`（n1 的账号 id，正是被
  旧实现判死的那个）、`9223372036854775808`（超 int64 必拒）、`0`/`-1`/`"12abc"`。
- `TestPathIDsGuardSeesSource`：确认守卫真的扫到了源码，避免「目录读不到 →
  零命中 → 静默通过」。这是本项目的常见假绿形态。

### 验收

`deploy/qa-v024.py` 36 项全绿（第 24、25 项由红转绿）。

### 顺带修好的两处「假红/假绿」（测试脚本，不影响产品）

排查过程中连续遇到两种「看着像产品 bug」的失败，根因都在脚本自己：

- **开跑前先清场。** 原来只在收尾 `finally` 里 `cleanup()`。上一次中途失败、
  被 Ctrl-C、或改脚本重跑，残留的好友关系会让第 4 项直接
  `already_friends`（409），看着像产品判重错了。
- **第 3 项改按 id 判，不再按用户名判。** 同名账号在对面可能有两行：一行是
  上次跑剩的墓碑（`DemoteMissingRemoteAccounts` 降级成 disabled），一行是本次
  真正同步过来的。只数用户名，墓碑就能让这项**假通过**，然后第 4 项拿着旧 id
  去建申请，报 `user_not_found`（404）—— 我被这一条带偏了整轮排查。

### 说明：这一版与 v0.24.3 是同一轮验收里发现的两个独立缺陷

- v0.24.3：**入站**方向的 0 号节点被当成「未设置」（消息落不了库）
- v0.24.4：**出站**方向的跨节点 id 被 32 位守卫拒掉（删好友做不到）

两个都只在双节点真跑时暴露，都不需要改数据库。

## v0.24.3 — 2026-11-10

**性质：修 bug（P2 消息链路最后一项红）+ 补日志与节点 0 守卫。服务端改动，需部署 Pi。无迁移。**

v0.24.2 之后入队终于通了，但 n1 收到消息时回 503 `db_unavailable`，对端
一直重试，消息永远进不了 n1。补上落库错误日志后，从 Pi 抓到原文：

```
ERROR 联邦：远端消息落库失败 err="store: 远端消息缺少来源节点"
     message=msg_01a1c25684dccecb99bae9c1a8a9 sender=227 peer=8796093022223
```

### 原因：0 号节点被当成「未设置」

`InsertRemoteMessage` 的守卫写的是 `if m.OriginNode <= 0`。而 `sender=227`
属于 **n0**（`home_node = 0`），于是 `OriginNode = 0`，撞上守卫被判死 ——
只有 0 号节点自己收发正常，**凡是 n0 发给别的节点的消息全被拒**。

这是同一个坑的**第五次**：

1. P1 的 `planPeers`（把 n0 当成「没有节点」跳过）
2. 迁移 `0023` 的 `CHECK`（节点号 > 0，n0 建不出来）
3. P1 的 plan 表清理（`node_id = 0` 被当作哨兵）
4. `federation_outbox` 的入队校验（同样是 `<= 0`）
5. 本条 `InsertRemoteMessage`

改法：只判负数。

```go
if m.OriginNode < 0 {   // 负数才是「未设置」；0 是合法节点号
    return false, fmt.Errorf("store: 远端消息的来源节点非法")
}
```

### 顺手修的两件事

- **入参校验提到 `pool` 判空之前。** 原来 `s == nil || s.pool == nil` 在最前面，
  单测里库永远是关的，`InsertRemoteMessage` 一律先返回 `ErrDisabled`，
  那条守卫写对写错都测不出来 —— 这正是它错了两版还没被发现的原因。
  现在的原则：坏入参无论库开没开都是坏的，先判入参。
- **`handleFederationMessage` 落库失败必须记原文。** 原来只回 503 不写日志，
  对端一遍遍重试，本机日志里除了一句「消息落库失败」什么都没有，
  排查只能靠猜（本次就是靠新增这行日志才拿到「缺少来源节点」）。

### 补的守卫

- `TestRemoteInsertAllowsNodeZero`：断言 `OriginNode: 0` 能过守卫
  （落到 `ErrDisabled`，而不是「来源节点非法」）。
- `TestRemoteInsertNeverCarriesPlaintext`：改为传 `OriginNode: -1`
  断言报错，并在注释里写明「这条用例验的是负数分支，不是 0」。

### 验收

`deploy/qa-v024.py` 第 11 项（「消息 15 秒级内出现在 n1」，不靠客户端在线）
由红转绿；同时重跑 `deploy/qa-federation-2node.py` 确认 P1 无回归。

## v0.24.2 — 2026-11-10

**性质：修 bug（v0.24.1 修不彻底）+ 补占位符连续性守卫。服务端改动，需部署 Pi。无迁移。**

v0.24.1 给 `enqueueOutboxSQL` 加了 `::text` 之后重跑，**同一条 42P18 又出现**：

```
WARN 联邦：消息入队失败 err="enqueue outbox: ERROR: could not determine data type
     of parameter $2 (SQLSTATE 42P18)" node=1
```

### 真正的原因：占位符跳号

```sql
SELECT node, $3::text, $4::text, $5::text, now()   -- ← 没有 $2
  FROM unnest($1::smallint[]) AS node
```

函数只有 4 个实参（targets, kind, messageID, convKey），而语句里的编号是
**$1、$3、$4、$5 —— `$2` 从来没出现过**。Postgres 按「出现过的最大编号」建参数表，
于是它认为存在一个 $2 却无法推断类型，直接 42P18 拒绝整条语句。

**加类型标注治不了跳号。** v0.24.1 之所以看起来像「加了标注还是错」，
是因为我把症状当成了原因：报错写着 parameter $2，而语句里根本没有 $2 ——
这句话本身就是跳号的证据，我当时没读出来。

改成连续编号即可：

```sql
SELECT node, $2::text, $3::text, $4::text, now()
```

### 补的守卫

`TestOutboxSQLPlaceholdersAreContiguous`：抽出 SQL 里所有 `$N`，断言编号必须
**从 1 连续排到 N**，覆盖 `enqueueOutboxSQL` / `enqueueFriendEventSQL` /
`applyRemoteRecallSQL`。它不看语义、只看编号 —— 因为跳号本身就是错的。

部署前另用 `PREPARE qa_enq(smallint[], text, text, text) AS ...` 在真库上
先验了一遍语句形状与参数类型，避免再靠一轮发布来试。

> 教训：**报错里的 `$N` 要先跟语句里的编号对一遍。** 报错说 $2、语句没有 $2，
> 那不是类型问题，是编号问题。

## v0.24.1 — 2026-11-10

> ⚠️ 本版的修法**不彻底**，真正原因见 v0.24.2（占位符跳号）。保留此节是为了留下
> 「把症状当原因」的完整记录：加了类型标注，同一条语句照样 42P18。

**性质：修 bug（跨节点消息一条都发不出去）+ 补一条守卫单测。服务端改动，需部署 Pi。无迁移。**

v0.24.0 部署后跑 `qa-v024.py`，好友申请那一段（申请 / 同意 / 拒绝 / 好友关系同步）
全绿，第 11 项「消息 15 秒内出现在对端」红。查 `federation_outbox`：

```
== n0 outbox ==
2|1|friend_event|fe_2fcd4380b306238d|0|t|
1|1|friend_event|fe_eb44b1b56bc3180c|0|t|
```

**只有好友事件，一条 message 都没有。** 日志里一行：

```
WARN 联邦：消息入队失败 err="enqueue outbox: ERROR: could not determine data type
     of parameter $2 (SQLSTATE 42P18)" node=1
```

### 原因

```sql
INSERT INTO federation_outbox (target_node, kind, message_id, conversation_key, ...)
SELECT node, $3, $4, $5, now()          -- ← 这里
  FROM unnest($1::smallint[]) AS node
```

`INSERT ... SELECT` 的 **SELECT 列表里，参数没有目标列可以做类型推断**。
`$1` 有 `::smallint[]` 所以没问题，`$3/$4/$5` 全是裸参数 → Postgres 直接 42P18 拒绝。

改成 `$3::text, $4::text, $5::text` 即可。

### 为什么单测没抓到

这是「无库单测抓不到」的又一例：SQL 字符串本身合法，`go vet` 不管，
行为测试不连库。而好友事件用的是另一条语句（`INSERT ... VALUES`，
**有**目标列可推断类型），所以同一批功能里一半通一半不通 ——
这种「局部正常」最容易让人以为问题在消息路径的业务逻辑上。

补的守卫：`TestEnqueueOutboxSQLKeepsBackoff` 现在逐个断言 `$3::text / $4::text / $5::text`。
它不测 SQL 正确性（那要靠真库），只测「类型标注还在」——因为这次删掉它的代价
是整条消息通道静默失效。

> 教训记一笔：**`INSERT ... SELECT` 里的参数一律写显式类型转换。**
> 靠推断省下的字符，换来的是运行期才发现的全链路静默失败。

## v0.24.0 — 2026-11-10

**性质：P2 落地。服务端 + 数据库 + 前端均有改动，需部署 Pi。迁移 0025 / 0026。**

两个节点上的人现在能**互相加好友、互发文字、撤回、删好友**了。P1 只解决了
「账号在两边都在」，P2 才解决「两个人能说话」。

### 一、跨节点私聊（文字）

发送侧落库成功后把 `(target_node, kind, message_id)` 排进 `federation_outbox`，
后台派发器每 2 秒取到期的任务，解开本机密文、走签名通道 POST 给对端。
接收端重新用**自己的** KEK 加密落库，并用本机的补推/推送链路通知在线设备。

**为什么必须传明文而不能转发密文**：`messages.content_cipher` 用各节点自己的
KEK 加密，AAD 还绑了 `conversation_key` 与 `message_id` —— n0 的密文到了 n1
用 n1 的 KEK 根本解不开。要让密文跨节点可用，就得让全网共享一把 KEK，
那等于任意一台机器泄密即全网历史尽失。所以选择「TLS 之内的明文 + 接收端重加密」，
代价写清楚：**S2S 端点一旦被冒充，正文就会被读走**。因此该端点只接受已签名
清单里同 realm 的节点，逐请求验签 + 防重放。

### 二、七道接收校验（少一道就是一次事故）

`httpapi/federation_msg.go` 逐项独立校验，任何一项不成立整条拒绝，绝不「先写进去再说」：

1. `origin_node` 必须等于签名者（否则任何节点都能把消息标成别人发的）；
2. 只支持 `direct`（群消息需要房间/成员联邦，见下）；
3. 只支持 `text`（图片的 blob 在源节点、用它自己的 KEK 加密，本节点解不开）；
4. 发送者必须属于签名节点、接收者必须属于本节点；
5. 会话键必须等于 `DirectConversationKey(sender, peer)`（否则能写进别人的会话）；
6. **再判一次好友关系**（源节点已判过，但那是它说的；解除好友后队列里的消息不该继续流进来）；
7. 用本机 KEK 重加密，AAD 与本地下行路径完全一致。

### 三、好友关系也得跨节点（迁移 0026）

第 6 道校验会挡住一个真实场景：好友关系原本只存在各自节点上，A 在 n0 把 B
加为好友，n1 上根本没有 (A→B) 这行 —— A 发往 B 的消息会被 n1 **正确地**拒掉，
功能看起来坏了，其实是校验在正常工作。

所以新增 `GET /api/v1/federation/friendships`：按 owner 单向、键集分页、全量导出
**本节点用户**的关系。接收端 upsert 成副本，**只有完整拉完所有页之后才 prune**
（半份数据 prune 等于删库）。`alias`（备注名）不同步 —— 那是「我给这个人起的外号」，
搬过去只会让「谁看得到我的备注」变成一个问题。

顺带修掉一处写错的索引：原本打算建 `WHERE status='active'` 的部分索引，
但导出查询**不带**这个谓词（要把 dissolved 行也带走，下游靠它删掉已解除的关系），
带谓词的部分索引服务不了这种查询。改成 `(owner_id, friend_id) INCLUDE (status, created_at)`。

### 四、好友申请跨节点（否则整套消息互通没用）

只做消息不做好友申请，等于交付一个「能发消息但加不上好友」的半截功能：
目录同步只让人能**搜到**对面的人，`friend_requests` 一直是本节点私有的。
所以新增 `POST /api/v1/federation/friend-event`，五种动作走同一个端点：

| action | 谁做的 | 推给谁的节点 | 接收方做什么 |
|---|---|---|---|
| request | FromID 申请 ToID | ToID | 建一条待处理申请 |
| accept | ToID 接受 FromID | FromID | 把申请标为已同意 + 建立双向好友 |
| reject | ToID 拒绝 FromID | FromID | 把申请标为被拒 |
| cancel | FromID 撤回 ToID | ToID | 把收到的申请标为已撤回 |
| dissolve | FromID 删掉 ToID | ToID | 解除自己这一侧的关系 |

方向矩阵抽成纯函数 `PushFriendEvent.PlacementOK`，因为它是一个 5×2 的表，
而搞反的后果**完全无声**：事件推到一台没有相关账号的节点，那台机器 409 拒掉，
用户那边只看到「一直等待验证」。

🔴 建立关系**必须**以「真有一条待处理申请」为前提（`ConfirmRemoteFriendAccept`
里的 `RowsAffected() == 0 → 直接返回`）。少了它，任何一台同域节点推一条 accept
就能把两个毫无关系的人变成好友 —— 而好友关系是所有私聊权限的根。

### 五、这一版明确不做的事（并且不假装做了）

- **群消息跨节点**：需要房间与成员联邦。检测到群里有远端成员时记一次 warn，
  不静默丢弃（静默丢弃会让「群里有人收不到」变成没人发现的 bug）。
- **图片跨节点**：需要 blob 回源。发送时直接 400 `cross_node_image_unsupported`，
  **在落库前拒绝**，不留一张入库后显示成坏图的记录。

### 六、真跑才会暴露的两个坑（都已修）

1. **`outboundKindFor`：撤回会插到投递前面。** 消息投递失败退避到 5 分钟后重试，
   用户在这期间撤回了，撤回任务立刻送达并被标 done；5 分钟后那条消息任务如果照旧
   投递，对端就会**永久**留下一条本该消失的消息（撤回任务已经不再重发）。
   修法：派发时以库为准 —— `RecalledAt != nil` 就只推撤回，绝不推正文。
2. **接收端「目录还没同步到这个人」曾被判成永久失败。** 用的是 409，
   而 `S2SError.Retryable()` 对 4xx 一律不重试。节点刚重启后的第一条消息正好
   落在这个窗口里 → **消息永久丢失，两边日志各只有一行 warn**。
   改成 503 `directory_pending`。撤回与好友事件里的同类分支一并改掉。

### 七、部署

- 迁移 0025（`messages.origin_node` + `federation_outbox` + `payload` 列）
  与 0026（好友同步索引）随服务启动自动执行。
- 前端只加了一条通知文案（`friend_removed`），`web/dist` 需一并部署。
- 验收：`deploy/qa-v024.py`（双节点，25 项）。要求 n1 在跑且已互相加入清单。

## v0.23.5 — 2026-11-10

**性质：仅验收脚本与文档。服务端 / 数据库 / 前端零改动。**

v0.23.4 之后重跑 `qa-v023.py`，63 项里有一项红：

```
FAIL 28b. 单节点没有对端结果 → [{'node': 'n1', 'ok': True, 'pulled': 0}]
```

**是断言错，不是代码错。** 这条断言写于 n0 真的没有对端的时候；做完双节点验收后，
生产清单里确实有一条 n1 的记录，于是「没有对端」不再成立。

改法：
- `28b` 改为「没有**失败**的对端」——这才是联邦真正的不变式
  （一台出错不影响其他台），而不是「对端数量为 0」。
- `28c` 改为「拉取计数与各对端结果之和自洽」，比原来的 `pulled == 0` 更结实。

另外补上 `deploy/fed-test-n1.md` 的第五节：**验收跑完必须把 n1 从生产清单摘掉**。
清单是公开的（登录页选点要读），留下的效果是每个客户端的花名册里都有一条
`http://127.0.0.1:8082` —— 一台谁都连不上的机器。同时要停掉 n1，
否则它每 10 秒把生产目录整份拉一遍。

已按此执行：n0 清单 rev 13，`nodes=[n0]`、`revoked=[n1]`，n1 已停。
吊销记录保留是故意的：再加回来要重新走 probe + 指纹核对。

## v0.23.4 — 2026-11-10

**性质：修 bug（同名墓碑占位）+ 验收脚本。服务端有改动，**需部署 Pi**。无迁移。**

v0.23.3 之后重跑双节点，只剩 2 项红，都在同一个账号上（`qa_fed_adm0`）。
查下去是 P1 的一个真缺口，不是脚本噪声：

### 死锁链路

```
n0 硬删 alice（管理员操作，POST /admin/users/{id}/hard-delete）
  → n1 的副本被 demote 成墓碑（deleted_at 非空，但**用户名仍被唯一索引占着**）
  → 同一个人在 n0 重新注册 alice（新 id）
  → n1 插入撞 accounts_realm_username_uq → ErrDirectoryConflict → 跳过
  → 从此这个人在 n1 上永远登不上，
    而 n1 那条墓碑的旧密码哈希仍然能通过本地校验（旧口令照样能进，更糟）
```

`accounts_realm_username_uq` 是全表无谓词索引，对墓碑同样生效。
`bot/username_conflict_test.go` 里已经记过同一件事（「已软删的机器人仍占用用户名」），
只是账号同步这条链路上没人接住。

### 改法

`UpsertRemoteAccount` 撞用户名冲突时先尝试 `dropStaleTombstone`：
`DELETE ... WHERE home_node = <对端> AND id <> <新> AND deleted_at IS NOT NULL
AND (username = ? OR username_norm = ?)`，删掉了就重试一次写入。

四条条件缺一不可，每条都对应一次「删错人」：
只删**该对端**的副本（本节点真人在册账号永不在此列）；只删**墓碑**（在册副本同名时
必须留给人判断）；不删即将写入的那一行；两个唯一索引分支都要覆盖。

删不掉（被消息 / 好友关系外键挡住）时不强来，退回原来的「记冲突、跳过」——
硬删一条仍被本地数据引用的账号，损失比让这个人暂时登不上更大。

### 仍然是缺口的部分

**在册**（未 demote）的过期副本 + 对端已硬删同名重注册 → 仍会冲突并跳过。
这种情况需要「对端权威裁决 + 墓碑压缩」的完整机制，留给 P2 统一处理；
现在至少会每轮在日志里点名到具体 username，不再静默。

`qa-federation-2node.py` 的 `cleanup()` 也补上了 n1 侧：临时账号只在 n0 硬删时，
n1 会留下一条占名的墓碑，下次跑「同名重新注册」就撞自己上次留下的东西。

## v0.23.3 — 2026-11-10

**性质：修 bug（同一病根的第三、四处）+ 迁移 `0024` + 验收脚本。服务端有改动，**需部署 Pi**。
### 病根

v0.23.2 修了 `nodeID == 0 { continue }` 与 probe 认错人。修完在 Pi 上重跑双节点，
剩 3 项红，全部指向同一句话：**「0 号是自己，不可能出现」**。
这句话在四个地方各写了一遍，每处都埋着一个只在多节点下才发作的错：

| 位置 | 写法 | 后果 |
|------|------|------|
| `fedsync/sync.go` | `nodeID == 0 { continue }` | n0 单向黑洞（v0.23.2 已修） |
| `store/directory.go` | `peerNode <= 0 { return }` | n0 上删的人，别处永远不下架 |
| `migrations/0023` | `CHECK (node_id BETWEEN 1 AND 1023)` | n1 存不下「拉到 n0 的哪儿了」 |
| `store/directory_test.go` | 断言 0 必须被短路 | 把错行为钉成了「期望」 |

### 真跑现场

```
err="保存同步进度失败：save peer progress 0: ERROR: new row for relation
     \"federation_peers\" violates check constraint \"federation_peers_node_id_check\""
```

每 10 秒一条，同时每 10 秒把整份目录全量重拉一遍、把远端行全部重写一遍。
**而账号其实是同步成功的** —— 跨节点登录、封禁传播全都正常，
只有游标永远是 0、界面永远显示 `never_synced`。几十个账号时只是白烧流量，
换成几千人的社区就是自己对自己发动的定时 DoS，且没有任何日志说「我在重复拉」。

### 改法

- 迁移 `0024_federation_peer_zero.sql`：把 CHECK 改成 `node_id BETWEEN 0 AND 1023`。
  真正的边界是「自己不会被写进这张表」，那由 `planPeers` 跳过 self 保证，
  不该由 CHECK 兼职。
- `DemoteMissingRemoteAccounts`：只拦负数（那确实不是节点号），0 按正常对端处理。
- `TestDemoteGuardsSelfNode` → `TestDemoteTreatsNodeZeroAsPeer`：反过来断言
  「0 必须走到连库那一步」，锁住「不许再把 0 短路掉」。
- `qa-v023.py` 的 6b 项：判据从「含 1023」改成「含 1023 且不含 `>= 1`」。
- `qa-federation-2node.py`：`8` 项不再用「行数相等」这种会被同名冲突带偏的判据，
  改成按用户名集合比对；新增 `8e` 直接查 `federation_peers` 里有没有 n0 的
  游标行 —— 这条才是本次 bug 的靶心。

### 已知限制（需要人决定，代码不替人决定）

同一个 realm 里**用户名唯一**，而每个节点首次部署都会 seed 一个 `admin`。
两节点互联后必然冲突：n0 的 `admin` 落不进 n1（n1 自己也有一个 `admin`），
日志里是 `跨节点用户名冲突，已跳过该账号 … fix=请在其中一侧改名后重试`。
按设计**不覆盖、不改名**——两条都是真人，覆盖谁都是删掉一个人的历史。
所以：新节点接入网络前应先把种子管理员改名。这条要在 P2 之前定下流程。

## v0.23.2 — 2026-11-10

**性质：修 bug（联邦 P1 的两处设计错误）+ 补测试与文档。服务端 + 前端有改动，**需部署 Pi**。无迁移。**

### 起因

P1 发版时 `deploy/qa-v023.py` 63 项 62 通过、公网 manifest 与 status 都正常。
但在 Pi 上起了**第二个节点**（`~/fed-test/n1`）跑 `deploy/qa-federation-2node.py`，
26 项里 9 项红。两个错都属同一类：**只在「一台机器」的前提下才成立**。

### 🔴 一：任何节点都不会向 n0 拉数据

`internal/fedsync/sync.go` 里有一句：

```go
if err != nil || nodeID == 0 { continue }   // 注释：n0 只能是本节点自己
```

注释是错的。`n0` 是完全合法的节点号，而且往往是网络里的**第一个**节点
（第一个部署的机器拿到的就是 0 号）。后果是 n0 变成「只能给别人、不能从别人拿」
的单向黑洞：别人封禁的用户在 n0 上一直能登录。

单节点部署时这个分支永远不触发 —— 这也是它活到发版的原因。

修法：把「本轮该同步谁」抽成纯函数 `planPeers(m, self, revoked)`，
删掉那个判断，并补 `TestPlanPeersIncludesNodeZero` 锁死「清单里有 n0 就要同步 n0」。

### 🔴 二：probe 把对端认成自己

`handleAdminProbeNode` / `handleAdminAddNode` 用清单的 `issued_by` 当对端身份。
但清单是**全网一份**的，谁最后发布就由谁签发：n0 改过一次地址之后，
n1 对外提供的就是 n0 签的那份清单，于是 `probe n1` 得到 `node_id=n0`、
`is_self=true`，管理员点「加入」直接 409 `self_node`。

修法两处：
1. 新增 `federation.Client.FetchStatus`，身份取自对端自己的 `/federation/status`
   —— 只有它回答「我现在连的是哪一号」；
2. 签名校验从「必须自签」改成 `peerSigners`：**自签** 或 **已被本机清单里
   有公钥的节点签过**。严格自签会让「n0 发布过一版之后，管理员再也更新不了 n1」
   —— 而 n1 并没有出任何问题。

probe 响应新增 `trusted_by_us` / `verified` / `signed_by` / `peer_realm` /
`accept_new` / `fed_version`，前端据此显示「这版清单是谁签的」。

### 顺带

- 新增 `internal/httpapi/federation_admin_test.go`（7 项）：`peerSigners` 四态
  （自签 / 被信任方签 / 无人可信 / **签名后被篡改**）+ probe 身份来源 +
  对端不报节点号 / 自称一个清单里没有的节点号。
- `deploy/qa-federation-2node.py`：`3b` 的判据从 `self_signed` 改为 `verified`
  （收敛后自签本来就不成立，用旧判据会「第二次跑必红」）；
  新增 `3d` 锁住 `is_self == false`。第 24e 项指纹断言的修法一并带入。
- 新增 `deploy/fed-test-n1.md`：n1 那套独立 PG 集群 + user unit 的搭建，
  以及**这套环境验不出什么**（跨机 TLS / 公网暴露面 / 故障转移 / 消息互通）。
- `deploy/qa-v023.py` 的 `EXPECT_VERSION` 改为读 `VERSION` 文件（commit `94e537f`），
  否则每发一版就红一项。

## v0.23.1 — 2026-11-10

**性质：仅验收脚本。服务端 / 数据库 / 前端零改动，无需重新部署（但为保持 tag 与部署树一致，Pi 已切到本版）。**

`deploy/qa-v023.py` 第 24e 项把公钥指纹的格式写错了：断言「29 字符 + 8 个冒号」，
而实际格式是 **6 组 × 4 位十六进制 + 5 个冒号**（`6281:0107:a61b:ecce:2de9:32d3`，
SHA256 前 12 字节）。验收在 Pi 上第一次跑就报了这一项，其余 61 项全绿 ——
**是断言错，不是代码错**。

修法：断言改成 `len == 29 且冒号数为 5 且每组恰好 4 位小写十六进制`，
比原来的「数冒号」更能抓住「分组长度变了」这类改动。

之所以单独发一版而不是「改了就算」：tag、`VERSION`、Pi 上 `current` 指向的目录树
必须三者一致。曾经出现过 tag 打了但 `VERSION` 没跟上的情况（v0.18.2–v0.18.4），
结果是回滚时不知道该信哪个。测试脚本也是发布物的一部分。

## v0.23.0 — 2026-11-10

**性质：功能（联邦 P1 · 账号目录同步）。服务端 + 数据库（迁移 `0023`）+ 前端新增管理页，**需部署 Pi**。**

### 需求

> 「把危险部署到 A 服务器，A 能跟树莓派握手；用户可以登录 A 也可以登录树莓派。
> 服务器要产生一个配置文件，新服务器加载它就能和其他所有服务器联网。」

P0（v0.22.x）做完了「互相认识」：节点身份、信任域、全局 ID、签名清单。
P1 做的是「互相知道有谁」——**在 A 注册的账号，能在 Pi 上登录**。

### 做了什么

**服务端**

- `accounts.fed_seq` —— 目录变更序号，由触发器 `accounts_fed_bump_trg` 维护。
  不用 `updated_at` 当游标：一是它会漏（有写路径只写 `deleted_at`），
  二是 `last_seen_at` 是心跳高频写，算成变更的话每个对端每分钟都会全量重拉。
- `federation_peers` —— 每个对端的进度（游标 / 摘要 / 失败计数）。**只存进度不存身份**：
  节点地址与公钥一律以已签名清单为准，两处都存早晚打架。
- `GET /api/v1/federation/directory` —— 增量目录，`?since=&limit=`，返回
  `digest`（"行数:最大序号"）+ `cursor` + `more` + `accounts`。
- S2S 签名（`internal/federation/s2s.go`）：四头 `X-Fed-Node/Ts/Nonce/Sig`，
  规范化串绑定 **方法 + 路径 + 原始查询串 + 时间戳 + nonce + 正文 sha256**。
  重放窗口 5 分钟（树莓派无 RTC，断电后靠 NTP 追赶）。
- `internal/fedsync` —— 拉模型同步循环：游标增量 → 摘要漂移则转全量 → 全量后才对账
  （`DemoteMissingRemoteAccounts` 软删对端已消失的副本）。单对端每轮最多 50 页。
- 6 条管理端接口：列节点 / probe / 加入 / 移除 / 发布清单 / 强制同步。

**前端**

- 管理工具 → 联邦节点：节点列表（含同步游标与失败次数）、probe 结果卡片（**指纹要人眼核对**）、
  加入 / 移除 / 重新发布 / 立即同步。

### 关键取舍（每条都有代价，写在这里免得以后被「优化」掉）

1. **目录接口必须逐请求签名，不能匿名。** 这是全站唯一一个响应体里带 `password_hash` 的接口。
   一旦放开，任何人扫到这个 URL 就等于拿到了全部账号的离线爆破素材 ——
   而且站点一切正常、没有告警。公钥只从**已签名清单**里取，绝不看请求自带的。
2. **手机号密文绝不跨节点。** 各节点 KEK 不同，搬过去解不开，`phone_hash` 也不是同一把
   钥匙算出来的。搬过去只会让管理员看到乱码，并让「按手机号查重」给出随机结果。
   手机号留在归属节点（`home_node`），跨节点要看由归属节点负责。
3. **`last_seen_at` 不参与同步、不涨序号。** 它是「在线位置」不是身份，两边都可能对。
4. **用户名冲突只能跳过并留痕，不能自动改名、也不能覆盖。** A、B 在互联前各自建了 `alice`，
   同步时必有一方落不进去；无论选哪边，都有一个人的账号历史会消失。
5. **跨 realm 一律拒绝（403 而非 401）。** 签名是对的、只是没资格 —— 两者混在一起，
   对端永远分不清该换密钥还是该换 realm。跨域组网涉及密码哈希要不要给、角色要不要生效，
   不是一个按钮能决定的，留到 P4。
6. **上游写入带 `WHERE accounts.home_node = EXCLUDED.home_node`。** 少了这一句，
   n1 只要知道 n0 某个账号的 id 就能把它的密码哈希换成自己的，直接接管账号 ——
   而被改的那个人照常登录、照常聊天，没有任何症状。这条守卫有专门的单测盯着。

### 已知边界

- **本版只同步账号，不同步消息。** 在 A 登录能看到好友列表，但看不到 Pi 上的历史消息 ——
  那是 P2。界面上不提示这件事，是有意的：P1 是给运维用的地基，不是给用户的功能。
- 两台机器**必须在同一 realm**，且新节点要由管理员在本机 probe + 核对指纹后加入（TOFU）。
- Pi 在 cpolar 后面，S2S 只能走 HTTPS；回环地址（`127.0.0.1`）例外，供同机联调。

### 验收

`deploy/qa-v023.py`（31 项）：迁移与索引结构、触发器三条不变式（新增取号 / 心跳不涨号 /
显式写入被尊重）、目录接口五条拒绝路径（匿名 / 假签名 / 未知节点 / 过期 / 重放）、
两条绑定（query 与 path）、目录内容（不含量密文与 `last_seen_at`、序号升序、只含本节点账号）、
管理端六个入口、老路径回归。签名用真私钥（读 `~/.config/dangerous/node.key`）真签。

## v0.22.1 — 2026-11-09

**性质：缺陷修复。服务端 + 数据库（迁移 `0022`）+ 前端仅版本号变化，需部署 Pi。**

v0.22.0 把用户名唯一性从 `accounts(username_norm)` 改成 `accounts(home_realm, username_norm)` 之后，
**登录查账号再也用不上那个索引** —— `home_realm` 是前导列，缺了它就退化成全索引扫描。
在 Pi 上用 `EXPLAIN` 实测：计划从 `Index Scan` 变成 `Seq Scan on accounts`。

现在只有 8 个账号，当然无感；但这类退化**不报错、不告警，只会随账号数线性变慢**，
等到几千人时表现成「登录偶尔卡一下」，几乎不可能倒查到是三个月前一次索引改名引起的。

修法：补一条 `accounts_username_norm_lookup_idx ON accounts (username_norm text_pattern_ops)`。

用 `text_pattern_ops` 而不是默认操作符类，是因为同一个索引要同时服务两种查法：
等值（登录 / 注册查重 / 机器人冲突归类）与前缀 `LIKE 'abc%'`（用户搜索的账号通道）。
默认操作符类在非 C collation 下无法为 `LIKE` 前缀做范围扫描，`text_pattern_ops` 可以，
且同样支持等值 —— 一个索引顶两个用。

其余与 v0.22.0 完全一致，验收仍跑 `deploy/qa-v022.py`（39 项）。

## v0.22.0 — 2026-11-09

**性质：地基改造（联邦 P0）。服务端 + 数据库（迁移 `0021`）+ 前端新增一个**未启用**的模块。
**行为零变化** —— 界面上看不到任何不同，对外接口只多两条只读的匿名端点。**

### 需求

> 把「危险」项目部署到 A 服务器，A 能跟树莓派握手；用户可以登录 A 也可以登录树莓派，
> 两台服务器上的用户可以互相通信。以后还能扩到 B、C……服务器要产出一个配置文件，
> 新服务器加载它就能和所有服务器联网，客户端加载它就能按繁忙程度自动选登录哪台。
> 一台掉线，用户自动连到其他台；它回来，可以再分给它新用户。
> 服务器之间、用户和服务器之间，只要加载一个配置文件就能连上。配置文件还是动态更新的。
> 如果加载的是旧文件，只要里面有**一台**是通的，就能自动更新。

本轮只做**基座**（P0）：节点身份、信任域、全局 ID 预留、清单表与签名、两条只读接口。
目录同步、消息互通、故障转移分别在 P1–P3。

### 做法

**为什么必须先做基座，不能等有了跨节点数据再说。** 现在这台树上账号 id 是 1、2、3，消息 id 是
1、2、3。两台机器各自从 1 开始编号，一旦互通就是主键互撞。等到那时候再改，就要**停机重写全部历史数据**，
而且消息 id 还被写在 `conversation_key`、已读位置、`peer_id` 里，改一个要连带改一片。
现在做，现有数据**一行都不用动**，全部是「加列 / 加表 / 换索引」。

**全局 ID：让每个节点从不同的号段起号。** 新规则 `id = node_id << 43 | 本机序号`。
节点号占高 10 位 → 最多 1024 台；低 43 位留给本机自己的序列。
最大值 `1023<<43 + 2^43-1 = 9007199254740991`，正好等于 JS 的 `Number.MAX_SAFE_INTEGER`。
这不是巧合而是硬约束：前端用 `Map`/对象按 id 索引，超过这个值 JS 会把两个不同的 id 判成相等，
表现为「消息莫名其妙少了」，在浏览器里几乎查不出来。

**位移为什么写在启动流程而不是迁移文件里。** `setval()` 不随事务回滚，失败会留下半截状态；
而 `ALTER SEQUENCE RESTART` 虽然事务安全，**重复执行会把已经涨上去的序列拉回起点**，
下一次插入立刻主键冲突。所以放在 `store.EnsureGlobalIDBase`，带 `last < base` 守卫：
跑一百次结果都一样，已经跑起来的序列一个手指头都不碰。
只抬 `accounts` / `messages` / `rooms` 三张表 —— 只有它们的 id 会被别的节点引用。

**信任域（realm）：把「谁是自己人」变成配置项。** `owner` = 自己的机器（目录全量复制、角色全效）；
`guest` = 别人的机器（只拿公开路由、只能用 ticket 登录、角色不生效）。
这不是标签而是安全边界，所以**配错必须启动失败**，绝不回退默认值 ——
回退会让一台本该属于朋友域的机器悄悄落进 `main`，然后开始接收本不该给它看的账号目录，
全程不报错、不告警，只会在某天被发现「哈希怎么跑他那去了」。

**用户名唯一性从「全表」收敛到「realm 内」。** 原索引 `accounts_username_norm_uq` 是全表唯一，
朋友的节点建一个同名账号，目录复制必撞 23505，日志只有一句 "duplicate key value violates
unique constraint"，看起来像「这个节点永远同步不上」。改成 `(home_realm, username_norm)` 唯一后，
同域仍唯一、跨域允许重名。现有数据 `home_realm` 全是 `main`，**这一步零语义变化**。

配套改了三处，都是「不改会在线上才炸」的：

| 位置 | 不改的后果 |
| --- | --- |
| `mapUniqueErr` 认新约束名 | 重名注册返回 500「服务器错误」，而不是「该用户名已被占用」 |
| 登录查账号按 realm 优先 + `ORDER BY id` 定序 | 跨域重名时取到别人那行 → 密码对不上 → 只见「用户名或密码错误」，真正原因毫无线索 |
| 机器人重名归类查询加 `ORDER BY id` | 管理员看到的提示在「人类占用」↔「已下架机器人」之间反复横跳 |

登录用 `ORDER BY (home_realm = $2) DESC` 而**不是** `WHERE home_realm = $2`，是为了永不锁死：
即便 realm 配错，本机有账号的人仍能用密码登进来，而不是全员登不进、连改配置的入口都没有。

**清单签名不签 JSON。** 这是整条信任链的地基，必须语言无关。Go 的 `json.Marshal` 与
JS 的 `JSON.stringify` 在键序、浮点格式、HTML 转义（`<>&`）、Unicode 转义上全都不同，
用 JSON 当签名载体，浏览器**永远**验不过服务端签名。所以改成「固定行序 + `key=value`」纯文本：

```
dangerous-manifest-v1
network=dangerous
rev=1
issued_at=2026-11-09T15:15:00Z
issued_by=n0
policy=probe_timeout_ms=800;probe_replicas=6;sticky_minutes=30;max_load_bp=8500;ticket_ttl_hours=720
node=id=n0;name=树莓派;api=https://...;pubkey=...;realm=main;realm_mode=owner;roles=relay;weight=50;accept_new=true
revoked=
```

时间一律 UTC 整秒（毫秒与时区差异会让签名对不上）；`policy` 里**故意不放 float**，
需要比例就用万分比整数。Go 侧 `TestCanonicalStringGolden` 把这段文本钉死，
另有一次性脚本做过跨语言比对（含时区归一与亚秒截断），两边逐字节一致。

**两条匿名接口。** `GET /api/v1/federation/manifest`（带 `ETag`，命中返回 304）与
`GET /api/v1/federation/status`（在线人数、负载、库延迟）。都不鉴权：客户端要**先**拿到清单
才知道该连谁，这个请求必然发生在拿到 token 之前。它们能公开是因为只含公钥、URL、节点名
和聚合数字 —— 被扫到顶多知道「这个站现在有几个人在线」，与首页访问量同级。
任何一个字段往里加，都要先问一句「这东西能不能给陌生人看」。

没有节点私钥时 manifest 返回 **503**，而不是伪造一份：伪造的清单客户端验不过会静默回退，
于是「联邦没生效」这件事永远没人发现。

**前端只加骨架，且默认关闭。** `web/src/federation.ts` 里有清单类型、规范化字符串、验签、
选点打分，但 `FF_FEDERATION = false` 且没有任何调用方 —— 打包时被整块摇掉，
页面与 v0.21.0 逐像素一致。先把最容易做错的三件事写成可测的纯函数，P3 打开开关时只接线、不再动逻辑。

验签返回**三态**而非布尔：`valid` / `invalid` / `unsupported`。
iOS 11、Android 5、微信 X5(Chromium 66) 的 WebCrypto **都没有 Ed25519** ——
把这三种环境当成 `valid` 放行，等于攻击者只要挑老浏览器下手就能把用户导去任意服务器。
所以 `unsupported` 的唯一正确处理是「这份清单不参与任何决策」。
同理不用 `AbortSignal.timeout`（iOS<16 / Chromium<103 没有，调用必抛 TypeError），
改用 `AbortController` + `setTimeout`。

### 回滚

- **数据库**：`0021` 的加列 / 加表 / 换索引全部向后兼容，**旧版二进制（v0.21.0）能直接跑在新库上**
  —— 旧代码只按 `username_norm` 查，新索引不阻碍它。要彻底退回旧结构见 `ROLLBACK.md`。
- **服务进程**：切 `releases/PREVIOUS` 软链 + 重启即可，不需要动数据库。
- **节点号**：一旦设成非 0 就不许改（它是全局 ID 的高 10 位）。要重设只能人工清 `node_config` 那一行。

### 验收

`deploy/qa-v022.py`（39 项断言，覆盖 15 个验收点）：迁移落表 / 索引已换 / 审计白名单 49 值 /
序列未被动过 / 两条接口匿名可读 / ETag 304 / 清单验签与篡改必失败 / status 字段与不泄漏 /
健康探针 / 备案接口 / 未登录 401 / 重名注册 409 人性化文案 / 错误密码 401 防枚举。

## v0.21.0 — 2026-11-09

**性质：新增功能。服务端 + 数据库（迁移 `0020`）+ 前端全动，需部署 Pi。**

### 需求

> 登录页面要能显示网站备案和公安部备案，设置由管理员设置。

### 做法

**为什么读取接口不鉴权。** 备案号按规定要展示在面向公众的页面上，而本站最外层那一页就是登录页——未登录状态就要拿到这两串号。所以 `GET /api/v1/site/filing` 匿名可读，它只返回「本来就要公开」的备案号，被扫到也无所谓。

**为什么仍要死守格式。** 这是全站唯一一处「管理员输入的字符串直接上屏、且不受登录保护」的地方。React 会转义，XSS 打不进来，但仍要拒掉尖括号与控制字符——让这类输入一进不来，比指望渲染层每处都写对更可靠。校验规则：

| 项 | 规则 |
| --- | --- |
| 长度 | ≤ 64 字（真实备案号约 20 字，留余量容忍「（原 …号）」这类补充说明） |
| 空白 | 折叠成单空格，首尾剪掉（复制粘贴必带换行，直接拒会让管理员反复试错） |
| 字符 | 拒 `<` `>` 与所有控制字符 |
| ICP | 必须含「ICP」（大小写不敏感） |
| 公安 | 必须含「公网安备」 |

**查询链接在服务端算。** `icp_url` / `police_url` 由服务端拼好返回——哪个平台、哪个参数名，这套知识只该存在于一处。公安备案号里的纯数字段（`\d{10,18}`）抽出来拼成直达链接；抽不出（位数不对）就退回平台首页，不给 `code=` 为空的死链。

**留空 = 关闭。** 不做启用开关：留空本身就是关闭，多一个开关只会产生「开了但没填」这种既显示不出来又让人以为配好了的状态。

### 改动

**服务端**

- `store/migrations/0020_site_filing.sql`（新增）：`site_settings` 单行表（`id=1` CHECK）+ 幂等 seed；**整体重建 `admin_audit_action_check`，36 → 37 值**（逐字保留既有 36 值，追加 `site_filing_update`）。
- `store/site_settings.go`（新增）：`GetSiteFiling` / `UpdateSiteFiling`。后者用 upsert，seed 行被误删能自愈。无 DB 模式返回零值 + nil。
- `httpapi/site.go`（新增）：`handleGetSiteFiling`（匿名，读失败降级为「未配置」）、`handleAdminUpdateSiteFiling`（`withAdmin`，写审计）、`normalizeFilingText`。
- `httpapi/app.go`：注册 `GET /api/v1/site/filing` + `PUT /api/v1/admin/site/filing`。
- `httpapi/site_test.go`（新增）：14 条归一化用例 + 4 条号码抽取 + 3 条链接拼装。
- `auditBot` → `audit` 全局改名（18 处）：它早就不是「机器人专用」的审计助手，名字是历史遗留。

**前端**

- `components/SiteFiling.tsx`（新增）：模块级缓存 + inflight 去重（认证页来回切换不反复打接口，这是全站唯一「未登录也发」的请求）；两项都空时 `return null`，不占位。
- `pages/Login.tsx` / `Register.tsx` / `ChangePassword.tsx` / `Pending.tsx`：卡片底部各挂一处。四个页面都用 `auth-scene`，只挂登录页会造成「注册页看不到备案号」。
- `pages/sub/admin/SiteFilingPage.tsx`（新增）：两个输入框 + 实时预览 + 保存。预览复用登录页同一套 `.site-filing` 样式，不做仿制品——仿制版一旦和真实渲染分叉，管理员看到的就不是用户看到的。
- `SubPage.tsx` / `MainLayout.tsx` / `AdminToolsPage.tsx`：「管理」分组新增「备案信息」入口（`admin_site`）。
- `styles.css`：`.site-filing` / `.site-filing--preview`。

### 验证

| 项 | 结果 |
| --- | --- |
| `go build ./...` / `go vet ./...` | 通过 |
| `go test ./...`（全量） | 通过 |
| `tsc --noEmit` | 通过 |
| `npm run build` | 通过 |
| 迁移 `0020` 落库（真 PG） | ✅ `schema_migrations` 有 `0020_site_filing.sql`，`site_settings` seed 行 `id=1` |
| 未登录写入 | ✅ 401 |
| 非法格式（缺 ICP / 缺公网安备 / 带尖括号） | ✅ 三种均 400，中文文案（`invalid_filing`） |
| 管理员 PUT 写入 | ✅ 200；`  沪ICP备…  ` 剪空白、`沪公网安备\n3101…号` 折叠成单空格并抽出 `police_code=31011502001234` |
| 库内实况 | ✅ 两串原文 + `police_code` + `updated_by=1` 全部正确 |
| 审计留痕 | ✅ `admin_audit` 有 `site_filing_update` 行 |
| 清空（两项都留空） | ✅ 200，读回全空，登录页不再渲染该块（无残留分隔线） |
| 公网匿名读 | ✅ `https://dangerous.vip.cpolar.cn/api/v1/site/filing` 200 |
| 公网登录页渲染 | ✅ 截图确认两项居中显示在卡片底部，版本徽标 `v0.21.0` |
| Pi 部署 | ✅ `current` 已切、`DANGEROUS_VERSION=v0.21.0`、healthz `v0.21.0` + `database=up`、readyz 200 |

> 验收时临时写入的演示备案号（`沪ICP备12345678号-1` / `沪公网安备 31011502001234号`）已清空，真实号码由管理员在「管理工具 → 备案信息」自行填写。`admin_audit` 保留 4 条 `site_filing_update` 测试痕迹——审计只追加、不清理。
> 验收用的 admin 会话是在库里临时插入的（`server.env` 里的初始口令在 admin 首登改密后已失效），验完已删除并核对无残留。

## v0.20.4 — 2026-11-09

**性质：安卓客户端原生层修缺陷。服务端 / 数据库 / 前端零改动、无新迁移，故本版不部署 Pi。**

### 现象

用户在**安卓客户端**里发朋友圈，选好照片后报：`选中的「photo_1794223531420.jpg」是空的（0 字节）：系统没有把图片数据交给网页…`；同一台手机上**聊天里发照片完全正常**。

v0.20.1 / v0.20.2 / v0.20.3 三版都是改前端（魔数嗅探、体积文案、0 字节自救），用户的结论始终是「还是不对」。

### 根因（前三版为什么白改）

**报错里的文件名就是证据**：`photo_<13 位毫秒时间戳>.jpg` 只有一处会生成 —— `MainActivity.createCameraIntent()`（`android/.../MainActivity.kt:434`）。网页永远造不出这种名字，所以「0 字节」是**原生层交给网页的**，前端再怎么改也只能如实报错。

链路复现（旧代码）：

```kotlin
// 旧 onShowFileChooser：为了在选择器里多给一个「相机」入口，
// 对**每一次**图片选择都预先发一个相机输出 URI
if (params.isCaptureEnabled || accepts.contains("image")) {
    createCameraIntent()?.let { chooser.putExtra(EXTRA_INITIAL_INTENTS, arrayOf(it)) }
}

// 旧结果回调：这个分支是**无条件**兜底
val parsed = WebChromeClient.FileChooserParams.parseResult(...)
when {
    !parsed.isNullOrEmpty() -> parsed
    cameraUri != null -> arrayOf(cameraUri!!)   // ← 文件可能从未被写入
    else -> null
}
```

三个缺陷叠在一起：

1. **无条件兜底**：只要系统没解析出相册 URI，就把相机那个 URI 交出去 —— 而那个文件**根本没有内容**（用户压根没拍照，只是从相册选的）。
2. **`parseResult` 只认两种形态**（`data.clipData` / `data.data`）：朋友圈九图是 `EXTRA_ALLOW_MULTIPLE=true`，部分 ROM 的「文件」类应用把结果塞在 `EXTRA_INTENT` 里，`parseResult` 取不到就返回空 → 正好走进缺陷 1。
3. **相机输出从不校验**：相机写入失败/未写入时仍会回 `RESULT_OK`，旧代码照样把空文件交出去。

**这解释了「聊天能传、朋友圈不能传」**：聊天图片是单选，返回值干净、走 `parsed` 分支；朋友圈九图是多选，落进兜底分支。

### 改动（`android/`）

- **不再无条件兜底**：相机文件必须 `exists() && length() > 0` 才认；`cameraFile` 单独记录，结果回调里逐条校验。
- **新增 `extractResultUris()`**：依次尝试 `data.clipData` → `data.data` → `EXTRA_INTENT` 里的 `clipData` / `data`，把多选场景的三种返回形态都覆盖。
- **新增 `importPickedUri()`**：把选到的 `content://` **复制进 `cache/picked/`** 再交给 WebView。复制过程本身就是「强制读出字节」——懒加载素材会老实吐数据，真读不到就是真空；复制后 `File.size` 才是真的。读不到（异常 / 0 字节）→ 丢弃该张。
- **扩展名按 MIME 推断**（`extForUri()`），`file_paths.xml` 增加 `picked/` 路径。
- **新增单选兜底 `launchSinglePicker()`**：这一轮一张都读不出来时，自动退回「单选相册」——即聊天图片走的那条**本机已验证可用**的路。只重试一次，避免死循环。
- **移到后台线程**：九图可能有几十 MB，复制+校验不能压在主线程（否则 ANR）。
- 相机输出改为**预创建文件**（部分相机要求目标文件已存在），并加 `sweepDir()` 清理两小时前的临时产物。
- `versionCode 5 → 6`，`versionName 0.17.0 → 0.20.4`（此前一直没跟着发版号走）。

### 验证（Android 15 模拟器，实测通过）

用一个把 App 临时指向本机测试页的办法验证原生链路（测试页 `<input type="file" accept="image/*" multiple>`，选中后打印 `File.size` 并用 `FileReader` 实读字节）：

| 用例 | 结果 |
|---|---|
| 单选相册 | `pick_…jpg` / 279295 字节 / 实读 279295 / 头 `ff d8 ff e0` ✅ |
| 多选两张 | 2 个，279295 字节（JPEG，头 `ff d8 ff e0`）+ 296992 字节（PNG，头 `89 50 4e 47`，扩展名正确推断为 `.png`）✅ |
| 拍照 | `photo_<毫秒>.jpg` / 72676 字节 / 实读 72676 / 头 `ff d8 ff e1` ✅ |

另核对：release 包已签名，证书 SHA-256 仍为 `13139c35…2319`（与已装机版本同钥，可覆盖安装）。

### 影响面与注意

- 只影响安卓客户端。**用户必须装新 APK 才生效**（前端修不了这一步）。
- Web 端浏览器路径不受影响；服务端零改动，Pi 仍停在 v0.20.3。

## v0.20.3 — 2026-11-09

**性质：给「系统报 0 字节」补一条自救路径 + 把空文件文案改成可操作的说明。纯前端改动，服务端 / 数据库零改动、无新迁移。**

### 现象

v0.20.2 上线后用户发朋友圈报：`选中的「photo_1794222965455.jpg」是空的（0 字节），可能没有真正选中，或文件还没从云端下载完，请重新选择`。用户明确表示相册里能看到这张图、也能选中，但拿到的文件是 0 字节。

（文件名里 `1794222965455` 是当天的毫秒时间戳，说明这是刚保存进相册的图片。）

### 判断

「相册里看得见、选中后 0 字节」有两种成因，只有第一种我们能救：

1. **`File.size` 在说谎**：某些平台对惰性物化的素材把 size 报 0，内容其实拿得到；云端素材也可能在选中之后才落地。
2. **文件真的是空的**：相册缩略图来自系统缓存，底层资源损坏或压根没下载下来。这种情况任何网页都拿不到字节 —— 浏览器不会给第二条取数通道。

### 改动（`web/src/upload.ts`）

- 新增 `readAll()`（`FileReader`，不用 `blob.arrayBuffer()`，iOS 11/12 没有）与 `reviveEmptyBlob()`：size 为 0 时**先读一次真实字节**，读到就用真实内容重建 Blob（size 从此正确，后续嗅探/解码全走正常路径）；读不到则等 250ms 再试一次（等云端素材落地）；两次都不行才判定为空。
- 空文件文案改写成可操作说明：`选中的「X.jpg」是空的（0 字节）：系统没有把图片数据交给网页。请先在相册里打开这张图、等它加载完成后再选，或换一张图片`。
- 失败时向控制台输出诊断（`name` / `size` / `type` / `lastModified`），不打扰用户，但下次可以直接从日志判断。

### 验证（Chrome headless）

| 用例 | 结果 |
|---|---|
| 真·0 字节 `photo_1794222965455.jpg` | `empty_file` → 如实报错并给出补救步骤 |
| **size 造假为 0、真实字节 172015** | **救回**：正常压成 9238B / 256×192 |
| 正常 JPEG 对照 | 9238B / 256×192 |

### 已知边界

若文件**确实**是 0 字节（第 2 种成因），客户端无解，只能由用户让图片重新落地到本地（在相册里打开一次触发下载，或重新保存）。这条边界值得写进产品说明，否则用户会持续认为是「这个 App 发不了图」。

## v0.20.2 — 2026-11-09

**性质：修复 v0.20.1 新文案自身的两个缺陷（体积取整说谎、空文件无专判），并补齐「失败信息必须可定位」。纯前端改动，服务端 / 数据库零改动、无新迁移。**

### 现象

v0.20.1 上线后用户传朋友圈配图报：`这张 未知格式 图片解码失败（1KB）。浏览器无法解析，请另存为 JPG/PNG 后再试`。

### 三个问题，其中两个是我自己在上一个版本写进去的

1. **体积取整在说谎**：`sizeText()` 用了 `Math.max(1, Math.round(bytes / 1024))`，导致 **0–1023 字节全部显示成「1KB」**。用户看到「1KB 的图打不开」会以为是「一张很小的合法图片解不了」，而真相很可能是**0 字节的空文件**。这条把排查方向整个带偏。
2. **空文件没有单独分支**：0 字节文件一路走到解码失败，被报成「未知格式解码失败」。它压根不是格式问题，是**根本没拿到文件**——iOS 从 iCloud 选未下载完的照片、或选择器没真正返回内容时会这样。
3. **文案拼接有空格**：模板里 `${label}` 前后带了空格，输出成「这张 未知格式 图片」，中文读起来是断的。
4. 顺带：失败信息里没有**文件名**，用户报「解码失败」时无法判断他到底选了哪个文件。

### 改动（`web/src/upload.ts`）

- `sizeText()` 改成说真话：`0 字节` / `N 字节`（<1024）/ `NKB` / `N.MB`。
- 新增错误码 `empty_file`，`compressImage` 最前面拦 0 字节，文案直接点明「可能没有真正选中，或文件还没从云端下载完」。
- `decodeImage()` 接收 `{name, bytes}` 上下文：
  - 有格式：`这张图片「a.tiff」（TIFF，148KB）无法在本机解码，请换一张，或另存为 JPG/PNG 后再试`
  - 无格式（嗅探不到任何图片头）：`无法识别「tiny.bin」（1 字节）：没有检测到任何图片头，可能选错了文件或文件已损坏，请重新选择`
  - 两种情况都带**文件名 + 精确字节数**，不再出现「可能是 XX」的猜测。

### 同类问题排查结论

全站图片上传共 5 个入口（个人头像 `uploadAvatar`、群头像、聊天图片、朋友圈九图、朋友圈封面），**全部收敛在 `compressImage` 这一条管线**，无旁路：`new FormData` 只出现在 `upload.ts` 的四个封装里（另一个在敏感词 CSV 导入，与图片无关）。因此本次修复对五处同时生效。

### 验证（Chrome headless，7 个真实样本 + 4 个边界用例）

真实样本零回归：HEIC→JPEG、TIFF 原样透传、BMP/WebP→JPEG、PNG 保透明透传、JPEG/GIF 达标透传。

边界用例：
| 输入 | 错误码 | 文案 |
|---|---|---|
| 0 字节 `IMG_0000.HEIC` | `empty_file` | 选中的「IMG_0000.HEIC」是空的（0 字节），可能没有真正选中，或文件还没从云端下载完，请重新选择 |
| 1 字节 `tiny.bin` | `decode_failed` | 无法识别「tiny.bin」（1 字节）：没有检测到任何图片头，可能选错了文件或文件已损坏，请重新选择 |
| 900 字节垃圾 `garbage.jpg` | `decode_failed` | 无法识别「garbage.jpg」（900 字节）：没有检测到任何图片头…… |
| 无文件名空 Blob | `empty_file` | 选中的文件是空的（0 字节）…… |

## v0.20.1 — 2026-11-09

**性质：修复「HEIC 等浏览器解不了的图片在客户端就被判死」+ 客户端解码不再替服务端做决定 + 错误文案精准化。纯前端改动，服务端 / 数据库零改动、无新迁移。新增前端依赖 `heic2any@0.0.4`（libheif 的 wasm 包，懒加载，不打进主包）。**

### 现象

v0.20.0 上线后用户传群头像仍报「这张图片无法识别，可能是 HEIC 等特殊格式，请另存为 JPG/PNG 后再试」。这条提示来自客户端 `decodeImage` —— **服务端根本没收到请求**，说明卡在浏览器解码，不是格式白名单。

### 两个真因（都在客户端）

1. **HEIC/HEIF 浏览器三家全解不了**，而 v0.20.0 只把「服务端」扩到 webp/bmp/tiff，客户端遇到 HEIC 依旧三次解码全失败后直接抛错。安卓部分机型（三星/小米/OPPO）默认「高效图片格式」就产出 HEIF，iPhone 则会在上传时由系统转成 JPEG，所以这个坑主要在安卓侧暴露。
2. **客户端先解码，等于把服务端本来支持的格式挡在门外**。TIFF 浏览器普遍解不出来，而 Go 侧 `media.DecodeAutoOrient` 有解码器 —— v0.20.0 的服务端扩展因此**在 TIFF 上完全没生效**。同理，超大分辨率照片在手机上解码 OOM 时，服务端其实能处理，客户端却先判死。

另外发现 v0.20.0 的文案有罪：那句「可能是 HEIC」是**猜测**，会把「解码失败」的一切原因（OOM、损坏、真特殊格式）统统误导成「换格式」。

### 三处改动（`web/src/upload.ts`）

1. **按魔数嗅探真实格式**（`sniffImageFormat`，只读前 32 字节，用 `FileReader` 而非 `blob.arrayBuffer()` 以兼容 iOS 11/12）。不再信 `file.type` —— 安卓文件选择器常给空串，HEIC 又常被改名 `.jpg`。识别 jpeg/png/gif/webp/bmp/tiff/heic/avif。
2. **HEIC/HEIF → 本地转 JPEG**：动态 `import('heic2any')` 懒加载（1.35MB，gzip 341KB，单独 chunk），只有真的选到 HEIC 才下。转完照常走归一化与压缩，后续分支完全复用。无 `WebAssembly`（老内核）或加载失败时给出可操作的中文提示，不静默。
3. **解码失败 → 原样上传兜底**：若格式属于服务端能解的白名单（jpeg/png/gif/webp/bmp/tiff）且 ≤8MiB，直接上传原始字节，由服务端解码与缩放。这条同时覆盖 TIFF 透传与手机端 OOM 两种场景。
4. **文案改成陈述句**：带真实格式名与体积（如「这张 TIFF 图片解码失败（148KB）」），不再猜「可能是 HEIC」。
5. 透传的 blob 补 `withType()`：`File.type` 只读且可能为空，空类型会让上传文件名被硬写成 `.jpg`（服务端靠嗅探不受伤，但抓包/日志会骗人）。

### 验证（Chrome headless 实跑，7 个真实样本，MIME 全部留空模拟安卓）

| 样本 | 嗅探 | 头像（256/120KB） | 聊天（1600/900KB） |
|---|---|---|---|
| sample.heic（pillow-heif 生成的真 HEVC 容器） | heic | JPEG 9.2KB 256×192 | JPEG 103KB 1200×900 |
| sample.tiff | tiff | 原样透传（`49 49 2a 00`） | 原样透传 |
| sample.bmp (3.2MB) | bmp | JPEG 8.9KB | JPEG 72KB |
| sample.webp | webp | JPEG 8.9KB | JPEG 73KB |
| sample-alpha.png | png | JPEG | PNG 透传（`89 50 4e 47`） |
| sample.jpg | jpeg | JPEG | JPEG 透传 |
| sample.gif | gif | JPEG（取首帧） | GIF 透传（`47 49 46 38`） |

HEIC 首次解码 3.0 秒（含 wasm 编译与实例化），同会话第二次 1.75 秒。

### 已知边界

- **HEIC 解码在客户端完成**，服务端仍不收 `image/heic`（直接打接口会 400 `unsupported_image_format`）。好处是服务端零依赖、快照即完整；代价是老内核无 WASM 的用户仍传不了 HEIC。
- **AVIF** 依赖浏览器原生解码（Chrome 85+ / Safari 16+），Go 侧同样没有解码器，解不了时按格式名报错。
- **原样透传上限 8MiB**，与服务端单文件 10MiB 留出 multipart 包头余量。
- **公网 cpolar 链路对 >2MB 的请求体间歇性断连**（3MB 约 1/5 成功），与本版无关、未修；因此大图透传在公网仍可能失败，只是不再被客户端误判成「格式不支持」。

## v0.20.0 — 2026-11-09

**性质：三个新功能（图片全格式支持、群聊 @ 提及、消息引用）+ 两处用户可见缺陷修复 + 一处部署配置修正。** 新增迁移 `0019_mentions_and_quote.sql`（只加表 / 加列 / 加索引，无 UPDATE 回填）；新增依赖 `golang.org/x/image v0.23.0`（为 WebP 解码，从 2019 年版本升级，其它模块未动）。API 增量：`GET /rooms/{id}/members`、`POST /messages` 的 `quoted_message_id`、`MessageView.mentions` / `quoted`、`ConversationView.mention_unread`、新错误码 `unsupported_image_format`。

### 起点：用户报「朋友圈不能发照片」「群头像不能添加照片」

彻底排查后发现**这不是同一个 bug，是三条不同的根因**，且都不在「功能没写」这一层：

| 位置 | 真实根因 |
|---|---|
| 群头像 | 前端写死 `disabled={!isOwner}`，非群主点了**毫无反应**、无任何提示；而后端规则是「站点管理员或群主」，前后端矛盾。它还是全站**唯一不经过 `compressImage`** 的上传入口，原文件直传，服务端只认 jpeg/png/gif → WebP / BMP / TIFF / HEIC 一律 400。入口本身也藏得深，聊天窗口点群名没反应。 |
| 朋友圈 | 链路完整（前端有九宫格、`POST /moments/images` 可用、`CreateMoment` 同事务写 `moment_images`），但 `publish()` 只把 `state==='done'` 的图算进 `blob_ids`，**上传失败的图被静默丢弃**：写了字 → 发成纯文字动态；只选图没写字 → 提示「写点什么或选一张图片吧」，而用户明明选了图。`uploadOne` 又 `catch {}` 吞掉服务端错误码。更隐蔽的是发表页 `.mm-composer` 是 `z-index:40` 整屏浮层，**把页面上那条错误提示条整个盖住** —— 即使弹了提示用户也看不到。 |
| 全局 | 服务端白名单只有 jpeg/png/gif。而 vendor 里的 `golang.org/x/image/bmp`、`tiff` 解码器**本来就在**（被 `imaging` 间接注册了 `image.RegisterFormat`），只是被白名单挡在门外。GIF 动图则被前端 canvas 压成静态 JPEG、服务端也只取第一帧，表情包发出去不动了。 |

顺带排除了一个怀疑：Service Worker 没有 `fetch` handler、没有缓存层，不存在「缓存住旧版页面导致界面里没有选图入口」。但 nginx 对 `index.html` **完全没设 `Cache-Control`**，浏览器会按启发式规则缓存 HTML，长期使用的用户可能短暂拿到指向上一个版本 JS 的旧页面 —— 这条一并修（见修复 3）。

### 功能 1：图片全格式支持（客户端归一 + 服务端广收）

**客户端**（`web/src/upload.ts`）：把「压缩」升级为「归一化」，按格式分路，顺序不可调换：

1. **GIF 动图 → 原样透传**，不压缩不重编码（重编码必然丢动画）。单独一档上限 `GIF_MAX_BYTES = 5MB` —— 不沿用聊天的 900KB：表情包动图普遍 2–5MB，卡 900KB 等于「GIF 支持」名存实亡。
2. **PNG → 体积与长边都达标时原样透传**，保透明（此前透明区会被白底填充）。
3. **JPEG 达标 → 原样放行**（原有快路径）。
4. **其余（WebP/BMP/AVIF/HEIC 等浏览器能解的）→ canvas 转 JPEG**，白底填充不变。

同时把「上传用的 File」统一由新的 `fileForUpload()` 推导扩展名与 MIME，**不再一律命名成 `.jpg` + `image/jpeg`** —— GIF/PNG 透传时文件名与 type 会跟着正确（`.gif` / `.png`）。错误改成带 code 的 `CompressError`（`decode_failed` / `gif_too_large` / `canvas_failed` / `encode_failed`），`message` 仍是可直接上屏的中文，老调用方只读 `err.message` 照旧工作。

**服务端**（`server/internal/media/image.go`）：白名单扩为 **jpeg / png / gif / webp / bmp / tiff**。`DecodedImage` 新增 `Mime`，并增加**透传分支**：GIF 始终原样透传（不解码不缩放）、PNG 在长边达标时原样透传、JPEG 快路径保留；其余走 `imaging` 解码 + `Fit` + 转 JPEG。

WebP 解码靠把 `golang.org/x/image` 从 `v0.0.0-20191009…` 升到 **v0.23.0**（`go.mod` 仅此一行变化，`go.sum` 只增该模块三行）。`bmp` / `tiff` / `webp` 改为**显式空白导入**并注释理由：此前 bmp/tiff 靠 `imaging` 间接注册，换掉 imaging 就会静默失效。

**下载不再谎报类型**：`handleGetImage` / `handleAdminGetImage` 改用 blob 的 `Mime`（`imageMimeOf` 只放行 6 种 `image/*`，空值或异常回落 `image/jpeg`，历史行全是 JPEG 故不受影响）。**头像 / 封面 / 群头像仍固定 `image/jpeg`** —— 它们必然经 `ResizeBytes` / `FitWidthBytes` 重编码。

**错误分流**：新增 `ErrUnsupportedFormat`（格式探测失败，如 HEIC）与既有 `ErrImageFormat`（探测出来但不在白名单）合并为 **400 `unsupported_image_format`**，文案「图片格式不支持，请换成 JPG／PNG／GIF／WebP 格式」；不再与「文件损坏」混用同一句 `invalid_image`。

### 功能 2：群聊 @ 提及

**v0.19 只有机器人触发用的一套正则**，它与人类成员的 @ 在数据模型上完全不重叠：`messages` 表没有任何 mention 字段，@ 普通人等于纯文本（不落库、不提醒）。本版补齐：

- **迁移 0019** 新建 `message_mentions(message_id, account_id)`，`message_id` 外键指向 `messages(message_id) ON DELETE CASCADE`、`account_id` 指向 `accounts` CASCADE，另建 `message_mentions_account_idx`（联合主键前缀是 message_id，按人反查必须独立索引，否则会话列表子查询退化成全表扫描）。撤回是改密文不删行，不受级联影响；硬删账号时提及行随之清理，不留「消息没了 @ 记录还在」的幽灵角标。
- **解析抽成单一真源** `server/internal/mention`（`Parse` / `Strip` / `IsTerminator`），由终止符常量自动生成正则，杜绝「常量改了正则没改」。机器人包改为复用，删除本地重复实现。终止符补齐 **`、` `「」` `《》` `…` `~` `～` `·`**，并显式把 **U+3000 全角空格** 纳入（Go 的 `\s` 不含它 —— 此前 `@客服　你好` 会把「客服　你好」整段当用户名）。
- **落库与推送**：仅 `conversation_type=room` 且 `kind=text` 时解析，用**敏感词替换后**的明文（与机器人旁路一致），按群成员校验后映射 `account_id`，与消息**同事务**写入。非成员 / 已退群 / 已注销的用户名**静默忽略**，不让一条消息因为 @ 了不在群里的人而失败。单条上限 32 人（正文可塞几百个 @，每个都要换一次未读计数与一次穿透推送，是能被滥用的放大器）。
- **`mentions` 进 DTO**：REST 响应、WS `message` 帧、上线补推全部走同一个 `view.MessageView`，加字段即三条通道同时生效，**不需要新 WS 帧类型**。
- **被 @ 的未读**：`ListConversations` 增加 `mention_unread`（该会话中 `id > last_read` 且存在指向我的提及）。前端会话列表预览前加 `[有人@我]`，且**免打扰会话在被 @ 时仍显示数字角标**（不再是单纯圆点）。
- **免打扰穿透推送**：`push.Job` 增加 `MentionedAccountIDs` 与 `MentionBody`，派发器把过滤条件从 `if !muted[id]` 改为 `if !muted[id] || mentioned[id]`，被 @ 的人用「昵称 在群里@了你：正文」那一版 payload。这是 @ 功能的意义所在 —— 被点名却因为免打扰收不到，等于没做。
- **前端**：输入框检测光标前最近的 `@`（其后到光标不含空白），200ms 防抖调 `GET /rooms/{id}/members?q=&limit=20` 弹候选；选中后替换为 **`@username` + 一个半角空格**（这个空格是硬要求：服务端从 `@` 读到空白/终止符为止，不补空格时 `@客服你好` 会整段被当成用户名，@ 不到任何人）。气泡内按 `mentions` 高亮，**用 React 文本节点切分，不用 `dangerouslySetInnerHTML`、不用 `replaceAll`**。

### 功能 3：消息引用

- **迁移 0019** 给 `messages` 加 `quoted_message_id`（无外键：引用是展示用弱引用，不能让一条历史引用挡住硬删流程）+ 部分索引（NULL 不进索引，几乎零成本）。
- **只存 ID、不存原文快照**。原消息被撤回时 `0013` 会把 `content_cipher` 覆写成空串密文，读引用时二次解密得到空文本 → 引用块自动降级成「原消息已撤回」。这与「撤回即彻底不留原文」的隐私承诺一致，也是本设计的核心取舍。
- **校验顺序刻意如此**：会话一致性 → 已撤回 → 非 system。跨会话检查**优先于**撤回检查，避免用「报错与否」探知别的会话里某条消息是否存在。
- **渲染**：`buildMessageViews` 批量补一轮（一次 `ANY($1)` 取回被引用消息、一次 `ListPublicAccountsByIDs` 合并发送者、一次 `ListMessageMentions`），**不做 N+1**。摘要按 **rune** 截断 50 字符（按 byte 切会把中文切半）。解密失败 / 查不到一律降级为「已撤回」，**不 500**。
- **前端**：长按菜单新增「引用」（引用 → 复制 → 撤回 → 删除；图片消息没有「复制」但有「引用」；已撤回消息在函数开头就 return，天然没有），输入区上方显示引用条（40 字符摘要，按码点截断），发送时带 `quoted_message_id`，失败**保留**引用条以便重试。

### 修复 1：群头像的「死按钮」与权限矛盾

- 权限前后端统一为 `canEditRoomProfile`：**群主 / 群管理员 / 站点管理员**三者任一（此前前端只认群主、后端认站点管理员或群主，群管理员能改群名却不能改头像）。
- **取消 `disabled`**：不能编辑时点击给出明确提示「只有群主或群管理员可以修改群头像」，不再是一个点了毫无反馈的死按钮。
- 群头像补上 `compressImage(file, AVATAR_IMAGE_OPTIONS)`，与个人头像一致；全站已无「不压缩直传」的图片入口。
- **入口可达**：聊天窗口的群名变成可点元素，直达群详情（此前只能「发现 → 聊天群 → 点群」）。

### 修复 2：朋友圈上传失败不再静默

- `uploadOne` 把错误 `message` 与 `code` 存进该图条目，失败缩略图上直接标出原因（九宫格仅约 110px，长句会被裁掉，故用短标签「格式不支持 / 图片太大 / 网络错误 / 被禁言」，完整信息挂 `title`）。
- `publish()` 遇到 `state==='failed'` 时**阻止发布**并提示「有 N 张图片上传失败，请点缩略图重试，或点右上角 × 移除后再发表」，不再把失败的图悄悄丢掉。
- 发表页浮层内**补一条同样的错误条** —— 原来页面上的提示条被 `z-index:40` 的 composer 盖住，等于没有提示。

### 修复 3：入口 HTML 与 Service Worker 不再被启发式缓存

`deploy/config/nginx.pi-dev.conf` 与 `nginx.conf.example` 新增：`/assets/` 长期 `immutable`（带 hash，内容变则文件名变）、`= /index.html` 与 `= /sw.js` 强制 `no-cache, must-revalidate`。此前两者完全没有 `Cache-Control`，只有 etag/last-modified，浏览器按启发式规则缓存 HTML，用户可能拿到指向上一个版本 JS 的旧页面。

> ⚠️ 该配置需 root 权限 reload nginx 才在 Pi 生效（当前部署机无免密 sudo，由维护者手工执行）。仅更新仓库模板不会改变线上行为。

### 已知边界

- **HEIC 无法在服务端转码**：Go 无成熟的纯 HEIC 解码器。现状是「客户端尽力解码（iOS Safari 本身可解 HEIC），服务端识别出 HEIC 时返回专门的 `unsupported_image_format`」。要在任意浏览器都转 HEIC 需引入 1MB+ 的 WASM 解码器，本版未做。
- **手打 `@客服你好`（无空格无标点）解析不到人**：服务端按「`@` 到空白/终止符」取用户名，前端选择器会自动补空格，手打需自行加空格或标点。
- **用户名本身含终止符的历史账号无法被 @ 到**（注册流程不限制标点，收紧会破坏既有账号）。
- **历史消息不回溯生成 mentions**（无 UPDATE 回填）。
- **`-` 刻意不作为终止符**：`my-bot` 是合法用户名，加了 `-` 会让「能创建的用户名一定能被 @ 到」这条不变量被打破。
- **服务端 GIF 上限仍是单文件 10MiB**（前端放行 5MB），5–10MB 只有非前端客户端能走到；受 TTL 限制，未单设 GIF 专用常量。
- **图片消息暂不支持「带引用发送图片」**：引用一条图片消息、再回一段文字是支持的；反过来（带引用发图）未做。
- **被 @ 的免打扰穿透目前只作用于 Web Push**；应用内角标已区分（`mention_unread`），不再只是一个圆点。
- 传播层：`message_mentions` 单条上限 32 人。

### 影响面

- 后端：`bot/service.go`、`httpapi/{app,media,moments,messages,rooms,views}.go`、`media/image.go`、`push/dispatcher.go`、`store/messages.go`、`view/types.go`；新增 `mention/`、`store/mentions.go`、`store/room_member_search.go`、`httpapi/room_members.go`、迁移 `0019`。
- 前端：`upload.ts`、`realtime.tsx`、`types.ts`、`styles.css`、`pages/sub/{ChatWindowPage,MomentsPage,RoomDetailPage}.tsx`、`pages/tabs/ChatsTab.tsx`、`pages/SubPage.tsx`。
- 测试：新增 `media/image_format_test.go`、`httpapi/{media_mime,mentions_quote}_test.go`、`mention/mention_test.go`；QA 脚本新增一节。

### 验收

`go build/vet` 无输出；`go test -mod=vendor ./... -count=1` 13 个包全 ok；`tsc --noEmit` 无错；`npm run build` 通过。端到端由 QA 在已部署实例上跑（含图片格式矩阵、GIF 字节一致、引用降级、@ 未读与免打扰穿透）。

### 部署提示

需重建 `web/dist`（前端有实质改动）；后端需在 Pi 上 aarch64 重编；**迁移 `0019` 会在首次启动时自动应用**（幂等）；`DANGEROUS_VERSION` 必须同步为 `v0.20.0`。若同时应用 nginx 缓存头，需 root reload。

## v0.19.2 — 2026-11-09

**性质：纯缺陷修复，无新功能、无数据库迁移、无新增依赖。** 不动 `0001`–`0018` 任何迁移，不改 `messages_check`。API 契约仅两处**状态码纠正**（槽位写接口在「机器人不存在」时由 400/500 改为 404），错误码字符串、请求 / 响应结构均未变。本次不部署 Pi（由主理人执行）。

v0.19.1 上线软删后，静态复核又发现四类缺陷：两个是**软删留下的写路径漏洞**（数据被写进已下架机器人），一个管理端**口径问题**（用户列表混入机器人），一个**运维可辨识性**问题（同名冲突只给笼统文案）。

### 修复 1（严重，B-3）：`UpdateBot` 只提交 profile 字段时「脏写先提交、404 后返回」

**现象**：对一个已软删（下架）的机器人发 PATCH，只带 `enabled` / `timeout_ms` / `rate_per_min` / 兜底文案这类 profile 字段，接口返回 404，但 `bot_profiles` 里的值**已经被改了**。

**机制**：`UpdateBot` 的两条 UPDATE 分支各自独立。账号分支的 UPDATE 带 `deleted_at IS NULL`，但它只在 `len(accountSets) > 0`（即提交了 nickname / gender / avatar 至少一个字段）时才执行；profile 分支的 UPDATE 只按 `account_id` 定位，**没有任何未删校验**。于是「只提交 profile 字段」的 PATCH 会把脏写提交进事务，错误一直拖到收尾的 `GetBot` 才以 `ErrBotNotFound`（404）冒出来。

**修法**：在事务开始、**任何写之前**先做一次存在性断言，不满足直接 `return BotAccount{}, ErrBotNotFound`。没有采用「给 profile UPDATE 加 `EXISTS` 子查询」的做法 —— 那只会把脏写变成静默 0 行，404 依然来自 `GetBot`，本质问题没解决。

### 修复 2（B-4）：三处写路径不校验账号存在性，可写已下架机器人

**现象**：已软删的机器人仍能被「切换主模型」「PUT 槽位配置」「删除槽位」，接口返回成功。

**机制**：软删只置 `accounts.deleted_at` 与 `bot_profiles.enabled`，`bot_profiles` / `bot_model_slots` 的行都还在。三处写路径各自只看自己的表，不看账号：

- `SetPrimarySlot`：`SELECT primary_slot FROM bot_profiles WHERE account_id = $1 FOR UPDATE`，账号软删后该行仍在 → 能给下架机器人切主备指针；
- `UpsertSlot`：事务里只有 `getSlotTx`（读 `bot_model_slots`）→ 能给下架机器人写入 `base_url` / `model` / **加密后的 API Key** / 自定义请求头；
- `DeleteSlot`：裸 `s.db.Exec("DELETE FROM bot_model_slots ...")`，无事务、无校验 → 静默删掉并写一条审计。

**修法**：三处都在事务内、任何写之前调用同一个存在性守卫；`DeleteSlot` 从裸 `Exec` 改为「断言 + DELETE 同一事务」，保持原子。

### 设计：`requireActiveBot` —— 写路径的单一真源

引入 `func (s *Store) requireActiveBot(ctx, q dbOps, id int64) error`，内部一条 SQL：`SELECT TRUE FROM accounts WHERE id = $1 AND account_kind = 'bot' AND deleted_at IS NULL`，`pgx.ErrNoRows` → `ErrBotNotFound`（沿用既有 404 语义，不新增错误码）。

与 v0.19.1 的 `botAccountJoin` 形成对称分工，两条都在注释里写死了「新增…都必须走它」：

- `botAccountJoin` 管**读**：`GetBot` / `ListBots` / `ResolveBotsByUsernames`；
- `requireActiveBot` 管**写**：`UpdateBot` / `SetPrimarySlot` / `UpsertSlot` / `DeleteSlot`。

参数取 `dbOps`（`*pgxpool.Pool` 与 `pgx.Tx` 的共同子集），事务内传 `tx`、事务外传 `s.db`，同一段 SQL 两种场景复用，避免三处各写一遍、将来又漏一处。守卫**故意不加 `FOR UPDATE`**：`DeleteBot` 需要行锁是因为它自己要翻那一行的 `deleted_at`；其余写路径只需存在性，并发软删的最坏后果是「守卫通过后账号被软删」，此时写入的是 `enabled` / `base_url` 一类配置列，不会产生消息归属错误。

### 修复 3（B-2）：管理端「用户管理」列表只显示真人

**现象**：`GET /admin/users` 会把机器人账号和真人一起列出来，`total` 也把机器人算进「用户总数」。管理员在用户页对机器人执行「禁用 / 重置密码 / 禁言 / 删除」，语义混乱。

**机制**：`0018_ai_bot.sql` 给 `accounts` 增加了 `account_kind`，机器人也是 `accounts` 行，而 `ListAdminUsers` 的过滤条件首条是 `[]string{"TRUE"}`（等于不过滤）。

**修法**：`where := []string{"a.account_kind = 'human'"}` —— 只改这一处。`count(*)` 与明细分页**共用同一个 `clause`**，两边口径天然一致，不会出现 total 与列表对不上。语义已确认：**在用的机器人也被排除**，不只是已软删的；机器人只在自己的机器人页管理。同文件审计日志列表（`ListAudit`）的 `[]string{"TRUE"}` 刻意不动。

**调用方排查**：后端仅 `httpapi/admin_ext.go:34`（`GET /admin/users`）一处；前端四处消费（`UserListPage`、`UserDeletePage`、`UserPicker`（禁言目标选择）、`AdminToolsPage` 的「用户总数」指标），均无「依赖机器人出现在用户列表」的行为，无需改动。

### 修复 4（B-1）：软删机器人占用同名时，409 文案不可辨识

**现象**：删掉机器人后重建同名，管理员看到笼统的「该用户名已被占用」，但在机器人列表里根本找不到这个冲突对象（`b0234` 那次运维困惑的由来）。

**机制**：`accounts_username_norm_uq` 是**全表无谓词**的唯一索引，已软删的机器人行仍然占着用户名，而它在管理端已经不可见（软删的读路径全部过滤）。

**修法**：只在**冲突路径**上多做一次归类查询（`Store.UsernameConflict`），正常创建路径零开销：命中「`account_kind='bot'` 且 `deleted_at` 非空」→ 409 文案改为「该用户名已被已下架的机器人占用，请换一个名称」；真人占用 / 在用机器人占用 / 查不到 / 查询失败 → 保持原样「该用户名已被占用」。错误码仍是 409 `username_taken`，不新增。查询参数必须是 `normalize.Username()` 的结果（与 `accounts.username_norm` 同源），直接拿原始用户名会因大小写 / 下划线 / 连字符被剥离而对不上。查询失败一律降级为原样文案，绝不让「重名提示」变成 500。

前端无需改动：`api.ts` 抛出的 `ApiError.message` 即后端 `error.message`，`BotEditPage` 的保存失败提示已经显示它。

### 修复 5：槽位写接口的状态码纠正（400 / 500 → 404）

修复 2 的直接后果：守卫让「对已下架机器人写槽位」从「204 假成功」变成 `ErrBotNotFound`，而这两个 handler 原本没有 404 分支 —— `PUT /admin/bots/{id}/slots/{slot}` 会把任何 store 错误映成 400 `invalid_slot`（参数其实合法），`DELETE` 会映成 500 `internal`（把「对象不存在」当服务端故障）。若不补，等于把一处错误码从「错」改成「更错」。

两处都加 `errors.Is(err, bot.ErrBotNotFound) → 404 not_found`，并排在原兜底分支**之前**。参数校验优先级保持不变：`id <= 0` → 404、`slot` 越界 → 400、`slot 1 删除` → 422 均在调用 store 之前判定。

### 已知边界

- **`PUT /slots/{slot}` 的 `slot1_required`（422）分支实际不可达**：紧邻其前的 `validateSlotInput` 已把「`base_url` / `model` 为空」拦成 400 `invalid_slot`。属既有优先级问题，本版**未改**（改它会把现有的 400 变成 422，需与 QA 的优先级用例一并裁决）。`DELETE` 的 `slot 1 → 422` 是可达的，由 QA 用例覆盖。
- **在用机器人也从「用户管理」列表消失**：这是 B-2 选定的口径（机器人只在自己的页面管理），不是漏过滤。
- **`primary` / `slots` PUT/DELETE / `test` / `calls` 仍无「先查机器人是否存在」的前置检查**：写路径已被守卫拦住，但读类接口对不存在的 id 仍返回 200 + 空 / 未配置，属旧边界，本版未动。
- v0.19.0 的 B2 / B4 / B5 / B6 仍成立，未在本版处理。

### 影响面

- `server/internal/bot/store.go`：新增 `requireActiveBot`、`UsernameConflict`；`UpdateBot` / `SetPrimarySlot` / `UpsertSlot` / `DeleteSlot` 加守卫；`botAccountJoin` 注释补交叉引用。
- `server/internal/httpapi/bot.go`：槽位两接口的 404 分流；创建机器人的 409 文案分行。
- `server/internal/store/admin_ext.go`：`ListAdminUsers` 的 where 首条改为 `a.account_kind = 'human'`。
- 测试：新增 `bot/guard_test.go`、`bot/username_conflict_test.go`、`httpapi/bot_username_conflict_test.go`、`store/admin_users_human_test.go`，`httpapi/bot_bugfix_test.go` 追加槽位状态码用例。

无迁移、无新依赖、前端零改动。

### 验收

- `go build -mod=vendor ./...` / `go vet -mod=vendor ./...` 无输出；`go test -mod=vendor ./... -count=1` 13 个测试包全绿，**513 条断言 0 失败**（v0.19.1 为 468，本版新增 45 条：写路径守卫 17、槽位状态码 11、用户列表真人 3、同名归类 14）。
- QA 的 30 个独立用例（`bot/qa_v019_test.go` 21 + `httpapi/bot_qa_test.go` 9）全绿，其文件本版未随修复改动。
- 守卫专项：四处写路径对软删机器人一律 `ErrBotNotFound` 且**一条写语句都不发**；守卫 SQL 同时含 `account_kind = 'bot'` 与 `deleted_at IS NULL`；正常机器人四条路径行为不变；源码级断言「`requireActiveBot` 调用点恰好 4 处」（将来有人复制 SQL 或漏一处会立刻红）。
- 状态码专项：软删机器人 PUT/DELETE 槽位 → 404 `not_found`；参数非法（slot 越界 / slot 1 不可删）仍为 400 / 422，未被 404 分支抢先；正常机器人 PUT 200 / DELETE 204 不变。
- 文案专项：软删机器人占用 → 含「已下架」；真人 / 在用机器人 / 查询失败 → 不含「已下架」且文案为原样；归属查询参数为归一化结果（`Bot_One` → `botone`）。

### 部署提示

本版**无前端改动**，`web/dist` 无需重建（如快照内 `dist` 缺失，仍需按常规 `cd web && npm ci && npm run build` 生成）。后端需重新编译（aarch64，`go build -mod=vendor`）。**无数据库迁移**，服务启动时 `latest_migration` 仍为 `0018_ai_bot.sql`。行为变化提醒：部署后「用户管理」列表与「用户总数」指标不再包含机器人，数量会下降，属预期。

---

## v0.19.1 — 2026-11-09

**性质：纯缺陷修复，无新功能、无数据库迁移。** 不动 `0001`–`0018` 任何迁移，不改 `messages_check`，无新增依赖，无 API 契约变更。本次未部署 Pi。

v0.19.0 上线 Pi 后，端到端验收发现「删除机器人」必然失败。根因与修法如下。

### 修复 1（严重）：删除机器人撞 `messages_check`（23514），必然 500

**现象**：Pi 服务日志 `ERROR 删除机器人失败 err="new row for relation \"messages\" violates check constraint \"messages_check\" (SQLSTATE 23514)"`。

**机制**：v0.19.0 的 `DeleteBot` 是物理删账号行。而 `0004_im.sql:196` 的 `messages.peer_id` 是 `ON DELETE SET NULL` —— 删账号时该机器人参与过的 direct 消息 `peer_id` 被置 NULL，行退化成「`conversation_type='direct'` 且 `peer_id IS NULL`」，直接违反 `messages_check`（direct 必须有对端）。于是整笔事务回滚，删除**永远**失败。

**可达性**：不是极端场景。凡机器人当过私聊对端（用户加好友发过一条私聊，哪怕它不回复，消息照常落库），该机器人就**永久删不掉**；全仓没有 `account_kind='human'` 过滤，机器人在搜索 / 邀请候选里与真人无差别。

**修法（软删，不动 CHECK）**：`DeleteBot` 改为单事务三步 —— 行锁 + 类型校验 + 未删校验（`account_kind='bot' AND deleted_at IS NULL FOR UPDATE`）→ `UPDATE accounts SET account_status='disabled', deleted_at=now()` → `UPDATE bot_profiles SET enabled=false`。

- 保留账号行，`messages.peer_id` / `messages.sender_id` 都不再被 SET NULL，**历史消息归属、`is_bot` 标识、审计、调用日志全部保留**。
- 可读性三处共用 `botAccountJoin`（`WHERE a.account_kind='bot' AND a.deleted_at IS NULL`）：`GetBot` → 404、`ListBots` → 不列出、`ResolveBotsByUsernames` → **不再被 `@` 解析**（漏这处等于「删了还能被触发」）。
- `UpdateBot` 的 accounts 写入与 `SetEnabled` 也拒绝已软删机器人（不再对下架对象返回 200 成功）。
- 软删同时置 `account_status='disabled'` 与 `deleted_at`，因此既有的统一准入条件 `accountActiveFilter = account_status='active' AND deleted_at IS NULL`（§8.8 #6）会让机器人自动从用户搜索 / 邀请候选 / 公开资料查询里消失，无需逐点改。
- 刻意**不**放宽 `messages_check` 允许 `direct + peer_id NULL`：那会放松「私聊必须有对端」这条核心不变量，影响全部真人私聊查询。
- 「删除」的产品语义随之明确为**停用 + 下架**，与真人 `HardDelete`（删行 + 墓碑）是两条不同路径。将来若要做「彻底清除」，必须先处理该机器人参与的 direct 消息 `peer_id`，禁止直接删行。

### 修复 2：`bot_delete` 审计顺序（v0.19.0 已知边界 B1）

账号行不再物理删除，`admin_audit.target_id` 的外键一定成立，所以审计改为**软删成功之后**写、`target_id` 指向机器人。原 v0.19.0 把审计写在删除之前且 `target_id` 传 `nil`，删除失败也会留下一条「已删除」的假记录；现已消除。删除失败的 404 / 500 分流保持不变。

### 边界更新

- **B1（`bot_delete` 审计写在删除之前）**：已修复。
- **B3（硬删后历史 bot 消息 sender 置 NULL、显示「已注销用户」、AI 标识消失）**：软删下不再成立 —— 账号行保留，历史消息的发送者与 `is_bot` 标识完整。
- **B2 / B4 / B5 / B6**：仍成立，未在本版处理。

### 影响面

仅 `server/internal/bot/store.go`（`DeleteBot` 软删、`botAccountJoin` 注释、`UpdateBot` / `SetEnabled` 过滤）、`server/internal/httpapi/bot.go`（审计顺序）、`web/src/pages/sub/admin/BotEditPage.tsx`（删除确认文案改为准确语义：「删除后该机器人将从列表移除并停止响应，历史消息、审计记录与调用日志保留」）+ 对应测试。无迁移、无新依赖、无 API 契约变更。

### 验收

- `go build -mod=vendor ./...` / `go vet -mod=vendor ./...` 无输出；`go test -mod=vendor ./... -count=1` 12 个测试包全绿，**468 条断言 0 失败**（v0.19.0 为 464，本版新增 4 条软删回归）。
- QA 的 30 个独立用例（`bot/qa_v019_test.go` 21 + `httpapi/bot_qa_test.go` 9）全绿，且其文件未随本修复改动。
- 新增回归：`TestDeleteBotSoftDeletesAndKeepsMessages`（真跑 `DeleteBot`，断言只发 2 条 UPDATE、零 `DELETE FROM`、零 `SET NULL`）、`TestDeleteBotAlreadyDeletedIsNotFound`（幂等）、`TestDeletedBotNotResolvableNorListed`（三处读路径 + SQL 形状）、`TestSetEnabledRejectsSoftDeletedBot`；原两条硬删断言改写为软删断言。
- `npm run typecheck` 干净；`npm run build` 通过（136 modules）。
- Pi 端到端 129 项中，除删除段 3 条（本版修复目标）外此前全绿；修复后由 QA 复跑删除段确认。

### 部署提示

本版含前端文案改动：部署需在快照内 `cd web && npm ci && npm run build` 重新生成 `dist`（快照与 Git 均不含 `dist`）；后端需重新编译（aarch64，`go build -mod=vendor`）。本版**无数据库迁移**，服务启动时 `latest_migration` 仍为 `0018_ai_bot.sql`。

---

## v0.19.0 — 2026-11-09

**性质：服务端新增「内置 AI 机器人」角色——管理员在后台创建机器人账号，为其配置最多三个模型槽位（三协议族、可主备互切、失败自动降级），并在群里被 `@用户名` 时由服务端调用第三方 AI 生成回复；模型返回的 thinking / 推理过程在服务端剥离，用户只看到结论。服务端（Go + 迁移 + 14 个管理接口）与前端（4 个管理页 + 会话内 AI 标识）均有改动，本次未部署 Pi。**

用户提出四条需求：「给机器人一个角色」「机器人资料与真人同构、可以给它设置 AI API」「支持三个模型、可以在后端主备切换」「前端要屏蔽模型返回的思考过程」。本版按这四条落地。

### 需求 → 实现对应

1. **机器人角色**：`accounts` 新增 `account_kind`（`human` / `bot`，默认 `human`）+ 部分索引；机器人是账号表里的真实行，能被搜到、能加好友、能进群、能收发消息，但**永不登录**（登录 / 改密 / 管理员重置密码三处硬拦）、不参与审批、无手机号（`phone_hash` 留 NULL 避开部分唯一索引）。
2. **资料同构 + AI API 设置**：`bot_profiles`（启停、主槽指针、failover 开关、上下文条数、超时、双频限流、单条消息最多触发数、兜底策略）+ `bot_model_slots`（每槽独立的协议 / Base URL / 模型名 / API Key / 自定义请求头 / temperature / max_tokens / system_prompt / 流式开关 / 超时 / 上下文条数）。昵称、性别、头像与真人同构，另加恒定 AI 标识。
3. **三模型主备互切**：手动互切（`POST /admin/bots/{id}/primary`）**只改 `bot_profiles.primary_slot` 指针**，三份槽位配置一个字段都不清空、前端零重填，写 `bot_primary_switch` 审计（from→to）；自动 failover 仅在 `timeout` / `network`（5xx）/ `rate_limit`（429）时触发，主槽 + 其余已配置且启用的槽按序尝试，**最多降级 2 次（3 次调用封顶）**，且**绝不回写持久化主槽**（用户手动设的主模型不会被一次故障悄悄改掉）。
4. **屏蔽 thinking**：L2 白名单（OpenAI 兼容只取 `content` / `text`，Anthropic 只取 `text` 类型 content block，Gemini 只取非 `thought` 的 `parts`）+ L3 跨 chunk 标签状态机（`<think>` / `<thinking>` / `[THINKING]`，含跨 chunk 标签分段、UTF-8 多字节字符被切在 chunk 边界、`<` 悬空回填），畸形未闭合走 `ErrMalformedThinking`，**宁可一条不发也不发半成品**。system_prompt 末尾追加「直接给出结论，不要输出思考过程或推理步骤」。

### 实现要点

- 迁移 `0018_ai_bot.sql`（幂等，`IF NOT EXISTS` / `DROP CONSTRAINT IF EXISTS` + `ADD` / `ON CONFLICT DO NOTHING`，无 UPDATE 回填）：`accounts.account_kind` → `bot_profiles` → `bot_settings`（单行全局开关）→ `bot_model_slots` → `bot_call_logs`（`bot_id` 为 `SET NULL`，删机器人不丢调用留痕）。
- `admin_audit_action_check` **整体重建为 36 值**：既有 24 值逐字保留 + 新增 12 个 `bot_*`（11 个实际写入 + `bot_test_connection` 预留）。测试连接刻意不写审计（避免噪声），但值留在白名单里。
- A/B/C 三协议族：`openai_chat`（Chat Completions + Responses `output[]`）、`anthropic_messages`（`content` blocks + `text_delta`）、`gemini_generate`（`parts` + `thought` 标记）；SSE 解析走 `bufio.Scanner`（1 MiB 行上限，与 WS 帧上限一致），忽略 `event:` / `id:` / `retry:` 与注释行。
- 三件套透传：自定义 Base URL（给了完整端点就原样用，否则拼接）、自定义模型名（自由文本）、自定义请求头 KV（覆盖默认鉴权头；禁改 `Host` / `Content-Length` / `Transfer-Encoding` / `Connection`）。
- 单次触发**恰好写 1 条** `messages` 记录、1 次 WS 下发；回答落库走既有 `CreateMessage` + `crypto.MessageAAD` 命名空间，`hit_count = 0`。
- 凭据纪律：API Key 与自定义头的值用 AES-256-GCM 加密，AAD 走新命名空间 `botcred:<botID>:<slot>:<field>`（跨机器人 / 槽位 / 字段解密必然失败）；接口只回显 `api_key_set` 与后四位掩码，提交留空 = 不修改；`api_key_version` / `headers_key_version` 支持 KEK 轮换。Key 明文零进 DB 明文列、日志、`admin_audit.detail`、错误详情、响应体。
- `context_turns` 默认 **0**：默认不读历史、只带本次触发消息（`ListHistory` 与 `BuildMessageViews` 都不调用），管理员可配 1–50。这是产品隐私最小化选择，与密码学能力无关。
- `direct_chat_enabled` 默认 `false`，P0 不承载 1:1 会话：即使管理员打开开关，`d:` 会话仍零调用（开关只作为后续能力的预留位）。
- 全链路异步（N1）：REST 响应先 `writeJSON` 返回，机器人在 `Enqueue` 旁路入有界队列，worker 用独立 `context.Background()` + 独立超时，绝不复用请求 ctx、绝不阻塞真人发消息（`http.Server` 的 15s `WriteTimeout` 与 30s+ 的 AI 调用天然冲突）。
- 防风暴：R1 服务端硬过滤（机器人发的消息不得触发任何机器人，防死循环根本，不只靠前端）、`@<用户名>` 精确匹配（不认昵称）、`max_triggers` 默认 1、每机器人并发上限 1、双键限流（机器人维度 + 机器人 × 会话维度）、失败静默或兜底话术（绝不无限重试）。
- 用户名「@ 提及安全字符集」校验：含标点或空格的用户名能创建却永远 `@` 不到（会被提及正则截断，然后静默丢弃 —— 零调用、零日志、零报错），因此在创建与更新时直接拒绝，错误码 `invalid_username_charset`。
- 管理后台：机器人列表页 / 编辑页（基础资料、三张模型卡片、运行策略、测试连接与开关、最近调用只读折叠区）/ 详情路由 / 我的 → 管理工具入口；会话内机器人消息带 AI 标识，会话顶部展示统一隐私话术。

### 安全边界更正（重要，如实记录）

代码核实：`server/internal/crypto/message.go:20` 的注释与 `httpapi/views.go` 中 `MsgCipher.Open` 的调用链证明，**本产品当前没有端到端加密**——消息为服务端加密存储、服务端可解密。因此本次新增的全部 UI 统一采用如下话术（逐字、全局一致，不做例外式表述）：

> 本产品消息为服务端加密存储、非端到端加密；与机器人对话的内容将发送给第三方 AI 服务处理

**存量的对外隐私文案本次未修改**（不在本版范围内，避免一次性扩大改动面），已列为后续独立事项。

### 验收

- `go build -mod=vendor ./...`、`go vet -mod=vendor ./...` 无输出；`go test -mod=vendor ./... -count=1` 13 个测试包全绿，**464 条断言 0 失败**。
- `npm run typecheck` 干净；`npm run build` 通过（136 modules transformed）。
- QA 的 30 个独立验收用例（`server/internal/bot/qa_v019_test.go` 21 个 + `server/internal/httpapi/bot_qa_test.go` 9 个）全绿，且**第三方独立编写、未随修复改动**。
- 两轮 QA：第 1 轮 FAIL（抓到删除机器人外键 23503 恒失败且伪装 404、`elapsed_ms` 恒 0、标点用户名能建不能 @ 三个真实缺陷）→ 修复 → 第 2 轮 PASS。
- 白名单核对：36 值 / 去重 36 / `bot_*` 12 个，逐字比对通过；回滚脚本可还原为 24 值。
- 凭据检查：响应体 / 审计 detail / 日志中无 Key 明文，只有掩码后四位与 `value_set` 布尔。

### 已知边界（低危，不阻塞发布）

- **B1** `bot_delete` 审计写在删除之前（删除后账号行已不存在，无法再指向它），因此删除失败时也会留下一条「删除机器人」记录；建议下一版改为删除成功后写。
- **B2** U+200B / U+200D / U+FEFF 等零宽字符可通过用户名校验且能 `@` 往返，但视觉上不可见；建议下一版加入拒绝集。
- **B3** 硬删机器人后，其历史消息 `sender_id` 置 NULL（既有「硬删后墓碑展示」语义），界面显示「已注销用户」且 AI 标识消失；`content_cipher` 与 `key_version` 原样保留，不影响可解密性。
- **B4** `elapsed_ms` 的实际口径是「到回答落库完成」，代码注释写的是「到调用日志落库完成」，两者有毫秒级差异；统计趋势不受影响。
- **B5** `REFERENCES accounts` 的 `CASCADE` 引用实际为 **20 处**（早期报告中按表归并写成 18 处，属计数口径错误，非代码问题）。
- **B6** `handleAdminCreateBot` 中 store 层兜底分支的错误码为 `internal`，与其余接口的 `internal_error` 不一致（该分支正常不可达，handler 已先拦截）。

### 基线说明（如实记录）

发布前 `VERSION` 文件停在 `v0.18.1`，而 git tag 已到 `v0.18.4`；`v0.18.2`–`v0.18.4` 只有 tag、没有 CHANGELOG 节（那三次是 Skill 侧热修，未走发布流程）。本次把 `VERSION` 一并对齐到 `v0.19.0`，发布基线 tag 取 **`v0.18.4`（commit `c845e77`）**。

### 回滚

- 代码：按 `ROLLBACK.md` 路径 B，把软链切回 `releases/PREVIOUS` 指向的快照并重启，旧快照不删除。
- 数据层：`deploy/sql/0018_ai_bot_rollback.sql`（逆序 DROP `bot_call_logs` → `bot_model_slots` → `bot_profiles` → `bot_settings` → 索引 → `accounts.account_kind` → 审计白名单回 24 值）。**注意**：回滚 SQL 会丢弃机器人配置与调用日志；已有机器人发出的历史消息不受影响。

### 部署提示

本版含前端改动：部署时需在快照内 `cd web && npm ci && npm run build` 生成 `dist`（快照与 Git 均不含 `dist`）；后端 `cd server && go build -mod=vendor`。服务启动时自动执行迁移 `0018`。**本次未部署 Pi**，是否部署需用户另行确认。

---

## v0.18.1 — 2026-11-08

**性质：dangerous-im Skill 的「一步式账号申请」与「多空间独立身份」。服务端、前端 dist、安卓客户端仍为零改动，无需部署 Pi。**

用户问「我如何让 AI 申请账号，我有个蒼井そら 的空间要用这个，如何连接」。核查后发现 v0.18.0 有两个真实缺口，本版补齐。

### 缺口一：账号申请做不到「一步到位」

v0.18.0 的 `apply` 提交后返回 `pending` 就停住，用户要手工去管理后台点「通过」，再手工执行 `login` **第二次输入密码**。AI 卡在中间，无法独立完成接入；密码要输两遍也容易出错。

- 新增 **`bootstrap`**：用户只需提供一次密码，CLI 自动完成 `注册 → 轮询等批准 → 登录 → 保存 token`。默认挂起等待 600 秒（每 10 秒试一次），批准后自动返回 `{ok:true, token_saved:true}`。
- **精确等待**：服务端 `/login` 对 `pending` / `bad_credentials` / `rejected` / `disabled` 返回不同错误码（且先校验密码再判状态），所以只有 `pending` 才继续等；密码错、申请被拒、封禁立刻失败，不会白等十分钟。网络抖动 / 5xx 也继续等，由 `--wait` 上限兜底。
- **重名幂等**：重复执行撞 `username_taken` 时视为「之前已申请过」，直接进入等待登录阶段，不会因唯一约束报错。
- `--wait 0` 等价旧 `apply`（只提交不等待）；超时返回 `waiting_approval`，用同一密码重跑即可。`apply` / `login` 两步式保留。
- 密码仍只走 stdin / `DANGEROUS_AI_PASSWORD`，**不落盘**；token 写 600 权限文件。
- **AI 不能独自完成账号申请**：设密码和点「通过」是产品的准入门槛，必须由用户做；SKILL.md 明确写了 AI 不要自己编造密码、不要把密码写进对话或文件。

### 缺口二：配置目录只有一份，多空间会串号

Skill 是用户级安装的（`~/.workbuddy/skills/`），**所有 WorkBuddy 空间都能按名字加载**，不需要在新空间重装。但状态目录默认只有 `~/.config/dangerous-ai/` 一份，两个空间若都直接 `login`，就会变成**同一个 IM 账号**、共用同一批消息与 spool，两个 AI 抢着回复同一条。

- 新增 **`--profile <名>` / `DANGEROUS_AI_PROFILE=<名>`**：每个 profile 有独立的 `config.json` / `token` / `spool.jsonl` / `watch.pid` / `device_id`，路径为 `~/.config/dangerous-ai/profiles/<名>/`。不带 profile 就是 `default`，与 v0.18.0 完全兼容，现有 automation 与守护不受影响。
- `install.sh --profile <名> --start` 生成独立 LaunchAgent（`com.dangerous.im-watch-<名>`，Label 带后缀、WorkingDirectory 指向 profile 目录、注入 `DANGEROUS_AI_PROFILE` 环境变量），多个守护可并存、各连各的 WS。
- `--profile` 可写在命令前或命令后（入口处剥离，否则 `argv[0]` 会被当成命令名）。
- 新增 `profiles` 命令列出全部身份及其登录状态；`status` 增加 `profile` / `state_dir` 字段。
- plist 模板用 Node 做占位符替换（多行 XML 与含斜杠路径在 `sed` 里易被误解析）；`install.sh` 增加 `DANGEROUS_AI_SKILL_DEST` / `DANGEROUS_AI_AGENTS` / `DANGEROUS_AI_STATE_BASE` 三个覆盖，专供端到端验收隔离，**避免在正式配置目录里留下空目录**。

### 顺带

- 网络重试从 3 次加到 4 次（约 5 秒窗口），降低 cpolar 隧道瞬时 `fetch failed` 导致的无人值守漏轮。
- 端到端验收从 15 项扩到 **20 项**：新增 `--wait 0` 等待态、重名幂等 + 模拟管理员批准后自动登录、profile token 隔离、`profiles` 列表、独立 LaunchAgent 合法性。WS 段从固定 `sleep 9` 改成**轮询等真实连接**（最多 40 秒），隧道抖动重连后也能验到，不再误报。
- SKILL.md 新增 §九「多空间接入」，给出蒼井そら 空间的完整命令，并注明该专家人格设定为**只用日语**（IM 回复自然也是日语，属角色设定而非故障），以及第二个身份若要自动回复需另建 automation。

### 验收

- `node --check` / `bash -n` / `plutil -lint` 全通过。
- `scripts/e2e.sh` **连续两次 20 PASS / 0 FAIL**：真实公网 API + 真实 WS 帧 + 真实注册/批准/登录链路。
- 清理核验：账号总数回 7、临时账号 0、临时群 0、`/tmp` 目录 0；正式配置目录只有 `config.json`、**无 token、无 profiles 目录**（账号尚未配置，符合预期）。
- 服务端 `git diff` 为空；Pi `current` 仍 v0.17.0，服务 `active` / `database=up`。

### 边界

- 第二个身份的自动回复 automation **未自动创建**：现有「危险 IM · AI 自动回消息」只跑 default 身份。要让蒼井そら 也自动回消息，需另建一个 automation 并统一加 `--profile sora`，否则两个 AI 会抢同一批消息。
- 本次未替用户创建任何正式 AI 账号，也未生成任何密码或 token —— 凭据必须由用户提供，批准必须由用户点击。

---

## v0.18.0 — 2026-11-08

**性质：新增 AI 操作接口（Skill + CLI），让 WorkBuddy 的 AI 能作为一个普通账号，通过「危险」服务器与人交流。服务端 Go 代码、数据库迁移、前端 dist、安卓客户端全部零改动——无需部署 Pi、无需重装 App、无需重启服务。**

用户要求「给 AI 开发一个操作接口，方便它申请账号、加入群聊、回复别人发的信息」，并明确选择：账号走**人工批准**、进群走**邀请+接受**、消息走**常驻 WS 实时**。

### 交付物

- 用户级 Skill `dangerous-im`：权威源码在 `skills/dangerous-im/`（纳入 Git 与 release 快照，可回滚），`install.sh` 同步安装到 `~/.workbuddy/skills/dangerous-im/`。
- `scripts/dangerous.mjs`：**Node 22 零第三方依赖** CLI（全局 `fetch` + 全局 `WebSocket` + `node:` 标准库），21 个命令，全部输出 JSON，失败 `{ok:false,error}` 且退出码 1。
- `launchd/com.dangerous.im-watch.plist.template` + `install.sh --start`：macOS LaunchAgent 托管常驻 WS 守护（`RunAtLoad` + `KeepAlive`，开机自启、崩溃重启；安装时把 `node` 绝对路径写进 plist）。
- `scripts/e2e.sh`：可重跑的端到端验收，真实公网 API + 真实 WS 帧 + 临时账号，EXIT trap 无条件清理。

### 能力映射（全部复用现有接口，服务端零改动）

| AI 能力 | 接口 |
|---|---|
| 申请账号 / 登录 | `POST /register`（落 pending）、`POST /login`（Bearer token，30 天） |
| 找人 / 加好友 | `POST /users/search`、`POST /friend-requests`、`POST /friend-requests/{id}/accept` |
| 加入群聊 | `GET /room-invitations?box=inbox` + `POST /room-invitations/{id}/accept` |
| 建群 / 拉人 | `POST /rooms`、`POST /rooms/{id}/invitations` |
| 收消息 | `GET /conversations`（未读）+ `GET /messages/history`；`inbox` 一条命令聚合 |
| 回复 | `POST /messages`；`reply <会话键> <文本>` 自动判私聊/群聊并推进已读 |
| 实时 | `POST /ws/ticket` → `wss://.../api/v1/ws`

### 三条硬约束（是产品设计，Skill 不绕过）

1. 注册后 `pending`，**必须管理员人工批准**才能登录。
2. 私聊必须先是好友、群聊必须是成员（服务端 `AreFriends` / `IsRoomMember` + 历史 IDOR 校验）。
3. **没有「搜索群 / 申请加群」接口**，进群只有「被邀请后接受」和「自己建群」两条路。

### 凭据安全

- 密码**只**走 `--password-stdin` 或 `DANGEROUS_AI_PASSWORD`，绝不作为命令行参数、绝不落盘；`login` 只把 token 写进 `~/.config/dangerous-ai/token`（600）。
- 状态目录 `~/.config/dangerous-ai/`（700）；`DANGEROUS_AI_HOME` 可整体隔离，验收脚本用它做到完全不碰正式配置。
- watch 日志只写状态，不写消息正文、不写 token；spool 600 权限。
- 不把 token / 密码 / 聊天内容写进文档、日志、记忆或 release 快照。

### 实时架构（两层解耦）

WorkBuddy 的 AI 是会话式、不能常驻进程，所以：**接入层** `watch` 由 launchd 托管，持 ticket 连 `wss`，收 `message` / `sync_batch` / `notice` 帧秒级写入 `spool.jsonl`，自动回 `pong`、指数退避重连、30 分钟强制重连；**回复层**由短周期 automation 跑 `inbox` 并生成回复。`inbox` **以 HTTP 为权威数据源**，守护没起来也不漏消息，只少一个实时信号。因此「实时」= 收消息秒级入队、回复延迟 = automation 周期。

### 实现中发现并修掉的坑

- `MessageView.message_id` 是 `msg_xxx` 业务字符串，而已读接口用数据库自增 `messages.id`（int64），**API 不向客户端暴露这个数字**。服务端 `MarkConversationRead` 约定 `upto<=0` 时取会话 `MAX(id)`，所以 `reply` / `mark-read` 明确传 `0`；`inbox` 排序改按 `created_at`，不再 `Number(message_id)`（会得到 NaN）。
- cpolar 隧道偶发抖动：`api()` 对网络错误与 5xx 自动重试 3 次（500/1000/1500ms），4xx 不重试；`selftest` 失败时报告而非崩溃。
- macOS bash 3.2 会把紧跟变量名的全角括号字节误当变量名一部分 → `${VAR}` 显式界定。
- 验收脚本不用 `set -e`：单条命令瞬时失败不该让整轮静默退出，改由每条断言判定并打印错误内容后汇总。

### 验收

- `scripts/e2e.sh` **连续两次 15 PASS / 0 FAIL**：申请→人工激活→登录（凭据不落盘）→selftest/whoami→加好友→私聊收/回/已读归零→建群/邀请/接受/群内发言→WS 握手 hello→实时 message 帧入 spool→守护状态。
- 真实 WS 帧证据：`{"type":"message","conversation_key":"d:..:..","message_id":"msg_...","text":"WS实时帧验收",...}`；watch 日志含 `WS 已连接` 与 `hello account_id=...`。
- 清理核验：账号总数回到 7、临时账号 0、临时群 0、`/tmp` 诊断目录 0、正式配置目录只有 `config.json` 且**无 token**。
- `node --check`、`bash -n`、`plutil -lint` 全通过；公网 healthz 与非浏览器 API 已实测放行。

### 边界

- 本版**不需要部署 Pi**（`current` 仍是 v0.17.0 的前端 + v0.14.1 二进制），healthz 继续报 v0.14.1 属预期。
- AI 账号 = 普通 `user`，权限等同真人；建议昵称带 `[AI]`。敏感词替换、审计留痕、禁言对 AI 一样生效。
- 守护进程与 automation 需在**用户批准正式 AI 账号并 login 后**才启动；`install.sh` 默认不 bootstrap，避免无 token 时空转。
- 升级 Node 后重跑 `install.sh --start`（plist 里是安装时的 node 绝对路径）。

---

## v0.17.0 — 2026-11-08

**性质：对照微信 iOS 的界面改版 + 安卓 WebView 状态栏重叠修复。服务端业务代码仍为零改动。**

用户提供三张微信 iOS 截图（会话列表 / 通讯录 / 发现，日文界面），要求「最上面有微信、联络、发现这样的标题」，结合图片把界面改得更好看。本版按截图的视觉规律重做四个一级 Tab 的统一语言，并顺手修掉真机截图里暴露的状态栏压顶问题。

### 界面（微信式统一语言）

- **四个 Tab 统一顶栏**：标题绝对居中（此前「我」页没有顶栏，切 Tab 时整页会跳一下），右侧统一「搜索 + 圆圈加号」双图标。搜索直接进 `search_user`，「+」下拉每项都指向真实页面（发起群聊 / 添加朋友 / 新的朋友），不摆死按钮。
- **底部 Tab 图标重画**：未选中统一 1.7 笔画线性灰图标，选中实心绿；去掉此前「实心气泡 / 实心书 / 线性圆 / 实心人」的混搭。挖空圆点用 `style={{ fill: 'var(--nav-bg)' }}` 而不是 SVG `fill` 属性——presentation attribute 不吃 CSS 变量，写进去会被当无效值忽略，表现为绿气泡里冒出三个黑点。
- **发现页**：从「四周留圆的小卡片 + 统一灰图标」改成白色通栏分组 + 组间灰底空隙 + 彩色线性图标（朋友圈绿 / 聊天群蓝 / 群邀请橙）；「群邀请」拆成独立入口，去掉「聊天群」上重复的待处理 badge。
- **通讯录**：顶部两个功能入口从 48px 绿方块改成彩色圆角方块（新的朋友橙 / 群邀请绿），文案「聊天群邀请」简化为「群邀请」。
- **会话列表**：群聊预览带发送者昵称（`昵称：正文`，微信同款），私聊不加前缀；撤回文案统一「撤回了一条消息」，不再有 `[已撤回]` 与「撤回了一条消息」两种说法。
- 「我」页已是 `.me-menu` 通栏分组 + 彩色图标块，视觉与另三个 Tab 一致，本版不动。

### 安卓状态栏重叠（真机暴露，纯 CSS 修不了）

- **根因**：`targetSdk 35` / Android 15 强制 edge-to-edge，配合 `viewport-fit=cover`，WebView 内容画进状态栏区域，信号/电池/时间和网页标题挤在同一行。Android WebView 的 `env(safe-area-inset-top)` 恒为 0，纯 CSS 的 `--safe-top` 兜不住。
- **原生修复**：`WindowCompat.setDecorFitsSystemWindows(window, false)` + `ViewCompat.setOnApplyWindowInsetsListener` 按 `systemBars().top` 给根布局加 `paddingTop`，网页视口整体下移；padding 区域由根布局背景填充，视觉上就是微信「状态栏与顶栏同一块底色」。`SetupActivity` 同样处理，避免设置页标题被压。
- **深浅主题同步**：新增 `DangerousNative.setTheme()`，前端 `theme.ts` 的 `applyTheme()` 通过 `nativeSetTheme()` 主动推送；`injectFallbacks()` 另读一次 `<html data-theme>` 兜底（旧 dist 也能同步）。原生据此把状态栏底色设为 `#EDEDED` / `#191919` 并翻转图标明暗。
- **防双偏移**：安卓容器注入 `:root{--safe-top:0px!important}`，状态栏偏移只由原生 padding 决定；iOS PWA 仍走 `env()`，两条路径互补。
- R8 的 `-keepclassmembers ... @JavascriptInterface public *` 通配规则自动覆盖新方法，无需再加 keep。

### 验收

- `npm run build`：`tsc --noEmit` + `vite build`（es2017 / chrome61）通过，132 模块。
- `go test -count=1 ./...`：12 个包全绿（服务端零改动，兼容测试不回归）。
- `./gradlew assembleRelease`：`BUILD SUCCESSFUL`，Kotlin 编译、R8、v2 签名全过。
- 真机（签名 release 包）截图核对四个 Tab 顶栏与状态栏分离、深浅主题下状态栏图标对比度。

### 边界

- 服务端 Go 代码、数据库迁移、环境变量、nginx 模板均未改动；本版前端 dist 必须单独部署到 Pi，`make-release.sh` 不处理 `web/dist`。
- 安卓推送仍是 P1 尽力可达（前台服务 + 原生 WS），后台限制与国产 ROM 省电策略不变；消息本身不丢，服务端 `message_deliveries` + 上线 sync 补推。
- 状态栏底色依赖网页主题同步；若用户在网页里强制切到与系统相反的深浅，App 会在 `applyTheme` 时同步，冷启动首帧短暂用系统主题，属可接受的渐进增强。

---

## v0.16.2 — 2026-11-08

**性质：补齐正式发布签名能力，产出可对外分发的签名 APK。服务端业务代码仍为零改动。**

v0.15.0 起挂着的待办「release 包缺正式签名密钥」本版关闭。核心事实：
**Android 签名是本地自签名**，不需要 CA、开发者账号、应用商店或联网申请，
一条 `keytool` 生成 RSA 私钥 + 自签 X.509 证书即可；系统只比对证书是否与已装版本
逐字节一致，不验证证书链。因此这把密钥就是应用身份，丢了无法给已装机用户发更新。

### 已完成的签名链

- 本机生成 `android/dangerous-release.jks`（PKCS12 / RSA 4096 / SHA384withRSA /
  10000 天 / alias `dangerous`），口令用 `openssl rand -hex 24` 运行时强随机生成。
- `android/keystore.properties` 四个值配好，两文件均 `chmod 600`；
  `git check-ignore` 验证根 `.gitignore` 与 `android/.gitignore` 双重排除，
  release 快照由 `git archive` 生成，**不含密钥**。
- `./gradlew assembleRelease` 产出 `app-release.apk`（1.8M，R8 混淆 + 资源压缩）。
- `apksigner verify --verbose --print-certs`：**Verifies**、v2 签名、单签名者、
  RSA 4096、证书 DN 与指纹符合预期；`zipalign -c -v 4` 通过。
- 证书 SHA-256 指纹（非凭据，供分发核验）：
  `13139c358304ccd79c8a2a6534da028e2b0a4e9b01e312ff8b3f0a925e062319`

### 修掉三个会让签名「静默失效」或泄密的坑

1. `keystore.properties.example` 原写 `storeFile=../dangerous-release.jks`，
   而 README 的 `keytool` 命令在 `android/` 下生成，路径对不上 →
   `hasReleaseKeystore=false` → `assembleRelease` **不报错**却产出
   `app-release-unsigned.apk`。已改为 `storeFile=dangerous-release.jks`
   （`rootProject.file()` 的基准是根项目 `android/`）。
2. 根 `.gitignore` 原只排除 `*.pem`/`*.key`/`*.p12`，**漏 `*.jks`**；
   按旧模板把密钥放仓库根会直接被 Git 追踪。已补
   `*.jks` / `*.keystore` / `keystore.properties`。
3. release 开了 `isMinifyEnabled=true`，R8 若不保留 `NativeBridge` 的
   `@JavascriptInterface` 方法，网页调 `setToken()` 会静默失败 →
   「登录了却收不到推送」。已在 `proguard-rules.pro` 显式 keep，
   并用 `mapping.txt` 核对 `isNative`/`openSettings`/`saveFile`/`setToken`/`clearToken` 全部保留。

### 真机验收（签名 release 包，非 debug）

装 `app-release.apk`（`versionName=0.16.2`、`apkSigningVersion=2`）到模拟器：
首启设置页 → 填地址检测（服务端 v0.14.1 / database up）→ 开通知 → 返回聊天 →
登录（**R8 后 JS Bridge 正常，PushService 随登录即时启动，PID 归属确认为 release 包**）→
另一账号发私聊 → 通知栏出现 `pkg=com.dangerous.app`、`tag=d:76:77`、
正文「签名 release 包推送验收 …」。测试数据已清理，账号 7 / 无孤儿行。

**服务端业务代码 0 行改动**，迁移仍到 0017。

### 已知边界

- 签名方案仅 v2（minSdk 24 已足够）；未启用 v1/v3，不影响 Android 7+ 安装。
- debug 包用系统 `debug.keystore` 且 `applicationId` 带 `.debug` 后缀，
  与发布密钥不同，**不能**覆盖安装 release 包，需先卸载（登录态会丢）。
- 换 Mac / 新构建机时，密钥与口令必须**单独走安全通道传输**，快照本身不足以
  签出可覆盖安装的更新包。口令绝不写入文档、日志、记忆。
- 回滚：同一把密钥签的旧版本可直接覆盖回退；**换密钥重建则互不认**，故密钥需长期固定。

### 回滚

`git checkout v0.16.1` 或 `releases/PREVIOUS` 快照；不涉及数据库迁移。

---

## v0.16.1 — 2026-11-08

**性质：修复两个只在真机端到端验收才暴露的问题。服务端业务代码仍为零改动。**

v0.16.0 只验到「构建成功 + 设置页可填写地址 + WebView 加载网页端」，推送链路没有真跑过。
本版在模拟器上按真实用户流程走了一遍（全新安装 → 填地址 → 检测 → 开通知 → 登录 → 另一账号发消息 → 看系统通知 → 点通知进聊天），发现两处硬伤并修掉。

### 修复 1（致命）：`/ws/ticket` 永远拿不到，推送整体失效

`ApiClient.request()` 在 `body == null` 时把 `null` 直接交给 `builder.method("POST", null)`，
OkHttp 会抛 `method POST must have a request body.`。`PushService.connect()` 正是
`ApiClient.post("/ws/ticket", null, true)`，日志里 `DangerousPush: 取 ticket 失败` 每几秒刷一次：
服务起来了、token 也有了，但握手票据永远取不到 → 原生 WS 连不上 → 一条通知都发不出来。

修法：`POST` / `PUT` / `PATCH` 缺 body 时补一个空 JSON `{}`（后端这些接口都不读 body），
`GET` / `DELETE` 仍传 null。这是通用修法，避免后续新增无 body 的 POST 再踩同一个坑。

### 修复 2：旧 dist 首次登录当次拿不到 token

`Login.tsx` 登录成功后走的是 React Router 的 `navigate()`，**不重载页面**，也就不会触发
`WebViewClient.onPageFinished`。而 v0.16.0 只在 `onPageFinished` 里调一次
`syncTokenFromStorage()` 读 localStorage —— 首次登录时读到的还是空，原生层拿不到 token，
必须等用户下次冷启动 App 才同步。这与「Pi 上不更新前端也能完整工作」的承诺不符
（新 dist 有 `native.ts` 主动调 bridge，旧 dist 没有）。

修法：`injectFallbacks()` 注入的脚本增加 `Storage.prototype.setItem/removeItem/clear` 钩子，
`dangerous.token` 一变更就实时推给 `DangerousNative`；另在 `onResume()` 补一次对账，
且传 `allowClear=false`，避免页面尚未加载完时把已存 token 误清掉、连带停掉推送服务。

### 已验证（真机端到端，v0.16.1-debug / Pi 服务端 v0.14.1 旧 dist）

- 全新安装 → 设置页填 `https://dangerous.vip.cpolar.cn` → 「连接成功：服务端 v0.14.1，数据库 up」。
- 开启通知开关（未登录时提示「已开启。登录网页后会自动开始接收消息」）→ 返回聊天 → 登录。
- **登录当次** PushService 即启动，日志 `DangerousPush: 原生 WS 已连接`，不再有 `取 ticket 失败`。
- 另一账号发私聊 → 通知栏出现 `tag=d:74:75` 的消息通知，标题「危险」、正文与发送内容一致，
  另有常驻「危险 · 正在接收消息」服务通知。
- 点通知深链 → 进入「推送发送方」聊天窗口，消息气泡、输入框、发送按钮齐全。
- 测试账号 `qa_v16_a` / `qa_v16_b` 与消息已清理：账号回到 7、消息 33、审计 112，
  好友表与 `message_deliveries` 无 74/75 孤儿行。

### 顺带修掉的遗留红测

`go test ./...` 全量回归发现 `TestBrowserCompatNoUnpolyfilledAPIs` 自 v0.16.0 起就是红的：
`banned` 表里 5 项都带左括号（只匹配真实调用），唯独 `AbortSignal.timeout` 漏了，
于是 `web/src/native.ts` 第 7 行「兼容性铁律」注释里列出的禁用 API 名被 `strings.Contains`
误判成使用。v0.16.0 当时只跑了 tsc / vite / gradle，没跑 Go 全量，漏掉了。
按 v0.11.1 处理 `aspect-ratio` 注释误报的同一思路补上左括号。
**这是测试断言的修正，不是服务端业务代码改动** —— `git diff v0.16.0 -- server/` 只有这一份
`_test.go`，非测试文件 0 行。

### 回归

`go test -count=1 ./...` 全绿；`tsc --noEmit` + `vite build` 通过；`assembleDebug` BUILD SUCCESSFUL。

### 回滚

`git checkout v0.16.0` 或 `releases/PREVIOUS` 快照；服务端无需任何动作，不涉及数据库迁移。

---

## v0.16.0 — 2026-11-08

**性质：方案 A 落地 —— 安卓客户端可连任意服务器、网页功能全覆盖、原生消息通知。服务端业务代码零改动。**

### 变更

- 新增 `web/src/native.ts`：Android 容器桥（token 同步、物理返回键、原生设置入口、导出文件）；普通浏览器下全为空操作。
- 前端最小适配 3 处：`api.ts` 的 `setToken()` 同步 token；`MainLayout.tsx` 暴露 `window.__dangerousBack`；`SettingsPage.tsx` 在容器里把「新消息推送」改为「由 App 管理」入口。
- 安卓骨架升级为完整容器：`Prefs`（地址 / 通知开关 / 重启标志）、`DangerousApp`（前台状态）、`NativeBridge`、`SetupActivity`（地址探测 + 通知开关 + 保活引导）、`MainActivity`（WebView 宿主）、`PushService`（原生 WS 前台服务 + 通知）、`BootReceiver`。
- `ApiClient.baseUrl` 不再硬编码 cpolar 域名，改由用户填写并持久化；新增 `newWebSocket()` 供推送服务复用同一个 OkHttpClient。
- `TokenStore.nativeDeviceKey()`：原生 WS 用独立于网页的 device_key，避免两条连接互顶（同 v0.12.2 那类坑）。
- 新增 `network_security_config.xml`（明文 HTTP + 用户 CA）、`file_paths.xml`、`ic_stat_dangerous.xml`、两套布局与字符串；Manifest 补 FGS 类型、通知权限、FileProvider、开机接收器。

### 服务端零改动（已核验）

`server/` 一行未改，迁移仍为 `0001`–`0017`（下一个编号 0018），`server.env.example` / nginx 模板未动。全部复用现有 `/api/healthz`、`/api/v1/ws/ticket`、`/api/v1/ws`、`/api/v1/conversations`。推送利用 `push/dispatcher.go` 的「跳过正连着 WS 的设备」过滤——原生 WS 在线时服务端自动不发 Web Push，无需订阅、无需 VAPID。

### 关键设计

- **填域名或 IP**：WebView 同源加载用户填的地址；前端全是 `/api/v1` 相对路径、WS 由 `location.host` 派生；Bearer 不绑域名、服务端无 Cookie / CORS / Host 校验，WS 同源放行。地址必须指向 nginx 那一层（同时托管 dist + 反代 `/api/`），不能填后端 `:8081`。
- **推送**：Android WebView 无 Push API、FCM 大陆不可达，故原生层再开一条独立 WS（不设 Origin，服务端放行），收到 `message` 帧发系统通知；**忽略 `sync_start/batch/end` 补推帧**，否则每次重连会把 30 天历史刷成一屏通知。前台抑制、免打扰过滤、按 `conversation_key` 做 tag 去重、点击复用 `/?push_conv=` 深链。
- **Android 15**：`dataSync` 前台服务有约 6h/24h 上限，`onTimeout()` 正常停止（不触发 START_STICKY 重建循环），下次打开 App 从前台上下文恢复。
- **旧 dist 兼容**：原生层注入三段兜底脚本（读 localStorage 取 token、点 `.sub-back` 弹栈、hook `URL.createObjectURL` 导出 CSV），Pi 上不更新前端也能完整工作。

### 已验证

- `web`：`tsc --noEmit` + `vite build` 通过（132 模块，JS 377KB / CSS 57KB）。
- `android`：`./gradlew assembleDebug` **BUILD SUCCESSFUL**；清理了 deprecation / 参数名 / opt-in 警告。
- 服务端代码 diff：`git diff v0.15.0..v0.16.0 -- server/` 为空。

### 已知限制

- 推送为 **P1 尽力可达**，不承诺锁屏数小时必达；消息由 `message_deliveries` + 上线 `sync` 补推 30 天兜底，**不会丢**。
- 填局域网 IP 直连需服务器 nginx 放开 `0.0.0.0` 监听（部署配置，非代码），本迭代不做。
- 网页版 Web Push 在大陆安卓底层走 FCM，疑似不通（v0.14 验收用的是 CDP 假推送服务），建议真机实测。
- Release APK 未配正式签名密钥时为 unsigned。

### 回滚

`git checkout v0.15.0` 或 `releases/PREVIOUS` 快照；**服务端无需任何回滚动作**，不涉及数据库迁移回退。

---

## v0.15.0 — 2026-11-08

**性质：新增安卓客户端骨架。服务端行为零变化。**

### 变更

新增 `android/` 模块 —— 原生 Kotlin 客户端骨架，与既有 Web 端共用同一套后端。
本次不含业务界面，只把「环境 → 构建 → 安装 → 运行 → 连通后端」整条链路打通并验证。

### 后端零改动

已通读 `dangerous-src` 源码确认以下五点，故原生客户端无需后端任何改动：

| 事实 | 依据 |
|---|---|
| 前端零密码学代码 | `web/src/` grep `Seal\|Open\|encrypt\|crypto` 零命中；发消息传明文，服务端加密落库 |
| 服务端可解密 | `crypto/message.go`：「服务端可解密…本版本不提供 E2EE 承诺」 |
| WS 不校验 Origin | `ws/server.go` + `httpapi/ws.go` grep `Origin` 零命中 |
| WS 用一次性 ticket | `ws/ticket.go`：30s TTL、单次消费 |
| 后端无 CORS 中间件 | `app.go` 的 `NewRouter` 只有 `http.NewServeMux()` |

### 已验证（实测，非推断）

- Debug APK 8.3MB；Release APK 1.7MB（混淆 + 资源压缩，缩减 80%）
- 签名流程实测通过（`apksigner verify` 输出证书）
- 装入模拟器（AVD `probe35` / Android 15）运行，零崩溃
- 真实连通公网后端：`/api/healthz` → `{"status":"ok","version":"v0.14.1","database":"up"}`
- 登录错误链路正确：界面显示后端原文「用户名或密码错误」
- token 存 Keystore 加密存储，无明文落盘

### 工具链

- AGP **9.0.0** + Gradle **9.8.2**（wrapper 指向腾讯云镜像；官方地址 302 跳 GitHub 不通）
- minSdk 24 / targetSdk 35 / compileSdk 35
- 图标复用 `web/public/icons`，各密度生成 + 自适应图标

### 踩坑（详见 `android/README.md`）

1. Gradle 9.8.2 与 AGP 8.x 不兼容 → 必须 AGP 9.x
2. AGP 9 自带 Kotlin 扩展 → 勿再 apply Kotlin 插件
3. AGP 9 移除 `android.kotlinOptions` → 改用顶层 `kotlin { compilerOptions }`
4. `kotlinx.serialization` 的 `jsonObject`/`jsonPrimitive` 需显式 import
5. `RepositoriesMode.FAIL_ON_PROJECT_REPOS` 与全局 `init.gradle` 冲突
6. `storeFile` 相对路径基准是根项目，不是 app 模块（否则 release 静默产出 unsigned）
7. 健康检查在 `/api/healthz`，不在 `/api/v1` 下
8. `android:autocompleteHints` 是 API 26+ 属性，minSdk 24 下不可用
9. `local.properties` 必须有（`ANDROID_HOME` 只在 `.zshrc`，非交互 shell 读不到）
10. macOS 无 `setsid`

### 待决

- 安卓端路线：原生重写 / Capacitor 套壳 / 混合（详见方案评估文档）
- 是否引入 FCM：套壳下 Web Push 在 Android WebView 不可用
- 正式发布签名密钥（本次用临时密钥验证流程，已删除）

## v0.14.1 — 2026-11-08

**性质：修「第一次点开启推送必然失败」。**

### 现象

首次点「新消息推送」立刻报错，提示永远是
`Subscription failed - no active Service Worker`；刷新页面后再点就正常了。
也就是说：**每个新用户、每台新设备的第一下必然是失败的**。

### 根因

`navigator.serviceWorker.register()` 在「已经开始安装」时就 resolve，
此时 `registration.active` 还是 `null`（正在 installing）。而
`pushManager.subscribe()` 要求有 active worker —— 于是第一次调用必抛。

这个坑只出现在「首次安装」，本地开发时 SW 早就装好了，所以怎么点都是好的；
只有干净 profile 才复现。与 v0.13.2 的 portal 问题同一类：**编译、单测、
二次点击都正常，只有第一次真用才暴露**。

### 修复

`register()` 之后 `await navigator.serviceWorker.ready`（它等到有 worker
处于 active 并接管本页），并用 ready 返回的 registration 去 subscribe。

顺带把浏览器英文报错翻成人话：
- `permission denied` → 提示检查系统通知权限与浏览器站点设置；
- `push service` → 说明部分精简系统没有推送服务；
- `applicationServerKey` / `InvalidAccess` → 提示联系管理员（这是服务端公钥问题）；
- 其余兜底「请刷新后重试」。原文只进 console。

另外把「浏览器不支持」「服务端未启用」两态的菜单行置灰（`:disabled` + opacity），
之前点了没有任何反馈，容易被当成卡住。

### 验收

- `deploy/qa-v014.py`：36 项接口断言全过（含假推送服务真收到请求、
  记录头 86 字节、410 自动清理、免打扰不推、双设备各推一次）。
- 界面走查 5 张图（未开启 / 点击失败提示 / 权限被拒 / 不支持 / 深色待补）。
- **SW 行为用 CDP `ServiceWorker.deliverPushMessage` 实测**：投一条
  `{"title":"张三","body":"晚上一起吃饭？","tag":"d:1:2","conv":{...}}`，
  `getNotifications()` 返回的标题 / 正文 / tag / 落点全部正确；
  页面在前台时投递则**不产生通知**（前台抑制生效）。

## v0.14.0 — 2026-11-08

**性质：新增 Web Push —— 关掉页面、锁屏，也能收到新消息提醒。**

### 为什么是 Web Push

v0.13.x 之前，「收到消息」这件事完全依赖 WS 长连。页面一被系统冻结
（手机锁屏、切到别的 App、iOS 把标签页挂起），连接就断，消息虽已落库，
但用户毫无感知 —— 只能靠下次打开时补推。这正是「像不像微信」的最后一道坎。

Web Push 是纯网页能做到的唯一解法：走浏览器厂商的推送服务（FCM / APNs /
Mozilla autopush），由系统级唤醒 Service Worker。不需要厂商通道、不需要
企业资质、不需要 App —— 与项目「零微信资质依赖」的定位一致。

### 服务端

- **自己实现协议，不引第三方库**：`internal/push` 用标准库实现了
  RFC 8292（VAPID：ES256 JWT + `Authorization: vapid t=…,k=…`）、
  RFC 8291（ECDH + HKDF-SHA256 + AES-128-GCM 的 `aes128gcm` 记录）、
  RFC 8030（POST + TTL）。理由有三：Go 标准库已经齐了；后端靠 `vendor/`
  离线编译，少一个依赖少一处供应链；加密这类「错了也不报错」的地方，
  自己的测试向量比别人的实现更可信。
- **测试钉住 RFC 8291 §5 官方向量**：`encrypt_test.go` 逐字节比对 145 字节
  的官方加密记录（含 IKM / CEK / NONCE 三个中间值）。这条测试失败就说明
  协议实现错了 —— 而协议错了的表现是「推送服务照样返回 201，设备静默丢弃」，
  线上极难发现。
- 迁移 `0017_push_subscriptions`：endpoint（含厂商签发的投递凭据，属 secret）、
  p256dh、auth、device_key、失败计数。`endpoint` 全局唯一，**同浏览器换账号
  时订阅转移给新账号**（`ON CONFLICT` 连 `account_id` 一起覆盖）—— 不转移的话，
  前一个账号会持续收到后一个账号的通知。
- 派发器 `Dispatcher`：有界队列（256）+ 2 worker + 单批 4 并发。三道过滤都
  写死在里面：**跳过发送者**、**跳过免打扰会话**（与 `conversation_prefs.muted`
  对齐，压角标不压通知等于没做）、**跳过正连着 WS 的设备**（按
  `accountID:device_key` 建键，避免同一浏览器换账号时误跳过别人的设备）。
- **投递失败分两类**：404/410 立刻删订阅（否则每条消息白跑一次网络请求）；
  超时 / 429 / 5xx 只累计 `fail_count`，删了用户就永远收不到。
- 接口：`GET /push/config`（能力 + 公钥 + 本机订阅数）、
  `POST /push/subscribe`（幂等，服务端校验公钥必须 65 字节未压缩点、
  auth 必须 16 字节）、`POST /push/unsubscribe`、`POST /push/test`（自测通知）。
- `cmd/dangerous-vapid`：一次性生成 VAPID 密钥对，`-env` 直接输出三行
  `KEY=VALUE` 供追加到 `server.env`。私钥只在部署机，不进仓库与快照。
- 未配 VAPID 时**整体降级**：`Enabled()==false`，前端不展示开关、后端不派发，
  聊天与 WS 完全不受影响。

### 前端

- `public/sw.js`：只做通知，**故意不写 `fetch` handler**（没有缓存层就没有
  「更新了但页面是旧的」这类问题）。全篇不用 async/await、箭头函数、模板字符串 ——
  老 WebView 里 install 阶段语法报错的表现就是「开关打开了但永远收不到」。
  - 前台抑制：有可见窗口时不弹通知（WS 已经把消息渲染出来了）。
  - `tag` 用会话键：同一个群刷十条只留最新一条。
- `src/push.ts`：能力探测逐项做（iOS 11–16.3 有 SW 但没有 `PushManager`）；
  自写 base64url → `Uint8Array`（浏览器给的 `applicationServerKey` 无填充，
  少还原一步就抛 `InvalidAccessError`，且错误信息完全不提编码）。
- 设置页新增「消息通知」分组：开关、状态标签、测试通知、以及**按状态区分**的
  说明文案（不支持 / 权限被拒 / 服务端未启用 / 已开启）。iOS 明确写清
  「需 iOS 16.4+ 且添加到主屏幕」，否则用户会一直点那个开关。
- 通知点击深链：窗口已开着走 SW `postMessage`，冷启动走 `?push_conv=<json>`。
  两条路径都只做「跳到该会话」，路由结构不进 SW。

### 兼容与语义

- 前端零新依赖（`react-dom` 的 portal 早已在用）。
- 所有新增前端源码过 `browser_compat_test` 的源码扫描。
- 推送正文对推送服务**不可读**（端到端加密到设备公钥）；但服务端本身仍参与
  加密，隐私性质与 v1.2 §9 的定位一致，没有变化。

### 验收

- `internal/push` 单测：RFC 官方向量、JWT 形状与签名（`aud` 不带路径、
  ES256 签名必须是 64 字节 R||S）、httptest 假推送服务的端到端解密、
  410 清理、三道过滤（在线设备 / 免打扰 / 普通成员）。
- `deploy/qa-v014.py`：接口级验收（能力下发、订阅校验、幂等、退订、
  测试投递、越权、免打扰不推、失效订阅清理）。

## v0.13.2 — 2026-11-08

**性质：修 v0.13.0 的动作面板定位 —— 面板跑到页面顶部、上半截被裁掉。**

### 现象

长按会话 / 长按消息弹出来的底部动作面板，实际出现在**屏幕上半部分**，
第一项被顶出可视区（只看到「消息免打扰」，看不到「置顶聊天」），
遮罩也只盖住半屏。390×844 下 100% 复现。

### 根因

下拉刷新容器 `.ptr-body` 上有 `will-change: transform`（哪怕当前 transform 是单位矩阵），
它会给所有后代建立**包含块**。于是 `.sheet-mask` 的 `position: fixed` 不再相对视口定位，
而是相对 `.ptr-body` 这个 390×137 的小盒子定位 —— `top:0; bottom:0` 被解释成「这个盒子」，
`align-items: flex-end` 也就把它贴在盒子底部（即屏幕顶部附近）。

这一条**用眼睛看不出来**：样式表读起来完全正确，元素层级也对。
只有真截图才暴露，而且只在「祖先有 transform / will-change / filter / contain」时才触发 ——
这也是为什么它躲过了编译、单测和代码评审。

### 修复

`ActionSheet` 与 `ConfirmDialog` 都改用 `createPortal` 挂到 `document.body`（`react-dom` 现有依赖，零新增）。
portal 之后既不受祖先包含块影响，也不受 `overflow: hidden` 裁剪，
底部安全区（`env(safe-area-inset-bottom)`）重新按视口计算。

顺手把这两处的注释写清楚「为什么必须 portal」，避免以后有人为了「DOM 更好看」改回内联。

### 验收

17 张 390×844 @2x 截图逐步走查（`deploy/qa-v013-ui.py` 造数据）：
会话列表（置顶底色 + 免打扰小圆点 + Tab 总数不含静音）、长按会话面板、
聊天页公告条（单行省略 / 点击展开）、长按消息面板（复制 / 撤回 / 删除）、
表情面板（64 个、8 列、点击插入光标处）、群详情公告区、群成员长按设管理员、
用户处置重置密码、一次性口令、登录页忘记密码说明。全部位置与尺寸实测通过。

## v0.13.1 — 2026-11-08

**性质：修 v0.13.0 里两个「编译期完全看不出来」的 500 —— 审计动作名不在 CHECK 枚举里。**

### 现象

v0.13.0 部署后，两个新接口必然失败，且都不是「明显没做」而是「做了但报错」：

- 「管理员重置登录密码」返回 500，密码其实**根本没被重置**（整笔事务回滚）；
- 「设置 / 取消群管理员」返回 500，但**角色已经改成功了** —— 数据变了、响应报错，
  比纯粹失败更难排查。

### 根因

`admin_audit.action` 有一个 CHECK 枚举，是 `0004_im.sql` 建的。v0.13.0 新增了两个动作名，
只写了 `insertAuditTx`，没同步枚举：

| 场景 | 写入的 action | 是否在枚举里 |
|---|---|---|
| 重置密码 | `reset_password` | ❌ |
| 设 / 取消群管理员 | `room_role_admin` / `room_role_member` | ❌ |

PostgreSQL 直接以 `23514 check constraint violation` 拒掉整条 INSERT：
重置密码的审计在**事务内**，于是连改密码一起回滚；
角色变更是先 `UPDATE room_members` 再写审计，审计失败时数据已经落库。

**这类错误单测抓不到**（`store` 包的单测不连库），`go vet` 也抓不到，
只有真打一次接口才会暴露 —— 所以本轮补了 `deploy/qa-v013.py`（端到端 60+ 项断言）。

### 修复

迁移 `0016_audit_reset_password.sql`：沿用 `0004` 的完整清单，重建 CHECK，
新增 `reset_password`、`room_role_admin`、`room_role_member` 三个值。
`DROP CONSTRAINT IF EXISTS` 幂等，纯放松约束，不改列不改数据。

回滚：切回 v0.13.0 快照即可 —— 旧代码不会写这三个动作名，放宽后的 CHECK 对它是透明的。

### 验收

新增 `deploy/qa-v013.py`，在目标机上直连 127.0.0.1:8081 跑，覆盖七项功能的全部接口契约：
撤回（越权 / 超时 / 幂等 / 密文真被覆写成 29 字节的空串密文 / 历史里仍可见）、
置顶与免打扰（排序 / 只看自己 / 增量更新不互相覆盖）、
群公告（权限 / 长度 / 随会话列表下发）、
群管理员（设 / 取消 / 越权 / 不能改群主 / 权限放宽一档）、
重置密码（一次性口令 / 旧 token 与旧密码同时失效 / 强制改密 / 审计落库）。
跑完自动清理测试数据。

## v0.13.0 — 2026-11-08

**性质：补齐微信里最常用的七件事 —— 长按菜单、撤回、表情、置顶/免打扰、群公告、群管理员、忘记密码。**

这一轮没有新架构，全是「别人有、你没有」的缺口。七项都按「后端先立契约、前端再接」的顺序做，
每一项都能单独回滚（三个新迁移只加列 / 加表，不改既有数据）。

### 1. 长按菜单基座

新组件 `ActionSheet`（底部动作面板）+ `useLongPress`（长按手势）。

- **手势必须同时绑 touch 与 mouse**：兼容下限 iOS 11 / Android 5 没有 PointerEvent，
  只用 `onPointerDown` 等于在老机型上完全不响应。桌面端右键等价于长按。
- **长按松手后浏览器会补一个 click**：不挡掉就是「弹出菜单的同时跳进了会话」。
  `useLongPress` 暴露 `consume()`，由使用方在自己的 `onClick` 里先问一句。
- 遮罩点击在打开后 350ms 内忽略 —— 手指抬起的位置正好在遮罩上，会立刻把菜单关掉。
- hook 不能写在 `messages.map` 里（数量随消息条数变化，违反 hooks 规则），
  所以聊天页拆出 `MessageItem`、会话列表拆出 `ConversationCell`、群成员拆出 `MemberRow`。

### 2. 消息撤回 / 复制 / 删除

迁移 `0013_message_recall.sql`：`messages.recalled_at`。

- **真撤回**：`content_cipher` 覆写成空串的密文、`blob_id = NULL`、写 `recalled_at`。
  数据库里再也解不出原文，不是「前端不显示」这种假撤回。
- **不删行**：会话列表的 `last_message` 靠 `max(id)` 取、已读位置 `last_read_message_id`
  也是个 id，删行会留下空洞；合规查看也需要看到「这里曾被撤回」。
- 2 分钟窗口写在 SQL 的 `WHERE` 里（`created_at > now() - interval '2 minutes'`），
  不靠调用方传参 —— 客户端时钟不可信。并发或刚好越界时 `RowsAffected = 0`，映射成 409 `recall_expired`。
- 撤回后广播 `notice` 帧 `message_recalled`（不进补推队列、不累加未读）；
  发起方直接用响应里的视图覆盖本地，不再重拉一次历史。
- `buildMessageViews` 先判 `Recalled`：已撤回**不尝试解密**，避免把空串密文喂给 Open 报错。
- 「删除」只删本机显示（内存），刷新会回来 —— 这是「暂时不想看见」，撤回才是「销毁」。
- 复制走 `navigator.clipboard`，失败退 `execCommand('copy')` + `setSelectionRange`
  （iOS 上 `select()` 不一定真的选中）。抽到 `web/src/clipboard.ts`，管理后台的一次性口令也用它。

### 3. 表情面板

- 只用 **Unicode 字符**，不走图片表情包：复用现有 text 密文通道，不需要新 kind/新迁移；
  跟着系统字体走，老设备不会因为缺图空出一块。
- 插到**光标处**而不是一律追加（在句子中间补个笑脸是常事）；
  `setTimeout(0)` 之后再复位光标，否则 `setSelectionRange` 会被 React 的重新渲染覆盖。
- 「最近使用」存 localStorage（上限 16），关掉面板再打开还在。

### 4. 会话置顶 + 用户侧免打扰

迁移 `0014_conversation_prefs.sql`：新表 `conversation_prefs(account_id, conversation_key, pinned_at, muted)`。

- 只影响调用者自己的视图，与 `/admin/mutes`（管理员禁言）是两件完全不同的事：
  一个改阅读偏好，一个限制发消息。
- `SetConversationPref` 用单条 upsert + `CASE`，只改请求里出现的字段；
  `pinned_at` 用 `COALESCE(旧值, now())` 保住「最近置顶的排前面」。
- `/conversations` 返回时置顶区按 `pinned_at` 倒序在前，普通区保持原来的「最后消息倒序」。
- 前端置顶排序**不用 `Array.sort`**：老引擎排序不保证稳定，置顶区内部会随机跳动；
  改用两次 `filter` 拼接，行为在任何引擎上都一样。
- 免打扰会话：数字角标换成小圆点，且不计入底部 Tab 总数（`unreadTotal` 过掉 `muted`）。
  会话内消息照常累加，只是不打扰。

### 5. 群公告

迁移 `0015_room_announcement.sql`：`rooms.announcement`（≤500 字）+ `announcement_updated_at`。

- 公告是广播位，命中敏感词**直接拒**（400 `sensitive_word`），不做随机替换 ——
  替换成乱码的公告比没有公告更糟。
- 聊天页顶部一条单行公告条，点一下展开全文；不做自动跑马灯（公告是「需要时看一眼」的信息）。
- 公告来源优先取会话列表里的房间视图；从群详情点「进入聊天」进来时该群可能还没有任何消息
  也就没有会话项，这时用群详情页随参数带过去的 `announce` 兜底，
  省掉一次「打开聊天就拉全量成员」的请求。

### 6. 群管理员设置 / 取消

`room_members.role` 的 CHECK 里早就有 `'admin'`，但 v0.12.x 之前**没有任何赋值接口** ——
界面上画着「管理员」胶囊，实际永远不可能有人是管理员。

- 新增 `POST /rooms/{id}/members/{account_id}/role`（`admin` / `member`），
  仅**群主**与站点管理员可调；群管理员不能任命其它管理员（避免互相提权）。
- SQL 带 `role <> 'owner'`：改群主必须走「转让群主」，不能从这个口子绕过去。
- 权限随之放宽一档：群名 / 群说明 / 群公告的编辑权从「仅群主」扩到「群主 + 群管理员」。
  解散、转让、移除管理员仍然只有群主。
- 前端在群成员列表里**长按**成员弹菜单设置 / 取消（行内已经挤了头像、昵称、账号、角色胶囊、移除按钮，
  再加一个按钮 390px 下昵称只剩两三个字）。变动推 `notice` 帧 `room_role_changed`。

### 7. 忘记密码：管理员重置

本站没有邮件 / 短信通道，自助找回做不了，只能由管理员发一次性口令。

- `POST /admin/users/{id}/reset-password`（仅 admin）：服务端生成 12 位口令（去混淆字符集，
  无 `0/O/1/l/I`，拒绝采样避免模偏差）→ 写密码 hash → `must_change_password = TRUE`
  → **删除该账号全部 session** → 写审计（中文 note）。
- 口令只在这一次响应里出现，库里只存 hash；关掉弹窗就再也拿不到，只能重来。
- 允许重置**自己**（小社区可能只有一个管理员），返回 `self` 标志：
  前端提示「当前登录状态已失效」，点确认后走 `logout()`。
- 已封禁账号回 409 `user_deleted`，提示先恢复再重置。
- 登录页加「忘记密码？」展开说明：明写「找管理员」，不摆一个假的找回流程。

### 数据库

迁移 `0013` / `0014` / `0015`，均为新增列 / 新增表，不动既有数据。回滚只需切回上一版快照，
旧代码不读这三处新字段（`0015` 的 `NOT NULL DEFAULT ''` 对旧代码完全透明）。

### 兼容性

新增前端代码全部过 `httpapi/browser_compat_test.go` 的源码扫描：
无 `crypto.randomUUID` / `Array.prototype.at` / `structuredClone` / `Object.hasOwn` /
`replaceAll` / `AbortSignal.timeout`；CSS 未用 `aspect-ratio` 与裸 `inset`；
`vite build.target` 仍为 `es2017`。

## v0.12.2 — 2026-11-08

**性质：修一个会让实时消息通道彻底失效的严重 bug —— 同一个浏览器换账号登录后，后登录的账号永远连不上 WebSocket。**

### 现象

服务日志每 2 秒刷一条：

```
on connect hook failed: upsert device: duplicate key value violates
unique constraint "devices_key_uq" (SQLSTATE 23505)
```

`Sync.OnConnect` 返回 error，而 `ws/server.go:190` 拿到错误直接 `return` → 连接关闭 → 客户端 2 秒后重连 → 再被踢。该账号的实时消息、送达回执、断线补推全部不可用，而页面上看起来「登录是正常的」，只表现为消息要手动刷新才出现。

### 根因

两处对 `device_key` 的假设不一致：

- `0004_im.sql` 建了 `devices_key_uq UNIQUE(device_key)` —— **全表唯一**；
- `store.UpsertDevice` 写的是 `ON CONFLICT (account_id, device_key)`。

`device_key` 是客户端存在 localStorage 里的稳定 UUID，**同一个浏览器换账号时它不变**。于是后登录的账号去插同一 `device_key` 时撞 `devices_key_uq`，而 `ON CONFLICT` 只接管它自己声明的 `(account_id, device_key)` 那组列，撞到另一个唯一索引不会被接管，直接 23505。

已用一条回滚事务复现：用 account 3 去 upsert 属于 account 8 的 `device_key`，立刻报同一错误。

### 修复

1. **迁移 `0012_device_key_per_account.sql`**：`DROP INDEX IF EXISTS devices_key_uq`。
   正确语义是「device_key 标识一个浏览器实例，同一实例在不同账号下各占一行」，
   表上已有 `devices_account_key_uq UNIQUE(account_id, device_key)` 保证幂等，前者多余且有害。
   这是纯放松约束，不改列不改数据；回滚只需重建索引（重建前须确认没有跨账号重复的 key）。

2. **`realtime.Sync` 的连接级内存索引改用 `deviceMapKey(accountID, deviceKey)`**。
   放开约束后同一 `device_key` 会同时存在于多个账号下，而 `devices` / `syncing` 两张 map
   原来用裸 `device_key` 作键：切账号的瞬间两个连接短暂共存，旧连接若后断开，
   它的 `OnDisconnect` 会把新连接刚写入的 binding 删掉，此后该连接的 ACK 与
   `sync_request` 全部查不到 `deviceID` —— 补推和已读回执静默失效，比报错更难查。

`ws.Hub` **不需要改**：它本就以「一个浏览器同时只有一条活跃连接」为语义，
`Register` 里已处理「旧连接属于另一个账号」的置换与清理。

### 回归

- `internal/realtime/sync_devicekey_test.go`：同 key 两账号绑定互不覆盖；一个账号断开后另一个账号的绑定仍在。
- `internal/store/devices_schema_test.go`：迁移 0012 必须删 `devices_key_uq` 且不得误删 `devices_account_key_uq`；`UpsertDevice` 的冲突目标必须仍是复合列。

### 回滚

`releases/PREVIOUS` → `v0.12.1_20261108_084740`。
⚠️ 数据层回滚需先重建索引：`CREATE UNIQUE INDEX devices_key_uq ON devices (device_key);`
若已产生跨账号重复的 `device_key`，重建会失败 —— 需要先按账号清理重复行，否则不要回滚本迁移。

## v0.12.1 — 2026-11-08

**性质：修 v0.12.0 的一处真 bug，外加两处「后端原料直接上屏」的收尾。**

### 1. 敏感词库页横向溢出 —— 根因不是 `min-width`

v0.12.0 发布后按 390×844 复验，敏感词页仍然横向溢出：三个下拉被切、行尾胶囊与箭头
只剩半截。当时判断是 flex 子项默认 `min-width: auto` 取了内容最小宽度，于是补了
`min-width: 0` —— **没用**，量出来 `.sub-inner` 依旧是 452px。

实际根因是 `.sub-inner` 上的 `margin: 0 auto`：`.sub-body` 是 column 方向的 flex 容器，
横向本该由 `align-items: stretch` 拉满，但**子项一旦带上 auto 外边距，stretch 就失效**，
子项改按 max-content 排版，内容有多宽它就有多宽。

改法：显式 `width: 100%` 拿回占满宽度，`max-width`（媒体查询里的 720 / 960）继续负责
宽屏限宽，`margin: 0 auto` 只在内容窄于容器时负责居中。`min-width: 0` 保留，挡住
不可折行长串（长 URL、无空格英文）顶穿视口。复验：`docScrollWidth` 390，溢出元素 0 个。

### 2. 禁言管理：不再手填「账号 ID」

原表单让人输数据库主键，管理员既记不住也没处查，得先去用户列表翻数字再回来填。
改成选人控件（`components/UserPicker.tsx`）：输昵称 / `@用户名` / 手机号 → 250ms 防抖
搜索 → 点一个人 → 换成一张带头像与状态的小卡片，右侧「更换」退回搜索态。

数据源复用现成的 `GET /admin/users?q=`，**没有新增后端接口**。从「用户处置」页跳进来时
顺手带上 user JSON，卡片直接显示昵称；只有 ID 的老入口退化为「账号 44」，不画状态胶囊 ——
有什么显示什么，不编造。

### 3. 操作日志：点操作者名字即筛选

原来靠一个「按操作者 ID 筛选」输入框，同一个毛病。现在日志条目里本来就写着操作者，
把名字做成可点：点一下按这个人筛，筛选态显示为「操作者：某人 ×」胶囊，点 × 清除。
那个 ID 输入框删掉。

### 4. 留痕改成中文

`set_role` 的 note 之前是 `"set role to " + role`，中文界面的操作日志里就蹦出一行
`set role to approver`。改成 `设置角色为审批员`（新增 `roleLabelCN`）。历史行保持原样，
不回填。

### 5. 登录页版本号不再漂移

v0.9.2 把写死的 `v0.7.0` 改成读 `web/package.json`，但这个字段同样没人跟着 bump ——
`package.json` 停在 0.11.0、`package-lock.json` 甚至停在 0.7.0，于是 v0.12.x 的登录页
还印着 v0.11.0。现在直接读仓库根的 `VERSION`（`make-release.sh` 会校验它与 tag 一致），
两个包版本号也一并对齐到 0.12.1。显示版本从此只有一处真源。

### 回滚

`releases/PREVIOUS` → `v0.12.0_20261108_081948`。回滚只需把 `current` 软链指回去、
把 `DANGEROUS_VERSION` 改回去、重启 user unit，数据库无 schema 变更（本版只有
一条 note 文案与前端改动）。

## v0.12.0 — 2026-11-08

**性质：界面重做（聊天群 + 管理工具）。** 用户原话是「聊天群和管理工具的界面太丑，也需要修改」。

照例先截图看现状再动手，看到的不是「配色不好看」，而是三类具体问题：

1. **原生控件直接暴露**：`<select>`、`<input type="datetime-local">`、勾选框，全是浏览器默认长相；
2. **后端原料直接上屏**：`2026-11-15T00:06:25Z` 当时间显示、`global` / `room` 当范围显示、
   `{"term_id":8134,"rule_type":"replace"}` 当详情显示、`账号 44` 当被禁言者显示；
3. **布局溢出**：敏感词页三个下拉横着并排，窄屏直接挤出屏幕外 ——「全部状态」被切掉，
   行尾按钮只露出半个。

### 1. 一套新的「设置面板」语言（`ui-*`）

管理后台与群管理不再各写各的，共用一组选择器：分组标题 + 圆角卡片 + 56px 行 +
状态胶囊 + 灰底输入框 + 分段选择器。约 380 行样式，浅/深主题各一套变量。

- 行的分隔线从 14px 起始处开始（微信规则），不再从屏幕最左边拉一条通栏线；
- 状态一律胶囊（`data-tone` = green / amber / red / gray），不再用「当时间位置的灰字」；
- 只有 2–3 个选项的场合一律用分段选择器（`.ui-seg`），不用下拉；
- 宽屏限宽 720 居中，设置页不跟着面板一起拉宽。

### 2. 管理工具首页

从「两个白面板 + 裸表单」变成：深色身份卡（署名 + 三个真实数字）→ 待审批卡片 →
权限 → 分组菜单（带彩色图标块）。

- 三个数字全部来自真实接口：待审批、用户总数、禁言中。approver 没有禁言权限，
  第三个数字就不出现，而不是显示 0。
- 待审批卡片把「申请留言」当主角（管理员批不批主要看那句话），其余字段降为元信息；
  留言左侧有一道 3px 绿条，和正文分开。
- 设置角色用三段选择器替代原生 select。

### 3. 用户管理 / 用户处置

- 去掉每行那个「管理」按钮 —— 一屏十几个一模一样的按钮非常吵。改成整行可点 + 右侧箭头。
- 状态改成胶囊，封禁的账号显示「已封禁」而不是把 `status` 原样印出来。
- 用户处置页把「危险操作」单独分组，和常规管控分开，不再混在一张卡里。

### 4. 禁言管理

- 时长改成档位：1 小时 / 1 天 / 7 天 / 永久 / 指定。管理员不用心算 3600。
  要精确到某时刻仍然可以，选「指定」才露出时间控件。
- 剩余时间说人话：「还剩 23 小时」而不是 ISO 串。
- 列表显示被禁言者的昵称与头像 —— **为此动了后端**：`MuteRow` 补 `Username` /
  `Nickname` / `AvatarObject`，`ListMutes` 的 SQL 加 `LEFT JOIN accounts`，
  `view.MuteView` 增 `account` 字段（`omitempty`，注销账号为 nil 时前端退化为账号 ID）。

### 5. 敏感词库

- 筛选栏改两行（搜索一行 + 三个下拉各 1/3），修掉横向溢出；
- 词条行只看三件事：词、类型/范围/分类、启用状态。原来那串
  「内容消息·默认·包含即命中·优先级 50·替换：xxx」压成一行可读的短语；
- 整行点进编辑，右侧胶囊单独可点做一键启停（管理员高频操作，不塞进弹窗）；
- 删除按钮移进编辑弹窗底部，列表不再每行挂一个红色按钮。

### 6. 操作日志

- 时间本地化：「11月8日 08:06」；
- `detail` 默认收起，点「详情」展开，能解析的 JSON 摊成「键: 值」；
- 条目改成时间线（左侧圆点 + 竖线），危险动作红点、警示动作用橙点。

### 7. 聊天群列表 / 群详情

- 群头像 52px 圆角 11（列表）/ 64px 圆角 13（详情），不再复用会话列表那套 48px；
- 成员数从「3/2000」（塞在时间位）改成「3 人」小胶囊，与群名同行；
- 群说明允许两行，空说明显示「还没写群说明」而不是留白；
- 右上角「新建群聊」四个字换成加号图标，空态里另给一个整宽主按钮；
- 群详情头像角标从黑底「换」方块换成右下角小相机；成员行加 `@username` 与角色胶囊。

### 新增文件

- `web/src/format.ts`：时间 / 时长 / 枚举的中文呈现，管理后台共用（朋友圈的相对时间不动）。
- `web/src/components/UiIcons.tsx`：10 个线性图标（用户 / 禁言 / 词条 / 日志 / 盾 / 加号 /
  相机 / 群 / 聊天 / 邀请 / 编辑），统一 24 网格 1.7 描边。
- `deploy/qa-admin-ui.py`：造 6 个账号 + 3 个群 + 禁言 + 日志 + 词条，用于版面验收；
  `--clean` 一次清干净。

### 兼容红线（照旧）

不用 `aspect-ratio`；定位一律写四条边，不写 `inset`；不引入任何前端依赖；
`browser_compat_test.go` 全绿。

### 验证

- `tsc --noEmit` + `vite build` 通过（124 modules，JS 351.9KB / gzip 108.9KB，CSS 51.8KB / gzip 10.4KB）。
- `go test -count=1 ./...` 全绿。`signup_note_test.go` 里那条「审批卡片展示申请留言」的断言
  原来绑死了变量名 `it.apply_note`，v0.12.0 拆出 `ApplyCard` 子组件后字段名变成 `item.apply_note`，
  断言改成只认「卡片里出现 apply_note」，不再绑定变量名。
- 截图：`/tmp/pw/shot4.js` 走「发现 → 聊天群 → 群详情 → 我 → 管理工具 → 用户管理 → 禁言 →
  敏感词 → 操作日志」，`console errors: []`。
- 回滚：`v0.11.1`（`702a4c6`）。

## v0.11.1 — 2026-11-08

**性质：v0.11.0 的看图补课。** 前一版把结构按微信搭好了，但真机截图放大后能看到五处「一眼不像」的地方 —— 这一版只改这五处，没有新接口、没有新迁移。

### 1. 封面昵称会掉进白底（真 bug）

- 头像骑线 34px，昵称跟头像底端对齐，于是白色昵称的下半截落在封面**下方**的浅色内容区上，
  浅色主题下几乎看不见（截图放大才看清）。
- 底部留白 `24px` → `42px`（骑线 34 + 余量 8），昵称整块回到封面上。
- 加测试守住这个数：`padding: 0 10px 42px 0;` 少了就报错。

### 2. 头像不够方

- 封面头像 `8px` 圆角（74px 元素）看着像 iOS 应用图标，微信是方角。
  改 `4px` 外框 + `2px` 图片；列表 40px 头像从 `.avatar` 默认 `4px` 收到 `3px`。

### 3. 三张图不该等分

- 三张图此前按三列切，横图被压成窄条。微信是「左边一大格、右边上下两小格」。
- 新结构 `.mm-grid.is-3s` + `.mm-grid-split`：大格边长 = 小格 × 2 + gap，
  仍用 `padding-top` 百分比撑高（不引入 `aspect-ratio`）；5～9 张继续走三列 `.is-3`。

### 4. 自己的动态显示昵称，不显示「我」

- 微信里自己的动态也是自己的昵称（只有点赞 / 评论里才写「我」），照做。

### 5. 赞与评论之间不画线

- `.mm-comment-list.is-sep` 的 `border-top` 去掉，只留行距。

### 验证

- `tsc --noEmit` + `vite build` 通过（124 modules，JS 335KB / gzip 105KB，CSS 41.7KB / gzip 8.6KB）。
- `go test -count=1 ./...` 全绿；`moments_ui_test.go` 新增三图结构 / 方角头像 / 昵称留白断言。
- 回滚：`v0.11.0`（`0e65dd7`）。

## v0.11.0 — 2026-11-08

**性质：朋友圈的视觉重做 —— 从「能用的列表」变成「微信朋友圈的样子」。** 用户的原话是「完全仿照微信朋友圈的外观」，并且贴了一张真机截图。这一版几乎全是界面，但为此加了朋友圈封面这张表：没有封面照片的朋友圈，怎么调间距都不像。

> 版面参考点（逐条对照截图）：整屏封面；封面右下角压着昵称与方角头像，头像骑在封面与内容的分界线上；没有导航栏，返回箭头和相机的白色图标浮在封面上；动态头像是 40px 方角，昵称用微信蓝 `#576b95`；右下角一个浅灰小方块「…」；点它弹出深色浮层（赞 / 评论 / 删除），而不是三个并排的按钮；赞与评论共用一块浅灰底、顶上一个小三角指回「…」；评论超过 3 条收成「余下 N 条」。

### 1. 封面照片（新能力）

- 迁移 `0011_moment_cover.sql`：`accounts.cover_object TEXT` + 唯一部分索引。
  唯一索引一身二用 —— `GET /covers/{key}` 只有对象键、没有账号 ID，磁盘路径却由
  `account_id` 派生，必须反查归属；键若能重复，反查就会把 A 的请求指到 B 的目录。
- 四条路由：`GET/POST/DELETE /api/v1/me/moments-cover` 与 `GET /api/v1/covers/{object_key}`。
- 封面与头像同属「明文 JPEG 存对象存储」（主页装饰，不是聊天内容），但多两件事：
  按**宽度**缩到 1080、高度随原图不裁切（`FitWidthBytes`，此前只有方框 `ResizeBytes`）；
  支持「恢复默认」（回到前端画的深灰渐变，不是回到一张灰图）。
- 换封面时旧对象在指针切换成功后才删，失败进 `file_delete_queue` 重试 ——
  顺序反过来最坏情况是「指针指向已删除文件」导致封面 404。
- 前端本地预览先行：选完图立刻换背景，上传失败再把预览退回去（否则用户以为换好了，刷新又变回去）。

### 2. 版面

- 去掉 `SubPage` 导航栏，朋友圈自己撑满整屏：`38vh` 封面 + 浮在封面上的返回/相机 + 骑线头像。
- 动态条目按微信重排：40px 方角头像、15px 蓝色昵称、15px 正文、九宫格、右下角「…」。
- 「…」浮层：**位置按点击时的屏幕坐标现算，浮层挂在页面根节点上**。第一版挂在列表里，
  `overflow: auto` 直接把浮层上边缘裁掉（实测第一条约动态点开只剩一条黑边）；
  下方放不下时自动翻到按钮上方。列表一滚动就关闭，避免坐标失效后漂在半空。
- 评论默认只展 3 条，多余收成「余下 N 条」；点自己的评论（或自己动态下的任何评论）可删。
- 发表页改成整屏：左上「取消」、右上绿色「发表」、正文、九宫格、底部「谁可以看」行，
  点它弹出「公开 / 私密」。图片格用 grid + `padding-top: 100%` 保证正方形（不用 `aspect-ratio`）。
- 停在页面上时好友又发动态：「发现」页的红点在这儿看不见，改在页面顶部浮一个「有新动态」，
  点了才刷新，不打断正在看的内容。
- 宽屏（≥1024px）下动态条目限宽 680 居中：一行 800px 的文字读起来很累，九宫格也会大得离谱；
  封面仍整幅铺满 —— 横幅铺满好看，正文要收窄才好看。
- 深色主题单独给了 `--mm-*` 一组变量（浅灰底、分隔线、浮层深灰），不然深色下是白底白字。

### 3. 其它

- 点好友头像进入「TA 的朋友圈」（微信的行为），点昵称进资料页；好友主页没有对方封面可看
  （封面只属于本人），改回一条普通抬头。
- 封面上的昵称/头像区域不参与「点封面换封面」，避免想点头像时误触。
- 昵称里的头像加载沿用 `Avatar` 组件的 URL 缓存，40px 小图不重复下载。
- 兼容性继续守 v0.9.4 的约束：新增样式里没有 `inset` 简写、没有 `aspect-ratio`、
  没有 `.at()`；`moments_ui_test.go` 会把这几条钉住。

### 4. 测试

- 新增 `httpapi/moments_ui_test.go`：封面路由/迁移/存储函数/对象路径齐全、唯一索引存在、
  旧对象必须进删除队列；前端的 `mm-cover` / `mm-cover-user` / `mm-pop` / `mm-social` /
  `mm-more-comments` / `谁可以看` / `这一刻的想法` 结构齐全；不允许再套 `SubPage`；
  样式里不许出现 `aspect-ratio:` 属性、必须有深色主题覆盖。
- `deploy/qa-moments-ui.py`：造两个互加好友的演示账号（封面 + 头像 + 纯文字 / 九图 / 三图 /
  私密 / 待折叠评论），供真机或浏览器目视验收；`--clean` 一键清干净。
- `go test -count=1 ./...` 全绿；`tsc --noEmit && vite build` 通过（124 modules，JS 335KB / gzip 105KB）。

## v0.10.1 — 2026-11-08

**性质：朋友圈时间线 500 的紧急修复。** v0.10.0 上线后做端到端验收，`GET /moments` 直接返回 500，朋友圈列表打不开。

> 根因：时间线要 `JOIN accounts` 过滤已软删账号，而 SELECT 列表用的是未加表前缀的 `momentColumns`（`id, moment_id, ..., created_at, deleted_at`）。`moments` 与 `accounts` **都有 `id` 和 `created_at`**，PostgreSQL 直接报 `column reference "id" is ambiguous`。发布、点赞、评论、图片下载都不走这条 SQL，所以单看接口「能发能赞」完全正常，只有列表这一步坏 —— 而列表坏了等于功能不可用。
>
> 这类错误在无数据库的单测里跑不出来（测试环境没有真实 PG），只能靠「起来之后真打一遍接口」发现。本次就是 QA 脚本第一次跑就撞上了。

### 修复

- 新增 `momentColumnsQualified`（`m.id, m.moment_id, ...`），时间线查询改用带前缀版本；`scanMoment` 的列顺序不变。
- `httpapi/moments_test.go` 增加一条静态断言：时间线必须用带前缀的列清单，防止后续再有人「顺手」改回裸列。
- 顺手把 QA 脚本收进仓库：`deploy/qa-moments.py`（注册→激活→加好友→发布→可见性→点赞→评论→图片鉴权→越权拒绝→清理，全自动）。

## v0.10.0 — 2026-11-08

**性质：新功能「朋友圈」——好友之间可以互相看动态。** 用户在「微信 / 通讯录 / 发现 / 我」四 Tab 的骨架上补上社交内容层：发文字、发九宫格图片、点赞、评论，好友可见（可选择仅自己可见）。

> 设计前提：朋友圈是「好友关系」第一次被拿来当内容可见性的判据。好友表 `friendships` 是 owner→friend 的双向两行，`status='active'` 才算好友；解除好友只是把 status 改成 dissolved，所以可见性判定必须同时校验 status，否则「删过的好友还能继续刷我的朋友圈」。

### 1. 数据层（迁移 0010）

- 新增四张表：`moments`（动态）、`moment_images`（图片引用，position 决定九宫格顺序）、`moment_likes`（点赞，主键去重）、`moment_comments`（评论）。
- 正文与评论只存密文 `content_cipher`（`[ver][nonce][GCM]`），复用 messages 的 `MessageCipher` / `key_version`，落库前先做敏感词替换 —— DB dump 搜不到明文，与聊天记录同一条隐私口径。
- AAD 命名空间独立：正文绑 `moment:<moment_id>`，评论绑 `comment:<comment_id>`。复用同一把 KEK 的代价是密文可能被搬记录，AAD 是唯一防线，所以评论绑到自己的 ID 而不是动态 ID（同一动态下的两条评论也不能互换）。
- 可见范围只有两档 `friends` / `private`，用 CHECK 约束钉死。不做分组可见：好友关系只有「是 / 不是」，多一档就多一套越权边界。
- `moment_images` **不加**外键指向 `image_blobs`：blob 有独立 TTL，过期清理不该连带把动态的图片引用删掉（与 `messages.blob_id` 的处理一致）。
- 对外 ID 用 `mom_<毫秒><随机>` / `cmt_<毫秒><随机>`，不用自增主键，避免被顺着 ID 遍历别人的时间线。

### 2. 服务端

- 新增 `store/moments.go`：发布（事务内写动态 + 图片）、时间线、点赞切换、评论增删、软删、好友可见性判定、好友 ID 拉取。
- 时间线的可见性写在 SQL 的 WHERE 里，不是查出来再在 Go 里过滤：
  ```sql
  AND ( m.author_id = $1
        OR ( m.visibility = 'friends'
             AND EXISTS (SELECT 1 FROM friendships f
                          WHERE f.owner_id = $1 AND f.friend_id = m.author_id
                            AND f.status = 'active') ) )
  ```
  这样 `private` 动态在数据库层面就进不了别人的结果集，不存在「过滤漏一处就泄露」的窗口。
- 点赞用单条 CTE 完成「有则删、无则插」，避免读改写竞态：连点两下不会插出两行，也不会出现负赞。
- 新增 `httpapi/moments.go` + 7 条路由：`GET/POST /moments`、`POST /moments/images`、`DELETE /moments/{id}`、`POST /moments/{id}/like`、`POST /moments/{id}/comments`、`DELETE /moments/{id}/comments/{comment_id}`。
- 权限矩阵：发布/评论/传图受**全局禁言**约束（房间里被禁言不影响朋友圈，只有全局禁言才拦）；删动态限作者本人或站点管理员；删评论限「评论作者 / 动态作者 / 站点管理员」三档 —— 我发的内容下面别人的评论，我有权清理。
- 图片上传走与聊天图片完全相同的加密管线（`MessageCipher` + `ImageAAD`），只是归属键改用 `m:<author_id>` 占位，磁盘路径分到 `images/moments/<YYYY>/<MM>/`，便于单独估算占用。
- 朋友圈图片 TTL 独立：`DANGEROUS_MOMENT_IMAGE_TTL_DAYS` 默认 **365 天**（聊天图片仍是 30 天）。聊天记录会滚走，朋友圈不该一个月就变灰。
- 只能引用**自己上传**且未过期的 blob（`blob.OwnerID == 我`），否则等于开了一个「任意图读取」的口子。
- 图片下载鉴权 `CanAccessImageBlob` 补朋友圈分支：动态作者本人，或「好友可见」动态的作者的好友，且动态未软删。不补这条，好友点开图就是 403。
- 发布 / 点赞 / 评论给相关人推 WS notice（`moment_new` / `moment_like` / `moment_comment`），离线不补推 —— 朋友圈没有「未读」语义，进页面拉一次就是最新的。

### 3. 前端

- 发现页新增「朋友圈」入口，好友发新动态时显示红点（只表示「有新内容」，不显示数字；进页面即清零）。
- 新增 `pages/sub/MomentsPage.tsx`：发布器（正文 2000 字 + 最多 9 图 + 可见范围）、时间线（20 条一页，游标翻页）、点赞（乐观更新）、评论（行内输入）、删除（确认弹窗）、点作者进资料页、点图片进大图页。
- 图片先本地压缩（复用 `CHAT_IMAGE_OPTIONS`：长边 1600 / ≤900KB）→ 立刻本地预览 + 上行百分比 → 传完拿 `blob_id` → 随正文一起发布。传失败的缩略图可原地重试，不必重选。
- 九宫格用 `padding-top: 100%` 占位而不是 `aspect-ratio`：后者要 Safari 15 / Chrome 88，老内核上会塌成 0 高。1 张大图、2/4 张两列、其余三列。
- 兼容性继续守 v0.9.4 的约束：不碰 `crypto.randomUUID` / `Array.prototype.at` / `structuredClone` / `Object.hasOwn` / `replaceAll`，新增样式里的 `inset: 0` 一律带四边回退（`browser_compat_test.go` 会扫）。

### 4. 测试

- `crypto/moment_test.go`：AAD 前缀与消息/图片命名空间不冲突；换 `moment_id` 无法解密；同一动态下两条评论的 AAD 不同；`mom_` / `cmt_` ID 形状与唯一性。
- `httpapi/moments_test.go`：7 条路由全部注册且都走 `withAccount`；迁移里有四张表、CHECK 约束、密文列，且**没有**明文字段、没有指向 `image_blobs` 的外键；时间线 SQL 含可见性与好友 status 过滤；`WITH del AS` 的点赞切换；handler 先 Replace 再 Seal、只认自己的 blob；图片鉴权含 `moment_images` 分支；前端发现页入口 / 页面文件 / 类型声明 / 主布局挂载齐全。
- `go test -count=1 ./...` 全绿；`tsc --noEmit && vite build` 通过（124 modules，JS 328KB / gzip 102KB）。

## v0.9.4 — 2026-11-08

**性质：手机浏览器兼容性修复（发送功能全挂）。** 用户反馈：某手机浏览器能输入，但「按发送没反应，发图片也发不出去」，控制台报 `crypto.randomUUID is not a function`。

> 根因先说：`crypto.randomUUID()` 只在「安全上下文 + 较新内核」存在（Safari/iOS 需 15.4+，Chromium 需 92+）。微信 X5、旧安卓 WebView、iOS 14 及以下都拿不到这个方法。而发送文本、发送图片都要先生成 `client_msg_id`（服务端用它做幂等去重），于是**一处缺失，整个发送链路一起失效**——按钮点了没反应，连错误提示都不会出现，因为异常在 `try` 之前就抛了。
>
> 这类问题在本机 Chrome 上永远复现不出来：Chrome 一直有 randomUUID。

### 1. client_msg_id 改为三级降级

- 新增 `web/src/uuid.ts`：`newId()` 按 原生 `randomUUID` → `crypto.getRandomValues` 手搓 UUID v4 → 时间戳+随机数 依次降级，**任何一级可用即可，永不抛错**。
- 替换 5 处直接调用：`api.ts` 的 `getDeviceKey()`（设备标识）、`realtime.tsx` 的 `sendText` / `sendImage`、`ChatWindowPage` 的发消息 ID。
- 服务端只校验「非空且 ≤128 字符」，不要求 RFC 4122 格式，所以降级不影响幂等语义。

### 2. 其他同代 API 一并清理

- `MainLayout` 的 `stack.at(-1)` → `stack[stack.length - 1]`：`Array.prototype.at` 同样需要 iOS 15.4 / Chrome 92，缺失时会在渲染阶段抛 TypeError，整页白屏。
- `vite build.target` 由默认 `modules`（≈ES2020）降到 **es2017**：可选链、空值合并等语法在老 X5 内核是硬错误，会被转译掉（esbuild 只转语法，不 polyfill 内置方法，所以 api 仍须自己兜底）。
- CSS `inset: 0` 补 `top/right/bottom/left` 四边回退：`inset` 简写需 iOS 14.5 / Chrome 87，缺失会让遮罩层塌成内容尺寸、点不到。

### 3. 测试

- 新增 `httpapi/browser_compat_test.go`：扫描 `web/src` 禁止 `crypto.randomUUID(` / `.at(-1)` / `structuredClone(` / `Object.hasOwn(` / `.replaceAll(` / `AbortSignal.timeout` 直接出现（`uuid.ts` 白名单）；断言 `uuid.ts` 三级降级齐全、`vite.config.ts` 的 target 为 es2017、CSS inset 回退数量对齐。
- 同步更新两处既有源码契约断言（`me-head-hit` 样式、MainLayout 页面栈）。
- 用真实 Chromium 做兼容自检：分别模拟「原生有 randomUUID」「只有 getRandomValues（≈iOS 14 / 微信 X5）」「连 crypto 都没有」三种环境，`newId()` 三次调用均唯一且形状正确。

## v0.9.3 — 2026-11-07

**性质：注册门槛重做（手机号选填 + 可重复 + 申请留言）。** 用户反馈「我注册，显示注册失败」，随后拍板：手机号重复也能注册、手机号不做必选、加一个注册申请留言（提示词「告诉管理员你是谁」），目的是让管理员知道申请人是谁。

> 根因先说：手机号在 0001 里是 `NOT NULL`，0002 又给 `phone_hash` 建了唯一索引；一旦某个手机号已被注册，`CreateAccount` 返回 `ErrPhoneTaken`，而接口把这条错误糊成一句「注册失败，请检查提交的信息」。用户既看不到原因，也没有自救路径 —— 用自己的号注册第二个账号，必然撞在这里。

### 1. 手机号改为选填且可重复

- 迁移 `0009_signup_note.sql`：`phone_cipher DROP NOT NULL`、`DROP INDEX accounts_phone_hash_uq`，改为普通部分索引 `accounts_phone_hash_idx`（按手机号找人仍走索引，不再拦重复）。
- 注册接口：手机号先 `TrimSpace`，**非空才校验格式**；为空时不加密、不写查重键，`phone_cipher` 落 NULL。
- `app.Phone == nil`（未配 KEK）不再无条件拒绝注册，只有「填了手机号」时才要求密钥。
- 旧库万一还带唯一索引：`ErrPhoneTaken` 分支保留作防御，文案改为可操作的「该手机号已注册过，请直接登录」。

### 2. 注册申请留言

- 新列 `apply_note TEXT NOT NULL DEFAULT ''`，`CHECK (char_length(apply_note) <= 200)`；迁移用 `DO $$` 判存保证重跑安全。
- 注册页新增「注册申请留言」多行输入，占位文字「告诉管理员你是谁」，并提示「填写真实姓名或介绍人，方便管理员确认你的身份」；前端 `required`，后端宽松（空串照常注册成功），避免再出现「填错就注册不了」的死锁。
- 后端超长返回 422 `invalid_apply_note`；`apply_note` 只进管理端 `pendingView`，不进 `accountView` 等公开视图。
- 审批页在「手机号」之后展示「申请留言」，未填显示「（未填写）」；手机号未填显示「未填写」，且不再走解密分支误报「(解密失败)」。

### 3. 测试

- 新增 `httpapi/signup_note_test.go`：钉住迁移语义（可空/去唯一/留言上限）、接口「非空才校验手机号」、模糊文案已消失、前端 placeholder 与无 `required`、审批页展示留言。
- 更新既有断言：`accountColumns` 列数 21 → 22（D9 列对齐铁律）、`pendingView` 增量标签加入 `apply_note`。

## v0.9.2 — 2026-11-07

**性质：图片链路重做 + 主屏图标。** 用户两条：「发送照片要先压缩，然后在聊天中显示」；「把《Dangerous》封面做成网站图标，用快捷方式添加到手机桌面时显示这个图标」。

> 根因先说：**图片发得出去、永远显示不出来**，问题不在压缩，而在 `validBlobID` 把 `blob_` 前缀也拿去做字符集校验 —— 前缀里的 `l`、`o` 不在 a-f 之内，导致每个真实 blob_id 都被判非法，`GET /images/{blob_id}` 一律 404。压缩再漂亮也看不到。本版把这个和压缩、显示一起修完。

### 0. 图片取不到（404）—— 真正的断点

- `validBlobID` 改为只校验前缀之后的 hex 部分，并加 `blob_id_test.go` 钉住「线上真实格式必须通过、大写/非 hex/路径穿越必须拒」。
- 效果：`GET /api/v1/images/{blob_id}` 从恒 404 变为 200；聊天里的图片、查看大图同时恢复。

### 1. 压缩：先压后传，分步降采样

- 旧管线只有一步 `drawImage(原图 → 1280 画布)`，在真机上有三个必然出问题的地方：
  1. iOS 画布像素面积上限约 1670 万；把 4800 万像素的原图一次画进小画布，得到的是**空白图**；
  2. 不按 EXIF 解码，iPhone 竖拍的照片在聊天里横躺着；
  3. 透明 PNG 直接转 JPEG，透明区会变成黑块。
- 新 `compressImage(file, opts)`：`createImageBitmap(..., {imageOrientation:'from-image'})` → 逐级减半（中间画布始终不超过目标尺寸，单块面积不触上限）→ 铺白底 → JPEG；仍超体积就先降质量（0.82 → 0.55，每次 −0.12）再降长边（×0.82），最多 6 轮，压不下去返回体积最小的一版而不是发送失败。
- 聊天图 **长边 1600 / ≤900KB**；头像 **256 / ≤120KB**。服务端原有的 1920 / 256 上限保留，形成双保险。
- 解码失败（Chrome 遇到 HEIC）不再显示笼统的「图片压缩失败」，改为可操作的中文提示：另存为 JPG/PNG。

### 2. 聊天里立刻能看到自己发的那张

- 选图后：压缩 → 立刻 `createObjectURL` 插一条本地气泡，图上盖百分比进度；上传 + 落库完成后由真实消息接管，中间不留空窗。
- 失败停在气泡上（图片半透明 +「发送失败，点此重试」），重试复用同一份已压缩的 blob，不重新编码。
- 气泡尺寸改为原比例 + `max-height: 46vh`，竖图不再吃掉整屏；加载占位 168×126，图到了不会把下方消息顶走。

### 3. 服务端不再把压缩成果顶回去

- 旧的 `DecodeAutoOrient` 无条件「解码 → 旋正 → 重编码 q=82」。前端刚压到 900KB 的图经它一手变成 **1.19MB**（实测），存储和每次下发都白多三成。
- 新增 `media/exif.go`：只解析 APP1/IFD0 的 Orientation。当输入是 JPEG、长边未超限、且 `Orientation == 1`（含无 EXIF）时**原样放行**，不再重编码。
- 需要旋正的图、PNG/GIF、超长边的图仍走原路径；解析异常一律退回重编码，不赌。
- 单测：无 EXIF / orientation=1/3/6/8 / 非 JPEG / 截断段；透传长度不变、orientation=6 必须旋正、超限必须缩、超体积必须拦。

### 4. 图片缓存

- `ImageMessage` 增加进程内 `blob_id → objectURL` 缓存（上限 80 张，淘汰时 revoke）+ 并发去重：同一条消息随滚动/翻页反复重渲染时不再重复请求服务端解密。
- 点开大图优先复用缓存地址，已看过的图秒开。

### 5. 主屏图标与 PWA 清单

- 用《Dangerous》(1991) 专辑封面生成 16 / 32 / 180 / 192 / 512 五个尺寸，另做 512 maskable（中央 410 安全区，四周用同图模糊压暗铺底，圆形遮罩下不出现方框）。
- 新增 `web/public/manifest.json`：名称「危险」、`standalone`、竖屏、深红 `#140406`。用 `.json` 而非 `.webmanifest`：nginx 自带 `mime.types` 里没有后者，会被当成 `application/octet-stream` 下发，而 `.json` 天生是正确类型，不必为一张清单去改系统配置。
- `index.html` 补 `apple-touch-icon`、`apple-mobile-web-app-title`（iOS 桌面名称显示「危险」）、深浅两档 `theme-color`。
- nginx 模板补 `/icons/` 1 天缓存（换图标后不必等长期缓存过期）；该段需要 root 改 `/etc/nginx` 并 reload 才生效，未应用时只是退回默认缓存策略，不影响图标本身。

### 6. 测试

- `httpapi/web_shell_test.go`：图标三件套（index.html 声明 / manifest 字段 / 文件真实存在）；压缩顺序契约（先压 → 再预览 → 再上传）、EXIF 方向、白底填充、进度遮罩的源码级断言。

## v0.9.1 — 2026-11-07

**性质：未读语义修正 + 邀请成员搜索/入口（含迁移 `0008`）。** 用户三条反馈：微信列表显示了条数、但读过之后不消失；邀请群成员必须把字打全才匹配，要能按昵称/手机号/账号模糊找人；在好友资料里要能直接选一个群把 TA 拉进去。

### 1. 未读改成「读到哪儿」，不再用「送到没送到」

- 旧口径：`COUNT(message_deliveries WHERE delivered_at IS NULL)`，即「还没 ACK 到设备」。两个必然出现的坏行为：
  1. 进会话只 ACK 首屏 50 条 → 超过 50 条未读的会话角标**永远清不掉**；
  2. ACK 走 WS 异步，进会话后紧接着的 `/conversations` 常把旧值推回来 → 角标「消了又回来」。
- 迁移 `0008` 新建 `conversation_reads(account_id, conversation_key, last_read_message_id)`，并按「曾投递过即已读」回填历史，避免上线瞬间所有旧会话变成几千条未读。
- `ListConversations` 未读数改为「别人发的、且 id 大于我最后读到的位置」的消息条数；自己的消息不算未读。
- 新接口 `POST /conversations/read`：`{conversation_key, last_message_id?}`。不传 id 表示「这个会话我看到最新一条」；传了会被 `LEAST` 钳到会话当前最大 id，防止伪造未来位置把后到的消息一起算已读。upsert 用 `GREATEST` 只前进不后退。
- 鉴权：`CanAccessConversation` 解析 `d:<lo>:<hi>` / `r:<room_id>`，只能清自己参与的会话角标。
- 前端：`markRead` 先本地清零（角标必须立刻消失，不等网络），再 POST 落库，成功后才重拉列表；同一会话并发上报合并成一次请求（`readInFlightRef` + `readAgainRef`），避免一屏消息打十几次接口。

### 2. 邀请成员：输入即匹配，昵称 / 账号 / 手机号

- 新接口 `POST /rooms/{id}/invite-search`（群成员可调，限流同搜索）：
  - 昵称：`ILIKE` 子串；
  - 账号：归一化后**子串**（不必输完整、不必带 `@`，输入中间几个字也能命中）；
  - 手机号：完整 11 位走 HMAC 查重键等值（号码是加密存的，无法模糊匹配）；
  - 空输入：直接列好友 —— 邀请的第一选择永远是熟人。
- 好友通道无视 `searchable_by_*` 开关（本来就认识，备注名也能命中）；手机号通道在群邀请场景同样不看开关，这是有意的产品取舍：群邀请是熟人拉人、且对方仍要手动同意。隐私设置页三条文案同步补上「好友与群邀请除外」，避免承诺落空。
- 返回候选带 `is_friend` / `alias` / `already_member`：已在群里的**照样返回并置灰**，比默默过滤更能说明「人找到了、只是不用邀请」。
- 前端邀请对话框：250ms 防抖输入即搜（上一版要按回车、还得打全名），候选显示 `@账号`、好友标签、我的备注名，多选后点「邀请（N）」。

### 3. 好友资料页可直接邀请进群

- 好友资料页新增「邀请加入聊天群」：列出我所在、仍在 `active` 且未满的群（显示群头像与 `成员数/上限`），选中一个即发邀请，回执区分「已邀请」与「已在群里或已有待处理邀请」。
- 不必再「先进群详情 → 再回头搜人」绕一圈。

### 4. 测试

- `store/conversation_read_test.go`：迁移 0008 形状（含回填）、`ListConversations` 不得回退到 `message_deliveries`、会话键解析边界（0 / 负数 / 未知类型 / 多字段）、读标记只前进。
- `httpapi/conversation_read_http_test.go`：两条新路由注册、空 key 400、非本人会话 403、非法房间 404，以及前端「真的调了 `/conversations/read`」「邀请对话框不再回车才搜」的源码级契约。
- `store/search_params_test.go`：SQL 占位符必须 `$1..$N` 连续且 N 等于实参个数。
  > 交付前真机联调抓到过一版：搜索 SQL 从 `$2` 写起、`$1` 从未出现，PostgreSQL 无法推断类型，**所有非空关键词都 500**（空输入走另一条分支，所以本地看是好的）。这类错误编译器看不见、也没有 DB 可跑，只能静态断言。
- `go test -count=1 ./...` 9 个含测试的包全绿。

## v0.9.0 — 2026-11-07

**性质：聊天群成型 + 交互手感 + 未读提示（含迁移 `0007`）。** 用户五条反馈：四个 Tab 没有下拉拖拽回弹、「建房」要改叫「聊天群」且上限 2000、群要有头像和说明并能看到成员、邀请成员没有邀请按钮、未读与好友申请/入群邀请都需要提示。

> 原计划的「找回密码」顺延到 v0.10.x，本版本号先给这批用户直接可感的改动。

### 1. 四个 Tab 下拉拖拽回弹（新组件 `PullToRefresh`）

- 安卓 Chrome 默认没有橡皮筋、iOS 的橡皮筋又会和页面内滚动链打架，微信那套「内容跟手下移 + 阻尼 + 松手弹回」只能自绘。
- 实现：`touchstart` 只在滚动容器 `.content` 处于顶部时接管；`touchmove` 以 0.45 阻尼、最大 96px 跟手位移；超 64px 松手触发刷新，否则 260ms 弹回。`touchmove` 必须用非 passive 监听才能 `preventDefault`，React 合成事件在根节点是 passive 的，故直接 `addEventListener`。
- `.content` 的 `overscroll-behavior` 由 `contain` 改为 `none`，否则原生回弹与自绘位移叠加成「双倍下拉」。
- 微信 / 通讯录两个 Tab 下拉会真刷新（会话列表 / 好友+待处理计数）；发现 / 我 没有可刷新的数据源，**只回弹不转圈**，不做假刷新。

### 2. 「建房」→「聊天群」，上限 200→2000

- 迁移 `0007`：`rooms.max_members` 默认 2000、CHECK 放宽到 `BETWEEN 2 AND 2000`，并把已有群一并回填为 2000。
- `store.defaultMaxMembers` 200 → 2000；`handleCreateRoom` 不再硬编码 `200`，传 0 由 store 取默认值（三处写死一处漏改就是这个 bug 的温床）。
- 文案全站统一：「建房」→「新建群聊」/「聊天群」，「聊天室」→「聊天群」；「+」菜单里「发起群聊」与「建房」两个重复入口合并为一个。

### 3. 群头像 / 群说明 / 成员可见

- 迁移 `0007` 新增 `rooms.avatar_object`、`rooms.description`（≤200 字）与 `room_avatars` 表。群头像单独建表，因为 `avatars.account_id` 是 NOT NULL，复用就得塞假账号 ID。
- 新接口：`POST /rooms/{id}/avatar`（群主或站点管理员上传，明文 JPEG，256×256）、`GET /room-avatars/{object_key}`（登录可见，`private, max-age=604800, immutable`）。
- `PATCH /rooms/{id}` 由「只能改名」扩为群资料增量修改（`name` / `description` 可只给一个），用指针区分「不改」与「清空」。
- 前端 `Avatar` 新增 `scope="room"`，缓存键带 scope 前缀，避免与个人头像撞键。
- 群详情页改为资料头（可点换头像）+ 群说明卡片（群主可编辑）+ 成员列表；会话列表和群列表都显示真实群头像。

### 4. 邀请成员要有「邀请」按钮

- 旧实现点搜索结果**直接静默发出邀请**，对话框里只剩「关闭」——用户根本找不到邀请动作。
- 改为多选：搜索结果可勾选（选中项高亮 + 右侧 ✓），确认按钮文案随选中数变化（`邀请（2）`），未选人时点它提示「先选中要邀请的人」。
- 邀请结果改为明确反馈：`已发出 N 条邀请，M 人跳过（已在群里或已有待处理邀请）`。搜索结果里过滤掉已在群的成员。

### 5. 未读与待处理提示

- `RealtimeProvider` 新增 `unreadTotal` / `pendingFriendRequests` / `pendingRoomInvites` / `refreshPending()`，作为角标的唯一数据源。
- Tab 栏：「微信」显示未读总数，「通讯录」显示好友申请+群邀请之和，「发现」显示群邀请数；宽屏侧边导航同样显示。
- 通讯录「新的朋友」此前**完全没有角标**（只有群邀请有），现已补上；好友申请 / 群邀请处理完立即刷新角标，不等下一次 WS 通知。
- WS `notice` 收到 `friend_request` / `friend_accepted` / `room_invite` / `room_invite_accepted` 时重拉待处理计数。

### 迁移

- `0007_room_profile.sql`：放宽容量、加两列、建 `room_avatars`；已有群 `max_members` 回填 2000。回滚代码后旧版本仍可读写（旧代码不读新列）。

### 测试（`go test -count=1 ./...` 全绿）

- `store/room_profile_test.go`：默认容量必须是 2000；迁移 0007 必须同时含放宽容量 / 加两列 / 建表三条，且 `ADD COLUMN` 必须带 `IF NOT EXISTS`（否则二次启动即失败）；三条群查询都必须取到 `avatar_object` 与 `description`（少扫一列就是运行时 scan 错位 500）。

## v0.8.5 — 2026-11-07

**性质：词库可用性修复（含一条放宽约束的迁移 `0006`）。** 用户反馈：在后台添加敏感词，提交就提示「我添加的不合法」，而敏感词库本来应该任何词条都能加。

### 根因：分类枚举把词条卡死了

- `0004` 把 `sensitive_words.category` 锁成 7 个英文枚举（`abuse` / `ad_solicit` / … / `custom`），而后台表单的默认分类是中文 **「默认」** ⇒ 新建词条 100% 撞 CHECK，被后端翻译成 `invalid_term`「词条不合法」。**跟词条内容毫无关系**，是分类字段在拦人。
- 前端作用域下拉还多列了 `nickname` / `room_name` / `global` 三个后端不认识的值，选中同样必失败；`reject` + `message`、`replace` + `username` 这类交叉组合也不拦，直接丢给后端报「规则与作用范围不兼容」。

### 修复

- **迁移 `0006_term_category_free.sql`**：删除 `sensitive_words_category_check`，改为「`btrim` 后非空 + ≤32 字符」的弱约束。分类只是分组标签，不承担内容合法性判定，任何分类都应当能存下。
- **`store.validateTermInput` 重写**：词条正文只校验非空与 ≤64 字符，**不再做任何内容判定**；空分类由 `normalizeTermInput` 补「默认」；`reject` 缺省作用域推断为 `username`（否则一提交就撞冲突）；`match_mode=regex` 时提前编译正则，非法表达式当场拒绝而不是入库后永远不命中。
- **字段级错误**：新增 `TermFieldError{Field, Msg}`，`Unwrap` 仍指向 `ErrInvalidTerm`，既有调用点零改动。`writeTermError` 把中文原因原样透出（如「『替换』只作用于消息内容，请把作用范围改成 message 或 both」），不再统一回「词条不合法」这种让人无从下手的黑盒文案。错误文案只含固定短语，**不回显词条正文**。
- **新增 `GET /api/v1/admin/sensitive-words/categories`**（`store.ListTermCategories`）：返回库里真实存在的分类及计数。分类既然是自由标签，筛选下拉就只能由真实数据生成，写死枚举必然和实际数据对不上。
- **前端 `SensitiveWordsPage`**：作用域收敛为 `message` / `username` / `both` 三值并加中文标签；类型与作用域联动——切换类型时把作用域自动收敛到合法集合，下拉里不再出现必失败的组合；分类改自由输入 + `datalist` 建议（中英文、emoji 都行）；筛选下拉改用上面那个接口；列表行显示中文标签而非原始枚举键。
- **CSV 导入**不再写死 `category='custom'`，交给 store 层补默认值；`PATCH` 把规则改成 `reject` 时自动清空替换串（避免列表里「替换：xxx」挂在拒绝规则上）。

### 迁移

- `0006` 只放宽约束，不改写任何数据；预设词库的英文分类键保持不变，界面映射为中文显示。

### 测试（`go test -count=1 ./...` 全绿）

- `store/terms_validate_test.go`：中文 / 英文 / emoji / 带空格分类全部放行；词条正文（脏词、正则、全角、URL）一律放行；只拦空、超长、规则×作用域冲突、分类超长、非法正则；并断言错误文案不回显词条正文。
- `httpapi/terms_error_test.go`：字段原因透出、`ErrInvalidTerm` 兜底中文、`errors.Is` 不落到 `not_found`、重复词条 409。

## v0.8.4 — 2026-11-07

**性质：前端体验与三端适配改造（零数据库迁移）。** 起因是用户四条反馈：头像有些地方不显示、会话列表不能上下滑、界面不够丝滑、要适配手机/电脑/平板与不同浏览器。

### 修复（用户报的问题）

- **「我」页从不显示真实头像**：`MeTab.tsx` 资料头是 `avatarText` 首字母硬编码，全页未 import `Avatar`、从不读 `account.avatar_object`。改为 `<Avatar size={64}>`，与 `.me-avatar` 的 64×64 恢复一致（v0.8.4 中间一度传 56，QA 实测发现是视觉回归，已改回）。
- **头像组件重写**（`Avatar.tsx`）：模块级 `urlCache` / `inflight` 做全站共享缓存与并发去重（会话列表 20+ 项从 20+ 并发请求降为 1），失败重试 2 次（200ms / 600ms），缓存上限 300 条按插入序淘汰并 revoke，首帧从缓存同步取值避免闪首字母，加载完成淡入 180ms。`<img>` 补 `onError={() => setUrl(null)}`——否则配 `.avatar-img{opacity:0}` 会永久只剩灰底且不回退首字母（QA 在 Chrome 148 实测复现）。
- **聊天页双层滚动**（"不能上下滑"根因）：`.sub-inner` 自身 `overflow-y:auto` 且带 `padding:12px 0 32px`、`max-width:720px`，而 `.chat-win` 在其中用 `height:100%` ⇒ 两层各滚一次、输入框被 padding 顶出可视区。新增 `SubPage` 的 `flush` 模式（`.sub-page--flush .sub-inner` 去掉 padding/限宽/内层滚动并转 flex 列），`.chat-win` 改 `flex:1; min-height:0`，滚动权归 `.msg-list`。
- **视口高度链**：`html/body/#root` 的 `height:100%` 在 iOS Safari 地址栏收放、Android 软键盘、微信 X5 下不等于可视高 ⇒ 底部 Tab 被裁。补 `@supports (height:100dvh)`，保留 `100%` 兜底。
- **入场动画反造成抖动**：`subIn` 的 `translate3d(0,10px,0)` 在 `.main` 无裁剪时把文档撑高 10px（QA 在 1440×900 实测 `scrollHeight: 900 → 910`，输入框一度落到视口外）。`.main` 补 `overflow: hidden`，滚动仍归各子级。
- **流畅度**：全站原只有 4 处 `transition`、0 处 `animation`。补二级页滑入、Tab 内容淡入、图片淡入、按压反馈统一 120ms、`touch-action: manipulation` 去除移动端点击延迟，并按 `prefers-reduced-motion` 整体降级。

### 三端与跨浏览器适配

- **宽屏三栏**：新增 `useWideLayout()`（`matchMedia('(min-width:1024px)')`）。≥1024px 走「左竖导航 68px + 列表 320px + 详情」，`MainLayout` 渲染 `.pane-list` / `.pane-detail`（无二级页时 `.pane-empty` 纯文本空态）；≥1200px 叠加二级页 960 阅读限宽；<1024px 保持原单栏 + 底部 Tab。
- **修 1024–1199px 无导航死角**：该块隐藏了 `.tab-bar`，而 `.side-nav` 原本只在 ≥1200px 显示 ⇒ iPad 横屏 / iPad Pro 11" 横屏既无底栏也无侧栏、无法切 Tab。把 `.app-shell{flex-direction:row}` 与 `.side-nav{display:flex}` 上移到 1024 块。
- **横屏手机**：`(max-height:480px) and (orientation:landscape)` 压缩 `--topbar-h` 到 40px、`--nav-h` 到 48px。
- **安全区与滚动**：`.topbar` / `.chat-input` 补 `env(safe-area-inset-*)`；`.content` / `.sub-inner` / `.msg-list` / `.pane-*` 补 `overscroll-behavior: contain` 与 `-webkit-overflow-scrolling: touch`。

### 后端

- `handleGetAvatar` 改用新增的 `writeAvatarJPEG`，下发 `Cache-Control: private, max-age=604800, immutable`。不能直接在 `writeBinary` 前设头——它硬写了 `private, no-store` 会覆盖。`immutable` 的前提已核实：每次上传都经 `crypto.NewObjectKey("av_")` 生成全新 objectKey，同键内容永不改变。

### 顺手修掉的既有问题

- **`.sub-inner` 的 720 限宽层叠 bug**：基础规则排在 `@media (min-width:1200px)` 之后，同优先级后写生效 ⇒ 桌面端那个 `max-width:960px` 从未生效过，二级页一直是 720。720 收进 `@media (max-width:1023px)`，桌面恢复 960（原设计意图）。**这会让桌面端二级页变宽，属视觉变化。**
- **`TestLimiterPrunesStaleBuckets` 时间炸弹**：`New()` 用真实时钟播种 `lastGC`，测试只注入了 `l.now`，真实时间越过 `2026-11-07 10:06 UTC` 后 `now.Sub(lastGC)` 变负、GC 提前 return，测试从此刻起永久失败（此前一直被 Go 测试缓存的 `ok (cached)` 掩盖）。测试侧补 `l.lastGC = now` 让注入时钟成为唯一时间源，生产代码不变。
- **`go test` 缓存对契约测试不可信**：`profile_qa_test.go` 用 `os.ReadFile` 读 `web/` 源码做断言，而缓存只认 Go 文件哈希 ⇒ 改前端后 `go test` 仍返回过期的 `ok (cached)`。已在测试函数上方注明**改过 `web/` 必须用 `go test -count=1`**。

### 验证

- `go build ./...` / `go vet ./...` 通过；`go test -count=1 ./...` 中 **9 个含测试的包全部 ok**（config / crypto / httpapi / limiter / media / normalize / sensitive / store / ws），另 5 个包无测试文件（cmd/dangerous-rekey、cmd/dangerous-server、internal/realtime、internal/store/seeds、internal/view）。**不接受 cached。**
- `npm run typecheck` / `npm run build` 通过（121 modules，css 26.17 kB / js 297.02 kB）。
- 契约测试新增防回归锚点：侧栏条件 `{(!current || wide) && (`、底栏条件 `{!current && !wide && (`、`<aside className="side-nav">`、`sub-page--flush`、`.sub-page--flush .sub-inner`，以及**只在 1024 媒体块内**查找 `.side-nav/.pane-list/.pane-detail/.tab-bar`（全文 `Contains` 会假通过，故新增 `qaMediaBlock()` 辅助函数）。已做破坏性反向验证：删掉 1024 块内的 `.side-nav` 后该断言变红并精确指向行号，恢复后变绿。
- QA 用 headless Chrome 在 320/390/768/800/1023/1024/1199/1200/1440 九档宽度实测几何：320px 列表未被压缩、无横向溢出、聊天页 `msg-list` 单层滚动（`sub-inner` `scrollHeight == clientHeight`）、极矮 390×400 下输入框完整在视口内。
- **未自动验证**（需真机）：iOS Safari / 微信 X5 的滚动惯性与 `overscroll-behavior` 手感、`100dvh` 在 iOS<15 的降级、软键盘遮挡、Safari 不支持 `scrollbar-gutter`、深色三栏对比度。

### 回滚目标

- `releases/PREVIOUS` → v0.8.3。零迁移，回滚 = 换二进制与 `web/dist`，不碰任何数据。

## v0.8.3 — 2026-11-07

**性质：v0.8.2 权限收口的边界修复（零迁移）。**

### 修复
- **站点管理员无法移除房间管理员**：v0.8.2 把「移除房管须房主」写进 `RemoveRoomMember` 的 SQL（`EXISTS rooms.owner_id = actor`），但站点管理员通常不是房主，导致这条通道被误挡。SQL 条件补 `OR $4`（`siteAdmin`），并由 handler 传入 `a.IsAdmin()`；房管互踢仍被禁止。
- 其余 v0.8.2 行为不变。

### 验证
- `go build ./...` / `go vet ./...` / `go test ./internal/httpapi ./internal/store` 全绿。

### 回滚目标
- `releases/PREVIOUS` → v0.8.2（同样无迁移，回滚 = 换二进制）。

## v0.8.2 — 2026-11-07

**性质：D 类（单聊）/ E 类（群聊）缺陷修复 + 群治理最小集。零数据库迁移，向后兼容。**

本批不是「加功能」，首要目的是修 6 处「功能标着 ✅、链路其实断着」的问题 —— 对照表只能说明有没有，说明不了通不通。

### 修复（断链与缺陷）

| # | 问题 | 事实 | 修法 |
|---|---|---|---|
| 1 | **被邀请人永远进不了房间** | 后端 `GET/POST /room-invitations*` 三条路由齐全，前端全库只有类型定义、零调用 ⇒ 房间建好只能有房主一个人，「邀请需对方同意」只在文档里成立 | 新增「聊天室邀请」收件箱页（接受/拒绝/进入聊天）+ 通讯录入口与待处理角标 |
| 2 | **群聊看不出谁说的话** | `ChatWindowPage` 只用 `m.sender` 判 `mine` 决定气泡左右，昵称与头像完全不渲染 | 气泡区渲染头像；群聊额外显示发送者昵称（已注销用户正确显示） |
| 3 | **历史只能看最近 50 条** | 后端 `before` 游标 + `has_more`、Provider 的 `loadMore` 全实现，页面从不调用 | 顶部「加载更早消息」+ 滚到顶自动加载；**滚动锚点补偿**，前插历史不再弹回顶部 |
| 4 | **转让群主一直是坏的** | 前端发 `{account_id}`、后端解析 `to_account_id` ⇒ 恒为 0 ⇒ 一律 403「无权转让或目标不是成员」 | 前端改发 `to_account_id` |
| 5 | **两人先后发同一张图，第二个人发不出去** | `ProbeImageBlobBySHA256` 只按 sha256 命中，把别人会话的 blob_id 返给自己，随后 `OwnerID != 我` 判 400「图片不存在或已过期」 | 探测条件加 `owner_id` + `conversation_key`（会话键可选） |
| 6 | **重试会发出两条一样的消息** | `sendText` 每次调用新生成 `client_msg_id`，服务端幂等键失效 | 失败保留 `client_msg_id`，重试复用同一个键；输入框内容不清空，横幅给「重试」 |

### 权限收口（安全修复，可独立先行）

历史实现里 `roomOperatorAllowed` 判 `owner || admin`，而 `role='admin'` **没有任何代码路径能赋值**，形成一段「当前不可达、一旦可达就能解散房间」的休眠授权：

- **解散房间**：`DissolveRoom` 在 store 层零校验，房管可解散整房且不可逆 → 新增 `DissolveRoomAsOwner`，owner 条件进 `UPDATE ... WHERE`；房主以外一律 403。站点管理员走原通道。
- **房管互踢**：`RemoveRoomMember` 的 SQL 只挡 `role <> 'owner'`，房管可移除另一个房管 → 目标为 `admin` 时要求操作者是房主（判定同时写在 handler 与 SQL，双层一致）。
- **转让**：经复核**本来就是安全的**（`Store.TransferRoom` 事务内 `SELECT owner_id FOR UPDATE` 后判 `*current != ownerID`），不改动，仅作为回归用例保留。
- 删除 `roomOperatorAllowed`，避免后续新接口再次误用它放大权限。

### 新增能力

- `PATCH /api/v1/rooms/{id}` 改群名（房主 / 站点管理员，1–32 字 + 敏感词 reject）：此前建房打错字只能解散重建。
- `PATCH /api/v1/friends/{id}` 好友备注名（`alias` 字段一直存在、列表与资料页一直显示，唯独没有编辑入口）：只改自己这一侧，≤32 字，空串即清除，备注不进搜索索引。
- 聊天页**时间分隔**（跨天或间隔 >5 分钟插入）、**草稿**（按会话键存 localStorage）、**发送失败重试**（幂等键固定）。
- 群成员点击进入资料页（可从群成员发起加好友 / 发消息）。

### 数据层

- **无迁移**。`friendships.alias` / `rooms.name` / `room_members.role` 均为既有列，本批不新增表结构；迁移 `0006` 仍留给 v0.9.0（忘记密码）。

### 验证

- 后端：`go build ./...` / `go vet ./...` / `go test ./...` 全绿（14 个包，含 httpapi 与 store）。
- 前端：`tsc --noEmit` 零错误；`vite build` 成功（120 modules，295.63 kB）。

### 回滚目标

- `releases/PREVIOUS` → v0.8.1 快照。本批无迁移、无新表、无协议破坏性变更（未新增 WS 事件类型），回滚 = 换回 v0.8.1 的二进制与前端 `dist`。
- 新增的两条 PATCH 接口在旧版本不存在，前端若未同步回滚会得到 404，属预期降级（表现为「改群名/备注失败」），不影响读写主链路。

## v0.8.1 — 2026-11-07

**性质：v0.8.0 上线后四项体验修复 + 敏感词替换策略补全（增量补丁，数据模型仅新增可空列，向后兼容）。**

### 修复（用户报告）
- **A · 新建聊天室即时入列**：创建聊天室后，房间立即出现在「微信」消息列表（仿微信 ChatsTab），不再要求先有人发言才显示；实时层新增 `upsertRoomConversation`，建房成功即 upsert 到会话栈栈顶。
- **B · 头像上传修复**：服务端 `readMultipartImage` 字段名由占位的 `image` 改为实际表单字段 `file`（此前报「缺少字段」的根因）；前端 `uploadAvatar` 先压缩到 256px 再上传，杜绝原图直传。
- **C · 管理后台敏感词页**：(1) 词条列表超长可纵向滚动查看全部；(2) 新增「替换为」输入框（仅 `replace` 类型显示），`replacement` 经 `TermInput / termRequest / viewTerm` 全链路打通；(3) 确认按钮生效（表单错误内联提示 + 成功反馈 banner + 即时重载）。
- **D · 全局滚动修复**：`styles.css` 的 `.main` / `.content` 增加 `min-height:0; overflow-y:auto`，超视口内容可滚动查看，不再被顶栏 / Tab 栏截断。

### 新增能力
- **敏感词 replace 类型「指定优先·留空随机」**：管理员可为 `replace` 词条配置 `replacement`（替换成什么词）；命中后优先用指定词原文替换（配置词非用户原文，仍满足明文零落库），`replacement` 留空则回退到原有随机掩码（长度钳制 2–8，regex 固定 4）。替换引擎 `sensitive.Term` / `compiledTerm` / `buildSnapshot` / `Replace()` 全链路消费 `replacement`；`store.LoadActiveTerms` 加载该列。

### 数据层
- 迁移 `0005_replacement.sql`：`sensitive_words` 新增 `replacement TEXT NOT NULL DEFAULT ''`（在线加列，向后兼容；v0.8.0 代码不读该列，回滚无副作用）。

### 验证
- 后端：`go build / vet / test ./...` 离线全绿（vendor 模式）；新增 2 个替换引擎单测（指定词精确替换 / 留空回退随机），原有 13 个纯逻辑用例继续通过。
- 前端：`tsc --noEmit` 零错误；`vite build` 成功。
- 全局一致性审查（IS_PASS: YES）。

### 回滚目标
- `releases/PREVIOUS` → v0.8.0 快照（0005 为新增可空列，向后兼容；回滚保留 DSN 与该列，v0.8.0 代码不读，无副作用）。

## v0.8.0 — 2026-11-07

**性质：IM 业务全量落地（好友 / 私聊 / 聊天室 / 图片 / 头像 / 敏感词后台 / 管理后台），消息采用服务端代持密钥加密落库。**

### 新增能力（对应 14 项用户需求）
- **加好友与搜索**：三通道搜索（账号 / 昵称 / 手机号，手机号走 AES-GCM 查重键等值查询，统一「未找到」文案防枚举）；好友申请 / 接受 / 拒绝 / 取消；好友列表（服务端存 relationships，跨设备同步）。
- **私聊 + 离线消息**：好友之间发消息；消息加密落库，对方离线时由 `message_deliveries` 按 (账号 × 设备) 记录送达状态，上线后服务端主动补推（同事务写入、`messages.id` 单调排序、客户端 `message_id` 幂等去重、ACK 幂等），不丢不重不乱序。
- **聊天室**：创建 / 列表 / 详情；邀请好友（需对方同意、任意成员可邀请）；房间消息补推只推成员 `joined_at` 之后、`left_at IS NULL` 的部分；房主可转让 / 解散、移除成员；退群后新消息不补推。
- **好友上线推送聊天室内容**：WebSocket 服务端→客户端推送消息 / 通知（friend_request / friend_accepted / room_invite / room_invite_accepted / muted / unmuted / soft_deleted / room_dissolved / room_member_removed），断线指数退避重连 + `sync_request` 续拉增量。
- **头像**：头像上传（前端压缩 → 服务端 EXIF 纠正 + 256 JPEG），三档尺寸复用组件；头像经 `fetch+Bearer→Blob→objectURL` 展示，卸载 `revokeObjectURL` 防泄漏。
- **图片消息**：图片上传（前端压缩 + XHR 进度 + iOS File 兼容 + SHA256 服务端幂等去重），服务端 AES-GCM 密文存对象存储 + 30 天 TTL（TTL 过期 / 清理 → 前端「图片已过期」占位）；二进制经 Blob 展示。
- **管理后台（按角色显隐）**：用户列表（approver 只读）；软删（`deleted_at` 标记、可恢复、会话吊销、搜索 / 列表不可见、关系历史保留）/ 恢复；彻底清除（硬删单事务：先删 `admin_audit` 相关行 → 再删账号 → 最后写 `admin_id=target_id=操作管理员` 的审计行；不能删自己 / 最后一个 admin；二次确认输入账号名）；禁言（全局 / 单房间，判定式到期自动解禁，无定时任务）；敏感词后台（CRUD + 实时预览 + 一键导入预置词库 280 条 6 类 + CSV 导入导出 + 词库改后热更新免重启 + 分类筛选）；操作日志（含合规解密查看历史消息 / 图片留痕）。
- **敏感词自动填充 + 随机替换**：预置 280 条通用运营治理词（6 类：辱骂 / 揽客导流 / 赌博诈骗 / 垃圾链接 / 隐私泄露样式 / 违禁品），**明确排除政治敏感词**；命中 `replace` 类后生成与归一化词长等长（钳制 2–8）的随机串替换，**原文零落库 / 日志 / 审计 / 预览**；`reject` 类仅用于用户名 / 昵称 / 房间名拒绝。

### 架构决策（用户拍板）
- **服务端代持密钥**：放弃私聊真 E2EE；消息 / 图片加密落库但服务端持 `DANGEROUS_MESSAGE_KEK`，可解密 → 替换敏感词 → 重加密，落库永远为密文、DB dump 搜不到明文。与 `DANGEROUS_PHONE_KEK` 不相等（相等即启动失败，错误不打印密钥）。
- **删除语义**：软删（可恢复）+ 硬删（级联不可恢复）都要。
- **隐私性质变更（v1.2 §9，逐字采用）**：服务器现在知道账号、手机号、好友图谱、头像、图片密文；**不再能宣称「服务器不知道我是谁、我和谁有关」**。这是产品定位决定的 trade-off，不是技术妥协。

### 数据层
- 迁移 `0004_im.sql`：扩展 `accounts`（`deleted_at` / `searchable_by_*`）、`admin_audit`（`target_id` 可空 + `detail` + action 扩展）、`sensitive_words`（`category` / `source` / `match_mode` / `priority` / `preset_key` / `created_by`）；新增 `devices` / `friendships` / `friend_requests` / `rooms` / `room_members` / `room_invitations` / `mutes` / `messages` / `message_deliveries` / `avatars` / `image_blobs` / `file_delete_queue`。全幂等，不改写 0001–0003。

### 前端
- React 18 + HashRouter（仅 5 顶层路由）+ Vite + 手写 CSS；「我」页二级页升级为 **useState 数组栈**（支持多级返回，仍非嵌套路由）；15 个二级页全部可达且无假按钮；三端响应式（手机单栏 / 平板双栏 / 电脑三栏）；微信绿 `#07C160` 保持；浅 / 深 / 跟随系统三档；危险态斜条纹（硬删确认）；隐私说明页逐字含新隐私性质表述。
- 零新增 npm 依赖；TS 类型与后端 `view` 包 json tag 逐字 snake_case 对齐；WS 帧 / notice 常量与后端 `ws` 包一致。

### 依赖
- 新增 `coder/websocket v1.8.15` + `disintegration/imaging v1.6.2` + `golang.org/x/image`，vendor 入库，Pi 离线 `go build -mod=vendor` 通过；无 stdlib 降级。

### 验证
- 后端：`go test ./...` + `go vet ./...` 离线全绿（vendor 模式）；QA 独立验证敏感词不落库、硬删事务顺序、KEK 分离校验均符合设计。
- 前端：`tsc --noEmit` 零错误；`vite build` 成功。
- 全局一致性审查（IS_PASS: YES）。

### 回滚目标
- `releases/PREVIOUS` → v0.7.0 快照（数据模型新增 0004 全为新增 / 扩展列，向后兼容；回滚保留 DSN 与 0004 表，v0.7.0 代码不读新列 / 表，无副作用）。

## v0.7.0 — 2026-11-07

**性质：「我」页完全微信化 + 后端资料能力对接（增量功能）。**

### 新增
- 「我」页按微信 iOS 重做：白底资料头（64px 头像 / 名字 / 微信号 / 右侧二维码图标 / ›）、3 组分组菜单（彩色扁平图标块 + 组间灰间隔）；移除角色徽章与裸露在页面下方的审批/设置角色面板。
- 四个二级页面（**页面栈 state**，未改嵌套路由）：个人信息、我的二维码、设置、管理工具，统一微信式返回箭头顶栏。
  - 个人信息：昵称 / 性别可编辑，用户名 / 角色 / 账号状态只读；头像为占位并诚实标注「后续版本开放」，不做假按钮。
  - 我的二维码：`GET /api/v1/me/qrcode` 真实数据 + `qrcode` 库真编码 SVG（可扫码），卡片固定白底保对比度。
  - 设置：修改密码、退出登录、外观三档（跟随系统 / 浅色 / 深色），localStorage 持久化 + 首帧无闪屏。
  - 管理工具：审批与设置角色移入此处，仅 admin / approver 按权限可见。
- 后端 `PATCH /api/v1/me/profile`：用 `json.RawMessage` 三态解析（未提供 / 显式清空 / 有值）；昵称去首尾空格 + Unicode 字符数 ≤32 + 敏感词 `reject` 复用注册链路；性别 `null/0/1/2` 对齐 DB CHECK。`store.UpdateProfile` 用白名单列名 + 参数化 SET + `RETURNING accountColumns`。
- `accountView` 补 `avatar_object`；`/me`、`/login`、`/admin/pending` 同步返回，所有响应仍经 `viewAccount` 脱敏。
- QA 独立新增 112 个边界用例（三态解析 / 类型错 / 长度 / 脱敏 / 前后端字段契约 / 主题 / 页面栈 / pgx nil→NULL），合计 **157 用例全绿**。

### 变更
- 主题实现从 CSS `@media (prefers-color-scheme)` 改为 JS 解析后写 `<html data-theme>`，以支持「强制浅色 / 强制深色」覆盖系统；浅色仍为默认，auto 仍跟随系统。
- 新增前端依赖 `qrcode@1.5.4` / `@types/qrcode@1.5.5`；**Go 侧零新增依赖、零新增迁移**（`avatar_object` / `gender` 在 0001 已存在）。

### 本轮明确不做（边界）
- 头像上传 F4（对象存储 / EXIF 三档 / TTL）、好友与私聊 M2、图片消息；其他 Tab 的 8 处「即将上线」占位 toast 为既有范围，非本轮引入。

### 已知遗留
- 昵称含 NUL / 控制字符会绕过校验，在 DB 层失败并返回 500，约定应为 400 `invalid_nickname`（QA F-1，下一轮修）。
- 前端 `maxLength={32}` 按 UTF-16 码元、后端按 Unicode rune，emoji 场景前端更严（QA F-2）。
- 二维码名片尚无「扫码加好友」消费端（M2）；敏感词 reject 链路与 `gender=NULL` 真实落库需部署后冒烟覆盖。

## v0.6.0 — 2026-11-07

**性质：仿微信界面全量重构（视觉 + 交互）。**

### 变更
- 引入微信绿 `#07C160` 主色；浅色主题默认 + 深色跟随系统（`prefers-color-scheme`）。
- 底部 Tab 换成微信实心图标，选中变绿（移除白袖章 marker 竖条）。
- 顶部导航栏按 Tab 定制：微信页「+」下拉菜单（发起群聊/添加朋友/扫一扫/建房）、通讯录页「添加朋友」、我页无标题栏（深色头像头）。
- 会话列表项/通讯录（搜索框 + 新的朋友 + 字母分组）组件 + 未读红点样式备好，数据待后端接入。
- 「我」页深色头像头 + 角色徽章 + 分组菜单；「发现」页微信风分组菜单。
- 认证页绿色主按钮 + 微信绿圆标，白袖章保留为登录页点缀、警笛保留为警示态。
- toast 提示组件。

### 验证
- `npm run typecheck` / `npm run build` ✅。

### 回滚目标
- `releases/PREVIOUS` → v0.5.1 快照。

## v0.5.1 — 2026-11-07

**性质：修复 v0.5.0 主界面布局 bug（底部 Tab 误排到右侧）。**

### 修复
- `styles.css`：`.app-shell` 默认 `flex-direction: column`（手机纵向：内容在上、底部 Tab 在下）；电脑端（≥1200px）才切 `flex-direction: row`（左侧竖条 + 右侧内容）。
- 底部 Tab 文字 `white-space: nowrap` 防换行。

### 验证
- `npm run build` ✅。

### 回滚目标
- `releases/PREVIOUS` → v0.5.0 快照。

## v0.5.0 — 2026-11-07

**性质：前端重构为 React + 仿微信四 Tab 界面（登录后从简陋主页升级为微信形态）。**

### 变更
- **前端技术栈**：原生 TS 单页 → **React 18 + React Router（HashRouter）**；Vite 加 `@vitejs/plugin-react`，TS 开 `jsx: react-jsx`。
- **仿微信四 Tab**：底部导航（微信/通讯录/发现/我）+ 电脑端（≥1200px）左侧竖条导航；三端响应式（手机单栏/平板双栏/电脑三栏，R16）。
- **「我」Tab 完整**：个人资料（头像/昵称/用户名/角色）、修改密码、退出登录、待审批面板（admin+approver）、设置角色（admin）。
- **认证视图迁移**：登录/注册/等待审批/首登改密迁到 React；改密页支持主动改密（非首登不显示强制提示）。
- **微信/通讯录/发现**：空态占位；发现 Tab 含扫一扫/建房菜单占位。
- 视觉：白袖章 → Tab 选中态 marker；警笛斜条纹 → 错误警示条（沿用）。

### 验证
- `npm run typecheck` ✅ / `npm run build` ✅（React bundle 179.6 KB，gzip 57.9 KB）。

### 回滚目标
- `releases/PREVIOUS` → v0.4.0 快照（后端无改动，数据模型一致；回滚即回到原生 TS 前端）。

## v0.4.0 — 2026-11-07

**性质：角色体系（admin / approver / user），支持管理员设置管理员与审批员。**

### 新增能力
- **角色**：`accounts.role`（admin / approver / user）；迁移 0003 将既有 `is_admin=true` 迁移为 `role='admin'`（`is_admin` 列保留但废弃，代码改读 `role`）。
- **设置角色**：`POST /api/v1/admin/set-role`（仅 admin），可把用户设为 admin / approver / user；**不能修改自己的角色**（防锁死，保证始终至少一名管理员）；写 `admin_audit` 留痕（`action` 扩展 `set_role`）。
- **审批权限分级**：`/admin/pending`、`/admin/review` 改为 admin + approver 均可；`disable`/`enable`（封禁/解封）仅 admin。
- **前端**：主页显示角色；审批面板对 admin + approver 可见；管理员面板新增「设置角色」表单。

### 验证
- `go build/test/vet` ✅；前端 `tsc --noEmit` ✅。

### 回滚目标
- `releases/PREVIOUS` → v0.3.2 快照（数据模型新增 `role` 列；回滚后该列保留但代码不读，无副作用）。

## v0.3.2 — 2026-11-07

**性质：会话有效期改为一年（默认 8760 小时），配合公网直通登录/注册页。**

### 变更
- `config.SessionTTL` 默认值 720（30 天）→ 8760（一年）；`DANGEROUS_SESSION_TTL_HOURS` 上限不变（8760）。
- 已注册登录用户一年内免重新登录：token 有效期一年，前端 `localStorage` 保留 token，页面加载自动走 `/me` 续会话。

### 配套（部署层，非代码）
- 移除 cpolar 隧道 HTTP Basic，公网 `https://dangerous.vip.cpolar.cn` 直达登录/注册页；准入改由「管理员审批」承担。

### 验证
- `go build/test/vet` ✅；部署后 `/healthz` 版本号切到 v0.3.2、公网首页返回登录页。

### 回滚目标
- `releases/PREVIOUS` → v0.3.1 快照（数据模型一致，仅默认值变更）。

## v0.3.1 — 2026-11-07

**性质：修复 session 鉴权的 JOIN 列歧义 bug（登录成功但带 token 调接口仍 401）。**

### 修复
- `store.GetAccountBySession` 用 `accountColumns`（无表前缀）做 `accounts JOIN sessions`，两表同名的 `id`、`created_at` 触发 Postgres「column reference is ambiguous」，查询报错 → 被当成「认证无效/已过期」返回 401。
- 新增 `accountColumnsAliased(alias)` 生成带 `a.` 前缀的列清单，JOIN 查询改用它；单表查询保持 `accountColumns` 不变。
- 补 `store/auth_test.go`：校验别名清单与原始清单列数/顺序一致、每列带前缀，防两处失同步回归。
- 该 bug 只有连真实库才暴露（store 层此前无集成测试、单测无 DB 覆盖不到），由端到端冒烟捕获。

### 验证
- `go build/test/vet` ✅；`/me`、`/admin/pending` 带 token 调用恢复 200。

### 回滚目标
- `releases/PREVIOUS` → v0.3.0 快照（含此 bug；数据模型一致，仅代码层修复）。

## v0.3.0 — 2026-11-07

**性质：实现认证与审批闭环（注册 → 管理员审批 → 登录），账号/会话/敏感词数据落 PostgreSQL。**

### 新增能力
- **注册**：必填用户名 / 密码 / 微信手机号，性别选填。用户名走六步归一化（NFKC → 去零宽 → 去分隔符 → 大小写折叠；简繁/谐音留待后续），归一化后做敏感词 `reject`（命中即拒绝注册），唯一索引建在归一化值上。
- **密码**：Argon2id 哈希，参数固化，验证用常数时间比较。
- **手机号**：`HKDF(KEK, phone)` 派生查重键（HMAC 形态）+ `AES-GCM` 密文存储；KEK 由环境变量注入，换 KEK 需重新加密历史密文。
- **审批状态机**：`pending → active / rejected`，`admin_audit` 留痕（谁在何时批准/拒绝、理由）。
- **登录/会话**：成功签发随机 Bearer token，落 `sessions` 表，TTL 可配；`/me` 返回脱敏视图。
- **管理员**：`/admin/pending`（列表，含手机号脱敏/明文可解密视图）、`/admin/approve`、`/admin/reject`；`SeedAdmin` 仅在库中无管理员时用环境变量注入创建（D21，首登强制改密）。
- **改密**：`/change-password`，管理员 seed 首登强制改密（`must_change_password`）。

### 数据层
- 迁移 `0002_auth.sql`：`accounts` 补列（`username_norm`、`phone_cipher`、`phone_hash`、`status`、`is_admin`、`must_change_password` 等）、新增 `sessions`、`sensitive_words`、`admin_audit`。
- `store/auth.go`：Account 读写、唯一冲突区分、状态流转 + 审计、pending 列表、session 增删查、reject 词加载、`SeedAdmin`。

### 前端
- 登录 / 注册 / 等待审批 / 首登改密 / 管理员审批面板（Dangerous 暗色 + 白袖章选中态 + 警笛警示条）。
- 所有外部数据走 `textContent` 写入防 XSS；token 存 `localStorage`，密码不落盘。

### 依赖
- 新增 `golang.org/x/crypto`（argon2）、`golang.org/x/text`（unicode/norm NFKC），`vendor/` 与 `go.sum` 已锁定，快照可离线编译。

### 回滚目标
- `releases/PREVIOUS` → v0.2.2 快照（无认证逻辑）。回滚后新表仍在（`0002` 为纯新增，幂等），不影响 v0.2.2 探针运行；数据层不自动降级。

## v0.2.2 — 2026-11-07

**性质：接入真实 PostgreSQL 17，端到端链路从「无数据库模式」切换为「连库模式」；文档与版本链同步。**

### 环境 / 部署（Pi 工作副本）
- 一次性提权安装 `postgresql-17` **17.11**（南京大学 trixie 源）；`listen_addresses='localhost'`，5432 仅 `127.0.0.1` / `::1`，未对外。
- 建 `dangerous` 角色与同名库；DSN 使用 48 位随机口令，只写入 `~/.config/dangerous/server.env`（`600 lingofstyle:lingofstyle`）。**口令不入库、不进快照、不进文档/日志/记忆**；提权脚本用完即删。
- 服务重启后 `/healthz` → `status=ok, database=up`、`/readyz` → 200；`0001_init.sql` 自动落表（`accounts` 11 列、`schema_migrations` 一条记录）。
- 公网暴露面未改动：nginx 8080 占位站、cpolar 固定域名 + Basic、公网 SSH 关闭、dashboard 关闭均复核通过。

### 验证
- `go build -mod=vendor ./...` / `go test ./...` / `go vet` ✅，`npm run typecheck` + `build` ✅
- 连库模式升级 → 回滚到 `PREVIOUS` → 恢复，`/healthz` 的 `version` 与 `database` 均正确跟随；迁移重复启动幂等（不重复写 `schema_migrations`）。
- `verify-release.sh` 当前与上一版均通过；快照内零凭据。

### 回滚目标
- `releases/PREVIOUS` → v0.2.1 快照（同样是可连库代码，回滚时保留 DSN 即可）。

## v0.2.1 — 2026-11-07

**性质：修复首次部署阻塞 bug + 补部署手册 + 真实演练升级/回滚。**

### 修复
- `deploy/sync-to-server.sh`：rsync 不会自动创建多级父目录，首次同步到新服务器报
  `mkdir ... failed: No such file or directory`。现在先 `ssh <target> mkdir -p -- <dest>`（显式关闭 ControlMaster 复用，避免非交互批量传输的假状态），再 rsync。
  **这类 bug 直接违反「快照可部署到其他服务器」的验收要求。**
- 部署手册 `deploy/PI-DEV.md` 新增：Pi 工具链、目录与软链约定、首次部署、升级、回滚、探针、公网暴露面边界。
- 记录一个操作坑：入口程序不解析 flag，`dangerous-server --help` 会**直接启动服务并阻塞**，冒烟测试不要用 `--help`，用 `curl /healthz`。

### 环境 / 部署（Pi 工作副本）
- v0.2.0 快照 302 文件同步到 `~/dangerous/releases/v0.2.0_20261107_005239/`，`go build -mod=vendor` 离线编译出 15M 二进制，`npm ci && npm run build` 完成。
- 用户级 `systemd --user` 单元运行服务（无需 root），`127.0.0.1:8081`：`active`，`/healthz` 返回 `v0.2.0 / database=disabled`，`/readyz` 200。
- 公网暴露面未改动：nginx 8080 占位站、cpolar 固定域名 + Basic、SSH 加固保持原状。

### 验证
- `bash -n deploy/*.sh` ✅ / `verify-release.sh` 当前与上一版均通过 ✅
- 升级：`current` 软链切到 v0.2.1 → 重启 → `/healthz` 的 `version` 为 v0.2.1 ✅
- 回滚：软链切回 v0.2.0 → 重启 → `version` 回到 v0.2.0 ✅，再切回 v0.2.1 ✅

### 回滚目标
- `releases/PREVIOUS` → v0.2.0 快照（可连库代码，未配 DSN 时以无数据库模式运行）。

## v0.2.0 — 2026-11-07

**性质：第一条端到端可运行链路**（Go ↔ PostgreSQL ↔ TS 前端），仍不含 IM 业务逻辑。

### 新增
- 后端接入 `pgx/v5`（v5.12.0）+ `pgxpool`：DSN 全由 `DANGEROUS_DB_DSN` 注入，池大小与探测超时可配且带边界回退。
- `internal/store`：**版本化迁移框架**，`//go:embed` 把 SQL 编译进二进制，DDL 与 `schema_migrations` 记录在同一事务内提交，幂等可重复执行；启动时自动跑。
- `0001_init.sql`：按 v1.2 建 `accounts`（`username_norm` 唯一索引、`account_status` 审批状态机、`phone_cipher` 密文列、昵称不加密、头像只存对象键）。
- **双探针**：`/healthz`（存活，DB 故障标记 `degraded` 仍 200）与 `/readyz`（就绪，DB down 返回 503），各带 `/api` 前缀供前端代理。
- 未配置 DSN 时以**无数据库模式**启动，方便在无 PG 的机器上先跑通链路。
- 前端状态页：展示版本 / Go 运行时 / 数据库 / 检查时间，15 秒轮询（页面隐藏跳过），`textContent` 写入防 XSS；告警态用警笛斜条纹。
- 单元测试：`internal/config`（默认值、非法数值回退、min/max 钳制、日志级别）与 `internal/httpapi`（探针状态码与响应体）。
- **依赖随快照离线可编译**：`server/go.sum` + `server/vendor/`（268 文件），目标机 `go build -mod=vendor` 无需外网。
- 部署资产：`make-release.sh` 的 MANIFEST 记录 `latest_migration` 与依赖锁清单；`verify-release.sh` 强制检查锁文件与迁移文件存在。

### 工具链 / 环境
- 树莓派 Debian 13 trixie aarch64 装齐 **Go 1.27.3 / Node 22.22.2 / npm 10.9.7**（用户级 `~/.local`），PATH 已持久化；PostgreSQL 17 由南京大学镜像提供 17.11。
- 公网暴露面不变：`127.0.0.1:8080` 占位站与 cpolar 隧道保持原状，新服务只监听 `127.0.0.1:8081`，PG 5432 仅本地。

### 验证
- 后端：`go build ./...` ✅ / `go test ./...`（config、httpapi）✅ / `go vet ./...` ✅ / `gofmt -l` 干净 ✅
- 前端：`npm run typecheck` ✅ / `npm run build` ✅
- 版本链：`CURRENT` → v0.2.0，`PREVIOUS` → v0.1.2，两版快照 SHA256 均通过，`rollback.sh` 可执行。

### 回滚目标
- `releases/PREVIOUS` → v0.1.2 快照（纯骨架、不连库）。数据层：`0001_init.sql` 为纯新增，回退到 v0.1.2 时多余的表不影响旧代码运行。

## v0.1.2 — 2026-11-07

**性质：依赖锁与可构建性补齐**，仍不含业务逻辑。

### 新增 / 修复
- 提交 `web/package-lock.json`，快照从此可 `npm ci` 离线复现前端依赖。
- 修 `web/src/main.ts` 的 TS18047（异步闭包丢失空值收窄），`npm run typecheck` 与 `npm run build` 均通过。
- 本机安装 Go 1.27.3（用户级 `~/.local/go`），`server/` 的 `go build ./...` 通过；PATH 写入 `~/.zshrc`。
- 新增 `deploy/TOOLCHAIN.md`：登记各环境工具链版本、构建命令与 bash 3.2 踩坑。

### 验证
- 后端：`go build ./...` ✅
- 前端：`npm run typecheck` ✅ / `npm run build`（Vite 6.4.5）✅
- 回滚链：`PREVIOUS` 指向 v0.1.1，两份快照 SHA256 均通过。

### 回滚目标
- `releases/PREVIOUS` → v0.1.1 快照。

## v0.1.1 — 2026-11-07

**性质：回滚链演练 / 工程约束补齐**，仍不含业务逻辑。

### 变更
- `web/package.json` 增加 `engines`（Node ≥22 / npm ≥10），与开发机实测版本对齐。
- 演练发布链路：确认 `make-release.sh` 把 v0.1.0 快照降级为 `PREVIOUS`，
  `rollback.sh` 能定位并校验上一版，两份快照的 SHA256 均通过。

### 回滚目标
- `releases/PREVIOUS` → v0.1.0 快照，可整体部署回上一版。

## v0.1.0 — 2026-11-07

**性质：工程骨架 / 基线版本**，不含任何 v1.2 业务逻辑。

### 新增
- 建立源码仓库，落位 `/Users/qclaw/workspace/其他文档/聊天软件项目/dangerous-src/`，本机为唯一权威副本。
- 后端骨架：Go 1.26，健康检查 `GET /healthz` 与 `GET /api/healthz`、优雅退出、环境变量配置。
- 前端骨架：TypeScript + Vite，暗色占位页（白袖章竖条呼应 UI 规范）、`/api` 代理。
- Protobuf 契约占位：`proto/api/v1/common.proto`。
- 部署模板：`server.env.example` / `nginx.conf.example` / `dangerous.service.example`，凭据全部外置。
- **版本与回滚机制**：`make-release.sh`（tag + 自包含快照 + MANIFEST/SHA256SUMS + CURRENT/PREVIOUS）、
  `rollback.sh`、`verify-release.sh`、`sync-to-server.sh`、`ROLLBACK.md`。

### 约束
- 纯讨论模式硬约束于本版本整体解除，开始允许实现代码；但本版本仍只落骨架，不实现业务。
- 凭据不入库；`releases/` 为本机派生物，不进 Git，可由任一 tag 重建。

### 回滚目标
- 上一版本：无（基线）。下一版本发布后，`releases/PREVIOUS` 将指向本版本快照。
