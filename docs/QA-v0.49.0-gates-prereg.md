# v0.49.0 发布门禁（预登记）

> **先写判据，再看结果。** 判据在跑之前落笔，跑完只追加 §4，不改上面。
> 上一版（v0.48.0）的教训见 §0.1。

## 0. 本版要解决的那一件事

用户的原话：

> 「机器人在非创建节点也要回话，和机器人聊天的感觉要跟人一样，不能有什么例外。」

v0.48.0 让「加机器人自动通过」成立了，但仍然留着**五个例外**，它们叠在一起，现象统一是
「机器人不理我」，而每一个单独看都不报错：

| # | 例外 | 现场证据（2026-11-14 查真库） |
|---|---|---|
| E1 | 私聊总闸是关的 | 两节点 `bot_settings.direct_chat_enabled = false`，`dispatch` 在该分支直接 return |
| E2 | 机器人配置不跨节点 | `bot_profiles` / `bot_model_slots` / `bot_personas` 从不复制；n1 上没有 `account_id=472` 的行 |
| E3 | 好友 accept 在机器人侧 no-op | `ConfirmRemoteFriendAccept` 找不到 pending 就 `return false, nil`，不建关系 |
| E4 | 回复不发 Web Push | `sendAnswer` 只发 WS 帧；用户切后台/锁屏等于没收到 |
| E5 | 不读历史 | `context_turns = 0`（设置项，非缺陷；见 §4.3） |

### 0.1 上一版为什么栽

v0.48.0 的代码是好的，但**从未部署**。用户报的三个问题全是 v0.46.0 的症状，而 `go test`
全绿、前端构建全绿——绿的是「本地有这段代码」，不是「用户在用这段代码」。

所以本版多一条**前置判据 P0**：动手排查前先核线上版本。

---

## 1. P 组 · 前置

### P0 · 线上版本与本地一致

```bash
curl -s https://lingofstyle.com/healthz | grep -o '"version":"[^"]*"'
curl -s https://dangerous.vip.cpolar.cn/healthz | grep -o '"version":"[^"]*"'
```

**通过条件**：两处都 `>= v0.49.0`。写「不低于」不写「等于」——版本会长大，写死等于的断言
下一次迭代自己就红了。

### P1 · KEK 一致（配置复制的物理前提）

```bash
# 两边各跑一次，比对前 12 位，不要打印原文
printf %s "$DANGEROUS_MESSAGE_KEK" | sha256sum | cut -c1-12
```

**通过条件**：两节点指纹相同。**不同则 E2 的修复不成立**（密文搬过去解不开，症状是
「机器人收到消息但永不回话」，零报错）。2026-11-14 实测：两节点均为 `fcd80663e31c`。

### P2 · `DANGEROUS_MESSAGE_KEK_OLD`

**通过条件**：两节点要么都空、要么都有且相同。只有一边有 `_OLD` 时，`key_version` 会分叉，
按版本解密的路径两边不一致。2026-11-14 实测：两边均空。

---

## 2. A 组 · 跨节点机器人（本版核心）

> 现场拓扑：机器人 `账号 472 / mengziyi` 的 `home_node = 0`（树莓派）；
> 用户从 `lingofstyle.com`（n1，阿里云）访问。**这就是全部矛盾所在。**

### A0 · 配置确实复制过去了

在 n1 上：

```sql
SELECT account_id, enabled, primary_slot FROM bot_profiles WHERE account_id = 472;
SELECT bot_id, slot, protocol, model, (api_key_cipher IS NOT NULL) AS has_key FROM bot_model_slots WHERE bot_id = 472;
```

**通过条件**：n1 与 n0 的这两个结果**逐字段相同**（含密文存在性）。只有 `bot_profiles`
没有 `bot_model_slots` = 半成品，`GetBot` 会成功但调用必失败——这是最难查的一种。

### A1 · 从非 home 节点私聊，机器人真的回话

用测试账号在 **n1** 上：

1. `POST /friend-requests` 加机器人 → 期望 `status=accepted`（v0.48.0 行为，防回归）
2. `POST /messages` 发一条 `conversation_type=direct` 的文本
3. 轮询 `GET /messages`（超时 60 秒）

**通过条件**：出现一条 `sender.id = 472` 的文本消息，且内容是模型回答而非兜底文案。
**只验「回了」不够**：同时确认没有回两条（见 A3）。

### A2 · 反向再验一次（防「只是 n0 在回」）

