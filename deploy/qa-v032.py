#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""内容全网同一份 + 加入即降级（v0.32.0 / P5）：树莓派 n0 ↔ 阿里云 n1。

验的三件事，都是「换一台服务器登录，看起来像同一台机器」的直接推论：

    ① 在 n0 发的消息，n1 上必须有同一条（广播，而不是「参与者所在节点」）；
    ② 升级前已经存在的历史，点一次补推就能补齐（复用出站队列）；
    ③ 加入联邦的机器，它的管理员被降级成普通成员，而且只有签发节点能下这个命令。

设计取舍：
  · 好友关系直接用 SQL 造 —— 好友流程本身在 qa-fed-cross.py 已经验过，
    这里再走一遍只会让脚本慢一倍，并把「广播没生效」和「好友没建成」混在一起。
  · 等消息到达用轮询，不用固定 sleep：隧道抖动时固定睡眠要么白等要么不够。
  · 每个断言都把「原始响应」留在明细里：这个项目已经五次栽在取错字段名上。

用法：python3 deploy/qa-v032.py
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

PW = "QaSame2026!zz"
A = "qa_s0_alice"   # n0
B = "qa_s1_bob"     # n1
ADM0 = "qa_s0_admin"
ADM1 = "qa_s1_admin"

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
                       capture_output=True, text=True, timeout=120)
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
            raw = r.read().decode() or "{}"
            return r.status, (json.loads(raw) if raw.strip() else {})
    except urllib.error.HTTPError as e:
        raw = e.read().decode()
        try:
            return e.code, json.loads(raw)
        except Exception:
            return e.code, {"raw": raw[:300]}
    except Exception as e:
        return 0, {"err": str(e)[:200]}


def api(base, method, path, body=None, token=None, timeout=40):
    last = (0, {})
    for i in range(4):
        st, out = _api_once(base, method, path, body, token, timeout)
        last = (st, out)
        if st != 0:
            return st, out
        if i < 3:
            time.sleep(2 + i)
    return last


def err_code(body):
    """错误信封是嵌套的：{"error":{"code","message"}}（v0.31.0 的教训）。"""
    err = (body or {}).get("error")
    if isinstance(err, dict):
        return err.get("code")
    if isinstance(err, str):
        return err
    return None


def register(base, username):
    return api(base, "POST", "/api/v1/register", {
        "username": username, "password": PW,
        "phone": "139000005%02d" % (abs(hash(username)) % 90 + 10),
        "apply_note": "内容同步验收用临时号",
    })


def activate(host, username, role="user"):
    sql(host, """
        UPDATE accounts SET account_status='active', approved_at=now(),
               role='%s', must_change_password=false, updated_at=now()
         WHERE username='%s' AND deleted_at IS NULL;
    """ % (role, username))


def login(base, username):
    st, body = api(base, "POST", "/api/v1/login", {"username": username, "password": PW})
    if st != 200:
        raise RuntimeError("登录失败 %s@%s：%s %r" % (username, base, st, body))
    return body["token"]


def uid(host, username):
    return int(sql(host, "SELECT id FROM accounts WHERE username='%s' AND deleted_at IS NULL;" % username) or 0)


def befriend(host_a, host_b, a, b):
    """在两边各写两行好友关系（owner/friend 双向）。

    🔴 必须先等两个账号都同步到两台机器。目录同步是异步的（几秒到几十秒），
    而 `friendships.friend_id` 是**同步**外键 —— 抢在同步前插入会直接
    23503 让脚本崩在准备阶段，看起来像「广播功能坏了」。
    v0.32.0 第一版就崩在这里，报文是
    `Key (friend_id)=(8796093022260) is not present in table "accounts"`。
    """
    for host in (host_a, host_b):
        for ident, name in ((a, A), (b, B)):
            ok, last = wait_for(
                lambda h=host, i=ident: sql(
                    h, "SELECT count(*) FROM accounts WHERE id=%d;" % i) not in ("", "0"),
                timeout=180)
            if not ok:
                raise RuntimeError("账号 %s(%d) 180 秒内没同步到 %s（目录同步没跑？）" % (name, ident, host))
    for host, owner, friend in ((host_a, a, b), (host_b, a, b), (host_a, b, a), (host_b, b, a)):
        sql(host, """
            INSERT INTO friendships (owner_id, friend_id, status, created_at)
            VALUES (%d, %d, 'active', now())
            ON CONFLICT (owner_id, friend_id) DO UPDATE SET status='active';
        """ % (owner, friend))


