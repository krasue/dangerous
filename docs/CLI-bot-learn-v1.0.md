# 危险 CLI · 给机器人喂数据（`bot-*`）v1.0

> 范围：`skills/dangerous-im/scripts/dangerous.mjs` 新增的 8 条命令（7 条学习命令 + `bot-list`）
> 配套 Skill：`skills/dangerous-bot-teach/SKILL.md`｜验收脚本：`skills/dangerous-im/scripts/e2e-bot-learn.mjs`
> 后端：`/api/v1/admin/bots/{id}/learning*`（另一端实现中，本文的字段名即契约）

---

## 0. 一句话结论

| 问题 | 答案 |
|---|---|
| 谁能用 | **管理员账号**（普通账号必撞 403 `forbidden`），复用既有登录态与 `api()`，不新增任何凭据机制 |
| `<bot>` 写什么 | 用户名 / 昵称 / 数字 id **三者都可以**，CLI 内部用 `GET /admin/bots` 解析成数字 id |
| 两类记忆 | `--scope bot` = 所有人共享的知识；`--scope user` = 某个用户专属的记忆（**必须** `--user`） |
| 喂完怎么算成功 | **不是**「接口返回 200」，而是「`bot-search` 能召回刚喂的那条 id」（§5） |
| 删除 | 软删，`--yes` 才真删；不加只打印「将删什么」，**不发 DELETE** |

---

## 1. 命令一览

约定沿用既有 CLI：输出全部是 JSON；成功 `{ok:true,...}`，失败 `{ok:false,error:{message,code,status,retryable}}` + 退出码 1。
`<命令> --help` 打印中文用法并退出 0，**不联网、不需要 token**。

| 命令 | 参数 / flag（★必填） | 内部 HTTP | 成功输出 | 主要失败码 |
|---|---|---|---|---|
| **`bot-list`** | —（无参数） | `GET /admin/bots` | `{ok,total,bots:[{id,username,nickname,is_bot,enabled}],hint}` | `unauthorized` `forbidden` |
| **`bot-teach <bot>`** | ★`--scope bot\|user`<br>★`--kind knowledge\|fact\|episode`<br>`--user <用户名>`（**scope=user 必填**）<br>正文二选一：`--body "<文本>"` / `--file <路径>`<br>`--title <标题>`（缺省取正文首行，≤60 字） | `POST /admin/bots/{id}/learning`<br>body `{scope,owner_username,kind,title,body,source:"cli"}` | `{ok,bot,id,deduped,scope,owner_username,kind,title,chars,source,source_path,message,next_step}` | `owner_required` `duplicate`(→`deduped:true`) `too_long` `unauthorized` `forbidden` |
| **`bot-feed <bot>`** | ★`--scope`／★`--kind`／`--user`（同上）<br>★`--file <路径>` **可重复**（按出现顺序拼接）<br>`--dry-run` | ① 本地读文件并拼成带 `## <文件名>` 的整段<br>② `POST /admin/bots/{id}/learning/import`<br>body `{scope,owner_username,kind,text,dry_run,source:"cli"}` | `{ok,mode:'dry-run'\|'import',bot,scope,owner_username,kind,files:[{path,title,chars}],source:'cli',text_chars,chunks,added,duplicates,too_long,preview,message,next_step}` | `missing_file` `empty_content` `invalid_file` `owner_required` `unauthorized` |
| **`bot-knowledge <bot>`** | `--scope bot\|user`（可选）<br>`--user <用户名>`（只给它就等于 `--scope user`）<br>`--limit 50`（1–200）<br>`--offset 0` | `GET /admin/bots/{id}/learning?scope&owner_username&limit&offset` | `{ok,bot,filters:{scope,owner_username,limit,offset},total,count,items:[{id,scope,owner,kind,title,chars,source,created_at,last_used_at}],hint}`（**不含 body**） | `invalid_scope` `bad_request`（`--scope bot` 配 `--user`） |
| **`bot-show <bot> <itemId>`** | `<itemId>` = `bot-knowledge` / `bot-search` 返回的 id | `GET /admin/bots/{id}/learning/{item_id}` | `{ok,bot,item:{...,body},chars}` | `not_found`(404) |
| **`bot-forget <bot> <itemId>`** | `--yes`（**不给就只预告，不发 DELETE**） | ① `GET …/learning/{item_id}`（**两个分支都先读**）<br>② 仅 `--yes` 时 `DELETE …/learning/{item_id}` | 不加 `--yes`：`{ok,dry_run:true,bot,item_id,would_delete:{id,scope,owner,kind,title,chars,created_at,last_used_at,excerpt},message,next_step,hint}`<br>加 `--yes`：`{ok,deleted:true,mode:'soft-delete',bot,item_id,deleted_item,next_step}` | `not_found`(404) `unauthorized` `forbidden` |
| **`bot-search <bot>`** | ★`--query "<问句>"`<br>`--user <用户名>`<br>`--limit 10`（1–50） | `POST /admin/bots/{id}/learning/search`<br>body `{query,owner_username,limit}` | `{ok,bot,query,owner_username,limit,count,hit_ids:[…],hits:[{id,kind,score,body}],verdict_hint}` | `missing_query` `unauthorized` |
| **`bot-stats <bot>`** | — | `GET /admin/bots/{id}/learning/stats` | `{ok,bot,stats:{bot_items,user_items,users,last_24h},hint}` | `unauthorized` `forbidden` |

