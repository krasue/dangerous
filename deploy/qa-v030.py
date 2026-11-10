#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""群邀请跨节点验收（v0.30.0）：树莓派 n0 ↔ 阿里云 n1。

验的是一条完整的跨节点链路，而不是单个接口：

    归属节点(n0) 邀请一个住在 n1 的人 → 邀请行复制到 n1 → 他在 n1 接受 →
    归属节点写成员表 → 成员表复制回 n1 → 他能从 n1 发群消息且 n0 收得到

以及反向的那一半（v0.30.0 补的正是这个）：**住在 n1 的群成员在 n1 上发邀请**，
请求被转发给 n0 执行 —— 之前这个入口在镜像节点是被挡掉的。

设计上的三个刻意选择：

1. **不碰任何现成凭据。** 四个临时号全部「注册 + SQL 提权」，用完即删。
2. **不用固定 sleep 等同步。** 复制是异步的，固定等待要么白等、要么不够，
   而「不够」会被误判成「联动失败」。一律 `wait_for` 轮询。
3. **好友关系直接用 SQL 造。** 邀请的前置条件是「邀请人的好友」，
   而好友流程本身在 `qa-fed-cross.py` 里已经验过了 —— 这里再走一遍
   只是把一条已经通过的链路重复测一次，会让这条脚本慢一倍且更难定位。

用法：
    python3 deploy/qa-v030.py
