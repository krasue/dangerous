-- ═══════════════ 0048_bot_protocol_codebuddy_cli.sql · v0.59 ═══════════════
-- 放宽 bot_model_slots.protocol 的 CHECK 约束，加入 'codebuddy_cli'。
--
-- 背景：v0.59.0 给机器人加第四种大脑 —— 本机的 CodeBuddy CLI（codebuddy -p）。
-- 0018_ai_bot.sql 建表时协议白名单写死为三族，不放宽的话管理端一保存
-- protocol='codebuddy_cli' 就被 CHECK 拒绝（UpsertSlot 之前还会先被
-- isValidProtocol 挡住，所以这一层是双保险里的第二道）。
--
-- 🔴 不写死约束名：列级 CHECK 通常叫 bot_model_slots_protocol_check，
-- 但历史库可能被改过名。用 pg_constraint 动态找出「该表上定义里提到
-- openai_chat 的 CHECK」—— 那就是 0018 的旧白名单 —— 全部删掉再重建。
-- 只删匹配上的，别的表/别的 CHECK 一律不动。

BEGIN;

DO $$
DECLARE
  con record;
BEGIN
  FOR con IN
    SELECT c.conname
    FROM pg_constraint c
    WHERE c.conrelid = 'bot_model_slots'::regclass
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) ILIKE '%openai_chat%'
  LOOP
    EXECUTE format('ALTER TABLE bot_model_slots DROP CONSTRAINT %I', con.conname);
  END LOOP;
END
$$;

ALTER TABLE bot_model_slots
  ADD CONSTRAINT bot_model_slots_protocol_check
  CHECK (protocol IN (
    'openai_chat',
    'anthropic_messages',
    'gemini_generate',
    'codebuddy_cli'
  ));

COMMIT;
