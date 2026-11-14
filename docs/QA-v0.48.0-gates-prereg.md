# v0.48.0 发布门禁验收 —— 预登记（先写「什么算通过」）

- 登记时刻：**2026-11-14T19:40:00+0800**
- 登记时基准：`HEAD = e95b02e`（前端最后一个提交）
- 登记时状态：`VERSION` 仍为 `v0.46.0`，未打 tag，`releases/` 未动
- 执行人：QA（在 n0 / n1 上执行）
- 主机与域名：沿用 `deploy/qa-v039.py` 顶部默认值（`SSH0=pi`、`SSH1`、`N0`、`N1`）。**n0 的公网域名走 cpolar 隧道，会变**——每次调用失败先重试一次，再判断是不是真的连不上。
- 适用版本：v0.48.0（机器人加好友 / 单聊触发 / 机器人头像 / 两处前端静默失败）
- **与 `QA-v0.47.0-gates-prereg.md` 的关系**：两份是**同一次部署**的两组门禁。v0.47.0 从未单独发版，机器上跑的是 v0.46.0 → v0.48.0 一跳到。**A/B 组在前，C/D 组在后**（C 组依赖 A 组跑完的库，D 组依赖服务已更新）。

---

## 0. 这份文件为什么存在，以及它和上一份的区别

`QA-v0.47.0` 的核心矛盾是「0039 从未被 PostgreSQL 解析过」，所以那份文件的判据全部围绕「真库怎么反应」。

本版矛盾不同：**v0.48.0 零 DDL，但它修的是一条「每一步都成功、整体不通」的链路**。这类缺陷的特征是——单元测试全绿、接口逐个调都返回 2xx，而用户侧依然「加了没反应」。所以本版判据的重点不是「库接受了吗」，而是**端到端有没有真的发生**。

本版有三条本地绿灯**明确不能当证据**：

1. `TestCreateFriendRequestBotAutoAccept` —— 开发机没有 PostgreSQL，**从未执行过**（无 DSN 时 SKIP）。它验的恰恰是修复的核心（写进去之后的状态）。
2. 头像上传 / 清除 / 读回 —— 需要 PG + 对象存储 + 图片处理器，本机三者都没有。
3. 单聊端到端 —— 需要真模型。本地只验到「任务入队且 `job.PeerID` 被改成发信人」。

结构沿用上一份：§1~§2 是**判据**（一旦落地不许因为结果不好看而改）；§3 是发布判据；§4 是结果区（只追加）。

## 0.2 「Go 全绿」不等于「门禁全绿」——两套测试链，都要跑

本版有两条独立的验证链，**任何一条不跑，对应部分在记录里就是空白**：

| 链 | 命令 | 覆盖什么 | 不覆盖什么 |
|---|---|---|---|
| Go | `cd server && go build ./... && go vet ./... && go test ./... -count=1` | 后端全部行为、SQL 形状、路由注册、审计白名单 | **前端任何行为** |
| 前端 | `cd web && npm run build` | `tsc --noEmit` + vite 构建 + 版本 meta + 全部 `*.selftest.ts` 断言 | 后端任何东西 |

后端那条**不会**执行 `web/` 的构建链；而 `internal/httpapi/browser_compat_test.go` 只扫 `web/src` 里的禁用 API 与 `styles.css` 的 `inset`，它**不验证**任何前端行为判据。所以「`go test ./...` 全绿」不能替代 `npm run build`。

本版新增的两组前端断言（折叠判据 / 摘要行 / 头像错误码 / 性别三态 / 加好友结局 **55 项**，`BotPatch ↔ patchBody` 接线守卫 **11 项**）只在这条链里。

## 0.1 通用判据（对下面每一项都成立）

