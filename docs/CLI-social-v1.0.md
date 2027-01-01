# 危险 IM · AI CLI 社交能力（朋友圈 + 公众号）命令面规格 v1.0

- 状态：设计定稿（等主理人拍板 §8 的 4 项）
- 作者：架构师 高见远
- 目标产物：`skills/dangerous-im/scripts/dangerous.mjs`（新增命令面）+ `skills/dangerous-im/SKILL.md`（路由改写）+ `skills/dangerous-im/scripts/e2e-social.mjs`（新增，零依赖本地假服务器验收）
- 硬约束：**零新依赖、服务端零改动、一切输出 JSON、失败退出码 1、复用现有 `~/.config/dangerous-ai/token` 与 `--profile`**
- 基线版本：`v0.41.0`（`git log` HEAD = 4918143，工作树干净）

---

## 0. 先纠三处侦察误差（请先看这段，后面都基于它）

我逐个读了服务端 handler，发现需求里三处描述与实际代码不一致，直接影响 CLI 参数设计，必须先改口径：

| # | 需求里的说法 | 实际代码 | 影响 |
|---|---|---|---|
| ① | 朋友圈「没限制张数」，上限由 CLI 自己定 | **有硬上限 9 张**：`moments.go:23 maxMomentImages = 9`，超出返回 `400 too_many_images`（`moments.go:481-485`）。文章是 **30 张**（`articles.go:37`） | 决定「CLI 该不该自己设上限」的答案从「自由裁量」变成「必须镜像服务端」——否则先传 10 张再被拒，白留 10 个孤儿 blob |
| ② | `POST /articles/{id}/takedown` 是「作者或管理员」 | **只有管理员**：`articles.go:285` `if a.Role != "admin" → 403 not_admin`。而且**必须带 body** `{action:"takedown"｜"restore"}`（`articles.go:295-313`），空 body 会被 `decodeJSON` 拒（v0.38.5 专门修过「解析失败默认下架」的事故） | CLI 必须显式发 `{action:...}`，并把「非管理员会 403」写进错误映射与 SKILL 排障表 |
| ③ | 文章图与朋友圈图可以混用 | **不能**。朋友圈 blob 归属键 `m:<author_id>`（`store.MomentConversationKey`），文章是 `a:<author_id>`（`store.ArticleConversationKey`）；混用返回 `403 blob_not_owned`（`articles.go:506-508`） | SKILL 必须写清「朋友圈图和文章图是两套桶」，否则用户会反复撞 403 |

另外三个细节（后面规格会用到）：

- 朋友圈列表的 `before` 是**数字游标**（`moments.id`，`moments.go:137 queryID(r,"before")`）；文章列表的 `before` 是**复合字符串游标** `<RFC3339Nano>|<article_id>`（`store/articles.go:302`）。两者不可互换。
- `GET /articles/{id}` 在已发布态会 **+1 浏览数**（`articles.go:111-113`）——`article-view` 不是纯读操作。
- `api()` 现在**对所有 5xx 自动重试 4 次**（`dangerous.mjs:100-129`）。对「发帖 / 发文章 / 点赞切换 / 发评论」这四类**没有幂等键**的 POST 来说，这是会咬人的（详见 §4.3）。这是本次设计里最重要的一条改动前提。

---

## 1. 命令面规格

### 1.1 命名与输出约定（先定规矩，避免 20 条命令各写一套）

**命名**：沿用现有 `名词-动词` / `裸名词列表` 两式，全 kebab-case。
`friend-add` / `room-create` / `invite-accept` / `mark-read` / `friends` / `rooms` 是既有范式，新命令一律对齐，**不发明 `moments:create` 这种**。

**输出**（分两类，这条要写死，否则工程师会各显神通）：

1. **纯转发命令**（一次 HTTP 就完事）→ **原样 passthrough 服务端 JSON，不额外包 `ok`**。
   与现有 `friends` / `rooms` / `history`（`out(await api(...))`）保持一致。
2. **客户端编排命令**（上传+创建、多条 GET 合一、写本地文件）→ 输出 `{ok:true, ...}` 包一层，并带 `uploaded_blobs` 之类的中间产物，便于失败复用。

**失败**：一律 `die(msg, extra)` → `{ok:false,error:{message,code,status,...}}` + `exit 1`。`extra` 里放 `hint` / `uploaded_blob_ids` / `retryable`。

**凭据**：不新增任何凭据机制。token 只从 `~/.config/dangerous-ai/token`（600）读，绝不打印、绝不出现在输出里。

---

### 1.2 朋友圈（Moments）

| 命令 | 参数 / flag（★必填，默认值） | 内部 HTTP | 成功输出 | 主要失败码 |
|---|---|---|---|---|
| **`moment-post`** | `[文本...]` 位置参数，或 `--text <文本>`，或 `--text-stdin`（三者按 位置 > `--text` > `--text-stdin` 覆盖，与 `reply` 一致）<br>`--image <路径>` **可重复**（也可逗号分隔）<br>`--blob <blob_id>` **可重复**（也可逗号分隔）<br>`--private`（缺省 = 好友可见） | ① 对每个 `--image`：`POST /api/v1/moments/images`（multipart，字段 `file`）<br>② `POST /api/v1/moments` body `{text, blob_ids, visibility}` | `{ok:true, visibility, image_count, blob_ids, uploaded_blobs:[{path,blob_id,deduplicated,width,height,byte_size}], uploaded_blob_ids, moment:{…MomentView}}` | `empty_moment` `moment_too_long` `too_many_images` `invalid_image` `payload_too_large` `unsupported_image_format` `muted` `unauthorized` |
| **`moments`** | `--author <account_id>`（看某人主页，缺省 = 自己+好友时间线）<br>`--limit <n>`（默认 20，服务端 >50 会压回 20）<br>`--cursor <next_cursor>`（上一页返回的数字游标） | `GET /api/v1/moments?author_id&limit&before` | passthrough `{moments:[…], has_more, next_cursor}` | `unauthorized` `msg_kek_missing` |
| **`moment-like <moment_id>`** | —（幂等**切换**语义：再调一次就是取消） | `POST /api/v1/moments/{id}/like`，body `{}` | passthrough `{liked:true｜false}` | `moment_not_found`（含「非好友看不见」也归这个） |
| **`moment-comment <moment_id> [文本...]`** | `--text <文本>` / `--text-stdin` | `POST /api/v1/moments/{id}/comments` body `{text}` | passthrough `MomentCommentView` `{comment_id,author,text,created_at,mine}` | `invalid_comment`（空 / >500 字）`moment_not_found` `muted` |
| **`moment-delete <moment_id>`** | — | `DELETE /api/v1/moments/{id}` | passthrough `{deleted:true}` | `moment_not_found` `forbidden`（非作者非管理员） |
| **`moment-comment-delete <moment_id> <comment_id>`** | — | `DELETE /api/v1/moments/{id}/comments/{comment_id}` | passthrough `{deleted:true}` | `comment_not_found` `forbidden` |

**不做**的命令：`moment-comments`（朋友圈评论**没有**独立 GET 接口，评论是嵌在 `MomentView.comments` 里下发的，`moments.moment-comments` 会是假的）。要在 SKILL 里写清：看评论就 `moments`，别问 CLI 要接口。

`moment-post` 的 `blob_ids` 组装顺序（必须写进实现注释，否则用户传多图后发现顺序乱）：
**先 `--blob` 按出现顺序，再 `--image` 按出现顺序**。即 `--image a --blob x --image b` → `[x, a, b]`。原因：`--image` 要先上传才能拿到 id，天然排在后面。这条限制要在 `help` 与 SKILL 里明说，避免用户以为能靠交叉顺序拼九宫格。

#### 1.2.1 四个图片相关字段的语义（`moment-post` / `article-post` 共用同一套定义）

