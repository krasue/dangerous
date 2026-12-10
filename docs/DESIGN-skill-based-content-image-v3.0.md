# 危险 · 基于 Skill 的通用内容图文工作流设计 v3.0（转向版）

> **定位**：v1.0（可行性与五层架构）→ v1.1（三层关联 `event → post → image` + 永久保留 + 全量/增量）→ v2.0（通用内容源 + LLM 归类 + 召回驱动配图，端到端两条管道）之后的**根本性转向版**。
>
> **本轮转向（用户原话）**：「先不要写代码，我不想写成软件，我想写成一个技能，由 workbuddy 或者 codebuddy 来用 AI 执行。」——执行主体从「IM 服务端程序」换成「外部 AI agent（WorkBuddy / CodeBuddy）+ Skill」。本文只做**可行方案设计**，不写实现代码（SKILL.md 骨架、命令示例、payload/manifest schema、配置示例仅作契约示意）。
>
> **基线**：`DESIGN-bot-image-memory-v1.0.md`、`DESIGN-bot-image-memory-v1.1.md`、`DESIGN-generic-content-image-workflow-v2.0.md`。凡本文未声明变更者，v2.0 已论证的需求事实（抓取范围、版权不考虑、图片永久、细粒度图文关联、LLM 归类、指定服务器、browser MCP、`source=scrape`）**一律沿用**；但 v1.x/v2.0 里所有「改服务端表/wire/AAD/sendAnswer」的改造在 Skill 形态下**整块消解**（见 §1.2）。
>
> **事实锚点（本轮已查证，不得推翻）**：
> - **事实组 A（dangerous-im Skill 真实能力）**：权威源码 `dangerous-src/skills/dangerous-im/`，797 行 `SKILL.md` + 3181 行零依赖 CLI `dangerous.mjs`（60 命令，纯 HTTP 客户端，服务端零改动），两平台均安装。**已能发图**：朋友圈九宫格（`moment-post --image` ≤9 图，`POST /moments/images` → blob_id → `POST /moments`）、文章封面/插图（`article-post --cover/--image`）、头像（`avatar-set`）、`image-upload --scope moment|article` 拿 blob_id 供 `--blob` 复用。**不能发"带图消息到 IM 会话"**：`send`/`reply` 写死 `kind:'text'`（:1007/:1032），`UPLOAD_PATHS` 无聊天图端点（:217-221），`image-upload` 无 chat scope；但服务端 `POST /api/v1/images`（handleUploadImage）+ 消息层 `kind:'image'`+blob_id 现成——补此能力属「改 Skill 脚本加命令」，**非改服务端**。`bot-teach`/`bot-feed` 只吃纯文本（`--body`/`--file`，:2222-2247），需管理员登录态，不直连 DB/不碰 KEK，token 在 `~/.config/dangerous-ai/token`。SKILL.md = YAML frontmatter + Markdown 正文，两平台**同规范一份两用**。
> - **事实组 B（Skill 机制与自动化边界）**：【最重要】IM 机器人大脑（CodeBuddy 经 brain.js）`--tools ""` 强制禁用全部工具（`provider_codebuddy_cli.go:21-23,82-96,237-244`；`brain.js:9-16,146-154`），**加载不了 Skill、调不了 Bash/浏览器**。故 Skill 形态下「发图」只能是「人对 WorkBuddy/CodeBuddy 说一句 → agent 加载 Skill → 调 HTTP API 发图」，**不是 IM 机器人对话中自动发**。【先例】用户已有两个 automation 在生产运行：`06b7ab27…`「苍井空动态·每日08:00」、`b8d52e1c…`「<BOT_ACCOUNT>动态·每日18:00（近24h全网→喂机器人）」，用 `mcp__browser__*` 开微博主页、等 Sina Visitor 登录态、`dom_cua_get_visible_dom` 读文章、按单条链接增量去重归档；另一支路 WebSearch 全网检索+事件级去重；铁律「失败如实记录、不绕过登录、不写 Cookie」。automation DB 有 `skills_json`/`expert_id` 字段但现网 7 个全空，「automation 绑定 Skill 定时执行」无实例；`automation_update` create 也无独立 skill 参数。Skill 是「操作手册+脚本」，本体无执行引擎，靠 agent 用 Bash 跑 CLI；SKILL.md 工具能力靠正文指令显式写出，无 allowed-tools 字段。
> - **事实组 Z（不可违背的不变量）**：AES-GCM+AAD 隔离；三节点 KEK 一致；大脑 `--tools ""`；零内置提示词守卫；联邦线协议白名单；图片字节默认不跨节点懒回源；前端零改动。**Skill 形态的关键红利**：Skill 跑在外部 agent，不进 IM 服务端进程，v1.x/v2.0 里那些服务端改造大部分自然消解。
>
> **本轮三个重点**：①歧义澄清（Skill 形态下"发图"变成什么，要用户拍板）§2；②Skill 形态设计（几个 Skill、SKILL.md 骨架、LLM 归类与调图怎么落地）§4；③不写服务端后数据存哪、召回怎么做 §5。

---

## 0. 不变量守住情况（Skill 形态下：大部分"自然消解"）

| 不变量 | v3.0 状态 | 说明 |
|---|---|---|
| 大脑 `--tools ""` 零工具 | **原样守住，且是设计前提** | 机器人大脑仍零工具；正因为如此，Skill 不能在大脑链路里被触发（§2 路线乙被否的根本原因） |
| 零内置提示词守卫 | **自然满足** | 所有提示词/规则写在 SKILL.md（数据/手册），服务端不含任何提示词字面量，无需改程序 |
| AES-GCM + AAD 隔离 | **不触碰即守住** | v3.0 不在服务端新增任何密文表/字段，无需新 AAD 命名空间；若本地库要加密，是 agent 侧独立约定，与 IM 服务端 AAD 无关 |
| 三节点 KEK 一致 | **不触碰即守住** | 无新表密文需要三节点同步 |
| 联邦线协议白名单 | **自然消解** | 无新增 wire 类型、无 `WireLearnGraph`、无 `learn_graph_cursor` → v0.61.0「加 wire 未进白名单被静默丢弃」的坑整块消失 |
| 字节不跨节点、懒回源 | **自然消解** | 图文库图片平时**只在指定服务器的本地目录**，不进 IM blob 存储；仅在"发图"那一刻经 CLI 走 IM 既有 `POST /api/v1/images` 上传，属 IM 正常图片通道，非新增联邦对象 |
| 前端零改动 | **原样守住** | 发图经 CLI 走 IM 既有 `kind:'image'` + blob_id，前端 `kind==='image' && blob_id` 现成渲染，零改动 |

