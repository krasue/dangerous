# testdata：system 装配契约的对拍基准

v0.47.0（P1 角色卡）引入。每个文件固定一种「出站 system 文本应该长什么样」的事实，
改实现时先让它们继续相等，再谈别的。

## 装配契约（v0.50.3 起）

| 段 | 来源 | 由谁产出 |
|---|---|---|
| 角色卡分区 | `RenderSystemSection(persona)` | `buildContext`（作为唯一的 system 消息；无角色卡则不产） |
| ③ 记忆 | P2，未实现 | — |
| 槽位运行规则 | `bot_model_slots.system_prompt` | `buildCallParams`（追加在最后） |

🔴 **程序不内置任何系统提示**（v0.50.3 产品决策）。原来还有两段是代码常量 ——
① 平台规则、⑤ 输出约束后缀 —— 两者都已删除，不允许再加回来
（守卫：`TestNoHardcodedSystemPrompt`，它同时扫源码里的标识符）。

于是 `finalSystemText` 的规则极简：

- `buildContext` 只产「角色卡分区」这一段作为 system 消息；无角色卡时一条 system 都不产；
- `buildCallParams` 在它后面追加槽位提示词，各段用 `"\n"` 连接；
- **两部分都为空 → `finalSystemText` 为空串 → 一条 system 消息都不产**
  （三家适配器也都不发空的 system 字段 / 消息）。

## 文件

| 文件 | 钉住什么 |
|---|---|
| `context_no_persona.json` | 无角色卡、`context_turns=0` 时 `buildContext` 的完整输出。**只有一条 user 消息** —— 没有 system 占位。 |
| `context_no_persona_with_history.json` | 同上，`context_turns=8`：历史按 user/assistant 映射，system 仍不在这里。 |
| `system_text_no_persona_with_slot.txt` | 槽位提示词非空时的出站 system。v0.50.3 起内容**就是那段提示词本身**（`槽位规则`），没有任何追加。 |

有角色卡的出站 system **没有 golden**（角色卡正文由运营者写、内容不可预测），
它由 `TestContextPersonaSection` / `TestContextPersonaReachesWire` 做语义断言：
system 必须**逐字等于** `RenderSystemSection(persona)`，有槽位提示词时等于
`角色卡分区 + "\n" + 槽位提示词`。

## v0.50.3：删掉程序内置提示后，这里每个文件的去向

| 文件 | 去向 | 为什么 |
|---|---|---|
| `system_text_no_persona_empty_slot.txt` | **删除** | 它钉的是「默认路径的出站 system = ⑤后缀」。⑤后缀常量已删除，默认路径变成**空 system**；而「一条消息都没有」这件事空文件表达不了（空文件会被读成「期望一个换行」）。该事实改由 `TestSystemChannelEmptyWhenNoPrompt`（三个协议族 × 结构层 + wire 层）与 `TestNoHardcodedSystemPrompt` 承担，比 golden 更强。 |
| `system_text_no_persona_with_slot.txt` | **改写** | 由 `槽位规则\n直接给出结论，不要输出思考过程或推理步骤。\n` 改为 `槽位规则\n`。⑤后缀已删除，出站 system 只剩槽位提示词。 |
| `context_no_persona.json` | **未变** | 它钉的是 `buildContext` 的输出，这条路径本来就没有 system；①⑤两段与它无关。 |
| `context_no_persona_with_history.json` | **未变** | 同上。 |

即：**2 个文件未变、1 个改写、1 个删除**。删除与改写都是本次产品决策的
直接后果，不是为了让测试变绿。

## 规矩（踩过的坑，别再踩）

1. **不要用 golden 表达「什么都没有」**。空文件与「期望一个空行」在字节层面无法区分，
   这类事实写成行为断言（数 system 消息条数、看 wire 上的字段是否缺席）。
2. **不要在装配层做「按内容识别」**。v0.46 曾经把一个哨兵串当占位 system 塞进
   `buildContext`，`buildCallParams` 只好靠「内容恰好等于哨兵」来认领它 ——
   角色卡只要写同一句话就会误判。现在哨兵都没了，但这个写法随时可能被重新发明
   （守卫：`TestSystemChannelCarriesP2MemorySegment`）。
3. **有内容才发 system**。空 system 在 A 族是「多一条空消息」、在 B/C 族可能是 400，
   两边行为必须一致：都不发（`TestSystemChannelEmptyWhenNoPrompt`、
   `TestOpenAIEmptySystemSendsNoSystemMessage` / `TestAnthropicOmitsEmptySystem` /
   `TestGeminiOmitsEmptySystem`）。

## 历史（v0.47.0 ~ v0.50.2，仅供追溯）

这段时间里 ①平台规则（代码常量）与 ⑤输出约束后缀（代码常量）曾在 prompt 里，
所以 golden 记的是「①②④⑤ 拼起来的样子」，并且有一条「无角色卡 + 槽位为空 →
与 v0.46 逐字节相同」的回滚契约。v0.50.3 把两个常量一起删掉后，
那条回滚契约**被产品决策主动放弃**：现在的默认路径是「不发 system」。
如果要把行为改回旧版，需要恢复常量本身，而不是改回 golden。
