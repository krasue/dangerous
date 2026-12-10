# dangerous-content 使用说明（写给「从没见过这个 skill 的 AI agent」）

> 读完本文，你应该能独立判断「要不要加载它」「怎么装」「怎么跑五条工作流」「四个契约怎么填」
> 「去广告怎么判」「铁律有哪些」「出故障怎么办」「双平台有何差异」。不需要再问人。

---

## 1. 这个 skill 是什么 / 不是什么

**一句话定位**：`dangerous-content` 是一个**离线内容入库 skill**——用浏览器仿人采集微博 / 新闻等通用内容，
经「三重去重 → 去广告三层过滤 → LLM 结构化 + 图注 → 图文绑定成场景记忆单元」后，
写入用户自建「危险」服务器的 PG17 知识库，让机器人能 BM25 召回并自动配图。

**明确边界（不要越界）**：

| 它做 | 它不做 |
|---|---|
| 抓取 + 去广告 + 图文绑定 + 入库（离线管道） | **不在线发图**（那是服务端召回机制，不是 skill） |
| 用 browser MCP 仿人抓取（人在环登录） | **不管机器人大脑 / 提示词**（大脑零工具 `--tools ""`，服务端零内置提示词） |
| L1/L2 脚本快筛 + L3 由你（agent）判定 | **不自动抓网页**（脚本是辅助工具，真抓取靠你 + browser MCP） |
| 生成可被 BM25 召回的好文字 + 图注 | **不做 IM 社交**（发消息 / 朋友圈 / 公众号 / 加好友 → `dangerous-im`） |

> **关键分工**：脚本 `content.mjs` 只做机械活（自检 / 去重 / L1+L2 / 落清单 / 统计 / 入库封装）。
> **真实抓取靠你用 browser MCP（人在环）；去广告 L3 语义判定、结构化、图注、事件聚类都靠你自己这个 LLM。**
> 不要以为跑一下 `filter` 就去广告完成了——它只标注 `needs_l3=true`，L3 必须你亲自判。

---

## 2. 什么时候加载它（触发词 + 与 dangerous-im 的分工）

**加载本 skill 的触发词**（出现即加载）：
抓微博、抓新闻、抓文章、采集微博、采集新闻、建图文库、建图文知识库、喂机器人、给机器人喂数据、
机器人图文库、每日增量、增量抓取、去广告入库、去广告、图文入库、图文绑定、场景记忆单元、
刷进知识库、入库到危险、给危险机器人喂图文、抓去广告、采集入库。

**与 `dangerous-im` 分工**（一句话记住）：
- **抓数据 → 用本 skill**（dangerous-content）：把外部内容弄进知识库。
- **发消息 / 发朋友圈 / 写公众号 / 加好友进群 → 用 `dangerous-im`**：在 IM 里社交。
- 两者都指向同一台自建「危险」服务器，但能力域完全不同，不要混用。

**不要加载本 skill 的情况**：
- 用户只是想在 IM 里问机器人问题、机器人自动发图 → 那是服务端召回，无需 skill。
- 用户要发到**微信公众平台** → 用 `yanxu-publisher` / `baoyu-post-to-wechat` 等。
- 裸词「公众号 / 文章」且无「危险 / 站内 / 我这台服务器」上下文 → 不是本 skill。

---

## 3. 首次使用流程（step by step）

按顺序做，每步有明确成功标志。

### Step 1：确认前置
- Node **22+**：`node --version`（需要全局 `fetch`）。
- 人能在环登录目标站点（验证码 / 扫码 / Sina Visitor 必须真人）。
- 用户在自建「危险」服务器上有 token（`~/.config/dangerous-ai/token` 或环境变量 `DANGEROUS_AI_TOKEN`）。

### Step 2：安装
```bash
# WorkBuddy（默认 ~/.workbuddy/skills/）
bash <skill根目录>/install.sh
# CodeBuddy/Gentoo（默认 ~/.codebuddy/skills/）
bash <skill根目录>/install-gentoo.sh
```
成功标志：输出 `✓ dangerous-content Skill 已安装到 ...`。安装是纯 `cp -R`，幂等，无后台进程。