---

## 1. 一句话结论 + 转向本质

### 1.1 一句话结论

**可行，且比 v2.0 大幅变轻**：把执行主体从「IM 服务端程序」换成「外部 AI agent + Skill」后，**v1.x/v2.0 里几乎所有服务端改造（新表、新 AAD、新 wire、联邦白名单、`sendAnswer` 裁决、永久标记/cleaner 豁免、`source=scrape` 迁移）整块砍掉**；采集交给 browser MCP + automation，归类与调图交给 agent 自身这个 LLM，发图交给现成的 `dangerous-im` CLI。**代价是：IM 那个机器人再也无法在对话里自己发图**——它必须变成"人在 WorkBuddy/CodeBuddy 里说一句，agent 帮你发到 IM"，这一期望落差必须先由用户拍板（§2）。

### 1.2 转向带来的整块消解（服务端改造点 → 现在的状态）

| v1.x/v2.0 的服务端改造项 | v3.0 状态 | 为何消解 |
|---|---|---|
| 新增 `bot_learning_events` / `posts` / `post_images` / `cog` 四张表 | ❌ 整块砍掉 | 图文关联与聚类结果改为**本地 manifest 文件**，agent 直接读写 |
| `image_blobs` 加 `permanent` 列 + `ExpiredBlobs` 加 `AND NOT permanent` + cleaner 豁免 + 索引 | ❌ 整块砍掉 | 图片永久保留 = 本地内容寻址目录**不设 TTL**；不进 IM blob 存储，无需 cleaner 改造 |
| 新 AAD 命名空间 `learnevt:` / `learnpost:` / `learnimg:` / `learncog:` / `learnsrc:` | ❌ 整块砍掉 | 不在服务端存这些密文；无跨表加密，无需 AAD 隔离 |
| 新增图片入库 API（复用 `Seal+InsertImageBlob`）、扩展 `ImageBlobRow.Permanent` | ❌ 整块砍掉 | 平时入库是写本地文件；发图才用服务端**现成** `POST /api/v1/images` |
| `WireLearnGraph`（含 `kind+=cog/src`）+ 联邦白名单 + `learn_graph_cursor` + `source=scrape` CHECK 迁移 | ❌ 整块砍掉 | 无服务端新对象、无联邦同步；溯源信息记在本地 manifest |
| `service.go` 的 `buildContext`/`learnSegment`/`sendAnswer` 改造（事件聚合、四重校验、令牌解析、限流/审计） | ❌ 整块砍掉 | 召回/裁决/发图决策全部上移到 agent（§4.4）；服务端只提供现成 HTTP 图片通道 |
| 在线内容 LLM 调用 + 超时降级（v2.0 机制 C） | ❌ 整块砍掉 | agent 自身就是 LLM，归类与挑图在 agent 侧完成，无需在服务端搭 LLM 管道 |
| 「零内置提示词守卫」相关约束（`no_hardcoded_prompt_test.go`） | ✅ 自然满足 | 提示词全在 SKILL.md，服务端零提示词字面量，无需改程序 |
| 前端 `kind==='image'` 渲染 | ✅ 原样复用 | 发图走 IM 既有图片通道，前端零改动 |

### 1.3 Skill 形态的红利与代价

| 维度 | 红利 | 代价 |
|---|---|---|
| 交付成本 | 服务端零改动 → 无迁移/无三节点同时升级/无联邦白名单/无 KEK/AAD 校验；**改 SKILL.md 即改行为**，迭代快、可秒级回滚（停 automation + 归档本地库） | — |
| 核心诉求 | agent 自身即 LLM，「LLM 判断归类」「回答时判断调图」**天然满足**，不必在工程里搭内容 LLM 管道 | LLM 判断的可靠性依赖 SKILL.md 提示词质量，需证据锚点防幻觉（§4.3） |
| 风险面 | 联邦白名单、AAD 复用、permanent 标记、三节点一致性等 v1.x 高风险点全部消失 | **IM 机器人无法在对话里自动发图**（§2）——最大的期望落差 |
| 触发方式 | 人在环、CLI token 鉴权，安全可控；现有两个 automation 已验证定时抓取可行 | 定时采集依赖 automation + 登录态，非纯服务端 cron 稳定；**发图需人在 WorkBuddy 触发**（或 automation 代发，但那不是机器人） |
| 数据一致性 | 本地库自洽、永久保留简单 | **本地图文库**与**IM 知识库（bot-feed）**两套召回并存，需对齐（§5.4） |
| 执行稳定性 | — | agent 执行长流程（全量抓取/批量归类）的上下文、失败续跑、幂等需 SKILL.md 显式设计（§6） |
| 鉴权审计 | — | 服务端"四重校验+限流+审计"消失，收敛为 CLI token 鉴权 + 本地 manifest 归属校验，审计能力弱化（§4.4 坦诚说明） |

---

## 2. 【最重要·歧义澄清】"做成 Skill"后，"机器人发图给对话者"到底变成了什么？

> **必须先回答这一个问题，因为它决定后面所有设计。** 用户举例的核心场景是：「我问她有剧照吗，她就发给我」。在 v1/v2 的软件形态里，这是「在 IM 对话里问机器人 → 服务端召回 → 内容 LLM 裁决 → 服务端发 `kind:image` → IM 对话里直接出现图」。**换成 Skill 形态，这条链路断了**——因为 IM 机器人大脑被 `--tools ""` 锁死，加载不了 Skill、调不了浏览器/CLI（事实组 B）。

### 2.1 两条路线摆开对比

