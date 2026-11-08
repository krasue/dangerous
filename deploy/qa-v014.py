#!/usr/bin/env python3
"""v0.14.0 Web Push 的端到端验收。在树莓派上直连 127.0.0.1:8081 运行。

覆盖：能力下发（公钥 / 订阅数）、订阅参数校验（https / 公钥长度 / auth 长度）、
      幂等订阅、退订、测试投递（真的发出去，并被假推送服务收到）、
      **410 自动清理订阅**、**免打扰会话不推送**、未登录 401。

关键设计：脚本在本机起一个假推送服务（127.0.0.1:9310），把它的 http 地址
直接写进 push_subscriptions 表 —— 绕开接口的 https 校验，目的是让「派发 →
加密 → POST」这条链路真的跑一遍网络，而不只是验证参数校验。
为什么值这么做：加密或头部写错时推送服务照样可能返回 2xx，只有真的收到请求
并检查 Content-Encoding / Authorization / 记录长度，才能确认发的是对的格式。

跑完自动清理测试数据（订阅 → 消息 → 房间 → 账号）并关掉假服务。
"""
import base64
import json
import os
import subprocess
import sys
import threading
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

BASE = "http://127.0.0.1:8081/api/v1"
ENV = os.path.expanduser("~/.config/dangerous/server.env")
DSN = ""
for line in open(ENV, encoding="utf-8"):
    if line.startswith("DANGEROUS_DB_DSN="):
        DSN = line.split("=", 1)[1].strip()
        break

PW = "QaV14!Pass2026"
A_USER = ("qa_v14_a", "验收甲")
B_USER = ("qa_v14_b", "验收乙")
ROOM_NAME = "qa14 推送验收群"
FAKE_PORT = 9310

results = []
received = []          # 假推送服务收到的请求
reply_status = [201]   # 假推送服务下一次的响应码


def check(name, ok, detail=""):
    results.append((name, bool(ok), detail))
    print(("PASS " if ok else "FAIL ") + name + (("  → " + str(detail)) if detail and not ok else ""))


