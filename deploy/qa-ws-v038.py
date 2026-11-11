#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""v0.38.0 「不刷新即见」验收：对端写了内容，本机浏览器的 WS 必须收到信号帧。

用户的原话是「服务器之间消息能够互通了，但是必须要刷新浏览器才能显示，我需要不刷新，
直接显示。」v0.37.2 把消息那条修好了；这一版要把**评论与点赞**也接上同一套判据。

判据很干净：A 的浏览器连在 n0 上（裸 WebSocket，不经过前端），
B 在 **n1** 发文章 / 写评论 / 点赞。A 的连接必须收到：

  · `articles_changed` —— 文章或它的互动变了；
  · `moments_changed` —— 朋友圈或它的互动变了。

帧里只有信号、没有内容，这是有意的：内容要按收件人过滤（草稿只有作者能看、
朋友圈只有好友能看），而服务端推的是全体在线设备。前端收到信号后自己重拉，
这一层只负责保证「信号真的到了」。

用法：python3 deploy/qa-ws-v038.py [--keep]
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
import urllib.error
import urllib.parse
import urllib.request

N0 = os.environ.get("N0", "https://<N0_PUBLIC_HOST>")
N1 = os.environ.get("N1", "https://<USER_DOMAIN>")
SSH0 = os.environ.get("SSH0", "pi")
SSH1 = os.environ.get("SSH1", "root@<N1_PUBLIC_IP>")
H0 = ("<N0_PUBLIC_HOST>", 443)
H1 = ("<USER_DOMAIN>", 443)

PW = "QaWsV0382026"
TAG = "%d" % (int(time.time()) % 100000)
A = "qa_w8_a_" + TAG   # 家节点 n0，WS 连 n0
B = "qa_w8_b_" + TAG   # 家节点 n1

results = []


def check(name, ok, detail=None):
    results.append((name, bool(ok), detail))
    print(("  ✓ " if ok else "  ✗ ") + name)
    if not ok and detail is not None:
        print("      明细：%r" % (detail,))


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


class WS:
    """最小 WebSocket 客户端：只用标准库。

    为了一个验收脚本装 websocket-client 不值得，而「服务端推没推」
    这件事必须绕开前端才能测准。
    """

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


def purge():
    for host in (SSH0, SSH1):
        sql(host, """
            DELETE FROM article_comments WHERE author_id IN
              (SELECT id FROM accounts WHERE username LIKE 'qa_w8_%');
            DELETE FROM article_likes WHERE account_id IN
              (SELECT id FROM accounts WHERE username LIKE 'qa_w8_%');
            DELETE FROM articles WHERE author_id IN
              (SELECT id FROM accounts WHERE username LIKE 'qa_w8_%');
            DELETE FROM moment_comments WHERE author_id IN
              (SELECT id FROM accounts WHERE username LIKE 'qa_w8_%');
            DELETE FROM moment_likes WHERE account_id IN
              (SELECT id FROM accounts WHERE username LIKE 'qa_w8_%');
            DELETE FROM moments WHERE author_id IN
              (SELECT id FROM accounts WHERE username LIKE 'qa_w8_%');
            DELETE FROM friendships WHERE owner_id IN
              (SELECT id FROM accounts WHERE username LIKE 'qa_w8_%');
            DELETE FROM conversation_prefs WHERE account_id IN
              (SELECT id FROM accounts WHERE username LIKE 'qa_w8_%');
            DELETE FROM accounts WHERE username LIKE 'qa_w8_%';
        """)