| 维度 | **路线甲：agent 代发（推荐）** | **路线乙：IM 机器人自动发** |
|---|---|---|
| **触发方式** | 人对 **WorkBuddy / CodeBuddy** 说一句「找《X》剧照发到我们的 IM 会话」 | 用户在 **IM 对话里**问机器人「有剧照吗」 |
| **执行主体** | 外部 agent 加载 Skill → 读本地图文库 → 调 `dangerous-im` CLI 发到 IM | IM 服务端大脑（CodeBuddy 经 brain.js） |
| **可行性** | ✅ **可行且能力基本现成**：agent 加载 Skill 读库，CLI 发朋友圈/文章图已能；发 IM 会话图只需给 CLI 补一条命令（走现成 `POST /api/v1/images` + `kind:'image'`） | ❌ **`--tools ""` 锁死**：大脑无工具，加载不了 Skill、调不了 Bash/浏览器；Skill 在这条链路上根本用不上 |
| **服务端改动** | **零** | 要么放开工具（破安全红线），要么写服务端独立程序/cron（**退回软件形态**，与"做成 Skill"矛盾） |
| **安全** | 人在环 + CLI token 鉴权 + 本地 manifest 归属校验，可控 | 不可信 IM 输入可触发发图 = 给 IM 消息提权，违反既有安全设计 |
| **是否"机器人自己发"** | **否**——是 agent 帮你发到 IM，图会出现在 IM，但触发点在 WorkBuddy | 是，但做不到（除非破红线/退软件） |
| **定时** | 采集可 automation 定时；发图仍需人触发（或 automation 代发，**但那是 automation，不是机器人**） | 机器人实时响应（做不到） |
| **符合"做成 Skill"** | ✅ 完全符合 | ❌ 本质矛盾 |

### 2.2 推荐：路线甲（agent 代发）

**推荐路线甲**。理由：唯一同时满足「做成 Skill + 服务端零改动 + 安全可控 + 能力现成」的路径；且现有两个 automation 已证明「agent + MCP + automation」这条链路可生产运行。路线乙与「做成 Skill」这个前提**本质冲突**，不应选择。

### 2.3 用户举例场景在 Skill 形态下会变成什么样（必须讲清）

| 场景 | v1/v2（软件形态） | **v3.0 Skill 形态（路线甲）** |
|---|---|---|
| 「有剧照吗，发给我」 | 在 **IM 里问机器人**，机器人**自己在对话里**发图 | 在 **WorkBuddy/CodeBuddy 里**对 agent 说「找《X》的剧照发到 IM 会话」→ agent 读本地库 → 调 CLI → **图出现在 IM**（但触发点不在 IM） |
| IM 机器人听到「有剧照吗」 | 召回 + 裁决 + 发图 | **仍只能回纯文本**（零工具、零图片感知），不会自己发图 |
| 想让它在 IM 里自动发 | 软件方案本就支持 | 需要放开工具（破红线）或服务端程序（退回软件）→ 与 Skill 形态矛盾 |

> **一句话**:图仍然能"发到 IM 会话里给你看"，但"在 IM 对话里问一句机器人就自己发图"这件事，Skill 形态做不到。请把"发到 IM"与"在 IM 里触发"区分开——路线甲满足前者，不满足后者。

### 2.4 【请用户拍板·阻塞项】

> **问题：你要的是「agent 帮你发」（在 WorkBuddy/CodeBuddy 说一句，agent 发到 IM），还是「IM 那个机器人自己在对话里发」？**
>
> - 选 **agent 代发** → 按本文路线甲继续（推荐，服务端零改动）。
> - 选 **机器人自己发** → 必须放开大脑工具权限（破安全红线，不推荐）或改回服务端程序（不再是 Skill），本方案需推倒重来。
>
> 这个答案决定 §3 在线管道、§4 Skill 职责、§7 任务范围的全部设计。

---

## 3. 完整工作流全景（端到端，标注执行者）

### 3.1 两条管道总览（每个环节标注执行者）

- **离线内容管道**：把外部内容变成「本地永久图文库 + LLM 认知结果」。人在环仅发生在首次建库/登录失效回退。
- **在线发图管道（路线甲）**：把「人在 WorkBuddy 说的一句话」变成「IM 会话/朋友圈/文章里的图」。agent 一身兼"召回 + 判断 + 执行"。

**执行者图例**：`[人]` `[agent=LLM]` `[browser MCP]` `[automation]` `[dangerous-im CLI]` `[IM 服务端]` `[前端]`

### 3.2 离线内容管道（Flowchart）

```mermaid
flowchart TD
    subgraph OFF["离线内容管道（建库 + 每日增量）"]
        P0["[人] 连接 browser MCP 并登录目标站点<br/>验证码/扫码/Sina Visitor 需真人"]
        P1["[automation] 每日 00:00 定时唤醒<br/>RRULE Asia/Shanghai；首次由人手动触发全量"]
        P2["[agent=LLM] 加载 dangerous-content Skill<br/>按 runbook 执行采集"]
        P3["[browser MCP] 仿真人浏览：滚动/点击/emulate UA<br/>evaluate_script 提取 DOM/接口；dom_cua_get_visible_dom"]
        P4["[agent=LLM] 结构化 SourcePayload + 三重去重<br/>external_id / content_hash / 图片sha256"]
        P5["[agent=LLM] 事件聚类 + 描述 + 图注 + 标签<br/>（证据锚点校验防幻觉，见 §4.3）"]
        P6["[agent] 图片下载 + sha256 + 内容寻址落盘<br/>images/前2位/全串.ext（永久，不设TTL）"]
        P7["[agent] 写本地 manifest.jsonl<br/>三层关联 event→post→image + 认知结果"]
        P8["[dangerous-im CLI·可选] bot-feed 灌文字进 IM 知识库<br/>仅文字，覆盖'在 IM 里问机器人'的文本问答"]
        P0 --> P2
        P1 --> P2
        P2 --> P3 --> P4 --> P5 --> P6 --> P7
        P7 -.可选增强.-> P8
    end
```

**数据状态流转**：`原始页面/接口响应` → `SourcePayload（明文结构化）` → `认知结果（聚类/描述/图注，带证据）` → `本地永久图文库（内容寻址图片 + manifest 三层关联）`；可选旁路 → `IM 知识库文字（BM25，图片灌不进）`。

### 3.3 在线发图管道（路线甲，Flowchart）

