# 危险 · 通用内容智能工作流设计 v2.0

> **定位**：v1.0（可行性与五层架构）→ v1.1（三层关联 `event → post → image` + 永久保留 + 全量/增量抓取）之后的**重大升级版**。v2.0 不再是「微博抓图入库」的单一需求，而是**通用内容智能工作流**：任何内容源（微博、新闻、文章……）进来，由 **LLM 判断如何归类**，由内容智能决定**回答时如何调用图片**，端到端一条链路讲清楚。
>
> **基线**：`DESIGN-bot-image-memory-v1.0.md`、`DESIGN-bot-image-memory-v1.1.md`。凡本文未声明变更者，一律沿用 v1.1（进而 v1.0）的结论。本文**不写实现代码**；payload schema、表结构示意、令牌格式、配置示例、提取脚本伪代码仅作契约示意。
>
> **本轮输入**：用户对 v1.1 待拍板项的 8 条回答 + 新增需求（见 §1 逐条落地）。
>
> **事实锚点（本轮查证，不得推翻）**：
> - **事实组 X（chrome-devtools MCP 边界）**：33 个 MCP 工具只能由 agent 在对话里逐次交互式调用，无 cron/后台入口，uid 依赖实时快照；「人在环仿真人浏览」完全可行（`evaluate_script` 执行任意 JS 提取 DOM + `filePath` 落盘、模拟滚动/点击、`emulate` UA、`get_network_request` 看接口）。两条逃生通道：① 同包 `chrome-devtools` **CLI 可被 shell 脚本驱动**（`--output-format=json`、daemon 跨命令保状态）；② 默认 profile 目录 `$HOME/.cache/chrome-devtools-mcp/chrome-profile` **跨 run 复用登录态**，可用 `--userDataDir` 指定专用 profile。障碍：验证码/扫码/短信需真人、部分账号禁 WebDriver 登录、cookie 会过期。**客观矛盾：纯 MCP 无法每天 0:00 无人值守。**
> - **事实组 Y（LLM 与发图安全边界）**：机器人大脑链路强制 `--tools ""`（纯文本进/出，工具全禁，`no_hardcoded_prompt_test.go` 守卫钉死），`Provider.Complete` 无动作返回位。必须区分两个 LLM 角色：**内容处理 LLM**（离线/服务端侧，归类/聚类/描述/配图策略，可用工具、可批量）与**机器人大脑 LLM**（在线回话，零工具，只产文本）。「回答时 LLM 调图」只能走「大脑产文本意图 → 服务端裁决」或「服务端召回后用内容 LLM 判断配图」，**绝不开大脑工具权限**。
> - **事实组 Z（不变量）**：AES-256-GCM + AAD 命名空间隔离；三节点 KEK 一致；`--tools ""`；程序零内置提示词守卫；联邦线协议白名单（v0.61.0 教训）；图片字节默认不跨节点、按 `blob_id` 懒回源；前端零改动。

---

## 0. 不变量守住情况（逐条对照）

| 不变量 | v2.0 如何守住 |
|---|---|
| AES-GCM + AAD 隔离 | v1.1 的 `learn:` / `image:` / `learnevt:` / `learnpost:` / `learnimg:` **全部保留不复用**；v2.0 新增字段启用**全新命名空间** `learncog:` / `learnsrc:`（§6.4） |
| 三节点 KEK 一致 | 新表/新字段密文随联邦原样搬运；升级前核对三节点 KEK（§6.5） |
| `--tools ""` 大脑零工具 | 「LLM 归类」= 内容 LLM 离线批处理；「LLM 调图」= 内容 LLM 在服务端召回后裁决（机制 C）或大脑文本意图（机制 B，可选）。**大脑链路工具权限始终为零**（§5） |
| 零内置提示词守卫 | 内容 LLM 的所有提示词/规则作为**配置数据或角色卡数据**注入，程序只调用不含提示词字面量；不触发 `no_hardcoded_prompt_test.go`（§4.5、§5.4） |
| 联邦白名单 | 扩展统一流 `WireLearnGraph` 的 `kind` 枚举（新增 `cog` / `src`），**同步进白名单 + 三节点同时升级**（§6.5） |
| 字节不跨节点、懒回源 | 永久图字节**只存「指定服务器」**（配置化部署位置），默认不做多节点各存一份；联邦只传引用/`blob_id`，懒回源不变（§3.5、§6.2） |
| 前端零改动 | 发图仍走连续 `kind:image`，前端 `kind==='image' && blob_id` 现成渲染，零改动（§5.5） |

---

## 1. 一句话结论 + 8 项决策逐条落地

**一句话结论**：v2.0 把「抓微博配图」升级为**两条端到端管道**——离线侧用「chrome-devtools MCP 人在环建库 → CLI/cron 每日 0:00 增量」，经**通用内容源适配器**统一产出标准 payload，再由**内容 LLM 离线做事件聚类/描述/打标签**入库；在线侧「提问 → BM25 召回 → 内容 LLM 用配图策略筛选候选图 → 服务端裁决 → 组图发送 → 联邦/回源 → 前端渲染」。**LLM 全程只在「内容侧」和「服务端召回后」参与，机器人大脑永远零工具、纯文本**——既满足「LLM 判断归类与调图」，又不破安全红线。