def main():
    print("═══ v0.38.0 「不刷新即见」验收（A 连 n0，B 在 n1 写）═══")
    purge()

    print("\n[1] 建号")
    st, b = api(N0, "POST", "/api/v1/register", {
        "username": A, "password": PW, "phone": "139%s101" % TAG.zfill(5),
        "apply_note": "v0.38 WS 验收"})
    check("A 在 n0 注册", st in (200, 201), b)
    st, b = api(N1, "POST", "/api/v1/register", {
        "username": B, "password": PW, "phone": "139%s102" % TAG.zfill(5),
        "apply_note": "v0.38 WS 验收"})
    check("B 在 n1 注册", st in (200, 201), b)
    for host in (SSH0, SSH1):
        sql(host, """UPDATE accounts SET account_status='active', approved_at=now(),
                     must_change_password=false, updated_at=now()
                      WHERE username IN ('%s','%s');""" % (A, B))
    time.sleep(3)
    ia = sql(SSH0, "SELECT id FROM accounts WHERE username='%s';" % A)
    ib = sql(SSH1, "SELECT id FROM accounts WHERE username='%s';" % B)
    check("A/B 都建好了", ia.isdigit() and ib.isdigit(), (ia, ib))
    if not (ia.isdigit() and ib.isdigit()):
        return summary()
    for host in (SSH0, SSH1):
        sql(host, """INSERT INTO friendships (owner_id, friend_id, status)
                     VALUES (%s,%s,'active'),(%s,%s,'active')
                     ON CONFLICT (owner_id, friend_id) DO UPDATE SET status='active';"""
            % (ia, ib, ib, ia))

    st, ta, _ = login(N0, A)
    st2, tb, _ = login(N1, B)
    check("两人都能登录", st == 200 and st2 == 200 and bool(ta) and bool(tb), (st, st2))
    if not (ta and tb):
        return summary()

    print("\n[2] A 的浏览器连 n0")
    ws = open_ws(N0, H0, ta, "qa-w8-a-%s" % TAG)
    check("A 的 WS 已连上 n0（收到 hello）", True)

    try:
        print("\n[3] B 在 n1 发文章 → A（n0）必须收到 articles_changed")
        t0 = time.time()
        st, av = api(N0, "POST", "/api/v1/articles", {
            "title": "WS%s" % TAG, "body": "信号帧验收", "publish": False}, token=ta)
        # 先让 A 自己发一篇（草稿），会触发 n0 本机的 articles_changed；
        # 这一条验证「本机写也会推」，把帧清干净再测跨节点。
        if ws.read_until("articles_changed", 8) is None:
            check("本机写草稿触发 articles_changed", False, "8s 内没收到")
        else:
            check("本机写草稿触发 articles_changed", True)
            print("      本机 → 本机：%dms" % int((time.time() - t0) * 1000))

        art = (av or {}).get("article_id") or ""
        t1 = time.time()
        st, b2 = api(N1, "POST", "/api/v1/articles", {
            "title": "WS%s_n1" % TAG, "body": "来自 n1 的文章", "publish": True}, token=tb)
        check("B 在 n1 发文章", st in (200, 201), b2)
        got = ws.read_until("articles_changed", 20)
        dt = int((time.time() - t1) * 1000)
        check("A（n0）收到跨节点的 articles_changed", got is not None, "20s 内没收到")
        if got is not None:
            print("      n1→n0 信号到达：%dms" % dt)

        # 拿 n1 那篇文章的 id：A 的库里已经同步过来了
        art_n1 = sql(SSH0, "SELECT id FROM articles WHERE title_cipher IS NOT NULL "
                           "AND author_id = %s LIMIT 1;" % ib)
        print("\n[4] B 在 n1 评论自己的文章 → A（n0）必须收到 articles_changed")
        t2 = time.time()
        st, cv = api(N1, "POST", "/api/v1/articles/%s/comments" % art_n1,
                     {"text": "WS 信号帧验收"}, token=tb)
        check("B 在 n1 写评论", st in (200, 201), cv)
        got = ws.read_until("articles_changed", 20)
        dt = int((time.time() - t2) * 1000)
        check("A（n0）收到评论引起的 articles_changed", got is not None, "20s 内没收到")
        if got is not None:
            print("      评论 → 信号：%dms" % dt)

        print("\n[5] B 在 n1 发朋友圈 → A（n0）必须收到 moments_changed")
        t3 = time.time()
        st, mv = api(N1, "POST", "/api/v1/moments",
                     {"text": "WS%s 动态" % TAG, "visibility": "friends"}, token=tb)
        check("B 在 n1 发朋友圈", st in (200, 201), mv)
        got = ws.read_until("moments_changed", 20)
        dt = int((time.time() - t3) * 1000)
        check("A（n0）收到 moments_changed", got is not None, "20s 内没收到")
        if got is not None:
            print("      动态 → 信号：%dms" % dt)

        mid = sql(SSH0, "SELECT moment_id FROM moments WHERE author_id = %s LIMIT 1;" % ib)
        print("\n[6] B 在 n1 评论朋友圈 → A（n0）必须收到 moments_changed")
        t4 = time.time()
        st, cv = api(N1, "POST", "/api/v1/moments/%s/comments" % mid,
                     {"text": "WS 朋友圈评论"}, token=tb)
        check("B 在 n1 评论朋友圈", st in (200, 201), cv)
        got = ws.read_until("moments_changed", 20)
        dt = int((time.time() - t4) * 1000)
        check("A（n0）收到朋友圈评论引起的 moments_changed", got is not None, "20s 内没收到")
        if got is not None:
            print("      评论 → 信号：%dms" % dt)
            check("帧里只有信号、没有正文",
                  isinstance(got, dict) and set(got.keys()) <= {"kind"}, got)
    finally:
        ws.close()

    return summary()


def summary():
    total = len(results)
    ok = sum(1 for _, v, _ in results if v)
    print("\n═══ 结果：%d/%d 通过 ═══" % (ok, total))
    if ok < total:
        for name, v, detail in results:
            if not v:
                print("  ✗ %s  %r" % (name, detail))
    return 0 if ok == total else 1


if __name__ == "__main__":
    try:
        rc = main()
    except Exception:
        import traceback
        traceback.print_exc()
        rc = 2
    if "--keep" not in sys.argv:
        try:
            purge()
        except Exception as e:
            print("清理失败（不影响结论）：%s" % e)
    sys.exit(rc)
