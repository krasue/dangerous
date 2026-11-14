-- ═════════════ 0040_bot_direct_default.sql · v0.49.0 ═════════════
-- 把 bot_settings.direct_chat_enabled 的默认值从 FALSE 改成 TRUE，并回填存量行。
--
-- ── 为什么 ──
-- 0018_ai_bot.sql:45 写的是 `DEFAULT FALSE`，理由是 D8「P0 不承载 1:1」。
-- 那个前提当时成立：机器人加不上好友，friend_requests 永远停在 pending，
-- 人类发私聊在 messages.go 的 not_friend 就被 403 挡住了 —— 所以「默认关」
-- 是一个用户看不见的预留位，不产生任何可见后果。
--
-- v0.48.0 推翻了那个前提（机器人自动通过好友申请，dispatch 的私聊分支真的会
-- 回话），默认值却没跟着改。于是这个开关的性质变了：
-- 它不再是「还没开放的能力的预留位」，而是**一个看起来存在、实际把功能关死的
-- 隐形闸门**。线上两个节点的 direct_chat_enabled 都是 false，用户在私聊里发消息，
-- bot/service.go 的 dispatch 在私聊分支第一行就 return ——
-- 零回复、零日志、零报错。故障的形状是「产品说功能做了，用户说机器人不理我，
-- 服务端什么都查不到」。
--
-- ── 为什么该改默认值，而不是让运维逐个去点开关 ──
-- 真正的 kill switch 是 bot_settings.enabled：一键停掉整个机器人子系统，
-- 语义清晰、后台有开关、关掉就是「这块功能停了」。
-- 「默认关闭」这个语义不该由第二个开关重复承担：两个开关都默认关，
-- 出了事就分不清「运维想停」还是「出厂设置没开」，而后者根本不是一个决定。
-- 产品裁决（v0.49.0）：和机器人聊天必须跟真人一样，不能有例外 ——
-- 例外只允许是「管理员明确关掉」，不允许是「默认值没改」。
--
-- ── 幂等 ──
-- SET DEFAULT 本身幂等；回填带 WHERE direct_chat_enabled = FALSE，
-- 重跑是空操作。本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT；
-- 只改 bot_settings 的默认值与数据，不改写 0001–0039。
--
-- 🔴 回填会连「运维手工关掉的私聊」一起打开，这是有意为之，不是疏忽：
--    本版的判据是「默认值不该再承担关闭语义」，而存量行里分不出
--    「因为默认值而关」和「有人真的想关」—— 这两者在库里长得一模一样。
--    选「一律打开」而不是「一律不动」，是因为前者的错误是可见的
--    （机器人开始回话，用户可以骂），后者的错误是不可见的（还是没人理）。
--    某个节点确实要停私聊时：迁移后在管理后台关掉即可，但请先确认那是业务决定。
--
-- 为什么不顺手把 updated_at 一起改：这一行不是管理员改的，是 schema 默认值的
-- 修正。动 updated_at 会让「谁在什么时候改过全局开关」这条审计线索失真，
-- 而它恰好是排查这类问题时唯一的抓手。

ALTER TABLE bot_settings ALTER COLUMN direct_chat_enabled SET DEFAULT TRUE;

UPDATE bot_settings
   SET direct_chat_enabled = TRUE
 WHERE direct_chat_enabled = FALSE;