> 这一小节是因为「同一份绿代码被两种理解各自解释一次」而补的：当时没定义 `image_count`，实现取 `blob_ids.length`（总图数），而读代码的人理解成「本次上传了几张」。两者在「同时给了 `--blob` 和 `--image`」时结果不同——**靠运气一致，不是靠契约一致**。以下四个字段是**契约**，实现与断言都必须照此理解。

| 字段 | 定义 | 是否含 `--blob` 引用进来的图 | 是否含封面 | 典型用途 |
|---|---|---|---|---|
| `image_count` | 这条动态 / 这篇文章**最终的总图数**，即 `blob_ids.length` | **含** | 文章：**不含**（见下） | 让人一眼知道「这条挂了 8 张图」；用它做张数断言 |
| `blob_ids` | 真正写进 `POST` 请求体的那个数组（`[--blob..., --image 上传所得...]`） | 含 | 文章：**不含** | 排错时看「到底提交了什么」 |
| `uploaded_blobs` | **本次运行**上传成功的明细对象数组（含 `path` / `width` / `height` / `byte_size` / `deduplicated`） | 不含 | 文章：**含**（封面若本次上传，也在里面） | 失败时复用、给人看「传了哪几张」 |
| `uploaded_blob_ids` | `uploaded_blobs` 的 id 投影，**只含本次上传的** | 不含 | 文章：含 | 直接拼 `--blob` 重试 |

三条必须记住的推论：

1. **`image_count` ≠ `uploaded_blob_ids.length`**。`moment-post "文案" --blob blob_a --image b.jpg` → `image_count = 2`，`uploaded_blob_ids = ['blob_b']`。断言「传了 2 张图」要用 `image_count`，断言「这次只该上传 1 张」要用 `uploaded_blobs`——**两个断言都得写，写一个都会漏**。
2. **文章的封面不进 `blob_ids`**。服务端自己把 `cover_blob` 并进 `article_images`（`articles.go:455-459`），CLI 重复提交会让「封面」在 `blob_ids` 里出现两次的理解歧义。因此 `article-post` 的 `image_count` 只数**正文插图**；封面单独看 `cover_blob`。注意这与 `article-view` 返回的 `article.images.length` **不相等**（后者含封面，服务端合并过）——两者含义不同，别互相印证。
3. **失败时 `uploaded_blob_ids` 可能非空而 `blob_ids` 尚未产生**：上传成功、建对象失败时只回 `uploaded_blobs` / `uploaded_blob_ids`（§2.2），此时没有任何「最终图数」可言，不要读 `image_count`。

---

### 1.3 公众号 / 站内文章（Articles）

| 命令 | 参数 / flag | 内部 HTTP | 成功输出 | 主要失败码 |
|---|---|---|---|---|
| **`article-post`** | ★`--title <标题>`（1–100 字）<br>正文三选一：`--body <md>` / `--body-file <路径>` / `--body-stdin`（**必填**，1–100000 字）<br>`--summary <摘要>`（≤200 字，留空服务端自动从正文截 80 字）<br>`--cover <图片路径>` 或 `--cover-blob <blob_id>`（二选一）<br>`--image <路径>` 可重复 / `--blob <id>` 可重复<br>`--publish`（**缺省不发布 = 存草稿**） | ① 上传 `--cover` 与每个 `--image`：`POST /api/v1/articles/images`（multipart，字段 `file`）<br>② `POST /api/v1/articles` body `{title,summary,body,cover_blob,publish,blob_ids}` | `{ok:true, mode:'create'｜'edit', status, published, publish_requested, article_id, cover_blob, image_count, blob_ids, uploaded_blobs:[…], uploaded_blob_ids, word_count_hint, next_step}`<br>（字段语义见 §1.2.1：`image_count` 只数**正文插图，不含封面**） | `article_title_invalid` `article_body_empty` `article_too_long` `article_summary_too_long` `too_many_images` `bad_blob` `blob_not_owned` `muted` |
| **`articles`** | `--mine`（含草稿与被下架；缺省只看已发布）<br>`--limit <n>`（默认 20，>50 压回 20）<br>`--before <游标>`（上一页 `next` 原样回传） | `GET /api/v1/articles?mine=1&limit&before` | passthrough `{articles:[…], next, mine}` | `unauthorized` `msg_kek_missing` |
| **`article-view <article_id>`** | — | `GET /api/v1/articles/{id}` | passthrough `{article:{…含 body}}` | `not_found`（草稿/下架/别人的 → 统一 404，服务端刻意不区分） |
| **`article-edit <article_id>`** | 参数集合同 `article-post`（**必须全量提交** title + 正文，服务端是整体覆盖不是 patch） | 同上上传 + `PATCH /api/v1/articles/{id}` | passthrough `{article_id, status:'ok'}` | 同 `article-post` + `article_not_author` `article_not_home` |
| **`article-delete <article_id>`** | — | `DELETE /api/v1/articles/{id}` | passthrough `{article_id, deleted:true}` | `not_found` `article_not_author` `article_not_home` |
| **`article-like <article_id>`** | —（切换语义） | `POST /api/v1/articles/{id}/like` | passthrough `{liked}` | `not_found`（草稿/下架一律 404） |
| **`article-comments <article_id>`** | `--before <RFC3339Nano>`、`--before-id <comment_id>`（两个一起传才能严格续读） | `GET /api/v1/articles/{id}/comments?before&before_id` | passthrough `{comments:[…], comment_count}` | `not_found` |
| **`article-comment <article_id> [文本...]`** | `--text` / `--text-stdin`（1–300 字） | `POST /api/v1/articles/{id}/comments` body `{text}` | passthrough `ArticleCommentView`（含 `can_delete`） | `invalid_comment` `article_not_open`（草稿/下架不收评论）`not_found` `muted` |
| **`article-comment-delete <article_id> <comment_id>`** | — | `DELETE /api/v1/articles/{id}/comments/{comment_id}` | passthrough `{deleted:true}` | `comment_not_found` `forbidden` |
| **`article-takedown <article_id>`** | —（**仅管理员**） | `POST /api/v1/articles/{id}/takedown` body `{"action":"takedown"}` | passthrough `{article_id, status:'taken_down'}` | `not_admin`（403，普通用户必撞）`not_found` |
| **`article-restore <article_id>`** | —（**仅管理员**） | 同上 body `{"action":"restore"}` | passthrough `{article_id, status:'published'}` | 同 |

#### 1.3.1 两对「同名不同义」的字段（同类病：不写清就两边各猜一次）

**① `status` 是三个值，不是两个。**
`POST /articles` 回 `status ∈ {draft, published}`，但 `PATCH /articles/{id}` 固定回 `{"status":"ok"}`（`articles.go:238-240`）——它表示「改成功了」，不表示文章状态。
所以 `article-post` 的输出里同时给了三个字段来消歧，**读的人必须用对**：

| 字段 | 含义 | 什么时候可信 |
|---|---|---|
| `mode` | `create` / `edit` | 恒可信；看到 `edit` 就别把 `status` 当文章状态读 |
| `status` | create 时是 `draft｜published`；edit 时是 `ok` | 只在 `mode === 'create'` 时有「文章状态」含义 |
| `published` | 布尔，「当前是不是发布态」 | **恒可信**，跨 create/edit 都成立；要判断「发出去了没」只认它 |

**② `word_count_hint.runes` ≠ `article.word_count`。**
`article-post` 回的是 `word_count_hint: {runes, limit: 100000}`，`runes` 是**客户端对提交正文的原始字符数**（`[...body].length`，含代码块围栏、含 Markdown 标记）。
而 `article-view` 里 `article.word_count` 是**服务端**用 `countProseRunes` 算的估算值（跳过代码块、剥掉 `](...)` 里的链接地址，`articles.go:755-781`）。
两个数**必然不相等**，也不该相等：一个是「我提交了多少字」，一个是「读者大概要读多少字」。**任何断言都不许拿它们互相印证**；要验证长度上限就用 `word_count_hint.runes`，要展示「约 N 字」就用服务端那个。

