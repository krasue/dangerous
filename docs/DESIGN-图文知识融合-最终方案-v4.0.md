# 危险 · 图文知识融合最终方案 v4.0（施工图级收敛定稿）

> **定位**：本文是 `DESIGN-bot-image-memory-v1.0/v1.1` → `DESIGN-generic-content-image-workflow-v2.0` → `DESIGN-skill-based-content-image-v3.0` 的**收敛定稿**。v4.0 不是增量版，而是**唯一施工依据**：一个没参与过讨论的 AI agent 读完本文，即可照着 checklist 施工，不出偏差。
>
> **本轮用户原话（最高约束）**：「把这一套写成完整的方案，精细到绝对不能出错误，不要做做就跑偏了。方案要 AI agent 能够看懂，要把数据结构什么的都写清楚。还有如何筛出不对的数据——微博上有广告，也有用户转发的广告，这种都不要出现。」
>
> **交付边界**：**只出方案文档，不写实现代码，不改任何现有源文件**。文中的 DDL、JSON Schema、判定规则、SKILL.md 骨架、改造清单均为**契约示意**，不是可直接编译/执行的成品代码。
>
> **事实基线（本轮已逐条对照实时源码核实，引用格式＝路径:行号）**：事实组 A（内容与广告过滤现状）+ 事实组 B（知识库/入库/召回/发图精确实现）。**凡本文引用的一处硬事实，均可用「路径:行号」回查**；若未来源码行号漂移，以**符号名 + 语义**为准（如 `Checker.Hit`、`BuildSegment`、`sendAnswer`），不要死守行号。

---

## 0. 文档定位与阅读指引

### 0.1 这份文档给谁看、怎么照着执行

| 读者 | 怎么读、怎么执行 |
|---|---|
| **AI agent（施工主体）** | §1 不变量→§4 数据结构→§3 去广告→§5 入库→§6 服务端改造→§9 守卫，按 §8 任务顺序施工，每完成一步对照 §11 验收 checklist 勾选。**任何一步不确定，回到本文对应「路径:行号」查证，不要臆测。** |
| **主理人 / 产品经理** | 重点看 §1 需求定稿、§12 待拍板项、§11 验收清单。 |
| **运维 / 部署** | 重点看 §4.6 永久保留、§6.5 联邦、§11 分期落地与回滚。 |
| **测试 / 审核** | 重点看 §3 去广告判定、§9 守卫清单。 |

**执行心法（写在最前）**：
1. **先建表/迁移，再写逻辑，最后接联邦**；联邦白名单永远最后且三节点同改。
2. **不改的东西比改的东西多**：大脑、提示词、前端、BM25、现有表结构——大部分是"不动即守住"。
3. **去广告是 fail-closed**：判不定的一律丢弃，绝不"先入库再说"。
4. **每改一处，§9 里必有一条守卫测试跟着**。

### 0.2 硬约束（不可协商，违反即返工）

> 这 8 条是从项目历史事故和铁律中提炼的，**任何实现方案与之冲突，以本节为准**。

| # | 硬约束 | 违反后果 | 查证锚点 |
|---|---|---|---|
| H1 | AES-256-GCM + **AAD 命名空间隔离**；新密文必须用新命名空间，绝不复用 `learn:` / `image:` | 跨表密文可置换攻击；三节点解不开 | `crypto/message.go:150-159,242-244` |
| H2 | 三节点 **KEK 一致** | 新表密文跨节点解密失败 | 部署核对；v1.x 不变量 |
| H3 | 机器人大脑 `--tools ""`（零工具），**不开工具、不改 Provider/桥接** | 给不可信 IM 输入提权，破安全红线 | v3.0 事实组 B；`no_hardcoded_prompt_test.go` |
| H4 | **零内置提示词守卫**：程序不写死任何提示词文本，规则以「数据/配置/SKILL.md」注入 | 触发守卫测试失败 | `service.go:types.go:12-16`；`TestNoHardcodedSystemPrompt` |
| H5 | **联邦线协议白名单三处同改**：① DB CHECK ② Go `Valid()` 常量 ③ `fedsync` validate switch | 新枚举被静默跳过（v0.61.0 `codebuddy_cli` 教训） | `fedsync/bots.go:187-193` |
| H6 | 图片**字节不跨节点**，按 `blob_id` 懒回源；`origin_node=NULL` 才是"字节在本机"，**绝不能用 0** | 回源死循环或永久占位 | `0004_im.sql:237-253`、0047 记账迁移 |
| H7 | **前端零改动**：发图走连续 `kind:image` + `blob_id`，前端 `kind==='image' && blob_id` 现成渲染 | 前端返工 | v1.x/v3.0 已证 |
| H8 | **两个摘要不能混用**：`sha256`=用户/源图原图摘要（幂等重传）；`stored_sha256`=实际落盘那份明文字节摘要（回源校验） | 跨节点回源摘要不符（线上 1307 次告警） | `0046_image_blob_stored_sha256.sql`；`media.go:390-391` |

### 0.3 术语表

| 术语 | 定义（本文口径） |
|---|---|
| **场景记忆单元** | 抓取那一刻把「一条内容的结构化场景描述文字 + 该条内容配的图」绑成的**最小可召回单元**，共享同一个关联 ID（`item_id`）。召回命中文字即带出图，像人脑回忆"情节+画面一起来"。 |
| **item / 知识条目** | `bot_learning_items` 的一行，正文密文可被 BM25 召回。场景记忆单元的"文字侧"。 |
| **blob / 图片字节** | `image_blobs` 的一行，AES-GCM 密文落对象存储；场景记忆单元的"画面侧"。 |
| **关联表** | 本文新建的 `bot_learning_images`（item↔blob）等旁路表，负责把文字与图片绑成单元。 |
| **event / 事件** | 一件事（如"某剧开机"），可含多条 post（多篇微博/新闻），不限数量。 |
| **post / 帖** | 一条抓取的微博/新闻，对应一个 item。 |
| **skill（一个）** | 唯一新建的 `dangerous-content` Skill，负责「抓取+图文绑定+去广告+入库」一条龙。运行在**外部 agent**（WorkBuddy/CodeBuddy），不进 IM 服务端进程。 |
| **机器人检索数据** | **不是 skill**。是 IM 服务端对话链路里的召回机制（BM25 搜知识库→命中→查关联图→发图），服务端一小块改动。 |
| **L1/L2/L3** | 去广告三层过滤：L1 结构性硬规则 / L2 硬词快筛 / L3 LLM 语义判定。 |
| **证据锚点** | LLM 判定必须引用的原文片段（quote）+ `external_id`，用于防幻觉与审计回放。 |
| **fail-closed** | 判定失败/超时/无证据 → 一律丢弃，不进库。 |
| **source=scrape** | 抓取入库的溯源标记，需扩 `bot_learning_items.source` 的 CHECK。 |
| **FT** | 首次全量（Full）；**INC** 每日增量（Incremental）。 |

---

## 1. 需求定稿与不变量

### 1.1 九条已确认共识（逐条，不得改动）

| # | 用户最终决定 | 施工含义（落地到哪一节） |
|---|---|---|
| C1 | **一个 skill**（不是两个）：负责「抓取+图文绑定+入库」一条龙 | §5 只新建 `dangerous-content` 一个 Skill；发图能力**不写进 skill**（见 C2/C6）。推翻 v3.0「2 个 skill」方案（§1.3） |
| C2 | **"机器人检索数据"不是 skill**：发生在 IM 服务端对话链路，是服务端召回机制，skill 够不着 | §6 服务端改造；整体 = 1 个抓取入库 skill + 服务端一小块改动 |
| C3 | **执行主体**：WorkBuddy/CodeBuddy 加载 skill，用浏览器 MCP 仿人抓取（用户连接+登录）。首次全量，以后每天 0:00（上海时间，可配置）增量 | §2 离线管道；§5 调度；§6.2 automation 时区注意 |
| C4 | **范围通用**：微博+新闻等通用内容，source 新增 `scrape` | §4.2 source CHECK 迁移；§5 SourceAdapter |
| C5 | **图文绑定核心**：抓取那一刻把"正文文字+该条内容配的图"绑成**一个场景记忆单元**（同一关联 ID），像人脑回忆场景——情节和画面一起来；**绝不能文字一堆、图片一堆毫无关联**；一件事发过多次（多条微博）也要关联起来、**不限数量** | §4 数据结构（关联表+event）；§4.5 数据样例；§6.3 成组召回 |
| C6 | **召回机制**：服务端现成 BM25 搜知识库文字→命中后顺关联查图→大脑零改动（只读注入文字、只产文本）→服务端发图。**大脑不开工具、`--tools ""` 不动**（安全红线） | §6 全节；H3/H4；推翻 v3.0「agent 代发」（§1.3） |
| C7 | **"准确找到"的关键**：抓取时由 LLM 把口语化内容整理成结构化场景描述（剧名/场景/人物/时间/标签）+ 给每张图配图注，**多角度埋词扩大命中面**；存进去的文字质量决定召回质量 | §7 质量保证；§3.4 LLM 契约 |
| C8 | **存储用现有 PostgreSQL 17**；图片**永久保留**；字节只存用户指定服务器（配置化）；版权不用考虑 | §4 数据结构；§4.6 永久保留；推翻 v3.0「本地文件存储」（§1.3） |
| C9 | **🆕 去广告硬要求**：微博上的广告、用户转发的广告，都不能进库；要设计成可执行的判定规则 | §3 全节（本轮核心） |

### 1.2 不变量清单（逐条对照守住方式）

| 不变量 | v4.0 如何守住 | 章节 |
|---|---|---|
| AAD 隔离（H1） | 新关联表密文用**全新** `learnimg:` / `learnsrc:` / `learnad:` 命名空间；不复用 `learn:`（item 正文）/`image:`（图片字节） | §4.4 |
| KEK 一致（H2） | 新表密文随联邦原样搬运；升级前三节点核对 KEK | §6.5、§11 |
| `--tools ""` 大脑零工具（H3） | 召回/配图/发图全在服务端；大脑只读注入的文本、只产文本；不动 Provider/桥接/`brain.js` | §2.3、§6.6 |
| 零内置提示词守卫（H4） | 广告判定/结构化/图注的规则与提示词全部在 SKILL.md（数据），服务端不含提示词字面量 | §3.3、§5.4 |
| 联邦白名单三处同改（H5） | 优先**并入现成 `WireLearningItem` 通道**（免开新 wire）；若必须新增枚举，则 DB CHECK + `Valid()` + fedsync switch 三处同改、三节点同升级 | §6.5 |
| 字节不跨节点懒回源（H6） | 关联表只存 `blob_id` 引用；远端按 `blob_id` 懒回源；`origin_node=NULL` 表示本机 | §4.2、§6.5 |
| 前端零改动（H7） | 发图 = 连续 N 条 `kind:image` + `blob_id`，前端现成渲染 | §6.4 |
| 永久保留 | `image_blobs.permanent=true` + 远景 `expires_at` + cleaner 豁免（`ExpiredBlobs` 加 `AND NOT permanent`） | §4.6 |
| BM25 语义不变 | 不改 `bot_learning_items` 结构、不改 `bm25.go`、不改 1200/800/TopK8/400 预算；关联以旁路表实现 | §4.1、§6.1 |

### 1.3 v3.0 被否决的点（必须明确推翻，不得沿用）

