# 危险 · 机器人图文记忆方案 v1.1（增量细化）

> **基线**：`DESIGN-bot-image-memory-v1.0.md`（已归位仓库 `dangerous-src/docs/`）。本文**只写 v1.1 增量**，v1.0 已论证的选型对比、五层架构、发图决策双轨、分期落地等不再重复；凡未声明变更者一律沿用 v1.0。
>
> **本轮输入（用户已拍板 4 项）**：①第一次全量抓某人主页全部微博（含配图），之后每天定时增量；②版权/肖像权**不予考虑**（移除 v1.0 R8）；③图片**永久保留**（推翻 v1.0 §4.4「30 天可失效降级」）；④图文关联要**细粒度**：一条微博多图、一件事多次微博多图，图文**双向关联、成组召回**。
>
> **不变量清单（本轮全部守住，逐条对照见 §0.2）**：AES-256-GCM + AAD 命名空间隔离；三节点 KEK 一致；`--tools ""` 大脑零工具；程序零内置提示词守卫（`no_hardcoded_prompt_test.go`）；联邦线协议白名单；图片字节不跨节点、按 `blob_id` 懒回源。
>
> **事实锚点（本轮查证，避免臆测）**：`media/cleaner.go` 的 `PurgeExpired` 只按 `expires_at < now` + `purged_at IS NULL` + `storage_path <> ''` 删除，周期默认 1 小时、单轮 500 条；`config.go` 的 `DANGEROUS_IMAGE_TTL_DAYS` 默认 30，**上限 365**（配置无法直接设「永久」）；`media.go:415` 以 `now.Add(ImageTTL())` 写 `expires_at`；`store/media.go` 的 `ExpiredBlobs` SQL 是唯一豁免点；`image_blobs` 已有 `sha256` 与 `stored_sha256` 两列，`InsertImageBlob` 以 `blob_id` 幂等；`bot_learning_items` 有 `(bot_id, body_sha256)` 唯一索引且 `source` 的 CHECK 仅含 `cli/admin/extract/chat`；联邦 wire 定义在 `federation/wire.go`，v0.61.0 教训是新增 wire 未进白名单会被静默丢弃。

---

## 0. 变更总览

### 0.1 v1.0 → v1.1 差分

| 用户决策 | v1.0 结论 | v1.1 结论 | 影响章节 |
|---|---|---|---|
| ①抓取策略（原待明确 #1） | 未定频率/触发 | **首次全量 + 每日定时增量**；外部独立程序，部署 gentoo（OpenRC） | §1 |
| ②版权（原 R8 / 待明确 #2） | 来源合法性确认、署名留痕、合规红线 | **不考虑**；删除 R8，`author_cipher` 保留为可选元数据但不再作为合规门槛 | §6 |
| ③保留策略（原 §4.4 / 待明确 #3） | 图片 30 天可失效降级、pin 续期、pin 上限 | **永久保留**；`permanent` 标记 + 远景 `expires_at` 双保险，cleaner 显式豁免，取消续期任务 | §3 |
| ④图文关联（原 §4.2 浅关联） | 一条 `bot_learning_items` ↔ 多 `blob_id` | **三层 `event → post → image`**，双向、成组召回；`bot_learning_images` 演进为 `bot_learning_post_images`，新增 2 张表 | §2、§4 |

### 0.2 不变量守住情况

| 不变量 | v1.1 如何守住 |
|---|---|
| AES-GCM + AAD 隔离 | 新增 `learnevt:` / `learnpost:` 命名空间；`learnimg:` 沿用 v1.0；**不复用** `learn:` / `image:`（§2.6） |
| 三节点 KEK 一致 | 新表密文随联邦原样搬运；升级前核对三节点 KEK（§2.7） |
| `--tools ""` 大脑零工具 | 事件聚类若用 LLM，**只在外部抓取/入库侧**做离线数据处理，绝不进「危险」服务进程与大脑链路（§2.4）；召回扩展是服务端纯查表（§4.5） |
| 零内置提示词守卫 | 服务端不含任何提示词文本；聚类提示在外部程序配置里（§2.4） |
| 联邦白名单 | 新增 wire 同步进白名单 + 三节点同时升级（§2.7） |
| 字节不跨节点、懒回源 | 三层关联只同步**元数据/引用**；图片字节仍按 `blob_id` 懒回源（§2.7、§3.6） |

---

## 1. 抓取器设计：首次全量 + 每日增量

> 形态不变：**外部独立程序**，不进「危险」服务进程；产出落盘后走现成文字入口 + 新增图片入库 API。浏览器 CLI 仍只是程序内部的渲染/反爬手段。

### 1.1 部署位置与调度（Gentoo = OpenRC）

| 方案 | 适配度 | 说明 |
|---|---|---|
| **OpenRC one-shot service + cronie/dcron 每日触发** ★推荐 | 高 | Gentoo 默认 OpenRC；写一个 `/etc/init.d/dangerous-scrape`（`command` 为抓取程序单次运行），由 cron 每日拉起 `rc-service dangerous-scrape start`。职责清晰、日志走 OpenRC、失败可查退出码。 |
| OpenRC 常驻 daemon 自建 tick | 中 | 程序内 `for { run; sleep 24h }`，`supervise` 拉起；省 cron 但进程长期驻留、代码要处理信号与重叠运行锁。 |
| systemd timer | **不适用** | Gentoo 默认 OpenRC（除非用户显式切了 systemd，见 §7 待确认）。 |

