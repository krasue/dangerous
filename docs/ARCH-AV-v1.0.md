# 架构设计：语音消息 + 1v1 语音通话 + 1v1 视频通话

> 项目：**危险**（Dangerous）　目标版本：`v0.39.0`　迁移：`0037`
> 上游文档：`docs/PRD-AV-v1.0.md`（**定稿版，与本文同批提交 = 唯一权威**）
> ⚠️ 引用 PRD 一律用**章节号**，不要用"现行 N 行"——PRD 在定稿过程中改过四轮行数
> （759→777→783→788），用行数做锚点必然对不上。
> 撰写：高见远（架构）　修订：2026-11-12 **第 4 版（对齐 PRD 定稿，含四条实现级补充）**：
> §8.4 冻结为**单一路径 + 麦克风前置 / 摄像头后置**；§9 冲突清单已全部回写收敛；
> 本版新增 **D1 流水线可重跑（§2.8.4）/ D2 跨节点忙与定案优先级（§2.3）/
> D3 45s 用本机时钟（§2.4）/ D4 ICE 候选批量（§2.6.1，P0）**。
> 状态：**定稿**
>
> 本文件只写「怎么建」，不写完整实现代码。DDL 草案、信令 schema、接口契约、
> 函数签名为准；`.go` / `.tsx` 的具体实现由工程师完成。
>
> **口径纪律（重要）**：凡本文与聊天记录冲突，以 **PRD 现行正文**为准；
> 本文与 PRD 仍冲突的，一律列在 §9「PRD 内部矛盾 / PRD × 代码冲突」里，
> **不自行拍板**，报主理人改文档。
>
> **阅读顺序建议**：先看 §1 结论表，再看 §2.2（outbox 为什么不能用）与
> **§2.8～§2.10（能力模型 / 单路径媒体时序 / 媒体释放，本次修订变化最大的三节）**，
> 最后按 §7 的任务逐条落。

---

## 1. 结论摘要（先看这个）

| # | 判断 | 一句话理由 |
|---|---|---|
| **J1** | **通话信令不复用 fedsync outbox**，改用同步的 S2S RPC | outbox 是「本地成功、送达是后台的事」，而呼叫**没有「本地成功」**这个状态：拿不到对端「有人振铃了」的同步答复，就必然产生幽灵呼叫。详见 §2.2（**PRD §11.3 已同步改为同步 S2S RPC，两侧一致**） |
| **J2** | 跨节点信令走**「投递即鉴权」扇出**：主叫节点把 invite 并行投给所有可达邻居，哪台机器上有目标账号的在线设备，哪台投递成功并回执 | 这是现有 `allPeerNodes()` 广播哲学的延续（v0.32.0 起消息就不再按 `home_node` 定向）。**全程不查 `home_node`**，异地登录天然成立 |
| **J3** | 通话**状态只在内存**（每节点一个 `Registry`），**只在终结时落一行** `call_sessions` | 通话状态活不到 45 秒以外，落表只带来 UPDATE 抖动与「重启后残留幽灵会话」。单行终结写入 = 没有孤儿行，不需要清理未完成呼叫 |
| **J4** | 服务端 45s 定时器 = 主叫节点上的 `time.AfterFunc`。**「重启即作废」可接受**，且因为 J3 不会留下脏数据 | 详见 §2.4 |
| **J5** | 语音消息 blob **完全复用图片通道**：同一张 `image_blobs` 表、同一个 `crypto.ImageAAD`、同一条 `GET /images/{blob_id}` 下载路由、同一个 30 天 TTL 清理器 | 换 AAD 会同时打断三条既有路径（TTL 清理、跨节点懒拉、字节后台补齐）。复用 = 零改动继承四套机制。详见 §2.5 |
| **J6** | 网络选路：**单个 `RTCPeerConnection` + `iceTransportPolicy:'all'`**，直连优先由 ICE 候选优先级天然保证；`relay_used` / `relay_bytes_*` 由 `getStats()` 的实际选中候选对判定上报 | 不做「先 STUN 失败再重建 PC」的两段式：多花 5–10s、多一套失败态，换不来带宽收益（relay 候选只占分配不占流量） |
| **J7** | **通话记录提示条不新增 `kind='system'` 消息行**，改为服务端 `/calls/sessions` 派生 + 前端按时间合并 | 代码库里 `kind='system'` 是**只被引用、从未写入**的僵尸取值（见 §9.2 X2）。硬塞 system 消息要动 `message_deliveries`（未读数）、outbox 白名单、history 分页四处核心路径 |
| **J8** | **能力 = 三个维度各自独立结论**，每个 `{kind, reasonCode, text, reason, contextDetail}`。`kind` 只有 **4 个 + 1 个隐藏**（`ok`/`degrade`/`retry`/`no`/hidden），原因码 **14 项** | 布尔值必然错一半；三态覆盖不了 `degrade`（想通但不想露脸）与 `retry`（关掉占用软件就能好）。详见 §2.8 |
| **J9** | **群成员关系判在本机目录上**（`room_members` 已整份复制），主叫节点单点授权；被叫节点**不再二次授权** | 被叫节点的副本可能落后一轮，二次授权会把「刚拉进群就能打电话」变成 403，而通话**没有重试语义**（不像消息有 directory_pending 可重试） |
| **J10** | **零新依赖**（前端不加任何 npm 包，后端不加任何 Go module） | 全部能力由 WebRTC 原生 API + 现有 `crypto` / `media` / `ws` / `federation` 承担。详见 §3 |
| **J11** | **能力判定是「四步流水线」**（事实采集 → 单维度定码 → 微信叠加 → 跨维度校验），**顺序不可调换**，集中在 `useAvCapability()` 内部执行，且**可重跑**（见 J17） | `degrade` 不是独立状态，是「视频不可用 **且** 语音可用」的联合结论。散到各调用点必漏第 ④ 步，漏掉的表现正是「按钮显示可用、点下去失败」。详见 §2.8.4 |
| **J12** | **媒体解析是单路径，麦克风前置、摄像头后置**：`preparing` 本地态**只申请 `{audio}`** → 拿到麦克风才发 `invite{media_type}` → 之后（`calling` 期间、45s 计时同时在跑）再申请 `{video}`。**`preparing` 是唯一不由信令驱动的状态** | PRD §8.4 冻结口径。**结构性保证 vs 补偿逻辑**：麦克风是通话的必要条件、摄像头不是。只把必要条件当前置闸门，就同时拿到「幽灵呼叫 = 0」（麦克风不可用时**根本不发 invite**）与「对方立刻响」（摄像头不阻塞信令）。历史上翻过的方向——P/Q 双路径、双前置、双后置——**都不作数**，详见 §2.9 |
| **J13** | **媒体释放收敛成单点 `releaseMedia()`**，**8 个出口全部经过它**：`preparing` 取消 / 准备 30s 超时 / 麦克风不可用 / **`invite` 发送失败** / `rejected` / `missed` / `failed` / `ended` | 媒体在 `preparing` 就已获取，**即使从未接通麦克风也已开着**。八个分支各写一次 `track.stop()` 必漏，漏掉的现象是「无人通话时麦克风指示灯长亮」——对隐私定位的产品，信任损伤不可逆。其中最容易漏的是「`invite` 发送失败」（WS 断线/服务端报错：媒体已在手、呼叫没发出去）。详见 §2.10 |
| **J14** | **权限（能不能呼）与能力（技术上能不能）严格分离**：范围外**隐藏入口**，`reasonCode` 只描述能力与环境，**绝不复用** | 混在一起后，排障永远无法回答「是设备不行，还是关系不行」；且会出现「探测说支持、按钮却没了」的矛盾。详见 §2.8.7 |
| **J15** | **安全上下文只用 `window.isSecureContext` 判**，三态细分（`secure` / `cert_untrusted` / `insecure_http`），且**排在任何 `mediaDevices` 存在性判断之前** | 点「继续访问」绕过证书警告时 `location.protocol` 仍是 `'https:'` 而 `isSecureContext` 是 `false`。判错会把「证书问题」误报成「浏览器不支持 WebRTC」，进而砍掉整个微信分支。详见 §2.8.3 |
| **J16** | **跨节点 RPC 的具体形态 = `federation.Client.doWith` 签名同步 POST**，逐节点 2.0s / 总预算 2.5s / 并行扇出 / 失败不重试不入队。**不是长连接，也不是"复用节点间 WS"** | 仓库里**没有 node↔node 的 WS**（`grep -rli websocket server/internal/` 只命中 5 个客户端接入文件），"复用"实为从零建第三套机制；且 WS 断开分不清「没收到」与「回包丢了」，而一次性 POST 的超时语义**天然等于没送到**。详见 §2.2 末 |
| **J17** | **能力流水线必须可重跑**（`Facts` 是可订阅 store，不是常量快照），三个触发点各自 patch 后**整条重跑 ②→③→④** | PRD §9.3.2 要求「结果回来后立刻重跑并刷新入口，不允许先显示可用之后静默不更新」。写成"一次跑完"在 WebKit 上**必然**复现该缺陷，而且看起来像偶发（只在首次点视频后出现）。详见 §2.8.4 |
| **J18** | **跨节点定案优先级**：任一 `result='delivered'` → `ringing` **＞** 任一 `result='busy'` → `busy` **＞** 全部 `not_here` → `peer_offline`；被叫节点**先查设备再判忙**，被叫设备本地忙**必须上行 `reject{reason:'busy'}`** | 先判 busy 会把「手机在通话、平板空闲」判成 `busy`，**丢掉一通本可接通的电话**；静默忽略 busy 则让主叫白等 45s 拿到 `missed` 而不是 `busy`（PRD T8）——**状态机语义错误，不是体验问题**。详见 §2.3 / §5.3 ⑦ |
| **J21** | **服务端 `state` 是闭集三值** `ringing`/`connected`/`ended`；`canceled` **只属于 `result`**。双设备竞态那条是 `state:'ended', result:'canceled', reason:'answered_elsewhere'` | 给 `state` 加第四值，客户端解析就多一个分支，而它**只在双设备竞态下走到**——最不容易被测到的一支，最不该给它独立语义。本文 v1 草稿在 §2.3 写错过一次，已加显式禁令 |
| **J19** | **45s 的 `RingAt` 用控制器本机时钟**（收到 delivered 回执那一刻），**不采信对端回传时间戳**；落库 `started_at` 用同一个值 | n0 是树莓派、**无 RTC**，跨节点时钟偏差可到秒级。用对端时间会让超时变成「45s ± 未知偏差」，提前触发即**误判无人接听**。项目已在此坑踩过一次。详见 §2.4 |
| **J20** | **ICE 候选必须批量上行**（满 3 条或 200ms 先到者 flush，`icegatheringstate==='complete'` 强制 flush），帧里 `candidates` **永远是数组**，服务端原样透传 | PRD P0-05④ 的验收是「跨节点建连 **+1.5s** 以内」。逐条上行是 10–20 次 S2S 请求，**单这一项就能撞穿指标**；批量后每端 2–4 次。这不是优化，是达标的最小改造。详见 §2.6.1 |

---

## 2. 实现方案总览

### 2.1 分层与模块

```
┌──────────────────────── 浏览器（web/src/av/）────────────────────────┐
│ ── 能力·事实层（只产出事实，不做任何产品决策）──────────────────────│
│  probe.ts       probeA(零副作用) / probeB(canary，仅用户意图触发)     │
│                 → Facts：三份原始事实，互不合并、互不覆盖              │
│ ── 能力·决策层（把事实变成 kind + reasonCode + 文案）────────────────│
│  pipeline.ts    四步流水线 ①事实 → ②单维度定码 → ③微信叠加 → ④跨维度  │
│  wechat.ts      AV_WECHAT_BRANCH 常量（真机实测后只改这一处）          │
│  useAvCapability.ts  唯一入口 hook：三维度各出一个 AvCapability        │
│ ── 媒体（唯一获取/释放单点）────────────────────────────────────────│
│  media.ts       acquireMic / acquireCamera / canaryMic / releaseMedia() │
│ ── 通话本体 ────────────────────────────────────────────────────────│
│  recorder.ts    MediaRecorder 封装 + MIME 运行时探测                  │
│  player.ts      单例 <audio>，全局同时只播一条                        │
│  webrtc.ts      PeerSession（PC / getStats→relay_used；渲染以轨道为准）│
│  signal.ts      上行 REST + 下行帧类型定义                            │
│  callMachine.ts 客户端状态机（PRD §7 的 10 态，含本地态 preparing）    │
│  CallProvider.tsx  唯一持有通话状态 + 帧分发 + 媒体生命周期           │
│  CallOverlay.tsx   portal→document.body 的全屏覆盖层（来电/通话同组件）│
└──────────────────────────────┬───────────────────────────────────────┘
                               │ 上行 REST（带同步裁决）
                               │ 下行 WS 帧 call.*（推送）
┌──────────────────────────────▼───────────────────────────────────────┐
│ httpapi/calls.go        客户端入口：发起 / 上行信令 / 通话记录          │
│ httpapi/av_config.go    GET /av/config：功能开关 + 短期 TURN 凭证       │
│ httpapi/voices.go       POST /voices：语音密文上传（复用图片管线）      │
│ httpapi/admin_calls.go  中继用量只读聚合（Q8：只记录不拦截）            │
│ httpapi/federation_call.go   S2S 入站：/federation/call/signal        │
├──────────────────────────────────────────────────────────────────────┤
│ internal/avcall/         ★ 新包：与 httpapi 无反向依赖                │
│   registry.go   每节点内存登记表（谁在通话中 / 活跃会话）              │
│   session.go    Session 结构与合法迁移表                              │
│   service.go    编排：invite 扇出 / 上行分流 / 45s 定时器 / 终结落库    │
│   deliver.go    投递抽象（本地 Hub / 远端 S2S），两个实现一个接口      │
│   turn.go       coturn `use-auth-secret` 短期凭证（HMAC-SHA1）        │
│   sweeper.go    30 天 TTL 清理循环                                    │
├──────────────────────────────────────────────────────────────────────┤
│ store/calls.go    call_sessions 读写 + 聚合 + TTL 删除                │
│ store/messages.go duration_ms 列；store/rooms.go ShareActiveRoom()    │
│ fedsync/outbox.go outboundKindFor 放行 voice；pushMessage 带时长       │
│ federation/       PushMessage.DurationMS；CallSignal 结构与 S2S 方法   │
│ ws/frame.go       call.* 帧类型 + data 结构体                         │
└──────────────────────────────────────────────────────────────────────┘
```

**为什么把编排放进独立 `internal/avcall` 而不是塞进 `httpapi`**：45s 定时器、扇出、
登记表都是**长生命周期状态**，放在 handler 里就只能靠包级变量；而且 S2S 入站
（`httpapi`）与出站（`fedsync` 同层）都要用同一份编排。`avcall` 只依赖
`store` / `ws` / `federation` / `config`，不依赖 `httpapi`，无环。

**为什么前端把 `probe` 与 `pipeline` 拆成两个文件**：这不是分层洁癖，是因为两者
**混在一起会必然写错**。探测页只允许输出事实（`ok` / `perm_denied_*` /
`no_*_device` / `canary_fake_success` / `unsupported_api` / `insecure_context` /
`negotiation_unavailable`），**`wechat_blocked` 是应用层的产品结论，探测页测不出来**。
一旦让 `probe()` 里出现 A/B 分支，就会出现「探测页显示 ok、线上按钮被隐藏」这种
永远对不上的两套结论。同理，`degrade` 是**跨维度**的联合结论，只能在
`pipeline.ts` 的第 ④ 步算出来，写在 `probe()` 里必然漏（见 §2.8）。

### 2.2 ★ 关键判断一：呼叫信令**不能**走 fedsync outbox

这是本设计最重要的一个判断，逐条对比语义而不是凭直觉。

#### outbox 的设计前提（摘自 `fedsync/outbox.go` 文件头与实现）

| 属性 | 实际值 | 对「呼叫」意味着什么 |
|---|---|---|
| 语义 | 「本地成功即成功，送达是后台的事，失败退避重试，最终一致」 | 呼叫**没有「本地成功」**。用户盯着「正在呼叫…」，此时唯一有意义的事实是「对端设备开始振铃了」，而这只有对端节点能回答 |
| 节奏 | `outboxTick=2s`，另有 `NudgeOutbox` 入队即发 | 好路径上单跳 ≈ 50–200ms，可接受；但**首次发送的同步 HTTP 超时是 25s**，且同节点组内**串行** |
| 重试 | `backoff 1s,2s,4s…`，上限 5min，`maxDirectoryPendingAttempts=20`（≈1h 后回收） | 一个 45 秒就过期的事件，允许它在 1 小时内被重发 **20 次**。t+50s 到达的 `invite` 会让被叫响铃，而主叫侧早已进 `missed` 终态 —— **一次呼叫两个终态** |
| 判死 | 非可重试 4xx（除 `directory_pending`）→ 立刻判死并留 ERROR | 想落地"过期即弃"，必须给 outbox 加 per-item TTL 列 + 改 `ListDueOutbox` / `dispatchOne` / `MarkOutboxDead` 三处 |
| 顺序 | 按节点分组、**组内按 id 严格串行** | 一个卡死的对端占住 25s，同组后面的文本消息一起等。把通话帧塞进这条队列，等于用「电话」的故障拖累「文字」 |
| 粒度 | 一行一个持久任务 | ICE 候选天然是 10–20 个瞬时快照，全部变成持久行 + 每行一次 S2S POST + 一份清理负担 |

#### 结论

**outbox 不承载呼叫信令。** 三条硬理由，按重要性排序：

1. **它拿不回同步裁决。** PRD G3 红线「幽灵呼叫 = 0」要求：拦截必须发生在发
   `call.invite` 之前，而这需要一次同步问答（对端在不在线 / 忙不忙）。outbox
   是「投出去就不管」，两者在语义上不兼容。
2. **它的过期语义是错的。** 45s TTL vs 1h 重试窗口。要改就得动共享派发器，
   而派发器是所有跨节点消息、好友事件、撤回的唯一通道 —— 为音视频一个功能
   给它加 TTL 分支，故障半径覆盖全站。
3. **它会把通话故障传染给文字。** 组内串行 + 25s 首次超时。

#### 那跨节点信令用什么

**同步的、不落盘的、不重试的 S2S RPC**，跑在**已有的签名通道**上
（`federation.Client.doWith` + `SignS2S` + `authenticateS2S`，与
`SendNotice` 完全同类）：

- 端到端 2.5s 预算，逐节点 2.0s。**拿不到回执就是没送到**，不猜。
- 一次失败不重试、不入队、不落盘。用户看到的是可读原因 + 「重试」按钮
  （PRD D6：同一 `call_id` 最多重试 2 次）。
- **不新增第三套机制**：签名、nonce 防重放、清单解析、`PeerAPI` 覆盖表、
  吊销校验全部复用（`authenticateS2S` / `fedAPIToNode`）。新增的只有一个
  URL path 和两个 Go struct。

#### 为什么不是「复用两节点间的 WS」，也不是「独立长连接」

> **本节关闭 PRD §15 原 Open Question ①。** 那条问题给的两个候选**都不成立**，
> 结论已回写 PRD §15.1；这里是论证，防止后来人重新提这个方案。

1. **「复用两节点间既有 WS」的前提是假的。** 仓库里**没有 node↔node 的 WS**。
   `grep -rli websocket server/internal/` 只命中 5 个文件：
   `httpapi/ws.go`、`ws/server.go`、`ws/hub.go`、`ws/frame.go`、`ws/server_test.go`
   —— 全部是**客户端接入**通道（`ws/ticket.go` 是它的鉴权环节：一次性票据
   `?ticket=`，30s TTL、单次消费，文件里没有 "websocket" 这个词所以不在命中里）。
   节点之间**从来没有长连接**，所以"复用"实际上等于从零建第三套机制，一点都不省。
2. **独立长连接要付的代价，正好落在呼叫最不能容忍的地方。** 建一套 node↔node
   长连接要同时解决：dial 超时、重连退避、心跳与半开检测、请求-响应
   `pending map`、重放防护。更要命的是**语义**：WS 断开时分不清「对端没收到」
   还是「对端收到了但回包丢了」——这两件事对呼叫的处理是**相反**的（前者报
   `failed`，后者该继续等 `accept`）。一次性 POST 的超时语义**天然等于
   「没送到」**，不需要推断，这是决定性的。

**定案：`federation.Client.doWith` 签名同步 POST**（与 `SendNotice` 同层），
逐节点 2.0s / 总预算 2.5s / 并行扇出 / 失败不重试不入队。

> **诚实交代代价**：n0 的 cpolar 隧道抖动时，跨节点呼叫会**立即失败**而不是
> 「晚 30 秒接通」。这是正确的取舍 —— 没有人需要 30 秒后才响的来电。
> 「隧道断了」与「人不在线」对呼叫是同一个产品结局（打不通），只是错误码
> 不同（`node_unreachable` / `peer_offline`），便于排查。

### 2.3 ★ 关键判断二：跨节点投递 = 扇出 + 「投递即鉴权」

**不查 `home_node`**（铁律 7）。沿用 v0.32.0 的做法：不猜「人住在哪台」，而是
问「谁的设备连在哪台」。而设备在线表 `ws.Hub.byAccount` 是**每节点内存**的，
所以只能靠扇出问出来。

```
主叫 POST /calls  ──►  主叫节点（控制器）
                        ├─ 本机有被叫的**可振铃设备**（在线 − 占线）？ → 本地振铃，直接定案
                        └─ 否则并行 POST 所有可达邻居 /federation/call/signal
                              （mode=ring, timeout=2.5s）
                              每台回 {result, devices:[]}（契约见 §5.3 ⑦）
                        ├─ 任一 result=delivered → 定案：ringing，记下 peer_node
                        ├─ 否则任一 result=busy  → 定案：busy（不要再等 45s）
                        └─ 全部 not_here         → 定案：peer_offline（**一个字节的 invite 都没发出去**）
```

`可振铃设备 = 该账号在本节点的在线设备 − 正在通话的设备`，减法是**设备级**的，
详见下面「`busy` 的定义」一节。**不是「账号在通话中就整台机器不可达」。**

#### 定案优先级（**顺序不可调换**）

三个候选定案结果之间是**优先级**关系，不是互斥判断，先判哪个决定了对端体验：

| 顺序 | 条件 | 定案 | 为什么必须排在这个位置 |
|---|---|---|---|
| 1 | **任一节点** `result='delivered'` | `ringing`，并记下 `peer_node` | 多设备下必然出现「手机在通话、平板空闲」：只要**一台**设备真的响起来了，就必须让主叫进入 `ringing` |
| 2 | 否则**任一节点** `result='busy'` | `busy`（下行 `call.state{state:'ended', result:'busy'}`，PRD T8） | 主叫应立即看到「对方正在通话中」，而不是白等 45 秒后收到 `missed` |
| 3 | 全部 `result='not_here'` | `peer_offline` | 没有任何设备在线 |

**拒绝判据合并，日志字段保留**（这两件事要分开做，混在一起就会删错东西）：

- 第 3 档的判据**只有一条**：`peer_offline`。**不要**写成
  `matched_nodes == 0 && peer_offline` —— 那个前置条件是**冗余的**，
  因为能让流程走到第 3 档的情形本身就蕴含 `!delivered`。
- ⚠️ 但**不要说这两个条件「等价」**：某节点认识这个人、只是设备全占线 →
  `matched_nodes > 0` 却 `!delivered`。所以 `matched_nodes == 0` 是
  `!delivered` 的**真子集**。按「等价」去合并的下一个人，顺手就会把
  `matched_nodes` 整个删掉。
- `matched_nodes` **保留为日志字段**（`ring-outcome` 那条 Info 日志里逐节点带
  「回了什么 + 命中几台设备」）。理由：它在**拒绝决策**上与 `peer_offline`
  同值，在**排障**上不同值 —— 「没有任何节点认识这个人」和「认识但设备全占线」
  是两件完全不同的事，用户动作也不同（重试没用 vs 等一会儿再打）。
  **判据合并、字段保留，两头都拿到。**

#### `busy` 的定义：**设备级结论的聚合，不是账号级前置判定**

> 一个被叫节点回 `result='busy'` **当且仅当**：`devices`（本机该账号的在线设备）
> **非空**，**且全部**这些设备都已处于活跃通话中。

这句是**条件式定义**，不是步骤顺序——**顺序式描述会诱导实现者写成账号级短路**，
而账号级短路一定是错的（见下方反例）。

实现上是**一次集合减法**，五步，但第 3 步是「减」不是「短路」：

> **本段表达的事实**：判断一个账号忙不忙，是**逐台设备**问「这台是不是已经在通话里」，
> 只要还剩一台空闲就必须尝试投递；只有在**所有在线设备都在忙**时才回忙。

```
① devices = Hub.OnlineDevices(该账号)            // 本机在线设备
② devices 为空                              → not_here
③ 若 Busy(该账号) 命中：从 devices 中减去该账号那一侧的占线设备
   （设备清单来自 Registry 那张会话里的 CallerDevices / CalleeDevices，不用新结构）
④ 剩余非空                                  → 逐个推 invite → delivered + 实际送达的 devices
⑤ devices 非空但剩余为空（全占线）           → busy
```

**🔴 写成 `if Busy(accountID) { return busy }` 就是错的**——那是账号级短路，
恰好跳过了第 ③ 步的减法。这一步是本节的核心，不是可选优化。

**为什么必须设备级：两个拓扑必须同结论**

| 拓扑 | 正确结论 | 账号级短路会得到 |
|---|---|---|
| B 的 d1 在 n1 通话中、d2 空闲在 n2 | n2 回 `delivered` → `ringing` | `ringing`（碰巧对，因为 n2 不知道 d1 在通话） |
| B 的 d1、d2 **都在 n1**，d1 在通话 | n1 回 `delivered`（推给 d2）→ `ringing` | **`busy`** ❌ |

同一件事实（「B 有一台设备空闲」）经不同节点回答得到**相反结论**。
而「挪一下判忙和查设备的先后」**修不掉这个 bug**——根因是判据粒度，不是语句顺序。

**产品语义（已拍）：设备级可达性，不做账号级阻断。** 三条理由：

1. **服务端跨节点做不到可靠阻断。** 忙表是**每节点内存**的，n2 永远不知道 d1 在 n1 通话。
   给一个不可靠的阻断，结果就是「有时 busy 有时响」——**不确定的怪行为比确定的怪行为更糟**。
2. **漏接在 IM 里是重罪**，重复响是可自救的。
3. 设备级过滤后两个拓扑结论一致，这是唯一能拿出来的**确定性**。

**代价与兜底**：同一个人可以在两台设备上同时接两通电话。服务端**不做账号级阻断**，
改由**知道真相的那一端**（客户端）兜底：

> **客户端硬性行为**：本地正处于通话中时收到 `call.invite`，
> **自动上行 `reject{reason:'busy'}`，且不弹来电界面、不响铃、不生成通知**。
> 这条不是新功能，是把「一个人不能同时打两通电话」这条常识放到有完整本地状态的那一端执行。
> 服务端只保证「有设备能响就投递」，**能不能接由设备自己回答**。
>
> 两条附带要求：① 用户**察觉不到**这次拒接（没有界面、没有 toast），否则等于把
> 服务端的不可靠判断换成了客户端的打扰；② 上行必须真的发出去——
> 静默忽略会让主叫走「45s 无人接听 → `missed`」，**白等 45 秒还拿到错误终态**。
> `reject{reason:'busy'}` 由控制器映射为**终态帧** `call.state{state:'ended', result:'busy'}`，
> 落库是 `result='busy'`，**不是 `rejected`**（拒接与忙在统计上是两件事）。
> ⚠️ 不存在 `call.busy` 这条帧（常量留着，但全链路没有生产者，见 §5.2「生产者表」）。

> **为什么"查通话会话表"不可行**：PRD D8 的措辞是「查会话表判忙」，但本设计
> **只在终结时落库一行**（§2.4），通话进行中表里没有行；跨节点更没有全局视图。
> 忙状态只能靠**在线的那个节点自己回答**，这正是 `result='busy'` 必须出现在
> S2S 裁决里的原因（而不是控制器去查表）。

`peer_node` 是**投递时观测到的、不是查出来的**：谁回了 `result='delivered'`，谁就是
这通话的对端节点，通话期间所有下行帧都钉到它。这与 `home_node` 的区别正是
铁律 7 要求的：异地登录时 `home_node` 是错的，而观测到的连接节点永远是对的。

**被叫节点在 S2S 侧只做四件事**：① 校验签名（`authenticateS2S`，机器可信）；
② 算「可振铃设备」= 在线 − 占线（设备级减法，见上）；③ 有则逐个推 `invite`
并回 `delivered`；④ 一台都没有才回 `not_here`／全占线才回 `busy`。
**不做好友/群成员二次授权**（J9）。真正的授权在主叫节点完成，
那里有人际关系的完整本地副本。

**多设备**：扇出会把被叫在所有节点的所有在线设备一起振铃（这是对的：否则
「手机响了、笔记本的来电界面永远接不通」）。首个 `accept` 通过 CAS 抢占，
控制器随后向**其余设备**逐个推 `call.state{state:'ended', result:'canceled', reason:'answered_elsewhere'}`。

### 2.4 ★ 关键判断三：状态只在内存，终结才落库

**服务端只有 3 个状态**，PRD §7 的 10 个状态（含本地态 `preparing`）是**客户端**状态机
—— 其中 `preparing` **对服务端完全不可见**（不发信令、不写库、不起定时器）：

| 服务端 | 含义 | 客户端两侧各自怎么叫 |
|---|---|---|
| `ringing` | invite 已送达、等被叫动作 | 主叫 = `calling`，被叫 = `ringing` |
| `connected` | 已接听，媒体建立中/已建立 | 两侧 = `connected` → `active`（由客户端 ICE 事件推进） |
| `ended` | 终态（带 `result` + `reason`） | `ended`/`missed`/`rejected`/`failed` |

服务端不区分 `connected` 与 `active`：因为「首帧到达」只有浏览器知道，
服务端若也维护一份就成了两个真相。`call.state` 帧把 `connected` 下发，客户端
自己按 ICE 成功与否推进到 `active`。

**内存结构**（`avcall.Registry`）：

```go
type Session struct {               // 每个活跃会话一条（与代码同名）
    CallID    string
    CallerID  int64
    CalleeID  int64
    MediaType string                // audio | video（= invite.media_type，全链路同一个词）
    State     string                // ringing | connected
    Seq       uint64                // 下行帧单调序号（见 §5.2）
    RingAt    time.Time             // 收到 delivered 回执那一刻（本机时钟，见下）。**纯业务时间戳**：started_at / duration_ms 起点 / 界面「来电于 xx:xx」——**不参与「有没有投递过」的判定**（见下）
    ConnectedAt time.Time           // 零值 = 未接通
    CallerDevices []string          // 振铃时命中/主叫的设备
    CalleeDevices []string
    PeerNode  int16                 // 观测到的对端节点
    timer     *time.Timer           // 45s（**只有控制器有**，对端节点恒为 nil，见 §9.2 X33）
}
```

> 只列与本设计判断有关的字段。**「这次邀请有没有真的落到设备上」由一个独立的事实字段表达**
> （`ReserveFor` 写「没有」、`Delivered` 的**两个分支**都写「有」；字段名以实现为准，
> 见 §9.2 **X30** ④ 第 3 层 —— 契约只规定这件事**必须由事件本身写**，不规定用哪个变量）。
> **`RingAt` 只许在 `Delivered` 里写**（`ReserveFor` 里明文禁止碰它），且它是业务时间戳、
> **不参与投递判定**：一个字段兼两个语义，改任何一个语义都会静默改变另一个的行为；
> 而同一事实写成两份，则多出一条必须永远同步、且单测抓不到的不变量。

#### 45 秒的起算点：**控制器本机时钟**，不采信对端回传的时间戳

> **本节是「45s 起算点」的唯一权威。** §2.9 状态表 / §7 T03 验收项 / §9.2 X20 都只是引用本节 ——
> **改起点只改这里**，然后按 §8 表述纪律 G 去 `grep` 那几处引用一起改。

PRD §11.3 定的是「45s 从 `invite` **送达对端节点**起算，不是从落库起算」。
落地时的唯一实现方式：

> **本段表达的事实**：45 秒的起点是「控制器收到 delivered 回执」那一刻的本机时刻，
> 它必须在**投递完成的同一次事件**里写进会话，且不能用对端回传的时间戳。

```
t0 := time.Now()            // 控制器本机 monotonic 时钟，在回执判定 result='delivered' 的那一刻
entry.RingAt = t0
entry.timer  = time.AfterFunc(AV_RING_TIMEOUT_MS*time.Millisecond, onRingTimeout)
```

- **不要用对端回执里的时间戳**（如 `delivered_at`）来算 `RingAt`。理由不是"麻烦"，
  是**这些机器的时钟本来就不可信**：n0 是树莓派、**没有 RTC**，重启后时间靠 NTP
  慢慢追；跨节点两台的时钟偏差可能到秒级甚至更差。用对端时间会让 45s 变成
  「45s ± 未知偏差」，超时提前触发是**误判无人接听**（用户还在等，来电界面已经消失）。
  **项目已经在这个坑里踩过一次**，不要为了"看起来更准"再踩第二次。
- 只用 `time.Now()` 且只用**本机**的值；`started_at` 落库也用这个 `t0`，让
  「库里的 `started_at`」与「内存里计时器的起点」**是同一个时间值**，排查时不会
  出现两个相差几秒的"开始时间"。
- 服务端不感知 `preparing`（客户端本地态），因此 30s 本地准备计时器与这里的 45s
  **完全不相干**，也**不可能合并**（PRD P0-06 明确要求两个独立计时器）。

**`RingAt` 的写法纪律（业务口径，与撤销闸无关）**：`RingAt` **只许在 `Delivered` 里写**，
它必须等于「invite 真正送达」那一刻 —— 因为它一个人扛着三件事：`started_at`、
`duration_ms` 的起点、界面上的「来电于 xx:xx」。
任何在 `Session` 构造里顺手写 `RingAt: s.now()` 的写法，都会把 `started_at` 挪到
**构造时刻**，于是**通话时长和界面显示同时错**，而且错得看不出来（差 0～2.5s 的扇出耗时，
在一通 3 分钟的电话里根本不显眼）。这个文件历史上就这么写过一次（上一版 `Inbound` 的
`sess` 构造），留作反例。

> **它不承担「有没有投递过」这个判断** —— 那件事由另一个独立字段表达（§9.2 **X30** ④）。
> 顺带记一句边界：`RingAt.IsZero()` **看起来**能当判据，只因为 `0001-01-01` 不是合法的送达时刻
> —— 那正是 X29「别用 0 当哨兵」**不适用**的那一格；规则不适用，就意味着它既不要求、也不禁止。
> **「看起来能」不等于「该」**：一个字段兼两个语义，改任何一个语义都会静默改变另一个的行为；
> 而同一事实写成两份，则会多出一条必须永远同步、且单测抓不到的不变量。
> 边界见 §8「A / B 两条规则的分工」；为什么这条不该写进契约见 §8「契约写作纪律」。


**「忙」怎么判**：另有一张占用索引 —— **键必须是设备，不是账号**
（写成账号级的 `byAccount` 就退回账号级短路，与 §2.3「设备级减法」直接冲突）。

它的**有效性判据是行为性的**：一条占用**只在「那台设备此刻确实在线」时才算数**。
设备崩了、浏览器关了、断线重连换了设备键，占用都必须**自愈**（而不是等人去清理）——
所以「还在不在线」的权威只能有一个：**活性归在线表，陈旧归占用索引**，
两个职责不许塞进同一个函数（否则「设备离线」与「会话已终结」会互相背锅，
而这两件事的自愈时机完全不同）。这样也不需要监听 WS 关闭事件（不必改 `ws` 包）。

> **实现现状（以代码为准，本段不是判据）**：占用索引是设备键；判忙时只遍历
> **本机此刻在线的设备**，不在这个集合里的设备一律不参与判定；占用索引自身只负责
> 解开「会话已不存在 / 已终结」的陈旧绑定。上面那段才是**判据** ——
> 实现要向它靠，不是它向实现靠。

> **⚠️ 历史（`fb975ce` 之前）**：那时判忙是**账号级**的，且「会话已接通」这一条
> **无条件成立**、根本不看设备还在不在线 → 「手机崩了、浏览器关了，那台机器上这个人就一直忙」。
> `fb975ce` 之后已与判据一致（账号级索引整张删除，改为设备键；判忙只叠加两项：
> 本机在线设备 × 未被别的通话占用的设备）。
> 历史与失效模式见 §9.2 **X32**（那里还记着一件容易漏的事：这条修的是**判据**，
> 不等于顺手修好了**并发**）。

**落库时机：只在终结时 `INSERT` 一行。** 理由：

- 不需要「未完成呼叫怎么恢复」这套逻辑（PRD §15.1 ④ **已关闭**的结论就是
  「重启即作废」，而单行终结写入让这句话**没有副作用** —— 没有孤儿行要清）。
- 没有 UPDATE 抖动（一条通话最多 1 次写）。
- 幂等靠 `ON CONFLICT (call_id) DO NOTHING`：重复的 `hangup`、超时与挂断
  竞态、双节点的重复投递都不会产生第二行。

代价：进程在通话中途崩掉，这条通话没有记录。**接受**。`call_sessions` 的
用途是「用量可见 + 排查」（Q2 的用途 + Q8 的成本可见性），丢一条崩溃中的记录不影响任何判断。

**跨节点时两节点各写自己的一行**（同一 `call_id`，各自的库里）：
主叫节点写主叫视角，被叫节点写被叫视角。这样每个账号在**自己登录的节点**
都能读到「我参与过的这通话」，且每个账号在全局只被计一次（配额聚合不会
重复计）。**这张表不参与联邦复制**，因此不会 PK 冲突。

### 2.5 ★ 关键判断四：语音消息完全复用图片通道

先纠正一处**PRD 与代码不符**（详见 §9 冲突 X1）：本项目的媒体**不是客户端
加密**，而是「TLS 传输明文 → 服务端用本机 KEK 封成 `.bin` 落盘」，
`handleUploadImage` 里就是 `app.MsgCipher.Seal(decoded.Bytes, crypto.ImageAAD(blobID))`。
这决定了语音也走同一条路。

复用清单（**全部零改动**，这是本设计最大的省力点）：

| 机制 | 复用方式 |
|---|---|
| 表 | `image_blobs`（`mime` 列写 `audio/webm` / `audio/mp4`，`width/height=0`） |
| 密文封装 | `crypto.ImageAAD(blobID)` —— 与图片同一命名空间 |
| 路径 | `images/YYYY/MM/<blob_id>.bin`（**仍放 `images/` 树下**，见下） |
| 下载 | 既有 `GET /api/v1/images/{blob_id}`，`Content-Type` 由 `image_blobs.mime` 决定 |
| 访问控制 | 既有 `CanAccessImageBlob`（它按 `messages.blob_id` 反查会话成员） |
| TTL 清理 | 既有 `media.Cleaner`（按 `expires_at` + `storage_path`，与路径/类型无关） |
| 跨节点懒拉 | 既有 `handleFederationBlob`（用 `ImageAAD` 解 —— **这正是不能换 AAD 的原因**） |
| 字节后台补齐 | 既有 `replicator`（按 `image_blobs.storage_path=''` 扫缺，与路径无关） |

**为什么 AAD 不换命名空间**：换 `voice:` 前缀要同步改
`handleFederationBlob`、`fetchBlobIntoLocal`、`handleGetImage` 三处，任一处漏改
就是「语音在源节点能播、跨节点永远损坏」，且日志干净。收益只有「命名更漂亮」。
**不做。**（副作用：一条语音 blob 也能被 `<img>` 打开 —— 它渲染不出来，无害。）

**为什么路径仍放 `images/` 下**：备份脚本、部署文档、`deploy/` 里的对象目录
约定都以 `images/` 为前缀。为了语义整洁新建 `voices/` 树，换来的是一处只在
「恢复备份」时才暴露的坑。

**唯一新增**：`POST /api/v1/voices`（`httpapi/voices.go`）+ 音频容器嗅探。
不复用 `handleUploadImage` 是因为后者强制 `DecodeAutoOrient`（图像专用）。

**消息体**：

- `messages.kind = 'voice'`，`blob_id` 必填，`duration_ms` 明文列（1–60000）。
- `content_cipher` 存**服务端合成的兜底正文**（如 `[语音] 12″`），**不接受客户端
  传入的正文**。
  这条设计的用途：`< v0.39.0` 的前端不走 `isImage` 分支，会把它渲染成普通
  文字气泡 —— **老客户端看到的是「[语音] 12″」而不是一个空气泡**。
  零版本嗅探、零服务端降级改写逻辑（PRD §15.2 旧客户端渲染条已按此关闭）。
- 联邦：`outboundKindFor` 放行 `voice`，`pushMessage` 复用 image 的 blob 元数据
  分支并带上 `duration_ms`。

### 2.6 ★ 关键判断五：选路策略（不做两段式重建）

PRD P0-10 ② 要求「先尝试直连（host/srflx），失败后降级 relay」。落地方式：

**单个 `RTCPeerConnection`，`iceServers = [STUN, TURN]`，
`iceTransportPolicy:'all'`（默认）。**

为什么这就等于「优先直连」：候选对的选择由 ICE 自身的候选优先级决定，
host > srflx > relay，relay 只在没有可用的直连对时才会被提名。**gather relay
候选不消耗媒体带宽**（只是向 coturn 申请一个 allocation），真正花阿里云流量
的是被**选中**的 relay 对。

为什么**不**做「先 STUN 失败再关掉重建 PC」：会多花 5–10s（gather + 重建 +
重新协商）、多一个「第一次失败但第二次也许成功」的失败态、并且要处理
第一次 PC 的清理竞态。PRD 的意图是省带宽，而上面的机制已经达成。

`relay_used` 的判定（Q2 已决建表，这一列与 `relay_bytes_*` 是 Q8 成本可见性的唯一数据源）：`pc.getStats()` → 找 `state==='succeeded'`
且 `nominated` 的 `candidate-pair` → 查 `localCandidateId`/`remoteCandidateId`
的 `candidateType` → 任一为 `'relay'` 即 `true`。挂断时随上行 `hangup` 上报。

**重协商一律避免**：静音 = `track.enabled=false`；关摄像头 = `track.enabled=false`
（保留 sender，不 `removeTrack`）。整个通话**只有一次** offer/answer。
这一条消掉了 glare、SDP 版本冲突、`setRemoteDescription` 时序这一整类 bug。

#### 2.6.1 ⚠️ ICE 候选必须**批量合并**发送（P0，不是优化）

**这一节存在的唯一原因是 PRD P0-05④ 的验收标准**：「跨节点建连耗时不超过
同节点的 **+1.5s**」。这是**可验收的指标**，不是体感描述。

一次正常 gather 会产生 **10–20 条候选**（host 若干 + srflx 若干 + relay 若干）。
若逐条上行，跨节点就是 **10–20 次 S2S POST**：单次按 100ms 算已经 2 秒，
**单这一项就能把 +1.5s 撞穿**；隧道抖动时单次 POST 可能逼近 2.0s 上限，
叠加只会更糟。所以合并发送是**为了达标必须做的最小改造**，不是锦上添花。

**客户端规则（最小实现，不要做成状态机）：**

| 规则 | 值 | 说明 |
|---|---|---|
| 缓冲触发条件 | **攒满 3 条** 或 **距 flush 超过 200ms**，**先到者触发** | 两个条件用同一个 `flush()`，不要各写一份 |
| 强制 flush | `pc.icegatheringstate === 'complete'` | **必须做**，否则最后不足 3 条的尾巴会一直卡在缓冲里，等到 ICE 超时 |
| 发送动作 | 一次 `POST signal {action:'ice', candidates:[…]}` | 数组清空后继续缓冲 |
| flush 之后 | 仍有 trickle 候选 → **照同一条路径**继续 | 不需要特殊分支 |
| 重复候选 | **必须容忍，不做去重** | ICE 对候选顺序不敏感、对重复不敏感；去重逻辑本身才是 bug 来源 |
| 排列顺序 | 保持 gather 顺序 | 不需要排序，也不需要按类型分组 |

**服务端规则：透传数组，不拆包、不排序、不去重。** 下行 `call.ice` 原样携带
`candidates[]`，被叫端逐条 `addIceCandidate`（逐条 try/catch，单条失败不影响其余 ——
`addIceCandidate` 会让**整个 promise reject**，不 catch 会中断后续候选）。

**验收（可数的事实，比"感觉快一点"有用）**：跨节点单通电话（音频，双端都在
NAT 后、需要 relay）的 **ICE 上行 S2S 请求数**：

| 指标 | 目标 | 怎么算 |
|---|---|---|
| 每端 ICE 上行次数 | **2–4 次** | `ceil(候选数 / 3)`；典型一次 gather 出 6–12 条候选 |
| 两端合计 | **个位数（4–8 次）** | 两端相加 |
| 反例（批量没生效） | **10–20 次** | 候选数与请求数一一对应即为逐条发送 |

**单测里已经有的数（`TestCrossNodePostBudget`），可以直接当验收基线**：

| 计数项 | 数值 | 组成 |
|---|---|---|
| 一通完整跨节点电话的 **S2S 总次数** | **9** | ring 1 + accept 1 + offer 1 + answer 1 + **ICE 4** + 终态 1 |
| 其中 **ICE** | **4** | 两端各 2 批（每端 6 条候选、每批 3 条） |
| 反例（逐条转发） | **12** | 每端 6 条各发一次 —— **ICE 项变成 12，总数 17** |

判据是**量级**：ICE 项落在个位数（4）就说明批量生效；出现十几条就是逐条在发。
核对方式：抓 `federation` 出站日志，数 `POST /federation/call/signal` 且 body 里
`action='ice'` 的条数。

### 2.7 ★ 关键判断六：通话记录提示条走「派生视图」

PRD P0-12 要求「会话流里插入一条居中系统提示」。现状：
`messages.kind` 的 CHECK 里有 `'system'`，`quoteReject` 里有
`if original.Kind == "system"`，但**全仓库没有任何一处写入 system 消息**。
它是个只为防御而存在的僵尸取值。

若真去写 `kind='system'` 消息行，要同时改：`message_deliveries` 未读数
（PRD 明确要求不累加未读）、`fedsync.outboundKindFor` 白名单、`ListHistory`、
WS 的 `ingestMessages`、老客户端渲染 —— 五处核心路径，收益一行 UI。

**采用方案**：`GET /api/v1/calls/sessions?peer_id=&limit=` 返回该会话的通话
记录，前端按 `started_at` 与已加载消息**按时间合并**渲染成居中提示条。

- 合并规则（写死，避免歧义）：只在「消息时间窗 **早于** 最早一条已加载消息的
  session 不显示」时截断；`loadMore` 之后重新合并当前已加载时间窗。
- 不累加未读：因为它根本不是消息，天然不进未读计数。
- 老客户端：完全不发这个请求，行为逐字不变。
- 双端可见：两端各读自己节点上的那一行 `call_sessions`（§2.4）。
- 可点击回拨（P1）：提示条带 `call_id`，前端按 `media` 直接发起，不需要额外接口。

### 2.8 ★ 关键判断七：能力模型 = 三维度 × (4+1 kind) × 14 原因码

#### 2.8.1 三个维度，不是一个布尔

`voiceMsg` / `voiceCall` / `videoCall` **各自独立出一个结论**，互不推导。
理由不是"更细致"，是**同一个"视频不可用"背后有两种产品行为完全相反的情况**：

| 情况 | 正确行为 | 压成 `videoSupported:false` 会怎样 |
|---|---|---|
| 摄像头权限被拒（麦克风正常） | **降级为语音继续通话**（用户想通，只是不想露脸） | 按钮置灰，白丢一通电话 |
| 机器没有摄像头 | **置灰**（降级毫无意义） | 用户点进去全程看"摄像头权限未开启"，跑去设置里翻半天 |

所以三个维度**各返回一个原因码**，入口的视觉/交互（`kind`）**由原因码映射得出**，
不允许业务层自己拼。同理 `codec_unsupported`（只影响 `MediaRecorder`）与
`negotiation_unavailable`（只影响 `RTCPeerConnection`）**不得合并** —— 合并会把
"能发语音消息的人"的整个语音功能一起关掉。

#### 2.8.2 数据结构（4 个 `kind` + 隐藏态 / 14 个原因码）

```ts
// 全站只允许这 4 个 kind，不允许第五种颜色或第五种交互
export type AvKind = 'ok' | 'degrade' | 'retry' | 'no';

// 14 个原因码，与 PRD §9.3 表逐行对应，不多不少
export type AvReason =
  // ① 环境不成立（排障分类 env）
  | 'insecure_context' | 'unsupported_api' | 'os_too_old' | 'wechat_blocked'
  // ② 能力/权限/设备（排障分类 capability）
  | 'codec_unsupported' | 'negotiation_unavailable'
  | 'perm_denied_mic' | 'perm_denied_cam'
  | 'no_mic_device' | 'no_cam_device'
  | 'device_busy' | 'canary_fake_success'
  | 'unknown' | 'ok';

export type AvCategory = 'env' | 'capability';   // 环境问题 / 能力问题，文案走两条模板
export type SecureContextKind = 'secure' | 'cert_untrusted' | 'insecure_http';

export interface AvCapability {
  kind: AvKind;
  hidden: boolean;            // true = 整个按钮不渲染（只有 insecure_context / unsupported_api 会是 true）
  reasonCode: AvReason;
  category: AvCategory;       // 排障用；决定用「换环境」还是「去开权限」的文案模板
  text: string;               // 可直接展示的中文，业务层不得自行拼接
  reason: string;             // 一行技术事实（探测页原值可见，便于 QA 逐条比对）
  contextDetail: SecureContextKind | null;  // 仅 insecure_context 时非 null
  degradeTo?: 'audio';        // 仅 kind==='degrade' 时有值（降级目标就是语音通话）
}

export interface AvCapabilitySet {
  voiceMsg:  AvCapability;
  voiceCall: AvCapability;
  videoCall: AvCapability;
  canaryState: 'idle' | 'running' | 'done';   // 探测 B 的可见状态（探测页展示）
  rerunCanary: () => Promise<void>;           // 只有 `retry` 态会调它；绝不放启动路径
}
```

**服务端开关不进 `reasonCode`。** `av_enabled` / `av_video_enabled` /
`av_cross_node_enabled` 是**功能开关**（`/av/config` 的布尔），关闭时对应入口
`hidden` + 独立文案（"功能维护中"）。把它塞进 14 个码里会污染"能力"语义，
也会让探测页在灰度期显示一堆红码。

**`kind` × 原因码映射（实现照抄，不得发挥）**：

| `kind` | 样式 | 点击行为 | 由哪些码映射 |
|---|---|---|---|
| `ok` | 正常图标按钮 | 直接执行 | `ok`、`unknown` |
| `degrade` | **琥珀**，右上 6px 琥珀点，**保持可点** | 直接执行，执行前给**一次** Toast 提示 | `perm_denied_cam`（且语音维度可用，见 2.8.6） |
| `retry` | **琥珀**，文案"暂不可用，点击重试"，**保持可点** | 点击即重跑探测 B，**不弹错误框** | `device_busy` |
| `no` | **红色禁用** `opacity:.4` `cursor:not-allowed` | **不执行动作，但必须 Toast 说明原因**（零假按钮） | `os_too_old`、`perm_denied_mic`、`no_mic_device`、`no_cam_device`、`negotiation_unavailable`、`codec_unsupported`、`wechat_blocked`、`canary_fake_success` |
| 隐藏 | 不渲染 | — | `unsupported_api`、`insecure_context` |

两条最容易写错、必须写在代码注释里：

- **`degrade` 与 `retry` 绝不能画成红色禁用。** `degrade` 画红 = 把"想通但不想露脸"
  判成"你不能打电话"；`retry` 画红 = 让用户以为要重启电脑，其实关掉占着麦的
  会议软件就好。
- **`no` 必须可点出原因**，`disabled` 元素要挂点击代理（或外层 span 承接），
  否则用户会反复戳并认定"这软件坏了"。

**文案是两张表、按码直取，业务层不得写第二套映射**（否则必然出现"探测页一套、
应用里另一套"）：`CODE_TEXT[reasonCode]` 给用户读的一句话，
`CODE_HINT[reasonCode]` 表示"能不能自行修复"。`perm_denied_mic`（去翻权限）与
`no_mic_device`（换设备）**绝不能共用同一句**——`text` 字段就是取这两张表的结果，
业务层直接用，不要自己拼。

探测页除这 4 个业务 `kind` 外还会有第 5 个显示值 **`wait`（还没测完）**：
那是 UI 过渡态，**不是业务 kind**，应用层入口不得出现第五种样式。

#### 2.8.3 判定优先级（10 级）与安全上下文三态

多条件同时成立时**按序取第一个命中**，不允许"谁先跑完用谁"：

| 序 | 码 | 备注 |
|---|---|---|
| 1 | `insecure_context` | **必须先判**。非安全上下文下浏览器**根本不暴露** `navigator.mediaDevices`，不先判就会误报成"内核不支持" |
| 2 | `unsupported_api` | API 真不存在 |
| 3 | `os_too_old` | 硬规则（iOS < 14.3） |
| 4 | `negotiation_unavailable` | `RTCPeerConnection` 在但 `createOffer()` 抛错 |
| 5 | `wechat_blocked` | 平台策略（**只能由应用层叠加得出**，见 2.8.5） |
| 6 | `perm_denied_*` / `no_*_device` | 用户侧 / 设备侧 |
| 7 | `device_busy` | 临时占用，可重试 |
| 8 | `canary_fake_success` | 最后一道观测 |
| 9 | `codec_unsupported` | 只影响录音，范围最窄 |
| 10 | `ok` / `unknown` | 放行 |

**安全上下文三态（只用 `window.isSecureContext`，绝不用 `location.protocol` 代替）**：

| 判定 | `contextDetail` | 结果 | 文案方向 |
|---|---|---|---|
| `isSecureContext === true` | `secure` | 继续往下判 | — |
| `false` 且 `location.protocol === 'https:'` | `cert_untrusted` | `insecure_context` / 隐藏 | **证书问题**：先修证书；不是"浏览器不支持" |
| `false` 且 `protocol` 为 `http:` | `insecure_http` | `insecure_context` / 隐藏 | **协议问题**：换 HTTPS 域名 |

为什么必须是三态而不是一个布尔：点「继续访问」绕过证书警告时，
`location.protocol` 仍是 `'https:'`，而 `isSecureContext` 是 `false`。判错会把
**证书问题**误报成**浏览器不支持 WebRTC**，进而砍掉整个微信分支——而 cpolar 的
证书链正好出过问题（PRD §9.4 纪律 2 + D11）。三种 `contextDetail` 的排查指向
完全不同，合并成一个布尔等于把排查线索烧掉。

**canary 只能"下判"，不能"上判"**：canary 通过**不能**推翻 `os_too_old` 这类硬规则
（iOS 14.2 上 canary 偶发通过；以 canary 为准就会把系统级限制静默改成"支持"，
然后用户在真实呼叫时失败）。两者不一致时，探测页必须**显式标注不一致**。

#### 2.8.4 四步流水线（顺序不可调换，集中在 `useAvCapability()` 内执行，且**可重跑**）

`degrade` **不是独立状态**，是「视频不可用 **且** 语音可用」的**联合结论**。
散到各调用点必漏第 ④ 步，漏掉的表现正是「按钮显示可用、点下去失败」。

| 步 | 做什么 | 产出 |
|---|---|---|
| **① 事实采集** | `probeA()`（零副作用）+ `probeB()`（canary，需用户意图），**按三个维度各自产出原始事实** | `Facts`（三份，互不覆盖） |
| **② 单维度定码** | 每个维度内按 2.8.3 的 10 级优先级取出**唯一**一个 `reasonCode` | `code[3]` |
| **③ 微信叠加** | 对三个维度分别叠加 A/B 结论：**判定叠加**（仅 `ok`/`unknown` 可被改判）+ **文案叠加**（所有码都换行动建议） | `code[3]` 更新 |
| **④ 跨维度校验** | 若 `videoCall.kind === 'degrade'`，检查 `voiceCall` 是否可用；不可用则视频维度**改取语音维度的码**，`degrade` 资格取消 | 最终 `kind[3]` |

**③ 必须在 ④ 之前。** 先校验再叠加会出现"校验时语音看起来可用、叠加后语音被
A/B 禁用"的漏洞——这正是 2.8.6 要堵的洞。

```ts
// 只写结构，不写实现
export function runPipeline(facts: Facts, config: AvConfig): AvCapabilitySet
```

#### 流水线必须**可重跑**，不是"一次跑完"（⚠️ 照"一次跑完"实现会出错）

PRD §9.3.2 的可执行性说明要求：「结果回来之前视频维度按 `ok` 渲染；结果回来后
**立刻重跑 ②→③→④ 并刷新入口**，不允许『先显示可用、之后静默不更新』」。
这条把 `runPipeline` 从"启动时算一次"变成了**纯函数 + 可重入**，有五个要点：

1. **`Facts` 是可变 `store`，不是常量快照。** 它必须能被后续事件**写回**，
   否则"重跑"只能读到旧值。形状上是一个订阅式容器（`FactsStore`）：
   `get()` / `patch(dim, patch)` / `subscribe(fn)`，内部带 `observedAt` 时间戳。
   **不要让 `Facts` 变成组件里的 `useState` 初值**——那样写回要靠层层传回调，
   必然有一处漏传。
2. **三个重跑触发点，缺一个就有"静默不更新"的窗口**：
   - **① 挂载时**：跑 `probeA()`（零副作用）→ `patch` 三份事实 → 重跑；
   - **② `probeB()`（canary）回来时**：`patch` → 重跑（canary 能**下判**：
     把 `ok` 改成 `perm_denied_*` / `device_busy` / `canary_fake_success`，
     但**不能上判**，见 §2.8.3）；
   - **③ 用户首次点视频、实测返回 `NotAllowedError`/`NotFoundError` 时**：
     `patch(videoCall)` → 重跑。这是 WebKit 上 `perm_denied_cam` 的**唯一**
     到手时机（N10 乐观放行）。
     **（c）与（d）是同一判据的两种触发路径，不是需要二选一的分支。**
     （c）= 用户在探测页主动检测；（d）= 首次点视频按钮实测返回 `NotAllowedError`/`NotFoundError`。
     两者处理**完全一样**：`patch(videoCall)` → 整条重跑 ②→③→④。
     写成 `if (c || d)` 还是 `if (c && d)` 是语义天差地别的两件事 —— **按 `||`（任一触发即可）**，
     写成 `&&` 等于要求两个入口都走过才更新，与本节第 2 条（缺一个就有静默窗口）直接矛盾。
3. **必须整条重跑 ②→③→④，不许"只补丁式改视频维度"。** 因为 ④ 是**跨维度**
   校验：视频维度从 `ok` 变成 `perm_denied_cam` 之后，`degrade` 的资格取决于
   **语音维度**的当前结论；而语音维度可能在同一时刻被 ② 或 ③ 改过。
   只改视频维度 = 用旧的语音结论做校验 = 得到一个**可能非法**的 `degrade`
   （违反 §2.8.6）。**②③④ 是幂等纯函数，重跑成本是一次对象比较，没有理由省。**
4. **入口按钮与探测页订阅同一份输出，不允许各算一遍。** `useAvCapability()`
   返回的是**同一个 `AvCapabilitySet` 引用**（`FactsStore` 的订阅者）。若聊天页
   自己再跑一次 `runPipeline`，就会出现「探测页说不可用、入口按钮还是亮的」——
   这正是 §2.8 开头要消灭的现象。
5. **`observedAt` 防老化覆盖 + 等值跳过重渲染。**
   - 每个维度的事实带 `observedAt`；异步结果回来时若 `observedAt` **早于**当前
     已存值的 `observedAt`，**丢弃**（防止慢的旧探测覆盖快的新结论）。
   - 重跑结果与上一份 `AvCapabilitySet` **逐字段相等时直接跳过 setState**，
     不做无意义重渲染（`kind`/`reasonCode`/`text`/`hidden` 四个字段比即可）。

> **为什么这五条必须写进文档**：PRD 的验收案例是"先显示可用、之后静默不更新"
> 算缺陷。若实现成"一次跑完"，WebKit 上**必然**复现这个缺陷，而且看起来像
> 偶发——因为它只在用户第一次点视频之后才出现。**这是设计缺口，不是实现 bug。**

#### 2.8.5 微信 A/B 叠加：两个动作，不能合并成一件

`wechat_blocked` **不是探测页能测出来的事实**，它是"真机实测 + A/B 定论"之后的
产品结论。职责划分：

| 层 | 职责 | 禁止 |
|---|---|---|
| `probe.ts` | 只输出事实（`ok` / `perm_denied_*` / `no_*_device` / `canary_fake_success` / `unsupported_api` / `insecure_context` / `negotiation_unavailable`） | 不得硬编码 A/B 结论、不得按微信版本号区间猜 `wechat_blocked` |
| `pipeline.ts` | 在事实之上叠加 A/B 常量，产出最终 `reasonCode` + `kind` + 文案 | 不得把 A/B 结论散落到各页面 |

**(1) 判定叠加（改变结论）**：只在底层为 `ok` / `unknown` 时，才改判成
`wechat_blocked` → `no`。产出条件写死为：

```ts
isWeChat() && AV_WECHAT_BRANCH[dim] === 'B' && baseCode ∈ { 'ok', 'unknown' }
```

`pipeline.ts`（即 `useAvCapability()`）是它的**唯一产出点**，探测页永不产出它。
底层已是 `insecure_context` / `unsupported_api` /
`os_too_old` 时**保留底层码**——用户真实问题更上游，改成 `wechat_blocked` 会给
错建议。典型：**微信内 + iOS 13 的正确答案是 `os_too_old`**（"需 iOS 14.3 及以上"），
**不是** `wechat_blocked`（"在浏览器打开"）——换成浏览器也打不了，那条建议是假的。

**(2) 文案叠加（不改变结论）**：微信环境下**任何**码的"怎么办"都要换成微信里
可行的路径（如 `perm_denied_mic` → "微信内被拒后通常无法重新授权，请点右上角
「…」→ 在浏览器打开后重试"）。理由：微信内被拒权限后基本没有自救路径，
照抄浏览器文案等于让用户走到死路。

**A/B 结论必须按维度独立**：录音（`MediaRecorder`）与通话（`getUserMedia` +
`RTCPeerConnection`）是两套 API，实测**可能得出"录音可用、通话不可用"**。
所以 `wechat_blocked` 是**最多三个独立结论**，禁止压缩成一个全局布尔。
常量形状因此是 `{ voiceMsg: 'A'|'B', voiceCall: ..., videoCall: ... }`，
不是单个 `AV_WECHAT_BRANCH`（**这是对 PRD §9.2 "只改一个常量"的实现细化**：
一个对象字面量，仍然只改一处）。

#### 2.8.5.1 微信分支待实测矩阵

`AV_WECHAT_BRANCH` 当前三维度全为 `B`（拦截）。下列格子**只有真机实测才能改**，
`isWeChat()` 目前只判 `/MicroMessenger/i`，无法区分宿主；改之前不得按推测放行。

| 宿主 | UA 标记 | 当前结论 | 依据 | 待实测动作 |
|---|---|---|---|---|
| iOS 微信 | `iPhone; ... MicroMessenger/` | 拦截 | PRD §13.3 W1（真机实测不通） | 已实测，仅需复测新版本 |
| Android 微信 | `Android ... MicroMessenger/` + `WeChat/arm64` | 拦截 | 同上 | 已实测，仅需复测新版本 |
| **企业微信（移动）** | `wxwork/4.x` + `MicroMessenger/` | 拦截 | ❗**无证据**，按 fail-closed 挡 | 需真机：wxwork 内 `getUserMedia` / `RTCPeerConnection` |
| **企业微信（桌面 Win/Mac）** | `wxwork/` + 桌面 UA | 拦截 | ❗**无证据**（推测：Chromium 内核，未核实） | 需真机：能否建立通话 |
| **桌面微信（Win/Mac）** | `WindowsWechat(0x...)` / `MacWechat` | 拦截 | ❗**无证据**（推测：Chromium 内核，未核实） | 需真机：同上 |
| **小程序 webview** | `... miniProgram/wx...` | 拦截 | 已知更严（部分基础库无 `mediaDevices`） | 需真机：确认是否有 `mediaDevices` |
| QQ 浏览器 | `MQQBrowser/` + `MicroMessenger/` | 拦截 | 结论方向正确，文案正确 | 低优先 |
| iPadOS 13+（桌面版 UA） | `Macintosh` + `maxTouchPoints>1` | **fail-open**（不拦） | ❗取不到版本号，iOS 14.3 硬规则失效 | 需真机：确认 iPadOS 14.2 实机行为 |

1. `maxTouchPoints>1 + Macintosh` 只解决「这是不是 iOS」，**不解决版本** —— iPadOS 桌面 UA 里没有 `OS <数字>` 段，`iosVersion()` 必然返回 `null`。真正的保护是 canary + 协商探测。
2. 上表「无证据」四格是**待实测**，不是「已否决」。任何一格改 `A` 之前，必须先在真机上走通一次完整通话并留记录，**不得按内核推测放行**。

#### 2.8.6 `degrade` 的合法性校验（跨维度，不是优先级）

**规则：`degrade` 仅在降级目标维度（语音通话）为 `ok` 或 `unknown` 时才成立。**
否则视频维度**不得**显示 `degrade`，必须取语音通话维度的码。

| 组合 | 错误表现 | 正确答案 |
|---|---|---|
| 摄像头被拒 + **麦克风也被拒** | 显示"可降级为语音"，点下去连语音都打不了 | `perm_denied_mic` / `no` |
| 摄像头被拒 + **微信 B（通话不可用）** | 同上 | `wechat_blocked` / `no` |
| 摄像头被拒 + **iOS 14.2** | 引导用户点，点了还是不通 | `os_too_old` / `no` |
| 摄像头被拒 + **无麦克风设备** | 同上 | `no_mic_device` / `no` |
| 摄像头被拒 + **`createOffer` 失败** | 同上 | `negotiation_unavailable` / `no` |
| 摄像头被拒 + 麦克风正常 | — | `perm_denied_cam` / **`degrade`**（正向用例，必须保住） |

**这不是"优先级高低"，而是"降级目标是否存在"。** 写进 2.8.3 的线性优先级表
会写错——2.8.3 是**单维度内**排序，本节是**跨维度一致性约束**，两层不可混。

> ⚠️ **WebKit 上的一个现实（与 PRD §9.3.2 可执行性说明不一致，已报 §9.3 X19）**：
> Safari 未实现 `permissions.query({name:'camera'})`，未授权时 `enumerateDevices()`
> 返回空表，所以**渲染入口那一刻拿不到 `perm_denied_cam`**。本设计的处理：
> 视频入口初始给 `ok`（乐观放行，PRD §9.3 纪律 3），用户点击后在
> `preparing` 链路里真实申请摄像头，失败才落到 `degrade` / §8.4 步 4 的
> `camera_unavailable` 路径。**入口的 degrade 资格判定依然存在**（④ 步照跑），
> 只是它的输入来自"上一次实测缓存"，首次为 `unknown`。

#### 2.8.7 权限与能力严格分离：范围外隐藏，绝不复用原因码

| 判断 | 是什么 | 谁来判 | 表现 |
|---|---|---|---|
| **能不能呼这个人** | **权限**（`好友 ∪ 同群非好友` + 目标节点在联邦白名单） | `canCall(peerId)`，走目录数据 | 范围外**隐藏入口** |
| **这台设备/环境能不能通话** | **能力** | `useAvCapability()` 的 14 码 | `ok`/`degrade`/`retry`/`no`/隐藏 |

**绝不允许**出现"因为不是好友所以 `perm_denied_*`"这类混用。混在一起的后果：
排障时永远无法回答「是设备不行，还是关系不行」，而且会出现
**"探测说支持、按钮却没了"** 的矛盾——用户会认为是 bug。

`canCall()` 与能力判定在 UI 上是**两个独立的取反条件**：
`visible = canCall(peer) && !cap.hidden`，`kind` 只由 `cap` 决定。
群聊会话页**不出现**通话入口（同群非好友只能从群成员资料页发起，PRD §13.3 N5）。

#### 2.8.8 探测 A / 探测 B 的职责与红线

**探测 A（零副作用）**，`App` 挂载时跑，**绝不调 `getUserMedia`**：

1. `probeSecureContext()` → 三态（2.8.3），非 `secure` 直接 `insecure_context`（**第一步**）
2. `navigator.mediaDevices?.getUserMedia` 不存在 → `unsupported_api`
3. `RTCPeerConnection` 在但 `createOffer()` 抛错（用一个空 PC 试一次，随即 `close()`）
   → `negotiation_unavailable`（**只影响通话维度，语音消息仍可用**）
4. UA 解析 iOS < 14.3 → `os_too_old`。iPadOS 桌面 UA 伪装成 macOS，
   用 `navigator.maxTouchPoints > 1 && /Macintosh/` 识别
5. `MediaRecorder.isTypeSupported('audio/webm;codecs=opus')` 与 `('audio/mp4')`
   **都 false** → `codec_unsupported`（**只影响 voiceMsg**）
6. `enumerateDevices()`（不弹权限框）**仅作辅助**：
   - `videoinput` = 0 **且** `audioinput` > 0 → `no_cam_device`（视频 `no`）
   - 任一为 0 但无法确认 → **`unknown`**，乐观放行。**枚举为 0 不得判"无设备"**
     （iOS Safari 未授权时返回空表）
7. 以上都不命中 → `ok`

**探测 B（canary 实采，≤500ms）**，只有两个触发时机：① 用户主动点「开始检测」；
② 该 origin 上麦克风**已授权**（`navigator.permissions.query({name:'microphone'})`
=== `'granted'`；Safari 不支持该 API → 一律视为未授权）。
`getUserMedia({audio:true})` → 等 `track.readyState === 'live'`（最多 500ms）
→ **立刻 `releaseMedia()`**。500ms 内没进 live → `canary_fake_success`。
**结果按 `location.origin` 分键存 `sessionStorage` 24h，不做跨域复用（D11）。**

> 🔴 **canary 与呼叫实采必须是两条代码路径，不许复用一个函数。**
> canary：≤500ms 轮询 `readyState` 后**立刻停流**；呼叫：正式采集、stream 交给
> `RTCPeerConnection` 并**保留全程**。复用的两种坏法——「canary 把自己的流停掉」
> 与「canary 的超时逻辑掐断正式呼叫」——都只在真机上偶发，单测抓不住。
> `media.ts` 因此提供**两个入口**（`acquireMic` / `canaryMic`），
> 只有 `releaseMedia()` 是共用出口。

**`no_cam_device` 的确认时机（D5 的核心）**：以 `getUserMedia` 抛 `NotFoundError`
为主判据，**只能在用户第一次实际尝试视频时确认**，确认后按 origin + 设备缓存
（缓存只作提示，见 §2.10）。这一条同时约束 `no_mic_device`：
**"设备不存在"是需要实证的结论，不能靠枚举猜。**

> 🔴 **把 `probeB` 写进 `App.tsx` 挂载流程就是产品事故**：每个新用户一开应用就撞
> 权限弹窗。设计上它必须是**被点击才会调用**的函数，代码注释写清原因；
> QA 有「首次登录后 3 分钟内无权限弹窗」这条硬断言（§7 T04 验收）。
>
> 🔴 **不得因为"之前拒绝过"就永久禁用视频入口**：用户可能已在系统设置里改过
> 权限、也可能换了设备。缓存只作提示，**每次都要真实申请一次**
> （iOS 被拒后再调通常立即失败、不弹窗，成本≈0）。这与 D5「枚举为空 ≠ 设备
> 不存在」是同一条原则：**缓存的状态 ≠ 当前状态**。

---

### 2.9 ★ 关键判断八：媒体解析只有**一条路径**（麦克风前置、摄像头后置）

**先把四个容易搞混的词分开**（这四个词一起用，谁先读懂谁就少返工一次）：

| 词 | 含义 | 不是什么 |
|---|---|---|
| **单路径** | 只有**一条**执行时序，不存在分支两套 | **不是**"两个都前置" |
| **麦克风前置** | `{audio}` 在 **`invite` 之前**申请，拿不到就**不发 invite** | 不是"麦克风和摄像头一起前置" |
| **摄像头后置** | `{video}` 在 **`invite` 之后**（`calling` 期间）申请，失败不影响通话 | 不是"摄像头不用申请" |
| **`preparing`** | 只覆盖**麦克风**的本地态（无信令、无计时上报） | 不是"等两个设备都就绪"的等待页 |

**一句话原理：麦克风是通话的必要条件，摄像头不是。只把必要条件当前置闸门。**

由此同时拿到两条红线，且都是**结构性**的：

- **「幽灵呼叫 = 0」不是靠补偿逻辑**——麦克风不可用时**根本不发 `invite`**，
  对方一秒都不响。不是"发了再 `cancel`"。
- **对方立刻响**——摄像头不阻塞信令，它在 `calling` 期间继续申请
  （45s 计时同时在跑）。

**被否掉的方向（别再回头）**：

| 方向 | 为什么不做 |
|---|---|
| 两个都后置（`invite` 立刻发，媒体全在响铃期间申请） | 麦克风失败时 `invite` 已发出，只能靠 `cancel` 补救，**对方已经响过** → 破 G3 |
| 两个都前置（等麦克风+摄像头都齐才发 `invite`） | 首次视频通话连弹两个权限框才响铃；摄像头被拒的用户每次都要多等一次弹窗 |
| ~~P/Q 双路径~~（能预判的平台前置、不能预判的后置） | 同一件事两套时序 = 两套 bug；且"能不能预判"本身在 WebKit 上不可判定。**PRD §8.4 已宣布作废** |

**主叫侧时序（唯一口径，照 PRD §8.4 逐步实现）**：

| 步 | 状态 | 动作 | 关键点 |
|---|---|---|---|
| 1 | `preparing` | **界面立刻可见**："正在准备…" + 取消按钮 | 这一瞬间就是"点了有反应"的正面回答 |
| 2 | `preparing` | **只申请 `{audio: true}`** | 必须在点击的**同步调用链**里发起，不能先 `await` 网络 |
| 3a | → `calling` | 麦克风到手 → **立即发 `invite{media_type:<主叫选择>}`** | **不等摄像头**；45s **从此刻起算**（起算点的定义见 §2.4） |
| 3b | → `idle` | 麦克风被拒 / 无麦克风设备 | **不发 `invite`**；本地报 `perm_denied_mic` / `no_mic_device`；被叫**全程无感知** |
| 3c | → `idle` | 用户取消 / 本地 **30s** 无结果 | 不发信令；文案「未获得麦克风权限，已取消」 |
| 4 | `calling` | 紧接申请 `{video:true}`（仅 `media_type==='video'`） | 失败 → 本地 `camera_unavailable`，**不回改 invite、不回改来电文案、不 cancel** |
| 5 | `connected`/`active` | 若 `camera_unavailable` | 主叫侧「摄像头权限未开启，已以语音接通」；被叫侧「对方已关闭摄像头」 |

**两个计时器在时间轴上不重叠（这一点常被工程师问，写死）**：

```
   |<── 30s 本地计时（只管麦克风）──>|        45s 服务端计时（只管对方接听）
idle ── preparing ────────────────── calling ────────────────────────── connected
                    ↑                                              ↑
              麦克风到手才发 invite                        accept 才停 45s
```

- **30s 严格早于 `invite`**：它到点时**一个信令都还没发**，所以「30s 超时」不可能被误解成"无人接听"。
- **45s 严格晚于 `invite`**：从 `invite` 送达那一刻起算（内存 `Session.RingAt`，**权威见 §2.4**），**不是**从进 `preparing` 起算。
- 因此**不存在**「主叫还在权限弹窗上、而 45s 已经在跑」的窗口 —— 这个窗口只在前置了 `invite` 的方案里才有，本方案结构上消除。

**一条不可达路径（留给读代码的人，不要当流程实现）**：混合方案下**不存在**
「`calling` 期间发现麦克风不可用 → 主动 `call.cancel`」这条迁移 —— 麦克风在
`invite` 之前就已判定完毕，走到 `calling` 就说明麦克风已经在手。
**不实现该分支**；若实现者在 `calling` 里读到 `track.ended`（如用户中途撤销权限），
按 PRD §7.2 **T17/T20 的"媒体中断"处理**（→ `failed`/`ended`），**不要**新造一个
"麦克风失败 → cancel"的迁移。

**被叫侧时序**：来电文案 **= `invite.media_type`（主叫意图）**，**接听前不做任何
媒体判断**（iOS 三条路全堵：首次必弹窗、`permissions.query` 在 WebKit 未实现、
无缓存可用）。点「接听」之后才申请**自己的**媒体：先 `{audio, video}`、失败退
`{audio}`；麦克风拿不到 → 报 `failed` 并主动 `hangup`；摄像头拿不到 → 自身降级 +
同款说明。**不回溯修改 `media_type`。**

**四条硬约束**：

1. **申请顺序写死**：主叫 `{audio}` → 成功发 `invite` → 再 `{video}`。
   **不允许**把 `{audio, video}` 合并成一次申请——iOS 上合并会一次弹两个框，
   且失败时无法区分是哪个被拒。（被叫侧相反：先合并试 `{audio,video}` 再退
   `{audio}`，因为接听那一刻没有"分两次弹框更好"的收益，只有更快接通。）
2. **`invite` 不携带 `downgraded_from`**：发起时摄像头结果**尚不可知**，带了
   就是编造。摄像头降级属端侧事实，用步 5 的一句说明承担，**不进信令**。
   （此条推翻本文件 v1 的早期写法，以 PRD §8.4 / §11.3 推论三为准。）
3. **`media_type` 是 UX 提示，不是媒体事实**：`video` 轨真的到了才显示视频区，
   否则按语音形态渲染。"邀请你视频通话"配一条只有音频的 SDP **完全合法**；
   任何一方把它当能力事实用，对端就会等一条永远不来的视频轨。
4. **`preparing` 不写库、不发信令、不留提示条**；取消与超时对服务端与被叫
   完全不可见。**30s（本地准备）与 45s（服务端无人接听）是两个计时器，
   不可合并、不可互相推导**——合并会出现「权限没给却提示无人接听」这种
   **错误归因**，用户会以为是对方的错。
5. **T2b：`calling` 期间摄像头失败 = 状态不变。** 只在本端打一个
   `camera_unavailable` 标记（供接通后渲染与文案使用），**不得产生任何状态迁移**。
   ⚠️ **摄像头降级绝不表现为通话失败**：这条最容易在"异常兜底写得比较激进"时
   被写成 `failed` —— 一旦写成 `failed`，就会出现「我只是不想露脸，电话却挂了」，
   而这正是 PRD 把摄像头排除在必要条件之外要避免的事。单测里要有一条
   「摄像头 `getUserMedia` 抛 `NotAllowedError` 后，状态机快照与调用前**逐字段相等**
   （除新增的 `cameraUnavailable`）」。

**`preparing` 阶段不渲染任何视频占位**：那时还没申请摄像头，画一个"摄像头已关闭"
的框会让用户以为摄像头正在开（且真的会去点开关）。`preparing` 的界面只有
「正在准备…」+ 取消按钮两件东西。占位框只在**摄像头流真的到手之后**才存在。

> **`media_type` 的契约原句（team-lead 定稿，抄进代码注释，别改写）**：
> **`media_type` 是 UX 提示（主叫意图），不是媒体事实。真实媒体由 SDP / 轨道决定。
> 任何一方都不得把 `media_type` 当能力事实用。**
> 配套：**渲染以轨道为准** —— `video` 轨真到了才显示视频区，没到就显示头像 /
> 「对方已关闭摄像头」，**不许用 `media_type` 预判该不该渲染视频**。否则会出现
> 「对端在等一条永远不来的视频轨」。

> 关于"iOS 手势上下文"：技术上 transient activation 有几秒窗口、发一帧 WS 约
> 100ms，**"先发 invite 再申请媒体"是可行的**。选 `preparing` 的唯一理由是
> 用**结构性保证**替代**补偿逻辑**（PRD §7.1 特意写明这条，避免后人用错误理由
> 维护它）。步 2 要求"同步链路里发起"是**实现细节**（避免先 `await` 网络导致
> 延迟），**不是**这个状态存在的理由。

---

### 2.10 ★ 关键判断九：媒体释放收敛为单点 `releaseMedia()`

媒体在 `preparing` 就已获取 —— **即使这通电话从未接通，麦克风也已经开着**。
所以释放不是"挂断时顺手做一下"，而是一条独立的产品责任。

**8 个出口，全部经过 `media.ts::releaseMedia()`，禁止在分支里各写一次
`track.stop()`**（散写必漏）：

| # | 出口 | 最容易漏的原因 |
|---|---|---|
| 1 | `preparing` 取消 | 用户主动取消，看起来"什么都没开始" |
| 2 | `preparing` 30s 超时 | 超时分支通常只改状态 |
| 3 | 麦克风不可用（T0c） | 以为"没拿到就没有可释放的"——但**被叫侧**（以及浏览器实现差异下）`{audio,video}` 合并申请失败时，可能已经拿到其中一路 |
| 4 | **`invite` 发送失败**（WS 断线 / 服务端报错） | **最易漏**：媒体已在手、呼叫没发出去，代码路径是异常分支 |
| 5 | `rejected` | — |
| 6 | `missed` | — |
| 7 | `failed` | — |
| 8 | `ended` | — |

**为什么这条比任何功能条款都重要**：漏掉的现象是"无人通话时麦克风/摄像头指示灯
长亮"。用户会明确看到"这软件悄悄开着我的麦克风"，对一个以隐私为定位的产品，
**这种信任损伤不可逆**。

```ts
// 只有一个写入口；任何新增终态都必须加进它的调用点清单
export function releaseMedia(session: MediaSession, why: CallEndReason): void
```

**必须支持「部分释放」——不要假设"要么都有、要么都没有"。** 混合方案下两条轨道
到手时间不同：麦克风在 `preparing` 就到手，摄像头可能到 `calling` 中期才到手
（也可能永远不到）。所以：

| 场景 | 实际持有 | `releaseMedia()` 该做什么 |
|---|---|---|
| `preparing` 阶段麦克风被拒 | 可能一路都没拿到 | 什么都不做（**不报错**，改成空操作） |
| `preparing` 被叫侧 `{audio,video}` 合并申请失败 | 可能只拿到一路 | **只停已拿到的那一路** |
| `invite` 发送失败（媒体在手） | 只有麦克风 | 只停麦克风 |
| `calling` 期间摄像头到手后 `reject`/`missed` | 麦克风 + 摄像头 | 两路全停 |
| `active` 挂断 | 两路全停 | 两路全停 |

实现要求：`releaseMedia()` 对每个 track **先判空再 `stop()`**，并把
`session.released` 置位，**重复调用必须幂等**（终态路径天然会重复调用：
服务端 `call.state` 与本地动作可能各触发一次）。**幂等 + 判空**这两条加起来，
才敢说"单点"是真的单点，而不是"单点但会抛异常"。

**摄像头预览的生命周期**：起点是**摄像头流到手那一刻**（可能发生在 `calling`
期间，不是进 `preparing` 就有）；终点是终态，**与 `releaseMedia()` 同步消失**。
本版**不做镜像/美颜**（Non-Goals 已排除；镜像还会影响用户判断自己的真实样子）。

**被叫侧同样走 `releaseMedia()`**（他也是用户，也要授权）：`accept` 之后申请、
任一终态释放。被叫摄像头被拒属独立降级，不影响 `media_type`。

---

## 3. 框架与依赖选型

**结论：零新依赖。**

| 能力 | 用什么 | 为什么不引新东西 |
|---|---|---|
| 信令下行 | 既有 WS 帧信封（`ws.Frame`）+ 新增 `call.*` type | 旧客户端 `onFrame` 有 `default: break`，未知 type 天然忽略 |
| 信令上行 | 既有 REST + `api<T>()` | WS 是**单向推送**（`ws/frame.go` 头注释：发送一律走 REST）。且幽灵呼叫红线要求**同步裁决**，fire-and-forget 的 WS 上行给不了 |
| S2S 信令 | 既有 `federation.Client` 签名通道 | `SendNotice` 的同类用法，只是这次要读响应体 |
| WebRTC | 浏览器原生 `RTCPeerConnection` / `getUserMedia` / `getStats` | 无 polyfill 可用也无必要（不支持的设备本来就要降级） |
| 录音 | 原生 `MediaRecorder`（运行时探测 MIME） | 引 `recordrtc` 之类会进一个 200KB+ 的包，而它内部仍是 `MediaRecorder` |
| UI | 既有 `styles.css` + `data-theme` + `ActionSheet` + `Avatar` + `SubPage` | PRD §11.1 明确禁止引入第二套设计语言 |
| TURN | 既有 `crypto/hmac` 手写 HMAC-SHA1 凭证 | coturn REST 凭证算法只有 6 行 |

**npm 依赖增量：0。Go module 增量：0。** 前端包体增量 ≈ 新代码本身（估
40–60KB 未压缩，压缩后 ~15KB），不动 vendor。

---

## 4. 文件清单

### 4.1 新增

| 路径 | 职责 |
|---|---|
| `server/internal/store/migrations/0037_av.sql` | 语音消息列与 CHECK 扩围、`call_sessions` 建表与索引 |
| `server/internal/avcall/registry.go` | 每节点内存登记表：活跃会话、账号忙标记、按设备反查 |
| `server/internal/avcall/session.go` | `Session` 结构、服务端 3 态迁移表、`Result`/`Reason` 枚举 |
| `server/internal/avcall/service.go` | 编排：发起 / 上行分流 / 45s 定时器 / 终结落库 / 多设备抢占 |
| `server/internal/avcall/deliver.go` | `Deliverer` 接口 + 本地 Hub 实现 + 远端 S2S 实现 |
| `server/internal/avcall/turn.go` | coturn `use-auth-secret` 短期凭证生成 + `IceServer` 结构 |
| `server/internal/avcall/sweeper.go` | `call_sessions` 30 天 TTL 清理循环（1h tick） |
| `server/internal/avcall/errors.go` | 对外错误码常量（`peer_offline` / `peer_busy` / …） |
| `server/internal/store/calls.go` | `InsertCallSession` / `ListCallSessionsByPeer` / `DeleteCallSessionsBefore` / `RelayUsage` |
| `server/internal/httpapi/calls.go` | `POST /calls`、`POST /calls/{id}/signal`、`GET /calls/sessions` |
| `server/internal/httpapi/av_config.go` | `GET /av/config`：开关 + 短期 TURN 凭证 |
| `server/internal/httpapi/voices.go` | `POST /voices`：音频容器嗅探 + 复用图片密文管线 |
| `server/internal/httpapi/admin_calls.go` | `GET /admin/calls/relay-usage`（只读聚合，D2） |
| `server/internal/httpapi/federation_call.go` | S2S 入站 `POST /federation/call/signal` |
| `web/src/av/probe.ts` | **事实层**：`probeA()` / `probeB()` / `probeSecureContext()` / UA 与 MIME 解析，只产出 `Facts`，**不含任何 A/B 产品结论** |
| `web/src/av/pipeline.ts` | **决策层**：四步流水线（②单维度定码 / ③微信叠加 / ④跨维度校验）+ `kind`/文案映射表 |
| `web/src/av/useAvCapability.ts` | 唯一能力入口 hook（跑 `pipeline` 一次出三维度结果 + sessionStorage 按 origin 缓存） |
| `web/src/av/media.ts` | 媒体唯一出入口：`acquireMic()` / `acquireCamera()` / **`releaseMedia()`（8 个出口）** |
| `web/src/av/wechat.ts` | `AV_WECHAT_BRANCH` 常量 + `MicroMessenger` UA 解析 |
| `web/src/av/recorder.ts` | `MediaRecorder` 封装：MIME 运行时探测、60s 上限、中断处理 |
| `web/src/av/player.ts` | 单例 `<audio>`：全局同时只播一条、播放进度、错误降级 |
| `web/src/av/webrtc.ts` | `PeerSession`：采集 / PC / ICE / `getStats()` 判 `relay_used` |
| `web/src/av/signal.ts` | 上行 REST 封装 + `/av/config` 缓存（**帧语法已拆出，见下一行**） |
| `web/src/av/callFrames.ts` | **帧语法（纯类型 + 判别函数）**：`CallFrameType` / `callFrameTypeOf()` / 7 种帧的 data 类型。**零 import** —— 见下方「为什么这两个文件原设计里没有」 |
| `web/src/av/callMachine.ts` | 客户端 10 态状态机（含 `preparing`，reducer 纯函数，可单测） |
| `web/src/av/frameToAction.ts` | **帧 → `CallAction` 的翻译表（纯函数）**：`actionForFrame(type, data)`。只依赖 `callMachine` 的类型与 `callFrames` 的判别，**不碰 React** |
| `web/src/av/CallProvider.tsx` | 唯一通话状态持有者：订阅帧、适配、归约、暴露 `useCall()`（**职责边界见下方硬约束**） |
| `web/src/av/CallOverlay.tsx` | portal→body 的全屏覆盖层（来电/通话同一组件的两形态） |
| `web/src/av/VoiceRecorderBar.tsx` | 按住说话的录制浮层（计时/波形/上滑取消） |
| `web/src/av/VoiceMessage.tsx` | 语音气泡（时长映射宽度/波形/进度/过期占位） |
| `docs/ARCH-AV-v1.0.md` | 本文件 |
| `docs/ARCH-AV-sequence.mermaid` | 五条主链路的时序图（媒体时序 / 同节点 / 跨节点 / 45s / 语音发送） |
| `docs/ARCH-AV-class.mermaid` | 新增类型的关系图 |

> 两个 mermaid 文件名**故意不叫** `sequence-diagram.mermaid` / `class-diagram.mermaid`
> —— 那两个文件是 v0.8.0 的既有产物（IM 基座），不能被本需求覆盖。

#### 为什么 `callFrames.ts` / `frameToAction.ts` 原设计里没有（不是漏写，是两个决定被推翻）

| 原设计 | 现在 | 为什么推翻 |
|---|---|---|
| 帧语法（`CallFrameType` + `callFrameTypeOf`）留在 `signal.ts` | 搬到 `callFrames.ts`，**零 import** | `signal.ts` 顶部 `import { api }`。于是**任何想用 `callFrameTypeOf` 的地方 —— 包括纯逻辑自测 —— 都得把整个 REST 客户端拉进依赖图** |
| 帧 → 动作的翻译写在 `CallProvider` 内部 | 拆成 `frameToAction.ts` 纯函数 | `CallProvider` 带 React 与订阅生命周期，**测不动**；而这张映射表的错法是「看起来对」（帧名拼错、把 `undefined` 当 `''` 判） |

判据一句话：**纯逻辑要能脱离环境跑。** 工程侧的说法更准：**「依赖当模块放，别当环境要」**
—— `api` 是**依赖**（可注入、可绕开、可在自测里换成假的），不该是「用我就要连网」的**环境**。

这也解释 `callFrames.ts` 为什么必须**零 import**：它不是「import 少」，是**结构性地不许依赖任何东西** ——
一旦它 import 了 `api`，「脱离环境跑」立刻失效，拆文件就白拆了。

> **这一条与 §11.1 G4 是同一件事的两面，两处必须一起读**：
> `validateDegrade` **没有名字**（④ 内联在 `runPipeline` 里）⇒ 降级校验只能端到端测；
> `callFrameTypeOf` / `actionForFrame` **原本也没有名字**（一个埋在 REST 客户端里、一个埋在 React 组件里）⇒ 被拆出来**给了**名字 ⇒ 能单独断言。
> **「能不能被单独断言」≈「它有没有名字」** —— 详见 §11.1 的通则一节。

#### 🔴 `CallProvider` 的接线硬约束（排期用，不是风格建议）

`CallProvider` 现在只做四步：**订阅 → 适配（`frameToAction`）→ 归约（`callMachine`）→ 上下文**。
T05 第 4/5 笔还要往里加：**定时器、REST（`listCallSessions`）、媒体采集与建链（`webrtc.ts`）**。

**每加一件事，它就更接近「测不动的胖组件」。** 而本项目已经有两个先例证明这条路通向哪儿：
`signal.ts` 混了 `api`，把纯逻辑（`callFrameTypeOf`）埋了；`runPipeline` 混了 ④，让降级校验只剩端到端可测。

> **每往 `CallProvider` 加一件事，先问「这件事能不能被单独断言」。不能，就地拆出去，不要等它长成 `runPipeline`。**

这不是风格建议 —— 它是 §11.1 那三十多条「时差」的**成因**：
不需要被单独断言的东西，就不会被写成有名字的东西；没有名字就只能靠整条链路验；整条链路一变，描述就跟不上。

### 4.2 修改

| 路径 | 改什么 |
|---|---|
| `server/internal/store/migrations/` | 无。新迁移即 `0037`，现有文件一字不动 |
| `server/internal/config/config.go` | 新增 `AvEnabled` / `AvVideoEnabled` / `AvRelayEnabled` / `AvCrossNodeEnabled` / `TurnSecret` / `TurnURLs` / `TurnTTLSeconds` / `AvRingTimeoutSeconds` / `CallSessionTTLDays` 与对应 `env*` 读取 |
| `server/internal/ws/frame.go` | 新增 `FrameCallInvite`…`FrameCallState` 常量 + 各 `data` 结构体 |
| `server/internal/store/messages.go` | `MessageRow.DurationMS`、`messageColumns` 加列、`CreateMessageParams.DurationMS` |
| `server/internal/store/rooms.go` | 新增 `ShareActiveRoom(ctx, a, b int64) (bool, error)` |
| `server/internal/view/types.go` | `MessageView.DurationMS *int`（`omitempty`）、`CallSessionView`、`AvConfigView`、`IceServerView` |
| `server/internal/httpapi/messages.go` | `kind` 放行 `voice`；voice 分支校验 `blob_id` 归属 + `duration_ms` 范围；服务端合成兜底正文 |
| `server/internal/httpapi/app.go` | 7 条路由注册 + `App.Calls *avcall.Service` 字段 |
| `server/internal/httpapi/federation_msg.go` | 接收端放行 `kind='voice'`（含 `duration_ms` 与 blob 元数据校验） |
| `server/internal/fedsync/outbox.go` | `outboundKindFor` 放行 `voice`；`pushMessage` 带 `duration_ms` |
| `server/internal/federation/wire.go` | `PushMessage.DurationMS`；`CallSignal` / `CallSignalAck` 结构 |
| `server/internal/federation/s2s.go` | 新增 `PostCallSignal(ctx, apiBase, sig) (CallSignalAck, error)` |
| `server/cmd/dangerous-server/main.go` | 装配 `avcall.Service` + `sweeper.Start(ctx)`；未开 `AvEnabled` 时不装配 |
| `web/src/realtime.tsx` | 新增 `subscribeFrames(cb)`：**通用帧广播**，把收到的每一帧交给订阅方自己决定要不要（**不做 `call.` 前缀过滤** —— 见下方「为什么不前缀过滤」，已落 `0387548`）；`call_hint` 通知触发通话记录重拉 |
| `web/src/pages/MainLayout.tsx` | `RealtimeProvider > CallProvider > MainShell`；`CallOverlay` 由 CallProvider 渲染 |
| `web/src/pages/sub/ChatWindowPage.tsx` | 顶栏通话入口（窄屏一个图标→ActionSheet，宽屏两图标）；输入区「按住说话」切换；`kind==='voice'` 渲染 `VoiceMessage`；通话记录提示条合并 |
| `web/src/pages/sub/UserProfilePage.tsx` | 「发消息」下方两个整行按钮（语音通话 / 视频通话） |
| `web/src/components/UiIcons.tsx` | 听筒 / 摄像机 / 麦克风 / 麦克风静音 / 摄像头关闭 / 挂断 六个图标（内联 SVG，与既有一致） |
| `web/src/types.ts` | `MessageView.duration_ms?`、`CallSessionView`、`AvCapability` 相关类型 |
| `web/src/api.ts` | 无结构性改动（`api<T>()` 已够用；AV 接口封装放 `av/signal.ts`） |
| `web/src/styles.css` | **末尾追加** `.av-*` 区块（覆盖层 / 控制条 / 气泡 / 录制浮层 / 入口图标态）；不新建文件 |
| `README.md` | 「关于隐私」补三段通话说明（§10.2）+ 界面中继事实 |
| `deploy/config/server.env.example` | 新增 AV / TURN 变量与注释（含安全组端口清单指引） |
| `VERSION` | `v0.39.0`（**先 bump 再 build**） |
| `CHANGELOG.md` | v0.39.0 条目 |

#### 为什么不前缀过滤（`subscribeFrames` 而不是 `subscribeAvFrames`）

实现时把名字和做法一起改了（`0387548`），理由值得记在这里，因为它是**结构性的**：

**前缀过滤是「知道得更多才能做得更少」** —— 传输层若按 `type.startsWith('call.')` 过滤，就必须懂 AV 的帧命名约定，
于是帧类型加个子类型、改个前缀，就得改传输层（而传输层是被全站共用的）。
通用广播只把「这条我要不要」交给听众自己决定：`CallProvider` 拿 `actionForFrame(type)` 判，不认识就丢。

**一个只知道「有帧来了」的传输层，比一个知道「哪些是 AV 帧」的传输层更难出错。**

代价要写明：每帧都会过一次订阅回调（一个函数调用 + 一次类型判断），换来的是**传输层与 AV 的帧词汇表解耦**。
按本需求的帧量级（信令级，非流媒体）这点开销可以忽略。

### 4.3 测试脚本（**也是发布物，不是「配套工具」**）

**为什么它要进清单**：项目铁律第 4 条 —— **「测试脚本也是发布物：断言过期就发 patch 版。」**
而「发布物」的定义是**它进版本、要跟着回滚、坏了要修**，测试脚本三条都占：

- **它进 Git**（`web/scripts/*.selftest.ts` 已在版本里）；
- **回滚要连它一起回滚** —— 否则旧代码配新断言，红得莫名其妙（或更糟：绿得莫名其妙）；
- **它坏了会静默失效** —— 见下方「闸的验收标准」，这是三者里唯一不会自己报警的。

**稳定锚点用 glob，不用文件名清单**：`web/scripts/*.selftest.ts` + `package.json` 的 `npm run test:av`。
下表是**快照**（2026-11-12 09:2x，HEAD `dd83068` 前后），用来让人知道「现在测了什么」；**要判断有没有漏，去数 glob。**

| 脚本 | 被测对象 | 守的是哪条**可数**的东西 |
|---|---|---|
| `av-pipeline.selftest.ts` | `src/av/pipeline.ts`（真源码，非副本） | 四步流水线的定码优先级与 `degrade` 合法性 |
| `av-callmachine.selftest.ts` | `src/av/callMachine.ts`（纯 reducer） | 10 态迁移；「除 `call.state` 外无帧能收敛终态」是**结构性**的（action 联合里没有那几个成员） |
| `av-ice.selftest.ts` | `src/av/webrtc.ts`（`IceBatcher` + wiring） | 「攒 3 条或 200ms 先到者」——§2.6.1 那条指标的可数落点 |
| `av-voice.selftest.ts` | `VoiceMessage.tsx` 气泡几何段 + `media.ts::pickAudioMime` | 气泡宽度映射与容器优先级 |
| `av-logic-qa.selftest.ts` | `{wechat,probe,pipeline,webrtc}.ts`（QA 独立核验，**与 `av-pipeline` 互不依赖**） | 喂反例：不支持 / 抛异常 / 超时 / 边界值 |
| `av-coverage.selftest.ts` | **装配覆盖率本身**（`src/av/*.ts` 每个文件是否真的被某个自测点过名） | 闸（见下）——**它不是测业务，它测其它五个有没有漏** |

> 🔴 **闸的验收标准不是「它跑绿了」，是「它对一个已知坏输入会红」。**
> 一个永远绿的闸和一个永远绿的检查项**长得一模一样** —— 而闸被提交进版本之后，这种沉默是**长期**的。
> 具体做法只有一条：**故意喂一个已知未覆盖的文件名（或删掉 stage 列表里的一行），看它报不报。** 报 → 闸有效；不报 → 闸坏了，而它会一直说「通过」。
> 这条同样适用于 `av-coverage` 自己的三处易错点：路径拼错、`readdirSync` 扫错目录、正则匹配不到 —— **三种错的共同表现都是「一切通过」。**

**现状（2026-11-12，随本文件同一个 commit 落地）**：`av-coverage.selftest.ts` **已**串进 `test:av` ——
`package.json` 的 `test:av` 现在串 6 条（pipeline / callmachine / ice / voice / logic-qa / **coverage**）。

> 🔴 **这一段曾经写的是反话，值得留个记录。** 本文初稿写的是「还没接进 `test:av`，闸只在
> 有人记得手动跑的时候存在」，而那条改动已经躺在工作区里没提交 —— 如果按当时的稿子提交，
> **文档会在提交的那一刻开始撒谎**，而且撒的是一个「读起来很谦虚、很像在自我批评」的谎，
> 比自夸更难被发现。判据：**写「现状」之前先跑一次，别凭印象写。**
> 同族事故：`frame.go:341` 把「类型域 3 个值」和「生产者 1 个值」写进一句话；
> `0 命中 / 现在是红的` 不带时刻。**描述状态永远比描述规则更容易过期。**

闸的验收自检已按上面的标准做过，且**是分层的**：`1.1`–`1.5` 验「判据本身」（行注释不算装配、
块注释不算、真代码里算、glob 里的 `/*` 不吃掉后文、react 例外只认 `from 'react'`），
`2.1` 防空真（`scripts/` 或 `src/` 扫到 0 个文件时不许绿着退出）。

---

## 5. 数据结构与接口

### 5.1 迁移 `0037_av.sql`（DDL 草案）

> 单事务内执行，**不写 BEGIN/COMMIT**（`store.applyOne` 负责）。
> 文件头注释请按仓库惯例写清「为什么」，不要只写「做了什么」。

```sql
-- ═══════════════ 0037_av.sql · v0.39.0 ═══════════════
-- 语音消息（kind='voice' + duration_ms）与通话事件表（call_sessions）。

-- ── A. messages 放行 kind='voice' ───────────────────────────────
-- 🔴 0004 的列级 CHECK 是 kind IN ('text','image','system')，
--    不加 'voice' 的话每一条语音消息都会 23514 失败、整条迁移事务回滚。
ALTER TABLE messages DROP CONSTRAINT IF EXISTS messages_kind_check;
ALTER TABLE messages ADD  CONSTRAINT messages_kind_check
  CHECK (kind IN ('text','image','voice','system'));

-- 🔴 第二个拦路虎：0004 的匿名表级 CHECK 写死了「只有 image 能有 blob_id」。
--    语音消息同样需要 blob_id，不改这里 100% 插不进去。
--    ⚠️ Postgres 给匿名约束自动命名（messages_check / messages_check1），
--    写迁移前**必须**先在真库上确认名字：
--      SELECT conname, pg_get_constraintdef(oid) FROM pg_constraint
--       WHERE conrelid = 'messages'::regclass AND contype = 'c';
--    确认后把下面的名字替换成实际值；两条 DROP 都带 IF EXISTS 不会报错，
--    但漏掉真名会导致「新约束加上了、旧约束还在拦」—— 表现为语音消息
--    永远 23514，而迁移显示成功。
ALTER TABLE messages DROP CONSTRAINT IF EXISTS messages_check1;
ALTER TABLE messages ADD  CONSTRAINT messages_blob_kind_check
  CHECK ( (kind IN ('image','voice') AND blob_id IS NOT NULL)
       OR (kind NOT IN ('image','voice') AND blob_id IS NULL) );

-- ── B. 明文时长列（气泡宽度映射必须，不能塞进密文）───────────────
ALTER TABLE messages ADD COLUMN IF NOT EXISTS duration_ms INT;
ALTER TABLE messages DROP CONSTRAINT IF EXISTS messages_duration_ms_check;
ALTER TABLE messages ADD  CONSTRAINT messages_duration_ms_check
  CHECK ( (kind = 'voice' AND duration_ms IS NOT NULL
           AND duration_ms BETWEEN 1 AND 60000)
       OR (kind <> 'voice' AND duration_ms IS NULL) );

-- ── C. 通话事件表（D1：最小字段，不含 IP / 媒体 / 任何可还原内容）──
-- 只在**终结时**写入一行（见架构 §2.4）。因此不存在「未完成的僵尸行」，
-- 不需要「重启后修复未完成呼叫」的逻辑。
-- 🔴 本表**不参与联邦复制**（无 home_node / fed_seq / origin_node）：
--    它是按节点本地的事件副本，跨节点通话由两节点各写自己的一行。
--    加进复制反而会 PK 冲突，也会让「谁在什么时候打过给谁」多存一份。
--  🔴 **禁止给这张表加 `busy` 列（任何名字的「忙标记列」都不许加）。**
--     本列必为 NULL：`busy` 是**裁决体的瞬时语义**（`federation.CallSignalAck.Busy`，
--     见 §5.3 ⑦），描述「这一瞬间我这台机器上这个人的设备全占线」——
--     **没有任何时刻值得让它成为库里的事实**。库里的事实是 `result='busy'`
--     （终态的一种，见下面的 result 闭集），两处同时存在就是两个真相源，
--     而「写哪个、读哪个」会在半年内长成两套互不认识的判据。
--     判据：这一列今天**没有消费者**，加它只是为了"看起来完整"。
CREATE TABLE IF NOT EXISTS call_sessions (
  -- call_id 用 TEXT 存 "call_<hex>"，与既有 message_id / blob_id 同一套
  -- crypto.NewCallID 生成规则；**不用 uuid 类型**（PRD §11.2 写的是 "uuid"，
  -- 指语义唯一，不是 PG 类型 —— 见 §9.3 X21）。理由：全站 ID 都是
  -- 带前缀的 TEXT，混入一个 uuid 列会让日志/排查多一次格式转换。
  call_id     TEXT PRIMARY KEY,
  caller_id   BIGINT      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  callee_id   BIGINT      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  media_type  TEXT        NOT NULL,          -- audio | video（与 invite.media_type 同名同值）
  result      TEXT        NOT NULL,
  reason      TEXT        NOT NULL DEFAULT '',
  started_at  TIMESTAMPTZ NOT NULL,          -- invite 送达（振铃开始）
  ended_at    TIMESTAMPTZ NOT NULL,
  duration_ms INT         NOT NULL DEFAULT 0,
  relay_used  BOOLEAN     NOT NULL DEFAULT false,
  -- 中继字节数（Q8「必须记录用量」的落点）。来自 getStats() 的
  -- bytesSent/bytesReceived 汇总，**只在 relay_used=true 时非零**。
  -- 用途：成本可见性（阿里云账单的前瞻指标），不参与任何拦截判定（Q8 / §13.3 N1）。
  -- 客户端上报的是「本端视角」的两个方向：in = 收到，out = 发出；
  -- 服务端不做换算、不猜对端 —— 拿不到就写 0，不编造。
  relay_bytes_in  BIGINT   NOT NULL DEFAULT 0,
  relay_bytes_out BIGINT   NOT NULL DEFAULT 0,
  -- 写入本行的节点号。纯排查用，**绝不参与路由/授权/推送判定**。
  -- 不叫 home_node：那个词在本项目里指的是「账号归属」，混用会诱导人拿它做判断。
  recorded_by_node SMALLINT NOT NULL DEFAULT 0,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT call_sessions_media_check  CHECK (media_type IN ('audio','video')),
  CONSTRAINT call_sessions_result_check CHECK (result IN
    ('ended','missed','rejected','failed','busy','canceled')),
  CONSTRAINT call_sessions_span_check   CHECK (ended_at >= started_at),
  CONSTRAINT call_sessions_self_check   CHECK (caller_id <> callee_id),
  CONSTRAINT call_sessions_node_check   CHECK (recorded_by_node BETWEEN 0 AND 1023),
  -- 只有真通过电话的两种终态才允许带时长：
  -- ended（正常挂断）与 failed（通话中网络中断，T17）。
  -- missed/rejected/busy/canceled 一定是零时长 —— 这条约束能挡住
  -- 「客户端上报了错字段」这类脏数据。
  CONSTRAINT call_sessions_duration_check
    CHECK (duration_ms >= 0 AND (duration_ms = 0 OR result IN ('ended','failed'))),
  -- 字节数只允许非负；relay_used=false 时必须是 0（避免「没走中继却有流量」的脏数据）
  CONSTRAINT call_sessions_relay_bytes_check
    CHECK (relay_bytes_in >= 0 AND relay_bytes_out >= 0
           AND (relay_used OR (relay_bytes_in = 0 AND relay_bytes_out = 0)))
);

CREATE INDEX IF NOT EXISTS call_sessions_caller_idx
  ON call_sessions (caller_id, started_at DESC);
CREATE INDEX IF NOT EXISTS call_sessions_callee_idx
  ON call_sessions (callee_id, started_at DESC);
-- 中继时长聚合（Q8 的管理侧只读查询）走这条部分索引。
CREATE INDEX IF NOT EXISTS call_sessions_relay_idx
  ON call_sessions (started_at) WHERE relay_used;
-- 30 天 TTL 清理的扫描键。
CREATE INDEX IF NOT EXISTS call_sessions_created_idx
  ON call_sessions (created_at);

-- 🔴 本版**不新增** admin_audit 动作名：中继用量查询是只读的，
--    不写审计。admin_audit_action_check 保持 0033/0036 的值不动。
```

**迁移自检（写进任务验收）**：

```sql
-- 迁移后必须三条都过
INSERT INTO messages (message_id, conversation_type, conversation_key, sender_id,
                      peer_id, kind, content_cipher, blob_id, duration_ms)
VALUES ('msg_test_voice','direct','d:1:2',1,2,'voice','\x00'::bytea,'blob_x',12000);
ROLLBACK;   -- 在事务里试插，不留数据
```

### 5.2 信令帧 schema（下行，WS；上行走 REST）

外层沿用 `ws.Frame`：`{v:1, type, ts, data}`。**全部为服务端→客户端**。

```jsonc
// call.invite   被叫侧：全屏来电界面
{ "call_id":"call_18f2...", "seq":1, "media_type":"audio"|"video",
  "from":{ "id":7,"username":"alice","nickname":"A","avatar_object":null },
  "started_at":"2026-11-12T10:00:00Z", "ring_timeout_ms":45000 }

// call.ringing  主叫侧：确认对端已开始振铃（文案 → 「正在等待对方接听」）
//   ▸ seq 与本次 invite **同号**（Invite 只发一次号，两帧共用；见下「生产者」表）
{ "call_id":"...", "seq":1 }

// call.accept   主叫侧：被叫已接听 → 主叫建 PC、发 offer
{ "call_id":"...", "seq":2 }

// call.reject   主叫侧：被叫拒接（不回 busy，语义不同）
//   ▸ **保留常量，当前无生产者**：拒接表现为 call.state{state:'ended',result:'rejected'}
{ "call_id":"...", "seq":2 }

// call.cancel   被叫侧：主叫取消
//   ▸ **保留常量，当前无生产者**：取消表现为 call.state{state:'ended',result:'canceled'}
{ "call_id":"...", "seq":2, "reason":"caller_cancel" }

// call.busy     主叫侧：对端在通话中
//   ▸ **保留常量，当前无生产者**：忙表现为 call.state{state:'ended',result:'busy'}
{ "call_id":"...", "seq":2 }

// call.offer / call.answer
{ "call_id":"...", "seq":3, "sdp":"v=0\r\n..." }

// call.ice      ▸ 批量（见 §2.6.1）：**永远是数组**，单条也包成数组
//               ▸ 服务端 nil 切片会序列化成 null（`omitempty` 没加），前端写 `?? []`
{ "call_id":"...", "seq":4,
  "candidates":[ { "candidate":"candidate:...", "sdp_mid":"0", "sdp_mline_index":0 },
                 { "candidate":"candidate:...", "sdp_mid":"0", "sdp_mline_index":0 } ] }

// call.hangup   对端挂断
//   ▸ **保留常量，当前无生产者**：挂断表现为 call.state{state:'ended',result:'ended'}
{ "call_id":"...", "seq":5, "reason":"peer_offline"|"network"|"background"|"" }

// call.state    终态快照 / 状态纠偏（幂等权威）
//   ▸ result / reason / ended_at 三个字段带 `omitempty`，非终态帧里**整个字段不存在**
{ "call_id":"...", "seq":6, "state":"ringing"|"connected"|"ended",
  "result":"ended"|"missed"|"rejected"|"failed"|"busy"|"canceled",
  "reason":"no_answer"|"caller_cancel"|"ice_failed"|"network"|
           "peer_offline"|"background"|"answered_elsewhere"|"restart"|"",
  "duration_ms":0, "started_at":"...", "ended_at":"..." }
```

**「生产者」表 —— 11 个常量里只有 7 个真的有帧被发出去**（前端按这张表写 handler；T04 / T05 要照抄的订阅清单与上报口径见 §9.4）：

| 帧 | `data` 结构 | 唯一的写点（生产者） | 状态 |
|---|---|---|---|
| `call.invite` | `CallInviteData` | `Service.Invite`（扇出**之前**构造一次，各节点原样复用同一帧）+ `Service.Inbound` 的 ring 分支（对端节点投递 / 重复投递重推） | ✅ |
| `call.ringing` | `CallControlData` | `Service.Invite` 的 `Delivered` 成功之后（只推主叫，seq 与 invite 同号） | ✅ |
| `call.accept` | `CallControlData` | `Service.drive` 的 `accept` 分支（只推主叫） | ✅ |
| `call.offer` | `CallSDPData` | `Service.drive` 的 `offer` 分支（推对端 + 跨节点 relay） | ✅ |
| `call.answer` | `CallSDPData` | `Service.drive` 的 `answer` 分支（同上） | ✅ |
| `call.ice` | `CallICEData` | `Service.drive` 的 `ice` 分支（1 批上行 ↔ 1 帧下行，不拆不并） | ✅ |
| `call.state` | `CallStateData` | `Service.finalize`（`failLocal` / `onRingTimeout` 都走它）+ `Service.drive` 的 accept 分支（`answered_elsewhere`）+ `Service.Inbound` 的 relay 分支 | ✅ **终态唯一权威** |
| `call.reject` | `CallControlData` | **无** | 🚫 保留常量，当前无生产者 |
| `call.cancel` | `CallControlData` | **无** | 🚫 保留常量，当前无生产者 |
| `call.busy` | `CallControlData` | **无**（连映射都没被走到） | 🚫 保留常量，当前无生产者 |
| `call.hangup` | `CallControlData` | **无** | 🚫 保留常量，当前无生产者 |

> **为什么留着这四个常量**：它们是帧命名空间的**保留字**，删常量要连带改
> `frameTypeForAction` 的映射表，属净负收益。但「有常量」**不等于**「有帧」——
> 前端按常量表写 handler 是这轮最容易犯的错：写了四个永远不会进来的分支，
> 而真正决定终态的 `call.state` 反倒没当成唯一出口。
>
> **🔴 T04 硬要求：除 `call.state` 外，不许任何帧驱动 UI 收敛。**
> `call.busy` / `call.reject` / `call.cancel` / `call.hangup` **不许写 handler**；
> 即使写了，也必须保证「不依赖它们也能收敛到终态」。
> 判据：把这四个 `case` 全删掉，通话的每一条路径（接通 / 拒接 / 取消 / 挂断 / 超时 /
> 忙 / 对端离线 / ICE 失败 / 双设备抢占）都必须照样收敛到终态界面。

**`omitempty` 的三个字段：前端必须按「可能不存在」写**

| 字段 | 不出现在 JSON 里的时机 | 写错会出什么现象 |
|---|---|---|
| `data.result` | `state != 'ended'`（ringing / connected 帧） | `data.result === ''` **永远为假**（类型不同：`undefined !== ''`）。这么写的分支永远不进 → 终态文案与通话记录拿不到 `result`，界面停在「通话结束」而分不清是拒接还是超时。正确写法：`data.result ?? ''`，或显式判 `=== undefined` |
| `data.reason` | 没有原因码时 | 同上；`switch (data.reason)` 会落到 `default`，把「无原因」渲染成「未知原因」 |
| `data.ended_at` | `state != 'ended'` | `new Date(undefined)` = **Invalid Date**，`Date.now() - new Date(undefined)` = `NaN` → 界面显示 `NaN 秒` / `NaN:NaN`，而且**不报错**。必须先判存在再算 |

> 这三个字段的共性：**「字段不存在」和「字段是空串」在 JS 里不是一回事**。
> 服务端用 `omitempty` 表达「无」，前端用 `=== ''` 表达「无」—— 两者永远不会相等。
> 这不是风格问题：**它让「无数据」静默变成「有数据但值是空的」**，而这种错在真机上
> 表现为「文案不对」，在单测里表现为「通过」（mock 里字段总是有值）。

> **🔴 显式禁令：`state` 是闭集三值 `ringing | connected | ended`，永远只有这三个。**
> `canceled` 是 **`result`** 的词，**不是 `state` 的词**。任何把 `canceled` 写进
> `state` 的帧都是 bug——包括「双设备竞态，其余设备收到 answered_elsewhere」
> 这个场景，它的正确形状是 `state:'ended', result:'canceled', reason:'answered_elsewhere'`。
>
> 为什么必须钉死：给 `state` 加第四个值，客户端 `call.state` 解析就要多一个分支，
> 而那个分支**只在双设备竞态下才会走到**——是最不容易被测到的一支，最不该给它独立语义。
> 本文 v1 草稿在 §2.3 写过一次 `state:'canceled'`，**已作废**，以本禁令为准。

**`call.invite.media_type` 的三条语义（PRD §11.3 定稿，实现不得违反）**：

1. **取值只有 `audio` / `video`**，禁止 `video-or-audio` 这类暧昧值——被叫侧只凭
   它决定来电文案（"邀请你语音通话" / "邀请你视频通话"），**不做二次判断**。
2. **它是 UX 提示（主叫意图），不是媒体事实。** 真实媒体由 SDP / 轨道决定：
   `video` 轨真的到了才显示视频区。"邀请你视频通话"配一条只有音频的 SDP
   **完全合法**（主叫在 `calling` 期间摄像头被拒就是这个情形）。
3. **`invite` 不携带 `downgraded_from`**（以及任何"降级来源"字段）——
   发起时摄像头结果**尚不可知**，带了就是编造。摄像头降级由端侧 UI 的
   一句说明承担（§2.9 步 5）。**本文件 v1 草稿里的 `downgraded_from` 全部作废。**

#### 幂等与序号（两个独立计数器，必须分清）

| 计数器 | 谁分配 | 作用域 | 规则 |
|---|---|---|---|
| **下行 `seq`** | 控制器（主叫节点）**单点递增** | 每 `call_id` 一个 | 客户端记 `lastSeq`；`seq <= lastSeq` **整帧丢弃**。用途：WS 重连/重复推送后不重复应用，且能识别乱序 |
| **上行 `seq`** | 发送方客户端，按 `(call_id, device)` 各自递增 | 每 `call_id` × 设备 | 服务端记 `lastUplinkSeq[call_id][device]`；`<=` 直接返 200 幂等（不重复处理）。用途：REST 网络重试 |

**为什么是两套而不是一套**：上行来自两个独立设备并行写入，用单点计数器就要
对每个候选做一次 CAS，且「谁的 seq 有效」变成竞态问题；两套计数器各自单调、
各自用途单一，没有共享写点。

#### 跨节点 relay 的上行帧：**seq 由控制器重新发号**（不是透传客户端原值）

被叫设备的上行（`offer` / `answer` / `ice` / `accept`）经对端节点转到控制器后，
**控制器必须用 `NextSeq(callID)` 重新发号**，再推给主叫。**不许**把被叫设备的
**上行** seq 当**下行** seq 直接透传 —— 那是把两个独立计数器混进同一个命名空间，
客户端按 `(call_id, seq)` 去重时会**随机丢帧**，而丢的偏偏可能是 ICE 候选
（表现是「偶尔接通没声音」）。

> **🔴 硬条件一：重发号必须与下行共用同一个 `s.NextSeq(callID)` 计数器。**
> 若为「上行来的帧」另起一个计数器，两个计数器会产出**相同的 seq 值**，
> 客户端拿到 `(call_id, seq)` 相同的两帧时分不清属于哪个序号空间——
> **结果还是随机丢帧，只是换了个原因**。一个 `call_id` 只能有一个发号器，
> 就是控制器里那一个。
>
> **🔴 硬条件二：对端节点把帧推给本机设备时，必须用控制器重发后的 seq**，
> 不得保留客户端原始值。否则同一通电话里主叫看到的是控制器发的 seq、
> 被叫看到的是客户端原值，两端对「这帧是不是新的」判断不一致。
> 实现上这由「`forward()` 重建 data、控制器重发号后再下发」结构性保证，
> **不要在对端节点二次改号**（那等于第三个发号器）。

**客户端去重只有一条规则，不按帧类型开特例**：

| 客户端存什么 | 与谁比较 | 规则 |
|---|---|---|
| `lastDownSeq` | **只与收到的下行 `seq` 比** | `seq <= lastDownSeq` → 整帧丢弃；否则应用并更新 |
| `lastUpSeq` | 只与自己发的上行 `seq` 比 | 每次发送 +1，用于 REST 重试幂等 |

**去重键是 `(call_id, seq)`，而且必须按本设备记账** —— 下面三句都是硬要求：

1. **`lastDownSeq` 按 `call_id` 各存一份**，不跨通话复用（`seq` 是每 `call_id` 一个计数器）。
2. **同一 `seq` 会出现在不同设备上**，这不是重复：`Invite` 只发一次号，`invite`（发给被叫设备）
   与 `ringing`（发给主叫）**共用同一个 seq**；`accept` 与随后的 `answered_elsewhere`
   也是同一个 seq 发给不同设备。所以「我见过 `seq=1`」只对自己这台设备成立，
   **多设备之间不能共享水位**（共享了 = 一台设备收到的帧会把另一台的帧挤掉）。
3. **不加 `frame_type` 进键。** 加了以后，「服务端违约给同一设备发同 `seq` 两帧」
   会**静默通过**（类型不同就不去重）；不加则表现为**丢帧**（可见）。
   **与其让不变量被悄悄放宽，不如让它一违反就露出来。**
   dev 模式下补一条可执行要求：收到「同 `(call_id, seq)` 但 `frame_type` 不同」时
   `console.error` —— 这是「服务端违约当场现形」的唯一实现手段（线上静默丢帧即可）。

> **🔴 顺着第 3 条往下推一步，有个洞必须写出来**：既然去重键里没有 `frame_type`，
> 那么「**同一个 `seq` 只出现在设备集合不相交的两帧上**」就是一条**必须成立的不变量**。
> 它今天成立，靠的是扇出关系（`invite` 只发被叫、`ringing` 只发主叫），
> **但没有任何东西守着它**：代码里没有断言、测试里没有用例、注释里没写。
> 将来谁让某一帧同时推给两端，同一个 `seq` 就会在一台设备上出现两次 → 被静默丢弃，
> 表现是「偶尔某一帧没到」，而两端状态机各自都能收敛，所以**日志干净、复现困难**。
> **改动任何推送目标集合之前，先问一句**：这会不会让两个同 `seq` 的帧落到同一台设备上？

> **禁止按帧类型分别决定是否去重**（如「`ice` 不去重、只对 `call.state` 排序」）。
> 一旦有两条规则，实现者必然漏掉其中一条：漏「去重」→ WS 重连时重复 `addIceCandidate`
> 与重复 `setRemoteDescription`；漏「排序」→ 终态帧被旧帧覆盖。**统一一条，永远不用想。**
> 前提是上面的硬条件一成立——`seq` 单点单调时，统一去重才是安全的；
> 若哪天有人给某个帧类型单独发号，这条统一规则会立刻失效，**所以硬条件一是这里的根基**。
>
> **另一个必须写死的禁令：上行 `seq` 不许写进 `lastDownSeq`。** 两个计数器独立递增，
> 混用会让客户端把自己发过的序号当成「已见过的下行序号」，**直接静默丢帧**。

#### 上行信令 body

```jsonc
POST /api/v1/calls/{call_id}/signal
{ "action":"accept"|"reject"|"cancel"|"answer"|"offer"|"ice"|"ice_failed"|"hangup",
  "seq":1,
  "sdp":"...",                       // answer 时
  "candidates":[                     // ice 时：数组，单条也包成数组（§2.6.1）
    { "candidate":"...", "sdp_mid":"0", "sdp_mline_index":0 } ],
  "reason":"busy",                   // reject 时必填；被叫本地忙必须发这个（§2.3）
  "device_key":"<客户端稳定设备键>",   // accept 时必填：多设备抢占靠它
  "active_ms":0,                     // hangup 时可带：客户端自测的通话时长
  "relay_used":false,                // hangup 时可带：getStats() 判定结果
  "relay_bytes_in":0,                // 🔴 hangup 时必须带：getStats() 汇总的中继入向字节
  "relay_bytes_out":0,               // 🔴 hangup 时必须带：中继出向字节
  "media_state":{ "muted":false, "cam_off":false } }
```

> **🔴 `relay_bytes_in` / `relay_bytes_out` 不报 = Q8 成本可见性整块静默失效。**
> 这两列（`call_sessions.relay_bytes_in/out`）是「中继到底花了多少钱」的**唯一数据源**，
> 服务端拿不到就写 0。**而 0 与「无数据」在库里长得一模一样** ——
> 报表上会显示「本月中继流量 0」，不是「没有数据」，几个月都不会有人怀疑。
> 前端照本文档的样例拼 body 时若漏了这两个字段，验收也会过（接口 200、通话正常），
> **只有账单会告诉你**。§5.1 的 `call_sessions` 列注释与 §2.6 的 `getStats()` 汇总口径是同一件事。

> **⚠️ 协议纪律：一个字段只能有一种类型。** `candidates` **永远是数组**，
> 即使只有一条也写 `candidates:[c]`，**不允许**出现「有时是数组、有时是对象」
> 两种形状。这类不一致在跨版本兼容时会爆（老客户端按对象解析新服务端的数组，
> 或者反向），而且爆在通话建立的关键路径上。原 v1 草稿里的顶层
> `candidate` / `sdp_mid` / `sdp_mline_index` 三个字段**全部作废**，不要留兼容分支。
> 服务端对数组**不做去重、不排序、不拆包**（ICE 对顺序与重复都不敏感）。

**ICE 候选的类型与服务端上限（定死）**：

| 项 | 规定 | 理由 |
|---|---|---|
| 元素类型 | **只用一个 Go 类型**：上行 `SignalRequest.Candidates` 与下行 `ws.CallICEData.Candidates` 都用 `ws.CallICECandidate` | 两套定义就是给字段名拼错留口子：`sdpMid` / `sdp_mid` 混一次，候选就被静默丢弃 |
| 下行 `omitempty` | `ws.CallICEData.candidates` **没有** `omitempty` → 服务端 `nil` 切片会序列化成 `null` | 所以**前端必须写 `data.candidates ?? []`**；写成 `for (c of data.candidates)` 在 `null` 上会抛 |
| 上行 `omitempty` | `SignalRequest.candidates` **有** `omitempty` —— 但**该结构体只被 decode**（客户端→服务端），tag 对线上字节没有任何影响 | ⚠️ 两个方向不同：下行是 encode、上行是 decode。**不要为了「两边对齐」去改这个 tag**，那是零行为变更的提交，在冻结期不值当；把文档写准就够了 |
| 单批上限 | **64 条** | 不是「防空包」，是**放大效应**：上行信令是唯一把客户端数据原样扇出的路径，无上限时一条手工请求能让对端逐条 `addIceCandidate` 到主线程卡死 |
| 校验 | 空数组 / 超 64 条 / 任一候选 `candidate` 为空串 → **`invalid_call`** | 宁可拒绝一次明显的坏请求，也不要让坏数据进入对端的主线程 |

> 服务端**原样透传**（不拆不并、不去重、不排序），但**校验长度与空串**——
> 「透传」不等于「不校验」，这两件事经常被混为一谈。

**八个上行 `action` 的归属**（`offer` 与 `ice_failed` 别漏，它们也是上行）：

| action | 谁发 | 服务端动作 |
|---|---|---|
| `accept` | 被叫 | CAS `ringing→connected`，取消 45s，向其余设备推 `answered_elsewhere` |
| `reject` | 被叫 | `ended(rejected)`；带 `reason:'busy'` 时是 `ended(busy)`（§2.3） |
| `cancel` | 主叫（振铃期放弃） | `ended(canceled)` |
| `offer` | **主叫** | 原样转 `call.offer` 给被叫 |
| `answer` | **被叫** | 原样转 `call.answer` 给主叫 |
| `ice` | 双向 | 透传 `candidates[]` 数组（§2.6.1） |
| `ice_failed` | 双向（15s 未 connected，T15） | `ended(failed, ice_failed)` 并落库 |
| `hangup` | 双向（已接通后挂断） | `ended(ended)` + `duration_ms` |

> `offer` / `answer` 用 `call.offer` / `call.answer` 帧下行，**不是** `call.ice`；
> 它们与 `ice` 共用同一条 REST 上行通道，只是 `action` 不同。

### 5.3 HTTP 接口契约

所有响应沿用 `writeJSON` / `writeError` 既有形状
（成功裸对象；失败 `{"error":{"code","message"}}`）。

#### ① `GET /api/v1/av/config`（需登录）

一次拿齐「服务端开关 + 短期 TURN 凭证」，客户端在会话内缓存
`min(ttl, 1800s)`，过期重取。

```jsonc
200 { "av": true, "voice_msg": true, "voice_call": true, "video_call": false,
      "relay": true, "cross_node": true, "ring_timeout_ms": 45000,
      "ice_ttl": 3600,
      "ice_servers":[
        { "urls":["stun:lingofstyle.com:3478"] },
        { "urls":["turn:lingofstyle.com:3478?transport=udp",
                  "turn:lingofstyle.com:5349?transport=tcp"],
          "username":"1793900400:7",
          "credential":"base64(hmac-sha1(turn_secret, username))" } ] }
```

- `av=false` 时 `ice_servers` 返回空数组、其余全 false。
- `relay=false`（`DANGEROUS_AV_RELAY_ENABLED=false`）时**不下发 turn: 条目**
  —— 客户端不该拿到一个明知不可用的中继。
- 未配 `DANGEROUS_TURN_SECRET` → 只下发 STUN，且 `relay:false`。
- 凭证 TTL ≤ 3600s（PRD P0-10 ①），username 里的过期时间戳由 coturn 校验，
  服务端不需要存任何东西。

#### ② `POST /api/v1/calls`（发起）

```jsonc
req  { "peer_id":9, "media_type":"audio"|"video", "client_call_id":"<newId()>" }
201  { "call_id":"call_...", "state":"ringing", "media_type":"audio",
       "peer":{ "id":9,"username":"bob","nickname":"B","avatar_object":null },
       "ring_timeout_ms":45000 }
```

错误码（**全部发生在任何 invite 下发之前**，红线：幽灵呼叫 = 0）：

| HTTP | code | 场景 / 文案 |
|---|---|---|
| 400 | `invalid_call` | media 非法 / peer_id 缺失 / 自己呼自己 |
| 403 | `not_callable` | 既非好友也不同群（Q1 / Q5 已决：好友 ∪ 同群非好友） |
| 409 | `self_busy` | 主叫自己在通话中 |
| 409 | `peer_busy` | 对端在通话中（扇出回执 busy） |
| 409 | `peer_offline` | 所有节点都没有该账号的在线设备（D7，**不发 invite、不排队**） |
| 503 | `av_disabled` / `av_video_disabled` / `av_cross_node_disabled` | 功能开关 |
| 503 | `relay_unavailable` | 需要中继而 relay 未启用（跨节点且双方都在对称 NAT 时才会走到） |
| 429 | `rate_limited` | 单账号每分钟发起上限（防骚扰，默认 6） |

`client_call_id` 幂等：同一 `client_call_id` 重复 POST 直接返回既有 `call_id`
（照抄 `client_msg_id` 的成熟做法，避免「点两次响了两次」）。

> **🔴 方法警告（不只是这一处字段说明）：201 的 body 由 handler 手工拼装，
> 不要按 `InviteResponse` 结构体推断返回字段。**
> `InviteResponse.Peer` 的 tag 是 `json:"-"`（`Existing` 也是），任何「把结构体直接
> `writeJSON` 出去」的路径都会**丢掉 `peer`** —— 看起来 201 就不返回对端信息。
> 但真实实现是 handler 另拼了一个 map，`peer` 确实返回。
> **只看结构体会得出一个错误结论，而且这个结论看上去非常合理**（"tag 是 `-`，
> 那当然不返回"）。这是本项目同一族的第 N 例：`storage_path=''` 被当成稳态
> （真相是懒加载前的样子）、`PublicAccount` 没有状态字段（状态在别处 join）、
> `/av/config` 的下发形状由 view 层决定而不是由 config 结构体决定。
> **通则**：判断「某个接口返回什么」，必须读**写入路径**（handler / 序列化点），
> 不能只读**声明**（结构体 / 文档 / 注释）。

#### ③ `POST /api/v1/calls/{call_id}/signal`

```jsonc
200 { "ok":true, "seq":3, "state":"connected" }
409 { "error":{ "code":"call_state_invalid", ... } }   // 动作与状态不匹配
410 { "error":{ "code":"call_not_found", ... } }        // 已终结或本节点无此会话
403 { "error":{ "code":"not_call_party", ... } }        // 不是我参与的通话
```

> 顺一条同族说明：`ok:true` 是 **handler 拼的**，`SignalResponse` 结构体里**没有**这个字段
> （它只有 `seq` / `state`）。前端按 body 写、不按结构体写 —— 与上一节 201 的警告同一条纪律。
> **另外：不要拿 `ok` 当成功判据。** 前端一律**以 HTTP 状态码为准**（2xx 成功），
> `ok` 只是给人看的冗余字段；哪天它被删掉，按 `ok` 判断的代码会**静默走进失败分支**
> （`undefined` 为假），而不报任何错。错误一律走 `{"error":{code,message}}`。

#### ④ `GET /api/v1/calls/sessions?peer_id=9&limit=50&before=<RFC3339>`

只返回 `caller_id`/`callee_id` 含我的行。用于 §2.7 的派生提示条。

```jsonc
200 { "sessions":[
  { "call_id":"call_...", "media_type":"audio", "result":"missed", "reason":"no_answer",
    "mine":"caller"|"callee", "started_at":"...", "ended_at":"...",
    "duration_ms":0, "peer_id":9 } ], "has_more":false }
```

#### ⑤ `POST /api/v1/voices`（multipart，需登录）

字段：`file`（音频容器）、`conversation_type`、`peer_id` / `room_id`。
服务端：好友 / 群成员校验、禁言校验（与 `handleUploadImage` 同口径）→
容器嗅探（只接受 `audio/webm`(EBML `1A45DFA3`)、`audio/mp4`(`ftyp`)）
→ `Seal(bytes, ImageAAD(blobID))` → `image_blobs` 落一行
（`mime` 取嗅探结果、`width/height=0`、路径 `images/YYYY/MM/<id>.bin`）→
`{ "blob_id":"blob_...", "expires_at":"...", "mime":"audio/webm", "byte_size":N }`。

上限 4 MiB（60s 音频最坏情况约 480KB，留 8 倍余量），超限 413
`payload_too_large`。**不写任何明文音频到磁盘**。

#### ⑥ `GET /api/v1/admin/calls/relay-usage?from=&to=&group_by=account|day`

**只读**，仅 admin（`withAdmin`）。Q8 / P0-13 要求的「为将来加护栏留结构」。

```jsonc
200 { "items":[
  { "bucket":"2026-11-12", "account_id":7, "username":"alice",
    "media_type":"video", "calls":3, "relay_ms":540000,
    "relay_bytes_in":0, "relay_bytes_out":0 },
  { "bucket":"day", "account_id":7, "media_type":"audio", "calls":8, "relay_ms":900000 } ] }
```

- `group_by=day` 按日期桶；`=account` 按账号汇总（区间内）。按 `media` 拆分
  （PRD Q8 的语音/视频分开计预留结构）。
- 单账号视角 = `caller_id = 我 OR callee_id = 我`，同一个 `call_id` 只计一次。
- **不写审计、不改 `admin_audit_action_check`。**
- **不做任何拦截**（Q8：不设硬上限），本接口只出数。

#### ⑦ `POST /api/v1/federation/call/signal`（S2S）

签名通道（`authenticateS2S`）。**永远返回 200 + 裁决体**，不要用 4xx 表达
「我这台机器上没有这个人」—— 那会被 `S2SError.Retryable()` 归成一类，且调用方
要解析 body 才能知道原因（`directoryPendingErr` 的那个坑不要再踩一次）。

```jsonc
req  { "mode":"ring"|"relay", "call_id":"...", "seq":3,
       "action":"invite"|"accept"|"reject"|"cancel"|"answer"|"offer"|"ice"|"ice_failed"|"hangup",
       "from_account":7, "to_account":9, "media_type":"audio",
       "frame":{ /* 要原样下发的 call.* data，不含 type */ },
       "frame_type":"call.state",       // 可选，见下方「唯一情况」
       "session":{                      // 可选，只在终态帧上有，见下方
         "result":"canceled", "reason":"answered_elsewhere",
         "started_at":"...", "ended_at":"...", "duration_ms":0,
         "relay_used":false, "relay_bytes_in":0, "relay_bytes_out":0 },
       "exclude_devices":["<device_key>"] }
200  { "result":"delivered"|"not_here"|"busy"|"unknown_call",
       "devices":["<device_key>", "..."] }
```

**`frame_type`：只在「帧 `type` 无法由 `action` 推出」时填，目前唯一情况是 `answered_elsewhere`。**

那条帧在协议上不是普通的 `accept` / `reject` / `cancel` 之一（`action` 仍是 `hangup`，
但要下发的 `type` 是 `call.state`）。**这个「唯一情况」是硬约束**：不得因为
「反正有个字段」就随手填——一填就等于给 `action → frame type` 的映射开了个后门，
两条推导路径并存时，将来必然出现「一半帧走映射、一半帧靠字段，而对不上」的局面。
**新增第二个使用场景必须先改本节**，不许在代码里直接填。

**`session`：只在终态帧上出现，是控制器算好的终态快照，供对端节点照抄落自己那一行。**

配一条**为什么**（这条防的是将来有人觉得「对端自己算一下更省一次序列化」）：
**时间与时长的唯一计算方是控制器**。跨节点时两节点各写自己的一行 `call_sessions`，
若两边各自算 `duration_ms`，同一通电话在两台机器上就会有两个值，
而管理侧的 relay 用量聚合（`/admin/calls/relay-usage`）会因此对不上账。
**对端只抄不算** —— 这不是为了少一次序列化，是为了「同一件事只有一个数」。

**被叫节点的判定（`mode=ring`）是「设备级减法」，不是「账号级短路」：**

> **本段表达的事实**：被叫侧先取**本机在线设备**，在同一把锁里判忙并占位，
> 只推给**占到的**设备；一台都占不到就回 `not_here`（这是正常答案，不是错误）。

```
devices := Hub.OnlineDevices(该账号)                  // 本机在线设备
if len(devices) == 0 { return not_here }              // 一台都不在线
if sess, busy := reg.Busy(该账号); busy {
    devices = devices − sess.该账号一侧的占线设备      // 减法，不是 return busy
}
if len(devices) > 0 { 逐个推 invite; return delivered + 实际送达 devices }
return busy                                           // devices 非空但全占线
```

**`result='busy'` 当且仅当 `devices` 非空且全部都在活跃通话中**（条件式定义，展开见
§2.3「`busy` 的定义」）。**`busy` 是设备级结论的聚合，不是账号级的前置判定**——
写成 `if Busy(account) { return busy }` 就是账号级短路，会跳掉上面那次减法，
把「手机在通话、平板空闲」判成忙。占线设备清单取自 Registry 里那通的
`CallerDevices` / `CalleeDevices`，**不需要新数据结构**。

**注意：「挪一下查设备和判忙的先后」修不好这个 bug。** 根因是**判据粒度**（账号 vs 设备），
不是语句顺序——挪完「d1、d2 都在 n1 且 d1 在通话」仍然回 `busy`。

**判据是设备级、不是顺序级**（两个拓扑的对照见 §2.3）：按「账号忙则整台机器不可达」
写，「手机在通话、平板空闲」会被判成 `busy`，主叫白等 45 秒拿到 `missed`，
而不是接通一通本来能接的电话。

> **⚠️ 撤回一处过度设计（v4 补丁）**：本文**曾**要求裁决体再加一个与 `result`
> 正交的 `busy:bool`。**已撤回，不要加。** 理由：那个字段对任何决策都不产生
> 影响——`delivered` 已经压过 `busy`，控制器不会因为「知道对方在别处通话中」而
> 改变行为；加了只会得到一个**没有消费者的字段 + 两个可能互相矛盾的真相源**。
> 真正需要钉死的是**设备级减法**这个判据（`busy` = devices 非空且全部占线），字段不要。

- `mode=ring`：目标账号可能不在这台机器上 → `not_here` 是正常答案。
- `mode=relay`：通话已建立、目标被钉在这台机器上 → 找不到会话答 `unknown_call`。
- `devices` 回执让控制器知道「振铃打到了哪几个设备」，用于 accept 之后向
  **其余设备**推 `answered_elsewhere`。
- `exclude_devices` 支持「接听的那台不必再收到终态帧」。**只有 `mode=relay` 需要。**

### 5.4 服务端状态机（权威迁移表）

> **本段表达的事实**：一通电话只处于三种状态之一；每个「谁、在什么条件下、做了什么」
> 只允许落到一个确定的终点；动作与当前状态不匹配时**状态不变**，只回报当前状态（幂等）。

| 当前 | 动作 | 下一 | 副作用 |
|---|---|---|---|
| `ringing` | `accept`（被叫，首设备） | `connected` | `ConnectedAt=now()`；取消 45s 定时器；向其余被叫设备推 `answered_elsewhere`；占用索引按**设备键**记双方（不是账号，见 §2.3） |
| `ringing` | `accept`（第二台设备，CAS 失败） | — | 只回 200 + 当前 `state`，不改状态；该设备收到 `answered_elsewhere` |
| `ringing` | `reject{reason:'busy'}`（被叫本地已在通话） | `ended(busy)` | 落库 `result=busy`（**不是 `rejected`**，统计上是两件事）；**终态帧** `call.state{state:'ended', result:'busy'}` 给主叫（**没有 `call.busy` 这条帧**，见 §5.2 生产者表） | 
| `ringing` | `reject`（其它 / 无 reason） | `ended(rejected)` | 落库；清忙标记；下行 `call.state` |
| `ringing` | `cancel`（主叫） | `ended(canceled)` | 同上；被叫侧归 `missed` 的**展示**由客户端决定（T6/T13） |
| `ringing` | 45s 定时器 | `ended(missed, no_answer)` | 落库（**服务端自己终结，不依赖客户端醒着**）；下行 `call.state` 给双方 |
| `ringing` | 扇出回执 `busy` | `ended(busy)` | 落库；终态帧 `call.state{result:'busy'}` |
| `connected` | `hangup`（任一方） | `ended(ended)` | `duration_ms = min(client_active_ms, ended_at-connected_at)`；落库 |
| `connected` | 客户端报 `ice_failed`（15s 未 connected） | `ended(failed, ice_failed)` | 落库 |
| `ended` | 任何动作 | — | 幂等 200（不重复落库、不重复推送） |

**落库语句**：`INSERT ... ON CONFLICT (call_id) DO NOTHING`。

> **表里 `ended(...)` 是简写**，展开后是 `state='ended'` + `result=<括号里那个>`。
> **`state` 只有 `ringing|connected|ended` 三值**，`result` 才有
> `ended|missed|rejected|failed|busy|canceled`。两者不是同一层，别互相借词。

### 5.5 原因码 / 错误码总表（跨文件约定）

| 类别 | 取值 | 出现处 |
|---|---|---|
| 服务端 `result`（落库 + 帧） | `ended` `missed` `rejected` `failed` `busy` `canceled` | `call_sessions.result`、`call.state.data.result` |
| 服务端 `reason` | `""` `no_answer` `caller_cancel` `ice_failed` `network` `peer_offline` `background` `answered_elsewhere` `restart` | `call_sessions.reason`、`call.state.data.reason`、`call.hangup.data.reason` |
| 客户端 `AvKind`（4+隐藏） | `ok` `degrade` `retry` `no`（+ `hidden`） | `web/src/av/pipeline.ts` |
| 客户端 `AvReason`（**14**） | `insecure_context` `unsupported_api` `os_too_old` `negotiation_unavailable` `wechat_blocked` `perm_denied_mic` `perm_denied_cam` `no_mic_device` `no_cam_device` `device_busy` `canary_fake_success` `codec_unsupported` `unknown` `ok` | `web/src/av/probe.ts` + `pipeline.ts` |
| 服务端功能开关（**不是原因码**） | `av_enabled` `av_video_enabled` `av_relay_enabled` `av_cross_node_enabled` | `httpapi/av_config.go` |
| REST 错误码 | `invalid_call` `not_callable` `self_busy` `peer_busy` `peer_offline` `call_not_found` `call_state_invalid` `not_call_party` `av_disabled` `av_video_disabled` `av_cross_node_disabled` `relay_unavailable` `rate_limited` | `httpapi/calls.go` |
| 额度/配额 | **本版不存在**（Q8 不设硬上限）—— 因此 `quota` **不是**合法 `reason` 值，见 §9.3 X13 | — |
| S2S 裁决 | `delivered` `not_here` `busy` `unknown_call`（**只有这四个，不要再加正交布尔字段**，理由见 §5.3 ⑦） | `federation_call.go` |

`quota` **不作为 reason 出现**（Q8 / §13.3 N1：不设硬上限、本版不实现强制结束）。
**因此 PRD §7.2 的 T19（中继配额耗尽 → `ended` + `quota`）在本版永不触发**，
属 PRD 残留条款，已列入 §9.3 X13 请产品删改。**不要预埋 `quota` 文案与分支**——
预埋的东西没人测，将来加护栏时它会以"看起来能用"的形态误导实现者。

---

## 6. 程序调用流程

> 时序图的 Mermaid 源文件另存为 `docs/ARCH-AV-class.mermaid` 与
> `docs/ARCH-AV-sequence.mermaid`（含第三条「45s 超时」链路）。

### 6.1 同节点通话（A、B 都连在 n1）

```mermaid
sequenceDiagram
  autonumber
  participant A as 客户端A(主叫)
  participant N as n1 (httpapi + avcall)
  participant H as ws.Hub(n1)
  participant B as 客户端B(被叫)

  A->>N: GET /av/config
  N-->>A: {开关, ice_servers(TURN 短期凭证)}
  Note over A: runPipeline(): ①事实 → ②定码 → ③微信叠加 → ④跨维度<br/>kind===no/hidden → 到此为止（Toast 出原因）
  A->>A: preparing：界面立刻出现（“正在准备…”+ 取消）
  A->>A: acquireMic() = getUserMedia({audio:true})（点击的同步链路里）
  Note over A: 麦克风失败/取消/30s 超时 → releaseMedia() → idle<br/>不发 invite（幽灵呼叫 = 0 的结构性保证点）
  A->>N: POST /calls {peer_id:B, media_type}
  N->>N: 鉴权(好友∪同群) → 忙检查(逐设备)
  N->>H: PushToAccount(B, call.invite{media_type})
  H-->>B: call.invite
  H-->>A: call.ringing
  N->>N: AfterFunc(45s) 启动, 落 Session{ringing}
  A->>A: acquireCamera({video:true})（仅 media_type=video；失败→camera_unavailable，不回改 invite）
  B->>B: 用户点“接听”后才申请：先 {audio,video}，失败退 {audio}
  B->>N: POST /calls/{id}/signal {accept, device_key}
  N->>N: CAS ringing→connected, 取消定时器
  N->>H: PushToAccount(A, call.accept)
  H-->>A: call.accept
  A->>A: new RTCPeerConnection(ice_servers)<br/>addTrack × N, createOffer
  A->>N: POST signal {answer? no} → offer
  N->>H: PushToAccount(B, call.offer)
  H-->>B: call.offer → setRemoteDescription → createAnswer
  B->>N: POST signal {answer, sdp}
  N->>H: PushToAccount(A, call.answer)
  H-->>A: call.answer → setRemoteDescription
  par ICE trickle 双向（**批量**：满 3 条或 200ms，§2.6.1）
    A->>N: POST signal {ice, candidates:[c1,c2,c3]}
    N->>H: PushToAccount(B, call.ice{candidates:[…]})
    B->>N: POST signal {ice, candidates:[c1,c2,c3]}
    N->>H: PushToAccount(A, call.ice{candidates:[…]})
  end
  Note over A,B: ICE succeeded → 双方 connected→active，计时开始
  A->>A: getStats() 判 relay_used + 汇总 relay_bytes_in/out
  A->>N: POST signal {hangup, active_ms, relay_used, relay_bytes_in, relay_bytes_out}
  N->>N: INSERT call_sessions ON CONFLICT DO NOTHING
  N->>H: PushToAccount(B, call.state{ended})
  H-->>B: call.state{ended}
  N-->>A: 200 {state:ended}
  A->>A: releaseMedia()（唯一出口，8 条路径之一）
  B->>B: releaseMedia()（被叫侧同样走同一个函数）
```

### 6.2 跨节点通话（A 在 n0，B 在 n1，走 relay）

```mermaid
sequenceDiagram
  autonumber
  participant A as 客户端A(n0)
  participant N0 as n0 (控制器)
  participant N1 as n1 (对端节点)
  participant B as 客户端B(n1)
  participant T as coturn(n1)

  Note over A: 先 preparing：acquireMic() 拿到麦克风后才发 invite（§2.9）
  A->>N0: POST /calls {peer_id:B, media_type}
  N0->>N0: 鉴权(本地目录:好友∪同群)
  N0->>N0: 本地 Hub 无 B → 需扇出
  N0->>N1: POST /federation/call/signal {mode:ring, action:invite}  (≤2.5s)
  N1->>N1: authenticateS2S → 校验 → 忙检查
  N1->>B: WS call.invite
  N1-->>N0: 200 {result:delivered, devices:[d1]}
  N0->>N0: 定案 ringing, PeerNode=n1, 启动 45s 定时器
  N0-->>A: 201 {state:ringing}
  B->>N1: POST /calls/{id}/signal {accept}
  N1->>N0: POST /federation/call/signal {mode:relay, action:accept}
  N0->>N0: CAS ringing→connected
  N0->>N1: {mode:relay, action:accept} 下发 call.accept 给 A
  N1->>A: (经 n1? 不 —— A 在 n0) N0 直接推 A
  Note over N0,A: 控制器就在 A 的节点，直接 PushToAccount(A)
  A->>N0: POST signal {offer}
  N0->>N1: 转发 call.offer
  N1->>B: WS call.offer
  B->>B: 若直连失败, ICE 选中 relay 候选对
  B-->T: DTLS-SRTP 媒体（上行）
  T-->A: 中继转发（下行）
  Note over T: 阿里云带宽在此消耗<br/>不落盘 / 不持久化 / 不录制
  A->>N0: POST signal {hangup, relay_used:true, active_ms}
  N0->>N0: INSERT call_sessions (recorded_by_node=n0)
  N0->>N1: 转发 hangup
  N1->>N1: INSERT call_sessions (recorded_by_node=n1) — 同一 call_id，各库一行
  N1->>B: WS call.state{ended}
```

### 6.3 45 秒超时（服务端自己终结）

```mermaid
sequenceDiagram
  autonumber
  participant A as 主叫
  participant N0 as n0 (控制器)
  participant N1 as n1
  participant B as 被叫

  N0->>N1: invite (delivered)
  N0->>N0: AfterFunc(45s)
  Note over B: 一直未接听（可能已锁屏/睡死）
  N0->>N0: 定时器触发 → ended(missed, no_answer)
  N0->>N0: INSERT call_sessions（不依赖客户端醒着）
  N0-->>A: call.state{ended, missed, no_answer}
  N0->>N1: {mode:relay, state:ended}
  N1->>B: call.state{ended}（客户端若已死，丢掉也不影响正确性）
  Note over N0,N1: 进程重启 → 定时器与 Session 一起消失<br/>因为只在终结落库，库里没有孤儿行
```

### 6.4 语音消息发送（复用图片通道）

```mermaid
sequenceDiagram
  autonumber
  participant U as 用户
  participant C as ChatWindowPage
  participant R as av/recorder
  participant S as 服务端
  participant O as 对象存储

  U->>C: 按住「按住说话」
  C->>R: start()
  R->>R: MediaRecorder.isTypeSupported 探测 MIME<br/>(webm/opus → mp4 → 失败即降级纯文字)
  R-->>C: 计时/音量回调（浮层）
  U->>C: 松手（或 60s 自动停）
  R-->>C: Blob + duration_ms
  C->>S: POST /voices (multipart)
  S->>S: 好友/群成员/禁言校验 → 容器嗅探
  S->>S: Seal(bytes, ImageAAD(blob_id))
  S->>O: Put(images/YYYY/MM/<blob_id>.bin)
  S-->>C: {blob_id, expires_at}
  C->>S: POST /messages {kind:voice, blob_id, duration_ms, client_msg_id}
  S->>S: 合成兜底正文 "[语音] 12″" → Seal → 落库
  S-->>C: MessageView{kind:voice, duration_ms}
  Note over C: 气泡按时长映射宽度；<br/>老客户端渲染兜底正文而不是空气泡
```

---

## 7. 任务分解（5 个任务，按依赖顺序）

> 粒度说明：每个任务 **≥3 个文件**、内部含有序子步骤（子步骤不是独立任务）。
> 硬依赖只有 `T01 → T02/T03 → T04 → T05`，尽量让 T02 与 T03 可并行。
>
> **本版相对 v1 草稿的任务变化（评审时重点看这两条）**：
> - **T04 从「探测」升级成「能力模型」**：`probe.ts`（事实层）+ `pipeline.ts`
>   （决策层，四步流水线）+ `media.ts`（唯一释放点）。三者**不能合并成一个文件**，
>   合并必然导致「探测页结论与线上入口结论不一致」。
> - **T05 多了两条硬活**：`preparing` 本地态（含 30s 独立计时器）与
>   `releaseMedia()` 的 8 个出口。这两条是"麦克风指示灯长亮"的唯一防线，
>   **不得以"工期"为由拆分或延后**。

### T01 项目基础设施：迁移 0037 + 开关 + 配置 + 空壳装配

**依赖**：无　**优先级**：P0　**预估**：0.5 天

**涉及文件**
- 新增 `server/internal/store/migrations/0037_av.sql`
- 改 `server/internal/config/config.go`
- 新增 `server/internal/avcall/errors.go`（先落错误码常量与包注释）
- 新增 `server/internal/store/calls.go`（先落 `InsertCallSession` 与类型）
- 改 `deploy/config/server.env.example`
- 改 `VERSION`

**子步骤**
1. **先**在任一真库上确认 `messages` 的匿名约束名（§5.1 的查询），再写迁移。
2. 写 `0037_av.sql`，含 A/B/C 三段（CHECK 扩围 → duration_ms → call_sessions）。
3. `config.go` 加 9 个字段与 `env*` 读取，**默认全关**：
   `DANGEROUS_AV_ENABLED=false`、`DANGEROUS_AV_VIDEO_ENABLED=false`、
   `DANGEROUS_AV_RELAY_ENABLED=false`、`DANGEROUS_AV_CROSS_NODE_ENABLED=false`、
   `DANGEROUS_TURN_SECRET=""`、`DANGEROUS_TURN_URLS=""`（逗号分隔）、
   `DANGEROUS_TURN_TTL_SECONDS=3600`（钳 300..3600）、
   `DANGEROUS_AV_RING_TIMEOUT_SECONDS=45`（钳 20..120）、
   `DANGEROUS_CALL_SESSION_TTL_DAYS=30`（钳 1..365）。
4. `env.example` 补这些变量的注释，并写明 `DANGEROUS_TURN_SECRET` 必须
   `chmod 600` 且不入 Git。
5. `avcall/errors.go` 只放常量与文档注释（先能把包编译过）。

**验收标准**
- `go build ./... && go vet ./...` 通过。
- 迁移在空库与「已应用到 0036 的库」上各跑一遍都成功；`0037` 之后再跑一次
  不报错（幂等）。
- 迁移后 §5.1 的自检 SQL 三条全过（事务内试插语音行成功）。
- 现有测试全绿（尤其 `store/*_test.go` 里依赖 messages 约束的用例）。
- 故意把 `kind='voice'` 且 `blob_id=NULL` 插入 → 必须 23514（证明新 CHECK 生效）。

### T02 服务端：语音消息通道（上传 + 落库 + 联邦）

**依赖**：T01　**优先级**：P0　**预估**：1 天

**涉及文件**
- 新增 `server/internal/httpapi/voices.go`
- 改 `server/internal/httpapi/messages.go`
- 改 `server/internal/store/messages.go`
- 改 `server/internal/view/types.go`
- 改 `server/internal/httpapi/federation_msg.go`、`server/internal/federation/wire.go`
- 改 `server/internal/fedsync/outbox.go`
- 改 `server/internal/httpapi/app.go`（路由）

**子步骤**
1. `MessageRow.DurationMS *int` + `messageColumns` 加 `m.duration_ms` + `scanMessageRow`
   对应加位；`CreateMessageParams.DurationMS`。
   ⚠️ **实现陷阱（务必先读）**：
   - `messageColumns` 是**一个共享常量**，被 **4 处** SQL 使用
     （`store/messages.go` 的 3 处 + `store/mentions.go:117`）。改常量一次全部生效
     —— 这是好事；但 `scanMessageRow` 的 `[]any` 顺序**必须同步插入**，
     漏一处就是「所有消息读取 panic / 扫描错列」，而且是运行时才发现。
   - `view.MessageView` 有**两个**构造点：`views.go:56 buildMessageViews`
     与 `messages.go:356 handleSendMessage` 里的内联字面量。两处都要填
     `DurationMS`，只改一处 → 现象是「自己发的语音没有时长、别人发的有」。
2. `MessageView.DurationMS *int \`json:"duration_ms,omitempty"\``（旧前端零影响）。
3. `handleSendMessage`：`kind` 放行 `voice`；voice 分支 —— 拒绝客户端正文、
   校验 `duration_ms ∈ [1,60000]`、校验 blob 归属（照抄 image 分支的
   `OwnerID==我 && PurgedAt==nil && ExpiresAt>now`）、**服务端合成**兜底正文
   `[语音] N″`（N 由 duration_ms 换算，四舍五入到秒）。
4. `handleUploadVoice`：容器嗅探（EBML / ftyp），mime 由嗅探定；好友/群成员/
   禁言校验与 `handleUploadImage` 同口径；`Seal(bytes, ImageAAD(blobID))`；
   路径 `images/YYYY/MM/<blob_id>.bin`；`image_blobs` 落行（`width=height=0`）。
5. 联邦接收端：`kind='voice'` 放行（要求 `blob_id` 合法 + `duration_ms` 在范围内
   + blob 元数据齐全，缺任何一项 409 而不是「先落库再说」）；
   `InsertRemoteImageBlob` 复用。
6. `outboundKindFor` 放行 `voice`（没有 `blob_id` 的语音消息是坏数据 → 返回 `""`，
   与 image 同处置）；`pushMessage` 带 `DurationMS`。

**验收标准**
- 语音消息能从 A 发到 B（同节点、跨节点各一次），两端 `GET /images/{blob_id}`
  都能播（`Content-Type` 为 `audio/webm` 或 `audio/mp4`）。
- 上传一个非音频容器（如 MP4 视频或 JPEG）到 `/voices` → 400，且对象存储里
  没有新文件。
- 60s 上限：`duration_ms=60001` → 400；`=60000` → 201。
- 老客户端视角：用 v0.38.7 的前端登录，收到语音消息时**渲染出「[语音] 12″」
  文字气泡**，不崩、不出现空气泡、不 console 报错。
- 30 天 TTL：把 `expires_at` 手工改到过去 → `media.Cleaner` 一轮后
  `purged_at` 非空、文件消失、下载返回 410。
- 联邦：n0 发语音给 n1 用户，n1 侧 `image_blobs` 有元数据行且
  `storage_path=''`；点播放时懒拉成功（这条要真跨节点跑）。

### T03 服务端：通话信令、状态机、TURN 凭证、落库与聚合

**依赖**：T01　**优先级**：P0　**预估**：2.5 天（本需求最重的任务）

**涉及文件**
- 新增 `server/internal/avcall/{registry,session,service,deliver,turn,sweeper}.go`
- 新增 `server/internal/httpapi/{calls,av_config,admin_calls,federation_call}.go`
- 改 `server/internal/store/calls.go`、`server/internal/store/rooms.go`
- 改 `server/internal/ws/frame.go`
- 改 `server/internal/federation/wire.go`、`s2s.go`
- 改 `server/internal/httpapi/app.go`、`server/cmd/dangerous-server/main.go`

**子步骤（严格按序）**
1. `ws/frame.go`：**11 个** `FrameCall*` 常量（`invite`/`ringing`/`accept`/`reject`/
   `cancel`/`busy`/`offer`/`answer`/`ice`/`hangup`/`state`）+ 各 `data` 结构体（§5.2 定稿）。
   `invite.data` 的字段名是 **`media_type`**（不是 `media`），见 §8 命名表。
2. `store/rooms.go::ShareActiveRoom`；`store/calls.go` 四个方法
   （`InsertCallSession` 用 `ON CONFLICT DO NOTHING`、`ListCallSessionsByPeer`、
   `DeleteCallSessionsBefore`、`RelayUsage`）。
3. `avcall/registry.go`：`Session` + `byCall`/**`busyDevices`（设备键，不是账号键）**；
   `Busy` 的输入**只有** `Hub.OnlineDevices`（活性归 Hub、陈旧绑定归 `engagedLocked`，
   §9.2 X32）；`ReserveFor`（设备级减法，返回「实际占用的设备」）/
   `Delivered` / `Finish` / `Abort` / `Retire`。
4. `avcall/deliver.go`：`Deliverer` 接口 + `LocalDeliverer`(Hub) +
   `FederatedDeliverer`(S2S 扇出，2.5s 总预算、并行、`exclude_devices`)。
5. `avcall/session.go`：3 态迁移表（§5.4）+ CAS 实现 + 终态落库。
6. `avcall/service.go`：`Invite`（鉴权→忙→扇出→定案→定时器）、
   `Signal`（上行分流→迁移→下行）、`finalize`（落库+清忙+推 `call.state`）。
7. `avcall/turn.go`：`username="<expiry>:<accountID>"`，
   `credential=base64(HMAC-SHA1(secret, username))`；`secret` 为空则只出 STUN。
8. `httpapi/*`：7 条路由 + 全部错误码映射；`federation_call.go` 永远回 200 裁决体。
9. `avcall/sweeper.go` + `main.go` 装配（`AvEnabled` 关时不装配，接口返 503）。
10. `admin_calls.go`：只读聚合，`withAdmin`。

**验收标准**
- **幽灵呼叫专门用例**：被叫全节点离线时 `POST /calls` 返回 409 `peer_offline`，
  且**被叫侧一个 WS 帧都没收到**（用假 Hub 计数断言 `PushToAccount` 未被调用到
  被叫账号）。
- 45s 定时器：把 `RING_TIMEOUT` 临时改成 2s，发起后 2s±200ms 内主叫收到
  `call.state{missed}`，且 `call_sessions` 恰好 1 行、`result='missed'`、
  `duration_ms=0`。
- 幂等：同一个 `hangup` 连发 5 次 → 只有 1 行、只推 1 次终态帧、5 次都返 200。
- **终结出口闭环（X31 / X33）**：让控制器侧 S2S 全部不可达，走到「被叫节点自己终结」
  那条路径 —— 必须真的落终态（1 行、1 帧），且**返回体的 `state` 来自 `Finish` 的
  snapshot**。另加一条**集合求差断言**：「`transition` 返回 ok 的 (state,action) 全集」
  与「调用方实际使用的 action 集合」之差**必须为空**（这比逐个补 case 可靠）。
- **`Abort` 顺序契约（X30）**：`Retire` 之后调 `Abort` 必须无害
  （`TestAbortAfterRetireDoesNotPanic`）：不 panic、不产生第二行、不留死绑定。
  > **本段表达的事实**：撤销只允许发生在「还没送出去」的占位期；一旦送出去或已终结就必须拒绝。
  > 「送出去」这件事**只能由投递动作本身记录**，不能由任何副作用、也不能由顺手赋值产生。

  **三条反例断言**（各自独立，缺一条就有一半分支没人守）：① 把闸写成「`timer == nil` 就拒绝」
  → 用例必须失败；② 把闸写成「`timer != nil` 才算已投递」→ 在**对端节点**（`Driver=false`）上
  用例必须失败（那边永远没有定时器）；③ 在 `ReserveFor` 之后给 `RingAt` 顺手赋一个 `now()`
  → 用例必须失败（闸的唯一判据被业务赋值污染；`3c7da3f` 在 `ReserveFor` 里写了禁令**注释**，
  但注释挡不住回归，用例挡得住）。
- **忙的自愈（X32）**：B 通话中（d1 占线）→ 掐掉 d1 的 WS → C 呼 B 必须回
  `not_here`/`peer_offline`，**不是 `busy`**（「设备崩了一直忙」就是这个用例要挡的）。
- **占位的原子性（X32 的第二件事，与上一条不可互相替代）**：两个请求**同时**呼同一个人
  （`go test -race`，两个 goroutine 一起进 `Invite`）→ 必须恰好一个成功、另一个 409
  `peer_busy`，且 `busyDevices` 里**没有**被第二个覆盖的残留绑定。
  反例断言：把「算可用设备」与「占用」拆回两个临界区 → 该用例必须失败
  （两条会各自都判不忙 → **双响**）。⚠️ 上一条（掐 WS）绿**不能**代替这一条。
- 忙：A↔B 通话中，C 呼 B → 409 `peer_busy`；A 挂断后 C 立刻能呼通（忙标记自愈）。
- **忙（跨节点）**：B 在 n1 通话中（B 的**全部**在线设备都在通话）→ n1 回
  `result='busy'` → n0 立即回 409 `peer_busy`（**不许等 45s**）。
  反例断言：n1 回 `not_here` 时用例必须失败（那会把 `busy` 降级成 `peer_offline`）。
- **忙（一忙一闲，跨节点与节点内必须一致）**：B 的 d1 在 n1 通话中、d2 空闲在 n2。
  C 呼 B → **必须 `ringing`**（d2 真的响了），不许因「账号忙」判 `busy`。
  同一场景把 d1、d2 都放在 n1（同节点）→ **结论必须相同**（这就是 §5.3 ⑦
  「先查设备再判忙」要防的不一致）。
- **忙（被叫设备侧）**：B 已在通话中，其设备收到 `call.invite` → 上行
  `reject{reason:'busy'}` → 控制器下发**终态帧** `call.state{state:'ended', result:'busy'}`
  （**没有 `call.busy` 这条帧**，见 §5.2 生产者表），`call_sessions.result='busy'`
  （**不是 `rejected`**）。反例断言：静默忽略 → 主叫 45s 后收到 `missed` → 用例失败。
- **45s 起算点**（**权威见 §2.4**，本条只写验收判据）：`RingAt` 必须等于「控制器收到 delivered 回执」的本机时刻；
  把 S2S 回执里的 `delivered_at` 伪造成 +30s（模拟对端时钟超前）后，
  超时**仍在 45s±200ms** 触发（不允许变成 75s 或 15s）。
- **ICE 批量**：跨节点单通音频通话（双端 NAT 后、实际走 relay），数
  `POST /federation/call/signal` 且 `action='ice'` 的条数 —— **每端 2–4 次、
  两端合计 4–8 次（个位数）**，不是 10–20 次（判据是量级，见 §2.6.1 验收表）。
  服务端日志里一次 `call.ice` 的 `candidates` 长度为 1–3，且 **`icegatheringstate`
  到 complete 后不再有残留缓冲**（最后一帧必须发出）。
- 鉴权：非好友、非同一个活跃群 → 403 `not_callable`；**同群非好友 → 201**
  （这条必须有用例，Q1/Q5 的核心）。
- 跨节点：n0 用户呼 n1 用户能通（真机/双进程联调），`call_sessions` 两边各 1 行、
  `recorded_by_node` 分别为 0 与 1。
- TURN 凭证：手动用返回值 + coturn 的 `turnutils_uclient` 建一次 relay allocation
  成功；`username` 里的过期时间等于 `now+TTL`。
- 开关：`AV_ENABLED=false` 时 7 条路由全部 503 `av_disabled`，且
  `/av/config` 的 `ice_servers` 为空数组。
- `GET /admin/calls/relay-usage` 在造 3 条 relay 通话后，`relay_ms` 合计正确，
  且非 admin 访问 403。

### T04 前端：能力模型（探测 + 流水线）+ 语音消息（录制 / 上传 / 气泡 / 播放）

**依赖**：T01、T02　**优先级**：P0　**预估**：2.5 天

**涉及文件**
- 新增 `web/src/av/{probe,pipeline,useAvCapability,wechat,media,recorder,player,VoiceRecorderBar,VoiceMessage}.tsx?`
- 改 `web/src/types.ts`、`web/src/pages/sub/ChatWindowPage.tsx`、
  `web/src/components/UiIcons.tsx`、`web/src/styles.css`

**子步骤**
1. `wechat.ts`：`export const AV_WECHAT_BRANCH = { voiceMsg:'B', voiceCall:'B', videoCall:'B' } as const;`
   —— **默认 `'B'`（拦截）**，PRD §13.3 W1 已从架构稿的 `'A'` 改为 `'B'`；
   三个维度独立（录音与通话是两套 API，实测可能一好一坏）。
   + `isWeChat()` + `iosVersion()`（含 iPadOS 桌面 UA 伪装识别）。
2. `probe.ts`（**事实层，只出事实**）：`probeSecureContext()` 三态、
   `probeA()`（同步、零副作用、**绝不调 `getUserMedia`**）、
   `probeB()`（canary ≤500ms，结束走 `releaseMedia()`）、UA/MIME 解析。
   **不得出现任何微信 A/B 判断**（那是 `pipeline.ts` 的事）。
3. `pipeline.ts`（**决策层**）：四步流水线 ①事实 → ②单维度定码（10 级优先级）
   → ③微信叠加（判定叠加仅 `ok`/`unknown`；文案叠加所有码）→ ④跨维度校验
   （`degrade` 合法性）。产出 `AvCapabilitySet`。
   **必须是幂等纯函数，且必须能被反复调用**（§2.8.4 后半）：`Facts` 用可订阅的
   store 承载（不是组件 `useState` 初值），三个触发点（挂载 `probeA` / `probeB`
   回来 / 首次点视频实测）各自 `patch` 后**整条重跑 ②→③→④**，不许只改视频维度。
4. `useAvCapability.ts`：唯一入口 hook；合并 `GET /av/config` 的四个功能开关
   （**开关不是原因码**，关闭 → `hidden` + 独立文案）；
   probeA/probeB 结果按 `location.origin` 存 `sessionStorage`，probeB 24h TTL。
   **入口与探测页订阅同一份 `AvCapabilitySet`**（不各跑一遍）；
   事实带 `observedAt`，旧结果不覆盖新结论；输出逐字段相等时跳过重渲染。
5. `media.ts`：`acquireMic()` / `acquireCamera()` / **`canaryMic()`（与正式采集两条路径）** / **`releaseMedia()`**（唯一出口，**支持部分释放 + 幂等**）。
6. `recorder.ts`：MIME 运行时探测（webm/opus → mp4 → 失败抛可读错误，UI 降级为
   纯文字）；60s 上限（常量）、58s 起提示、切后台丢弃。
7. `VoiceRecorderBar.tsx`：录制浮层（计时 + 波形 + 「松开发送 / 上滑取消」），
   上滑 60px 进入取消态。
8. `VoiceMessage.tsx`：宽度 `80 + min(d,60)/60*120`（上限 200）、波形分段点亮、
   `N″`、未播红点、过期灰块「语音已过期」（复用 `ImageMessage` 的过期视觉语言）。
9. `player.ts`：单例 `<audio>`，`play(blobId)` 前先 `pause()` 掉上一条。
10. `ChatWindowPage.tsx`：输入区左侧「按住说话」切换；`kind==='voice'` 分支渲染；
    上传走 `POST /voices` → `sendVoice`。
11. `styles.css` 末尾追加 `.av-*` 区块，**4 个 `kind` 各自一套样式**
    （`ok` 常规 / `degrade` 琥珀点 / `retry` 琥珀+文案 / `no` 红禁用）。
    **禁 `inset` 简写、禁 `100vh/dvh`、输入框字号 ≥16px**。

**验收标准**
- 首次登录后 **3 分钟内无任何权限弹窗**（`probeB` 未进启动流程的硬断言）。
- iOS 14.2 UA 模拟：`voiceCall`/`videoCall` = `no` + `os_too_old`，`voiceMsg` = `ok`；
  点通话图标出中文 Toast，**不出现「点了没反应」**。
- 微信 UA + 默认 `'B'`：三维度 = `no` + `wechat_blocked`，文案含「在浏览器打开」；
  把常量临时改 `'A'` 后行为恢复正常（证明只改一处即生效）。
- **§9.3.2 的 4 个组合用例必须逐条验**（单场景测不出来）：
  ① 摄像头被拒 + 微信 B → `wechat_blocked` / `no`（**不得出现琥珀降级**）；
  ② 摄像头被拒 + 麦克风被拒 → `perm_denied_mic` / `no`；
  ③ 摄像头被拒 + iOS 14.2 → `os_too_old` / `no`；
  ④ 摄像头被拒 + 麦克风正常 → `perm_denied_cam` / **`degrade`**（正向用例，必须保住）。
- `insecure_context` 三态：用「https 但证书不受信」的地址访问 → `hidden` 且
  `contextDetail==='cert_untrusted'`；用 `http://` 访问 → `insecure_http`。
  **两种都不得误报成 `unsupported_api`。**
- **流水线可重跑（WebKit 场景，必须单测 + 真机各一次）**：模拟 iOS Safari
  （`permissions.query({name:'camera'})` 抛错、未授权时 `enumerateDevices()` 为空）
  → 首次渲染 `videoCall.kind==='ok'`；用户点视频 → 实测返回 `NotAllowedError`
  → **同一份输出在 100ms 内变成 `no` + `perm_denied_cam`**，且入口按钮与探测页
  **同时**变化（不允许只有一处刷新）。
- **流水线可重跑（degrade 合法性不能靠旧值）**：先让 `voiceCall` 因
  `perm_denied_mic` 变 `no`，再让视频实测返回 `perm_denied_cam` → 视频维度必须是
  `no`（取语音的码），**不得**因为「上一次跑的时候语音还是 ok」而给出 `degrade`。
- 无摄像头设备（`enumerateDevices` 只有 audioinput）：`videoCall` = `no` +
  `no_cam_device`；`audioinput` 也为 0 时 = `unknown`（乐观放行，不拦）。
- 录一条 10s 语音：中位发送耗时 ≤1.5s；气泡显示 `10″` 且宽度明显大于 3s 的。
- 语音播放：连点三条 → 任何时刻只有一条在播。
- 上滑取消：不产生上传请求、不落库（抓 `/voices` 无请求）。
- 录到 58s 出现剩余秒数提示，60s 自动停止并发送。
- 老客户端视角已由 T02 覆盖，这里只补充：新前端看到 `kind='voice'` 时
  **不显示** `text`（忽略兜底正文），只画气泡。

### T05 前端通话 + 集成 + 发布（README 隐私 / 部署 / 回归）

**依赖**：T03、T04　**优先级**：P0　**预估**：2.5 天

**涉及文件**
- 新增 `web/src/av/{webrtc,signal,callMachine,CallProvider,CallOverlay}.tsx?`
- 改 `web/src/realtime.tsx`、`web/src/pages/MainLayout.tsx`、
  `web/src/pages/sub/ChatWindowPage.tsx`、`web/src/pages/sub/UserProfilePage.tsx`、
  `web/src/styles.css`
- 改 `README.md`、`deploy/config/server.env.example`、`CHANGELOG.md`、`VERSION`
- 新增 `deploy/qa-av.py`（跨节点 + relay 验收脚本，与既有 `qa-*.py` 同风格）

**子步骤**
1. `signal.ts`：7 个接口封装 + `/av/config` 缓存（`min(ttl, 1800s)`）+ 下行帧 TS 类型。
2. `webrtc.ts`：`PeerSession`（gUM → PC → offer/answer → trickle ICE →
   `getStats()` 判 `relay_used`）；**只有一次 offer/answer**，静音/关摄像头只用
   `track.enabled`。**ICE 必须批量**（§2.6.1）：`onicecandidate` 进缓冲，
   满 **3** 条或 **200ms** 先到者 `flush()`，`icegatheringstate==='complete'`
   **强制 flush**；帧是 `{action:'ice', candidates:[{candidate,sdp_mid,sdp_mline_index}]}`
   —— **数组，单条也包成数组**。**不去重、不排序**。
3. `callMachine.ts`：PRD §7 的 **10 态** reducer（含 `preparing`，纯函数，便于单测）。
   **`preparing` 的三个出口必须穷举**：麦克风到手 → `calling`；麦克风失败 → `idle`；
   取消 / 30s 超时 → `idle`。**不存在 `idle → calling` 直通路径。**
   **摄像头失败（T2b）不产生任何迁移**：单测断言「`NotAllowedError` 后状态快照
   除 `cameraUnavailable` 外逐字段相等」，且**不得**落到 `failed`。
4. `CallProvider.tsx`：`realtime.tsx` 新增**通用帧广播** `subscribeFrames`（**不按 `call.` 前缀过滤** ——
   传输层不懂 AV 的帧词汇表，理由见 §4.2「为什么不前缀过滤」；已落 `0387548`）；`CallProvider`
   订阅并驱动状态机；暴露 `useCall()`。
   **🔴 只给「有生产者」的 7 个帧写 handler**（§5.2「生产者」表）：
   `call.busy` / `call.reject` / `call.cancel` / `call.hangup` 是**保留常量、当前无生产者**，
   不许写 handler；即使写了，也必须保证「不依赖它们也能收敛到终态」。
   **除 `call.state` 外，不许任何帧驱动 UI 收敛。** 判据：把这四个 `case` 全删掉，
   每一条路径（接通 / 拒接 / 取消 / 挂断 / 超时 / 忙 / 对端离线 / ICE 失败 / 双设备抢占）
   都必须照样收敛到终态界面。另外三个 `omitempty` 字段按「可能不存在」写：
   `data.result === ''` **永远为假**（`undefined !== ''`）。
5. `CallOverlay.tsx`：`createPortal(document.body)`（**硬性**）、body 滚动锁、
   安全区、`prefers-reduced-motion`、深色底白字（强制 `#F5222D` 挂断钮）、
   来电/通话两形态同组件。层级高于 `ActionSheet` 与图片大图。
6. **媒体时序（§2.9，最关键的一步，单独实现并单独验）**：
   - 入口点击 → **同步**进入 `preparing` 并**立刻渲染界面**（"正在准备…"+ 取消），
     再在**同一个调用链**里 `acquireMic()`；
   - 麦克风到手才 `POST /calls` 发 `invite`（`media_type` = 主叫意图）；
   - `invite` 返回后（`calling` 期间）才 `acquireCamera()`；失败只设本地
     `camera_unavailable`，**不回改 invite、不回改来电文案、不 cancel**；
   - `preparing` 起 30s 本地定时器，与 45s 服务端定时器**互不影响**。
7. **媒体释放（§2.10）**：8 个出口全部调用 `media.ts::releaseMedia()`，
   包括**最容易漏的第 4 条——`invite` 发送失败**（WS 断线/服务端 4xx/5xx：
   媒体已在手、呼叫没发出去）。代码里**不允许出现第二个 `track.stop()` 调用点**。
   **必须支持部分释放与重复调用幂等**（只拿到麦克风就结束时只停麦克风）。
8. 入口：`ChatWindowPage` 顶栏（窄屏一个图标 → ActionSheet 两项；宽屏两图标）；
   `UserProfilePage` 两个整行按钮；群聊会话**不出现**入口。
   **取反条件是两个、彼此独立**：`visible = canCall(peer) && !cap.hidden`
   （权限 vs 能力，§2.8.7）；`kind` 只由能力决定，`no` 态**仍可点出 Toast**。
9. 通话记录提示条（§2.7）：`GET /calls/sessions` + 按时间合并。
10. `README.md`「关于隐私」补三段（PRD §10.2）：信令不是内容 / **中继就是媒体流
    经过我们的节点，运营者在技术上具备录制能力**（发布必做项）/ 这不是 E2EE。
11. `env.example` 补 TURN 配置与**安全组端口清单注释**；`deploy/` 文档补
    coturn 只在 n1 的说明。
12. 版本：**先 `echo v0.39.0 > VERSION` 再 `npm run build`**；部署后
    `deploy/check-live.sh`。

**验收标准**
- 同节点语音通话：发起→接通→静音→挂断，全链路通；挂断后 `call_sessions` 1 行、
  `duration_ms` 与实测差 ≤2s。
- 同节点视频通话：接通即出画面（Q4 已决：默认开摄像头）；关摄像头后本端显示占位、
  远端显示头像占位；再开可恢复（**无需重协商**）。
- 跨节点（n0↔n1）语音与视频各通一次；双方都核对 `relay_used` 与实际
  `getStats()` 一致。
- **ICE 批量（可数的事实，不说"感觉快"）**：跨节点单通电话（双端 NAT 后、
  实际 relay）里，**本端发出的 `action='ice'` 上行请求 ≤4 次**（满 3 条合并后的
  必然结果；超过 6 次说明缓冲没生效、在逐条发，不是 10–20 次）；
  `icegatheringstate` 到 `complete` 后**缓冲必须空**（抓最后一帧确认尾巴没丢）；
  重复候选原样发出、被对端容忍，**不因为重复导致 ICE 失败**。
- **被叫本地忙要上行 busy**：B 在通话中，其设备收到 `call.invite` →
  必须看到 `reject{reason:'busy'}` 出站；主叫侧收到**终态帧**
  `call.state{state:'ended', result:'busy'}`（不是等 45s 的 `missed`）。
- **本地通话中收到来电 = 静默拒接**：B 在通话中，C 呼 B → B 的新来电**不弹界面、不响铃、不生成通知**，且能抓到 `reject{reason:'busy'}` 上行；主叫侧收到 `call.state{result:'busy'}`（**不是** 45s 后的 `missed`，也**不是** `call.busy` —— 那条帧没有生产者）。反例断言：出现了来电界面、或主叫等到 `missed`，用例失败。
- 覆盖层：从任意页面（含朋友圈、文章页）收到来电都能全屏弹出；
  关闭后 `document.body.style.overflow` 已恢复（**硬断言**，否则整页不能滚）。
- `document.body` 下能查到覆盖层节点（portal 生效）；`.ptr-body` 下没有。
- 微信内置浏览器：三个维度常量分别取 `'A'` 与 `'B'` 各跑一次，
  行为符合 §9.2 两分支（真机结论回来后**只改这个对象的字面量**）。
- **`preparing` 当场可见**：点通话图标到「正在准备…」出现 ≤ 100ms（不是转圈、
  不是空白）。这一条直接对应 PRD 的「点了没反应」红线。
- **幽灵呼叫 = 0（前端侧）**：系统设置里禁用本站麦克风后点通话图标 →
  被叫（另一台设备）**完全不响**，主叫侧出「未获得麦克风权限，已取消」。
- **`releaseMedia()` 八出口全验**（逐条造：取消 / 30s 超时 / 麦克风不可用 /
  **断网后点发起**（invite 发送失败）/ 拒接 / 无人接听 / ICE 失败 / 正常挂断），
  每条结束后浏览器标签页的**麦克风指示灯必须已熄灭**。
- **摄像头后置不回改文案**：拒绝摄像头权限后发起视频通话 → 被叫来电文案仍是
  「邀请你视频通话」（`media_type` = 主叫意图），接通后双方各出一句说明；
  **不得出现被叫已响铃、主叫因摄像头失败而 `cancel` 的情形**。
- **视频区以轨道为准**：上述场景中，被叫侧**按语音形态渲染**（大头像 + 呼吸
  光圈），**不得**出现一块永久黑色的视频区。
- 切后台 15s 回前台：提示「通话已中断」，状态进 `ended`。
- `deploy/qa-av.py` 可重复跑通，输出 通话数 / 成功率 / `relay_used` 占比。
- `deploy/check-live.sh` 全绿；`VERSION` 与 `/healthz` 一致。

---

## 8. 共享知识（跨文件约定）

> **本节所有纪律都建立在同一句话上**：**契约给行为，规则给推导，代码给现状 —— 三者不需要互相抄。**
> 契约（本文档）只写「必须发生什么」与「禁止什么形状」；实现选择写进代码注释与提交信息；
> 两者之间由规则（判定纪律 A–D、纪律 G / H、测试纪律、伪码纪律 F）连接 ——
> 缺了这套连接，「不写字段名」就会退化成「文档不给答案」。

```
── 命名（一词一义，全链路不许换词）───────────────────
call_id            "call_" + unixMilli(hex 12) + 8B(hex 16)      （crypto.NewCallID）
blob_id            "blob_" + 同上                                  （复用 crypto.NewBlobID）
conversation_key   direct: "d:<lo>:<hi>"  room: "r:<room_id>"      （store 既有函数，不要手拼）
media_type         "audio" | "video"  ← wire / DB 列 / Go 字段 / TS 类型**全叫这个**
                   · 禁止出现 media: "voice" 这类第二种写法（voice 只属于 messages.kind）
下行帧 type        "call.invite" / ".ringing" / ".accept" / ".reject" / ".cancel"
                   / ".busy" / ".offer" / ".answer" / ".ice" / ".hangup" / ".state"
CSS 前缀           .av-*（覆盖层、控制条、气泡、录制浮层、入口图标态）
                   .av-entry--ok / --degrade / --retry / --no   ← 四态四个类修饰符
Go 常量前缀        ws.FrameCall*  avcall.Result*  avcall.Reason*
env 前缀           DANGEROUS_AV_*  /  DANGEROUS_TURN_*  /  DANGEROUS_CALL_SESSION_TTL_DAYS

── 常量（全部集中在一处，禁止散落硬编码）──────────────
AV_PREPARE_TIMEOUT_MS   = 30000   // 本地：等用户给麦克风（T0c）
AV_RING_TIMEOUT_MS      = 45000   // 服务端：等对方接听（T7/T12）—— 两个计时器**不可合并**
AV_MAX_VOICE_MS         = 60000   // 语音消息上限（Q9）
AV_VOICE_HINT_MS        = 58000   // 开始显示剩余秒数
AV_CANARY_MS            = 500     // 探测 B 的 live 等待上限
AV_ICE_CONNECT_TIMEOUT  = 15000   // connected 后 ICE 未完成 → failed（T15）
AV_ICE_BATCH_MAX        = 3       // ICE 候选批量上限（§2.6.1）—— 为达成 P0-05④ 的 +1.5s
AV_ICE_BATCH_MS         = 200     // 未满 3 条时的最长缓冲时间，与 MAX 先到者触发
AV_CALL_RATE_PER_MIN    = 6       // 单账号发起频率（N8）
AV_RELAY_SOFT_LIMIT_MS  = { audio: 120*60*1000, video: 45*60*1000 }  // 仅告警，不阻断

── 能力判定的三条边界（混任何一条都会出"两套结论"）──
· canary 探测 ≠ 呼叫实采：**必须是两条代码路径**
  canary：≤500ms 轮询 readyState==='live' 后立刻 releaseMedia()；
  呼叫：正式采集，stream 交给 RTCPeerConnection 并保留全程。
  复用一个函数的两种坏法：canary 把自己的流停掉 / canary 的超时逻辑掐断正式呼叫。
  三者（返回值、生命周期、错误处理）都不同，不能合并。
· `wechat_blocked` 的**唯一产出点**是 `pipeline.ts`（即 `useAvCapability()`），
  条件 = `isWeChat() && AV_WECHAT_BRANCH[dim] === 'B' && 底层码 ∈ {ok, unknown}`；
  探测页永不产出它（它不是可测事实，是产品决定）。
· `permissions.query({name:'camera'})` **不参与 verdict**：iOS Safari 未实现、
  未授权时不可信。应用层必须**同时兼容"能查"和"不能查"两条路径**，不能只写一条。
· 文案表两张、按码直取，业务层**不得写第二套映射**：
  `CODE_TEXT`（给用户看的一句话）与 `CODE_HINT`（能不能自行修复）。
  `perm_denied_mic`（去翻权限）与 `no_mic_device`（换设备）**绝不能共用一句**。
· 探测页除 4 个业务 `kind` 外还有一个 **`wait`（还没测完）**，那是 UI 过渡态，
  **不是业务 kind**，应用层入口不得出现第五种样式。

── 媒体生命周期 ───────────────────────────────────────
· 释放唯一入口 `releaseMedia()`；**支持部分释放**（麦克风在 preparing 到手、
  摄像头可能在 calling 中期到手，两者时间不同）：逐 track 判空再 stop，
  `released` 置位后**重复调用幂等**（终态天然重复触发）。
· 摄像头预览**起点 = 摄像头流到手那一刻**，不是进 `preparing` 就有；
  `preparing` 界面不渲染任何视频占位（否则用户以为摄像头正在开）。
· 申请顺序写死：主叫 `{audio}` → 发 invite → `{video}`；被叫 `{audio,video}` → 退 `{audio}`。
· `media_type` 是 UX 提示不是媒体事实（原句见 §2.9）；渲染以轨道为准。

── 时间 ──────────────────────────────────────────────
所有时间戳前端展示用服务端下发的 RFC3339 UTC；前端不参与时长计算。
duration_ms 一律由服务端算：min(客户端上报 active_ms, ended_at - connected_at)。
永不采信客户端时钟（树莓派无 RTC，项目已踩过)。
relay_bytes_in/out 采信客户端 getStats() 汇总（拿不到就 0），**只用于成本可见性**。
**例外要写清：45s 计时器的 RingAt 用控制器本机时钟**（收到 delivered 回执那一刻），
不用对端回传时间戳 —— 「不采信客户端时钟」说的是**不许用别人的时钟算时长**，
不是说自己的计时器也不能用 `time.Now()`。这两件事不要混。

── 跨节点三条纪律（写错得到的不是慢，是错误的终态/错误的时钟）──
1. **定案优先级不可调换**：任一 `result='delivered'` → `ringing` ＞ 任一 `result='busy'`
   → `busy` ＞ 全部 `not_here` → `peer_offline`。先判 busy 会把「一台在忙、一台空闲」
   判成 busy，直接丢掉一通本可接通的电话。
2. **被叫节点先查设备、再判忙**（§5.3 ⑦ 三步）；**被叫设备本地忙必须上行
   `reject{reason:'busy'}`**，不许静默忽略。静默忽略 = 主叫白等 45s 并拿到 `missed`
   而不是 `busy`（PRD T8）。**不要给裁决体加正交的 `busy:bool`** —— 没有消费者，
   且会造出两个可能互相矛盾的真相源（§5.3 ⑦ 已撤回该设计要求）。
3. **帧字段只有一种类型**：`candidates` 永远是数组，单条也包成数组；
   `state` 永远只有 `ringing|connected|ended` 三值，`canceled` 只属于 `result`（**唯一权威见 §5.2 禁令**）。
   协议里不允许一个字段两种形状 —— 跨版本兼容时必爆，而且爆在建连关键路径。

── 鉴权（三条，缺一不可）──────────────────────────────
1. 呼叫权限（**权限层**）：好友 AreFriends() ∪ 同活跃群 ShareActiveRoom()。目标账号被删除/停用 → 403。
2. 会话权限：通话双方必须是 caller/callee 之一，否则 403 not_call_party。
3. blob 权限：复用 CanAccessImageBlob（语音与图片同一套）。

── 铁律映射（工程师自查表）────────────────────────────
· 禁 crypto.randomUUID(  → 一律 newId()（browser_compat_test.go 会拦）
· 禁 .at(-1)  → ICE 候选取最后一个用 [arr.length-1]
· 禁 inset 简写 / 100vh / dvh；fixed 覆盖层必须 createPortal(document.body)
· .dropdown 不 portal（MainLayout 既有注释已说明原因）
· 换会话不重建组件 → chat 分支的 key={chatKeyOf(params)} 保持不变
· 禁 dangerouslySetInnerHTML（所有文案走 React 文本节点）
· n0 是合法节点号：SQL 里当「未初始化」用必须先 NULLIF($n::bigint,0)
· 禁止用 home_node 做路由/授权/推送判断 —— 改任何此类逻辑先问「异地登录还成立吗」
· 「推送」与「存储」两条判据：通话状态只走推送（内存），通话记录走存储（终结落库），
  两者都不许假设对方会替自己兜底
· 摘要格式 formatDirectoryDigest 返回 "rows:maxSeq"，本需求不碰
· moment_digest 三段格式与 moments 消费端本需求不碰
· admin_audit_action_check 白名单本需求**不加值**（聚合查询是只读的）
· 迁移 0037 单事务、可回退（只加列/加表/换约束，不删数据不改语义）
· 前端输入框字号 ≥16px
· 版本流程：先 bump VERSION 再 npm run build；部署后跑 deploy/check-live.sh

── 引用纪律（本需求踩过 4 次的坑 + 2 条流程红线）────────────
**凡是引用别的文档 / 别人的代码 / 别人说"已改完"的结论，落笔前重新读一次源文件，
并用可枚举的方式确认。** 不要引用记忆里的版本，也不要引用对方的口头确认。

具体做法（三种都做过，都真拦下过错误）：
· 引用 PRD 某条 → `grep -n "<那一句的特征词>" docs/PRD-AV-v1.0.md`，**贴出命中的行号**，
  再读上下文。行号是证据，记忆不是。
· 判断"某机制能不能复用" → `grep -rli <关键词> server/internal/`，**看命中的文件是不是
  真的那一层**。本设计就是靠这一步证伪了「复用节点间既有 WS」——
  命中的 5 个文件全是客户端接入通道，节点之间没有长连接。
· 引用"文档说 X 行" → 先 `wc -l` 再看是不是同一份文件（本仓库有多份 PRD 副本，
  本需求 PRD 在定稿过程中真实改过 759→777→783→788 四轮，**用行数做锚点必然对不上**）。
· 引用"工程师已按新契约实现" → 去看 struct 字段与注释，不看渠道消息。
  （本需求真实案例：架构稿漏了 `offer` 这个上行 action，照文档实现会没有 offer 上行。）
· **凡是关于「数据在哪」的判断，必须读一次写入路径再下结论。** 只读「读接口」会看到**初始态**，而不是**稳态**。本需求真实案例：`fetchBlobIntoLocal` 把字节缓存到对端本地盘，所以 `storage_path=''` 只是懒加载前的样子；据此推出的「删源即全网消失」在联邦下不成立（§10.5 / X25）。同一类错还包括把「枚举为空」当成「设备不存在」（D5）、把「迁移跑成功」当成「约束已生效」（X23）。
· **不许重整历史（`reset --soft` / `rebase` / 压 commit / 改已提交的 message）。**
  一律用新提交推进，哪怕形状不漂亮。两层理由：① **锚点值钱的前提是它不被重写**
  —— 本文档里所有「见 commit x」的引用会同时失效，锚点就成了假的；
  ② **回滚能力依赖历史不可变** —— 版本铁律「每次迭代必须能回滚」若历史可改写，
  回滚就只是纸面能力，出事时无法定位「当时那个结论对应哪一版」。
  **形状可以丑，历史不能飘。**
· **文档可以写「设想的坏法」，但必须形状上可辨认**：带「**设想 / 未验证**」标记，
  **不许写成陈述句**。（标题行因此从「踩过 4 次的坑 + 1 条流程红线」变成「+ 2 条」。）

  原因不是「读者会知道得少」，而是**读者会去修一个不存在的东西，而修法本身把好的改坏**。
  本实例：把 `media_type` 缺省写成「会被读成语音（静默降级）」，实际是 `ValidMedia` 不通过 →
  **400 硬失败**；照这句话去修，就会加一个「默认 audio」的兜底 ——
  **把硬失败改成静默降级，正好制造出文档声称的那个 bug。**
  **判据：这句话是在描述我跑过的路径，还是我想象的路径？** 跑过 → 陈述句；没跑 → 加标记。
  「形状上可辨认」是这条的抓手：抽象的「要谨慎」没人执行得了，`【设想】` 这种前缀能被执行。
  **它有两种等价形态，按载体选**：
  · **行内前缀** —— 段落里临时出现的设想（`【设想】` + 一句）。
  · **§9 的 X 表第一列**（「曾经的表述」）—— 整张表都是设想，**不再逐行加前缀**。
    为什么这种更强：行内前缀只标了「这是想的」，而 X 表还带**编号 / 核过的代码事实 / 现口径**，
    读者能一路看到「想的是什么 → 实际是什么 → 现在按哪个做」，这是前缀给不了的。
  **但代价必须承认**：`【设想】` 是**自解释**的，**结构不是** —— 不知道这条映射的人从 §9 翻进来，
  只会看到一张四列表，不会想到「第一列是想过的」。所以这条映射**同时写在两处**
  （本节 + §9.2 / §9.3 的表头），让「从哪儿进来」的人都能看见。
  **让人看见，比让人知道，可靠。**

> **为什么写成纪律而不是口号**：复核**同时能证伪和证实**——它既抓到了"读了旧副本"，
> 也确认了"产品经理真的改到位了"。省下这一步的代价，是把错的口径当成事实写进契约。

── 跨节点编码纪律（本需求新增，三条都必须遵守）────────────
· **`0` 在布尔语境里永远是错的。** 节点号空间是 **0–1023 且 0 合法**（n0 是真节点）。
  用**布尔**表达「有没有」，用**数值**表达「是哪个」：
  - ✅ `ringOutcome.delivered bool` 表「有没有送到」；`PeerNode` 只跟 `cfg.NodeID` 比
  - ❌ `if deliveredNode` / `if x == 0 { 没有 }` / `PeerNode == 0` 表示「还没定」
  第 9 次踩这个坑了（前 8 次在 SQL 层用 `NULLIF(x,0)`，这次是 Go 零值语义，
  后果是「n0 的日志干净得像成功，而出站信令一条都没发」，见 §9.2 X29）。
  ⚠️ 唯一例外：**SQL 里 `NULLIF($n::bigint,0)` 表示「未初始化」是既定语义**，
  那是列的可空性设计，**不要在 Go 侧沿用这个约定**——两处语义不同，混用就是这次的事故。
· **跨节点链路上的每个函数，注释里必须写两句**：
  ① **这段在对端节点上由谁执行**（控制器 / 被叫节点 / 两边都跑）；
  ② **它拿到的数据与本节点是否相同**（是否可能缺字段、是否可能为 nil）。
  这不是为了好看：这类 bug 在**同节点测试里 100% 绿、日志 100% 干净**，
  只能在读代码时问出这一句（X27 `forward()` 丢了整个 data、X28 relay 分支不跑状态机，
  都是这么发现的）。已有前科：`sender_origin_mismatch` / `PlacementOK` / `if replica { return }`。
· **注释里写的「已处理」，必须在紧邻三行内找得到对应语句。**
  `if !s.reg.Reserve(sess) { /* 已经登记过（重复投递）：只把帧再推一遍即可，幂等 */ }`
  是一个**空块** —— 注释描述的是意图，代码一个字都没做；三行之后的 `Abort` 反而把
  前一次合法建立的会话删了（§9.2 **X30**）。**「空块 + 一句解释」是 review 最难抓的形状**：
  读的人看到注释就往下跳了。分支体真的无事可做时，把话说成「无事可做的原因」
  （`// 无事可做：这里只需重推帧，不重建会话`），**不要写成像是已经处理过了**。
  ⚠️ 这条今天在代码里**触发不了**（`PostCallSignal` 不重试），它守的是**下一个给重试加码的人**。

── 契约写作纪律（本需求新增；**架构文档是契约，不是代码的转述**）────────────
· **契约文档写「必须发生什么」，不写「用哪个变量保证它」。**
  实现选择（用哪个字段、用布尔还是时间戳零值、要不要冗余锁）写进**代码注释与提交信息**；
  文档只写**行为**与**禁令**。理由不是文风：读者会把「用某某字段判断」当成需求，
  于是**换实现就等于违约**，而真正的契约（行为）反而没人守 —— 本需求的实例是 §9.2 X30 ④
  的四次来回：同一件事在 `3c7da3f` 与 `9f3cf45` 里各实现了一遍，每次都因为文档里那行
  「用某某字段」而互相判成错的。**文档里出现字段名，就等于给实现钉了一颗会随时间锈死的钉子。**
· **可执行判据（写之前先自己过一遍）**：凡是出现「用某某字段 / 某某表达式判断」的句子，
  都必须同时能被一个人的**黑盒行为描述**替代 —— 例如「会话仍在响、且这次邀请还没送达时才允许撤销」。
  **替不了，说明那句话是代码转述，不是契约**，它应该待在代码注释里。
  反过来也成立：一句只能靠读代码才能理解的话，对实现者是**指令**，对复核者是**噪音**。
· **配套的一条（写法层面，但后果是事故级）**：备选方案必须写成「**已否决 + 否决理由**」，
  不能写成「若另加……只许留一个」——「也行」在文档里等于「推荐」，
  而读者只看得到那个 ✅，看不到你心里的排序。


── 判定纪律 A–D（本需求新增；**四条规则正交，别互相串** —— 串了就会判错，本轮实例见 X30 ④）────────────
**A．用布尔表达「有没有」，用数值表达「是哪个」**（出处 X29，已踩 9 次）
  防的是「**合法零值**被当成哨兵」：n0 是合法节点号、`natives` 里的 0 是属性值。
  适用条件——**该数值的零值本身是合法业务值**。此时必须换成布尔，或换成另一个维度的字段。
  ❌ `PeerNode == 0` 表示「还没定」　❌ `deliveredNode == 0` 表示「没人送达」

  **🔁 A 的镜像错误（方向相反，同一个根源）**：`NOT NULL` 只说明「必须有个值」，
  **不说明「必须有个真值」**。看到必填列就假定它一定承载真信息，等于把「事实不存在」
  **压成零值塞进必填列**。A 讲的是「别把**合法零值**当哨兵」，这一条讲的是
  「别把**不存在的事实**压成零值」—— 两侧都是同一个根源：**分不清「值为零」与「事实不存在」**。
  本需求实例：`call_sessions.started_at` 是 `TIMESTAMPTZ NOT NULL`，而
  「这通电话**没有振铃期**」是一个**真实存在的语义**（占位期就被终结）。两个事实撞在一起，
  代码只能把零值 `0001-01-01` 当作真实时间戳写进去。**而且没有任何东西拦得住它**：
  跨度检查是 `ended_at >= started_at`，`0001 < 2026` 一路绿灯；这一列在**全部测试里零断言**。
  （修法归 §9.2 对应条目与提交信息，**不进契约**。第 3 层一旦掺进未落的修法，
  它就不再能用来对账 —— 对出来的差无法区分「代码没跟上」和「设计还没定」。）

**B．判「有没有发生过某件事」，用那件事自己写的字段，不用它的副作用字段**（本需求）
  防的是「用事件顺带留下的痕迹反推事件本身」—— 痕迹在**分支不一致**时会撒谎。
  ❌ `timer != nil` 判「已投递」—— 对端节点投递**成功**也不起表（X33）
  ❌ `PeerNode != 0` 判「已投递」—— 同一事实的第二种错法（且 n0 合法，见 A）
  ✅ **那件事自己在事件处理里写的那个字段**（字段名属实现选择，见 X30 ④ 第 3 层）

  **🔴 边界（最容易搞错的一格）**：当 B 的事实字段**本身就是时间戳**、且它的零值**不是合法的业务值**
  时（`0001-01-01` 不是送达时刻），`IsZero()` 是**合规**写法 —— 但**这不等于必须用它**：
  另选一个布尔同样合规，因为在这个条件下 A 的适用前提（「零值也是合法值」）不成立，
  **A 既不要求、也不禁止**。真正被禁的只有一件事：**两个都写**。
  一句话：**A 管「零值有没有身份」，B 管「用谁的字段」，C 管「同一事实只许一份表达」，D 管「只许一个时留哪个」；四条正交，别互相串。**
  **C 与 D 是配套的**（A、B 都有适用前提，C、D 没有）—— 所以当 A 或 B 判不出结论时，回到 C+D 就够用了。
  为什么值得单列：副作用字段与事实字段在**正常路径上永远同步**，所以单测 100% 绿；
  它们只在**分支不一致**时才分开（对端节点不起表、n0、重启后），而那些分支恰好是没有测试的那一半。
  两类错的具体形状：`timer` 在对端节点上永不改变，于是**同一个 `nil` 值在两个分支上指相反的事实**；
  冗余缓存则是把同一事实抄成两份，**新增一条必须永远同步的不变量**（本需求为此来回四次，见 §8「契约写作纪律」）。

**D．同一事实只剩一个表达的选择题：保留有独立业务用途的那个，删掉「只为该判定而存在」的那个。**
  依据：有独立用途的字段，即使这个判定将来改了也还得存在；只为判定而造的字段，
  一旦判定改写就变成**死代码或漂移源**（它还在写、但没人读了）。
  本实例：一个字段扛着 `started_at` / `duration_ms` 起点 / 界面「来电于 xx:xx」三件事，删不得；
  另一个只服务于这道闸 → **留前者、删后者**。
  ⚠️ D 的前提是 C 已经成立（只有一个）。**C 负责「不许两个」，D 负责「留哪个」** ——
  缺了 D，C 只是一句禁令，读者仍然要自己猜答案；有了 D+本实例，「留哪个」是**可推出的**，
  这正是 §9.2 X30 ④ 第 3 层可以**不写字段名**却仍然够用的原因（依据见本节开头那句）。

── 表述纪律 G–H（本需求新增；**讲怎么把判断写下来**，与上四条正交：A–D 管「判得对不对」，G–H 管「写得能不能被人正确使用」）────────────
**G．一个保证只许有「一个」裁决者；兜底层不许在注释里自称裁决者**（本需求，现场见 §11.1 C 表第 4 条）
  现场：`store/calls.go` 的 `InsertCallSession` 注释写「用 `ON CONFLICT DO NOTHING` 而不是报错…
  调用方据此判断『我是不是那个负责推终态帧的人』（用 RowsAffected），避免同一通电话给两端各推两次终态」；
  而真正在裁决的是 `registry.go` 的 `Finish → Outcome.Won`（注释也写「幂等性就靠这里」）。
  **两处都自称是幂等的实现，两处都写得很确定，而其中一处从未接线**：两个调用点
  （`service.go` 的 `finalize` 与 relay 收端）都是 `if _, err := …` —— **`bool` 零读者**。
  定性：这是「**设计过但没接上**」，不是「写错了」。证据是那段注释写到了具体机制（RowsAffected），
  不是一句含糊的「幂等」；是后来 `finalize` 引入 `Won` 之后没人回头删它。**这两种定性在文档里的待遇不同**，
  所以必须写准：设计意图可以留着当历史，写错了要当场抹掉。
  为什么危险（不只是注释难看）：下一个人在一条**没有 `Won` 闸**的新路径上落库，读到那段话会做出两个
  都对、加起来就错的推断 ——「幂等归 store 层，我不用管」＋「现有两处都丢弃 `bool`，我照抄」。
  那条新路径于是**既没有 `Won` 也没有看 `bool`**，同一通电话给两端推两次终态。症状是「结束界面
  闪一下又弹回来」，**没人会想到去查一条注释**。
  判据三条（都可执行）：
  ① `grep` 这个保证的关键词（这里就是「幂等」），数**有几处在声明自己是实现** —— 超过一处就要划界；
  ② `grep` 那个返回值的**读者**（`if inserted, err :=` 还是 `if _, err :=`）—— **声明存在但零读者 = 图纸上的守卫**；
  ③ 对每处调用点单独回答「它真正的闸是什么」，不许一处答完套用到另一处：
     `finalize` 的闸是 `Won`（更早、更强，所以丢弃 `bool` 是对的）；relay 收端的闸**不是** `Retire`
     —— `Retire` 是立碑不是删除，`byCall` 里仍有这条会话、`Get` 照样拿得到（见 §11.1 C 表与
     `registry.go` 的 `Retire` 注释），它的闸是「结构上只会有一次」。
  落法（两层各写一句，**不许互相抄**）：裁决层写「幂等**就靠这里**」；兜底层写「这是**库级去重**，
  防的是同一节点写第二行；它**不裁决**谁负责推终态」。**同一句保证出现在两个文件里，就已经是漂移源了** ——
  这跟「一个字段两个真相源」是同一条，只是从字段升到了句子。

**H．一个判断必须标出它的确定性；观察与定性要分开写**（本需求，正反两个现场都在 §11.1）
  这条管的不是「别判错」（做不到，也没必要），是「**读的人能不能正确使用你这句话**」。
  三个确定性，三句话，**不许混用句式**：
  · **核过了** —— 必须带**核查动作**（哪个文件哪一行 / 哪条命令 / 哪次变异），否则等同于「怀疑」；
  · **怀疑，没深究** —— 用「疑似 / 未见 / 未核对 / 我只查到这一步」这类能一眼分辨的词；
  · **推测，无证据** —— 必须显式写出来，**形状上可辨认**（与引用纪律同一条：写设想的坏法可以，但要标成设想）。
  **观察与定性是两个东西，必须分开写**：
  · 「代码里 `Get` 返回 `(Session, bool)`、图上写 `Session`」= **观察**。核过就是核过，可以直接写；
  · 「所以图落后于代码」= **定性**。它比观察多依赖一步（这里依赖的是「图头没有声明要省略返回值」），
    **那一步核没核，决定这句话是资产还是负债**。
  正反两个现场（同一张表、同一轮、我一个人写的）：
  · **反例**：§11.1 C 表第 3、4 条。观察是对的（代码确实返回两个值），定性是错的（它们是图头
    「返回值只写一个名字」这条约定的有意省略）—— **我把观察和定性写成了一句话，且没标那一步没核**。
  · **正例**：同一笔里我标了「属设计意图问题，不该混进『图落后于代码』那一笔」—— **一个确定性标记**，
    于是它被当成**待验证的线索**往下查，查出了 G 那条真缺陷。**起点是误报，标了确定性就变成了资产。**
  判据（一句话，直接用）：**写下一个判断时问「如果这条是错的，读的人会怎么处理它？」——
  答不出「他会去验证」的时候，这句话就还没写完。**
  最危险的形态不是全篇没标，是**并排**：七条核过的和一条没核过的放进同一张表、用同一种句式，
  并列本身就在暗示「同等确定」。要并排，就在格子里各带各的标记。
  与 §8 引用纪律的分工：引用纪律管「**事实**的形状是否可辨认」，H 管「**持有这个事实的人**自己知不知道
  有几分把握」—— 前者对读者，后者对作者。
  **🔴 H 的边界（不写清楚，它会被当成万能的）：H 只保证「读者知道这句话值多少力气去验」，
  不保证「作者的定性是对的」。** 前者是「该不该验」的问题（能靠格式规定），
  后者是「验完对不对」的问题（**只能靠别人真的去验**）。
  写成一句可操作的话：**标了确定性 ≠ 标对了。**
  · **反例一**（就在本文件里，§11.1 C 表第 3、4 条）：我给那两条标了「属设计意图问题，
    不该混进『图落后于代码』那一笔」—— **标记齐全、定性是错的**，错在把「图头声明要省略返回值」
    这一步漏核了。抓住它的不是 H，是读的人去验证。**H 提高被验证的概率，不提高正确的概率。**
  · **反例二**（自报，发生在用 A–H 审计本文件的过程中）：我一度要写「§11.1 E 节正文说
    15 个成员、括号里列了 16 个，自相矛盾」—— 回原文一看，**两处都没写数字**，
    是我把 §11.1 B 的「`Registry` 实际公开 15 个」串到了 E。**观察（我记得有个 15）被当成事实，
    定性（所以矛盾）没核就写。** 那条若进了审计报告，读的人会去改一个**不存在的数字** ——
    这正是 H 要防的伤害，而 **H 自己防不住它**；防住它的动作只有一个：**回原文看一眼**。

── 测试纪律（本需求新增，两条；**都由变异实验抓出来，不是理论**）────────────
· **第一条：任何一条判据都必须知道「哪条用例是它唯一的守护者」，并在那条用例里注明。**
  可执行判据：**删掉任意一条用例，都必须能说出「哪条判据失去了监护人」**。
  说不出 → 这条用例不承重；说得出 → 那条用例的注释里必须写明
  「我是 X 的唯一守护者，删我之前先补一条」。
  本需求实例：`Abort` 闸去掉「尚未投递」那半条件后，**只有跨节点 relay 那一格红**，
  控制器 / n0 两格仍绿 —— 因为它们有 45s 定时器，被 `timer != nil` 那半句**顺带兜住**了。
  推论比现象重要：**删掉那条 relay 用例，这条判据就失去监护人，而另外几条依然全绿** ——
  用例集自洽、实际失守。**多条用例覆盖同一条判据时，通常只有一条真正承重**；
  它们全绿会让人误以为「有四五个人在看守」，实际只有一个。
· **第二条：断言里不许出现与被测实现同源的推导式。**
  可执行判据：把被测实现换成它的**错误版本**（`snap.Seq + 1`、`sess.Seq + 1`、`time.Now()` 之类），
  这条断言**必须能红**；红不了它就是**恒真**，不是断言。
  本需求实例：终态帧 seq 的断言写成「等于 `lastIssued + 1`」，而实现是「`Finish` 拿新鲜快照再取号」——
  两者**恰好同值**，于是断言恒真，连变异都不红；改成「帧 seq 必须等于该 `call_id` 计数器的当前值」
  之后才分得开。
  **两条互相引用**：第一条问「谁来守护这条判据」，第二条问「这个守护者是不是真的在守护」——
  **一个恒真断言既是「没人在看」，又让第一条的答案看起来像有人看**，这是两者最危险的组合。
  **具体到本需求**：`0fa4973` 那条注释写着「我是这条判据的唯一守护者」（第一条做对了），
  而同一批用例里，终态帧 `seq` 那条原断言（`lastIssued + 1`）恰好恒真（第二条没做）。
  **两处看起来都在看守，实际只有一处有人。** —— 抽象规则讲十遍不如看这一格。
  同族的另一种形态：`byClientCall` 那处**恒真的幂等判断**（看起来在防重复，实际永远通过）。
  **恒真断言在 code review 里看不出来，只有变异能抓** —— 所以「能红」不是测试风格，是**测试的定义**。

── 伪码纪律（本需求新增）────────────
· **F．伪码可以用字段名，但每段伪码块的第一行必须是「本段表达的事实：<行为描述>」。**
  理由：伪码是**算法的具体化**，允许具体 —— 把它抽象掉就没人看了。但它的风险和正文一样：
  有人 grep 到字段名，就以为「实现就是这么写的」。要求先看到**事实**、再看到**形状**，
  就是为了让「当前这么实现」不至于被读成「必须这么实现」。
  本需求已经为此付过代价：同一个判定（「这次邀请到底送出去没有」）在文档里被写成字段名，
  实现跟着字段名来回翻了四次（§9.2 **X30** ④）。
  **适用处（三处，都只在开头补一行，不要重写）**：§2.3「设备级减法」五步、§5.4 状态机迁移表、
  §7 `Abort` 顺序契约那三条反例断言。
  可执行判据：**把这段伪码里的字段名全替换成「那件事」，再读一遍** ——
  如果读不懂了，说明缺的不是字段名，是**那句事实描述**。
  （编号沿用团队叫法；`E` 不使用，避免与既有引用混淆。）

── 前端禁止事项（本需求特有，违反任一条都是产品事故）──
· probeB() 严禁出现在 App.tsx / main.tsx / 任何 useEffect 的启动路径
· 严禁在 ChatWindowPage 里自己判 navigator.mediaDevices（只用 useAvCapability）
· **严禁第二个 track.stop() 调用点** —— 所有释放走 media.ts::releaseMedia()
· **严禁 `await` 任何网络调用之后才 getUserMedia({audio})**（必须先发起采集再发 invite）
· **严禁把 `{audio, video}` 合并成一次申请**（主叫侧；iOS 会一次弹两框且无法归因）
· **严禁用 media_type 预判媒体**：渲染以轨道为准，"邀请你视频通话"配纯音频 SDP 合法
· **严禁在任何分支里回改 invite 的 media_type / 回改来电文案**
· **严禁用 reasonCode 表达"能不能呼这个人"**（权限问题走 canCall() 隐藏入口）
· **严禁 `degrade` / `retry` 画成红色禁用**（只有 `no` 是红禁用，隐藏只有两个码）
· **严禁因缓存"之前拒绝过"就永久禁用入口**（每次真实申请一次）
· **严禁在本地通话中把 `call.invite` 弹成来电界面**：必须自动上行 `reject{reason:'busy'}`，**不弹界面、不响铃、不生成通知**（§2.3 代价与兜底）。服务端只保证「有设备能响就投递」，一个人不能同时打两通电话这件事由**设备自己**兜。
· 严禁两条语音并发播放（只经 av/player.ts）
· 严禁在通话中 removeTrack 或二次 createOffer（只用 track.enabled）
· **严禁逐条发送 ICE 候选**（必须经 §2.6.1 缓冲：满 3 条或 200ms 先到者触发，
  `icegatheringstate==='complete'` **强制 flush**，否则尾巴卡死到 ICE 超时）
· **严禁对 candidates 去重或排序**（ICE 对顺序/重复都不敏感，去重逻辑本身是 bug 源）
· 严禁把 TURN 凭证写进前端常量或 localStorage
· server 下发的 text 在 kind==='voice' 时必须忽略（那是给老客户端看的兜底）

── 服务端禁止事项 ─────────────────────────────────────
· 不得为呼叫信令向 fedsync_outbox 入队（见 §2.2）
· 不得用 home_node 决定扇出目标；扇出目标一律来自清单 + PeerAPI 覆盖
· 不得在 is_secure_context 之外的地方判断「能不能用媒体」
· 不得让服务端感知 `preparing`（不写库、不起定时器、不下发帧）
· 不得在 /av/config 里下发明文 turn 共享密钥（只下发派生出的 username/credential）
· 不得给 call_sessions 加 home_node / fed_seq / origin_node（不参与复制）
· **不得对上行 `candidates[]` 拆包/去重/排序/限长**（原样透传，见 §2.6.1）
· **不得把 `canceled` 写进 `state`**：`state` 永远只有 `ringing|connected|ended`，
  `canceled` 只属于 `result`（含 answered_elsewhere 那条终态帧，见 §5.2 禁令）
· **不得给 S2S 裁决体加正交的 `busy:bool`**（没有消费者，且会造两个真相源，§5.3 ⑦）
· 不得按用量拦截通话（Q8 不设硬上限）—— 只记录 + 软阈值告警
```

── 协作纪律（运维类，本需求新增；**共享工作区的事故都长这样**）────────────
· **一个意图完成就立刻提交。** 不要在共享工作区里攒改动等「凑齐一起提」——
  工作区是**共享的可变状态**，攒的过程就是让下一个人按脏状态做判断的过程。
· **`git status` 非空且已经过一次对话往返，必须在消息里说明「我留了什么、为什么还没提」。**
  不说明的代价不是「别人多问一句」，而是别人**必须猜**：「这是残留，还是有意在改？」
  —— 本需求已经发生过一次：四个 `M` 文件看起来像变异测试没还原，实际是正在写的功能。
  猜错的两个方向都是事故：删掉别人的在制品，或者把别人的半成品一起提交。
· **看到别人的未提交改动，不要替你判断它是残留。** 你只能报「我看到了什么 + 我为什么不确定」，
  由**改它的人**回答。**「看起来像残留」不是判断依据** —— 共享工作区里它换过好几次主人。
· 推论（**写给自己**）：别人转述的工作区状态**在传递途中就过期了**。
  说「我检查时（时间 / commit）状态是 X」，不要给会变的状态打背书。
· **改一处权威结论时，先 `grep` 它的旧说法在全文的分布** —— **权威表和验收项是照抄高发区，
  比正文更危险。**（本需求两次实例：六处 `call.busy`、两处 `byAccount`，全在权威表 / 时序图 /
  验收项里 —— 新写的那一处一改就对，旧的照抄位没人动。）
· **§9 的 X 编号是文档所有者的命名空间。** 任何人在提交信息或代码注释里引用 X 号之前，
  必须先 `grep` 确认它已存在 —— **引用一个不存在的号，等于给未来的排查者留一条死链**：
  `git log --grep X40` 能查到提交，文档里却没有 X40，于是读的人只有两个选择，
  要么怀疑文档漏了、要么怀疑自己搜错了，**两个都让人放弃追这条线**。
  （本需求实例：`3f9801f` / `cc75680` 的提交信息写了 `（X39）` `（X40）`，
  而当时 §9 只到 X38。提交信息不可改，唯一的干净路径是**文档把这号补上** —— 这也是本条存在的理由：
  补一行文档很便宜，而「已经发出去的引用」是收不回来的。）

---

## 9. 待拍板事项 与 **冲突清单（已全部收敛）**

> **状态**：截至 `PRD-AV-v1.0.md` **定稿版（与本文同批提交）**，上一轮报上去的
> 8 条「PRD × 代码冲突」与 **12 条「PRD 内部矛盾」**（X11–X22）**已全部回写进 PRD**，
> PRD §15 的四条 Open Question 也已**逐条写上结论并声明关闭**。
> 本文与 PRD 现在**没有未决分歧**。
> 下面两张表不再是"等产品改文档"的清单，而是**追溯 + 防回退检查单**：
> 谁哪天看到 PRD 又写回旧口径，照第三列驳回。

### 9.1 仍需产品侧动作（不是设计决策，是等外部事实）

| # | 事项 | 现状 | 影响面 |
|---|---|---|---|
| **N7** | 微信内置浏览器**真机实测**未回 | 三维度 `AV_WECHAT_BRANCH` 默认 `'B'`（拦截），两套行为都已实现 | 结论回来后**只改这个对象字面量**，不动任何页面逻辑 |
| **Q3** | 通话中截屏提示 | PRD §13.2 仍列为待拍板，正文按"不做" | 不做（Web 无法可靠检测，做了是假安全感） |
| **Q7** | 免打扰会话来电是否响铃 | 同上，正文按"不响铃不震动" | P1-03，不阻塞本版 P0 |

> **已定稿、不再列入**：N1–N6 / N8（PRD §13.3 已回写）、N9（`codec_unsupported` → `no`）、
> N10（WebKit 首次渲染乐观放行）、W1（微信默认 `'B'`）；
> 以及本设计的三条核心判断——**outbox 不复用**、**麦克风前置 / 摄像头后置**、
> **通话提示条走派生视图而非 system 消息**。

### 9.2 代码事实（**不会因为文档改而改，文案必须跟着代码走**）

> **读法**：本表**第一列是设想**（`【设想】` 的**结构化形态**，见 §8 引用纪律）——
> 第二列是**核过的代码事实**，第三列是现行口径。整张表都是设想，所以**不再逐行加前缀**：
> 前缀在这里没有增量信息，反而会盖住「事实列与口径列」的对照。

| # | 曾经的表述 | 代码 / 环境事实 | 现口径（已回写） |
|---|---|---|---|
| **X1** | 「音频在客户端加密后上传，服务端只落密文」 | `handleUploadImage` 收**明文**，服务端用本机 KEK `Seal` 后落盘，下载时 `Open` 后发明文。这是**服务端持密钥的静态加密** | ✅ 接口层明文 + 服务端 KEK 加密落盘；**不是客户端加密、不是 E2EE**。README 隐私章节按此写 |
| **X2** | 「通话结束在会话流插入一条居中系统提示」 | `messages.kind` 有 `'system'` 但**全仓库从未写入**，是僵尸取值；硬塞要动未读数 / outbox 白名单 / 分页 / WS ingest 四处 | ✅ 走 `/calls/sessions` 派生视图 + 前端按时间合并，**不写 messages 表** |
| **X3** | 「复用现有 WS 承载呼叫信令」（含上行语义） | **WS 是单向推送**（`ws/frame.go` 头注释：发送一律走 REST，WS 只做推送 + ACK + 心跳） | ✅ 只复用**帧信封**：下行 WS `call.*`，**上行一律 REST**（否则拿不到同步裁决） |
| **X4** | 「每帧带 `call_id` 与单调 `seq`」 | 单计数器无法同时服务**两个并行写设备** | ⚠️ 设计层细化：拆成**下行 `seq`（控制器单点递增）+ 上行 `seq`（每 `(call_id,device)` 各自递增）**，见 §5.2。PRD 未写此细节，但也不矛盾 |
| **X5** | 「组件复用 `ActionSheet`（已 portal）」 | `ActionSheet` 是**底部面板**，不是全屏覆盖层；覆盖层要自己的 portal + body 滚动锁 | ✅ `ActionSheet` 只用于「长按语音菜单」与「窄屏通话入口两项」；覆盖层是新的 `CallOverlay`，只借鉴其 portal 范式 |
| **X6** | 「语音消息在旧前端表现为『未知消息类型』占位」 | 老前端 `MessageItem` 只判 `isImage`，其余走 `renderMessageText` → 实际是**空气泡**，不是占位 | ✅ 服务端合成兜底正文 `[语音] 12″`，老客户端渲染成文字气泡。**发布前要验群聊 / 转发 / 通知预览三处同样生效** |
| **X7** | Open Question #1「我倾向复用 outbox」 | outbox 语义是"本地成功即成功 + 20 次重试 + 无 TTL" | ✅ **明确不采纳**，改同步 S2S RPC（理由 §2.2）。这是唯一推翻过产品倾向的一处，已在 PRD 落地 |
| **X8** | 「`duration_ms` 落 `media_meta` 更内聚」 | **无 `media_meta` 表**；`image_blobs` 有宽高但无会话语义 | ✅ 落 `messages.duration_ms`（带条件 CHECK），避免视图构建多一次 JOIN |
| **X9** | §10.3：n0 一次视频中继约占 3 Mbps 上行 | 成立；但 **n0↔n0 的通话若走中继，媒体会绕道 n1（阿里云）**，用云流量承载家庭内网对话 | ⚠️ 不改方案（n0 在双重 NAT 后无法自建 TURN）。`deploy/` 文档必须写清：n0↔n0 的 `relay_used` 占比单独看，异常高先查家宽 NAT 形态 |
| **X10** | 「中继是硬约束，必须做配额」 | 与 Q8「不设硬上限、不阻断通话」冲突 | ✅ 只记录 + 只读聚合 + 软阈值告警（语音 120 min/日、视频 45 min/日），**不拦截** |
| **X23** | 「改了 `CREATE TABLE` 里的 CHECK，迁移跑成功 = 约束生效了」 | **`CREATE TABLE IF NOT EXISTS` 在表已存在时整段跳过**：内联约束不会补、不会改，而迁移日志照样显示成功。0037 实际就这么踩过（改正 CHECK 取值后重跑，旧约束纹丝不动），最后靠 CREATE 之外再 `DROP CONSTRAINT` + `ADD CONSTRAINT` 重写、并在末尾用 DO 块逐条断言兜住 | ✅ **改已有表的约束必须 `DROP + ADD` 显式重写，不能只改 CREATE 里的内联写法**；写完要有断言（`pg_constraint` 里读回来比）。**「迁移跑成功」与「表结构对了」在 `IF NOT EXISTS` 面前不等价** |
| **X24** | 「新增一个 `kind` 只要改代码，约束会跟着走」 | `messages` 的 `blob_id` 匿名 CHECK 在 **`0004_im.sql:206`** 定形后，**0001→0037 之间没有任何一条迁移 DROP 或改过它**（`0013_message_recall.sql` 只加了 `recalled_at` 一列）。撤回逻辑（`store/messages.go:353`）必然 `SET blob_id = NULL`，而旧约束要求 `kind='image'` 时 `blob_id IS NOT NULL` → **图片消息的撤回从 0013 上线那天起一直 500，从未成功过一次**；语音消息因为同样继承这条约束，撤回也一样 | ✅ **新增 `kind` 前必须读一遍 `messages` 上现存的所有 CHECK**；改约束走 `DROP + ADD`（见 X23）。这类坑的共同特征：**不报警、只在运行期那一条写路径上炸，而那条路径恰好没人测**（与 `media_type='voice'` 同形） |
| **X25** | 「对端节点只保留元数据行（`storage_path=''`），源节点删了它自然就取不到」 | **`httpapi/federation_blob.go::fetchBlobIntoLocal` 回源成功后会 `Objects.Put()` 把字节写到本地盘、`MarkBlobFetched()` 填上 `storage_path` 并把 `origin_node` 置空。**所以 `storage_path=''` 只是**懒加载之前的初始态**，不是稳态：**只要对端有人打开过一次那张图/那条语音，对端就永久持有字节副本，从自己盘上取、根本不回源** | ✅ **任何「删除 = 全网消失」的方案在联邦下都不成立**（只在单节点部署成立）。撤回的真实语义见 §10.4；候选方案（读路径判定）见 §10.5 |
| **X26** | 「撤回时顺手把 blob 行删掉就行了」 | `image_blobs` 是**按内容去重共享**的（`media.go::ProbeImageBlobBySHA256`，键 = `sha256 + 发送者 + 会话`），且被**三处**引用：`messages.blob_id`、`moment_images.blob_id`（0010 有索引）、`article_images.blob_id`（0033 有索引）；`messages.blob_id` **没有索引** | ✅ **删字节会静默毁掉共用的其他消息 / 朋友圈 / 公众号图**。要判定「是否仍被有效引用」只能走读路径反查（§10.5），**不许删** |
| **X27** | 「跨节点上行转发就是原样搬运，能丢什么」 | `forward()` 曾传 `Frame: nil` —— 跨节点 `call.offer` / `call.answer` / `call.ice` 到对端 **data 全是 null**：状态机走到 `connected`、界面显示「通话中」，但两端**交换不到一条 SDP 或候选**，即「同节点一切正常、跨节点永远没声音」。这种故障会被归因成「TURN 没配好 / 运营商 NAT 太狠」 | ✅ `forward()` 必须用 `signalFrame()` **重建 data** 并带 `device_key`；**任何把帧跨节点搬运的路径都要有「data 非 null」的断言**——透传是错觉，data 是重建的 |
| **X28** | 「relay 分支只管推送，状态机自有别处跑」 | `Inbound` 的 relay 分支曾只推送、不跑状态机：被叫转上来的 `accept` 只推给主叫，控制器内存里那通还停在 `ringing` → 主叫发第一条 `offer`/`ice` 时被判「尚未接通」→ **409**，用户看到「跨节点一接通就断」 | ✅ 按 **`sess.Driver`**（我是不是控制器）分流。⚠️ **不能用「带不带 `Session` 快照」区分上下行**：`answered_elsewhere` 那条状态帧也是下行且不带 Session，按 Session 分会**在对端节点上再跑一遍状态机、产生第二个终态**。判据的本质是「**我是谁**」，不是「数据长什么样」 |
| **X29** | 「`0` 是合法节点号，所以当哨兵用没关系」 | **第 9 次踩同一个坑，这次换了层皮**：`deliveredNode == 0`、`PeerNode == 0` 把 n0（合法节点）当成「没有」——n0 的 delivered 回执被判成「没人送达」→ `peer_offline`；控制器在 n0 时它所有出站信令在 `relayToPeer` 里**静默 return，连一条「转发失败」日志都没有**。以前的形态是 SQL 层 `NULLIF(x,0)`，**这次是 Go 的零值语义**（把 0 当 `false`/空） | ✅ **用布尔表达「有没有」，用数值表达「是哪个」**：`ringOutcome.delivered bool` 表送达，`PeerNode` 只跟 `cfg.NodeID` 比。通则进 §8 编码纪律：**`0` 在布尔语境里永远是错的**（节点号空间 0–1023 且 0 合法） |
| **X30** | 「重复投递是幂等的 —— 代码里那个 `if !s.reg.Reserve(sess) {}` 空块就是处理它的地方」 | **`Inbound` ring 分支（`avcall/service.go:872-878`）那个块是空的**：注释写「已经登记过（重复投递）：只把帧再推一遍即可，幂等」，**块内一个字都没有**；紧接的 `if len(sent) == 0 { s.reg.Abort(req.CallID) }` 却**无条件撤销按 `req.CallID` 查到的会话**。而 `Registry.Abort`（`registry.go:121-134`）**没有任何状态检查**（`timer.Stop()` + `unbindLocked` + `delete(byCall)`，不分 `ringing`/`connected`）。→ 真出现重复投递，删掉的是**前一次合法建立的会话**：还在 `ringing` 就 Stop 掉 45s 定时器，`onRingTimeout` 里 `reg.Get` → `!ok` → 静默 return，**主叫永远停在「正在呼叫」，无终态帧、无落库、无日志**；已 `connected` 则抹掉**正在进行的通话**。`Abort` 的语义是「撤销一次未送达的**占位**」，而占位只存在于 `ringing` | ⚠️ **先修正可达性，别因为不可达就放过**：这条**今天触发不了** —— `PostCallSignal` 明确「同步、不重试、不入队」（`s2s.go:492-495`），`doWith`（`s2s.go:261-314`）无重试循环；控制器侧重复 `invite` 在 `ClientCallID` 幂等处（`service.go:207-216`）就返回 `Existing`，不再扇出。**所以它不是已发生的 bug，是一颗「等有人给 `fanoutRing` 加一次重试就立刻引爆」的地雷**，而加那次重试的理由永远听起来正当（「隧道抖一下，一通电话就打不通了」）。**按"会触发"修**：① `created := s.reg.Reserve(sess)`，**只有 `created` 为真才允许 `Abort`**；② **`Abort` 自带状态闸**（只许撤销 `ringing` 且尚未 `Delivered` 的占位，其余只记日志）；③ 空块改显式分支（`if created {…} else {只推送，不 Abort}`）。**④ 撤销闸（`Abort`）—— 分三层写，别混层**：　**〔第 1 层 · 契约：只写行为，语义不随实现变〕** 闸的契约是「**会话仍在振铃、且这次邀请尚未真正落到任何设备上**，才允许撤销」，其余一律拒绝并返回 `false`；调用方据此决定要不要记日志（**被闸挡掉必须可见**，不许静默）。两条推论同属契约：① `Retire` 之后再 `Abort` 是**合法**路径（`timer.Stop(); timer = nil; Abort(id)`），它必须是**无害空操作** —— 所以契约**不能**写成「没有定时器就拒绝」，那会把这条路径一起挡掉，变成新的死结；② 对端节点（`Driver=false`、没有定时器）上「已投递」的会话**同样**不许撤销。　**〔第 2 层 · 禁令：只禁形状，不指定字段名〕**（用哪个字段是实现自由，用错形状不是）　🚫 **拿「在同一事实的两种状态下取同一个值、却指相反含义」的字段当判据** —— 本族原型 `timer`：对端节点投递**成功**也不起表（X33），于是控制器侧 `nil` = 未投递、对端侧 `nil` = 已投递，**同一个值在两个分支上指相反的事实**，它在任何地方都不能当判据。　🚫 **拿合法业务值当哨兵** —— 节点号 0–1023 且 n0 存在（X29 本族），任何 `PeerNode == 0 / != 0` 形式的「有没有」判断都错，且在 n0 上**每通电话都错**。　🚫 **让同一个事实有两个真相源** —— 可以选时间戳零值，也可以选布尔，**但不能两个都写**：那样闸的正确性取决于「哪个先被写」，而正常路径上两者永远同步，单测 100% 绿，只在分支不一致时才分开。**这是本条唯一无条件成立的禁令，也是这一族来回四次之后唯一还站得住的东西。**　✅ 唯一允许的冗余：**只朝「拒绝」方向失效的锁**（fail-closed，例如 `timer != nil` 参与合取）—— 它不表达事实，只兜底：若将来有人让「未投递就起表」，它多拒一次，而不是让闸悄悄放行。　**〔第 3 层 · 实现现状：以代码为准，本层不构成契约〕** 表达「这次邀请有没有真的落到设备上」的是 `Session` 上的**一个**事实字段（`ReserveFor` 写「没有」、`Delivered` 的**两个分支**都写「有」）。🔴 **本层不点名那个字段是哪个**，也不描述它「扛什么」—— 本需求里它换过两次（`3c7da3f` 时间戳零值 → `9f3cf45` 布尔 → `6fcb38d` 回时间戳零值），每次换都伴随一次「另一处措辞没跟上」。描述它的用途，就会在下一次回滚时变成假话。闸 = **`State != ringing` ∨ 已投递 ∨ `timer != nil`**。**本文档刻意不记录「当前用的是布尔还是时间戳零值」**：两种写法在本项目里都出现过（`3c7da3f` 用零值、`9f3cf45` 用布尔），它属于实现选择 —— 写进文档只会让下一版照着过期的一行去改代码，而改错的代价是一通正在响的电话被静默终结。**（历史附注，保留是因为它是 §8 A/B 边界的实例）** 我中途判过「该加一个布尔」，那是**用错了规则**：把 X29「合法零值不能当哨兵」套到了时间戳上 —— 而 `0001-01-01` **不是**合法的送达时刻，X29 根本不适用。结论：X29 既不构成「必须加布尔」的理由，也不构成「禁止布尔」的理由 —— **它不裁决实现选择**，这正是本条要分三层的原因。边界见 §8「A / B 两条规则的分工」。 断言：`TestAbortAfterRetireDoesNotPanic`（不 panic、不产生第二行、不留死绑定）、`TestAbortGateInRealInterleave` / `TestAbortRefusesAfterDeliveredOnRelayNode`（真实交错：走 `Inbound` 的 ring 分支，并注入「在线表说设备在、帧一字节写不出去」的窗口 —— 只构造状态证明不了闸**会被走到**）。通则进 §8：**注释里写的「已处理」，必须在紧邻三行内找得到对应语句** |
| **X31** | 「`Finish` 被调用了就一定给出一个终态；调用方只要调了就一定收敛」 | **`failLocal` 在 `ringing` 空转**（`service.go:746-761`）：它调 `Finish(callID, ActionICEFailed, …)`，而 `transition` 的 `StateRinging` 分支只接了 `accept / reject / cancel / timeout / busy_resp / hangup` —— **没有 `ActionICEFailed`**（`session.go:97-131`）→ 落到 `return from,"","",false` → `Finish` **静默**返 `Won=false`：不推终态、不 `Retire`、不落库，会话仍是 `ringing` 且**占着忙标记**。而 `failLocal` 随后**无条件** `return SignalResponse{State: StateEnded}` —— **返回体说「结束了」，内存里还是 ringing**；客户端据此收敛到 ended，**再不会发任何上行**（它认为已终结）→ 两端状态永久分叉，被叫那台机器上这个人**永久占线**（只有 5 分钟墓碑 / 进程重启能解） | ✅ **`transition` 的动作闭集必须与调用方实际传的 action 对齐**；调用方传一个该状态不接受的 action，`Finish` **静默返 `Won=false`、不报错** —— 这是闭集的好处也是陷阱：**它挡脏值，但也吞掉编程错误**。三条修法：① `Finish` 的返回**必须被判**，`!out.Won` 时不许再声明终态；② 返回体的 `state` **必须来自 `Finish` 返回的 snapshot，不许硬编码 `StateEnded`**（没赢就如实报当前状态，让客户端按状态纠偏）；③ 单测枚举「`transition` 返回 ok 的 (state,action) 全集」与「调用方实际使用的 action 集合」**求差，差集必须为空** —— 这条测试比逐个补 case 可靠。**现状：本版已修**（`68dcc31`）—— `StateRinging` 补了 `ActionICEFailed`，返回体改成 `snap.Seq/snap.State`（没赢就如实报当前状态），会话不在登记表时如实 404。**这一行仍要留着** —— 它记的是**失效模式**（闭集吞掉编程错误），判据是那条集合求差断言，不是「这个 case 补没补」 |
| **X32** | 「忙标记用 Hub 在线表当活性权威，设备崩了会自愈」（§2.3 原话） | **`fb975ce` 之前**的 `Registry.Busy`（`registry.go:370-390`）是**账号级**：`byAccount[account] → 会话`，且 `if s.State == StateConnected { return s.clone(), true }` **无条件成立**，完全不看设备还在不在线 → 「手机崩了、浏览器关了，那台机器上这个人一直忙」，直到进程重启。**文档判据与实现直接矛盾，而错的是实现**。✅ **这条判据错已由 `fb975ce` 修掉**（`byAccount` 整张删除 → `busyDevices` 设备键；`Busy()` 只遍历 `hub.OnlineDevices` + `engagedLocked`），「设备全崩后永久占线」不复存在 —— **但别把这一条读成"那一笔顺手把事办完了"**（它同时修的是**另一件事**，见下一列） | ✅ **文档保留 §2.3 原话不改**（实现要向判据靠，不是判据向实现靠）。🔴 **这一行说的是"判据错"，`fb975ce` 同时修掉的还有"并发错"—— 两件事、两种失效模式、测试不能互相替代**：① **判据错**（X32 本体：`connected` 就判忙，不看设备活性）→ 失效模式「设备全崩后永久占线」，修法是让 `Busy()` 的输入只剩 Hub 在线设备；② **并发错**（`ReserveFor` 要解决的：`Busy()` 的检查与「占位」跨了**两个临界区**，两次读之间设备表会变）→ 失效模式「两个主叫同时呼同一人，各自都判不忙 → 双响」，修法是把「算哪些设备可用」与「占用它们」压进**同一把锁**、并把 `actual` 作为唯一投递清单返回。**只修判据不修临界区，双响照旧；只修临界区不修判据，设备崩了照旧永久占线。** 单测同理：「掐掉 WS 变不忙」证明不了「并发不双响」，反之亦然。可核对表述：`Busy()` 的输入**只有** `Hub.OnlineDevices(account)`，不在集合里的设备一律不参与判定；`engagedLocked` 只解开「会话不存在 / 已终结」的**陈旧绑定**，**活性归 Hub、陈旧归 Registry，两个职责不许混进同一个函数**。验证手段：登录两台设备、d1 通话中、把 d2 的连接掐掉 → 再呼该账号应回 `busy`（d1 占线）；把 d1 的 WS 也掐掉 → 应回 `not_here` 而**不是** `busy` |
| **X33** | （没人明写，但结构上极易被假定）「两个节点各有一个 45s 定时器」 | `Registry.Delivered`（`registry.go:199-230`）**只给 `s.Driver == true`（控制器）起 `time.AfterFunc`**；**对端节点（非 Driver）没有定时器**，它的终态只能由控制器下发。理由：两个定时器会产生**两个终态** —— 两边各自 `Finish` 都 `Won=true`，两行落库、两帧推送，主叫收到两次 ended。代价：对端在「控制器不可达」时**必须有一条不依赖定时器的出口** | ✅ 这不是 bug，但它**正是 X31 致命的结构原因**：`failLocal` 就是对端唯一的终结路径，而它当时在 `ringing` 空转 —— 所以 X31 不是"某条边角路径没人测"，是**那条路径被设计成唯一出口**。同时记住 `Delivered` 的对端分支**必须带设备列表**（代码注释已写明：空列表会让忙判定立刻变成不忙，同一台机器就能被同时呼两次） |
| **X34** | 「终结 = 落库 + 推帧，这两件事总是一起发生」 | **第一半（`failLocal` 不落库）本版已修**：它原来只做 `Finish` → 推 `call.state` → `Retire`，**不调 `finalize`**（那是「落库 + 推终态」的唯一入口）、也没有 `ctx`，于是「控制器不可达、由对端自己终结」的那通电话**全网零行 `call_sessions`** —— 界面说「通话失败」，通话记录里一条都没有。现在它走 `finalize`：**落自己那一行**（`recorded_by_node = 本机`）、推终态帧、立碑；`ctx` 用**自己开的 5s 内部超时**、不继承调用方 —— 理由：这个错误码客户端拿不到，等调用方超时只会变成「挂断按钮 30 秒无响应」。**同族第二处（`9f3cf45` 已修）**：`Inbound` 的 `ReserveDuplicateCallID` 分支 (a) 把 `actual` 直接置成 `devices`（**全部**在线设备，含已被别的通话占用的 → **双响**）；(b) 一帧都写不出去时**回 `notHere`** —— 而这条会话可能**早就在响**（上一次已经真的落到了设备上），控制器把 `notHere` 读成「对端离线」→ 走 `failLocal` 把一通**正在响**的电话终结掉；(c)「早就在响」与「上一次一个字节都没投出去」是要给**相反答案**的两种状态，而分支**一个都没区分**。（`Abort` 那半已被 `created` 挡住，剩下的正是「返回值」这半） | **通则保留 —— 而且正是它促成了修复**：**给任何路径加上「唯一出口」这个称号时，必须同时问一句「这条出口要不要留痕」；唯一出口的缺陷不是「少一条路」，是「整条链路没有备份」。** ⚠️ 我当初给它写的两个不修理由**都已被驳倒**：① 「补落库要引入『非控制器也能写终态』的例外、代价太大」—— **那个例外本来就存在**（对端节点在 `Inbound` 的 relay 分支照样 `InsertCallSession`，只是 `RecordedByNode` 填自己）；② 「概率极低」—— 那是**排期**理由，不是不修理由。现在是按**行为口径**分两格（判据不写字段名 —— 见 X30 ④ 第 1 层）：　**格 i（这次邀请已经落到过设备上 ＝ 它早就在响）** → 回 `delivered` + **上次实际送达的那批设备**（`sess.CalleeDevices`，**不是** `devices`：那些设备**早就收到过** invite；同时**不重推、不撤销**）。重复投递只可能是「控制器没收到上一次 ack」或「以后有人给 `fanoutRing` 加了重试」，两种情况下事实都是**已送达**，回 `notHere` 等于把一通正在响的电话判死。　**格 ii（建过占位、但一个字节都没投出去）** → 只对**它当时占用过的那批设备**重推一次（同样不是 `devices` —— 那会把 invite 推给已被别的通话占用的设备 → 双响），仍一帧发不出才回 `notHere`：这时「没人收到」是**事实**，`notHere` 是诚实的。　**第三件事（`actual = devices` 那行）同一次一并修掉了** —— 它和 X30 是**同一颗地雷**（今天不可达：`PostCallSignal` 不重试、`ClientCallID` 幂等在扇出之前就返回 `Existing`；谁加重试，它当天就变成双响），所以不留在「下次顺手」。　回归用例 `TestAbortGateInRealInterleave` 用注入的「在线表说设备在、帧一字节写不出去」窗口把两格都钉住了（变异：关掉格 i 的判据 → 回 `not_here`，红）。 |
| **X35** | 「`purgeLocked` 会回收一切过期会话，所以内存不会漏」（没人写过，但读代码时极易这样假定） | **它只回收「碑」**：条件是 `State == StateEnded && retiredAt` 非零且已过期。**对端节点（非 `Driver`）的 `ringing` 会话永远不满足这个条件 → 永不回收**；而 `Abort` 也拒它（`RingAt` 非零 = 已投递）→ 那个账号在那台节点上**永久占线，直到进程重启**。这是「控制器不可达」故事里**最后一个洞**，与 X31 同族、同根因：**对端节点的终结出口只有一条，那条出口没走到就是永久泄漏** | **P1，本版修**。判据**只用时间**：`!Driver && State == ringing && !RingAt.IsZero() && now-RingAt > 2×ringTimeout` —— 控制器有 45s 定时器，**超过 45s 不可能还存在合法的 ringing**。（读这一行时别和 X30 ④ 打架：这里的 `RingAt` 非零是**做时间差之前的有效性守卫**，不是「有没有投递过」的判断；两件事在正常路径上恒同步，所以看起来像同一件事 —— 这正是「同一事实两份表达」最难自查的地方。）三条纪律：　① 🔴 **不许把「该账号在本机没有在线设备」当条件**：设备在线、但客户端睡过去（后台 / 锁屏）时它**恒为假**，泄漏照样留着 —— 把活性判断拉进来是**制造新洞**，不是加保险。　② 🔴 **不许塞进 `purgeLocked` 的循环**：`purgeLocked` 只删过期碑，回收孤儿是**状态变更** —— 按 X32 那条「活性归 Hub、陈旧归 Registry」的分工，一个函数不许混第三个职责；抽 `retireLocked(s)` 共用，新函数由 `purgeLocked` **开头**调用，**不能直接调 `Retire`**（会重入锁）。　③ 收的是**立碑**不是删除 —— 重复 `hangup` 仍必须幂等 200。　**已知残留（不为它加字段）**：`RingAt` 为零值的会话必须跳过（那是投递进行中的微秒窗口），这类「占了位、一帧没投出、`Abort` 又没走成」的会话仍会漏。**另一条残留（当前不可达，只记）**：`Delivered` 只在 `r.onTimeout != nil` 时才给控制器起表，所以 `onTimeout` 没装配时 **Driver 的会话也不会超时** |
| **X36** | 「主叫的每台在线设备都会收到这通电话的帧」（读 `pushTo(accountID, …)` 的签名很容易这样假定） | **主叫在「非控制器节点」上的其他设备，整通电话零帧**：推送只走本机 Hub；跨节点只有 relay，而 relay 的收件人**恒为对端那个「被叫」账号** —— 主叫账号永远不是跨节点推送的收件人。所以通话正在进行，那台设备**界面上没有任何提示**，它不知道自己账号在通话中 | **P3，本版不修（已知不对称）**。**定性必须写准，否则会被当成品界 bug 去重开**：① 这**不是**「同一账号能同时开两通」的正确性缺陷 —— PRD ⑱ 已把并发语义降到**设备级**，并**明确接受**「同一人可在两台设备各接一通」；那台设备的「忙」由它自己兜（本地通话中收到 invite → 上行 `reject{reason:'busy'}`）。② 真正要记的只有**第一条后果：UX 不对称** —— 那台设备不知道有通话在进行。**补齐的代价**：要给信令平面加**第二种投递语义** —— 现有只有一种：控制器向各节点发**一次性同步 RPC**（不重试、不入队，§2.2 的红线）。跨节点广播等于承认「投递可能失败、需要谁来补」，而「谁来补」正是 §2.2 花一整节否掉的东西。**修之前必须先解决三件事**：① **授权** —— 现在 relay 的收件人恒为被叫，这不是顺手写的，它保证「你不是这通电话的被叫，就不会从别的节点收到 invite」；按账号广播就得重新回答「非控制器的那个节点凭什么推这帧」。② **失败语义** —— 广播失败要不要重试，重试就是入队。③ **幂等** —— 同一 `call_id` 的 invite 两次落到同一台设备 = 双响，而现在正是靠「单点扇出 + `ClientCallID` 幂等」在扇出前就挡住的。**不要并进 X32** —— X32 是判据粒度错误，这条是设计取舍 |
| **X37** | 「终结 = 落库 + 推帧，客户端收到终态帧就算结束了」 | **`finalize` 的顺序是「① 落库 → ② 推帧」**（修 `TestRingTimeoutMissed` 的 flake 时确认：fake 存储在 `InsertCallSession` **内部**就把行塞进 channel，用例从 channel 拿到行的那一刻 ② 可能还没执行）。所以进程若在两者之间崩溃，会出现**库里有终态行、客户端没收到终态帧** —— 界面停在一个不会动的「通话中」，重启后记录里却有这通电话 | **P3，本版不修（不改服务端顺序），但它是一条对客户端的契约**：**客户端必须有「重连后回查」的兜底** —— WS 重连 / 回到前台时，对仍在「通话中」的 `call_id` 重新取状态（或拉一次通话记录），**不能只靠「我收到了终态帧」判定通话结束**。本版单节点概率极低（崩溃窗口只有一次内存推帧），但这条契约在联邦下是**必需**的：对端节点的终态本来就依赖控制器下发，它拿不到就只能回查。**与 X31 / X33 同族，但它是客户端侧的同一族** —— X31/X33 是「对端节点的终结出口只有一条，那条没走到就永久泄漏」，X37 是「客户端的收敛入口只有一条，那条没收到就永久停在响铃」。**同一个结构缺陷，在服务端表现为泄漏、在客户端表现为卡死** |
| **X38** | 「迁移文件末尾那段 14 列断言已经证明 schema 是对的」／一般形态「自检与断言写在最后就够了」（没人写过，但默认都会这么排） | **它所在的位置与顺序，会让它的诊断价值被吃掉 —— 而吃掉它的东西每次都不一样。两个真实现场**：　① **`0037_av.sql`**：14 列断言在文件末尾，而前面的 `ALTER ... ADD CONSTRAINT` 与四条 `CREATE INDEX` **已经引用了其中 8 个列**。隔离集群实跑（正常路径 37 条迁移全绿、`\d call_sessions` 14 列 7 约束齐全）：`DROP COLUMN reason` → `P0001` 点名 reason ✅；`DROP COLUMN relay_bytes_in` → `42703 column does not exist` ❌ 裸炸。同一份断言，**6 个列拿得到解释、8 个拿不到** —— 缺这 8 列时前序 DDL 抢先炸了，断言**根本没机会说话**。　② **`orphan_ring_test.go` 的 `TestReapOrphanRingingSkipsNonOrphans`**：变异是「删掉零值守卫」，现场是「投递进行中的占位被误收」，但实际报出来的是**前面那条窗口边界的聚合断言**（「不该回收，实际回收 1 条」）—— 排障的人会去查比较符，而真正的原因在零值守卫，**方向完全反了**。齿是有的、红也是对的，但**诊断被顺序吃掉了** | **P1，本版修**。通用形态两条，缺一条都修不干净：　**① 位置 —— 自检必须排在所有「依赖被检查对象」的语句之前**，否则它检查的是一个**已经被别的东西炸过的现场**，文案永远落不到那些被依赖的对象上。　**② 顺序 —— 具体断言在前，聚合断言在后。** 聚合断言只会说「多了 1 条」，说不出是哪一条；它排前面时会把具体断言的诊断价值**完全遮蔽**，而遮蔽的方向往往是**把原因指错** —— 那比没有断言更坏。　**判据（就一句，直接用）**：做一次变异，**如果红出来的那句话描述的不是你改的那件事，就是被遮蔽了**。　**⚠️ 定性两条，别写错**：　**(a) 这是诊断缺陷，不是安全缺陷** —— 缺列时迁移照样失败（`42703` 也是失败），**不会静默通过**。所以不许写成「断言没生效」：它生效了，只是排在错误的位置。　**(b) `0037` 的修法是「拆两段」，不是整体上移**：**列断言前置到 `CREATE TABLE` 之后、`E2` 之前**；**约束断言必须留在 `E2` 之后** —— `E2` 的职责就是把缺失的约束补回来，断言放到它前面会在一个**本来能修好**的状态上报死。判据：把约束断言挪到最前面试试，**如果它开始对「能修好」的状态报错，说明挪过头了**。　与 **X37** 不同族：X37 讲「出口只有一条」，X38 讲「**检查点排在错误位置，于是它的价值被前面的语句吃掉**」 |
| **X39** | 「`Delivered` 的两个分支各写各的 `RingAt` 没关系，反正两边都写了」／一般形态「同一个函数里的两个分支各自实现同一条规则，只要每一处单独看起来都对就行」 | **两个分支各写了一次 `RingAt`，「零值该怎么办」于是长成了两种答案**：控制器分支是 `if ringAt.IsZero() { ringAt = r.now() }` 之后 `s.RingAt = ringAt.UTC()` —— **兜底 + 无条件覆盖**；对端分支只有 `if s.RingAt.IsZero() { s.RingAt = ringAt.UTC() }` —— **判空了却不兜底**，条件恒成立、**写进去的还是零值**，而且**只写首次**。**两处差异方向相反**：前者能兜底，但重复投递会把起点往后推；后者保住了起点，但零值进来、零值出去、**再也改不动**（guard 的条件就是「零值才写」，写进去的仍是零值）。失效模式不是一处、是**两处一起静默**：对端节点的 `RingAt` 一旦落成零值就永久为零 → **X35 的孤儿回收永远跳过它**（判据里明确跳过零值）＋ **X30 的 Abort 闸永远判「未投递」**（放行撤销）→ 表现为「那台节点上这个人**永远忙，直到进程重启**」＋「一通正在响的电话被从 `byCall` 里抹掉，设备还在响、控制器此后每条上行都拿 410」。不报错、无日志；而两个差异在正常路径上**永远同步**（都拿到非零 `ringAt`），只在分支不一致时分叉 —— 所以**单测 100% 绿** | ✅ **P1，本版已修**（`3f9801f`）：兜底**提到入口**、两条分支不许再碰 `RingAt`；另加「只认首次投递」的 guard（零值才写、非零一律保留）。**通则**：同一个函数里两个分支对同一入参给两种处理，**等于这个参数的契约没写在签名上** —— 只读签名的人永远发现不了这件事。**判据**：把「两个分支各写一遍」的那部分抽到入口处写一次；**抽不出来，说明两个分支要的其实是不同的东西 —— 那就该是两个函数，而不是一个函数里的两个 if**。**测试**：`TestDeliveredFillsZeroRingAtOnBothBranches`，第三子断言「重复投递不许把起点推后」是那个 guard 的**唯一哨兵**（删入口兜底 → 前两条红；兜底改成无条件覆盖 → 只有第三条红）。⚠️ 这一行留着，记的是**失效模式**（同一条规则有两个实现），不是「这个 `if` 补没补」 |
| **X40** | 「`started_at` 只有一个地方写，兜一处就够」／一般形态「同一个值有多个写出点，逐个 copy 过去，每处单独看起来都对」 | **`started_at` 有四个出口**，各自格式化、**没有一处兜零值**：① 终态帧 `data.StartedAt`；② 落库行 `row.StartedAt`；③ 跨节点快照（对端节点会把它落成**自己那一行**，喂裸零值等于**把同一个 bug 复制到另一台机器**）；④ 接听后推给「被判出局」设备的 ended 帧。零值落成 `0001-01-01T00:00:00Z`，**三层防线全都不拦**：列是 `NOT NULL`，但零值 `time.Time` **不是 NULL**；`call_sessions_span_check` 是 `ended_at >= started_at`，公元 1 年更早、**也是真的**；Go 侧该字段**修复前全库测试零断言**（`git grep 'StartedAt' -- '*_test.go'` 在 `3f9801f^` 上零命中，修复后 19 处）。**原以为只有一处，实际四处** —— 逐个 copy 的代价不是多写三遍，是**漏了三处，而没有任何一处会报** | ✅ **P1，本版已修**（`cc75680`）：抽 `ringStartedAt(ringAt, fallback)`，`fallback` 取「这次终结 / 这次告知的时刻」—— 零值意味着占位刚建、投递还没落地就被终结，真实振铃时长是 0，`started_at == ended_at` 是**事实**；四个出口统一走它。**通则**：**一个事实有几个写出点，就必须有几个兜底 —— 除非把它抽成一个函数。** 判据：`grep` 那个值的构造式出现了几次；**出现几次就有几个漏点**。**同族第二件事（另一种错，别并成一条）**：④ 那一帧里 `started_at` 与 `ended_at` 原先来自**两次** `s.now()`，理论上能出现 `started_at > ended_at` 的一微秒 —— 两端界面拿到一个**自相矛盾的区间（负的振铃时长）**。**同一帧里的多个时间戳必须取同一次时钟**（`toldAt := s.now().UTC()` 取一次，两个字段都用它）。⚠️ 这一格**与 `span_check` 无关**：`span_check` 只挡落库，**帧这一侧没有任何东西拦** —— 别把它读成「反正约束会拦」。**测试**：`TestFinalizePlaceholderStartedAtIsSane`，第三子断言「已投递会话的 `started_at` 必须保持 `RingAt`」是兜底的**唯一哨兵**（兜底改成无条件覆盖 → 前两条仍绿，只有它红） |

### 9.3 上一轮报上去的 **12 条 PRD 内部矛盾**（已全部回写，防回退）

> **读法**：同 §9.2 —— **第一列是设想**（`【设想】` 的结构化形态），第二列是 PRD 的现行口径，
> 第三列是落点。**不再逐行加前缀。**

| # | 旧的 A 处（已作废） | 现口径 | PRD 落点 |
|---|---|---|---|
| **X11** | §11.3「跨节点经现有**联邦 outbox** 转发」 | **同步 S2S RPC**，不排队不重试；失败即 `failed` | §11.3 跨节点条 |
| **X12** | §9.3.2「P 路径 / Q 路径」 | **单路径**（麦克风前置、摄像头后置），P/Q 作废 | §8.4 开头 |
| **X13** | §7.2 **T19** 中继配额耗尽 → `quota` | **本版不实现**；`quota` 不是合法 reason | §7.2 已删 T19 / §13.3 N1 |
| **X14** | §9.3 表：`codec_unsupported` = **隐藏** | `no`（红禁用 + 点击给原因） | §9.3 表 + §9.3.1 + N9 说明 |
| **X15** | §9.1 **D1**「通话图标**隐藏**」 | `no` → **置灰可点**，点击给原因 | §9.1 D1 |
| **X16** | C6「`/images` + **客户端加密**」 | 明文上传 + 服务端 KEK 加密落盘 | C6 + §10.1 |
| **X17** | §13.1 备注用「**iOS 手势上下文**」解释媒体前置 | 理由改为**结构性保证 vs 补偿逻辑**；手势上下文说法**已声明不成立**（transient activation 有几秒窗口） | §7.1 注 + §8.4 ⑮ |
| **X18** | P0-08 ⑤「`invite.media_type` **反映真实结果**」 | `media_type` = **主叫意图（UX 提示）**，不是媒体事实；`invite` 不带降级信息 | §8.4 步 3a/5 + §11.3 契约三条 |
| **X19** | §9.3.2「第 ④ 步**始终可执行**」 | **不是"永远可执行"**：WebKit 首次渲染拿不到 `perm_denied_cam`，④ 步在"拿到真实结果之后"执行 | §9.3.2 可执行性说明（v1.2-final 更正）+ N10 |
| **X20** | §11.3「45s **从 `invite` 落库起算**」 | 45s 从 `invite` **送达对端节点**起算；**不得为计时 INSERT 未完成行** | §11.3 超时条 |
| **X21** | §11.2 `call_id` 写作 **uuid** 类型 | `TEXT 'call_<hex>'，与全站 `msg_` / `blob_` 风格一致；真库落地 `TEXT PRIMARY KEY`，`information_schema` 已确认。**`uuid` 在这里指语义唯一，不是 PG 的 `uuid` 类型** | §11.2 已改为 `TEXT`，与本表一致 |
| **X22** | §7 状态机写 **9 个状态**（漏了客户端本地态 `preparing`） | **10 个状态全部实现**（含 `preparing`）；`preparing` 只为麦克风把关，`calling` 内摄像头失败**不改变状态** | P0-06 + §7 |

> **还剩 2 条属"设计层细化、PRD 未写但也不矛盾"**，不是分歧、不需要 PRD 改：
> **X4**（上下行两个 `seq` 计数器分开）与 **X9**（n0↔n0 绕道 n1 的观测建议）。
> 它们是实现细节，工程师按本文做即可。

> **另 3 条"PRD 措辞级"问题已由产品经理处理**（不涉及设计变更，仅记录防回退）：
> **E1** P0-08⑤「起播即开摄像头」与「失败则通话照常建立」两句打架 → 统一为
> 「预览起点 = 摄像头流到手那一刻」；
> **E2** §15 四条 Open Question 均已被本设计关闭 → 已改为带结论的表；
> **E3** T0c 把「用户主动取消」与「30s 超时」共用「未获得麦克风权限」是**错误归因**
> （用户自己点了取消，却被告知权限有问题）→ 拆成两句文案。

---

### 9.4 前后端帧契约对账（**给 T04 / T05 照抄的三张清单**）

> 编号说明：原计划放 §9.3，但那格已被「PRD 内部矛盾」占用，故为 §9.4。
> **帧的生产者逐帧见 §5.2「生产者表」，本节不重复那张表** —— 这里只写**前端该做什么**。
> 起因值得记一句：这轮对账证明「文档与代码不一致」不是整洁度问题，
> **是前端会照着一份错的东西写代码**，而且错得看不出来（接口 200、通话还通）。

#### (a) 前端订阅哪些帧

| 常量 | 有生产者 | 前端该怎么处理 |
|---|---|---|
| `call.invite` `call.ringing` `call.accept` `call.offer` `call.answer` `call.ice` `call.state` | ✅ 7 个 | 订阅并驱动状态机。**其中 `call.state` 是终态的唯一权威** —— 除它以外任何帧都不许独立决定「通话结束了」 |
| `call.busy` `call.reject` `call.cancel` `call.hangup` | 🚫 4 个 | **只许订阅上面 7 帧**；这 4 帧**必须**落到一个 `default` 分支：**丢弃 + 计数**（dev 下 `console.warn`）。**不许**把它们当成功事件处理，**不许**因为「写 switch 时手顺」给它们空实现以外的语义 |

三条补充（写在表后面，因为它比表容易被忘）：

1. **丢弃要可观测**：`default` 分支必须**计数**（一个 `unknownFrame` 计数器就够）。
   漏写 `default` 在 JS 里不会 panic（`switch` 无匹配就是空操作），
   所以「漏了」和「写了但没用」在行为上完全一样 —— **只有计数能分开它们**。
2. **这 4 帧是保留的未来扩展位，不是 bug。** 谁看到它没有生产者就想「顺手去服务端补一个」，
   先读 §5.2：`busy` 的语义**已经定过**了 —— 上行 `reject{reason:'busy'}` + 下行
   `call.state{result:'busy'}`。补一条 `call.busy` 就是**第二个真相源**（§8 规则 C）。
3. **前端不许按「收到某帧」判定终态**。判据是行为：把每一条路径走完（接通 / 拒接 /
   取消 / 挂断 / 45s 超时 / 忙 / 对端离线 / ICE 失败 / 双设备抢占），
   界面都必须收敛；**删掉那 4 个 `case` 之后仍然要收敛**。

#### (b) 终态上报的 `relay_bytes_*`：来源、时机、缺省

| 字段 | 来源 | 何时取 | 没测到怎么办 |
|---|---|---|---|
| `relay_bytes_in` | `pc.getStats()` 里 `type==='candidate-pair' && state==='succeeded' && nominated` 那条的 **`bytesReceived`** | **`hangup` 上行之前**（`pc.close()` 之后 stats 就没了） | **不发这个字段**（走 `omitempty`）。**绝对不许写 0** |
| `relay_bytes_out` | 同一条 pair 的 **`bytesSent`** | 同上 | 同上 |
| `relay_used` | 该 pair 的 `localCandidateId` / `remoteCandidateId` 对应候选的 `candidateType` **任一为 `relay`** 即 `true`（§2.6 已定） | 同上 | 不发（服务端读成 `false`） |

> **🔴 缺省值不许写 0 冒充「测到了、就是零流量」。** 写 0 是**伪造事实**；
> 不发才是「我没测到」。这两件事在协议层必须分开（`omitempty` 就是干这个的）。
>
> **但必须同时知道一个本版的硬限制**：`call_sessions` 这两列是
> `BIGINT NOT NULL DEFAULT 0`，所以「不发」落到库里**仍然是 0**，
> 与「测到零流量」**在库里无法区分**。而
> `CHECK (relay_used OR (relay_bytes_in = 0 AND relay_bytes_out = 0))` 会**愉快通过** ——
> 假数据能落库、报表全是零、没有任何告警。所以：
> - **报表口径必须写死一句**：「`relay_bytes_* = 0` 既可能是零流量，也可能是**未上报**」，
>   任何据此得出的「本月省了多少钱」都要先看 `relay_used` 的分布再下结论；
> - **在加上 `relay_bytes_reported` 之前，这个数是「下界」，不是实测值。**
>   具体说：**任何基于 `relay_bytes_*` 算出的成本数字，必须先看 `relay_used` 的分布**；
>   `relay_used=false` 的行里，`0` 是「真的没走中继」还是「没上报」**无法区分**。
>   ⚠️ 「下界」这两个字必须出现在报表标题或脚注里 —— 不写的话，报表上会出现一个
>   **看起来精确、实际是下界**的数，而数字一旦印出来就没人再怀疑它；
> - 要真正区分得把两列改成可空、或加一列 `relay_bytes_reported bool` ——
>   **本版不做**（属迁移成本，不在本次范围）。这是一条**已知限制，不是待办**，
>   记在这里是为了让下一个人别以为「0 就是 0」。

#### (c) `omitempty` 的边界：哪些字段能省，省了服务端读到什么

| 字段 | 能省吗 | 省了服务端读到什么（**已核代码**） |
|---|---|---|
| `action` | ❌ | 空串 → `ValidUplinkAction` 不通过 → **400 `invalid_call`** |
| `seq` | ❌ | 0 → 被当成该设备的上行水位起点，`UplinkSeen` 的幂等判重**整体失效**（重试会被重复处理） |
| `media_type` | ❌ | 空串 → `ValidMedia` 不通过 → **400 `invalid_call`「media_type 只能是 audio 或 video」**。⚠️ **不是**「默认成语音」—— 这里没有默认值，缺失就是硬失败（这条要认真读：静默降级是更坏的错，而**本版不是那种错**） |
| `device_key`（`accept` 必带） | ❌ | 空串 → **400「接听必须带 device_key」**（没有它只能退化成整账号接通，两台设备都去建 PC → 「两边都没声音」） |
| `device_key`（格式 / 在线） | ❌ 写错也算省 | 格式不对 → 400；**格式对但设备不在线 → 409 `device_not_found`**。这是**故意**把「静默无媒体」变成当场可见的失败 |
| `candidates`（`ice`） | ❌ | 空数组与「没带字段」是**同一件事** → 400；只发一帧空数组，整轮协商看起来正常，直到 ICE 超时 |
| `sdp`（`offer` / `answer`） | ❌ | 空串 → 对端 `setRemoteDescription` 失败，表现为「接通了但一直连不上」 |
| `reason` | ✅ | 只有 `reject` 会读它；其余 action 带了也无副作用 |
| `active_ms` `relay_used` `relay_bytes_in` `relay_bytes_out` `media_state` | ✅ | 读成 `0` / `false` / 空 —— 都是「没有这个事实」，与语义一致。**唯一例外是 `relay_bytes_*`，见 (b) 的缺省纪律** |

**下行方向的 `omitempty`**（`result` / `reason` / `ended_at` 三个字段缺失时前端会看到什么）
见 §5.2「`omitempty` 的三个字段」表 —— 那里写的是**现象**，本节写的是**上报边界**，别混。

---

## 10. 运维必做项（发布前置条件，不完成不许发）

### 10.1 coturn 部署（**只能部署在 n1**）

n0 是树莓派在家宽 NAT 后、公网仅 cpolar 隧道：**隧道上跑不了 TURN**
（UDP 不通、带宽也不成立于 1.5 Mbps × 2）。跨节点中继一律走 n1。

```ini
# /etc/turnserver.conf（n1）
listening-port=3478
tls-listening-port=5349
# 🔴 REST API 凭证模式：密钥只存在于本机，服务端不需要存任何账号
use-auth-secret
static-auth-secret=<DANGEROUS_TURN_SECRET 同值>
realm=lingofstyle.com
# 中继端口段。收窄到 49152–65535 是 IANA 动态段，最省事也最不容易和别的服务撞。
min-port=49152
max-port=65535
# 不落盘、不写日志内容：与 README 隐私承诺一致
no-cli
no-tlsv1
no-tlsv1_1
# 生产建议：关掉明文 3478 只留 5349？—— 不要。UDP 3478 是首选传输，
# 关掉会把一半移动网络用户变成 TCP 中继，延迟与带宽都变差。
```

**阿里云安全组必须放行（这是运维必做项，缺一项就会出现「部分用户永远连不上」）**

| 端口 | 协议 | 用途 | 备注 |
|---|---|---|---|
| **3478** | **UDP** | TURN/STUN 主传输 | 首选。不放行 → 移动网络用户大面积失败 |
| **3478** | TCP | TURN over TCP | 兜底（UDP 被封时） |
| **5349** | TCP | TURN over TLS | 兜底（严格代理/企业网） |
| **5349** | UDP | TURN over DTLS | 可选，建议一并放行 |
| **49152–65535** | **UDP** | 中继端口段 | 不放行 → allocation 建得上但媒体不通，**现象是「接通了没声音」**，最难查 |
| 443 / 80 | TCP | 既有 nginx | 不动 |

> 上线自查：`turnutils_uclient -u <username> -w <credential> -p 3478 <n1>`
> 建一次 allocation 并跑 10 秒数据。**这一条不过，跨节点通话一定有问题**，
> 且现场表现为「有时能通有时不能」，不要靠猜。

### 10.2 密钥与配置

- `DANGEROUS_TURN_SECRET`（32 字节 hex）：只存 n1 的
  `/etc/dangerous/server.env`（**600，属主 root:dangerous**），与
  `turnserver.conf` 的 `static-auth-secret` 同值，**不进 Git、不进快照、不进日志**。
- `.gitignore` 已封死 `deploy/config/*.env`；模板里只能写空值。

### 10.3 发布清单

1. `VERSION` → `v0.39.0`（**先 bump 再 build**）。
2. 迁移 `0037` 在 n1 → n0 顺序应用（表结构变更向后兼容，可先 n1）。
3. `av_enabled` 等四个开关**保持 false 部署**，然后按 PRD §14 灰度顺序逐个打开（**不可跳级**）：
   语音消息 → 同节点+仅好友+仅语音 → 同节点视频 → 跨节点（**先 n1→n1 节点内部，再 n0↔n1**）。
   ⚠️ **`av_relay_enabled` 必须在「同节点语音」阶段之前打开**，否则对称 NAT
   用户会大面积失败（PRD C4：对称 NAT 下打洞成功率约 40%）。
4. README「关于隐私」已补三段（§10.2 的 X1 事实版本）**+「撤回」的真实语义（按 §10.4 的三层边界写，不得写成「撤回即删除」）** —— **发布必做项**。README 与 PRD §10.1 口径不一致时，**以 PRD §10.1 为准并改 README**。
5. 灰度期人工观测 `GET /admin/calls/relay-usage`，`relay_ms` 增长曲线就是
   阿里云账单的前瞻指标。
6. 回滚：关掉全部 `av_*` 开关即可，**不需要回滚数据库**
   （`call_sessions` 与 `messages.duration_ms` 对旧版本无影响；
   语音消息在旧前端渲染成兜底文字，已验证不崩）。

---

### 10.4 隐私叙述：「撤回」的真实语义（**发布必做项，措辞与 PRD §10.1 逐字同口径**）

这一节存在的理由与其他运维项不同：**它不是"做一件事"，而是"不许说一句不成立的话"**。
README「关于隐私」发布前必须按本节改，**ARCH 与 PRD 不得出现两个版本**。

**结论**（与 PRD §10.1 同口径，不要改写）：

> 撤回 = **消息不再引用该文件**。**字节本身仍在服务端保留至 TTL（默认 30 天）到期才清除。**
> 本版**不提供**「撤回即取不回」的能力。

**README 首段必须同时写「可用」和「不彻底」这半句**（少任何一半都是错话）：

> 本版媒体撤回**可用**（消息不再引用文件、对话流显示「已撤回」），但**不彻底**
> （字节保留至 TTL）。

为什么这半句不能省：只写「不彻底（字节保留至 TTL）」，读者会以为**本版不建议用撤回**
—— 那是另一件事（能力缺失 vs 边界诚实）。「未实现」与「不彻底」是两种状态：
前者是**产品缺陷**（用户什么也拿不到），后者是**设计边界**（用户拿到了主要收益，
只是没拿到全部）。**不写「可用」，等于把已经做对的事说成没做。**

**原因**（不是"尚未实现"，是设计选择）：`image_blobs` 是**按内容去重共享**的——
去重键 = `SHA256 + 发送者 + 会话`（`httpapi/media.go` 的 `ProbeImageBlobBySHA256`），
同一发送者在同一会话里重复发相同内容会落**同一个 `blob_id`**；而且同一个 blob
还被三处引用：

| 引用方 | 列 | 索引 |
|---|---|---|
| 聊天图片 / 语音 | `messages.blob_id` | **无索引**（见 10.5 索引需求） |
| 朋友圈图 | `moment_images.blob_id` | `moment_images_blob_idx`（0010） |
| 公众号正文图 | `article_images.blob_id` | `article_images_blob_idx`（0033） |

所以**撤回时删字节会连带毁掉共用的其他消息、朋友圈、公众号图**，而且是静默坏
（那边变成 410，没人知道为什么）。**"删了就行"是这条链上最容易被重新提出的错误方案**，
10.5 第 3 条把为什么不行写清楚了。

**三层边界，README 必须都写到**：

| 层 | 本版实际做到了什么 | README 必须怎么写 |
|---|---|---|
| 消息层 | 消息不再引用该 blob（`blob_id = NULL` + `recalled_at`），**界面显示已撤回** | 「撤回后，消息不再指向那个文件」 |
| 文件层 | 字节仍在，**服务端仍可解密**，直到 TTL 到期清理；跨节点时**对端节点持有的副本也不受撤回影响**（见 §9.2 **X25**） | 「文件的字节会按 30 天保留期清除，撤回不提前清除」 |
| 客户端层 | **永远做不到**：对端已下载到浏览器的副本（`objectURL`）、截屏、转发、录屏 | 「已送达对方设备的内容无法从对方设备上收回」 |

> **🔴 严禁出现的三种写法**（每一种都被 PRD §10.1 点名过）：
> ① 「撤回 = 数据库里再也解不出原文」——**对图片和语音不成立**，服务端持 KEK 且字节还在；
> ② 「客户端加密 / 服务端解不开」——与 X1 同一类错，是**说了技术上不成立的事实**；
> ③ 「撤回暂未实现」——把**设计选择**说成**欠债**，半年后会有人以为可以顺手补。
>
> 正例：说清「**解除了引用**」而不是「**删掉了**」；说清「**TTL 到期才清**」而不是「**撤回即清**」。

### 10.5 【设计提案 · **本版未实现**】「撤回即取不回」的读路径判定

> **状态：提案，不在 v0.39.0 范围。** 写在这里是因为它已经过论证、且否决了一个
> 看起来更简单的方案——不写下来，下一版会有人重新提出「删源节点就行」。

**方案：不删字节，改判定。** `GET /images/{blob_id}` 时反查引用表：
**若该 blob 只被「已撤回」的消息引用、且没有任何 `moment_images` / `article_images` 引用 → 返回 410。**
字节一个都不动。

> **与 PRD §10.1 的措辞对应**：PRD 说「需要引入**引用计数**（最后一个引用消失才删）」。
> 本节就是**引用计数的落地形态**——只不过「计数」不是维护一个数字列，而是**读的时候反查一次**。
> 两者语义相同（「还有有效引用就不能取」），但反查不需要写路径维护计数、不会出现「计数漂了」。
> 若将来读路径成本过高，再退回「计数字段 + 写路径维护」，届时它才需要一套补偿逻辑。

**为什么这个方案在联邦下成立**：`messages` 表是全量复制的，**撤回事件本身也走
`OutboxKindRecall` 全广播**（P2 那条待修）。也就是说"这条消息已撤回"这个**事实**
在每个节点都有，各节点自行算出的判定**天然一致**，不需要跨节点删除协调。

**三个前置条件，缺一个都不能上线**：

1. **索引**：需要 `messages(blob_id)` 索引（**现在没有**，只有 `image_blobs` 上的三条）。
   反查命中率不高，但没有索引就是全表扫。
2. **热路径成本**：`GET /images/{blob_id}` 是**热读路径**（每条图片/语音气泡都要走）。
   多一次反查要么加索引、要么把「是否已撤回」缓存进 `image_blobs`（会有失效问题）。
   **上线前必须实测 P95，不能凭直觉说"就一次查询"。**
3. **依赖「撤回真的联邦出去」**：如果撤回事件没送达对端，对端算出的判定与源节点不一致，
   就会出现「这台机器上取不到、那台机器上还能取」——**比现在更糟**（现在至少行为一致：
   到处都能取）。**P2 修完是本方案的前提，不是并列项。**

**为什么不用「删源节点 blob 行」**（**这条必须留着，防回退**）：

- 事实 A：**对端节点会把字节缓存到本地盘**。`httpapi/federation_blob.go::fetchBlobIntoLocal`
  在回源成功后 `Objects.Put()` 写本地文件、`MarkBlobFetched()` 把 `storage_path` 填上，
  并把 `origin_node` 置空。**这是稳态，不是初始态。**
  「没下载过的 blob 只有元数据行（`storage_path=''`）」只是**懒加载之前**的样子。
- 事实 B：所以**只要对端有人打开过一次那张图或那条语音，对端就永久持有字节副本**，
  它从**自己的盘**上取，**根本不回源**，源节点删不删它一点都不知道。
- 结论：**「删源即删」只在单节点部署成立。** 我们跑两节点联邦（n0 + n1 同版本，既定路线），
  一旦对端看过，撤回就只在一个节点生效——**用户看到「撤回了」，对端还能点开**。
  这比"没做"更糟：**做了但承诺没兑现，而我们因为做了而以为已经解决。**
- 同理**不要加 `purge_reason` 列**（区分 TTL 清理与主动删除）：本版不删字节，
  加了就是一列空数据，还会诱导后来者以为已经有主动删除路径。

**下一版的落地顺序**（若排期）：P2 撤回联邦化 → `messages(blob_id)` 索引 → 读路径反查 +
410 → 实测 P95 → 才考虑改 README 措辞。**顺序不可调换，第 1 步不做完，后面全是假的。**


## 11. 附：类图与时序图文件

- `docs/ARCH-AV-class.mermaid` —— 新增类型与关系
- `docs/ARCH-AV-sequence.mermaid` —— 媒体时序 / 同节点 / 跨节点 / 45s 超时 / 语音发送 五条链路

（文件名故意避开既有的 `class-diagram.mermaid` / `sequence-diagram.mermaid`，
那是 v0.8.0 IM 基座的产物，不能被本需求覆盖。）

### 11.1 类图与代码的差（**只记录，不重画**；服务端 A–F 截至 `4b77220`，前端 G–J 截至 `99a9ae7`）

> **⚠️ 这不是缺陷登记，是排期。** `ARCH-AV-class.mermaid` 是**设计期**画的，
> 代码演进后已经**不是零星偏差**：`Session` 一个字不差，`Registry` / `Service` / `*Deliverer`
> 三块的**方法集整体还是设计期的形状**。
> **什么时候修**：等本需求最终放行、跑过一次之后**单独一笔**修，
> 提交信息只写「图落后于代码」，**不许混任何语义修订** —— 混在一起就分不清
> 「图改错了」还是「语义改了」。
> **范围**：服务端 `Registry` / `Service` / `Session` / `CallStore` / `CallSessionRow` / 各 `*Deliverer`
> （`ws.Hub` 是被依赖方，按约定不展开）；**前端 18 个 `class` 块 + 2 个只在字段/签名里出现的名字**（见 G–J）。
> **「前端那 20 个类本轮没扫，因为是移动靶」这个理由已经到期**：`probe.ts` / `pipeline.ts` / `wechat.ts` /
> `media.ts` 连同其余 8 个文件全部入库（`git ls-files web/src/av/` 12 条，v0.39.0），现在是**静止靶**。
> 当时的判断没错 —— 错在只写了「等一等」，没写「等到什么算等到了」。判据就是这 12 个文件入库。
> **这是 §8 纪律 H 的一个现场**：我给出了观察（正在改），给出了定性（所以先别扫），
> 但没给「这个定性在什么条件下失效」—— 于是一条有时效的结论被写成了一条通则。
> **判据（双向）**：图上每个成员都能在代码里 `grep` 到，且每个 `grep` 到的公开方法都在图上。
> **做不到双向就先不画那个类** —— 空着比画错强，这与「两个同名类会被合并成成员取并集的假类」是同一个道理。

**A．图上有、代码里没有（读图的人会去找不存在的东西）**

| 图（行） | 图上的写法 | 代码实际 |
|---|---|---|
| L15 | `-byAccount map~int64,string~` | **不存在**。`fb975ce` 删掉账号级占用，改设备键 `busyDevices map[string]string`（`registry.go:39`） |
| L16 | `+Bind(s Session) error` | 无此方法。登记只有 `ReserveFor`（`registry.go:116`） |
| L17 | `+Unbind(callID string)` | 无此方法。解绑是私有的 `unbindLocked`（`registry.go:649`） |
| L19 | `+CASState(callID string, from string, to string) bool` | 无此方法。接听走 `Accept(callID, deviceKey)`（`registry.go:358`） |
| L20 | `+IsBusy(accountID int64) bool` | 无此方法。`Busy(accountID) (Session, bool)`（`registry.go:615`） |
| L21 | `+ActiveDevices(callID string) stringList` | **无此方法**（`grep -n "ActiveDevices" server/internal/avcall/` → **0 命中**）。设备清单挂在 `Session.CallerDevices / CalleeDevices` 上 |
| L53 | `+DeliverInbound(sig federationCallSignal) ack` | `Inbound(ctx, node int16, req federation.CallSignal) federation.CallSignalAck`（`service.go:952`）—— **名字都不一样** |
| L54 | `+Finalize(callID string, result string, reason string)` | **没有导出的 `Finalize`**。`finalize(ctx, snap Session, out Outcome, req SignalRequest)`（`service.go:841`）是私有的，且**只有状态迁移的赢家**能进 |
| L55 | `-startRingTimer(callID string, d timeDuration)` | 无此方法。定时器在 `Registry.Delivered` 里起（`registry.go:280` 的 `time.AfterFunc`），回调经 `SetTimeoutHandler`（`registry.go:77`）接到 `onRingTimeout`（`service.go:927`） |
| L60–61 | `+Ring(...)` / `+Relay(...) DeliverVerdict` | 接口是 `Push(accountID, f, exclude) []string` / `PushDevices(accountID, devices, f) []string` / `Online(accountID) []string`（`deliver.go:16`） |
| L73–75 | `FederatedDeliverer.Ring / Relay / -fanout` | `Peers(ctx) map[int16]string`（`deliver.go:130`）/ `Signal(ctx, apiBase, req) (ack, error)`（`deliver.go:149`）；**没有 `fanout`** |
| L78–83 | `DeliverVerdict{Node, Result, Devices, Busy}` | **整个类型不存在**。扇出裁决是私有的 `ringOutcome{node, devices, delivered, busy}`（`service.go:384`）—— 字段名也对不上（`Node/Result` vs `node/delivered`） |
| L85–91 | `TurnIssuer{-secret, -urls, -ttl, +Issued, +Enabled}` | **整个类型不存在**。是包级函数 `BuildIceServers(cfg, accountID, now) (bool, []IceServer)`（`turn.go:55`） |
| L93–96 | `IceServerSet{TTLSeconds, Servers}` | **不存在**。TTL 走 `view.AvConfigView.IceTTL`，服务器列表是 `[]avcall.IceServer`（`turn.go:21`） |
| L105–109 | `Sweeper{-store, -every, +Start, +Stop, -loop}` | `Sweeper{store, ttl, log, tick, now}`（`sweeper.go:20`）/ `Start(ctx)`（`sweeper.go:43`）/ `runOnce`（`sweeper.go:62`）。**没有 `Stop()`，没有 `loop`** |
| L128 | `+CreatedAt timeTime`（`CallSessionRow`） | **Go 结构体里没有这个字段**（`store/calls.go:20`）。列在库里，`row` 不读它 |

**B．代码有、图上没有（按类给，只列公开方法）**

- `Registry`（`registry.go`）：图上 6 个，实际公开 15 个。缺 `NewRegistry:57`、`SetTimeoutHandler:77`、`ReserveFor:116`、`Abort:211`、`Delivered:246`、`ByClientCallID:309`、`NextSeq:331`、`Accept:358`、`Finish:394`、`Retire:431`、`ReapedOrphans:555`、`UplinkSeen:591`、`Busy:615`、`Count:633`。
- `Service`（`service.go`）：图上 4 个，实际公开 5 个 —— 缺 `New:82`、`Registry:108`；`Signal:487` 图上有但签名错（见 C）。
- `Deliverer` 三件：缺 `PushDevices`（`deliver.go:68`）、`Online`（`deliver.go:82`）；`RemoteDeliverer{Peers, Signal}`（`deliver.go:103`）图上**完全没有**，而它才是跨节点那条路的类型。
- 缺的字段：`Registry` 的 `busyDevices / byClientCall / hub / ringTimeout / onTimeout / now / tombstone / reaped`；`Service` 的 `local / remote / log / now / rate`；`FederatedDeliverer` 的 `peers / self`。

**C．类型 / 可空性 / 签名不一致（四条：两条真漂移，两条是图头约定的省略 —— 但第 4 条底下压着一个真缺陷）**

⚠️ **先纠一条我自己的误判**：下表第 3、4 条**不是漂移**，是**图头声明的约定**造成的省略 ——
`ARCH-AV-class.mermaid` 第 4–5 行明写「方法签名刻意保持扁平：参数类型写在括号里，**返回值只写一个名字**，
不写 `(T, error)` 元组」。所以 `Get(...) (Session, bool)` 画成 `Session`、`InsertCallSession(...) (bool, error)`
画成 `error`，是**照约定省掉的**。把这两条算进「图落后于代码」是我读得不细。
**但那条约定有代价，代价要单独写出来**：一旦把返回值压成一个名字，**图上就看不出「这个调用点必须判返回值」** ——
而 `InsertCallSession` 的 `bool` 恰好是「有没有第二份幂等声明」那条缺陷的接口（见 §8 G）。
**约定可以留，代价要写进图里**，否则省略和漂移长得一模一样。

| 图（行） | 代码 | 差异性质 |
|---|---|---|
| L13 `-mu sync.RWMutex` | `mu sync.Mutex`（`registry.go:36`） | 锁的类型不同。**`RWMutex` 是设计意图，代码用了 `Mutex`** —— 这条要你在「改图」与「改代码」之间选，选之前先看 `Get` 拿的是写锁还是读锁（现在拿的是写锁，见下一条注） |
| L14 `-byCall map~string,Session~` | `map[string]*Session`（`registry.go:37`） | 值是**指针**。图上的写法暗示「取值即副本」，实际取值要 `clone()` —— 这个差别决定「能不能在锁外读」 |
| L18 `+Get(callID string) Session` | `Get(callID) (Session, bool)`（`registry.go:298`） | **约定的省略，不是漂移**（见上方 ⚠️）。但省略的后果是真的：`bool` 是「查不到」与「拿到零值会话」之间唯一的区别 |
| L144 `+InsertCallSession(...) error` | `InsertCallSession(...) (bool, error)`（`store/calls.go:52`） | **约定的省略，不是漂移**。**⚠️ 但这条底下有真缺陷**：`bool` 在两个调用点（`service.go` 的 `finalize` / relay 收端）**都被丢弃**，而 `store/calls.go` 的注释声称「调用方据此判断我是不是负责推终态帧的人」—— **代码里有两份互相矛盾的幂等声明，其中一份从未接线**。定性是「设计过但没接上」，不是写错。判定规则见 **§8 纪律 G**。 |

**注**：`Get` 与 `ByClientCallID` 都用 `r.mu.Lock()`（写锁）而不是 `RLock`，虽然它们只读 + `clone()`。所以
「把 `Mutex` 换成 `RWMutex`」本身不会快 —— 换之前得先让读路径走 `RLock`。这属优化、不属修图。

**D．三处「画的不是错，是没写清」**

1. L145 `ListCallSessionsByPeer(ctx, accountID, peerID, before, limit)` —— 实际是 `(ctx, me, peer int64, limit int, before time.Time) ([]store.CallSessionRow, bool, error)`（`store/calls.go:84`）。**参数顺序不同，返回值多一个 `bool`**（还有没有更早的）。
2. L413 `AvConfigView o-- IceServer` —— 实际持的是 `view.IceServerView`（`view/types.go:367`），不是 `avcall.IceServer`。两者字段一样、**package 不同**；画成一条线会让人以为服务端内部类型直接下发。
3. `CallStore` 在代码里**没有这个名字的类型** —— 落库方法挂在 `*store.Store` 上，而 `avcall` 侧另有一个私有接口 `callStore`（7 个方法，含 `AreFriends` / `GetPublicAccountByID`，`service.go:35`）。图上把两者画成了一个。

**E．唯一一个字不差的类**

`Session`（图 L26–43）：**16 个成员**逐个对得上（对照 `session.go:187-225`：`CallID / CallerID / CalleeID / MediaType / State / Seq / RingAt / ConnectedAt / CallerDevices / CalleeDevices / PeerNode / Driver / ClientCallID / uplink / timer / retiredAt`），连 `-retiredAt` 是私有的都对。**它也是最该对的** —— 本需求所有判定（X30 撤销闸、X35 孤儿回收、X39 零值兜底）都挂在这个结构上。

**F．真要修的时候按这个顺序（否则会画出一个新假类）**

1. 先删 A 表里**整个类型不存在**的那四个（`DeliverVerdict` / `TurnIssuer` / `IceServerSet` / `Service.startRingTimer`）—— 它们是设计期形状，在旧名字上改成员名没有意义。
2. 再补 B 表缺的公开方法，补的时候按双向判据逐条核（图上能 `grep` 到 / `grep` 到的都在图上）。
3. C 表**前三条**（锁类型 / 值语义 / 可空性）**先别动**：那是语义分歧，要么改代码要么单独定，**别混进「图落后于代码」那一笔** —— 混了就分不清是图画错了还是语义改了。C 表**第 4 条例外**：它已经有结论（两份矛盾的幂等声明，见 §8 G），跟着 §8 G 的修法走，不等重画。

**G．前端：图落后于代码（图该改，代码是对的）**

> **编号说明（防误引）**：本节的 `G` / `H` / `I` / `J` 是**清单编号**（接着 A–F 排），与 §8 的**纪律 G / 纪律 H** 不是同一个命名空间，
> 与 §9 的 `X1–X40` 也不是。引用时写「§11.1 G3」「§11.1 H5」「§11.1 J」，不要只写「G」「J」。
> （这正是 §8 引用纪律里那条「一个字母/编号只能有一个所指」的现场 —— 我这一节差点自己撞上。）
> **四节的处置各不相同，别顺着读**：G = 改描述；H = 补或删（看具体条）；I = 不动；**J = 先定裁决者再改代码**。

> **先读六条前置事实，它们决定下面怎么读。**（③⑤ 讲「这份清单怎么过期」，⑥ 与它后面那条通则最重要）
> ① **范围清点**：前端段有 **18 个 `class` 块**（`AvCapability` / `AvCapabilitySet` / `Facts` / `FactsStore` /
> `Probe` / `Pipeline` / `WechatBranch` / `MediaManager` / `MediaSession` / `Recorder` / `RecordedAudio` /
> `Player` / `PeerSession` / `CallMachine` / `CallState` / `CallProvider` / `CallOverlay` / `SignalApi`），
> 加两个只在字段/签名里出现的名字（`IceServerSet` —— `PeerSession.prepare` 的入参；`PeerBrief` ——
> `CallState.peer` 的类型）**凑成 20**。`CallEvent` 另在 `reduce` 签名里出现一次，没算进 20。
> ② **锚点用「类名.成员名」，不用行号**。A 表那套 `L15` / `L60–61` 的锚点是给一次性阅读用的；
> 这张图任何一次重排会让全部行号失效，而类名不会。这也是 §8 那条「不用行号做锚点」的本来意思。
> ③ **扫描基线（这条最容易被读漏）**：G / H 的对账是拿 **v0.39.0 的 12 个入库文件**做的；落笔前又核了一遍到 **`99a9ae7`**（此时 15 个文件全部入库）。
> 期间工作区动过两次：`0387548`（`realtime.tsx` 加通用帧广播 `subscribeFrames`）、`9218880`（`CallProvider` + `frameToAction` + `MainLayout` 挂载入库）。
> **所以凡是「某处 0 命中」的话，请连同它后面那句「截至哪个提交」一起读** —— 这条清单已经有四处在我写下之后被代码改掉（`CallProvider` 从「不存在」变成「已入库」、
> `MainLayout` 从 0 变成 1、`subscribeFrames` 换了名字、`signal.ts` 拆出 `callFrames.ts`）。
> 移动靶的教训不是「等它不动」（它不会不动），是「**结论必须带基线**」。
> ④ 🔴 **孤岛这条要收窄说**（原来是「12 个文件 0 外部引用」，现在不准确了）：
> 15 个文件里**只有 1 处外部引用** —— `web/src/pages/MainLayout.tsx:32` → `'../av/CallProvider'`。
> 逐文件数引用方（`grep -rlE "from '(\.\.?/)*(av/)?<name>'" web/src` 去掉本源文件）：**0 引用的是 4 个** ——
> `VoiceMessage` / `VoiceRecorderBar` / `useAvCapability` / `webrtc`。
> 于是结论要分两半说：
> · **语音那条链依然是孤岛**，而且证据比之前更硬 —— 它的**唯一入口**（`useAvCapability`）与**两个 UI**
>   （`VoiceRecorderBar` / `VoiceMessage`）都是 0 引用，不只是「叶子没人 import」；
> · **通话那条链接上了半根**：`MainLayout → CallProvider → {callMachine, frameToAction → callFrames}`；
>   但 `CallProvider` **没有 import `webrtc` / `signal` / `media`**，而 `webrtc` 至今 0 引用 ⇒
>   **帧能进状态机，媒体与信令还没接**。
> 结论改写：「库层写完、接线一根没接」→ **「语音一根没接；通话接了『帧』这一根，媒体与信令还没接」**。
> ⑤ **本节所有「0 命中」都是 2026-11-12 09:13 前后数的**（同一个会话内连续几轮 grep）。
> **0 命中是「此刻不存在」的观察，不是「永远不存在」的性质** —— 库正在被人写，所以每一条都请当**带时刻的快照**读。
> 带 commit 号不够（那看起来像范围），带时刻才是诚实：**过期了就是读者的责任，因为我给了你判断它过期的依据。**
> ⑥ **本节最重要的不是那三十多条差，是下面这条通则** —— 它是唯一能**预防**下一批时差的东西，其余都只能记录已经发生的。

**通则：可测性 = 有没有名字（G3 / G4 / `callFrames` / `frameToAction` 是同一件事的四次出现）**

分开看，它们像四个风格问题；合起来看，是**一条原则的四次应用**：

| # | 现象 | 名字有没有 | 后果 |
|---|---|---|---|
| G3 | `FactsStore.isStale` 的判据 `cur.observedAt > observedAt` 在 `patch` 与 `patchAll` 里**各写了一遍** | **没有名字**（图上有，代码没有） | 「旧结论不许盖新结论」这条保证**只能靠读两处代码确认**；漏改一处不会报错 |
| G4 | ④ 跨维度校验内联在 `runPipeline` 里，`validateDegrade` **不存在** | **没有名字** | 四步里唯一一步不能单独断言；§9.3.2 的四个组合用例只能端到端测 |
| §4.1 | `callFrameTypeOf` 原本埋在 `signal.ts`（连带 `import { api }`） | **原本没有名字**，拆到 `callFrames.ts` 后有了 | 现在能脱离环境跑；拆之前连纯逻辑自测都要拉进 REST 客户端 |
| §4.1 | 「帧 → `CallAction`」的映射原本写在 `CallProvider` 内部 | **原本没有名字**，拆成 `frameToAction.ts` 后有了 | 现在能单测「每一帧翻成什么动作」；而这张表的错法是「看起来对」 |

**为什么「有名字」等于「能单独断言」**：一个没有名字的片段，唯一的验证方式就是**把整条链路跑起来看结果**；
而整条链路的输入输出离它很远，所以**错法会被掩盖**（④ 出错表现为「降级按钮文案不对」，`isStale` 出错表现为「偶尔不更新」）。
有名字之后，输入输出就在函数边界上，**错法变成可以指名道姓的一条断言**。

**推论（比结论有用）**：**抽不抽函数，判据不是「长不长」，是「它有没有独立的失败方式」。**

- ④ 会**独立地**错（降级目标算错）→ 该有名字
- `isStale` 会**独立地**错（旧结论盖掉新结论）→ 该有名字
- `frameToAction` 会**独立地**错（帧名拼错）→ 该有名字
- `acquireMic` 里那五行 `try/catch` 不会独立地错 → **不必**抽

**这一条是本节唯一有预防价值的东西** —— 其余三十多条都只能事后记录，而它能在写的那一刻拦住。
`§4.1` 那条「`CallProvider` 不许长成 `runPipeline`」就是它的应用：**每往胖组件里加一件事，先问它能不能被单独断言。**


**G1 `Probe`** —— 图上 6 个成员，代码是 7 个导出函数（`probe.ts` 里**没有 `Probe` 这个对象**，图上的 `<<module>>` 刻板印象本身是对的）。

| 图 | 代码（`web/src/av/probe.ts`） | 差的性质 |
|---|---|---|
| `probeA(cfg AvConfigView)` | `probeA(now: number = Date.now()): Facts` | **不吃 `cfg`**。事实层不读服务端开关 —— 开关是 `runPipeline` 的入参（§2.8.2「开关不是原因码的一部分」）。图上是设计期把 config 提前注进了事实层，方向反了 |
| `-iosVersion(ua)` | **不在 probe.ts** —— `wechat.ts:75` 的**导出**函数 `iosVersion(ua?, maxTouchPoints?)` | 归属变了，且图上写成私有、代码是导出 |
| `-pickRecorderMime()` | **不存在**。`probeCodec(): boolean` 只回答「有没有一个能用的容器」；**挑 mime 的是 `media.ts::pickAudioMime(isSupported)`** | 图上把「能不能录」与「用哪个容器」合成一个方法，代码分成两处（后者为可单测而注入 `isSupported`） |
| `-deviceCounts(devices)` | `probeDevices(): Promise<DeviceCounts>` | 名字不同，且**不吃入参** —— 代码自己 `enumerateDevices()`，返回 `null` 表示「未知」而不是 `0` |
| —（图上没有） | 另有导出函数 `probeNegotiation()` / `micAlreadyGranted()`，以及类型 `SecureContextKind` / `DimFacts` / `Facts` / `DeviceCounts` / `ProbeBResult` / `FactsListener` | 缺 2 个函数 + 6 个类型（图上的 `AvCapability` 之外的**全部**数据形状都在这里） |

**核查动作**：`grep -nE "^export" web/src/av/probe.ts` → **16 条**（7 函数 + 1 类 `FactsStore` + 6 类型 + 2 条转出 `AV_DIMS`/`AvDim`）；
`grep -rn "pickRecorderMime\|iosVersion" web/src/av/` → `pickRecorderMime` **0 命中**、`iosVersion` 3 处**全在 `wechat.ts`**。

**G2 `Facts`** —— 这条差的是**一代**，不是几个字段名。

| 图 | 代码 | 差的性质 |
|---|---|---|
| 12 个扁平字段：`secureContext` / `hasGUM` / `hasRecorder` / `canCreateOffer` / `iosVersion` / `audioInputs` / `videoInputs` / `recorderMime` / `canary` / `camVerdict` / `micVerdict` / `observedAt` | `Facts = { voiceMsg: DimFacts; voiceCall: DimFacts; videoCall: DimFacts }`，`DimFacts` **16 字段**（`probe.ts:31`），每个维度**各一份 `observedAt`** | 形状完全不同：**三维度各一份**（PRD v1.2 之后的事）。图上 6 个字段名在代码里 **0 命中**（`hasGUM` / `canCreateOffer` / `recorderMime` / `canary` / `camVerdict` / `micVerdict`）；`secureContext` → `secure`，其余是**语义对应**不是改名 |
| 图上 `canary` / `camVerdict` / `micVerdict` | 0 命中 | 🔴 这三个是**结论**，不是事实。代码把「canary 的观测」留成事实（`canaryFakeSuccess: boolean`）、把「能不能用」留给 `kind`。图把结论塞进事实层，与 §2.8.8「事实层只出事实」**方向相反** ⇒ 这条不是「代码缺三个字段」，是**图该删三个字段** |
| —（图上没有） | `micDenied` / `camDenied` / `noMicDevice` / `noCamDevice` / `deviceBusy` / `canaryFakeSuccess` / `negotiationFailed` / `codecSupported` / `osTooOld` / `hasMediaApi` / `hasCallApi` / `hasRecorderApi` —— **14 个原因码里 13 个的事实前置逐条对得上**（`wechat_blocked` 是例外，见下方注） | 图上 12 个字段**覆盖不了 14 个原因码**，这是「图落后」在这里的定量说法 |

> ⚠️ **这张表最后一行不是「时差」，是「缺陷」—— 它不在这张表里排队。**
> `wechat_blocked` 的事实来源是 UA，而 UA 既不在图上的 `Facts`、也不在代码的 `DimFacts` 里：
> ③ 步自己读 `navigator.userAgent`。**这一条单开 §11.1 J**，因为它和第 31 条时差不是一回事 ——
> 排在同一张表里的并列本身就在暗示「同等确定」，而它比其余每一条都更需要单独处置。
> 只留一句指路：**「是不是微信」这件事，事实层拒收、决策层自取、而自取只在一行注释里备案。**

**核查动作**：`grep -n "interface Facts\|interface DimFacts" web/src/av/probe.ts` → 两处；
`grep -c "?" web/src/av/probe.ts` 不可用作判据，改数 `probe.ts:31-64` 的字段行数 = **16**；
`for s in hasGUM canCreateOffer recorderMime camVerdict micVerdict; do grep -rn "$s" web/src; done` → **全 0**。

**G3 `FactsStore`** —— 图上 5 个成员里 2 个对、1 个形状变、**1 个代码里没有而且图上的写法更好**。

| 图 | 代码 | 差的性质 |
|---|---|---|
| `-byDim FactsMap` | `-facts: Facts`（整份，三维度都在里面）+ `-listeners: Set<FactsListener>` | 图暗示「按维度分槽存」，代码是「一份对象 + 整体替换」。实质差别：`patchAll` 能**一次原子地改三个维度**（env 类事实需要），分槽存做不到 |
| `+get()` / `+subscribe(fn) unsubscribe` | ✓ 同名同义 | **对上** |
| `+patch(dim, next Facts) bool` | `patch(dim: AvDim, patch: Partial<DimFacts>, observedAt = Date.now()): boolean` | 第二参是 **`Partial<DimFacts>`**（图上写整份 `Facts`）；多一个 `observedAt` 入参 —— 这是「缓存里的旧结论要带**原**时间戳写回」那条需求的接口，`probeA` 之外唯一带时间参的入口 |
| `-isStale(dim, at) bool` | **不存在**（0 命中）。判据 `cur.observedAt > observedAt` 在 `patch` 与 `patchAll` 里**各写了一遍**（`probe.ts:332` / `probe.ts:347`） | 🔴 **图上的形状比代码好。** 一个私有判据、一个读者，正是 §8 纪律 C 要的样子；代码现在是两处内联。**修图时不要把它改成两处 —— 要改的是代码**，把 `isStale(cur, at)` 抽回来。这一条与 G4 是同一件事（**可测性 = 有没有名字**），见本节通则 |
| —（图上没有） | `replace(next)`（只给 `probeA` 起点用）/ `patchAll(patch, observedAt)` / `-emit()` / `FactsListener` 类型 | 缺 3 个成员 |

**核查动作**：`grep -rn "isStale\|byDim" web/src` → **0 / 0**；
`grep -rnE "\.patchAll\(|\.patch\(" web/src --include=*.ts --include=*.tsx | grep -v av/probe.ts` → **6 个调用点，全在 `useAvCapability.ts`**（`patch('videoCall')` 1 处 + `patchAll` 5 处）。

**G4 `Pipeline`** —— 图上 5 个成员，代码 15 条 `export`。其中**一条不只是改名**。

| 图 | 代码 | 差的性质 |
|---|---|---|
| `run(facts, cfg)` | `runPipeline(facts, config, ui?)` | 名不同；多第三参 `ui?: PipelineUi`（`canaryState` 与 `rerunCanary` 从 hook 注进来 —— 图把它们画成 `AvCapabilitySet` 的自有成员，实际是**外部注入**） |
| `-codeOf(dim, facts)` | `codeForDim(dim, f: DimFacts)`（**导出**） | 名不同；入参是**单个维度的 `DimFacts`**，不是整份 `Facts` |
| `-applyWechat(codes reasonList)` | `applyWechat(dim, code): {code, text}`（私有） | 图是**批量**（吃一张码表），代码是**单维度**；且代码一次返回「判定后的码 + 文案」，图上分成 `applyWechat` + `applyTextOverlay` 两步 |
| `-applyTextOverlay(cap)` | **不存在**（0 命中）。文案叠加并进 `applyWechat` 的第二个返回位，再由 `withText()` 贴回 | ③ 的**两个动作**（判定叠加 / 文案叠加）在图上是两个函数、在代码里是**一个函数的两个返回位**。§2.8.5 要的是「两个动作不能合并成一件」，代码满足了语义但**图上更能表达「两件事」** ⇒ 这里**图更好**，修图时别合并 |
| `-validateDegrade(caps)` | **不存在**（0 命中）。④ 内联在 `runPipeline` 里（`pipeline.ts:351` 起那一整块 `if (cap.videoCall.kind === 'degrade')`） | 🔴 后果不是形状：**四步里唯一一步不能被单独断言**。①（`probeA`）/②（`codeForDim`）/③（`applyWechat`）都是可单测的函数或纯数据，④ 只能靠整条 `runPipeline` 的输出来验。而 §9.3.2 的四个组合用例里 ①②③ 三条正是 ④ 的判据 —— 现在它们只能端到端测。**这一条是本节通则的样板**（可测性 = 有没有名字）；反面的样板是 `callFrames.ts` / `frameToAction.ts`（原本也没名字，拆出来就有了，见 §4.1） |
| —（图上没有） | 15 条导出 = **4 函数**（`codeForDim` / `kindFor` / `runPipeline` / `sameCapabilitySet`）+ **3 常量**（`AV_CONFIG_DEFAULT` / `CODE_TEXT` / `CODE_HINT`）+ **8 类型**（`AvKind` / `AvReason` / `AvCategory` / `AvCapability` / `AvCapabilitySet` / `AvConfig` / `PipelineUi` / `MediaFailureIsAvReason`）；另有 5 个私有函数（`isHiddenCode` / `capFor` / `switchesOff` / `applySwitches` / `withText`） | `kindFor` 是「码 → kind」的唯一映射表（照抄 §2.8.2 的地方）；`switchesOff` 有**两个语义不同的读者**（开关叠加 + ④ 判据），是「一份判断两处用」的正例 |

**核查动作**：`grep -cE "^export (function\|const\|type\|interface)" web/src/av/pipeline.ts` → **15**；
`grep -rn "validateDegrade\|applyTextOverlay" web/src` → **0 / 0**；
`applySwitches` 的关键是它**在 ④ 之后**才跑（`runPipeline` 里循环在 ④ 之后）—— 这正是 `7a0a325` 那笔修的「降级目标要看开关后」。

**G5 `WechatBranch`** —— 图上 3 个成员，`AV_WECHAT_BRANCH` 的值对（三维度全 `'B'`）。

| 图 | 代码 | 差的性质 |
|---|---|---|
| `+AV_WECHAT_BRANCH WechatBranchMap` | `AV_WECHAT_BRANCH`，类型是**内联对象字面量** `{voiceMsg: WechatBranch; ...}`；`WechatBranchMap` 这个类型名 **0 命中** | 值对上，类型名没落 |
| `+isWeChat(ua)` | `isWeChat(ua = defaultUserAgent()): boolean` | **对上** |
| `+branchFor(dim)` | **不存在**（0 命中）。读分支就是 `AV_WECHAT_BRANCH[dim]`（`pipeline.ts:296` 直接下标） | 少一层包装。补不补是风格，不是缺陷 —— 但图上把它画成方法，会让人以为读分支有校验 |
| —（图上没有） | `AV_DIMS` / `AvDim` / `iosVersion` / `IOS_MIN` / `isIOSBelowMin` / `WECHAT_HINT`（14 键） | 6 个。其中 `WECHAT_HINT` 是「文案叠加」的**唯一数据源**，图上完全没有它的位置 |

**核查动作**：`grep -c "branchFor" web/src/av/*.ts` → 0；`grep -n "WECHAT_HINT\|AV_DIMS" web/src/av/wechat.ts` → 各 1 处定义。

**G6 `MediaManager`** —— **代码里它是无状态的**，这一点比任何成员名都重要。

| 图 | 代码（`media.ts`） | 差的性质 |
|---|---|---|
| `+acquireMic() PromiseMediaSession` | `acquireMic(session: MediaSession): Promise<MediaStream>` | 签名反了：**session 由调用方持有并传入**，函数只回 stream |
| `+acquireCamera()` | `acquireCamera(session)` 同上 | 同上 |
| `+canaryMic() PromiseCanaryResult` | `canaryMic(): Promise<CanaryResult>` | **对上**（`CanaryResult` 就是图上的 `PromiseCanaryResult`） |
| `+releaseMedia(s, why)` | `releaseMedia(session: MediaSession \| null, why: string): void` | **对上**，且代码多一层 `null` 容错（幂等 + 部分释放两条硬要求都在这一个函数里） |
| `+current() MediaSession` | **不存在**（0 命中） | 图假设媒体层持有「当前会话」；代码里 session 在**调用方**（`VoiceRecorder.session`，将来的 `CallProvider`）。`media.ts` 里**没有任何模块级可变状态** —— 只有 3 个常量和 10 个函数（6 导出 / 4 私有） |
| `+previewStart() MediaStreamPtr` | **不存在**（0 命中） | 见 **H4**（不是遗漏，是决定变了） |
| `-pollLive(t, ms)` | 私有 `waitReadyStateLive(stream, timeoutMs)` | 入参 track → stream，名字不同，语义一致 |
| —（图上没有） | `newMediaSession()` / `MediaError` / `MediaFailure` / `mapGumError` / `stopStream` / `pickAudioMime` / `mediaDevices()` / `CANARY_WINDOW_MS`=500 | 8 个。`mapGumError` 是「浏览器异常 → 原因码」的唯一翻译点（逐个 `name` 判而不是只判 `NotAllowedError`）|

**核查动作**：`grep -n "^let \|^var " web/src/av/media.ts` → **0**（无模块级可变状态）；
`grep -rn "current()\|previewStart" web/src/av/media.ts` → 0 / 0。

**G7 `MediaSession`** —— 图上 4 个字段，对上 1 个。

| 图 | 代码 | 差的性质 |
|---|---|---|
| `+audio MediaStreamTrackPtr` / `+video MediaStreamTrackPtr` | `mic: MediaStream \| null` / `cam: MediaStream \| null` | 名字（audio→mic、video→cam）**和类型**（track→stream）都不同 |
| `+acquiredAt number` | **不存在**（0 命中） | 图想用它支持「预览起点 = 流到手那一刻」（§2.10）。代码把这个时刻记在需要它的地方（`VoiceRecorder.startedAt` / `CallSnapshot.connectedAt`），没有集中在会话上 |
| `+released bool` | ✓ 同名，且是 `releaseMedia()` 幂等的**唯一依据** | **对上** |

**核查动作**：`grep -rn "acquiredAt" web/src` → **0**；`grep -n "interface MediaSession" -A6 web/src/av/media.ts` → 3 个字段。

**G8 `Recorder` / `RecordedAudio` / `Player`** —— 三个类名全都换过。

| 图 | 代码 | 差的性质 |
|---|---|---|
| `Recorder` | `class VoiceRecorder`（`recorder.ts:62`） | 类名加了领域前缀 |
| `+start` / `+stop` / `+cancel` | ✓ 三个都在（`stop(): Promise<VoiceClip \| null>`，`cancel(): void`） | **对上** |
| `+onTick(cb)` | **属性** `onProgress: ((elapsedMs, warn) => void) \| null` | 方法 → 属性；回调多一个 `warn`（进入 58s 提示区）|
| `-pickMime()` | **不存在**（0 命中）。`start()` 里用 `media.ts::pickAudioMime(recorderSupported)` | 挑容器不归录音器管，归媒体层（为了能在 Node 里单测优先级顺序）|
| —（图上没有） | `elapsedMs()` / `onDiscarded(why: 'background' \| 'error')` / `VoiceRecorderError` / `VoiceRecordError` / `VOICE_MAX_MS`=60s / `VOICE_WARN_MS`=58s / `uploadVoice()` | 7 个。`onDiscarded` 对应「切后台丢弃不能静默」，`uploadVoice` 对应 `POST /voices` |
| `RecordedAudio{blob, durationMS, mime}` | `VoiceClip{blob, mime, durationMs}`（`recorder.ts:37`） | **字段一个不差**，只有类型名不同 —— 与 E 节的 `Session` 同类：形状对、名字不是那个名字 |
| `Player` `<<singleton player.ts>>` | `class VoicePlayer`（**未导出**）+ `export const voicePlayer = new VoicePlayer()`（`player.ts:196`） | 「单例」这个刻板印象对，类名不对 |
| `+play(blobId, durationMS)` | `play(blobId: string, fallbackDurationMs = 0)` | 第二参语义变了：**不是权威时长**，是拿不到 metadata 时的兜底（`durationOf()` 优先读 `<audio>.duration`） |
| `+pause()` / `+stop()` | ✓ | **对上** |
| `+current() string` | **不存在**（0 命中）。读当前播放对象用 `get(): PlayerState` | 返回从「一个 id」变成「一份状态」 |
| —（图上没有） | `PlayerState{blobId, playing, positionMs, durationMs, error, expired}` / `subscribe(fn)` / `MAX_CACHED`=24 / `-loadUrl` / `-remember` / `-startRaf` / `-stopRaf` / `-durationOf` / `-element` | `error` 与 `expired` 是图上**完全没有的两个概念**（410 过期必须与网络失败分开，X7 那条的落点就在这两个字段上） |

**核查动作**：`grep -rn "onTick\|pickMime\|RecordedAudio\|\"current()\"" web/src/av` → 全 0；
`grep -n "class VoiceRecorder\|interface VoiceClip\|class VoicePlayer\|export const voicePlayer" web/src/av/{recorder,player}.ts` → 4 条命中。

**G9 `PeerSession`** —— 前端差得最多的一处：**图上 13 个成员，只有 3 个同名同义（`createOffer` / `addRemoteCandidates` / `close`），另有 2 个参数语义相反**。

| 图 | 代码（`webrtc.ts:157`） | 差的性质 |
|---|---|---|
| `+prepare(mediaType, ice IceServerSet)` | **无此方法**。PC 在构造函数里建：`new PeerSession(iceServers: IceServerView[], handlers: PeerHandlers, iceOpts?)`；本地流走 `addLocalStream(stream)` | 从「两段式 prepare」变成「构造即建、挂流另一步」。`mediaType` 不入参 —— 挂哪路轨由流自己决定 |
| `+createOffer()` | `createOffer(): Promise<string>`（挂断后返回**空串**不抛） | **对上** |
| `+applyAnswer(sdp)` | `acceptAnswer(sdp): Promise<void>` | 改名 |
| `+applyRemoteOffer(sdp)` | `acceptOffer(sdp): Promise<string>`（吃 offer、产 answer） | 改名 |
| `+addRemoteCandidates(cs)` | `addRemoteCandidates(cands: CallICECandidate[] \| null)` | **对上**（且**逐条 try/catch**，不用 `Promise.all`） |
| `+setMuted(m)` | `setMicEnabled(enabled)` | 🔴 **参数语义相反**：图是「是否静音」，代码是「是否启用」。照图调 `setMuted(false)` 会把人静音 |
| `+setCamOff(b)` | `setCamEnabled(enabled)` | 同上，方向也相反 |
| `+detectRelayUsed() PromiseBool` | `stats(): Promise<RelayFacts>` → `{used, bytesIn, bytesOut}` | 一个问题换成一次取三件（Q8 成本可见性要的是字节数，不只一个布尔） |
| `+activeMS()` | **不存在**（0 命中），且 `active_ms` 这个字段在前端**整个 0 命中** —— 不是「换了个实现」，是**还没写**。状态机里唯一记下的时刻是 `CallSnapshot.connectedAt`（`callMachine.ts:69`），但它目前**只有声明与初值、没有读者** | 图上把它画成 PeerSession 上的一个取值方法；代码侧连「谁算这个时长」都还没定。这条属 **T05 未完成**，不是图形状问题 |
| `+flushIce()` | 不在 `PeerSession` 上 —— 是**另一个类** `IceBatcher.flush()`（`webrtc.ts:45`），构造时注入 `handlers.onIceBatch` | 图上把批量逻辑画成了 PeerSession 的一个方法，实际是独立类 |
| `+onIceCandidate(cb)` / `+onIceState(cb)` | 无这两个注册方法。构造入参 `PeerHandlers`：`onIceBatch` / `onConnected` / `onIceFailed` / `onRemoteStream`（**四个，且第一个是批量**） | 回调注册 → 构造注入；ICE 状态回调拆成「连上」/「失败」两个，`disconnected` **故意不上报**（切网会自愈） |
| `PeerSession ..> IceServerSet : 消费` | 消费的是 `IceServerView[]`（`signal.ts:16`）。`IceServerSet` 在前端 **0 命中** | 与 A 表「`IceServerSet` 不存在」同一件事，前端侧同样不存在 |
| —（图上没有） | `hasRemoteVideo()` / `remoteStreamOrNull()` / `close()`（图上有 `close` ✓）/ `IceBatcher`（整个类）/ `RelayFacts` / `PeerHandlers` / `toCandidate()` / `iceTransportPolicy:'all'` | 图上没有 `IceBatcher` 与 `RelayFacts` 两个类型；`hasRemoteVideo` 是「渲染以轨道为准，不用 `media_type` 预判」那条的落点 |

**核查动作**：`grep -nE "^  (async )?[a-zA-Z]+\(" web/src/av/webrtc.ts` → `PeerSession` 共 **14 个成员**（构造 + 12 个公开方法 + 1 个私有 `setKindEnabled`）；
`grep -rn "setMuted\|setCamOff\|detectRelayUsed\|activeMS\|flushIce" web/src` → **全 0**；
`grep -n "class IceBatcher" web/src/av/webrtc.ts` → 1（图外的新类）。

**G10 `CallMachine` / `CallState`** —— 前端第二多处差；`CallState` 连名字都换了。

| 图 | 代码（`callMachine.ts`） | 差的性质 |
|---|---|---|
| `<<reducer callMachine.ts>>` `CallMachine` | **没有这个对象**，是纯模块 | 刻板印象对（reducer），但类块让人以为可以 `new` |
| `+initial CallState` | `export const IDLE: CallSnapshot` | 改名 |
| `+reduce(s CallState, ev CallEvent)` | `reduce(state: CallSnapshot, action: CallAction): CallSnapshot` | `CallEvent` → **`CallAction`**（22 个成员，分「本地动作 / 定时器 / 下行帧」三组） |
| `+isTerminal(state)` | `isTerminal(phase: ClientPhase): boolean` | 入参从整份快照收窄成单个 `phase`。**这不是能力退化** —— 终态判定本来就只看 phase（`result` 只决定**哪一个**终态），代码把它显式化成签名了。我原本想写「拿不到 `result` 判不了 `failed` 与 `ended`」，核了一下是错的：两者**都是终态**，这里不需要区分 |
| `+canAccept(s)` / `+canHangup(s)` | **均不存在**（0 命中） | 「能不能接 / 能不能挂」现在没有任何一个函数回答 —— 按 §4.1 / T05 它们该由 `CallOverlay` 承载，而那个文件还没写。所以不是被删，是**暂时无家**。**标确定性**：前半句是事实（0 命中），「该由 CallOverlay 承载」是我按 T05 清单推的 |
| `CallState`（14 字段） | **`CallSnapshot`**（18 字段，`callMachine.ts:48`） | 名字不同 + 字段集不同，见下 |

`CallSnapshot` 与 `CallState` 的字段差（逐条核过）：

- **图上有、代码没有**：`peer: PeerBrief`（代码拆成 `peerId` + `peerName` 两个扁平字段）、`relayUsed`（0 命中 —— 中继事实留在 `RelayFacts` 里，随上行 `hangup` 发走，**不进状态机**）、`prepareDeadlineAt`（0 命中 —— 30s 由 `timersFor('preparing')` 给常量，deadline 不落状态）
- **代码有、图上没有**：`role` / `endedAt` / `ringAck` / `connectedAt` / `note`（`note` 是「已取消」「未获得麦克风权限，已取消」这类本地补充文案，`toTerminal` 特意不清空它）
- **只是大小写**：`callID`→`callId`、`durationMS`→`durationMs`、`lastSeq`→**`lastDownSeq`**（后者不是大小写，是把「上行/下行两个计数器」那条硬约束写进了名字）
- **代码另有 4 个导出**：`timersFor` / `shouldApplyDownSeq` / `terminalText` / `TERMINAL_DWELL_MS`（3s 驻留）

**核查动作**：`grep -rn "canAccept\|canHangup\|PeerBrief\|prepareDeadlineAt\|relayUsed" web/src` → **全 0**；
`grep -n "interface CallSnapshot" -A26 web/src/av/callMachine.ts` → 数出 18 个字段。

**G11 `SignalApi`** —— 5 个成员里 1 个对，**1 个整体搬了家**。

| 图 | 代码（`signal.ts`） | 差的性质 |
|---|---|---|
| `+getAvConfig(force)` | `getAvConfig(force = false)` ✓ | **对上**（且内有 TTL 缓存 `min(ttl, 1800s)`） |
| `+invite(peerID, mediaType, clientCallID)` | `inviteCall(peerId, mediaType, clientCallId = newId())` | 改名；`clientCallId` 有默认值 |
| `+sendSignal(callID, in UplinkSignal)` | `sendSignal(callId, body: SignalRequest)` | 🔴 `UplinkSignal` 在**前端 0 命中** —— 那是服务端的名字。前端叫 `SignalRequest` |
| `+listSessions(peerID, before)` | `listCallSessions(peerId, limit = 50, before?)` | 改名；图**缺 `limit`** 参数 |
| `+uploadVoice(blob, meta)` | **不在这里** —— `recorder.ts:219` 的 `uploadVoice(clip, target, onProgress?)`，走 `../api` 的 `uploadXHR` | 🔴 **归属变了**：语音上传归录音模块，不归信令模块。连带两条关系线错：`SignalApi ..> UplinkSignal : 序列化`（前端无此类型）、`Recorder ..> SignalApi : 上传`（`recorder.ts` **不 import `signal.ts`**） |
| —（图上没有） | `nextUpSeq` / `resetUpSeq` / `resetAvConfigCache` / `callFrameTypeOf` + **14 个 `interface` + 2 个 `type`** | 4 个函数 + 16 个类型。`nextUpSeq` / `resetUpSeq` 是「上行 seq 自己一套计数器」那条硬约束的落点，图上完全没有位置。⚠️ **`callFrameTypeOf` 与 `CallFrameType` 在我核完之后已经搬去 `callFrames.ts`（未入库）** —— 见本节末尾的时效声明 |

> ⚠️ **G11 的时效声明（这一条比结论本身重要）**：`signal.ts` 在我核它的**同一分钟**被改（`git status` → ` M web/src/av/signal.ts`）。
> 因此上面的**条数会漂**：核的当刻是 `fn=7 / interface=14 / type=2`，且 `callFrameTypeOf` 已不在 `signal.ts` 里。
> **但三条结论不受影响**，因为它们不依赖条数：
> ① `uploadVoice` 不在 `signal.ts`（`recorder.ts` 的 `import` 里没有它，也没有 `./signal`）；
> ② `UplinkSignal` 在前端 0 命中（前端叫 `SignalRequest`）；
> ③ `invite` / `listSessions` 在代码里叫 `inviteCall` / `listCallSessions`，且 `listCallSessions` 多一个 `limit`。
> —— 这就是「观察与定性分开」的用处：**条数是观察，会过期；归属是定性，能活过这一次改动**。

**核查动作**：`grep -nE "^import|from '" web/src/av/recorder.ts` → 只有 `../api` 与 `./media`，**没有 `./signal`**；
`grep -rn "UplinkSignal" web/src` → **0**；`grep -n "export async function uploadVoice" web/src/av/recorder.ts` → 1 处；
`grep -nE "^export (async )?function" web/src/av/signal.ts` → **7 条**（`getAvConfig` / `resetAvConfigCache` / `inviteCall` / `sendSignal` / `listCallSessions` / `nextUpSeq` / `resetUpSeq`），
`grep -cE "^export interface" web/src/av/signal.ts` → **14**、`grep -cE "^export type" …` → **2**。

**G12 图上前端段没有的类型（4 个，都在代码里）**

| 代码里的类型 | 为什么图上该有它 |
|---|---|
| `useAvCapability()` + `AvCapabilityHandle`（`useAvCapability.ts:135`） | §2.8.4 指定的**唯一入口**、§2.8.7 表里的「谁来判」、J11 写的「集中在 `useAvCapability()` 内部执行」—— 而图上没有任何类块放它。更糟的是**关系画错了**：`Probe ..> FactsStore : 三个触发点 patch` 与 `Pipeline --> FactsStore` 让人以为 patch 发生在 `probe.ts` / `pipeline.ts` 里，实际 **6 个 `patch`/`patchAll` 调用点全在 `useAvCapability.ts`**，`probe.ts` 里 0 个（它只**定义**这个类） |
| `IceBatcher`（`webrtc.ts:45`） | 承担「批量 3 条 / 200ms / `complete` 强制 flush」的全部逻辑，是 §2.6.1 那条 P0 的实现载体 |
| `RelayFacts`（`webrtc.ts:121`） | Q8 成本可见性的**唯一数据源**（`used` / `bytesIn` / `bytesOut` 三个值一起进 `hangup`） |
| `PlayerState`（`player.ts:13`） | 语音气泡的渲染输入；`error` / `expired` 两个状态是「410 过期」那条的落点 |

**H．前端：设计期形状没实现（代码缺，不是图错）—— 只有 H5 例外，那一条是「图缺一个维度」**

**H1 `CallProvider`** —— **已入库（`9218880`，59 行），但它只接了帧这一根线**。

- **事实（截至 `99a9ae7`；`CallProvider` 落于 `9218880`）**：`web/src/av/CallProvider.tsx` 存在且入库；`MainLayout.tsx:32` `import { CallProvider } from '../av/CallProvider'`，并在 `:489-491` 把它包在 `RealtimeProvider` 里面。
- **它的 import 只有 4 条**：`react` / `../realtime` / `./callMachine` / `./frameToAction`。
  **没有 `webrtc` / `signal` / `media`** ⇒ 帧能进状态机，**媒体与信令一个都还没接**（`webrtc` 至今 0 引用，见前置事实 ④）。
- **图上对不上的部分**：图把 `CallProvider` 画成「订阅 `call.*` 帧 + 暴露 `useCall()` + 持有 `PeerSession` + 驱动 `MediaManager`」的**总装**（三条关系线：`--> PeerSession` / `--> MediaManager` / `--> SignalApi`）。代码现在只实现了第一条的一半（订阅 + 归约），**后两条一条都没建**。
  ⇒ 所以 H1 的性质不是「没实现」，是**「实现了 1/3，而图上看不出这个 1/3」**。

**H2 `CallOverlay`** —— **从未入库**（`git log --all -- web/src/av/CallOverlay.tsx` → 空），
且**截至 `99a9ae7`** 目录里也没有它（`ls web/src/av/` → 15 个文件，无 `CallOverlay`）。
这句话是**带时刻的事实**，不是永久结论（H1 已经演示过一次它怎么过期）。
图上 `<<portal to document.body>>` 的刻板印象与 T05 子步骤 5 一致，且这正是项目铁律（fixed 覆盖层必须 portal）——
所以这条**不只是没实现，还是不许省略**。`CallOverlay` 也是 `canAccept` / `canHangup`（G10）将来唯一的家。

**H3 `AvCapabilitySet.canCall(peerID)`** —— 代码里 0 命中，但**不该补**。

§2.8.7 把「能不能呼这个人」定为**权限**、把「这台设备能不能通话」定为**能力**，`canCall(peerId)` 走**目录数据**；
同一节还写明 `visible = canCall(peer) && !cap.hidden`，两个条件是**独立的取反**。
图把 `canCall` 画成 `AvCapabilitySet` 的成员，等于把权限塞回能力集 —— 与 §2.8.7 **方向相反**。
⇒ 修图时**删这个成员**，不要补实现；入口显隐属于 T05 的 `ChatWindowPage` / `UserProfilePage` 集成。
（`canCall` 本身至今 0 命中，是因为那步集成也还没做，见 H1。）

**H4 `MediaManager.previewStart()`** —— 代码里 0 命中，且**不需要**。

§2.10 已定「摄像头预览的生命周期：起点是**摄像头流到手那一刻**」——没有「主动开预览」这个动作，
拿到的流直接挂给 `<video srcObject>`，不需要媒体层再出一个「开始预览」的接口。
这条与 `acquiredAt`（G7）是同一件事的两面：**图上的两个成员都在服务一个已经被推翻的设计**。
⇒ 修图时删；**并标确定性**：我能证明代码里没有它（0 命中）、能引 §2.10 的结论（预览起点由流到手决定）；
「因此不需要一个方法」是**我的推断**，不是文档里的一句原话 —— 如果将来 `CallOverlay` 真要一个「先静音预览」的动作，
该新建的是一个明确「不采集、只挂已有流」的函数，**不是把 `previewStart` 复活**。

**H5 `CallProvider` 在图上没有「挂在组件树哪一层」** —— 与 H1 同一个文件，**不同性质**：H1 是「成员没实现」，H5 是「图上少了一整个维度」。
（编号排在最后是为了不打乱 H1–H4 的既有引用；引用时写「§11.1 H5」，别写「H1 附」。）

- **图上有的**：`CallProvider` 这个 `class` 块，以及 `CallProvider --> CallOverlay : 渲染`。
- **图上没有的**：**宿主层级**。类图画的是「类型之间的关系」，画不出「组件树的父子」—— 而 `RealtimeProvider > CallProvider > MainShell`
  这条**不是一个类型关系**，它是**挂载顺序**。
- **为什么这条不是吹毛求疵**：代码已经把它写实了 —— `MainLayout.tsx:32` import、`:489-491` 用 `<CallProvider>` 包住主壳，
  且注释明写「CallProvider 在 RealtimeProvider **里面**」（它要用 `useRealtime()` 拿 `subscribeFrames`）。
  也就是说 **§4.2 的那条要求已经被正确实现，唯一没记下来的地方就是这张图**。
- **影响 T05 接线顺序**：`CallProvider` 必须晚于 `realtime.tsx` 的帧广播、且必须早于 `CallOverlay`（后者由它渲染）——
  这条顺序在图上读不出来。**这就是「图落后」在这一处比别处更贵的理由：它漏掉的不是名字，是顺序。**
- **处置**：按「图落后于代码，单独一笔修、不混语义修订」的规矩，**现在不改图**，只在这里登记。

**对 T04 / T05 文件清单的影响（截至 `99a9ae7`）**

| 清单里写的 | 仓库实际 |
|---|---|
| §4.1 / T04 的 9 个前端新文件（`probe` / `pipeline` / `useAvCapability` / `wechat` / `media` / `recorder` / `player` / `VoiceRecorderBar` / `VoiceMessage`） | **9 个全部入库**（v0.39.0） |
| T04 子步骤 10 的集成（`ChatWindowPage.tsx` 用上 `VoiceRecorderBar` / `VoiceMessage` / `useAvCapability`） | **一处都没有**（0 命中）⇒ 语音这条链最上层三个文件全都没人用 |
| T05 的 5 个新文件（`webrtc` / `signal` / `callMachine` / `CallProvider` / `CallOverlay`） | 前 **4** 个**入库**（`CallProvider` 落于 `9218880`）；`CallOverlay` **不存在**（T05 第 4 步未开始） |
| T05 的集成：`realtime.tsx` 开口 | ✅ **已落 `0387548`**，函数名是 **`subscribeFrames`**（通用帧广播，不是 `subscribeAvFrames`；理由见本节末尾「名字勘误」） |
| T05 的集成：`MainLayout.tsx` 挂 `CallProvider` | ✅ **已落 `9218880`**（`:32` import、`:489-491` 挂载） |
| 清单里**没写**的：`callFrames.ts` / `frameToAction.ts` | **已入库**（`0387548` / `9218880`），但 §4.1 与 T05 的文件清单里**都没有这两个名字** |

**结论**（跟着上面两次提交改写）：**T04 不能整体重开** —— 重开会把 9 个已入库文件当新文件重写，而它们的问题不在文件里，在「没人 import」。
现在的实际缺口只有两处：**`CallOverlay`（T05 第 4 步）** 与 **`ChatWindowPage` 的语音入口 + 气泡（T05 第 5 步 / T04 子步骤 10）**；
另外 `webrtc` / `signal` / `media` 三条线还没被 `CallProvider` 接上（见 H1）。
最后一行那个「清单没写、代码里已经有」的差还要单独说一句：**§4.1 的文件清单落后于代码** ——
`callFrames` / `frameToAction` 要不要进清单、`CallProvider` 是否算被拆成了三个文件，这是**排期口径**，我不改清单，只把事实摆出来。

**名字勘误（`subscribeAvFrames` → `subscribeFrames`，正文已同步）**

`subscribeAvFrames` 是一个**永远 0 命中的锚点** —— 我扫的时候那个提交（`0387548`）还没落，我按 T05 子步骤 4 的写法引了它；
现在代码里的名字是 **`subscribeFrames`**（`realtime.tsx:118` 接口、`:526` 实现、`:720` 暴露）。**本文所有出现处已改**，
留这一条是为了让「照着旧名字 grep 不到」的人有一个落点。

改名的理由（工程侧给的，我认，记在这里免得下一代又问一遍）：
**前缀过滤是「知道得更多才能做得更少」** —— 传输层若按 `call.` 前缀过滤，就必须懂 AV 的帧命名约定，
于是帧类型加个子类型、改个前缀，就得改传输层。通用广播只把「这条我要不要」交给听众自己判断。
**一个只知道「有帧来了」的传输层，比一个知道「哪些是 AV 帧」的传输层更难出错。**

这也是本文自己那条规矩的实例（§11.1 开头「锚点用类名/字面串，不用行号」+ §8 引用纪律「可 `grep` 的才写」）：
**一个 grep 不到的锚点，会让下一个读文档的人以为接线没做，而实际上做了。**

**I．约定省略（不算差）**

1. **`PromiseVoid` / `PromiseFacts` / `PromiseSession` / `PromiseCanaryResult` / `PromiseConfig` / `PromiseSessions` / `PromiseUpload` / `PromiseBool` / `PromiseString` / `PromiseRecorded` / `FactsMap` / `stringList` / `candidateList` / `verdictList` / `TimerPtr` / `MediaStreamPtr` / `timeTime` / `bytes` / `Context`** —— 全部是图头第 4–5 行「扁平化：返回值只写一个名字」与「被依赖方不展开」两条约定的产物，**逐条去对等于白跑一遍**。代码里是 `Promise<void>` / `Promise<Facts>` / `string[]` / `*time.Timer` / `context.Context` 这些。**不算差。**
2. **`<<module xxx.ts>>` 用 `class` 块表示模块**（`Probe` / `Pipeline` / `WechatBranch` / `MediaManager` / `SignalApi` / `CallMachine`）—— Mermaid 没有模块图形，这是**唯一能出图的写法**。所以「模块里的函数被画成方法」本身不算差；**算差的是成员名对不上**（见 G1 / G4 / G5 / G6 / G11，那几条每一条都单独给了代码位置）。
3. **`IceServerSet` / `IceServer`** —— A 表已判服务端不存在；前端侧同名 0 命中，真实类型是 `IceServerView`（`signal.ts:16`）。按约定「被依赖方不展开」可以留，**但留的代价是**：读图的人会去 `grep IceServerSet`，拿到 0 命中后不知道该找什么。**建议修图时把这两个块换成 `IceServerView` 一个块**（这条属「改图」，不属「约定」）。

**J．`wechat_blocked` 没有裁决者 —— 前端段唯一一条真缺陷（不是时差，别和上面排在一起）**

> **为什么单开一节**：G / H / I 三十多条讲的都是「描述与实现之间有时差」，处置是「改描述」；
> 这一条讲的是「**同一件事有两个作者，谁都没有裁决权**」，处置是「**先定一个裁决者，再改代码**」。
> 把它们排进同一张表，等于用并列暗示「同等确定」—— 那正是 §8 纪律 H 说的坏法。

**J.1 现象（三处表态，全部可 `grep`）**

| 位置 | 它说了什么 | 核查动作 |
|---|---|---|
| `wechat.ts` 文件头 | 「这个文件**只**回答两件事：① 是不是微信 + iOS 版本（事实）；② 三个维度能不能用（产品结论）」+「判定叠加与文案叠加都只在 `pipeline.ts` 里做，**别在这里顺手改结论**」 | `grep -n "只回答两件事" web/src/av/wechat.ts` |
| `probe.ts` 文件头 | 「🔴 本文件**禁止**出现 `wechat_blocked`、禁止按微信版本号区间猜结论」—— 把「是不是微信」整体**推出了事实层** | `grep -n "禁止出现" web/src/av/probe.ts` |
| `pipeline.ts` 的 `applyWechat` | 函数体第一行 `if (!isWeChat()) return ...`，而 `isWeChat(ua = defaultUserAgent())` 自己读 `navigator.userAgent` —— **决策层直接读全局** | `grep -n "isWeChat()" web/src/av/pipeline.ts` → **3 处**：注释 1 处（`:19`）+ 代码 2 处（`:289` 的 `applyWechat`、`:382` 的 ④ 之后文案跟随） |

**事实数据里没有任何微信字段**：`grep -n "isWechat\|wechatEnv" web/src/av/probe.ts` → **0**。
（注意别用 `grep -c wechat probe.ts` 当判据 —— 它返回 **3**，但 3 处全是**噪声**：`:8` 是那句禁令本身、`:13`/`:14` 是从 `./wechat` 的 import。
**用「有没有这个字段」判，不要用「这个单词出现过没有」判** —— 这是本节最容易被写成假结论的一个核查。）

**J.2 为什么这是缺陷而不是时差**

时差 = 描述与实现不一致，**实现本身自洽**。缺陷 = **实现内部对同一件事有多处表态，且没有一处有裁决权**。
这里「是不是微信」这个事实的处境是：**事实层拒收**（`probe.ts` 明文禁止）、**决策层自取**（`pipeline.ts` 调 `isWeChat()`）、
**而「自取」这件事只在一行注释里备案**（`pipeline.ts` 顶部那段「纯度声明**除 `navigator.userAgent` 外**……今天不做」）。

按 §8 纪律 G 的原文「**一个保证只许有一个裁决者；兜底层不许在注释里自称裁决者**」——这里**零个裁决者**，
而注释正在充当裁决者。这也是它危害不在结果的原因：**行为是对的**（UA 在会话内不变，输出稳定，341 条测试全绿），
危害在**下一次**——任何人要加「微信小程序内」这个新环境时，不知道往哪一层加，而三个文件头各说一套。

**J.3 裁决者该是谁：我选 ①，不选 ②**

三个候选（team-lead 给的）：
① `Facts` 承载「微信环境」这个事实，`probe.ts` 填 → **事实层裁决**
② `pipeline. ③` 保留自己的判断，但签名显式收 `ua: string` → **决策层裁决 + 参数化**
③ 保持现状，把「为什么允许例外」写成一节规格 → **注释继续当裁决者**

**我选 ①。四条理由，第一条是决定性的：**

1. **代码里已经有一个同类先例，而且就在同一条解析链上。** `osTooOld` 也是「从 UA 解析出来的事实」，
   它**已经在 `DimFacts` 里**，由 `probe.ts` 调 `wechat.ts::isIOSBelowMin()` 填进去。
   选 ② 会造成**同一种东西两种处置**：`osTooOld` 解析后进事实，`isWechat` 解析后当参数传 ——
   下一个读代码的人必然问「这两个为什么不一样」，而答案只能是「一个是后加的」。
   **为避免这个不对称，比省下那点工作量重要。**
2. **「一个裁决者」问的不是「谁读 UA」，是「谁有权回答『这是不是微信』」。**
   选项 ② 里回答这个问题的仍然是 `pipeline.ts`（它调 `isWeChat()`），**裁决权一步都没搬，只搬了 I/O**。
   所以 team-lead 说 ② 「同时满足一个裁决者和纯函数可测」—— 我认为它**只满足后者**。
3. **可测性 ① 也给得起，而且顺带删掉一段假声明。** `probeA` 已经是「同步 + 带时间参」的形状（`probeA(now)`），
   `probeSecureContext` 那一族就是同一个模板；加一个环境字段即可。pipeline 变纯之后，
   `pipeline.ts` 顶部那段「纯度声明除一条例外」**整段可以删除** —— 这正是纪律 H 的反面应用（一句假声明比没有声明更糟）。
4. **它顺手修掉一个文件职责的错位。** `wechat.ts` 现在同时装**事实**（`isWeChat` / `iosVersion` / `IOS_MIN`）与
   **结论**（`AV_WECHAT_BRANCH` / `WECHAT_HINT`）。选 ① 要求把结论表挪回 `pipeline.ts`（决策层），
   `wechat.ts` 只留 UA 解析 —— 这本来就是 `probe.ts` / `pipeline.ts` 那条「事实 / 决策」划线在 `wechat.ts` 上的缺失。

**J.4 代价（我必须先说出来，否则上面四条就成了推销）**

选 ① 不是「加个字段」，是一次**文件职责重划**：要动 `wechat.ts`（结论表搬走）、`probe.ts`（类型 + `emptyDim` + `probeA`）、
`pipeline.ts`（`applyWechat` 改吃事实、删纯度例外）、`useAvCapability.ts`（env 类事实走 `patchAll`，与 `secure` / `osTooOld` 同路）。
工作量大约是选 ② 的**两三倍**，且要重跑一次 §9.3.2 的四个组合用例。**这正是当初写成注释而不是改签名的真实原因**（代码自己也这么写着）。

**J.5 一个形状建议（不是代码）：别叫 `isWechat: boolean`**

微信有**两种环境共用同一个 UA 标记** `MicroMessenger`：微信内置浏览器、微信小程序 WebView。
用布尔就是在最开始把这两者合并，将来要分就得改类型（而那时它已经在 `Facts` 里被三处 reader 依赖）。
建议枚举，与 §2.8.3「安全上下文必须三态、不能一个布尔」**同一个理由**：

```
wechatEnv: 'none' | 'browser' | 'miniprogram'
```

—— 三态的理由不是「将来可能要」，是**今天判错就会给错建议**：小程序里给「点右上角…在浏览器打开」是**死路**
（小程序没有那个菜单）。这条与 §2.8.5 的 `WECHAT_HINT` 是同一类错误。

**J.6 为什么不用 ③**：把「今天不做」写成规格 = 把技术债升格为契约。
而 §8 纪律 G 的原文就是「兜底层不许在注释里自称裁决者」—— 选项 ③ 恰恰是让那行注释继续当裁决者。

> **本节只回答「裁决者该是谁」，不动代码。** 改法属工程任务。

**对得上的（也有，别只看差）**

- **`AvCapability` 8 个成员，字段名与类型一个不差**（`kind` / `hidden` / `reasonCode` / `category` / `text` / `reason` / `contextDetail` / `degradeTo`，`pipeline.ts:53`）。它是前端段的 `Session` —— **14 个原因码的出口就这一个结构**，它没漂，说明这套契约当初画对了。
- `FactsStore.get()` / `subscribe()`（G3）、`WechatBranch.isWeChat()`（G5）、`MediaManager.releaseMedia()`（G6）、`MediaSession.released`（G7）、`Recorder.start/stop/cancel`（G8）、`Player.pause/stop`（G8）、`PeerSession.createOffer/addRemoteCandidates`（G9）、`SignalApi.getAvConfig`（G11）—— **13 个成员同名同义**。
- 关系线里有 3 条是对的：`AvCapabilitySet o-- AvCapability`、`FactsStore o-- Facts : 三份事实 各带 observedAt`（代码确实是三维度各带 `observedAt`）、`CallProvider --> MediaManager : 全部获取与释放`（这条描述的**约束**至今成立，即使 `CallProvider` 还没写）。

**汇总一句**：前端 18 个类块里，`AvCapability` **一个完全对得上**；`CallProvider` / `CallOverlay` **两个在扫描基线（v0.39.0）里不存在**
（前者已落 `9218880` 但只接了帧这一根线，见 H1；后者至今没有文件）；
剩下 **15 个**全部落在「名字 / 签名 / 字段集变了，图该跟着改」——其中两处不是改名而是**语义相反或放错位置**
（`PeerSession.setMuted` 与 `AvCapabilitySet.canCall`），一处是**该删而不是补**（`MediaManager.previewStart`），
一处是**图的写法比代码好、要改的是代码**（`FactsStore.isStale`）。

**但「全是时差」这句话现在要收回一半 —— 前端有一条真缺陷，就是 §11.1 J。**
`wechat_blocked` 没有裁决者：事实层拒收、决策层自取、自取只在一行注释里备案。
它是这三十多条里唯一**不能用「改描述」处置**的一条，因为它要动的是代码，而动的顺序是「先定裁决者」。

**但本节最有价值的不是这些差，是那条通则。** 三十多条时差都只能事后记录；
「**可测性 = 有没有名字**」能在写的那一刻拦住 —— 判据是「它有没有独立的失败方式」，不是「长不长」。
`§4.1` 那条「`CallProvider` 不许长成 `runPipeline`」、以及 `callFrames.ts` / `frameToAction.ts` 被拆出来，
都是同一条原则的应用。**要记的就这一句，剩下的可以忘。**

**而时差是会动的**：这份清单落笔到现在，已经被代码改掉四处（`CallProvider` 从「不存在」到「已入库」、`MainLayout` 从 0 到 1、
`subscribeAvFrames` 改名 `subscribeFrames`、`signal.ts` 拆出 `callFrames.ts`）。
所以它只对**写明的那两个基线**（服务端 `4b77220` / 前端 `99a9ae7`）与**那个时刻**（2026-11-12 09:13）负责，不对之后负责 ——
**要引用它，先看它带没带基线。**

**文档结束。**
