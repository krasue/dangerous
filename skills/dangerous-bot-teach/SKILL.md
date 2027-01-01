---
name: dangerous-bot-teach
description: |
  把知识 / 记忆喂给「危险」(Dangerous) 服务器上指定的机器人，并验证它真的能召回。
  用户说「让机器人学会这些资料」「把这份 FAQ 教给它」「让它记住这个人的情况」
  「它怎么把我名字记错了，改一下」→ 用本 skill。
  用户说「让它自己从聊天里记点东西」「开启自动学习 / 自动抽取记忆」→ 同样用本 skill，
  但走 §4 的 `bot-autolearn`（自动抽取，不需要人事先写条目，但必须先给抽取提示词）。

  本 skill 操作的是用户自己那台危险服务器上的 bot 记忆库（bot scope = 所有人共享的知识，
  user scope = 某个用户专属的记忆），走 /api/v1/admin/bots/{id}/learning*，
  **需要管理员 token**。零依赖 CLI：`scripts/dangerous.mjs`（与 dangerous-im skill 共用同一个文件，
  各命令参数用 `<命令> --help` 查）。

  核心纪律只有一条：**喂完必须 bot-search 验一遍，命中里必须出现刚喂的那条**。
  喂了但召回不到 = 没喂对，不算完成。
metadata:
  openclaw:
    emoji: '🧠'
  security:
    credentials_usage: |
      本 skill 只与用户自己配置的「危险」服务器通信（地址由 configure 或环境变量
      DANGEROUS_BASE 提供，源码不预设任何部署域名）。复用 dangerous-im skill 已登录的
      Bearer token（~/.config/dangerous-ai/token，权限 600），只作为 Authorization 头发往该服务器。
      **本 skill 的任何命令都不需要、也不接受密码参数**；绝不打印、复述、记录 token。
      喂进知识库的正文会进入模型 prompt：所以不得把密码、密钥、身份证号、银行卡号等
      凭据类内容写进知识条目（见 §7）。
    allowed_domains: []   # 随部署域名；由本机 config.json.base 或 DANGEROUS_BASE 决定，不写死
---

# dangerous-bot-teach —— 给机器人喂数据（知识 / 记忆）

一个 Skill + 零依赖 CLI（`scripts/dangerous.mjs`，Node 22，与 `dangerous-im` 同一个文件）。
下文把 CLI 路径记作 `D`：

```bash
D=~/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs   # 按实际安装位置改
# 不确定位置就先找：ls ~/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs
```

**先读这一页，再动手**。机器人的记忆一旦喂错 scope，会出现「喂了但永远召回不到」，
而且**服务端不会报错** —— 这是本 skill 全部纪律的来源。

---

## 一、什么时候用

满足任意一条就用本 skill：

- 「让机器人学会这些资料 / 这份 FAQ / 这个产品手册」
- 「让它记住这个人的情况（名字、职业、喜好、忌口）」
- 「它把我名字记错了 / 这条信息过时了，改掉」
- 「看看这机器人现在都知道些什么」
- 「它怎么答不上来？是不是没喂进去」← 用 `bot-search` 诊断

**不要用本 skill 的场合**：

- 只是想让它「现在这样说一句话」→ 改角色卡 / 提示词，不是记忆。
- 想给它发消息、加好友、发朋友圈 → 用 `dangerous-im` skill。
- 用户想改**别人**的账号资料 → 不是记忆，别混。

---

## 二、先决条件（不满足就别往下走）

1. **已登录，且这个账号是管理员**。这组命令走 `/api/v1/admin/bots/*`，普通账号必撞 403 `forbidden`（**v0.51.1 更正**：服务端 `withAdmin` 用的码是 `forbidden`，
   `not_admin` 只出现在旧文档里；CLI 两个码都认）。
2. 先确认登录态还在：

```bash
node "$D" whoami          # 能打印出 id / username 就是登录着
```

3. 确认能找到目标机器人：

```bash
node "$D" bot-list
```