| # | 用户决策（本轮输入） | v2.0 设计决策 | 对 v1.1 的变更点 | 落地章节 |
|---|---|---|---|---|
| 1 | 抓取方式改为 chrome-devtools MCP，仿真人浏览；范围扩到新闻等通用内容 | 采集改为**两阶段**：阶段一 MCP 人在环建库（登录+探规则+固化 `evaluate_script` 提取逻辑+样本校准+留 profile）；阶段二 CLI+cron 无人值守增量。**不再假设独立 Python/Node 抓取程序**（CLI/Playwright 仅为手段） | 推翻 v1.1「外部独立抓取程序（Python/Node）」形态；抓取手段换成 MCP/CLI；范围从微博扩到通用内容 | §2、§3 |
| 2 | 每天 0:00（上海时间），且时间可配置/自动设定 | 默认 `00:00 Asia/Shanghai`，写入配置（带时区 cron / RRULE），管理端可改；固定时区防夏令时漂移 | v1.1 建议 03:00 → **00:00 且配置化** | §3.3 |
| 3 | 首次全量抓所有，不设近 2 年/5000 条边界 | 首次全量**不设时间下界/条数上限**，真人式翻页抓到底；靠断点续跑 + 幂等兜底，分批 checkpoint 控冲击 | 推翻 v1.1 §7 待拍板 #3「近 2 年/上限 5000」（默认值作废） | §3.1、§3.2 |
| 4 | 相同事件不限制微博数量 | **去掉 v1.1 的 `M=10` 事件扩展微博数硬上限**；一个事件可关联任意多条 post/图。仅保留**发送层**可配置的每轮发图上限 `N`（UX 防刷屏，与存储完整性解耦） | v1.1 §4.2/§4.3 的 `M` 上限删除；`N` 改为配置化、默认放宽 | §4.6、§5.5 |
| 5 | 事件界定用 LLM 分辨 | **LLM 聚类从 v1.1 的 P1 升为主方案**：内容 LLM 离线批量聚类 + 生成 BM25 描述 + 打标签；「话题/时间窗 + 运营确认」降级为兜底/校验；必须有证据锚点防幻觉 | v1.1 §2.4「话题+时间窗候选 + 运营确认」→ **LLM 聚类主方案** | §4 |
| 6 | 永久图字节只存指定服务器，但管理上能选择部署位置 | 新增**部署位置配置** `scrape.deploy.node`：抓取任务绑定到哪台服务器、字节只落该节点；管理端/配置可选。默认不做多节点各存一份（守住不变量） | v1.1 §3.5「n0 单点 + 各节点各自抓」→ **配置化指定服务器**，默认单节点 | §3.5、§6.2 |
| 7 | 抓取程序语言用 chrome-devtools MCP | 同 #1：不写独立抓取程序；阶段二用 **CLI（同包，shell 驱动）** 为主，Playwright+storageState 为稳定性备选，automation+agent 为轻量补充 | 推翻 v1.1「Python/Node 抓取程序」 | §3.2、§3.4 |
| 8 | `source` 新增 `scrape` 值 | `bot_learning_items.source` 的 CHECK 扩展新增 `'scrape'`（v1.1 待拍板 #8 落定） | v1.1 待拍板 → **确定新增 `scrape`**，一次迁移改 CHECK | §6.1 |

---

## 2. 完整工作流程全景（本轮最重要产出）

### 2.1 两大阶段总览

整条链路分为**离线内容管道**与**在线问答管道**，二者通过「知识库 + 三层关联图 + LLM 认知结果」衔接。核心分工：

- **离线内容管道**：把「外部内容」变成「可被 BM25 召回的文字 + 可发送的图文关联图 + LLM 认知结果」。**全程人在环仅发生在采集阶段一**；LLM 为内容 LLM（可批量、可用工具）。
- **在线问答管道**：把「用户提问」变成「文本回复 + 组图」。**大脑 LLM 零工具只产文本**；配图由内容 LLM（机制 C，可选）+ 服务端裁决完成，人不在环。

| 阶段 | 子流程 | 谁执行 | 数据状态 | 人在环 |
|---|---|---|---|---|
| 离线 | ①采集（阶段一建库） | 人登录 + agent 用 MCP 仿人浏览 | 原始页面/接口响应 → 原始 payload | **是**（登录/验证码/探规则） |
| 离线 | ①采集（阶段二增量） | chrome-devtools CLI + cron | 原始 payload（本地落盘） | 否（登录失效时回退到是） |
| 离线 | ②结构化 | 适配器 + `evaluate_script` | 原始 → 标准 `SourcePayload`（明文） | 否 |
| 离线 | ③LLM 认知 | 内容 LLM（离线批处理） | 明文 payload → 认知结果（聚类/描述/标签） | 否（可抽检） |
| 离线 | ④图文绑定 | 适配器 + 图片下载 | 图片字节（明文）→ 计算 sha256 | 否 |
| 离线 | ⑤入库 | 「危险」服务端入库 API | 文字/元数据 → **密文**（AAD）；字节 → 加密落盘 | 否 |
| 离线 | ⑥联邦 | 服务端 replicator | 密文/引用 → wire（白名单） | 否 |
| 在线 | ⑦提问 | 用户 → IM | 明文提问 | 是（用户） |
| 在线 | ⑧召回 | 服务端 BM25 | 密文检索 → `learning_item_id` 集合 + 引用 | 否 |
| 在线 | ⑨配图决策 | 内容 LLM（机制 C，可选） | 候选图引用 → 排序/筛选结果 | 否 |
| 在线 | ⑩服务端裁决 | 服务端 | 白名单/上下文校验 | 否 |
| 在线 | ⑪组图发送 + 联邦/回源 | 服务端 | 引用 → `kind:image` 消息 + wire | 否 |
| 在线 | ⑫前端渲染 | 前端（零改动） | `blob_id` → 图片显示 | 是（用户看图） |

> **数据状态约定**：`原始`=网页/接口原始响应；`结构化`=标准 `SourcePayload`；`认知`=LLM 产出的聚类/描述/标签；`密文`=AES-GCM + AAD 后入库；`引用`=仅 `blob_id`/`event_id` 等 ID，不携字节。

### 2.2 离线内容管道（Flowchart）