### 1.1 可直接复制的示例

```bash
D=skills/dangerous-im/scripts/dangerous.mjs

# 0) 先看有哪些机器人、自己是不是管理员
node "$D" whoami
node "$D" bot-list

# 1) 单条：公共知识
node "$D" bot-teach sora --scope bot --kind knowledge \
  --body "会员日每月 8 号，全场 9 折，不与优惠券叠加。" --title "会员日规则"

# 2) 单条：某人专属记忆（第二人称短句）
node "$D" bot-teach sora --scope user --user chenmo --kind fact \
  --body "她叫陈默，在芯片厂做工艺工程师，不喜欢别人叫她全名。"

# 3) 批量：先预算再真喂
node "$D" bot-feed sora --scope bot --kind knowledge --file faq.md --file refund.md --dry-run
node "$D" bot-feed sora --scope bot --kind knowledge --file faq.md --file refund.md

# 4) 查（拿 id）→ 看正文 → 预告删除 → 真删 → 重写
node "$D" bot-knowledge sora --user chenmo --limit 50
node "$D" bot-show sora 7
node "$D" bot-forget sora 7
node "$D" bot-forget sora 7 --yes
node "$D" bot-teach sora --scope user --user chenmo --kind fact --body "她在封测厂做工艺工程师。"

# 5) 验证（必做）
node "$D" bot-search sora --query "陈默是做什么的？" --user chenmo

# 6) 家底
node "$D" bot-stats sora
```

---

## 2. 与后端接口的对应关系

| CLI | 方法 + 路径 | 请求体 / 查询参数 | 响应（后端真实形状） |
|---|---|---|---|
| `bot-list` | `GET /api/v1/admin/bots` | —（不传 `page/limit/q`，用默认第一页） | `{bots:[…], total}`（CLI 同时兼容裸数组与 `{items:[]}`） |
| `bot-teach` | `POST /api/v1/admin/bots/{id}/learning` | `{scope:"bot"\|"user", owner_username:"", kind:"knowledge"\|"fact"\|"episode", title:"", body:"", source:"cli"}` | `{id:1, deduped:false}` |
| `bot-feed` | `POST /api/v1/admin/bots/{id}/learning/import` | `{scope, owner_username, kind, text, dry_run:bool, source:"cli"}` | `{chunks, added, duplicates, too_long,**int**（被硬切的块数，不是布尔）, preview:[{title,chars,sha8}]}` |
| `bot-knowledge` | `GET /api/v1/admin/bots/{id}/learning` | `?scope=&owner_username=&limit=&offset=` | `{items:[{id,scope,owner,kind,title,chars,source,created_at,last_used_at}], total}` |
| `bot-show` | `GET /api/v1/admin/bots/{id}/learning/{item_id}` | — | 含 `body` 的单条（CLI 同时兼容 `{item:{…}}` 包裹） |
| `bot-forget` | `DELETE /api/v1/admin/bots/{id}/learning/{item_id}` | — | `204`（软删，无 body） |
| `bot-search` | `POST /api/v1/admin/bots/{id}/learning/search` | `{query, owner_username, limit}` | `{hits:[{id,kind,score,body}]}` |
| `bot-stats` | `GET /api/v1/admin/bots/{id}/learning/stats` | — | `{bot_items, user_items, users, last_24h}` |