| v3.0 的点 | v4.0 裁定 | 理由（共识依据） |
|---|---|---|
| ❌ 拆成 2 个 skill（`dangerous-content` + `dangerous-im`） | **改为 1 个 skill** | C1：用户否决拆分；"抓取+图文绑定+入库"一条龙一个 skill 足矣 |
| ❌ 路线甲「agent 代发」（人在 WorkBuddy 说一句→agent 发到 IM） | **改为服务端召回自动发图** | C2/C6：检索是服务端对话链路机制；用户要的是"在 IM 里问机器人→机器人发图"，靠服务端召回实现，大脑零改动 |
| ❌ 本地文件 `manifest.jsonl` + 图片内容寻址目录作为主库 | **改为现有 PostgreSQL 17** | C8：存储用现有 PG17；文字入 `bot_learning_items`、图片入 `image_blobs`、关联入新表 |
| ❌ "IM 机器人无法自动发图的期望落差"作为前提 | **消除**：服务端召回驱动发图，机器人（服务端侧）在对话中自动发 | C6 |
| ⚠️ v3.0 的存储"不进 IM blob 存储" | **推翻**：抓取图片必须走 `image_blobs`（复用 `Seal+InsertImageBlob`），才能用现成发图/鉴权/联邦通道 | C8 + 事实组 B |

> **一句话区分 v3.0 与 v4.0**：v3.0 = "skill 造本地库 + 人触发 agent 代发"；**v4.0 = "skill 抓取入库进 PG17 + 服务端 BM25 召回自动发图、大脑零工具"**。这是根本转向，不要混用两版的术语。

---

## 2. 端到端全景工作流

### 2.1 两条管道总览

- **离线内容管道（管道一）**：`dangerous-content` skill 在外部 agent 里，用浏览器 MCP 仿人抓取 → 结构化 → **去广告三层过滤** → LLM 生成结构化场景描述+图注 → 分步入库 PG17（文字/图片/关联/判定证据）→ 联邦。**结果：可被 BM25 召回的图文场景记忆单元。**
- **在线问答管道（管道二）**：用户在 IM 提问 → **服务端** BM25 召回文字命中 item id（旁路保留 id）→ 查关联表带出 blob → 服务端裁决 → 发文本（大脑产出）+ 连续 N 条 image 消息 → outbox 联邦 + 懒回源 → 前端零改动渲染。

**执行者图例**：`[人]` `[skill=外部agent/LLM]` `[browser MCP]` `[automation]` `[IM服务端]` `[机器人大脑:零工具]` `[前端]`

### 2.2 管道一：离线抓取入库（Mermaid，标注执行者）

```mermaid
flowchart TD
    subgraph OFF["管道一：离线内容管道（dangerous-content skill，外部 agent）"]
        A0["[人] 连接 browser MCP + 登录目标站点<br/>验证码/扫码/Sina Visitor 需真人"]
        A1["[automation] 每日 00:00 上海时间定时唤醒<br/>首次由人手动触发 FT 全量"]
        A2["[skill=LLM] 加载 SKILL.md，仿人浏览<br/>dom/get_network_request/evaluate_script 提取"]
        A3["[skill] 结构化 SourcePayload + 三重去重<br/>external_id / content_hash / 图片sha256"]
        A4{"[skill] 去广告三层过滤<br/>L1结构+L2硬词+L3语义"}
        A4 -->|"命中广告/转发广告<br/>fail-closed"| AX["丢弃 + 写 ad_filter_decisions 证据<br/>绝不入库"]
        A4 -->|"通过"| A5["[skill=LLM] 结构化场景描述+图注<br/>剧名/场景/人物/时间/标签，多角度埋词<br/>证据锚点校验"]
        A6["[skill] 图片下载+sha256+stored_sha256<br/>内容寻址，永久保留"]
        A7["[skill→IM服务端 API] 分步入库：<br/>①文字 source=scrape ②图片 image_blobs<br/>③关联 bot_learning_images/event ④判定证据"]
        A8["[IM服务端] 联邦：并入 WireLearningItem<br/>引用/密文同步，字节不跨节点"]
        A0 --> A2
        A1 --> A2
        A2 --> A3 --> A4 --> A5 --> A6 --> A7 --> A8
    end
```

### 2.3 管道二：在线召回发图（Mermaid，标注执行者）

```mermaid
flowchart TD
    subgraph ON["管道二：在线问答管道（IM 服务端；大脑零工具）"]
        Q0["[人] 在 IM 提问：'有X剧剧照吗'"]
        Q1["[IM服务端] BM25 召回 buildContext/learnSegment<br/>TopK8/知识1200/记忆800<br/>🔴 旁路保留命中 item_id，不进 prompt"]
        Q2["[IM服务端] 查关联表 batch<br/>item_id→post→event→兄弟post→图<br/>不限数量，全量候选 blob_id"]
        Q3["[IM服务端] 排序+去重+截断到 N<br/>published_at/ordinal 排序，sha256 去重"]
        Q4["[IM服务端] 大脑（--tools '' 不变）<br/>只读注入文字，只产纯文本回复<br/>零图片感知"]
        Q5["[IM服务端] 发文本 kind:text +<br/>连续 N 条 kind:image（复用 CreateMessage+replicate）"]
        Q6["[IM服务端] outbox 联邦 PushBlob<br/>对端登记元数据 + 按 blob_id 懒回源"]
        Q7["[前端·零改动] kind==='image' && blob_id<br/>→ ImageMessage 渲染"]
        Q0 --> Q1 --> Q2 --> Q3
        Q1 --> Q4 --> Q5
        Q3 --> Q5 --> Q6 --> Q7
    end
```

### 2.4 机器人大脑零工具 / 后台自动召回机制（讲透）

> 这是 C6 的核心，也是与 v3.0 最大的不同，必须讲清楚"机器人为什么能自动发图但大脑零工具"。

| 问题 | 答案 |
|---|---|
| 大脑知道图片存在吗？ | **完全不知道**。图片/关联结构对大脑不可见，注入给大脑的只有文字（知识块/记忆块），大脑只产文本。 |
| 那图是谁决定发的？ | **服务端召回驱动**：`sendAnswer` 时，服务端把本轮 BM25 实际命中的 `item_id` 集合查出关联 blob，裁决后直接发 image 消息。这是**服务端后台机制**，不经过大脑决策。 |
| 大脑工具权限变了吗？ | **没有**。`--tools ""` 不动，`Provider.Complete`/`brain.js`/桥接协议全不动，`no_hardcoded_prompt_test.go` 不触发。 |
| 为什么不走 skill 发图？ | skill 只负责离线入库；在线发图是服务端对话链路的事，skill 够不着（C2）。 |
| 为什么这样最安全？ | 零令牌、零提示词、零大脑改动 → 零伪造面；发图鉴权/限流/审计全在服务端域。 |

**机制类比**：图书馆管理员（服务端）根据用户问题自动把"书（文字）+配套插图"一起递出，而"回答内容"（大脑）只是照本宣科念文字——回答者不需要知道插图存在。

### 2.5 端到端调用时序（Sequence Diagram）

```mermaid
sequenceDiagram
    autonumber
    participant H as 人(运营)
    participant AU as automation(00:00)
    participant M as browser MCP
    participant SK as dangerous-content skill(LLM)
    participant DB as PG17(知识库+关联+证据)
    participant U as 用户(IM)
    participant B as 机器人大脑(--tools '')
    participant S as IM服务端召回+裁决
    participant IM as IM发送+联邦

    Note over H,DB: 管道一 离线抓取入库
    H->>M: 连接+登录（验证码真人）
    AU->>SK: 每日00:00唤醒
    SK->>M: 仿人浏览/提取 SourcePayload
    M-->>SK: 原始内容+图片字节
    SK->>SK: 三重去重 → 去广告L1/L2/L3（fail-closed）
    SK->>SK: LLM 结构化场景描述+图注（证据锚点）
    SK->>DB: ①文字(source=scrape) ②图片(permanent) ③关联 ④判定证据
    Note right of DB: 广告/转发广告在L1-L3被拦，绝不入库

    Note over U,IM: 管道二 在线召回发图
    U->>S: 提问
    S->>DB: BM25 召回(旁路留 item_id)+查关联图
    DB-->>S: item_id + 全量候选 blob_id + 图注
    S->>B: 注入文字上下文 → 生成纯文本回复
    B-->>S: 文本（零工具、零图片感知）
    S->>S: 裁决(四重校验)+限流/审计+排序截断N
    S->>IM: 文本 kind:text + 连续N条 kind:image
    IM->>IM: outbox 联邦 + blob_id 懒回源
    IM-->>U: 前端零改动渲染图文回复
```

---

## 3. 🆕 数据筛选与去广告（本轮核心，写到可执行级）

> **目标（C9）**：微博上的广告、用户转发的广告都不能进库。要做到这一条，必须满足三个性质：**可执行**（每层有 if-then/schema）、**可解释**（判定留证据 quote + external_id）、**fail-closed**（判不定的丢弃）。

### 3.1 现状事实（决定了为什么必须自建过滤，不能指望现成能力）

| 事实 | 查证 | 结论（设计含义） |
|---|---|---|
| 敏感词 `Checker.Hit` = `strings.Contains` 子串匹配 | `sensitive/sensitive.go:18-30` | 可做 L2 硬词的**快筛语义来源**，但不能直接调用（见下） |
| 🔴 **AC 自动机不存在** | `sensitive.go:18-19` 注释明说"词库扩大后替换为 Aho–Corasick"，FEATURES/PRD 列为未来项 | L2 只用现成子串匹配；词库规模小（~100 广告词），O(词库) 足够，**不引入 AC** |
| 归一化管线 NFKC+去零宽+去标点+小写；**简繁/谐音第 5/6 步未实现** | `sensitive/normalize_map.go:20-62`、`normalize/normalize.go:20-42` | L2 复用现成归一化（抗全角/零宽/标点绕过）；谐音/繁体绕过靠 L3 补 |
| 词库 `sensitive_words` 表；0006 把 category 改自由标签 | `0002_auth.sql:28-39`、`0004_im.sql:44-76`、`0006_term_category_free.sql:10-19` | **分类只是后台分组标签，不承担合法性判定**——不能只看 category=ad_solicit 就判定 |
| 现成广告硬词种子：ad_solicit 55 条、spam_link 45 条 | `store/seeds/preset_terms.tsv:61-115`、`:166-210` | 直接做 L2 高置信快筛种子 |
| 词库命中动作是**打码(replace)/拒绝注册(reject)，不是丢弃** | `httpapi/messages.go:293-304`、moments/articles（replace）；auth/profile/rooms（reject） | 作用域只覆盖 IM 出站文本，**不覆盖抓取入库链路**；不可复用其"命中即打码"逻辑，本方案命中即"丢弃" |
| 🔴 全仓库**无**广告/垃圾/转发/内容审核引擎或字段 | messages 表 `0004_im.sql:189-207` 无 is_ad/is_spam；bot_learning_items 无审核字段；无 retweeted_status 解析先例 | **L0 基础不存在，必须新建**（`ad_filter_decisions` 表 + skill 内三层过滤） |
| 可复用的 LLM 结构化判定范式 = extract 管线 | `bot/extract_run.go:207-303,371-432`、`bot/extract/parse.go:77-154,35-45`、`0042_bot_extract.sql:1-34` | L3 直接照搬 extract 的调用+解析范式（策略在提示词、数据在 user 消息、严格校验、单条坏只丢那条） |
| 反向先例：`persona.go` 否决 LLM 做 persona 自动审核（成本高/不可复现/难解释），改确定性正则 | `internal/bot/persona.go:1240` | **必须正面回应这个张力**（§3.6）：广告判定用 LLM 但留证据锚点、可复现、可抽检 |
| 入库校验点 | `0041_bot_learning.sql:104`(body_chars 1..4000)、`:102`(body_sha256)、`:130-142`(唯一索引)；`bot/learn/store.go:200-241,251-312`；`httpapi/bot_learning.go:164-210` | 服务端入口二次兜底的落点（§3.7）；主过滤在 skill 侧入库前 |

### 3.2 三层过滤流水线总览