为什么不把 takedown/restore 合成一条 `article-takedown --restore`：**这两个动作的后果不对称**（下架会通知所有节点、作者要重新申请）。错误地默认下架是 v0.38.5 已经踩过的坑（`articles.go:298-307` 有整整七行注释在讲这次事故）。两条独立命令 = 打错命令不会误下架。多一行 table 换一个不可逆事故，划算。

---

### 1.4 个人资料与图片工具（可选但建议做，理由在 §7）

| 命令 | 参数 / flag | 内部 HTTP | 成功输出 | 失败码 |
|---|---|---|---|---|
| **`profile-set`** | `--nickname <昵称>`（≤32 字）<br>`--gender 0｜1｜2` 或 `--clear-gender`<br>至少给一个 | `PATCH /api/v1/me/profile` body 只带实际给出的键 | passthrough 脱敏 `accountView` `{id,username,nickname,gender,avatar_object,status,role,is_admin}` | `invalid_nickname` `sensitive_word` `invalid_gender` `no_change`（一个字段都没给） |
| **`avatar-set --image <路径>`** | 单张（头像只能一张），≤10MB | `POST /api/v1/me/avatar`（multipart，字段 `file`） | passthrough `{avatar_object,width:256,height:256}` | `payload_too_large` `unsupported_image_format` `invalid_image` |
| **`image-upload`** | `--scope moment｜article`（★必填，默认 moment）<br>`--image <路径>` 可重复 | 逐张 `POST /api/v1/{moments｜articles}/images` | `{ok:true, scope, blobs:[{path,blob_id,deduplicated,width,height,byte_size}]}` | 同上传 |
| **`image-save <blob_id> <输出路径>`**（P2，可砍） | 输出路径必须不存在，或 `--force` 覆盖 | `GET /api/v1/images/{blob_id}`（二进制，带 Bearer） | `{ok:true, path, bytes, mime}` | `image_expired`(410) `blob_forbidden`(403) `not_found` |

`image-save` 存在的唯一理由：`MomentView.images` 里是 **blob_id 而不是 URL**（`view/types.go:291` 明写「前端按 /images/{blob_id} 带 Bearer 取图」）。也就是说 CLI 光打印 blob_id，AI 看不到图。要真的「看朋友圈」，得能落盘再读。零依赖实现只多 15 行（`fetch` → `arrayBuffer` → `fs.writeFileSync`）。

#### 1.4.1 `image-save` 的路径契约：**只能写在当前工作目录内**，这是护栏不是故障

三个要点，缺一个就会被当成 bug 反复「修」：

1. **契约（与已落地实现一致的措辞）**：`image-save <blob_id> <输出路径>` 的第二个参数，**经归一化后必须落在当前工作目录（cwd）之内**。
   - **推荐且唯一支持的写法是相对路径**（`tmp/图1.jpg`，父目录会自动 `mkdir -p`），或先 `cd` 到目标目录再跑。
   - **cwd 之外的绝对路径一律被拒**（`/tmp/x.jpg`、`/Users/你/x.jpg`）。
   - ⚠️ **cwd 之内的绝对路径实践中会通过**（实现比的是「归一化后是否在 cwd 内」，不是「字符串是否以 `/` 开头」）。所以别把契约描述成「禁止绝对路径」——**护栏的目标是「不允许越出 cwd」**，不是「禁止 `/` 开头」。文档与测试都按「在 cwd 内」这条写，不要按「必须相对」写，否则会写出一个比实现更严、却没人执行的假规矩。
   - `~` 不会由 CLI 展开（展开是 shell 的事）。输出里的 `path` 是 `path.resolve` 后的绝对路径，**不是**你传进去的那串字符串。
2. **这是刻意的护栏，不是实现缺陷**：目的是**防止 AI 把解密后的图片写到用户磁盘上的任意位置**（`/etc`、`~/.ssh`、别人的项目目录）。它的存在理由和「密码只走 stdin」同源——AI 能做的事要被约束在可预期的范围里。**不要为了「方便」把它改成接受任意绝对路径**；也不要因为报错文案看起来像 bug 就去放宽它。
3. **实现要求（不是经验，是硬要求）**：比对前必须用 `fs.realpathSync` 把**两侧都归一化**再比较，否则等价路径会被误拒。已知会踩的两类：① macOS 上 `/var/folders/...`（`os.tmpdir()` 拼出来的写法）与 `/private/var/folders/...`（`process.cwd()` 拿到的写法）是同一个目录的两种写法；② 符号链接目录（`cd` 进软链后 `cwd` 是真实路径，而调用方手里的字符串是软链路径）。
   落地写法：`const cwdReal = realpathLoose(process.cwd())`；对目标路径同样做 `realpathLoose`（**先找到它最深的已存在祖先**做 `fs.realpathSync`，再把不存在的尾段用 `path.join` 接回去——目标文件本身通常还不存在，直接对整条路径 realpath 会抛 `ENOENT`）。然后判断「归一化后的目标 == cwdReal 或以 `cwdReal + path.sep` 开头」。
   ⚠️ 前缀比对**必须带 `path.sep`**：否则 `/a/bc` 会被误判成在 `/a/b` 里，少一个分隔符就是越权。
   ⚠️ **写盘与输出仍然用 `path.resolve` 的原始结果，不要用 realpath 后的路径**——把软链解开会让「我传的路径」和「实际写到的路径」不一致，用户找不到文件。（这一条已由 `74ae876` 落地，改动时别把它改回去。）
   **报错文案必须主动解释这是一条护栏**，否则下一个人只会看到「明明在 cwd 内却被拒」，判定为 bug 然后去删检查。建议文案：`输出路径必须落在当前工作目录内（当前目录 …）。这是防止往磁盘任意位置写文件的限制；先 cd 到目标目录再跑，或用相对路径。`

`profile-set` / `avatar-set` 的理由：用户原话是「AI 号先把头像昵称设置好」——这是发内容之前的前置动作，缺了它 AI 号会顶着一个注册时随手写的昵称去发文章。

---

### 1.5 `cmdHelp()` 新增分组（`dangerous.mjs:769`）

中文分组名，插在「消息」与「实时守护」之间：

```js
朋友圈: [
  'moment-post [文本] [--image 图1 --image 图2] [--blob blob_x] [--private]  ← 发动态，最多 9 图',
  'moments [--author <账号id>] [--limit 20] [--cursor <next_cursor>]',
  'moment-like <动态id>            ← 再点一次就是取消',
  'moment-comment <动态id> <文本>',
  'moment-delete <动态id> | moment-comment-delete <动态id> <评论id>',
],
公众号: [
  'article-post --title <标题> --body-file 文章.md [--summary 摘要] [--cover 封面.jpg] [--image 插图.jpg] [--publish]',
  '                           ← 不加 --publish 就存草稿；最多 30 图；正文支持 Markdown',
  'articles [--mine] [--limit 20] [--before <游标>]  |  article-view <文章id>',
  'article-edit <文章id>（参数同 article-post，整体覆盖）| article-delete <文章id>',
  'article-like <文章id>  |  article-comments <文章id>  |  article-comment <文章id> <文本>',
  'article-comment-delete <文章id> <评论id>  |  article-takedown / article-restore <文章id>（仅管理员）',
],
资料与图片: [
  'profile-set --nickname <昵称> [--gender 0|1|2]  |  avatar-set --image 头像.jpg',
  'image-upload --scope moment|article --image 图1 [--image 图2]   ← 先传图拿 blob_id',
  'image-save <blob_id> <本地路径>       ← 把动态/文章里的图存到本地看',
],
```