- **抓取时点**：建议**每日 03:00 本地时间**（低谷、离当天内容生产远），可配置；时区固定写进配置避免夏令时漂移。
- **重叠保护**：OpenRC service 内用 `lockfile`（`flock`）保证同一账号同一时刻只有一次抓取；上次未结束则本次直接退出并告警，不并发写 state。
- **全量可手动触发**：`rc-service dangerous-scrape start -- full` 或独立 `full` 模式入口，用于首次/补抓；日常 cron 只跑 `incremental`。

### 1.2 「第一次全量 / 之后增量」判定机制

**判定依据是外部状态文件，不是 IM 数据库**（抓取程序不连 IM 库，保持解耦）。每个被抓账号一个状态文件：

```
/var/lib/dangerous-scrape/state/<uid>.json
{
  "schema": "scrape-state.v1",
  "uid": "1234567890",
  "last_full_at": "2026-11-20T03:12:00+08:00",  // null = 尚未全量 → 触发全量
  "cursor_mid":   "5123456789012345",           // 已成功入库的最大 mid
  "cursor_published_at": "2026-11-20T02:58:11+08:00",
  "last_success_at": "...",
  "consecutive_failures": 0
}
```

| 场景 | 判定 | 行为 |
|---|---|---|
| 状态文件不存在 / `last_full_at == null` | **首次** | 全量：从主页第一页翻页，直到达到停止条件（时间下界或条数上限，见 §7），逐页 checkpoint |
| `last_full_at` 非空 | **增量** | 只拉首页/前几页，遇到 `mid <= cursor_mid` 或 `published_at <= cursor_published_at - overlap` 即停；`overlap` 建议 2 天，兜住编辑/补发 |
| 中途失败 | 续跑 | 只在**整页成功落盘并入库确认后**才推进 `cursor_mid`；失败页重跑，靠 mid 幂等不产生重复 |
| 状态文件损坏 | 保守 | 备份坏文件 → 按「首次全量」重跑（入库侧 mid/body_sha256 幂等兜底，不会重复污染） |

**三重去重（各自独立，缺一不可）**：

1. **抓取侧**：`mid` 集合去重（翻页重叠、增量 overlap 都会重复吐出同一条）。
2. **文字入库侧**：`bot_learning_items` 已有 `(bot_id, body_sha256)` 唯一索引 → 同一正文不会插两次；入库 API 走 `ON CONFLICT DO NOTHING` 语义。
3. **图片入库侧**：`image_blobs` 以 `blob_id` 幂等；`blob_id` 由**明文字节 sha256 + bot 域**确定性派生（或从 sha256 查已存在行复用），同一张图全库只存一份密文（§2.5）。

> `cursor_mid` 用微博 mid 为主、`published_at` 为辅（mid 在同一用户时间线内随时序递增，但跨用户不可比，故按 uid 分文件）。

### 1.3 失败重试与限速退避

| 情况 | 策略 |
|---|---|
| 网络/5xx/超时 | 指数退避 1s → 4s → 16s（+随机抖动），最多 3 次；仍失败则该页不推进游标，整批留待次日 |
| 429 / 403 / 验证码 | 立即退避到分钟级，标记账号 `consecutive_failures++`；连续 3 天失败告警人工介入，**不提高频率硬撞** |
| 单张图下载失败 | **不丢文字**：正文照常入库，图片记为 `pending` 留待下轮补抓（关联表 `state='pending'`，§2.2） |
| 限速 | 主页翻页间隔 ≥ 随机 3–8s；图片并发 ≤ 2；单账号单日请求总量设上限（可配置） |
| 登录态 | Cookie/token 按账号隔离存放在抓取机本地配置目录，**绝不传入「危险」服务端**；过期即告警，不自动绕过风控 |

### 1.4 抓取产物：数据结构与落盘

**目录（内容寻址，天然去重）**：

```
/var/lib/dangerous-scrape/
  state/<uid>.json
  raw/<YYYY-MM-DD>/<uid>.jsonl          # 追加写，每行一条微博（含其图片清单）
  images/<sha256前2位>/<sha256全串>.<ext>  # 同一字节只落一份
  logs/<YYYY-MM-DD>.log
```

**JSONL 单行示例（示意，非实现代码）**：

```json
{"schema":"weibo.post.v1","mid":"5123456789012345","uid":"1234567890",
 "author":"某账号","published_at":"2026-11-20T02:58:11+08:00",
 "text":"今天开机……（已压缩为 ≤4000 字的要点描述）",
 "source_url":"https://weibo.com/1234567890/5123456789012345",
 "hashtags":["#X剧开机#"],"event_hint":"X剧开机仪式",
 "images":[{"seq":1,"origin_url":"https://tvax1.sinaimg.cn/large/xxx.jpg",
            "sha256":"9f2c…","mime":"image/jpeg","byte_size":182341,"local_path":"images/9f/9f2c….jpg"},
           {"seq":2,"origin_url":"https://tvax1.sinaimg.cn/large/yyy.jpg",
            "sha256":"a13b…","mime":"image/jpeg","byte_size":164020,"local_path":"images/a1/a13b….jpg"}]}
```

- `text` 在抓取侧就压缩成要点描述，**守住 `body_chars ≤ 4000`**（v1.0 R9 不变）。
- `event_hint` / `hashtags` 是**事件聚类信号**（§2.4），不进 `bot_learning_items` 正文，避免挤占召回预算（v1.0 R12）。
- 每页 `jsonl` `append + fsync` 后才推进游标 → 崩溃可续。

