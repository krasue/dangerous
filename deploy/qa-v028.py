#!/usr/bin/env python3
"""跨节点群目录（v0.28.0 / P4-2 第三段）—— 双节点真跑。

为什么必须双节点：v0.28.0 复制的是「房间 + 成员」这张目录，所有有意思的事
都发生在「这台机器上没有这个群」的时候 ——
  · 对面建了群，这台机器上有没有这一行（没有就渲染不出会话、算不出未读）
  · home_node 是 0 还是 1（写成 1 就等于「n1 也能改这个群」）
  · 成员表有没有跟着来（只有房间没有人 = 群里没人收得到消息）
  · 踢人之后 left_at 有没有同步（不同步 = 被踢的人还在收消息）
  · 源节点把群**物理删掉**之后，这边是软删还是凭空消失（后者会连历史消息一起炸）
  · 声明端点是不是真的需要签名（匿名可读 = 全网可读「谁和谁在同一个群」）

拓扑：同一台 Pi 上两个节点
  n0 = 生产那个（127.0.0.1:8081，库 dangerous）
  n1 = 测试用（127.0.0.1:8082，库 dangerous_n1，端口 5433 的独立 PG 集群）

前置（任缺其一脚本会在第 0 项就红）：
  1. 5433 集群在跑、库 dangerous_n1 在
  2. n1 用 v0.28.0 的二进制启动（ExecStart 指 current，切软链即可）
  3. 两边的 DANGEROUS_MESSAGE_KEK **必须不同**

⚠️ 本版**没有**做「群邀请跨节点」：n0 上发出的入群邀请只落在 n0 的库里，
n1 上的被邀请人看不到。所以脚本用 SQL 直接造成员变更（模拟归属节点的
合法写入），验的是**复制**，不是邀请流程。

跑法：python3 deploy/qa-v028.py
收尾：脚本会自己把 n1 从 n0 的生产清单里摘掉（KEEP_NODE=1 可保留）并清账号/群。
"""
import hashlib
import json
import os
import struct
import subprocess
import sys
import time
import urllib.error
import urllib.request
import zlib

N0 = os.environ.get("N0", "http://127.0.0.1:8081")
N1 = os.environ.get("N1", "http://127.0.0.1:8082")
ENV0 = os.environ.get("ENV0", os.path.expanduser("~/.config/dangerous/server.env"))
ENV1 = os.environ.get("ENV1", os.path.expanduser("~/fed-test/n1/server.env"))
KEEP_NODE = os.environ.get("KEEP_NODE") == "1"

PW = "QaFed!Pass2026"
ADM0 = "qa28_adm0"
ADM1 = "qa28_adm1"
ALICE = "qa28_alice"   # 家节点 = n0
BOB = "qa28_bob"       # 家节点 = n1
CAROL = "qa28_carol"   # 家节点 = n0，用来验「无关的人取不到图」
PHONE = {ADM0: "13900000064", ADM1: "13900000065",
         ALICE: "13900000061", BOB: "13900000062", CAROL: "13900000063"}

results = []
TOK0 = None          # 收尾摘节点要用，main 里赋值
NODE0 = NODE1 = "?"


def check(name, ok, detail=""):
    results.append((name, bool(ok), detail))
    print(("PASS " if ok else "FAIL ") + name
          + (("  → " + str(detail)) if detail and not ok else ""))


def skip(name, why):
    results.append((name, None, why))
    print("SKIP " + name + "  → " + why)


def env_of(path, key):
    try:
        for line in open(path, encoding="utf-8"):
            if line.startswith(key + "="):
                return line.split("=", 1)[1].strip()
    except OSError:
        return ""
    return ""


def dsn_of(path):
    v = env_of(path, "DANGEROUS_DB_DSN")
    if not v:
        raise RuntimeError("找不到 DSN：" + path)
    return v


DSN0 = dsn_of(ENV0)
DSN1 = dsn_of(ENV1)
OBJ0 = env_of(ENV0, "DANGEROUS_OBJECT_DIR")
OBJ1 = env_of(ENV1, "DANGEROUS_OBJECT_DIR")