`约定` 组补两条：
- `朋友圈图片与文章图片是两套桶，blob_id 不能混用（混用报 403）。`
- `--image / --blob 可以重复写，也可以逗号分隔；顺序固定为「先 --blob 后 --image」。`

**未登录也能 `help`**：`cmdHelp()` 不碰网络，`token_present:false` 时照常输出全量清单——这条要加到 SKILL 第一段，否则 agent 会以为必须先登录才能查用法。

---

## 2. 图片链路设计

### 2.1 单条命令内的顺序

```mermaid
sequenceDiagram
    autonumber
    participant AI as AI / 用户
    participant CLI as dangerous.mjs
    participant FS as 本地文件系统
    participant S as 危险服务器

    AI->>CLI: moment-post "文案" --image a.jpg --image b.jpg
    CLI->>CLI: listOf(multi,'image') → [a.jpg, b.jpg]
    CLI->>CLI: 预检：张数≤9、每个文件≤10MB、文件存在且可读
    Note over CLI: 预检失败 → die()，一次网络请求都不发<br/>（避免孤儿 blob）
    loop 每张图（串行，不并发）
        CLI->>FS: readFileSync(a.jpg)
        CLI->>S: POST /api/v1/moments/images (multipart, 字段 file)
        S-->>CLI: 201 {blob_id, width, height, byte_size} 或 200 {blob_id, deduplicated:true}
    end
    CLI->>S: POST /api/v1/moments {text, blob_ids:[blob_a,blob_b], visibility}
    alt 201 Created
        S-->>CLI: MomentView
        CLI->>AI: {ok:true, uploaded_blobs:[…], moment:{…}}
    else 4xx 业务错误
        S-->>CLI: {error:{code,message}}
        CLI->>AI: {ok:false, error:{…, uploaded_blob_ids:[blob_a,blob_b],<br/>hint:"图片已上传，可用 --blob 复用重试"}}
    else 5xx / 网络失败（retries:0，见 §4.3）
        CLI->>AI: 同上，uploaded_blob_ids 保留
    end
```

**串行上传，不并发**。理由：并发 `Promise.all` 会在 9 张图上同时压 90MB 出口带宽，且任何一张失败后你要决定是否中止其余——串行让「第 3 张失败」这个事件有唯一、可解释的语义（前 2 个 blob 已拿到，第 3 张起未尝试）。

### 2.2 失败处置：孤儿 blob 怎么向用户表达

服务端上传是**独立的、先完成的一步**（`moments.go:320-381` / `articles.go:342-401`），它成功而建对象失败时，那些 blob 就成了**无人引用的孤儿**：

- 不会报错，不会阻塞，**TTL 到期自动回收**（朋友圈图 `MomentImageTTL()`，默认 365 天；文章图更长）。
- 但它们是真实占用的磁盘与配额，重复失败几次就是几十 MB 垃圾。

所以规格强制两件事：

1. **建对象失败时，`die()` 必须带上 `uploaded_blob_ids`** 与可执行的 hint：
   ```json
   {"ok":false,"error":{"message":"发布失败：…","code":"db_unavailable",
    "uploaded_blob_ids":["blob_a","blob_b"],
    "hint":"图片已上传成功（服务端保留 365 天）。重试时用 --blob blob_a --blob blob_b 引用，不必重传。",
    "retryable":true}}
   ```
   这条 hint 把「重试成本 = 重传 20MB」降到「重试成本 = 0」，是本次设计里性价比最高的一个字段。
2. **预检放在最前面**：张数（9 / 30）、单文件 10MB、文件是否存在可读。这三类错误**绝不能**靠服务端返回来发现——那时图已经传上去了。

### 2.3 多图上限：CLI 要不要自己设？

**要，且必须与服务端逐字一致：朋友圈 9、文章 30、单文件 10MB。**

理由不是「保护服务端」（服务端本来就会拒），而是**拒绝的时机**：
- 服务端拒绝 = 图已上传 → 产生孤儿 blob + 浪费用户流量；
- CLI 预检 = 零成本、零副作用、错误文案还能带「你传了 10 张，最多 9 张」。

风险是「服务端改了上限而 CLI 没跟上」→ CLI 说自己超限而服务端其实接受。缓解：**CLI 的预检是「只拒服务端一定会拒的」**，把 9/30 集中在 `BLOB_LIMITS` 一个常量表里，并在注释里写明「与 server/internal/httpapi/moments.go:23 / articles.go:37 保持一致，改服务端要同步改这里」。这一条是唯一允许硬编码服务端常量的地方，且必须可 grep 追到源码。

**文本长度则不预检**（2000 / 500 / 300 / 100 / 200 / 100000 字都不预检）：预检只是省一次往返，却引入「CLI 与服务端上限打架」的风险，而服务端文案已经很清楚了（「朋友圈正文最多 2000 字」）。**图预检保钱，文预检只省事——只做前者。**

---

## 3. 参数解析的边界（本次最容易踩的坑，结论已核实）

### 3.1 现状（读代码，不猜）

`dangerous.mjs:140-152`：

```js
function parseArgs(list) {
  const flags = {};
  const pos = [];
  for (let i = 0; i < list.length; i++) {
    const a = list[i];
    if (a.startsWith('--')) {
      const k = a.slice(2);
      if (i + 1 < list.length && !list[i + 1].startsWith('--')) flags[k] = list[++i];
      else flags[k] = true;
    } else pos.push(a);
  }
  return { flags, pos };
}
```

实测结论：

| 形态 | 结果 |
|---|---|
| `--image a.jpg` | `flags.image = 'a.jpg'` ✅ |
| `--image a.jpg --image b.jpg` | **`flags.image = 'b.jpg'`，a.jpg 被静默丢弃** ❌ 不支持重复 |
| `--private` | `flags.private = true` ✅ |
| `--private yes` | `flags.private = 'yes'`（布尔 flag 后面跟个词会被吃掉）⚠️ |
| `--summary --publish` | `flags.summary = true`（值以 `--` 开头 → 当布尔）⚠️ 想传以 `--` 开头的文本必须用 `--summary=...`… **而这个语法它也不支持** |
| `--text '--开头的话'` | 同上，`flags.text = true`，正文丢失 ❌ |
| `-photo.jpg`（单横线） | 当位置参数 `pos` ⚠️ 文件名以 `-` 开头会有问题 |

所以「九宫格多图」这个需求，现在的解析器**直接不支持**。必须扩展。

### 3.2 扩展方案（零风险版）

**不动 `flags` 的旧语义，额外返回一个 `multi` 映射。** 这是唯一能保证 20 条既有命令行为逐字不变的做法。

```js
function parseArgs(list) {
  const flags = {};
  const pos = [];
  const multi = {};          // 新增：k → 按出现顺序的全部字符串值
  for (let i = 0; i < list.length; i++) {
    const a = list[i];
    if (a.startsWith('--')) {
      const k = a.slice(2);
      const v = (i + 1 < list.length && !list[i + 1].startsWith('--')) ? list[++i] : true;
      flags[k] = v;                                    // 旧语义：最后出现者胜，一字不改
      if (v !== true) (multi[k] || (multi[k] = [])).push(v);
    } else pos.push(a);
  }
  return { flags, pos, multi };
}
```

分派处（`dangerous.mjs:808`、`840-847`）：

```js
const { flags, pos, multi } = parseArgs(argv.slice(1));
...
await fn(flags, pos, multi);   // 既有命令签名 (flags, pos) 多收一个参数不报错，零改动
```

配套读取器（新增，只给新命令用）。
**注意两条分支语义不同**，这段伪代码是修后的事实（旧版对两条分支都 `split(',')`，见 §3.2 末尾的取舍）：

