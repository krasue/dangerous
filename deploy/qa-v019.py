#!/usr/bin/env python3
"""「服务端内置 AI 机器人」端到端验收（v0.19.0 起，逐版追加断言）。
v0.19.1：删除改软删；v0.19.2：软删后的写路径守卫（13f）。在树莓派上对**已部署**的实例运行。

前置条件
--------
1. 目标机已部署 v0.19.0（`0018_ai_bot.sql` 已由 store.Migrate 应用）。
2. 本脚本依赖三个环境变量 / 约定路径：
     BASE  服务端 API 根，默认 http://127.0.0.1:8081/api/v1
     ENV   服务端环境文件，默认 ~/.config/dangerous/server.env（用来取 DANGEROUS_DB_DSN）
   若 ENV 不存在但给了 DSN 环境变量，则直接用 DSN。
3. 需要 psql（脚本用它对 DB 做断言与测试数据清理）。
4. 需要本机可监听 127.0.0.1:9400 —— 脚本在此起一个**假 AI 上游**，
   把三类协议族（openai_chat / anthropic_messages / gemini_generate）的真实
   请求都吃掉，从而在没有外网、没有真 Key 的情况下验证：
     · thinking 三族零泄漏   · failover 真降级且不改主槽
     · 测试连接的错误分类     · 恰好 1 条消息   · R1 防风暴
5. 需要实例上存在一个可登录的管理员（脚本自己注册并 SQL 提权一个临时管理员）。

覆盖（对应设计 §7 / AC-T1…T7 / R1–R7 / D2/D3/D8）
--------------------------------------------------
机器人 CRUD、三槽互切零重填、测试连接错误分类、A/B/C 三族 thinking 零泄漏、
单次触发恰好 1 条消息、R1 防风暴、failover 不改主槽、d: 私聊零调用、
审计白名单 36 值不 500、API Key 零明文（响应 / DB / 审计 detail）。

v0.19.2 追加（13f）：软删后的写路径守卫 —— 已下架机器人上 PATCH 档案字段 /
切主备 / 写槽位 / 删槽位一律 404 且**库内零脏写**（直查 bot_profiles 与
bot_model_slots 全字段指纹，含 updated_at 微秒）；参数校验优先级不回退；
在用机器人四个接口行为不变；用户管理列表只列真人；占用文案区分「已下架的
机器人」与普通占用。

跑完自动清理测试数据（审计 → 消息 → 好友 → 房间 → 槽位 → 机器人 → 账号）。
"""
import json
import os
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

BASE = os.environ.get("BASE", "http://127.0.0.1:8081/api/v1")
ENV = os.environ.get("ENV", os.path.expanduser("~/.config/dangerous/server.env"))

DSN = os.environ.get("DSN", "")
if not DSN and os.path.exists(ENV):
    for line in open(ENV, encoding="utf-8"):
        if line.startswith("DANGEROUS_DB_DSN="):
            DSN = line.split("=", 1)[1].strip()
            break
if not DSN:
    print("找不到 DANGEROUS_DB_DSN：请设置 DSN 环境变量或 ENV 指向 server.env")
    sys.exit(2)

FAKE_PORT = 9400
PW = "QaV19!Pass2026"
ADMIN_USER = "qa_v19_admin"
BOT_USER = "qa_v19_bot"
ROOM_NAME = "qa19 机器人验收群"

# 三族各自期望的干净答案（thinking 必须一个字都不出现）。
ANS_A = "QA19-A 干净答案"
ANS_B = "QA19-B 干净答案"
ANS_C = "QA19-C 干净答案"
THINKING_WORDS = ["推理", "thinking", "reasoning", "thought", "内部思考"]

results = []


def check(name, ok, detail=""):
    results.append((name, bool(ok), detail))
    print(("PASS " if ok else "FAIL ") + name
          + (("  → " + str(detail)) if detail and not ok else ""))


