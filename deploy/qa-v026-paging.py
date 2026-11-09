#!/usr/bin/env python3
"""分页对账验收（v0.26.0 / P4-1）—— 两个一次性测试节点，源节点 600 个账号。

为什么要专门造 600 个账号：
  这版修的核心缺陷只有「账号数超过一页（pageLimit=500）」才会触发 ——
  原实现把对账用的 id 集合声明在分页循环体内，全量同步翻到最后一页时，
  集合里只剩最后一页的 id，于是**前面所有页的人被一次性降级成墓碑**。
  生产上只有 8 个账号，这条路径永远跑不到；用 600 个才能在真库里看见它。

拓扑（全部在本机回环，生产 n0 完全不参与）：
  n1 = 源节点（127.0.0.1:8082，库 dangerous_n1）—— 600 个自有账号
  n2 = 接收端（127.0.0.1:8083，库 dangerous_n2）—— 从零开始拉

验的四件事：
  1. 全量同步跨 2 页后，600 个账号在 n2 上**一个都不许被降级**；
  2. 副本能在 n2 上登录（P1 的前提），证明它们确实是一致的副本、不是空壳；
  3. 在 n1 硬删 5 个之后，n2 下一轮必须**正好**降级这 5 个（删除跨节点传播）；
  4. 删除通过「摘要漂移 → 全量重拉」发现，而不是等到某个空闲轮次。

前置：n1、n2 都已按 deploy/fed-test-n1.md 搭好并在跑（同一份二进制）。
本脚本自己负责：造管理员、互加清单、灌种子、清理。可重复跑。

用法：python3 deploy/qa-v026-paging.py
      QA_KEEP=1 python3 deploy/qa-v026-paging.py   # 失败时保留现场
"""
import json
import os
import subprocess
import sys
import time
import urllib.error
import urllib.request

N1 = os.environ.get("N1", "http://127.0.0.1:8082")
N2 = os.environ.get("N2", "http://127.0.0.1:8083")
ENV1 = os.environ.get("ENV1", os.path.expanduser("~/fed-test/n1/server.env"))
ENV2 = os.environ.get("ENV2", os.path.expanduser("~/fed-test/n2/server.env"))
KEEP = os.environ.get("QA_KEEP") == "1"

SEED_N = 600
SEED_BASE = 1000          # 种子的 local_seq 起点
PW = "QaPaging!2026"
ADM1 = "qa26p_adm1"
ADM2 = "qa26p_adm2"
PREFIX = "qa26p_seed_"
# 🔴 归一化会去掉下划线（normalize.Username），库里 username_norm 必须是不带下划线的形态。
# 种子若按原文写下划线，登录时按归一值查不到 → 401 bad_credentials，
# 而密码哈希其实完全正确 —— 这个坑排查起来会一直以为是同步没带上凭据。
PREFIX_NORM = PREFIX.replace("_", "")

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


DSN1 = dsn_of(ENV1)
DSN2 = dsn_of(ENV2)


