# 数据契约全文（四个 JSON Schema）

> 来源：v4.0 §3.5.1（`ad.verdict.v1`）、§4.6（`scene.memory.unit.v1`）、§5.3（`source.payload.v1`）、
> §7（结构化 `cog.result.v1`）。本文件是**给 agent 的契约参考**：四个 schema 都是「数据」，
> agent 产出 / 校验数据时逐字段对照。脚本 `content.mjs filter` 只产出带 `_filter` 标注的 payload，
> **L3 判定 / 结构化 / 单元组装由 agent 自身按这些契约产出**。

---

## 通用规则（四个契约都遵守）

1. `schema` 字段固定且版本化，便于回放。
2. `external_id` 是贯穿四个契约的**证据锚点·ID**：抓取 → 判定 → 结构化 → 入库全程一致。
3. `evidence_quote` 必须是对应 `content` / `text` 的**原文连续子串**（不是改写、不是摘要）；
   否则视为幻觉，拒绝该条（fail-closed）。
4. 字段类型严格：`bool` 不是字符串 `"true"`；`confidence` ∈ [0,1]；`enum` 只能取列出的值。
5. 单条坏只丢那条，不影响同批次其他条目（照搬 extract `parse.go` 的容错范式）。

---

## 契约一：`source.payload.v1`（抓取产物，明文）

**谁产出**：agent 用 browser MCP 抓取后结构化。**输入**：页面 DOM / XHR。**产出时机**：工作流 A5 / B。

### 完整填充示例

```json
{
  "schema": "source.payload.v1",
  "id": "weibo:1234567890:5123456789012345",
  "url": "https://weibo.com/1234567890/5123456789012345",
  "title": "X剧开机仪式",
  "content": "今天《X剧》正式开机，和主创在现场。导演A携主演B、C出席，古装仙侠题材。",
  "author": "某官方账号",
  "author_uid": "1234567890",
  "is_official": true,
  "publish_time": "2026-11-20T02:58:11+08:00",
  "source": "scrape",
  "source_type": "weibo",
  "adapter_id": "weibo",
  "external_id": "5123456789012345",
  "content_hash": "9f2c1a...（content 的 sha256 前若干位）",
  "is_retweet": false,
  "retweeted_status": null,
  "images": [
    {
      "seq": 1,
      "origin_url": "https://example.com/x1.jpg",
      "sha256": "9f2c…（源图原图摘要）",
      "stored_sha256": "9461…（落盘字节摘要，缩放后重算）",
      "mime": "image/jpeg",
      "byte_size": 182341,
      "local_path": "images/9f/9f2c….bin"
    }
  ],
  "cluster_hint": {
    "hashtags": ["#X剧开机#"],
    "event_hint": "X剧开机仪式"
  }
}
```

### 字段含义与约束

| 字段 | 类型 | 必填 | 含义 / 约束 |
|---|---|---|---|
| `schema` | string | 是 | 固定 `source.payload.v1` |
| `id` | string | 是 | 全局唯一，格式 `<source_type>:<uid>:<external_id>` |
| `url` | string | 是 | 源站原始链接 |
| `title` | string | 否 | 标题（新闻常有，微博可空） |
| `content` | string | 是 | **原文**，L2/L3 判定与结构化的输入；保留原貌 |
| `author` | string | 是 | 作者显示名（用于 L1-5 同名污染） |
| `author_uid` | string | 是 | 作者唯一 id（用于白名单 / 同名污染） |
| `is_official` | bool | 是 | 是否官方账号（白名单保护） |
| `publish_time` | string | 否 | ISO8601 带时区；缺失按 L1-6 处理 |
| `source` | string | 是 | 固定 `scrape` |
| `source_type` / `adapter_id` | string | 是 | `weibo`/`news`/`article`/… |
| `external_id` | string | 是 | 源站原始 id，去重锚点 |
| `content_hash` | string | 是 | `content` 的摘要，用于三重去重 |
| `is_retweet` | bool | 是 | 是否转发 |
| `retweeted_status` | object\|null | 否 | 被转发内容（含其正文与图）；L1-1/L1-2 据此裁剪 |
| `images[]` | array | 否 | 配图；每图含 `seq/origin_url/sha256/stored_sha256/mime/byte_size/local_path` |
| `cluster_hint` | object | 否 | `{hashtags[], event_hint}`，供事件聚类 |

**证据锚点要求**：`external_id` 必须与 L3 判定、结构化、入库全程一致；`images[].sha256`（原图）
与 `images[].stored_sha256`（落盘）不可混用（H8）。

---

## 契约二：`ad.verdict.v1`（广告判定输出）

**谁产出**：agent 在对话里做 L3 语义判定（规则见 `ad-filter-rules.md`）。**输入**：`source.payload.v1` 原文放 user 消息。

### 完整填充示例（通过）

