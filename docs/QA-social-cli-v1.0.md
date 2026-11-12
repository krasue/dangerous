# 社交 CLI v1.0 · QA 验收报告

> 验收人：严过关（QA）｜任务来源：主理人 A–E 五组共 32 项清单
> 本报告只报问题，**未修改任何他人文件**（`dangerous.mjs` / `SKILL.md` / `e2e-social.mjs` / `docs/CLI-social-v1.0.md` / `CHANGELOG.md` / `install.sh` 均未动）。

---

## 一、结论

**有条件通过 → v3 复测后转为「通过（附 2 项非阻塞残留）」。**

> **v2 复测（2026-11-12 21:52，HEAD `87e3443`）**：原「失败项 2（路由歧义）」已由 `3618505` 重写消歧、`87e3443` 补 Step 0 修复，**复测通过**；`sora` 身份两种调用方式均真通。详见 §八 8.1–8.7。
>
> **v3 复测（2026-11-12 22:0x）**：原「失败项 1（`--image` 逗号路径）」已由 `93bd6a8` 修复，**复测通过**（含逗号路径经重复写法现在真的能上传，报错文案也改成会解释逗号切分）。`e2e-social.mjs` 随之由 34 条增至 **37 条**（`37 PASS / 0 FAIL`）。详见 §八 8.8。
>
> **故 32/32 项全部通过，✗ 归零。** 仅余 2 项**不在原清单内**的非阻塞残留（见 §八 8.8.3）：① 只有**单张**含逗号图时仍无处可重复（有诚实报错，但给的建议对单图不适用）；② `SKILL.md` 第 9 行「本机有三家」未点名 `mp-draft-push`。

21 条社交命令、`retries:0` 重试矩阵、`image-save` 越界护栏、凭据不外泄、老命令零回归、安装副本可用——**全部实测通过**，且通过的是我另写的一套假服务器（不是复用工程师的 `e2e-social.mjs`）。

两个原有缺陷的最终状态：

1. ~~**【文档 ↔ 实现不一致】** `--image` 含逗号路径~~ → **已修复**（`93bd6a8`）。`listFlag` 现在分支处理：`values.length > 1`（重复写法）**逐字保留不切逗号**，只有单值回落才 split。实测 `--image "a,b.png" --image plain.png` 已通过预检。残留见 §八 8.8.3。
2. ~~**【产品缺陷】路由三路歧义**~~ → **已修复**（`3618505` + `87e3443`）。裸「公众号」降级为条件触发、③ 明写「零上下文不要用本 skill」、Step 0 防盲目 bootstrap。复测两个验收输入均正确。残留见 §八 8.8.3。

---

## 二、环境（结论只在这个指纹下成立）

| 项 | 值 |
|---|---|
| 最终复验时间 | `Thu Nov 12 21:16:29 CST 2026`；定稿前二次核对 `21:18:03 CST 2026` |
| **代码基线（分部）** | **v1 验收：`3f14c60`**（§一–§七 的数字出自这里）｜**v2/v3 复验：`87e3443`**（§八 的数字出自这里，`93bd6a8` 在其上游） |
| 报告提交后的 HEAD | 在本报告之上只会多出 **docs-only** 的提交（`e10d9bd` 及后续修订）。**自证方法**：`git log --oneline 3f14c60..HEAD -- skills/dangerous-im/` 应为**空** |
| 工作区 | 干净（`git status --short` 为空） |
| Node | `v22.22.2` |
| 受测服务器 | `https://<N0_PUBLIC_HOST>`，`health.version = v0.41.0`，`database = up` |
| 本机凭据 | `token_present: false`（无可用账号，`~/.config/dangerous-ai/token` 不存在） |

**「代码基线」与「当前 HEAD」必须分开看**，这也是本仓库最容易出错的地方——本报告自己就制造了一次 HEAD 位移：
- `3f14c60` 是我**实际跑测试时**的代码状态，本报告所有数字都出在这个状态上；
- `e10d9bd` 是我提交本报告后的 HEAD，**它只多了一份 markdown**。

已用 `git diff --stat 3f14c60..HEAD -- skills/dangerous-im/` 核对：**输出为空，即 `skills/` 下一行代码都没变**。所以「报告写在 e10d9bd 上、结论出在 3f14c60 上」不构成失效。若将来有人在此之后又改了 `skills/`，本报告即需重跑。

关键文件各自的最后改动点（用于判断「我读的是不是旧文件」）：

| 文件 | 最后改它的提交 | 时间 | 内容 |
|---|---|---|---|
| `scripts/e2e-social.mjs` | `93bd6a8` | 2026-11-12 21:25:39 | 34 → **37 条**（逗号路径修复连带加断言）。v1 验收时为 `3f14c60` 的 34 条 |
| `scripts/dangerous.mjs` | `479296a` | 2026-11-12 21:01:08 | `cmdImageSave` 提示语 +7/−4，**无行为变更** |
| `SKILL.md` | `cfd316b` | 2026-11-12 21:00:25 | image-save 契约改写为「拦越出 cwd，不是绝对路径」 |

⚠️ **HEAD 在我验收期间漂移过两次，必须记录**：开工时 `21:00:17` 是 `ad77a7d`（且 `SKILL.md` 有未提交改动），随后 `21:00:25` / `21:01:08` / `21:01:40` 连落 3 个提交（`cfd316b` / `479296a` / `3f14c60`）。我在 `ad77a7d` 上跑过一轮，发现后在 **`3f14c60` 上全量重跑**，本报告所有数字均取自 `3f14c60`。

**`dangerous.mjs` 这一小时内被改了四次，且每次都集中在同一块区域**（`cmdImageSave` 的路径校验与提示语）。因此本文凡是描述 `image-save` 行为的地方，都以 `3f14c60` 的代码为准；若与更早的观察不一致，是**版本不同**，不是实现自相矛盾。

**失败项已在最新代码上二次复现**（`21:18:03`，HEAD `e10d9bd`，代码 = `3f14c60`，`skills/` 零改动）：
- `e2e-social.mjs` → 仍为 **`PASS 34 / FAIL 0 / PENDING 0`**
- 失败项 1（逗号路径）→ 仍返回 `{"message":"图片不存在或不可读：a","code":"invalid_image"}`，`exit 1`

即：两个失败项都不是「旧版本的观察」。

---

## 三、逐项结果表

图例：`✓` 通过｜`✗` 失败｜`未测` 附原因

### A. 先看它真能跑（不自嗨）

| # | 验收项 | 结果 | 证据 |
|---|---|---|---|
| 1 | `node --check` 两个脚本 | ✓ | 均输出 `CHECK_*_OK`，无告警 |
| 2 | `node scripts/e2e-social.mjs` 全绿 | ✓ | **`PASS 34 / FAIL 0 / PENDING 0`**（`ad77a7d` 时为 33/0/0，HEAD 加了 1 条软链归一化用例） |
| 3 | 无 token 时 `help` 正常输出 JSON + 三组新命令 | ✓ | `exit=0`，`ok:true`，`朋友圈`/`公众号`/`资料与图片` 三键齐全；21 条命令逐条出现在 help 文本里 |
| 4 | 真服务器未登录探针 | ✓ | 见下 |

