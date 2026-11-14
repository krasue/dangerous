#!/usr/bin/env python3
"""「服务端内置 AI 机器人」端到端验收（v0.19.0 起，逐版追加断言）。
v0.19.1：删除改软删；v0.19.2：软删后的写路径守卫（13f）；
v0.20.0：图片格式矩阵 / 群头像权限 / 群成员搜索 / @ 提及 / 消息引用（14）。
在树莓派上对**已部署**的实例运行。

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
6. 第 14 节（v0.20.0）的全部图片素材都在运行时现场造：PNG / BMP / 单帧 GIF 用
   标准库拼字节，JPEG / WebP / TIFF / 多帧 GIF 需要 Pillow。**没有 Pillow 不会
   中断**，对应用例会记进 SKIPPED（打印原因、写进报告），绝不伪造通过。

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

v0.20.0 追加（14）：五类上传接口的图片格式矩阵（GIF 原样透传保动画、PNG 透传保
透明、webp/bmp/tiff 与超长边 PNG 转码为 JPEG、头像 / 封面 / 群头像恒为 JPEG、
假 HEIC → 400 unsupported_image_format、超 10MiB → 413）；群头像权限改为
「群主 / 群管理员 / 站点管理员」；群成员轻量搜索（q + limit 钳制 + 非成员 403）；
群聊 @ 提及（落库、去重、上限、非成员静默忽略、mention_unread 与已读归零）；
消息引用（同会话校验、跨会话优先于撤回、撤回降级 recalled、图片引用）。

跑完自动清理测试数据（审计 → 消息 / 提及 / 图片 → 好友 → 房间 → 槽位 → 机器人 → 账号）。
"""
import hashlib
import io
import json
import os
import struct
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import zlib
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


# ══════════════════════════════════════════════════════════════════════════
# v0.20.0 追加节（14）：图片格式矩阵 / 群头像权限 / 群成员搜索 / @ 提及 / 引用
#
# 本节不依赖假的 AI 上游，只打真实接口 + 直查 DB，可以独立阅读。
# 图片素材全部现场造：PNG / BMP / 单帧 GIF 用标准库（zlib / struct）拼字节，
# JPEG / WebP / TIFF / 多帧 GIF 用 Pillow —— 绝不把二进制资产塞进仓库，
# 也绝不在没有 Pillow 的机器上伪造通过（会明确记进 SKIPPED）。
# ══════════════════════════════════════════════════════════════════════════

V20_ROOM = "qa20 @与引用验收群"
V20_ROOM2 = "qa20 跨会话引用对照组"

# 账号沿用 `qa_v19_` 前缀：clean() 的清理条件与残留断言都建在这个前缀上，
# 新账号因此天然被同一套清理覆盖，不新增第二套清理口径。
U_OWNER = "qa_v19_g_owner"
U_GADMIN = "qa_v19_g_admin"
U_MEM = "qa_v19_g_mem"
U_AT = "qa_v19_g_at"
U_OUT = "qa_v19_g_out"

# 「本轮未覆盖」清单：每条都必须在最终报告里出现，绝不静默消失、绝不伪造 PASS。
SKIPPED = []


def skip(name, reason):
    SKIPPED.append((name, reason))
    print("SKIP " + name + "  → " + reason)


def sha(b):
    return hashlib.sha256(b).hexdigest()


def multipart_body(fields, data, filename):
    """拼 multipart/form-data 请求体（前端所有上传都用 `file` 字段名）。"""
    boundary = "----qa20" + os.urandom(8).hex()
    parts = []
    for k, v in (fields or {}).items():
        parts.append(("--%s\r\nContent-Disposition: form-data; name=\"%s\"\r\n\r\n%s\r\n"
                      % (boundary, k, v)).encode())
    parts.append(("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n"
                  "Content-Type: application/octet-stream\r\n\r\n" % (boundary, filename)).encode())
    parts.append(data)
    parts.append(("\r\n--%s--\r\n" % boundary).encode())
    return b"".join(parts), "multipart/form-data; boundary=" + boundary


def upload(path, token, data, fields=None, filename="qa20.bin"):
    """五类图片上传接口统一入口，返回 (状态码, JSON)。

    不能用 call()：上传必须绕开 decodeJSON 的 1 MiB 限制，且 10MiB 级请求
    要给足超时（§8.8 #2 / D7）。
    """
    body, ctype = multipart_body(fields, data, filename)
    req = urllib.request.Request(BASE + path, data=body, method="POST")
    req.add_header("Content-Type", ctype)
    req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=180) as resp:
            raw = resp.read()
            try:
                return resp.status, json.loads(raw or b"{}")
            except ValueError:
                return resp.status, {"raw": raw[:200].decode("utf-8", "ignore")}
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}")
        except ValueError:
            return e.code, {"raw": raw[:200].decode("utf-8", "ignore")}


def fetch(path, token):
    """取二进制下发口（图片 / 头像 / 封面），返回 (状态码, Content-Type, 原始字节)。

    图片接口返回的是**解密后的原始图片字节**（不是 JSON），所以只能用
    resp.content 比对 SHA256 —— 用 json 解析会直接抛异常。
    """
    req = urllib.request.Request(BASE + path)
    req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=120) as resp:
            return resp.status, (resp.headers.get("Content-Type") or ""), resp.read()
    except urllib.error.HTTPError as e:
        return e.code, (e.headers.get("Content-Type") or ""), e.read()


def png_bytes(w, h, rgba):
    """纯 Python 造合法 PNG（color type 6 = RGBA，带 alpha 通道）。

    自己拼而不用 Pillow：PNG 只需要 zlib + CRC32，标准库就够用。这样
    「PNG 透传保透明」「超长边 PNG 转码」两组断言在任何环境都能真跑。
    """
    raw = (b"\x00" + bytes(rgba) * w) * h  # 每行首字节 0 = filter none

    def chunk(tag, payload):
        return (struct.pack(">I", len(payload)) + tag + payload
                + struct.pack(">I", zlib.crc32(tag + payload) & 0xFFFFFFFF))

    ihdr = struct.pack(">IIBBBBB", w, h, 8, 6, 0, 0, 0)
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr)
            + chunk(b"IDAT", zlib.compress(raw, 9)) + chunk(b"IEND", b""))