### 1.5 图片下载细节

| 项 | 做法 |
|---|---|
| 直链获取 | 从微博数据里的图片字段取最大可用规格（`large` / `mw2000` 优先），fallback 到中图；记录 `origin_url` |
| 反盗链 | 请求头带 `Referer: https://weibo.com/`（移动端源用 `https://m.weibo.cn/`）+ 常规 UA；登录态仅抓取机本地持有 |
| 重试 | 同 §1.3，3 次指数退避；失败留 `pending` 不阻塞正文 |
| 格式 | 接受 jpeg/png/webp/gif（与服务端 MIME 透传现状一致）；不支持的格式记录并跳过 |
| 大小 | 单图上限对齐服务端 `MaxImageBytes`（默认 10MB）与最大像素；超限在**抓取侧**缩放后再入库 |
| **摘要一致性（关键）** | `sha256` 必须是**最终将被 AES-GCM 封装的那份明文字节**的摘要——服务端 `stored_sha256` 语义是「落盘密文对应的明文字节摘要」（v0.55）。若抓取侧缩放后不改 sha256，去重与回源校准都会错 |

### 1.6 抓取 → 入库时序

```mermaid
sequenceDiagram
    participant C as cron(03:00)
    participant S as 抓取程序(OpenRC one-shot)
    participant W as 微博主页/图床
    participant F as 本地 state + JSONL + images
    participant I as 「危险」入库 API
    C->>S: rc-service start (incremental/full)
    S->>F: 读 state/<uid>.json 判定 first/full/incr
    loop 分页 / 增量游标
        S->>W: GET 主页（限速 + 反爬头）
        W-->>S: 微博列表 + 图片字段
        S->>W: 下载图片（Referer + 退避）
        W-->>S: 图片字节 → 计算最终 sha256 → 内容寻址落盘
        S->>F: append JSONL + fsync（mid 去重）
        S->>I: 文字走现成入口（dedup_key=mid）
        S->>I: 每张图走新增入库 API（blob_id 确定性 + permanent）
        I-->>S: 关联行创建确认
        S->>F: 整页确认后推进 cursor_mid
    end
    S->>F: 写回 last_success_at / failures=0
```

---

## 2. 三层关联数据模型（本轮核心）

### 2.1 模型总览

```
事件 event（一件事）——< 微博 post ——< 图片 image
   │                      │                 │
   │                      │                 └─→ image_blobs（字节，永久）
   │                      └───────────────────→ bot_learning_items（正文，BM25 可召回）
   └────────────────────────────────────────────（经 post 间接聚合全部正文/图片）
```

```mermaid
erDiagram
    BOT_LEARNING_ITEMS ||--o| BOT_LEARNING_POSTS : "一条微博正文 = 一条知识条目"
    BOT_LEARNING_EVENTS ||--|{ BOT_LEARNING_POSTS : "一事件含多条微博"
    BOT_LEARNING_POSTS ||--|{ BOT_LEARNING_POST_IMAGES : "一条微博多张图"
    IMAGE_BLOBS ||--o{ BOT_LEARNING_POST_IMAGES : "一张图被多条微博引用"
    BOT_LEARNING_ITEMS {
        uuid id PK "不动，BM25 召回载体"
        text body_cipher "AAD learn:（不变）"
        text body_sha256 "已有唯一索引，正文去重"
    }
    BOT_LEARNING_EVENTS {
        uuid event_id PK "新增"
        text bot_id "所属机器人"
        bytea summary_cipher "AAD learnevt:，事件摘要(可选)"
        text dedup_key "聚类键，如 uid+规范化话题"
        int state "active/revoked"
        bigint fed_seq "联邦游标"
    }
    BOT_LEARNING_POSTS {
        uuid post_id PK "新增"
        uuid event_id FK "归属事件"
        uuid learning_item_id FK "→ bot_learning_items"
        text mid UK "微博 mid，全表唯一，抓取去重"
        timestamptz published_at "发布时间，图序排序依据"
        bytea source_url_cipher "AAD learnpost:"
        text hashtags_json "聚类信号(明文JSON数组)"
        bigint fed_seq "联邦游标"
    }
    BOT_LEARNING_POST_IMAGES {
        uuid link_id PK "v1.0 bot_learning_images 演进版"
        uuid post_id FK "归属微博"
        text blob_id FK "→ image_blobs"
        int image_seq "微博内图序 1..N"
        bytea caption_cipher "AAD learnimg:"
        text stored_sha256 "内容去重键"
        text state "active/pending/revoked"
        int retention "permanent/ttl"
        bigint fed_seq "联邦游标"
    }
    IMAGE_BLOBS {
        text blob_id PK "不动"
        bytea stored_sha256 "已有，内容去重"
        timestamptz expires_at "永久图片设远景"
        boolean permanent "新增，cleaner 豁免开关"
    }
```

### 2.2 表结构示意（字段 + 关系 + 约束，非完整 DDL）

**① `bot_learning_events`（新增，事件层）**

| 字段 | 类型 | 约束/说明 |
|---|---|---|
| `event_id` | uuid | PK |
| `bot_id` | text | 所属机器人，与 learning item 同域 |
| `title_cipher` / `summary_cipher` | bytea | 可选，事件标题/摘要密文，仅供展示，**不进 BM25** |
| `dedup_key` | text | 聚类稳定键（如 `uid + 规范化话题`），唯一约束 `(bot_id, dedup_key)`；防重复建事件 |
| `state` | text | `active` / `revoked` |
| `home_node`,`origin_node`,`fed_seq` | int/int/bigint | 联邦三件套，沿用现状 |