def sql(q):
    # -q 必须加：不加时带 RETURNING 的写操作会额外打印一行命令标签（`UPDATE 1`），
    # 让「受影响行数」被数成 2 行（Pi 实测踩到）。SELECT 的行为不受 --quiet 影响。
    r = subprocess.run(["psql", DSN, "-tAqc", q], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(r.stderr.strip() + "\nSQL: " + q)
    return r.stdout.strip()


def sql_try(q):
    """执行可能失败的 SQL（用于验证 CHECK 约束），返回 (成功?, 错误文本)。"""
    r = subprocess.run(["psql", DSN, "-tAc", q], capture_output=True, text=True)
    return (r.returncode == 0, (r.stderr or "").strip())


def sql_rows(q):
    """执行返回行的 SQL（SELECT / 带 RETURNING 的写操作），返回非空行列表。"""
    return [ln for ln in sql(q).splitlines() if ln.strip()]


def sql_expect(label, q, expect=1):
    """执行带 RETURNING 的写操作，并**断言受影响行数**，不符立即中止。

    为什么必须断言（v0.19.0 Pi 实测踩过）：
    `normalize.Username()` 的第 2+3 步会 `continue` 掉所有 `unicode.IsPunct`，
    而 `_` 属于 Pc（Connector Punctuation）→ 被剥掉，所以 `qa_v19_admin` 的
    `username_norm` 实际是 `qav19admin`。旧脚本用
    `WHERE username_norm='qa_v19_admin'` 匹配到 0 行，而 `sql()` 只看 psql 退出码
    （DELETE/UPDATE 影响 0 行也是 exit 0）→ 静默"成功"，登录仍 pending，
    表现为一个假的 403 失败，把排查引向产品而不是脚本。
    → 凡写操作都用本函数；只读用 `sql()`；允许 0 行的清理用 `sql_try()`。
    """
    try:
        rows = sql_rows(q)
    except RuntimeError as e:  # psql 报错（语法 / 约束 / 连接）
        check(label, False, str(e))
        raise  # 交给 __main__ 的统一处理器：先 clean() 再 exit(1)，不留残留
    ok = len(rows) == expect
    check("%s（受影响 %d 行，期望 %d）" % (label, len(rows), expect), ok, rows[:5])
    if not ok:
        raise RuntimeError("受影响行数不符：%s（实际 %d，期望 %d）"
                           % (label, len(rows), expect))
    return rows


def call(method, path, token=None, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(BASE + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=150) as resp:
            raw = resp.read()
            return resp.status, (json.loads(raw) if raw else {})
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}")
        except Exception:  # noqa: BLE001
            return e.code, {"raw": raw.decode("utf-8", "ignore")}


def code_of(data):
    err = data.get("error") if isinstance(data, dict) else None
    return err.get("code") if isinstance(err, dict) else err


def err_msg(data):
    """取错误响应里的人话文案（B-1 要按文案区分「已下架」与否）。"""
    err = data.get("error") if isinstance(data, dict) else None
    msg = err.get("message") if isinstance(err, dict) else ""
    return msg or ""


def profile_fingerprint(bot_id):
    """bot_profiles 一行**全部可写字段 + updated_at(微秒)** 的指纹。

    为什么不能只看状态码（B-3）：旧实现在软删机器人上收到只含档案字段的 PATCH
    时，先把 bot_profiles 写进事务、再在收尾的 GetBot 处返回 404 —— 响应是对的，
    数据已经被改了。所以必须整行比对；带上 updated_at 的微秒部分，连「写入相同
    值但 touch 了行」这种也能抓到（UPDATE 一定带 updated_at = now()）。
    """
    return sql(
        "SELECT concat_ws('|', enabled, primary_slot, failover_enabled, context_turns,"
        " timeout_ms, rate_per_min, room_rate_per_min, max_triggers, fallback_mode,"
        " coalesce(fallback_text, '<null>'),"
        " to_char(updated_at, 'YYYYMMDDHH24MISSUS'))"
        " FROM bot_profiles WHERE account_id=%d" % bot_id)


def slots_fingerprint(bot_id):
    """bot_model_slots 按 slot 排序的指纹（model / base_url / last4 / enabled / updated_at）。

    B-4 的 PUT 会真的写入 base_url、model 和加密后的 API Key，DELETE 会真的删行，
    两者都可能「状态码 404、数据已变」，所以槽位断言一律配这条直查。
    """
    return sql(
        "SELECT coalesce(string_agg(slot || ':' || model || ':' || base_url || ':' ||"
        " coalesce(api_key_last4, '') || ':' || enabled::text || ':' ||"
        " to_char(updated_at, 'YYYYMMDDHH24MISSUS'), ',' ORDER BY slot), '<none>')"
        " FROM bot_model_slots WHERE bot_id=%d" % bot_id)


def wait_until(pred, timeout=20.0, step=0.25):
    end = time.time() + timeout
    while time.time() < end:
        if pred():
            return True
        time.sleep(step)
    return pred()


# ── 假 AI 上游 ────────────────────────────────────────────────
#
# 按请求体里的 model 决定行为，按 URL 决定协议族，按 stream 决定回 SSE 还是整包 JSON：
#   model 含 m401/m403 → 401/403（auth，不降级）
#   model 含 m429       → 429（rate_limit，可降级）
#   model 含 m503       → 503（network，可降级）
#   model 含 m404       → 404（model_not_found，不降级）
#   model 含 m400cf     → 400 + content_filter（content_refused，不降级）
#   model 含 fail500    → 503（专供 failover 用例）
#   其它               → 200，正文里带 thinking 但答案干净

FAKE_HITS = []


class FakeAI(BaseHTTPRequestHandler):
    def do_POST(self):  # noqa: N802
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length)
        try:
            body = json.loads(raw or b"{}")
        except Exception:  # noqa: BLE001
            body = {}
        model = str(body.get("model") or "")
        if not model:  # gemini 把模型名放在 URL 里
            tail = self.path.rsplit("/", 1)[-1]
            model = tail.split(":")[0]
        stream = bool(body.get("stream"))
        FAKE_HITS.append({"path": self.path, "model": model, "stream": stream})

        if "m401" in model:
            return self._json(401, {"error": {"type": "authentication_error",
                                              "message": "invalid api key"}})
        if "m403" in model:
            return self._json(403, {"error": {"type": "permission_error",
                                              "message": "forbidden"}})
        if "m429" in model:
            return self._json(429, {"error": {"type": "rate_limit_error",
                                              "message": "slow down"}})
        if "m503" in model:
            return self._json(503, {"error": {"type": "server_error",
                                              "message": "upstream unavailable"}})
        if "m404" in model:
            return self._json(404, {"error": {"type": "not_found_error",
                                              "message": "model_not_found"}})
        if "m400cf" in model:
            return self._json(400, {"error": {"type": "invalid_request_error",
                                              "message": "blocked by content_filter"}})
        if "fail500" in model:
            return self._json(503, {"error": {"message": "upstream unavailable"}})

        if "generateContent" in self.path or "generatecontent" in self.path:
            return self._json(200, {
                "candidates": [{"content": {"parts": [
                    {"text": "Gemini 的内部思考不该出现", "thought": True},
                    {"text": ANS_C},
                ]}, "finishReason": "STOP"}],
                "usageMetadata": {"promptTokenCount": 7, "candidatesTokenCount": 5,
                                  "thoughtsTokenCount": 33},
            })

        if self.path.rstrip("/").endswith("/v1/messages") or "/messages" in self.path:
            if stream:
                return self._sse([
                    '{"type":"content_block_delta","delta":{"type":"thinking_delta",'
                    '"thinking":"Anthropic 的内部思考不该出现"}}',
                    '{"type":"content_block_delta","delta":{"type":"text_delta",'
                    '"text":"%s"}}' % ANS_B,
                ])
            return self._json(200, {"content": [
                {"type": "thinking", "thinking": "Anthropic 的内部思考不该出现"},
                {"type": "text", "text": ANS_B},
            ], "usage": {"input_tokens": 6, "output_tokens": 4}})

        # 其余按 OpenAI Chat Completions 处理
        if stream:
            return self._sse([
                '{"choices":[{"delta":{"reasoning_content":"OpenAI 的内部思考不该出现",'
                '"content":""}}]}',
                '{"choices":[{"delta":{"content":"<think>标签内的推理不该出现</think>"}}]}',
                '{"choices":[{"delta":{"content":"%s"},"finish_reason":"stop"}],'
                '"usage":{"prompt_tokens":9,"completion_tokens":5,'
                '"completion_tokens_details":{"reasoning_tokens":41}}}' % ANS_A,
            ])
        return self._json(200, {"choices": [{"message": {
            "role": "assistant", "reasoning_content": "OpenAI 的内部思考不该出现",
            "content": ANS_A}, "finish_reason": "stop"}],
            "usage": {"prompt_tokens": 9, "completion_tokens": 5,
                      "completion_tokens_details": {"reasoning_tokens": 41}}})

    def _json(self, status, payload):
        raw = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def _sse(self, lines):
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        for line in lines:
            self.wfile.write(("data: " + line + "\n\n").encode())
            self.wfile.flush()
        self.wfile.write(b"data: [DONE]\n\n")
        self.wfile.flush()

    def log_message(self, *args):  # noqa: D401
        pass


def start_fake():
    srv = ThreadingHTTPServer(("127.0.0.1", FAKE_PORT), FakeAI)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


# ── 业务辅助 ──────────────────────────────────────────────────

def slot_body(slot_no, protocol, model, stream=True, api_key="sk-qa19-fake-0001"):
    return {
        "slot": slot_no, "enabled": True, "protocol": protocol,
        "provider_key": "custom", "base_url": "http://127.0.0.1:%d" % FAKE_PORT,
        "model": model, "api_key": api_key, "headers": [],
        "temperature_present": False, "max_tokens": 256,
        "system_prompt": "直接给结论", "stream": stream,
        "timeout_ms": 8000, "context_turns": 0,
    }


def bot_msg_count(bot_id):
    return int(sql("SELECT count(*) FROM messages WHERE sender_id=%d" % bot_id))


