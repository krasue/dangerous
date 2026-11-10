#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""群消息跨节点验收：树莓派 n0 ↔ 阿里云 n1。

v0.29.0 引入「群消息跨节点扇出 + 镜像节点只读」，此后每个版本都该跑一遍。

验的是「群里有一个成员在另一台机器上」这件事，端到端：
    alice(n0) 建群 → 把 bob(n1) 拉进来 → 房间复制到 n1 →
    alice 在 n0 发一条群消息 → bob 在 n1 收得到 →
    bob 在 n1 回一条 → alice 在 n0 收得到 →
    n1 上改这个群的资料必须被拒（镜像只读）。

与 qa-fed-cross.py 的分工：那个验账号目录 / 好友 / 私聊 / 封禁这些"跨节点能不能用"，
这个只验群消息这一条链路，跑得快（约 2 分钟），改完扇出逻辑就该跑它。

用法：
    python3 deploy/qa-v029.py
环境变量（可选）：N0 / N1 / SSH0 / SSH1 覆盖入口与 ssh 目标。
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
N1 = os.environ.get("N1", "https://<USER_DOMAIN>")
SSH0 = os.environ.get("SSH0", "pi")
SSH1 = os.environ.get("SSH1", "root@<N1_PUBLIC_IP>")

PW = "QaGroup2026!zz"
ALICE = "qa_g0_alice"          # 在 n0 注册，群主
BOB = "qa_g1_bob"              # 在 n1 注册，跨节点成员
ADM1 = "qa_g1_adm"            # 在 n1 注册并提权，用来验"镜像只读"
ROOM = "跨节点群验证室"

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
        remote = ('echo %s | base64 -d | sudo -u postgres psql -d dangerous '
                  '-tAqf - -v ON_ERROR_STOP=1' % b64)
    p = subprocess.run(["ssh", "-o", "ConnectTimeout=15", host, remote],
                       capture_output=True, text=True, timeout=120)
    if p.returncode != 0:
        raise RuntimeError("SQL 失败(%s)：%s" % (host, (p.stderr or "").strip()[:300]))
    return (p.stdout or "").strip()


def _api_once(base, method, path, body, token, timeout):
    data = None
    headers = {}
    if body is not None:
        # 🔴 用 json.dumps 而不是手拼：手拼时布尔值会变成字符串 "true"，
        #    服务端解不出来直接 400，而错误信息是「请求体格式错误」。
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


def wait_for(fn, timeout=150, step=5):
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
        "phone": "139000002%02d" % (abs(hash(username)) % 90 + 10),
        "apply_note": "跨节点群验证用临时号",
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


LAST_HISTORY = {}


def history(base, token, room_id, limit=50):
    st, body = api(base, "GET",
                   "/api/v1/messages/history?conversation_type=room&room_id=%d&limit=%d"
                   % (room_id, limit), token=token)
    # 失败时把最后一次响应留在这里：轮询超时的现象是"等不到"，
    # 而真正有用的信息是"到底回了 403 还是 200 但没这条消息"，两者要查的地方完全不同。
    LAST_HISTORY["status"] = st
    LAST_HISTORY["body"] = body
    if st != 200:
        return None, (st, body)
    # 🔴 历史接口的字段是 `messages`，不是 `items`。按 `items` 取会静默拿到空列表，
    #    于是「消息明明在库里」也会被判成没送达 —— 失败现象与真丢消息完全一样。
    if isinstance(body, dict):
        items = body.get("messages")
        if items is None:
            items = body.get("items") or []
    else:
        items = body or []
    return items, (st, body)


# ────────────────────────── 清理 ──────────────────────────