返回 `bots[]`，每条有 `id` / `username` / `nickname` / `enabled`。
**`<bot>` 三列随便哪个都能用**（用户名、昵称、数字 id），CLI 内部解析成数字 id。

> 如果 `whoami` 报 `unauthorized`：请用户先跑 `login`（密码只从 stdin 传入），
> 不要自己去猜密码，也不要动 `~/.config/dangerous-ai/token`。

---

## 三、三种典型任务（可直接复制）

### A. 喂一份 FAQ 文档给机器人（所有人共享 → `--scope bot`）

```bash
D=~/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs
BOT=sora                      # 换成 bot-list 里看到的用户名

# 1) 先预算：会不会切得太碎 / 有重复 / 有超长块
node "$D" bot-feed "$BOT" --scope bot --kind knowledge \
  --file faq.md --file refund.md --dry-run

# 2) 看 dry-run 的 chunks / added / duplicates / too_long 与 preview，合理再真喂
node "$D" bot-feed "$BOT" --scope bot --kind knowledge \
  --file faq.md --file refund.md

# 3) 必须验证（见 §6）：问一句用户真会问的话
node "$D" bot-search "$BOT" --query "退款要几天到账？"
```

要点：

- 多个 `--file` 按**书写顺序**拼接；每个文件前 CLI 自动加一行 `## <文件名去扩展名>`，
  后端按 `## ` 切块，块的 title 就是标题行。
- 🔴 **一个文件里不要再写 `## ` 就别写**：如果文件内容自带 `## ` 小节，切出来的条目 title 是那些小节名，
  而 CLI 加的「`## 文件名`」因为下面没有正文会被后端**丢弃**（空块不入库）。
  两种写法二选一：
  - **想按文件分条**：文件名起好名字（`退款政策.md`），内容**不要**带 `## `；
  - **想按小节分条**：内容自带 `## 小节名`，此时文件名不重要（但仍建议起得像业务名）。
- 只想喂一段短内容？用 `bot-teach` 一条就够，别为一段话造文件：

```bash
node "$D" bot-teach "$BOT" --scope bot --kind knowledge \
  --body "会员日每月 8 号，全场 9 折，不与优惠券叠加。" --title "会员日规则"
```

### B. 给某个用户建记忆（`--scope user`，**必须**给 `--user`）

记忆是**按人存的**：这条只会在这个用户和机器人对话时出现。

```bash
node "$D" bot-teach sora --scope user --user chenmo --kind fact \
  --body "她叫陈默，在芯片厂做工艺工程师，不喜欢别人叫她全名。"

node "$D" bot-teach sora --scope user --user chenmo --kind fact \
  --body "她养了一只叫「豆子」的橘猫，猫对鸡肉过敏。"

# 验证：用她的口吻问一句
node "$D" bot-search sora --query "我叫什么？做什么工作的？" --user chenmo
```

写法要求（很影响召回率）：

| 要求 | 反例 | 正例 |
|---|---|---|
| **第二人称短句**，一句一个事实 | 「陈默 工艺工程师 芯片厂」 | 「她在芯片厂做工艺工程师。」 |
| 一条 = 一个事实，别混装 | 「她叫陈默，喜欢咖啡，讨厌香菜，猫叫豆子」 | 拆成 3~4 条 `bot-teach` |
| 用她自己的称呼与用词 | 「该用户偏好美式咖啡」 | 「她只喝美式，不加糖。」 |

一次性灌多条的写法（一个文件 = 一个人的一段背景，按 `## ` 分节）：

```bash
cat > /tmp/chenmo.md <<'EOF'
## 基本情况
她叫陈默，在芯片厂做工艺工程师，工作三年了。

## 沟通习惯
她喜欢直接给结论，不要铺垫；晚上 11 点后不回消息。
EOF
node "$D" bot-feed sora --scope user --user chenmo --kind fact --file /tmp/chenmo.md
```

### C. 更正一条错记忆（找 id → 删 → 重写）