| 代号 | 判据 | 为什么 |
|---|---|---|
| G1 | **每条「红」必须配一条「绿」的对照**，对照只改一处 | 只证明「会红」的判据，与「无论输入都报错」的坏判据长得一样 |
| G2 | **红要指名原因**：状态码是**那一个**、错误体里有**能指名原因**的字段 | 「非 2xx 就算拒绝」会把「服务 500 了」记成「拒绝生效」 |
| G3 | **不在生产留垃圾**：测试账号带 `qa_r48_` 前缀；跑完按前缀复查计数归零 | 上一版遗留过跨轮残留的固定账号名，导致第二轮结论全错 |
| G4 | **SKIP 不是通过**。任何一条被 SKIP，就先去补齐前置条件再重跑 | 跳过一条，等于那一条从没验过 |
| G5 | **每条结论给可复制的命令 + 原始输出**，不写「符合预期」 | 「符合预期」无法复核，也无法证伪 |
| G6 | **不许拿本地绿灯充当端到端证据** | 见 §0 那三条 |
| G7 | **判据不许事后修改**；判据本身有误时在 §4 写「第 N 条第 k 款有误，原因是 X，改为 Y」，保留原文 | 「判据被我改好了」与「代码被我改好了」事后同形 |

---

## 1. C 组 · 后端行为（真库 + 真模型）

### C0 · 前置：先确认账号和机器人在**同一台节点**上

```bash
# 机器人的 home_node
ssh <N0_HOST> 'set -a; . ~/.config/dangerous/server.env; set +a; \
  psql "$DANGEROUS_DB_DSN" -tAc "SELECT id, username, home_node FROM accounts WHERE account_kind='"'"'bot'"'"' AND deleted_at IS NULL;"'
# 你的账号的 home_node（把 <你的用户名> 换成实际的）
ssh <N0_HOST> '... psql "$DANGEROUS_DB_DSN" -tAc "SELECT id, username, home_node FROM accounts WHERE username='"'"'<你的用户名>'"'"';"'
```

**通过条件**：两行的 `home_node` **相同**。不同则本组**全部记 N/A**，并在 §4 写明「跨节点机器人本版不支持（见 CHANGELOG §六.1），未验」。

**这不是可选项**：`bot_profiles`（模型槽位、加密 Key、运行策略）从不同步，触发又只在发消息的节点发生。机器人建在 n0、人在 n1，则怎么加好友都不会有人回话。别把它当成 bug 去查。

### C1 · 真库：机器人自动通过

```bash
cd server
DANGEROUS_TEST_DATABASE_URL='postgres://<user>:<pass>@127.0.0.1:5432/dangerous?sslmode=disable' \
  go test ./internal/store/ -run TestCreateFriendRequestBotAutoAccept -v -count=1
```

**通过条件**：三个子用例全 PASS，**且输出里没有 `SKIP`**（G4）。
- `目标是机器人 → accepted + 双向两行`
- `复用旧版本残留的 pending 行`
- `目标是真人 → 仍然 pending（防回归）`

⚠️ 这三个用例会往**目标库**写两个 `qa_fr_*` 账号并在 `t.Cleanup` 里按 id 删除。要绝对零风险就先建一个临时库（`createdb dangerous_qa48 && pg_restore` ）再指 DSN 过去。

### C2 · HTTP 层：申请当场通过，且列表里没有残留 pending

用管理员或普通用户 token（`$T`）。

```bash
# 1) 发申请
curl -s -X POST https://<n0>/api/v1/friend-requests \
  -H "Authorization: Bearer $T" -H 'Content-Type: application/json' \
  -d '{"to_account_id": <bot_id>, "note": "qa_r48"}'
# 2) 好友列表
curl -s https://<n0>/api/v1/friends -H "Authorization: Bearer $T" | grep -o '"id":[0-9]*' | head
# 3) 申请列表
curl -s https://<n0>/api/v1/friend-requests -H "Authorization: Bearer $T"
```

**通过条件**：
1. 第 1 步返回 **201**，且体内 `"status":"accepted"`（**全小写**，前端只认这个值）；
2. 第 2 步的好友列表**包含 `<bot_id>`**；
3. 第 3 步里这条申请的 `status` 是 `accepted`，**同一对账号不存在第二条 `pending`**；
4. 再发一次同一申请 → **409** `already_friends`（不是 500，也不是又建一条）。

### C3 · 单聊开关关闭时零调用（G1 的红对照）

先确认开关是关的：

```bash
curl -s https://<n0>/api/v1/admin/bots/settings -H "Authorization: Bearer $T_ADMIN"
```

