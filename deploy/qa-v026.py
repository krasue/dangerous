#!/usr/bin/env python3
"""墓碑治理验收（v0.26.0 / P4-1）—— 生产单节点部分。

验的是「注销的账号不再占着用户名」这条链，以及它必须配套的那个排序改动：

  注销 alice → 同一用户名重新注册（旧索引下必 409）→ 用新口令能登进去
  → 管理员按用户名改角色改到的是**新账号**，不是墓碑。

为什么不能只靠单测：
  - 唯一索引是数据库对象，Go 侧看不到；索引写错了代码照样编译、单测照样绿。
  - 「登录取到哪一行」是 ORDER BY 在真数据下的行为，只有库里同时存在
    墓碑 + 活口时才有意义。
  - 这一版最危险的失败模式是「注册成功但登不进去」，必须在真实的
    register → login → set-role 路径上验。

双节点的分页对账另见 deploy/qa-v026-paging.py（要两个一次性测试节点）。

用法：python3 deploy/qa-v026.py
"""
import json
import os
import subprocess
import sys
import urllib.error
import urllib.request

N0 = os.environ.get("N0", "http://127.0.0.1:8081")
ENV0 = os.environ.get("ENV0", os.path.expanduser("~/.config/dangerous/server.env"))

PW1 = "QaTomb!Pass01"     # 第一次注册（随后被注销）的口令
PW2 = "QaTomb!Pass02"     # 同名重新注册的口令 —— 两条口令不同才能证明取到哪一行
ADM = "qa26_adm"
BOB = "qa26_bob"
PHONE = {ADM: "13900000061"}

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