def sql(dsn, q):
    r = subprocess.run(["psql", dsn, "-tAqc", q], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(r.stderr.strip() + "\nSQL: " + q)
    return r.stdout.strip()


def one(dsn, q, default=""):
    v = [ln for ln in sql(dsn, q).splitlines() if ln.strip()]
    return v[0] if v else default


def allrows(dsn, q):
    return [ln for ln in sql(dsn, q).splitlines() if ln.strip()]


def call(base, method, path, body=None, token=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(base + "/api/v1" + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=60) as resp:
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


def code_of(d):
    return (d or {}).get("error", {}).get("code", "")


def healthz(base):
    try:
        with urllib.request.urlopen(base + "/healthz", timeout=10) as r:
            return r.status, json.loads(r.read())
    except Exception as e:  # noqa: BLE001
        return 0, {"err": str(e)}


def mint_admin(base, dsn, username):
    call(base, "POST", "/register", {"username": username, "password": PW, "phone": ""})
    aid = one(dsn, "SELECT id FROM accounts WHERE username='%s' LIMIT 1" % username)
    if not aid:
        return None, None
    sql(dsn, """UPDATE accounts SET account_status='active', role='admin', is_admin=true,
                       approved_at=now(), must_change_password=false WHERE id=%s""" % aid)
    st, body = call(base, "POST", "/login", {"username": username, "password": PW})
    return aid, (body.get("token") if st == 200 else None)


def drop_admin(dsn, username):
    for aid in allrows(dsn, "SELECT id FROM accounts WHERE username='%s'" % username):
        for q in (
            "DELETE FROM sessions WHERE account_id=%s" % aid,
            "DELETE FROM admin_audit WHERE admin_id=%s" % aid,
            "UPDATE admin_audit SET target_id = NULL WHERE target_id=%s" % aid,
            "DELETE FROM accounts WHERE id=%s" % aid,
        ):
            try:
                sql(dsn, q)
            except Exception as e:  # noqa: BLE001
                print("（清理管理员 %s：%s）" % (aid, str(e).splitlines()[0]))


def peer(src_base, src_tok, src_dsn, dst_base, dst_node_id):
    """让 src 认识 dst：探测 → 采信指纹 → 写进清单。"""
    st, pr = call(src_base, "POST", "/admin/federation/probe", {"url": dst_base}, token=src_tok)
    if st != 200:
        return False, {"probe": st, "body": pr}
    st, body = call(src_base, "POST", "/admin/federation/nodes", {
        "url": dst_base,
        "expected_pubkey": pr.get("pubkey", ""),
        "accept": True,
    }, token=src_tok)
    if st not in (200, 201):
        return False, {"add": st, "body": body}
    st, body = call(src_base, "POST", "/admin/federation/publish", {}, token=src_tok)
    return st == 200, {"publish": st, "body": body}


def reset_peer(dsn, peer_node):
    """把接收端上属于对端的副本清空，并重置同步游标（下次必走全量）。"""
    for q in (
        "DELETE FROM federation_outbox WHERE target_node = %d" % peer_node,
        "DELETE FROM federation_peers WHERE node_id = %d" % peer_node,
        "DELETE FROM accounts WHERE home_node = %d" % peer_node,
    ):
        sql(dsn, q)


def seed_source(dsn):
    """在源节点灌 SEED_N 个账号，口令哈希直接借用管理员的（口令已知，便于验登录）。"""
    n = int(one(dsn, "SELECT count(*) FROM accounts WHERE username LIKE '%s%%'" % PREFIX) or 0)
    if n >= SEED_N:
        return n
    sql(dsn, """
        INSERT INTO accounts (
            id, username, username_norm, password_hash, nickname,
            account_status, role, is_admin, must_change_password,
            approved_at, created_at, updated_at,
            searchable_by_username, searchable_by_nickname, searchable_by_phone,
            apply_note, account_kind, home_node, home_realm, fed_seq)
        SELECT (%d::bigint << 43) + g,
               '%s' || lpad(g::text, 4, '0'),
               '%s' || lpad(g::text, 4, '0'),
               (SELECT password_hash FROM accounts WHERE username = '%s'),
               '分页种子' || g,
               'active', 'user', false, false,
               now(), now(), now(),
               true, false, false, '', 'human', 1, 'main', 0
          FROM generate_series(%d, %d) g
        ON CONFLICT (id) DO NOTHING""" % (1, PREFIX, PREFIX_NORM, ADM1, SEED_BASE, SEED_BASE + SEED_N - 1))
    return int(one(dsn, "SELECT count(*) FROM accounts WHERE username LIKE '%s%%'" % PREFIX) or 0)


def count(dsn, where):
    return int(one(dsn, "SELECT count(*) FROM accounts WHERE " + where) or 0)


def kick_sync(base, token):
    """点一下强制同步，但**不看结果**。

    这个接口是同步执行的，而 http.Server 的 WriteTimeout 是 15 秒，
    账号一多必然被切断（客户端只看到「连接被关闭」）。后台同步循环
    （默认 10 秒一轮）才是真正保证完成的那条路径，所以结果一律靠轮询。
    """
    try:
        call(base, "POST", "/admin/federation/sync", {}, token=token)
    except Exception:  # noqa: BLE001
        pass


def wait_for(pred, timeout_s):
    """每 2 秒试一次，最多 timeout_s 秒。返回是否在超时前满足。"""
    deadline = time.time() + timeout_s
    while time.time() < deadline:
        try:
            if pred():
                return True
        except Exception:  # noqa: BLE001
            pass
        time.sleep(2)
    try:
        return bool(pred())
    except Exception:  # noqa: BLE001
        return False


def main():
    print("=== 环境 ===")
    ok_all = True
    for name, base in (("n1", N1), ("n2", N2)):
        st, h = healthz(base)
        check("0.%s 节点在线、数据库可用（%s）" % (name, name), st == 200 and h.get("database") == "up",
              h)
        if st != 200:
            ok_all = False
    if not ok_all:
        return finish()

    # ── 1. 一次性管理员 ──
    adm1, tok1 = mint_admin(N1, DSN1, ADM1)
    adm2, tok2 = mint_admin(N2, DSN2, ADM2)
    check("1. 两个节点各拿到管理员 token", bool(tok1) and bool(tok2),
          {"n1": adm1, "n2": adm2})
    if not (tok1 and tok2):
        return finish()

    # ── 2. 互加清单 ──
    ok1, d1 = peer(N1, tok1, DSN1, N2, 2)
    ok2, d2 = peer(N2, tok2, DSN2, N1, 1)
    check("2. 两个节点互相出现在清单里", ok1 and ok2, {"n1": d1, "n2": d2})
    st, man1 = call(N1, "GET", "/federation/manifest")
    st2, man2 = call(N2, "GET", "/federation/manifest")
    ids1 = sorted(n["id"] for n in man1.get("nodes", []))
    ids2 = sorted(n["id"] for n in man2.get("nodes", []))
    # 不要求「恰好两个节点」：清单会被对端**采纳**，所以测试节点可能顺带继承
    # 网络里其它节点（比如生产 n0）。这里只要求两个测试节点互相可见。
    check("3. 两边清单都同时含 n1 与 n2",
          {"n1", "n2"} <= set(ids1) and {"n1", "n2"} <= set(ids2),
          {"n1": ids1, "n2": ids2})
    # 🔴 真正的阻断条件：n1 若在清单里被吊销，n2 会直接跳过它，同步一条都不会发生。
    # 这种状态通常来自「上一轮在生产上把 n1 摘掉，n1 又采纳了那份清单」——
    # 修法是清掉两个测试节点的 federation_manifest/federation_peers 再重启。
    check("4. n1 未被吊销（否则 n2 会跳过它）", "n1" not in (man2.get("revoked") or []),
          {"n2_revoked": man2.get("revoked"),
           "hint": "清空两个测试节点的 federation_manifest 与 federation_peers 后重启"})

    # ── 4. 灌种子 + 清空接收端（下次必走全量）──
    seeded = seed_source(DSN1)
    check("5. 源节点有 %d 个自有账号（跨 2 页）" % SEED_N, seeded >= SEED_N, seeded)
    reset_peer(DSN2, 1)
    check("6. 接收端已清空对端副本与游标", one(DSN2, "SELECT count(*) FROM federation_peers") == "0",
          one(DSN2, "SELECT count(*) FROM federation_peers"))

    # ── 6. 等同步完成 ──
    # 不依赖 POST /admin/federation/sync 的响应：那个接口是同步执行的，
    # 而 http.Server 的 WriteTimeout 是 15 秒，拉 600 个账号必然超时被切断 ——
    # 客户端看到「连接被关闭」，但后台其实正在同步（本轮记作 P4 待修的已知问题）。
    # 这里改成「点一下（失败也忽略）+ 轮询到预期状态」，走的正是生产的后台循环。
    kick_sync(N2, tok2)
    reached = wait_for(lambda: count(DSN2, "home_node=1 AND deleted_at IS NULL") >= SEED_N, 180)
    check("7. 接收端在 180 秒内完成首轮全量同步", reached,
          {"copies": count(DSN2, "home_node=1 AND deleted_at IS NULL")})

    # ── 7. 核心断言：一个都不许被降级 ──
    live = int(one(DSN2, "SELECT count(*) FROM accounts WHERE home_node=1 AND deleted_at IS NULL") or 0)
    dead = int(one(DSN2, "SELECT count(*) FROM accounts WHERE home_node=1 AND deleted_at IS NOT NULL") or 0)
    total = int(one(DSN2, "SELECT count(*) FROM accounts WHERE home_node=1") or 0)
    check("8. 🔴 全部 %d 个账号都落到接收端（跨页没漏）" % SEED_N, total >= SEED_N,
          {"total": total, "live": live, "dead": dead})
    check("9. 🔴 没有账号被误降级（旧实现在这里会有 %d 个）" % (SEED_N - SEED_N % 500),
          dead == 0, {"dead": dead, "live": live})

    cursor = one(DSN2, "SELECT cursor FROM federation_peers WHERE node_id=1")
    digest = one(DSN2, "SELECT digest FROM federation_peers WHERE node_id=1")
    check("10. 同步进度已保存（游标与摘要非空）", bool(cursor) and bool(digest),
          {"cursor": cursor, "digest": digest})

    # ── 11. 副本能在接收端登录（证明是真副本，不是空壳）──
    # 双节点的账号副本必须带 password_hash 才能异地登录（P1 的全部意义）。
    # 先比哈希再试登录：只报「登录失败」看不出是哈希没同步还是口令不对。
    # 注意基线用 live（含源节点的管理员账号，它同样是 home_node=1），
    # 不能拿 SEED_N 硬比 —— 管理员也会被同步过来。
    probe_user = PREFIX + str(SEED_BASE).zfill(4)
    h1 = one(DSN1, "SELECT password_hash FROM accounts WHERE username='%s'" % probe_user)
    h2 = one(DSN2, "SELECT password_hash FROM accounts WHERE username='%s'" % probe_user)
    check("11. 副本密码哈希与源节点一致", bool(h1) and h1 == h2,
          {"n1": h1[:24], "n2": h2[:24]})
    st, lg = call(N2, "POST", "/login", {"username": probe_user, "password": PW})
    check("12. 副本能在 n2 登录（跨节点登录基线）", st == 200,
          {"status": st, "code": code_of(lg), "user": probe_user})

    # ── 12. 源节点硬删 5 个 ──
    victims = [SEED_BASE + i for i in range(5)]
    ids = ",".join(str((1 << 43) + v) for v in victims)
    sql(DSN1, "DELETE FROM sessions WHERE account_id IN (%s)" % ids)
    sql(DSN1, "DELETE FROM accounts WHERE id IN (%s)" % ids)
    left = int(one(DSN1, "SELECT count(*) FROM accounts WHERE username LIKE '%s%%'" % PREFIX) or 0)
    check("13. 源节点已硬删 5 个（剩 %d）" % (SEED_N - 5), left == SEED_N - 5, left)

    # ── 13. 再同步一轮：删除必须传播 ──
    kick_sync(N2, tok2)
    reached = wait_for(
        lambda: count(DSN2, "home_node=1 AND deleted_at IS NOT NULL") == 5, 180)
    check("14. 接收端在 180 秒内发现这 5 个删除", reached,
          {"dead": count(DSN2, "home_node=1 AND deleted_at IS NOT NULL")})

    dead_ids = allrows(DSN2, "SELECT id::text FROM accounts WHERE home_node=1 AND deleted_at IS NOT NULL")
    expect = set(str((1 << 43) + v) for v in victims)
    check("15. 🔴 正好降级这 5 个（删除跨节点传播）", set(dead_ids) == expect,
          {"got": sorted(dead_ids), "want": sorted(expect)})
    live2 = int(one(DSN2, "SELECT count(*) FROM accounts WHERE home_node=1 AND deleted_at IS NULL") or 0)
    check("16. 其余账号仍是活的（%d）" % (live - 5), live2 == live - 5,
          {"live": live2, "want": live - 5})

    # ── 16. 被删的人登不进去了 ──
    st, lg = call(N2, "POST", "/login", {"username": probe_user, "password": PW})
    check("17. 🔴 被删副本在 n2 上登不进（不再是 200）", st != 200,
          {"status": st, "code": code_of(lg), "user": probe_user})

    # ── 17. 墓碑不再占用用户名（0028 的语义在真库上复核）──
    idx = one(DSN2, """SELECT indexdef FROM pg_indexes
                        WHERE tablename='accounts' AND indexname='accounts_realm_username_uq'""")
    check("18. 接收端的唯一索引也是部分索引", "WHERE (deleted_at IS NULL)" in idx, idx)

    return finish()


def cleanup():
    for dsn in (DSN1, DSN2):
        try:
            sql(dsn, "DELETE FROM sessions WHERE account_id IN (SELECT id FROM accounts WHERE username LIKE '%s%%')" % PREFIX)
            sql(dsn, "DELETE FROM accounts WHERE username LIKE '%s%%'" % PREFIX)
        except Exception as e:  # noqa: BLE001
            print("（清理种子：%s）" % str(e).splitlines()[0])
    drop_admin(DSN1, ADM1)
    drop_admin(DSN2, ADM2)
    for dsn in (DSN1, DSN2):
        for q in ("DELETE FROM federation_outbox", "DELETE FROM federation_peers"):
            try:
                sql(dsn, q)
            except Exception as e:  # noqa: BLE001
                print("（清理队列：%s）" % str(e).splitlines()[0])


def finish():
    print()
    ok = sum(1 for _, o, _ in results if o)
    bad = len(results) - ok
    print("=== 汇总：%d 项，通过 %d，失败 %d ===" % (len(results), ok, bad))
    if KEEP:
        print("QA_KEEP=1，保留现场（种子与管理员都还在库里）。")
    else:
        cleanup()
    if bad:
        print("有失败项，见上面的 FAIL 行。")
        sys.exit(1)
    print("全部通过。")


if __name__ == "__main__":
    main()