```mermaid
flowchart TD
    subgraph ON["在线发图管道（路线甲：agent 代发）"]
        Q0["[人] 在 WorkBuddy/CodeBuddy 说一句<br/>'找《X》剧照发到 IM 会话'"]
        Q1["[agent=LLM] 加载 Skill，理解意图<br/>判断是否发图 + 发到哪（会话/朋友圈/文章）"]
        Q2["[agent=LLM] 读本地 manifest 语义匹配召回<br/>event级索引 → post/image，证据锚点"]
        Q3["[agent=LLM] 判断发哪些图<br/>数量N/排序/去重，输出选取理由"]
        Q4["[dangerous-im CLI] image-upload 上传选图拿 blob_id<br/>+ send --image / moment-post --image / article-post --image"]
        Q5["[IM 服务端] 现成图片通道<br/>POST /api/v1/images + kind:'image' + blob_id（+ outbox 联邦）"]
        Q6["[前端] 零改动渲染<br/>kind==='image' && blob_id → ImageMessage"]
        Q0 --> Q1 --> Q2 --> Q3 --> Q4 --> Q5 --> Q6
    end
```

> **注**：Q4 的「发 IM 会话图」需给 CLI 补一条命令（`image-upload --scope chat` + `send --image`），这是**改 Skill 脚本加命令**，服务端零改动（事实组 A）。朋友圈/文章图现成可用。

### 3.4 端到端调用时序（Sequence Diagram）

```mermaid
sequenceDiagram
    autonumber
    participant H as 人(运营/用户)
    participant AU as automation(定时)
    participant M as browser MCP
    participant A as WorkBuddy/CodeBuddy agent(=LLM)
    participant L as 本地永久图文库(图片目录+manifest)
    participant F as bot-feed(可选)
    participant CLI as dangerous-im CLI
    participant IM as IM 服务端(现成图片通道)

    Note over H,L: 离线内容管道
    H->>M: 连接 + 登录（验证码/扫码真人）
    AU->>A: 每日00:00 唤醒（RRULE）
    A->>A: 加载 dangerous-content Skill
    A->>M: 仿真人浏览 / evaluate_script 提取
    M-->>A: 原始 payload + 图片字节
    A->>A: 结构化 + 三重去重 + LLM 聚类/图注(证据锚点)
    A->>L: 图片内容寻址落盘 + manifest 写 event→post→image
    A->>F: 可选：bot-feed 灌文字（图片灌不进）

    Note over H,IM: 在线发图管道（路线甲）
    H->>A: "找《X》剧照发到 IM 会话"
    A->>L: 读 manifest 语义匹配召回 + 判断发哪些图
    L-->>A: 候选 event/post/image + 图注 + 关联
    A->>CLI: image-upload + send --image（或 moment/article）
    CLI->>IM: POST /api/v1/images → blob_id → kind:'image' 消息
    IM-->>H: 前端零改动渲染，图上屏
```

---

## 4. Skill 的形态设计（本轮核心）

### 4.1 一个 Skill 还是多个？——推荐「2 个 Skill + automation 调度层」

| 方案 | 做法 | 评价 |
|---|---|---|
| **A. 2 个 Skill 组合（★推荐）** | 新建 `dangerous-content`（采集/归类/本地库/召回）+ 复用现成 `dangerous-im`（发图）；agent 在同一会话里按意图组合调用 | 职责清晰：`dangerous-content` 是"造库+查库"，`dangerous-im` 是"发图"；两者**同规范一份两用、各装两平台**；现成的 797 行发图手册不动，只补会话发图小节；更新互不影响 |
| B. 单一大 Skill | 把采集、归类、召回、发图全塞进一个新 Skill | 耦合、体积大、发图能力要重写一遍（与现成 `dangerous-im` 重复），维护差 |
| C. 拆 3 个（采集/归类/发图） | 采集与归类再拆两个 Skill | 仅在规模化后有必要；当前归类与采集同批数据、同流程，拆开反而增加 agent 编排开销（列为 P2 可选） |

**推荐 A**。另需明确：**automation 是调度层，不是 Skill**（现网 automation 的 `skills_json` 全空、`automation_update` 无 skill 参数）；定时采集走「automation prompt 直接写步骤调 MCP」这条已验证路径（§6.2）。

### 4.2 两个 Skill 的职责边界

| Skill | 职责 | 触发词（写入 frontmatter description） | 调用的 CLI / MCP | 数据落地 |
|---|---|---|---|---|
| `dangerous-content`（新建） | 仿人采集通用内容 → LLM 归类聚类 → 本地永久图文库 → 按意图召回图文 | "抓微博/新闻"、"建图文库"、"找剧照/配图"、"有哪些关于X的图" | browser MCP（`mcp__browser__*` / chrome-devtools）、本地文件读写；可选 `dangerous-im bot-feed` | 本地 `data_dir`：图片目录 + `manifest.jsonl` + 状态文件 |
| `dangerous-im`（现成，补小节） | 把图发到 IM 会话/朋友圈/文章 | "发到 IM"、"发朋友圈"、"发文章配图" | `dangerous.mjs` 的 `image-upload` / `send --image`(补) / `moment-post --image` / `article-post --image` | IM 服务端既有图片通道 |

### 4.3 SKILL.md 骨架示例（仅 frontmatter + 章节标题，不写满正文）

**`dangerous-content/SKILL.md` 骨架**：

```markdown
---
name: dangerous-content
description: >
  通用内容图文库：仿人采集微博/新闻等，LLM 归类聚类，建本地永久图文库，
  并按自然语言意图召回图文。触发词：抓微博、抓新闻、建图文库、找剧照、找配图、有哪些关于X的图。
metadata:
  version: "3.0.0"
  platform: "workbuddy / codebuddy (同规范一份两用)"
---

# 危险·通用内容图文库 Skill

## 1. 职责与边界
（只造库/查库；发图交给 dangerous-im；不直连 IM DB、不碰 KEK）

## 2. 前置条件
（browser MCP 已连接；首次需人在环登录；data_dir 指向指定服务器）

## 3. 铁律（不可违背）
- 不绕过登录、不写 Cookie；失败如实记录
- LLM 归类必须带证据锚点，无锚点即拒绝重判
- 图片只存配置的 data_dir；内容寻址 sha256 去重
- 发图目标与鉴权：只经 dangerous-im CLI + token，不直连 DB

## 4. 工作流 A：首次全量建库（人在环）
（连接 MCP→登录→探规则→固化 evaluate_script→样本校准→全量翻页→内容寻址落盘）

## 5. 工作流 B：每日 00:00 增量（automation 触发）
（读状态游标→按 external_id 增量→事件级去重→append manifest）

## 6. 工作流 C：LLM 归类聚类（离线批处理）
（输入/输出 schema → 证据锚点校验 → 幂等去重，见正文）

## 7. 工作流 D：按意图召回图文
（读 manifest → event 级索引语义匹配 → 展开 post/image → 证据锚点 → 选图）

## 8. 工具清单
（列出本 Skill 用到的 MCP 工具名 / CLI 命令 / 本地文件路径）

## 9. 数据契约
（SourcePayload / cog.result / manifest.jsonl 的 schema 引用）

## 10. 失败与回退
（登录失效人工回退点；连续失败告警；断点续跑）
```