**A4 明细**（用 `DANGEROUS_AI_HOME=$(mktemp -d)` 完全隔离，未触碰正式配置）：

| 探针 | 退出码 | 实际输出 |
|---|---|---|
| `whoami`（无 token） | 1 | `{"ok":false,"error":{"message":"缺少认证令牌","status":401,"code":"unauthorized",...}}` |
| `moments`（假 token） | 1 | `{"ok":false,"error":{"message":"未登录或 token 已过期，请重新 login","code":"unauthorized","status":401,"retryable":false}}` |
| `articles --mine`（假 token） | 1 | 同上 |
| `profile-set --nickname`（假 token） | 1 | 同上 |

→ 均为**合法 JSON**、**中文文案**、**无 HTML**、**无超时**、**无 `JSON.parse` 崩溃**，说明 URL 拼装 / Bearer 头 / 错误解析确实接到了活服务器。
→ 未出现公网隧道抖动，无需重试。

> 低优先级观察（**不算缺陷**）：`whoami` 走的是老命令的裸 `api()`，文案是服务端原文「缺少认证令牌」；新命令走 `dieSocial()` → 「未登录或 token 已过期，请重新 login」。两条中文都读得懂，只是不统一。要不要统一由主理人定，不建议为此改老命令。

### B. 对着契约查（`docs/CLI-social-v1.0.md`）

| # | 验收项 | 结果 | 证据 |
|---|---|---|---|
| 5 | 21 条命令一条不多一条不少、名字逐字对得上 | ✓ | 见下（**行为性**验证，不是 grep 源码） |
| 6 | `moment-comments` 不存在，且文档解释为什么不做 | ✓ | `moment-comments m1` → `{"error":{"message":"未知命令：moment-comments（执行 help 查看全部命令）"}}`；解释在 `SKILL.md:411`（「评论嵌在 `MomentView.comments`，服务端没有独立 GET」）+ 契约 §1.2 第 59 行 |
| 7 | `image_count` = `blob_ids.length`（含 `--blob`）；文章不含封面 | ✓ | 见下 |
| 8 | `retries:0` 六类写操作只打一次 | ✓ | 见下 |
| 9 | multipart 字段名必须是 `file` | ✓ | 抓到的原始 body 含 `name="file"`，不含 `name="image"`；`Content-Type: multipart/form-data; boundary=...` 由 fetch 生成（未手写） |
| 10 | 两套图片桶不混用 | ✓ | 见下 |

**#5 做法**：不信任 help 文本，逐个命令**真跑**，断言「不被判为未知命令 + 缺参数时退出码 1 + 输出合法 JSON + 无堆栈」。21 条全部识别成功；`moments` / `articles` 无参数是合法调用（走缺省列表，`exit 0`），不计入「缺参数报错」。

**#7 实测**（三个断言都写，因为契约说「写一个都会漏」）：

| 场景 | `image_count` | `blob_ids` | `uploaded_blob_ids` |
|---|---|---|---|
| `moment-post "文案" --blob blob_a --image b.png` | **2** ✓ | `["blob_a","blob_mom_1"]` ✓ | `["blob_mom_1"]`（只 1 个）✓ |
| `article-post --cover c.png --image i.png` | **1** ✓（不含封面） | `["blob_art_2"]` ✓ | `["blob_art_1","blob_art_2"]`（含封面）✓ |
| `article-post --cover-blob blob_c --blob blob_x` | **1** ✓ | `["blob_x"]` ✓ | `[]` ✓；请求体 `cover_blob="blob_c"` ✓ |

**#8 实测**（服务端注入 500，数该路径被打了几次）：

| 写操作 | 期望 | 实际 | 额外断言 |
|---|---|---|---|
| `POST /moments` | 1 | **1** ✓ | `retryable:false` + 「重发前先看一眼」hint ✓ |
| `POST /articles` | 1 | **1** ✓ | 同上 ✓ |
| `moment-like` | 1 | **1** ✓ | ✓ |
| `article-like` | 1 | **1** ✓ | ✓ |
| `moment-comment` | 1 | **1** ✓ | ✓ |
| `article-comment` | 1 | **1** ✓ | ✓ |
| `article-takedown` | 1 | **1** ✓ | ✓ |
| **对照组** `GET /moments` | 5（4 次重试） | **5** ✓ | 只读接口未被误伤 |
| **对照组** `DELETE /moments/x` | 5 | **5** ✓ | 软删幂等，允许重试 |

**#10 实测**：`moment-post --image` → `POST /api/v1/moments/images` 命中 1 次、`/articles/images` 命中 0 次；`article-post --image` 反之；`image-upload --scope article` 只打文章桶。

### C. 对抗性边界