三条实现约束（改 CLI 前请先读）：

1. **`{id}` 是数字账号 id，不是用户名。** CLI 先 `GET /admin/bots` 解析：纯数字按 id 匹配 → 用户名（忽略大小写）→ 昵称（忽略大小写）。纯数字但不在列表里时仍放行（列表可能有分页/`q` 过滤），由后端给权威 404。
2. **`owner_username` 恒存在**：`--scope bot` 时是空串 `""`，不是缺失字段。少了这个键的服务端实现容易把 `user` 条目错存成公共条目。
3. **`source` 恒为 `"cli"`**，用于事后在库里区分「谁喂的」。

---

## 3. 切块与去重规则

### 3.1 拼接（`bot-feed`，CLI 侧，本地完成）

```
## faq           ← 文件名去扩展名（faq.md → faq）
<faq.md 全文去首尾空白>

## refund        ← 文件之间空一行
<refund.md 全文>
```

| 规则 | 说明 |
|---|---|
| 顺序 | 严格按 `--file` 的**出现顺序**，不排序、不去重 |
| 标题来源 | `path.basename(file)` 去掉**最后一个扩展名**；`退款政策.v2.md` → `退款政策.v2` |
| 空行 | 小节之间固定一个空行；每个 `## 标题` 与正文之间固定一个空行 |
| 读取时机 | **全部文件先读进内存**（任一文件不存在 / 为空 → 本地报错，**一条请求都不发**） |
| BOM | 自动剥掉 UTF-8 BOM，避免 `## ` 变成 `<BOM>## ` 而切不出第一块 |
| 编码 | 只支持 UTF-8 文本 |
| 路径含逗号 | 既有的参数解析糖：**只写一次** `--file a,b.md` 会被按逗号切成两个路径（这是 `--image` 沿用的老约定）。路径本身含逗号时改用**重复写法** `--file "a,b.md" --file c.md`，重复写时每个值逐字使用、不再按逗号切 |

> 内容里原有的 `## ` 会被后端当成新块标题 —— 这通常是你想要的（长文档自带分节）。
> 如果原文里有 `## ` 但**不希望**被切，改用 `### ` 或把该行改成普通文字。

### 3.2 切块（后端侧，已核对 `learn/split.go`）

| 优先级 | 规则 | 结果 |
|---|---|---|
| ① | 文档里有 `## ` / `# ` 标题行（只认行首，行中的 `#` 是文本） | 按标题切；**标题文本成为该条 title**（喂进去的人话标题就是最有检索价值的词） |
| ② | 没有标题行，但有空行分段 | 按段切，`title` 留空 |
| ③ | 单块仍 > 4000 字符 | 按 rune **硬切**（不会切坏 UTF-8）——避免「整篇文档因为一块超限而一条都进不去」 |
| — | 切出**空正文**的块直接丢弃 | 所以 `## faq` 标题下若紧跟另一个 `## `，这个只有标题没有正文的块**不会**成为条目 |

因此：

| 想要的效果 | 做法 |
|---|---|
| 条目 title = 文件名 | 一个文件一个主题、文件内**不要**再用 `## `（`bot-feed` 自动加的那个 `## 文件名` 就是唯一切点） |
| 条目 title = 小节名 | 文件内容**自带** `## 小节名`；但注意此时 `bot-feed` 自动加的 `## 文件名` 会成为「只有标题没有正文」的块而被丢弃——长文档属于这种，可考虑直接 `bot-teach --file` 或用 `## ` 分节 |
| 单块 200~800 字 | 最容易被召回：太短没上下文，太长会被 prompt 的记忆预算（≤1600 字符）截断 |