def sql(dsn, q):
    r = subprocess.run(["psql", dsn, "-tAqc", q], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(r.stderr.strip() + "\nSQL: " + q)
    return r.stdout.strip()


def rows(dsn, q):
    return [ln for ln in sql(dsn, q).splitlines() if ln.strip()]


def one(dsn, q, default=""):
    v = rows(dsn, q)
    return v[0] if v else default


def api(base, method, path, body=None, token=None, timeout=40):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(base + "/api/v1" + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read()
            return resp.status, (json.loads(raw) if raw else {})
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}")
        except Exception:  # noqa: BLE001
            return e.code, {"raw": raw.decode("utf-8", "ignore")}
    except Exception as e:  # noqa: BLE001
        return 0, {"error": {"code": "network", "message": str(e)}}


def raw_get(base, path, headers=None, timeout=40):
    """不带 JSON 解析的 GET：图片下发口返回的是二进制，签名探测要看原始状态码。"""
    url = base + path if path.startswith("/api/") else base + "/api/v1" + path
    req = urllib.request.Request(url, method="GET")
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, dict(resp.headers), resp.read()
    except urllib.error.HTTPError as e:
        return e.code, dict(e.headers), e.read()
    except Exception as e:  # noqa: BLE001
        return 0, {}, str(e).encode()


def code_of(d):
    err = d.get("error") if isinstance(d, dict) else None
    return err.get("code") if isinstance(err, dict) else err


def msg_of(d):
    err = d.get("error") if isinstance(d, dict) else None
    return (err.get("message") if isinstance(err, dict) else "") or ""


def healthz(base):
    try:
        with urllib.request.urlopen(base + "/healthz", timeout=10) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except Exception:  # noqa: BLE001
        return 0, {}


def wait_for(fn, timeout=45, every=1.5):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        ok, last = fn()
        if ok:
            return True, last
        time.sleep(every)
    return False, last


def multipart_body(fields, data, filename):
    boundary = "----qa28" + os.urandom(8).hex()
    parts = []
    for k, v in (fields or {}).items():
        parts.append(("--%s\r\nContent-Disposition: form-data; name=\"%s\"\r\n\r\n%s\r\n"
                      % (boundary, k, v)).encode())
    parts.append(("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n"
                  "Content-Type: application/octet-stream\r\n\r\n" % (boundary, filename)).encode())
    parts.append(data)
    parts.append(("\r\n--%s--\r\n" % boundary).encode())
    return b"".join(parts), "multipart/form-data; boundary=" + boundary


def upload(base, path, data, fields, token, filename="qa28.png"):
    body, ctype = multipart_body(fields, data, filename)
    req = urllib.request.Request(base + "/api/v1" + path, data=body, method="POST")
    req.add_header("Content-Type", ctype)
    req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=180) as resp:
            raw = resp.read()
            return resp.status, (json.loads(raw) if raw else {})
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}")
        except Exception:  # noqa: BLE001
            return e.code, {"raw": raw[:200].decode("utf-8", "ignore")}
    except Exception as e:  # noqa: BLE001
        return 0, {"error": {"code": "network", "message": str(e)}}


def png_bytes(w, h, rgba):
    """纯 Python 造合法 PNG（RGBA）。PNG 在服务端是**透传**的，
    所以「下载回来的字节」与「上传上去的字节」应当逐字节相同 ——
    这正是回源有没有二次编码的判据。"""
    raw = (b"\x00" + bytes(rgba) * w) * h

    def chunk(tag, payload):
        return (struct.pack(">I", len(payload)) + tag + payload
                + struct.pack(">I", zlib.crc32(tag + payload) & 0xFFFFFFFF))

    ihdr = struct.pack(">IIBBBBB", w, h, 8, 6, 0, 0, 0)
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr)
            + chunk(b"IDAT", zlib.compress(raw, 9)) + chunk(b"IEND", b""))


def mint_admin(base, dsn, username):
    api(base, "POST", "/register", {"username": username, "password": PW,
                                   "phone": PHONE.get(username, "")})
    aid = one(dsn, "SELECT id FROM accounts WHERE username = '%s' LIMIT 1" % username)
    if not aid:
        return None, None
    sql(dsn, """UPDATE accounts SET account_status='active', role='admin', is_admin=true,
                       approved_at=now(), must_change_password=false WHERE id=%s""" % aid)
    st, body = api(base, "POST", "/login", {"username": username, "password": PW})
    return aid, (body.get("token") if st == 200 else None)