**不要**直接再喂一条新的：新旧两条都会留在库裡，机器人可能召回错的那条。
正确顺序是**先删再写**：

```bash
# 1) 找到那条（按 scope/owner 收窄，别翻全库）
node "$D" bot-knowledge sora --user chenmo --limit 50
#    → 看返回的 items[]，记下目标条目的 id（例如 7）

# 2) 看正文，确认删的是对的那条（这一步是防误删，别跳）
node "$D" bot-show sora 7

# 3) 不带 --yes 只打印「将删什么」，确认标题/正文对得上
node "$D" bot-forget sora 7

# 4) 真删（软删）
node "$D" bot-forget sora 7 --yes

# 5) 重写成正确内容
node "$D" bot-teach sora --scope user --user chenmo --kind fact \
  --body "她在芯片封测厂做工艺工程师，不是设计岗。"

# 6) 验证（必做）
node "$D" bot-search sora --query "陈默是做什么的？" --user chenmo
```

删之前**必须**把「将删什么」念给用户看一眼（尤其是 `chars` 和 `title`），
数字 id 很容易看错（7 和 17）。用户没确认就不要加 `--yes`。

---

## 四、自动学习（`bot-autolearn`）：让机器人自己从对话里拣

前面的 `bot-teach` / `bot-feed` 都是**你告诉它记什么**。这一节是另一条路：
**它自己从对话里拣**。两条路写进同一个记忆库，`bot-knowledge` 里都能看到，`bot-search` 都能召回。

| | `bot-teach` / `bot-feed` | `bot-autolearn` |
|---|---|---|
| 谁决定记什么 | **人**（你写条目） | **机器人自己**（每轮对话后判断） |
| 生效时机 | 下命令的那一刻 | 之后的每一轮对话结束后（异步） |
| 内容从哪来 | 你给的正文 | 提示词 + 那段对话本身 |
| 适合 | 产品知识、FAQ、某人的档案 | 「聊到的事它自己记着」，不需要人事先写条目 |

### ① 与 bot-teach 的分工

- 「这些资料你记住」→ `bot-teach` / `bot-feed`（确定、可验证、立刻生效）。
- 「以后聊天里提到的事你自己记着」→ 先给一份**抽取提示词**，再 `--enable`，然后它自己干活。
- 两者不冲突：自动抽取出来的条目本质上是**猜测**（模型可能记错），排序上会比人工条目靠后；
  发现记错了就用 `bot-forget` 删掉，需要精确内容再 `bot-teach` 补一条。

### ② 提示词由运营方写，程序里没有任何内置提示词

**本仓库不含任何默认提示词：`--prompt-file` 给什么就用什么，服务端也不会替你补一句。**

提示词决定「什么算值得记住、写成什么格式」，那是运营方的产品文案，不是程序该猜的东西
（v0.50.3 就因为内置提示词被整段删过一次，别再往回加）。抽取输出的格式契约见
`docs/EXTRACT-contract-v1.0.md` —— 提示词要把模型引到那份契约上，否则模型给的条目会被判非法直接丢弃。

### ③ 开启前必须已有提示词

服务端不允许「开着但没有提示词」这种半死状态，会回 `prompt_required`（400）。
CLI 在本地就先拦（先 `GET` 一次看 `has_prompt`，为 false 直接报错，不白跑一次 400）。

### 完整示例（可直接复制）

