#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""v0.38.3 群邀请跨节点验收：树莓派 n0 ↔ 阿里云 n1。

验的是同一个诉求的第四块：「所有都要感觉像一个服务器」。

改造前，群邀请这条链路上有三处判断依赖 `home_node`：

  · room-invite        `inviterHome != peerNode → 403`  异地登录**永远拉不了人**
  · room-invite-handle `inviteeHome != peerNode → 403`  异地登录**永远点不了接受**
  · 邀请通知            只发给被邀请人的**家节点**          两端都不亮 → 「要刷新才出现」

三条的前提都是「用户只在自己家节点登录」，而联邦里这句话永远不成立。
所以本脚本的判据只有一条：**让账号住在 n0、人却在 n1 操作**，
看这件事还能不能做成。

触发条件要精确，否则测了个寂寞（这一点写在这里，免得下次改动时想不起来）：

    转发发生在 room.HomeNode != 本机节点时；
    旧判据比较的是 inviterHome 与「请求方节点」。
    → 必须让 群归属 n0、邀请人归属 n0、却登录在 n1。
    此时 n1 把请求转给 n0，peerNode=n1，而 inviterHome=n0 → 旧代码 403。

用法：python3 deploy/qa-v039.py [--keep]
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
import urllib.error
import urllib.parse
import urllib.request

N0 = os.environ.get("N0", "https://<N0_PUBLIC_HOST>")
N1 = os.environ.get("N1", "https://<USER_DOMAIN>")
SSH0 = os.environ.get("SSH0", "pi")
SSH1 = os.environ.get("SSH1", "root@<N1_PUBLIC_IP>")
H1 = ("<USER_DOMAIN>", 443)

PW = "QaR39Pass2026"
TAG = "%d" % (int(time.time()) % 100000)
A = "qa_r39_a_" + TAG   # 群主，家节点 n0
B = "qa_r39_b_" + TAG   # 被邀请人，家节点 n0（接受）
C = "qa_r39_c_" + TAG   # 被邀请人，家节点 n0（拒绝）
D = "qa_r39_d_" + TAG   # 被邀请人，家节点 n0（收通知）
ROOM_NAME = "R39群" + TAG

results = []


def check(name, ok, detail=None):
    results.append((name, bool(ok), detail))
    print(("  ✓ " if ok else "  ✗ ") + name)
    if not ok and detail is not None:
        print("      明细：%r" % (detail,))


# ────────────────────────── 基础设施 ──────────────────────────

def sql(host, q):
    b = base64.b64encode(q.encode()).decode()
    if host == SSH0:
        remote = ('set -a; . ~/.config/dangerous/server.env; set +a; '
                  'echo %s | base64 -d | psql "$DANGEROUS_DB_DSN" -tAqf - -v ON_ERROR_STOP=1' % b)
    else:
        remote = ('echo %s | base64 -d | su - postgres -c '
                  '"psql -d dangerous -tAqf - -v ON_ERROR_STOP=1"' % b)
    p = subprocess.run(["ssh", "-o", "ConnectTimeout=20", host, remote],
                       capture_output=True, text=True, timeout=180)
    if p.returncode != 0:
        raise RuntimeError("SQL 失败(%s)：%s" % (host, p.stderr.strip()[:400]))
    return p.stdout.strip()


def count_sql(host, q):
    out = sql(host, q).strip()
    try:
        return int(out.splitlines()[0])
    except Exception:
        return -1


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
            return e.code, {"raw": raw[:300].decode("utf-8", "ignore")}
    except Exception as e:
        return 0, {"err": str(e)[:200]}


def api(base, method, path, body=None, token=None, timeout=45):
    """带重试：公网隧道偶发 SSL: UNEXPECTED_EOF，一次失败不等于功能坏。"""
    last = (0, {})
    for i in range(5):
        st, out = _api_once(base, method, path, body, token, timeout)
        last = (st, out)
        if st != 0:
            return st, out
        if i < 4:
            time.sleep(2 + i * 2)
    return last


def login(base, user):
    st, body = api(base, "POST", "/api/v1/login", {"username": user, "password": PW})
    return st, (body.get("token") if isinstance(body, dict) else None), body