### Step 3：生成并编辑配置
```bash
C="$HOME/.workbuddy/skills/dangerous-content/scripts/content.mjs"   # CodeBuddy 换成 .codebuddy
node "$C" init
# 编辑 ~/.config/dangerous-content/config.json（或 DANGEROUS_CONTENT_CONFIG 指定路径）
```
必改项：`base_url`（你的服务器域名）、`bot_id`（接收知识的目标机器人）、`scrape.targets`（抓取目标账号/新闻源）、
`scrape.official_uids` / `whitelist_uids`（白名单）、`token_file`（token 路径）。全部是示例占位值，不要照抄。

### Step 4：自检
```bash
node "$C" doctor --ping
```
成功标志：每项前面是 ✓（config / node / base_url / token / data_dir / 可达）。有 ✗ 先修。
**token 只判断存在性，绝不会打印出来**。

### Step 5：连接 browser MCP + 用户登录
- 用 browser MCP `tabs_new` / `tab_goto` 打开 `scrape.targets[].home_url`。
- 请真人登录、过验证码。**不要写 Cookie、不要绕过登录**。
- 成功标志：`dom_cua_get_visible_dom` 能读到登录后的内容（不是登录页）。

### Step 6：跑工作流 A（首次全量）
按 §5 的工作流 A 逐步执行。成功标志：`data_dir/manifest.jsonl` 有记录、
服务端能查到 `source=scrape` 的 item + 关联图。

### Step 7：验证入库
```bash
node "$C" stats                      # 本地：units / images / pending
# 服务端侧：管理端检索一个你熟悉的实体（如某剧名），确认能召回 + 带出图
```
成功标志：本地统计条数 > 0；服务端检索命中预期 item，召回带出图。
若服务端 §6 改造未做，`content.mjs` 的入库命令（含文字/图片）会提示「需 §6 改造」；可先用 `--dry-run` 校验，或由 agent 直接调用现成 E1/E2 服务端 API，关联/证据待接口上线补（见 §9、`references/ingest-api.md` §0）。

> **并发保护**：同账号同时刻只跑一次。全量/增量脚本外层用 `flock`：
> `flock -n ~/.config/dangerous-content/ingest.lock -c 'node content.mjs ...'`。

---

## 4. 每日增量怎么跑（automation + prompt 范式）

### automation 调度层
每日 00:00（上海时间）用 automation 唤醒本 skill；automation 负责「何时跑」，skill 负责「跑什么」。

### 可直接用的 prompt 示例
```
加载 dangerous-content skill，执行每日增量（工作流 B）：
1. 读 data_dir/state.json 的 cursor_published_at / last_external_id；
2. 用 browser MCP（复用已登录会话）按 external_id/发布时间抓新增内容，遇到游标之前即停；
3. append 到 raw.jsonl → content.mjs dedup → filter → 你对 needs_l3=true 的条目做 L3 判定
   （ad.verdict.v1，证据锚点必带，fail-closed）；
4. keep 的做结构化 + 图注（cog.result.v1）→ 组装 scene.memory.unit.v1 → 分步入库（工作流 E）；
5. 写回 state.json 的 last_incremental_at；
6. 若连续失败 / 登录失效 / 服务端 400 激增 → 明确告警，不要静默跳过。
配置在 <你的 config.json 路径>；token 从 ~/.config/dangerous-ai/token 读，不要打印。
```

### RRULE 时区坑（必看）
`config.schedule.timezone` 与 automation 的实际解释方式必须一致：
- 若调度器按 **上海本地** 解释：每日 00:00 → `FREQ=DAILY;BYHOUR=0;BYMINUTE=0`。
- 若调度器按 **UTC** 解释：上海 00:00 = UTC 前一日 16:00 → `FREQ=DAILY;BYHOUR=16;BYMINUTE=0`。

**实测确认后写死配置**：先手动触发一次看抓到的时段对不对，再启用 automation。填错会抓错时段。
CodeBuddy/Gentoo 侧用 cron 时同样注意 TZ（cron 默认可能按系统时区，用 `TZ=Asia/Shanghai` 显式指定）。

---

## 5. 五条工作流逐条怎么执行（A/B/C/D/E）

每条给「agent 该说什么 / 调什么工具 / 读哪个 reference / 产出什么 / 如何判断成功」。