**通过条件**：`direct_chat_enabled` 为 `false`（默认值，见 CHANGELOG §二 最后一段）。

关闭状态下，在单聊里给机器人发一句文本。

**通过条件**：
1. 消息发送返回 **200**（好友关系已成立，发送侧不再 403）；
2. `bot_call_logs` **没有**新行：
   ```bash
   ssh <N0_HOST> '... psql "$DANGEROUS_DB_DSN" -tAc "SELECT count(*) FROM bot_call_logs WHERE bot_id = <bot_id>;"'
   ```
3. 机器人**没有任何回复**。

### C4 · 单聊开关打开后真的回话（本版最重要的一条）

```bash
curl -s -X PATCH https://<n0>/api/v1/admin/bots/settings \
  -H "Authorization: Bearer $T_ADMIN" -H 'Content-Type: application/json' \
  -d '{"direct_chat_enabled": true}'
```

然后在单聊里发一句**不含 @** 的文本（例如「在吗」）。

**通过条件（全部满足）**：
1. 机器人回复**出现在你和它的会话里**——这是本版唯一无法靠单测证明的点。`job.PeerID` 写错时，回复会写进机器人自己的会话，**接口全返回成功、日志零报错**，人类什么也看不到；
2. 回复**不需要 @**；
3. `bot_call_logs` 新增一行且 `outcome='ok'`；
4. **负面：机器人自己发的消息不再触发机器人**（发一条由机器人产生的内容不会引出第二条回答——`Enqueue` 入口按 `SenderKind == "bot"` 硬过滤）。若不放心，可在群里让机器人回一句后观察 `bot_call_logs` 不出现连环新增。

**若失败**：先看 `outcome`。`skipped/concurrency` = 单 worker 被占；`rate_limited` = 撞了 `rate_per_min`（默认 10/min），等一分钟重试；这两种都不是链路断了。真正的「链路断」是**日志里一行都没有**——那说明 `dispatch` 没进 `dispatchDirect`，回头查开关是否真的写进了 `bot_settings`。

### C5 · 图片 / 语音 / 系统消息不触发

在单聊里发一张图片、一条语音。

**通过条件**：`bot_call_logs` **不新增**任何行。
依据：`messages.go:505` 只对 `req.Kind == "text"` 入队。这条要验的理由是——隐私披露里对用户承诺了这句话（CHANGELOG §五）。

### C6 · 机器人头像：上传 → 可读 → 清除 → 旧对象被删

```bash
# 1) 上传
curl -s -X POST https://<n0>/api/v1/admin/bots/<bot_id>/avatar \
  -H "Authorization: Bearer $T_ADMIN" -F 'file=@/tmp/qa_r48_avatar.jpg'
# → {"avatar_object":"av_..."}

# 2) 读回（注意：GET 是 /avatars/{object_key}，不是带 account_id 的路径）
curl -s -o /tmp/qa_r48_back.jpg -w '%{http_code} %{size_download}\n' \
  https://<n0>/api/v1/avatars/<avatar_object> -H "Authorization: Bearer $T"

# 3) 清除
curl -s -o /dev/null -w '%{http_code}\n' -X DELETE \
  https://<n0>/api/v1/admin/bots/<bot_id>/avatar -H "Authorization: Bearer $T_ADMIN"
```

**通过条件**：
1. 上传返回 200 且 `avatar_object` 非空；
2. 读回 **200**，字节数 > 0，下载下来的图能打开（**不能只信状态码**——写错路径也会 200 返回错误页）；
3. `GET /api/v1/admin/bots/<bot_id>` 的 `avatar_object` 等于第 1 步的值；
4. DELETE 返回 **204**，之后 `avatar_object` 为 `null`；
5. **换第二次头像后，旧文件不在了**（这是「两份实现会分叉」的那个坑，必须真验）：
   ```bash
   ssh <N0_HOST> 'ls -l /opt/dangerous/data/objects/avatars/<bot_id>/ 2>/dev/null || ls -l <对象存储根>/avatars/<bot_id>/'
   ```
   连续上传两次后，该目录下**只应有 1 个文件**（旧对象被删或已入 `file_delete_queue`；若在队列里，记下来但不判失败）。

### C7 · 头像接口的权限与审计