```bash
D=~/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs
BOT=sora                      # 换成 bot-list 里看到的用户名

# 1) 把提示词写成文件。不要用 --prompt "<文本>"：会进 shell 历史与进程列表
cat > /tmp/extract-prompt.md <<'EOF'
你是客服机器人的记忆抽取器。读完这段对话，判断有没有值得长期记住的事实。
- 有：按约定格式输出条目
- 没有：输出空列表
不要解释，不要寒暄。
EOF

# 2) 先 dry-run：打印将要 PUT 的 body，一个写请求都不发
node "$D" bot-autolearn "$BOT" --prompt-file /tmp/extract-prompt.md --enable --dry-run

# 3) 真写：写提示词 + 开启（一次只发一个 PUT）
node "$D" bot-autolearn "$BOT" --prompt-file /tmp/extract-prompt.md --enable

# 4) 回读配置（提示词正文永远不会被回显，只有 has_prompt / prompt_chars）
node "$D" bot-autolearn "$BOT"

# 5) 和它聊一轮，等这一轮结束，看增量
node "$D" bot-stats "$BOT"                 # last_24h 应该开始涨

# 6) 看它自己记下了什么
node "$D" bot-knowledge "$BOT" --limit 20
node "$D" bot-show "$BOT" <条目id>          # 确认内容对不对
```

> 第 1 步那份提示词只是**骨架**：真正能用的提示词要照 `docs/EXTRACT-contract-v1.0.md` 里的 JSON 契约写，
> 措辞由运营方定 —— 本 skill 不提供、也不该塞任何「默认提示词」。

### 参数

| 参数 | 作用 | 范围 / 默认 |
|---|---|---|
| `--enable` / `--disable` | 打开 / 关闭自动抽取 | — |
| `--prompt-file <路径>` | 整段覆盖提示词 | ≤ 8000 字（超了本机就拒） |
| `--prompt-stdin` | 同上，从标准输入读（管道用） | 同上 |
| `--clear-prompt --yes` | 清空提示词（服务端**同时**把开关关掉） | 不加 `--yes` 只打印、不发请求 |
| `--min-chars 20` | 一段对话短于这个字数就不抽 | 1–2000 |
| `--max-per-turn 3` | 单轮最多落几条 | 1–20 |
| `--cooldown 300` | 同一会话两次抽取的最小间隔（秒） | 0–86400 |
| `--slot 1\|2\|3` | 抽取用哪个模型槽位 | 1–3 |
| `--slot main` | 复用回话的主槽（发 `slot:null`） | 默认就是这个 |
| `--dry-run` | 只打印将 PUT 的 body | 一个写请求都不发 |

### 三条硬纪律

1. **提示词不走命令行**：只认 `--prompt-file` / `--prompt-stdin`。给 `--prompt "<文本>"` 会被本地拒掉
   并指路 —— 命令行参数会留在 shell history 和 `ps` 的进程列表里，等于把运营方的文案公开。
2. **提示词正文只进不出**：任何输出都不会打印正文（包括 `--dry-run` 的 body，那里只有字数占位），
   服务端也只回 `has_prompt` / `prompt_chars`。要改就**整段覆盖**，没有「读回来改两个字」这条路。
3. **`--clear-prompt` 必须配 `--yes`**：清空不可逆（密文覆盖后原文就没了），
   不加 `--yes` 只打印「将清空提示词，并把开关关掉」，一个请求都不发。

---

## 五、切块建议（决定能不能召回）

| 建议 | 数值 / 做法 | 理由 |
|---|---|---|
| 单块字数 | **200~800 字**最容易被召回 | 太短没有上下文，太长会被截断进 prompt 的 1600 字预算 |
| 分节 | 长文用 `## ` 二级标题分节，一节一件事 | 后端按 `## ` 切块，title 直接来自这一行 |
| 一节一个主题 | 「退款时效」「退款条件」分开 | 混在一节里，问其中一件也会把整节塞进 prompt |
| 单条别超 4000 字符 | 超了 `bot-teach` 会被拒 | 那是后端硬上限；整份文档用 `bot-feed`（它按 `## ` 切、超长块再硬切） |
| 不要整本手册一次喂 | 先喂最常问的 5~10 节 | 全量导入会稀释检索分数，反而更难召回 |
| 文件命名 | 用中文业务名（`退款政策.md`） | 文件名会成为条目 title，`doc1.md` 等于没标题 |
| 先 dry-run | 批量前一律 `--dry-run` | 看 `too_long` 是否为 0、`duplicates` 是否意外很多 |

---

## 六、必须验证（硬要求，不许跳）