```json
{
  "schema": "ad.verdict.v1",
  "external_id": "weibo:1234567890:5123456789012345",
  "is_ad": false,
  "is_repost_ad": false,
  "category": "none",
  "reason": "本人官方账号发布的剧组开机随拍，含剧名与现场人物，无导流/交易意图",
  "evidence_quote": "今天《X剧》正式开机，和主创在现场",
  "confidence": 0.94,
  "signals": {
    "has_contact": false,
    "has_shopping_intent": false,
    "is_official_source": true,
    "brand_mention_context": "work_content"
  }
}
```

### 完整填充示例（判广告）

```json
{
  "schema": "ad.verdict.v1",
  "external_id": "weibo:999:5555",
  "is_ad": true,
  "is_repost_ad": false,
  "category": "hard_ad",
  "reason": "正文含高置信导流词与联系方式，诱导加微信领取福利",
  "evidence_quote": "加微信领福利，限量名额速来",
  "confidence": 0.98,
  "signals": {
    "has_contact": true,
    "has_shopping_intent": true,
    "is_official_source": false,
    "brand_mention_context": "none"
  }
}
```

### 字段含义与约束

| 字段 | 类型 | 约束 | 说明 |
|---|---|---|---|
| `schema` | string | 固定 `ad.verdict.v1` | 版本化，便于回放 |
| `external_id` | string | 必填，匹配输入 payload | **证据锚点·ID** |
| `is_ad` | bool | 必填 | 是否广告（含硬广 / 软广 / 导流） |
| `is_repost_ad` | bool | 必填 | 是否转发 / 裂变广告 |
| `category` | enum | `none\|hard_ad\|soft_ad\|traffic\|repost_ad\|spam_link\|other` | 与词库 category **解耦** |
| `reason` | string | 必填，≤200 字 | 判定理由（可解释） |
| `evidence_quote` | string | **必填**，须为 `content` 的连续子串 | **证据锚点·原文**，强制 |
| `confidence` | number | 0..1 | 置信度 |
| `signals` | object | 布尔信号 | `has_contact` / `has_shopping_intent` / `is_official_source` / `brand_mention_context` |

### 证据锚点强制校验（4 条，逐条过）

1. `external_id` ∈ 输入批次 external_id 集合？否 → 拒绝该条。
2. `evidence_quote` 是对应 `content` 的连续子串？否 → 拒绝该条。
3. `is_ad=true` / `is_repost_ad=true` 时，`evidence_quote` 必须体现广告特征（含导流 / 交易 / 链接 / 返现词或描述），
   否则理由与结论矛盾 → 拒绝。
4. `confidence` ∈ [0,1]、`category` 合法、字段齐全 → 否则拒绝（单条坏只丢那条）。

被拒绝的条 → 回退重判 1 次（更明确提示词）→ 仍失败 → **fail-closed 丢弃** + 写
`ad_filter_decisions(decision=drop, reason=L3_NO_VALID_EVIDENCE)`。

---

## 契约三：`cog.result.v1`（结构化 + 图注结果）

**谁产出**：agent（LLM）在工作流 D 产出。**输入**：keep 的 `source.payload.v1`。

### 完整填充示例

```json
{
  "schema": "cog.result.v1",
  "external_id": "weibo:1234567890:5123456789012345",
  "structured_fields": {
    "剧名": "X剧",
    "场景": "开机仪式现场",
    "人物": ["导演A", "主演B", "主演C"],
    "时间": "2026-11-20",
    "题材": "古装仙侠",
    "标签": ["开机", "定妆", "主创合影"]
  },
  "body": "【X剧开机仪式】2026-11-20，古装仙侠剧《X剧》正式开机。导演A携主演B、C出席开机现场并合影。主创分享了角色设定与拍摄计划。现场布置古风布景，主演定妆造型曝光。相关话题：#X剧开机# #古装仙侠#。",
  "body_chars": 104,
  "captions": [
    {"seq": 1, "caption": "开机现场主创合影（导演A与主演B、C）"},
    {"seq": 2, "caption": "主演B古装定妆造型"},
    {"seq": 3, "caption": "开机仪式古风布景"}
  ],
  "evidence_quote": "今天《X剧》正式开机，和主创在现场",
  "event_hint": "X剧开机仪式",
  "dedup_key": "weibo|X剧开机仪式",
  "tags": ["影视", "开机仪式", "X剧", "古装仙侠"]
}
```

### 字段含义与约束

| 字段 | 类型 | 必填 | 含义 / 约束 |
|---|---|---|---|
| `schema` | string | 是 | 固定 `cog.result.v1` |
| `external_id` | string | 是 | **证据锚点·ID**，与输入一致 |
| `structured_fields` | object | 是 | `{剧名,场景,人物[],时间,题材,标签[]}`；按内容类型可扩展字段 |
| `body` | string | 是 | 场景描述（BM25 唯一召回载体）；去噪保实体、多角度埋词 |
| `body_chars` | int | 是 | 1..4000，必须等于 `body` 字符数（守 CHECK） |
| `captions[]` | array | 否 | 每图一条 `{seq, caption}`；图注不进 BM25 |
| `evidence_quote` | string | 是 | 原文连续子串；无锚点重判 |
| `event_hint` | string | 否 | 事件聚类线索 |
| `dedup_key` | string | 否 | 事件幂等键 `UNIQUE(bot_id,dedup_key)` |
| `tags[]` | array | 否 | 明文标签 |