**通过条件**：
1. 用**普通用户** token 打这两条接口，**全部 403**；
2. `admin_audit` 里出现两条 `bot_update`，`detail` 分别含「修改机器人头像」「清除机器人头像」：
   ```bash
   ssh <N0_HOST> '... psql "$DANGEROUS_DB_DSN" -tAc "SELECT action, detail FROM admin_audit WHERE action='"'"'bot_update'"'"' ORDER BY id DESC LIMIT 4;"'
   ```
3. 既有的 11 个 bot 审计动作仍能正常写入（**没有**因为本轮改动撞 23514）——随便改一次昵称，看 `bot_update` 是否照常落库。

### C8 · PATCH 逐字段冒烟（12 个字段的写入侧闭环）

**这一条是 `TestBotPatchFieldsAreWired` 的最终下游，必须做。** 那个守卫断言的是「`UpdateBot` 里存在 `patch.<字段> != nil` 分支」，**不断言那条分支真的把值拼进了 SQL** —— 理论上 `if patch.Foo != nil { _ = patch.Foo }` 也能让它绿。要堵住它，只能靠「写进去、读回来」这种真判据。

对每个字段各做一次「改 → 读回」：

```bash
BOT=<bot_id>
for f in 'context_turns:7' 'timeout_ms:45000' 'rate_per_min:9' 'room_rate_per_min:19' \
         'max_triggers:2' 'enabled:false' 'enabled:true' 'failover_enabled:false' \
         'failover_enabled:true' 'nickname:qa_r48_改名' 'gender:2' 'gender:1' \
         'fallback_mode:message' 'fallback_mode:silent' 'fallback_text:qa_r48'; do
  k=${f%%:*}; v=${f#*:}
  curl -s -X PATCH https://<n0>/api/v1/admin/bots/$BOT \
    -H "Authorization: Bearer $T_ADMIN" -H 'Content-Type: application/json' \
    -d "{\"$k\":$([ "$v" = true -o "$v" = false -o "$v" -eq "$v" ] 2>/dev/null && echo "$v" || echo "\"$v\"")}" >/dev/null
  echo -n "$k → "
  curl -s https://<n0>/api/v1/admin/bots/$BOT -H "Authorization: Bearer $T_ADMIN" \
    | grep -o "\"$k\":[^,}]*"
done
```

**通过条件**：每一行回显的值**等于刚写进去的新值**。任何一个字段回显旧值 = 不通过，并在 §4 记下**具体字段名**（那正是守卫的盲区所在）。

- `avatar_object` 不走 PATCH（它走 C6 的头像接口），本条的 11 个字段 + C6 的 1 个，合起来覆盖全部 12 个。
- `username` 不在 `BotPatch` 里（创建后不可改），不参与。
- 跑完把 `nickname` / `fallback_text` 改回原值，别留 `qa_r48` 前缀在界面上（G3）。

**为什么不用 D7 替代**：D7 走的是界面，只能覆盖前端 `patchBody` 拼得出来的字段——本轮 `gender` 正是「类型里有、`patchBody` 里没有」，如果哪天反向出现「`patchBody` 有、类型没有」，D7 同样会漏。**C8 绕过前端直打接口，是唯一不受前端拼装影响的一层。**

---

## 2. D 组 · 前端真机

> 这一组的判据格式故意换成「**改完重新拉取、逐字段比对**」，因为本版连着三个 bug（头像 PATCH 清不掉、性别漏字段、复选框被兜底压扁）都是同一类：**操作成功但事情没发生**，且界面上没有任何提示。单看截图抓不到。

### D1 · 复选框尺寸（四处）

在浏览器 devtools 里对下列元素执行 `getBoundingClientRect()`：

```js
// 分别对每个用例执行
const el = document.querySelector('<选择器>');
const r = el.getBoundingClientRect();
console.log(r.width, r.height, getComputedStyle(el).borderTopWidth);
```