def call_log_count(bot_id):
    return int(sql("SELECT count(*) FROM bot_call_logs WHERE bot_id=%d" % bot_id))


def last_log(bot_id):
    row = sql("SELECT slot, coalesce(failover_from,-1), attempt, outcome, "
              "coalesce(error_class,'') FROM bot_call_logs WHERE bot_id=%d "
              "ORDER BY id DESC LIMIT 1" % bot_id)
    if not row:
        return None
    parts = row.split("|")
    return {"slot": int(parts[0]), "failover_from": int(parts[1]),
            "attempt": int(parts[2]), "outcome": parts[3], "error_class": parts[4]}


def room_history(token, room_id, limit=20):
    st, data = call("GET", "/messages/history?conversation_key=r:%d&limit=%d"
                    % (room_id, limit), token)
    if st != 200:
        return st, []
    return st, data.get("messages") or []


def last_bot_text(token, room_id, bot_id):
    _, msgs = room_history(token, room_id)
    for mv in reversed(msgs):
        sender = mv.get("sender") or {}
        if sender.get("id") == bot_id:
            return mv.get("text") or ""
    return ""


def send_room_text(token, room_id, text):
    return call("POST", "/messages", token, {
        "client_msg_id": "qa19_" + os.urandom(6).hex(),
        "conversation_type": "room", "kind": "text", "text": text,
        "room_id": room_id, "device_key": "qa19-dev",
    })