### 3.3 去重（实现已核对：`learn/store.go` + `0041_bot_learning.sql`）

去重键是**正文的 SHA256**，且分 scope 隔离：

| 唯一索引 | 覆盖范围 | 推论 |
|---|---|---|
| `bot_learning_bot_uniq (bot_id, body_sha256) WHERE state='active' AND scope='bot'` | 同一机器人的**公共知识** | 正文逐字相同的第二条会返回 `deduped:true` |
| `bot_learning_user_uniq (bot_id, owner_user_id, body_sha256) WHERE state='active' AND scope='user'` | 同一机器人、**同一 owner** 的私人记忆 | 同样内容喂给**不同的人**不会互相去重（各存一份，互不影响） |

四条必须记住的推论：

1. **title 不参与去重**：改个标题再喂同样正文 → 仍是 `deduped:true`（返回的是既有条目的 id）。想「改内容」必须真的改正文。
2. **跨 scope 不互相去重**：同一段话分别喂给 `scope=bot` 和 `scope=user --user chenmo` 会各存一条，这是对的（一个对所有人生效，一个只对某人）。
3. **软删的条目不占去重键**（两条索引都带 `WHERE state='active'`，`0041` 里有注释说明这是刻意的）：`bot-forget` 之后**可以**重新喂入逐字相同的内容。
   ⚠️ 反过来说：**「删掉 + 原样喂回去」等于什么都没改**。要更正内容就必须真的改写正文。
4. **单条正文硬上限 4000 字符**（`learn.MaxBodyChars`，与 DDL 的 `body_chars <= 4000` CHECK 同值）。超过会被拒（`body_chars` / `too_long`），此时用 `bot-feed`（按 `## ` 切块、超长块再硬切）。

> CLI 层**不做任何去重**，也不做正文规范化：不猜、不改写内容。`deduped:true` 只被翻译成一句人话并给出 `next_step`。
> 理由：规范化规则一旦和判断逻辑不一致，就会出现「CLI 说重复、后端说新增」的两套真相。去重只有一个权威实现。

---

## 4. 参数校验与错误语义

### 4.1 CLI 本地校验（**联网之前**，一条请求都不发）

| 场景 | `error.code` | 提示要点 |
|---|---|---|
| `--scope user` 没给 `--user` | `owner_required` | 记忆按人存；后端漏 owner 只会安静地存成公共条目 |
| `--scope` 缺失 / 拼错 | `missing_scope` / `invalid_scope` | 只接受 `bot` / `user` |
| `--kind` 缺失 / 拼错 | `invalid_kind` | 只接受 `knowledge` / `fact` / `episode` |
| `--scope bot` 同时给了 `--user` | `bad_request` | 两者互斥，避免「以为只对某人生效」 |
| `--body` 与 `--file` 同时给 | `bad_request` | 正文来源只能一个 |
| `--body` 为空 / `--file` 为空文件 | `empty_content` | 空内容没有喂的意义 |
| `--file` 不存在 / 不是文件 | `invalid_file` | 相对路径以当前工作目录为基准 |
| `bot-feed` 没给 `--file` | `missing_file` | 短内容用 `bot-teach`，别造文件 |
| `--query` 缺失 / 为空 | `missing_query` | 要「用户真实会问的一句话」 |
| `--limit` / `--offset` 越界或非数字 | `bad_request` | 明确范围，不静默夹紧 |
| 用户名/昵称都匹配不到机器人 | `not_found` | 附 `candidates`（前 10 个机器人） |

**所有本地校验错误都带 `retryable:false`** —— 参数写错重试一万次也一样，不能让 Agent 误判成瞬时故障。

### 4.2 后端错误码 → 中文文案