def sql(q):
    r = subprocess.run(["psql", DSN0, "-tAqc", q], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(r.stderr.strip() + "\nSQL: " + q)
    return r.stdout.strip()


def one(q, default=""):
    v = [ln for ln in sql(q).splitlines() if ln.strip()]
    return v[0] if v else default


def allrows(q):
    return [ln for ln in sql(q).splitlines() if ln.strip()]


def call(method, path, body=None, token=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(N0 + "/api/v1" + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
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


def healthz():
    try:
        with urllib.request.urlopen(N0 + "/healthz", timeout=10) as r:
            return r.status, json.loads(r.read())
    except Exception as e:  # noqa: BLE001
        return 0, {"err": str(e)}


def mint_admin(username):
    call("POST", "/register", {"username": username, "password": PW1,
                               "phone": PHONE.get(username, "")})
    aid = one("SELECT id FROM accounts WHERE username = '%s' LIMIT 1" % username)
    if not aid:
        return None, None
    sql("""UPDATE accounts SET account_status='active', role='admin', is_admin=true,
                  approved_at=now(), must_change_password=false WHERE id=%s""" % aid)
    st, body = call("POST", "/login", {"username": username, "password": PW1})
    return aid, (body.get("token") if st == 200 else None)


def drop_account(aid):
    for q in (
        "DELETE FROM switch_ticket_uses WHERE account_id=%s" % aid,
        "DELETE FROM sessions WHERE account_id=%s" % aid,
        "DELETE FROM friendships WHERE owner_id=%s OR friend_id=%s" % (aid, aid),
        "DELETE FROM friend_requests WHERE from_id=%s OR to_id=%s" % (aid, aid),
        "DELETE FROM message_mentions WHERE account_id=%s" % aid,
        "DELETE FROM conversation_reads WHERE account_id=%s" % aid,
        "DELETE FROM conversation_prefs WHERE account_id=%s" % aid,
        "DELETE FROM devices WHERE account_id=%s" % aid,
        "DELETE FROM push_subscriptions WHERE account_id=%s" % aid,
        "DELETE FROM avatars WHERE account_id=%s" % aid,
        "DELETE FROM message_deliveries WHERE account_id=%s" % aid,
        "DELETE FROM admin_audit WHERE admin_id=%s" % aid,
        "UPDATE admin_audit SET target_id = NULL WHERE target_id=%s" % aid,
        "UPDATE accounts SET approved_by = NULL WHERE approved_by=%s" % aid,
        "DELETE FROM accounts WHERE id=%s" % aid,
    ):
        try:
            sql(q)
        except Exception as e:  # noqa: BLE001
            print("（清理 %s：%s）" % (aid, str(e).splitlines()[0]))


def cleanup():
    ids = allrows("SELECT id FROM accounts WHERE username IN ('%s','%s')" % (ADM, BOB))
    for aid in ids:
        drop_account(aid)


def main():
    print("=== 环境 ===")
    st, h = healthz()
    check("0. 节点在线且数据库可用", st == 200 and h.get("database") == "up", h)
    if st != 200:
        return finish()
    print("    版本 %s" % h.get("version"))

    cleanup()

    # ── 1. 索引必须是部分索引 ──
    idx = one("""SELECT indexdef FROM pg_indexes
                  WHERE tablename='accounts' AND indexname='accounts_realm_username_uq'""")
    check("1. 用户名唯一索引仍是 (home_realm, username_norm)", "home_realm, username_norm" in idx,
          idx)
    check("2. 🔴 唯一索引带 WHERE deleted_at IS NULL（墓碑不占名）",
          "WHERE (deleted_at IS NULL)" in idx, idx)

    adm_id, adm_tok = mint_admin(ADM)
    check("3. 造出一次性管理员", bool(adm_tok), adm_id)
    if not adm_tok:
        return finish()

    # ── 4. 建一个普通账号 ──
    st, reg = call("POST", "/register", {"username": BOB, "password": PW1, "phone": ""})
    bob1 = one("SELECT id FROM accounts WHERE username='%s' LIMIT 1" % BOB)
    sql("""UPDATE accounts SET account_status='active', role='user', is_admin=false,
                  approved_at=now(), must_change_password=false WHERE id=%s""" % bob1)
    check("4. 首次注册成功", st == 201 and bool(bob1), {"status": st, "body": reg, "id": bob1})

    st, lg = call("POST", "/login", {"username": BOB, "password": PW1})
    check("5. 旧账号能登录（基线）", st == 200, {"status": st, "code": code_of(lg)})

    # ── 6. 注销（软删）──
    st, body = call("POST", "/admin/users/%s/soft-delete" % bob1,
                    {"reason": "qa-v026 注销验证"}, token=adm_tok)
    tomb = one("SELECT deleted_at IS NOT NULL FROM accounts WHERE id=%s" % bob1)
    check("6. 注销接口成功且写入了 deleted_at", st == 200 and tomb == "t", {"status": st, "body": body})

    st, lg = call("POST", "/login", {"username": BOB, "password": PW1})
    check("7. 注销后旧账号登不进（401）", st == 401, {"status": st, "code": code_of(lg)})

    # ── 8. 同名重新注册：这是整版的核心 ──
    st, reg2 = call("POST", "/register", {"username": BOB, "password": PW2, "phone": ""})
    bob2 = one("""SELECT id FROM accounts
                   WHERE username='%s' AND deleted_at IS NULL LIMIT 1""" % BOB)
    check("8. 🔴 注销后同名可重新注册（旧索引下必 409 username_taken）",
          st == 201 and bool(bob2) and bob2 != bob1,
          {"status": st, "code": code_of(reg2), "new_id": bob2, "old_id": bob1})

    if not bob2:
        return finish()

    sql("""UPDATE accounts SET account_status='active', role='user', is_admin=false,
                  approved_at=now(), must_change_password=false WHERE id=%s""" % bob2)

    # 注意：不能按 username_norm 查 —— normalize.Username 会去掉下划线
    # （qa26_bob → qa26bob），QA 里自己拼 norm 必然查空。
    rows = allrows("SELECT id FROM accounts WHERE username='%s' ORDER BY id" % BOB)
    check("9. 库里同时留着墓碑与新账号（墓碑可追溯，不物理删）",
          len(rows) == 2 and str(bob1) in rows and str(bob2) in rows, rows)

    # ── 10. 登录取到的是新账号 ──
    st, lg = call("POST", "/login", {"username": BOB, "password": PW2})
    check("10. 🔴 新口令能登录（排序取到了活口而不是墓碑）", st == 200,
          {"status": st, "code": code_of(lg)})

    st, lg = call("POST", "/login", {"username": BOB, "password": PW1})
    check("11. 🔴 旧口令登不进（墓碑里的旧哈希不能继续生效）", st == 401,
          {"status": st, "code": code_of(lg)})

    # ── 12. 管理员按用户名操作命中的是新账号 ──
    st, body = call("POST", "/admin/set-role", {"username": BOB, "role": "approver"},
                    token=adm_tok)
    r_new = one("SELECT role FROM accounts WHERE id=%s" % bob2)
    r_old = one("SELECT role FROM accounts WHERE id=%s" % bob1)
    check("12. 🔴 按用户名改角色改到新账号，墓碑不动",
          st == 200 and r_new == "approver" and r_old == "user",
          {"status": st, "code": code_of(body), "new_role": r_new, "tomb_role": r_old})

    # ── 13. 审计留痕 ──
    n = one("SELECT count(*) FROM admin_audit WHERE target_id=%s OR target_id=%s"
            % (bob1, bob2))
    check("13. 注销与改角色都写了审计（墓碑相关操作可追溯）", int(n or 0) >= 2, n)

    # ── 14. 墓碑不出现在搜索里 ──
    st, sr = call("POST", "/users/search", {"q": BOB}, token=adm_tok)
    ids = [str(x.get("id")) for x in (sr.get("results") or [])]
    check("14. 搜索只返回新账号，不返回墓碑", st == 200 and bob2 in ids and bob1 not in ids,
          {"status": st, "ids": ids})

    return finish()


def finish():
    print()
    ok = sum(1 for _, o, _ in results if o)
    bad = len(results) - ok
    print("=== 汇总：%d 项，通过 %d，失败 %d ===" % (len(results), ok, bad))
    # 清理：临时管理员与 bob 两个 id 都删掉（含墓碑），保持生产库干净。
    cleanup()
    if bad:
        print("有失败项，见上面的 FAIL 行。")
        sys.exit(1)
    print("全部通过。")


if __name__ == "__main__":
    main()