```mermaid
flowchart TD
    subgraph S1["①采集（人在环 + 每日增量）"]
        A0["人连接 chrome-devtools MCP<br/>登录目标站点（验证码/扫码需真人）"]
        A1["agent 仿真人浏览<br/>滚动/点击/emulate UA<br/>evaluate_script 提取 DOM<br/>get_network_request 看接口"]
        A2["固化提取逻辑（evaluate_script 脚本）<br/>样本校准 + 留住专用 profile"]
        A3["阶段二：CLI + cron 每日 00:00<br/>+ storageState/--userDataDir 加载登录态"]
        A4["原始产物落盘<br/>HTML/接口JSON + 图片字节"]
        A0 --> A1 --> A2 --> A3 --> A4
    end

    subgraph S2["②结构化（通用内容源适配器）"]
        B1["SourceAdapter.discover/extract<br/>微博 / 新闻 / 文章适配器"]
        B2["统一产出 SourcePayload<br/>id/url/title/content/author/<br/>publish_time/source/source_type/<br/>images[]/content_hash"]
        B3["三重去重<br/>external_id / content_hash / 图片sha256"]
        A4 --> B1 --> B2 --> B3
    end

    subgraph S3["③LLM 认知（内容LLM，离线批处理）"]
        C1["事件聚类<br/>同类内容归一个 event<br/>（证据锚点防幻觉）"]
        C2["生成 BM25 可召回描述<br/>≤4000字要点 + 事件摘要短句"]
        C3["打标签 + 生成图注<br/>产出配图策略提示"]
        C4["认知结果结构化 + 校验<br/>幂等（内容哈希键）"]
        B3 --> C1 --> C2 --> C3 --> C4
    end

    subgraph S4["④图文绑定 + ⑤入库（服务端）"]
        D1["图片下载（Referer/重试/缩放）<br/>计算最终明文字节 sha256"]
        D2["文字入 bot_learning_items<br/>source='scrape'，AAD learn:"]
        D3["图片入 image_blobs<br/>permanent + 远景 expires_at<br/>AAD image:"]
        D4["三层关联入 events/posts/post_images<br/>AAD learncog:/learnsrc:"]
        C4 --> D1
        C4 --> D2
        D1 --> D3
        D2 --> D4
        D3 --> D4
    end

    S4 --> E["⑥联邦：WireLearnGraph(kind+=cog/src)<br/>进白名单 + 三节点升级<br/>字节不跨节点、按 blob_id 懒回源"]
```

### 2.3 在线问答管道（Flowchart）

```mermaid
flowchart TD
    Q["⑦用户提问"] --> R1["⑧服务端 BM25 召回<br/>buildContext / learnSegment<br/>TopK 命中 learning_item_id"]
    R1 --> R2["按三层关联图聚合<br/>item → post → event → 兄弟post → 图<br/>（去掉 M 上限，取全量候选图）"]
    R2 --> R3["候选 blob_id 集合 + 召回上下文"]

    R3 --> M1["⑨内容LLM配图决策（机制C，可选）<br/>读候选图图注/标签/上下文<br/>输出排序/筛选 + 证据"]
    M1 --> M2["超时/失败降级到基线A<br/>（按相关度+时间排序）"]

    R3 --> N0["大脑 LLM（--tools '' 不变）<br/>纯文本回复，零图片感知"]
    M2 --> D["⑩服务端统一裁决<br/>白名单 + bot匹配 + active<br/>+ 本轮召回上下文 四重校验<br/>+ 限流/审计"]
    N0 --> D
    D --> S["⑪组图发送<br/>文本(kind:text) + 连续N条kind:image<br/>剔除令牌（若用机制B）"]
    S --> F["outbox 联邦；对端登记元数据<br/>+ 按 blob_id 懒回源"]
    F --> V["⑫前端零改动渲染<br/>kind==='image' && blob_id → ImageMessage"]
```

### 2.4 端到端调用时序（Sequence Diagram）

```mermaid
sequenceDiagram
    autonumber
    participant H as 人(运营)
    participant M as chrome-devtools MCP / CLI
    participant A as SourceAdapter
    participant L as 内容LLM(离线/服务端)
    participant DB as 知识库+三层关联(密文)
    participant U as 用户
    participant B as 大脑LLM(--tools '')
    participant S as 服务端召回+裁决
    participant IM as IM 发送+联邦

    Note over H,DB: 离线内容管道
    H->>M: 连接+登录（验证码/扫码人工）
    M->>M: 仿人浏览，evaluate_script 提取DOM
    M->>A: 原始产物 → discover/extract
    A->>A: 产出 SourcePayload + 三重去重
    A->>L: 批量送 payload 请求认知
    L-->>A: 事件聚类/描述/标签/图注(带证据锚点)
    A->>DB: 文字入 items；图入 blobs(permanent)；三层关联；认知结果
    Note right of DB: 全量首次无边界；此后 CLI+cron 每日00:00 增量

    Note over U,IM: 在线问答管道
    U->>S: 提问
    S->>DB: BM25 召回 + 三层图聚合(去M上限)
    DB-->>S: learning_item_id + 全量候选 blob_id + 上下文
    S->>L: (机制C) 候选图重排/筛选
    L-->>S: 排序结果+证据（超时降级基线A）
    S->>B: 召回上下文 → 生成纯文本回复
    B-->>S: 文本（零工具、无图片感知）
    S->>S: 四重校验 + 限流/审计 + 组图决策
    S->>IM: 文本 + 连续N条 kind:image
    IM->>IM: outbox 联邦 + blob_id 懒回源
    IM-->>U: 前端零改动渲染图文回复
```

---

## 3. 采集方案：两阶段设计（回应 MCP 矛盾）

**核心矛盾**：纯 MCP 只能人在环逐次调用，无法每天 0:00 无人值守；但用户要「仿真人浏览」且「不写独立抓取程序」。**解法 = 阶段一用 MCP 把「怎么抓」探明并固化，阶段二让可被脚本驱动的同包 CLI 复用这套逻辑和登录态自动跑。** 登录失效时回退阶段一人工重登。

### 3.1 阶段一：人在环 MCP 建库

| 步骤 | 动作 | 产出 | 关键点 |
|---|---|---|---|
| 1. 连接与登录 | 用户把 chrome-devtools MCP 连接给 agent，本人登录目标站点（微博/新闻） | 已登录的浏览器 profile | 验证码/扫码/短信**必须真人**；部分账号禁 WebDriver 控制则需换普通登录 profile |
| 2. 探明规则 | agent 仿人浏览：滚动加载、`click`、`emulate` UA、`get_network_request` 观察站点接口 | DOM 选择器 / 接口 URL 与参数 / 分页规则 / 反爬信号 | 优先找站点**接口**（一次拿结构化 JSON），DOM 提取作为兜底 |
| 3. 固化提取逻辑 | 把提取过程写成 `evaluate_script` 脚本（JS 在页面上下文执行），统一产出 §3.4 的 `SourcePayload` | 每个适配器一份提取脚本（`extractor.js`） | 脚本作为**配置数据**落盘，不进「危险」服务端进程 |
| 4. 样本校准 | 抓 1~N 条样本，人工核对字段/图文绑定/图序是否正确 | 校准后的提取脚本 + 样本 golden 文件 | 校准样本作为回归基线（脚本改了能对比） |
| 5. 留住 profile | 用 `--userDataDir` 指定专用抓取 profile 目录，跨 run 复用登录态 | 专用 profile（含登录 cookie） | 默认 profile 目录 `~/.cache/chrome-devtools-mcp/chrome-profile` 也跨 run 复用；专用目录便于隔离/备份/失效重登 |
| 6. 首次全量 | 真人式翻页，**抓所有历史**，不设时间下界/条数上限 | 全量原始产物落盘 | 靠断点续跑 + 幂等兜底控冲击（§3.2） |