def make_user(base, dsn, tok_admin, username):
    st, body = api(base, "POST", "/register",
                   {"username": username, "password": PW, "phone": PHONE.get(username, "")})
    if st not in (200, 201, 409):
        return None, None, ["register", st, code_of(body)]
    st, body = api(base, "POST", "/admin/review",
                   {"username": username, "action": "approve"}, token=tok_admin)
    if st != 200:
        return None, None, ["approve", st, code_of(body), msg_of(body)]
    aid = one(dsn, "SELECT id FROM accounts WHERE username='%s' LIMIT 1" % username)
    st, body = api(base, "POST", "/login", {"username": username, "password": PW})
    return aid, (body.get("token") if st == 200 else None), st


def self_id(base):
    st, body = api(base, "GET", "/federation/status")
    return body.get("node_id", "?") if st == 200 else "?"


def manifest(base):
    st, body = api(base, "GET", "/federation/manifest")
    return body if st == 200 else {}


def obj_sha(objdir, storage_path):
    """读盘上那份**密文**的摘要（不是明文）。两台机器 KEK 不同，摘要必须不同。"""
    if not objdir or not storage_path:
        return ""
    p = os.path.join(objdir, storage_path)
    try:
        with open(p, "rb") as fh:
            return hashlib.sha256(fh.read()).hexdigest()
    except OSError:
        return ""


def blob_row(dsn, blob_id):
    """(storage_path, origin_node 文本, 是否有 fetched_at)。NULL 用字面量 'NULL' 标出，
    因为「没有源节点」和「源节点是 n0」是两件事，psql 的空串分不开。"""
    v = one(dsn, """SELECT storage_path, COALESCE(origin_node::text,'NULL'),
                           (fetched_at IS NOT NULL)::text
                      FROM image_blobs WHERE blob_id='%s'""" % blob_id)
    return v.split("|") if v else ["", "", ""]


def purge(dsn, usernames):
    for u in usernames:
        for aid in rows(dsn, "SELECT id FROM accounts WHERE username='%s'" % u):
            for q in (
                "DELETE FROM federation_outbox WHERE message_id IN "
                "(SELECT message_id FROM messages WHERE sender_id=%s OR peer_id=%s)" % (aid, aid),
                "DELETE FROM messages WHERE sender_id=%s OR peer_id=%s" % (aid, aid),
                "DELETE FROM friendships WHERE owner_id=%s OR friend_id=%s" % (aid, aid),
                "DELETE FROM friend_requests WHERE from_id=%s OR to_id=%s" % (aid, aid),
                "DELETE FROM sessions WHERE account_id=%s" % aid,
                "DELETE FROM admin_audit WHERE admin_id=%s" % aid,
                "UPDATE admin_audit SET target_id = NULL WHERE target_id=%s" % aid,
                "DELETE FROM accounts WHERE id=%s" % aid,
            ):
                try:
                    sql(dsn, q)
                except Exception as e:  # noqa: BLE001
                    print("（清理 %s/%s：%s）" % (u, aid, str(e).splitlines()[0]))


def cleanup():
    allu = (ADM0, ADM1, ALICE, BOB, CAROL)
    purge(DSN0, allu)
    purge(DSN1, allu)


def restore_manifest():
    """把 n1 从 n0 的生产清单里摘掉。

    清单是**公开**的（登录页选点要读它），127.0.0.1:8082 对任何客户端都不可达，
    留着就是给每个用户的花名册里塞一条永远连不上的节点。
    顺带清掉 n0 上指向 n1 的同步进度行：不清的话下次加回来时游标停在旧位置，
    新账号不再拉取（2026-11-10 踩过）。
    """
    if KEEP_NODE:
        print("\n(KEEP_NODE=1：保留 n1 在清单里)")
        return
    if not TOK0 or NODE1 == "?":
        return
    st, body = api(N0, "DELETE", "/admin/federation/nodes/%s" % NODE1, {}, token=TOK0)
    print("\n收尾：从 n0 清单摘掉 %s → %s %s" % (NODE1, st, code_of(body) or ""))
    try:
        sql(DSN0, "DELETE FROM federation_peers WHERE node_id = %s" % NODE1[1:])
    except Exception as e:  # noqa: BLE001
        print("（清 n0 的同步进度行失败：%s）" % str(e).splitlines()[0])
    m = manifest(N0)
    print("收尾：n0 清单当前 rev=%s nodes=%s revoked=%s"
          % (m.get("rev"), [n["id"] for n in (m.get("nodes") or [])], m.get("revoked")))