**`dangerous-im/SKILL.md`（现成，仅增补）**：在现有 797 行手册中新增一节「会话发图」——说明 `image-upload --scope chat` + `send --image <blob>` 的用法与鉴权（token 在 `~/.config/dangerous-ai/token`）、朋友圈 `moment-post --image` / 文章 `article-post --image` 现成能力，并注明 `source=scrape` 场景的溯源信息由调用方在 manifest 记录。**不重写、不改服务端。**

### 4.4「LLM 判断归类」在 Skill 流程里怎么落地

**核心认知：agent 自身就是 LLM，不需要在工程里另造内容 LLM 管道。** 归类发生在离线工作流 C（§4.3），agent 读一批 `SourcePayload` 后直接产出认知结果。

**聚类输入 / 输出 schema（示意）**：

```json
// 输入：一批候选（粗筛按 source_type/author/时间窗/hashtag 缩面，省成本）
{"batch_id":"2026-11-20T00-05-batch1","payloads":[
  {"external_id":"weibo:...:5123","title":"X剧开机","content":"...","publish_time":"2026-11-20T02:58:11+08:00","hashtags":["#X剧开机#"],"source_type":"weibo"},
  {"external_id":"news:...:8821","title":"X剧开机仪式举行","content":"...","publish_time":"2026-11-20T09:10:00+08:00","source_type":"news"}
]}

// 输出：认知结果（每条归属必须带 evidence 证据锚点）
{"schema":"cog.result.v1","clusters":[{
  "event_key":"evt:X剧开机:20261120",
  "title":"X剧开机仪式",
  "summary":"...（≤200字，可作召回索引）",
  "tags":["影视","开机仪式","X剧"],
  "image_policy":"优先带剧照的图，按时间正序，去重后≤N张",
  "members":[
    {"external_id":"weibo:...:5123","event":"new:evt:X剧开机:20261120","confidence":0.93,
     "evidence":[{"external_id":"weibo:...:5123","quote":"今天X剧正式开机","publish_time":"..."}],
     "description":"...（≤4000字要点）","captions":[{"seq":1,"caption":"开机现场主创合影"}]}
  ]
}]}
```

**证据锚点防幻觉（硬性规则，写进 SKILL.md 铁律）**：LLM 输出的每个聚类归属必须携带 `evidence`（引用的 `external_id` + 关键句 `quote` + `publish_time`）；校验时确认锚点确实存在于输入 payload 中，**无锚点或锚点不存在 → 拒绝该判断、回退粗筛规则重判**。跨源聚类（新闻 + 微博讲同一件事归一个 event）同样要求锚点。

**幂等去重**：以 `content_hash` + `event_key`/`dedup_key` 为稳定键写入 manifest；重复跑命中键直接复用，不新建事件（沿用 v2.0 §4.4 幂等策略，但落在本地文件而非 DB）。

**复用现有 automation 的做法**：单条链接 `external_id` 增量去重归档、事件级去重、「失败如实记录/不绕过登录/不写 Cookie」铁律——直接写进 `dangerous-content` SKILL.md，与 `06b7ab27…`/`b8d52e1c…` 两个生产 automation 保持一致。

### 4.5「回答时 LLM 判断调图」在 Skill 形态下怎么落地

**agent 理解用户一句话 → 判断是否发图、发哪些 → 调 CLI**，全程 agent 一身兼"召回 + 判断 + 裁决 + 执行"：

1. **意图识别**：agent 读用户一句话，判断「要不要发图」+「发到哪」（会话/朋友圈/文章）+「找什么」（剧照/某事件配图）。
2. **召回**：读本地 manifest（§5.4），event 级索引语义匹配 → 展开该 event 下 post/image → 图注/标签二次筛。
3. **选图决策**：agent（LLM）按 `image_policy` + 图注 + 关联选出候选，输出选取理由（哪些图、为什么对应这个事件）——这就是用户要的「LLM 判断如何调用图片」。
4. **执行**：调 `dangerous-im` CLI 上传并发送。

**与 v2.0 的差别与简化**：

| 维度 | v2.0（服务端形态） | v3.0（Skill 形态） |
|---|---|---|
| 谁判断调图 | 服务端召回后**额外调内容 LLM 重排**（机制 C），需在服务端搭 LLM 调用 + 超时降级 | **agent 自身即 LLM**，读 manifest 直接判断，无额外在线推理管道 |
| 谁裁决 | 服务端 `sendAnswer` 做**四重校验**（存在于关联表 + bot 匹配 + active + 本轮召回上下文）+ 限流/审计 | agent 用 CLI token 鉴权 + 本地 manifest 归属校验（防发错库/发错目标）；**服务端四重校验层消失** |
| 触发来源 | 不可信 IM 输入 → 必须服务端强校验防注入 | 人在 WorkBuddy 的可信指令 → 无需防 IM 注入，但**服务端强审计/限流也随之消失**（这是代价，见下） |
| 改动面 | 需改 `service.go` + 在线 LLM 调用 | 零服务端改动，只写 SKILL.md + 补一条 CLI 命令 |

> **坦诚说明代价**：v2.0 的"服务端四重校验 + 限流 + 审计"是防不可信 IM 输入越权发图的强护栏；Skill 形态下这层消失，安全收敛为「人在环 + CLI token + 本地 manifest 归属」。对当前场景（人主动触发、发到自己的 IM）足够，但若未来要让 automation 无人值守自动发图，需重新补一层审计/白名单（列为 §7 待拍板项）。

### 4.6 数据结构与接口（Class Diagram）