**埋词要求**：同一实体多种叫法（全称 / 简称 / 别名 / 话题标签），人物真名 + 角色名，时间绝对 + 相对。
埋词进 `body`，扩大召回命中面（C7）。

---

## 契约四：`scene.memory.unit.v1`（场景记忆单元）

**谁产出**：agent 组装（工作流 D 尾部）。**输入**：`source.payload.v1` + `ad.verdict.v1`(keep) + `cog.result.v1`。

### 完整填充示例

```json
{
  "schema": "scene.memory.unit.v1",
  "event": {
    "event_id": 7301000000000042,
    "dedup_key": "weibo|X剧开机仪式",
    "title": "X剧开机仪式",
    "summary": "2026-11-20 X剧开机，主创合影，古装仙侠题材，导演A、主演B出席",
    "tags": ["影视", "开机仪式", "X剧", "古装仙侠"],
    "cluster_confidence": 0.93
  },
  "ad_filter": {
    "external_id": "weibo:1234567890:5123456789012345",
    "decision": "keep",
    "layer": "L3",
    "is_ad": false,
    "is_repost_ad": false,
    "category": "none",
    "reason": "本人官方账号开机随拍，无导流交易",
    "evidence_quote": "今天《X剧》正式开机，和主创在现场",
    "model": "your-model-for-ad-verdict",
    "version": "ad-verdict-prompt-v1.2",
    "confidence": 0.94
  },
  "item": {
    "id": 7301000000000099,
    "source": "scrape",
    "kind": "episode",
    "scope": "bot",
    "body": "【X剧开机仪式】2026-11-20，古装仙侠剧《X剧》正式开机。导演A携主演B、C出席开机现场并合影。主创分享了角色设定与拍摄计划。现场布置古风布景，主演定妆造型曝光。相关话题：#X剧开机# #古装仙侠#。",
    "body_chars": 118,
    "body_sha256": "9f2c...",
    "structured_fields": {
      "剧名": "X剧", "场景": "开机仪式现场", "人物": ["导演A", "主演B", "主演C"],
      "时间": "2026-11-20", "题材": "古装仙侠", "标签": ["开机", "定妆", "主创合影"]
    }
  },
  "post": {
    "event_id": 7301000000000042,
    "item_id": 7301000000000099,
    "external_id": "weibo:1234567890:5123456789012345",
    "source_type": "weibo",
    "adapter_id": "weibo",
    "published_at": "2026-11-20T02:58:11+08:00"
  },
  "images": [
    {"link_id": 7301000000000201, "item_id": 7301000000000099, "blob_id": "blob_01a1...", "ordinal": 1,
     "caption": "开机现场主创合影（导演A与主演B、C）", "stored_sha256": "9461...", "state": "active"},
    {"link_id": 7301000000000202, "item_id": 7301000000000099, "blob_id": "blob_01b2...", "ordinal": 2,
     "caption": "主演B古装定妆造型", "stored_sha256": "a13b...", "state": "active"},
    {"link_id": 7301000000000203, "item_id": 7301000000000099, "blob_id": "blob_01c3...", "ordinal": 3,
     "caption": "开机仪式古风布景", "stored_sha256": "7d0e...", "state": "active"}
  ]
}
```

### 字段含义与约束

| 块 | 关键字段 | 含义 / 约束 |
|---|---|---|
| `event` | `event_id / dedup_key / title / summary / tags[] / cluster_confidence` | 一件事；`dedup_key` 幂等；**摘要不进 BM25**；一件事可含任意多条 post |
| `ad_filter` | `external_id / decision / layer / is_ad / is_repost_ad / category / reason / evidence_quote / model / version / confidence` | 入库前判定证据；**`decision=keep` 才允许出现这个单元**；model+version 固定保证可复现 |
| `item` | `id / source=scrape / kind / scope / body / body_chars / body_sha256 / structured_fields` | `body` 是 BM25 唯一召回载体；`body_chars` 1..4000 |
| `post` | `event_id / item_id / external_id / source_type / adapter_id / published_at` | 一条帖 = 一条 item；`published_at` 是组图排序主键 |
| `images[]` | `link_id / item_id / blob_id / ordinal / caption / stored_sha256 / state` | 图文绑定；`ordinal` 组内图序；**`state='pending'` 表示图未下来待补抓**；`UNIQUE(item_id,blob_id)` |

**读法**：一个 `event`（一件事）→ 多条 `post`（每条 = 一个 `item`）→ 每条 `item` 绑 N 张 `image`。
`item.body` 命中 BM25 后按 `item_id` 带出该 item 的图 + 图注，并按 event 扩展兄弟帖的图（不限数量）。
`ad_filter.decision=keep` 是这个单元存在的前提。

> AAD 命名空间（服务端落地，skill 不得写错）：正文 `learn:`（不变）、字节 `image:`（不变）、
> 图注 / 来源 URL `learnimg:`、事件标题 / 摘要 `learnsrc:`、广告证据可选 `learnad:`——**严禁复用旧命名空间**。