**② `bot_learning_posts`（新增，微博层）**

| 字段 | 类型 | 约束/说明 |
|---|---|---|
| `post_id` | uuid | PK |
| `event_id` | uuid | FK → events；**一条微博只属一个事件**（多属事件可用多行 event_post 扩展，v1.1 不需要） |
| `learning_item_id` | uuid | FK → `bot_learning_items`，**一条微博正文 = 一条知识条目**（一对一） |
| `mid` | text | **UNIQUE**，抓取增量与重复抓取去重的锚点 |
| `published_at` | timestamptz | 微博发布时间，组图排序主键 |
| `source_url_cipher` | bytea | AAD `learnpost:<bot>:<post_id>:source_url` |
| `hashtags` | text[] | 明文标签（非敏感），聚类信号 |
| `state`,`home_node`,`origin_node`,`fed_seq` | — | 联邦/状态沿用 |

> **不动 `bot_learning_items` 结构**：正文照旧灌入，post 的微博专属元数据全部放旁路表（延续 v1.0「旁路关联」原则）。正文去重复用已有 `(bot_id, body_sha256)` 唯一索引。

**③ `bot_learning_post_images`（关联层，替代 v1.0 `bot_learning_images`）**

| 字段 | 类型 | 约束/说明 |
|---|---|---|
| `link_id` | uuid | PK |
| `post_id` | uuid | FK → posts |
| `blob_id` | text | FK → `image_blobs` |
| `image_seq` | int | 微博内图序，组图排序次键 |
| `caption_cipher` | bytea | AAD `learnimg:<bot>:<link_id>:caption` |
| `stored_sha256` | text | 内容去重键，与 blob 落盘字节对应 |
| `state` | text | `active` / `pending`（图未下下来）/ `revoked` |
| `retention` | text | `permanent` / `ttl`，驱动入库时是否设 `permanent`（§3） |
| `home_node`,`origin_node`,`fed_seq` | — | 联邦沿用 |

**约束**：`UNIQUE(post_id, blob_id)`（同帖同图不重复挂）；`UNIQUE(post_id, image_seq)`（图序唯一）；**无 `UNIQUE(blob_id)`**——一张图允许被多条微博引用（多对多，用多行实现，**无需引用计数**，删一行不影响其他引用）。

### 2.3 关键决策：事件是否也做成可召回的 knowledge 条目？

| 选项 | 做法 | 优点 | 缺点 |
|---|---|---|---|
| A. 事件即知识条目 | 为事件再插一条汇总 `bot_learning_items` | 事件主题词可被直接 BM25 命中 | 正文重复入索引，**TopK 被同一事件多条挤占**、1200/800 字符预算被稀释（v1.0 R12 风险放大）；事件与微博正文需双向去重/同步，一致性复杂 |
| **B. 独立事件表 + 召回时聚合** ★推荐 | 事件只在 `bot_learning_events` 存元数据/可选摘要（不进 BM25）；命中任一微博后按 `event_id` 聚合其全部 post | BM25 语义不变、预算不变；图文成组靠**查表聚合**而非索引冗余；事件层只做分组，职责单一 | 若查询只匹配事件主题、不匹配任何单条微博措辞，可能召回不到——用「事件摘要短句作为一条普通 knowledge 可选注入」缓解（见下） |

**推荐 B**。理由：v1.0 已确立「BM25 只认 `bot_learning_items` 正文」这一不变量，A 会破坏它并放大 TopK 挤占；B 把「分组」与「召回」解耦，正是三层模型的价值所在。

**B 的召回盲区缓解（可选 P1，不改结构）**：若运营确有「只按事件主题问」的需求，可为事件写一条**极短的摘要句**（≤200 字）作为普通 `bot_learning_items` 灌入，并在其对应 post 行打 `is_event_summary` 标记；召回命中它时同样按 `event_id` 聚合。它是**数据注入**，不是程序内置提示词，不触发零提示词守卫。默认不开。

### 2.4 事件如何界定（聚类信号，需运营确认）

抓取程序无法可靠自动判断「哪几条微博是同一件事」，采用**信号 + 确认**：

| 信号 | 可靠度 | 用法 |
|---|---|---|
| 同一 `#话题#` / 微博合集 | 高 | 直接当作 `dedup_key` 候选 |
| 同一 uid + 时间窗（如 72h）+ 文本相似 | 中 | 生成候选分组，**运营在入库 payload 里确认 `event_id`** |
| 转发/评论链 | 中 | 同一原博的转发视为同事件 |
| 离线 LLM 聚类（可选 P1） | 中 | **只在外部程序**对 JSONL 做批量聚类，产出 `event_hint`；提示词在外部配置里，服务端/大脑零改动、零提示词 |

**推荐**：v1.1 先走「话题/时间窗候选 + 运营确认 `event_id`」，LLM 聚类列为 P1 增强。事件界定规则需用户拍板（§7）。

### 2.5 双向关联与去重