### 工作流 A：首次全量建库（FT，人在环）
- **该说**：「我要对配置的首批目标做首次全量建库，先连接 browser MCP 并请用户登录。」
- **调什么**：browser MCP `tabs_new`/`tab_goto` → `dom_cua_get_visible_dom`/`get_network_request`/`evaluate_script`。
- **读哪个**：`SKILL.md` §4、`references/data-contracts.md` 契约一（SourcePayload）。
- **产出**：`data_dir/extract-rules.json`（提取规则）、`raw.jsonl`（逐条 SourcePayload）、`state.json`（游标）。
- **步骤要点**：探规则 → 固化提取 → 5–10 条样本校准 → 全量翻页（不设下界/上限）→ 逐页 append+fsync、推进游标。
- **成功判断**：`raw.jsonl` 有足量条目、样本字段准确、游标正常推进；失败页记录在 `failed.jsonl`。

### 工作流 B：每日 00:00 增量（INC，automation 触发）
- **该说**：「执行每日增量，读游标后按 external_id 增量抓取。」
- **调什么**：automation 唤醒 → 同 A 的 browser MCP 工具 → `content.mjs dedup/filter`。
- **读哪个**：`SKILL.md` §5、`USAGE.md` §4（时区）、`SKILL.md` §3（铁律）。
- **产出**：追加到 `raw.jsonl`，走 A6–A10 同样管道，写回 `last_incremental_at`。
- **成功判断**：只抓到游标之后的新内容、事件级去重（不新建重复事件）、游标推进、无重复入库。

### 工作流 C：去广告三层过滤（核心）
- **该说**：「对去重后的 payload 做去广告：先跑脚本 L1+L2，再对 needs_l3=true 的条目亲自做 L3 判定。」
- **调什么**：`content.mjs filter --in deduped.jsonl --out verdicts.jsonl` → 你（LLM）做 L3。
- **读哪个**：`references/ad-filter-rules.md`（全文）、`references/data-contracts.md` 契约二（ad.verdict.v1）。
- **产出**：`verdicts.jsonl`（每条带 `_filter` + 你的 AdVerdict）、`ad_filter_decisions.jsonl`（证据）。
- **步骤要点**：L1 纯转发整条弃、带评论转发只留本人原创；L2 硬词命中弃/弱词标疑；
  L3 输出 ad.verdict.v1 并过 4 条锚点校验；无锚点重判 1 次仍失败 → fail-closed 丢弃。
- **成功判断**：每条判定都有 `evidence_quote`（原文子串）+ `external_id`；广告/转发广告 `decision!=keep`；
  白名单（品牌站台/公益转发）不误杀；边界案例按表判定。
- **⚠️ 别误会**：脚本只做 L1+L2，**L3 必须你亲自做**，不要跳过。

### 工作流 D：LLM 结构化 + 图注
- **该说**：「对 keep 的条目做结构化场景描述、逐图图注、多角度埋词、事件聚类。」
- **调什么**：你（LLM）自身；图片下载用 `evaluate_script`/`fetch` 落到 `data_dir/images/`。
- **读哪个**：`SKILL.md` §7、`references/data-contracts.md` 契约三/四。
- **产出**：`units.jsonl`（scene.memory.unit.v1，含 event/ad_filter/item/post/images）。
- **步骤要点**：`structured_fields` + `body`（≤4000 字、去噪保实体、埋词）；每图 `caption`（不进 BM25）；
  `evidence_quote` 锚点；事件按 `dedup_key` 聚类；图片算 `sha256`（原图）与 `stored_sha256`（落盘，缩放后重算）。
- **成功判断**：`body_chars` 1..4000 且等于 body 长度；`evidence_quote` 是原文子串；
  一条 item 绑定其配图（同一 item_id）；一件事多条内容并入同一 event（不限数量）。

### 工作流 E：分步入库
- **该说**：「按顺序分步入库：文字 → 图片 → 关联 → 证据 → 联邦（服务端）。」
- **调什么**：`content.mjs ingest-text` / `upload-image`（封装服务端 API）；关联/证据接口（§6 改造后）。
- **读哪个**：`references/ingest-api.md`（全文，标清现成/待改造）。
- **产出**：服务端 `item_id` + `blob_id` + 关联行 + 判定证据行。
- **步骤要点**：E1 文字 `source=scrape` 带 `external_id`（撞 23505 返回既有 id）；
  E2 图片 `permanent=true` 两摘要分列；E3 关联事务写入；E4 证据回填 item_id；E5 联邦由服务端做。
  **先 keep 才入库**；单图失败留 pending，不阻塞文字。