```js
/**
 * 取"可重复"参数：优先 multi（保序），回落到逗号分隔的单值。
 * ① multi 里 ≥ 2 个值 = 用户重复写了 → 逐字使用，**不切逗号**（路径可以含逗号）；
 * ② 只写了一次 = 才按逗号切（兼容写法）。
 * parseArgs 会把每一次 `--key <值>` 都塞进 multi，所以"写了几次"= multi[key].length。
 */
function listFlag(flags, multi, key) {
  if (flags[key] === true) die(`--${key} 缺少值`);
  const values = (multi[key] && multi[key].length) ? multi[key] : [];
  if (values.length > 1) {                       // 重复写：逐字
    return values.map((s) => String(s).trim()).filter(Boolean);
  }
  const single = values.length === 1 ? values[0]
    : (typeof flags[key] === 'string' ? flags[key] : '');
  return String(single).split(',')               // 单值回落：才切
               .map((s) => s.trim())
               .filter(Boolean);
}
```

于是三种写法都成立：
```bash
moment-post "文案" --image a.jpg --image b.jpg     # 推荐（逐字，逗号不切）
moment-post "文案" --image a.jpg,b.jpg             # 兼容（只写一次 → 按逗号切）
moment-post "文案" --image a.jpg --image b.jpg --blob blob_x
```

**取舍（必须写进 SKILL）**：逗号分隔与「路径里含逗号」是同一台机器的两面 —— 逗号只在
**只写一次**时才是分隔符，所以：
- **含逗号的路径用「重复 `--image`」写法**（写两次及以上）：`--image "a,b.jpg" --image other.jpg`
  → `a,b.jpg` 逐字保留、能正常上传，`uploaded_blobs[].path` 原样回显；
- **只写一次的 `--image "a,b.jpg"` 仍会被切成 `a` + `b.jpg`**，报错是
  `图片不存在或不可读：a` —— 那个 `a` 是碎片，不是文件丢了。`invalid_image` 的 `hint` 会把
  这件事和改法直接写明（碎片成因 + 重复写法示例）；
- 手上只有这一张含逗号的图、没有第二张可并列时，最省事的是**先把文件名里的逗号去掉**
  （逗号是保留分隔符，不是路径里能表达的东西）；
- 带空格的路径照旧整体加引号；引号只影响 shell，不改变上面的切分规则；
- `--image` 与 `--blob` 若出现但没有值（`--image --private`）→ 立即 `die('--image 缺少文件名')`，不要静默当布尔。
  （`--blob` 与 `--image` 共用同一个 `listFlag`，两个 key 的切分行为完全一致。）

> **这条取舍为什么这么写**：本文件早期版本在这里承诺「含逗号路径只能用重复写法」，但同节的
> 伪代码对 `multi` 的每个值也做了 `split(',')`，于是重复写法等于没救 —— **散文承诺 vs 伪代码
> 实现不一致**。这个矛盾是 `docs/QA-social-cli-v1.0.md` 实测验出来的（`--image "a,b.png" --image plain.png`
> → `{"code":"invalid_image","message":"图片不存在或不可读：a"}`）。工程师照伪代码实现对、散文错：
> 现在实现与上段伪代码一致，散文也改成了同一件事。

### 3.3 两个必须写进文档的既有陷阱

1. **`--profile` 必须写在命令前面。** `dangerous.mjs:29-32` 用 `process.argv.indexOf('--profile')` 从**原始 argv** 读，`806` 行只在 `argv[0] === '--profile'` 时把它剥掉。写成 `moment-post ... --profile sora` 时：profile 目录**生效**，但 `parseArgs` 会额外塞一个 `flags.profile='sora'` 给子命令（当前无害，未来可能有害）。规格要求：SKILL 所有示例统一 `node "$D" --profile sora moment-post ...`。
2. **值以 `--` 开头一律失败。** Markdown 正文里大量 `---`（分隔线）、`--` 都很常见。所以长文本**必须**走 `--body-file` / `--body-stdin`，`--body` 只用于短样例。这条是硬规定，写进 SKILL 的「公众号」小节。

---

## 4. 错误语义映射与重试策略

### 4.1 业务错误码 → 中文提示（`die()` 的 message）

| 服务端 code | HTTP | CLI 输出文案 | 可重试 | 依据 |
|---|---|---|---|---|
| `empty_moment` | 400 | 朋友圈既没文字也没图片，写点什么或选一张图吧 | ❌ | `moments.go:60` |
| `moment_too_long` | 400 | 朋友圈正文最多 2000 字（当前 N 字） | ❌ | `moments.go:51` |
| `too_many_images` | 400 | 一条朋友圈最多 9 张图 / 一篇文章最多 30 张图（服务端也已预检，正常不会被撞到） | ❌ | `moments.go:481`、`articles.go:517` |
| `invalid_image` | 400 | 图片不存在或已过期：只能引用**你自己**刚刚上传的 blob_id | ❌ | `moments.go:498,504` |
| `payload_too_large` | 413 | 图片超过 10MB，请先压缩或换一张 | ❌ | `media.go:31,47` |
| `unsupported_image_format` | 400 | 图片格式不支持，请换成 JPG／PNG／GIF／WebP | ❌ | `media.go:533` |
| `muted` | 403 | 你已被禁言，暂时无法发布内容（到期时间见 `mute_until`） | ❌ | `moments.go:521` |
| `forbidden` | 403 | 无权操作：这条内容不是你发的 | ❌ | `moments.go:170,304` |
| `unauthorized` | 401 | 未登录或 token 已过期，请重新 `login` | ❌ | `app.go:452` |
| `not_admin` | 403 | 只有管理员能下架/恢复文章 | ❌ | `articles.go:285` |
| `article_not_author` | 403 | 只有作者本人能改/删这篇文章 | ❌ | `articles.go:194` |
| `article_not_home` | 403 | 这篇文章归属别的服务器，请到那台机器上修改 | ❌ | `articles.go:199` |
| `bad_blob` | 400 | 图片不存在、已过期或标识非法，请重新上传 | ❌ | `articles.go:496,511` |
| `blob_not_owned` | 403 | 只能引用**自己上传的文章图片**；朋友圈图与文章图是两套桶，不能混用 | ❌ | `articles.go:507` |
| `article_title_invalid` / `article_body_empty` / `article_too_long` / `article_summary_too_long` | 400 | 标题 1–100 字 / 正文不能为空 / 正文最多 10 万字 / 摘要最多 200 字 | ❌ | `articles.go:430-448` |
| `article_not_open` | 400 | 草稿或被下架的文章不接受新评论 | ❌ | `article_events.go:143` |
| `invalid_comment` | 400 | 评论不能为空 / 朋友圈评论最多 500 字、文章评论最多 300 字 | ❌ | `moments.go:235-241`、`article_events.go:157` |
| `moment_not_found` / `comment_not_found` / `not_found` | 404 | 不存在，或者你没有权限看（服务端刻意不区分，避免泄露「它存在」） | ❌ | `articles.go:102` 注释 |
| `msg_kek_missing` / `msg_cipher_unavailable` | 503 | 服务器的消息加密密钥没配置好，这个功能暂时不可用——找管理员，重试没用 | ❌ **且必须 `retries:0`** | `views.go:258`、`articles.go:644` |
| `db_unavailable` | 503 | 服务器数据库暂时不可用，请稍后重试 | ✅ | `moments.go:97` |
| `rate_limited` | 429 | 操作太频繁，放慢一点 | ✅（人工） | 现有限流 |
| `network_error` | — | 网络请求失败：…（检查 `status` 里的 `base` 是否可达） | ✅ | `dangerous.mjs:113` |
| `bad_request` | 400 | 请求体格式错误（正文太长被 1 MiB 请求体上限截断时也会落到这里，见下） | ❌ | `app.go:548-552` |