> Skill 形态下"接口"是 agent 与工具/数据的契约，而非服务端类。以下为数据契约与工具关系示意。

```mermaid
classDiagram
    class SourcePayload {
        +string external_id "源站原始id,去重锚点"
        +string url
        +string title
        +string content "≤4000字要点"
        +string author
        +datetime publish_time
        +string source "scrape"
        +string source_type "weibo/news/article"
        +string content_hash "正文规范化sha256"
        +ImageRef[] images
    }
    class ImageRef {
        +int seq
        +string origin_url
        +string sha256 "内容寻址"
        +string mime
        +string local_path
    }
    class EventNode {
        +string event_key "聚类稳定键"
        +string title
        +string summary "≤200字召回索引"
        +string[] tags
        +string image_policy "配图策略提示"
        +string cluster_confidence
    }
    class PostNode {
        +string external_id
        +string event_key "归属事件"
        +string description "≤4000字要点"
        +Evidence[] evidence "证据锚点"
    }
    class ImageLink {
        +string sha256
        +int seq
        +string caption
        +string event_key "经post间接归属"
    }
    class Evidence {
        +string external_id
        +string quote
        +datetime publish_time
    }
    class Manifest {
        +string data_dir "指定服务器本地目录"
        +append(event,post,image) void
        +recall(intent) EventNode[]
        +dedup(key) bool
    }
    class DangerousContentSkill {
        +ingest(human_in_loop) void
        +incremental() void
        +cluster(payloads) EventNode[]
        +validateEvidence(cog) bool
        +recall(intent) ImageLink[]
    }
    class DangerousImSkill {
        +imageUpload(file, scope) blob_id
        +sendImage(blob_id, target) void
        +momentPost(images) void
        +articlePost(cover, images) void
    }
    class BrowserMcp
    class Automation

    SourcePayload *-- ImageRef
    EventNode o-- PostNode : event_key
    PostNode *-- Evidence
    EventNode o-- ImageLink : image_policy
    Manifest o-- EventNode
    Manifest o-- PostNode
    Manifest o-- ImageLink
    DangerousContentSkill --> BrowserMcp : 采集
    DangerousContentSkill --> Manifest : 读写/召回
    Automation --> DangerousContentSkill : 定时唤醒
    DangerousContentSkill ..> DangerousImSkill : 意图发图时组合调用
    DangerousImSkill --> IM服务端 : HTTP 图片通道
```

---

## 5. 数据存储重新设计（不写服务端后，数据存哪、怎么召回）

> 这是 Skill 形态能否成立的关键技术点。v1.x/v2.0 把数据存进服务端新表 + BM25 召回；v3.0 全部砍掉，必须回答「文字/图/关联/聚类结果存哪」与「用户问剧照时怎么找到对应图」。

### 5.1 存储选项对比

| 选项 | 做法 | 优点 | 缺点 |
|---|---|---|---|
| **a. 本地文件 / JSONL / 向量文件** | agent 直接读写 `data_dir`：图片内容寻址目录 + `manifest.jsonl`（三层关联 + 认知结果）+ 状态文件；可选本地轻量向量/关键词文件 | 最简单；**永久保留天然满足**（文件不设 TTL）；图文同库、agent 直接召回；零服务端 | 无现成 BM25；大规模语义召回要自己搞（event 级索引可缓解）；与 IM 知识库分离 |
| **b. 复用 `bot-teach`/`bot-feed` 灌文字进 IM 知识库** | 把描述文字喂进 IM 机器人知识库，BM25 召回还在 | 覆盖"在 IM 里问机器人"的文本问答；现成入口 | **图片灌不进去**；需管理员登录态；`source=scrape` 需服务端改 CHECK（或沿用 cli）；文字与图分离 |
| **c. 图片存本地/对象存储目录 + manifest 描述关联，发图时才经 CLI 上传** | 图片字节平时只在 `data_dir`，manifest 记 event→post→image + sha256；发送时 CLI 上传拿 blob_id | 图片永久/指定服务器天然满足；关联清晰；发图走 IM 现成通道 | 召回仍靠 manifest（同 a） |

### 5.2 推荐组合：a + c 为主，b 为可选增强

- **主方案（a+c）**：**本地内容寻址图片目录 + `manifest.jsonl`**。图片字节按 sha256 内容寻址落盘（`images/前2位/全串.ext`），永不自动删（永久保留）；manifest 记录 `event → post → image` 三层关联、图注、认知结果、去重键、来源溯源（`source=scrape`）。这就是唯一的"图文库"。
- **可选增强（b）**：用 `dangerous-im bot-feed` 把描述文字灌进 IM 知识库，**只为覆盖"有人在 IM 对话里问机器人文字问题"的场景**；图片永远从本地库出。若用户确认不在 IM 里问机器人（路线甲），此项可不做。

### 5.3 永久保留 / 指定服务器 / 去重 / 容量告警（本地文件系统层）

| 需求 | v1.x/v2.0 做法 | **v3.0 本地做法** |
|---|---|---|
| 图片永久保留 | `permanent` 标记 + cleaner 豁免 + 远景 expires_at | 本地文件**不设 TTL、不跑清理**；内容寻址目录只增不删；撤销需人工删除并同步 manifest |
| 指定服务器部署 | `scrape.deploy.node` + blob 存该节点 | `data_dir` 配置项指向指定服务器的本地目录/挂载卷；"管理端可选部署位置" = 改配置即可迁移；发图时经 CLI 上传到 IM 既有存储（与图文库存储是两回事） |
| 三重去重 | mid / body_sha256 / 图片 sha256 | `external_id`（增量锚点）+ `content_hash`（正文）+ 图片 `sha256`（内容寻址，天然一份）；manifest 按稳定键幂等 |
| 容量告警 | DB 查询 + 对象目录监控 | 本地脚本定期统计 `data_dir` 文件数/磁盘占用（`du`/计数）+ 阈值告警（可挂一个轻量 automation）；单图上限、内容寻址去重控增长 |

### 5.4 召回怎么做（不依赖服务端 BM25）——关键技术点讲透

**主召回路径：agent 读本地 manifest，用 LLM 语义匹配，两级召回。**