**喂完立刻跑一次 `bot-search`，命中里必须出现刚喂的那条 `id`；不出现就是没喂对，不算完成。**

```bash
node "$D" bot-search "$BOT" --query "<用户真实会问的一句话>" [--user <username>] [--limit 10]
```

判定标准：

| 现象 | 结论 | 下一步 |
|---|---|---|
| `hit_ids` 里有刚喂的 id，且排在前面 | 通过 | 报告「已喂好，并用「<问句>」验证能召回」 |
| `hit_ids` 里有，但排在很后面 | 勉强可用 | 把那条拆短、或补一句更具体的描述后重喂 |
| `hit_ids` 里没有 | **失败** | 按下面三查 |
| `count: 0` | **失败** | 先 `bot-knowledge` 看条目在不在 |

「没命中」三查，按顺序：

1. **scope / user 填错了**（最常见）：`bot-knowledge <bot> --user <username>` 看条目在不在这个 owner 下；
   如果条目在 `bot` 下而你用 `--user` 搜，是搜不到的（反之亦然）。
2. **问句和原文没有共同词汇**：问句要贴近内容用语。内容写「退款 3 个工作日到账」，
   就问「退款几天到账？」，不要问「钱多久能回来」。
3. **内容太泛**：一条里塞了五件事，谁都命中不了。拆成单事实条目。

验证通过后，向用户汇报时**必须带上**：喂了几条、用的哪个 scope/owner、验证用的问句、命中的 id。

---

## 七、边界（写死，不许自行放宽）

1. **`--scope user` 必须给 `--user <用户名>`**。缺了 CLI 会本地报 `owner_required` 并拒绝发请求
   （后端漏 owner 只会安静地存成公共条目，那是最坏的结果：所有人的对话里都会冒出来）。
2. **`--user` 写用户名，不是昵称**。用户只记得昵称时，用 `search <关键词>` 查账号。
3. **绝不把密码、密钥、token、身份证号、银行卡号、手机号全码写进知识条目**。
   这些内容会进入模型 prompt，等于泄露给模型侧与任何能读到 prompt 的人。
   用户坚持要喂这类内容时，明确拒绝并说明原因。
4. **`bot-forget` 是软删**（`state='archived'`）：归档的条目**不再参与检索**，也**不再占用去重键**，
   所以「删掉再原样喂回去」是能成功的 —— 但那等于**什么都没改**。
   要更正内容就必须真的改写正文；删完先 `bot-knowledge` 确认旧条目已不在列表里。
5. **去重按正文逐字算**（SHA256），且按 scope 隔离：同一段话喂给 `bot` 与喂给某个 `user` 会各存一条（正常）；
   但同一 owner 下改个 `--title` 再喂同样正文仍会 `deduped:true`（title 不参与去重）。
6. **单条正文上限 4000 字符**。整份文档一律走 `bot-feed`（它会切块），`bot-teach` 只喂短内容。
7. **`--scope bot` 的条目对所有人生效**。涉及具体某个人的隐私信息，一律走 `--scope user`。
8. **不要批量清库**。本组命令没有「删全部」，也不要写循环去逐条删——用户没明确要求就别删。
9. **不替用户创作内容**。用户给什么喂什么；要润色先给用户看。
10. **不打印 token / 密码**。CLI 输出里也不会出现，不要自己去 `cat` 那个 token 文件。
11. **`bot-autolearn` 的提示词由运营方定**。本 skill 不含任何默认提示词，也不要自己编一段
    「通用抽取提示词」偷偷塞进去 —— 用户要写就让内容先给用户确认，落成文件后走 `--prompt-file`。

---

## 八、常见故障