def sync_round(base, token, timeout=150):
    """强制同步一轮并等它真的结束。

    只看 202 是不够的：那是「已排队」。上一版就踩过 —— 请求返回 202，
    数据还没到，脚本立刻断言就红，红得莫名其妙。
    """
    st, body = api(base, "POST", "/admin/federation/sync", {}, token=token)
    if st not in (200, 202):
        return False, {"error": "force-sync %s %s" % (st, code_of(body))}
    gen = (body.get("status") or {}).get("generation")

    def settled():
        st2, b2 = api(base, "GET", "/admin/federation/sync/status", token=token)
        if st2 != 200:
            return False, {"error": "status %s" % st2, "body": b2}
        if (b2.get("current") or {}).get("running"):
            return False, b2
        if gen is not None and (b2.get("last") or {}).get("generation") != gen:
            return False, b2   # 上一轮的 last 还没被这一轮盖掉
        return True, b2

    return wait_for(settled, timeout=timeout, every=2)


def room_row(dsn, rid):
    """(status, home_node, name, announcement, fed_seq)；不存在返回 None。"""
    v = one(dsn, """SELECT status||'|'||home_node||'|'||name||'|'
                          ||COALESCE(announcement,'')||'|'||fed_seq
                     FROM rooms WHERE id=%s""" % rid)
    return v.split("|") if v else None


def room_members(dsn, rid):
    """['<account_id>:<role>:in|out', ...]，按 account_id 排序。"""
    return rows(dsn, """SELECT account_id||':'||role||':'||
                               CASE WHEN left_at IS NULL THEN 'in' ELSE 'out' END
                          FROM room_members WHERE room_id=%s ORDER BY account_id""" % rid)


def wait_room(dsn, rid, pred, timeout=120):
    """反复强制同步直到 pred(room_row, members) 为真。

    dsn/base/token 由闭包外的变量决定 —— 这里只负责「等到」，
    至于等的是哪一台，交给调用方，免得写成两个几乎一样的函数。
    """
    last = None
    deadline = time.time() + timeout
    while time.time() < deadline:
        row = room_row(dsn, rid)
        mem = room_members(dsn, rid) if row else []
        last = {"row": row, "members": mem}
        if row and pred(row, mem):
            return True, last
        ok, _ = sync_round(ROOM_SYNC_BASE, ROOM_SYNC_TOK, timeout=90)
        if not ok:
            time.sleep(2)
    return False, last


ROOM_SYNC_BASE = None
ROOM_SYNC_TOK = None