def purge():
    names = "','".join([A, B, ADM0, ADM1])
    for host in (SSH0, SSH1):
        sql(host, """
            UPDATE admin_audit SET target_id = NULL
             WHERE target_id IN (SELECT id FROM accounts WHERE username IN ('%s'));
            DELETE FROM admin_audit
             WHERE admin_id IN (SELECT id FROM accounts WHERE username IN ('%s'));
        """ % (names, names))
        sql(host, """
            DELETE FROM friendships
             WHERE owner_id IN (SELECT id FROM accounts WHERE username IN ('%s'))
                OR friend_id IN (SELECT id FROM accounts WHERE username IN ('%s'));
            DELETE FROM messages
             WHERE conversation_key IN (
                SELECT 'd:' || LEAST(a.id,b.id) || ':' || GREATEST(a.id,b.id)
                  FROM accounts a, accounts b
                 WHERE a.username='%s' AND b.username='%s');
            DELETE FROM accounts WHERE username IN ('%s');
        """ % (names, names, A, B, names))


def wait_for(fn, timeout=90, step=3):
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


# ────────────────────────── 主流程 ──────────────────────────

def _ver(s):
    """把 "v0.33.0" 变成 (0, 33, 0)，解析不了就返回 (-1,)。

    验收脚本里凡是要说「版本不低于 X」的地方都必须走数字比较。
    用 `startswith("v0.32.")` 那种写法，下一个版本一上就永久假红。
    """
    try:
        return tuple(int(x) for x in str(s).lstrip("v").split("."))
    except Exception:
        return (-1,)


