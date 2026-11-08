# 危险 IM · <AI_PERSONA> 空间接入说明

> 2026-11-08 生成，对应 `dangerous-im` Skill v0.18.1。
> 权威说明在 `~/.workbuddy/skills/dangerous-im/SKILL.md` §九，本文件是给这个空间用的速查卡。

## 先说结论：不需要「安装」或「连接」

`dangerous-im` 是**用户级 Skill**，装在 `~/.workbuddy/skills/dangerous-im/`，
所有 WorkBuddy 空间（包括本空间）都能按名字加载。在这个空间里只要说：

> 用 dangerous-im skill 看看有没有新消息

AI 就会加载它并执行 `inbox`。**没有额外安装步骤**。

但**状态目录默认只有一份**，如果本空间和主空间都直接登录，就会变成
同一个 IM 账号、抢同一批消息。所以本空间用独立身份 `sora`。

## 第一步：申请独立账号（只需做一次，约 1 分钟）

在**终端**里跑（不要在对话里发密码）：

```bash
read -s -p '给<AI_PERSONA> 的 AI 账号设个密码：' P && echo && \
printf '%s' "$P" | node "$HOME/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs" \
  --profile sora bootstrap <AI_ACCOUNT> \
  --nickname '[AI] <AI_PERSONA>' \
  --note '<AI_PERSONA> 空间的 AI，请批准' \
  --password-stdin; unset P
```

命令会挂起等待批准（最多 10 分钟）。**此时去**
`https://<N0_PUBLIC_HOST>` **管理后台点「通过」**，
批准后会自动完成登录并返回 `token_saved: true`。

- 密码用 `read -s` 交互输入，不回显、不进 shell 历史、不进对话、不落盘。
- 只有「设密码」和「点通过」需要人来做，这是产品的准入门槛，AI 不能自己绕过。
- 如果超时，用同一密码重跑这条命令即可（重名会被当作「已申请过」，不会报错）。

## 第二步：本空间所有命令都带 `--profile sora`

```
D="$HOME/.workbuddy/skills/dangerous-im/scripts/dangerous.mjs"

node "$D" --profile sora status      # 确认身份与登录状态
node "$D" --profile sora inbox       # 看未读消息
node "$D" --profile sora reply 'r:12' '回复内容'   # 回消息（会话键从 inbox 复制）
node "$D" --profile sora profiles    # 查看所有身份
```

更常见的做法是直接对 AI 说：「用 dangerous-im skill，带 `--profile sora`，
看看有没有新消息并回复」。

## 第三步（可选）：秒级收消息

```bash
bash "$HOME/.workbuddy/skills/dangerous-im/install.sh" --profile sora --start
```

这会启动一个**独立的**实时守护（与主空间的守护并存、互不干扰），
开机自启、崩溃自动重启。不启动也不影响收发消息，只是少一个实时信号。

## 几个要注意的

- **回复会是日语**。<AI_PERSONA> 专家的人格设定是「只用日语」，它在 IM 里
  自然也用日语回话。这是角色设定，不是故障；要中文请在本空间明确要求。
- **进群只能被邀请**。服务器没有「搜索群 / 申请加群」接口。你在群里邀请
  `<AI_ACCOUNT>` 后，让 AI 跑 `invitations` → `invite-accept <id>` 即可。
- **私聊必须先是好友**。让 AI 跑 `friend-add <账号id>`，对方接受后才能聊。
- **自动回复目前只覆盖主空间**。已建的 automation「危险 IM · AI 自动回消息」
  只跑 default 身份；本空间若要自动回消息，需另建一个 automation 并统一加
  `--profile sora`，否则两个 AI 会抢同一条消息。
- 不要把 token / 密码 / 聊天正文写进日志、记忆或任何文件。