def wait_login(base, user, tries=8):
    """等目录同步把人带到目标节点，再登录。

    🔴 不重试就登录，失败会被误判成「异地登录不可用」—— 而这恰恰是本脚本
    要证的相反结论。所以这里必须把「人还没同步过来」和「登录被拒」分开。
    """
    last = (0, None, {})
    for i in range(tries):
        st, tok, body = login(base, user)
        if st == 200 and tok:
            return st, tok, body
        last = (st, tok, body)
        time.sleep(3)
    return last


def account_id(host, username):
    return sql(host, "SELECT id FROM accounts WHERE username='%s' AND deleted_at IS NULL;" % username)


def home_node(host, username):
    return sql(host, "SELECT home_node FROM accounts WHERE username='%s' AND deleted_at IS NULL;" % username)


def set_active(host, username, role="user"):
    sql(host, """
        UPDATE accounts SET account_status='active', approved_at=now(),
               role='%s', must_change_password=false, updated_at=now()
         WHERE username='%s' AND deleted_at IS NULL;
    """ % (role, username))


def make_friends(host, a, b):
    """直接在库里建双向好友。

    邀请的落库判据里有 `AreFriends(inviter, invitee)`，非好友一律 skip 且不说明
    原因（防枚举）。所以不先建好友，本脚本会在「邀请成功但 created=0、
    skipped=[对方]」上卡住 —— 那看起来像邀请坏了，其实是关系没建。
    """
    sql(host, """
        INSERT INTO friendships (owner_id, friend_id, status)
        VALUES (%s,%s,'active'), (%s,%s,'active')
        ON CONFLICT (owner_id, friend_id) DO UPDATE SET status='active';
    """ % (a, b, b, a))


def purge():
    like = "qa_r39_%"
    for host in (SSH0, SSH1):
        # 先断审计外键（NO ACTION），否则删账号一定 23503。
        sql(host, """
            UPDATE admin_audit SET target_id = NULL
             WHERE target_id IN (SELECT id FROM accounts WHERE username LIKE '%s');
            DELETE FROM admin_audit
             WHERE admin_id IN (SELECT id FROM accounts WHERE username LIKE '%s');
        """ % (like, like))
        sql(host, """
            DELETE FROM room_invitations
             WHERE inviter_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR invitee_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM room_members
             WHERE account_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM rooms
             WHERE name LIKE 'R39群%%'
               AND owner_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM conversation_prefs
             WHERE account_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM friendships
             WHERE owner_id  IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR friend_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM accounts WHERE username LIKE '%(l)s';
        """ % {"l": like})


# ────────────────────────── 最小 WebSocket ──────────────────────────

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


# ────────────────────────── 主流程 ──────────────────────────

def vtuple(v):
    try:
        return tuple(int(x) for x in str(v).lstrip("v").split("."))
    except Exception:
        return (0, 0, 0)