```mermaid
flowchart LR
    Q["用户意图：'找X剧剧照'"] --> I1["第1级：event 级索引匹配<br/>读 manifest 中每个 event 的<br/>title/summary/tags（数量少，可全载入上下文）<br/>LLM 语义匹配命中 1~N 个 event"]
    I1 --> I2["第2级：展开命中 event 的 post/image<br/>按图注/caption/标签二次筛<br/>按 image_policy + 时间排序 + sha256 去重"]
    I2 --> I3["agent 输出选图 + 证据锚点<br/>（哪些图、对应哪个 event、理由）"]
    I3 --> I4["交 dangerous-im CLI 发送"]
```

1. **第 1 级（事件级索引）**：manifest 里每个 event 带 `title`/`summary`(≤200字)/`tags`——这些本就是 LLM 归类产物，天生适合语义匹配。event 数量远小于 post/图片数量，**可全量载入 agent 上下文做语义匹配**，无需向量库。
2. **第 2 级（展开明细）**：命中 event 后展开其下 post/image，用图注 `caption` + 标签二次筛，按 `image_policy` + 时间排序，sha256 去重，取前 N 张。
3. **规模化兜底（P2）**：若 event 增长到上下文装不下，落一个本地轻量索引（关键词倒排 JSON 或本地 embedding + 余弦相似度脚本），先 topK 粗筛再进 LLM 精排；**不必引入服务端 BM25**。
4. **可选 b 路径的关系**：IM 知识库（bot-feed）只服务"在 IM 问机器人"的文本问答；图片召回**以本地 manifest 为唯一真相源**。两者用 `external_id`/`event_key` 对齐，**不追求强一致**——IM 知识库是可选镜像，本地库是主库（一致性风险见 §7 R3）。

> **为什么这样可行**：v2.0 的 BM25 是字符级检索，需要服务端 `bot_learning_items` + `buildContext`；Skill 形态下 agent 本身能读全部 event 摘要做语义理解，**语义匹配质量甚至优于 BM25**，且零服务端依赖。代价是每次召回要读 manifest（可控：event 级摘要体积小）。

---

## 6. 定时与登录态

### 6.1 首次人在环建库 vs 每日 00:00 增量

| 阶段 | 做法 | 执行者 | 人在环 |
|---|---|---|---|
| **首次全量建库** | 人连接 browser MCP 并登录（验证码/扫码/Sina Visitor 真人）→ agent 仿真人探规则、固化 `evaluate_script`、`dom_cua_get_visible_dom` 读文章 → 样本校准 → 全量翻页不设边界 → 内容寻址落盘 + manifest | 人 + agent + browser MCP | **是**（登录/探规则/校准） |
| **每日 00:00 增量** | automation 定时唤醒 agent → 按 `external_id` 增量抓 → 事件级去重 → append manifest → LLM 归类新条目 | automation + agent + browser MCP | 否（登录失效时回退到是） |

### 6.2 定时路径选型（沿用事实组 B 先例）

| 路径 | 做法 | 评价 |
|---|---|---|
| **A. WorkBuddy automation + prompt 调 browser MCP（★推荐）** | 用 `automation_update` 建 RRULE 定时任务，prompt 里直接写步骤调 `mcp__browser__*`（同 `06b7ab27…`/`b8d52e1c…` 两个生产先例） | **最稳、有生产实例、能跑 LLM 归类**；首选 |
| B. automation 绑定 Skill | DB 有 `skills_json` 字段但现网全空、`automation_update` 无 skill 参数 | 无实例，不选 |
| C. codebuddy -p + --allowedTools + --mcp-config + OpenRC cron | 技术可行 | 无实例、需预授权，作为 gentoo 侧无人值守的备选 |
| D. 纯 CLI + cron | 最稳 | 失去 LLM 归类能力，不选 |

**推荐 A**。可配置 0:00 的做法（示意）：

```
automation_update(mode=create,
  name="危险·内容图文库每日增量",
  scheduleType=recurring,
  rrule="FREQ=DAILY;BYHOUR=0;BYMINUTE=0",   # 需确认调度时区；若按 UTC 则 BYHOUR=16 对应上海次日 00:00
  prompt="加载 dangerous-content Skill：读状态游标→用 mcp__browser__* 增量抓微博/新闻→事件级去重→LLM 归类→写本地 manifest。失败如实记录、不绕过登录、不写 Cookie。",
  cwds="<WORKSPACE>")
```

> **时区注意**：`BYHOUR=0` 按哪个时区解释需实测确认（上海 vs UTC）。若调度按 UTC，则设 `BYHOUR=16`（UTC 16:00 = 上海次日 00:00）。这点列为 §7 待拍板项。

### 6.3 登录失效的人工回退点

- **监测**：连续 N 次抓取返回登录页/验证码/403 → 标记 target 失败并**如实记录告警**（不硬撞风控、不写 Cookie、不自动绕过登录）。
- **回退点**：人重新连接 browser MCP、登录、更新专用 profile → 重跑样本校准 → 恢复增量。沿用现有 automation 铁律。
- **首次登录态**：真人式操作，验证码/扫码/短信必须人完成；profile 跨 run 复用以便增量。

### 6.4 一个 SKILL.md 两平台共用 + 各写守护层

- **同规范一份两用**：`dangerous-content` 与 `dangerous-im` 的 SKILL.md 遵循同一 frontmatter + Markdown 规范，分别安装到 `~/.workbuddy/skills/` 与 gentoo `~/.codebuddy/skills/`；差异仅在**安装路径**与脚本内写死的 `~/.workbuddy/...` 路径常量 → 建议用环境变量/配置覆盖路径。
- **守护/调度层各写一份**：定时由 automation（WorkBuddy 平台）承载；若 gentoo 侧需无人值守，另写 OpenRC cron + codebuddy -p（路径 C）。SKILL.md 本体不绑定平台。

---

## 7. 任务分解 + 风险 + 待用户拍板

### 7.1 任务列表（≤5 个，有序；侧重 Skill 编写、automation 配置、本地数据管道）