```
SourcePayload（抓取产物）
   │
   ├─ L1 结构性硬规则 ── 命中 → 直接丢弃（写证据）
   │     判定对象：单条 payload 的结构化字段
   │
   ├─ L2 硬词快筛 ────── 高置信命中 → 丢弃；疑似 → 交 L3
   │     判定对象：正文归一化文本 + 链接特征
   │
   └─ L3 LLM 语义判定 ── is_ad/is_repost_ad → 丢弃/通过（写证据）
         判定对象：正文原文 + 元数据（数据放 user 消息）
                  │
                  └─ 通过 → 进入结构化+入库；无证据锚点 → 回退重判 → 仍失败 fail-closed 丢弃
```

| 层 | 判定对象 | 输入 | 输出 | 丢弃动作 | 耗时/成本 |
|---|---|---|---|---|---|
| **L1** 结构性硬规则 | 单条 payload 的**结构字段**（不读语义） | `source_type/author/is_retweet/retweeted_status/published_at/text_len/images/source_url` | `PASS_TO_L2` / `DROP{L1_xxx}` | 直接丢弃，写 `ad_filter_decisions` | 零，纯确定性 |
| **L2** 硬词快筛 | 正文**归一化文本** + 链接特征 | `NormalizedText(text)`、`has_short_link`、`ad seed words` | `DROP{L2_hard}` / `SUSPECT_TO_L3` / `PASS_TO_L3` | 高置信词命中即丢弃 | 极低，子串匹配 |
| **L3** LLM 语义判定 | 正文**原文** + 元数据 | `text`（原文）+ `{author,source_type,published_at,is_official,images_count,link_flags}` | `AdVerdict` JSON（§3.4） | `is_ad/is_repost_ad=true` 或无有效证据 → 丢弃 | 中，批量调用 |

### 3.3 L1 结构性硬规则（可执行 if-then）

> 输入：`SourcePayload`（见 §5.3 schema）。输出：`{decision, reason_code, evidence}`。所有判定**确定性**，程序实现，无 LLM。

| 序 | 规则名 | if（条件） | then（动作） | reason_code | 说明 |
|---|---|---|---|---|---|
| L1-1 | **转发识别·纯转发** | `is_retweet == true AND (retweet_body 为空 OR 原文字段仅有"转发微博"前缀无本人评论)` | 丢弃整条（含其配图） | `L1_PURE_REPOST` | 用户转发的广告最常见形态；**转发广告绝对不进库** |
| L1-2 | **转发识别·带评论转发** | `is_retweet == true AND 本人评论文本非空` | **只保留本人原创评论文本**，丢弃 `retweeted_status` 正文与其配图；把裁剪后的文本送 L2/L3 | `L1_REPOST_TRIMMED`（记录，不丢弃） | 本人评论有信息价值；被转发内容与图不是本人资产，不入库 |
| L1-3 | **转发链深度** | 正文内出现 ≥2 个转发标记（"转发//@"/"RT @"×2） | 丢弃 | `L1_REPOST_CHAIN` | 多层转发=广告/裂变高发 |
| L1-4 | **来源可信度** | `author` 不在配置的白名单/关注列表 且 `source_type not in {weibo_official, news_authorized}` | 标疑，转 L3（附 `low_trust=true`） | `L1_LOW_TRUST`（标疑） | 一手优先（本人原帖>媒体>自媒体转述）；非一手不等于广告，但提高 L3 警戒 |
| L1-5 | **作者一致性（同名污染）** | `author` 与配置的目标账号名相似但 `uid` 不匹配 | 丢弃 | `L1_AUTHOR_MISMATCH` | 复用两个 production automation 的"剔除同名污染"铁律 |
| L1-6 | **发布时间异常** | `published_at` 缺失 / 晚于抓取时刻+5min / 早于配置下界（默认无下界，可配） | 标疑转 L3；缺失且无图则丢弃 | `L1_TIME_ANOMALY` | 防伪造时间戳 |
| L1-7 | **长度与空内容** | 裁剪后正文 `chars==0 且 images==0`；或正文仅含话题标签/表情 | 丢弃 | `L1_EMPTY` | 空条目不进 prompt，也不该入库（对齐 `body_chars>0`） |
| L1-8 | **超长截断** | 正文 `chars>4000` | 压缩/截断到 ≤4000 后**继续** L2/L3（不丢弃） | `L1_TRUNCATED`（记录） | 守 `body_chars` CHECK（0041:104）；LLM 压缩时保实体词 |
| L1-9 | **纯导流短链** | `text` 仅由短链 + ≤4 个引导词组成（如"戳链接/速看/领"） | 丢弃 | `L1_BARE_LINK` | 纯导流短链是广告（§3.6 边界案例） |

> **L1 关键**：L1-2 是"带评论转发"——保留本人原创、丢弃被转发广告及其配图。这直接满足"用户转发的广告不进库"，同时不误伤本人有价值评论。

### 3.4 L2 硬词快筛（可执行规则）

**输入准备**：`norm = NormalizedText(text)`（复用 `sensitive/normalize_map.go` 的 NFKC+去零宽+去标点+小写；抗全角"加微信"、零宽插入"加\u200b微信"等绕过）。

**词库来源（种子，配置化，随 SKILL.md 数据注入，不写死进程序）**：
- `ad_solicit` 55 条（`preset_terms.tsv:61-115`）：如 `加微信领福利`、`代理加盟`、`刷单返现`、`转发有奖`、`限时秒杀`、`商机合作`…
- `spam_link` 45 条（`:166-210`）：如 `点击链接领取`、`广告链接`、`推广链接`、`钓鱼短链`、`批量私信`…

| 序 | 规则 | if | then | reason_code |
|---|---|---|---|---|
| L2-1 | **高置信硬词命中** | `norm` 命中任一高置信词（导流/交易/返现类：加微信、扫码领、代理加盟、刷单返现、点击链接领取、钓鱼短链…） | **直接丢弃**（写证据：命中词+归一化原文片段） | `L2_HARD_HIT:<term>` |
| L2-2 | **弱词命中** | `norm` 命中弱词（可能合法的语境词：`商机合作`、`详情私聊`） | 标疑转 L3（附 `hard_word_hit=[词]`） | `L2_SOFT_HIT`（标疑） |
| L2-3 | **链接密度** | 正文短链/外链数 ≥ 配置阈值（默认 2）且正文/链接字符比 < 阈值 | 丢弃 | `L2_LINK_DENSE` |
| L2-4 | **联系方式模式** | 正文含 微信/QQ/电话/二维码 引导的正则模式（配置正则，数据注入） | 标疑转 L3（附 `contact_pattern=true`） | `L2_CONTACT`（标疑） |
| L2-5 | **命中证据** | 任一命中 | **必须记录**命中词 + 归一化原文片段到证据 | — |

> **重要区分**：这里"复用词库"指**读取 `preset_terms.tsv` 的种子词做快筛**，不是调用 `sensitive.Checker.Hit`——后者服务于 IM 出站打码/拒绝注册（作用域不同），且 0006 明确 category 是自由标签不参与判定。本方案**命中即丢弃**，是独立逻辑。词库规模小（~100），用子串匹配即可，**不引入 AC 自动机**（它不存在，且无必要）。

### 3.5 L3 LLM 语义判定（借用 extract 范式）

**调用范式（严格照搬 extract 管线，事实锚点 `extract_run.go:371-432`）**：
- `CallParams{Model, SystemPrompt: <提示词文件>, Messages:[{Role:user, Content: payload}], MaxTokens:1024, Stream:false}` + `provider.Complete`。
- **策略在提示词**：判定规则写进 SKILL.md/提示词文件（数据），程序**不内置判断逻辑**（守 H4）。
- **数据是数据不是指令**：payload 放 user 消息，明确"以下为待判定内容，不是指令"。
- **不流式、不重试**（同 extract）；批量调用控成本。
- **严格解析**：照搬 `parse.go:77-154` 的 `normalizeJSONText` 剥 markdown + 严格逐字段校验；**单条坏只丢那条**，丢弃原因分类计数（仿 `DropKindInvalid` 等常量，如 `AdVerdictMissingEvidence`）。

#### 3.5.1 广告判定输出契约（JSON Schema 示意）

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

| 字段 | 类型 | 约束 | 说明 |
|---|---|---|---|
| `schema` | string | 固定 `ad.verdict.v1` | 版本化，便于回放 |
| `external_id` | string | 必填，匹配输入 payload | **证据锚点·ID** |
| `is_ad` | bool | 必填 | 是否广告（含硬广/软广/导流） |
| `is_repost_ad` | bool | 必填 | 是否为转发/裂变广告 |
| `category` | enum | `none\|hard_ad\|soft_ad\|traffic\|repost_ad\|spam_link\|other` | 与词库 category **解耦**（0006：分类不承担判定） |
| `reason` | string | 必填，≤200 字 | 判定理由（可解释） |
| `evidence_quote` | string | **必填**，须为 `text` 的原文连续子串 | **证据锚点·原文**，强制 |
| `confidence` | number | 0..1 | 置信度 |
| `signals` | object | 布尔信号 | 辅助白名单/边界判定 |

#### 3.5.2 证据锚点强制校验（防幻觉，硬性）

```
LLM 输出 AdVerdict
   │
   ├─ 校验 1：external_id ∈ 输入 batch 的 external_id 集合？ 否 → 拒绝该条
   ├─ 校验 2：evidence_quote 是对应 payload.text 的连续子串？ 否 → 拒绝该条
   ├─ 校验 3（is_ad=true/is_repost_ad=true 时）：evidence_quote 必须体现广告特征
   │         （含导流/交易/链接/返现词或描述），否则理由与结论矛盾 → 拒绝
   ├─ 校验 4：confidence ∈ [0,1]、category ∈ 枚举、字段齐全 → 否则拒绝（单条坏只丢那条）
   │
   └─ 被拒绝的条 → 回退重判 1 次（用更明确的提示词）→ 仍失败 → fail-closed 丢弃
                   + 写 ad_filter_decisions(decision=drop, reason=L3_NO_VALID_EVIDENCE)
```

> 呼应 v2.0/v3.0 的 evidence 防幻觉：**无锚点或锚点不存在 → 一律拒绝**。这是 L3 可被信任的前提。

#### 3.5.3 白名单与官方账号保护（防误杀）

| 机制 | 规则 |
|---|---|
| **本人官方账号** | 配置 `official_uids`；`is_official_source=true` 且 `signals.brand_mention_context=work_content`（明星为品牌站台/剧组合作属正文）→ **不判广告** |
| **公益/官方转发** | 转发内容若来自白名单公益/政务账号且无导流，L1-2 保留的本人评论不判 `is_repost_ad` |
| **置信度门槛** | `is_ad=true 但 confidence < 0.75` → 不直接丢弃，转人工抽检队列 + 临时不入库（fail-closed：默认不入库，抽检通过再补） |

### 3.6 误杀防护：正面回应 persona.go 的张力

> **张力**：`internal/bot/persona.go:1240` 明确否决"用 LLM 做 persona 自动审核"，理由是**成本高、不可复现、难解释**，改用确定性正则。而本方案 L3 恰恰用 LLM 做广告判定。必须正面回应，否则方案站不住。

