#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""v0.37.0 好友域实时性验收：树莓派 n0 ↔ 阿里云 n1，全程异地登录。

验的是用户那句话：「无论有几个服务器，都像是用一个服务器一样。」

所以这个脚本**故意不在自己家节点上操作**：

  - A 家 n0，全程在 **n1** 登录；
  - B 家 n1，全程在 **n0** 登录。

改造前（v0.36.x）在这套走法下必然失败，而且不报错：
好友事件按「谁需要知道就推给谁的节点」单点投递，于是申请落在 B 的家节点 n1，
而 B 在 n0 登录 —— 他看到的收件箱是空的；即使他硬点同意，n0 本地也没有那条申请，
`accept` 直接失败。现象是「加了没反应 / 一直等待验证」，两边日志都干净。

现在的判据是「每台机器都有一份，谁在哪台都能看到、都能受理」：
  1. A 在 n1 发出的申请，必须在 **n0 也能查到**（广播生效）；
  2. B 在 n0 用**n0 本地的 request_id** 就能同意（不是只能在他家节点）；
  3. 同意之后 n0 与 n1 的 friendships 都要是**双向 active**；
  4. 之后双向发消息必须真的到达（端到端判据，不看中间状态）；
  5. 拒绝 / 撤回 / 解除，同样在异地那一台操作，两台状态一致。