- **成功判断**：服务端检索能召回 + 带出图；`ad_filter_decisions` 有 keep 记录且回填 item_id；
  无 keep 证据的 scrape 请求被服务端 400 拒绝（需 §6 改造）。

---

## 6. 四个数据契约怎么填（每个一个填满示例 + 字段含义 + 证据锚点）

**全文（含字段表与更多示例）见 `references/data-contracts.md`。** 这里给速查。

### 契约一 `source.payload.v1`（抓取产物）
```json
{
  "schema": "source.payload.v1",
  "id": "weibo:1234567890:5123456789012345",
  "url": "https://weibo.com/1234567890/5123456789012345",
  "title": "X剧开机仪式",
  "content": "今天《X剧》正式开机，和主创在现场。导演A携主演B、C出席。",
  "author": "某官方账号", "author_uid": "1234567890", "is_official": true,
  "publish_time": "2026-11-20T02:58:11+08:00",
  "source": "scrape", "source_type": "weibo", "adapter_id": "weibo",
  "external_id": "5123456789012345", "content_hash": "9f2c1a...",
  "is_retweet": false, "retweeted_status": null,
  "images": [{"seq":1,"origin_url":"https://.../x1.jpg","sha256":"9f2c…","stored_sha256":"9461…","mime":"image/jpeg","byte_size":182341,"local_path":"images/9f/9f2c….bin"}],
  "cluster_hint": {"hashtags":["#X剧开机#"],"event_hint":"X剧开机仪式"}
}
```
**字段含义**：`content` 是原文（判定/结构化输入）；`is_retweet`/`retweeted_status` 驱动 L1 转发裁剪；
`images[].sha256`（原图幂等）与 `stored_sha256`（落盘回源）**不可混用**（H8）。
**证据锚点**：`external_id` 全程一致；`content` 原样保留供 L3 quote 引用。

### 契约二 `ad.verdict.v1`（广告判定）
```json
{
  "schema": "ad.verdict.v1",
  "external_id": "weibo:1234567890:5123456789012345",
  "is_ad": false, "is_repost_ad": false, "category": "none",
  "reason": "本人官方账号开机随拍，无导流交易",
  "evidence_quote": "今天《X剧》正式开机，和主创在现场",
  "confidence": 0.94,
  "signals": {"has_contact":false,"has_shopping_intent":false,"is_official_source":true,"brand_mention_context":"work_content"}
}
```
**字段含义**：`is_ad`/`is_repost_ad` 决定 keep/drop；`category` 枚举 `none|hard_ad|soft_ad|traffic|repost_ad|spam_link|other`
（与词库分类解耦）；`signals` 辅助白名单/边界判定。
**证据锚点**：`evidence_quote` 必须是 `content` 的**原文连续子串**；判广告时 quote 须体现广告特征；
`external_id` 在输入批次内。不过 4 条校验 → 重判 → 仍失败丢弃。

### 契约三 `cog.result.v1`（结构化 + 图注）
```json
{
  "schema": "cog.result.v1",
  "external_id": "weibo:1234567890:5123456789012345",
  "structured_fields": {"剧名":"X剧","场景":"开机仪式现场","人物":["导演A","主演B"],"时间":"2026-11-20","题材":"古装仙侠","标签":["开机","定妆"]},
  "body": "【X剧开机仪式】2026-11-20，古装仙侠剧《X剧》正式开机，导演A携主演B、C出席并合影。",
  "body_chars": 48,
  "captions": [{"seq":1,"caption":"开机现场主创合影（导演A与主演B、C）"}],
  "evidence_quote": "今天《X剧》正式开机，和主创在现场",
  "event_hint": "X剧开机仪式", "dedup_key": "weibo|X剧开机仪式",
  "tags": ["影视","开机仪式","X剧"]
}
```
**字段含义**：`body` 是 BM25 唯一召回载体（去噪保实体、多角度埋词）；`body_chars` 1..4000；
`captions[]` 每图一注、不进 BM25；`structured_fields` 可扩张。
**证据锚点**：`evidence_quote` 原文子串；`body_chars` 必须等于 body 长度。