def main():
    print("═══ v0.38.3 群邀请跨节点验收（账号住 n0、人登录在 n1）═══")

    print("\n[0] 两台版本")
    for name, base in (("n0", N0), ("n1", N1)):
        st, body = api(base, "GET", "/healthz")
        check("%s healthz 200" % name, st == 200, body)
        ver = str(body.get("version") or "")
        check("%s 版本 ≥ v0.38.3（实际 %s）" % (name, ver), vtuple(ver) >= (0, 38, 3), ver)
        check("%s 数据库 up" % name, body.get("database") == "up", body.get("database"))

    purge()

    print("\n[1] 建号：四个账号都注册在 n0（家节点 n0）")
    for i, u in enumerate((A, B, C, D)):
        st, body = api(N0, "POST", "/api/v1/register", {
            "username": u, "password": PW, "phone": "138%s01%d" % (TAG.zfill(5), i),
            "apply_note": "v0.38.3 群邀请跨节点验收"})
        check("%s 在 n0 注册" % u, st in (200, 201), body)
        set_active(SSH0, u)
    ids = {u: account_id(SSH0, u) for u in (A, B, C, D)}
    check("四个账号 id 都拿到", all(v.strip() for v in ids.values()), ids)
    aid, bid, cid, did = (int(ids[u]) for u in (A, B, C, D))
    for u in (A, B, C, D):
        check("%s 家节点是 n0" % u, home_node(SSH0, u) == "0", home_node(SSH0, u))

    # 目录同步到 n1，否则「登录不上」会被误当成本次要验的故障。
    print("\n[2] 等目录同步到 n1")
    ok = False
    for _ in range(30):
        n = count_sql(SSH1, "SELECT count(*) FROM accounts WHERE username LIKE 'qa_r39_%' AND deleted_at IS NULL;")
        if n >= 4:
            ok = True
            break
        time.sleep(2)
    check("n1 上已能看到四个账号", ok, n)

    print("\n[2b] A 与 B/C/D 互为好友（邀请的前置判据）")
    for u, other in ((B, bid), (C, cid), (D, did)):
        make_friends(SSH0, aid, other)
    n = count_sql(SSH0, "SELECT count(*) FROM friendships WHERE owner_id=%s AND status='active';" % aid)
    check("A 有 3 条有效好友关系", n == 3, n)

    print("\n[3] A 在 n0 建群（群归属 n0）")
    st, tokA0, _ = wait_login(N0, A)
    check("A 在 n0 登录", st == 200 and bool(tokA0), st)
    st, room = api(N0, "POST", "/api/v1/rooms", {"name": ROOM_NAME}, token=tokA0)
    check("A 在 n0 建群 201", st == 201, room)
    room_id = room.get("id") if isinstance(room, dict) else None
    check("拿到群 id", bool(room_id), room)
    if not room_id:
        return
    # home_node 是字符串 "n0"（与清单、status 里节点号同一表示法），不是数字 0。
    # 这里写死字符串比较，是因为「0 与 "0" 都算对」的松判据曾经让一个字段类型
    # 不一致的 bug 蒙混过关。
    check("群的归属节点是 n0", str(room.get("home_node")) == "n0", room.get("home_node"))
    check("建群时 is_home=true", room.get("is_home") is True, room.get("is_home"))

    # n1 的成员表是 n0 的只读镜像。群刚建好时它还没到，此时在 n1 发起的邀请会被
    # **n1 自己的前置检查**挡掉（not_room_member）—— 那是本地判据、不是 S2S 拒绝，
    # 所以不先等它，「异地能不能邀请」这件事根本走不到要验的那一步。
    print("\n[3b] 等 n1 的成员镜像跟上")
    ok = False
    waited = 0.0
    for _ in range(60):
        n = count_sql(SSH1, "SELECT count(*) FROM room_members "
                            "WHERE room_id=%s AND account_id=%s AND left_at IS NULL;" % (room_id, aid))
        if n == 1:
            ok = True
            break
        time.sleep(1.5)
        waited += 1.5
    check("n1 上看到 A 是群成员", ok, n)
    if ok:
        print("      镜像跟上耗时：%.1fs" % waited)

    print("\n[4] 关键判据 ①：A 家节点 n0、却登录在 n1，此时邀请 B")
    st, tokA1, body = wait_login(N1, A)
    check("A 在 n1 登录（异地）", st == 200 and bool(tokA1), body)
    st, inv = api(N1, "POST", "/api/v1/rooms/%s/invitations" % room_id,
                  {"invitee_ids": [bid]}, token=tokA1)
    check("异地邀请返回 200/201（旧版在这里 502）", st in (200, 201), inv)
    created = inv.get("created") if isinstance(inv, dict) else None
    check("回执里 created=1", created == 1, inv)
    n = count_sql(SSH0, "SELECT count(*) FROM room_invitations "
                        "WHERE room_id=%s AND invitee_id=%s AND status='pending';" % (room_id, bid))
    check("邀请真的落到了 n0 的库里（pending）", n == 1, n)

    print("\n[5] 关键判据 ②：B 家节点 n0、登录在 n1，此时接受邀请")
    st, tokB1, body = wait_login(N1, B)
    check("B 在 n1 登录（异地）", st == 200 and bool(tokB1), body)
    st, lst = api(N1, "GET", "/api/v1/room-invitations", token=tokB1)
    check("B 在 n1 能读到自己的邀请", st == 200 and isinstance(lst, dict), lst)
    items = (lst.get("invitations") or []) if isinstance(lst, dict) else []
    target = [x for x in items if str((x.get("room") or {}).get("id")) == str(room_id)]
    check("邀请列表里有这个群", len(target) == 1, items)
    inv_id = target[0].get("id") if target else None
    check("拿到邀请 id", bool(inv_id), inv_id)
    if inv_id:
        st, acc = api(N1, "POST", "/api/v1/room-invitations/%s/accept" % inv_id, {}, token=tokB1)
        # 旧版在这里 502：n1 转发给 n0，n0 以 inviteeHome(n0) != peer(n1) 拒收。
        check("异地接受返回 200（旧版在这里 502）", st == 200, acc)
        n = count_sql(SSH0, "SELECT count(*) FROM room_members "
                            "WHERE room_id=%s AND account_id=%s AND left_at IS NULL;" % (room_id, bid))
        check("B 已进 n0 的成员表", n == 1, n)
        st, mem = api(N1, "GET", "/api/v1/rooms/%s/members" % room_id, token=tokA1)
        check("n1 镜像能看到成员列表", st == 200 and isinstance(mem, dict), mem)

    print("\n[6] 关键判据 ③：C 家节点 n0、登录在 n1，此时拒绝邀请")
    st, inv2 = api(N1, "POST", "/api/v1/rooms/%s/invitations" % room_id,
                   {"invitee_ids": [cid]}, token=tokA1)
    check("A 再邀请 C", st in (200, 201), inv2)
    st, tokC1, body = wait_login(N1, C)
    check("C 在 n1 登录（异地）", st == 200 and bool(tokC1), body)
    st, lst = api(N1, "GET", "/api/v1/room-invitations", token=tokC1)
    items = (lst.get("invitations") or []) if isinstance(lst, dict) else []
    target = [x for x in items if str((x.get("room") or {}).get("id")) == str(room_id)]
    check("C 能读到自己的邀请", len(target) == 1, items)
    cid_inv = target[0].get("id") if target else None
    if cid_inv:
        st, rej = api(N1, "POST", "/api/v1/room-invitations/%s/reject" % cid_inv, {}, token=tokC1)
        check("异地拒绝返回 200（旧版在这里 502）", st == 200, rej)
        n = count_sql(SSH0, "SELECT count(*) FROM room_invitations "
                            "WHERE room_id=%s AND invitee_id=%s AND status='rejected';" % (room_id, cid))
        check("n0 库里这条邀请变成 rejected", n == 1, n)
        n = count_sql(SSH0, "SELECT count(*) FROM room_members "
                            "WHERE room_id=%s AND account_id=%s AND left_at IS NULL;" % (room_id, cid))
        check("C 没有被拉进群", n == 0, n)

    print("\n[7] 关键判据 ④：被邀请人登录在 n1，邀请通知要真的点亮他的连接")
    st, tokD1, body = wait_login(N1, D)
    check("D 在 n1 登录（异地）", st == 200 and bool(tokD1), body)
    ws = None
    if tokD1:
        try:
            ws = open_ws(N1, H1, tokD1, "qa39d-" + TAG)
        except Exception as e:
            check("D 的 WS 连上 n1", False, str(e)[:200])
    if ws:
        check("D 的 WS 连上 n1", True)
        st, inv3 = api(N1, "POST", "/api/v1/rooms/%s/invitations" % room_id,
                       {"invitee_ids": [did]}, token=tokA1)
        check("A 邀请 D", st in (200, 201), inv3)
        t0 = time.time()
        # 旧版：n0 只按「家节点」投递，而 D 家节点是 n0、连接却在 n1 → 一个帧都不发。
        data = ws.read_until("notice", 12)
        dt = int((time.time() - t0) * 1000)
        ok_notice = bool(data) and str(data.get("event", "")).find("room_invite") >= 0
        check("12 秒内收到 room_invite 通知（旧版永远收不到）", ok_notice, data)
        if ok_notice:
            check("通知里带着群 id", str(data.get("payload", {}).get("room_id")) == str(room_id), data)
            print("      通知到达：%dms" % dt)
        ws.close()

    print("\n[8] 两台最终一致")
    m0 = count_sql(SSH0, "SELECT count(*) FROM room_members WHERE room_id=%s AND left_at IS NULL;" % room_id)
    check("n0 成员数 = 2（A 与 B）", m0 == 2, m0)
    n = count_sql(SSH0, "SELECT count(*) FROM room_invitations WHERE room_id=%s AND status='pending';" % room_id)
    check("n0 上还剩 1 条 pending（给 D 的）", n == 1, n)


if __name__ == "__main__":
    try:
        main()
    finally:
        total = len(results)
        bad = [r for r in results if not r[1]]
        print("\n═══ 结果：%d/%d 通过 ═══" % (total - len(bad), total))
        if bad:
            print("失败项：")
            for name, _, detail in bad:
                print("  ✗ %s  %r" % (name, detail))
        if "--keep" not in sys.argv:
            try:
                purge()
            except Exception as e:
                print("清理失败（不影响结论）：%s" % e)
        sys.exit(0 if not bad else 1)