> 阶段一的本质是「**人肉 + agent 把不可知的站点规则变成已知的、可重复执行的提取脚本 + 一份有效登录态**」，为阶段二铺路。

### 3.2 首次全量无边界的冲击控制（回应第 3 条）

用户要「抓所有」，但全量瞬时规模可能很大。不设边界 ≠ 不做工程治理：

| 措施 | 说明 |
|---|---|
| 分批 checkpoint | 逐页/逐批落盘并 `fsync`，每批确认入库后再推进游标；崩溃可续跑，不从头再来 |
| 断点续跑 | 状态文件记录 `last_external_id` / `cursor_published_at` / `last_full_at`，全量中途失败从断点继续 |
| 限速仿人 | 翻页随机间隔、图片低并发，既仿真人又降风控（事实组 X：工具齐全） |
| 幂等兜底 | `external_id`（源站原始 id）+ `content_hash` + 图片 `sha256` 三重去重，重复抓不产生重复数据（§3.4、§6.3） |
| 分批入库 | 全量产物分批走入库 API，避免一次灌爆 BM25 索引/对象存储 |

### 3.3 阶段二：每日 0:00 增量（三条路对比 + 推荐）

| 路径 | 做法 | 无人值守 | 复用阶段一成果 | 稳定性 | 评价 |
|---|---|---|---|---|---|
| **A. chrome-devtools CLI + cron（★推荐）** | 同包 `chrome-devtools` CLI 可被 shell 驱动（`--output-format=json`、daemon 跨命令保状态），cron 每日 00:00 触发，加载阶段一的 `--userDataDir` profile 与固化的 `evaluate_script` 提取逻辑 | 能（登录有效期内） | **最高**：同一 profile + 同一提取脚本，几乎零改写 | 中：登录失效需人工 | 改动最小、最贴合「不写独立程序」；首选 |
| B. Playwright + storageState | 把阶段一固化的 DOM/接口提取逻辑移植到 Playwright，用 `storageState` 加载登录态，常驻/cron 跑 | 能（storageState 有效期内） | 中：提取逻辑要移植 | 高：更成熟的无人值守生态、更好调试 | 当 A 路径登录态频繁失效时的稳定性升级备选 |
| C. WorkBuddy automation + agent（RRULE） | 用 automation 定时唤醒 agent（RRULE 每日 0:00），agent 用 MCP 仿人浏览抓取 | 能（登录有效期内） | 高：直接用 MCP | 中：占 agent 会话、成本/稳定性受限，同样依赖登录态 | 轻量补充/兜底，适合作为 A 失效时的临时提醒式抓取 |

**推荐：主路径 A（chrome-devtools CLI + cron），B 作为稳定性升级备选，C 作为轻量补充。** 理由：A 最大程度复用阶段一成果、最贴合用户「不写独立抓取程序」的诉求；把「仿真人提取逻辑」写在阶段一的脚本里，阶段二只是「定时重放」，两层解耦。

**时间配置化（回应第 2 条「可配置/自动设定」）**：默认 00:00、时区固定 `Asia/Shanghai`，写入配置，管理端可改；用带时区的 cron/RRULE 防夏令时漂移。

```yaml
# 采集调度配置示例（示意）
scrape:
  schedule:
    cron: "0 0 * * *"            # 默认每日 00:00
    timezone: "Asia/Shanghai"    # 固定时区，避免漂移
    enabled: true
  deploy:
    node: "n0"                   # 抓取任务绑定服务器；图片字节只落此节点（回应第6条）
    profile_dir: "/var/lib/dangerous-scrape/profile-weibo"  # --userDataDir
  targets:
    - adapter: weibo
      uid: "1234567890"
      mode: full_then_incremental   # 首次全量(无边界) + 此后增量
    - adapter: news
      site: "example-news"
```

### 3.4 通用内容源适配器（Source Adapter）

为支持「微博、新闻、其他站点各写一个适配器」，设计一个统一抽象：每个适配器负责「发现入口 → 提取内容 → 分页 → 下载图片」，统一产出标准 `SourcePayload`。新增一个内容源 = 写一个适配器 + 一份 `evaluate_script` 提取脚本 + 一份样本 golden，动配置挂载即可，**不改服务端**。

**数据结构与接口（Class Diagram）**：

```mermaid
classDiagram
    class SourcePayload {
        +string id "适配器内唯一键"
        +string url "source_url"
        +string title "标题"
        +string content "正文(压缩至≤4000字)"
        +string author "作者"
        +datetime publish_time "发布时间"
        +string source "固定 scrape"
        +string source_type "weibo/news/article/video..."
        +string adapter_id "哪个适配器产出"
        +string external_id "源站原始id(去重锚点)"
        +ImageRef[] images "图片清单"
        +string content_hash "正文规范化sha256"
    }
    class ImageRef {
        +int seq "组内图序"
        +string origin_url "图床直链"
        +string sha256 "最终明文字节摘要"
        +string mime "image/jpeg..."
        +int byte_size "字节数"
        +string local_path "本地内容寻址路径"
    }
    class SourceAdapter {
        <<interface>>
        +string adapter_id
        +string source_type
        +discover(entry_point, ctx) EntryCursor
        +extract(page_or_api, ctx) SourcePayload[]
        +next_page(ctx) PageToken
        +download_image(url, ctx) bytes
    }
    class WeiboAdapter
    class NewsAdapter
    class ArticleAdapter
    class GenericHtmlAdapter
    class ScrapeOrchestrator {
        +run(target, mode) void
        +checkpoint(cursor) void
        +dedup(payload) bool
    }
    SourceAdapter <|.. WeiboAdapter
    SourceAdapter <|.. NewsAdapter
    SourceAdapter <|.. ArticleAdapter
    SourceAdapter <|.. GenericHtmlAdapter
    ScrapeOrchestrator --> SourceAdapter : 按配置调用
    SourceAdapter ..> SourcePayload : produces
    SourcePayload *-- ImageRef : contains
```