### 契约四 `scene.memory.unit.v1`（场景记忆单元）
```json
{
  "schema": "scene.memory.unit.v1",
  "event": {"event_id":7301000000000042,"dedup_key":"weibo|X剧开机仪式","title":"X剧开机仪式","summary":"2026-11-20 X剧开机，主创合影","tags":["影视","X剧"],"cluster_confidence":0.93},
  "ad_filter": {"external_id":"weibo:1234567890:5123456789012345","decision":"keep","layer":"L3","is_ad":false,"is_repost_ad":false,"category":"none","reason":"开机随拍无导流","evidence_quote":"今天《X剧》正式开机","model":"your-model","version":"ad-verdict-prompt-v1.2","confidence":0.94},
  "item": {"id":7301000000000099,"source":"scrape","kind":"episode","scope":"bot","body":"【X剧开机仪式】...","body_chars":118,"body_sha256":"9f2c...","structured_fields":{"剧名":"X剧","人物":["导演A"]}},
  "post": {"event_id":7301000000000042,"item_id":7301000000000099,"external_id":"weibo:1234567890:5123456789012345","source_type":"weibo","adapter_id":"weibo","published_at":"2026-11-20T02:58:11+08:00"},
  "images": [{"link_id":7301000000000201,"item_id":7301000000000099,"blob_id":"blob_01a1...","ordinal":1,"caption":"开机现场主创合影","stored_sha256":"9461...","state":"active"}]
}
```
**字段含义**：`event` 一件事（可含多条 post）、`item` 文字侧、`images[]` 画面侧共享 `item_id`；
`ad_filter.decision=keep` 是单元存在前提；`state=pending` 表示图未下来待补抓。
**证据锚点**：`ad_filter.external_id` = `post.external_id` = 源 `external_id`；`evidence_quote` 原文子串。

---

## 7. 去广告怎么判（三层摘要 + 边界案例 + fail-closed + 误杀防护）

**完整规则见 `references/ad-filter-rules.md`。** 速查：

- **L1（脚本）**：纯转发整条弃（含配图）；带评论转发只留本人原创、丢被转发正文与图；转发链≥2 弃；
  低可信标疑；同名污染弃；时间异常标疑（缺失且无图则弃）；空内容弃；超长截断继续；纯导流短链弃。
- **L2（脚本）**：归一化（NFKC+去零宽+去标点+小写）后子串匹配；高置信硬词弃、弱词标疑、链接密度弃、联系方式模式标疑；**任一命中必留证据**。
- **L3（你，LLM）**：输出 `ad.verdict.v1`，过 4 条锚点校验；无锚点重判 1 次仍失败 → fail-closed 丢弃；
  `model+version+temperature` 固定并落表保证可复现。

**边界案例（照此判，不凭感觉）**：
- 明星为品牌站台 / 代言活动配现场图 → **不是广告**（官方账号 + 工作语境 `work_content`，无导流）。
- 用户转发公益 / 救灾 / 政务公告 → **不是广告**（白名单源 + 保留本人评论）。
- 用户转发「加微信领福利」 → **是广告**（L1-1 纯转发弃 或 L1-2 后 L2 命中）。
- 纯导流短链「戳链接速看」 → **是广告**（L1-9 / L2-3）。
- 剧照配文含剧情 / 人物 / 时间（无导流） → **不是广告**，正常入库。
- 「详情私聊 / 商机合作」在影视幕后招募语境 → **疑似**（L2-2 → L3，证据锚点定夺）。

**fail-closed**：判不定 / 超时 / 解析失败 / 无证据 / 低置信 → `drop` 或 `suspect`（默认不入库）。
**宁可少入库，绝不放一条广告进知识库**。
**误杀防护**：官方账号 + `brand_mention_context=work_content` 不判广告；白名单公益转发不判 `is_repost_ad`；
`is_ad=true 但 confidence<0.75` → 人工抽检、默认不入库。

---

## 8. 铁律清单（加粗警示，不可违背）

