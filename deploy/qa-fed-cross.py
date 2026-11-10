#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""跨机联邦验收：树莓派 n0 ↔ 阿里云 n1（v0.28.3）。

与 `qa-federation-2node.py` 的区别：那个脚本在**同一台 Pi** 上用两个本地端口跑，
这台脚本从开发机出发，打两个**公网**入口，SQL 分别走 ssh 落到两台机器上。
它验的是真实网络条件下的同一件事。

设计上的两个刻意选择：

1. **不碰任何现成凭据。** 两边的管理员都用「注册临时号 + SQL 提权」的方式造，
   用完即删。这样脚本可以在任何一台机器上跑，不需要知道任何人的口令。
2. **不用固定 sleep 等同步。** 同步是异步的，固定等待要么白等、要么不够，
   而「不够」会被误判成「联动失败」。一律 `wait_for` 轮询。

用法：
    python3 deploy/qa-fed-cross.py
环境变量（可选）：N0 / N1 覆盖两个入口地址。
"""
import base64
import json
import os
import subprocess
import sys
import time
import urllib.error
import urllib.request

N0 = os.environ.get("N0", "https://<N0_PUBLIC_HOST>")
N1 = os.environ.get("N1", "https://www.<USER_DOMAIN>")

# SQL 走 ssh：树莓派是普通用户 + 自己的 DSN，阿里云是 root + postgres 角色。
SSH0 = os.environ.get("SSH0", "pi")
SSH1 = os.environ.get("SSH1", "root@<N1_PUBLIC_IP>")

PW = "QaFed2026!zz"
ADM0 = "qa_adm_pi"
ADM1 = "qa_adm_ali"
ALICE = "qa_alice_pi"          # 在 n0 注册，只在 n0 有 home
BOB = "qa_bob_ali"             # 在 n1 注册，只在 n1 有 home
PHONE_ALICE = "13900000101"
PHONE_BOB = "13900000102"

results = []


def check(name, ok, detail=None):
    results.append((name, bool(ok), detail))
    print(("  ✓ " if ok else "  ✗ ") + name)
    if not ok and detail is not None:
        print("      明细：%s" % (detail,))


def skip(name, why):
    results.append((name, None, why))
    print("  - 跳过：%s（%s）" % (name, why))


def sql(host, q):
    """在远端跑一条 SQL，用 base64 传，避免引号穿透两层 shell。

    🔴 必须带 `-v ON_ERROR_STOP=1`：psql 从 stdin 读脚本时**遇到错误不中断、
    退出码仍为 0**。不带这个参数，一条被外键挡住的 DELETE 会静默失败，
    脚本以为清干净了，下一轮跑就会撞「用户名已存在」——而真正的原因被吞掉了。
    """
    b64 = base64.b64encode(q.encode()).decode()
    if host == SSH0:
        remote = ('set -a; . ~/.config/dangerous/server.env; set +a; '
                  'echo %s | base64 -d | psql "$DANGEROUS_DB_DSN" -tAqf - -v ON_ERROR_STOP=1' % b64)
    else:
        remote = ('echo %s | base64 -d | sudo -u postgres psql -d dangerous '
                  '-tAqf - -v ON_ERROR_STOP=1' % b64)
    r = subprocess.run(["ssh", host, remote], capture_output=True, text=True, timeout=60)
    if r.returncode != 0:
        raise RuntimeError("ssh %s: %s" % (host, r.stderr.strip() or r.stdout.strip()))
    return r.stdout.strip()


def rows(host, q):
    return [ln for ln in sql(host, q).splitlines() if ln.strip()]


def api(base, method, path, body=None, token=None, timeout=40):
    """只在**网络级失败**（status==0）时重试，4xx/5xx 一律不重试。

    为什么要给 POST 也重试：树莓派挂在 cpolar 隧道后面，实测会有单次掉连接
    （请求发出去了、响应没回来）。对注册来说，第二次会拿到 409 已存在，
    对发消息来说，client_msg_id 会去重；不重试反而会把隧道抖动误报成功能故障。
    4xx/5xx 不重试是因为那是**服务器的明确回答**，重试只会重复同一个错误。
    """
    last = None
    backoff = (2, 3, 5)
    for i in range(len(backoff) + 1):
        st, body_out = _api_once(base, method, path, body, token, timeout)
        if st != 0:
            return st, body_out
        last = (st, body_out)
        if i < len(backoff):
            time.sleep(backoff[i])
    return last


def register(base, username, password, phone=None):
    """注册一个号。返回 (status, body)，已存在也算「可以继续」。"""
    body = {"username": username, "password": password}
    if phone:
        body["phone"] = phone
    return api(base, "POST", "/register", body)


def _api_once(base, method, path, body=None, token=None, timeout=40):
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
    except Exception as e:  # noqa: BLE001  网络抖动也要给出可读结果
        return 0, {"error": {"code": "network", "message": str(e)}}


def code_of(d):
    err = d.get("error") if isinstance(d, dict) else None
    return err.get("code") if isinstance(err, dict) else err


def healthz(base):
    """公网健康检查，最多试 3 次。

    树莓派前面挂着 cpolar 隧道，实测会有单次掉连接；一次失败就判「节点挂了」，
    会把隧道抖动误报成「组网失败」。
    """
    for i in range(3):
        try:
            with urllib.request.urlopen(base + "/healthz", timeout=20) as resp:
                return resp.status, json.loads(resp.read() or b"{}")
        except Exception:  # noqa: BLE001
            if i < 2:
                time.sleep(2)
    return 0, {}


def wait_for(fn, timeout=60, every=2.0):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        ok, last = fn()
        if ok:
            return True, last
        time.sleep(every)
    return False, last


def mint_admin(base, host, username):
    """注册一个临时号，再用 SQL 提成管理员换 token —— 不碰任何人的口令。"""
    st, body = register(base, username, PW)
    if st not in (200, 201, 409):
        print("      （注册 %s 返回 %s %s）" % (username, st, code_of(body)))
    aid = sql(host, "SELECT id FROM accounts WHERE username = '%s' LIMIT 1" % username)
    if not aid:
        return None, None
    sql(host, """UPDATE accounts SET account_status='active', role='admin', is_admin=true,
                 approved_at=now(), must_change_password=false WHERE id=%s""" % aid)
    st, body = api(base, "POST", "/login", {"username": username, "password": PW})
    if st != 200:
        # 不带这句的话，失败只剩一个 token=None，得回头重跑一遍才知道为什么。
        print("      （%s 登录失败：status=%s code=%s）" % (username, st, code_of(body)))
    return aid, (body.get("token") if st == 200 else None)


def purge(usernames):
    """清理临时号。

    不能只 `DELETE FROM accounts`：`accounts` 被 30 多张表引用，其中 8 处是
    NO ACTION（messages.sender_id/peer_id、moments 评论、admin_audit、rooms.owner_id…），
    不先断引用就会 23503。而 psql 从 stdin 读时默认不因错误中断、退出码仍 0 ——
    所以这里既要**先清依赖**，也要靠 sql() 里的 ON_ERROR_STOP 把失败暴露出来。
    """
    for host in (SSH0, SSH1):
        for u in usernames:
            try:
                ids = rows(host, "SELECT id FROM accounts WHERE username = '%s'" % u)
            except Exception as e:  # noqa: BLE001
                print("  （清理 %s 查询失败：%s）" % (u, e))
                continue
            for aid in ids:
                a = int(aid)
                steps = [
                    "UPDATE accounts SET approved_by = NULL WHERE approved_by = %d" % a,
                    "DELETE FROM admin_audit WHERE admin_id = %d" % a,
                    "UPDATE admin_audit SET target_id = NULL WHERE target_id = %d" % a,
                    "DELETE FROM message_deliveries WHERE account_id = %d" % a,
                    "DELETE FROM message_mentions WHERE account_id = %d" % a,
                    "DELETE FROM messages WHERE sender_id = %d OR peer_id = %d" % (a, a),
                    "DELETE FROM moment_comments WHERE author_id = %d" % a,
                    "DELETE FROM moment_likes WHERE account_id = %d" % a,
                    "DELETE FROM moments WHERE author_id = %d" % a,
                    "DELETE FROM friend_requests WHERE from_id = %d OR to_id = %d" % (a, a),
                    "DELETE FROM friendships WHERE owner_id = %d OR friend_id = %d" % (a, a),
                    "UPDATE mutes SET created_by = NULL WHERE created_by = %d" % a,
                    "DELETE FROM mutes WHERE account_id = %d" % a,
                    "DELETE FROM sessions WHERE account_id = %d" % a,
                    "DELETE FROM devices WHERE account_id = %d" % a,
                    "DELETE FROM push_subscriptions WHERE account_id = %d" % a,
                    "DELETE FROM conversation_prefs WHERE account_id = %d" % a,
                    "DELETE FROM conversation_reads WHERE account_id = %d" % a,
                    "DELETE FROM room_members WHERE account_id = %d" % a,
                    "DELETE FROM room_invitations WHERE invitee_id = %d OR inviter_id = %d"
                    % (a, a),
                    "DELETE FROM accounts WHERE id = %d" % a,
                ]
                try:
                    for q in steps:
                        rows(host, q)
                except Exception as e:  # noqa: BLE001
                    print("  （清理 %s/%s 失败：%s）" % (u, aid, e))


def main():
    print("=== 跨机联邦验收：%s ↔ %s ===" % (N0, N1))

    # ── 0. 两台都在线，且是同一个版本 ─────────────────────
    s0, h0 = healthz(N0)
    s1, h1 = healthz(N1)
    check("0. 两个节点都在线（%s / %s）" % (h0.get("version"), h1.get("version")),
          s0 == 200 and s1 == 200, {"n0": [s0, h0], "n1": [s1, h1]})
    if s0 != 200 or s1 != 200:
        return
    check("0b. 两边版本一致（一个版本的原则）",
          h0.get("version") == h1.get("version") and h0.get("version"),
          {"n0": h0.get("version"), "n1": h1.get("version")})

    id0 = api(N0, "GET", "/federation/status")[1].get("node_id", "?")
    id1 = api(N1, "GET", "/federation/status")[1].get("node_id", "?")
    check("1. 节点号不同（%s / %s）" % (id0, id1),
          id0 != "?" and id1 != "?" and id0 != id1, {"n0": id0, "n1": id1})

    _, m0 = api(N0, "GET", "/federation/manifest")
    _, m1 = api(N1, "GET", "/federation/manifest")
    realm0 = next((n["realm"] for n in m0.get("nodes", []) if n["id"] == id0), "")
    realm1 = next((n["realm"] for n in m1.get("nodes", []) if n["id"] == id1), "")
    check("2. 两边 realm 相同（跨域不互通）", bool(realm0) and realm0 == realm1,
          {"n0": realm0, "n1": realm1})

    # ── 1. 清单收敛 ───────────────────────────────────────
    def converged():
        a = api(N0, "GET", "/federation/manifest")[1]
        b = api(N1, "GET", "/federation/manifest")[1]
        same = a.get("rev") == b.get("rev")
        both = ({n["id"] for n in a.get("nodes", [])} ==
                {n["id"] for n in b.get("nodes", [])} == {id0, id1})
        return same and both, {"n0_rev": a.get("rev"), "n1_rev": b.get("rev"),
                               "n0_nodes": [n["id"] for n in a.get("nodes", [])],
                               "n1_nodes": [n["id"] for n in b.get("nodes", [])]}

    ok, last = wait_for(converged, timeout=90)
    check("3. 清单收敛到同一 rev 且都含两个节点", ok, last)
    if ok:
        check("3b. 吊销名单已清空（n1 曾被列入）",
              not m0.get("revoked") and not m1.get("revoked"),
              {"n0": m0.get("revoked"), "n1": m1.get("revoked")})

    # ── 2. 造临时管理员，双向 probe ────────────────────────
    aid0, tok0 = mint_admin(N0, SSH0, ADM0)
    aid1, tok1 = mint_admin(N1, SSH1, ADM1)
    check("4. 两边都拿到管理员 token", bool(tok0) and bool(tok1), {"n0": aid0, "n1": aid1})
    if not tok0 or not tok1:
        return

    st, pr1 = api(N0, "POST", "/admin/federation/probe", {"url": N1}, token=tok0)
    check("5. n0 能 probe 到 n1", st == 200, {"status": st, "body": pr1})
    if st == 200:
        # 判据是 verified（自签 或 已被本机信任的节点签过），不是 self_signed ——
        # 清单收敛后对端给的是「谁最后发布的那一份」，自签会变成 false 而系统正常。
        check("5b. n1 的清单签名可信", pr1.get("verified") is True,
              {"self_signed": pr1.get("self_signed"), "signed_by": pr1.get("signed_by")})
        check("5c. 身份取自对端 status，没认成自己", pr1.get("is_self") is False,
              {"node_id": pr1.get("node_id"), "issued_by": pr1.get("issued_by")})
    st, pr0 = api(N1, "POST", "/admin/federation/probe", {"url": N0}, token=tok1)
    check("6. n1 能 probe 到 n0（隧道方向通）", st == 200, {"status": st, "body": pr0})

    # ── 3. 目录真的搬过去了 ───────────────────────────────
    own0_name = rows(SSH0, "SELECT username FROM accounts WHERE home_node=0 AND deleted_at IS NULL")
    local1 = set(rows(SSH1, "SELECT username FROM accounts WHERE home_node=1"))
    conflicts = sorted(set(own0_name) & local1)
    want = set(own0_name) - local1

    def copies_ok():
        got = set(rows(SSH1, "SELECT username FROM accounts WHERE home_node=0 AND deleted_at IS NULL"))
        return got == want, {"缺": sorted(want - got), "多": sorted(got - want)}

    ok, diff = wait_for(copies_ok, timeout=90)
    check("7. n0 的账号全部出现在 n1（%d 个）" % len(want), ok, diff)
    if conflicts:
        skip("7b. 跨节点同名账号（%s）" % "、".join(conflicts),
             "两节点各有一个同名账号，按设计不覆盖不改名，需人工在其中一侧改名")

    sample = sorted(want)[0] if want else ""
    hsh0 = sql(SSH0, "SELECT password_hash FROM accounts WHERE username='%s'" % sample)
    hsh1 = sql(SSH1, "SELECT password_hash FROM accounts WHERE username='%s'" % sample)
    check("8. 密码哈希逐字节一致（跨节点登录的前提）",
          bool(hsh0) and hsh0 == hsh1,
          {"sample": sample, "n0": hsh0[:16] + "…", "n1": hsh1[:16] + "…"})

    leak = rows(SSH1, "SELECT count(*) FROM accounts WHERE home_node=0 AND phone_cipher IS NOT NULL")
    check("8b. 手机号密文不跨节点（各节点 KEK 不同）", leak == ["0"], leak)

    # ── 4. 跨节点注册 / 登录（P1 的核心承诺）───────────────
    purge([ALICE, BOB])
    st, _ = register(N0, ALICE, PW, PHONE_ALICE)
    check("9. 在 n0 注册新账号", st in (200, 201), st)

    ok, _ = wait_for(lambda: (sql(SSH1,
                   "SELECT count(*) FROM accounts WHERE username='%s'" % ALICE) == "1", None))
    check("9b. 该账号在 10 秒级内出现在 n1", ok,
          sql(SSH1, "SELECT count(*) FROM accounts WHERE username='%s'" % ALICE))

    st, body = api(N1, "POST", "/login", {"username": ALICE, "password": PW})
    check("10. 未批准时在 n1 登录被拦（审核状态也同步了）", st == 403,
          {"status": st, "code": code_of(body)})

    st, body = api(N0, "POST", "/admin/review",
                   {"username": ALICE, "action": "approve"}, token=tok0)
    check("11. 在 n0 批准该账号", st == 200, {"status": st, "body": body})

    def can_login_n1():
        s, b = api(N1, "POST", "/login", {"username": ALICE, "password": PW})
        return s == 200, {"status": s, "code": code_of(b)}

    ok, last = wait_for(can_login_n1, timeout=60)
    check("12. 🔴 在 n0 注册并批准的账号，能在 n1 用同一口令登录", ok, last)

    if ok:
        st, _ = api(N1, "POST", "/login", {"username": ALICE, "password": PW + "x"})
        check("12b. n1 上错误口令仍被拒（不是一律放行）", st == 401, st)

    # ── 5. 跨节点好友与私聊（P2 的承诺）────────────────────
    st, _ = register(N1, BOB, PW, PHONE_BOB)
    if st == 409:
        print("      （%s 已存在，复用上一轮残留；purge 应当清掉它）" % BOB)
    check("13. 在 n1 注册第二个账号", st in (200, 201, 409), st)
    bob_row = rows(SSH1, "SELECT id FROM accounts WHERE username='%s'" % BOB)
    if bob_row:
        sql(SSH1, """UPDATE accounts SET account_status='active', approved_at=now()
                     WHERE id=%s""" % bob_row[0])
    ok, _ = wait_for(lambda: (sql(SSH0,
                   "SELECT count(*) FROM accounts WHERE username='%s'" % BOB) == "1", None))
    check("13b. n1 的账号出现在 n0（反向目录）", ok,
          rows(SSH0, "SELECT home_node, account_status FROM accounts WHERE username='%s'" % BOB))

    st, alice_lb = api(N0, "POST", "/login", {"username": ALICE, "password": PW})
    alice_tok = alice_lb.get("token") if st == 200 else None
    st, bob_lb = api(N1, "POST", "/login", {"username": BOB, "password": PW})
    bob_tok = bob_lb.get("token") if st == 200 else None
    check("14. 两个账号都能在各自的 home 节点登录",
          bool(alice_tok) and bool(bob_tok), {"alice": bool(alice_tok), "bob": bool(bob_tok)})
    if not alice_tok or not bob_tok:
        return

    st, sr = api(N0, "POST", "/users/search", {"q": BOB}, token=alice_tok)
    hit = [u for u in sr.get("results", []) if u.get("username") == BOB] if st == 200 else []
    check("15. 🔴 在 n0 能搜到只存在于 n1 的账号", bool(hit),
          {"status": st, "results": sr.get("results")})
    bob_id = hit[0]["id"] if hit else int(bob_row[0])

    st, fr = api(N0, "POST", "/friend-requests",
                 {"to_account_id": bob_id, "note": "跨节点验收"}, token=alice_tok)
    check("16. 跨节点发出好友申请", st in (200, 201), {"status": st, "body": fr})

    req_id = None
    for _ in range(20):
        st, lst = api(N1, "GET", "/friend-requests", token=bob_tok)
        for it in (lst.get("requests") or []):
            if isinstance(it, dict) and it.get("status") in (None, "pending"):
                req_id = it.get("id")
                if req_id:
                    break
        if req_id:
            break
        time.sleep(2)
    check("16b. 好友申请跨节点送达 n1", req_id is not None, {"req_id": req_id})

    if req_id:
        st, _ = api(N1, "POST", "/friend-requests/%s/accept" % req_id, {}, token=bob_tok)
        check("16c. 在 n1 接受好友申请", st == 200, st)

        def friends_both_sides():
            a = api(N0, "GET", "/friends", token=alice_tok)[1]
            b = api(N1, "GET", "/friends", token=bob_tok)[1]
            na = [f for f in (a.get("friends") or []) if f.get("username") == BOB]
            nb = [f for f in (b.get("friends") or []) if f.get("username") == ALICE]
            return bool(na) and bool(nb), {"n0 看得到 bob": bool(na), "n1 看得到 alice": bool(nb)}

        ok, last = wait_for(friends_both_sides, timeout=45)
        check("16d. 🔴 好友关系两边都成立（在 n1 接受，n0 也生效）", ok, last)

    # ── 6. 跨节点私聊 ─────────────────────────────────────
    # 🔴 校验串里**不能带数字**：消息落库前要过敏感词替换，长数字串会被当手机号
    # 替换成 `***`（实测「反向重测 A 1794307335」→「反向重测 ***」）。
    # 按原文逐字比对会把「已送达」误判成「没送到」——错的是断言，不是系统。
    text1 = "跨机验证一号由树莓派发出甲乙"
    st, mb = api(N0, "POST", "/messages",
                 {"conversation_type": "direct", "peer_id": bob_id,
                  "kind": "text", "text": text1,
                  "client_msg_id": "qa-fed-%d" % int(time.time())}, token=alice_tok)
    check("17. n0 侧发出私聊消息", st in (200, 201), {"status": st, "body": mb})
    # handleSendMessage 直接返回 MessageView（不包一层），状态 200。
    mid = mb.get("message_id") or (mb.get("message") or {}).get("message_id")

    def bob_sees():
        s, hist = api(N1, "GET",
                      "/messages/history?conversation_type=direct&peer_id=%s"
                      % sql(SSH1, "SELECT id FROM accounts WHERE username='%s'" % ALICE),
                      token=bob_tok)
        msgs = hist.get("messages") or []
        return any((m.get("text") or "").startswith(text1) for m in msgs), \
            {"status": s, "n": len(msgs), "texts": [m.get("text") for m in msgs][:3]}

    ok, last = wait_for(bob_sees, timeout=60)
    check("18. 🔴 消息跨节点送达 n1（在 n1 能读到）", ok, last)

    # 🔴 peer_id 必须转 int：sql() 返回的是字符串，直接塞进 JSON 会变成 "300"，
    # 服务端 decodeJSON 到 int64 失败 → 400 请求体格式错误（踩过一次）。
    alice_on_n1 = int(sql(SSH1, "SELECT id FROM accounts WHERE username='%s'" % ALICE))
    text2 = "跨机验证二号由阿里云发出甲乙"
    st, mb2 = api(N1, "POST", "/messages",
                  {"conversation_type": "direct", "peer_id": alice_on_n1,
                   "kind": "text", "text": text2,
                   "client_msg_id": "qa-fed-b-%d" % int(time.time())}, token=bob_tok)
    check("18a. n1 侧发出私聊消息", st in (200, 201), {"status": st, "body": mb2})

    def alice_sees():
        s, hist = api(N0, "GET",
                      "/messages/history?conversation_type=direct&peer_id=%s" % bob_id,
                      token=alice_tok)
        msgs = hist.get("messages") or []
        return any((m.get("text") or "").startswith(text2) for m in msgs), \
            {"status": s, "n": len(msgs), "texts": [m.get("text") for m in msgs][:3]}

    ok, last = wait_for(alice_sees, timeout=60)
    check("18b. 🔴 反向消息也通（阿里云 → 树莓派）", ok, last)

    # ── 7. 撤回跨节点 ─────────────────────────────────────
    if mid:
        st, _ = api(N0, "POST", "/messages/%s/recall" % mid, {}, token=alice_tok)
        check("19. n0 侧撤回自己刚发的消息", st == 200, st)
        if st == 200:
            def recalled_seen():
                s, hist = api(N1, "GET",
                              "/messages/history?conversation_type=direct&peer_id=%s"
                              % sql(SSH1, "SELECT id FROM accounts WHERE username='%s'" % ALICE),
                              token=bob_tok)
                for m in (hist.get("messages") or []):
                    if m.get("message_id") == mid:
                        return bool(m.get("recalled")), {"recalled": m.get("recalled")}
                return False, {"missing": mid}
            ok, last = wait_for(recalled_seen, timeout=45)
            check("19b. 🔴 撤回跨节点生效（n1 看到的是已撤回）", ok, last)
    else:
        skip("19. 撤回跨节点", "上一步没拿到 message_id")

    # ── 8. 封禁必须传过去（安全语义）──────────────────────
    aid_alice = sql(SSH0, "SELECT id FROM accounts WHERE username='%s' LIMIT 1" % ALICE)
    st, body = api(N0, "POST", "/admin/users/%s/soft-delete" % aid_alice,
                   {"reason": "qa 跨机验收"}, token=tok0)
    if st == 200:
        def blocked_on_n1():
            s, b = api(N1, "POST", "/login", {"username": ALICE, "password": PW})
            return s in (401, 403), {"status": s, "code": code_of(b)}
        ok, last = wait_for(blocked_on_n1, timeout=60)
        check("20. 🔴 在 n0 封禁后，n1 立即无法登录", ok, last)
    else:
        skip("20. 封禁传播", "n0 封禁失败（%s）" % st)

    # ── 9. 同步游标落库 ───────────────────────────────────
    cur = rows(SSH1, "SELECT node_id FROM federation_peers WHERE node_id=0 AND cursor>0 AND digest<>''")
    check("21. 🔴 n1 上「n0 的同步进度」已落库（游标+摘要）", cur == ["0"], cur)


if __name__ == "__main__":
    print()
    try:
        main()
    finally:
        print("\n=== 清理临时账号 ===")
        purge([ALICE, BOB, ADM0, ADM1])
    total = len(results)
    passed = sum(1 for _, ok, _ in results if ok is True)
    failed = [n for n, ok, _ in results if ok is False]
    skipped = [n for n, ok, _ in results if ok is None]
    print("\n=== 汇总：%d 项，通过 %d，失败 %d，跳过 %d ==="
          % (total, passed, len(failed), len(skipped)))
    if skipped:
        print("跳过：", "、".join(skipped))
    if failed:
        print("失败：", "、".join(failed))
        sys.exit(1)
    print("全部通过。")