**标准 payload schema（示意）**：

```json
{
  "schema": "source.payload.v1",
  "id": "weibo:1234567890:5123456789012345",
  "url": "https://weibo.com/1234567890/5123456789012345",
  "title": "X剧开机仪式",
  "content": "今天开机……（已压缩为 ≤4000 字要点描述）",
  "author": "某账号",
  "publish_time": "2026-11-20T02:58:11+08:00",
  "source": "scrape",
  "source_type": "weibo",
  "adapter_id": "weibo",
  "external_id": "5123456789012345",
  "content_hash": "9f2c...",
  "images": [
    {"seq":1,"origin_url":"https://tvax1.sinaimg.cn/large/xxx.jpg",
     "sha256":"9f2c…","mime":"image/jpeg","byte_size":182341,
     "local_path":"images/9f/9f2c….jpg"}
  ],
  "cluster_hint": {"hashtags":["#X剧开机#"],"event_hint":"X剧开机仪式"}
}
```

**`evaluate_script` 提取脚本伪代码（示意，需人在环校准）**：

```js
// 由阶段一 agent 探明规则后固化；在页面上下文执行，返回标准 payload
() => {
  const cards = document.querySelectorAll(CARD_SELECTOR); // 选择器由探明得到
  return [...cards].map(card => ({
    external_id: card.dataset.mid || parseId(card.querySelector(A_LINK).href),
    url: card.querySelector(A_LINK).href,
    title: card.querySelector(TITLE_SEL)?.innerText ?? "",
    content: compress(card.querySelector(TEXT_SEL).innerText, 4000),
    author: card.querySelector(AUTHOR_SEL)?.innerText ?? "",
    publish_time: normalizeTime(card.querySelector(TIME_SEL).innerText),
    source_type: "weibo",
    source: "scrape",
    images: [...card.querySelectorAll(IMG_SEL)].map((img, i) => ({
      seq: i + 1,
      origin_url: pickLargest(img),
      mime: "image/jpeg"
    })),
    cluster_hint: { hashtags: parseTags(card.textContent) }
  }));
}
```

**新增一个内容源的操作清单**：
1. 新写一个 `SourceAdapter` 实现（`discover/extract/next_page/download_image`）；
2. 在阶段一用 MCP 探明该站点规则，固化一份 `evaluate_script` 脚本 + 样本 golden；
3. 在 `scrape.targets` 配置中挂载 `adapter` + 入口；
4. 若新增 `source_type` 枚举值，更新配置校验（不涉及服务端代码）；
5. 跑通样本校准 → 纳入每日增量。**服务端零改动。**

### 3.5 登录态失效的人工回退点（回应第 6 条 + 事实组 X）

- **监测**：连续 N 次抓取返回登录页/验证码/403 → 标记该 target `consecutive_failures++`，告警（不硬撞风控、不提频）。
- **回退点**：人重新连接 MCP、登录、更新专用 profile（`--userDataDir`）/ `storageState` → 重新跑阶段一校准 → 阶段二恢复。
- **部署位置配置化**：`scrape.deploy.node` 决定抓取任务在哪台服务器跑、图片字节只落该节点；管理端/配置可选。**字节只存指定服务器，默认不做多节点各存一份**（守住不变量）；如需多节点冗余须用户单独拍板（§7）。

---

## 4. LLM 归类/聚类设计（回应第 5 条 + 用户核心诉求）

**角色定位**：这里的「LLM」是**内容 LLM**，在**离线批处理**（主）与**服务端召回后**（§5 机制 C，可选）运行，**可用工具、可批量**。它**不是**机器人大脑 LLM——大脑链路 `--tools ""` 永不变。

### 4.1 内容 LLM 的三项职责

| 职责 | 输入 | 输出 | 用途 |
|---|---|---|---|
| ①事件聚类 | 一批 `SourcePayload` 的 title/content/hashtags/publish_time/source_type | 每条 payload 的 `event_id`（新建或归属已有事件）+ 聚类理由 + 置信度 | 把「同一件事的多条微博/新闻」归一组 |
| ②生成 BM25 描述 | payload + 事件内全部条目 | ≤4000 字要点描述（入 `bot_learning_items.body_cipher`）+ 事件摘要短句（≤200 字，可选注入） | 让 BM25 能召回；守住召回预算 |
| ③打标签 + 图注 + 配图策略提示 | payload + 图片清单 | 标签数组、每张图图注、事件级「配图策略」提示 | 供在线配图决策（机制 C）与展示 |

### 4.2 事件聚类主方案（LLM 升为主方案）

v1.1 用「话题/时间窗 + 运营确认」，LLM 聚类是 P1。v2.0 **反转**：

```
候选生成：按 (source_type, author, 时间窗, 话题/hashtag, 文本相似度) 先做粗筛候选组（缩小 LLM 输入面、省成本）
   ↓
LLM 精判：内容 LLM 对候选组内条目判断「是否同一件事」，输出 event_id 归属 + 理由 + 证据锚点
   ↓
证据锚点校验：每个聚类判断必须引用组内具体条目的 id / 关键句 / 时间，无证据则拒绝（防幻觉）
   ↓
落库：一条 payload → 一条 post → 归属一个 event；存量事件可增量并入
兜底/校验：话题/时间窗信号与运营抽检作为校验，错判可 revoked 拆分事件
```

- **证据锚点（防幻觉，硬性）**：LLM 输出的每个聚类归属必须携带 `evidence`（引用的 `external_id` + 关键句片段 + 时间），服务端校验这些锚点确实存在于输入 payload 中；**无锚点或锚点不存在 → 拒绝该判断、回退粗筛规则**。
- **跨源聚类**：新闻与微博讲同一件事可归一个 event（这是「通用内容」相对 v1.1 的关键增强）。

### 4.3 认知结果结构化 schema（示意）