def purge(usernames, room_names):
    """把临时号与临时群彻底删掉。

    🔴 不能只 DELETE FROM accounts：多张表的外键是 NO ACTION（messages.sender_id 等），
       删不掉会报 23503，而 psql 不加 ON_ERROR_STOP 时连退出码都是 0。
    🔴 message_deliveries.message_id 是 **bigint 自增 id**，不是对外的 msg_xxx 串；
       federation_outbox.message_id 才是串。这两个混用会得到
       「operator does not exist: bigint = text」，而这类错误只有真跑才看得见。
    """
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
                DELETE FROM message_mentions WHERE message_id IN
                    (SELECT message_id FROM messages WHERE room_id IN ({r}));
                DELETE FROM messages WHERE room_id IN ({r});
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
            DELETE FROM message_mentions WHERE account_id IN ({i});
            DELETE FROM messages WHERE sender_id IN ({i}) OR peer_id IN ({i});
            DELETE FROM moment_comments WHERE author_id IN ({i});
            DELETE FROM moment_likes WHERE account_id IN ({i});
            DELETE FROM moments WHERE author_id IN ({i});
            DELETE FROM friendships WHERE owner_id IN ({i}) OR friend_id IN ({i});
            DELETE FROM room_invitations WHERE inviter_id IN ({i}) OR invitee_id IN ({i});
            DELETE FROM room_members WHERE account_id IN ({i});
            DELETE FROM conversation_prefs WHERE account_id IN ({i});
            DELETE FROM sessions WHERE account_id IN ({i});
            DELETE FROM devices WHERE account_id IN ({i});
            DELETE FROM accounts WHERE id IN ({i});
        """.format(i=ids))


# ────────────────────────── 主流程 ──────────────────────────

def main():
    print("=== 群消息跨节点验收（扇出 + 镜像只读）===")
    print("n0=%s\nn1=%s\n" % (N0, N1))

    # 0. 两台都在线且版本一致 —— 版本不一致时下面每条断言的结果都不可信。
    ok0, (s0, b0) = wait_for(lambda: (lambda r: r if r[0] == 200 else None)(
        _api_once(N0, "GET", "/healthz", None, None, 20)), timeout=90)
    ok1, (s1, b1) = wait_for(lambda: (lambda r: r if r[0] == 200 else None)(
        _api_once(N1, "GET", "/healthz", None, None, 20)), timeout=90)
    v0 = b0.get("version") if isinstance(b0, dict) else None
    v1 = b1.get("version") if isinstance(b1, dict) else None
    check("0. 两个节点都在线", ok0 and ok1, (s0, s1))
    # 🔴 这里只比「两边是否一致」，不写死版本号：写死的话每次发版都得改脚本，
    #    而忘了改就会在功能全好的时候报红 —— 一条永远红的断言等于没有断言。
    check("0b. 两边版本一致（不一致则下面的结果不可信）",
          bool(v0) and v0 == v1, (v0, v1))

    print("\n-- 准备：清掉上一轮的残留 --")
    purge([ALICE, BOB, ADM1], [ROOM])
    print("  已清空")

    # 1. 两个号分别落在两台机器上
    st, b = register(N0, ALICE)
    check("1. 在 n0 注册 alice", st in (200, 201), (st, b))
    st, b = register(N1, BOB)
    check("1b. 在 n1 注册 bob", st in (200, 201), (st, b))
    st, b = register(N1, ADM1)
    check("1c. 在 n1 注册 adm", st in (200, 201), (st, b))
    approve(SSH0, ALICE)
    approve(SSH1, BOB)
    # adm 先批准再提权：只改 role 不改 account_status 的话，登录照样是 403 pending，
    # 而报错信息会把人引向「权限没生效」这个完全错误的方向。
    approve(SSH1, ADM1)
    sql(SSH1, "UPDATE accounts SET role='admin', is_admin=true WHERE username='%s';" % ADM1)

    alice_id = int(sql(SSH0, "SELECT id FROM accounts WHERE username='%s';" % ALICE))
    bob_id = int(sql(SSH1, "SELECT id FROM accounts WHERE username='%s';" % BOB))
    check("2. 两个账号的 id 落在不同号段（bob 的 id 带 n1 前缀）",
          bob_id >= (1 << 43) > alice_id, (alice_id, bob_id))

    ta = login(N0, ALICE)
    tb = login(N1, BOB)
    tadm = login(N1, ADM1)
    check("3. 三个号都能登录", bool(ta and tb and tadm))

    # 4. 建群（在 n0，归属 n0）
    st, b = api(N0, "POST", "/api/v1/rooms", {"name": ROOM}, token=ta)
    rid = int(b.get("id") or 0) if isinstance(b, dict) else 0
    if not rid:
        rid = int(sql(SSH0, "SELECT id FROM rooms WHERE name='%s' ORDER BY id DESC LIMIT 1;" % ROOM) or 0)
    check("4. alice 在 n0 建群", st in (200, 201) and rid > 0, (st, b))
    home0 = sql(SSH0, "SELECT home_node FROM rooms WHERE id=%d;" % rid)
    check("4b. 群的归属节点是 n0（home_node=0，🔴 0 是合法节点号）", home0 == "0", home0)

    # 4c. 等 bob 的账号同步到 n0。
    #     不等的话 room_members 的 INSERT 会撞外键（account_id 不在 accounts 里），
    #     而失败与否取决于目录同步恰好跑到哪一轮 —— 这种"有时过有时不过"的脚本
    #     比没有脚本更糟：它会训练人忽略红色。
    def bob_on_n0():
        return sql(SSH0, "SELECT count(*) FROM accounts WHERE id=%d;" % bob_id) == "1"

    ok, _ = wait_for(bob_on_n0, timeout=240)
    check("4c. bob 已同步到 n0（否则跨节点成员只是本地一厢情愿）", ok)

    # 5. 把 bob 加进来。用 SQL 而不是邀请接口：邀请要 bob 登录到 n0 去点接受，
    #    那是另一件事（群邀请跨节点还没做），不该混进这条链路的验收里。
    sql(SSH0, """
        INSERT INTO room_members (room_id, account_id, role, joined_at)
        VALUES (%d, %d, 'member', now())
        ON CONFLICT (room_id, account_id) DO UPDATE SET left_at=NULL;
    """ % (rid, bob_id))

    # 6. 等房间复制到 n1：判据是 bob 在 n1 上能看到这个群（成员表一起过去才有意义）
    def room_on_n1():
        st, b = api(N1, "GET", "/api/v1/rooms/%d" % rid, token=tb)
        return rid if st == 200 and isinstance(b, dict) and b.get("id") == rid else None

    ok, _ = wait_for(room_on_n1, timeout=180)
    check("5. 群与成员表已复制到 n1（bob 在 n1 上能看到它）", ok)

    # 7. alice 在 n0 发群消息
    # 🔴 正文不带数字：长数字串会被敏感词替换成 ***，红的是断言不是功能。
    text1 = "跨节点群消息由树莓派发出甲乙"
    st, b = api(N0, "POST", "/api/v1/messages", {
        "client_msg_id": "qa-v029-a-%d" % int(time.time()),
        "conversation_type": "room", "room_id": rid,
        "kind": "text", "text": text1,
    }, token=ta)
    mid1 = b.get("message_id") if isinstance(b, dict) else None
    check("6. alice 在 n0 发送群消息", st == 200 and bool(mid1), (st, b))

    # 8. bob 在 n1 收得到
    def bob_sees(txt):
        items, _ = history(N1, tb, rid)
        if not items:
            return None
        for it in items:
            if (it.get("text") or "").startswith(txt):
                return it
        return None

    ok, hit = wait_for(lambda: bob_sees(text1), timeout=180)
    check("7. 🔴 群消息跨节点送达 n1（bob 在阿里云看得到）", ok,
          hit if ok else LAST_HISTORY)

    if ok and hit:
        row = sql(SSH1, """SELECT conversation_type||'|'||COALESCE(room_id::text,'-')||'|'||
                                  COALESCE(origin_node::text,'-')||'|'||
                                  COALESCE(peer_id::text,'-')
                             FROM messages WHERE message_id='%s';""" % hit.get("message_id"))
        check("7b. 落库形状正确（room / room_id 有值 / 来源 n0 / peer_id 为 NULL）",
              row == "room|%d|0|-" % rid, row)

    # 9. 反向：bob 在 n1 发言，alice 在 n0 收得到
    text2 = "跨节点群消息由阿里云回传丙丁"
    st, b = api(N1, "POST", "/api/v1/messages", {
        "client_msg_id": "qa-v029-b-%d" % int(time.time()),
        "conversation_type": "room", "room_id": rid,
        "kind": "text", "text": text2,
    }, token=tb)
    check("8. bob 在 n1 发送群消息", st == 200, (st, b))

    def alice_sees(txt):
        items, _ = history(N0, ta, rid)
        for it in (items or []):
            if (it.get("text") or "").startswith(txt):
                return it
        return None

    ok, hit = wait_for(lambda: alice_sees(text2), timeout=180)
    check("8b. 🔴 反向群消息也通（阿里云 → 树莓派）", ok,
          hit if ok else LAST_HISTORY)

    # 10. 镜像节点只读：n1 上改这个群的资料必须被拒
    st, b = api(N1, "PATCH", "/api/v1/rooms/%d" % rid,
                {"description": "在镜像节点上改的，不该生效"}, token=tadm)
    code = (b.get("error") or {}).get("code") if isinstance(b, dict) else None
    check("9. 🔴 在 n1 改群资料被拒（403 room_not_home）",
          st == 403 and code == "room_not_home", (st, b))

    # 11. 归属节点上同样操作应当成功 —— 否则"只读"可能只是"谁都改不了"
    st, b = api(N0, "PATCH", "/api/v1/rooms/%d" % rid,
                {"description": "归属节点改的说明"}, token=ta)
    desc = sql(SSH0, "SELECT description FROM rooms WHERE id=%d;" % rid)
    check("9b. 同一操作在归属节点 n0 上成功（证明只读不是「谁都改不了」）",
          st == 200 and desc == "归属节点改的说明", (st, b, desc))

    # 12. 出站队列没有卡住的活
    # 轮询而不是立刻断言：投递本来就是异步的（worker 每轮抓一批、失败了退避），
    # 而 v0.32.0 起每条消息要扇给所有邻居，队列长度比以前大。当场取一次
    # 必然偶发红 —— 一条「刚发出去 200 毫秒」的消息这时还在队列里等派发。
    stuck = "?"
    for _ in range(20):
        stuck = sql(SSH0, "SELECT count(*) FROM federation_outbox WHERE done_at IS NULL AND message_id LIKE 'msg_%';")
        if stuck in ("0", ""):
            break
        time.sleep(3)
    check("10. n0 的出站队列没有积压（群消息已全部投递完）", stuck in ("0", ""), stuck)

    print("\n-- 清理 --")
    purge([ALICE, BOB, ADM1], [ROOM])
    print("  已清空")


if __name__ == "__main__":
    # 🔴 异常与汇总要分开报：把 sys.exit 写在 finally 里会把真实异常吞掉，
    #    只剩一句「N 项失败」，而失败原因恰恰在异常里（例如登录 403 的 body）。
    err = None
    try:
        main()
    except Exception as e:  # noqa: BLE001
        import traceback
        traceback.print_exc()
        err = e

    passed = sum(1 for _, ok, _ in results if ok)
    failed = [n for n, ok, _ in results if not ok]
    print("\n=== 汇总：%d 项，通过 %d，失败 %d%s ===" %
          (len(results), passed, len(failed), "，中断" if err else ""))
    if failed:
        for n in failed:
            print("  失败：%s" % n)
    if err:
        print("  中断原因：%s" % err)
    if failed or err:
        sys.exit(1)
    print("全部通过。")