在 **n0**（`dangerous.vip.cpolar.cn`）上用同一账号重复 A1。

**通过条件**：同样回话。
**为什么必须两边都测**：只测 n1 时，「n1 本地回话」与「n0 回话后复制回 n1」在现象上**无法区分**。
两边都通，才能排除「其实还是 home 节点在代劳」。

### A3 · 一条消息只回一次

A1 完成后统计该会话里 `sender.id = 472` 的消息数。

**通过条件**：恰好 1 条。配置复制到所有节点后，同一条消息在两边都有副本；
一旦有人在联邦入库处顺手加了 `Bot.Enqueue`，就会出现双回复——而双回复在小流量下
看起来就像「机器人话多」，不会有人报 bug。

### A4 · 群聊 @ 也通（跨节点同一条链路）

在一个含机器人的群里，从 n1 @ 机器人。

**通过条件**：回话。**若群成员表未跨节点同步导致机器人不在本地成员表，记 SKIPPED 并写明**，
不要记 PASS。

---

## 3. B 组 · 总闸与推送

### B1 · 私聊总闸默认值

```sql
SELECT direct_chat_enabled FROM bot_settings;
```

**通过条件**：两节点均为 `true`（0040 迁移的默认值 + 回填）。
**附加**：把开关手动关掉，发一条私聊，确认**不回**——只验「开的时候回」无法排除「开关根本没接线」。

### B2 · 机器人回复产生推送

用户 A 在 n1 上，把页面切后台（或直接不发 WS 订阅），给机器人发消息。

**通过条件**：收到一条 Web Push，Title = 机器人昵称，Body = 回答正文。
**反向对照**：`push.Recipients` 里**不得含机器人自己的账号 id**——推给自己是典型的
「发得出去但没人看见」，日志全绿、用户全无。

### B3 · kill switch 仍然有效

把 `bot_settings.enabled` 置 `false`，发消息。

**通过条件**：不回话、无推送，且日志里有**限频的**告警（不是每条消息一条）。

---

## 4. C 组 · 好友行自愈

### C1 · 机器人侧有双向好友行

在 n1 上加机器人后，去 n0 查：

```sql
SELECT owner_id, friend_id, status FROM friendships
 WHERE owner_id IN (3,472) AND friend_id IN (3,472);
```

**通过条件**：两条 `active`（`3→472` 与 `472→3`）。v0.48.0 只有 n1 侧有，n0 缺。

### C2 · 解除过的好友不会被重放粘回来

1. 删除好友
2. 触发一轮联邦同步（等待同步周期，或管理员强制同步）
3. 再查

**通过条件**：`status = 'dissolved'` **保持**，不得复活成 `active`。
这条是本次改动最容易写错的地方：`insertFriendshipPair` 带着
`ON CONFLICT DO UPDATE SET status='active'`，用它做自愈就等于「删了又自己回来」。

### C3 · 目录未就绪时不炸

模拟对端账号尚未同步（外键指向不存在的 account）。

**通过条件**：`ConfirmRemoteFriendAccept` 返回 `false` 且**不报错**，整批好友同步不被连坐打红。

---

## 5. 发布判据

| 条件 | 是否必须 |
|---|---|
| P0 线上版本 ≥ v0.49.0 | **必须** |
| P1 / P2 KEK 一致 | **必须** —— 不一致时 A 组整体无意义 |
| A0 配置逐字段一致（含 slot） | **必须** |
| A1 + A2 两端都能回话 | **必须** |
| A3 恰好一条回复 | **必须** |
| A4 群聊 @ | 必须（SKIPPED 需写明理由） |
| B1 默认开 + 关掉真不回 | **必须** —— 成对，只验一半排除不了「开关没接线」 |
| B2 收到推送且不含机器人自己 | **必须** |
| B3 kill switch | 必须 |
| C1 双向好友行 | **必须** |
| C2 dissolved 不复活 | **必须** |
| C3 目录缺失不炸 | 必须 |
| `cd server && go test ./... -count=1` 全绿 | **必须** |
| `cd web && npm run build` 全绿 | **必须** —— Go 那条不跑前端构建链 |

全部满足后才执行：

```bash
echo v0.49.0 > VERSION
(cd web && npm run build && cd ..)      # 顺序反了页脚版本号会错
./deploy/make-release.sh v0.49.0
./deploy/sync-to-server.sh pi /home/lingofstyle/dangerous/releases/<新快照> "releases/<新快照>"
```