def main():
    print("== v0.32+ 内容全网同一份 / 加入即降级 验收 ==")
    h0 = api(N0, "GET", "/healthz", timeout=20)[1]
    h1 = api(N1, "GET", "/healthz", timeout=20)[1]
    v0, v1 = h0.get("version"), h1.get("version")
    # 🔴 版本断言只能是**下限**，不能钉死成 v0.32.x。
    # 钉死的写法在 v0.33.0 上线当天就假红了一次：这项验收测的是
    # 「补推 + 降级」这两件事，它们从 v0.32.0 起就没再变过，
    # 与当前跑的是第几个小版本毫无关系。断言写死等于每发一版都制造一条假故障，
    # 而假故障多了，真故障就没人看了。
    check("0. 两边版本一致且不低于 v0.32.0",
          v0 == v1 and _ver(v0) >= (0, 32, 0), (v0, v1))

    purge()

    for base, name in ((N0, A), (N0, ADM0), (N1, B), (N1, ADM1)):
        st, body = register(base, name)
        if st not in (200, 201, 409):
            raise RuntimeError("注册 %s 失败：%s %r" % (name, st, body))
    activate(SSH0, A)
    activate(SSH0, ADM0, role="admin")
    activate(SSH1, B)
    activate(SSH1, ADM1, role="admin")

    a_id, b_id = uid(SSH0, A), uid(SSH1, B)
    befriend(SSH0, SSH1, a_id, b_id)

    ta = login(N0, A)
    tb = login(N1, B)
    t0 = login(N0, ADM0)
    t1 = login(N1, ADM1)

    # ── ① n0 发的消息，n1 上必须有同一条 ──
    text = "跨机同一份-%d" % int(time.time())
    st, sent = api(N0, "POST", "/api/v1/messages", {
        "conversation_type": "direct", "peer_id": b_id,
        "kind": "text", "text": text, "client_msg_id": "qa32_%d" % int(time.time()),
    }, token=ta)
    check("1. n0 发送成功", st == 200, (st, sent))
    mid = (sent or {}).get("message_id")

    def seen_on_n1():
        st, body = api(N1, "GET",
                       "/api/v1/messages/history?conversation_type=direct&peer_id=%d&limit=50" % a_id,
                       token=tb)
        if st != 200:
            return False
        items = body.get("messages") if isinstance(body, dict) else None
        return any(m.get("message_id") == mid for m in (items or []))

    ok, _ = wait_for(seen_on_n1, timeout=90)
    check("2. 🔴 同一条消息出现在 n1（不靠刷新页面，靠广播投递）", ok, mid)

    # ── ② 库里也真的有一份（不只是接口层面）──
    n1_has = sql(SSH1, "SELECT count(*) FROM messages WHERE message_id='%s';" % mid)
    check("3. n1 的 messages 表里确有这一行", int(n1_has or 0) == 1, n1_has)

    # ── ③ 历史补推：先把 n1 上这份删掉，模拟「这台机器上压根没有这条」──
    # 这正是用户登录阿里云看到空白的那种状态。只看「补推返回 200」没有意义，
    # 必须看到那一行真的回来了 —— v0.32.0 第一版的 DO NOTHING 就是
    # 「报告成功、实际什么都没做」。
    sql(SSH1, "DELETE FROM messages WHERE message_id='%s';" % mid)
    gone = sql(SSH1, "SELECT count(*) FROM messages WHERE message_id='%s';" % mid)
    check("4. 已造出「n1 缺这条历史」的状态", gone == "0", gone)

    st, bf = api(N0, "POST", "/api/v1/admin/federation/backfill", {}, token=t0, timeout=120)
    check("5. 补推接口把历史重新排进队列", st == 200 and int(bf.get("queued") or 0) >= 1, (st, bf))
    check("6. 补推目标包含 n1", 1 in (bf.get("nodes") or []), bf.get("nodes"))

    def restored():
        return sql(SSH1, "SELECT count(*) FROM messages WHERE message_id='%s';" % mid) == "1"

    ok3, last3 = wait_for(restored, timeout=120)
    check("7. 🔴 补推后 n1 上又有了这条历史（换台机器登录不再空白）", ok3, last3)

    # ── ④ 反方向：n1 无权要求 n0 降级（此时 n1 的管理员还是管理员）──
    st, body = api(N1, "POST", "/api/v1/admin/federation/nodes/n0/demote-admins", {}, token=t1, timeout=30)
    check("8. 🔴 n1 要求 n0 降级被拒（403 not_authority）",
          st == 403 and err_code(body) == "not_authority", (st, body))
    role0 = sql(SSH0, "SELECT role FROM accounts WHERE username='%s' AND deleted_at IS NULL;" % ADM0)
    check("9. n0 的管理员没有被降级", role0 == "admin", role0)

    # ── ⑤ 加入即降级：n0 让 n1 把自己的管理员降下来 ──
    st, dm = api(N0, "POST", "/api/v1/admin/federation/nodes/n1/demote-admins", {}, token=t0, timeout=60)
    check("10. n0 可以要求 n1 降级管理员", st == 200, (st, dm))
    role = sql(SSH1, "SELECT role FROM accounts WHERE username='%s' AND deleted_at IS NULL;" % ADM1)
    check("11. 🔴 n1 上的管理员已变成普通成员（role=user）", role == "user", role)

    # 降级要传播回 n0 的副本（目录同步）
    def n0_copy_demoted():
        r = sql(SSH0, "SELECT role FROM accounts WHERE username='%s' AND deleted_at IS NULL;" % ADM1)
        return r == "user"

    ok2, last = wait_for(n0_copy_demoted, timeout=90)
    check("12. n0 上的那份副本也跟着变成 user（目录同步）", ok2, last)

    # ── ⑥ 降级之后 n1 的这份 token 还能用（降级不等于封号）──
    st, _ = api(N1, "GET", "/api/v1/me", token=t1)
    check("13. 被降级的人仍然是普通成员（能用，只是没有管理权）", st == 200, st)


def cleanup():
    try:
        purge()
        print("  · 临时账号已清理")
    except Exception as e:
        print("  ! 清理失败：%s" % e)


if __name__ == "__main__":
    cut = 0
    try:
        main()
    except Exception:
        traceback.print_exc()
        cut = 1
    finally:
        cleanup()
    passed = sum(1 for _, ok, _ in results if ok)
    print("\n== 结果：%d/%d 通过 ==" % (passed, len(results)))
    if passed != len(results):
        for name, ok, detail in results:
            if not ok:
                print("  ✗ %s  明细=%r" % (name, detail))
        sys.exit(1)
    sys.exit(cut)