def sql(q):
    r = subprocess.run(["psql", DSN, "-tAc", q], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(r.stderr.strip() + "\nSQL: " + q)
    return r.stdout.strip()


def call(method, path, token=None, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(BASE + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req) as resp:
            raw = resp.read()
            return resp.status, (json.loads(raw) if raw else {})
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}")
        except Exception:
            return e.code, {"raw": raw.decode("utf-8", "ignore")}


def code_of(data):
    err = data.get("error")
    return err.get("code") if isinstance(err, dict) else err


def b64u(raw):
    return base64.urlsafe_b64encode(raw).decode().rstrip("=")


def p256_pubkey():
    """用 openssl 生成一个真实的 P-256 公钥（未压缩点，65 字节）。

    为什么不用随机 65 字节：服务端在加密阶段会做 `ecdh.NewPublicKey`，
    不在曲线上的点会直接失败，那这条用例就测不到「真的发出去了」。
    """
    key = subprocess.run(["openssl", "ecparam", "-name", "prime256v1", "-genkey", "-noout"],
                         capture_output=True, check=True).stdout
    der = subprocess.run(["openssl", "ec", "-pubout", "-outform", "DER"],
                         input=key, capture_output=True, check=True).stdout
    point = der[-65:]
    if len(point) != 65 or point[0] != 0x04:
        raise RuntimeError("openssl 没能给出未压缩点")
    return b64u(point)


def auth_secret():
    return b64u(os.urandom(16))


class FakePush(BaseHTTPRequestHandler):
    def do_POST(self):  # noqa: N802
        length = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(length)
        received.append({
            "path": self.path,
            "encoding": self.headers.get("Content-Encoding"),
            "authz": self.headers.get("Authorization") or "",
            "ttl": self.headers.get("TTL"),
            "body_len": len(body),
            "body": body,
        })
        self.send_response(reply_status[0])
        self.send_header("Content-Length", "0")
        self.end_headers()

    def log_message(self, *args):
        pass


def start_fake():
    srv = ThreadingHTTPServer(("127.0.0.1", FAKE_PORT), FakePush)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv


def register(pair):
    st, data = call("POST", "/register", body={
        "username": pair[0], "password": PW, "nickname": pair[1],
        "apply_note": "v0.14 推送验收专用账号，跑完即删",
    })
    return st in (201, 409), (st, data)


def login(pair):
    return call("POST", "/login", body={"username": pair[0], "password": PW})


def main():
    srv = start_fake()

    # ── 0) 账号 ────────────────────────────────────────────
    for pair in (A_USER, B_USER):
        ok, info = register(pair)
        check("注册 " + pair[0], ok, info)
    sql("UPDATE accounts SET account_status='active' WHERE username LIKE 'qa\\_v14\\_%'")

    tokens, ids = {}, {}
    for key, pair in (("a", A_USER), ("b", B_USER)):
        st, data = login(pair)
        check("登录 " + pair[0], st == 200, (st, data))
        if st != 200:
            print(json.dumps(results, ensure_ascii=False))
            sys.exit(1)
        tokens[key] = data["token"]
        ids[key] = data["account"]["id"]
    TA, TB = tokens["a"], tokens["b"]
    IDA, IDB = ids["a"], ids["b"]

    # ── 1) 能力下发 ────────────────────────────────────────
    st, cfg = call("GET", "/push/config", TA)
    check("GET /push/config 200", st == 200, (st, cfg))
    check("服务端已启用推送", cfg.get("enabled") is True, cfg)
    pub = cfg.get("public_key") or ""
    check("下发 VAPID 公钥（65 字节未压缩点）",
          len(base64.urlsafe_b64decode(pub + "=" * (-len(pub) % 4))) == 65 if pub else False, pub[:16])
    check("新账号订阅数为 0", cfg.get("subscriptions") == 0, cfg)

    st, data = call("GET", "/push/config")
    check("未登录拿不到能力（401）", st == 401, (st, data))

    # ── 2) 订阅参数校验 ────────────────────────────────────
    st, data = call("POST", "/push/subscribe", TA, {
        "endpoint": "http://insecure.example.com/wp/x",
        "keys": {"p256dh": p256_pubkey(), "auth": auth_secret()},
        "device_key": "qa14-dev",
    })
    check("http endpoint 被拒（400 invalid_subscription）",
          st == 400 and code_of(data) == "invalid_subscription", (st, data))

    st, data = call("POST", "/push/subscribe", TA, {
        "endpoint": "https://fcm.googleapis.com/wp/qa14-badkey",
        "keys": {"p256dh": "AAAA", "auth": auth_secret()},
        "device_key": "qa14-dev",
    })
    check("公钥长度不对被拒（400）", st == 400 and code_of(data) == "invalid_subscription", (st, data))

    st, data = call("POST", "/push/subscribe", TA, {
        "endpoint": "https://fcm.googleapis.com/wp/qa14-badauth",
        "keys": {"p256dh": p256_pubkey(), "auth": "AAAA"},
        "device_key": "qa14-dev",
    })
    check("auth 长度不对被拒（400）", st == 400 and code_of(data) == "invalid_subscription", (st, data))

    # ── 3) 真订阅（https，只为验证幂等与退订）───────────────
    fake_https = "https://fcm.googleapis.com/wp/qa14-" + os.urandom(4).hex()
    body = {"endpoint": fake_https, "keys": {"p256dh": p256_pubkey(), "auth": auth_secret()},
            "device_key": "qa14-dev"}
    st, data = call("POST", "/push/subscribe", TA, body)
    check("合法订阅 200", st == 200, (st, data))
    st, data = call("POST", "/push/subscribe", TA, body)
    check("重复订阅幂等（仍 200）", st == 200, (st, data))
    n = sql("SELECT count(*) FROM push_subscriptions WHERE account_id=%d" % IDA)
    check("重复订阅不产生第二行", n == "1", n)

    st, cfg2 = call("GET", "/push/config", TA)
    check("订阅数变为 1", cfg2.get("subscriptions") == 1, cfg2)

    st, data = call("POST", "/push/unsubscribe", TA, {"endpoint": fake_https})
    check("退订 200", st == 200, (st, data))
    n = sql("SELECT count(*) FROM push_subscriptions WHERE account_id=%d" % IDA)
    check("退订后行已删除", n == "0", n)

    st, data = call("POST", "/push/test", TA)
    check("无订阅时测试通知 404 no_subscription",
          st == 404 and code_of(data) == "no_subscription", (st, data))

    # ── 4) 真投递：假推送服务在 127.0.0.1 ───────────────────
    local_ep = "http://127.0.0.1:%d/push/qa14" % FAKE_PORT
    p256 = p256_pubkey()
    auth = auth_secret()
    # 绕过接口的 https 校验直接写表：目的是让「加密 + POST」真的跑一遍网络。
    sql("INSERT INTO push_subscriptions (account_id, endpoint, p256dh, auth, device_key) "
        "VALUES (%d,'%s','%s','%s','qa14-dev')" % (IDA, local_ep, p256, auth))

    received.clear()
    reply_status[0] = 201
    st, data = call("POST", "/push/test", TA)
    check("测试通知 200 且 sent=1", st == 200 and data.get("sent") == 1, (st, data, received))
    if received:
        r = received[0]
        check("推送请求带 Content-Encoding: aes128gcm", r["encoding"] == "aes128gcm", r["encoding"])
        check("推送请求带 VAPID Authorization", r["authz"].startswith("vapid t="), r["authz"][:20])
        check("推送请求带 TTL", r["ttl"] == "86400", r["ttl"])
        # 记录 = salt(16) + rs(4) + idlen(1) + keyid(65) + 密文(明文+1+16)
        check("记录长度符合 aes128gcm 格式（>102 且头部 86 字节）",
              r["body_len"] > 102 and r["body"][20] == 65 and r["body"][21] == 0x04,
              (r["body_len"], r["body"][20] if r["body"] else None))
    else:
        check("假推送服务收到请求", False, "0 个请求")

    # ── 5) 410 自动清理 ────────────────────────────────────
    received.clear()
    reply_status[0] = 410
    st, data = call("POST", "/push/test", TA)
    check("410 时 sent=0 failed=1", st == 200 and data.get("sent") == 0 and data.get("failed") == 1,
          (st, data))
    n = sql("SELECT count(*) FROM push_subscriptions WHERE endpoint='%s'" % local_ep)
    check("410 后订阅被自动删除", n == "0", n)

    # ── 6) 免打扰不推送 ────────────────────────────────────
    st, room = call("POST", "/rooms", TA, {"name": ROOM_NAME})
    check("创建聊天群", st == 201, (st, room))
    room_id = room.get("id", 0)
    sql("INSERT INTO room_members (room_id, account_id, role) VALUES (%d,%d,'member') "
        "ON CONFLICT (room_id, account_id) DO UPDATE SET role='member', left_at=NULL" % (room_id, IDB))

    ep_b = "http://127.0.0.1:%d/push/qa14-b" % FAKE_PORT
    sql("INSERT INTO push_subscriptions (account_id, endpoint, p256dh, auth, device_key) "
        "VALUES (%d,'%s','%s','%s','qa14-dev-b')" % (IDB, ep_b, p256_pubkey(), auth_secret()))

    reply_status[0] = 201
    received.clear()
    st, msg = call("POST", "/messages", TA, {
        "client_msg_id": "qa14_" + os.urandom(6).hex(),
        "conversation_type": "room", "kind": "text", "text": "qa14 免打扰之前这条要推",
        "room_id": room_id, "device_key": "qa14-dev",
    })
    check("群消息发送成功", st in (200, 201), (st, msg))
    # 派发是异步的，等一小会儿
    for _ in range(30):
        if len(received) >= 1:
            break
        threading.Event().wait(0.1)
    check("未静音时给成员推送（1 次）", len(received) == 1, len(received))
    # 端到端的硬证据：正文是密文，明文不该出现在推送体里。
    if received:
        blob = received[0]["body"]
        check("推送正文是密文（不含明文 'qa14'）", b"qa14" not in blob, blob[:40])
        # 密文长度 = 记录头 86 + 明文 + 分隔符 1 + GCM tag 16；只能粗略校验「比明文长」。
        check("记录长度 > 86+16（含密文与 tag）", len(blob) > 102, len(blob))
    else:
        check("推送正文是密文（不含明文 'qa14'）", False, "没收到请求")

    sql("INSERT INTO conversation_prefs (account_id, conversation_key, muted) "
        "VALUES (%d,'room:%d',TRUE) ON CONFLICT (account_id, conversation_key) "
        "DO UPDATE SET muted=TRUE" % (IDB, room_id))
    received.clear()
    st, msg = call("POST", "/messages", TA, {
        "client_msg_id": "qa14_" + os.urandom(6).hex(),
        "conversation_type": "room", "kind": "text", "text": "qa14 免打扰之后这条不该推",
        "room_id": room_id, "device_key": "qa14-dev",
    })
    check("群消息发送成功（静音后）", st in (200, 201), (st, msg))
    threading.Event().wait(1.5)
    check("免打扰会话不推送（0 次）", len(received) == 0, len(received))

    sql("UPDATE conversation_prefs SET muted=FALSE WHERE account_id=%d AND conversation_key='room:%d'"
        % (IDB, room_id))
    received.clear()
    st, msg = call("POST", "/messages", TA, {
        "client_msg_id": "qa14_" + os.urandom(6).hex(),
        "conversation_type": "room", "kind": "text", "text": "qa14 取消免打扰后应当恢复推送",
        "room_id": room_id, "device_key": "qa14-dev",
    })
    for _ in range(30):
        if len(received) >= 1:
            break
        threading.Event().wait(0.1)
    check("取消免打扰后恢复推送（1 次）", len(received) == 1, len(received))

    # ── 7) 一个账号多条订阅：两台设备各推一次 ────────────────
    ep_b2 = "http://127.0.0.1:%d/push/qa14-b2" % FAKE_PORT
    sql("INSERT INTO push_subscriptions (account_id, endpoint, p256dh, auth, device_key) "
        "VALUES (%d,'%s','%s','%s','qa14-dev-b2')" % (IDB, ep_b2, p256_pubkey(), auth_secret()))
    received.clear()
    st, msg = call("POST", "/messages", TA, {
        "client_msg_id": "qa14_" + os.urandom(6).hex(),
        "conversation_type": "room", "kind": "text", "text": "qa14 两台设备都要响",
        "room_id": room_id, "device_key": "qa14-dev",
    })
    for _ in range(30):
        if len(received) >= 2:
            break
        threading.Event().wait(0.1)
    check("同一账号的两条订阅各推一次", len(received) == 2, len(received))

    # ── 8) 清理 ────────────────────────────────────────────
    srv.shutdown()
    clean()
    print("\n%d 项断言，失败 %d 项" % (len(results), sum(1 for _, ok, _ in results if not ok)))
    if any(not ok for _, ok, _ in results):
        sys.exit(1)


def clean():
    sql("DELETE FROM push_subscriptions WHERE account_id IN "
        "(SELECT id FROM accounts WHERE username LIKE 'qa\\_v14\\_%')")
    sql("DELETE FROM messages WHERE sender_id IN "
        "(SELECT id FROM accounts WHERE username LIKE 'qa\\_v14\\_%')")
    sql("DELETE FROM room_members WHERE room_id IN "
        "(SELECT id FROM rooms WHERE owner_id IN "
        "(SELECT id FROM accounts WHERE username LIKE 'qa\\_v14\\_%'))")
    sql("DELETE FROM rooms WHERE owner_id IN "
        "(SELECT id FROM accounts WHERE username LIKE 'qa\\_v14\\_%')")
    sql("DELETE FROM conversation_prefs WHERE account_id IN "
        "(SELECT id FROM accounts WHERE username LIKE 'qa\\_v14\\_%')")
    sql("DELETE FROM sessions WHERE account_id IN "
        "(SELECT id FROM accounts WHERE username LIKE 'qa\\_v14\\_%')")
    sql("DELETE FROM accounts WHERE username LIKE 'qa\\_v14\\_%'")
    left = sql("SELECT count(*) FROM accounts WHERE username LIKE 'qa\\_v14\\_%'")
    check("测试账号已清理", left == "0", left)


if __name__ == "__main__":
    try:
        main()
    except Exception as e:  # noqa: BLE001
        print("异常：", e)
        try:
            clean()
        except Exception:
            pass
        sys.exit(1)