| 需求 | 实现 |
|---|---|
| 图 → 所属微博 → 事件 | `bot_learning_post_images.blob_id` 反查 `post_id` → `posts.event_id`；一条图可返回多个 post/event（多对多） |
| 文字 → 所有相关图 | `learning_item_id` → `posts` → `post_images`（该微博的图）；成组时再按 `event_id` 扩展兄弟 post（§4.2） |
| 同一张图出现在多条微博 | 按 `stored_sha256`（= `image_blobs.stored_sha256`）复用同一 `blob_id`，写多条 `post_images` 行；**字节只存一份** |
| 同一微博重复抓取 | `posts.mid` UNIQUE → `ON CONFLICT DO NOTHING`；正文再由 `(bot_id, body_sha256)` 兜底 |
| 同一条微博内重复图 | `UNIQUE(post_id, blob_id)` 拦截 |
| 图先失败后补抓 | 先建 `state='pending'` 关联行；图到位后补 `blob_id` 并转 `active` |

> **跨 bot 去重的安全边界**：内容哈希去重可能让同一 `blob_id` 被多个 bot 的关联行引用。发图鉴权必须查**本轮召回上下文内、本 bot 名下、`state='active'` 的关联行**（v1.0 §5.3 双重校验不变量），不能只查 blob 存在性。

### 2.6 AAD 命名空间（新增，严禁复用）

| 数据 | 命名空间 | 字段 |
|---|---|---|
| 事件标题/摘要 | `learnevt:<bot>:<event_id>:<field>` | `field ∈ {title, summary}` |
| 微博来源 URL | `learnpost:<bot>:<post_id>:<field>` | `field ∈ {source_url}` |
| 图注/来源/作者 | `learnimg:<bot>:<link_id>:<field>`（v1.0 已定） | `field ∈ {caption, source_url, author}` |
| 正文（不变） | `learn:<bot>:<item>:body` | — |
| 图片字节（不变） | `image:<blob_id>` | — |

- 三节点 KEK 保持一致；新表密文随联邦原样搬运、接收端同 KEK + 同 AAD 规则解。
- CI 加守卫：新命名空间不得退化为 `learn:` / `image:`（跨表密文置换攻击面）。

### 2.7 联邦同步方案

| 对象 | 同步方式 |
|---|---|
| `bot_learning_items` | **不动**（`WireLearningItem` + `learning_cursor`，v1.0 沿用） |
| 三张新表 | 新增一个统一增量流 `WireLearnGraph`，用 `kind ∈ {event, post, image_link}` 区分三类 delta，带各自密文/引用/`fed_seq`；每 peer 一个 `learn_graph_cursor`。**统一成一个 wire 比三条独立 wire 白名单条目更少、v0.61.0 静默丢弃面更小**（若团队坚持与 v1.0 的 `WireLearningImageLink` 命名对齐，可拆为三条 wire，但必须全部进白名单）。推荐统一流。 |
| 图片字节 | **不跨节点**；`WireLearnGraph` 只带 `blob_id` 引用，接收端按 `blob_id` 懒回源 + `PushBlob` 元数据 + replicator 周期（现状不变） |
| ⚠️ v0.61.0 教训 | `WireLearnGraph` 必须同步加入联邦线协议白名单；**三节点同时升级**。否则消息被静默丢弃 → 「本节点能组图、对端组不出」的不一致 |

---

## 3. 永久保留实现

### 3.1 现状事实（决定了改法）

- `cleaner.go` 的 `PurgeExpired` → `store.ExpiredBlobs`：唯一删除判据是
  `WHERE purged_at IS NULL AND expires_at < $now AND storage_path <> ''`（每小时一轮、单轮 500）。
- `config.go`：`DANGEROUS_IMAGE_TTL_DAYS` 默认 30，**范围 1–365** → **无法用配置实现「永久」**。
- `media.go:415`：所有新 blob 一律 `expires_at = now + ImageTTL()`。
- `MomentImageTTL`（默认 365）是朋友圈语义，不复用。

### 3.2 方案对比与推荐

| 方案 | 做法 | 评价 |
|---|---|---|
| a. 只设远景 `expires_at` | 入库时写 `9999-12-31T23:59:59+00` | **零 cleaner 改动**，当前 SQL 天然不清；但「9999」是魔法值，若日后有 TTL 刷新/重算路径会把它冲掉 |
| b. 只加 `permanent` 标记 | 加列 + `ExpiredBlobs` SQL 加 `AND NOT permanent` | 语义显式、可审计、可关闭；但需一次迁移 + 改 store SQL（接口签名不变） |
| **c. a + b 双保险** ★推荐 | 新列 `permanent BOOLEAN NOT NULL DEFAULT false`；入库时**同时**置 `permanent=true` 且 `expires_at=9999-12-31`；`ExpiredBlobs` 加 `AND NOT permanent` | 单一开关可审计 + 即使标记逻辑被绕过，远景日期也不会被扫；代价仅一列 + 一行 SQL，三节点本就要同时升级（§2.7），迁移窗口合并 |

**推荐 c**。具体落地：

1. 迁移：`ALTER TABLE image_blobs ADD COLUMN permanent BOOLEAN NOT NULL DEFAULT false;` + 建部分索引 `ON image_blobs (expires_at) WHERE purged_at IS NULL AND NOT permanent`（原索引可保留）。
2. `store/media.go` 的 `ExpiredBlobs` WHERE 追加 `AND NOT permanent`（`CleanerStore` **接口签名不变**，无需改 cleaner.go 逻辑，仅注释同步）。
3. 入库 API：扩展 `ImageBlobRow` 增 `Permanent bool`；记忆图片入库时 `Permanent=true, ExpiresAt=9999-12-31`（**一次 INSERT 搞定，不靠后续 UPDATE**）；普通聊天图片仍走 30 天，不受影响。
4. 删除/撤销：运营删事件时，先把关联行 `state='revoked'`，确认无其他 `active` 引用后 `UPDATE image_blobs SET permanent=false, expires_at=now() - interval '1 second'` → 交给既有 cleaner 正常清理。保留人工撤销通道，避免「永久」变成无法纠错。

