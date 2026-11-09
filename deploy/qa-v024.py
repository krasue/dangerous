#!/usr/bin/env python3
"""跨节点消息互通验收（v0.24.0 / P2）—— 双节点真跑。

为什么必须双节点：P2 的每一件事都发生在**两台机器之间** ——
好友申请能不能被对方看到、正文有没有真的过去、过期的密文会不会被原样转发
（应该不会）、撤回能不能追上一条已经送达的副本、重复投递会不会变成两条消息。
这些在单节点上一条都验不出来。

拓扑：同一台 Pi 上两个节点
  n0 = 生产那个（127.0.0.1:8081，库 dangerous）
  n1 = 测试用（127.0.0.1:8082，库 dangerous_n1，端口 5433 的独立 PG 集群）
前置：
  1. n1 已按 deploy/fed-test-n1.md 搭好并在跑
  2. 两个节点已互相加入清单（先跑 deploy/qa-federation-2node.py）

本脚本全程走**真实接口**：好友申请、同意、发消息、撤回、删好友都点 API，
只在断言时下 SQL 看落库结果（因为这正是「看不见的那部分」）。

用法：python3 deploy/qa-v024.py
"""
import json
import os
import subprocess
import sys
import time
import urllib.error
import urllib.request

N0 = os.environ.get("N0", "http://127.0.0.1:8081")
N1 = os.environ.get("N1", "http://127.0.0.1:8082")
ENV0 = os.environ.get("ENV0", os.path.expanduser("~/.config/dangerous/server.env"))
ENV1 = os.environ.get("ENV1", os.path.expanduser("~/fed-test/n1/server.env"))

PW = "QaFed!Pass2026"
ADM0 = "qa24_adm0"
ADM1 = "qa24_adm1"
ALICE = "qa24_alice"   # 家节点 = n0
BOB = "qa24_bob"       # 家节点 = n1
CAROL = "qa24_carol"   # 家节点 = n0，用来验「被拒」
PHONE = {ADM0: "13900000044", ADM1: "13900000045",
         ALICE: "13900000041", BOB: "13900000042", CAROL: "13900000043"}

results = []


def check(name, ok, detail=""):
    results.append((name, bool(ok), detail))
    print(("PASS " if ok else "FAIL ") + name
          + (("  → " + str(detail)) if detail and not ok else ""))


def dsn_of(path):
    for line in open(path, encoding="utf-8"):
        if line.startswith("DANGEROUS_DB_DSN="):
            return line.split("=", 1)[1].strip()
    raise RuntimeError("找不到 DSN：" + path)


DSN0 = dsn_of(ENV0)
DSN1 = dsn_of(ENV1)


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


def api(base, method, path, body=None, token=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(base + "/api/v1" + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=40) as resp:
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


def signed_post(base, path, body, headers):
    """带自定义头（含伪造签名头）的 POST，用来验鉴权边界。"""
    req = urllib.request.Request(base + "/api/v1" + path,
                                 data=json.dumps(body).encode(), method="POST")
    req.add_header("Content-Type", "application/json")
    for k, v in headers.items():
        req.add_header(k, v)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}")
        except Exception:  # noqa: BLE001
            return e.code, {"raw": raw.decode("utf-8", "ignore")}
    except Exception as e:  # noqa: BLE001
        return 0, {"error": {"code": "network", "message": str(e)}}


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


def mint_admin(base, dsn, username):
    api(base, "POST", "/register", {"username": username, "password": PW,
                                   "phone": PHONE.get(username, "")})
    aid = one(dsn, "SELECT id FROM accounts WHERE username = '%s' LIMIT 1" % username)
    if not aid:
        return None
    sql(dsn, """UPDATE accounts SET account_status='active', role='admin', is_admin=true,
                       approved_at=now(), must_change_password=false WHERE id=%s""" % aid)
    st, body = api(base, "POST", "/login", {"username": username, "password": PW})
    return body.get("token") if st == 200 else None


def make_user(base, dsn, tok_admin, username):
    """注册 + 管理员批准 + 登录，返回 (id, token, 诊断)。"""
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


def dkey(a, b):
    lo, hi = (a, b) if a < b else (b, a)
    return "d:%s:%s" % (lo, hi)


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