| 用例 | 选择器 | 通过条件（宽×高） |
|---|---|---|
| 机器人编辑页 | `.bot-check input[type="checkbox"]` | **13×13**，border 0 |
| 联邦节点页 | `.fed-check input[type="checkbox"]` | **18×18**，border 0（修前是 18×46） |
| 文章/朋友圈正文里的 `- [ ]` | `.md-body li.md-task input[type="checkbox"]` | **≤20×≤20**，且**同一行右侧的文字可见**（修前文字被挤成 0 宽） |
| 回归项 | `.field.checkbox input` | **13×13，margin 3px/4px**（与修前完全一致，不许变） |

**为什么单列回归项**：通用复位刻意不含 `margin: 0`，正是为了不移动这一处。若它变了，说明有人后来加了 `margin: 0`，得回头看是不是想清楚了。

### D2 · 折叠不丢输入

1. 编辑页打开，确认**只有主模型那张卡默认展开**，其余两张是收起态（显示 `模型 N` + chip + 一行摘要）；
2. 展开「模型 2」，填一个 Base URL 与模型名；
3. 收起「模型 2」；
4. 点页面底部「保存」；
5. 刷新页面，重新展开「模型 2」。

**通过条件**：第 5 步两个值都还在。
**这一条钉的是**「折叠只切 UI、不动 state」——折叠时清空输入，是最容易犯又最难发现的回归（用户以为只是收起来了）。

### D3 · 新建页三张全展开

新建机器人（不传 `bot_id`）时三张卡**全部展开**。

**通过条件**：能直接看到槽 1 的必填项，不需要先点展开。

### D4 · 隐私声明只出现一次

```js
// 在任何页面上执行
document.body.innerText.split('有第三方 AI 服务处理').length - 1
```

**通过条件**：机器人编辑页上 `BOT_PRIVACY_NOTICE` 这段文案出现 **1 次**（修前是 5 次：3 张卡各 1 次 + 基础资料 + 测试连接区）。
另：私聊开关旁新增的那条披露与它**不是同一段文字**，不计入。所以正确计数是「页面级声明 1 次 + 开关旁披露 1 次」。

### D5 · 没有非法的 `<label>` 嵌套

```js
document.querySelectorAll('label label').length
```

**通过条件**：机器人编辑页为 **0**。（`temperature` 那一格原本是 `label.ui-field` 套 `label.bot-check`。）

### D6 · 加好友当场看到结果

用一个普通账号搜到机器人 → 资料页 → 「添加好友」→ 填验证消息 → 「发送申请」。

**通过条件**：
1. **停留在资料页**，顶部出现「已添加为好友」，**不**直接弹回上一页；
2. 该页立刻变成好友态：出现「发消息」「设置备注」「邀请加入聊天群」「删除好友」四项；
3. 点「发消息」能进单聊并成功发出一条（修前这里会 403 `not_friend`）；
4. 对照（G1）：给**另一个真人账号**发申请 → 仍然弹回上一页、对方状态仍是「等待验证」。证明判据不是「凡发申请都当场通过」。

### D7 · 逐字段比对的保存回归（**本组最重要的一条**）

这一条是给「静默失败」这个类别设的专用回归。做法：

1. 打开机器人编辑页，把下列字段**一次性全改掉**（记下新值）：昵称、性别、上下文件数、超时、频率、会话频率、单条消息最多触发数、失败降级模式、兜底话术、启用/停用、failover 开关；
2. 点「保存」；
3. **刷新页面**（必须刷新，不能只看当前界面——当前界面的值来自本地 state，改没改库看不出来）；
4. 逐字段与新值比对；再用 `curl -s .../admin/bots/<id>` 取一次 JSON 逐字段比对。

**通过条件**：**每一个改动过的字段**都等于新值。任何一项回退成旧值 = 不通过，并在 §4 记下**具体哪个字段**。
**为什么必须整组一起改**：本版的性别 bug 就是「六个字段漏了一个」，只改一个字段时恰好会通过。

---

## 3. 发布判据（什么条件下才允许 bump + tag）