def bmp_bytes(w, h, rgb=(30, 60, 90)):
    """最小合法 24 位 BMP（行按 4 字节对齐，BMP 像素自底向上存，纯色无影响）。"""
    rowsize = (w * 3 + 3) // 4 * 4
    pixels = (bytes(rgb) * w + b"\x00" * (rowsize - w * 3)) * h
    header = (b"BM" + struct.pack("<IHHI", 54 + len(pixels), 0, 0, 54)
              + struct.pack("<IiiHHIIiiII", 40, w, h, 1, 24, 0, len(pixels),
                            2835, 2835, 0, 0))
    return header + pixels


# 最小合法 GIF89a（1x1 单帧）。手写而不依赖 Pillow：GIF 头 + 逻辑屏描述符 +
# 全局调色板 + 图像控制扩展 + 图像描述符 + LZW 数据，固定 43 字节。
GIF_1X1 = (b"GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff"
           b"!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00"
           b"\x02\x02D\x01\x00;")


def build_image_fixtures():
    """造格式矩阵要用的全部素材，返回 (fixtures, pillow_version, pillow_error)。

    能造 / 不能造一目了然：返回的字典里没有哪个格式，调用方就 skip 它并写明原因。
    """
    fx = {
        "png": png_bytes(64, 64, (10, 200, 30, 0)),       # 全透明 RGBA
        "png_big": png_bytes(2000, 8, (200, 0, 0, 255)),  # 长边 2000 > ImageMaxSide 1920
        "gif": GIF_1X1,
        "bmp": bmp_bytes(6, 4),
        # 假 HEIC：只把 ftyp 盒子做成 heic 品牌，后面全是 0 —— 格式探测必然失败。
        "heic": b"\x00\x00\x00\x20ftypheic" + b"\x00" * 20,
        # 10MiB + 1 字节：只比 MaxImageSourceBytes 多一个字节，命中的是
        # 「解出的图片字节 > MaxImageSourceBytes」这条 413（readMultipartImage
        # 用 LimitReader(max+1) 读，读到 max+1 就判超限），而不是 body 硬拦截
        # （uploadMaxBytes 是 11MiB）。少传 0.5MiB，树莓派上更省 I/O。
        "huge": b"A" * (10 * 1024 * 1024 + 1),
    }
    ver = ""
    try:
        from PIL import Image, features  # noqa: PLC0415

        ver = str(getattr(Image, "__version__", "?"))
        buf = io.BytesIO()
        Image.new("RGB", (120, 80), (200, 30, 40)).save(buf, format="JPEG", quality=90)
        fx["jpeg"] = buf.getvalue()

        buf = io.BytesIO()
        Image.new("RGB", (64, 64), (12, 34, 56)).save(buf, format="TIFF")
        fx["tiff"] = buf.getvalue()

        if features.check("webp"):
            buf = io.BytesIO()
            Image.new("RGB", (64, 64), (12, 34, 56)).save(buf, format="WEBP")
            fx["webp"] = buf.getvalue()

        # 两帧动图：用来断言「GIF 透传后动画没被压成静图」。
        pal = [0, 0, 0, 255, 0, 0] + [0] * 762
        f1 = Image.new("P", (48, 48), 0)
        f1.putpalette(pal)
        f2 = Image.new("P", (48, 48), 1)
        f2.putpalette([0, 0, 0, 0, 0, 255] + [0] * 762)
        buf = io.BytesIO()
        f1.save(buf, format="GIF", save_all=True, append_images=[f2], duration=120, loop=0)
        fx["gif_anim"] = buf.getvalue()
    except Exception as e:  # noqa: BLE001  —— 没有 Pillow / 没有 webp 编码器都走这里
        return fx, ver, "%s: %s" % (type(e).__name__, e)
    return fx, ver, ""


def ensure_user(username, nickname):
    """注册 → SQL 激活 → 登录，返回 (token, account_id)。

    注册落库是 pending，必须先把 account_status 改成 active 才能登录；
    提权按**原始** username 匹配（username_norm 会被 normalize 剥掉下划线）。
    role 显式写成 'user'：站点管理员身份只属于本脚本 ADMIN_USER，测试群主
    / 群管理员必须是普通用户，否则「只有群主或群管理员可改群头像」验不出真东西。
    """
    st, data = call("POST", "/register", body={
        "username": username, "password": PW, "nickname": nickname,
        "apply_note": "v0.20.0 验收脚本临时账号，跑完即删",
    })
    check("注册测试账号 %s" % username, st in (201, 409), (st, data))
    sql_expect("激活测试账号 %s（active + 普通用户 role=user）" % username,
               "UPDATE accounts SET account_status='active', role='user' "
               "WHERE username='%s' RETURNING id" % username)
    st, data = call("POST", "/login", body={"username": username, "password": PW})
    check("测试账号 %s 登录 200" % username, st == 200, (st, data))
    if st != 200:
        return "", 0
    return data["token"], data["account"]["id"]


def send_quote(token, room_id, text, quoted_id):
    """发一条带引用的群消息（引用校验失败时返回 400，不落库）。"""
    return call("POST", "/messages", token, {
        "client_msg_id": "qa20_q_" + os.urandom(6).hex(),
        "conversation_type": "room", "kind": "text", "text": text,
        "room_id": room_id, "device_key": "qa20-dev",
        "quoted_message_id": quoted_id,
    })


def send_room_image(token, room_id, blob_id):
    return call("POST", "/messages", token, {
        "client_msg_id": "qa20_i_" + os.urandom(6).hex(),
        "conversation_type": "room", "kind": "image", "text": "",
        "blob_id": blob_id, "room_id": room_id, "device_key": "qa20-dev",
    })