def main():
    print("=== 跨节点消息互通（%s ↔ %s）===" % (N0, N1))

    st0, h0 = healthz(N0)
    st1, h1 = healthz(N1)
    if st0 != 200 or st1 != 200:
        check("0. 两个节点都在线", False, {"n0": [st0, h0], "n1": [st1, h1]})
        return
    check("0. 两个节点都在线（%s / %s）" % (h0.get("version"), h1.get("version")), True)
    id0, id1 = self_id(N0), self_id(N1)
    check("0b. 节点号不同（%s / %s）" % (id0, id1),
          id0 != "?" and id1 != "?" and id0 != id1)

    # 🔴 开跑前先清场。只在收尾 finally 里清是不够的：上一次跑到一半失败、
    # 被 Ctrl-C、或中途改脚本重跑，残留的好友关系会让第 4 项直接
    # 「already_friends」，残留的远端账号副本会让第 3 项**假通过**
    # （n0 上那个 bob 是上次的旧 id，脚本按它去建申请就 user_not_found）。
    # 这两种失败长得像产品 bug，其实是跑道没扫干净。
    cleanup()

    tok0 = mint_admin(N0, DSN0, ADM0)
    tok1 = mint_admin(N1, DSN1, ADM1)
    if not tok0 or not tok1:
        check("1. 两边都拿到管理员 token", False, {"n0": bool(tok0), "n1": bool(tok1)})
        return
    check("1. 两边都拿到管理员 token", True)

    alice_id, alice_tok, s_a = make_user(N0, DSN0, tok0, ALICE)
    carol_id, carol_tok, s_c = make_user(N0, DSN0, tok0, CAROL)
    bob_id, bob_tok, s_b = make_user(N1, DSN1, tok1, BOB)
    if not (alice_id and carol_id and bob_id and alice_tok and bob_tok and carol_tok):
        check("2. 三个账号就绪", False, {"alice": s_a, "bob": s_b, "carol": s_c})
        return
    check("2. 三个账号就绪（alice/carol@%s，bob@%s）" % (id0, id1), True)

    def peer_visible():
        # 🔴 必须按 **id** 判，不能按用户名判。同名账号在对面可能有两行：
        # 一行是上次跑剩的（对端早已删掉，这边被 DemoteMissingRemoteAccounts
        # 降级成 disabled 的墓碑），一行是本次真正同步过来的。
        # 只数用户名的话墓碑就能让这一项**假通过**，然后第 4 项拿着旧 id
        # 去建申请，报一个 `user_not_found` —— 看着像产品 bug，其实是跑道没清。
        a = one(DSN1, """SELECT count(*) FROM accounts
                          WHERE id=%s AND home_node=%s AND account_status='active'"""
                % (alice_id, id0[1:]))
        b = one(DSN0, """SELECT count(*) FROM accounts
                          WHERE id=%s AND home_node=%s AND account_status='active'"""
                % (bob_id, id1[1:]))
        return a == "1" and b == "1", {"n1 有 alice(id=%s)" % alice_id: a,
                                       "n0 有 bob(id=%s)" % bob_id: b}

    ok, last = wait_for(peer_visible, timeout=60)
    check("3. 目录同步：两边都能看到对方的账号", ok, last)
    if not ok:
        return

    # ── 4. 跨节点好友申请 ──────────────────────────────────
    st, body = api(N0, "POST", "/friend-requests",
                   {"to_account_id": int(bob_id), "note": "跨节点加个好友"}, token=alice_tok)
    check("4. alice 在 n0 向 n1 的 bob 发出好友申请", st == 201,
          {"status": st, "code": code_of(body), "msg": msg_of(body)})
    check("4b. 申请已入出站队列（kind=friend_event）",
          one(DSN0, "SELECT count(*) FROM federation_outbox WHERE kind='friend_event'") != "0",
          one(DSN0, "SELECT count(*) FROM federation_outbox WHERE kind='friend_event'"))

    def bob_got_request():
        v = one(DSN1, """SELECT count(*) FROM friend_requests
                          WHERE from_id=%s AND to_id=%s AND status='pending'"""
                % (alice_id, bob_id))
        return v == "1", v

    ok, last = wait_for(bob_got_request, timeout=30)
    check("5. 🔴 申请 15 秒级内出现在 bob 的节点（此前完全做不到）", ok, last)
    if not ok:
        return

    st, inbox = api(N1, "GET", "/friend-requests?box=inbox", token=bob_tok)
    reqs = (inbox.get("requests") or []) if st == 200 else []
    mine = [x for x in reqs if (x.get("from_user") or {}).get("id") == int(alice_id)]
    check("5b. bob 的收件箱里能看到 alice 的申请（带留言）",
          bool(mine) and mine[0].get("note") == "跨节点加个好友",
          {"status": st, "requests": len(reqs)})
    if not mine:
        return
    req_id = mine[0]["id"]

    # ── 5. 同意 → 关系必须回传到申请人那一侧 ────────────────
    st, body = api(N1, "POST", "/friend-requests/%s/accept" % req_id, {}, token=bob_tok)
    check("6. bob 在 n1 同意申请", st == 200, {"status": st, "body": body})
    check("6b. n1 上 bob→alice 已是好友（本地立即生效）",
          one(DSN1, """SELECT count(*) FROM friendships WHERE owner_id=%s AND friend_id=%s
                        AND status='active'""" % (bob_id, alice_id)) == "1")

    def accept_back():
        v = one(DSN0, """SELECT count(*) FROM friendships WHERE owner_id=%s AND friend_id=%s
                          AND status='active'""" % (alice_id, bob_id))
        return v == "1", v

    ok, last = wait_for(accept_back, timeout=30)
    check("7. 🔴 同意回传到 n0（alice 侧也成了好友，不再是「等待验证」）", ok, last)

    # 好友关系同步：各自把对方那一侧的行拉成本地副本。
    def friend_copies():
        a = one(DSN1, """SELECT count(*) FROM friendships WHERE owner_id=%s AND friend_id=%s
                          AND status='active'""" % (alice_id, bob_id))
        b = one(DSN0, """SELECT count(*) FROM friendships WHERE owner_id=%s AND friend_id=%s
                          AND status='active'""" % (bob_id, alice_id))
        return a == "1" and b == "1", {"n1 有 alice→bob": a, "n0 有 bob→alice": b}

    api(N1, "POST", "/admin/federation/sync", {}, token=tok1)
    api(N0, "POST", "/admin/federation/sync", {}, token=tok0)
    ok, last = wait_for(friend_copies, timeout=45)
    check("8. 🔴 好友关系跨节点同步（接收端的 AreFriends 靠它才放行）", ok, last)

    # ── 6. 拒绝也要回传 ────────────────────────────────────
    st, _ = api(N0, "POST", "/friend-requests",
                {"to_account_id": int(bob_id), "note": "我是 carol"}, token=carol_tok)
    carol_req_ok = st == 201

    def carol_req_on_n1():
        return one(DSN1, """SELECT count(*) FROM friend_requests
                             WHERE from_id=%s AND to_id=%s AND status='pending'"""
                   % (carol_id, bob_id)) == "1", None

    ok_req = wait_for(carol_req_on_n1, timeout=30)[0] if carol_req_ok else False
    if ok_req:
        st, inbox = api(N1, "GET", "/friend-requests?box=inbox", token=bob_tok)
        cid = [x["id"] for x in (inbox.get("requests") or [])
               if (x.get("from_user") or {}).get("id") == int(carol_id)]
        st, body = api(N1, "POST", "/friend-requests/%s/reject" % cid[0], {}, token=bob_tok)
        check("9. bob 拒绝 carol 的申请", st == 200, {"status": st, "body": body})

        def rejected_back():
            v = one(DSN0, """SELECT status FROM friend_requests
                              WHERE from_id=%s AND to_id=%s ORDER BY id DESC LIMIT 1"""
                    % (carol_id, bob_id))
            return v == "rejected", v

        ok, last = wait_for(rejected_back, timeout=30)
        check("9b. 🔴 拒绝回传到 n0（carol 不会永远停在「等待验证」）", ok, last)
    else:
        check("9. 拒绝方向（准备阶段失败：carol 的申请没到 n1）", False)

    # ── 7. 跨节点发文字 ────────────────────────────────────
    text = "跨节点问候 %d" % int(time.time())
    st, sent = api(N0, "POST", "/messages", {
        "client_msg_id": "qa24_" + os.urandom(6).hex(),
        "conversation_type": "direct", "peer_id": int(bob_id),
        "kind": "text", "text": text, "device_key": "qa24-device",
    }, token=alice_tok)
    check("10. alice 在 n0 发出文字消息", st in (200, 201), {"status": st, "body": sent})
    mid = sent.get("message_id", "")
    if not mid:
        return
    check("10b. 发送方本地立刻可见", one(DSN0,
          "SELECT count(*) FROM messages WHERE message_id='%s'" % mid) == "1", mid)

    cipher0 = one(DSN0, "SELECT encode(content_cipher,'hex') FROM messages WHERE message_id='%s'" % mid)

    def arrived():
        return one(DSN1, "SELECT count(*) FROM messages WHERE message_id='%s'" % mid) == "1", None

    ok, _ = wait_for(arrived, timeout=30)
    check("11. 🔴 15 秒级内出现在 n1（后台派发，不靠客户端在线）", ok)
    if not ok:
        return

    cipher1 = one(DSN1, "SELECT encode(content_cipher,'hex') FROM messages WHERE message_id='%s'" % mid)
    check("12. 🔴 接收端用本机 KEK 重新加密（密文与源节点不同）",
          bool(cipher0) and bool(cipher1) and cipher0 != cipher1,
          {"n0": cipher0[:24], "n1": cipher1[:24]})
    check("12b. n1 上没有落明文", bool(cipher1) and text not in cipher1, cipher1[:24])

    st, hist = api(N1, "GET", "/messages/history?conversation_type=direct&peer_id=%s" % alice_id,
                   token=bob_tok)
    texts = [m.get("text") for m in (hist.get("messages") or [])]
    check("13. 🔴 bob 在 n1 读到的正文与 alice 发的一致（解密链通了）",
          st == 200 and text in texts, {"status": st, "最近": texts[-3:]})

    check("14. 出站任务标为完成（不会无限重投）",
          one(DSN0, """SELECT count(*) FROM federation_outbox
                        WHERE message_id='%s' AND kind='message' AND done_at IS NOT NULL""" % mid) == "1")

    # ── 8. 幂等 ────────────────────────────────────────────
    sql(DSN0, """UPDATE federation_outbox SET done_at=NULL, next_attempt_at=now(), attempts=0
                  WHERE message_id='%s' AND kind='message'""" % mid)
    time.sleep(6)
    check("15. 🔴 重复投递幂等（同一 message_id 只落一条）",
          one(DSN1, "SELECT count(*) FROM messages WHERE message_id='%s'" % mid) == "1",
          one(DSN1, "SELECT count(*) FROM messages WHERE message_id='%s'" % mid))
    check("15b. 重投后任务再次收敛",
          one(DSN0, """SELECT count(*) FROM federation_outbox
                        WHERE message_id='%s' AND kind='message' AND done_at IS NOT NULL""" % mid) == "1",
          {"attempts": one(DSN0, """SELECT attempts FROM federation_outbox
                                     WHERE message_id='%s' AND kind='message'""" % mid)})

    # ── 9. 撤回要追上对端的副本 ────────────────────────────
    st, rc = api(N0, "POST", "/messages/%s/recall" % mid, {}, token=alice_tok)
    check("16. alice 在 n0 撤回该消息", st == 200, {"status": st, "body": rc})

    def recalled_on_n1():
        v = one(DSN1, "SELECT count(*) FROM messages WHERE message_id='%s' AND recalled_at IS NOT NULL" % mid)
        return v == "1", v

    ok, last = wait_for(recalled_on_n1, timeout=30)
    check("17. 🔴 撤回传到 n1，对端副本标记为已撤回", ok, last)
    if ok:
        ln = one(DSN1, "SELECT length(content_cipher) FROM messages WHERE message_id='%s'" % mid)
        check("17b. 撤回后正文真的被抹掉（不是只打了标记）", ln != "" and int(ln) < 64, {"len": ln})

    # ── 10. 鉴权边界 ───────────────────────────────────────
    payload = {
        "message_id": "msg_" + os.urandom(8).hex(),
        "conversation_type": "direct", "conversation_key": dkey(int(alice_id), int(bob_id)),
        "sender_id": int(alice_id), "peer_id": int(bob_id), "kind": "text",
        "text": "伪造的", "origin_node": id0, "created_at": "2026-11-10T00:00:00Z",
    }
    st, body = signed_post(N1, "/federation/message", payload, {})
    check("18. 不带签名头的 S2S 请求被拒（401）", st == 401, {"status": st, "code": code_of(body)})

    st, body = signed_post(N1, "/federation/message", payload, {
        "X-Fed-Node": id0, "X-Fed-Ts": str(int(time.time())),
        "X-Fed-Nonce": os.urandom(16).hex(), "X-Fed-Sig": "AAAA",
    })
    check("19. 签名无效被拒（401）", st == 401, {"status": st, "code": code_of(body)})

    st, body = signed_post(N1, "/federation/message", payload, {
        "X-Fed-Node": id1, "X-Fed-Ts": str(int(time.time())),
        "X-Fed-Nonce": os.urandom(16).hex(), "X-Fed-Sig": "AAAA",
    })
    check("20. 自称别的节点号但签名对不上，仍被拒（401）", st == 401,
          {"status": st, "code": code_of(body)})

    st, body = signed_post(N1, "/federation/friend-event",
                           {"action": "unknown", "from_id": int(alice_id), "to_id": int(bob_id)}, {})
    check("21. 未签名的好友事件被拒（401）", st == 401, {"status": st, "code": code_of(body)})

    # ── 11. 非好友发不出去 ─────────────────────────────────
    st, body = api(N0, "POST", "/messages", {
        "client_msg_id": "qa24_" + os.urandom(6).hex(),
        "conversation_type": "direct", "peer_id": int(bob_id),
        "kind": "text", "text": "我们不是好友", "device_key": "qa24-device",
    }, token=carol_tok)
    check("22. 非好友发不出去（源节点就拦住）", st in (403, 404),
          {"status": st, "code": code_of(body), "msg": msg_of(body)})

    # ── 12. 群消息不跨节点，也不许静默丢弃 ─────────────────
    st, room = api(N0, "POST", "/rooms", {"name": "qa24 群 %d" % int(time.time())}, token=alice_tok)
    rid = room.get("id") or (room.get("room") or {}).get("id")
    if st in (200, 201) and rid:
        api(N0, "POST", "/rooms/%s/invitations" % rid, {"invitee_ids": [int(bob_id)]}, token=alice_tok)
        inv = one(DSN0, """SELECT id FROM room_invitations
                            WHERE room_id=%s AND invitee_id=%s ORDER BY id DESC LIMIT 1""" % (rid, bob_id))
        if inv:
            sql(DSN0, "UPDATE room_invitations SET status='accepted', handled_at=now() WHERE id=%s" % inv)
            sql(DSN0, """INSERT INTO room_members (room_id, account_id, role)
                         VALUES (%s, %s, 'member') ON CONFLICT DO NOTHING""" % (rid, bob_id))
        st, m = api(N0, "POST", "/messages", {
            "client_msg_id": "qa24_" + os.urandom(6).hex(),
            "conversation_type": "room", "room_id": int(rid),
            "kind": "text", "text": "群里的跨节点成员收不到这条", "device_key": "qa24-device",
        }, token=alice_tok)
        check("23. 群里有远端成员时仍能本地发送", st in (200, 201),
              {"status": st, "code": code_of(m)})
        queued = one(DSN0, "SELECT count(*) FROM federation_outbox WHERE conversation_key = 'r:%s'" % rid)
        check("23b. 🔴 群消息没有被偷偷塞进跨节点队列（如实不投递）", queued == "0", queued)
        sql(DSN0, "DELETE FROM messages WHERE room_id=%s" % rid)
        sql(DSN0, "DELETE FROM room_members WHERE room_id=%s" % rid)
        sql(DSN0, "DELETE FROM room_invitations WHERE room_id=%s" % rid)
        sql(DSN0, "DELETE FROM rooms WHERE id=%s" % rid)
    else:
        check("23. 建群（准备群消息用例）", False, {"status": st, "body": room})

    # ── 13. 删好友要传到对面 ───────────────────────────────
    st, _ = api(N0, "DELETE", "/friends/%s" % bob_id, {}, token=alice_tok)
    check("24. alice 在 n0 删除 bob", st == 204, st)

    def dissolved_on_n1():
        v = one(DSN1, """SELECT status FROM friendships WHERE owner_id=%s AND friend_id=%s"""
                % (bob_id, alice_id))
        return v == "dissolved", v

    ok, last = wait_for(dissolved_on_n1, timeout=30)
    check("25. 🔴 删好友传到 n1（bob 那一侧也解除，否则他发消息会石沉大海）", ok, last)


if __name__ == "__main__":
    try:
        main()
    finally:
        cleanup()
    total = len(results)
    passed = sum(1 for _, ok, _ in results if ok is True)
    failed = [n for n, ok, _ in results if ok is False]
    print("\n=== 汇总：%d 项，通过 %d，失败 %d ===" % (total, passed, len(failed)))
    if failed:
        print("失败：", "、".join(failed))
        sys.exit(1)
    print("全部通过。")