| # | 验收项 | 结果 | 证据（全部真跑，非推理） |
|---|---|---|---|
| 11 | 朋友圈 9 张过 / 10 张拦 + 拦时 0 请求 | ✓ | 9 张：`exit 0`、上传 9 次、`image_count=9`；10 张：`exit 1`、**`state.requests.length === 0`**、`code=too_many_images`、文案含「9 张」。**外加**：9 个 `--blob` + 1 张图 = 10 也被拦（`--blob` 计入张数） |
| 12 | 文章 30 / 31 张同理 | ✓ | 30 张：`exit 0`、`image_count=30`；31 张：`exit 1`、**0 请求**。**外加**：29 插图 + 1 封面 = 30 放行；30 插图 + 1 封面 = 31 被拦（封面计入上限，与 `articles.go:466` 一致） |
| 13 | 单图 10MB 边界 | ✓ | **造了真文件**：`10485760` 字节 → `exit 0` 并真的尝试上传；`10485761` 字节 → `exit 1`、**0 请求**、`code=payload_too_large` |
| 14 | `article-post` 900KB 预检（字节数不是字符数） | ✓ | 950000 字节 → die、**0 请求**、文案含 `900KB`、带 `serialized_bytes`；800000 字节 → 放行；**关键对照**：310000 个汉字 = **930000 字节** → 被拦（若按字符数判，31 万 < 921600 会误放行）；300000 个汉字 = 900000 字节 → 放行 |
| 15 | 正文含 `---` | ✓ | `--body-file`：服务端收到的 body 与文件**逐字节相等**（含 `---` 与 `--not-a-flag`）；`--body ---`：`exit 1`、**0 请求**、报「正文缺失」——**SKILL「长文必须走 `--body-file`/`--body-stdin`」这句话成立** |
| 16 | 同时给 `--body` 和 `--body-file` | ✓ | `exit 1`、0 请求、`正文来源只能给一个：--body / --body-file / --body-stdin（本次给了 --body / --body-file）` |
| 17 | `--image` 后不给值（`--image --private`） | ✓ | `exit 1`、0 请求、`--image 缺少值（--image 后面要紧跟一个值；路径含空格请整体加引号）`，且 `--private` 未被当作值 |
| 18 | 路径含逗号 | **✗** | **两种写法都失败**，详见「四、失败项 1」 |
| 19 | `--blob` 与 `--image` 混用顺序 | ✓ | `--image a --blob x --image b` → `blob_ids = ["blob_x","blob_mom_1","blob_mom_2"]`（先 blob 后 image）、`image_count=3`、`uploaded_blob_ids=2`。**两个断言都写了** |
| 20 | 中文 / emoji / 空格文件名 | ✓ | `--image "我的 图😀.png"` + 正文 `中文文案😀`：`exit 0`、stdout 合法 JSON、multipart 字段名仍是 `file`、正文 emoji 原样提交 |
| 21 | 不存在的图片文件 | ✓ | `exit 1`、**0 请求**、`图片不存在或不可读：<path>`（`code=invalid_image`）。`avatar-set` 同样在联网前拦下 |
| 22 | `image-save` 三类越界全拒 + cwd 内绝对路径必须通过 | ✓ | 见下（6 条全过） |
| 23 | takedown / restore body + 403 中文化 | ✓ | 见下 |
| 24 | 分页游标原样透传 | ✓ | 见下 |
| 25 | 未知命令 / 缺参数 | ✓ | 未知命令：`exit 1`、`ok:false`、`未知命令：xxx（执行 help 查看全部命令）`、**无堆栈**；`moment-like` 无 id：`用法：moment-like <动态id>`；`moment-post` 空内容：`empty_moment` + **0 请求**；`article-post` 缺 title：`article_title_invalid` + **0 请求** |

**#22 明细**（`cwd` 隔离在临时目录）：

| 情形 | 期望 | 实际 |
|---|---|---|
| `sub/图.png`（相对） | 通过 | ✓ `bytes` 与落盘字节数一致 |
| `<cwd>/abs-ok.png`（cwd 内绝对） | 通过 | ✓ 真落盘（`74ae876` 契约成立） |
| `/tmp/qa-should-not-exist.png`（cwd 外绝对） | 拒 | ✓ `exit 1` + **0 请求** + 文案含「必须在当前工作目录内」 |
| `../escape.png` | 拒 | ✓ + 0 请求 |
| `link-out/x.png`（cwd 内软链指向外部） | 拒 | ✓ + 0 请求 |
| 目标已存在、无 `--force` | 拒、内容不变 | ✓；加 `--force` 才覆盖 ✓ |

**#23 明细**：`takedown` → 服务端收到 `{"action":"takedown"}`（**只有 1 个键**，不是空 body）；`restore` → `{"action":"restore"}`；注入 403 `not_admin` → `exit 1`、**只打 1 次**（管理动作不重试）、文案为「只有管理员能下架/恢复文章（当前账号不是管理员）」，**未**把英文 `not admin` 甩给用户。

**#24 明细**：

| 输入 | 实际请求 | 判定 |
|---|---|---|
| `moments --cursor 12345` | `?limit=20&before=12345` | ✓ 逐字 |
| `moments --cursor 00123` | `?limit=20&before=00123` | ✓ **未被 `Number()` 规范成 123** |
| `articles --mine --before '2026-11-12T13:00:46.123456789Z\|42'` | `before` 参数逐字相等 | ✓ 复合游标未解析、未重构 |
| `article-comments a1 --before <RFC3339Nano> --before-id c9` | 两个参数都在且逐字 | ✓ |

### D. 零回归

| # | 验收项 | 结果 | 证据 |
|---|---|---|---|
| 26 | `flags`「最后出现者胜」旧语义逐字不变 | ✓ | `history r:1 --limit 5 --limit 7` → 实际 `limit=7`（**7**，不是 5）；`send --peer 1 --peer 2 hi` → `peer_id=2`；老陷阱也保留了：`moment-post x --private yes` → `visibility="private"`（truthy 值仍被吃成布尔），证明 `multi` 的引入确实没动 `flags` |
| 27 | `friends`/`rooms`/`history`/`send`/`reply` 参数解析路径 | ✓ | 全部 `exit 0`：`friends`→`/friends`、`rooms`→`/rooms`、`history d:1:2`→`conversation_key=d:1:2`、`send --room 9 hi`→`room_id=9`、`reply d:1:2 hello`→解析出 `peer_id=2` 且带 `client_msg_id` 幂等键。`fn(flags,pos,multi)` 多收一个参数未崩 |

### E. 「所有 agent 都能调用」

| # | 验收项 | 结果 | 证据 |
|---|---|---|---|
| 28 | 跑 `bash install.sh`（先备份） | ✓ | 备份到 `/tmp/qa-social/installed-backup-211256`；输出 `✓ Skill 已安装到 /Users/qclaw/.workbuddy/skills/dangerous-im`、`✓ node: .../22.22.2-6/bin/node`、`✓ LaunchAgent: .../com.dangerous.im-watch.plist`；未加 `--start`，守护未启动 |
| 29 | 对**安装副本**复跑 `help`，21 条都在 | ✓ | 安装副本 `help` 三组齐全、21 条命令**全部出现**；`dangerous.mjs` 与 `SKILL.md` 的 sha256 **与源码逐字节相同**（`f0ba1b46…` / `76c53cb0…`） |
| 30 | frontmatter 合法 YAML | ✓ | `python3 -c "yaml.safe_load(...)"` 真解析：`顶层键 = ['name','description','metadata']`，`name='dangerous-im'`，`description` 759 字，`metadata.openclaw.emoji='💬'`，`metadata.security.allowed_domains=['<N0_PUBLIC_HOST>']` |
| 31a | `description` 有「危险内置公众号 ≠ 微信公众号平台」消歧，且点名 `yanxu-publisher` | ✓ | 两处都在（`💬` `微信公众号` 关键词命中，`yanxu-publisher` 命中）。`metadata.security.credentials_usage` 也补了 multipart `file` 字段说明 |
| 31b | 路由判断：「帮我发一篇公众号」会不会漂 | **✗** | 仍有三路歧义，详见「四、失败项 2」 |
| 32 | 凭据安全 | ✓ | 见下 |

**#32 明细**：在隔离 HOME 里放一个哨兵 token（`QA-FAKE-TOKEN-DO-NOT-LEAK-7f3a9c`），跑 **17 条** 命令（`whoami`/`status`/`selftest`/`profiles`/`help`/`moment-post`/`moments`/`article-post`/`articles`/`article-view`/`profile-set`/`image-upload`/`image-save`/`friends`/`inbox`/未知命令/带游标分页），逐条断言 stdout **和** stderr 都不含 token 全串或前缀；再对 401 / 500 / 网络错误三类**失败路径**复验一次。全部通过。`status` 只输出 `token_present: true` 布尔，不回显内容。