def mentions_of(view_data):
    """取消息视图的 mentions（omitempty：没有提及的字段可能整个不存在）。"""
    return view_data.get("mentions") or []


def mention_pairs(view_data):
    return [(m.get("account_id"), m.get("username")) for m in mentions_of(view_data)]


def find_in_history(token, room_id, message_id, limit=50):
    """在房间历史里按 message_id 找一条消息视图（引用降级 / mentions 回带要用）。"""
    st, msgs = room_history(token, room_id, limit)
    if st != 200:
        return None
    for mv in msgs:
        if mv.get("message_id") == message_id:
            return mv
    return None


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
    # D8 的「默认关闭」已被 v0.49.0 的迁移 0040 推翻：默认值改成 TRUE，
    # 因为机器人此时已经能加好友、能回话，再默认关就是一个把功能关死的隐形闸门。
    # 真正的 kill switch 是 enabled，不是这个第二个开关。
    check("私聊开关默认开启（v0.49.0 / 迁移 0040）", cfg.get("direct_chat_enabled") is True, cfg)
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

    # ── 10) d: 私聊触发（🔴 v0.49.0 起本节作废，见下）─────────────
    #
    # 本节原本断言「即使 direct_chat_enabled=true，私聊也零 AI 调用」——那是 D8
    # 「P0 不承载 1:1」的契约。该契约已被推翻两次：
    #   v0.48.0 机器人自动通过好友申请 → dispatch 的私聊分支真的会回话；
    #   v0.49.0 把 direct_chat_enabled 的默认值改成 TRUE（迁移 0040）。
    #
    # 所以这两条断言现在是**反向的**：功能正常时它们必红，功能坏掉时它们反而绿。
    # 留着比删掉更危险 —— 谁跑一次这个历史脚本，会先看到两条 FAIL（以为是环境问题），
    # 然后被下面那行 `SET direct_chat_enabled=false` **把线上私聊功能关掉**，
    # 而现象是「机器人突然不理人」，且没有任何日志。
    #
    # 正确做法不是删掉，而是显式作废并**恢复原值**：私聊行为由
    # docs/QA-v0.49.0-gates-prereg.md 的 B1/A1 覆盖，那才是这条能力的现役判据。
    #
    # 仍然保留的唯一动作：确认开关可写（读回一致），这样本节不至于一点用都没有。
    _orig = sql("SELECT direct_chat_enabled FROM bot_settings WHERE id=1").strip()
    sql("UPDATE bot_settings SET direct_chat_enabled=true WHERE id=1")
    check("d: 私聊开关可写（作废 D8 零调用断言，见注释）",
          sql("SELECT direct_chat_enabled FROM bot_settings WHERE id=1").strip() == "t",
          _orig)
    sql("UPDATE bot_settings SET direct_chat_enabled=%s WHERE id=1"
        % ("true" if _orig in ("t", "true") else "false"))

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

    # ── 14) v0.20.0：图片格式 / 群头像权限 / 群成员搜索 / @ 提及 / 引用 ──
    #      注意：本节自己建账号与群，互不干扰；用站点管理员 token 验「管理员也可改群头像」。
    run_v020(TK, ADMIN_ID)

    # ── 15) 清理 ────────────────────────────────────────────
    srv.shutdown()
    clean()
    print("\n%d 项断言，失败 %d 项，跳过 %d 项"
          % (len(results), sum(1 for _, ok, _ in results if not ok), len(SKIPPED)))
    if any(not ok for _, ok, _ in results):
        sys.exit(1)


