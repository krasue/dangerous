-- v0.14.0：Web Push 订阅（浏览器推送）。
--
-- 为什么需要这张表：WS 实时通道只在页面活着时有效。手机锁屏、App 被系统
-- 杀掉、浏览器切到后台被冻结 —— 这些时候消息其实已经落库，但用户收不到
-- 任何提示。Web Push 走浏览器厂商的推送服务（FCM / APNs / Mozilla autopush），
-- 由系统级 Service Worker 唤醒，是纯网页能做到的「离线也响」。
--
-- 存的是什么：endpoint（推送服务给该订阅的一次性 URL）、p256dh（UA 的
-- ECDH 公钥）、auth（16 字节认证密钥）。这三样用来把消息体加密成只有该设备
-- 能解的 aes128gcm 记录 —— 推送服务只负责搬运，看不到内容。
--
-- endpoint 全局唯一：一个浏览器 profile + 一个 SW 只会有一条有效订阅。
-- 换账号登录时该 endpoint 会「转移」到新账号（ON CONFLICT 改 account_id），
-- 否则前一个账号会持续收到后一个账号的通知。

CREATE TABLE IF NOT EXISTS push_subscriptions (
  id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  account_id BIGINT      NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  endpoint   TEXT        NOT NULL,
  p256dh     TEXT        NOT NULL,
  auth       TEXT        NOT NULL,
  -- 订阅来自哪个 WS 设备（device_key）。推送时用它跳过「这个设备明确在线」的情况。
  device_key TEXT        NOT NULL DEFAULT '',
  user_agent TEXT        NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_ok_at TIMESTAMPTZ,
  -- 连续失败计数：404/410 直接删订阅，其它错误累计到阈值后也在清理任务里摘掉。
  fail_count INTEGER     NOT NULL DEFAULT 0,
  CONSTRAINT push_subscriptions_endpoint_uq UNIQUE (endpoint),
  CONSTRAINT push_subscriptions_endpoint_len_check
    CHECK (char_length(endpoint) BETWEEN 12 AND 2048),
  CONSTRAINT push_subscriptions_p256dh_len_check
    CHECK (char_length(p256dh) BETWEEN 40 AND 200),
  CONSTRAINT push_subscriptions_auth_len_check
    CHECK (char_length(auth) BETWEEN 8 AND 100)
);

CREATE INDEX IF NOT EXISTS push_subscriptions_account_idx
  ON push_subscriptions (account_id);