---

## 四、失败项

### 失败项 1 —— `--image` 路径含逗号：文档承诺的 workaround 不成立（**派工程师 + 文档**）

**现象**：路径含逗号的图片**无法通过任何写法传入**，而 `SKILL.md:347` 明确写「路径含逗号时**只能用重复写法**」。

**复现命令**：

```bash
cd $(mktemp -d) && printf 'x%.0s' {1..64} > "a,b.png" && printf 'x%.0s' {1..64} > plain.png
export H=$(mktemp -d) && printf '{"base":"http://127.0.0.1:9","device_id":"x","my_account_id":1}\n' > "$H/config.json"
D=skills/dangerous-im/scripts/dangerous.mjs

# 写法①（逗号分隔，预期失败，符合文档）
DANGEROUS_AI_HOME="$H" node "$D" moment-post x --image "a,b.png,plain.png"
# 写法②（重复 --image，文档说这样可行）
DANGEROUS_AI_HOME="$H" node "$D" moment-post x --image "a,b.png" --image plain.png
```

**期望 vs 实际**：两种写法返回**完全相同**的错误：

```json
{ "ok": false,
  "error": { "message": "图片不存在或不可读：a",
             "code": "invalid_image",
             "hint": "请检查路径；相对路径以当前工作目录为基准。" } }
```

**根因**（`dangerous.mjs:357-368`，`listFlag`）：

```js
const raw = (multi[key] && multi[key].length) ? multi[key] : [flags[key]];
return raw.flatMap((s) => String(s).split(','))   // ← 对 multi 的每个值也 split
           .map((s) => s.trim()).filter(Boolean);
```

`raw` **两个分支都**被 `flatMap(...split(','))` 处理，所以「重复 `--image`」并不能把逗号救回来。

**⭐ 同时报告：这是「错规格」，不只是「错实现」**：契约 `docs/CLI-social-v1.0.md` **自身前后矛盾**——
- §3.2 表格下方「取舍」段（第 339-341 行）承诺：「带空格的 / 含逗号的路径，**只能用「重复 `--image`」写法**」；
- 但 §3.2 给出的 `listFlag` 参考实现（第 324-329 行）**就是**带 bug 的这版。

也就是说：工程师是**照着伪代码实现对了**，而伪代码与同一节的散文承诺冲突。这正是「错断言比没断言更糟——它会逼实现犯错」。

**副作用（更该修的地方）**：报错文案是 `图片不存在或不可读：a`——把内部 `split` 出来的碎片当成真路径报，用户看到的是一个**看起来像真实路径**的字符串，完全想不到是「逗号被当分隔符」。这比静默失败更误导。

**建议修法（二选一，我倾向 A）**：
- **A（改代码，让文档变真）**：只对「单值回落」分支 split，`multi` 里的值原样保留。这样「重复 `--image` 支持含逗号路径」这句承诺才成立，符合契约「逗号分隔只是糖」的本意。
- **B（改文档，让代码变对）**：`SKILL.md:347` 改为「路径含逗号目前无法使用，请先重命名文件」，并同步修 §3.2 的散文与伪代码。

无论选哪个，**都建议给 `invalid_image` 的 hint 补一句「路径里若有逗号，会被当作多值分隔符」**。

**影响面**：仅影响文件名含逗号的用户；不含逗号的路径全部正常（已实测）。故定级 **中**，不阻塞发布。

---

### 失败项 2 —— 路由消歧：三路抢「公众号」，`SKILL.md` 只点名了其中一路（**派产品/架构，不是文案**）

**主理人的原问题**：用户说「帮我发一篇公众号」，按这段 description，agent 会命中 `dangerous-im` 还是可能漂到 `yanxu-publisher`？

**我的推理（结论：不是「可能漂」，而是「三路同时命中」）**：

`dangerous-im` 的 description 把裸词 `公众号` 列为**无条件触发词**（第 22 行：「公众号、写文章、发文章、发长文、存草稿、发布文章、文章列表、文章评论、**危险里的公众号**、**在危险发公众号**、站内文章」），同时又要求「只有**不是**微信平台时才用我」。这两句在「裸 `公众号`」这个输入上**互相矛盾**：触发词说该用我，消歧段说要先判断是不是微信。

而这台机器上实际装着**三个**会抢这个词的 skill/插件（我逐个读了它们的 description）：

| 竞品 | 位置 | description 里的原话触发词 | 与「帮我发一篇公众号」的重合 |
|---|---|---|---|
| `baoyu-post-to-wechat` | `~/.workbuddy/skills/baoyu-post-to-wechat` | `Use when user mentions "发布公众号", "post to wechat", "微信公众号", or "贴图/图文/文章"` | **最强命中**：「发布公众号」几乎是逐字 |
| `yanxu-publisher` | `~/.workbuddy/plugins/cache/.../yanxu/.../skills/yanxu-publisher` | `触发场景：用户提到公众号文章、排版、建稿、草稿箱、言序` | 命中「公众号文章」 |
| `<OWNER_NAME>日记自动发布` | `~/.workbuddy/skills/<OWNER_NAME>日记自动发布` | WordPress 博客 | 无重合，排除 |

`dangerous-im` 的消歧段只写了「如果用户说的是『微信公众号／公众号平台／群发图文／粉丝／素材库／同步到微信』，那是另一个 skill（`yanxu-publisher`）」。问题是：

1. **用户什么都没说**。他说的是「帮我发一篇公众号」——既没出现「微信」，也没出现「危险」。消歧段的触发条件（用户提微信）**没有满足**，所以消歧段不会被激活；
2. 于是三个 description 的「正向触发词」在同一个输入上同时命中：`公众号`（dangerous）、`发布公众号`（baoyu）、`公众号文章`（yanxu）；
3. **只点名 1 个竞品**：即使 agent 读到消歧段，它也只被推离 `yanxu-publisher`，**完全不知道还有 `baoyu-post-to-wechat` 这个更贴的对手**。

**这为什么是产品缺陷而不是文案缺陷**：用户的原话诉求是「我说在危险中发公众号就知道发到哪里」。**带「危险」限定词时确实没问题**（`在危险发公众号` 是触发词，`危险` 也是触发词，`baoyu`/`yanxu` 都不匹配「危险」）。但用户**很可能会省略**「危险」二字——一旦省略，本 skill 就失去了唯一能压过另外两家的信号。这不是措辞改改就好的，是「触发词设计」的问题：把最容易被别人抢的词设为无条件触发词，等于主动制造歧义。