环境变量（可选）：N0 / N1 / SSH0 / SSH1 覆盖入口与 ssh 目标。
"""
import base64
import json
import os
import subprocess
import sys
import time
import traceback
import urllib.error
import urllib.request

N0 = os.environ.get("N0", "https://<N0_PUBLIC_HOST>")
N1 = os.environ.get("N1", "https://<USER_DOMAIN>")
SSH0 = os.environ.get("SSH0", "pi")
SSH1 = os.environ.get("SSH1", "root@<N1_PUBLIC_IP>")

PW = "QaInvite2026!zz"
ALICE = "qa_i0_alice"      # n0，群主
BOB = "qa_i1_bob"          # n1，被邀请人 → 后来成为镜像侧的邀请人
CAROL = "qa_i0_carol"      # n0，本地被邀请人
DAVE = "qa_i1_dave"        # n1，被镜像侧邀请进来的人
ROOM = "跨节点邀请验证室"

results = []


def check(name, ok, detail=None):
    results.append((name, bool(ok), detail))
    print(("  ✓ " if ok else "  ✗ ") + name)
    if not ok and detail is not None:
        print("      明细：%r" % (detail,))


# ────────────────────────── 基础设施 ──────────────────────────

def sql(host, q):
    """在目标机上跑一段 SQL，返回 stdout（去首尾空白）。

    🔴 必须带 -v ON_ERROR_STOP=1：psql 从 stdin 读脚本时遇错不中断、退出码仍是 0，
       于是「清理没做掉」会静默通过，下一轮再注册就撞 409。
    """
    b64 = base64.b64encode(q.encode()).decode()
    if host == SSH0:
        remote = ('set -a; . ~/.config/dangerous/server.env; set +a; '
                  'echo %s | base64 -d | psql "$DANGEROUS_DB_DSN" -tAqf - -v ON_ERROR_STOP=1' % b64)
    else:
        remote = ('echo %s | base64 -d | su - postgres -c '
                  '"psql -d dangerous -tAqf - -v ON_ERROR_STOP=1"' % b64)
    p = subprocess.run(["ssh", "-o", "ConnectTimeout=20", host, remote],
                       capture_output=True, text=True, timeout=120)
    if p.returncode != 0:
        raise RuntimeError("SQL 失败(%s)：%s" % (host, p.stderr.strip()[:400]))
    return p.stdout.strip()


def _api_once(base, method, path, body, token, timeout):
    data = None
    headers = {}
    if body is not None:
        # 🔴 用 json.dumps 而不是手拼：手拼时布尔值会变成字符串 "true"。
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    if token:
        headers["Authorization"] = "Bearer " + token
    req = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            raw = r.read().decode() or "{}"
            return r.status, (json.loads(raw) if raw.strip() else {})
    except urllib.error.HTTPError as e:
        raw = e.read().decode()
        try:
            return e.code, json.loads(raw)
        except Exception:
            return e.code, {"raw": raw[:300]}
    except Exception as e:  # 网络级失败
        return 0, {"err": str(e)[:200]}


def api(base, method, path, body=None, token=None, timeout=40):
    """只在网络级失败（status==0）时重试；4xx/5xx 一律不重试，那是真结果。"""
    backoff = (2, 3, 5)
    last = (0, {})
    for i in range(len(backoff) + 1):
        st, out = _api_once(base, method, path, body, token, timeout)
        last = (st, out)
        if st != 0:
            return st, out
        if i < len(backoff):
            time.sleep(backoff[i])
    return last


def wait_for(fn, timeout=240, step=5):
    """轮询直到 fn() 返回真值。返回 (是否成功, 最后一次的值)。"""
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        try:
            last = fn()
            if last:
                return True, last
        except Exception:
            pass
        time.sleep(step)
    return False, last


def register(base, username):
    return api(base, "POST", "/api/v1/register", {
        "username": username, "password": PW,
        "phone": "139000003%02d" % (abs(hash(username)) % 90 + 10),
        "apply_note": "跨节点群邀请验收用临时号",
    })


def approve(host, username):
    """审批通过。不走管理接口：临时号没有口令可复用，走 SQL 最干净。"""
    sql(host, """
        UPDATE accounts SET account_status='active', approved_at=now(),
               approved_by=NULL, must_change_password=false, updated_at=now()
         WHERE username='%s' AND deleted_at IS NULL;
    """ % username)


def login(base, username):
    st, body = api(base, "POST", "/api/v1/login", {"username": username, "password": PW})
    if st != 200:
        raise RuntimeError("登录失败 %s@%s：%s %r" % (username, base, st, body))
    return body["token"]


LAST_INBOX = {}


def invite_room_id(item):
    """从一条邀请里取房间号。

    🔴 接口返回的是**嵌套结构**：`{id, room: {id, name, ...}, inviter, ...}`。
       按扁平的 `room_id` 取会永远拿到 None，于是「邀请明明在列表里」
       也被判成「没有邀请」—— 失败现象与真丢数据一模一样。
       这是本项目第四次栽在「取错字段名」上，所以留在这里当提醒。
    """
    room = (item or {}).get("room") or {}
    try:
        return int(room.get("id") or 0)
    except (TypeError, ValueError):
        return 0


def inbox(base, token):
    """收件箱。失败时把最后响应留下来，供断言明细使用。"""
    st, body = api(base, "GET", "/api/v1/room-invitations?box=inbox", token=token)
    LAST_INBOX["status"] = st
    LAST_INBOX["body"] = body
    if st != 200:
        return None, (st, body)
    # 🔴 字段名是 `invitations`：取错成 `items` 会静默拿到空列表，
    #    于是「邀请明明在库里」也会被判成没送达 —— 失败现象与真故障一模一样。
    items = body.get("invitations") if isinstance(body, dict) else None
    return (items or []), (st, body)


def purge(usernames, room_names):
    """把临时号与临时群彻底删掉。"""
    names = ",".join("'%s'" % n for n in usernames)
    rnames = ",".join("'%s'" % r for r in room_names)
    for host in (SSH0, SSH1):
        rooms = sql(host, "SELECT COALESCE(string_agg(id::text,','),'') FROM rooms WHERE name IN (%s);" % rnames)
        if rooms:
            sql(host, """
                DELETE FROM message_deliveries WHERE message_id IN
                    (SELECT id FROM messages WHERE room_id IN ({r}));
                DELETE FROM federation_outbox WHERE message_id IN
                    (SELECT message_id FROM messages WHERE room_id IN ({r}));
                -- 🔴 message_mentions.message_id 是 **text**（存的是 msg_xxx 串），
                --    而 messages.id 是 bigint —— 写 `IN (SELECT id ...)` 会报
                --    `operator does not exist: text = bigint`，整段清理静默失败。
                DELETE FROM message_mentions WHERE message_id IN
                    (SELECT message_id FROM messages WHERE room_id IN ({r}));
                DELETE FROM messages WHERE room_id IN ({r});
                DELETE FROM room_invitations WHERE room_id IN ({r});
                DELETE FROM room_members WHERE room_id IN ({r});
                DELETE FROM rooms WHERE id IN ({r});
            """.format(r=rooms))
        ids = sql(host, "SELECT COALESCE(string_agg(id::text,','),'') FROM accounts WHERE username IN (%s);" % names)
        if not ids:
            continue
        sql(host, """
            UPDATE accounts SET approved_by=NULL WHERE approved_by IN ({i});
            DELETE FROM admin_audit WHERE admin_id IN ({i});
            UPDATE admin_audit SET target_id=NULL WHERE target_id IN ({i});
            DELETE FROM message_deliveries WHERE account_id IN ({i})
                OR message_id IN (SELECT id FROM messages WHERE sender_id IN ({i}) OR peer_id IN ({i}));
            DELETE FROM federation_outbox WHERE message_id IN
                (SELECT message_id FROM messages WHERE sender_id IN ({i}) OR peer_id IN ({i}));
            -- 同上：这一张表存的是 msg_xxx 串，不是 messages.id。
            DELETE FROM message_mentions WHERE account_id IN ({i});
            DELETE FROM messages WHERE sender_id IN ({i}) OR peer_id IN ({i});
            DELETE FROM friendships WHERE owner_id IN ({i}) OR friend_id IN ({i});
            DELETE FROM room_invitations WHERE inviter_id IN ({i}) OR invitee_id IN ({i});
            DELETE FROM room_members WHERE account_id IN ({i});
            DELETE FROM conversation_prefs WHERE account_id IN ({i});
            DELETE FROM sessions WHERE account_id IN ({i});
            DELETE FROM devices WHERE account_id IN ({i});
            DELETE FROM accounts WHERE id IN ({i});
        """.format(i=ids))


def befriend(host, a_id, b_id):
    """在 n0 上造一条双向好友关系（邀请的前置条件是「邀请人的好友」）。"""
    sql(host, """
        INSERT INTO friendships (owner_id, friend_id, status, created_at)
        VALUES (%d, %d, 'active', now()), (%d, %d, 'active', now())
        ON CONFLICT DO NOTHING;
    """ % (a_id, b_id, b_id, a_id))


# ────────────────────────── 主流程 ──────────────────────────

def main():
    print("=== 群邀请跨节点验收（转发 + 复制）===")
    print("n0=%s\nn1=%s\n" % (N0, N1))

    ok0, (s0, b0) = wait_for(lambda: (lambda r: r if r[0] == 200 else None)(
        _api_once(N0, "GET", "/healthz", None, None, 20)), timeout=90)
    ok1, (s1, b1) = wait_for(lambda: (lambda r: r if r[0] == 200 else None)(
        _api_once(N1, "GET", "/healthz", None, None, 20)), timeout=90)
    v0 = b0.get("version") if isinstance(b0, dict) else None
    v1 = b1.get("version") if isinstance(b1, dict) else None
    check("0. 两个节点都在线", ok0 and ok1, (s0, s1))
    # 只比「两边是否一致」，不写死版本号（写死的断言在下一个 patch 版必然报红）。
    check("0b. 两边版本一致（不一致则下面的结果不可信）", bool(v0) and v0 == v1, (v0, v1))

    print("\n-- 准备：清掉上一轮的残留 --")
    purge([ALICE, BOB, CAROL, DAVE], [ROOM])
    print("  已清空")

    # 1. 四个号分住两台机器
    st, b = register(N0, ALICE)
    check("1. 在 n0 注册 alice（群主）", st in (200, 201), (st, b))
    st, b = register(N0, CAROL)
    check("1b. 在 n0 注册 carol（本地被邀请人）", st in (200, 201), (st, b))
    st, b = register(N1, BOB)
    check("1c. 在 n1 注册 bob（远端被邀请人）", st in (200, 201), (st, b))
    st, b = register(N1, DAVE)
    check("1d. 在 n1 注册 dave（等着被镜像侧邀请）", st in (200, 201), (st, b))
    for host, name in ((SSH0, ALICE), (SSH0, CAROL), (SSH1, BOB), (SSH1, DAVE)):
        approve(host, name)

    alice_id = int(sql(SSH0, "SELECT id FROM accounts WHERE username='%s';" % ALICE))
    bob_id = int(sql(SSH1, "SELECT id FROM accounts WHERE username='%s';" % BOB))
    carol_id = int(sql(SSH0, "SELECT id FROM accounts WHERE username='%s';" % CAROL))
    dave_id = int(sql(SSH1, "SELECT id FROM accounts WHERE username='%s';" % DAVE))
    check("2. 两端账号 id 落在不同号段（0 是合法节点号，不能当「未初始化」）",
          alice_id < (1 << 43) <= bob_id, (alice_id, bob_id))

    ta = login(N0, ALICE)
    tc = login(N0, CAROL)
    tb = login(N1, BOB)
    td = login(N1, DAVE)
    check("3. 四个号都能登录", bool(ta and tc and tb and td))

    # 4. 建群（在 n0，归属 n0）
    st, b = api(N0, "POST", "/api/v1/rooms", {"name": ROOM}, token=ta)
    rid = int(b.get("id") or 0) if isinstance(b, dict) else 0
    if not rid:
        rid = int(sql(SSH0, "SELECT id FROM rooms WHERE name='%s' ORDER BY id DESC LIMIT 1;" % ROOM) or 0)
    check("4. alice 在 n0 建群", st in (200, 201) and rid > 0, (st, b))
    home0 = sql(SSH0, "SELECT home_node FROM rooms WHERE id=%d;" % rid)
    check("4b. 群的归属节点是 n0", home0 == "0", home0)

    # 4c. 等远端账号同步到 n0（friendships / room_invitations 的外键都指向 accounts）。
    #     不等的话 INSERT 会撞 23503，而失败与否取决于同步恰好跑到哪一轮 ——
    #     "有时过有时不过"的脚本比没有脚本更糟，它会训练人忽略红色。
    def peers_on_n0():
        n = sql(SSH0, "SELECT count(*) FROM accounts WHERE id IN (%d,%d);" % (bob_id, dave_id))
        return n == "2"

    ok, _ = wait_for(peers_on_n0, timeout=300)
    check("4c. 远端账号已同步到 n0（否则邀请的外键会失败）", ok)

    # 5. 好友关系：邀请的前置条件是「邀请人的好友」。
    befriend(SSH0, alice_id, bob_id)
    befriend(SSH0, alice_id, carol_id)
    befriend(SSH0, bob_id, dave_id)
    check("5. 好友关系已就位（alice-bob / alice-carol / bob-dave）", True)

    # 6. 本地被邀请人：alice 在 n0 邀请 carol
    st, b = api(N0, "POST", "/api/v1/rooms/%d/invitations" % rid,
                {"invitee_ids": [carol_id]}, token=ta)
    check("6. alice 在 n0 邀请本地成员 carol", st == 200, (st, b))
    items, _ = inbox(N0, tc)
    check("6b. carol 在 n0 的收件箱里看到了邀请",
          bool(items) and any(invite_room_id(i) == rid for i in items), LAST_INBOX)

    # 7. 远端被邀请人：alice 在 n0 邀请住在 n1 的 bob
    st, b = api(N0, "POST", "/api/v1/rooms/%d/invitations" % rid,
                {"invitee_ids": [bob_id]}, token=ta)
    check("7. alice 在 n0 邀请住在 n1 的 bob", st == 200, (st, b))

    # 8. 🔴 邀请行复制到 n1（这是「被邀请人能在自己机器上看到邀请」的全部前提）
    def bob_sees_invite():
        items, _ = inbox(N1, tb)
        if not items:
            return None
        for i in items:
            if invite_room_id(i) == rid:
                return i
        return None

    ok, got = wait_for(bob_sees_invite, timeout=180)
    check("8. 🔴 邀请已复制到 n1（bob 在阿里云看得到）", ok, LAST_INBOX if not ok else None)
    bob_inv_id = int((got or {}).get("id") or 0) if ok else 0

    # 9. 🔴 bob 在 n1 接受 —— 这一步必须被转发给 n0 执行
    st, b = api(N1, "POST", "/api/v1/room-invitations/%d/accept" % bob_inv_id, {}, token=tb)
    check("9. 🔴 bob 在 n1 接受邀请（请求转发给归属节点）", st == 200, (st, b))

    # 10. 归属节点上的成员表已经变了（这是权威结果）
    inside = sql(SSH0, "SELECT count(*) FROM room_members WHERE room_id=%d AND account_id=%d AND left_at IS NULL;"
                 % (rid, bob_id))
    check("10. bob 已成为 n0 上的群成员", inside == "1", inside)

    # 11. 成员表复制回 n1（bob 在自己那台机器上也该看到自己是成员）
    def bob_is_member_on_n1():
        st, b = api(N1, "GET", "/api/v1/rooms/%d" % rid, token=tb)
        if st != 200 or not isinstance(b, dict):
            return None
        ids = [str(m.get("user", {}).get("id")) for m in (b.get("members") or [])]
        return True if str(bob_id) in ids else None

    ok, _ = wait_for(bob_is_member_on_n1, timeout=180)
    check("11. 成员表已复制回 n1（bob 在阿里云看到自己在群里）", ok)

    # 12. 端到端：bob 从 n1 发群消息，alice 在 n0 收得到
    #     🔴 正文不带数字：长数字串会被敏感词替换成 ***，红的是断言不是功能。
    text1 = "镜像侧成员发出的群消息甲乙丙"
    st, b = api(N1, "POST", "/api/v1/messages", {
        "client_msg_id": "qa-v030-b-%d" % int(time.time()),
        "conversation_type": "room", "room_id": rid, "kind": "text", "text": text1,
    }, token=tb)
    check("12. bob 从 n1 发出一条群消息", st == 200, (st, b))

    def alice_sees(txt):
        st, body = api(N0, "GET",
                       "/api/v1/messages/history?conversation_type=room&room_id=%d&limit=50" % rid,
                       token=ta)
        if st != 200 or not isinstance(body, dict):
            return None
        for it in (body.get("messages") or []):
            if (it.get("text") or "").startswith(txt):
                return it
        return None

    ok, seen = wait_for(lambda: alice_sees(text1), timeout=120)
    check("12b. 🔴 alice 在 n0 收到这条消息（新成员立刻可用）", ok, seen)

    # 13. 🔴 反向：**住在镜像节点的群成员在镜像上发邀请**
    #     这是 v0.30.0 补的那一半 —— 之前这个入口在镜像节点是被挡掉的。
    st, b = api(N1, "POST", "/api/v1/rooms/%d/invitations" % rid,
                {"invitee_ids": [dave_id]}, token=tb)
    forwarded = isinstance(b, dict) and b.get("forwarded_to") is not None
    check("13. 🔴 bob 在镜像节点 n1 发出邀请（被转发给归属节点）",
          st == 200 and forwarded, (st, b))

    # 14. dave 在自己的机器上看得到
    def dave_sees():
        items, _ = inbox(N1, td)
        if not items:
            return None
        for i in items:
            if invite_room_id(i) == rid:
                return i
        return None

    ok, got = wait_for(dave_sees, timeout=180)
    check("14. dave 在 n1 看到邀请（镜像侧发出的邀请同样会复制回来）", ok, LAST_INBOX if not ok else None)
    dave_inv_id = int((got or {}).get("id") or 0) if ok else 0

    st, b = api(N1, "POST", "/api/v1/room-invitations/%d/accept" % dave_inv_id, {}, token=td)
    check("14b. dave 在 n1 接受", st == 200, (st, b))
    inside = sql(SSH0, "SELECT count(*) FROM room_members WHERE room_id=%d AND account_id=%d AND left_at IS NULL;"
                 % (rid, dave_id))
    check("14c. dave 已成为 n0 上的群成员", inside == "1", inside)

    # 15. 接受之后，镜像上那份待处理副本必须立刻消失
    #     （否则用户会看到「已接受」但邀请还在列表里，还能再点一次）
    def bob_inbox_clean():
        items, _ = inbox(N1, tb)
        if items is None:
            return None
        return True if not any(invite_room_id(i) == rid for i in items) else None

    ok, _ = wait_for(bob_inbox_clean, timeout=120, step=3)
    check("15. 处理过的邀请已从镜像收件箱消失", ok, LAST_INBOX)

    # 16. 邀请的归属节点必须等于房间的归属节点（两台各查一次）
    h0 = sql(SSH0, "SELECT DISTINCT home_node FROM room_invitations WHERE room_id=%d;" % rid)
    h1 = sql(SSH1, "SELECT DISTINCT home_node FROM room_invitations WHERE room_id=%d;" % rid)
    check("16. 邀请归属与房间归属一致（两台都是 0）",
          h0 in ("0", "") and h1 in ("0", ""), (h0, h1))

    # 17. 🔴 未签名的联邦邀请请求必须被拒 —— 这条端点会写库，
    #     一旦它意外变成匿名的，任何人都能往别人的群里塞邀请。
    st, b = api(N0, "POST", "/api/v1/federation/room-invite",
                {"room_id": rid, "inviter_id": alice_id, "invitee_ids": [bob_id]})
    check("17. 🔴 未签名的 federated 邀请被拒（端点没有意外变成匿名）", st in (401, 403), (st, b))

    # 18. 出站队列没有卡住的活
    stuck = sql(SSH0, "SELECT count(*) FROM federation_outbox WHERE done_at IS NULL AND message_id LIKE 'msg_%';")
    check("18. n0 的出站队列没有积压", stuck in ("0", ""), stuck)

    print("\n-- 清理 --")
    purge([ALICE, BOB, CAROL, DAVE], [ROOM])
    print("  已清空")


if __name__ == "__main__":
    # 🔴 异常与汇总要分开报：把 sys.exit 写在 finally 里会把真实异常吞掉。
    err = None
    try:
        main()
    except Exception as e:
        traceback.print_exc()
        err = e
    total = len(results)
    passed = sum(1 for _, ok, _ in results if ok)
    failed = [n for n, ok, _ in results if not ok]
    print("\n=== 汇总：%d 项，通过 %d，失败 %d ===" % (total, passed, len(failed)))
    if failed:
        for n in failed:
            print("  失败：" + n)
        sys.exit(1)
    if err is not None:
        print("  中断：%s" % err)
        sys.exit(2)
    print("全部通过。")