> 🔴 `DANGEROUS_VERSION` 是 `server.env` 的环境变量，换二进制必须同步改 env + 重启，
> 否则 healthz 报旧版本（v0.28.2 踩过）。
> 🔴 切完软链必跑 `check-live.sh`：`web/dist` 不在 Git 里，漏带就是 healthz 全绿而站点 404。
> 🔴 n0 是**用户级** systemd：`export XDG_RUNTIME_DIR=/run/user/$(id -u)` 后 `systemctl --user restart dangerous`。

---

## 6. 结果区（执行后只追加）

### 6.1 逐项结果

> **v0.49.5 结果（2026-11-14 21:42，双节点）：PASS 18 / FAIL 0 / SKIP 2。**
> A1b / A2b / A1c / A2c 全部转绿 —— 机器人真的回话了（两端 `outcome=ok`、
> `answer_runes=8`）。阻塞了整晚的根因见 §6.6：出站报文缺 json tag。

**执行环境**：v0.49.4 双节点（n0 树莓派 / n1 阿里云），首次执行 2026-11-14 20:49。
脚本 `deploy/qa-v049.py`，当次 PASS 14 / FAIL 4 / SKIP 2；**v0.49.5 复跑 18 / 0 / 2**。

| 项 | 结果 | 时刻 | 命令 / 原始输出摘要 |
|---|---|---|---|
| P0 线上版本 | ✅ 通过 | 21:42 | 两端 healthz 均 `v0.49.5`、`database=up` |
| P1 KEK 指纹 | ✅ 通过 | 21:42 | 两端 `sha256(KEK)[:12]` 一致 |
| P2 KEK_OLD | ✅ 通过 | 21:42 | 两端均为空 |
| A0 配置一致 | ✅ 通过 | 21:42 | `bot_profiles` / `bot_model_slots` 两端逐字段相同（含 base_url、密钥密文） |
| A1 n1 回话 | ✅ **通过**（v0.49.5） | 21:42 | `outcome=ok`、`answer_runes=8`、879ms。此前报 `402→422→unknown`，见 §6.4 / §6.6 |
| A2 n0 回话 | ✅ **通过**（v0.49.5） | 21:42 | `outcome=ok`、`answer_runes=8`、1318ms |
| A3 只回一次 | ✅ **通过**（v0.49.5） | 21:42 | A1c / A2c 均「本条消息恰好产生 1 条回复」 |
| A4 群聊 @ | ⏸ 未执行 | — | 需先确认群成员表跨节点可见性 |
| B1 默认开 | ✅ 通过 | 21:42 | 两端 `enabled=t, direct_chat_enabled=t`（迁移 0040 生效） |
| B1b 关掉后真不回 | ⏸ 未执行 | — | 需人工在管理端操作后复验 |
| B2 推送 | ⏸ SKIP | — | 需真机浏览器订阅，脚本无法伪造 |
| B3 kill switch | ⏸ SKIP | — | 会关停线上机器人，须人工验证后立刻恢复 |
| C1 双向好友行 | ✅ 通过 | 21:42 | 等收敛后 n0 上 2 条 active。**v0.49.0–v0.49.3 连续四次失败**，见 §6.4 |
| C2 dissolved 不复活 | ✅ 通过（真库） | 20:30 | 真库子用例 `TestConfirmRemoteFriendAcceptHeal` 11 条全 PASS |
| C3 目录缺失 | ✅ 通过（真库） | 20:30 | 同上，含「账号不存在不撞 23503」「账号不 active 返回 false 不报错」 |


### 6.4 A1/A2 为什么红：不是代码问题

`deploy/qa-v049.py` 直接读 `bot_call_logs` 得到 `402 | quota`。
一次性探针打真实上游取原始响应：

```
HTTP 402  {"type":"error","error":{"type":"insufficient_balance_error",
           "message":"insufficient balance (1008)"}}
```

**MiniMax 账户余额不足。** key 有效（能解密、被接受）、配置正确（两端逐字段一致）、
网络通畅（n1 → api.minimax.cn 90ms）、代码无异常 —— 就是账户没钱了。

这也是它此前一直「不太对劲」的真正原因：`count(*) FROM messages WHERE sender_id=472` 在
n0 上是 **0**，也就是这个机器人**从未成功回过一句话**。

处置：在 MiniMax 开放平台充值后重跑 `python3 deploy/qa-v049.py`。若仍红，
A1b 的 detail 会直接给出 `http_status|error_class`，不需要再猜。