**建议（需主理人拍板）**：
1. 把裸「公众号 / 发文章 / 发布文章 / 写文章」从**无条件触发词**里移出，或明确降级为「仅在上下文中已出现『危险 / 站内 / 这台服务器 / 我自己的 IM』时才成立」；
2. 消歧段**同时点名** `baoyu-post-to-wechat` 与 `yanxu-publisher`（现在只点名后者）；
3. 在 description **首行**就写「仅当用户指的是**他自己搭的这台 IM 服务器**上的栏目时才用本 skill」——把限定条件前置，而不是放在第三段。

> 我**没有**替产品改 description（那是 `SKILL.md`，属他人文件，且触发词取舍是产品决策）。

---

## 五、我自己写的验证代码（未提交）

按主理人要求，临时脚本全部留在 `/tmp`，**未进 Git**。

| 文件 | 验了什么 | 怎么复现 |
|---|---|---|
| `/tmp/qa-social/qa-harness.mjs` | **独立验收套件，66 PASS / 1 FAIL**。自带一个**另写的**假服务器（`node:http` + `listen(0)`），覆盖 B5–B10、C11–C25、D26–D27、E32 共 62 条断言。断言方式：异步 `spawn` 真跑 CLI → `JSON.parse(stdout)` → 逐字段比对；同时记录服务端收到的每个请求（method / path / query / raw body），用「请求计数」验证「预检失败 0 请求」「retries:0 只打 1 次」。 | `node /tmp/qa-social/qa-harness.mjs` |
| `/tmp/qa-social/probe.mjs` | 逐个新命令的「无参数」行为与耗时，用于区分「真挂住」与「重试退避」 | `node /tmp/qa-social/probe.mjs` |
| `/tmp/qa-social/micro.mjs` | 排查 `spawnSync` 阻塞事件循环（我第一版 harness 的死锁根因） | `node /tmp/qa-social/micro.mjs` |
| `/tmp/qa-social/out4.log` / `final.log` | 两次全量运行的原始输出 | `cat` |

**为什么要另写一套**：`e2e-social.mjs` 是工程师写的，假服务器和实现出自同一人的同一套理解——「工程师的测试和他的实现犯同一个错」是这类项目最典型的漏检模式（本仓库 `§1.2.1` 那四个字段的歧义就是先例）。我的假服务器独立实现路由与字段校验，且**额外**覆盖了工程师套件里没有的：`moments --cursor 00123`（验证不做 `Number()` 规范化）、`history --limit 5 --limit 7`（验证老 `flags` 语义）、`30 插图 + 1 封面 = 31`（验证封面计入上限）、`310000 汉字 = 930000 字节`（验证 900KB 是按字节判）。

**踩到并修正的三个「我自己的错断言」**（一并记录，避免下次重复）：
1. `spawnSync` 阻塞事件循环 → 假服务器永远回不了响应，全套挂住。必须用异步 `spawn`（`e2e-social.mjs:428` 已写过这条注释，我第一版同样踩了）。
2. 错把 `moments`/`articles` 当「必须缺参数报错」——它们是合法的空参调用。
3. 错要求所有命令输出都带 `ok` 字段——按契约 §1.1，`moments`/`articles` 是**纯转发**命令，成功时原样 passthrough 服务端 JSON、**不包 `ok`**（与既有 `friends`/`rooms`/`history` 一致）。这不是缺陷，是我的断言写错了。

---

## 六、遗留风险（**本轮无法验证**，必须在有真账号时补）

本机 `token_present: false`，以下只能用真账号验，**本轮全部未测**：

| # | 未测项 | 为什么无法验 | 建议谁来验 / 何时 |
|---|---|---|---|
| 1 | 「朋友圈发出去，好友**真的能看到**」 | 需要已登录账号 + 好友关系 + 管理员批准 | 拿到账号后，两台设备交叉验证 |
| 2 | 「文章 `--publish` 真的推全节点、通知全站在线用户」 | 需要管理员/作者身份 + 多节点环境 | 发布前先在预发环境验一次 |
| 3 | `msg_kek_missing` / `msg_cipher_unavailable`（503）的真实文案与 `retries:0` | 需要一台**未配置加密密钥**的服务器才能触发 | 已知只能靠读代码（`views.go:254-260`）确认，未实测 |
| 4 | `article_not_home`（跨节点编辑） | 需要多节点/副本 | 未见实测路径 |
| 5 | `muted`（禁言）错误体里的 `mute_until` 是否真的透出 | 需要被禁言的账号 | `dieSocial()` 有该分支，未实测 |
| 6 | 服务端 SHA256 去重（`deduplicated:true`）是否真的命中同一个 `blob_id` | 假服务器没有去重逻辑 | 真账号连传两次同一张图 |
| 7 | `--profile` 多身份隔离下新命令是否正常 | 需要两个真实身份 | 未测（代码路径与老命令共用 `DIR`，风险低） |
| 8 | 真隧道抖动下 `retries:1` 的 multipart 上传是否会重复落盘 | 隧道未抖动 | 去重键已由服务端保证，风险低 |

**另有两项「已知风险但非本轮要求」**：

- **`install.sh` 的 `cp -R` 只增不减**：它会把源码新增的文件拷过去，但**不会删除**已在安装副本里、源码已删掉的文件。我验收时就看到安装副本里躺着一个 `scripts/e2e.sh`（源码也有，正常）——但若将来某个文件从源码移除，安装副本会**静默保留旧文件**。建议将来加一句清理，或改成先删后拷。
- **`install.sh` 会写正式目录**：按主理人指示跑了 `install.sh`，它 `mkdir -p` + `chmod 700` 了 `~/.config/dangerous-ai`，并写入 `~/Library/LaunchAgents/com.dangerous.im-watch.plist`。**未创建 token、未启动守护**（未加 `--start`）。旧安装副本已备份在 `/tmp/qa-social/installed-backup-211256`，需要回滚可直接 `cp -R` 回去。

---

## 七、汇总

| 组 | 项数 | ✓ | ✗ | 未测 |
|---|---|---|---|---|
| A 真能跑 | 4 | 4 | 0 | 0 |
| B 对契约 | 6 | 6 | 0 | 0 |
| C 对抗边界 | 15 | **15**（#18 于 v3 复测转为通过） | 0 | 0 |
| D 零回归 | 2 | 2 | 0 | 0 |
| E 安装与路由 | 5（31 拆 a/b） | **5**（31b 于 v2 复测转为通过） | 0 | 0 |
| **合计** | **32** | **32** | **0** | **0** |

> 演进：v1 = 30 ✓ / 2 ✗ → v2 复测（§八 8.1–8.7）修掉 #31b → 31 ✓ / 1 ✗ → **v3 复测（§八 8.8）修掉 #18 → 32 ✓ / 0 ✗**。
> 另有不属原 32 项清单的 2 项非阻塞残留，见 §八 8.8.3。