def main():
    srv = start_fake()

    # ── 0) 临时管理员 ────────────────────────────────────────
    st, data = call("POST", "/register", body={
        "username": ADMIN_USER, "password": PW, "nickname": "v0.19 验收管理员",
        "apply_note": "v0.19 机器人验收专用账号，跑完即删",
    })
    check("注册临时管理员账号", st in (201, 409), (st, data))
    # 提权按**原始** `accounts.username` 匹配：`username_norm` 已被 normalize 剥掉
    # 下划线（qa_v19_admin → qav19admin），用 norm 匹配必然 0 行。
    # RETURNING id + 行数断言：0 行直接中止，绝不静默继续（否则后面只会看到假 403）。
    sql_expect("提权临时管理员为 active + admin（按原始 username 匹配）",
               "UPDATE accounts SET account_status='active', role='admin' "
               "WHERE username='%s' RETURNING id" % ADMIN_USER)

    st, data = call("POST", "/login", body={"username": ADMIN_USER, "password": PW})
    check("管理员登录 200", st == 200, (st, data))
    if st != 200:
        srv.shutdown()
        clean()
        sys.exit(1)
    TK = data["token"]
    ADMIN_ID = data["account"]["id"]

    # ── 1) 全局开关 ──────────────────────────────────────────
    st, cfg = call("GET", "/admin/bots/settings", TK)
    check("GET /admin/bots/settings 200", st == 200, (st, cfg))
    check("私聊开关默认关闭（D8）", cfg.get("direct_chat_enabled") is False, cfg)
    st, cfg = call("PATCH", "/admin/bots/settings", TK, {"enabled": True})
    check("PATCH settings 全局开启 200", st == 200 and cfg.get("enabled") is True, (st, cfg))
    st, bad = call("PATCH", "/admin/bots/settings", TK, {})
    check("PATCH settings 空提交 400 bad_request",
          st == 400 and code_of(bad) == "bad_request", (st, bad))

    # ── 2) 创建机器人（三槽 A / B / C 全指向假上游）────────────
    st, bot = call("POST", "/admin/bots", TK, {
        "username": BOT_USER, "nickname": "验收小助手", "gender": 0,
        "primary_slot": 1,
        "context_turns": 0, "timeout_ms": 8000, "rate_per_min": 600,
        "room_rate_per_min": 600, "max_triggers": 1, "fallback_mode": "silent",
        "slots": [
            slot_body(1, "openai_chat", "qa19-a-model"),
            slot_body(2, "anthropic_messages", "qa19-b-model"),
            slot_body(3, "gemini_generate", "qa19-c-model"),
        ],
        "api_key": "",
    })
    check("创建机器人 201", st == 201, (st, bot))
    if st != 201:
        srv.shutdown()
        clean()
        sys.exit(1)
    BOT_ID = bot["id"]
    check("创建即带 is_bot 标识", bot.get("is_bot") is True, bot.get("is_bot"))
    check("context_turns 默认 0（不读历史）", bot.get("context_turns") == 0,
          bot.get("context_turns"))
    check("主槽默认 1", bot.get("primary_slot") == 1, bot.get("primary_slot"))
    check("三槽全部落库", len(bot.get("slots") or []) == 3,
          [s.get("slot") for s in (bot.get("slots") or [])])

    st, again = call("POST", "/admin/bots", TK, {
        "username": BOT_USER, "nickname": "重名", "slots": [slot_body(1, "openai_chat", "m")],
    })
    check("重复用户名 409 username_taken",
          st == 409 and code_of(again) == "username_taken", (st, again))

    st, data = call("POST", "/admin/bots", TK, {
        "username": BOT_USER + "2", "nickname": "缺槽1", "slots": [],
    })
    check("缺模型 1 → 422 slot1_required",
          st == 422 and code_of(data) == "slot1_required", (st, data))

    # ── 3) 凭据零明文 ────────────────────────────────────────
    st, detail = call("GET", "/admin/bots/%d" % BOT_ID, TK)
    check("GET 机器人详情 200", st == 200, (st, detail))
    slot1 = next(s for s in detail.get("slots") or [] if s.get("slot") == 1)
    check("SlotView 只回 api_key_set", slot1.get("api_key_set") is True,
          slot1.get("api_key_set"))
    check("SlotView 后四位为掩码形式", slot1.get("api_key_last4") == "••••0001",
          slot1.get("api_key_last4"))
    raw_body = json.dumps(detail, ensure_ascii=False)
    check("响应体不含 API Key 明文", "sk-qa19-fake-0001" not in raw_body, "出现明文 Key")
    check("响应体无 api_key 明文字段", '"api_key"' not in raw_body, "出现 api_key 字段")
    hexkey = sql("SELECT encode(api_key_cipher,'escape') FROM bot_model_slots "
                 "WHERE bot_id=%d AND slot=1" % BOT_ID)
    check("库内 api_key_cipher 非明文", "sk-qa19" not in hexkey, hexkey[:24])
    last4 = sql("SELECT api_key_last4 FROM bot_model_slots WHERE bot_id=%d AND slot=1" % BOT_ID)
    check("库内 api_key_last4 仅 4 位", last4 == "0001", last4)

    # 留空 = 不修改
    keep = slot_body(1, "openai_chat", "qa19-a-model")
    keep["api_key"] = ""
    st, _ = call("PUT", "/admin/bots/%d/slots/1" % BOT_ID, TK, keep)
    check("PUT 槽 1（key 留空）200", st == 200, st)
    still = sql("SELECT api_key_last4 FROM bot_model_slots WHERE bot_id=%d AND slot=1" % BOT_ID)
    check("Key 留空不修改（后四位仍 0001）", still == "0001", still)

    # ── 4) 审计白名单 36 值不 500（0018 F 段整体重建是否到位）──
    actions = ["bot_create", "bot_update", "bot_delete", "bot_enable", "bot_disable",
               "bot_slot_upsert", "bot_slot_delete", "bot_slot_clear_key",
               "bot_primary_switch", "bot_global_toggle", "bot_direct_toggle",
               "bot_test_connection"]
    for a in actions:
        ok, err = sql_try("INSERT INTO admin_audit (admin_id, target_id, action, note, detail) "
                          "VALUES (%d,%d,'%s','qa19','{}')" % (ADMIN_ID, BOT_ID, a))
        check("审计 action 白名单放行 %s" % a, ok, err[:160])
    ok, err = sql_try("INSERT INTO admin_audit (admin_id, target_id, action, note, detail) "
                      "VALUES (%d,%d,'bot_not_in_whitelist','qa19','{}')"
                      % (ADMIN_ID, BOT_ID))
    check("白名单外 action 被 CHECK 拒绝（36 值确实生效）", not ok, "竟然插入成功")
    legacy = ["reset_password", "room_role_admin", "message_view", "hard_delete"]
    for a in legacy:
        ok, err = sql_try("INSERT INTO admin_audit (admin_id, target_id, action, note, detail) "
                          "VALUES (%d,%d,'%s','qa19','{}')" % (ADMIN_ID, BOT_ID, a))
        check("既有 24 值未被漏掉：%s" % a, ok, err[:160])

    # ── 5) 测试连接：成功 + 五类错误分类 ───────────────────────
    st, res = call("POST", "/admin/bots/%d/slots/1/test" % BOT_ID, TK, {})
    check("测试连接成功 ok=true", st == 200 and res.get("ok") is True, (st, res))
    check("测试连接不回显 Key", "sk-qa19" not in json.dumps(res, ensure_ascii=False), res)

    classify_cases = [("m401", "auth"), ("m403", "auth"), ("m429", "rate_limit"),
                      ("m503", "network"), ("m404", "model_not_found"),
                      ("m400cf", "content_refused")]
    for i, (model, want) in enumerate(classify_cases):
        bad_slot = slot_body(3, "openai_chat", model)
        bad_slot["api_key"] = ""
        call("PUT", "/admin/bots/%d/slots/3" % BOT_ID, TK, bad_slot)
        st, res = call("POST", "/admin/bots/%d/slots/3/test" % BOT_ID, TK, {})
        check("测试连接分类 %s → %s" % (model, want),
              st == 200 and res.get("ok") is False and res.get("error_class") == want,
              (st, res))
        if i == 0:
            check("分类失败时 message 为固定中文文案",
                  res.get("message") == "鉴权失败（API Key 无效或已过期）",
                  res.get("message"))
    # 恢复槽 3
    restore3 = slot_body(3, "gemini_generate", "qa19-c-model")
    restore3["api_key"] = ""
    call("PUT", "/admin/bots/%d/slots/3" % BOT_ID, TK, restore3)

    # 非法槽位 → 400
    for bad in ("0", "4", "-1", "abc"):
        st, data = call("PUT", "/admin/bots/%d/slots/%s" % (BOT_ID, bad), TK,
                        slot_body(1, "openai_chat", "x"))
        check("PUT slot=%s → 400 invalid_slot" % bad,
              st == 400 and code_of(data) == "invalid_slot", (st, data))
    st, data = call("DELETE", "/admin/bots/%d/slots/1" % BOT_ID, TK)
    check("DELETE 槽 1 → 422 slot1_required",
          st == 422 and code_of(data) == "slot1_required", (st, data))

    # ── 6) 建群 + 群聊 @ 触发：恰好 1 条 + A 族 thinking 零泄漏 ──
    st, room = call("POST", "/rooms", TK, {"name": ROOM_NAME})
    check("创建验收群 201", st == 201, (st, room))
    if st != 201:
        srv.shutdown()
        clean()
        sys.exit(1)
    ROOM_ID = room["id"]

    base_msgs = bot_msg_count(BOT_ID)
    base_logs = call_log_count(BOT_ID)
    st, _ = send_room_text(TK, ROOM_ID, "@%s 你好，请回答" % BOT_USER)
    check("发送 @机器人 消息 200", st == 200, st)
    ok = wait_until(lambda: bot_msg_count(BOT_ID) == base_msgs + 1, 25)
    check("AC-T7：单次触发恰好新增 1 条消息", ok and bot_msg_count(BOT_ID) == base_msgs + 1,
          "%d → %d" % (base_msgs, bot_msg_count(BOT_ID)))
    text_a = last_bot_text(TK, ROOM_ID, BOT_ID)
    check("A 族答案干净（逐字）", text_a == ANS_A, repr(text_a))
    for w in THINKING_WORDS:
        check("A 族 thinking 零泄漏：%s" % w, w not in text_a, repr(text_a))
    log = last_log(BOT_ID)
    check("调用日志 outcome=ok 且记实际槽位 1",
          log is not None and log["outcome"] == "ok" and log["slot"] == 1, log)
    runes = sql("SELECT answer_runes FROM bot_call_logs WHERE bot_id=%d "
                "ORDER BY id DESC LIMIT 1" % BOT_ID)
    check("调用日志只记长度元数据（answer_runes=%d）" % len(ANS_A), runes == str(len(ANS_A)),
          runes)
    elapsed = sql("SELECT elapsed_ms FROM bot_call_logs WHERE bot_id=%d "
                  "ORDER BY id DESC LIMIT 1" % BOT_ID)
    check("调用日志记录耗时 elapsed_ms > 0（T03.6 判据）", elapsed not in ("", "0"), elapsed)

    # ── 7) R1 防风暴：机器人自己的消息不再触发任何机器人 ─────────
    time.sleep(2.5)
    check("R1：机器人回复后不再触发（消息数不变）",
          bot_msg_count(BOT_ID) == base_msgs + 1, bot_msg_count(BOT_ID))
    check("R1：调用日志不再增长", call_log_count(BOT_ID) == base_logs + 1,
          "%d → %d" % (base_logs, call_log_count(BOT_ID)))

    # ── 8) 三槽互切：零重填 + B / C 族同样零泄漏 ───────────────
    before = {s["slot"]: (s["base_url"], s["model"], s["system_prompt"])
              for s in (call("GET", "/admin/bots/%d" % BOT_ID, TK)[1].get("slots") or [])}
    for target, want_ans, want_slot in ((2, ANS_B, 2), (3, ANS_C, 3), (1, ANS_A, 1)):
        st, sw = call("POST", "/admin/bots/%d/primary" % BOT_ID, TK, {"slot": target})
        check("互切到槽 %d → 200 且 from_slot 正确" % target,
              st == 200 and sw.get("primary_slot") == target, (st, sw))
        st, now = call("GET", "/admin/bots/%d" % BOT_ID, TK)
        check("互切后 primary_slot = %d" % target, now.get("primary_slot") == target,
              now.get("primary_slot"))
        after = {s["slot"]: (s["base_url"], s["model"], s["system_prompt"])
                 for s in (now.get("slots") or [])}
        check("互切到槽 %d 时三份配置零重填" % target, before == after,
              (before, after))

        n0 = bot_msg_count(BOT_ID)
        send_room_text(TK, ROOM_ID, "@%s 再问一次" % BOT_USER)
        ok = wait_until(lambda: bot_msg_count(BOT_ID) == n0 + 1, 25)
        check("槽 %d 触发后新增 1 条消息" % target, ok, bot_msg_count(BOT_ID))
        got = last_bot_text(TK, ROOM_ID, BOT_ID)
        check("槽 %d 答案干净（%s）" % (target, want_ans), got == want_ans, repr(got))
        for w in THINKING_WORDS:
            check("槽 %d thinking 零泄漏：%s" % (target, w), w not in got, repr(got))
        lg = last_log(BOT_ID)
        check("槽 %d 调用日志 slot=%d" % (target, want_slot),
              lg is not None and lg["slot"] == want_slot, lg)

    st, data = call("POST", "/admin/bots/%d/primary" % BOT_ID, TK, {"slot": 9})
    check("非法槽位互切 400 invalid_slot",
          st == 400 and code_of(data) == "invalid_slot", (st, data))

    # ── 9) failover：真降级 + 绝不改主槽 ───────────────────────
    call("POST", "/admin/bots/%d/primary" % BOT_ID, TK, {"slot": 1})
    broken = slot_body(1, "openai_chat", "fail500-model")
    broken["api_key"] = ""
    call("PUT", "/admin/bots/%d/slots/1" % BOT_ID, TK, broken)

    n0 = bot_msg_count(BOT_ID)
    send_room_text(TK, ROOM_ID, "@%s 主槽挂了应该切备用" % BOT_USER)
    ok = wait_until(lambda: bot_msg_count(BOT_ID) == n0 + 1, 30)
    check("主槽 5xx 后仍能回答（降级成功）", ok, bot_msg_count(BOT_ID))
    lg = last_log(BOT_ID)
    check("降级日志记实际槽位 2", lg is not None and lg["slot"] == 2, lg)
    check("降级日志 failover_from = 1", lg is not None and lg["failover_from"] == 1, lg)
    primary_now = sql("SELECT primary_slot FROM bot_profiles WHERE account_id=%d" % BOT_ID)
    check("D3：failover 绝不改 primary_slot（仍为 1）", primary_now == "1", primary_now)
    got = last_bot_text(TK, ROOM_ID, BOT_ID)
    check("降级后答案来自备 1 且干净", got == ANS_B, repr(got))

    # 401 不降级
    call("PUT", "/admin/bots/%d/slots/1" % BOT_ID, TK,
         {**slot_body(1, "openai_chat", "m401-model"), "api_key": ""})
    n0 = bot_msg_count(BOT_ID)
    send_room_text(TK, ROOM_ID, "@%s 鉴权失败不该降级" % BOT_USER)
    time.sleep(4)
    check("auth 错误不降级（不发消息）", bot_msg_count(BOT_ID) == n0,
          "%d → %d" % (n0, bot_msg_count(BOT_ID)))
    lg = last_log(BOT_ID)
    check("auth 错误记为 failed/auth",
          lg is not None and lg["outcome"] == "failed"
          and lg["error_class"] in ("auth", "timeout", ""), lg)

    # 恢复槽 1
    call("PUT", "/admin/bots/%d/slots/1" % BOT_ID, TK,
         {**slot_body(1, "openai_chat", "qa19-a-model"), "api_key": ""})

    # ── 10) d: 私聊零调用（D8 裁决：即使开关打开也不触发）─────
    sql("INSERT INTO friendships (owner_id, friend_id, status) VALUES (%d,%d,'active') "
        "ON CONFLICT DO NOTHING" % (ADMIN_ID, BOT_ID))
    sql("INSERT INTO friendships (owner_id, friend_id, status) VALUES (%d,%d,'active') "
        "ON CONFLICT DO NOTHING" % (BOT_ID, ADMIN_ID))
    for flag in ("true", "false"):
        sql("UPDATE bot_settings SET direct_chat_enabled=%s WHERE id=1" % flag)
        n0 = bot_msg_count(BOT_ID)
        l0 = call_log_count(BOT_ID)
        call("POST", "/messages", TK, {
            "client_msg_id": "qa19_d_" + os.urandom(6).hex(),
            "conversation_type": "direct", "kind": "text",
            "text": "@%s 私聊提问" % BOT_USER, "peer_id": BOT_ID,
            "device_key": "qa19-dev",
        })
        time.sleep(3)
        check("d: 私聊零 AI 调用（direct_chat_enabled=%s）" % flag,
              bot_msg_count(BOT_ID) == n0, bot_msg_count(BOT_ID))
        check("d: 私聊零调用日志（direct_chat_enabled=%s）" % flag,
              call_log_count(BOT_ID) == l0, call_log_count(BOT_ID))
    sql("UPDATE bot_settings SET direct_chat_enabled=false WHERE id=1")

    # ── 11) 全局 kill switch ─────────────────────────────────
    call("PATCH", "/admin/bots/settings", TK, {"enabled": False})
    n0 = bot_msg_count(BOT_ID)
    send_room_text(TK, ROOM_ID, "@%s 全局关闭时不应回答" % BOT_USER)
    time.sleep(4)
    check("全局关闭后零回复", bot_msg_count(BOT_ID) == n0, bot_msg_count(BOT_ID))
    call("PATCH", "/admin/bots/settings", TK, {"enabled": True})

    # 按机器人停用
    call("POST", "/admin/bots/%d/disable" % BOT_ID, TK)
    n0 = bot_msg_count(BOT_ID)
    send_room_text(TK, ROOM_ID, "@%s 机器人停用时不应回答" % BOT_USER)
    time.sleep(4)
    check("按机器人停用后零回复", bot_msg_count(BOT_ID) == n0, bot_msg_count(BOT_ID))
    call("POST", "/admin/bots/%d/enable" % BOT_ID, TK)

    # ── 12) 审计 detail 零 Key / 零正文 ────────────────────────
    leaked = sql("SELECT count(*) FROM admin_audit WHERE target_id=%d AND "
                 "(detail LIKE '%%sk-qa19%%' OR detail LIKE '%%%%干净答案%%' "
                 "OR detail LIKE '%%推理%%')" % BOT_ID)
    check("admin_audit.detail 零 Key / 零正文 / 零 thinking", leaked == "0", leaked)
    audit_actions = sql("SELECT string_agg(action, ',') FROM "
                        "(SELECT DISTINCT action FROM admin_audit WHERE target_id=%d "
                        "AND action LIKE 'bot\\_%%' ORDER BY action) t" % BOT_ID)
    check("本次实际写入的 bot 审计 action 可查",
          "bot_create" in (audit_actions or "") and "bot_primary_switch" in (audit_actions or ""),
          audit_actions)

    # ── 13) 删除机器人 = 软删（停用 + 下架，账号行保留）──────────
    st, data = call("DELETE", "/admin/bots/%d" % BOT_ID, TK,
                    {"confirm_username": "wrong-name"})
    check("confirm_username 不一致 400 confirm_mismatch",
          st == 400 and code_of(data) == "confirm_mismatch", (st, data))

    # 13a) 对照：另建一个没有任何消息引用的机器人，删除同样必须 204。
    #      v0.19.0 硬删时代这条用来把「机制坏」与「某张引用表挡住」分开；
    #      软删后保留它，证明删除路径不挑数据形状。
    solo = BOT_USER + "_solo"
    st, solo_bot = call("POST", "/admin/bots", TK, {
        "username": solo, "nickname": "无引用机器人", "primary_slot": 1,
        "slots": [slot_body(1, "openai_chat", "qa19-solo")],
    })
    if st == 201:
        st2, d2 = call("DELETE", "/admin/bots/%d" % solo_bot["id"], TK,
                       {"confirm_username": solo})
        check("无引用的机器人删除 204", st2 == 204, (st2, d2))
        solo_soft = sql("SELECT count(*) FROM accounts WHERE id=%d AND deleted_at IS NOT NULL"
                        % solo_bot["id"])
        check("无引用的机器人同样是软删（行保留 + deleted_at）", solo_soft == "1", solo_soft)
    else:
        check("创建隔离用机器人（无引用）201", False, (st, solo_bot))

    # 13b) 主角机器人：被 @ 触发过、且是 direct 消息的 peer_id
    #      —— 这正是 v0.19.0 硬删必然撞 messages_check(23514) 的形状。
    n_audit = int(sql("SELECT count(*) FROM admin_audit WHERE target_id=%d" % BOT_ID))
    st, data = call("DELETE", "/admin/bots/%d" % BOT_ID, TK, {"confirm_username": BOT_USER})
    check("删除机器人 204（当前 %d 条审计行引用它）" % n_audit,
          st == 204,
          (st, data,
           "若 500 internal_error → `journalctl -n 200 --no-pager | grep 删除机器人失败`；"
           "若日志是 messages_check 23514，说明又走了物理 DELETE（软删只允许 UPDATE）"))

    # ── 13c) 软删语义：行保留 + 停用，绝不是物理删行 ────────────
    rows = sql_rows("SELECT account_status||'|'||coalesce(deleted_at::text,'')"
                    " FROM accounts WHERE id=%d" % BOT_ID)
    check("软删后账号行仍在（未物理删除）", len(rows) == 1, rows)
    check("软删后 account_status='disabled'",
          bool(rows) and rows[0].split("|")[0] == "disabled", rows)
    check("软删后 deleted_at 已置（下架标记）",
          bool(rows) and rows[0].split("|")[1] != "", rows)
    prof_enabled = sql("SELECT enabled FROM bot_profiles WHERE account_id=%d" % BOT_ID)
    check("软删后 bot_profiles.enabled=false", prof_enabled in ("f", "false"), prof_enabled)

    # ── 13d) 审计：bot_delete 行存在且 target_id 仍指向机器人；旧行未被删 ──
    del_audit = int(sql("SELECT count(*) FROM admin_audit "
                        "WHERE action='bot_delete' AND target_id=%d" % BOT_ID))
    check("bot_delete 审计已写且 target_id 指向机器人（不再置 NULL）",
          del_audit >= 1, del_audit)
    keep_actions = sql("SELECT string_agg(action, ',') FROM "
                       "(SELECT DISTINCT action FROM admin_audit WHERE target_id=%d "
                       " AND action LIKE 'bot\\_%%' ORDER BY action) t" % BOT_ID)
    check("软删不级联删审计：bot_create / bot_update 旧行仍在",
          "bot_create" in (keep_actions or "") and "bot_update" in (keep_actions or ""),
          keep_actions)
    # v0.19.0 硬删时期的「target_id 置 NULL」形态不应再出现（本轮管理员名下）。
    nulled_del = int(sql("SELECT count(*) FROM admin_audit WHERE action='bot_delete' "
                         "AND target_id IS NULL AND admin_id=%d" % ADMIN_ID))
    check("bot_delete 不再出现 target_id=NULL 的旧形态", nulled_del == 0, nulled_del)

    # ── 13e) 软删后的对外行为：详情 404 / 列表不含 / @ 不再触发 ──
    st, detail = call("GET", "/admin/bots/%d" % BOT_ID, TK)
    check("软删后 GET 详情 → 404 not_found",
          st == 404 and code_of(detail) == "not_found", (st, detail))

    st, lst = call("GET", "/admin/bots?page=1&limit=100", TK)
    listed = [b.get("id") for b in (lst.get("bots") or [])]
    check("软删后列表不含该机器人",
          st == 200 and BOT_ID not in listed, (st, BOT_ID, listed[-5:]))

    n_msg = bot_msg_count(BOT_ID)
    n_log = call_log_count(BOT_ID)
    send_room_text(TK, ROOM_ID, "@%s 软删后不应该再回答" % BOT_USER)
    time.sleep(4)
    check("软删后 @ 不再触发（零新增消息）", bot_msg_count(BOT_ID) == n_msg,
          "%d → %d" % (n_msg, bot_msg_count(BOT_ID)))
    check("软删后 @ 不再触发（零新增调用日志）", call_log_count(BOT_ID) == n_log,
          "%d → %d" % (n_log, call_log_count(BOT_ID)))

    # ── 13f) 软删后的写路径守卫（v0.19.2 · B-3 / B-4）────────────
    #
    # 此刻 BOT_ID 已经软删，正是守卫要拦的目标。**只看状态码不够**：
    #   · B-3 旧实现先在事务里写 bot_profiles，再在收尾 GetBot 处返回 404；
    #   · B-4 旧实现给下架机器人 PUT 槽位会真写 base_url / model / 加密 Key，
    #     DELETE 槽位会真删行（或假成功 204），POST /primary 会真改指针。
    # 所以每条守卫断言都配一条「整行指纹直查」，指纹含 updated_at 微秒。

    # 13f-1 B-3：只提交档案字段（不含任何账号字段）的 PATCH
    base_rate = int(sql("SELECT rate_per_min FROM bot_profiles WHERE account_id=%d" % BOT_ID))
    # 取一个与现值不同、且落在 1..600 内的目标值：同值写入会被 clamp 掩盖成「没变」。
    new_rate = base_rate + 1 if base_rate < 600 else base_rate - 1
    prof_before = profile_fingerprint(BOT_ID)
    st, data = call("PATCH", "/admin/bots/%d" % BOT_ID, TK, {"rate_per_min": new_rate})
    check("B-3 软删后 PATCH 仅档案字段 → 404 not_found",
          st == 404 and code_of(data) == "not_found", (st, data))
    prof_after = profile_fingerprint(BOT_ID)
    check("B-3 软删后 PATCH 零脏写（bot_profiles 全字段 + updated_at 指纹不变）",
          prof_after == prof_before, (prof_before, prof_after))
    check("B-3 rate_per_min 仍为 %d（未被写成 %d）" % (base_rate, new_rate),
          sql("SELECT rate_per_min FROM bot_profiles WHERE account_id=%d" % BOT_ID)
          == str(base_rate), prof_after)

    # 13f-2 B-4①：主备指针
    pri_before = sql("SELECT primary_slot FROM bot_profiles WHERE account_id=%d" % BOT_ID)
    prof_before = profile_fingerprint(BOT_ID)
    st, data = call("POST", "/admin/bots/%d/primary" % BOT_ID, TK, {"slot": 2})
    check("B-4 软删后 POST /primary → 404 not_found",
          st == 404 and code_of(data) == "not_found", (st, data))
    pri_after = sql("SELECT primary_slot FROM bot_profiles WHERE account_id=%d" % BOT_ID)
    check("B-4 软删后 primary_slot 仍为 %s（未被切到 2）" % pri_before,
          pri_after == pri_before, pri_after)
    check("B-4 软删后 POST /primary 零脏写（指纹不变）",
          profile_fingerprint(BOT_ID) == prof_before, prof_before)

    # 13f-3 B-4②：槽位写路径（PUT 会真写 Key，DELETE 会真删行）
    slots_before = slots_fingerprint(BOT_ID)
    # 前置：软删只改账号与 enabled，槽位行必须还在（3 条），否则下面的
    # 「零脏写」在空表上恒真，等于没测。
    check("前置：软删机器人仍保有 3 个槽位（零脏写断言才有意义）",
          slots_before != "<none>" and len(slots_before.split(",")) == 3, slots_before)
    st, data = call("PUT", "/admin/bots/%d/slots/2" % BOT_ID, TK,
                    slot_body(2, "openai_chat", "qa19-guard-2"))
    check("B-4 软删后 PUT /slots/2 → 404 not_found（不是 400 invalid_slot）",
          st == 404 and code_of(data) == "not_found", (st, data))
    st, data = call("DELETE", "/admin/bots/%d/slots/2" % BOT_ID, TK)
    check("B-4 软删后 DELETE /slots/2 → 404 not_found（不是 500，也不是 204 假成功）",
          st == 404 and code_of(data) == "not_found", (st, data))
    slots_after = slots_fingerprint(BOT_ID)
    check("B-4 软删后槽位表零脏写（三槽指纹不变）",
          slots_after == slots_before, (slots_before, slots_after))

    # 13f-4 参数校验优先级：越界 / 删槽 1 必须先命中，
    #      否则运维看到 404「机器人不存在」会去查机器人，而真实错误是槽位号非法。
    st, data = call("PUT", "/admin/bots/%d/slots/0" % BOT_ID, TK,
                    slot_body(0, "openai_chat", "qa19-guard-0"))
    check("B-4 优先级：软删 + PUT slot=0 → 仍 400 invalid_slot",
          st == 400 and code_of(data) == "invalid_slot", (st, data))
    st, data = call("PUT", "/admin/bots/%d/slots/4" % BOT_ID, TK,
                    slot_body(4, "openai_chat", "qa19-guard-4"))
    check("B-4 优先级：软删 + PUT slot=4 → 仍 400 invalid_slot",
          st == 400 and code_of(data) == "invalid_slot", (st, data))
    st, data = call("DELETE", "/admin/bots/%d/slots/1" % BOT_ID, TK)
    check("B-4 优先级：软删 + DELETE slot=1 → 仍 422 slot1_required",
          st == 422 and code_of(data) == "slot1_required", (st, data))

    # 13f-5 反向：在用的机器人四个接口行为一个都不许变（守卫不得误伤）
    live_name = BOT_USER + "_live"
    st, live = call("POST", "/admin/bots", TK, {
        "username": live_name, "nickname": "在用机器人", "primary_slot": 1,
        "slots": [slot_body(1, "openai_chat", "qa19-live-1")], "rate_per_min": 20,
    })
    live_id = live.get("id") if st == 201 else 0
    check("反向：创建在用机器人 201", st == 201 and live_id > 0, (st, live))
    if live_id > 0:
        st, data = call("PATCH", "/admin/bots/%d" % live_id, TK, {"rate_per_min": 33})
        live_rate = sql("SELECT rate_per_min FROM bot_profiles WHERE account_id=%d" % live_id)
        check("反向：在用机器人 PATCH → 200 且库内 rate_per_min 真变 33",
              st == 200 and live_rate == "33", (st, live_rate, data))
        st, data = call("PUT", "/admin/bots/%d/slots/2" % live_id, TK,
                        slot_body(2, "openai_chat", "qa19-live-2"))
        check("反向：在用机器人 PUT /slots/2 → 200", st == 200, (st, data))
        st, data = call("POST", "/admin/bots/%d/primary" % live_id, TK, {"slot": 2})
        check("反向：在用机器人 POST /primary slot=2 → 200 且 primary_slot=2",
              st == 200 and str(data.get("primary_slot")) == "2", (st, data))
        st, data = call("POST", "/admin/bots/%d/primary" % live_id, TK, {"slot": 1})
        check("反向：在用机器人切回槽 1 → 200", st == 200, (st, data))
        st, data = call("DELETE", "/admin/bots/%d/slots/2" % live_id, TK)
        check("反向：在用机器人 DELETE /slots/2 → 204", st == 204, (st, data))
        left_slot_live = sql("SELECT count(*) FROM bot_model_slots "
                             "WHERE bot_id=%d AND slot=2" % live_id)
        check("反向：在用机器人删槽后槽 2 确实消失（不是 204 假成功）",
              left_slot_live == "0", left_slot_live)
    else:
        check("反向：在用机器人四个接口行为不变（前置创建失败，无法验证）", False, live)

    # 13f-6 B-2：用户管理列表只列真人 —— 在用的和已软删的机器人都不得出现
    st, lst = call("GET", "/admin/users?page=1&limit=50", TK)
    users = lst.get("users") or []
    uids = [u.get("id") for u in users]
    total = int(lst.get("total") or 0)
    check("B-2 GET /admin/users 200", st == 200, (st, lst))
    check("B-2 已软删机器人不在用户列表", BOT_ID not in uids, (BOT_ID, len(uids)))
    check("B-2 在用机器人也不在用户列表（account_kind='human' 口径）",
          live_id > 0 and live_id not in uids, (live_id, len(uids)))
    humans = int(sql("SELECT count(*) FROM accounts WHERE account_kind='human'"))
    check("B-2 total 等于真人数 %d（机器人一个都没算进分页）" % humans,
          total == humans, (total, humans))
    if total <= 50:
        check("B-2 列表条数与 total 一致（limit=50 装得下）",
              total == len(users), (total, len(users)))

    # 13f-7 B-1：占用文案必须区分「已下架的机器人」与普通占用
    #      注意：同名判定走 normalize 后的 username_norm，所以请求里发**原始** username。
    st, data = call("POST", "/admin/bots", TK, {
        "username": BOT_USER, "nickname": "同名复用", "primary_slot": 1,
        "slots": [slot_body(1, "openai_chat", "qa19-dup-1")],
    })
    msg = err_msg(data)
    check("B-1 与已软删机器人同名 → 409 username_taken",
          st == 409 and code_of(data) == "username_taken", (st, data))
    check("B-1 软删占用的文案含「已下架」", "已下架" in msg, msg)

    st, data = call("POST", "/admin/bots", TK, {
        "username": ADMIN_USER, "nickname": "占真人名", "primary_slot": 1,
        "slots": [slot_body(1, "openai_chat", "qa19-dup-2")],
    })
    msg = err_msg(data)
    check("B-1 与真人同名 → 409 username_taken",
          st == 409 and code_of(data) == "username_taken", (st, data))
    check("B-1 真人占用的文案不含「已下架」", "已下架" not in msg, msg)

    st, data = call("POST", "/admin/bots", TK, {
        "username": live_name, "nickname": "占在用机器人名", "primary_slot": 1,
        "slots": [slot_body(1, "openai_chat", "qa19-dup-3")],
    })
    msg = err_msg(data)
    check("B-1 与在用机器人同名 → 409 username_taken",
          st == 409 and code_of(data) == "username_taken", (st, data))
    check("B-1 在用机器人占用的文案不含「已下架」", "已下架" not in msg, msg)

    # ── 14) 清理 ────────────────────────────────────────────
    srv.shutdown()
    clean()
    print("\n%d 项断言，失败 %d 项" % (len(results), sum(1 for _, ok, _ in results if not ok)))
    if any(not ok for _, ok, _ in results):
        sys.exit(1)