def main():
    global TOK0, NODE0, NODE1, ROOM_SYNC_BASE, ROOM_SYNC_TOK
    print("=== 跨节点群目录（%s ↔ %s）===" % (N0, N1))

    st0, h0 = healthz(N0)
    st1, h1 = healthz(N1)
    if st0 != 200 or st1 != 200:
        check("0. 两个节点都在线", False, {"n0": [st0, h0], "n1": [st1, h1]})
        return
    check("0. 两个节点都在线（%s / %s）" % (h0.get("version"), h1.get("version")), True)
    check("0a. 🔴 两节点同版本（半新半旧比全旧还难查）",
          bool(h1.get("version")) and h1.get("version") == h0.get("version"),
          {"n0": h0.get("version"), "n1": h1.get("version")})

    NODE0, NODE1 = self_id(N0), self_id(N1)
    check("0b. 节点号不同（%s / %s）" % (NODE0, NODE1),
          NODE0 != "?" and NODE1 != "?" and NODE0 != NODE1)

    kek0 = env_of(ENV0, "DANGEROUS_MESSAGE_KEK")
    kek1 = env_of(ENV1, "DANGEROUS_MESSAGE_KEK")
    check("0c. 🔴 两节点的 MESSAGE_KEK 不同",
          bool(kek0) and bool(kek1) and kek0 != kek1,
          {"n0 有": bool(kek0), "n1 有": bool(kek1), "相同": kek0 == kek1})

    cleanup()

    _, TOK0 = mint_admin(N0, DSN0, ADM0)
    _, tok1 = mint_admin(N1, DSN1, ADM1)
    if not TOK0 or not tok1:
        check("1. 两边都拿到管理员 token", False, {"n0": bool(TOK0), "n1": bool(tok1)})
        return
    check("1. 两边都拿到管理员 token", True)

    # 群目录由**接收方**拉，所以「等到」发生在 n1 上。
    ROOM_SYNC_BASE, ROOM_SYNC_TOK = N1, tok1

    # ── 配对 ──────────────────────────────────────────────
    m0 = manifest(N0)
    if not any(n["id"] == NODE1 for n in (m0.get("nodes") or [])):
        st, pr = api(N0, "POST", "/admin/federation/probe", {"url": N1}, token=TOK0)
        if st != 200:
            check("1b. n0 能 probe 到 n1", False, {"status": st, "body": pr})
            return
        st, add = api(N0, "POST", "/admin/federation/nodes",
                      {"url": N1, "expected_pubkey": pr.get("pubkey", ""), "accept": True},
                      token=TOK0)
        check("1b. n0 把 n1 加进清单（rev=%s）" % add.get("rev"), st == 200,
              {"status": st, "body": add})
    else:
        check("1b. n1 已在 n0 清单里（上一轮没摘干净）", True)

    m1 = manifest(N1)
    if not any(n["id"] == NODE0 for n in (m1.get("nodes") or [])):
        st, pr0 = api(N1, "POST", "/admin/federation/probe", {"url": N0}, token=tok1)
        if st == 200:
            st, add = api(N1, "POST", "/admin/federation/nodes",
                          {"url": N0, "expected_pubkey": pr0.get("pubkey", ""), "accept": True},
                          token=tok1)
            check("1c. n1 把 n0 加进清单（rev=%s）" % add.get("rev"), st == 200,
                  {"status": st, "body": add})
        else:
            check("1c. n1 能 probe 到 n0", False, {"status": st, "body": pr0})
    else:
        check("1c. n0 已在 n1 清单里", True)

    def manifest_converged():
        a, b = manifest(N0), manifest(N1)
        ok_a = (any(n["id"] == NODE1 for n in (a.get("nodes") or []))
                and NODE1 not in (a.get("revoked") or []))
        ok_b = (any(n["id"] == NODE0 for n in (b.get("nodes") or []))
                and NODE1 not in (b.get("revoked") or []))
        return ok_a and ok_b, {"n0": [a.get("rev"), a.get("revoked")],
                               "n1": [b.get("rev"), b.get("revoked")]}

    sync_round(N0, TOK0)
    sync_round(N1, tok1)
    ok, last = wait_for(manifest_converged, timeout=60)
    check("1d. 两份清单收敛，n1 不在自己的吊销名单里", ok, last)

    # ── 账号 ──────────────────────────────────────────────
    alice_id, alice_tok, s_a = make_user(N0, DSN0, TOK0, ALICE)
    carol_id, carol_tok, s_c = make_user(N0, DSN0, TOK0, CAROL)
    bob_id, bob_tok, s_b = make_user(N1, DSN1, tok1, BOB)
    if not (alice_id and carol_id and bob_id and alice_tok):
        check("2. 三个账号就绪", False, {"alice": s_a, "bob": s_b, "carol": s_c})
        return
    check("2. 三个账号就绪（alice/carol@%s，bob@%s）" % (NODE0, NODE1), True)

    def bob_local():
        # 按 id 判，不按用户名判：墓碑与副本会同名并存，按名字数会假通过。
        return bool(one(DSN0, "SELECT 1 FROM accounts WHERE id=%s AND account_status='active'"
                        % bob_id))

    sync_round(N0, TOK0)
    ok, _ = wait_for(lambda: (bob_local(), None), timeout=120)
    check("2a. bob 的账号已同步到 n0（否则群成员表写不进去）", ok)

    # ── 建群 ──────────────────────────────────────────────
    st, ra = api(N0, "POST", "/rooms", {"name": "qa28_主群"}, token=alice_tok)
    if st != 201:
        check("3. alice 在 n0 建群", False, {"status": st, "body": ra})
        return
    ra_id = ra.get("id")
    check("3. alice 在 n0 建群（id=%s）" % ra_id, bool(ra_id))

    row0 = room_row(DSN0, ra_id)
    check("3a. 🔴 群号落在 n0 号段（n0 节点号是 0，所以 id < 2^43）",
          bool(row0) and ra_id < (1 << 43), {"id": ra_id, "row": row0})
    check("3b. 群归属 = 0、fed_seq > 0",
          bool(row0) and row0[1] == "0" and int(row0[4]) > 0, row0)
    check("3c. 建房返回体带 home_node（前端靠它决定只读态）",
          "home_node" in json.dumps(ra), ra)

    # ── 复制到 n1 ─────────────────────────────────────────
    ok, last = wait_room(DSN1, ra_id, lambda r, m: True, timeout=180)
    check("4. 🔴 群已复制到 n1（没有这一行就渲染不出会话）", ok, last)
    row1 = room_row(DSN1, ra_id)
    check("5. 🔴 n1 上该群 home_node 仍是 0（写成 1 就等于 n1 也能改）",
          bool(row1) and row1[1] == "0", row1)
    check("6. 群名一致", bool(row1) and row1[2] == "qa28_主群", row1)
    mem1 = room_members(DSN1, ra_id)
    check("7. 成员表跟着来了（alice:owner:in）",
          mem1 == ["%s:owner:in" % alice_id], mem1)

    # ── 成员变更要能同步出去 ──────────────────────────────
    fed_before = int((room_row(DSN0, ra_id) or ["", "", "", "", "0"])[4])
    sql(DSN0, """INSERT INTO room_members (room_id, account_id, role)
                 VALUES (%s, %s, 'member')
                 ON CONFLICT (room_id, account_id) DO UPDATE SET left_at=NULL""" % (ra_id, bob_id))
    fed_after = int((room_row(DSN0, ra_id) or ["", "", "", "", "0"])[4])
    check("8. 🔴 加人顶起了父房间的 fed_seq（少了这段，踢人永远同步不出去）",
          fed_after > fed_before, {"before": fed_before, "after": fed_after})

    ok, last = wait_room(DSN1, ra_id, lambda r, m: "%s:member:in" % bob_id in m, timeout=180)
    check("9. 🔴 n1 上出现 bob（role=member）", ok, last)

    # ── 群资料改动 ────────────────────────────────────────
    st, _ = api(N0, "PATCH", "/rooms/%s" % ra_id, {"name": "qa28_主群改名"}, token=alice_tok)
    ok, last = wait_room(DSN1, ra_id, lambda r, m: r[2] == "qa28_主群改名", timeout=180)
    check("10. 改群名传播到 n1（PATCH=%s）" % st, ok, last)

    st, _ = api(N0, "PATCH", "/rooms/%s" % ra_id, {"announcement": "qa28公告"}, token=alice_tok)
    ok, last = wait_room(DSN1, ra_id, lambda r, m: r[3] == "qa28公告", timeout=180)
    check("11. 群公告传播到 n1（PATCH=%s）" % st, ok, last)

    # ── 踢人 ──────────────────────────────────────────────
    sql(DSN0, "UPDATE room_members SET left_at=now() WHERE room_id=%s AND account_id=%s"
        % (ra_id, bob_id))
    ok, last = wait_room(DSN1, ra_id, lambda r, m: "%s:member:out" % bob_id in m, timeout=180)
    check("12. 🔴 踢人传播到 n1（left_at 非空 = 不再收消息）", ok, last)

    # ── 声明端点 ──────────────────────────────────────────
    st, _, _ = raw_get(N1, "/federation/rooms")
    check("13. 🔴 匿名调声明端点被拒（匿名可读 = 全网可读群关系图）",
          st == 401, {"status": st})
    st, _, body = raw_get(N1, "/federation/rooms", {
        "X-Fed-Node": NODE1, "X-Fed-Ts": str(int(time.time())),
        "X-Fed-Nonce": os.urandom(16).hex(), "X-Fed-Sig": "AAAA"})
    check("14. 伪造签名被拒（401）", st == 401, {"status": st, "body": body[:120]})

    # ── 对账：物理删除 → 软删 ─────────────────────────────
    st, rb = api(N0, "POST", "/rooms", {"name": "qa28_待删群"}, token=alice_tok)
    st, rc = api(N0, "POST", "/rooms", {"name": "qa28_对照群"}, token=alice_tok)
    if st != 201 or not rb.get("id") or not rc.get("id"):
        check("15. 准备两个群（待删 / 对照）", False, {"rb": rb, "rc": rc})
        return
    rb_id, rc_id = rb["id"], rc["id"]
    ok1, _ = wait_room(DSN1, rb_id, lambda r, m: True, timeout=180)
    ok2, _ = wait_room(DSN1, rc_id, lambda r, m: True, timeout=180)
    check("15. 两个群都复制到了 n1", ok1 and ok2, {"rb": ok1, "rc": ok2})

    sql(DSN0, "DELETE FROM rooms WHERE id=%s" % rb_id)
    ok, last = wait_room(DSN1, rb_id, lambda r, m: r[0] == "dissolved", timeout=240)
    check("16. 🔴 源节点物理删群 → n1 副本软删（不是凭空消失，历史消息还挂着）",
          ok, last)
    rowc = room_row(DSN1, rc_id)
    check("17. 🔴 对账没误杀对照群（半份集合对账 = 全站群一起解散）",
          bool(rowc) and rowc[0] == "active", rowc)

    st, _ = api(N0, "POST", "/rooms/%s/dissolve" % rc_id, {}, token=alice_tok)
    ok, last = wait_room(DSN1, rc_id, lambda r, m: r[0] == "dissolved", timeout=180)
    check("18. 正常解散也传播（dissolve=%s）" % st, ok, last)

    # ── 已知缺口，明写出来而不是假装没有 ──────────────────
    skip("19. 非归属节点的群操作拦截",
         "v0.28.0 只在 store 层拦『对端改写别人的群』；本节点用户改远端群仍会成功，"
         "下一轮同步被覆盖回来（下一小节 UI 只读 + 服务端拒绝）")
    skip("20. 群邀请跨节点",
         "room_invitations 仍是本节点私有：n0 发出的邀请 n1 上的被邀请人看不到")

    # ── 汇总 ──────────────────────────────────────────────
    purge_rooms()
    restore_manifest()
    cleanup()

    passed = sum(1 for _, ok, _ in results if ok is True)
    failed = sum(1 for _, ok, _ in results if ok is False)
    skipped = sum(1 for _, ok, _ in results if ok is None)
    print("\n=== 汇总：%d 项，通过 %d，跳过 %d，失败 %d ==="
          % (len(results), passed, skipped, failed))
    if failed:
        print("失败项：")
        for name, ok, detail in results:
            if ok is False:
                print("  - %s  %s" % (name, detail))
        sys.exit(1)
    print("全部通过。")


def purge_rooms():
    """清掉本轮建的群（两台机器都要清）。

    不清的话下一轮「qa28_主群」重名不冲突（群名不唯一），但残留的
    rooms 行会让 digest 与新建的行混在一起，排查时很难分清哪条是本次的。
    """
    for dsn in (DSN0, DSN1):
        for rid in rows(dsn, "SELECT id FROM rooms WHERE name LIKE 'qa28_%'"):
            for q in ("DELETE FROM room_members WHERE room_id=%s" % rid,
                      "DELETE FROM room_invitations WHERE room_id=%s" % rid,
                      "DELETE FROM messages WHERE room_id=%s" % rid,
                      "DELETE FROM rooms WHERE id=%s" % rid):
                try:
                    sql(dsn, q)
                except Exception as e:  # noqa: BLE001
                    print("（清群 %s：%s）" % (rid, str(e).splitlines()[0]))


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        print("\n已中断。收尾请手动跑：python3 -c 'import qa_v028'")
        sys.exit(130)
