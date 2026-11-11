#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""v0.37.2 实时推送验收：消息到达时，**人连在哪台**就要推到哪台。

背景（用户原话）：「服务器之间消息能够互通了，但是必须要刷新浏览器才能显示。」

先说结论性事实：库里的消息是对的，问题在**推给谁**。旧代码在远端消息落地时用
「收件人住不住本机」决定要不要推 —— `replica`（两个当事人都不是本机用户）直接
返回，一个 WS 帧都不发。这在「人都登录在自己家节点」时成立；但联邦的用法恰好是
异地登录：**接收人的浏览器连在哪台，跟他的家节点没有任何关系**。
于是消息落在一台、连接在另一台，浏览器里什么都不会动，直到刷新去拉 history。

这个脚本不碰浏览器，直接用裸 WebSocket 连服务器 —— 只有这样才能把
「服务端没推」和「前端收到没渲染」分开。三种排布各验一遍：

  1. 常态：A 在 n0（家 n0）、B 在 n1（家 n1），B 连 n1；
  2. 全异地：A 在 n1、B 在 n0，B 连 n0 —— **这就是用户踩到的那条**；
  3. 同一账号双开：X 同时连 n0 与 n1，对端发一条，两个连接都要收到。

用法：python3 deploy/qa-ws-push.py [--keep]
环境变量（可选）：N0 / N1 / SSH0 / SSH1。
"""
import base64
import json
import os
import socket
import ssl
import struct
import subprocess
import sys
import time
import traceback
import urllib.error
import urllib.parse
import urllib.request

N0 = os.environ.get("N0", "https://<N0_PUBLIC_HOST>")
N1 = os.environ.get("N1", "https://<USER_DOMAIN>")
SSH0 = os.environ.get("SSH0", "pi")
SSH1 = os.environ.get("SSH1", "root@<N1_PUBLIC_IP>")
H0 = ("<N0_PUBLIC_HOST>", 443)
H1 = ("<USER_DOMAIN>", 443)

PW = "QaWsPush2026"
SUF = "%d" % (int(time.time()) % 100000)
A = "qa_wp_a_" + SUF   # 家节点 n0
B = "qa_wp_b_" + SUF   # 家节点 n1

results = []


def check(name, ok, detail=None):
    results.append((name, bool(ok), detail))
    print(("  ✓ " if ok else "  ✗ ") + name)
    if not ok and detail is not None:
        print("      明细：%r" % (detail,))


# ────────────────────────── 服务器侧 ──────────────────────────

def sql(host, q):
    b = base64.b64encode(q.encode()).decode()
    if host == SSH0:
        remote = ('set -a; . ~/.config/dangerous/server.env; set +a; '
                  'echo %s | base64 -d | psql "$DANGEROUS_DB_DSN" -tAqf -' % b)
    else:
        remote = 'echo %s | base64 -d | su - postgres -c "psql -d dangerous -tAqf -"' % b
    r = subprocess.run(["ssh", "-o", "ConnectTimeout=20", host, remote],
                       capture_output=True, text=True, timeout=120)
    if r.returncode != 0:
        raise RuntimeError("SQL 失败(%s)：%s" % (host, r.stderr.strip()[:300]))
    return (r.stdout or "").strip()


def _api_once(base, method, path, body, token, timeout):
    data = None
    headers = {}
    if body is not None:
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    if token:
        headers["Authorization"] = "Bearer " + token
    req = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            raw = r.read() or b"{}"
            return r.status, json.loads(raw)
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}")
        except Exception:
            return e.code, {"raw": raw[:200].decode("utf-8", "ignore")}
    except Exception as e:
        return 0, {"err": str(e)[:150]}


def api(base, method, path, body=None, token=None, timeout=45):
    last = (0, {})
    for i in range(5):
        st, out = _api_once(base, method, path, body, token, timeout)
        last = (st, out)
        if st != 0:
            return st, out
        if i < 4:
            time.sleep(2 + i * 2)
    return last


# ────────────────────────── 最小 WebSocket 客户端 ──────────────────────────
# 只用标准库：这台机器上没有 websocket-client，而为了一个验收脚本去装依赖不值得。
# 服务端帧一律不掩码、控制帧只有 ping/pong/close，足够用。

class WS:
    def __init__(self, host, port, path, timeout=20):
        raw = socket.create_connection((host, port), timeout=timeout)
        self.s = ssl.create_default_context().wrap_socket(raw, server_hostname=host)
        key = base64.b64encode(os.urandom(16)).decode()
        self.s.sendall(("GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\n"
                        "Connection: Upgrade\r\nSec-WebSocket-Key: %s\r\n"
                        "Sec-WebSocket-Version: 13\r\n\r\n" % (path, host, key)).encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            chunk = self.s.recv(4096)
            if not chunk:
                raise RuntimeError("握手期间连接被关闭")
            buf += chunk
        head, self.buf = buf.split(b"\r\n\r\n", 1)
        if b"101" not in head.split(b"\r\n")[0]:
            raise RuntimeError("握手失败：%r" % head[:200].decode("utf-8", "ignore"))

    def _exact(self, n, deadline):
        while len(self.buf) < n:
            left = deadline - time.time()
            if left <= 0:
                raise socket.timeout()
            self.s.settimeout(left)
            chunk = self.s.recv(65536)
            if not chunk:
                raise RuntimeError("连接关闭")
            self.buf += chunk
        out, self.buf = self.buf[:n], self.buf[n:]
        return out

    def read_until(self, want_type, timeout):
        """读到指定 type 的帧就返回它的 data；超时返回 None。其它帧忽略。"""
        deadline = time.time() + timeout
        while True:
            try:
                h = self._exact(2, deadline)
            except socket.timeout:
                return None
            opcode = h[0] & 0x0F
            masked = h[1] & 0x80
            ln = h[1] & 0x7F
            if ln == 126:
                ln = struct.unpack(">H", self._exact(2, deadline))[0]
            elif ln == 127:
                ln = struct.unpack(">Q", self._exact(8, deadline))[0]
            mask = self._exact(4, deadline) if masked else b""
            payload = self._exact(ln, deadline) if ln else b""
            if masked:
                payload = bytes(payload[i] ^ mask[i % 4] for i in range(len(payload)))
            if opcode == 9:
                self._pong(payload)
                continue
            if opcode == 8:
                raise RuntimeError("对端关闭连接")
            if opcode in (1, 2):
                try:
                    frame = json.loads(payload.decode("utf-8", "ignore"))
                except Exception:
                    continue
                if frame.get("type") == want_type:
                    return frame.get("data")

    def _pong(self, payload):
        mask = os.urandom(4)
        ln = len(payload)
        head = bytes([0x8A]) + (bytes([0x80 | ln]) if ln < 126 else
                               bytes([0x80 | 126]) + struct.pack(">H", ln))
        self.s.sendall(head + mask + bytes(payload[i] ^ mask[i % 4] for i in range(ln)))

    def close(self):
        try:
            self.s.close()
        except Exception:
            pass


def open_ws(base, host, token, device):
    st, body = api(base, "POST", "/api/v1/ws/ticket", {}, token=token)
    if st != 200:
        raise RuntimeError("取 ticket 失败：%s %r" % (st, body))
    ws = WS(host[0], host[1], "/api/v1/ws?ticket=%s&device_id=%s"
            % (urllib.parse.quote(body["ticket"]), device))
    hello = ws.read_until("hello", 15)
    if not hello:
        raise RuntimeError("连上了但没收到 hello")
    return ws


def login(base, user):
    st, body = api(base, "POST", "/api/v1/login", {"username": user, "password": PW})
    return st, (body.get("token") if isinstance(body, dict) else None), body


def send(base, token, peer, text, tag):
    return api(base, "POST", "/api/v1/messages", {
        "client_msg_id": "%s-%d" % (tag, int(SUF)),
        "conversation_type": "direct", "kind": "text", "text": text,
        "peer_id": int(peer), "device_key": "qa-wp-" + tag}, token=token)


def purge():
    for host in (SSH0, SSH1):
        sql(host, "DELETE FROM messages WHERE sender_id IN "
                  "(SELECT id FROM accounts WHERE username LIKE 'qa_wp_%') "
                  "OR peer_id IN (SELECT id FROM accounts WHERE username LIKE 'qa_wp_%');"
                  "DELETE FROM friendships WHERE owner_id IN "
                  "(SELECT id FROM accounts WHERE username LIKE 'qa_wp_%');"
                  "DELETE FROM conversation_prefs WHERE account_id IN "
                  "(SELECT id FROM accounts WHERE username LIKE 'qa_wp_%');"
                  "DELETE FROM accounts WHERE username LIKE 'qa_wp_%';")


# ────────────────────────── 主流程 ──────────────────────────

def main():
    keep = "--keep" in sys.argv
    print("== v0.37.2 实时推送验收：人连在哪台，就要推到哪台 ==")

    h0 = api(N0, "GET", "/healthz", timeout=20)[1]
    h1 = api(N1, "GET", "/healthz", timeout=20)[1]
    v0, v1 = h0.get("version"), h1.get("version")

    def vt(s):
        try:
            return tuple(int(x) for x in str(s).lstrip("v").split("."))
        except Exception:
            return (0, 0, 0)

    check("0. 两端版本一致且 ≥ v0.37.2", v0 == v1 and vt(v0) >= (0, 37, 2), (v0, v1))

    print("\n-- 准备两个号（A 家 n0，B 家 n1）--")
    purge()
    print("   A 注册 n0 ->", api(N0, "POST", "/api/v1/register",
                              {"username": A, "password": PW, "phone": "13900000701",
                               "apply_note": "实时推送验收"})[0])
    print("   B 注册 n1 ->", api(N1, "POST", "/api/v1/register",
                              {"username": B, "password": PW, "phone": "13900000702",
                               "apply_note": "实时推送验收"})[0])
    ia = sql(SSH0, "SELECT id FROM accounts WHERE username='%s';" % A)
    ib = sql(SSH1, "SELECT id FROM accounts WHERE username='%s';" % B)
    print("   A id=%s（n0）  B id=%s（n1）" % (ia, ib))
    for host in (SSH0, SSH1):
        sql(host, "UPDATE accounts SET account_status='active', approved_at=now(), "
                  "must_change_password=false, updated_at=now() "
                  "WHERE username IN ('%s','%s');" % (A, B))
        sql(host, """INSERT INTO friendships (owner_id, friend_id, status, created_at)
                     SELECT %s::bigint, %s::bigint, 'active', now()
                      WHERE NOT EXISTS (SELECT 1 FROM friendships WHERE owner_id=%s::bigint AND friend_id=%s::bigint);
                     INSERT INTO friendships (owner_id, friend_id, status, created_at)
                     SELECT %s::bigint, %s::bigint, 'active', now()
                      WHERE NOT EXISTS (SELECT 1 FROM friendships WHERE owner_id=%s::bigint AND friend_id=%s::bigint);"""
            % (ia, ib, ia, ib, ib, ia, ib, ia))
    time.sleep(2)

    st_a0, tok_a0, _ = login(N0, A)
    st_b1, tok_b1, _ = login(N1, B)
    st_a1, tok_a1, _ = login(N1, A)
    st_b0, tok_b0, _ = login(N0, B)
    check("1. 两个号在**两台**都能登录（4 次）",
          all(x == 200 for x in (st_a0, st_b1, st_a1, st_b0)),
          (st_a0, st_b1, st_a1, st_b0))
    if not (tok_a0 and tok_b1 and tok_a1 and tok_b0):
        check("1.1 四个 token 都拿到了", False, (st_a0, st_b1, st_a1, st_b0))
        return summary()

    print("\n-- 2. 常态：B 连 n1（他的家节点），A 在 n0 发 --")
    ws_b1 = open_ws(N1, H1, tok_b1, "qa-wp-b1-" + SUF)
    time.sleep(0.5)
    st, body = send(N0, tok_a0, ib, "常态推送 " + SUF, "normal")
    mid = body.get("message_id") if isinstance(body, dict) else None
    got = ws_b1.read_until("message", 8)
    check("2.1 B 连在 n1 时收到 message 帧", bool(got) and got.get("message_id") == mid,
          (st, mid, (got or {}).get("message_id")))
    ws_b1.close()

    print("\n-- 3. 全异地：B 连 n0（家却是 n1），A 在 n1 发 —— 用户踩到的那条 --")
    ws_b0 = open_ws(N0, H0, tok_b0, "qa-wp-b0-" + SUF)
    time.sleep(0.5)
    st, body = send(N1, tok_a1, ib, "异地推送 " + SUF, "remote")
    mid2 = body.get("message_id") if isinstance(body, dict) else None
    got2 = ws_b0.read_until("message", 8)
    check("3.1 B 连在 n0（家是 n1）时也收到 message 帧 —— 不刷新就能显示",
          bool(got2) and got2.get("message_id") == mid2,
          (st, mid2, (got2 or {}).get("message_id")))
    if got2:
        check("3.2 帧里的会话键与正文都对得上",
              got2.get("conversation_key") == "d:%d:%d" % (min(int(ia), int(ib)), max(int(ia), int(ib)))
              and got2.get("text") == "异地推送 " + SUF,
              (got2.get("conversation_key"), got2.get("text")))
    ws_b0.close()

    print("\n-- 4. 同一账号双开：B 同时连 n0 与 n1，两边都要收到 --")
    w1 = open_ws(N1, H1, tok_b1, "qa-wp-b1b-" + SUF)
    w0 = open_ws(N0, H0, tok_b0, "qa-wp-b0b-" + SUF)
    time.sleep(0.5)
    st, body = send(N0, tok_a0, ib, "双开推送 " + SUF, "both")
    mid3 = body.get("message_id") if isinstance(body, dict) else None
    g1 = w1.read_until("message", 8)
    g0 = w0.read_until("message", 8)
    check("4.1 连 n1 的那个连接收到", bool(g1) and g1.get("message_id") == mid3,
          (mid3, (g1 or {}).get("message_id")))
    check("4.2 连 n0 的那个连接也收到", bool(g0) and g0.get("message_id") == mid3,
          (mid3, (g0 or {}).get("message_id")))
    w1.close()
    w0.close()

    print("\n-- 5. 不重复：同一条消息不该推两遍 --")
    ws = open_ws(N1, H1, tok_b1, "qa-wp-dup-" + SUF)
    time.sleep(0.5)
    st, body = send(N1, tok_a1, ib, "去重检查 " + SUF, "dup")
    mid4 = body.get("message_id") if isinstance(body, dict) else None
    first = ws.read_until("message", 8)
    second = ws.read_until("message", 3)
    check("5.1 只收到一帧（第二次等待超时）",
          bool(first) and first.get("message_id") == mid4 and second is None,
          (mid4, (first or {}).get("message_id"), (second or {}).get("message_id")))
    ws.close()

    if not keep:
        print("\n-- 清理测试账号 --")
        purge()
        print("   已清理")

    return summary()


def summary():
    total = len(results)
    passed = sum(1 for _, ok, _ in results if ok)
    print("\n" + "=" * 56)
    print("  通过 %d / %d" % (passed, total))
    if passed != total:
        print("  失败项：")
        for name, ok, _ in results:
            if not ok:
                print("    ✗ " + name)
    print("=" * 56)
    return 0 if passed == total else 1


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception:
        traceback.print_exc()
        sys.exit(2)