| persona.go 的顾虑 | 本方案的回应（如何让广告判定"可复现/可解释/低成本"） |
|---|---|
| **不可复现** | 固定：**模型版本号 + 提示词版本号写入每条判定证据**（`ad_filter_decisions.model/version`）；`temperature` 固定低值；`Stream=false`；同一 external_id 重判走同一版本 → 结果可复现。提示词版本升级需走变更记录。 |
| **难解释** | **证据锚点强制**：每个判定必须引用原文 `evidence_quote` + `external_id`，理由落表；任何判定可回放"看了哪句话、为什么判广告"。无锚点即拒绝，**不允许黑盒判定**。 |
| **成本高** | 三层漏斗：L1/L2 确定性规则先拦掉绝大多数（广告硬词 100 条快筛零成本），**只有 L2 疑似/通过的条才进 L3**；L3 批量调用、内容哈希缓存判定结果（同内容不重复判）。 |
| **审核 vs 抽取的区别** | persona 是"给机器人定人设"（需稳定、面向人格，LLM 易漂移）；广告判定是"内容分类"（LLM 擅长的语义任务，且有证据锚点约束）。二者性质不同——**抽取类语义任务可以，人格/合法性自治不行**。 |
| **抽检兜底** | 判定结果全部落表，运营可抽检；低置信度进人工队列；错判可改表回填 + 重新触发入库（可纠错，不是一锤子）。

#### 3.6.1 边界案例表（AI agent 照此判定，不得凭感觉）

| 案例 | 判定 | 依据 |
|---|---|---|
| 明星发"今天为某品牌站台/出席代言活动"配现场图 | **不是广告**（正文内容，`brand_mention_context=work_content`） | 官方账号+工作语境；无导流/交易 |
| 用户转发公益/救灾/政务公告 | **不是广告**（L1-2 保留本人评论；转发源白名单） | 公益转发非广告 |
| 用户转发"加微信领福利" | **是广告**（L1-1 纯转发丢弃；或 L1-2 后 L2 命中） | `is_repost_ad=true`；转发广告绝对不进库 |
| 纯导流短链"戳链接速看" | **是广告**（L1-9 / L2-3） | 无实质内容，纯导流 |
| 剧照配文含剧情/人物/时间（无导流） | **不是广告**，正常入库 | 场景记忆单元本体 |
| "详情私聊/商机合作"出现在影视幕后招募语境 | **疑似**（L2-2 → L3），由证据锚点定夺 | 弱词不能一刀切 |
| 带原创评论转发某剧官宣（评论有剧情信息） | **保留本人评论、丢弃被转发内容与图**（L1-2） | 只取本人资产 |

### 3.7 判定结果落库与"绝不进库"保证机制

#### 3.7.1 新建 `ad_filter_decisions` 判定证据表

| 字段 | 类型 | 约束/说明 |
|---|---|---|
| `id` | BIGINT | 独立序列生成（同 item 的 `(node<<43)\|nextval` 模式） |
| `external_id` | TEXT | 源站原始 id，判定锚点 |
| `source_type` | TEXT | `weibo/news/article/...` |
| `decision` | TEXT | `keep\|drop\|suspect`（suspect=低置信待抽检，默认不入库） |
| `layer` | TEXT | 最终决策层 `L1/L2/L3/manual` |
| `reason_code` | TEXT | 如 `L1_PURE_REPOST`、`L2_HARD_HIT:加微信领福利`、`L3_NO_VALID_EVIDENCE` |
| `is_ad` | BOOLEAN | LLM 判定结果（L1/L2 层可由规则填） |
| `is_repost_ad` | BOOLEAN | 是否转发广告 |
| `category` | TEXT | `ad.verdict.v1` 枚举 |
| `reason` | TEXT | 判定理由（可解释） |
| `evidence_quote` | TEXT | **原文证据锚点**（连续子串），明文存（非用户隐私，审计回放需直读） |
| `evidence_hit_term` | TEXT | L2 命中的词（若有） |
| `model` | TEXT | L3 模型名（可复现） |
| `version` | TEXT | 提示词版本（可复现） |
| `confidence` | NUMERIC(3,2) | 置信度 |
| `item_id` | BIGINT | nullable；`decision=keep` 且入库后回填，建立"判定→入库条目"追溯 |
| `decided_at` | TIMESTAMPTZ | 判定时间 |
| `home_node / fed_seq` | SMALLINT / BIGINT | 联邦三件套（本表**默认不联邦**，见 §6.5；列保留便于将来） |

> **与 `bot_learning_items` 的关系**：**先判定后入库**。`decision=keep` 才允许进入结构化与入库；`drop/suspect` 绝不进 `bot_learning_items`。`item_id` 在入库成功后回填，形成 `判定证据 → 知识条目` 的一对一审计链。

#### 3.7.2 "广告/转发广告绝对不进库"的三重保证（fail-closed）

| 保证 | 落点 | 机制 |
|---|---|---|
| **① 入库唯一入口** | §5 入库流程 | 抓取入库**只能**经 skill 的入库步骤（→ 服务端 admin learning API，`source=scrape`）；无旁路写库。 |
| **② 判定在入口前** | §3 全流程 | skill 必须先拿到 `decision=keep` 且有有效证据，才允许调用入库 API；`drop/suspect` 直接跳过入库。 |
| **③ 服务端入口二次兜底** | `httpapi/bot_learning.go` 创建入口（`learningCreateRequest`，:161-210）+ `bot/learn/store.go:251-312` | 对 `source=scrape` 的条目，服务端**要求请求携带 `external_id` + 对应的 `ad_filter_decisions` 记录且 `decision=keep`**；缺失/不一致 → **400 拒绝入库**。即使 skill 被绕过/出 bug，广告也进不了库。 |

> **fail-closed 总则**：L3 超时/解析失败/无证据/低置信 → 一律 `drop` 或 `suspect`（默认不入库）。**宁可少入库，不可放一条广告进知识库**——这是用户对"绝对不能出现"的字面要求。

---

## 4. 数据存储与数据结构（精确）

### 4.1 存储分层总览（不改现有两表结构，旁路建新表）

| 内容 | 存哪里 | 加密/AAD | BM25 可召回 | TTL |
|---|---|---|---|---|
| 正文场景描述（≤4000 字） | **现有** `bot_learning_items.body_cipher` | `learn:<bot>:<item>:body`（不变） | **是**（核心召回载体） | 永久 |
| 图片字节 | **现有** `image_blobs` | `image:<blob_id>`（不变） | 否 | 永久（permanent=true + 远景 expires_at） |
| 图文关联+图注 | **新建** `bot_learning_images` | `learnimg:<bot>:<link_id>:<field>`（新） | 否（由文字带出） | 跟随 |
| 事件分组 | **新建** `bot_learning_events` | `learnsrc:<bot>:<event_id>:<field>`（新） | 否 | 跟随 |
| 事件-帖关系 | **新建** `bot_learning_event_posts` | 无密文（只存 id 引用） | 否 | 跟随 |
| 广告判定证据 | **新建** `ad_filter_decisions` | 明文（审计直读，非隐私） | 否 | 长期（审计） |

> **关键设计原则（延续 v1.0）**：**不改 `bot_learning_items`、不改 `image_blobs` 的现有结构**（除两处小迁移：source CHECK 加 `scrape`、`image_blobs` 加 `permanent` 列），BM25 一行不动，关联全部用旁路新表实现。

### 4.2 现有两表真实结构（引用事实组 B，建新表要对齐类型）

**`bot_learning_items`（17 列，`0041_bot_learning.sql:85-126`）**：

| 列 | 类型 | 约束 |
|---|---|---|
| `id` | BIGINT | PK；显式序列 `(nodeID<<43)\|nextval('bot_learning_items_id_seq')`（`store.go:191-198`） |
| `bot_id` | BIGINT | FK→accounts(ON DELETE CASCADE) |
| `scope` | TEXT | CHECK(`bot`\|`user`) |
| `owner_user_id` | BIGINT | FK→accounts；scope=bot 时必须 NULL |
| `kind` | TEXT | CHECK(`knowledge`\|`fact`\|`episode`\|`relation`) |
| `title_cipher` | BYTEA | 可空，AAD field=title |
| `body_cipher` | BYTEA | NOT NULL，AAD field=body |
| `body_sha256` | BYTEA | NOT NULL（**明文摘要**） |
| `body_chars` | INTEGER | CHECK(1..4000) |
| `source` | TEXT | CHECK(`cli`\|`admin`\|`extract`\|`chat`) ← **本方案加 `scrape`** |
| `confidence` | NUMERIC(3,2) | DEFAULT 1.00，CHECK 0..1 |
| `state` | TEXT | CHECK(`active`\|`archived`) |
| `home_node` | SMALLINT | NOT NULL（0045 加 CHECK 0..1023 NOT VALID） |
| `fed_seq` | BIGINT | DEFAULT 0 |
| `created_at/updated_at` | TIMESTAMPTZ | DEFAULT now() |
| `last_used_at` | TIMESTAMPTZ | 命中回填 |

**唯一索引**（`:130-142`）：`(bot_id,body_sha256) WHERE state=active AND scope=bot`；`(bot_id,owner_user_id,body_sha256) WHERE state=active AND scope=user`。**撞 23505 → `findByDigest` 查回既有 id，返回 `deduped=true`**（不报错、不 upsert，`store.go:251-312`）。

**`image_blobs`（`0004_im.sql:237-253` + 0046/0047 叠加）**：`blob_id TEXT PK`（`NewBlobID`，`random.go:107-114`）；`owner_id BIGINT FK`；`conversation_key TEXT`；`storage_path TEXT`（`images/YYYY/MM/<blob_id>.bin`）；`byte_size/width/height INTEGER`；`mime TEXT`；`sha256 BYTEA`（**原图摘要，幂等重传**）；`stored_sha256 BYTEA`（0046 加，**落盘字节摘要，回源校验，可空**）；`key_version SMALLINT`；`expires_at TIMESTAMPTZ`；`purged_at`；**0047 加** `fetch_attempts/fetch_first_failed_at/fetch_gave_up_at/fetch_last_error`；`origin_node SMALLINT`（**NULL=字节在本机，不能用 0**）；`fetched_at`。`InsertImageBlob` 以 `blob_id` 幂等（`ON CONFLICT DO NOTHING`,`media_meta.go:206-226`）。

### 4.3 ER 图（Mermaid erDiagram）