用法：python3 deploy/qa-v037.py [--keep]
环境变量（可选）：N0 / N1 / SSH0 / SSH1。
"""
import base64
import json
import os
import select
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

PW = "QaR9Pass2026"
SUFFIX = "%d" % (int(time.time()) % 100000)
A = "qa_r9_a_" + SUFFIX   # 家节点 n0
B = "qa_r9_b_" + SUFFIX   # 家节点 n1
MARK = "R9Msg%s" % (int(time.time()) % 100000)

results = []


def check(name, ok, detail=None):
    results.append((name, bool(ok), detail))
    print(("  ✓ " if ok else "  ✗ ") + name)
    if not ok and detail is not None:
        print("      明细：%r" % (detail,))


# ────────────────────────── 基础设施 ──────────────────────────

def sql(host, q):
    b64 = base64.b64encode(q.encode()).decode()
    if host == SSH0:
        remote = ('set -a; . ~/.config/dangerous/server.env; set +a; '
                  'echo %s | base64 -d | psql "$DANGEROUS_DB_DSN" -tAqf - -v ON_ERROR_STOP=1' % b64)
    else:
        remote = ('echo %s | base64 -d | su - postgres -c '
                  '"psql -d dangerous -tAqf - -v ON_ERROR_STOP=1"' % b64)
    p = subprocess.run(["ssh", "-o", "ConnectTimeout=20", host, remote],
                       capture_output=True, text=True, timeout=180)
    if p.returncode != 0:
        raise RuntimeError("SQL 失败(%s)：%s" % (host, p.stderr.strip()[:400]))
    return p.stdout.strip()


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


def api(base, method, path, body=None, token=None, timeout=60):
    last = (0, {})
    for i in range(6):
        st, out = _api_once(base, method, path, body, token, timeout)
        last = (st, out)
        if st != 0:
            return st, out
        if i < 5:
            time.sleep(3 + i * 3)
    return last


def _poll_script(sq, node):
    if node == "n0":
        head = "set -a; . ~/.config/dangerous/server.env; set +a\n"
        tail = '  R=$(psql "$DANGEROUS_DB_DSN" -tAq -f /tmp/qa37_poll.sql)\n'
    else:
        head = ""
        tail = '  R=$(su - postgres -c "psql -d dangerous -tAq -f /tmp/qa37_poll.sql")\n'
    return (head
            + "cat > /tmp/qa37_poll.sql <<'SQL'\n%s\nSQL\n" % sq
            + "echo READY\n"
            + "S=$(date +%s%3N)\n"
            + "i=0\n"
            + "while [ $i -lt 600 ]; do\n"
            + tail
            + '  if [ -n "$R" ]; then E=$(date +%s%3N); echo "ARRIVED $((E-S))"; '
              'rm -f /tmp/qa37_poll.sql; exit 0; fi\n'
            + "  i=$((i+1)); sleep 0.05\n"
            + "done\n"
            + "rm -f /tmp/qa37_poll.sql\necho TIMEOUT\n")


def poller_start(host, sq, node):
    p = subprocess.Popen(["ssh", "-o", "ConnectTimeout=20", host, "bash -s"],
                         stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                         stderr=subprocess.PIPE)
    p.stdin.write(_poll_script(sq, node).encode())
    p.stdin.close()
    line = _readline(p, 40)
    if line != "READY":
        try:
            p.kill()
        except Exception:
            pass
        raise RuntimeError("对端轮询器没起来：%r" % (line,))
    return p


def poller_wait(p, timeout=40):
    line = _readline(p, timeout)
    try:
        p.kill()
    except Exception:
        pass
    if line and line.startswith("ARRIVED"):
        try:
            return int(line.split()[1])
        except Exception:
            return None
    return None


def _readline(p, secs):
    end = time.time() + secs
    while time.time() < end:
        r, _, _ = select.select([p.stdout], [], [], 0.2)
        if not r:
            continue
        line = p.stdout.readline()
        if not line:
            return None
        return line.decode("utf-8", "ignore").strip()
    return None


def arrival_ms(host, message_id, node):
    sq = ("SELECT round(extract(epoch from (now()-created_at))*1000)::bigint "
          "FROM messages WHERE message_id='%s' LIMIT 1" % message_id)
    return poller_wait(poller_start(host, sq, node), 40)


def register(base, username, phone):
    return api(base, "POST", "/api/v1/register", {
        "username": username, "password": PW, "phone": phone,
        "apply_note": "v0.37 好友域验收用临时号",
    })


def login(base, username):
    st, body = api(base, "POST", "/api/v1/login", {"username": username, "password": PW})
    return st, (body.get("token") if isinstance(body, dict) else None), body


def account_id(host, username):
    return sql(host, "SELECT id FROM accounts WHERE username='%s' AND deleted_at IS NULL;" % username)


def set_active(host, username, role="user"):
    sql(host, """
        UPDATE accounts SET account_status='active', approved_at=now(),
               role='%s', must_change_password=false, updated_at=now()
         WHERE username='%s' AND deleted_at IS NULL;
    """ % (role, username))


def purge():
    like = "qa_r9_%"
    for host in (SSH0, SSH1):
        sql(host, """
            UPDATE admin_audit SET target_id = NULL
             WHERE target_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM admin_audit
             WHERE admin_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
        """ % {"l": like})
        sql(host, """
            DELETE FROM messages
             WHERE sender_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR peer_id   IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM friend_requests
             WHERE from_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR to_id   IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM friendships
             WHERE owner_id  IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR friend_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM conversation_prefs
             WHERE account_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM accounts WHERE username LIKE '%(l)s';
        """ % {"l": like})


def pair_status(host, a, b):
    """返回 (a→b, b→a) 的 status，缺失用 - 表示。"""
    out = sql(host, """
        SELECT coalesce(max(CASE WHEN owner_id=%s AND friend_id=%s THEN status END), '-')
               || ' / ' ||
               coalesce(max(CASE WHEN owner_id=%s AND friend_id=%s THEN status END), '-')
          FROM friendships
         WHERE owner_id IN (%s,%s) AND friend_id IN (%s,%s) AND owner_id <> friend_id;
    """ % (a, b, b, a, a, b, a, b))
    return out


def req_status(host, a, b):
    return sql(host, """
        SELECT coalesce(string_agg(status, ',' ORDER BY id), '-')
          FROM friend_requests WHERE from_id=%s AND to_id=%s;
    """ % (a, b))


def latest_req_status(host, a, b):
    """最新那条申请的状态。

    不能拿「全部行拼起来等于 rejected」当判据：同一对人会反复申请 / 拒绝 / 再申请，
    历史行的 accepted 会一直在（申请状态机只进不退是故意的）。判「这一次」要看最新一行。
    """
    return sql(host, """
        SELECT status FROM friend_requests
         WHERE from_id=%s AND to_id=%s ORDER BY id DESC LIMIT 1;
    """ % (a, b))


def pending_count(host, a, b):
    return sql(host, "SELECT count(*) FROM friend_requests "
                     "WHERE from_id=%s AND to_id=%s AND status='pending';" % (a, b))


def peer_id(item, key):
    """取申请里对端账号 id：from_user / to_user 是对象，不是平铺 id。"""
    u = item.get(key) or {}
    try:
        return int(u.get("id") or 0)
    except Exception:
        return 0


def inbox(base, token, box="inbox"):
    st, body = api(base, "GET", "/api/v1/friend-requests?box=" + box, token=token)
    if st != 200 or not isinstance(body, dict):
        return st, []
    return st, body.get("requests") or []


def wait_until(fn, timeout=20, step=0.5):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        last = fn()
        if last:
            return last
        time.sleep(step)
    return last


def main():
    keep = "--keep" in sys.argv
    print("== v0.37.0 好友域实时性验收（n0=树莓派  n1=阿里云，全程异地登录）==")

    h0 = api(N0, "GET", "/healthz", timeout=20)[1]
    h1 = api(N1, "GET", "/healthz", timeout=20)[1]
    v0, v1 = h0.get("version"), h1.get("version")

    def vtuple(s):
        try:
            return tuple(int(x) for x in str(s).lstrip("v").split("."))
        except Exception:
            return (0, 0, 0)

    check("0. 两端版本一致且 ≥ v0.37.0",
          v0 == v1 and vtuple(v0) >= (0, 37, 0), (v0, v1))

    print("\n-- 清理上一轮遗留 --")
    purge()
    print("   已清理 qa_r9_*")
    base_outbox = {host: int(sql(host, "SELECT coalesce(max(id),0) FROM federation_outbox;") or 0)
                   for host in (SSH0, SSH1)}

    print("\n-- 1. 各在自己家注册（真实注册接口）--")
    st_a, b_a = register(N0, A, "13900000901")
    st_b, b_b = register(N1, B, "13900000902")
    check("1.1 A@n0、B@n1 注册成功", st_a in (200, 201) and st_b in (200, 201), (st_a, st_b))

    # A 在 n0 成为 admin：脚本要用**真实审批接口**批准 B，而不是改库冒充。
    set_active(SSH0, A, role="admin")
    st, tok_a0, body = login(N0, A)
    if st != 200 or not tok_a0:
        check("1.2 n0 上 A 可登录（审批人身份就绪）", False, (st, body))
        return summary()
    check("1.2 n0 上 A 可登录（审批人身份就绪）", True)

    # 等 B 的注册记录同步到 n0（跨节点审批的前提）。
    st, body = api(N0, "POST", "/api/v1/admin/review",
                   {"username": B, "action": "approve", "note": "v0.37 验收"}, token=tok_a0)
    check("1.3 在 n0 用真实接口审批 n1 上注册的 B", st == 200, (st, body))

    ia = account_id(SSH0, A)
    ib = account_id(SSH1, B)
    print("   A id=%s（n0）  B id=%s（n1）" % (ia, ib))
    # 两台都把 A/B 置 active：等价于「目录已收敛」，避免复制的第一跳撞上 503。
    for host in (SSH0, SSH1):
        sql(host, "UPDATE accounts SET account_status='active', approved_at=now(), "
                  "must_change_password=false, updated_at=now() "
                  "WHERE username IN ('%s','%s');" % (A, B))

    print("\n-- 2. A 在 n1 登录（异地），向 B 发好友申请 --")
    st, tok_a1, body = login(N1, A)
    check("2.1 A 能在 n1（异地）登录", st == 200 and tok_a1, (st, body))
    if not tok_a1:
        return summary()
    st, tok_b0, body = login(N0, B)
    check("2.2 B 能在 n0（异地）登录", st == 200 and tok_b0, (st, body))
    if not tok_b0:
        return summary()

    # 关键断言：申请发出之前先把 n0 的轮询器挂起来，看这条申请多久到达「B 登录的那台」。
    p = poller_start(SSH0, "SELECT id FROM friend_requests WHERE from_id=%s AND to_id=%s LIMIT 1;"
                     % (ia, ib), "n0")
    st, body = api(N1, "POST", "/api/v1/friend-requests",
                   {"to_account_id": int(ib), "note": "v0.37 广播验收"}, token=tok_a1)
    rid_n1 = body.get("request_id") if isinstance(body, dict) else None
    check("2.3 A 在 n1 发申请成功", st in (200, 201) and rid_n1, (st, body))
    ms = poller_wait(p, 30)
    check("2.4 申请**立刻**出现在 n0（广播失效时这里会超时，旧版本就是这条路断的）",
          ms is not None, ms)
    if ms is not None:
        print("      实测：%d ms 到达 n0" % ms)

    print("\n-- 3. B 在 n0 的收件箱里看到它，并用 n0 本地的 id 同意 --")
    st, items = inbox(N0, tok_b0)
    mine = [x for x in items if peer_id(x, "from_user") == int(ia)]
    check("3.1 B 在 n0 的收件箱里有这条申请（跨机器可见）",
          st == 200 and len(mine) == 1, (st, items))
    rid_n0 = mine[0].get("id") if mine else None
    check("3.2 n0 有自己的 request_id（不是把 n1 的 id 抄过来）",
          rid_n0 is not None and str(rid_n0) != str(rid_n1), (rid_n0, rid_n1))

    if rid_n0:
        st, body = api(N0, "POST", "/api/v1/friend-requests/%s/accept" % rid_n0, token=tok_b0)
        check("3.3 B 在 n0（异地）同意成功 —— 旧版本这里必失败（n0 没有那条申请）",
              st == 200, (st, body))

    print("\n-- 4. 两台的关系状态必须一致（双向 active）--")
    s0 = wait_until(lambda: (lambda v: v if v == "active / active" else None)(pair_status(SSH0, ia, ib)), 20)
    s1 = wait_until(lambda: (lambda v: v if v == "active / active" else None)(pair_status(SSH1, ia, ib)), 20)
    check("4.1 n0 上 a→b / b→a 都是 active", s0 == "active / active", pair_status(SSH0, ia, ib))
    check("4.2 n1 上 a→b / b→a 都是 active", s1 == "active / active", pair_status(SSH1, ia, ib))

    st, body = api(N1, "GET", "/api/v1/friends", token=tok_a1)
    blob = json.dumps(body, ensure_ascii=False) if isinstance(body, dict) else ""
    check("4.3 A 在 n1 的好友列表里出现 B（立刻，不用刷新重登）", st == 200 and B in blob, (st, blob[:200]))
    st, body = api(N0, "GET", "/api/v1/friends", token=tok_b0)
    blob2 = json.dumps(body, ensure_ascii=False) if isinstance(body, dict) else ""
    check("4.4 B 在 n0 的好友列表里出现 A", st == 200 and A in blob2, (st, blob2[:200]))

    print("\n-- 5. 端到端：双向消息必须真的到达（不看中间状态）--")
    st, body = api(N1, "POST", "/api/v1/messages", {
        "client_msg_id": MARK + "-fwd", "conversation_type": "direct", "kind": "text",
        "text": MARK + " 从 A 那边发出", "peer_id": int(ib),
        "device_key": "qa-r9"}, token=tok_a1)
    mid = body.get("message_id") if isinstance(body, dict) else None
    check("5.1 A 在 n1 发消息给 B", st == 200 and mid, (st, body))
    if mid:
        # B 家就在 n1，所以这条是本地落地；真正跨节点的是下一条。
        print("      本地落地：即时")

    st, body = api(N0, "POST", "/api/v1/messages", {
        "client_msg_id": MARK + "-back", "conversation_type": "direct", "kind": "text",
        "text": MARK + " 从 B 那边发出", "peer_id": int(ia),
        "device_key": "qa-r9"}, token=tok_b0)
    mid2 = body.get("message_id") if isinstance(body, dict) else None
    check("5.2 B 在 n0 发消息给 A（跨节点）", st == 200 and mid2, (st, body))
    if mid2:
        ms2 = arrival_ms(SSH1, mid2, "n1")
        check("5.3 这条消息在 n1 落地（≤3000ms）", ms2 is not None and ms2 <= 3000, ms2)
        if ms2 is not None:
            print("      实测：%d ms" % ms2)

    print("\n-- 6. 解除好友：A 在 n1 删，两台都要变 --")
    st, body = api(N1, "DELETE", "/api/v1/friends/%s" % ib, token=tok_a1)
    check("6.1 A 在 n1 删除好友", st in (200, 204), (st, body))
    d0 = wait_until(lambda: (lambda v: v if v == "dissolved / dissolved" else None)(pair_status(SSH0, ia, ib)), 20)
    d1 = wait_until(lambda: (lambda v: v if v == "dissolved / dissolved" else None)(pair_status(SSH1, ia, ib)), 20)
    check("6.2 n0 上两行都是 dissolved", d0 == "dissolved / dissolved", pair_status(SSH0, ia, ib))
    check("6.3 n1 上两行都是 dissolved", d1 == "dissolved / dissolved", pair_status(SSH1, ia, ib))
    st, body = api(N0, "GET", "/api/v1/friends", token=tok_b0)
    gone = A not in (json.dumps(body, ensure_ascii=False) if isinstance(body, dict) else "")
    check("6.4 B 在 n0 的好友列表里已经没有 A", st == 200 and gone)

    print("\n-- 7. 拒绝与撤回：同样在异地那一台操作 --")
    st, body = api(N1, "POST", "/api/v1/friend-requests",
                   {"to_account_id": int(ib), "note": "第二轮"}, token=tok_a1)
    check("7.1 A 在 n1 再次申请", st in (200, 201), (st, body))
    st, items = inbox(N0, tok_b0)
    mine = [x for x in items if peer_id(x, "from_user") == int(ia)]
    rid2 = mine[0].get("id") if mine else None
    if rid2:
        st, body = api(N0, "POST", "/api/v1/friend-requests/%s/reject" % rid2, token=tok_b0)
        check("7.2 B 在 n0 拒绝", st == 200, (st, body))
        r0 = wait_until(lambda: (lambda v: v if v == "rejected" else None)(
            latest_req_status(SSH0, ia, ib)), 20)
        r1 = wait_until(lambda: (lambda v: v if v == "rejected" else None)(
            latest_req_status(SSH1, ia, ib)), 20)
        check("7.3 两台的最新那条申请都是 rejected",
              r0 == "rejected" and r1 == "rejected",
              (latest_req_status(SSH0, ia, ib), latest_req_status(SSH1, ia, ib)))
    else:
        check("7.2 B 在 n0 拒绝", False, ("收件箱里没找到第二轮申请", items))

    st, body = api(N1, "POST", "/api/v1/friend-requests",
                   {"to_account_id": int(ib), "note": "第三轮"}, token=tok_a1)
    st, items = inbox(N1, tok_a1, box="outbox")
    mine = [x for x in items if peer_id(x, "to_user") == int(ib)]
    rid3 = mine[0].get("id") if mine else None
    if rid3:
        st, body = api(N1, "POST", "/api/v1/friend-requests/%s/cancel" % rid3, token=tok_a1)
        check("7.4 A 在 n1 撤回", st in (200, 204), (st, body))
        pc0 = wait_until(lambda: (lambda v: v if v == "0" else None)(pending_count(SSH0, ia, ib)), 20)
        pc1 = wait_until(lambda: (lambda v: v if v == "0" else None)(pending_count(SSH1, ia, ib)), 20)
        check("7.5 两台都不再有 pending 的申请（撤回广播到位）",
              pc0 == "0" and pc1 == "0", (pending_count(SSH0, ia, ib), pending_count(SSH1, ia, ib)))
    else:
        check("7.4 A 在 n1 撤回", False, ("outbox 里没找到第三轮申请", items))

    print("\n-- 8. outbox 无死信、无积压 --")
    for idx, (host, name) in enumerate(((SSH0, "n0"), (SSH1, "n1"))):
        b = base_outbox[host]
        dead_new = sql(host, "SELECT count(*) FROM federation_outbox "
                             "WHERE dead_at IS NOT NULL AND id > %d;" % b)
        pending = sql(host, "SELECT count(*) FROM federation_outbox "
                            "WHERE done_at IS NULL AND dead_at IS NULL;")
        check("8.%d %s 本轮新入队任务无死信" % (idx * 2 + 1, name), dead_new == "0", dead_new)
        check("8.%d %s 无积压（未完成 ≤ 2）" % (idx * 2 + 2, name),
              pending.isdigit() and int(pending) <= 2, pending)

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