```json
{
  "schema": "cog.result.v1",
  "batch_id": "2026-11-20T00-05-batch1",
  "clusters": [
    {
      "event_key": "evt:X剧开机:20261120",
      "title": "X剧开机仪式",
      "summary": "……（≤200字，可选注入为知识条目）",
      "tags": ["影视", "开机仪式", "X剧"],
      "image_policy": "优先用带剧照的图，按时间正序，去重后最多N张",
      "members": [
        {
          "external_id": "5123456789012345",
          "event": "new|existing:evt-xxx",
          "confidence": 0.93,
          "evidence": [
            {"external_id":"5123456789012345","quote":"今天X剧正式开机","publish_time":"2026-11-20T02:58:11+08:00"}
          ],
          "description": "……（≤4000字要点，入 BM25）",
          "captions": [{"seq":1,"caption":"开机现场主创合影"}]
        }
      ]
    }
  ]
}
```

### 4.4 调用时机、成本与幂等

| 维度 | 设计 |
|---|--- |
| 调用时机 | **主：离线批处理**（每日增量入库前，对当日 payload 批量聚类，成本可控、可用更强模型）；**可选在线**：机制 C 的配图重排用轻量模型、低延迟、超时降级（§5） |
| 成本控制 | 粗筛缩小输入面；批量调用；摘要/描述生成用中档模型，聚类用高档模型；缓存内容哈希对应的认知结果 |
| 幂等（重复跑不产生重复事件） | 认知结果以**内容哈希 + batch 语义键**缓存；事件以稳定 `event_key`/`dedup_key` + `(bot_id, dedup_key)` 唯一约束幂等；重复跑命中缓存/唯一键直接复用，不新建事件 |
| 提示词合规 | 聚类/描述/标签的提示词作为**外部配置或角色卡数据**注入，程序只读配置调用，**不含提示词字面量** → 守住 `no_hardcoded_prompt_test.go` |

### 4.5 描述可召回性（生成给 BM25 的文字）

- 描述要点化、包含事件核心实体/时间/地点/人物，去掉图片元数据与非语义噪声；
- 复用 v1.1 §2.3 决策 B：事件层**不直接进 BM25**，命中任一 post 后按 `event_id` 聚合；仅「只按事件主题问」的盲区用**极短摘要句**（≤200 字）作为普通知识条目可选注入，**默认不开**；
- 守住 v1.0 R9（≤4000 字）与 R12（图片仅以短 `blob_id` 引用，不挤占召回预算）。

### 4.6 事件不限微博数量后的规模控制（回应第 4 条）

- **存储/聚类层**：去掉 v1.1 的 `M=10` 硬上限——一个 event 可关联**任意多** post 与图片（用户第 4 条）。
- **召回/发送层**：全量候选图都进入候选集，但为防刷屏/内存爆炸，仅保留**每轮发图上限 `N`**（配置化、默认放宽，可按策略「全发 / 取前 N」），并有单次参与扩展的事件数 `K`（TopK 命中）。`N` 是 UX 层发送上限，**与数据完整性解耦**——所有图都在库里，只是每轮按策略选发。
- **排序**：`ORDER BY publish_time, image_seq`（可配置正/倒序）+ 按 `blob_id` 去重；配图决策（机制 C）可在截断前重排，把最贴切的图排到前面。

---

## 5. 回答时「LLM 如何调用图片」的机制（回应核心诉求 + 守安全红线）

### 5.1 先厘清两个 LLM（本设计的安全基石）

| 角色 | 运行位置 | 工具权限 | 职责 | 是否可「调图」 |
|---|---|---|---|---|
| **内容处理 LLM** | 离线批处理 / 服务端召回后 | 可用工具、可批量（在服务端域，不在大脑链路） | 聚类、描述、标签、图注、**配图策略** | **是**（通过服务端裁决执行，非直接发图） |
| **机器人大脑 LLM** | 在线回话（CodeBuddy 链路） | **`--tools ""` 零工具**（铁律） | 只产纯文本回复 | **否**（零感知、零权限） |

> 用户说「回答时 LLM 调用图片」——工程上只能由**内容 LLM 在服务端侧判断配图**，或**大脑在文本里表达意图、服务端裁决执行**。**绝不能给大脑开工具权限**（事实组 Y：等于给不可信 IM 输入提权，`Provider.Complete` 无动作返回位，安全红线不可破）。

### 5.2 三种可行机制对比

| 维度 | A. 召回驱动自动配图（基线） | B. 大脑文本意图令牌 → 服务端解析 | C. 服务端召回后用内容 LLM 重排/筛选候选图 |
|---|---|---|---|
| LLM 参与程度 | 无（纯查表排序） | 大脑产「意图令牌」文本 | **内容 LLM 直接判断配图**（读图注/标签/上下文排序筛选） |
| 如何「调图」 | 召回命中即按相关度/时间组图 | 大脑输出 `[[SEND_IMAGE:blob_id]]` 等令牌，服务端解析 | 内容 LLM 输出候选 `blob_id` 排序/取舍 + 证据，服务端据此选图 |
| 安全性 | 最高：零伪造面 | 中：令牌可注入 → 必须四重校验；规则须数据注入防守卫 | 高：内容 LLM 在服务端域、不进大脑链路；输出仍需裁决 |
| 改动面 | 零（大脑/协议/提示词全不动） | 中：解析 + 令牌规则数据注入 + 健壮正则/兜底 | 中：新增在线内容 LLM 调用 + 超时降级；大脑仍零改动 |
| 符合用户「LLM 判断调图」诉求 | 低（LLM 不参与） | 中（大脑表达意图，但非「判断」） | **高（LLM 真正判断并调图）** |
| 延迟/成本 | 无额外 | 无额外 | 有（在线推理）；用轻量模型 + 缓存 + 超时降级控制 |

### 5.3 推荐组合：A 兜底 + C 主决策 + B 可选增强