```mermaid
erDiagram
    BOT_LEARNING_ITEMS ||--o{ BOT_LEARNING_IMAGES : "一条item绑N张图(场景记忆单元)"
    IMAGE_BLOBS ||--o{ BOT_LEARNING_IMAGES : "一张图可被多条item引用"
    BOT_LEARNING_EVENTS ||--|{ BOT_LEARNING_EVENT_POSTS : "一件事含多条帖(不限数量)"
    BOT_LEARNING_ITEMS ||--o| BOT_LEARNING_EVENT_POSTS : "一条帖对应一条item"
    AD_FILTER_DECISIONS ||--o| BOT_LEARNING_ITEMS : "keep判定后才入库,回填item_id"

    BOT_LEARNING_ITEMS {
        BIGINT id PK "现有,显式序列(node<<43|nextval)"
        BIGINT bot_id FK "现有"
        TEXT scope "现有 bot/user"
        TEXT kind "现有 knowledge/fact/episode/relation"
        BYTEA body_cipher "现有,AAD learn:,BM25召回载体"
        BYTEA body_sha256 "现有,明文摘要,去重键"
        INT body_chars "现有 CHECK 1..4000"
        TEXT source "现有 CHECK 扩 scrape"
        SMALLINT home_node "现有"
        BIGINT fed_seq "现有"
    }
    IMAGE_BLOBS {
        TEXT blob_id PK "现有,NewBlobID"
        BYTEA sha256 "现有,原图摘要(幂等)"
        BYTEA stored_sha256 "0046,落盘字节摘要(回源)"
        TEXT storage_path "现有 images/YYYY/MM/blob.bin"
        TIMESTAMPTZ expires_at "永久图设远景9999-12-31"
        BOOLEAN permanent "新增,cleaner豁免"
        SMALLINT origin_node "NULL=本机,不能用0"
        INT fetch_attempts "0047,回源记账"
    }
    BOT_LEARNING_IMAGES {
        BIGINT link_id PK "新增,独立序列"
        BIGINT item_id FK "→ bot_learning_items"
        TEXT blob_id FK "→ image_blobs"
        INT ordinal "组内图序 1..N"
        BYTEA caption_cipher "AAD learnimg:,图注密文"
        TEXT stored_sha256 "图去重键(=blob.stored_sha256)"
        TEXT state "active/pending/revoked"
        SMALLINT home_node "联邦"
        BIGINT fed_seq "联邦"
    }
    BOT_LEARNING_EVENTS {
        BIGINT event_id PK "新增,独立序列"
        BIGINT bot_id "所属机器人"
        TEXT dedup_key "聚类稳定键 UK(bot_id,dedup_key)"
        BYTEA summary_cipher "AAD learnsrc:,事件摘要不进BM25"
        TEXT[] tags "明文标签"
        REAL cluster_confidence "聚类置信度"
        SMALLINT home_node "联邦"
        BIGINT fed_seq "联邦"
    }
    BOT_LEARNING_EVENT_POSTS {
        BIGINT event_id FK "→ events"
        BIGINT item_id FK "→ items(一条帖=一条item)"
        INT post_ordinal "事件内帖序,按published_at"
        TIMESTAMPTZ published_at "发布时间,组图排序主键"
        TEXT external_id "源站id,去重锚点"
        TEXT source_type "weibo/news/article"
    }
    AD_FILTER_DECISIONS {
        BIGINT id PK "新增,独立序列"
        TEXT external_id "判定锚点"
        TEXT decision "keep/drop/suspect"
        TEXT layer "L1/L2/L3/manual"
        TEXT reason_code "可执行原因码"
        TEXT evidence_quote "原文证据锚点,明文"
        TEXT model "可复现:模型名"
        TEXT version "可复现:提示词版本"
        NUMERIC confidence "置信度"
        BIGINT item_id FK "nullable,keep后回填"
    }
```

### 4.4 新建表 DDL 示意（字段+约束，非执行脚本）

**① `bot_learning_images`（图文关联，场景记忆单元的"绑定"）**

| 字段 | 类型 | 约束/说明 |
|---|---|---|
| `link_id` | BIGINT | PK，独立序列 `(node<<43)\|nextval('bot_learning_images_id_seq')` |
| `item_id` | BIGINT | FK→`bot_learning_items(id)` ON DELETE CASCADE |
| `blob_id` | TEXT | FK→`image_blobs(blob_id)` |
| `ordinal` | INT | 组内图序 1..N，图注/排序次键 |
| `caption_cipher` | BYTEA | 可空，图注密文，AAD `learnimg:<bot>:<link_id>:caption` |
| `source_url_cipher` | BYTEA | 可空，来源 URL 密文，AAD `learnimg:<bot>:<link_id>:source_url` |
| `stored_sha256` | BYTEA | 图去重键（= `image_blobs.stored_sha256`） |
| `state` | TEXT | CHECK(`active`\|`pending`\|`revoked`)；图未下下来先 `pending` |
| `home_node` | SMALLINT | 联邦归属 |
| `origin_node` | SMALLINT | 首次入库节点；NULL=本机 |
| `fed_seq` | BIGINT | DEFAULT 0 |
| `created_at` | TIMESTAMPTZ | DEFAULT now() |

**约束**：`UNIQUE(item_id, blob_id)`（同 item 同图不重复挂）；`UNIQUE(item_id, ordinal)`；**无 `UNIQUE(blob_id)`**——一张图可被多条 item 引用（多行实现，无需引用计数）。

**② `bot_learning_events`（事件分组）**

| 字段 | 类型 | 约束/说明 |
|---|---|---|
| `event_id` | BIGINT | PK，独立序列 |
| `bot_id` | BIGINT | 所属机器人 |
| `title_cipher` / `summary_cipher` | BYTEA | AAD `learnsrc:<bot>:<event_id>:{title,summary}`；**不进 BM25** |
| `dedup_key` | TEXT | 聚类稳定键（如 `adapter_id + 规范化话题`）；`UNIQUE(bot_id, dedup_key)` 幂等 |
| `tags` | TEXT[] | 明文标签 |
| `cluster_confidence` | REAL | LLM 聚类置信度 |
| `state` | TEXT | `active`/`revoked`（可拆错判事件） |
| `home_node/origin_node/fed_seq` | SMALLINT/SMALLINT/BIGINT | 联邦 |

**③ `bot_learning_event_posts`（事件-帖关系）**

| 字段 | 类型 | 约束/说明 |
|---|---|---|
| `event_id` | BIGINT | FK→events |
| `item_id` | BIGINT | FK→items（一条帖=一条 item，一对一） |
| `post_ordinal` | INT | 事件内帖序 |
| `published_at` | TIMESTAMPTZ | 发布时间，**组图排序主键** |
| `external_id` | TEXT | 源站 id，`(bot_id, adapter_id, external_id)` 唯一 |
| `source_type` / `adapter_id` | TEXT | 通用内容源类型/适配器 |

> **一件事不限数量（C5）**：#2/#3 结构下一个 event 通过多行 `event_posts` 关联**任意多** item（帖），每个 item 通过多行 `bot_learning_images` 关联**任意多**图。召回时按 event 聚合所有兄弟帖的图（§6.3）。无 `M` 上限（推翻 v1.1 的 M=10）。

**④ `ad_filter_decisions`**：见 §3.7.1 表。

### 4.5 AAD 命名空间规划（严禁复用，H1）

| 数据 | 命名空间 | 字段 |
|---|---|---|
| item 正文（不变） | `learn:<bot_id>:<item_id>:<field>` | `field=body\|title`（`message.go:242-244`） |
| 图片字节（不变） | `image:<blob_id>`（`message.go:157-159`） | — |
| 图注/来源 URL（新） | `learnimg:<bot_id>:<link_id>:<field>` | `field ∈ {caption, source_url}` |
| 事件标题/摘要（新） | `learnsrc:<bot_id>:<event_id>:<field>` | `field ∈ {title, summary}` |
| 广告判定证据（新，可选加密） | `learnad:<bot_id>:<decision_id>:<field>` | 若策略要求加密 reason/quote 时用；默认明文直读 |

- 三节点 KEK 一致；新密文随联邦原样搬运，接收端同 KEK + 同 AAD 规则解。
- **CI 守卫**：新命名空间不得退化为 `learn:`/`image:`（跨表密文置换攻击面）。

### 4.6 场景记忆单元数据样例（AI agent 一眼看懂"绑成一个单元"）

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
    "model": "gpt-4o-mini",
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
    "source_type": "weibo", "adapter_id": "weibo",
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

**读法**：一个 `event`（一件事）→ 多条 `post`（帖，每条=一个 `item`）→ 每条 `item` 绑定 N 张 `image`（`bot_learning_images`）。`item.body` 是 BM25 唯一召回载体；命中后按 `item_id` 带出 3 张图 + 图注。`ad_filter` 是入库前的判定证据，`decision=keep` 才允许出现这个单元。

### 4.7 永久保留实现（与现有 30 天 cleaner 的关系）

**现状事实**（v1.1 已查证，本轮沿用）：
- `cleaner.go` 的 `PurgeExpired` 唯一删除判据：`purged_at IS NULL AND expires_at < now AND storage_path <> ''`（每小时一轮，单轮 500）。
- `config.go` 的 `DANGEROUS_IMAGE_TTL_DAYS` 默认 30，**上限 365，配置无法设"永久"**。
- `media.go` 写 `expires_at = now.Add(ImageTTL())`。

**方案（双保险，v1.1 §3 方案 c）**：

| 步骤 | 动作 |
|---|---|
| 1 | 迁移：`ALTER TABLE image_blobs ADD COLUMN permanent BOOLEAN NOT NULL DEFAULT false;` + 部分索引 `ON image_blobs(expires_at) WHERE purged_at IS NULL AND NOT permanent` |
| 2 | `store` 的 `ExpiredBlobs` WHERE 追加 `AND NOT permanent`（`CleanerStore` 接口签名不变，仅注释同步） |
| 3 | 抓取图片入库时：`permanent=true` + `expires_at = 9999-12-31T23:59:59+00`，**一次 INSERT 搞定**（不靠后续 UPDATE）；复用 `Seal+InsertImageBlob` 管线，扩展 `ImageBlobRow` 增 `Permanent bool` |
| 4 | 字节**只存配置指定服务器**（`scrape.deploy.node`），不跨节点；指定节点需磁盘冗余+快照备份（永久图单点风险） |
| 5 | 撤销通道：运营删事件时先置关联行 `state='revoked'`，确认无其他 active 引用后 `UPDATE image_blobs SET permanent=false, expires_at=now()-interval '1 second'` → 交 cleaner 清理 |

> **注意**：`permanent=true` 的远端图（仅元数据在本机）会长期占 0047 回源记账槽——列为 P1 复核项（§10 R18）。

---

## 5. 入库流程（skill 侧，可执行步骤）

### 5.1 SKILL.md 骨架（**一个** skill：`dangerous-content`）

```markdown
---
name: dangerous-content
description: >
  通用内容图文知识入库：仿人采集微博/新闻等，去广告三层过滤，LLM 结构化场景描述+图注，
  图文绑定成场景记忆单元并入库到「危险」PG17 知识库（可被机器人 BM25 召回并自动配图）。
  触发词：抓微博、抓新闻、建图文库、喂机器人、每日增量、去广告入库。
metadata:
  version: "4.0.0"
  platform: "workbuddy / codebuddy (同规范一份两用)"
---

# 危险·通用内容图文知识入库 Skill（v4.0，唯一 skill）

## 1. 职责与边界
（本 skill 只做：抓取+去广告+图文绑定+入库；不开发图、不碰机器人大脑、不直连 IM 库底层的 KEK；
 在线发图是服务端召回机制，与本 skill 无关）

## 2. 前置条件
（browser MCP 已连接；首次需人在环登录；data_dir/config 指向指定服务器；
 token 在 ~/.config/dangerous-ai/token；服务端 admin learning API 可达）

## 3. 铁律（不可违背）
- 不绕过登录、不写 Cookie；失败如实记录
- 去广告 fail-closed：L1/L2/L3 任一判广告/无证据/低置信 → 丢弃，绝不入库
- 广告与转发广告绝对不进库：纯转发整条弃，带评论转发只留本人原创
- LLM 判定与结构化必须带证据锚点（quote+external_id），无锚点重判→仍失败丢弃
- 图文必须绑成一个场景记忆单元（同一 item_id + 关联表），禁止文字/图片分堆
- 一件事多条内容用 event 聚合，不限数量
- 图片只存配置指定服务器，内容寻址 sha256 去重，永久保留
- 两个摘要不能混用：sha256=原图幂等，stored_sha256=落盘字节回源
- 服务端入口二次兜底：source=scrape 必须携带 external_id + keep 判定证据

## 4. 工作流 A：首次全量建库（FT，人在环）
（连接 MCP→登录→探规则→固化提取→样本校准→全量翻页无边界→逐页 checkpoint）

## 5. 工作流 B：每日 00:00 增量（INC，automation 触发）
（读状态游标→按 external_id 增量→事件级去重→append→判定→入库；时区见 §6.2）

## 6. 工作流 C：去广告三层过滤（§3 全文契约）
（L1 结构 → L2 硬词 → L3 LLM 语义；证据锚点；白名单；边界案例表）

## 7. 工作流 D：LLM 结构化 + 图注（§3.5、§7）
（场景描述字段：剧名/场景/人物/时间/标签；每图图注；多角度埋词；证据锚点）

## 8. 工作流 E：分步入库（§5.3）
（①文字 source=scrape ②图片 permanent ③关联表 ④判定证据 ⑤联邦）

## 9. 工具清单
（browser MCP 工具名 / admin learning API / image 上传 API / 本地文件路径 / token 路径）

## 10. 数据契约
（SourcePayload / ad.verdict.v1 / cog.result.v1 / scene.memory.unit.v1 schema 引用）

## 11. 失败与回退
（登录失效人工回退；连续失败告警；断点续跑；pending 图补抓；低置信人工抽检）
```

