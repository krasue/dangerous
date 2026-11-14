# testdata：system 装配契约的对拍基准

v0.47.0（P1 角色卡）引入。每个文件固定一种「出站 system 文本应该长什么样」的事实，
改实现时先让它们继续相等，再谈别的。

## 装配契约（设计 §2 / §6.6）

| 段 | 来源 | 由谁产出 |
|---|---|---|
| ① 平台规则 | 代码常量 `PlatformRules` | `buildContext`（作为 system 消息） |
| ② 角色卡 | `RenderSystemSection(persona)` | 同上 |
| ③ 记忆 | P2，未实现 | — |
| ④ 槽位运行规则 | `bot_model_slots.system_prompt` | `buildCallParams` |
| ⑤ 输出约束后缀 | `DefaultSystemPromptSuffix` | `buildCallParams` |

`buildContext` **只产内容段**（①②）；没有角色卡时它一条 system 消息都不产。
`buildCallParams` 按 ①②→④→⑤ 的顺序收集并装配成**一条** `finalSystemText`，
各段之间一律用 `"\n"` 连接，然后双通道写（`CallParams.SystemPrompt` 与 `messages[0]`）。

## 文件

| 文件 | 钉住什么 |
|---|---|
| `context_no_persona.json` | 无角色卡、`context_turns=0` 时 `buildContext` 的完整输出。**只有一条 user 消息** —— 没有 system 占位。 |
| `context_no_persona_with_history.json` | 同上，`context_turns=8`：历史按 user/assistant 映射，system 仍不在这里。 |
| `system_text_no_persona_empty_slot.txt` | **默认路径**（无角色卡 + 槽位提示词为空）的出站 system。**必须与 v0.46 逐字节相同**（那里也刚好只有⑤后缀）。 |
| `system_text_no_persona_with_slot.txt` | 槽位提示词非空时的出站 system。内容与顺序同 v0.46，**仅分隔符不同**：v0.46 是 `槽位规则 + " " + 后缀`（单空格），v0.47.0 起是 `"\n"`。 |

## 那个分隔符差异，为什么接受

v0.46 只在「④槽位规则 + ⑤后缀」这一处拼字符串，用单空格；多段装配没有先例。
现在有 ①②④⑤ 四段，若让分隔符跟着「有没有角色卡」变（无卡用空格、有卡用换行），
同一份代码会长出两条分支，且半年后没人能从请求里看出某次为什么是空格。
**一条规则（一律换行）比逐字节兼容更重要**，代价只是这一处空格变成换行 ——
对模型行为没有影响。T08 写 CHANGELOG 时带上这句。

**唯一不允许变的是默认路径**（`system_text_no_persona_empty_slot.txt`）：那是
`system_prompt TEXT NOT NULL DEFAULT ''` 的默认值，也是回滚契约 ——
`UPDATE bot_profiles SET persona_id = NULL` 之后出站请求必须与旧版本一模一样。