| 现象（`error.code` / 输出） | 含义 | 怎么办 |
|---|---|---|
| `owner_required` | `--scope user` 没给 `--user` | 补 `--user <用户名>`；这条是 CLI 本地拦下的，一次请求都没发 |
| `owner_not_found` | `--user` 的用户名在服务器上不存在 | 用 `search <关键词>` 查真实用户名（别用昵称） |
| `deduped: true`（不是错误） | 这条内容**已经存在**，后端没重复写入 | 用 `bot-knowledge <bot> --user <owner>` 找到它的 id；要改就 `bot-forget` 后重写 |
| `too_long` / `too_long > 0`（dry-run 里） | 单块太长，后端切不动 | 用 `## ` 再分节，或拆成多个文件；单块控制到 200~800 字 |
| `body_chars` / `invalid_body` | 单条正文超过 4000 字符硬上限 | 整份文档改走 `bot-feed`（会切块）；短内容才用 `bot-teach` |
| `owner_forbidden` | `--scope bot` 却带了 `--user` | 两者互斥：公共知识去掉 `--user`；某人专属改 `--scope user` |
| `duplicates` 很大（dry-run 里） | 这批内容和库里已有条目重复 | 正常，通常说明之前喂过；确认后可直接真喂（不会被写两遍） |
| `unauthorized` / 401 | 没登录或 token 过期 | 请用户重新 `login`；不要猜密码 |
| `forbidden` / 403 | 当前账号不是管理员（`not_admin` 是旧文档的叫法，CLI 也认） | 如实说「这组命令需要管理员」，不要重试、不要绕 |
| `learning_not_found` / 404 | 条目 id 不存在或已删 | `bot-knowledge` 重新取 id；别凭记忆里的 id 删 |
| `db_unavailable` / 5xx（`retryable:true`） | 服务器瞬时故障 | 等几秒重试；CLI 已自动重试 4 次 |
| `bot-feed` 报「读不到文件」 | 路径不对 / 相对路径基准是当前工作目录 | 用绝对路径，或先 `pwd` 确认；路径含空格要加引号 |
| `bot-search` 命中为空但 `bot-knowledge` 有条目 | 问句和原文用词差太远，或 scope/owner 不对 | 换贴近原文的问句；核对 `scope` 与 `owner` |
| `prompt_required` | 开着自动抽取但还没有提示词 | 先 `bot-autolearn <bot> --prompt-file <提示词.md>`，再 `--enable`（CLI 本地就会拦，不发请求） |
| `extract_invalid` | 提示词超 8000 字，或 `--slot`/数值越界 | CLI 本地已带范围；提示词长了就压缩，别指望服务端兜 |

---

## 九、命令速查

| 命令 | 一行说明 |
|---|---|
| `bot-list` | 列机器人（id / 用户名 / 昵称 / 启用状态） |
| `bot-teach <bot> --scope bot\|user [--user <名>] --kind knowledge\|fact\|episode (--body "\<文本>" \| --file \<路径>) [--title \<标题>]` | 写**单条** |
| `bot-feed <bot> --scope … --kind … --file a.md [--file b.md …] [--dry-run]` | **批量**，多文件按序拼成 `## 文件名` 分节 |
| `bot-knowledge <bot> [--scope] [--user] [--limit 50] [--offset 0]` | 列条目（拿 id） |
| `bot-show <bot> <条目id>` | 看正文 |
| `bot-forget <bot> <条目id> [--yes]` | 软删；**不加 `--yes` 只打印将删什么** |
| `bot-search <bot> --query "\<问句>" [--user <名>] [--limit 10]` | 试检索（**每次喂完必跑**） |
| `bot-stats <bot>` | 条目数 / 用户数 / 近 24h 增量 |
| `bot-autolearn <bot> [--enable\|--disable] [--prompt-file \<路径>\|--prompt-stdin] [--clear-prompt --yes] [--slot 1\|2\|3\|main] [--min-chars 20] [--max-per-turn 3] [--cooldown 300] [--dry-run]` | **自动**学习：让它自己从对话里抽记忆（**必须先有提示词**，见 §4） |

每条都支持 `--help`（中文用法，不联网、不需要 token）：

```bash
node "$D" bot-teach --help
```

对应后端接口与字段语义见 `docs/CLI-bot-learn-v1.0.md`。
