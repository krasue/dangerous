#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""v0.36.0 / v0.36.1 跨节点实时性验收：树莓派 n0 ↔ 阿里云 n1。

钉的是用户那句原话：

  「一个服务器发另一个马上能接收反应，一个服务器注册，另一个能马上用这个
    注册登录。必须是低延迟。」

三条判据，缺一条都不算过：

  1. **注册可见性靠"轻推"，不靠轮询**。旧实现靠 60 秒一轮的目录轮询，最坏
     情况下新号要一分钟才出现在对端 —— 那不叫"马上"。这里在**触发之前**先把
     对端的轮询器挂起来（READY 后开始计时），注册/审批完再看它多久命中。
     数字是对端机器上量的，不含本机 ssh 建连时间，只有偏保守（更慢）没有偏快。

  2. **消息到达用 created_at 反推**。`now() - created_at` 是两端都认的物理时间，
     比"本机发出去、本机收到回执"诚实得多 —— 后者只能证明发送端自己。

  3. **异地登录必须能发消息（v0.36.1 的核心回归）**。人在 n1 登录、家在 n0，
     n1 代签广播时旧代码被 n0 判 `403 sender_origin_mismatch`，而 outbox 把
     403 当**永久失败**（dead_at 置位、永不重试）→ 现象是"能登录、能打字、
     本地显示发送成功、对方永远收不到"。这是 P2 起就埋着的病根，与延迟无关。
     第 8 组断言就是为了不让它悄悄回来。

用法：python3 deploy/qa-v036.py [--keep]
  --keep 保留测试账号，便于接 `msg_lat` 之类的复测；默认跑完清理。