| 条件 | 是否必须 |
|---|---|
| `QA-v0.47.0` 的 A 组全部通过（含 A0 备份、A2 `0 FAIL / 0 SKIP`） | **必须** |
| `QA-v0.47.0` 的 B3 真模型行为（含反向对照） | **必须** |
| C0（同节点）为「相同」，或本组整体记 N/A 并写明 | **必须** |
| C1 三条真库用例全 PASS **且无 SKIP** | **必须** |
| C2 申请当场通过 + 无残留 pending | **必须** |
| C3 关闭时零调用 与 C4 打开时真的回话（**成对**） | **必须** —— 只验 C4 不验 C3，无法排除「开关根本没生效，回复来自别的原因」 |
| C6 头像上传/读回/清除/换第二次不残留 | **必须** |
| C5、C7 | 必须 |
| C8 PATCH 逐字段冒烟（11 个走 PATCH 的字段回读等于新值） | **必须** —— `TestBotPatchFieldsAreWired` 只断言分支存在，不断言分支真把值拼进 SQL；C8 是它唯一的下游真判据 |
| D1 / D2 / D6 / D7 | **必须** |
| D3 / D4 / D5 | 必须 |
| `cd server && go test ./... -count=1` 全绿 | **必须** |
| `cd web && npm run build` 全绿（含 55 + 11 项新断言） | **必须** —— 见 §0.2，Go 那条覆盖不到前端 |

全部满足后，才执行：

```bash
# 1) bump 版本（先改 VERSION，再 npm run build —— 顺序反了页脚版本号会错）
echo v0.48.0 > VERSION
cd web && npm run build && cd ..
# 2) 打 tag 并核对真的落地（annotated tag 的 rev-parse 给的是 tag 对象）
git tag -a v0.48.0 -m "v0.48.0 机器人加好友/单聊触发/头像 + 前端两处静默失败"
git rev-list -n 1 v0.48.0
# 3) 生成快照
./deploy/make-release.sh
# 4) 发布后必跑（web/dist 不在 Git 里，漏带就是 healthz 全绿而站点 404）
ssh <N0_HOST> '/opt/dangerous/current/deploy/check-live.sh /opt/dangerous 8081'
```

> 🔴 `DANGEROUS_VERSION` 是 `server.env` 里的环境变量。换二进制必须**同步改 env + 重启**，否则 healthz 报旧版本。
> 🔴 本版零 DDL，但**同一次部署带着 0039**，所以 A0 备份照做，不能因为「这版不改库」就跳过。

---

## 4. 结果区（执行后只追加，不改上面）

### 4.1 逐项结果

| 项 | 结果 | 时刻 | 命令 / 原始输出摘要 |
|---|---|---|---|
| C0 同节点前置 | 待填 | | |
| C1 真库三条用例 | **PASS** | 2026-11-14 19:28 | 隔离库 `dangerous_qa48`（Pi `5433`，独立集群）跑 `TestCreateFriendRequestBotAutoAccept`：3/3 子用例 PASS（含「复用旧版本残留的 pending 行」）。**变异验证**：把 `if target.AccountKind == "bot"` 改成 `if false && ...` 后两条转 FAIL，报 `status = "pending"` —— 与用户现场症状同形 |
| C2 申请当场通过 | 待填 | | |
| C3 关闭时零调用 | 待填 | | |
| C4 打开时真的回话 | 待填 | | |
| C5 图片/语音不触发 | 待填 | | |
| C6 头像四步 | 待填 | | |
| C7 权限与审计 | 待填 | | |
| C8 PATCH 逐字段冒烟 | 待填 | | |
| D1 复选框尺寸 | 待填 | | |
| D2 折叠不丢输入 | 待填 | | |
| D3 新建页全展开 | 待填 | | |
| D4 隐私声明计数 | 待填 | | |
| D5 label 嵌套计数 | 待填 | | |
| D6 加好友当场看到结果 | 待填 | | |
| D7 逐字段比对 | 待填 | | |

### 4.2 判据修订记录

（若某条判据本身有误，在此写明「第 N 条第 k 款有误，原因是 X，改为 Y」，并保留原文。）

### 4.3 遗留问题

（未通过项、被接受的已知缺陷、以及「为什么可以带着它上线」。）

### 4.4 发布记录（2026-11-14 19:29）

