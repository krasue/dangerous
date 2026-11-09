#!/usr/bin/env python3
"""双节点联邦真跑验收（回环形态）—— P0/P1 的跨机路径。

为什么需要它：单机脚本（qa-v022/qa-v023）只能证明「我的接口自己说得通」。
真正会出问题的地方全在**两台机器之间**：清单互相采纳、签名验得过、
游标推进、密码哈希真的搬过去了、封禁真的传过去了。
这些在单节点上一条都验不出来。

本脚本在**同一台 Pi 上**跑两个节点：
  n0 = 生产那个（127.0.0.1:8081，库 dangerous）
  n1 = 测试用（127.0.0.1:8082，库 dangerous_n1，端口 5433 的独立 PG 集群）
两者通过 127.0.0.1 互连 —— s2s.checkScheme 对回环地址放行 http，
就是为了这个场景。

前置：n1 已按 deploy/fed-test-n1.md 搭好并在跑。
用法：python3 deploy/qa-federation-2node.py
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
ADM0 = "qa_fed_adm0"
ADM1 = "qa_fed_adm1"
ALICE = "qa_fed_alice"
PHONE_ALICE = "13900000031"

results = []


def check(name, ok, detail=""):
    results.append((name, bool(ok), detail))
    print(("PASS " if ok else "FAIL ") + name
          + (("  → " + str(detail)) if detail and not ok else ""))


def skip(name, reason):
    results.append((name, None, reason))
    print("SKIP " + name + "  → " + reason)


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


def code_of(d):
    err = d.get("error") if isinstance(d, dict) else None
    return err.get("code") if isinstance(err, dict) else err


def healthz(base):
    """healthz 在站点根上，不在 /api/v1 下 —— 单独走一条。"""
    try:
        with urllib.request.urlopen(base + "/healthz", timeout=10) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        return e.code, {}
    except Exception:  # noqa: BLE001
        return 0, {}


def msg_of(d):
    err = d.get("error") if isinstance(d, dict) else None
    return (err.get("message") if isinstance(err, dict) else "") or ""


def mint_admin(base, dsn, username):
    """注册一个号再用 SQL 提成管理员，换到 token。

    不用现成 admin：n0 的 admin 口令在别人手里、首登还要改密；
    n1 的 admin 是新种子号，同样卡在强制改密。造临时号最省事且用完就删。
    """
    api(base, "POST", "/register", {"username": username, "password": PW})
    aid = sql(dsn, "SELECT id FROM accounts WHERE username = '%s' LIMIT 1" % username)
    if not aid:
        return None, None, None
    sql(dsn, """UPDATE accounts SET account_status='active', role='admin', is_admin=true,
                       approved_at=now(), must_change_password=false WHERE id=%s""" % aid)
    st, body = api(base, "POST", "/login", {"username": username, "password": PW})
    return aid, body.get("token") if st == 200 else None, st


def wait_for(fn, timeout=40, every=1.5):
    """轮询等一个条件成立。返回 (ok, 最后一次的值)。

    绝不用固定 sleep：同步是异步的，固定等待要么白等要么不够，
    而「不够」会被误判成「联动失败」。
    """
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        ok, last = fn()
        if ok:
            return True, last
        time.sleep(every)
    return False, last


def cleanup():
    # 两边都要清：临时账号在 n0 上硬删后，n1 上的副本会变成墓碑，
    # 而墓碑仍然占着用户名（realm 内唯一索引对墓碑同样生效）。
    # 只清一侧的话，下次跑「同名重新注册」会撞上自己上次留下的墓碑。
    for dsn, users in ((DSN0, (ADM0, ALICE)), (DSN1, (ADM1, ADM0, ALICE))):
        for u in users:
            try:
                ids = rows(dsn, "SELECT id FROM accounts WHERE username = '%s'" % u)
            except Exception:  # noqa: BLE001
                continue
            for aid in ids:
                try:
                    sql(dsn, "DELETE FROM admin_audit WHERE admin_id = %s" % aid)
                    sql(dsn, "UPDATE admin_audit SET target_id = NULL WHERE target_id = %s" % aid)
                    sql(dsn, "DELETE FROM sessions WHERE account_id = %s" % aid)
                    sql(dsn, "DELETE FROM accounts WHERE id = %s" % aid)
                except Exception as e:  # noqa: BLE001
                    print("（清理 %s/%s 出错：%s）" % (u, aid, e))


def self_id(base):
    """节点自己的号，取自 /federation/status。

    不能拿 manifest.nodes[0].id 当自己：清单是**全网一份**，里面按 id 排序，
    n0 永远排第一；而且发布者可能是别的节点。只有 status 回答「我是谁」。
    """
    st, body = api(base, "GET", "/federation/status")
    return body.get("node_id", "?") if st == 200 else "?"


def main():
    print("=== 双节点联邦真跑（n0 生产 :8081 ↔ n1 测试 :8082）===")

    # ── 0. 两个节点都在 ────────────────────────────────────
    st0, h0 = healthz(N0)
    st1, h1 = healthz(N1)
    if st0 != 200 or st1 != 200:
        check("0. 两个节点都在线", False, {"n0": [st0, h0], "n1": [st1, h1]})
        return
    check("0. 两个节点都在线（%s / %s）" % (h0.get("version"), h1.get("version")), True)

    id0 = self_id(N0)
    id1 = self_id(N1)
    check("1. 节点号不同（%s / %s）" % (id0, id1), id0 != id1 and id0 != "?" and id1 != "?",
          {"n0": id0, "n1": id1})

    _, m0 = api(N0, "GET", "/federation/manifest")
    _, m1 = api(N1, "GET", "/federation/manifest")
    realm0 = next((n["realm"] for n in m0.get("nodes", []) if n["id"] == id0), "")
    realm1 = next((n["realm"] for n in m1.get("nodes", []) if n["id"] == id1), "")
    check("1b. 两边 realm 相同（跨域不互通）", bool(realm0) and realm0 == realm1,
          {"n0": realm0, "n1": realm1})

    # ── 1. 造两个临时管理员 ────────────────────────────────
    aid0, tok0, s0 = mint_admin(N0, DSN0, ADM0)
    aid1, tok1, s1 = mint_admin(N1, DSN1, ADM1)
    if not tok0 or not tok1:
        check("2. 两边都拿到管理员 token", False, {"n0": s0, "n1": s1})
        return
    check("2. 两边都拿到管理员 token", True)

    # ── 2. 互相 probe：确认对面是「危险」的节点且自签有效 ──
    n1_addr = "http://127.0.0.1:8082"
    n0_addr = "http://127.0.0.1:8081"
    st, pr1 = api(N0, "POST", "/admin/federation/probe", {"url": n1_addr}, token=tok0)
    check("3. n0 能 probe 到 n1", st == 200, {"status": st, "body": pr1})
    if st == 200:
        # 🔴 这里原本断言 self_signed。网络收敛之后「对端提供的是谁签的清单」
        # 取决于谁最后发布过 —— n0 改一次地址，n1 对外给的就是 n0 签的那份。
        # 判据必须是 verified（自签 **或** 已被本机信任的节点签过），
        # 否则本脚本第二次跑（此时清单已收敛）就会红，而系统其实完全正常。
        check("3b. n1 的清单签名可信（自签，或被已信任节点签过）",
              pr1.get("verified") is True,
              {"self_signed": pr1.get("self_signed"),
               "trusted_by_us": pr1.get("trusted_by_us"),
               "signed_by": pr1.get("signed_by")})
        check("3c. probe 认出的节点号与清单一致", pr1.get("node_id") == id1, pr1.get("node_id"))
        # 身份必须取自对端自己的 status，而不是清单的 issued_by。
        # 取错时 node_id 会等于发布者、is_self 变成 true，加入节点直接 409。
        check("3d. 🔴 身份取自对端 status（不认成自己）",
              pr1.get("is_self") is False, {"node_id": pr1.get("node_id"),
                                            "issued_by": pr1.get("issued_by"),
                                            "is_self": pr1.get("is_self")})
        check("3e. 指纹为 6 组 4 位十六进制",
              len(pr1.get("fingerprint", "")) == 29, pr1.get("fingerprint"))

    st, pr0 = api(N1, "POST", "/admin/federation/probe", {"url": n0_addr}, token=tok1)
    check("4. n1 能 probe 到 n0", st == 200, {"status": st, "body": pr0})

    # ── 3. 双向加入（互相信任的起点）──────────────────────
    if pr1.get("verified"):
        st, add = api(N0, "POST", "/admin/federation/nodes",
                      {"url": n1_addr, "expected_pubkey": pr1["pubkey"], "accept": True},
                      token=tok0)
        check("5. n0 把 n1 加进清单", st == 200, {"status": st, "body": add})
    if pr0:
        st, add = api(N1, "POST", "/admin/federation/nodes",
                      {"url": n0_addr, "expected_pubkey": pr0.get("pubkey", ""), "accept": True},
                      token=tok1)
        check("5b. n1 把 n0 加进清单", st == 200, {"status": st, "body": add})

    # 清单互相采纳：各自 force sync 会先把对端更新的清单拉下来。
    for base, tok, name in ((N0, tok0, "n0"), (N1, tok1, "n1")):
        st, sy = api(base, "POST", "/admin/federation/sync", {}, token=tok)
        check("6. %s 强制同步跑通" % name, st == 200, {"status": st, "body": sy})

    _, m0 = api(N0, "GET", "/federation/manifest")
    _, m1 = api(N1, "GET", "/federation/manifest")
    check("7. n0 的清单里有 n1", any(n["id"] == id1 for n in m0.get("nodes", [])),
          [n["id"] for n in m0.get("nodes", [])])
    check("7b. n1 的清单里有 n0", any(n["id"] == id0 for n in m1.get("nodes", [])),
          [n["id"] for n in m1.get("nodes", [])])

    # ── 4. 目录真的搬过去了 ────────────────────────────────
    own0 = rows(DSN0, """SELECT username FROM accounts
                          WHERE home_node = 0 AND deleted_at IS NULL""")
    # 跨节点同名：两节点各自 seed 了一个 admin，同一个 realm 里用户名是唯一的，
    # 同步时必然有一边落不进去。按设计「不覆盖、不改名」，所以先从期望集合里
    # 排掉并单独报出来 —— 这不是同步失败，是必须由人来决定改哪一边。
    local1 = set(rows(DSN1, "SELECT username FROM accounts WHERE home_node = 1"))
    conflicts = sorted(set(u for u in own0 if u in local1))
    want = set(u for u in own0 if u not in local1)

    def copies_ok():
        got = set(rows(DSN1, """SELECT username FROM accounts
                                 WHERE home_node = 0 AND deleted_at IS NULL"""))
        return got == want, {"缺": sorted(want - got), "多": sorted(got - want)}

    ok, diff = wait_for(copies_ok, timeout=60)
    check("8. n0 的账号全部出现在 n1（%d 个）" % len(want), ok, diff)
    if conflicts:
        skip("8d. 跨节点同名账号（%s）" % "、".join(conflicts),
             "两节点各有一个同名账号，按设计不覆盖不改名，需人工在其中一侧改名")

    # 游标必须真的落库。落了库才不会每轮全量重拉 —— 迁移 0023 曾把
    # federation_peers.node_id 限成 1..1023，n1 存「拉到 n0 的哪儿了」直接被
    # CHECK 拦掉，账号照样同步、界面上却永远 never_synced（0024 修）。
    def cursor_saved():
        n = rows(DSN1, """SELECT node_id FROM federation_peers
                           WHERE node_id = 0 AND cursor > 0 AND digest <> ''""")
        return n == ["0"], n

    ok, last = wait_for(cursor_saved, timeout=60)
    check("8e. 🔴 对端 n0 的游标与摘要已落库（0 号节点也允许有进度行）", ok, last)

    # 密码哈希必须逐字节一致，否则「在 A 注册能在 Pi 登录」就不成立。
    hash_match = sql(DSN0, "SELECT password_hash FROM accounts WHERE username = '%s'" % ADM0)
    hash_copy = sql(DSN1, "SELECT password_hash FROM accounts WHERE username = '%s'" % ADM0)
    check("8b. 密码哈希逐字节一致（跨节点登录的前提）",
          bool(hash_match) and hash_match == hash_copy,
          {"n0": hash_match[:16] + "…" if hash_match else "", "n1": hash_copy[:16] + "…" if hash_copy else ""})

    # 手机号密文绝不跨节点（各节点 KEK 不同，搬过去解不开）。
    phone_leak = rows(DSN1, """SELECT count(*) FROM accounts
                                WHERE home_node = 0 AND phone_cipher IS NOT NULL""")
    check("8c. n0 的账号在 n1 上没有手机号密文", phone_leak == ["0"], phone_leak)

    # ── 5. 跨节点登录：这才是 P1 的承诺 ────────────────────
    cleanup_alice()
    st, _ = api(N0, "POST", "/register",
                {"username": ALICE, "password": PW, "phone": PHONE_ALICE})
    check("9. 在 n0 注册新账号", st in (200, 201), st)

    ok, _ = wait_for(lambda: (sql(DSN1, "SELECT count(*) FROM accounts WHERE username='%s'" % ALICE) == "1", None))
    check("9b. 该账号在 10 秒级内出现在 n1", ok,
          sql(DSN1, "SELECT count(*) FROM accounts WHERE username='%s'" % ALICE))

    st, body = api(N1, "POST", "/login", {"username": ALICE, "password": PW})
    check("10. 未批准时在 n1 登录被拦（状态也同步过来了）", st == 403,
          {"status": st, "code": code_of(body)})

    # 在 n0 批准（用临时管理员）
    st, body = api(N0, "POST", "/admin/review", {"username": ALICE, "action": "approve"}, token=tok0)
    check("11. n0 批准该账号", st == 200, {"status": st, "body": body})

    def alice_can_login_on_n1():
        s, b = api(N1, "POST", "/login", {"username": ALICE, "password": PW})
        return s == 200, {"status": s, "code": code_of(b)}

    ok, last = wait_for(alice_can_login_on_n1, timeout=45)
    check("12. 🔴 在 n0 注册并批准的账号，能在 n1 用同一口令登录", ok, last)

    if ok:
        st, lb = api(N1, "POST", "/login", {"username": ALICE, "password": PW + "x"})
        check("12b. n1 上错误口令仍然被拒（不是「一律放行」）", st == 401, st)

    # ── 6. 封禁必须传过去（安全语义，不是功能语义）─────────
    alice_id = sql(DSN0, "SELECT id FROM accounts WHERE username = '%s' LIMIT 1" % ALICE)
    st, body = api(N0, "POST", "/admin/users/%s/soft-delete" % alice_id, {"reason": "qa 联邦验收"}, token=tok0)

    def alice_blocked_on_n1():
        s, b = api(N1, "POST", "/login", {"username": ALICE, "password": PW})
        return s in (401, 403), {"status": s, "code": code_of(b)}

    if st == 200:
        ok, last = wait_for(alice_blocked_on_n1, timeout=45)
        check("13. 🔴 在 n0 封禁后，n1 上立即无法登录", ok, last)
    else:
        skip("13. 封禁传播", "n0 封禁失败（%s %s）" % (st, msg_of(body)))

    # ── 7. 越权与边界 ─────────────────────────────────────
    # n1 记下的 n0 地址必须与 n0 自己清单里写的一致（不能被谁悄悄改写）。
    n0_api = next((n["api"] for n in m0.get("nodes", []) if n["id"] == id0), "")
    st, man1 = api(N1, "GET", "/federation/manifest")
    n1_view_of_n0 = next((n["api"] for n in man1.get("nodes", []) if n["id"] == id0), "")
    check("14. n1 记下的 n0 地址与 n0 自己的清单一致（%s）" % n0_api,
          bool(n0_api) and n1_view_of_n0 == n0_api, {"n0 自报": n0_api, "n1 记的": n1_view_of_n0})

    st, nodes = api(N1, "GET", "/admin/federation/nodes", token=tok1)
    if st == 200:
        peer = next((n for n in nodes["nodes"] if n["id"] == id0), None)
        check("15. n1 记录了对 n0 的同步进度（游标 / 上次同步时间）",
              peer is not None and peer.get("last_sync_at") and peer.get("cursor", 0) > 0,
              peer)
        check("15b. 对端条目不是 never_synced", peer is not None and not peer.get("never_synced"), peer)

    # 强制同步必须幂等：再跑一轮不该重复插入（凭 id 冲突 + 归属守卫）。
    before = sql(DSN1, "SELECT count(*) FROM accounts")
    api(N1, "POST", "/admin/federation/sync", {}, token=tok1)
    api(N1, "POST", "/admin/federation/sync", {}, token=tok1)
    after = sql(DSN1, "SELECT count(*) FROM accounts")
    check("16. 重复同步不产生重复账号（幂等）", before == after, {"before": before, "after": after})


def cleanup_alice():
    for dsn in (DSN0, DSN1):
        try:
            ids = rows(dsn, "SELECT id FROM accounts WHERE username = '%s'" % ALICE)
        except Exception:  # noqa: BLE001
            continue
        for aid in ids:
            try:
                sql(dsn, "DELETE FROM admin_audit WHERE admin_id = %s" % aid)
                sql(dsn, "UPDATE admin_audit SET target_id = NULL WHERE target_id = %s" % aid)
                sql(dsn, "DELETE FROM sessions WHERE account_id = %s" % aid)
                sql(dsn, "DELETE FROM accounts WHERE id = %s" % aid)
            except Exception:  # noqa: BLE001
                pass


if __name__ == "__main__":
    try:
        main()
    finally:
        cleanup_alice()
        cleanup()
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