### 3.3 `pin_until` 语义调整（取消续期任务）

v1.0 §4.4 的 `pin_until` + 30s/1h 续期刷新任务**整体废弃**：永久图片不需要周期性续期，续期任务反而是「标记被绕过就静默掉图」的隐患。

- `bot_learning_images.pin_until` 字段在 v1.1 关联表中**不再使用**（可保留列兼容旧数据，但读写不再依赖）。
- 保留策略统一由关联行 `retention ∈ {permanent, ttl}` 在**入库那一刻**决定 blob 的 `permanent` 标记；之后无后台任务。
- 收益：少一个后台任务、少一处状态漂移、少一类「续期失败导致图丢」的故障。

### 3.4 容量治理与运维告警（用户要永久，仍须提示成本）

| 措施 | 说明 |
|---|---|
| 内容去重（最有效） | 同 sha256 全库一份密文（§2.5）；一条热点图被 100 条微博引用也只存一次 |
| 入库前缩放 | 抓取侧限最大像素/10MB（§1.5）；不额外重编码（图片已压缩，收益小、损画质） |
| 容量监控 | 定期 `SELECT count(*), sum(byte_size) FROM image_blobs WHERE permanent AND purged_at IS NULL` + 对象目录磁盘占用；设阈值告警（如 100GB / 80% 磁盘） |
| 增长预测 | 按「账号数 × 日均新图 × 平均大小」估算年增长，纳入运维预算 |
| 可撤销 | §3.2 第 4 步的撤销通道作为安全阀；虽不考虑版权，仍可清理误抓/垃圾图 |
| 回源记账联动 | 0047 迁移里「远端仅有元数据 + `expires_at > now`」会长期占用回源记账槽；永久图需复核该记账/淘汰逻辑，避免永久占位（列为 P1 检查项） |

### 3.5 联邦与 n0 单点

- 图片字节**仍不跨节点**（不变量不变）；三节点同步的是 `WireLearnGraph` 引用 + blob 元数据，字节按 `blob_id` 懒回源。
- **永久图要求源节点长期在线**：若 `blob_id` 的字节只在 n0，n0 一旦永久故障，该图**不可再生**（抓取源可能已删）。
- 建议（不破坏不变量）：
  1. n0 对象目录做**磁盘冗余 + 定期快照/备份**，作为永久图的持久层；
  2. 运营可为高价值事件在**各节点各抓一份**（同一账号在每台抓取机各跑一次 → 各节点各自持有本地字节），这不违反「字节不跨节点」（字节是各自抓取的，不是联邦传的）；
  3. 若要求「一次入库、三节点字节冗余」，需**显式变更「字节不跨节点」不变量**（新增受控的密文字节复制通道），必须用户单独拍板（§7）。

---

## 4. 召回与组图发图（适配三层模型）

> v1.0 基线不变：**召回驱动自动配图、大脑零改动、零令牌**。`--tools ""`、`Provider.Complete`、桥接协议、提示词全部不动。三层模型只在**服务端召回层多加一步「按 event 聚合」**。

### 4.1 组图召回流程

```mermaid
sequenceDiagram
    participant U as 用户提问
    participant B as buildContext / learnSegment
    participant L as bot_learning_items (BM25)
    participant G as 关联层(三表 join)
    participant D as sendAnswer 裁决
    participant M as IM 发送 + outbox

    U->>B: 提问
    B->>L: BM25 TopK8 召回正文条目
    L-->>B: 命中 learning_item_id 集合 H
    B->>G: 由 H 查 posts → event_id 集合 E
    G->>G: 事件扩展：取 E 下全部兄弟 post（限 M 条/事件）
    G->>G: 汇总所有 post 的 active 图 blob_id
    G->>G: 按 (published_at, image_seq) 排序 + 按 blob_id 去重 + 截断到 N
    G-->>D: blob_id 有序列表（+本轮召回上下文）
    B->>D: 大脑纯文本回复（无图片感知）
    D->>D: 白名单 + 召回上下文双重校验（v1.0 §5.3）
    D->>M: 发 kind:text + N 条连续 kind:image
    M->>M: outbox 联邦；对端登记元数据 + 懒回源
```

### 4.2 事件扩展算法（关键：解决「只命中一条、漏掉同事件其他图」）

1. **锚定**：BM25 TopK 命中 `H = {learning_item_id}`（每个对应一条 post）。
2. **定事件**：`H → posts → E = {event_id}`（去重）。
3. **扩展**：对每个 `event_id ∈ E`，查该事件下**全部** `state='active'` 的 post（上限 `M` 条/事件，按相关度 + 时间取前 M，防爆炸）；这样「同一件事发了 5 次微博、每次 3 张图」的 15 张图全部进入候选。
4. **取图**：每个 post 查 `post_images(state='active')` → `blob_id` + `published_at` + `image_seq`。
5. **排序**：`ORDER BY published_at ASC, image_seq ASC`（时间正序还原事件经过；可配置为倒序）。
6. **去重**：按 `blob_id` 去重（同一张图跨帖只发一次，保留最早出现位置）。
7. **截断**：只保留前 `N` 张（九宫格建议 N=9，见 §7）。
8. **降级**：某 `blob_id` 懒回源失败 → 跳过该图、记日志，正文照发，**绝不让记忆空缺**（v1.0 §4.4 结构性兜底在永久保留下仍需保留，用于回源故障场景）。