环境变量（可选）：N0 / N1 / SSH0 / SSH1。
"""
import base64
import json
import os
import select
import statistics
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

PW = "QaR8Pass2026"
# 每轮全新账号名：固定名字会撞上「上一轮的行还在、purge 只删库不删会话文件」这种跨轮残留。
SUFFIX = "%d" % (int(time.time()) % 100000)
A = "qa_r8_a_" + SUFFIX          # 注册在 n0（家节点 n0）
B = "qa_r8_b_" + SUFFIX          # 注册在 n1（家节点 n1）
CAROL = "qa_r8_c_" + SUFFIX      # 只用来验「注册 → 对端可见 → 审批 → 对端可登录」

MARK = "R8Fwd%s" % (int(time.time()) % 100000)
MARK_BACK = "R8Back%s" % (int(time.time()) % 100000)
MARK_PROXY = "R8Proxy%s" % (int(time.time()) % 100000)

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
    """带重试的 JSON 调用。cpolar 隧道偶发 UNEXPECTED_EOF，恢复要几秒到几十秒，
    退避必须跟着次数长，否则一次抖动就把整段断言打成红的。"""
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
    """对端轮询器：先 READY，再从 READY 那一刻开始计时。

    计时口径故意放在**对端**：本机 ssh 建连、python 解释器启动都不该算进去，
    否则测出来的是网络抖动，不是同步延迟。
    """
    if node == "n0":
        head = "set -a; . ~/.config/dangerous/server.env; set +a\n"
        tail = '  R=$(psql "$DANGEROUS_DB_DSN" -tAq -f /tmp/qa36_poll.sql)\n'
    else:
        head = ""
        tail = '  R=$(su - postgres -c "psql -d dangerous -tAq -f /tmp/qa36_poll.sql")\n'
    # 注意：`-f 文件名` 不能和其它短选项连写（`-tAqf /tmp/x.sql` 在 Pi 上会把
    # `-f` 后面整串当文件名，报 "-f: No such file or directory"）。
    return (head
            + "cat > /tmp/qa36_poll.sql <<'SQL'\n%s\nSQL\n" % sq
            + "echo READY\n"
            + "S=$(date +%s%3N)\n"
            + "i=0\n"
            + "while [ $i -lt 600 ]; do\n"
            + tail
            + '  if [ -n "$R" ]; then E=$(date +%s%3N); echo "ARRIVED $((E-S))"; '
              'rm -f /tmp/qa36_poll.sql; exit 0; fi\n'
            + "  i=$((i+1)); sleep 0.05\n"
            + "done\n"
            + "rm -f /tmp/qa36_poll.sql\necho TIMEOUT\n")


def poller_start(host, sq, node):
    """把对端轮询器挂起来，等它 READY 再返回 —— 调用方随后触发那个事件。"""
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
        raise RuntimeError("对端轮询器没起来：%r / %s" % (line, _drain(p)))
    return p


def poller_wait(p, timeout=40):
    """返回对端报的毫秒数；超时返回 None。"""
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


def _drain(p):
    try:
        p.kill()
        err = (p.stderr.read() or b"").decode("utf-8", "ignore").strip()
        return err[:200]
    except Exception:
        return ""


def arrival_ms(host, message_id, node):
    """在对端本机轮询这条消息，返回 now()-created_at 毫秒；超时返回 None。

    created_at 是发送端的物理时间，两端都认 —— 所以这个数字是真「到达耗时」，
    不是"本机等了几轮"。
    """
    sq = ("SELECT round(extract(epoch from (now()-created_at))*1000)::bigint "
          "FROM messages WHERE message_id='%s' LIMIT 1" % message_id)
    p = poller_start(host, sq, node)
    return poller_wait(p, 40)


def register(base, username, phone):
    return api(base, "POST", "/api/v1/register", {
        "username": username, "password": PW, "phone": phone,
        "apply_note": "v0.36 实时性验收用临时号",
    })


def activate(host, username, role="user"):
    sql(host, """
        UPDATE accounts SET account_status='active', approved_at=now(),
               role='%s', must_change_password=false, updated_at=now()
         WHERE username='%s' AND deleted_at IS NULL;
    """ % (role, username))


def login(base, username):
    st, body = api(base, "POST", "/api/v1/login", {"username": username, "password": PW})
    return st, (body.get("token") if isinstance(body, dict) else None), body


def account_id(host, username):
    return sql(host, "SELECT id FROM accounts WHERE username='%s' AND deleted_at IS NULL;" % username)


def befriend(host, a, b):
    sql(host, """
        INSERT INTO friendships (owner_id, friend_id, status, created_at)
        SELECT %s::bigint, %s::bigint, 'active', now()
        WHERE NOT EXISTS (SELECT 1 FROM friendships
                           WHERE owner_id=%s::bigint AND friend_id=%s::bigint);
        INSERT INTO friendships (owner_id, friend_id, status, created_at)
        SELECT %s::bigint, %s::bigint, 'active', now()
        WHERE NOT EXISTS (SELECT 1 FROM friendships
                           WHERE owner_id=%s::bigint AND friend_id=%s::bigint);
    """ % (a, b, a, b, b, a, b, a))


def wait_rows(host, sq, expect, timeout=60):
    """等某个计数/判断收敛，返回最后读到的值。"""
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        last = sql(host, sq)
        if last == str(expect):
            return last
        time.sleep(0.5)
    return last


def purge():
    like = "qa_r8_%"
    for host in (SSH0, SSH1):
        # admin_audit 是 NO ACTION 外键：不清引用就硬删 accounts 必 23503，
        # 且被统一映射成 404 —— 故障会伪装成"账号不存在"。
        sql(host, """
            UPDATE admin_audit SET target_id = NULL
             WHERE target_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM admin_audit
             WHERE admin_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
        """ % {"l": like})
        sql(host, """
            DELETE FROM conversation_prefs
             WHERE account_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM messages
             WHERE sender_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR peer_id   IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM friendships
             WHERE owner_id  IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR friend_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM accounts WHERE username LIKE '%(l)s';
        """ % {"l": like})


# ────────────────────────── 主流程 ──────────────────────────

def vtuple(s):
    try:
        return tuple(int(x) for x in str(s).lstrip("v").split("."))
    except Exception:
        return (0, 0, 0)


def main():
    keep = "--keep" in sys.argv
    print("== v0.36 跨节点实时性验收（n0=树莓派  n1=阿里云）==")

    h0 = api(N0, "GET", "/healthz", timeout=20)[1]
    h1 = api(N1, "GET", "/healthz", timeout=20)[1]
    v0, v1 = h0.get("version"), h1.get("version")
    check("0. 两端版本一致且 ≥ v0.36.1",
          v0 == v1 and vtuple(v0) >= (0, 36, 1),
          (v0, v1, h0.get("database"), h1.get("database")))

    print("\n-- 清理上一轮遗留 --")
    purge()
    print("   已清理 qa_r8_*")

    # 基线：只看**本轮**新入队的行。钉时间窗（"近 30 分钟"）会把上一版遗留的
    # 死信算进来 —— v0.36.1 部署时库里有 8 条 403 时代的死信，一跑就红，
    # 而那是历史账，不是本轮回归。按 id 划界才干净。
    base = {host: int(sql(host, "SELECT coalesce(max(id),0) FROM federation_outbox;") or 0)
            for host in (SSH0, SSH1)}

    print("\n-- 1. 各在自己家注册 --")
    st_a, body_a = register(N0, A, "13900000801")
    st_b, body_b = register(N1, B, "13900000802")
    check("1. A 在 n0 注册、B 在 n1 注册均成功",
          st_a in (200, 201) and st_b in (200, 201), (st_a, body_a, st_b, body_b))

    # A 在 n0 成为管理员：脚本需要一个**真实的审批人**，用它自己的 token 调
    # /admin/review，走完整审批链（含目录轻推），而不是直接改库。
    activate(SSH0, A, role="admin")
    activate(SSH1, B)
    st, tok_a0, body = login(N0, A)
    check("1.1 n0 上 A 可登录（审批人身份就绪）", st == 200 and tok_a0, (st, body))
    if not tok_a0:
        return summary()

    print("\n-- 2. 「一台注册，另一台马上能用」（轻推，不是等轮询）--")
    p = poller_start(SSH1, "SELECT 1 FROM accounts WHERE username='%s' LIMIT 1;" % CAROL, "n1")
    st, body = register(N0, CAROL, "13900000803")
    print("   n0 注册 %s -> %s" % (CAROL, st))
    ms = poller_wait(p, 40)
    check("2.1 新注册的号在对端目录里出现（≤8000ms；无轻推最坏要等一整轮 60s）",
          ms is not None and ms <= 8000, ms)
    if ms is not None:
        print("      实测：%d ms" % ms)

    t0 = time.time()
    st, body = api(N0, "POST", "/api/v1/admin/review",
                   {"username": CAROL, "action": "approve", "note": "v0.36 验收"},
                   token=tok_a0)
    dt_rev = (time.time() - t0) * 1000
    check("2.2 真实审批接口成功（不是改库）", st == 200, (st, body))
    print("      审批耗时：%.0f ms" % dt_rev)

    t0 = time.time()
    st_c, tok_c, body_c = login(N1, CAROL)
    dt_login = (time.time() - t0) * 1000
    check("2.3 审批后 n1 立刻能用这个新号登录（≤4000ms）",
          st_c == 200 and tok_c and dt_login <= 4000, (st_c, round(dt_login), body_c))
    print("      实测：n1 登录 -> %s，%.0f ms" % (st_c, dt_login))

    print("\n-- 3. 双向好友与账号在两台都齐 --")
    # 两台都把 A/B 置 active：等价于「审批已完成 + 目录已收敛」。
    # 不这么做的话，n0 上 B 的副本还是 pending，发消息直接 404 user_not_found ——
    # 那是测试数据不一致，不是消息链路的错，别让它冒充故障。
    for host in (SSH0, SSH1):
        sql(host, "UPDATE accounts SET account_status='active', approved_at=now(), "
                  "must_change_password=false, updated_at=now() "
                  "WHERE username IN ('%s','%s');" % (A, B))
    ia = account_id(SSH0, A)
    ib = account_id(SSH1, B)
    print("   A id=%s（n0）  B id=%s（n1）" % (ia, ib))
    for host in (SSH0, SSH1):
        befriend(host, ia, ib)
    ok0 = wait_rows(SSH0, "SELECT count(*) FROM accounts WHERE id=%s;" % ib, 1, 60)
    ok1 = wait_rows(SSH1, "SELECT count(*) FROM accounts WHERE id=%s;" % ia, 1, 60)
    check("3. 两台目录互相收敛（n0 有 B、n1 有 A）", ok0 == "1" and ok1 == "1", (ok0, ok1))

    st, tok_a, body = login(N0, A)
    st2, tok_b, body2 = login(N1, B)
    check("3.1 A 登录 n0、B 登录 n1 均成功", st == 200 and st2 == 200, (st, st2))

    print("\n-- 4. n0 → n1 实时到达（连发 5 条，测稳定值）--")
    fwd = []
    for n in range(5):
        cid = "%s-%d" % (MARK, n)
        st, body = api(N0, "POST", "/api/v1/messages", {
            "client_msg_id": cid, "conversation_type": "direct", "kind": "text",
            "text": "%s 第 %d 条" % (MARK, n), "peer_id": int(ib),
            "device_key": "qa-r8"}, token=tok_a)
        mid = body.get("message_id") if isinstance(body, dict) else None
        ms = arrival_ms(SSH1, mid, "n1") if mid else None
        fwd.append((cid, st, mid, ms))
        print("   第 %d 条：发送=%s 到达=%s" % (n + 1, st, "%d ms" % ms if ms is not None else "超时"))
        time.sleep(1.0)

    got = [x[3] for x in fwd if x[3] is not None]
    check("4.1 n0→n1 五条全部到达", all(x[3] is not None for x in fwd),
          [(x[0], x[1], x[3]) for x in fwd])
    if got:
        med = statistics.median(got)
        check("4.2 n0→n1 中位到达 ≤ 3000ms", med <= 3000, got)
        print("      中位 %d ms（最快 %d / 最慢 %d）" % (med, min(got), max(got)))

    print("\n-- 5. n1 → n0 实时到达（连发 3 条）--")
    back = []
    for n in range(3):
        cid = "%s-%d" % (MARK_BACK, n)
        st, body = api(N1, "POST", "/api/v1/messages", {
            "client_msg_id": cid, "conversation_type": "direct", "kind": "text",
            "text": "%s 第 %d 条" % (MARK_BACK, n), "peer_id": int(ia),
            "device_key": "qa-r8"}, token=tok_b)
        mid = body.get("message_id") if isinstance(body, dict) else None
        ms = arrival_ms(SSH0, mid, "n0") if mid else None
        back.append((cid, st, mid, ms))
        print("   第 %d 条：发送=%s 到达=%s" % (n + 1, st, "%d ms" % ms if ms is not None else "超时"))
        time.sleep(1.0)

    got2 = [x[3] for x in back if x[3] is not None]
    check("5.1 n1→n0 三条全部到达", all(x[3] is not None for x in back),
          [(x[0], x[1], x[3]) for x in back])
    if got2:
        med2 = statistics.median(got2)
        check("5.2 n1→n0 中位到达 ≤ 3000ms", med2 <= 3000, got2)
        print("      中位 %d ms（最快 %d / 最慢 %d）" % (med2, min(got2), max(got2)))

    print("\n-- 6. 同一对端保序（派发按节点串行，不许乱序）--")
    # 落地顺序看接收端自增 id：它是真正的写入次序，客户端按它排版。
    seq = sql(SSH1, "SELECT client_msg_id FROM messages WHERE client_msg_id LIKE '%s-%%' "
                    "ORDER BY id;" % MARK).split("\n")
    seq = [s.strip() for s in seq if s.strip()]
    want = ["%s-%d" % (MARK, n) for n in range(5)]
    check("6. n1 落地顺序与发送顺序一致", seq == want, (seq, want))

    print("\n-- 7. 对端接口真能读到（不只是库里有行）--")
    st, body = api(N1, "GET",
                   "/api/v1/messages/history?conversation_type=direct&peer_id=%s&limit=20" % ia,
                   token=tok_b, timeout=25)
    blob = json.dumps(body, ensure_ascii=False) if isinstance(body, dict) else ""
    check("7. B 在 n1 通过接口读到 A 的消息正文",
          st == 200 and ("%s 第 0 条" % MARK) in blob,
          (st, blob[:300]))

    print("\n-- 8. 异地登录代发（v0.36.1 核心回归）--")
    # 人在 n1 登录、家在 n0：签名节点 n1 ≠ 发送者家节点 n0。
    # 旧代码在 n0 侧直接 403 → outbox 判死 → 消息永远不到。这里必须双向都通：
    # ① n1 本地接受并落库；② 扇出到 n0 时 n0 也接受（写进 A 的家里那份）。
    st_p, tok_a1, body_p = login(N1, A)
    check("8.1 A 能在 n1（异地）登录", st_p == 200 and tok_a1, (st_p, body_p))

    cid = "%s-0" % MARK_PROXY
    st, body = api(N1, "POST", "/api/v1/messages", {
        "client_msg_id": cid, "conversation_type": "direct", "kind": "text",
        "text": "%s 异地登录发出的" % MARK_PROXY, "peer_id": int(ib),
        "device_key": "qa-r8-proxy"}, token=tok_a1)
    mid = body.get("message_id") if isinstance(body, dict) else None
    check("8.2 异地登录发送不被自家节点拒绝（不再 403 sender_origin_mismatch）",
          st == 200 and mid, (st, body))
    if mid:
        ms = arrival_ms(SSH0, mid, "n0")
        check("8.3 代发广播回到 A 的家节点 n0（对端接受代发）",
              ms is not None, ("超时", mid))
        if ms is not None:
            print("      n0 落地：%d ms" % ms)

    print("\n-- 9. outbox 无死信、无积压 --")
    for idx, (host, name) in enumerate(((SSH0, "n0"), (SSH1, "n1"))):
        b = base[host]
        dead_new = sql(host, "SELECT count(*) FROM federation_outbox "
                             "WHERE dead_at IS NOT NULL AND id > %d;" % b)
        dead_old = sql(host, "SELECT count(*) FROM federation_outbox "
                             "WHERE dead_at IS NOT NULL AND id <= %d;" % b)
        pending = sql(host, "SELECT count(*) FROM federation_outbox "
                            "WHERE done_at IS NULL AND dead_at IS NULL;")
        check("9.%d %s 本轮新入队的任务没有一条被判死（历史死信 %s 条，属旧版本遗留）"
              % (idx * 2 + 1, name, dead_old),
              dead_new == "0", dead_new)
        check("9.%d %s 无积压（未完成 ≤ 2）" % (idx * 2 + 2, name),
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