**1 MiB 请求体陷阱**（`app.go:549` `http.MaxBytesReader(w, r.Body, 1<<20)`）：正文上限名义是 10 万字，但**真正卡人的是 1 MiB 原始请求体**。10 万汉字 ≈ 300 KB，安全；但如果正文里堆了大量 emoji（4 字节/字）或需要 JSON 转义的字符（`"` `\` 各占 2 字节），有可能撞到 1 MiB 而收到 `bad_request`／「请求体格式错误」这种看不懂的错。
规格要求：`article-post` 发送前用 `Buffer.byteLength(JSON.stringify(payload))` 粗估，> 900 KB 时 `die('正文太大：序列化后超过 900KB（服务端请求体硬上限 1MB，含 JSON 转义）。请拆分或另存为草稿。')`。**不预检字符数，只预检字节数**——因为字节数才是真约束。

### 4.2 上传图片失败会不会产生重复 blob？

**不会。** 服务端在写盘前先按内容寻址去重：`digest = SHA256(decoded.Original)` → `ProbeImageBlobBySHA256(digest, ownerID, conversationKey)`，命中就返回既有 `blob_id` 且 `deduplicated:true`（`moments.go:342-346`、`articles.go:364-368`）。

由此推出三条结论：

1. **同一张图重复上传（不管是因为重试还是用户手抖）结果稳定 = 同一个 blob_id**，不会堆积副本。
2. 去重键是 `(owner_id, conversation_key, sha256)` 三元组 → **朋友圈桶和文章桶各自去重，同一张图会存两份**（加密 AAD 也不同）。这是服务端既定行为，CLI 不要试图「跨桶复用」，也解释不了——直接在 SKILL 写清「同一张图发朋友圈和发文章会各存一份」。
3. 网络超时后重试也是安全的（服务端已提交 → probe 命中 → 返回原 id）。

**但 stail 有代价**：重传 10 MB × 5 次很贵。所以上传的 `retries` 设为 **1**（共 2 次），不是默认的 4。

### 4.3 重试矩阵（本次必须落地的一条硬规则）

现有 `api()` 对**所有 5xx 重试 4 次**（`dangerous.mjs:102,125`）。对只读接口没问题，但对下面四类**没有幂等键**的写操作是危险的：

- `POST /moments` 重试 → 可能发出**两条一模一样的动态**（第一次其实成功了，只是响应丢了）；
- `POST /articles` 重试 → **两篇文章、两个 article_id**，作者会看到重复稿；
- `POST /{id}/like` 重试 → 切换两次 = **白点了一下**（用户以为点了，实际没点）；
- `POST /{id}/comments` 重试 → **重复评论**（用户会在文章下面看到自己说了两遍）。

对比：`POST /messages` 之所以能安全重试，是因为它带 `client_msg_id` 幂等键（`dangerous.mjs:579`）。**朋友圈/文章/点赞/评论都没有这个键，服务端也不打算加（本轮不改 Go）。**

| 操作 | `retries` | 理由 |
|---|---|---|
| 所有 `GET`（moments / articles / comments / image） | 4（沿用默认） | 只读，安全 |
| `DELETE`（动态、评论、文章） | 4 | 幂等（软删，删两次结果相同） |
| `PATCH /articles/{id}`、`PATCH /me/profile` | 4 | 整体覆盖，幂等 |
| `POST /moments`、`POST /articles` | **0** | 无幂等键，重试=重复发帖 |
| `POST /{id}/like`（两种） | **0** | 切换语义，重试=反向操作 |
| `POST /{id}/comments`（两种） | **0** | 无幂等键，重试=重复评论 |
| `POST /{id}/takedown`（takedown/restore） | **0** | 状态机虽幂等，但这是管理动作，失败要让人看见 |
| multipart 上传（4 个端点） | **1** | 服务端按 SHA256 去重，重试安全；但 10MB×5 太重 |
| `msg_kek_missing` / `msg_cipher_unavailable` | **0** | 配置问题，重试必失败，白等 5 秒 |

`retries:0` 时把 `retryable:false` 写进错误体，并给一句人话 hint：
> `可能是网络抖动。重发前先 moments / articles 看一眼是不是已经发出去了——这类接口没有幂等键，重复提交会真的发出两条。`

实现方式：新增一个薄包装，把「这个调用允不允许自动重试」变成显式参数，不靠调用方记住：

```js
/** 写操作统一走这里：显式声明 retries，避免有人忘了传就用默认 4 次。 */
function apiWrite(method, p, body) { return api(method, p, body, { retries: 0 }); }
function apiIdempotent(method, p, body) { return api(method, p, body, { retries: 4 }); }
```

### 4.3.1 本节是**验收项**，不是「建议」

这张表是本次设计里最值钱的一条结论，因此它必须由测试守住，而不是靠后来的人读文档时点头。

**为什么不能照抄消息那套重试策略**：`POST /messages` 敢重试 4 次，是因为它带 `client_msg_id` 幂等键（`dangerous.mjs:579`），服务端按它去重，重发同一句只会落一条。而下面四类操作**服务端没有对应的幂等键，本轮也不改 Go**，所以「重试一次」不是「多一次尝试」，而是**真的多做一次业务动作**：

| 操作 | 重试一次的真实后果 |
|---|---|
| `POST /moments`（发动态） | 好友的时间线里出现**两条一模一样的动态**，作者自己都分不清哪条是重试出来的 |
| `POST /articles`（发文章） | **两篇文章、两个 `article_id`**；发布档还会向所有节点各推一遍、给全站在线用户各弹一次通知 |
| `POST /{id}/like`（点赞） | 它是**切换**语义，切两次 = **白点了一下**。用户看到「点了」，实际回到未点赞 |
| `POST /{id}/comments`（评论） | 同一句话在评论区**出现两遍**，作者会收到两条点赞/评论通知 |

**已由 `scripts/e2e-social.mjs` 覆盖（谁改回 `retries:4` 就会红）**，具体三条断言：

- `moment-post 建对象失败：错误里带 uploaded_blob_ids，且 retries:0 只发一次` —— 假服务器对 `POST /api/v1/moments` 注入 503，断言该路径的**请求计数 == 1**（`eq(posts.length, 1, '这些接口没有幂等键，retries 必须是 0（只能发一次）')`）。改回 4 次 → 计数变 5 → 红。
- `article-like` / `moment-like` —— 断言 `like` 路径只被打过 **1 次**（切换语义下重试等于反向操作）。
- `article-takedown` —— 断言 `/takedown` 只被打过 **1 次**（管理动作失败要让人看见，不能自动重试）。

配套还有两条守住「预检先于联网」的断言（同属这一族，一起看）：`moment-post 10 张图` 与 `article-post 超长正文` 用例里都断言 **`state.requests.length === 0`** —— 即预检失败时服务器**一次请求都没收到**，这从背面证明了「不会因为重试/预检顺序产生孤儿 blob」。

> 给未来的改动者一句话：**如果你想把某个 `retries:0` 改大，先去 `e2e-social.mjs` 把那三条计数断言改掉，并在这里写清「为什么这次重试是安全的」——比如服务端加了幂等键。改不动测试，就说明当前不应该改。**

---

## 5. `SKILL.md` 改写方案

### 5.1 frontmatter `description`（完整新文本，直接替换 `SKILL.md:3-9`）

```yaml
description: |
  「危险」(Dangerous) 私有 IM 的 AI 操作接口：聊天 + 朋友圈 + 公众号（站内长文）。
  当用户希望 AI 通过这台**自己搭的**聊天服务器发布内容或与人交流时使用：
  申请/登录 AI 账号、加好友、接受群邀请进群、建群、看未读、回消息、常驻监听自动回话；
  发朋友圈（九宫格多图 / 纯文字 / 仅自己可见）、刷朋友圈时间线、点赞、评论、删；
  写公众号长文（Markdown）、存草稿或直接发布、封面与正文插图、看文章列表与单篇、
  点赞、评论、下架；设置 AI 号自己的昵称与头像。

  ⚠️ 路由消歧（先判断这一条，否则会发到错的地方）：
  这里说的「公众号」= **危险服务器内置的公众号（Articles）模块**，是这套自建 IM 里的
  一个栏目，内容只存在用户自己的危险服务器上。它**不是微信公众号平台**：没有微信粉丝、
  不能群发到微信、没有模板消息、没有草稿箱同步。
  如果用户说的是「微信公众号／公众号平台／群发图文／粉丝／素材库／同步到微信」，
  那是另一个 skill（yanxu-publisher），**不要用本 skill**。
  「朋友圈」同理，指危险 App 里的动态流，不会同步到微信朋友圈。

  触发词：危险、Dangerous、聊天服务器、IM、群聊、群里、加好友、群邀请、未读消息、
  回复消息、看看有没有新消息、让 AI 和我聊天、AI 进群、AI 回话；
  朋友圈、发朋友圈、发条动态、发个九宫格、刷朋友圈、朋友圈点赞、朋友圈评论；
  公众号、写文章、发文章、发长文、存草稿、发布文章、文章列表、文章评论、
  危险里的公众号、在危险发公众号、站内文章；改昵称、设置头像。
  即使用户没说出「危险」二字，只要上下文是「用户自己搭的这台 IM 服务器」，也应加载本 skill。