### 4.3 发图执行与上限

- **不新增消息 kind**：IM 一条消息一张图，组图 = **连续发 N 条 `kind:image` 消息**；前端按现有 `kind==='image' && blob_id` 渲染，**零改动**（v1.0 不变量）。
- **上限三重**：每轮发图 ≤ N 张；每事件扩展 ≤ M 条 post；单次召回参与扩展的事件数 ≤ K（如 TopK8 命中的事件数）。防止「组图数量爆内存 / 刷屏」（新增风险 R17）。
- **鉴权**：每个 `blob_id` 必须通过「存在于关联表 + `bot_id` 匹配 + `state='active'` + 在本轮召回上下文内」四重校验（v1.0 §5.3），跨 bot 去重不越权。
- **限流/审计**：沿用 v1.0（每轮上限、谁触发/哪个 blob/哪个 bot 的审计日志）。

### 4.4 三节点联邦下正确组图

- 三张关联表都进 `WireLearnGraph` + 白名单 + `learn_graph_cursor`（§2.7）→ 各节点都有完整的 `event → post → image` 图。
- 用户消息落到哪个节点，就由**该节点**做事件扩展与发图；关联表完整 → 组图结果与节点无关。
- 若某节点缺失图片字节（远端行），按 `blob_id` 懒回源；永久图要求源节点在线（§3.5）。
- ⚠️ 若三节点升级不同步 / wire 未进白名单 → 关联表缺行 → **该节点组图少图或不组图**，这是 v1.1 最高优先级联调验证项（T05）。

### 4.5 大脑零改动如何保持

- 事件扩展是 `buildContext` 之后、**服务端基于关联表的纯查表聚合**，不产生任何文本提示词、不占用 1200/800 字符预算（图仅以短 `blob_id` 引用带出，v1.0 R12 不变）。
- 大脑输出仍是纯文本，根本不知道图片/事件图结构存在；基线无令牌 → 零伪造面、零 `no_hardcoded_prompt_test.go` 风险。
- 增强令牌方案（v1.0 §5.3 P1）仍可选，但 v1.1 **不启用**；三层模型下如需模型挑图，令牌指向的是 `blob_id`，同样走四重校验。

---

## 5. 任务分解更新（有序，含依赖）

> 沿用 v1.0 T01–T05 骨架，覆盖本轮新增。5 个任务，前端仍**零改动**（仅回归确认）。

| ID | 任务名 | 涉及模块 / 文件 | 依赖 | 优先级 |
|---|---|---|---|---|
| **T01** | 抓取器基础设施与调度骨架 | 抓取程序目录 + 依赖声明（HTTP/DOM/浏览器CLI封装）+ 配置（uid 列表、cron 时点 03:00、overlap、限速、state 路径）+ OpenRC `init.d/dangerous-scrape` + cronie 条目 + 状态文件 schema + JSONL/内容寻址目录骨架 | 无 | P0 |
| **T02** | 抓取程序主体（全量+增量+去重+图片） | 首次全量/每日增量判定 + mid 游标 checkpoint + 翻页限速退避 + 微博解析/正文压缩(≤4000) + 图片下载(Referer/重试/缩放/sha256 一致) + JSONL 落盘 + 调用文字现成入口与新增图片入库 API（含 `event_hint` 聚类信号） | T01 | P0 |
| **T03** | 服务端数据层：三层关联 + 永久保留 + 联邦 | 迁移 `bot_learning_events`/`bot_learning_posts`/`bot_learning_post_images`；演进 `bot_learning_images`；`image_blobs` 加 `permanent` + `ExpiredBlobs` 加 `AND NOT permanent` + 索引；新 AAD `learnevt:`/`learnpost:`/`learnimg:`；入库 API 扩展 `Permanent` + 事件/微博/关联写入；`WireLearnGraph` + 白名单 + `learn_graph_cursor` + 三节点升级 | T01 | P0 |
| **T04** | 召回与组图发图裁决 | `service.go` 的 `buildContext`/`learnSegment` 后加「按 event 聚合」（扩展/排序/去重/截断/降级）+ `sendAnswer` 基线召回驱动发 N 条 `kind:image`（四重校验 + 上限 + 审计）；`Provider.Complete`/`brain.js` 纯文本不改；去掉 v1.0 pin 续期任务 | T03 | P0 |
| **T05** | 联调 / 灰度 / 回滚 / 运维 | dev 单机端到端（全量→增量→三层入库→组图→联邦）；prod 三节点白名单/KEK 校验 + 同时升级 + 组图一致性验证；前端零改动回归；容量监控告警（永久图增长、回源记账）；回滚预案（关配图开关、撤 permanent、drop 新表、抓取程序停服） | T02, T04 | P1 |

```mermaid
graph LR
    T01 --> T02
    T01 --> T03
    T03 --> T04
    T02 --> T05
    T04 --> T05
```

---

## 6. 风险清单更新