1. **不绕过登录、不写 Cookie**：失败如实记录转人工。违反 → 账号被封 + 数据不可信。
2. **去广告 fail-closed**：任一判广告/无证据/低置信/超时 → 丢弃，绝不入库。违反 → 广告进知识库。
3. **广告与转发广告绝对不进库**：纯转发整条弃；带评论转发只留本人原创。违反 → 转发广告进库。
4. **证据锚点强制**：每条判定/结构化带 `evidence_quote`（原文子串）+ `external_id`，无锚点重判→丢弃。违反 → 幻觉无法审计。
5. **图文绑成一个场景记忆单元**：同一 `item_id` + 关联表，禁止文字/图片分堆。违反 → 召回带不出图，功能失效。
6. **一件事多条内容用 event 聚合，不限数量**：违反 → 同事件分散、图带不全。
7. **图片只存配置指定服务器、内容寻址、永久保留**：违反 → 字节外泄 / 图被 cleaner 清掉。
8. **两个摘要不能混用（H8）**：`sha256`=原图幂等，`stored_sha256`=落盘回源，缩放后重算。违反 → 跨节点回源摘要不符（线上 1307 次告警）。
9. **服务端入口二次兜底**：`source=scrape` 必带 `external_id` + keep 证据，缺失服务端 400 拒绝。违反 → 绕过 skill 也能写广告入库。

---

## 9. 常见故障与回退

| 场景 | 现象 | 回退动作 |
|---|---|---|
| 登录失效 | 登录页 / 验证码 / 403 | 停，真人重连；不写 Cookie、不硬撞；游标不推进 |
| 验证码 / 扫码 | 页面要求验证 | 请真人完成，skill 不自动识别、不绕过 |
| 反爬 / 封号 | 风控页 / 连续失败 | 限速 3–8s + 退避 1/4/16s；连续 N 次告警；暂停该账号 |
| 连续失败 | 单页重试 3 次仍失败 | 记录到 `failed.jsonl`，跳过继续，下一轮重试 |
| 断点续跑 | 中途中断 | 从 `state.json` 游标继续；三重去重 + 唯一键保证不重不漏 |
| pending 图补抓 | 关联行 `state='pending'` | 单独下载图片、算两摘要、更新为 active；不阻塞文字 |
| 低置信抽检 | `suspect` / `confidence<0.75` | 进人工队列默认不入库；通过后回填 keep 再入库 |
| 服务端接口未就绪 | CLI 报「需 §6 改造」 | 脚本在 `retrofit=false` 时拒绝所有非 dry-run 入库命令（含现成 E1/E2）；先 `--dry-run` 校验，或由 agent 直接调现成 E1/E2 API（`ingest-api.md` §0）；或整体暂停；**绝不绕过判定直接入库** |
| 广告漏判（已入库） | 抽检发现广告进库 | `item.state=archived` + 关联 `revoked` + 回填判定，撤出召回 |
| L3 判幻觉 | 无 quote / quote 非原文 | 重判 1 次；仍失败 fail-closed 丢弃 + 写证据 |

**告警原则**：连续失败 / 登录失效 / 服务端 400 激增 / 低置信堆积 → 必须显式告知用户，不要静默跳过。

---

## 10. 双平台差异（WorkBuddy / CodeBuddy）

| 维度 | WorkBuddy | CodeBuddy / Gentoo |
|---|---|---|
| Skill 安装路径 | `~/.workbuddy/skills/dangerous-content/` | `~/.codebuddy/skills/dangerous-content/` |
| 安装脚本 | `install.sh` | `install-gentoo.sh` |
| 调度层 | WorkBuddy `automation`（RRULE，注意时区坑 §4） | OpenRC + cron（cron 用 `TZ=Asia/Shanghai` 显式指定） |
| SKILL.md | **同一份，共用**，正文无平台专有 API | **同一份，共用** |
| 守护进程 | 无 | 无（不装 OpenRC service、不碰 cron，调度是平台层的事） |

**路径常量用环境变量覆盖（可移植关键）**：
- `DANGEROUS_CONTENT_CONFIG`：config.json 路径（默认 `data_dir/config.json`）。
- `DANGEROUS_CONTENT_DATA_DIR`：数据目录（默认 `~/.config/dangerous-content`）。
- `DANGEROUS_AI_TOKEN`：token 值（优先于文件）；`DANGEROUS_AI_TOKEN_FILE`：token 文件路径。
- config 内：`base_url` / `bot_id` / `token_file` / `data_dir` / `scrape.targets` 全是可配项，**不写死任何私有值**。

> 平台差异只在 `install*.sh` 与本文 §10；`SKILL.md` / `references/` 一份两用，不含任何平台专有调用。