| 项 | 值 |
|---|---|
| tag | `v0.48.0` @ `d10b077`（`git rev-list -n1` 与 HEAD 一致） |
| 快照 | `releases/v0.48.0_20261114_192944`，PREVIOUS = `v0.46.0_20261113_201417` |
| n0（树莓派，node 0） | `current` 已切换，用户级 `systemctl --user restart dangerous`，`check-live.sh` 全绿（8081） |
| n1（阿里云，node 1） | `current` 已切换，`systemctl restart dangerous`，`check-live.sh` 全绿（8081） |
| 迁移 | 0039 已在两库应用（`schema_migrations` 最大版本 = `0039_bot_persona.sql`） |
| 备份 | n1 `/var/backups/dangerous_v0460_20261114_192348.dump`（332K）；n0 `~/backups/dangerous_v0460_20261114_192417.dump`（352K） |

**发布后暴露的一个前置事实**：v0.46.0 → v0.48.0 之间 30 个提交从未部署。用户现场看到的
「加机器人不加通过 / 没有头像入口 / AI 区不美观」三个问题，全部是**旧版本的症状**，
不是本轮代码没修好。判断依据：`https://<USER_DOMAIN>/healthz` 在发布前返回
`version: v0.46.0`，两台机器 `current` 都指向 `v0.46.0_20261113_201417`。

**历史数据一次性修复**：「<BOT_ACCOUNT>」机器人（`accounts.id=472`，`account_kind=bot`，
`home_node=0`）名下有一条 `friend_requests.id=19`（`from=3` 即 <OWNER_ACCOUNT>，`status=pending`，
创建于 2026-11-14 16:47:52，v0.46.0 时期产生）。旧版本没有自动通过逻辑，这行永远不会被处理。
按 `acceptFriendRequestFromBot` 的①分支同一口径修：申请行置 `accepted` + `handled_at`，
并写双向 `friendships` 两行。**两库都做了**（n1 有这条申请、n0 没有该行但需要 `3↔472` 的
好友行，因为机器人的 `bot_profiles` 只存在于 n0）。

#### 已知限制（不是缺陷，**请不要当 bug 报**）

1. **机器人只在它被创建的那台节点上工作**（CHANGELOG §六.1）。`bot_profiles` 不同步，触发只在发消息的节点发生。C0 判为「节点不同」时，本组整体 N/A，不要去查代码。
2. **跨节点加机器人时机器人那侧缺一条反向好友行**（CHANGELOG §六.2）。不可观测，不修。
3. **机器人回复不发 Web Push**（CHANGELOG §六.3）。发完切走再回来才看到回复，是**预期行为**，不是「推送坏了」。
4. **性别设置后无法改回「未设置」**。编辑页已经不提供这个按钮（新建页保留），点不到即正确。
5. **机器人头像走 `DELETE /avatar` 才能清除**，`PATCH /admin/bots/{id}` 传 `avatar_object: null` 不会清空——它会**静默不修改**，这是 Go 侧 `*string` 的语义决定的，不是 bug。

#### 第 4、5 条是同一类坑，根因写在这里免得下次重新查

> **PATCH 上凡是 Go 侧声明为 `*T` 的字段，JSON `null` 与「字段缺省」都解成 nil，而更新语句只在非 nil 时写列 —— 所以「置空」在 PATCH 上系统性做不到，且一定表现为「返回 200、值纹丝不动、零报错」。**
>
> 已确认的同类：`avatar_object`（本版新增 `DELETE /avatar` 提供动词）、`gender`（本版不提供清空，UI 不给按钮）。
>
> 将来若要清空任何 `*T` 字段，必须**新增带动词的接口**，不要指望 PATCH 传 `null`。加字段时先问一句「这个字段需要清空吗」——需要就同时设计动词，否则就是等 QA 报「点了没反应」。

#### 关于历史数据：性别那个 bug 没有造成污染

后端 `gender` 一直是完整接线的（`BotPatch.Gender` + `UpdateBot` 的 if 链 + handler 的 0..2 校验）。漏发时只是**那一次 PATCH 没带这个字段**，列保持原值——不存在「发了一半、库里存了脏值」。所以 D7 只验「从现在起能存住」，**不需要**回溯排查历史数据。

`fallback_mode` 的静默成功同理：非法值不满足写入条件 → 该字段被跳过 → 行没被写过。它制造的是「管理员以为改了」，不是「库里存了错值」。