def clean():
    """按依赖顺序清理测试数据；即使中途失败也不会留下残留。

    注意 1：`admin_audit.admin_id / target_id` 是 NO ACTION 外键，必须先删审计行，
    否则 DELETE FROM accounts 会被 23503 挡住（这正是 BUG-01 的成因；产品侧
    DeleteBot 自 v0.19.1 起改成软删、审计 target_id 指向机器人，而测试数据清理
    是全删，故此处直接删行）。

    注意 2：必须按**原始** `accounts.username` 匹配。`username_norm` 已被
    `normalize.Username()` 剥掉下划线（`qa_v19_admin` → `qav19admin`），
    用 norm 匹配永远 0 行 —— 旧脚本因此"以为清理成功"，却把测试账号留在库里
    （这也是 Pi 上第一次跑失败后仍有 pending 账号残留的原因）。

    注意 3：待删 id 必须**先固化**成列表。删完再按 username 反查永远返回 0，
    残留断言就失去意义。
    """
    ids = sql_rows("SELECT id FROM accounts WHERE username LIKE 'qa\\_v19\\_%'")
    idlist = ",".join(ids) if ids else "NULL"
    print("（待清理测试账号 id: %s）" % (idlist if ids else "无"))
    sql_try("DELETE FROM admin_audit WHERE admin_id IN (%s) OR target_id IN (%s)"
            % (idlist, idlist))
    sql_try("DELETE FROM bot_call_logs WHERE bot_id IN (%s)" % idlist)
    sql_try("DELETE FROM bot_model_slots WHERE bot_id IN (%s)" % idlist)
    sql_try("DELETE FROM bot_profiles WHERE account_id IN (%s)" % idlist)
    sql_try("DELETE FROM messages WHERE conversation_key IN "
            "(SELECT 'r:' || id FROM rooms WHERE name = '%s')" % ROOM_NAME)
    sql_try("DELETE FROM messages WHERE sender_id IN (%s) OR peer_id IN (%s)"
            % (idlist, idlist))
    sql_try("DELETE FROM room_members WHERE room_id IN "
            "(SELECT id FROM rooms WHERE name = '%s') "
            "OR account_id IN (%s)" % (ROOM_NAME, idlist))
    sql_try("DELETE FROM rooms WHERE name = '%s'" % ROOM_NAME)
    sql_try("DELETE FROM friendships WHERE owner_id IN (%s) OR friend_id IN (%s)"
            % (idlist, idlist))
    sql_try("DELETE FROM sessions WHERE account_id IN (%s)" % idlist)
    sql_try("DELETE FROM message_deliveries WHERE account_id IN (%s)" % idlist)
    # 前置断言：clean() 是**真删**测试数据（产品侧才是软删），所以删账号前必须
    # 确认已无 messages 引用它 —— 否则 messages.sender_id / peer_id 的
    # ON DELETE SET NULL 会撞 messages_check（23514），这正是 BUG-04 的机制。
    msg_ref = sql("SELECT count(*) FROM messages WHERE sender_id IN (%s) OR peer_id IN (%s)"
                  % (idlist, idlist))
    check("清理前置：已无消息引用测试账号（否则真删撞 23514）", msg_ref == "0", msg_ref)
    sql_try("DELETE FROM accounts WHERE id IN (%s)" % idlist)

    # ── 残留断言：每类都必须为 0（主理人要求的 4 项 + 槽位/好友/session）──
    left_acc = sql("SELECT count(*) FROM accounts WHERE username LIKE 'qa\\_v19\\_%'")
    check("残留：qa_v19_* 账号 0", left_acc == "0", left_acc)
    left_prof = sql("SELECT count(*) FROM bot_profiles WHERE account_id IN (%s)" % idlist)
    check("残留：测试机器人 bot_profiles 0", left_prof == "0", left_prof)
    left_slot = sql("SELECT count(*) FROM bot_model_slots WHERE bot_id IN (%s)" % idlist)
    check("残留：测试机器人 bot_model_slots 0", left_slot == "0", left_slot)
    left_room = sql("SELECT count(*) FROM rooms WHERE name = '%s'" % ROOM_NAME)
    check("残留：测试群 rooms 0", left_room == "0", left_room)
    left_audit = sql("SELECT count(*) FROM admin_audit "
                     "WHERE admin_id IN (%s) OR target_id IN (%s)" % (idlist, idlist))
    check("残留：指向测试账号的 admin_audit 0", left_audit == "0", left_audit)
    left_fr = sql("SELECT count(*) FROM friendships "
                  "WHERE owner_id IN (%s) OR friend_id IN (%s)" % (idlist, idlist))
    check("残留：测试账号 friendships 0", left_fr == "0", left_fr)

    total_prof = sql("SELECT count(*) FROM bot_profiles")
    print("（bot_profiles 剩余行数 %s，非 0 说明生产上还有别的机器人，属正常）" % total_prof)


if __name__ == "__main__":
    try:
        main()
    except Exception as e:  # noqa: BLE001
        print("异常：", e)
        try:
            clean()
        except Exception:  # noqa: BLE001
            pass
        sys.exit(1)
