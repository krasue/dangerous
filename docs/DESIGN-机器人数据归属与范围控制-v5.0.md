# DESIGN｜机器人数据归属与召回范围控制方案 v5.0

> **项目**：「危险」（dangerous）IM · Go + PG17 + React · 三节点联邦
> **当前版本**：v0.61.0
> **文档性质**：架构方案（**本轮不写实现代码**，仅给出表结构示意 / SQL WHERE 示意 / 配置示例 / 接口签名）
> **作者**：架构师 高见远（software-architect）
> **状态**：待用户拍板（第 2 节产品歧义为第一阻塞项）
> **事实基线**：所有引用路径 + 行号均于 2026-11-18 在 `dangerous-src` 实仓逐条核对，未推翻、未臆测。

---

## 目录

- [1. 一句话结论 + 两个关键区分](#1-一句话结论--两个关键区分)
- [2. 【最重要·产品歧义澄清】一源一 bot 还是多源一 bot](#2-最重要产品歧义澄清一源一-bot-还是多源一-bot)
- [3. 端到端原理讲解：机器人如何知道在哪调用她的数据](#3-端到端原理讲解机器人如何知道在哪调用她的数据)
- [4. 范围控制方案（甲 / 乙两套）](#4-范围控制方案甲--乙两套)
- [5. 范围控制的另一层：抓取端"指定范围"如何闭环](#5-范围控制的另一层抓取端指定范围如何闭环)
- [6. 修改点清单（本轮核心交付）](#6-修改点清单本轮核心交付)
- [7. 风险与坑](#7-风险与坑)
- [8. 分期落地 + 验收清单](#8-分期落地--验收清单)
- [9. 待用户拍板项（按阻塞排序）](#9-待用户拍板项按阻塞排序)

---

## 1. 一句话结论 + 两个关键区分

### 1.1 一句话回答用户的问题

> **机器人靠 `bot_id`（=`accounts.id`）定位自己的数据：每条知识入库时由调用方显式写入 `bot_id`，召回时唯一的运行时读路径 `PickCandidates` 用 `WHERE bot_id = $1` 四条件过滤，所以机器人 A 绝不会读到机器人 B 的知识——这件事现在已经很严密，不用改。**

### 1.2 两个关键区分（这两件事不在同一层，务必分开看）

| 区分 | 问题 | 现状 | 是否需要改造 |
|---|---|---|---|
| **① 机器人不会串味**（"我的数据 vs 别人的数据"） | 机器人 A 会不会读到机器人 B / 全库的知识？ | **已严密**。`bot_id` 隔离 + `PickCandidates` 四条件 + 联邦全量复制但读路径按 bot_id 排除，A 读不到 B | **不用改**（只需守住"新增读路径必须带 bot_id"） |
| **② "只读指定范围"**（"我这个桶里，只读我指定的那几个来源"） | 一个 bot 的知识库内，能否按"哪个微博号 / 哪个新闻源"收窄召回？ | **表达不了**。现有 `source`/`kind` 只标记"内容由谁产生"（cli/admin/extract/chat），不标记"来自哪个号"，且**都不进召回 WHERE** | **取决于第 2 节的模型选择**：模型甲几乎零改造；模型乙需新增"来源订阅 + 召回过滤" |

**一句话点破层次差异**：

> `bot_id` 解决的是**"桶与桶之间不串"**（一个 bot 一个桶，桶间严密封锁）；用户要的"只读指定范围"在**桶内**——现状是**"一个桶内所有 active 条目全量混合参与 BM25"**，桶内没有"来源"这个维度。所以"不串味"和"只读指定范围"是两个不同层次的问题：**前者已解决，后者要先拍板数据模型才谈得上改**。

### 1.3 支撑结论的硬事实（带路径 + 行号）

| # | 事实 | 证据 |
|---|---|---|
| A1 | 隔离键 = `bot_id` = `accounts.id`，不是独立 bots 表 ID；`account_kind='bot'` 区分机器人 | `migrations/0041_bot_learning.sql:89` `bot_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE`；三张配置表 `bot_profiles`(0018:24)/`bot_model_slots`(0018:53)/`bot_personas`(0039:54) 均以 accounts.id 为身份 |
| A2 | 全球 ID = `(node<<43)|local_seq`，联邦副本沿用源 id（三节点同一 bot 的 id 一致） | `0041_bot_learning.sql:86`；`fedsync/learning.go:314-317` 号段校验 |
| A3 | 一条知识入库时 `bot_id` 由调用方显式传入 | 管理端 API 路径 `{id}`：`httpapi/bot_learning.go:169 pathBotID(r)`；CLI：`dangerous.mjs:2221+` 经 `/admin/bots/${bot.id}/learning`；extract：`extract_run.go:181` 用当前回话 `target.ID`。**不从登录态推导** |
| A4 | 召回隔离靠唯一运行时读路径 `PickCandidates`，四条件齐全 | `bot/learn/store.go:618-624`：`WHERE bot_id=$1 AND scope=$2 AND state='active' AND owner_user_id IS NOT DISTINCT FROM $3::bigint ORDER BY created_at DESC, id DESC LIMIT $4` |
| A5 | `buildContext→buildSystemSegment→learnSegment` 三段全传 `target.ID` | `bot/service.go:989 buildSystemSegment` → `:1008/:1012 learnSegment(target.ID,...)` → `:1025-1026 PickCandidates(ctx, botID, ...)`；群聊被@/私聊对端决定 target.ID（`bot/service.go:434-558`） |
| A6 | `owner_user_id` 让"记忆按发送者隔离"（scope=user），知识恒 NULL | `bot/learn/store.go:610-613, 621`；`0041:93-94`；记忆主人由 `memoryOwner(senderID)` 推导（`bot/service.go:1042`） |
| A7 | 有交叉隔离测试 | `bot/learn/store_pg_test.go:450-488` |
| B1 | `source` 只标记"内容由谁产生"，不标记来源号；`kind` 同理；二者都不进召回 WHERE | `0041:96,106` CHECK 枚举；`types.go:95-101` `Valid()`；全仓无任何按 source/kind/tag 过滤召回的代码 |
| B2 | `bot_learning_items` 无 author / external_id / source_id / 订阅字段 | `0041_bot_learning.sql` 全表列定义 |
| B3 | 唯一"范围"在抓取侧本地配置 | `skills/dangerous-content/config.example.json:17-33` `scrape.targets` + `official_uids`/`whitelist_uids`；`content.mjs:959-963` POST `/admin/bots/{bot_id}/learning` body `source:'scrape'`。**服务端不知道订阅关系** |
| B4 | v4.0 规划无"bot↔来源订阅"映射；`scrape` 改造全部未完成 | `skills/dangerous-content/references/ingest-api.md:113-133` §6 清单全为 `- [ ]`；source CHECK 目前不接受 scrape |
| C1 | 学习条目联邦全量复制，按 fed_seq 增量，不过滤 | `fedsync/learning.go:31-43`；`store/bot_learning_fed.go:296-316 upsertRemoteLearningItemSQL` |
| C2 | 新增字段/wire 必须三处同改 | ① DB CHECK/列 ② Go 枚举 `Valid()`（`types.go:95-101`）③ 联邦 `validateRemoteLearningItem`（`fedsync/learning.go:310-379`）+ `WireLearningItem`（`federation/wire.go:766-790`）+ upsert（`store/bot_learning_fed.go:296-316`）。v0.61.0 因协议白名单漏 `codebuddy_cli` 导致 n1/n2 机器人配置全空 |
| C3 | 零内置提示词守卫 + 联邦接线守卫 | `bot/no_hardcoded_prompt_test.go`；`replication_wiring_test.go`；`upload_digest_guard_test.go`（`ingest-api.md:132-133`） |
| D1 | 已有两个"喂机器人" automation 先例，抓取范围写在各自 prompt/config 里，无服务端订阅 | `06b7ab27…`（苍井空动态·每日08:00）、`b8d52e1c…`（<BOT_ACCOUNT>动态·每日18:00）；范式：一手优先 / 来源+日期标注 / 真实性铁律 / sha 去重 / 失败如实记录 / 剔除同名污染 |

> **架构权衡说明（非缺陷）**：`home_node` **不参与召回过滤**——本地副本也要能用，节点归属不能当内容范围。联邦全量复制把全部条目复制到每节点同表共存，隔离担子全压在读路径 `WHERE bot_id=$1` 上。**后果**：任何新增读路径漏写 `bot_id` 就会串味（见第 7 节风险 R1）。

---

## 2. 【最重要·产品歧义澄清】一源一 bot 还是多源一 bot

> **这一节决定后面全部设计，必须先由用户拍板。** 用户原话"抓很多人的微博 / 很多新闻官方微博"存在两种截然不同的数据归属模型，二者改造量相差一个数量级。

### 2.1 摆出两种模型

#### 模型甲：「一个人物 / 一个来源 = 一个机器人」

- <BOT_ACCOUNT>微博 → 喂「<BOT_ACCOUNT>机器人」；苍井空微博 → 喂「苍井空机器人」；新闻官方号 → 喂某个「新闻机器人」。
- **数据归属**：每个 `bot_id` 一个桶，桶里只装指定来源的内容。
- **召回效果**：用户私聊/@某机器人 → target.ID → `WHERE bot_id=$1` → 天然只读到该来源内容。
- **关键结论**：**这种模型下，现有 `bot_id` 隔离已经天然满足"只读指定范围"**——抓的时候按目标指定 `bot_id` 入库即可，几乎零服务端改造。
- **改造量**：只需 ① v4.0 §6 的 `source=scrape` 遗留改造（本来就要做）+ ② 抓取 config 里每个 target 绑定 `bot_id`。**不需要新增任何服务端字段、不需要订阅表、不需要碰召回 SQL**。

```
scrape.targets:                        入库结果:
  weibo:<BOT_ACCOUNT>UID  ──bot_id──▶  <BOT_ACCOUNT>机器人桶   ──召回──▶ 只读到<BOT_ACCOUNT>内容
  weibo:苍井空UID  ──bot_id──▶  苍井空机器人桶   ──召回──▶ 只读到苍井空内容
  news:娱乐频道    ──bot_id──▶  新闻机器人桶     ──召回──▶ 只读到新闻内容
```

#### 模型乙：「多个来源喂一个机器人」

- 一个「娱乐资讯机器人」同时读<BOT_ACCOUNT> + 苍井空 + 多家新闻官方号，且要能控制"它此刻只读其中某几个"。
- **数据归属**：一个 `bot_id` 桶里混装多个来源的内容，需要在桶内按来源收窄。
- **召回效果**：需要在 `PickCandidates` 中增加来源维度过滤。
- **关键结论**：**这种才需要新增"bot↔来源订阅多对多映射 + 召回按来源过滤"**。
- **改造量**：新增 `source_key` 字段 + 订阅表（或 JSONB）+ 召回 SQL 加条件 + 联邦三处同改 + 抓取端 manifest 记录来源标识。

```
scrape.targets:                              入库结果:                     召回时:
  weibo:<BOT_ACCOUNT>UID ─┐                    ┌─ source_key=weibo:<BOT_ACCOUNT>UID ┐   订阅白名单=[<BOT_ACCOUNT>,新闻] 
  weibo:苍井空UID ─┼─bot_id──▶ 娱乐机器人桶 ├─ source_key=weibo:苍井空UID ┤   → WHERE source_key = ANY(白名单)
  news:娱乐频道   ─┘                    └─ source_key=news:娱乐频道 ─┘   → 苍井空内容被挡在召回外
```

### 2.2 推荐与兼容演进设计

**推荐：先按模型甲落地。** 理由：

1. 用户举例都是"某某机器人"（<BOT_ACCOUNT>机器人、苍井空机器人），语义天然是"一源一 bot"。
2. 甲改动面极小，语义清晰，几乎零服务端风险，不触碰联邦 wire（避开 v0.61.0 那类事故）。
3. 乙的所有能力都可以**后加**，不需要推翻甲的表结构——只要甲在入库时**顺便记下来源标识**（见下）。

**兼容演进（甲的表结构如何为乙留口子）**——关键在于"现在存、暂不用"：

| 现在（甲）就做、但暂不参与召回的事 | 将来（乙）解锁时复用 |
|---|---|
| 抓取 config 每个 target 增加 `source_key`（如 `weibo:<uid>` / `news:<channel>`），入库时随 body 一起带上来 | 直接成为乙的召回过滤键 |
| `bot_learning_items` 新增可空列 `source_key TEXT`（**甲阶段只写入、召回 WHERE 不读它**，`nil` = 不过滤） | 乙阶段 `PickCandidates` 加 `AND source_key = ANY($5)` 即可，老数据 NULL 保持"不过滤"兼容 |
| 抓取端 manifest 记录 `target↔bot_id↔source_key` 三元绑定 | 直接成为乙的订阅关系雏形（可提升为正式订阅表） |

> **这样做的好处**：甲的改造只多写一个可空字段，**不增加召回风险、不破坏联邦**（可空字段在 wire 里 `omitempty`，老节点忽略即可）；一旦用户将来改主意要乙，字段和数据都已就位，只差"订阅配置 + 一行 WHERE"。**代价**：甲阶段多一次联邦 wire 变更（见第 6 节标注），需三处同改。

> **是否需要现在就加 `source_key` 字段存在取舍**：若用户明确长期只会是甲，可完全不加字段（连联邦都不用碰）；若未来可能转乙，建议现在就加可空列（一次性付联邦改造成本）。这一取舍列入第 9 节待拍板项 P4。

### 2.3 需要用户拍板的问题（第一阻塞）

> **你抓的"很多人 / 新闻官方号"，是——**
> - **【甲】每个源对应一个独立机器人**（<BOT_ACCOUNT>微博→<BOT_ACCOUNT>机器人，苍井空微博→苍井空机器人，新闻号→新闻机器人）？
> - **【乙】多个源喂给同一个机器人**（一个"娱乐资讯机器人"读所有源，且能控制它此刻只读其中几个）？
>
> **请回答"甲"或"乙"**（或给出具体场景），这是后续所有设计与改造的前置条件。

---

## 3. 端到端原理讲解：机器人如何知道在哪调用她的数据

### 3.1 全链路时序图（回答"机器人如何知道在哪调用她的数据"）

```mermaid
sequenceDiagram
    autonumber
    participant Op as 运营/抓取端
    participant API as httpapi<br/>bot_learning.go
    participant Store as bot/learn<br/>store.go
    participant DB as PG17<br/>bot_learning_items
    participant User as 用户
    participant BotSvc as bot<br/>service.go
    participant Brain as LLM 大脑

    Note over Op,DB: 阶段一：入库（bot_id 由调用方显式指定）
    Op->>API: POST /admin/bots/{id}/learning<br/>body {scope,kind,source:'scrape',...}
    Note right of API: pathBotID(r) 取路径 {id}<br/>httpapi/bot_learning.go:169<br/>withAdmin + botExists 校验（无归属校验）
    API->>API: learningSource 校验枚举<br/>bot_learning.go:139-151
    API->>Store: Create(bot_id=pathBotID,...)
    Note right of Store: store.go 入库<br/>bot_id 显式写入
    Store->>DB: INSERT bot_learning_items<br/>bot_id=$N, scope, state='active'
    Note right of DB: bot_id FK→accounts.id<br/>0041:89<br/>全球ID=(node<<43)|seq

    Note over User,Brain: 阶段二：召回（大脑零工具，后台自动）
    User->>BotSvc: 私聊 / 群聊@某机器人
    Note right of BotSvc: 解析 target.ID<br/>bot/service.go:434-558<br/>（私聊对端 / 群聊被@者）
    BotSvc->>BotSvc: buildContext(ev, target)<br/>bot/service.go:891
    BotSvc->>BotSvc: buildSystemSegment(target.ID,...)<br/>bot/service.go:989,1008,1012
    BotSvc->>BotSvc: learnSegment(ctx, target.ID, scope,...)<br/>bot/service.go:1025-1026
    BotSvc->>Store: PickCandidates(ctx, botID=target.ID,<br/>scope, owner, 400)
    Note right of Store: 唯一运行时读路径<br/>store.go:603-624
    Store->>DB: SELECT ... WHERE bot_id=$1<br/>AND scope=$2 AND state='active'<br/>AND owner_user_id IS NOT DISTINCT FROM $3<br/>ORDER BY created_at DESC,id DESC LIMIT $4
    DB-->>Store: 该 bot 的 active 候选（≤400）
    Note right of Store: 逐条 decrypt<br/>失败跳过并告警 store.go:639-649
    Store-->>BotSvc: []Item
    BotSvc->>BotSvc: learn.BuildSegment(items, query, budget)<br/>bot/service.go:1034（BM25 0.7/0.2/0.1）
    BotSvc->>Brain: system 段注入（角色卡+知识块+记忆块）
    Note right of Brain: 零工具调用<br/>知识/记忆由后台自动召回注入<br/>无内置提示词（有守卫测试）
    Brain-->>User: 回答
```

### 3.2 关键环节逐条说明

| 环节 | 做什么 | 路径 + 行号 | 强调点 |
|---|---|---|---|
| ① 抓取指定目标 | config 里写要抓哪些号（**当前仅本地配置**） | `config.example.json:17-33` | 甲模型下这里要绑定 `bot_id` |
| ② API 取 bot_id | 从 URL 路径 `{id}` 取，不从登录态推导 | `httpapi/bot_learning.go:169` | 任何管理员可给任意 bot 灌（授权粗粒度，非串味漏洞） |
| ③ 枚举校验 | `learningSource` 校验 source 合法 | `httpapi/bot_learning.go:139-151` | 当前拒绝 `scrape`（B4 遗留） |
| ④ 入库 | `bot_id` 显式写入行 | `bot/learn/store.go` Create 路径 | 联邦全量复制到三节点同表（C1） |
| ⑤ 解析 target.ID | 私聊对端 / 群聊被@者 | `bot/service.go:434-558` | 决定"这条消息要找哪个机器人" |
| ⑥ 三段传递 | `buildContext→buildSystemSegment→learnSegment` 全传 `target.ID` | `bot/service.go:891,989,1008,1012,1025` | ID 一路传到 SQL 参数 |
| ⑦ 唯一召回读路径 | 四条件 SQL | `bot/learn/store.go:618-624` | **A 读不到 B 的根本保证** |
| ⑧ BM25 召回 | 0.7 语义 / 0.2 关键词 / 0.1 置信度 | `learn/bm25.go`；`bot/service.go:1034` | 桶内全量混合参与（B1，无来源维度） |
| ⑨ 注入 prompt | 角色卡 + 知识块 + 记忆块 | `bot/service.go:989-1019` | **大脑零工具、零内置提示词**（守卫 `no_hardcoded_prompt_test.go`） |

### 3.3 三节点联邦下的定位一致性

```mermaid
graph LR
    subgraph 节点1
        T1[bot_learning_items<br/>全量副本]
    end
    subgraph 节点2
        T2[bot_learning_items<br/>全量副本]
    end
    subgraph 节点3
        T3[bot_learning_items<br/>全量副本]
    end
    SRC[(源端写入<br/>bot_id=B, id=G)] -->|fed_seq 增量<br/>全量复制不过滤| T1
    SRC -->|同 id 复制| T2
    SRC -->|同 id 复制| T3
    T1 -.召回 WHERE<br/>bot_id=B.-> R1[只命 B 的条目]
    T2 -.召回 WHERE<br/>bot_id=B.-> R2[只命 B 的条目]
    T3 -.召回 WHERE<br/>bot_id=B.-> R3[只命 B 的条目]
```

> 联邦虽把全部条目复制到每节点同表共存，但**召回 `WHERE bot_id=$1` 排除其他 bot**。`home_node` 不参与过滤——本地副本也要能用。隔离担子全压在读路径，这是有意的架构权衡。

---

## 4. 范围控制方案（甲 / 乙两套）

### 4.1 甲方案：bot_id 隔离即范围（推荐先做）

**核心思想**："指定范围" = 控制**"抓谁、灌给哪个 bot"**。不入库的天然读不到。

| 项 | 设计 |
|---|---|
| 抓取 config | `scrape.targets` 每条绑定 `bot_id`。示意：见下方配置示例 |
| 入库 | 按 target 指定的 `bot_id` 灌入对应 bot 桶（API 路径 `{id}` 已经是按 bot 灌，无需改接口） |
| 召回 | **完全不动** `PickCandidates`，`WHERE bot_id=$1` 天然收窄到该来源 |
| 服务端字段 | **不新增**（若采纳兼容演进，可加可空 `source_key` 只写不读） |
| 订阅表 | 不需要 |
| 联邦 | 若不加字段，**完全不碰 wire**；若加可空 `source_key`，需三处同改（见 4.4） |

**配置示例（甲，仅示意，非实现代码）**：

```json
{
  "scrape": {
    "targets": [
      { "source_key": "weibo:<BOT_ACCOUNT>UID", "bot_id": "1234567890123456789", "home_url": "...", "source_type": "weibo" },
      { "source_key": "weibo:苍井空UID", "bot_id": "2234567890123456789", "home_url": "...", "source_type": "weibo" },
      { "source_key": "news:娱乐频道",   "bot_id": "3234567890123456789", "home_url": "...", "source_type": "news" }
    ]
  }
}
```

> 甲模型下 "只读指定范围" 的语义由**抓取时绑定**保证：<BOT_ACCOUNT>的内容只会进<BOT_ACCOUNT>机器人桶，用户@<BOT_ACCOUNT>机器人时 `WHERE bot_id=$1` 只读到<BOT_ACCOUNT>内容。**服务端无需知道"订阅关系"**。

### 4.2 乙方案：bot 内来源过滤（用户拍板乙才做）

**核心思想**：一个 bot 桶内混装多来源，召回时按订阅白名单收窄。

#### 4.2.1 数据模型改造

**条目加 `source_key`**（表结构示意，非完整 DDL）：

```
bot_learning_items 新增列:
  source_key TEXT NULL          -- 形如 'weibo:<uid>' / 'news:<channel>'
  -- 约束建议：形如 ^(weibo|news|...):[A-Za-z0-9_-]+$（GiST/BTREE 索引友好）
  -- 甲模型/老数据为 NULL
```

**订阅关系二选一**：

| 方案 | 表结构示意 | 优点 | 缺点 | 推荐 |
|---|---|---|---|---|
| **新增多对多表 `bot_learning_sources`** | `(bot_id, source_key, enabled, label, created_at)` PK(bot_id, source_key)，bot_id FK→accounts.id | 结构化、可审计、可加标签/启停、便于管理端 CRUD、联邦可单独处理 | 多一张表、多一套接口 | ✅ **推荐** |
| `bot_profiles` 加 JSONB `allowed_sources` | `allowed_sources JSONB NOT NULL DEFAULT '[]'` | 改动小、随 profile 走 | 无法加约束/索引、查询需展开 JSONB、联邦 profile 同步口径不一致、审计弱 | 不推荐 |

> **推荐新建 `bot_learning_sources` 多对多表**：与现有"bot 配置三表都以 accounts.id 为身份"的风格一致；`source_key` 可索引；订阅本身就是需要联邦或本地管理的实体，独立表比塞 JSONB 清晰。

#### 4.2.2 召回改造（SQL WHERE 示意，非实现代码）

```
现有 PickCandidates WHERE（store.go:620-621）:
  WHERE bot_id = $1 AND scope = $2 AND state = 'active'
    AND owner_user_id IS NOT DISTINCT FROM $3::bigint
  ORDER BY created_at DESC, id DESC LIMIT $4

乙模型增加一条（示意）:
  WHERE bot_id = $1 AND scope = $2 AND state = 'active'
    AND owner_user_id IS NOT DISTINCT FROM $3::bigint
    AND ( $5::text[] IS NULL OR source_key = ANY($5) )   -- $5=订阅白名单
  ORDER BY created_at DESC, id DESC LIMIT $4
```

**判定规则（关键兼容口径）**：

| `$5`（sourceKeys） | 行为 | 场景 |
|---|---|---|
| `nil` / 空数组 | **不过滤**（保持现状，全桶召回） | 老数据兼容 / 甲模型 bot 无订阅 / 未配置订阅的 bot |
| 非空数组 | 只召回 `source_key` 命中的条目 | 乙模型 bot 配了订阅 |

> **`nil=不过滤` 是兼容生命线**：老 bot 没配订阅时行为完全不变；甲模型 bot 即使加了 `source_key` 字段也不受影响。

#### 4.2.3 订阅推导链路

```
bot/service.go buildSystemSegment(target.ID,...)
   → 查 bot_learning_sources 得 allowed sourceKeys（如 [weibo:甲, news:乙]）
   → learnSegment(..., sourceKeys) 
   → PickCandidates(..., sourceKeys=$5)
   → WHERE ... AND source_key = ANY($5)
```

> **注意**：订阅查询必须**和召回同 bot_id**，否则会出现"用 A 的订阅去过滤 B 的召回"这类新串味（见风险 R9）。

### 4.3 甲乙方案对比表

| 维度 | 甲方案（bot_id 隔离即范围） | 乙方案（bot 内来源过滤） |
|---|---|---|
| **改动面** | 抓取 config 绑定 bot_id + v4.0 §6 遗留；服务端几乎不动 | 新增列 + 订阅表 + 召回 WHERE + API + 联邦三处同改 + 抓取 manifest |
| **满足"只读指定范围"程度** | ✅ 完全满足"一源一 bot"语义；❌ 无法在 bot 内细分 | ✅ 可精确到"某 bot 此刻只读某几个源" |
| **联邦复杂度** | 不加字段则零；加可空 `source_key` 需三处同改 | 高：`source_key` 进 wire + validate + upsert；订阅表是否联邦需决策 |
| **召回风险** | 极低（不动读路径） | 中（改唯一读路径，`nil` 口径必须守住） |
| **运维成本** | 低：抓取配置即范围 | 中：要维护订阅表 + 来源标识规范 |
| **适用模型** | 每个源一个独立机器人（用户举例的默认情形） | 多源汇聚单机器人且需动态收窄 |
| **推荐度** | ✅ **先做** | 仅在用户明确拍板乙后做 |

### 4.4 关于"是否现在就加 source_key 字段"的联邦影响

- **甲方案不加字段**：完全不碰联邦 wire，零 v0.61.0 类风险。
- **甲方案加可空 `source_key`（只为乙留口子）**：需三处同改（DB 列 / 无 Go 枚举因为可空文本 / `WireLearningItem` 加 `SourceKey string json:"source_key,omitempty"` + `validateRemoteLearningItem`（长度/格式校验）+ `upsertRemoteLearningItemSQL` 17→18 列）。老节点收到带 `source_key` 的 wire 因 `omitempty`/兼容性忽略即可，但**升级窗口内需三节点同时升级**（见第 8 节）。

---

## 5. 范围控制的另一层：抓取端"指定范围"如何闭环

> 呼应事实组 B/D。即便模型甲，也要防止"抓了一堆但灌错 bot"——服务端不会替你校验"这个源该不该进这个 bot"。

### 5.1 现状问题

| 现状 | 后果 |
|---|---|
| 抓取范围写在 config 的 `scrape.targets` 里（本地配置），服务端不知道订阅关系 | 配置改错 / 手滑，内容灌到错误 bot，服务端无感知 |
| 两个 automation 把抓取范围写在各自 prompt 里（苍井空/<BOT_ACCOUNT>） | 范围不可审计、不可复用、改范围要改 prompt |
| `content.mjs:959-963` POST body 只有 `source:'scrape'`，无来源唯一标识 | 服务端无法区分"同一内容来自哪个源" |
| 去重键是 `body_sha256`（0041:102），不含来源 | 甲模型下不同 bot 各自去重没问题（bot_id 参与唯一键）；乙模型下同内容多源可能互相顶掉 |

### 5.2 闭环设计（甲阶段就要做）

**(1) targets ↔ bot_id ↔ source_key 三元绑定表（本地 manifest）**

在抓取侧 config 里显式化绑定（甲模型即"订阅关系"的雏形）：

```
每个 target:
  source_key : 'weibo:<uid>' / 'news:<channel>'   # 来源唯一标识
  bot_id     : 目标机器人 accounts.id              # 灌给谁
  home_url   : 抓取入口
  enabled    : true/false                          # 启停
```

**(2) 入库时的目标校验**

- 抓取端 POST 时 body 携带 `source_key`（甲阶段服务端可忽略，仅落库；乙阶段参与过滤）。
- 管理端 `handleAdminLearningCreate` 对 `source='scrape'` 增加 `external_id` / `source_key` 必填校验（这本来就是 v4.0 §6 `ingest-api.md:125` 的遗留要求）。
- **bot_id 归属校验**：现有只有 `withAdmin + botExists`（任何管理员可给任意 bot 灌）。要不要加"来源↔bot 绑定校验"列入第 9 节 P5——甲的绑定关系在抓取端，服务端若不存订阅就无法校验；乙模型有了订阅表后可校验。

**(3) 去重键是否含 source_key**

| 模型 | 去重键现状 | 建议 |
|---|---|---|
| 甲 | `bot_learning_bot_uniq`（bot_id + scope + body_sha256 类） | **不动**。不同 bot 各自去重，语义正确 |
| 乙 | 同上 | 需评估：若"同一条<BOT_ACCOUNT>新闻"从两个新闻源抓到，`body_sha256` 相同会互相顶掉。可考虑去重键纳入 `source_key`，但这会碰唯一约束 + 联邦去重口径，**列为乙模型的专项议题**（风险 R10） |

**(4) 现有两个 automation 的订阅关系是否显式化**

> **本次要不要把订阅关系显式化**：建议**是**——把两个 automation prompt 里写死的"抓苍井空 / 抓<BOT_ACCOUNT> + 喂哪个机器人"抽成 config 的三元绑定（source_key + bot_id），让 automation 读 config 而非 prompt 硬编码。这样甲的"指定范围"就有单一事实来源（single source of truth），不再分散在 prompt / config / 脚本三处。此项为**抓取侧重构，不改服务端**。

---

## 6. 修改点清单（本轮核心交付）

> **图例**：
> - `【必改-甲】` = v4.0 §6 遗留 + 甲模型范围控制，**无论甲乙都要做**
> - `【仅乙】` = 只有用户拍板模型乙才做
> - `【可选-兼容】` = 为甲切乙留口子，用户拍板后再定
> - `【不用改】` = 明确不需要动
> - `� Federation×3` = 需走联邦三处同改（DB / Go 枚举或 wire / validate+upsert）

### 6.1 服务端 Go / DB

| # | 文件路径 | 函数 / 位置 | 改什么 | 为什么 | 分类 | 联邦 |
|---|---|---|---|---|---|---|
| 1 | `server/internal/store/migrations/0041_bot_learning.sql`（或新建 `XXXX_scrape_source.sql`） | `source` CHECK，L106 | `CHECK (source IN ('cli','admin','extract','chat'))` → 增加 `'scrape'` | v4.0 §6 遗留（`ingest-api.md:118`）；抓取内容入库当前被 CHECK 拒绝 | 必改-甲 | � Federation×3（DB 列/CHECK） |
| 2 | `server/internal/bot/learn/types.go` | `Source.Valid()` L95-101 | 枚举增加 `SourceScrape = "scrape"` | 与 DB CHECK 同口径，否则 `scrape` 被 Go 侧判非法 | 必改-甲 | � Federation×3（Go 枚举） |
| 3 | `server/internal/httpapi/bot_learning.go` | `learningSource()` L139-151 | 错误文案 `"source 必须是 cli/admin/extract/chat"` 增加 `scrape`；校验已由 `Valid()` 覆盖 | 与枚举同步，错误信息准确 | 必改-甲 | — |
| 4 | `server/internal/httpapi/bot_learning.go` | `handleAdminLearningCreate()` L164-186 | 对 `source='scrape'` 校验 `external_id` / `source_key` 必填，缺失 → 400 | v4.0 §6 遗留（`ingest-api.md:125`）"E1 兜底" | 必改-甲 | — |
| 5 | `server/internal/httpapi/bot_learning.go` | `handleAdminLearningImport()` L281 / `handleAdminLearningSearch()` L552 | import 入口同样支持 `source=scrape`；search 的判据要与线上召回一致（见 #9/#14） | 导入/检索口径统一 | 必改-甲（search 一致性部分） | — |
| 6 | `server/internal/fedsync/learning.go` | `validateRemoteLearningItem()` L310-379，尤其 L344 `learn.Source(w.Source).Valid()` | 白名单随 #2 自动接受 `scrape`；若加 `source_key` 则增加格式/长度校验 | v0.61.0 `codebuddy_cli` 静默丢弃教训；联邦准入 | 必改-甲（scrape 部分） | � Federation×3（validate） |
| 7 | `server/internal/federation/wire.go` | `WireLearningItem` L766-790 | 仅当加 `source_key` 时：增加 `SourceKey string json:"source_key,omitempty"` | 联邦 wire 承载新字段 | 可选-兼容 / 仅乙 | � Federation×3（wire） |
| 8 | `server/internal/store/bot_learning_fed.go` | `upsertRemoteLearningItemSQL` L296-316 | 仅当加 `source_key` 时：列 17→18，INSERT/UPDATE/扫描同步 | 联邦落库写入新字段 | 可选-兼容 / 仅乙 | � Federation×3（upsert） |
| 9 | `server/internal/bot/learn/store.go` | `PickCandidates()` L603-624 | **甲：完全不动**。**乙**：WHERE 加 `AND ($5::text[] IS NULL OR source_key = ANY($5))`；函数签名加 `sourceKeys []string`（或 options） | 乙的模型核心；`nil=不过滤` 兼容 | 仅乙 | —（读路径，非 wire） |
| 10 | `server/internal/bot/learn/store.go` | `Create()` + 索引 | 仅当加 `source_key` 时：Create 写入该字段；建索引 `(bot_id, scope, state, source_key)` 或 GIN | 乙的模型过滤性能 | 可选-兼容 / 仅乙 | — |
| 11 | `server/internal/bot/service.go` | `buildSystemSegment()` L989-1019 / `learnSegment()` L1025-1035 / `buildContext()` L891 | **甲：完全不动**。**乙**：按 `target.ID` 查订阅得 sourceKeys，透传到 `PickCandidates` | 订阅推导链路，订阅查询必须同 bot_id（风险 R9） | 仅乙 | — |
| 12 | `server/internal/store/migrations/`（新建） | — | 仅乙：新建 `XXXX_bot_learning_sources.sql` 建订阅表（PK(bot_id,source_key)，FK→accounts.id） | 乙的订阅关系载体 | 仅乙 | �（订阅表是否联邦需拍板 P5） |
| 13 | `server/internal/bot/learn/store_pg_test.go` | 交叉隔离测试 L450-488 | 增加用例："机器人 A 读不到机器人 B"（已有，复验）；乙模型下"按 source_key 收窄"用例 | 守住隔离与过滤双重正确 | 必改-甲（复验）/ 仅乙（新用例） | — |

### 6.2 v4.0 §6 遗留（甲阶段一并完成，本方案不改其设计，只提醒）

| 文件 | 遗留项（`ingest-api.md:118-133`） | 分类 |
|---|---|---|
| `migrations/XXXX_permanent.sql` | `image_blobs ADD permanent` + 部分索引 | 必改-甲（v4.0 遗留，与本方案无直接关系，但 `server_v4_retrofit_done` 依赖它） |
| `migrations/XXXX_learning_graph.sql` | 四张关联/证据表 | 同上 |
| `store/media.go` | `ExpiredBlobs` WHERE 加 `AND NOT permanent` | 同上 |
| `httpapi/bot_learning.go` | 新 admin 接口写关联三表 + 判定证据表 | 同上 |

### 6.3 抓取侧（Skill / automation）

| # | 文件路径 | 函数 / 位置 | 改什么 | 为什么 | 分类 | 联邦 |
|---|---|---|---|---|---|---|
| 14 | `skills/dangerous-content/config.example.json` | `scrape.targets` L17-33 | 每条 target 绑定 `bot_id` + `source_key`（甲即范围；乙即来源标识） | 抓取端范围显式化 | 必改-甲 | — |
| 15 | `skills/dangerous-content/scripts/content.mjs` | `ingest-text` L959-963 | POST body 由 `source:'scrape'` 增加 `source_key`/`external_id` | 让服务端能识别来源、支持去重与乙过滤 | 必改-甲 | — |
| 16 | `skills/dangerous-im/scripts/dangerous.mjs` | bot 解析 L2345 / `bot-teach` L2221 / 学习 API L1796-1806 | 甲：确认按目标 bot 灌（现状已按 bot.id 灌，复核即可）；乙：CLI 增加可选 `--source-key` 参数 | 保证 CLI 灌输路径也能带来源标识 | 必改-甲（复核）/ 仅乙（参数） | — |
| 17 | 两个 automation（`06b7ab27…` / `b8d52e1c…`） | prompt / config | 把硬编码的抓取范围抽成 config 三元绑定，automation 读 config | 范围单一事实来源，可审计 | 必改-甲（抓取侧重构） | — |
| 18 | `skills/dangerous-content/references/ingest-api.md` | §6 清单 L113-133 | 勾选已完成项；补充本方案的 bot_id 绑定 / source_key 约定 | 文档与实现同步 | 必改-甲 | — |

### 6.4 守卫测试（改完必须复验）

| 测试 | 路径 | 复验要求 |
|---|---|---|
| `TestNoHardcodedSystemPrompt` | `server/internal/bot/no_hardcoded_prompt_test.go` | 零内置提示词守卫，必须全绿（`ingest-api.md:132`） |
| `replication_wiring_test.go` | `server/internal/` | 联邦接线守卫，必须全绿 |
| `upload_digest_guard_test.go` | `server/internal/` | 上传摘要守卫，必须全绿 |
| `browser_compat_test.go` | — | v4.0 §9.2 兼容性，必须全绿 |
| 交叉隔离测试 | `bot/learn/store_pg_test.go:450-488` | A 读不到 B，必须全绿 |
| v4.0 §9.2 N1–N15 | — | 全绿（`ingest-api.md:133`） |

### 6.5 明确"完全不用改"的地方

| 项 | 原因 |
|---|---|
| 召回隔离机制本身（`bot_id=$1` 四条件） | 已严密，甲模型下直接满足范围需求 |
| `bot_id` 生成 / 全球 ID 方案 `(node<<43)|seq` | 已正确，联邦沿用源 id |
| `home_node` 语义 | 节点归属不能当内容范围（本地副本要用），**保持不参与召回过滤** |
| 联邦全量复制不做来源过滤 | 隔离担子在读路径，复制通道过滤反而导致"少几条没人知道"（`bot_learning_fed.go:290-295` 注释）；乙模型过滤也在**读路径**做，不在复制通道做 |
| 联邦"bot 之间不通用"边界 | 边界在召回时（`WHERE bot_id=$1`），不在复制通道——维持原设计 |
| 三张 bot 配置表身份口径（accounts.id） | 已统一，订阅表沿用即可 |
| 管理端"任何管理员可给任意 bot 灌"的粗粒度授权 | 非串味漏洞；是否收紧列入 P5，非本方案必需 |

---

## 7. 风险与坑（≥10 条）

| # | 风险 | 后果 | 缓解措施 |
|---|---|---|---|
| R1 | **新增读路径漏写 `bot_id`** | 联邦全量复制下同表共存，漏一个 WHERE 就串味 | 所有学习条目读取必须走 `PickCandidates`；新增读路径强制 code review checklist + 交叉隔离测试 L450-488 |
| R2 | **联邦三处漏改**（DB CHECK / Go 枚举 / validate+upsert+wire） | v0.61.0 `codebuddy_cli` 教训：`scrape`/`source_key` 被静默丢弃，某节点机器人配置全空 | 6.1 标 � 的项三处同改；`replication_wiring_test.go` 复验；三节点同时升级 |
| R3 | **`source_key` 联邦一致性** | 甲加字段/乙过滤时，若只改一端，A 节点有来源标识、B 节点没有 → 召回结果不一致 | wire `omitempty` + validate 格式校验 + upsert 同步；升级窗口 KEK 核对 + 同时升级 |
| R4 | **老数据无 `source_key` 的兼容** | 乙模型 `AND source_key = ANY($5)` 会把所有老数据（NULL）挡在召回外 → 机器人"突然失忆" | 严守 `nil=不过滤`（4.2.2）；WHERE 用 `($5 IS NULL OR source_key = ANY($5))`；老数据保持 NULL 即"不过滤" |
| R5 | **抓取灌错 bot** | 配置/手滑把<BOT_ACCOUNT>内容灌进苍井空机器人 → 语义污染，服务端无感知 | 抓取端三元绑定（第 5 节）；`source='scrape'` 必填 external_id/source_key 校验；automation 读 config 不读 prompt |
| R6 | **admin search 与线上召回判据不一致** | `handleAdminLearningSearch`（L552）用的是 `PickCandidates`，若线上乙加了 sourceKeys 而 search 没传 → 管理端看到的和机器人实际读到的不一致，排障误判 | search 复用同一 `PickCandidates` + 同款订阅推导；测试覆盖"search 结果 == 线上召回候选" |
| R7 | **零内置提示词守卫被破坏** | 若为了"范围控制"往 prompt 里塞来源说明文字，会触发 `TestNoHardcodedSystemPrompt` | 范围控制**只在 SQL WHERE 做**，绝不进 prompt（scope 都不进 prompt，见 `service.go:1023-1024`） |
| R8 | **`home_node` 被误当范围过滤** | 若有人加 `AND home_node = 本地节点`，本地副本读不到 → 三节点行为分裂 | 明确 home_node 不参与召回过滤（1.3 架构权衡），写进 code review checklist |
| R9 | **乙的订阅查询用错 bot_id** | 用 A 的订阅过滤 B 的召回 → 新形态串味 | 订阅查询与召回共用同一个 `target.ID`；测试覆盖"两 bot 订阅不同 → 各自召回正确" |
| R10 | **乙模型去重键冲突** | 同内容多源抓取，`body_sha256` 相同互相顶掉；改去重键又要碰唯一约束 + 联邦 | 列为乙专项议题，改去重键需连唯一约束 + 联邦口径一起评估，不在甲阶段做 |
| R11 | **bot_id 全局唯一号段** | 配置里写错 bot_id（写成小整数或别节点 id）→ 灌到不存在/错误的 bot | 配置示例标注"填真实 accounts.id"；入库前 API 的 `botExists` 校验（L170）兜底 |
| R12 | **甲切乙的迁移路径** | 从"一源一 bot"切到"多源一 bot"时，多个 bot 桶要合并成一个，老条目的 bot_id 需改写，联邦镜像跟着挪 | 靠"现在存 source_key 只写不读"留口子（2.2）；迁移时按 source_key 重写 bot_id + 重建订阅表；注意联邦镜像"跟着挪"是忠实镜像（`bot_learning_fed.go:290-295`） |

---

## 8. 分期落地 + 验收清单

### 8.1 阶段一：dev 单机验证

**前置**：确认模型选择（甲/乙）。

- [ ] 完成 6.1 标 `必改-甲` 的服务端改造（source CHECK + Go 枚举 + httpapi + scrape 联邦准入）
- [ ] 完成 6.3 抓取侧绑定（config targets 加 bot_id/source_key）
- [ ] 迁移在 dev 库执行成功，无 CHECK 冲突

**三类核心测试用例**：

- [ ] **用例 A「机器人 A 读不到机器人 B」**：给 bot A、bot B 各灌一条不同知识 → 私聊 A 只召回 A 的、私聊 B 只召回 B 的 → 复验 `store_pg_test.go:450-488`
- [ ] **用例 B「甲模型按 bot_id 灌对」**：三个 target 分别绑定三个 bot_id 抓取入库 → 各 bot 召回只见自己来源内容 → 无串味
- [ ] **用例 C「乙模型按 source_key 收窄」（仅乙）**：一个 bot 灌三个 source_key 内容 → 配订阅=[甲,丙] → 召回只见甲、丙，乙被挡；清空订阅（nil）→ 三条全召回（兼容口径）

**守卫**：

- [ ] `TestNoHardcodedSystemPrompt` 全绿
- [ ] `replication_wiring_test.go` / `upload_digest_guard_test.go` / `browser_compat_test.go` 全绿
- [ ] v4.0 §9.2 N1–N15 全绿
- [ ] admin search 结果 == 线上召回候选（R6）

### 8.2 阶段二：prod 三节点

- [ ] **KEK 三节点一致核对**（密钥不一致 → 密文解不开被跳过，`store.go:639-649`）
- [ ] **联邦三处同改核对**（标 � 项：DB / Go 枚举或 wire / validate+upsert）
- [ ] **三节点同时升级**（避免升级窗口内新旧 wire 不兼容，v0.61.0 教训）
- [ ] 联邦增量同步验证：源端灌一条 `scrape` 条目 → fed_seq 递增 → 三节点均能召回
- [ ] 若乙模型：`source_key` 在三节点一致；订阅表联邦策略已按 P5 拍板并验证
- [ ] 灰度观察：解密失败告警（`warnUndecryptOnce`）、召回耗时、候选数

### 8.3 验收总清单

- [ ] 用户已拍板模型（甲/乙）——**第一阻塞**
- [ ] v4.0 §6 `source=scrape` 遗留改造全部完成，`server_v4_retrofit_done` 可设 true
- [ ] 抓取 config 三元绑定（source_key + bot_id + enabled）就位
- [ ] 两个 automation 改为读 config（范围单一事实来源）
- [ ] 三类测试用例（A/B/C）全绿
- [ ] 全部守卫测试全绿
- [ ] 三节点联邦一致性验证通过
- [ ] 本文档同步回源码 docs 目录并归档

---

## 9. 待用户拍板项（按阻塞排序）

| 优先级 | 待拍板问题 | 影响 | 建议默认值 |
|---|---|---|---|
| **P1（第一阻塞）** | **数据归属模型：一源一 bot（甲）还是多源一 bot（乙）？** | 决定后面全部设计（是否加字段/订阅/召回过滤） | 甲（用户举例均为"某某机器人"，改动小、语义清晰） |
| P2 | 若乙：`source_key` 粒度（微博 UID / 新闻频道 / 更细如栏目）？ | 决定来源标识规范与订阅键设计 | `weibo:<uid>` / `news:<channel>` 两级 |
| P3 | 若乙：订阅关系存哪里（新建 `bot_learning_sources` 表 vs `bot_profiles` JSONB）？ | 决定 DB 改造与联邦策略 | 新建多对多表 |
| P4 | 是否**现在就加可空 `source_key` 字段**为甲切乙留口子（即便先做甲）？ | 决定甲阶段是否要付一次联邦三处同改成本 | 若未来可能转乙则"加"；确定长期只做甲则"不加" |
| P5 | 是否收紧"任何管理员可给任意 bot 灌"的授权，并让服务端按订阅校验来源↔bot 绑定？ | 乙模型有订阅表后可做；甲模型服务端无订阅无法做 | 暂不做（非串味漏洞），乙阶段再评估 |
| P6 | 老数据（无 source_key）怎么处理？ | 乙模型兼容口径 | 保持 NULL = 不过滤，不回填 |
| P7 | 乙模型的 `bot_learning_sources` 订阅表是否联邦同步？ | 决定订阅在三节点一致性 | 建议随联邦同步（与 bot 配置三表一致），需评估 wire 承载 |
| P8 | 乙模型去重键是否纳入 `source_key`？ | 影响唯一约束 + 联邦去重口径 | 甲阶段不动；乙阶段专项评估（R10） |

---

## 附录 A：关键文件速查（供 implementation agent 落地）

```
服务端（Go/PG17）
  server/internal/store/migrations/0041_bot_learning.sql        # bot_learning_items 表定义（bot_id FK L89, source CHECK L106）
  server/internal/bot/learn/types.go                            # Source.Valid L95-101
  server/internal/bot/learn/store.go                            # PickCandidates L603-624（四条件 SQL）, Create
  server/internal/bot/service.go                                # buildContext L891 / buildSystemSegment L989 / learnSegment L1025 / target 解析 L434-558
  server/internal/httpapi/bot_learning.go                       # learningSource L139 / Create L164 / Import L281 / Search L552 / pathBotID L169
  server/internal/fedsync/learning.go                           # validateRemoteLearningItem L310-379（L344 source 校验）
  server/internal/federation/wire.go                            # WireLearningItem L766-790
  server/internal/store/bot_learning_fed.go                     # upsertRemoteLearningItemSQL L296-316（17 列）
  守卫：bot/no_hardcoded_prompt_test.go, replication_wiring_test.go, upload_digest_guard_test.go, store_pg_test.go L450-488

抓取侧（Skill / automation）
  skills/dangerous-content/config.example.json                  # scrape.targets L17-33
  skills/dangerous-content/scripts/content.mjs                  # ingest-text L959-963
  skills/dangerous-content/references/ingest-api.md             # §6 遗留清单 L113-133
  skills/dangerous-im/scripts/dangerous.mjs                     # bot-teach L2221 / bot 解析 L2345 / 学习 API L1796-1806
  automation: 06b7ab27…（苍井空·每日08:00）, b8d52e1c…（<BOT_ACCOUNT>·每日18:00）

v4.0 参考
  docs/DESIGN-图文知识融合-最终方案-v4.0.md                      # §6 服务端改造 / §9.2 N1-N15
```

---

> **本方案结论重申**：
> 1. **机器人如何定位自己的数据** → `bot_id=accounts.id` + `PickCandidates` 四条件，已严密，**不用改**。
> 2. **"只读指定范围"是另一层** → 先拍板 **甲（一源一bot）/ 乙（多源一bot）**；甲几乎零服务端改造，乙需新增来源订阅 + 召回过滤 + 联邦三处同改。
> 3. **精确的修改点** → 见第 6 节表格（区分必改-甲 / 仅乙 / 可选-兼容 / 不用改，并标注联邦 �）。