| `code` | `retryable` | 文案 / 处置 |
|---|---|---|
| `unauthorized` | false | 未登录或 token 过期，请重新 `login` |
| `forbidden` | false | 只有管理员能给机器人喂数据（**服务端真码是 `forbidden`**；`not_admin` 是旧文档叫法，CLI 也认，两个键文案相同） |
| `owner_required` | false | scope=user 必须给 `--user` |
| `owner_not_found` | false | 找不到这个用户（`--user` 要写用户名，不是昵称） |
| `duplicate` | false | 已存在，用 `bot-knowledge` 查 id，别重复喂 |
| `too_long` | false | 单条太长：`## ` 分节或拆分后重喂 |
| `body_chars` / `invalid_body` | false | 单条正文超 4000 字符硬上限（`learn.MaxBodyChars`）→ 整份文档改走 `bot-feed` |
| `owner_forbidden` | false | `scope=bot` 带了 owner（后端 `ErrOwnerForbidden`）；CLI 已本地拦住 |
| `not_found` | false | 机器人不存在（先 `bot-list`），**或条目不存在/已软删**（服务端对这两种用同一个码） |
| `learning_not_found` | false | 旧服务端的兼容键，当前服务端回 `not_found`；两个键文案相同 |
| `rate_limited` / `db_unavailable` / 5xx | **true** | 沿用 `api()` 既有重试（500/1000/1500/2000ms，共约 5s）；4xx 不重试 |

### 4.3 重试策略

| 操作 | 重试 | 理由 |
|---|---|---|
| `bot-teach` / `bot-feed` | 默认 4 次 | 后端按内容去重，重试安全（最多变成一次 `deduped:true`） |
| `bot-forget` | 默认 4 次 | DELETE 幂等：**状态**幂等（重复删之后 `state` 都一样），但**回执**不幂等 —— 第二次起回 404 `not_found`。所以隧道丢响应时重试是安全的，只是可能拿到 404，别把它当失败 |
| 全部 `GET` | 默认 4 次 | 幂等 |
| 本地校验失败 | 0 次 | 根本没发请求 |

---

## 5. 验证方法

### 5.1 端到端验收（本地假服务器，不联网 / 不需要后端 / 不需要账号）

```bash
node skills/dangerous-im/scripts/e2e-bot-learn.mjs            # 期望 PASS 25 / FAIL 0 / PENDING 0
node skills/dangerous-im/scripts/e2e-bot-learn.mjs --verbose  # 失败时打印请求流水
```

覆盖的 25 条断言（按分组）：

| 分组 | 断言要点 |
|---|---|
| 通用 / help | `help` 里有「给机器人喂数据」分区且既有分区/抽样命令**一个不少**；8 条命令的 `--help` 全部退出 0、中文、给出后端接口、且零请求 |
| `bot-list` | `id/username/nickname/is_bot/enabled` 逐字段；`Authorization: Bearer <本地 token>`（复用登录态） |
| `bot-teach` | POST body **逐字**对齐契约（含 `owner_username:""`）；用户名解析成数字 id；`--file`+`--title`；缺 `--user` 时**零请求**；`--body`+`--file` 互斥零请求；`deduped:true` 被翻成人话 |
| `bot-feed` | 多文件顺序与 `## 文件名` 拼接、节间空行；`--dry-run` 只翻 `dry_run` 布尔；缺文件/空文件/文件不存在都在本地拦；`scope=user` 缺 `--user` 零请求 |
| `bot-knowledge` | `scope/owner_username/limit/offset` 逐字段；只给 `--user` 自动补 `scope=user`；列表**不带 body**；`--scope bot`+`--user` 互斥；`--limit` 越界本地拦 |
| `bot-show` / `bot-forget` | 正文与 `chars`；**无 `--yes` 时零 DELETE**；`--yes` 时**先 GET 再 DELETE**（防闭眼删） |
| `bot-search` / `bot-stats` | search body 逐字段、`hit_ids` 可对照；0 命中给诊断；stats 四字段 |
| 错误映射 | 400 `owner_required`→中文+`retryable:false`且只发 1 次；401→「重新 login」；403→「需要管理员」；500 `db_unavailable`→`retryable:true` 且**确实重试了** |

### 5.2 真机验收（后端上线后）