```
基线 A（必留，兜底）：召回命中即按 (相关度, publish_time, image_seq) 组图；内容 LLM 不可用时无缝降级到此。
   ↓
主决策 C（满足核心诉求）：服务端召回后，把「候选图引用 + 图注 + 标签 + 召回上下文 + 用户提问」送给
   内容 LLM（服务端域、轻量模型），产出候选 blob_id 的排序/取舍 + 证据锚点；服务端据此选图。
   内容 LLM 不直接发图——它只输出「建议」，发图由服务端裁决执行。
   ↓
可选增强 B（需拍板）：大脑在纯文本里输出意图令牌（如 [[PICK_IMAGE:场景描述]]），服务端解析后
   作为 C 的筛选条件或直接裁决依据；令牌规则作为角色卡/知识**数据注入**，程序只解析。
```

**为什么这样既满足诉求又不破红线**：
1. **LLM 确实在「判断如何调图」**：机制 C 让内容 LLM 读候选图语义与上下文做排序取舍，这就是用户要的「LLM 判断如何调用图片」；聚类（§4）也是 LLM 判断如何归类。
2. **大脑永远零工具**：C 和 B 都不改 `Provider.Complete` / brain.js / 桥接协议，`--tools ""` 保持；大脑要么完全无图片感知（A/C），要么只输出文本令牌（B）——都是纯文本输出。
3. **决策权在服务端**：内容 LLM 的「建议」必须经过服务端**四重校验**（存在于关联表 + bot 匹配 + `state='active'` + 在本轮召回上下文内）+ 限流/审计才发图；即便 LLM 幻觉或被注入，也发不出越权图。
4. **提示词不进程序**：C/B 的提示词与令牌规则作为配置/角色卡数据注入，不触发 `no_hardcoded_prompt_test.go`。

### 5.4 服务端裁决流程（A/B/C 通用）

1. 汇总候选 `blob_id`（A 排序 / C 重排 / B 令牌解析）；
2. **四重校验**：存在于关联表 + `bot_id` 匹配 + `state='active'` + 本轮召回上下文命中；
3. 限流（每轮 ≤ N 张）+ 审计（谁触发/哪个 blob/哪个 bot/哪种机制）；
4. 执行：文本（剔除令牌后）发 `kind:text`，选中的 `blob_id` 发连续 `kind:image`；
5. 懒回源失败 → 跳过该图、记日志，正文照发，**绝不让记忆空缺**。

### 5.5 前端零改动

沿用 v1.1：不新增消息 kind，组图 = 连续 N 条 `kind:image`，前端 `kind==='image' && blob_id` 现成渲染 `ImageMessage`，零改动。

---

## 6. 数据模型变更（基于 v1.1 三层关联）

### 6.1 `source` 新增 `scrape`（回应第 8 条）

- `bot_learning_items.source` 的 CHECK 从 `cli/admin/extract/chat` 扩展新增 `'scrape'`；一次迁移改 CHECK。
- 溯源：所有经通用内容管道入库的正文均标 `source='scrape'`，与人工/聊天导入区分统计。

### 6.2 永久图部署位置配置化（回应第 6 条）

- 新增配置 `scrape.deploy.node`：抓取任务绑定服务器、图片字节只落该节点；管理端/配置可选（§3.3）。
- 入库时 `image_blobs.permanent=true` + 远景 `expires_at` + cleaner 豁免（v1.1 §3 不变）；字节**只存指定服务器**，默认不做多节点各存一份。
- 联邦仍只传 `blob_id` 引用，接收端按 `blob_id` 懒回源；指定服务器长期在线是永久图可用前提（快照/备份建议保留）。

### 6.3 通用内容源字段（在 v1.1 三层表上增量）

| 表 | 新增字段 | 说明 |
|---|---|---|
| `bot_learning_posts` | `source_type text` | `weibo/news/article/video/...`，通用内容类型 |
| `bot_learning_posts` | `adapter_id text` | 哪个 SourceAdapter 产出 |
| `bot_learning_posts` | `external_id text` | 源站原始 id，去重锚点；`(bot_id, adapter_id, external_id)` 唯一 |
| `bot_learning_posts` | `publish_time timestamptz` | 通用发布时间（v1.1 已有 `published_at`，可复用/对齐） |
| `bot_learning_posts` | `title_cipher bytea` | 源站标题密文（AAD `learnsrc:`） |
| `bot_learning_events` | `cluster_confidence real` | LLM 聚类置信度 |
| `bot_learning_events` | `image_policy_cipher bytea` | 事件级配图策略提示（AAD `learncog:`），供机制 C |
| 新增 `bot_learning_cog`（认知结果表） | `cog_id, bot_id, event_id, cluster_result_cipher, image_rank_cipher, evidence_json, content_hash, fed_seq` | 存 LLM 认知产物 + 证据锚点 |
| `bot_learning_post_images` | `caption_source text` | 图注来源（LLM 生成 / 源站自带） |

> 三重去重新增`(bot_id, adapter_id, external_id)` 唯一键，配合 v1.1 的 `mid` UNIQUE、`(bot_id, body_sha256)` 唯一、图片 `sha256` 幂等。

### 6.4 新 AAD 命名空间（严禁复用，回应事实组 Z）

事实组 Z 明确：**新增字段必须独立命名空间，不复用** `learn:` / `image:` / `learnevt:` / `learnpost:` / `learnimg:`。

| 数据 | 新命名空间 | 字段 |
|---|---|---|
| LLM 认知结果（聚类理由/图注/配图策略/证据摘要） | `learncog:<bot>:<cog_id>:<field>` | `field ∈ {cluster, caption, image_policy, evidence}` |
| 通用内容源扩展元数据（标题/源站署名/原始载荷摘要） | `learnsrc:<bot>:<post_id>:<field>` | `field ∈ {title, author, raw_meta}` |

- 三节点 KEK 一致；新密文随联邦原样搬运、接收端同 KEK + 同 AAD 规则解。
- CI 守卫：新命名空间不得退化为任何旧命名空间（跨表密文置换攻击面）。

### 6.5 联邦与白名单（v0.61.0 教训）

- 扩展统一流 `WireLearnGraph` 的 `kind` 枚举，新增 `cog`（认知结果）与 `src`（通用源元数据）；仍是**一个 wire**，白名单条目增量最小。
- `WireLearnGraph`（含新 kind）**必须进联邦线协议白名单 + 三节点同时升级**，否则静默丢弃 → 「本节点能归类组图、对端不能」的不一致（T05 重点验证）。
- 图片字节仍**不跨节点**，只传引用 + `blob_id` 懒回源（不变量不变）。