- 工程师自测：`e2e-social.mjs` **37 PASS / 0 FAIL**（v3 时点基线 37 条；v1 验收时为 34 条，见 §8.8.4）
- QA 独立复验：`qa-harness.mjs` **67 PASS / 0 FAIL**（v1 时为 66/1；那 1 条 FAIL 是**同一断言**——「逗号路径经重复写法应通过」——修复后自己翻绿，**不是我放松了断言**，见 §8.8.4）
- 真服务器未登录探针：**4/4** 正确返回中文 401
- 安装副本：**与源码逐字节一致**，21 条命令全在

> **本报告的有效期**：结论对应代码基线 `3f14c60`。在此之后 `git diff --stat 3f14c60..HEAD -- skills/dangerous-im/` 若不再为空，则需重跑 §A 与 §C。
> 已知本仓库工作区干净的窗口是**秒级**（本轮 4 分钟内走过 4 个提交），引用本报告时请连同 `3f14c60` 一起引用。

---

## 八、v2 复测记录（路由消歧重写 + Step 0 + `sora` 身份）

> 复测时间 `Thu Nov 12 21:52:46 CST 2026`｜HEAD **`87e3443`**｜工作区干净｜Node `v22.22.2`
> 本轮**只读 + 跑命令**：未改代码、未提交业务改动、**未跑 `install.sh`**、**未跑 `install.sh --service`**、未向生产服务器写入任何内容（只用了 `whoami` / `status` / `profiles` / `help` 这类只读命令，没发朋友圈、没发文章）。

### 8.1 基线核对（与主理人给的状态逐项一致）

| 项 | 主理人所述 | 我实测 | 判定 |
|---|---|---|---|
| HEAD | `87e3443` | `87e3443` | ✓ |
| 工作区 | 干净 | `git status --short` 为空 | ✓ |
| `SKILL.md` sha | `be670d67` | 源码 `be670d67` / 安装副本 `be670d67` | ✓ 成对相同 |
| `dangerous.mjs` sha | `167f4b44` | 源码 `167f4b44` / 安装副本 `167f4b44` | ✓ 成对相同 |
| `install.sh` sha | `9982a526` | 源码 `9982a526` / 安装副本 `9982a526` | ✓ 成对相同 |
| 新 plist | `~/Library/LaunchAgents` 下**没有**新的 `com.dangerous.im-watch.plist` | 只有 `com.dangerous.im-watch-sora.plist` 与 `com.dangerous.im-autoreply-sora.plist`，均为 **2026-11-08 23:46** 的旧文件 | ✓ 未生成 |
| 安装副本 `help` 21 条 | 一条不缺 | **21/21 全部点名**；`moment-comments` **未**误出现；`朋友圈`/`公众号`/`资料与图片` 三组齐全 | ✓ |
| `Step 0` | 在 | 出现 2 次；`profiles` 4 次；`DANGEROUS_AI_PROFILE` 2 次 | ✓ |
| `发布公众号` | 0 次 | **description 0 次、全文 0 次**（正对照：「危险」在 description 里出现 **19** 次，证明计数器有命中能力） | ✓ |

> 本轮所有路由判断读的都是**安装副本** `~/.workbuddy/skills/dangerous-im/SKILL.md`（已确认与源码 sha 相同），不是源码树那份。

### 8.2 第 31b 条复测判定：**通过**

#### 输入 1：「在危险中发公众号」→ **确定命中 `dangerous-im`**（不是「可能」）

判位链（全部引自新版 description 原文）：

1. **字面直击**：第 23 行「触发词（带「危险」的组合词最强，**单独出现即加载本 skill**）」列表里，**原样就有「在危险中发公众号」这七个字**。这已经是最强的一档，不需要任何推理。
2. **条件触发也满足**：第 12-14 行 ② 要求「说了『危险 / 站内 / 我这台服务器 / 我自己的 IM』」——本输入含「危险」。
3. **没有反证**：① 只在「要进微信公众平台（粉丝/群发/素材库/草稿箱/同步到微信）」时生效，本输入一个都没有。

→ **命中确定，不是「可能」。** 这也是用户原话「我说在危险中发公众号就知道发到哪里」的正面验收。

#### 输入 2：「帮我发一篇公众号」（零上下文）→ **不应命中 `dangerous-im`** ✔

判位链：

1. **裸词已被降级**：第 30-32 行明确把「公众号」列入「**降级为条件触发**」，条件是「必须同句或上文已出现『危险 / 站内 / 我这台服务器 / 我自己的 IM』（即 ② 成立）才算」。本输入**前文空白**，② 不成立 → 裸词**不指向本 skill**。
2. **③ 明确兜底**：第 15 行「③ ①② 都不成立、上下文一片空白 → **不要用本 skill**，按 ① 交给那两家」。本输入正是「零上下文」的教科书情形。
3. **第 7 行总纲再次兜底**：「只有当内容要落在用户自己那台危险服务器上时，才用本 skill。」
4. **触发词区没有泄漏**：本输入不含 `朋友圈` / `群聊` / `IM` / `危险` 等任何「单独出现即加载」的强词。

→ 三道**互相独立**的排除（降级规则 / ③ 兜底 / 总纲），不是靠一句。**不命中，判定成立。**

#### 与 v1 失败的对比

| | v1（失败） | v2（通过） |
|---|---|---|
| 裸词「公众号」 | **无条件**触发本 skill | **条件**触发（须 ② 成立） |
| 零上下文分支 | 未定义（默认漂向本 skill） | ③ 明写「**不要用本 skill**」 |
| 竞品指向 | 消歧段只在用户提「微信」时才激活 | ① 无条件先判「是否进微信平台」，并把两家竞品名写出来 |

### 8.3 竞品枚举：**找到第四家，而且是强竞品**

我把 `~/.workbuddy/skills/**/SKILL.md` 与 `~/.workbuddy/plugins/cache/**/skills/**/SKILL.md` 全量检索「公众号」（用 ripgrep，不是 toybox grep），命中 19 个文件，再逐个读 description 判性质：

| # | 名称 | 位置 | description 里的原话触发词 | 是否抢「发公众号」 |
|---|---|---|---|---|
| 1 | `baoyu-post-to-wechat` | `~/.workbuddy/skills/` | `Use when user mentions "发布公众号", "post to wechat", "微信公众号", or "贴图/图文/文章"` | **是**（v1 已发现） |
| 2 | `yanxu-publisher` | `plugins/cache/.../yanxu/` | `触发场景：用户提到公众号文章、排版、建稿、草稿箱、言序` | **是**（v1 已发现） |
| 3 | **`mp-draft-push`** | `plugins/cache/experts/wechat-official-account-expert/1.0.2/skills/` | `将现成的文章内容发布到微信公众号草稿箱。当用户说"**发布文章**"、"发布到草稿箱"、"publish to draft"、"推送到公众号"时触发` | **是 —— 第四家，v1 漏了** |
| 4 | `wechat-draft-writer` | 同上 expert 包内 | `依据文风 DNA 和结构大纲撰写公众号初稿…当用户已有大纲/文风 DNA…时使用` | 弱（需先有大纲/DNA） |
| 5 | `wechat-article-search` | 同上 / 以及 `deep-research` 包内 | `搜索微信公众号文章…当用户需要查找微信公众号文章时使用` | 否（只搜不发布） |
| — | `web-access` / `doc-typeset` / `ima-skill` / `lexiang-knowledge-base` / `neodata-financial-search` / `tencent-fintech-neodata` | 各处 | 仅正文偶然提到「公众号」 | 否（非发布能力） |