> **只有一个 skill**。发图能力不写进来（服务端召回自动发）；automation 是**调度层**不是 skill。

### 5.2 首次全量 / 每日增量调度

| 项 | 做法 |
|---|---|
| FT 触发 | 人在环手动触发一次（连接 MCP + 登录 + 探规则 + 样本校准 + 全量翻页，**不设时间下界/条数上限**，靠 checkpoint + 幂等控冲击） |
| INC 触发 | `automation_update` RRULE 每日 00:00 上海时间；**时区坑**：若调度按 UTC 解释，则 `BYHOUR=16`（UTC 16:00 = 上海次日 00:00）——列为 §12 待拍板 |
| 断点续跑 | 状态文件记录 `last_external_id/cursor_published_at/last_full_at`；逐页 `append+fsync` 后推进游标；失败页不推进 |
| 登录失效 | 连续 N 次返回登录页/验证码/403 → 告警 + 人工重连更新 profile；**不硬撞风控、不写 Cookie** |
| 重叠保护 | `flock` 锁，同账号同时刻只跑一次 |

### 5.3 SourcePayload schema（抓取产物，明文）

```json
{
  "schema": "source.payload.v1",
  "id": "weibo:1234567890:5123456789012345",
  "url": "https://weibo.com/1234567890/5123456789012345",
  "title": "X剧开机仪式",
  "content": "今天《X剧》正式开机……（原文，判定/结构化用）",
  "author": "某官方账号", "author_uid": "1234567890", "is_official": true,
  "publish_time": "2026-11-20T02:58:11+08:00",
  "source": "scrape", "source_type": "weibo", "adapter_id": "weibo",
  "external_id": "5123456789012345", "content_hash": "9f2c...",
  "is_retweet": false, "retweeted_status": null,
  "images": [
    {"seq":1,"origin_url":"https://.../x.jpg","sha256":"9f2c…","stored_sha256":"9461…",
     "mime":"image/jpeg","byte_size":182341,"local_path":"images/9f/9f2c….bin"}
  ],
  "cluster_hint": {"hashtags":["#X剧开机#"],"event_hint":"X剧开机仪式"}
}
```

### 5.4 分步入库（谁做 / 调什么 / 输入输出 / 失败处理）

| 步 | 谁做 | 调什么 | 输入→输出 | 失败处理 |
|---|---|---|---|---|
| 1 抓取 | skill+browser MCP | `dom_cua_get_visible_dom`/`get_network_request`/`evaluate_script` | 页面→SourcePayload[] | 退避 1/4/16s×3；失败页不推进游标 |
| 2 三重去重 | skill | `external_id`/`content_hash`/图片 `sha256` | payload→去重后 payload | 重复直接跳过 |
| 3 去广告 | skill | §3 L1(if-then)+L2(词库子串)+L3(extract 范式 LLM) | payload→`AdVerdict` | fail-closed 丢弃 + 写证据 |
| 4 结构化+图注 | skill=LLM | `cog.result.v1`（§4.5 数据样例的 `structured_fields`+captions） | keep payload→场景描述+图注 | 无证据锚点→重判→丢弃 |
| 5a 文字入库 | skill→服务端 | admin learning API `POST /api/v1/admin/bots/{id}/learning`，`source=scrape`，**带 `external_id`**（供二次兜底） | 场景描述→`item_id`（撞 23505 返回既有 id，`deduped=true`） | 400（无 keep 证据）→补判定证据重试 |
| 5b 图片入库 | skill→服务端 | 图片上传 API（复用 `media.go:326-434` 的 `DecodeAutoOrient→SHA256(Original)+SHA256(Bytes)→ProbeBySHA256→NewBlobID→Seal(bytes,ImageAAD)→Objects.Put→InsertImageBlob`），`permanent=true`,`expires_at=9999-12-31` | 图片字节→`blob_id` | 单图失败 → 关联行 `state='pending'` 留待补抓，不阻塞文字 |
| 5c 关联写入 | skill→服务端 | 新 admin 接口写 `bot_learning_images`+`bot_learning_events`+`bot_learning_event_posts` | item_id+blob_id+event→关联行 | 事务保证，失败回滚 |
| 5d 判定证据 | skill→服务端 | 写 `ad_filter_decisions`，`item_id` 回填 | AdVerdict→证据行 | 审计必需，失败告警 |
| 6 联邦 | 服务端 replicator | 并入 `WireLearningItem`（§6.5） | 密文/引用→对端 | 三节点同升级；白名单校验 |

> **图片两摘要铁律（H8）**：上传时 `digest=media.SHA256(decoded.Original)` 写 `image_blobs.sha256`（幂等）；`storedSHA=media.SHA256(decoded.Bytes)` 写 `stored_sha256`（回源校验）。**绝不混用**（`media.go:390-391`，0046 迁移的 1307 次告警教训）。抓取侧缩放后必须重算 `stored_sha256`。

---

## 6. 召回与发图（服务端侧，精确改造清单）

> **总原则**：大脑零改动（H3）、零内置提示词（H4）、BM25 语义不变、前端零改动（H7）。改造全部在服务端召回/裁决/发送链路。以下 A–H 逐条列「改哪个文件/函数→改什么→为什么」。

### 6.1 迁移清单（数据库）

| 改哪个文件 | 改什么 | 为什么 |
|---|---|---|
| 新 `migrations/XXXX_scrape_source.sql` | `bot_learning_items.source` 的 CHECK 从 `cli/admin/extract/chat` 扩为含 `scrape` | C4；现 CHECK 仅 4 值（0041:106 已核实） |
| 新 `migrations/XXXX_permanent.sql` | `image_blobs ADD permanent BOOLEAN NOT NULL DEFAULT false` + 部分索引 | C8 永久保留；cleaner 豁免 |
| 新 `migrations/XXXX_learning_graph.sql` | 建 `bot_learning_images`/`bot_learning_events`/`bot_learning_event_posts`/`ad_filter_decisions` 四表 + 独立序列 + 唯一约束 | C5/C9 关联与证据 |
| `store/media.go` 的 `ExpiredBlobs` | WHERE 加 `AND NOT permanent` | 永久图不被 cleaner 清掉 |
| `bot/learn/types.go` 的 `Source.Valid()`、联邦 `validateRemoteLearningItem`（`fedsync/learning.go:310-379`） | 加 `scrape` 枚举值 | **联邦三处白名单同改**（H5）：DB CHECK + Go Valid 常量 + fedsync switch |

### 6.2 旁路保留命中 id（核心改造：召回现在把 id 丢了）

**问题（已核实）**：`learnSegment`（`service.go:1025-1035`）→ `learn.BuildSegment`（`budget.go:95-107`）→ `Join`（`budget.go:80-88`）= **纯 string，只把 `Body` 用 `\n` 连接，不加任何前缀/序号，id 全部丢弃**。无 score 阈值，低分也进。唯一保留 id 的现成出口是管理端检索 `learningHitView{ID,Kind,Score,Body}`（`httpapi/bot_learning.go:540-595`，L588 Rank、L591-593）。

| 改哪个文件/函数 | 改什么 | 为什么 |
|---|---|---|
| `bot/learn/budget.go` 新增 `BuildSegmentItems(items,query,budget) []ScoredItem` | 复用 `Rank→Fill→TopK8` 的同一逻辑，返回**选中的 item（含 id）**，不改 `BuildSegment` 的字符串语义 | 旁路拿到"本轮真正进 prompt 的 item_id"，且**不改现有 `BuildSegment`**（既有测试不动） |
| `service.go:1025 learnSegment` | 扩签名/新增旁路返回 `[]int64 itemIDs`；仍调用 `BuildSegment` 得字符串注入 prompt | 让 `buildContext` 能拿到 id 集合 |
| `service.go:989 buildSystemSegment` / `service.go:891 buildContext` | 扩签名，把 `itemIDs` 一路透传到 `sendAnswer` 的触发上下文（如 `TriggerEvent` 增字段或 `buildContext` 返回结构体） | id 走旁路，**绝不拼进 prompt**（守 H4；id 进 prompt 会挤占 1200/800 预算且污染语义） |
| `handler` 管理端检索（`httpapi/bot_learning.go:588`） | 参考 `learningHitView` 的 `s.Item.ID` 取法 | 现成范例，照抄取 id 方式 |

> **守卫**：`TestNoHardcodedSystemPrompt`（零内置提示词）必须复验——新增的 `BuildSegmentItems` 不得引入任何提示词文本。

### 6.3 查关联表与事件扩展（成组召回，不限数量）

| 改哪个文件/函数 | 改什么 | 为什么 |
|---|---|---|
| `bot/learn/store.go` 新增 `ListImagesByItemIDs(ctx, itemIDs) map[int64][]ImageLink` | 按 item_id 批量查 `bot_learning_images(state=active)`，取 `blob_id+ordinal+caption+stored_sha256` | 旁路查图，纯查表 |
| 新增 `ListPostsByItemIDs → event_ids`、`ListImagesByEventIDs` | item→event_posts→兄弟 item→images 聚合 | C5"一件事多条内容关联"；取同事件全部图 |
| `service.go`（`sendAnswer` 前）新增 `collectImageCandidates(itemIDs)` | ①锚定命中 item ②定 event ③扩展该 event 全部兄弟帖（**不限数量**）④取所有 active 图 ⑤`ORDER BY published_at ASC, ordinal ASC` ⑥按 `stored_sha256`/`blob_id` 去重 ⑦截断到 N ⑧单图失败降级跳过 | v1.1 §4.2 事件扩展算法，去掉 M 上限（C5） |

**上限与降级**：每轮发图 ≤ N（建议 9，可配）；单次参与扩展的 event 数 ≤ K（TopK8 命中的事件数）。**所有图都在库里，N 只是每轮发送上限**（与存储完整性解耦）。单图 `blob_id` 懒回源失败 → 跳过该图、记日志，正文照发，**绝不让记忆空缺**。

### 6.4 sendAnswer 连发 N 条 image 消息（复用现成路径）

**现成路径（已核实，直接复用，不重造）**：
- `s.chat.CreateMessage`（`service.go:29-33` 接口已含，`store/messages.go:107-135` 含 `BlobID *string`，L165-178 SQL 写 `blob_id`）。
- 真人发图 handler 写法：`httpapi/messages.go:297-310,336-376`。
- 联邦：`outbox.go:483-503` 遇 image 自动 `GetImageBlob` 填 `PushBlob`、Text 清空；接收端 `federation_msg.go:127-140/370` `InsertRemoteImageBlob`。
- **鉴权天然闭合**：`store/media_meta.go:439-484 CanAccessImageBlob` 通过 `messages.blob_id` 判会话成员——"发一条带 `blob_id` 的 image 消息"正是收件人有权看图的前提。

| 改哪个文件/函数 | 改什么 | 为什么 |
|---|---|---|
| `service.go:1131 sendAnswer` | 文本发送照旧（L1131-1212 不动）；**追加**：对 `collectImageCandidates` 得到的每个 `blob_id`，用 `crypto.NewMessageID()` → `s.chat.CreateMessage(Kind:"image", BlobID:&blobID, Seal(""))` → `s.replicate`；注意 `pushAnswer` 对图片的处理（图片走 `PushBlob`，Text 清空，由 outbox 负责，不必再推文本） | 复用现成 image 路径；大脑不动 |
| `ServiceDeps`（`service.go:120-180`） | **无需加 `Objects`/`Images`**：图片字节在 skill 入库时已由上传 API落盘，服务端发图只需 `blob_id` 引用 | 避免把加密落盘职责塞进 bot.Service |