---

## 7. 任务分解 + 风险 + 待明确

### 7.1 任务列表（≤5 个，有序，首个为基础设施）

| ID | 任务名 | 涉及文件/模块 | 依赖 | 优先级 |
|---|---|---|---|---|
| **T01** | 项目基础设施与两阶段采集骨架 | 采集配置（`schedule` 00:00/时区/`deploy.node`/targets/profile 路径）+ chrome-devtools MCP/CLI 封装 + source adapter 接口骨架 + payload schema + 落盘目录 + 状态文件/断点续跑 | 无 | P0 |
| **T02** | 人在环建库 + 通用内容源适配器 + 每日增量 | MCP 探规则 + `evaluate_script` 提取脚本固化 + 样本校准 + 微博/新闻/文章适配器 + 首次全量(无边界) + CLI+cron 每日增量 + 登录失效回退 | T01 | P0 |
| **T03** | LLM 认知管道（离线为主） | 内容 LLM 批量调用（聚类/描述/标签/图注/配图策略）+ 证据锚点校验 + 幂等缓存 + 认知结果结构化 schema + 新 AAD `learncog:`/`learnsrc:` + 提示词数据注入（守守卫） | T01 | P0 |
| **T04** | 服务端数据层 + 在线配图决策 | `source='scrape'` CHECK 迁移 + 通用源字段 + 部署位置配置 + 三层关联去 M 上限 + `WireLearnGraph`(kind+=cog/src) + 白名单 + 召回聚合 + 机制 A+C(+可选B) 配图决策 + 四重校验/限流/审计 | T01, T03 | P0 |
| **T05** | 联调 / 灰度 / 回滚 / 运维 | dev 端到端（全量→增量→认知→组图→联邦）+ prod 三节点白名单/KEK 校验 + 登录失效演练 + 联邦一致性验证 + 容量/回源记账监控 + 回滚预案 | T02, T04 | P1 |

```mermaid
graph LR
    T01 --> T02
    T01 --> T03
    T01 --> T04
    T03 --> T04
    T02 --> T05
    T04 --> T05
```

> 前端仍为零改动，仅回归确认（不写业务代码），并入 T05。

### 7.2 风险清单（在 v1.1 基础上新增/改写）

| # | 风险 | 触发点 | 缓解 |
|---|---|---|---|
| R-X1 | **MCP 登录态失效**（新增） | cookie 过期/验证码/扫码/风控 | 监测连续失败告警；回退阶段一人工重登更新 profile/storageState；专用 profile 便于隔离 |
| R-X2 | **cron 无人值守脆弱性**（新增） | CLI 路径依赖登录有效期内；agent 路径占会话 | 主推 CLI+cron；Playwright+storageState 作稳定性升级；automation 兜底；登录失效自动告警+人工回退 |
| R-X3 | **LLM 聚类错判**（新增，原 R14 升级） | 跨源/跨事件误归一组 → 组错图 | 证据锚点强制校验 + 粗筛缩面 + 运营抽检 + `revoked` 可拆事件；置信度阈值 |
| R-X4 | **多内容源适配工作量**（新增） | 每个站点规则不同、反爬不同 | SourceAdapter 抽象 + `evaluate_script` 提取脚本 + 样本 golden；先微博/新闻两个源灰度 |
| R-X5 | **永久图指定服务器单点**（新增，原 R16 演变） | 指定服务器永久故障 → 字节不可再生 | 该节点磁盘冗余+快照备份；如需多节点冗余须单独拍板（变更不变量） |
| R-X6 | **在线配图 LLM 延迟/成本/幻觉**（新增） | 机制 C 在线推理慢或输出错误 blob | 轻量模型 + 缓存 + 超时降级到基线 A + 证据校验 + 四重校验拦幻觉 |
| R-X7 | **首次全量无边界冲击**（原 R13 保留） | 全量瞬时入库/带宽/磁盘压力 | 分批 checkpoint + 断点续跑 + 限速 + 幂等 + 分批入库（§3.2） |
| R2/3/5/6/11/12 | v1.1 既有不变量风险 | KEK/AAD/白名单/回源/越权/预算 | 全部沿用 v1.1 缓解措施，叠加新 AAD `learncog:`/`learnsrc:` 与白名单新 kind |

> v1.1 的 R8（版权）仍为「用户明确不考虑」；R9（≤4000 字）、R10（反爬）、R18（回源记账）沿用。

### 7.3 待用户拍板项

| # | 问题 | 影响 | 建议默认值 |
|---|---|---|---|
| 1 | **抓哪些账号 / 新闻源**（先给具体 UID 与新闻站点列表）？ | 决定适配器清单与全量规模 | 先 1 个微博 UID + 1 个新闻源灰度 |
| 2 | **阶段二主路径选哪条**：CLI+cron / Playwright+storageState / automation？ | 决定无人值守形态与维护成本 | CLI+cron 为主，Playwright 备选 |
| 3 | **内容 LLM 用哪个模型**（聚类/描述 vs 在线配图分别选）？ | 成本/延迟/质量 | 离线中高档、在线轻量档 |
| 4 | **0:00 配置方式偏好**：配置文件 / 管理端 UI / automation RRULE？ | 调度实现 | 配置文件带时区 cron，管理端可改 |
| 5 | **在线配图是否启用机制 C / B**？每轮发图上限 `N` 取多少（第 4 条去掉 M 后）？ | 在线延迟/成本与刷屏体验 | 先 A 兜底 + C 灰度；N 配置化，默认放宽 |
| 6 | **永久图指定服务器是哪台**？是否需要多节点冗余（触及不变量）？ | 单点风险与存储成本 | 指定 n0 + 快照备份；不做多节点冗余 |
| 7 | **LLM 聚类的事件拆分粒度**（多细算「一件事」）？证据锚点阈值？ | 归类准确性 | 先粗粒度事件 + 置信度阈值 0.85 |

---

> **交付说明**：本文为 v2.0 通用内容智能工作流设计，供主理人汇总。实施按 T01→T04 推进、T05 收尾，前端零改动。任何改动必须守住 §0 不变量清单，尤其新增 AAD 命名空间、联邦白名单、大脑零工具三条红线。