```bash
# 1) 语法与 help 面（零风险，先跑）
node --check skills/dangerous-im/scripts/dangerous.mjs
node skills/dangerous-im/scripts/dangerous.mjs help
for c in bot-list bot-teach bot-feed bot-knowledge bot-show bot-forget bot-search bot-stats; do
  node skills/dangerous-im/scripts/dangerous.mjs "$c" --help >/dev/null || echo "FAIL $c --help"
done

# 2) 造一条可回收的测试数据（带时间戳，事后删掉）
TS=$(date +%H%M%S)
node skills/dangerous-im/scripts/dangerous.mjs bot-teach <bot> --scope bot --kind knowledge \
  --body "验证用条目 $TS：蓝色工单 48 小时内响应。" --title "验证 $TS"

# 3) 必须能召回（把 id 从返回里记下来）
node skills/dangerous-im/scripts/dangerous.mjs bot-search <bot> --query "蓝色工单多久响应？"
#    → hit_ids 里必须出现上一步的 id；不出现就是没喂对

# 4) 清理：先预告再删
node skills/dangerous-im/scripts/dangerous.mjs bot-forget <bot> <id>
node skills/dangerous-im/scripts/dangerous.mjs bot-forget <bot> <id> --yes
```

### 5.3 通过标准（可写进 QA 单）

| # | 判定 | 通过条件 |
|---|---|---|
| 1 | `help` 无回归 | 出现「给机器人喂数据」分区；既有 9 个分区与 `inbox`/`moment-post`/`article-post`/`image-upload` 等抽样命令一个不少 |
| 2 | `--help` 全覆盖 | 8 条命令 `--help` 均退出 0、含中文 `params`、含 `api`、**零网络请求** |
| 3 | 写入即召回 | `bot-teach`/`bot-feed` 之后立刻 `bot-search`，`hit_ids` 含刚喂的 id 且排在前列 |
| 4 | 缺参不发请求 | `--scope user` 缺 `--user`、`--body`+`--file` 同给、`--file` 不存在 → 退出 1 且请求流水为空 |
| 5 | 去重诚实 | 重复内容返回 `deduped:true`，`message` 明确说「已存在、没有重复写入」 |
| 6 | 删除要两段 | 无 `--yes` 时无 DELETE 请求；有 `--yes` 时 DELETE 恰一次且发生在 GET 之后 |
| 7 | 无凭据泄漏 | 任何输出 / 日志 / 文档中都不出现 token、密码 |

---

## 6. 已知边界（不做的事）

| 不做 | 原因 |
|---|---|
| 不做 `bot-export` / 全量导出 | 后端的记忆导出是面向用户的（D-4 决策：导出/清空在用户侧），管理员 CLI 不需要第二套实现 |
| 不做 `bot-forget --all` | 批量清库是不可逆的破坏性操作，不该有「一条命令」的入口 |
| 不做 CLI 侧文本切块 | 切块规则必须与后端唯一一致（`## ` 分节），CLI 只负责拼接与加标题 |
| 不做 CLI 侧去重 | 同上：去重只有一个权威实现（见 §3.3） |
| 不改 `VERSION` / Go / `web/` | 本文件范围只有 `skills/` 与 `docs/`；后端与前端由其他任务负责 |

---

## 附录 A：改动清单

| 文件 | 类型 | 说明 |
|---|---|---|
| `skills/dangerous-im/scripts/dangerous.mjs` | 改 | 新增「给机器人喂数据」一节（`LEARN_ERROR_MAP` / `dieLearn` / `passLearn` / `dieLocal` / `resolveBot` / 8 个 `cmdBot*` / `BOT_HELP`）；`cmdHelp` 增加一个分区与两条约定；命令表注册 8 条。**既有命令实现一行未改** |
| `skills/dangerous-im/scripts/e2e-bot-learn.mjs` | 新增 | 本地假服务器验收，25 条断言 |
| `skills/dangerous-bot-teach/SKILL.md` | 新增 | Agent 操作手册（三种任务序列 + 验证硬要求 + 故障表） |
| `skills/dangerous-im/SKILL.md` | 改 | `§四 命令速查` 加 **一行** 指向 `dangerous-bot-teach` skill |
| `docs/CLI-bot-learn-v1.0.md` | 新增 | 本文 |