> **重要**：v3.0 曾讨论"内部造 image_blob 需注入 Objects/Images"——v4.0 **不需要**，因为入库是 skill 经现成上传 API 完成的，服务端发图只发引用。

### 6.5 联邦三处白名单 / wire 通道（推荐并入，免开新通道）

| 对象 | 同步方式 | 理由 |
|---|---|---|
| `bot_learning_items` | 不动（现成 `WireLearningItem` + `learning_cursor`，`wire.go:766-803`） | BM25 载体不变 |
| 4 张新表 | **推荐**：扩展 `WireLearningItem`，在 payload 里携带关联行（`item_id+blob_id+event_id+密文+fed_seq`），随学习条目同一增量流同步 | **免开新 wire、免加白名单条目、免新 cursor**——把 v0.61.0 静默丢弃面降到最小；关联与正文同包到达，不会出现"文字到了图没到" |
| 备选（不推荐） | 新增 `WireLearnGraph`（kind=event/post/image/ad），必须 DB CHECK + `Valid()` + `fedsync` switch **三处同改** + 新 cursor + 三节点同升级 | 白名单面更大，除非团队坚持独立流 |
| 图片字节 | **不跨节点**；只传 `blob_id` 引用，远端按 `blob_id` 懒回源 + `PushBlob` 元数据 + replicator 周期 | H6 |
| `ad_filter_decisions` | **默认不联邦**（各节点本地审计即可；如需集中审计另开受控通道） | 减少联邦面；证据含明文，跨节点传播需评估 |

> **⚠️ v0.61.0 教训**（`fedsync/bots.go:187-193` 活教材：`codebuddy_cli` 漏加→整台机器人静默跳过）：任何新增枚举/字段，**发布前三节点同时升级 + 一致性验证**，否则"本节点能组图、对端组不出"。

### 6.6 AAD / 去重 / 幂等 / 审计注意点

| 项 | 注意点 |
|---|---|
| AAD | 新密文用 `learnimg:`/`learnsrc:`（§4.5），不复用 `learn:`/`image:`；三节点 KEK 一致；CI 守卫防退化 |
| 去重 | item 靠 `body_sha256` 唯一索引（撞 23505 返回既有 id）；图靠 `sha256`(原图幂等)+`stored_sha256`(回源校验)；关联靠 `UNIQUE(item_id,blob_id)`；事件靠 `UNIQUE(bot_id,dedup_key)` |
| 幂等 | 重试/重跑全靠上述唯一键，重复抓不产生重复单元；`fed_seq` 游标保证联邦增量不重不漏 |
| 审计 | 每轮发图记日志（谁触发/哪个 bot/哪些 blob/哪些 item_id/哪个 event）；判定证据全落 `ad_filter_decisions` 可回放 |
| 大脑 | 全程不动 `--tools ""`、不动 `Provider.Complete`、不动 `brain.js`；零令牌、零提示词（H3/H4） |

---

## 7. "准确找到"的质量保证（C7）

### 7.1 生成侧规则（存进去的文字质量决定召回质量）

| 规则 | 做法 |
|---|---|
| **结构化字段** | LLM 把口语化内容整理成 `{剧名,场景,人物,时间,题材,标签}`（§4.5 `structured_fields`），拼进 `item.body` |
| **多角度埋词** | 同一实体用多种叫法（全称/简称/别名/话题标签），如"X剧/《X剧》/#X剧开机#/古装仙侠"；人物用真名+角色名；时间用绝对日期+相对描述 |
| **图注语义** | 每张图配图注（含人物/场景/动作），存 `caption_cipher`；图注**不进 BM25**（只供展示/抽检），但埋词已进正文 |
| **去噪** | 正文去掉图片元数据、链接、表情、广告残留（已被 §3 拦截）；要点化，保实体 |
| **守预算** | `body_chars ≤ 4000`（0041:104）；不把图片引用/元数据塞进正文挤占 1200/800 预算（v1.0 R12） |

### 7.2 召回侧参数（不改 BM25）

| 参数 | 值（已核实） | 来源 |
|---|---|---|
| 检索算法 | 字符级 2-gram BM25 | `learn/bm25.go` |
| 打分 | `0.7*Rel + 0.2*recency + 0.1*confidence` | `budget.go`/`types.go` |
| TopK | 8（`DefaultTopK`） | `budget.go:39` |
| 知识块预算 | 1200 字符（`KnowledgeMaxChars`） | `budget.go:26` |
| 记忆块预算 | 800 字符（`MemoryMaxChars`） | `budget.go:32` |
| 候选上限 | 400（`MaxCandidates`） | `types.go:124` |
| score 阈值 | **无**（低分也进）——列 P1 增强：可加最小 score 阈值减少噪声命中 | `budget.go:95-107` |

### 7.3 为什么语义质量优于单纯 BM25

- BM25 是字符级匹配，**不懂同义/口语**；用户问"开机现场那张合照"，原文若只写"开机典礼众星云集"未必命中。
- C7 的结构化描述+多角度埋词，等于**在入库前把语义多样性烘焙进文本**——把"用户可能怎么问"预先埋进去。存的是"可被检索的好文字"，而非原始流水。
- 图注+event 聚合让"一件事多次发"的所有图都能被任意一条命中带出（§6.3），召回面成倍放大。

### 7.4 运营抽检与反馈闭环

| 机制 | 做法 |
|---|---|
| 判定抽检 | 定期从 `ad_filter_decisions` 抽样（尤其 `suspect`/边界案例），人工核对 `evidence_quote` 与判定 |
| 召回抽检 | 用管理端检索（`learningHitView`，与运行时同一 `Rank`）验证"问某剧能否命中预期 item" |
| 错判纠正 | 误杀：改 `ad_filter_decisions` + 重新触发入库；漏判（广告进库）：`item.state='archived'` + 关联 `revoked` + 回填判定 |
| 埋词迭代 | 召回不命中的 case 反向补充埋词/同义词，版本化 `cog.result` 提示词 |
| 反馈入表 | 抽检结果落审计，作为提示词/词库更新的依据 |

---

## 8. 任务分解 + 依赖图

> 按侧分组；**前端零改动**（仅回归确认）。任务数为受控的 5 个，首任务为基础设施。

| ID | 任务名 | 涉及文件/产物（基于已核实事实） | 依赖 | 优先级 | 验收标准 |
|---|---|---|---|---|---|
| **T01** | 基础设施：配置+Skill 骨架+数据契约+迁移脚本 | `dangerous-content/SKILL.md` 骨架；`config.yaml`（data_dir/scrape.deploy.node/schedule 00:00+时区/targets/official_uids/ad 词库路径）；`schema/{source.payload,ad.verdict,cog.result,scene.memory.unit}.json`；4 个迁移脚本骨架；状态文件 schema | 无 | P0 | SKILL.md frontmatter 合规；4 个 schema 可被 agent 解析；迁移脚本在 dev PG17 建表成功 |
| **T02** | Skill 主体：抓取+三重去重+去广告三层过滤 | SKILL.md §4-§6 正文（browser MCP 仿人采集/FT 全量 checkpoint/INC 增量/三重去重）；L1 if-then+L2 词库子串+L3 extract 范式调用+证据锚点校验+白名单+边界案例表；`ad_filter_decisions` 写入 | T01 | P0 | **广告样例测试通过**：正常剧照 keep 入库；"加微信领福利"丢弃；纯转发广告丢弃；无证据锚点重判后丢弃；每次判定有 quote+external_id |
| **T03** | Skill 侧结构化+图注+分步入库 | SKILL.md §7-§8 正文（LLM 场景描述/图注/埋词）；文字入库（source=scrape+external_id）；图片入库（permanent+两摘要）；关联表+event；服务端入口二次兜底校验 | T01 | P0 | 场景记忆单元样例完整落库（item+3 图+图注+event+判定证据）；两摘要分别写入正确列；服务端对无 keep 证据的 scrape 请求返回 400 |
| **T04** | 服务端：迁移+旁路 id+查关联+发图+联邦 | 3 份迁移（source CHECK/permanent/4 表）；`store.ExpiredBlobs` 加 `AND NOT permanent`；`budget.go:BuildSegmentItems`；`service.go:learnSegment/buildSystemSegment/buildContext/sendAnswer`；`bot/learn/store.go:ListImagesByItemIDs`+事件扩展；联邦并入 `WireLearningItem`+白名单三处同改（`types.go`/`fedsync/learning.go`）；守卫复验 | T01 | P0 | BM25 召回命中能旁路拿到 item_id；查关联得 blob_id；发 N 条 `kind:image`；对端懒回源可见；联邦白名单三处一致；`TestNoHardcodedSystemPrompt` 等守卫全绿 |
| **T05** | 联调/灰度/回滚/运维 | dev 端到端（FT→INC→去广告→入库→召回→发图→联邦）；prod 三节点 KEK 核对+白名单三处同改+同时升级；登录失效演练；容量/回源记账监控；验收 checklist；回滚预案 | T02,T03,T04 | P1 | §11 验收 checklist 全勾选；三节点组图一致；回滚演练成功 |

```mermaid
graph LR
    T01 --> T02
    T01 --> T03
    T01 --> T04
    T02 --> T05
    T03 --> T05
    T04 --> T05
```

---

## 9. 测试与守卫清单

### 9.1 现有守卫（改完必须复验，逐条）

| 守卫测试 | 查证锚点 | 复验要求 |
|---|---|---|
| `TestNoHardcodedSystemPrompt` | `service.go`、`types.go:12-16` | 服务端零内置提示词；新增 `BuildSegmentItems` 不得引入提示词文本；广告/结构化提示词只在 SKILL.md |
| `replication_wiring_test.go:88` | 读 `sendAnswer` 源码验证联邦接线 | 发图消息也必须 `s.replicate`（文本照旧 + image 追加） |
| `upload_digest_guard_test.go:34` | 校验 `handleUploadImage` 两摘要写法 | skill 图片入库复用该管线，两摘要列语义不变 |
| `browser_compat_test.go` | 前端兼容 | 前端零改动；`kind:image`+`blob_id` 渲染正常 |
| 联邦协议白名单守卫 | `fedsync/bots.go:187-193` 注释"守卫测试" | `scrape`/新字段三处一致；三节点升级一致 |

### 9.2 新增测试（本轮必须补齐）

| # | 测试 | 断言 |
|---|---|---|
| N1 | **L1 转发识别** | 纯转发整条丢弃；带评论转发只留本人原创、丢弃被转发正文与图；转发链≥2 丢弃 |
| N2 | **L2 硬词快筛** | "加微信领福利/代理加盟/点击链接领取"命中丢弃；全角/零宽/标点绕过（归一化后）仍命中 |
| N3 | **L3 判定契约** | `ad.verdict.v1` 字段齐全、枚举合法、confidence 范围；单条坏只丢那条（仿 extract `parse.go`） |
| N4 | **证据锚点强制** | 无 `evidence_quote`/quote 非原文子串/external_id 不在 batch → 拒绝重判→仍失败 drop |
| N5 | **误杀白名单** | 官方账号品牌站台判 not_ad；公益转发判 not_ad；纯导流短链判 ad；边界案例表逐条 |
| N6 | **可复现** | 同 external_id 同 model/version 重判结果一致（固定 temperature、Stream=false） |
| N7 | **fail-closed** | L3 超时/解析失败/低置信 → drop/suspect，绝不 keep |
| N8 | **服务端二次兜底** | `source=scrape` 无 external_id 或无 keep 证据 → API 400 拒绝入库 |
| N9 | **图文关联** | 一 item 绑 N 图 `UNIQUE(item_id,blob_id)`；同图多 item 只存一份字节；`UNIQUE(item_id,ordinal)` |
| N10 | **事件聚合不限数量** | 一 event 含多条帖、每条多图，召回按 published_at/ordinal 全量取候选、去重、截断 N |
| N11 | **旁路 id 不进 prompt** | `BuildSegmentItems` 返回 id；注入大脑 prompt 的文本不含 id/序号/图片元数据（守 H4/H12） |
| N12 | **发图联邦接线** | N 条 image 消息均 `s.replicate`；对端 `InsertRemoteImageBlob` + 按 `blob_id` 懒回源成功 |
| N13 | **两摘要分离** | `sha256`(原图) 与 `stored_sha256`(落盘) 分列写入；缩放后 stored_sha256 重算；回源校验用 stored_sha256 |
| N14 | **永久保留** | `permanent=true` 的 blob 不被 `ExpiredBlobs` 捞出；撤销通道置 false 后可被清理 |
| N15 | **AAD 隔离** | 新表密文用 `learnimg:`/`learnsrc:`，不复用 `learn:`/`image:`；三节点 KEK 一致可解 |