def run_v020(admin_tk, admin_id):
    """v0.20.0 验收主体：图片格式 / 群头像权限 / 群成员搜索 / @ 提及 / 引用。

    admin_id 仅用于把「站点管理员」这一侧的角色边界说清楚；本节真正打接口时
    用 admin_tk 验证「站点管理员也能改群头像」（canEditRoomProfile 的 IsAdmin 分支）。
    """
    print("\n=== 14) v0.20.0 图片格式 / 好友圈 / @ / 引用 ===")

    # ── 14.0 测试账号 + 两个群 ────────────────────────────────
    u = {"owner": U_OWNER, "gadmin": U_GADMIN, "mem": U_MEM, "at": U_AT, "out": U_OUT}
    nn = {"owner": "v20群主", "gadmin": "v20群管", "mem": "v20成员甲",
          "at": "v20成员乙", "out": "v20路人"}
    tk, aid = {}, {}
    for k in ("owner", "gadmin", "mem", "at", "out"):
        tk[k], aid[k] = ensure_user(u[k], nn[k])
    if not all(tk.values()):
        check("14 节前置：5 个测试账号全部就绪", False, tk)
        return

    st, room = call("POST", "/rooms", tk["owner"], {"name": V20_ROOM})
    check("创建「@与引用验收群」201", st == 201, (st, room))
    if st != 201:
        return
    ROOM = room["id"]
    st, room2 = call("POST", "/rooms", tk["owner"], {"name": V20_ROOM2})
    check("创建跨会话引用对照组群 201", st == 201, (st, room2))
    if st != 201:
        return
    ROOM2 = room2["id"]

    # 群主由 CreateRoom 自动写入 room_members；其余成员用 SQL 直插。
    # 本轮要验的是「谁能改群头像 / 谁会被 @」，不是邀请链路（v0.9.x 已覆盖）。
    for k, role in (("gadmin", "admin"), ("mem", "member"), ("at", "member")):
        sql_expect("把 %s 加入验收群（role=%s）" % (u[k], role),
                   "INSERT INTO room_members (room_id, account_id, role) "
                   "VALUES (%d,%d,'%s') ON CONFLICT (room_id, account_id) "
                   "DO UPDATE SET role=EXCLUDED.role, left_at=NULL "
                   "RETURNING account_id" % (ROOM, aid[k], role))

    # ── 14.1 图片格式矩阵（POST /images，聊天图片）────────────
    fx, pil_ver, pil_err = build_image_fixtures()
    print("（Pillow 探测：版本 %s；不可用原因：%s）"
          % (pil_ver or "无", pil_err or "无"))
    conv = {"conversation_type": "room", "room_id": str(ROOM)}

    # (1) JPEG：合格（长边 ≤1920、不带 EXIF 旋转）→ 原样透传，不重编码。
    if "jpeg" not in fx:
        skip("聊天图片 JPEG 透传", "环境无 Pillow（手写合法 JPEG 不现实）")
    else:
        st, up = upload("/images", tk["owner"], fx["jpeg"], conv, "qa20.jpg")
        check("聊天图片 JPEG 上传 201", st == 201, (st, up))
        jb = up.get("blob_id")
        dst, ct, body = fetch("/images/%s" % jb, tk["owner"])
        check("JPEG 下发 200", dst == 200, (dst, ct))
        check("JPEG 下发 Content-Type=image/jpeg", ct.split(";")[0].strip() == "image/jpeg", ct)
        check("JPEG 合格时原样透传（下载 SHA256 与上传一致；重编码会把体积顶大）",
              sha(body) == sha(fx["jpeg"]), (len(fx["jpeg"]), len(body)))

    # (2) PNG 合格（长边 ≤1920）→ 原样透传，保住 alpha 通道。
    st, up = upload("/images", tk["owner"], fx["png"], conv, "qa20.png")
    check("聊天图片 PNG(RGBA) 上传 201", st == 201, (st, up))
    BLOB_PNG = up.get("blob_id")
    dst, ct, body = fetch("/images/%s" % BLOB_PNG, tk["owner"])
    check("PNG 下发 200", dst == 200, (dst, ct))
    check("PNG 下发 Content-Type=image/png", ct.split(";")[0].strip() == "image/png", ct)
    check("PNG 合格时原样透传（下载字节与上传完全一致；转 JPEG 会把透明区刷成白底）",
          sha(body) == sha(fx["png"]), (len(fx["png"]), len(body)))
    # PNG 结构校验：signature(8) + 长度(4) + "IHDR"(4) = 16，之后
    # width(4) 16–19、height(4) 20–23、bitdepth 24、colortype 25。
    # color type 4/6 才带 alpha 通道 —— 这是「透明真的还在」的客观证据。
    color_type = body[25] if len(body) > 25 else -1
    check("PNG 透明通道保留（IHDR color type=%d，属于 4/6 即带 alpha 通道）" % color_type,
          color_type in (4, 6), color_type)

    # (3) GIF：永远原样透传（解码重编码只剩第一帧，动图会变静图）。
    gif = fx.get("gif_anim") or fx["gif"]
    st, up = upload("/images", tk["owner"], gif, conv, "qa20.gif")
    check("聊天图片 GIF 上传 201", st == 201, (st, up))
    BLOB_GIF = up.get("blob_id")
    dst, ct, body = fetch("/images/%s" % BLOB_GIF, tk["owner"])
    check("GIF 下发 200", dst == 200, (dst, ct))
    check("GIF 下发 Content-Type=image/gif（不是硬编码 image/jpeg）",
          ct.split(";")[0].strip() == "image/gif", ct)
    check("GIF 原样透传：下载字节与上传完全一致（保动画的前提）",
          sha(body) == sha(gif), (len(gif), len(body)))
    gif_mime = sql("SELECT mime FROM image_blobs WHERE blob_id='%s'" % BLOB_GIF)
    check("GIF 落库 image_blobs.mime='image/gif'（下载端靠这一列写 Content-Type）",
          gif_mime == "image/gif", gif_mime)
    if "gif_anim" in fx:
        frames = body.count(b"\x21\xf9\x04")  # 每个图形控制扩展(GCE)对应一帧
        check("GIF 动画保留（下载字节含 %d 个 GCE 块 ≥ 2，多帧没被压成单帧）" % frames,
              frames >= 2, frames)
    else:
        skip("GIF 多帧动画保留", "环境无 Pillow，无法生成合法多帧 GIF")

    # (4) WebP / BMP / TIFF：白名单放行，但一律转码成 JPEG。
    if "webp" not in fx:
        skip("WebP 转码为 JPEG", "Pillow 不可用或未编译 webp 支持（手写合法 WebP 不可行）")
    else:
        st, up = upload("/images", tk["owner"], fx["webp"], conv, "qa20.webp")
        check("聊天图片 WebP 上传 201（白名单已扩到 webp）", st == 201, (st, up))
        dst, ct, body = fetch("/images/%s" % up.get("blob_id"), tk["owner"])
        check("WebP 下发 200", dst == 200, (dst, ct))
        check("WebP 转码为 JPEG（Content-Type=image/jpeg）",
              ct.split(";")[0].strip() == "image/jpeg", ct)
        check("WebP 转码结果确实是 JPEG 字节（FF D8 FF 开头）",
              body.startswith(b"\xff\xd8\xff"), body[:8])

    st, up = upload("/images", tk["owner"], fx["bmp"], conv, "qa20.bmp")
    check("聊天图片 BMP 上传 201（白名单已扩到 bmp）", st == 201, (st, up))
    dst, ct, body = fetch("/images/%s" % up.get("blob_id"), tk["owner"])
    check("BMP 下发 200", dst == 200, (dst, ct))
    check("BMP 转码为 JPEG（Content-Type=image/jpeg）",
          ct.split(";")[0].strip() == "image/jpeg", ct)
    check("BMP 转码结果确实是 JPEG 字节", body.startswith(b"\xff\xd8\xff"), body[:8])

    if "tiff" not in fx:
        skip("TIFF 转码为 JPEG", "环境无 Pillow（手写合法 TIFF 风险过高）")
    else:
        st, up = upload("/images", tk["owner"], fx["tiff"], conv, "qa20.tiff")
        check("聊天图片 TIFF 上传 201（白名单已扩到 tiff）", st == 201, (st, up))
        dst, ct, body = fetch("/images/%s" % up.get("blob_id"), tk["owner"])
        check("TIFF 下发 200", dst == 200, (dst, ct))
        check("TIFF 转码为 JPEG（Content-Type=image/jpeg）",
              ct.split(";")[0].strip() == "image/jpeg", ct)

    # (5) 超长边 PNG：格式在名单内，但尺寸超 maxSide → 转码而非透传。
    st, up = upload("/images", tk["owner"], fx["png_big"], conv, "qa20_big.png")
    check("超长边 PNG（2000x8 > ImageMaxSide 1920）上传 201", st == 201, (st, up))
    dst, ct, body = fetch("/images/%s" % up.get("blob_id"), tk["owner"])
    check("超长边 PNG 下发 200", dst == 200, (dst, ct))
    check("超长边 PNG 转码为 JPEG（PNG 透传只在长边 ≤ maxSide 时生效）",
          ct.split(";")[0].strip() == "image/jpeg", ct)

    # (6) 假 HEIC：格式探测失败 → 新错误码 unsupported_image_format。
    st, up = upload("/images", tk["owner"], fx["heic"], conv, "qa20.heic")
    check("假 HEIC 上传 → 400 unsupported_image_format（新错误码，旧版统一 invalid_image）",
          st == 400 and code_of(up) == "unsupported_image_format", (st, up))
    check("假 HEIC 文案引导换格式（含「图片格式不支持」）",
          "图片格式不支持" in err_msg(up), err_msg(up))

    # (7) 超 10MiB → 413（命中 MaxImageSourceBytes 二次防御，不是 body 硬拦截）。
    st, up = upload("/images", tk["owner"], fx["huge"], conv, "qa20_huge.bin")
    check("图片超过 10MiB → 413 payload_too_large",
          st == 413 and code_of(up) == "payload_too_large", (st, up))

    # (8) 朋友圈图片：与聊天图片同一条管线（GIF 同样原样透传）。
    st, up = upload("/moments/images", tk["owner"], gif, {}, "qa20.gif")
    check("朋友圈图片 GIF 上传 201", st == 201, (st, up))
    dst, ct, body = fetch("/images/%s" % up.get("blob_id"), tk["owner"])
    check("朋友圈图片下发 200", dst == 200, (dst, ct))
    check("朋友圈 GIF 同样原样透传（image/gif + 字节一致）",
          ct.split(";")[0].strip() == "image/gif" and sha(body) == sha(gif),
          (ct, len(body), len(gif)))

    # (9) 个人头像：上传 GIF 能成功，但下发**恒为转码后的 JPEG**（走 ResizeBytes）。
    st, up = upload("/me/avatar", tk["owner"], gif, {}, "qa20.gif")
    check("上传个人头像接受 GIF（200）", st == 200, (st, up))
    dst, ct, body = fetch("/avatars/%s" % up.get("avatar_object"), tk["owner"])
    check("个人头像下发 200", dst == 200, (dst, ct))
    check("个人头像恒为 image/jpeg（ResizeBytes 256 统一转码，不透传 GIF）",
          ct.split(";")[0].strip() == "image/jpeg", ct)
    check("个人头像下发字节是 JPEG（FF D8 FF）", body.startswith(b"\xff\xd8\xff"), body[:8])

    # (10) 朋友圈封面：同样恒为 JPEG（走 FitWidthBytes）。
    st, up = upload("/me/moments-cover", tk["owner"], gif, {}, "qa20.gif")
    check("上传朋友圈封面接受 GIF（200）", st == 200, (st, up))
    dst, ct, body = fetch("/covers/%s" % up.get("cover_object"), tk["owner"])
    check("朋友圈封面下发 200", dst == 200, (dst, ct))
    check("朋友圈封面恒为 image/jpeg（FitWidthBytes 统一转码）",
          ct.split(";")[0].strip() == "image/jpeg", ct)
    check("朋友圈封面下发字节是 JPEG", body.startswith(b"\xff\xd8\xff"), body[:8])

    # ── 14.2 群头像权限：群主 / 群管理员 / 站点管理员可改，普通成员 403 ──
    st, d = upload("/rooms/%d/avatar" % ROOM, tk["mem"], fx["png"], {}, "qa20.png")
    check("普通成员改群头像 → 403（前端死按钮的服务端兜底）", st == 403, (st, d))
    check("普通成员 403 文案「只有群主或群管理员可以修改群头像」",
          err_msg(d) == "只有群主或群管理员可以修改群头像", err_msg(d))
    st, d = upload("/rooms/%d/avatar" % ROOM, tk["out"], fx["png"], {}, "qa20.png")
    check("非群成员改群头像 → 403（不是 404，不泄露群是否存在）", st == 403, (st, d))
    st, d = upload("/rooms/%d/avatar" % ROOM, tk["owner"], fx["png"], {}, "qa20.png")
    check("群主改群头像 → 200（复用 canEditRoomProfile）", st == 200, (st, d))
    dst, ct, body = fetch("/room-avatars/%s" % d.get("avatar_object"), tk["owner"])
    check("群头像下发 200", dst == 200, (dst, ct))
    check("群头像恒为 image/jpeg（与个人头像同一条 ResizeBytes 路径）",
          ct.split(";")[0].strip() == "image/jpeg", ct)
    st, d = upload("/rooms/%d/avatar" % ROOM, tk["gadmin"], fx["png"], {}, "qa20.png")
    check("群管理员（room_members.role=admin）改群头像 → 200（v0.20.0 新增主体）",
          st == 200, (st, d))
    st, d = upload("/rooms/%d/avatar" % ROOM, admin_tk, fx["png"], {}, "qa20.png")
    check("站点管理员改群头像 → 200（canEditRoomProfile 的 IsAdmin 分支未回退）",
          st == 200, (st, d))

    # ── 14.3 群成员轻量搜索（GET /rooms/{id}/members）──────────
    st, d = call("GET", "/rooms/%d/members" % ROOM, tk["owner"])
    check("群成员搜索 200", st == 200, (st, d))
    check("limit 缺省 30", d.get("limit") == 30, d.get("limit"))
    member_list = d.get("members") or []
    need = {"id", "username", "nickname", "avatar_object", "account_kind", "role"}
    check("响应形状 {members:[{id,username,nickname,avatar_object,account_kind,role}],limit}",
          bool(member_list) and all(need <= set(m.keys()) for m in member_list),
          member_list[:2])
    got_names = sorted(m.get("username") for m in member_list)
    check("不带 q 时返回群内全部 4 名成员",
          got_names == sorted([U_OWNER, U_GADMIN, U_MEM, U_AT]), got_names)
    roles = {m.get("username"): m.get("role") for m in member_list}
    check("群内角色正确（owner / admin / member 三类都在）",
          roles.get(U_OWNER) == "owner" and roles.get(U_GADMIN) == "admin"
          and roles.get(U_MEM) == "member", roles)
    kinds = [m.get("account_kind") for m in member_list]
    check("成员项 account_kind 为 human（机器人同列显示 bot）",
          all(x == "human" for x in kinds), kinds)

    st, d = call("GET", "/rooms/%d/members?q=%s"
                 % (ROOM, urllib.parse.quote("成员")), tk["owner"])
    hit = sorted(m.get("username") for m in (d.get("members") or []))
    check("q 按昵称片段过滤（「成员」只命中甲 / 乙两人）",
          st == 200 and hit == sorted([U_MEM, U_AT]), (st, hit))
    st, d = call("GET", "/rooms/%d/members?q=%s" % (ROOM, U_AT), tk["owner"])
    hit = [m.get("username") for m in (d.get("members") or [])]
    check("q 按 username 精确匹配（选择器里手打用户名也能搜到）",
          st == 200 and hit == [U_AT], (st, hit))
    st, d = call("GET", "/rooms/%d/members?limit=999" % ROOM, tk["owner"])
    check("limit=999 被钳到上限 50（服务端不信客户端）",
          st == 200 and d.get("limit") == 50, (st, d.get("limit")))
    st, d = call("GET", "/rooms/%d/members?limit=1" % ROOM, tk["owner"])
    check("limit=1 只回 1 条", st == 200 and len(d.get("members") or []) == 1,
          (st, len(d.get("members") or [])))
    st, d = call("GET", "/rooms/%d/members" % ROOM, tk["out"])
    check("非群成员调用成员搜索 → 403 not_room_member",
          st == 403 and code_of(d) == "not_room_member", (st, d))

    # ── 14.4 @ 提及 ─────────────────────────────────────────
    # 私聊里 @ 没有语义：只有 conversation_type=room 且 kind=text 才解析。
    for a, b in ((aid["owner"], aid["mem"]), (aid["mem"], aid["owner"])):
        sql("INSERT INTO friendships (owner_id, friend_id, status) VALUES (%d,%d,'active') "
            "ON CONFLICT DO NOTHING" % (a, b))
    st, dm = call("POST", "/messages", tk["owner"], {
        "client_msg_id": "qa20_d_" + os.urandom(6).hex(),
        "conversation_type": "direct", "kind": "text",
        "text": "@%s 私聊里的 @ 不产生提及" % U_MEM, "peer_id": aid["mem"],
        "device_key": "qa20-dev",
    })
    check("私聊里发 @xxx → 200", st == 200, (st, dm))
    check("私聊不解析 @：响应里没有 mentions",
          not mentions_of(dm), dm.get("mentions"))

    st, m = send_room_text(tk["owner"], ROOM, "@%s 你好，请看这条" % U_MEM)
    check("群内 @ 成员 → 200", st == 200, (st, m))
    check("@ 命中：mentions = [{account_id, username}]",
          mention_pairs(m) == [(aid["mem"], U_MEM)], mention_pairs(m))
    M_MENTION = m.get("message_id")

    st, m = send_room_text(tk["owner"], ROOM, "@%s 你不是群成员" % U_OUT)
    check("@ 一个非群成员 → 静默忽略：消息照发、mentions 为空",
          st == 200 and not mentions_of(m), (st, mention_pairs(m)))
    n_out = sql("SELECT count(*) FROM message_mentions WHERE message_id='%s'"
                % m.get("message_id"))
    check("非群成员被 @ 时不落库（不产生永远送不到的提及）", n_out == "0", n_out)

    st, m = send_room_text(tk["owner"], ROOM, "@qa_v20_nobody_zzz 不存在的用户名")
    check("@ 一个不存在的用户名 → mentions 为空、不报错",
          st == 200 and not mentions_of(m), (st, mention_pairs(m)))

    st, m = send_room_text(tk["owner"], ROOM, "@%s 第一次 @%s 第二次" % (U_MEM, U_MEM))
    check("同一消息 @ 同一个人两次 → 去重后只有 1 条",
          st == 200 and len(mentions_of(m)) == 1, mention_pairs(m))
    n_dup = sql("SELECT count(*) FROM message_mentions WHERE message_id='%s'"
                % m.get("message_id"))
    check("去重在库内同样生效（message_mentions 只有 1 行）", n_dup == "1", n_dup)

    st, m = send_room_text(tk["owner"], ROOM, "@%s @%s 一起看" % (U_MEM, U_AT))
    pairs = mention_pairs(m)
    check("一条消息 @ 多个成员 → mentions 含 2 项",
          st == 200 and sorted(p[0] for p in pairs) == sorted([aid["mem"], aid["at"]]), pairs)
    check("mentions 数量不超过 32 上限（常规路径远小于上限）", len(pairs) <= 32, len(pairs))

    st, m = send_room_text(tk["owner"], ROOM, "@%s后面没有空格" % U_MEM)
    check("@username 后面必须跟空格或终止符：紧贴汉字时按最长匹配、不产生提及",
          st == 200 and not mentions_of(m), (st, mention_pairs(m)))

    st, m = send_room_text(tk["owner"], ROOM, "请看一下这条 @%s" % U_MEM)
    check("@ 位于正文末尾（终止符 = 正文结尾）仍能命中",
          st == 200 and mention_pairs(m) == [(aid["mem"], U_MEM)], (st, mention_pairs(m)))

    st, m = send_room_text(tk["owner"], ROOM, "@%s 我自己" % U_OWNER)
    check("自己 @ 自己 → 不产生提及（不算「有人 @ 我」）",
          st == 200 and not mentions_of(m), (st, mention_pairs(m)))

    mv = find_in_history(tk["owner"], ROOM, M_MENTION)
    check("历史接口回带 mentions（不只在发送响应里有）",
          mv is not None and mention_pairs(mv) == [(aid["mem"], U_MEM)],
          None if mv is None else mention_pairs(mv))

    st, convs = call("GET", "/conversations", tk["mem"])
    item = next((c for c in (convs.get("conversations") or [])
                 if c.get("conversation_key") == "r:%d" % ROOM), None)
    check("被 @ 的成员会话列表里能查到该群", st == 200 and item is not None, (st, item))
    check("会话列表 mention_unread > 0（未读里有 @ 我的消息）",
          item is not None and int(item.get("mention_unread") or 0) > 0,
          None if item is None else item.get("mention_unread"))
    check("mention_unread 是 unread 的子集（≤ unread）",
          item is not None
          and int(item.get("mention_unread") or 0) <= int(item.get("unread") or 0),
          None if item is None else (item.get("mention_unread"), item.get("unread")))
    st, rd = call("POST", "/conversations/read", tk["mem"],
                  {"conversation_key": "r:%d" % ROOM})
    check("已读上报 200", st == 200, (st, rd))
    st, convs = call("GET", "/conversations", tk["mem"])
    item = next((c for c in (convs.get("conversations") or [])
                 if c.get("conversation_key") == "r:%d" % ROOM), None)
    check("已读之后 mention_unread 归零",
          item is not None and int(item.get("mention_unread") or 0) == 0,
          None if item is None else item.get("mention_unread"))

    skip("免打扰用户被 @ 时仍收到 Web Push",
         "本机没有可用的 Push 订阅设备（需真实浏览器订阅 + VAPID 密钥），"
         "接口层无法构造收件端；推送穿透逻辑见 messages.go 的 MentionBody / "
         "MentionedAccountIDs，需在浏览器侧人工验证")

    # ── 14.5 消息引用 ───────────────────────────────────────
    st, q1 = send_room_text(tk["owner"], ROOM, "被引用的第一条消息")
    check("发送被引用消息 M1 → 200", st == 200, (st, q1))
    M1 = q1.get("message_id")

    st, q2 = send_quote(tk["mem"], ROOM, "引用 M1 的第二条", M1)
    check("同会话引用 → 200", st == 200, (st, q2))
    quoted = q2.get("quoted") or {}
    check("quoted.message_id 指向被引用消息", quoted.get("message_id") == M1, quoted)
    check("quoted.sender 是被引用消息的发送者，不是引用者",
          (quoted.get("sender") or {}).get("id") == aid["owner"], quoted.get("sender"))
    check("quoted.kind = text", quoted.get("kind") == "text", quoted.get("kind"))
    check("quoted.text 是被引用消息的摘要", quoted.get("text") == "被引用的第一条消息",
          quoted.get("text"))
    check("quoted.recalled = false", quoted.get("recalled") is False, quoted.get("recalled"))
    M2 = q2.get("message_id")

    st, ql = send_room_text(tk["owner"], ROOM, "字" * 60)
    M_LONG = ql.get("message_id")
    st, q3 = send_quote(tk["mem"], ROOM, "引用一条超长消息", M_LONG)
    qtext = (q3.get("quoted") or {}).get("text") or ""
    check("引用摘要按 rune 截断到 50 字 + 省略号（不会切半个汉字）",
          st == 200 and qtext == "字" * 50 + "…",
          (st, len(qtext), qtext[-3:]))

    # 跨会话引用：拿另一个群的消息 id。
    st, o1 = send_room_text(tk["owner"], ROOM2, "另一个群里的消息")
    M_OTHER = o1.get("message_id")
    st, d = send_quote(tk["owner"], ROOM, "跨会话引用", M_OTHER)
    check("跨会话引用 → 400 invalid_quote",
          st == 400 and code_of(d) == "invalid_quote", (st, d))
    check("跨会话文案「引用的消息不在当前会话」",
          err_msg(d) == "引用的消息不在当前会话", err_msg(d))

    # 检查顺序：会话一致性优先于已撤回 —— 不能用报错文案去探测别的会话里
    # 某条消息是否已被撤回（那会变成一条信息泄露侧信道）。
    st, o2 = send_room_text(tk["owner"], ROOM2, "另一个群里随后被撤回的消息")
    M_OTHER2 = o2.get("message_id")
    st, rc = call("POST", "/messages/%s/recall" % M_OTHER2, tk["owner"])
    check("撤回对照组消息（另一个群）200", st == 200, (st, rc))
    st, d = send_quote(tk["owner"], ROOM, "引用别群的已撤回消息", M_OTHER2)
    check("跨会话且已撤回 → 仍报跨会话（证明「跨会话优先于已撤回」）",
          st == 400 and err_msg(d) == "引用的消息不在当前会话", (st, err_msg(d)))

    # 降级核心：只存 ID 不存快照 —— 原消息撤回后引用块必须自动降级。
    st, rc = call("POST", "/messages/%s/recall" % M1, tk["owner"])
    check("A 在 2 分钟内撤回 M1 → 200", st == 200, (st, rc))
    mv = find_in_history(tk["mem"], ROOM, M2)
    qb = (mv or {}).get("quoted") or {}
    check("降级：重新拉取 M2 后 quoted.recalled === true",
          mv is not None and qb.get("recalled") is True, qb)
    check("降级：quoted.text 为空串（原文确实没被快照留在引用里）",
          qb.get("text") == "", qb.get("text"))

    st, d = send_quote(tk["owner"], ROOM, "引用一条已撤回的同会话消息", M1)
    check("引用同会话已撤回消息 → 400 invalid_quote",
          st == 400 and code_of(d) == "invalid_quote", (st, d))
    check("已撤回文案「引用的消息已撤回」", err_msg(d) == "引用的消息已撤回", err_msg(d))

    st, d = send_quote(tk["owner"], ROOM, "引用一条不存在的消息", "msg_qa20_missing")
    check("引用不存在的 message_id → 400 invalid_quote",
          st == 400 and code_of(d) == "invalid_quote", (st, d))
    st, d = send_quote(tk["owner"], ROOM, "引用标识超长", "x" * 200)
    check("quoted_message_id 超长（>128）→ 400 invalid_quote（不浪费一次 DB 往返）",
          st == 400 and code_of(d) == "invalid_quote", (st, d))

    # system 消息：当前代码里没有任何接口会产生 system 消息，只能用 DB 造一条
    # （复制既有消息的密文、kind 改成 system）。覆盖的是 quoteReject 的第三个
    # 分支 —— 真实链路上不可达，属「代码走查 + 半人工构造」。
    sql_expect("DB 造一条 system 消息（接口层无法产生，仅覆盖 quoteReject 第三分支）",
               "INSERT INTO messages (message_id, conversation_type, conversation_key,"
               " sender_id, room_id, kind, content_cipher)"
               " SELECT 'msg_qa20_sys01', 'room', conversation_key, sender_id, room_id,"
               " 'system', content_cipher FROM messages WHERE message_id='%s'"
               " RETURNING message_id" % M_OTHER)
    st, d = send_quote(tk["owner"], ROOM2, "引用一条系统消息", "msg_qa20_sys01")
    check("引用 system 消息 → 400 invalid_quote",
          st == 400 and code_of(d) == "invalid_quote", (st, d))
    check("system 消息文案「系统消息不能被引用」",
          err_msg(d) == "系统消息不能被引用", err_msg(d))
    # 造出来的 system 行密文 AAD 已不匹配，留着会让该群历史 500，立刻删掉。
    sql_try("DELETE FROM messages WHERE message_id='msg_qa20_sys01'")

    # 引用图片消息：kind=image、text 恒为空串（前端据 kind 显示「[图片]」）。
    st, mi = send_room_image(tk["owner"], ROOM, BLOB_PNG)
    check("发送图片消息（复用前面透传的 PNG blob）→ 200", st == 200, (st, mi))
    M_IMG = mi.get("message_id")
    st, q4 = send_quote(tk["mem"], ROOM, "引用一张图片", M_IMG)
    qb = q4.get("quoted") or {}
    check("引用图片消息 → quoted.kind = image",
          st == 200 and qb.get("kind") == "image", (st, qb))
    check("引用图片消息 → quoted.text 为空串", qb.get("text") == "", qb.get("text"))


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
    # v0.20.0 追加：两个验收群的整段会话（@ / 引用 / 图片消息都在里面）。
    sql_try("DELETE FROM messages WHERE conversation_key IN "
            "(SELECT 'r:' || id FROM rooms WHERE name IN ('%s','%s'))"
            % (V20_ROOM, V20_ROOM2))
    sql_try("DELETE FROM messages WHERE sender_id IN (%s) OR peer_id IN (%s)"
            % (idlist, idlist))
    # image_blobs 有 ON DELETE CASCADE，但显式删更直观；同时把 message_mentions
    # 的清理写明白 —— 它靠 messages 级联，下面还会单独断言残留为 0。
    sql_try("DELETE FROM image_blobs WHERE owner_id IN (%s)" % idlist)
    sql_try("DELETE FROM room_members WHERE room_id IN "
            "(SELECT id FROM rooms WHERE name IN ('%s','%s')) "
            "OR account_id IN (%s)" % (V20_ROOM, V20_ROOM2, idlist))
    sql_try("DELETE FROM room_members WHERE room_id IN "
            "(SELECT id FROM rooms WHERE name = '%s') "
            "OR account_id IN (%s)" % (ROOM_NAME, idlist))
    sql_try("DELETE FROM rooms WHERE name IN ('%s','%s')" % (V20_ROOM, V20_ROOM2))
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

    # ── v0.20.0 追加的残留断言 ──
    # message_mentions 靠 messages 级联（ON DELETE CASCADE）清理，这里断言「真的
    # 一条不剩」：留存下来就等于给测试账号永久挂着「被 @ 未读」。
    left_mention = sql("SELECT count(*) FROM message_mentions WHERE account_id IN (%s)"
                       % idlist)
    check("残留：测试账号的 message_mentions 0（随 messages 级联）",
          left_mention == "0", left_mention)
    left_blob = sql("SELECT count(*) FROM image_blobs WHERE owner_id IN (%s)" % idlist)
    check("残留：测试账号的 image_blobs 0", left_blob == "0", left_blob)
    left_v20room = sql("SELECT count(*) FROM rooms WHERE name IN ('%s','%s')"
                       % (V20_ROOM, V20_ROOM2))
    check("残留：v0.20 验收群 0", left_v20room == "0", left_v20room)
    # 对象存储里的密文文件 / 头像 jpg 不随行删除（没有对象根路径可写），
    # 只留提示：残留文件不影响功能，也搜不到明文。
    print("（提示：image_blobs / avatars / covers / room_avatars 的磁盘文件不会随行删除，"
          "均为密文或明文头像图，不影响功能）")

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
