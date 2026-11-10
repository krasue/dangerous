#!/usr/bin/env python3
"""跨节点图片（v0.27.0 / P4-2-2）—— 双节点真跑。

为什么必须双节点：v0.27.0 只同步**元数据**，字节留在源节点。所有有趣的事
都发生在「这台机器上没有那张图」的时候 ——
  · 接收端能不能真的把字节从源节点要回来（懒回源）
  · 要回来的是明文、还是把源端的密文原样搬过来（后者必然显示「图片损坏」）
  · 拉回来之后有没有落盘、有没有把 origin_node 清掉（否则每次看都再拉一遍）
  · 源节点已经没有那张图时，接收端是 410 还是 502（前者不重试，后者会）
  · 未参与会话的人能不能借本节点的手去要图（顺序：先鉴权再回源）

拓扑：同一台 Pi 上两个节点
  n0 = 生产那个（127.0.0.1:8081，库 dangerous）
  n1 = 测试用（127.0.0.1:8082，库 dangerous_n1，端口 5433 的独立 PG 集群）

前置（任缺其一脚本会在第 0 项就红）：
  1. 5433 集群在跑、库 dangerous_n1 在
  2. n1 用 v0.27.0 的二进制启动（ExecStart 指 current，切软链即可）
  3. 两边的 DANGEROUS_MESSAGE_KEK **必须不同**（第 0c 项就是在钉这件事）

跑法：python3 deploy/qa-v027.py
收尾：脚本会自己把 n1 从 n0 的生产清单里摘掉（KEEP_NODE=1 可保留）并清账号。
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
ADM0 = "qa27_adm0"
ADM1 = "qa27_adm1"
ALICE = "qa27_alice"   # 家节点 = n0
BOB = "qa27_bob"       # 家节点 = n1
CAROL = "qa27_carol"   # 家节点 = n0，用来验「无关的人取不到图」
PHONE = {ADM0: "13900000054", ADM1: "13900000055",
         ALICE: "13900000051", BOB: "13900000052", CAROL: "13900000053"}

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
    boundary = "----qa27" + os.urandom(8).hex()
    parts = []
    for k, v in (fields or {}).items():
        parts.append(("--%s\r\nContent-Disposition: form-data; name=\"%s\"\r\n\r\n%s\r\n"
                      % (boundary, k, v)).encode())
    parts.append(("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n"
                  "Content-Type: application/octet-stream\r\n\r\n" % (boundary, filename)).encode())
    parts.append(data)
    parts.append(("\r\n--%s--\r\n" % boundary).encode())
    return b"".join(parts), "multipart/form-data; boundary=" + boundary


def upload(base, path, data, fields, token, filename="qa27.png"):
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


def main():
    global TOK0, NODE0, NODE1
    print("=== 跨节点图片（%s ↔ %s）===" % (N0, N1))

    st0, h0 = healthz(N0)
    st1, h1 = healthz(N1)
    if st0 != 200 or st1 != 200:
        check("0. 两个节点都在线", False, {"n0": [st0, h0], "n1": [st1, h1]})
        return
    check("0. 两个节点都在线（%s / %s）" % (h0.get("version"), h1.get("version")), True)
    # 标签里不写死版本号：写死的话每次升版都要改脚本，而「忘了改」的样子
    # 是「上一版也通过」—— 比红还糟。
    check("0a. 🔴 两节点同版本（半新半旧比全旧还难查）",
          bool(h1.get("version")) and h1.get("version") == h0.get("version"),
          {"n0": h0.get("version"), "n1": h1.get("version")})

    NODE0, NODE1 = self_id(N0), self_id(N1)
    check("0b. 节点号不同（%s / %s）" % (NODE0, NODE1),
          NODE0 != "?" and NODE1 != "?" and NODE0 != NODE1)

    # 🔴 这一项是整个 v0.27.0 的设计前提：两个节点的 KEK 不同，
    # 所以密文**不可能**跨节点搬运，必须由接收端用自己的 KEK 重新加密。
    # 两边 KEK 相同的话，下面「密文不同」那一项会变成假通过，
    # 而「搬密文」这条错路也永远不会在这套验收里暴露。
    kek0 = env_of(ENV0, "DANGEROUS_MESSAGE_KEK")
    kek1 = env_of(ENV1, "DANGEROUS_MESSAGE_KEK")
    check("0c. 🔴 两节点的 MESSAGE_KEK 不同（搬密文必然解不开）",
          bool(kek0) and bool(kek1) and kek0 != kek1,
          {"n0 有": bool(kek0), "n1 有": bool(kek1), "相同": kek0 == kek1})

    # 开跑前先清场：残留的好友关系会让「加好友」直接 already_friends，
    # 残留的远端账号副本会让下一步假通过（旧 id 与本次同步过来的新行并存）。
    cleanup()

    _, TOK0 = mint_admin(N0, DSN0, ADM0)
    _, tok1 = mint_admin(N1, DSN1, ADM1)
    if not TOK0 or not tok1:
        check("1. 两边都拿到管理员 token", False, {"n0": bool(TOK0), "n1": bool(tok1)})
        return
    check("1. 两边都拿到管理员 token", True)

    # ── 配对：probe 双向 + 加入清单 ─────────────────────────
    m0 = manifest(N0)
    if not any(n["id"] == NODE1 for n in (m0.get("nodes") or [])):
        st, pr = api(N0, "POST", "/admin/federation/probe",
                     {"url": N1}, token=TOK0)
        if st != 200:
            check("1b. n0 能 probe 到 n1", False, {"status": st, "body": pr})
            return
        st, add = api(N0, "POST", "/admin/federation/nodes",
                      {"url": N1, "expected_pubkey": pr.get("pubkey", ""), "accept": True},
                      token=TOK0)
        check("1b. n0 把 n1 加进清单（rev=%s）" % add.get("rev"),
              st == 200, {"status": st, "body": add})
    else:
        check("1b. n1 已在 n0 清单里（上一轮没摘干净）", True)

    m1 = manifest(N1)
    if not any(n["id"] == NODE0 for n in (m1.get("nodes") or [])):
        st, pr0 = api(N1, "POST", "/admin/federation/probe", {"url": N0}, token=tok1)
        if st == 200:
            st, add = api(N1, "POST", "/admin/federation/nodes",
                          {"url": N0, "expected_pubkey": pr0.get("pubkey", ""), "accept": True},
                          token=tok1)
            check("1c. n1 把 n0 加进清单（rev=%s）" % add.get("rev"),
                  st == 200, {"status": st, "body": add})
        else:
            check("1c. n1 能 probe 到 n0", False, {"status": st, "body": pr0})
    else:
        check("1c. n0 已在 n1 清单里", True)

    def manifest_converged():
        a = manifest(N0)
        b = manifest(N1)
        ok_a = (any(n["id"] == NODE1 for n in (a.get("nodes") or []))
                and NODE1 not in (a.get("revoked") or []))
        ok_b = (any(n["id"] == NODE0 for n in (b.get("nodes") or []))
                and NODE1 not in (b.get("revoked") or []))
        return ok_a and ok_b, {"n0": [a.get("rev"), a.get("revoked")],
                               "n1": [b.get("rev"), b.get("revoked")]}

    api(N0, "POST", "/admin/federation/sync", {}, token=TOK0)
    api(N1, "POST", "/admin/federation/sync", {}, token=tok1)
    ok, last = wait_for(manifest_converged, timeout=60)
    check("1d. 两份清单收敛，n1 不在自己的吊销名单里", ok, last)

    alice_id, alice_tok, s_a = make_user(N0, DSN0, TOK0, ALICE)
    carol_id, carol_tok, s_c = make_user(N0, DSN0, TOK0, CAROL)
    bob_id, bob_tok, s_b = make_user(N1, DSN1, tok1, BOB)
    if not (alice_id and carol_id and bob_id and alice_tok and bob_tok and carol_tok):
        check("2. 三个账号就绪", False, {"alice": s_a, "bob": s_b, "carol": s_c})
        return
    check("2. 三个账号就绪（alice/carol@%s，bob@%s）" % (NODE0, NODE1), True)

    def peer_visible():
        # 按 id 判，不按用户名判：墓碑与本次副本会同名并存，按名字数会假通过。
        a = one(DSN1, """SELECT count(*) FROM accounts
                          WHERE id=%s AND home_node=%s AND account_status='active'"""
                % (alice_id, NODE0[1:]))
        b = one(DSN0, """SELECT count(*) FROM accounts
                          WHERE id=%s AND home_node=%s AND account_status='active'"""
                % (bob_id, NODE1[1:]))
        return a == "1" and b == "1", {"n1 有 alice": a, "n0 有 bob": b}

    api(N0, "POST", "/admin/federation/sync", {}, token=TOK0)
    ok, last = wait_for(peer_visible, timeout=90)
    check("3. 目录同步：两边都能看到对方的账号", ok, last)
    if not ok:
        return

    st, body = api(N0, "POST", "/friend-requests",
                   {"to_account_id": int(bob_id), "note": "跨节点传图"}, token=alice_tok)
    check("3b. alice 向 bob 发出好友申请", st == 201,
          {"status": st, "code": code_of(body)})

    def bob_got():
        return one(DSN1, """SELECT count(*) FROM friend_requests
                             WHERE from_id=%s AND to_id=%s AND status='pending'"""
                   % (alice_id, bob_id)) == "1", None

    ok, _ = wait_for(bob_got, timeout=30)
    if not ok:
        check("3c. 申请到达 bob 的节点", False)
        return
    st, inbox = api(N1, "GET", "/friend-requests?box=inbox", token=bob_tok)
    mine = [x for x in ((inbox.get("requests") or []) if st == 200 else [])
            if (x.get("from_user") or {}).get("id") == int(alice_id)]
    if not mine:
        check("3c. bob 收件箱里有 alice 的申请", False, {"status": st})
        return
    st, _ = api(N1, "POST", "/friend-requests/%s/accept" % mine[0]["id"], {}, token=bob_tok)
    check("3c. bob 同意申请", st == 200, st)

    def friends_both():
        a = one(DSN1, """SELECT count(*) FROM friendships WHERE owner_id=%s AND friend_id=%s
                          AND status='active'""" % (bob_id, alice_id))
        b = one(DSN0, """SELECT count(*) FROM friendships WHERE owner_id=%s AND friend_id=%s
                          AND status='active'""" % (alice_id, bob_id))
        return a == "1" and b == "1", {"n1": a, "n0": b}

    api(N1, "POST", "/admin/federation/sync", {}, token=tok1)
    api(N0, "POST", "/admin/federation/sync", {}, token=TOK0)
    ok, last = wait_for(friends_both, timeout=60)
    check("3d. 好友关系两边都在（接收端 AreFriends 靠它放行）", ok, last)
    if not ok:
        return

    # ── 1. 第一张图：上传 → 发送 → 跨节点可见 ──────────────
    plain1 = png_bytes(24, 18, (30, 120, 200, 255))
    st, up = upload(N0, "/images", plain1,
                    {"conversation_type": "direct", "peer_id": str(bob_id)},
                    alice_tok, "qa27_one.png")
    blob1 = up.get("blob_id", "")
    check("4. alice 在 n0 上传图片", st == 201 and bool(blob1), {"status": st, "body": up})
    if not blob1:
        return

    st, sent = api(N0, "POST", "/messages", {
        "client_msg_id": "qa27_" + os.urandom(6).hex(),
        "conversation_type": "direct", "peer_id": int(bob_id),
        "kind": "image", "blob_id": blob1, "device_key": "qa27-device",
    }, token=alice_tok)
    mid = sent.get("message_id", "")
    check("5. alice 发出图片消息（跨节点不再被硬拒）",
          st in (200, 201) and sent.get("kind") == "image" and sent.get("blob_id") == blob1,
          {"status": st, "code": code_of(sent), "body": sent})

    def msg_on_n1():
        v = one(DSN1, "SELECT blob_id FROM messages WHERE message_id='%s'" % mid)
        return v == blob1, v

    ok, last = wait_for(msg_on_n1, timeout=40)
    check("6. 🔴 图片消息落到 n1（只带元数据过网）", ok, last)
    if not ok:
        return

    # 🔴 第 7 项是「懒回源」的核心：n1 上这一行必须**没有字节**。
    # 如果有 storage_path，说明有人把图直接推过来了 —— 那「懒」就不成立了，
    # 隧道带宽会被「发出去没人看」的图片吃光。
    sp, origin, fetched = blob_row(DSN1, blob1)
    check("7. 🔴 n1 只有元数据：storage_path 为空、origin_node 指向 n0",
          sp == "" and origin == NODE0[1:] and fetched == "false",
          {"storage_path": sp, "origin_node": origin, "fetched": fetched})

    src_sha = one(DSN0, "SELECT encode(sha256,'hex') FROM image_blobs WHERE blob_id='%s'" % blob1)
    st, hdrs, body = raw_get(N1, "/images/" + blob1, {"Authorization": "Bearer " + bob_tok})
    got_sha = hashlib.sha256(body).hexdigest() if st == 200 else ""
    check("8. 🔴 bob 在 n1 点开这张图 → 200", st == 200,
          {"status": st, "body": body[:200].decode("utf-8", "ignore")})
    check("9. 🔴 拿到的字节与源端明文逐字节一致（KEK 不同也能看）",
          bool(src_sha) and got_sha == src_sha, {"源": src_sha[:16], "取回": got_sha[:16]})
    check("9b. 下发的是原图字节，没有被二次编码（PNG 原样）",
          body == plain1, {"取回 %d 字节" % len(body): "上传 %d 字节" % len(plain1)})

    sp2, origin2, fetched2 = blob_row(DSN1, blob1)
    check("10. 拉回后落盘并清掉 origin_node（不清就会每次查看都回源）",
          sp2 != "" and origin2 == "NULL" and fetched2 == "true",
          {"storage_path": sp2, "origin_node": origin2, "fetched": fetched2})

    # 🔴 第 11 项是「传明文重新加密」的直接证据。
    # 同一个 blob_id、同一份明文，两台机器上落盘的密文必须**不同** ——
    # 相同就意味着某处把密文当字节搬了，而那在 KEK 不同时必然解不开。
    sp_on_n0 = one(DSN0, "SELECT storage_path FROM image_blobs WHERE blob_id='%s'" % blob1)
    c0 = obj_sha(OBJ0, sp_on_n0)
    c1 = obj_sha(OBJ1, sp2)
    check("11. 🔴 两台机器上的密文不同（证明是重新加密，不是搬密文）",
          bool(c0) and bool(c1) and c0 != c1, {"n0": c0[:16], "n1": c1[:16]})

    # ── 2. 缓存：源端把字节丢了，本机已有副本仍然能看 ──────
    sql(DSN0, "UPDATE image_blobs SET storage_path='' WHERE blob_id='%s'" % blob1)
    st, _, body2 = raw_get(N1, "/images/" + blob1, {"Authorization": "Bearer " + bob_tok})
    check("12. 源端字节没了，本机副本仍然可看（不再回源）",
          st == 200 and body2 == plain1, {"status": st, "len": len(body2)})
    sql(DSN0, "UPDATE image_blobs SET storage_path='%s' WHERE blob_id='%s'" % (sp_on_n0, blob1))

    # ── 3. 用户级鉴权：无关的人取不到 ──────────────────────
    st, _, _ = raw_get(N0, "/images/" + blob1, {"Authorization": "Bearer " + carol_tok})
    check("13. 无关的人（carol）取图 → 403（用户级鉴权在本地做）", st == 403, st)

    # ── 4. 源端 404 → 接收端 410，且不污染本地 ─────────────
    plain2 = png_bytes(20, 16, (200, 60, 60, 255))
    st, up2 = upload(N0, "/images", plain2,
                     {"conversation_type": "direct", "peer_id": str(bob_id)},
                     alice_tok, "qa27_two.png")
    blob2 = up2.get("blob_id", "")
    st, sent2 = api(N0, "POST", "/messages", {
        "client_msg_id": "qa27_" + os.urandom(6).hex(),
        "conversation_type": "direct", "peer_id": int(bob_id),
        "kind": "image", "blob_id": blob2, "device_key": "qa27-device",
    }, token=alice_tok)
    mid2 = sent2.get("message_id", "")

    def msg2_on_n1():
        return one(DSN1, "SELECT count(*) FROM image_blobs WHERE blob_id='%s'" % blob2) == "1", None

    ok, _ = wait_for(msg2_on_n1, timeout=40)
    if ok:
        # 模拟源端过期清理：只把 storage_path 抹掉，expires_at 仍在未来，
        # 这样 n1 不会先在本地判过期，而是真的去问源端，拿到 404。
        sql(DSN0, "UPDATE image_blobs SET storage_path='' WHERE blob_id='%s'" % blob2)
        st, _, body3 = raw_get(N1, "/images/" + blob2, {"Authorization": "Bearer " + bob_tok})
        code3 = ""
        try:
            code3 = (json.loads(body3 or b"{}").get("error") or {}).get("code", "")
        except Exception:  # noqa: BLE001
            pass
        check("14. 🔴 源端说没有这张图 → 接收端 410 image_expired（不是 502）",
              st == 410 and code3 == "image_expired", {"status": st, "code": code3})
        sp3, origin3, _ = blob_row(DSN1, blob2)
        check("14b. 失败不落任何东西（不下盘、不清 origin_node，下次重试）",
              sp3 == "" and origin3 == NODE0[1:], {"storage_path": sp3, "origin_node": origin3})

        # 坏行：既没有字节、也没有出处 → 404（而不是 500）
        sql(DSN1, "UPDATE image_blobs SET origin_node=NULL WHERE blob_id='%s'" % blob2)
        st, _, _ = raw_get(N1, "/images/" + blob2, {"Authorization": "Bearer " + bob_tok})
        check("15. 无字节且无出处的坏行 → 404「图片不存在」", st == 404, st)
    else:
        check("14. 第二张图的元数据没到 n1（准备阶段失败）", False)

    # ── 5. 本地过期优先：不打回源 ──────────────────────────
    sql(DSN1, "UPDATE image_blobs SET expires_at = now() - interval '1 hour' WHERE blob_id='%s'" % blob1)
    st, _, _ = raw_get(N1, "/images/" + blob1, {"Authorization": "Bearer " + bob_tok})
    check("16. 本地记录已过期 → 410（连回源都不做）", st == 410, st)
    sql(DSN1, "UPDATE image_blobs SET expires_at = now() + interval '30 days' WHERE blob_id='%s'" % blob1)

    # ── 6. 回源接口本身的鉴权 ──────────────────────────────
    st, _, body = raw_get(N0, "/federation/blobs/" + blob1)
    check("17. 不带签名要字节 → 401（节点级鉴权）", st == 401,
          {"status": st, "body": body[:120].decode("utf-8", "ignore")})

    # 🔴 先验签、再查库。若顺序反了，「不存在」与「存在但无权」会给出
    # 不同的状态码，任何人无需签名就能把 blob_id 当存在性探测器用。
    # id 必须**格式合法**（blob_ + 十六进制），否则会被 validBlobID 提前挡掉，
    # 那样这一项就验不到顺序，只是又测了一遍格式校验。
    st, _, _ = raw_get(N0, "/federation/blobs/blob_" + os.urandom(16).hex())
    check("18. 🔴 先验签后查库：不存在的 id 也是 401（不给侧信道）", st == 401, st)

    forged = {"X-Fed-Node": NODE1, "X-Fed-Ts": str(int(time.time())),
              "X-Fed-Nonce": os.urandom(8).hex(),
              "X-Fed-Sig": "AAAA" + os.urandom(40).hex()}
    st, _, _ = raw_get(N0, "/federation/blobs/" + blob1, forged)
    check("19. 伪造签名 → 401（不是「节点在清单里就放行」）", st == 401, st)

    # ── 7. 回归：刚同意的好友，对账不能把镜像行删掉 ────────
    #
    # 这是 v0.27.1 修的那个洞，验的是它的**固定形态**而不是偶然时序：
    # 把 n0 那侧的 alice→bob 删掉（等价于「accept 事件还没落到 n0」），
    # 再逼 n1 跑完整一轮 —— 它会拉 n0 的 friendships 并对账。
    # 修复前：n1 上那行镜像被当「对端已解除」删掉；
    # 之后 A 发来的消息在 ⑥ 判 not_friend → 403 永久失败，消息就没了。
    def sync_round(base, token, wait=90):
        """等整轮跑完（不是只看 202）。返回 True 表示确实有一轮结束了。"""
        st, b0 = api(base, "GET", "/admin/federation/sync/status", token=token)
        gen0 = ((b0.get("last") or {}).get("generation") or 0) if st == 200 else 0
        api(base, "POST", "/admin/federation/sync", {}, token=token)
        deadline = time.time() + wait
        while time.time() < deadline:
            st, body = api(base, "GET", "/admin/federation/sync/status", token=token)
            if st == 200:
                cur = body.get("current") or {}
                last = body.get("last") or {}
                if not cur.get("running") and (last.get("generation") or 0) > gen0:
                    return True
            time.sleep(0.8)
        return False

    sql(DSN0, "DELETE FROM friendships WHERE owner_id=%s AND friend_id=%s" % (alice_id, bob_id))
    ran = sync_round(N1, tok1)
    mirror = one(DSN1, "SELECT status FROM friendships WHERE owner_id=%s AND friend_id=%s"
                 % (alice_id, bob_id))
    check("20. 🔴 对账不删「本地反向仍 active」的镜像行（刚加完好友那条消息全靠它）",
          ran and mirror == "active", {"这一轮跑完": ran, "镜像行": mirror or "（被删了）"})


if __name__ == "__main__":
    try:
        main()
    finally:
        try:
            restore_manifest()
        except Exception as e:  # noqa: BLE001
            print("（收尾摘节点失败：%s）" % e)
        cleanup()
    total = len(results)
    passed = sum(1 for _, ok, _ in results if ok is True)
    skipped = sum(1 for _, ok, _ in results if ok is None)
    failed = [n for n, ok, _ in results if ok is False]
    print("\n=== 汇总：%d 项，通过 %d，跳过 %d，失败 %d ==="
          % (total, passed, skipped, len(failed)))
    if failed:
        print("失败：", "、".join(failed))
        sys.exit(1)
    print("全部通过。")