**启用状态（我能量化的部分）**：
- `~/.workbuddy/plugins/installed_plugins.json`（96 条）中，`yanxu@workbuddy-connector-plugins-official` 与 **`wechat-official-account-expert@experts` 都在册**。
- `baoyu-post-to-wechat` 是普通 skill（`~/.workbuddy/skills/`），常驻路由池。
- ⚠️ **诚实边界**：`list_installed_plugins` 工具只支持 `connector` 类型，无法查 expert 是否「已启用/选中」。expert 包内的 skill 只有在选中该 expert 时才进路由池，因此我**按「潜在第四家」报，不按「确定同时在场」报**。要不要把它算成常态竞品，需主理人/用户确认。

### 8.4 「保留那句否定陈述」是否仍构成反向误命中风险？——**我同意你的判断，但要加一个前提**

要判的句子是第 6 行：**「不是微信公众号平台：没有微信粉丝、不能群发到微信、没有模板消息、没有草稿箱同步。」**

**我的结论：保留是对的，它不构成「增量」反向误命中风险。** 理由三条：

1. **词法上，它不增加任何候选性**。`公众号` 这三个字在同一段 description 里出现 **10 次**，其中只有 1 次是「微信公众号」。删掉这句否定，`公众号` 仍然是 10→9 次，dangerous-im 在任何词法召回里**照样**是候选。也就是说：**这句否定不改变「会不会被召回」，只改变「被召回后怎么判」**，而后者它是**帮忙**的。
2. **语义上，它是主动排除指令**，方向与 ①②③ 完全一致——它是在告诉路由器「要微信的别找我」。把它删掉反而更糟：用户提「微信粉丝」时，description 里就再没有任何一句能把他推走，只剩 ① 的抽象条件。
3. **它不含竞品名**。真正的「竞品触发词 + 竞品名」共现，新版只剩两处（第 10-11 行的 ① 分支、第 32 行的收尾），**两处都是故意的正向指路**（「命中这些词 → 去那两个 skill」），不是误命中源。

**前提（这是我要明说的分歧点）**：上面这套推理**只在路由器做语义判断时成立**。如果 WorkBuddy 的 skill 路由是「纯 BM25/embedding 召回 → 取 top-1」而**没有** LLM 读 description 这一步，那么：
- 「不是微信公众号平台」会被当成**正向**证据（词都在）；
- 而「**降级为条件触发**」「③ 零上下文 → 不要用本 skill」这类**语义条件句**，词法根本表达不出来；

那时**整段文案都不成立**，不只是这一句——把裸词删光、把否定句删光也一样救不了。所以真正该被质疑的不是这句否定陈述，而是「用自然语言条件句去约束一个可能没有语义判断的路由器」这个**整体假设**。建议主理人向用户确认一次路由机制；若确实是词法召回，本方案需重新设计（例如靠 skill 名/独立字段而不是 description 自然语言）。

### 8.5 新发现（**不阻塞 31b 判定**，但建议改一句）

新版第 9 行写「「公众号」这三个字**本机有三家** skill 会抢」。实测：排除本身后，**至少有三家外部竞品**（`yanxu-publisher` / `baoyu-post-to-wechat` / **`mp-draft-push`**），但正文**只点名了前两家**，`mp-draft-push` **全文 0 次**。

为什么这一个值得改而不是吹毛求疵：**`mp-draft-push` 无条件拥有的触发词「发布文章」，正好是 dangerous-im 这次降级掉的那个裸词**（新版第 30 行把「发布文章」列为条件触发）。也就是说，在零上下文下说「发布文章」，`mp-draft-push` 会**立刻**命中，而 dangerous-im 还在等「危险/站内」信号——这是**行为正确、但指向不全**：① 分支会把人导给 `yanxu`/`baoyu`，而真正最贴的那个没被提到。

建议（**文案一行，非架构改动**）：把第 9-11 行的 ① 分支补成「→ 用 `yanxu-publisher`、`baoyu-post-to-wechat` 或 `mp-draft-push`」，或把「三家」改成「多家」并去掉穷举暗示。**不建议为此再改一轮路由结构**——31b 的两个验收输入都不受影响。

> 顺带一条**与本轮判定无关**的观察：第 25 行把裸 `IM` 列入「单独出现即加载本 skill」。`IM` 是极常见子串（`IMAGE` / `TIME` / `IMPORTANT`），**若**路由器是词法匹配，这是个过度触发源。属同一类「依赖语义判断」的问题，一并留档，不建议现在动。

### 8.6 `sora` 身份：两种调用方式**都真通**，反证也成立

全部用**安装副本** CLI（`~/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs`）实测：

| # | 命令 | 结果 | 退出码 |
|---|---|---|---|
| ① | `node "$DEST" --profile sora whoami` | `{"id":109,"username":"<AI_ACCOUNT>","nickname":"<AI_PERSONA>","status":"active","role":"user","is_admin":false}` | **0** ✓ |
| ② | `DANGEROUS_AI_PROFILE=sora node "$DEST" whoami` | **与 ① 完全一致**（同上 JSON） | **0** ✓ |
| ③ | `node "$DEST" whoami`（不带任何 profile） | `{"ok":false,"error":{"message":"缺少认证令牌","status":401,"code":"unauthorized"}}` | **1** ✓ |

**③ 是关键反证**：裸跑**确实**是 401，不是「也能用」——Step 0 里「新号在没有 token 时裸跑 `whoami` 只会得到 `401 缺少认证令牌`」这句话**没有撒谎**。

额外三条（证明「说一次就够」不是只对 `whoami` 生效）：

| 命令 | 结果 |
|---|---|
| `DANGEROUS_AI_PROFILE=sora node "$DEST" status` | `profile="sora"`、`token_present=true`、`account="<AI_ACCOUNT>"`、`base=https://<N0_PUBLIC_HOST>`、`health=v0.41.0` → **环境变量对所有命令生效，不是 whoami 特例** |
| `node "$DEST" whoami --profile sora`（flag 放在**命令后面**） | 同样返回 `<AI_ACCOUNT>` / `exit 0` → agent 把 flag 写在尾部也不会错位（比文档承诺的更宽容） |
| `node "$DEST" profiles` | `current="default"`；`default → token_present:false, username:null`；`sora → token_present:true, username:"<AI_ACCOUNT>"` → **Step 0 的判据本身成立**，照着读就能得出「已有可用身份，不要 bootstrap」 |