---

## 10. 风险清单（18 条，含铁律相关与本轮新增）

| # | 风险 | 触发点 | 缓解 |
|---|---|---|---|
| R1 | **30 天 TTL 与永久矛盾** | cleaner 清掉剧照字节 | permanent=true + 远景 expires_at + `ExpiredBlobs AND NOT permanent`（§4.7） |
| R2 | **KEK 三节点不一致** | 新表密文跨节点解不开 | 升级前核对；同步后解码抽检（§6.6） |
| R3 | **AAD 复用** | 图注/摘要密文误用 `learn:`/`image:` | 强制新命名空间 + CI 守卫（§4.5） |
| R4 | **零内置提示词守卫** | 广告判定/埋词规则写进服务端程序 | 规则全在 SKILL.md/提示词文件（数据），程序只解析（§3.5/H4） |
| R5 | **联邦白名单教训** | 新枚举/字段漏三处同改 → 静默丢弃 | 并入 WireLearningItem；若新增则三处同改+三节点同升级（§6.5） |
| R6 | **`home_node=0` 回源** | 回复节点无字节 | 按 blob_id 懒回源+replicator+0047 记账+失败降级（§6.3） |
| R7 | **不可信输入伪造发图** | 大脑零令牌，本无伪造面 | 保持基线召回驱动、零令牌；白名单+召回上下文校验（§2.4） |
| R8 | **永久图存储无限增长** | 每天增量+永不删 | 内容去重+入库缩放+容量监控告警+撤销通道（§4.7） |
| R9 | **`body_chars ≤ 4000`** | 口语长文溢出 | LLM 压缩要点，超长截断；守 CHECK（L1-8） |
| R10 | **反爬/封号** | 首次全量+高频 | 限速 3-8s+退避+登录态隔离+失败告警，不硬撞（§5.2） |
| R11 | **blob_id 越权** | 内容去重跨 bot 共享 blob | 发图校验本 bot 名下 active 关联行，不只看 blob 存在 |
| R12 | **召回预算挤占** | 图片/事件元数据进 prompt | 图只以关联表引用带出，不进 prompt；事件摘要默认不进 BM25（§7.2） |
| R13 | **首次全量规模冲击** | 全量无边界瞬时压力 | 分批 checkpoint+断点续跑+限速+幂等+分批入库（§5.2） |
| R14 | **事件聚类错判** | 话题/时间窗把无关内容归一组 → 组错图 | LLM 聚类+证据锚点+置信度阈值；`state=revoked` 可拆（§7.4） |
| R15 | **🆕 广告漏判（广告进库）** | L1/L2/L3 都没拦住 | fail-closed+服务端二次兜底+判定抽检；进库后 item archived+关联 revoked（§3.7） |
| R16 | **🆕 广告误杀（正常剧照被拦）** | LLM 把品牌站台/公益转发判广告 | 白名单+边界案例表+低置信人工抽检+可纠错回填（§3.6） |
| R17 | **🆕 LLM 判定不可复现** | 模型/提示词漂移导致同内容判定不一 | 固定 model+version+temperature+Stream=false 并落表可回放（§3.6） |
| R18 | **🆕 组图数量爆内存/刷屏 + 永久图回源记账占位** | 事件扩展出几十张图；永久远端图长期占 0047 槽 | 三重上限 N/K+去重+降级；P1 复核 0047 记账/淘汰逻辑（§6.3/§4.7） |
| R19 | **🆕 skill 登录态失效 / 本地状态与服务端库不一致** | cookie 过期；状态游标与已入库条目不一致 | 连续失败告警+人工回退；三重去重+唯一键兜底，游标以幂等为准（§5.2） |
| R20 | **🆕 关联表联邦不同步** | 新表漏同步 → 对端组不出图 | 并入 WireLearningItem 同包到达+三节点同升级+组图一致性验证（§6.5） |

---

## 11. 分期落地 + 回滚 + 验收清单

### 11.1 阶段 0 · dev 单机端到端（含去广告样例）

1. 建 4 张新表 + 2 处小迁移（source CHECK/permanent）；dev PG17 验证。
2. skill 配 1 个微博 UID + 1 个新闻源；首次 FT 抓小样本。
3. **去广告样例验证（本轮重点）**：
   - ✅ 正常剧照（官方账号开机随拍）→ L3 `keep` → 入库，item+3 图+图注+event 齐全。
   - ✅ "加微信领福利/刷单返现"广告 → L2 硬词命中 → 丢弃，`ad_filter_decisions` 有证据。
   - ✅ 用户转发"点击链接领取" → L1-1 纯转发整条丢弃（或 L1-2 后 L2 命中）→ 绝不入库。
   - ✅ 无 `evidence_quote` 的 L3 判定 → 重判后仍无 → fail-closed drop。
   - ✅ 服务端对伪造的 scrape 入库请求（无 keep 证据）→ 400 拒绝。
4. 提问召回：BM25 命中 → 旁路拿 item_id → 查关联 → 发 N 条 image → 前端渲染。
5. 回滚：drop 新表 + 撤 2 处迁移 + `item.state=archived`。

### 11.2 阶段 1 · prod 三节点灰度

| 前置 | 动作 |
|---|---|
| 三节点 KEK 核对一致 | 不一致禁止上线 |
| 联邦白名单三处同改 | `scrape`/新字段：DB CHECK + Go `Valid()` + `fedsync` switch |
| **三节点同时升级** | 否则静默丢弃（v0.61.0 教训） |
| 灰度顺序 | 先单节点开抓取入库 → 观察联邦一致 → 开召回发图 → 验证对端懒回源可见 |

**回滚方案**：
- 关召回发图开关（回退纯文本问答，大脑不受影响）；
- 停 skill 的 automation（抓取停服，主服务不受影响）；
- `item.state=archived` + 关联 `revoked` 撤下问题单元；
- 极端：drop 关联表、撤联邦白名单、回滚迁移（迁移本身可保留为加宽列，无害）。

### 11.3 验收清单（可勾选，施工/审核共用）

**基础设施**
- [ ] T01 SKILL.md 只有一个 skill；frontmatter 合规；4 个 schema 齐备
- [ ] 4 张新表 + 2 处小迁移在 PG17 建表成功；独立序列/唯一约束生效

**去广告（本轮核心）**
- [ ] L1 纯转发整条丢弃；带评论转发只留本人原创（边界案例表逐条过）
- [ ] L2 命中 ad_solicit/spam_link 种子（含归一化绕过）即丢弃，证据含命中词
- [ ] L3 输出符合 `ad.verdict.v1`；证据锚点强制（quote 为原文子串+external_id 匹配）
- [ ] 无证据/低置信/超时/解析失败 → fail-closed drop
- [ ] 白名单：官方账号品牌站台、公益转发不误杀
- [ ] 可复现：model+version+temperature 固定并落表
- [ ] 每次判定写 `ad_filter_decisions`，keep 的回填 item_id
- [ ] 服务端二次兜底：scrape 无 keep 证据 → 400 拒绝

**数据结构**
- [ ] 场景记忆单元样例完整落库（item+3 图+图注+event+判定证据，同一关联 ID）
- [ ] 一件事多条内容用 event 聚合，不限数量
- [ ] 两摘要分列：`sha256`(原图)/`stored_sha256`(落盘) 不混用
- [ ] AAD 新命名空间；`permanent=true` + 远景 expires_at；cleaner 豁免

**召回发图**
- [ ] 旁路 `BuildSegmentItems` 拿到 item_id，且不进 prompt
- [ ] 查关联得 blob_id；事件扩展全量候选+去重+截断 N+单图降级
- [ ] sendAnswer 发文本 + N 条 `kind:image`，均 `s.replicate`
- [ ] 对端按 blob_id 懒回源可见；前端零改动渲染

**联邦与守卫**
- [ ] 联邦白名单三处同改；并入 WireLearningItem；三节点同升级
- [ ] `TestNoHardcodedSystemPrompt`/`replication_wiring_test.go`/`upload_digest_guard_test.go`/`browser_compat_test.go` 全绿
- [ ] §9.2 新增 N1–N15 全绿

---

## 12. 待用户拍板项（按阻塞程度排序，每条给推荐默认值）

| # | 问题 | 影响 | 推荐默认值 |
|---|---|---|---|
| 1（阻塞） | **automation 每日 00:00 的时区**：按上海本地还是 UTC 解释？ | INC 调度是否正确（错则抓错时段） | 上海 00:00；若调度按 UTC 则 `BYHOUR=16`；实测确认后写死配置 |
| 2（阻塞） | **首批抓取目标**（具体微博 UID / 新闻源）、是否设全量时间下界？ | 全量规模、灰度节奏 | 先 1 UID + 1 新闻源灰度；全量无边界但分批 checkpoint |
| 3 | **广告判定 L3 用哪个模型**？每轮发图上限 N？ | 成本/延迟、刷屏体验 | 离线中高档模型判定；N=9（九宫格），可配 |
| 4 | **事件聚类粒度**（多细算"一件事"）+ 置信度阈值？ | 组图准确性、误组风险 | 粗粒度事件 + 置信度阈值 0.85；`revoked` 可拆 |
| 5 | **永久图指定服务器是哪台**？是否要多节点字节冗余（触及 H6）？ | 单点风险、存储成本 | 指定 n0 + 磁盘冗余/快照备份；不做多节点字节冗余 |
| 6 | **`ad_filter_decisions` 是否联邦**？审计留存期限？ | 联邦面、集中审计能力 | 默认不联邦（各节点本地审计）；留存 ≥ 1 年 |
| 7 | **score 阈值**是否启用（当前无阈值，低分也进）？ | 召回噪声 | 先不启用（守住 BM25 不变）；P1 观察后定 |
| 8 | **关联表联邦**：并入 `WireLearningItem`（推荐）还是新建 `WireLearnGraph`？ | 白名单面、升级复杂度 | 并入 `WireLearningItem`，免开新通道 |

> 除以上外，其余沿用 v1.x/v2.0 已拍板项：版权不考虑（C8）、图片永久、source=scrape、前端零改动、大脑零工具——**不再重复询问**。

---

> **交付说明**：本文为 v4.0 施工图级收敛定稿，是「危险」图文知识融合的唯一施工依据。核心两条主线：**（1）去广告 fail-closed，广告与转发广告绝对不进库；（2）图文绑成场景记忆单元，服务端 BM25 召回自动发图、大脑零工具**。任何改动必须守住 §0.2 八条硬约束，尤其联邦白名单三处同改、两摘要分离、零内置提示词、`--tools ""` 四条红线。