> 相对 v1.0 12 条：**删除 R8**（用户明确不考虑版权）；**改写 R1**（30 天矛盾 → 永久保留容量）；保留 R2–R7、R9–R12；**新增 R13–R18**。

| # | 风险 | 触发点 | 缓解 |
|---|---|---|---|
| R1′ | **永久图导致对象存储无限增长**（原 R1 改写） | 每天增量 + 永久不删 | 内容去重 + 入库缩放 + 容量监控告警 + 可撤销通道（§3.4）；提示运维预算 |
| R2 | KEK 三节点一致 | 新表密文解不开 | 升级前核对三节点 KEK；同步后解码抽检 |
| R3 | AAD 不可复用 | 跨表密文置换 | 强制 `learnevt:`/`learnpost:`/`learnimg:`；CI 守卫 |
| R4 | 零内置提示词守卫 | 事件聚类若塞进服务端 | LLM 聚类只在外部程序；服务端零提示词文本 |
| R5 | 联邦白名单 v0.61.0 教训 | 新 wire 未进白名单被静默丢弃 | `WireLearnGraph` 进白名单 + 三节点同时升级 + 一致性验证 |
| R6 | `home_node=0` 回源 | 回复节点无字节 | 按 `blob_id` 懒回源 + replicator + 回源失败降级 |
| R7 | 不可信输入伪造 | 增强令牌被注入 | v1.1 不启用令牌（基线召回驱动）；保留四重校验 |
| R8 | ~~微博版权/肖像权~~ | — | **移除**（用户明确不考虑）；`author_cipher` 降级为可选元数据，非合规门槛 |
| R9 | `body_chars ≤ 4000` | 长微文 | 抓取侧压缩要点，超长截断 |
| R10 | **反爬/封号**（全量放大） | 首次全量 + 每日高频 | 限速 3–8s + 退避 + 登录态隔离 + 失败告警；抓取程序与主服务解耦 |
| R11 | `blob_id` 越权 | 内容去重跨 bot 共享 blob | 四重校验必须校验本 bot 名下 active 关联行，不只看 blob 存在 |
| R12 | 召回预算挤占 | 图片元数据进 prompt | 图仅以短 `blob_id` 引用；事件摘要默认不进 BM25（§2.3） |
| **R13** | **首次全量规模冲击** | 某人全部历史微博 × 多图，瞬时入库/带宽/磁盘压力 | 全量设时间下界/条数上限（§7）+ 分批 checkpoint + 限速；灰度先小账号 |
| **R14** | **事件聚类错判** | 话题/时间窗把无关微博归为一事件 → 成组召回错图 | 运营确认 `event_id`；聚类只作候选；`revoked` 可拆事件；P1 再上 LLM 辅助 |
| **R15** | **三层联邦一致性** | 新表/wire 缺行 → 对端组图少图/不组图 | T05 重点验证白名单 + 三节点同时升级 + 组图结果跨节点比对 |
| **R16** | **永久图源节点单点** | n0 永久故障 → 字节不可再生 | n0 磁盘冗余+快照；高价值事件各节点各自抓取；如需字节冗余另拍板（§7） |
| **R17** | **组图数量爆内存/刷屏** | 事件扩展后一次命中几十张图 | 三重上限 N/M/K + 截断 + 去重 + 降级；N 建议 9 |
| **R18** | **回源记账长期占位** | 永久远端图 `expires_at` 远景占槽 | P1 复核 0047 记账/淘汰逻辑；监控记账表规模 |

---

## 7. 待用户拍板（少量，其余沿用 v1.0 §9）

| # | 问题 | 影响 | 建议默认值 |
|---|---|---|---|
| 1 | **抓哪个微博账号 / UID**？是否需要登录态 Cookie？ | 决定抓取范围与反爬策略；全量规模 | 先给 1 个 UID 灰度 |
| 2 | **每天几点抓**、时区？ | cron 时点 | 03:00（Asia/Shanghai） |
| 3 | **全量抓取边界**：真的无限历史，还是设时间下界/最大条数？ | 直接决定 R13 规模与首日耗时 | 近 2 年 / 上限 5000 条 |
| 4 | **一组最多发几张图 N**？事件最多扩展几条微博 M？ | R17 上限与体验 | N=9（九宫格）、M=10 |
| 5 | **事件界定规则**：话题标签 / 时间窗+相似度 / LLM 聚类 / 运营手工确认？ | R14 关联准确性 | 话题+时间窗候选 + 运营确认 |
| 6 | **永久图片字节是否多节点各存一份**？（会触及「字节不跨节点」不变量） | R16 单点风险 | 默认不跨节点 + n0 备份；如需冗余须显式变更不变量 |
| 7 | **抓取程序语言/浏览器 CLI**：Python 还是 Node？现成 CLI 是哪个？ | T01 依赖声明（v1.0 待明确 #5 仍未答） | 按现成 CLI 定 |
| 8 | `source` 枚举新增 `'scrape'` 还是复用 `'cli'`？（现 CHECK 仅 4 值） | 需一次迁移改 CHECK | 新增 `'scrape'`（溯源清晰） |

> 其余（审计留存期限、来源/图注元数据联邦是否全量同步等）沿用 v1.0 §9，未被本轮决策推翻。

---

> **交付说明**：本文为 v1.0 的增量细化，供主理人汇总。实施按 T01→T04 推进、T05 收尾，前端零改动；任何改动必须守住开头「不变量清单」，尤其 v0.61.0 联邦白名单与永久保留的 cleaner 豁免。