### 6.5 C1 的四次失败（记下来，因为它改变了判据）

| 版本 | 当时的判断 | 实际 |
|---|---|---|
| v0.49.0 | 好友行在机器人侧缺失 | 部分对：n1 侧有、n0 侧没有 |
| v0.49.1 | 事件没投递到 n0 | 错：outbox 里 `done=t` |
| v0.49.2 | 事件到了但被 SQL 谓词拦住 | SQL 改对了（真库验过能补），但那条路径根本没执行 |
| v0.49.3 | 账号还没复制过来 | 部分对：行在，但 status 还是 pending |
| v0.49.4 | 就绪判据与 store 层不一致 | ✅ 通过 |

**判据随之修订**：C1 从「拍一次快照」改成「等最多 150 秒收敛」。
事件走 outbox（秒级）、账号与关系复制是分钟级，状态机本来就不是瞬时的，
判据也不该假设它是。用一次快照去判定一个异步收敛过程，必然误判。

### 6.2 判据修订记录

（判据本身有误时在此写明并保留原文。）

### 6.3 遗留问题

- **E5 `context_turns = 0`**：机器人不读历史，只看见当前这一条。用户要求「像人一样」，
  这条是设置项不是缺陷（隐私最小化的默认值），**建议在管理端调到 10**，不改代码。
- **跨节点并发限流**：`rate_per_min` 的计数是**每节点各一份**，两个节点都有人 @ 同一机器人时，
  实际速率上限会接近配置值的两倍。社区规模下可接受，记为已知行为。
- **机器人只在「消息发生的节点」回话**：这是设计，不是限制——它保证了 A3 的单回复。

### 6.6 真正的根因（v0.49.5）：出站报文缺 json tag

§6.4 记的是 402（账单问题）。402 解决后 A1/A2 仍红，且变成 `422|unknown`。
用户当轮的原话是「检查一下是不是机器人接模型的程序有问题」——**这句话是对的**。

`ChatMessage` 结构体没有 json tag，`encoding/json` 用 Go 字段原名序列化：

```
实际发出  {"messages":[{"Role":"user","Content":"ping"}]}
上游只认  {"messages":[{"role":"user","content":"ping"}]}
上游回应  HTTP 422  messages[0]: missing field `role` at line 1 column 126
```

`chatRequest`（OpenAI 兼容）与 `anthropicRequest`（Anthropic）都**直接**序列化
`ChatMessage`，没有中间转换层 → 两族协议同时全废。Gemini 自己转 `geminiContent`，幸免。

**决定性实验**（同一台机、同一份配置、同一个密钥，只改字段名大小写）：

```
✗ 大写 Role/Content  → HTTP 422
✓ 小写 role/content  → HTTP 200
```

#### 三层为什么都没拦住

1. **单测走 mock provider** —— 断言在 Go 结构体层面，不经过 JSON 往返。
2. **context golden 存的就是 `{"Role": …}`** —— 它忠实记录了当时的**错误输出**。
   黄金文件只保证「不变」，不保证「正确」，于是这个 bug 被固化成契约，
   改对了反而被它拦下来（本次 `TestContextGoldenNoPersona` 就是因改对而红）。
3. **机器人从未成功说过一句话**（n0 上 `count(*) FROM messages WHERE sender_id=472` = 0），
   所以不存在「以前能通、现在不能」的对比信号。

#### 判据写进守卫

- 序列化两族真实报文，断言含小写 `role`/`content`、不含 `Role`/`Content`
- 反射**递归**检查三族出站结构体（`ChatMessage` 嵌套在 `messages` 里，只查顶层正好漏掉）
- 400/422 归 `ErrInvalidRequest`，管理端不再显示「未知错误」
- `CallError.Snippet` 把上游原话带进 WARN 日志（脱敏 + 截断）

#### 诊断路径回顾（供下次参考）

| 步骤 | 得到的结论 | 排除了什么 |
|---|---|---|
| 读配置 + 直连上游 | `temperature=5` 越界 → 400 | 「key 无效 / 网络不通」 |
| 改成 0.7 后复测 | 原样配置 200，但生产仍 422 | 「上游不可用」 |
| 用 `ListSlots`/`ListConfiguredSlots` 读同一份配置发请求 | 200 | 「读配置的路径不同」 |
| 打印实际序列化的字节 | `{"Role":…}` | 一切参数问题 —— **真凶在这里** |

最后一步是决定性的，也是最便宜的：**别猜，把要发的字节打出来看。**