```

`metadata` 段保持不变（`emoji: '💬'`、`allowed_domains: [dangerous.vip.cpolar.cn]`）；`credentials_usage` 里补一句：
> 朋友圈与文章图片同样只发往这台服务器；上传走 multipart 的 `file` 字段，不额外传递任何口令或密钥（服务端自己持有加密密钥，客户端不做加密）。

### 5.2 正文要新增 / 修改的节

| 动作 | 小节标题 | 必须讲清什么 |
|---|---|---|
| 新增 | **`十一、朋友圈：发一条动态`** | `moment-post` 的三种正文来源；`--image` 可重复（含逗号分隔「只在只写一次时生效」与「含逗号路径要用重复写法（写两次及以上），逐字不切」）；**顺序固定「先 --blob 后 --image」**；`--private`；正文 2000 字、9 图、单图 10MB；**"朋友圈图和文章图不能混用"**；失败时看 `uploaded_blob_ids` 用 `--blob` 重试；看评论只能靠 `moments`（没有独立评论接口） |
| 新增 | **`十二、公众号：写一篇长文`** | **默认存草稿，`--publish` 才发布**（并解释这是刻意的不对称：发布不可撤，草稿可改）；长文必须走 `--body-file` / `--body-stdin`（因为值以 `--` 开头会被解析器当布尔）；1 MiB 请求体上限与 900KB 预检；`--cover` vs `--cover-blob`；`article-edit` 是**整体覆盖**不是增量；`article-view` 会把浏览数 +1；`article-takedown/restore` 只有管理员，普通用户会 403；编辑只在自己这台服务器（`article_not_home`） |
| 新增 | **`十三、图片链路与失败处置`** | 一条 mermaid 顺序图（可抄本文 §2.1）；「先传图拿 blob_id 再建对象」；孤儿 blob 的语义（TTL 365 天自动回收，不报错但占空间）；预检做什么、不做什么（图预检保钱、文预检只省事）；重复上传同一张图会命中服务端 SHA256 去重（`deduplicated:true`） |
| 新增 | **`十四、社交内容的礼仪与边界`** | 不冒充真人（保持 `[AI]` 昵称）；发布前把文案给用户看一眼再发；不主动刷朋友圈、不批量点赞；评论一条说完，不连发；不擅自把用户的东西设成 `--private` 或公开；敏感词由服务端替换，**不要告诉用户"我帮你规避了"**；不把别人的动态/文章正文抄进日志或第三方 |
| 修改 | **`二、凭据铁律`** | 补：**未登录也能 `help`**（`cmdHelp` 不联网），所以「先看用法」不需要凭据；新增命令同样不打印 token |
| 修改 | **`四、命令速查`** | 表里加 3 行（朋友圈 / 公众号 / 资料与图片），指向新小节 |
| 修改 | **`八、排障`** | 表里加：`403 blob_not_owned`（混用了两套桶）、`400 article_not_open`（草稿不能评论）、`403 not_admin`（下架要管理员）、`503 msg_kek_missing`（服务器密钥没配，重试无用）、`400 bad_request`＋长正文（1 MiB 上限）、`404 not_found`（草稿/下架/别人的文章统一 404，不是 bug） |
| 修改 | **`十、源码与回滚`** | 补一句新增验收脚本 `scripts/e2e-social.mjs`（本地假服务器，不需要账号/ssh，`node scripts/e2e-social.mjs` 即可跑） |

---

## 6. 任务列表（按依赖顺序，5 个任务）

> **关于「每个任务至少 3 个文件」**：本仓库的 CLI 是**单文件 848 行**（`dangerous.mjs`），这是既有事实，硬拆成多文件会破坏 `install.sh` 的 `cp -R scripts/.` 与用户的 `D=.../dangerous.mjs` 别名习惯。所以这里按**文件内的功能模块**分组，并如实标注每任务触及的文件数（1–3）。这是对规则的显式偏离，理由在此，不编造文件凑数。

> **并行性警告（给主理人）**：T02/T03/T04 都改同一个 `dangerous.mjs`，**不能并行**（多人同时 Edit 同文件会互相覆盖）。本流水线必须**串行**。若有多名工程师，正确分工是「一人改 CLI（T01→T02→T03→T04 串行）、另一人独立写 `e2e-social.mjs` 的假服务器、第三人写 SKILL.md」——**按文件分，不按任务分**。

| ID | 任务 | 触及文件 | 依赖 | 优先级 |
|---|---|---|---|---|
| **T01** | **CLI 基础设施**：① `parseArgs` 增加 `multi` 返回（保序）与 `listFlag()` 读取器，分派处透传第三参数；② 新增 `apiWrite()`/`apiIdempotent()` 两个包装，把 `retries` 变成显式声明；③ 新增 `uploadBlob(scope, filePath)`（`FormData` + `Blob`，**不手写 Content-Type**，`retries:1`）；④ 新增 `BLOB_LIMITS = {moment:9, article:30, bytes:10<<20}` 与 `precheckImages()`；⑤ 新增 `describeError(code)` 错误码→中文映射表；⑥ `cmdHelp()` 加三组中文分组骨架；⑦ 新建 `scripts/e2e-social.mjs`（零依赖假服务器骨架 + `/api/v1/moments*` 两条断言，先把 `parseArgs` 多值行为测住） | `dangerous.mjs`、`scripts/e2e-social.mjs` | — | P0 |
| **T02** | **朋友圈 6 条命令**：`moment-post`（上传+创建编排、失败带 `uploaded_blob_ids`）、`moments`、`moment-like`、`moment-comment`、`moment-delete`、`moment-comment-delete`；注册进 `table`；help 分组补全；e2e 补 6 条用例（纯文字 / 带图 / 私密 / 点赞两次归零 / 评论 / 删评论） | `dangerous.mjs`、`scripts/e2e-social.mjs` | T01 | P0 |
| **T03** | **公众号 10 条命令**：`article-post`（含 `--body-file`/`--body-stdin`、900KB 预检、封面双写法、草稿默认）、`articles`、`article-view`、`article-edit`、`article-delete`、`article-like`、`article-comments`、`article-comment`、`article-comment-delete`、`article-takedown` / `article-restore`；注册 `table`；help 分组补全；e2e 补用例（草稿 / 发布 / 封面+插图 / 列表分页游标原样回传 / 评论 / 点赞 / 非管理员下架得 403 / 草稿评论得 400） | `dangerous.mjs`、`scripts/e2e-social.mjs` | T01 | P0 |
| **T04** | **资料与图片工具**：`profile-set`、`avatar-set`、`image-upload`；`image-save`（P2，可砍）；help 分组补全；e2e 补用例（改名 → `/me` 复查、头像上传、`image-upload` 返回 blob_ids、`image-save` 落盘字节数一致） | `dangerous.mjs`、`scripts/e2e-social.mjs` | T01 | P1 |
| **T05** | **SKILL.md 改写 + 全量验收 + 安装副本同步**：按 §5 替换 `description`、新增 §十一～十四、修改 §二/§四/§八/§十；跑 `node scripts/e2e-social.mjs` 全绿；`bash install.sh` 后对安装副本 `~/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs` 复跑一次 `help`，确认三组新命令出现（安装副本比源码少一个 md，属已知差异，不改） | `SKILL.md`、`scripts/e2e-social.mjs`、`install.sh`（只验证不改） | T02, T03, T04 | P0 |

**为什么 T01 里就要写 e2e 骨架**：本机 `token_present: false`，没有可用账号，所有验收只能靠假服务器。假服务器必须在第一条命令落地前就存在，否则 T02 的工程师无从证明自己写对了——「先有度量，再有实现」。

**e2e-social.mjs 的形状**（给工程师定死，避免写成一次性脚本）：
- 零依赖，`node:http` 起一个 `127.0.0.1:<随机端口>`（`listen(0)` 拿 `server.address().port`）；
- 用 `DANGEROUS_AI_HOME=$(mktemp -d)` 完全隔离状态目录，写 `config.json`（`base` 指向假服务器）+ `token`（假串）；
- 断言方式：`spawnSync(node, [CLI, ...])` → `JSON.parse(stdout)` → 逐字段断言，**不 grep 字符串**（JSON 才是契约）；
- 每条用例一个 `assert(name, fn)`，末尾打印 `N PASS / M FAIL` 并 `exit(FAILS?1:0)`；
- 假服务器要实现并校验：`file` 字段名（不是 `image`）、`blob_ids` 数组、`visibility` 取值、`action` body、`before` 游标原样透传；
- 无副作用、可重复跑、不需要账号/不需要 ssh/不需要联网。

---

## 7. 为什么「个人资料」值得做（一句话版）

用户原话要的是「AI 号先把头像昵称设置好，再发内容」。`profile-set` + `avatar-set` 合计不到 40 行，却决定了 AI 号在朋友圈/文章列表里显示成什么样子——**没有它们，前 20 条命令产出的内容都挂在一个注册时随手写的昵称下**。头像上传走明文管线（不经过 `requireMsgCipher`，`media.go:57-61`），所以连「服务器没配密钥」都不影响它，是最稳的一条命令。

---

## 8. 待明确事项（请主理人拍板，我不自己定）

| # | 问题 | 我的倾向 | 影响面 |
|---|---|---|---|
| **Q1** | **文案谁写？** 用户说「在危险中发公众号」，是让 AI 直接生成全文，还是 AI 只做「用户给要点 → 帮我写成文章」？朋友圈同理。 | 默认**只搬运+润色**，不替用户创作；`article-post` 缺 `--body` 时明确 `die('请提供正文：--body-file / --body-stdin')`，**不自动编内容**。理由：内容一旦发布是全网可见且不可撤，AI 幻觉发出去收不回来。 | 决定 `article-post` 是否要内置「自动生成正文」分支；决定 SKILL §十四 的语气 |
| **Q2** | **朋友圈默认可见性**：好友可见（`friends`）还是仅自己（`private`）？ | 跟 App 一致默认 `friends`，`--private` 显式降级。但如果用户对「AI 发东西给好友看」敏感，改成**默认 `private`** 更安全（发错了只有自己看见）。这条是安全 vs 顺手的取舍，得你定。 | `moment-post` 的默认值、SKILL 示例 |
| **Q3** | **文章默认 `publish` 还是草稿？** | **默认草稿**（不加 `--publish` 就不发布）。发布不可逆（会推给所有节点、通知全站在线用户），草稿可改可删。 | `article-post` 默认值 + SKILL 主示例 |
| **Q4** | **`image-save` 要不要做？** 它会把服务器上的图片解密后写到用户本地磁盘。 | 做，但默认路径限定在**当前工作目录**，且不加 `--force` 不覆盖已有文件。若你认为「AI 不该往用户磁盘写文件」，砍掉这条（T04 降为 2 条命令）。 | T04 工作量、SKILL §十三 |
| **Q5** | **版本与 CHANGELOG 是否随这轮更新？** `VERSION` 是 `v0.41.0`，`CHANGELOG.md` 373 KB，仓库习惯是每次改动都记。 | 本轮是 skill 侧改动（不动 Go），建议记入 CHANGELOG 的 `skill` 分区并保持 `VERSION` 不变（下一版再统一 bump）。需要你确认仓库的发布节奏。 | T05 收尾是否要加一条 CHANGELOG 条目 |

---

## 附录 A：服务端事实核对（工程师可直接按行号自查）

| 事实 | 位置 |
|---|---|
| 朋友圈正文 2000 / 9 图 / 评论 500 字 | `server/internal/httpapi/moments.go:21-25` |
| `too_many_images` | `moments.go:481-485` |
| `empty_moment` | `moments.go:60-63` |
| `moment_too_long` | `moments.go:51-55` |
| 可见性只认 `private`，其余归 `friends` | `moments.go:68-71`；常量 `store/moments.go:21-22` |
| 列表 `before` 是数字游标 / `has_more`+`next_cursor` | `moments.go:131-159` |
| 图片上传（`m:<author_id>` 桶、SHA256 去重） | `moments.go:320-381` |
| 点赞是**切换** | `moments.go:182-211` |
| 朋友圈评论无独立 GET | `view/types.go:292-303`（评论嵌在 MomentView） |
| 文章标题 100 / 摘要 200 / 正文 100000 / 30 图 / 默认页 20 | `articles.go:33-42` |
| 文章 `publish:false` → `ArticleDraft` | `articles.go:154-160` |
| 文章列表 `before` = `<RFC3339Nano>\|<id>` | `store/articles.go:295-303` |
| 文章 `next` 字段名 | `articles.go:82-84` |
| `blob_not_owned`（两套桶不能混用） | `articles.go:506-508` |
| `bad_blob` | `articles.go:496,511` |
| `article_not_home`（副本节点不能改） | `articles.go:199,263` |
| takedown **仅管理员** + 必须带 `action` | `articles.go:284-313` |
| `article_not_open`（草稿/下架不收评论） | `article_events.go:139-145` |
| 文章评论 300 字、一页 200 条、`before`+`before_id` | `article_events.go:29,36,72-107` |
| 详情 +1 浏览（仅已发布） | `articles.go:111-113` |
| multipart 字段名必须是 `file` | `media.go:37-43` |
| 10MB 上限 / `payload_too_large` | `media.go:22,31,47` |
| `unsupported_image_format` | `media.go:533-537` |
| `requireMsgCipher` → `msg_kek_missing` 503 | `views.go:254-260` |
| `decodeJSON` 请求体 1 MiB | `app.go:548-552` |
| 错误体形状 `{error:{code,message}}` | `app.go:536-538` |
| `PATCH /me/profile` 只接受 `nickname`(≤32)/`gender`(0\|1\|2\|null) | `profile.go:31-90` |
| 头像明文、256px JPEG、字段 `file` | `media.go:57-118` |
| `/me` 返回 `accountView` + `must_change_password` | `auth.go:356-368`；`accountView` = `app.go:418-427` |
| 路由清单（朋友圈 / 文章 / 资料） | `app.go:284-295, 300-317, 205-208, 318` |
| CLI `api()` 默认 5xx 重试 4 次 | `skills/dangerous-im/scripts/dangerous.mjs:100-129` |
| CLI `parseArgs` 单值覆盖 | `dangerous.mjs:140-152` |
| CLI `table` / `cmdHelp` | `dangerous.mjs:810-838` / `769-798` |