| ID | 任务名 | 涉及文件 / 产物 | 依赖 | 优先级 |
|---|---|---|---|---|
| **T01** | **项目基础设施（配置 + Skill 骨架 + 数据契约）** | `dangerous-content/SKILL.md` 骨架（frontmatter + 章节）；`dangerous-im/SKILL.md` 增补「会话发图」小节；`config.yaml`（`data_dir`/`schedule` 00:00+时区/`scrape.targets`/发图目标）；`schema/source.payload.json`、`schema/cog.result.json`、`schema/manifest.jsonl`；两平台安装路径说明 | 无 | P0 |
| **T02** | 首次全量建库 + 采集工作流（人在环） | SKILL.md §4/§5 正文（browser MCP 采集、evaluate_script 固化、样本校准、全量无边界+断点续跑、状态游标、三重去重、登录回退）；本地图片内容寻址落盘 | T01 | P0 |
| **T03** | LLM 归类聚类 + 本地图文库 + 召回 | SKILL.md §6/§7 正文（聚类 schema、证据锚点校验、幂等去重、event 级两级召回、规模化兜底）；`manifest.jsonl` 读写；可选 `bot-feed` 灌文字增强 | T01 | P0 |
| **T04** | 发图链路 + automation 定时配置 | `dangerous.mjs` 补 `image-upload --scope chat` + `send --image`（走现成 `POST /api/v1/images`）；SKILL.md 发图工具清单与鉴权（token 路径）；`automation_update` 建每日 00:00 定时任务（prompt 调 MCP、时区校准） | T02, T03 | P0 |
| **T05** | 端到端联调 / 灰度 / 回滚 / 风险收口 | 首次建库→增量→归类→召回→agent 代发→IM 渲染全链路验证；登录失效演练；manifest 一致性校验；容量告警；回滚预案（停 automation + 归档 `data_dir`） | T02, T03, T04 | P1 |

```mermaid
graph LR
    T01 --> T02
    T01 --> T03
    T02 --> T04
    T03 --> T04
    T04 --> T05
```

### 7.2 风险清单

| # | 风险 | 触发点 | 缓解 |
|---|---|---|---|
| **R1** | **IM 机器人无法自动发图的期望落差**（新增，最大） | 用户以为"在 IM 问机器人就发图"，实际需人在 WorkBuddy 触发 | §2 正面澄清并请用户拍板；文档/交付反复强调"发到 IM ≠ 在 IM 触发" |
| **R2** | **agent 手动触发 vs 自动定时的边界**（新增） | 采集可定时，但发图若也自动化就涉及无人值守发图的安全/审计 | 默认发图由人触发；若 automation 代发须补白名单/审计（§4.5 代价、§7 待拍板） |
| **R3** | **本地图文库与 IM 知识库两套召回一致性**（新增） | 可选 `bot-feed` 文字镜像与本地库不同步 | 本地库为唯一真相源，IM 知识库仅可选镜像；用 `external_id`/`event_key` 对齐，不强一致；路线甲下可不启用 b |
| **R4** | **LLM 归类幻觉/错判**（承接 v2.0 R-X3） | 跨源/跨事件误归一组 → 召回错图 | 证据锚点强制校验 + 粗筛缩面 + 置信度阈值 + 人工抽检；错判可改 manifest 拆事件 |
| **R5** | **登录态失效**（承接 v2.0 R-X1） | cookie 过期/验证码/扫码/风控 | 监测连续失败如实记录告警；人工回退重登更新 profile；不绕过登录、不写 Cookie |
| **R6** | **agent 长流程执行稳定性**（新增） | 全量抓取/批量归类上下文长、中途失败 | SKILL.md 显式断点续跑 + 分批 checkpoint + 幂等去重；单批规模控制；失败页不放行游标 |
| **R7** | **首次全量规模冲击**（承接 R13） | 全量无边界，瞬时图片/磁盘压力 | 内容寻址去重 + 分批落盘 + 限速仿人 + 断点续跑；先小账号灰度 |
| **R8** | **反爬/账号风控** | 高频抓取触发封号 | 翻页随机间隔、图片低并发、失败退避、登录态隔离、失败告警不硬撞 |
| **R9** | **永久库无限增长** | 每天增量 + 永不删 | 内容寻址去重 + 单图上限 + 容量阈值告警 + 人工撤销通道 |
| **R10** | **发图目标/鉴权误用** | CLI token 泄露或发错目标 | token 仅在 `~/.config/dangerous-ai/token`；manifest 归属校验；发图目标在 SKILL.md 显式确认 |

### 7.3 待用户拍板项（按阻塞程度排序）

| # | 问题 | 影响 | 建议默认值 |
|---|---|---|---|
| **1（阻塞）** | **路线甲（agent 代发）还是路线乙（机器人自己发）？** | 决定整个在线管道/Skill 职责/任务范围；乙会推翻本方案 | **路线甲**（服务端零改动、安全可控） |
| 2 | Skill 拆分：2 个（`dangerous-content` + 现成 `dangerous-im`）还是单一大 Skill？ | Skill 编写与维护 | **2 个组合** |
| 3 | 存储方案：本地 manifest+图片目录（a+c）为主，是否启用 `bot-feed`（b）文字镜像？ | 召回实现与一致性 | **a+c 为主，b 默认不开**（除非要在 IM 问机器人） |
| 4 | 发图目标：IM 会话 / 朋友圈 / 文章？会话图是否要给 CLI 补 `send --image`？ | T04 范围 | **先补会话发图**，朋友圈/文章现成可用 |
| 5 | 自动化定时时区：0:00 按上海还是 UTC 解释？ | automation RRULE 参数 | **上海 00:00**（若为 UTC 则 `BYHOUR=16`） |
| 6 | 是否允许 automation 无人值守**自动发图**（而非人触发）？ | 是否需补服务端级白名单/审计 | **默认否**（人触发）；若要自动发须另设计审计 |
| 7 | 首批抓取目标（具体微博 UID / 新闻源）、是否设全量时间下界？ | 全量规模与灰度节奏 | 先 1 UID + 1 新闻源灰度；全量无边界但分批 checkpoint |
| 8 | `dangerous.mjs` 路径常量（`~/.workbuddy/...`）两平台兼容方式？ | 两平台共用 | 用环境变量/配置覆盖路径常量 |

---

> **交付说明**：本文为 v3.0 转向版可行方案，供主理人汇总。核心是先请用户拍板 §2.4 的路线甲/乙；拍板甲后按 T01→T04 推进、T05 收尾，服务端零改动。任何落地细节必须守住 §0 不变量清单，尤其「大脑 `--tools ""`」与「发到 IM ≠ 在 IM 触发」这条认知边界。