**Step 0 文案与实测逐句对照**（确认文档在讲真话）：文档说「只要有一个是 `true` ⇒ 不要再 `bootstrap`，直接 `--profile <名>` 或 `export DANGEROUS_AI_PROFILE=<名>`」——实测两条路径都通；文档说「用 `--profile <名> whoami` 验证：能返回 `username` 与 `status` 就是找对了」——实测正是 `username: <AI_ACCOUNT>` + `status: active`。

### 8.7 本轮**未做**的事（按指示）

- 未跑 `install.sh`（会制造噪音）
- 未跑 `install.sh --service`（会重新生成 plist）
- 未向生产服务器写入任何内容：没有 `moment-post` / `article-post` / 点赞 / 评论；只用了 `whoami` / `status` / `profiles` / `help`
- 未改任何代码、未提交业务改动（本文件 §八 为报告追加）

### 8.8 追加复验：失败项 1（逗号路径）已被 `93bd6a8` 修复

> 触发原因：我在复查任务列表时发现 `#20 [completed] 修 --image 含逗号路径被切碎` 已被 `software-engineer-8` 标记完成。**报告里「仍然存在」这句当即过期**，必须重测而不是沿用旧观察——这正是本轮反复强调的纪律。
> 复验时间 `2026-11-12 22:05 CST`｜代码 HEAD `87e3443`（`93bd6a8` 在其上游）｜安装副本 `dangerous.mjs` sha `167f4b44`（= 源码，**含该修复**）

#### 8.8.1 修复后的 `listFlag`（`dangerous.mjs`）

```js
const values = (multi[key] && multi[key].length) ? multi[key] : [];
// 分支 ①：重复写法 —— 逐字保留，只去首尾空白与空值（保序）。
if (values.length > 1) {
  return values.map((s) => String(s).trim()).filter(Boolean);
}
// 分支 ②：单值回落 —— 这里才 split，逗号分隔的兼容写法靠它。
const single = values.length === 1 ? values[0]
  : (typeof flags[key] === 'string' ? flags[key] : '');
return String(single).split(',').map((s) => s.trim()).filter(Boolean);
```

**与我 v1 报告里的定位逐字对应**：我当时指出「`multi` 的每个值也被 split」，修复正是把 split 收进「单值回落」分支。**诊断与修复对得上，不是绕过。**

#### 8.8.2 实测三例（安装副本 CLI，假服务器 `base` 指向不可达端口，只看「预检是否放行」）

| # | 命令 | 结果 | 判定 |
|---|---|---|---|
| ① | `--image "a,b.png" --image plain.png`（文档承诺的重复写法） | **通过预检**，进到网络层才报 `network_error` | ✓ **已修好**：逗号路径被当成**一个**文件 |
| ② | `--image "a,b.png"`（只有一张、无处重复） | `invalid_image`，`图片不存在或不可读：a` | 仍失败，**但报错已诚实**（见下） |
| ③ | 正对照 `--image plain.png` | 通过预检，同样进网络层报 `network_error` | ✓ 证明 ① 与普通单图**行为一致**，不是网络原因造成的假绿 |

② 的新 hint 值得单独引用——**我 v1 报告里「报错误导」那条也被一并修掉了**：

> 「请检查路径；相对路径以当前工作目录为基准。如果你给的路径本身含逗号（例如 `"a,b.png"`），这条报错里的短名字就是逗号被当成分隔符切出来的碎片。请改用重复写法，每个值都逐字使用、不再按逗号切：`--image "a,b.png" --image other.png`（`--blob` 同理）。」

即：不再把碎片当「真路径不存在」糊弄用户，而是**自己点破了机制**并给出写法。

#### 8.8.3 残留（**2 项，均不在原 32 项清单内，不阻塞交付**）

**残留 A（低）——单张含逗号图仍无解。**
② 的写法建议对「只有一张图」的用户**不适用**：没有第二张图可重复，而 `--image "a,b.png" --image "a,b.png"` 会把同一张传两遍、`image_count=2`，是错的。真正的解法是**改名或换一条不含逗号的路径**（例如 `ln -s "a,b.png" safe.png` 再传 `safe.png`）——但 hint 没提这条。
建议（文档一行）：在 hint 末尾补「只有一张图时，请先把文件改名或建一个不含逗号的软链」。
严重度**低**：报错已自解释，用户不会被误导成「文件不存在」；且这是文件名里带逗号的少数场景。

**残留 B（低）——`SKILL.md` 第 9 行「本机有三家」点名不全。**
详见 8.3/8.5：`mp-draft-push` 全文 0 次，而它无条件拥有 `发布文章`（正是本 skill 降级掉的裸词）。建议 ① 分支补上它，或「三家」改「多家」。

#### 8.8.4 基线与「同一断言」同步更新

**① 我的独立 harness 从 66/1 变为 67/0，且翻绿的正是同一条断言**：

| 时点 | `qa-harness.mjs` | 那条逗号断言的输出 |
|---|---|---|
| v1（`3f14c60`） | 66 PASS / **1 FAIL** | `✗ ★契约 §3.2 / SKILL:347 承诺「路径含逗号时只能用重复写法」——重复写法必须能真的通过` |
| **v3（`87e3443`）** | **67 PASS / 0 FAIL** | `✓ ★契约 §3.2 / SKILL:347 承诺「路径含逗号时只能用重复写法」——重复写法必须能真的通过` |

**这是「真修好」最有力的证据**：断言文本一字未改、输入文件一字未改，只是被测代码变了，它就从红转绿。如果是我为了让测试通过而放宽断言，输出不会长得一模一样。
（同时保留的反向用例仍绿：`✓ 逗号分隔写法会把一个逗号路径拆成两个 → 必然失败` —— 说明「单值写法仍切逗号」这个已声明的限制也还在，没有被过度修复。）

**② e2e 基线**：修复提交同时给 `e2e-social.mjs` 加了断言（`93bd6a8`：该文件 +65 行；文件中「逗号」出现 **22** 次）：

| 时间点 | `e2e-social.mjs` 断言数 | 结果 |
|---|---|---|
| v1 验收（`3f14c60`） | 34 | `34 PASS / 0 FAIL` |
| **v3 复验（`87e3443`）** | **37** | **`37 PASS / 0 FAIL`** |

→ 本报告 §二「34 条」的表述在 v3 时点应读作 **37 条**。`git log -1 -- skills/dangerous-im/scripts/e2e-social.mjs` 可自查当前是不是最新基线。

#### 8.8.5 结论修正

**32/32 项全部通过。** 我 v1 报的两条失败项**都已被修复并被独立复验**，不是「报告写完就没人管」。
唯一需要主理人决定的，是上面 **残留 A / 残留 B 两条文案级小改**要不要做——都不影响任何功能路径。
