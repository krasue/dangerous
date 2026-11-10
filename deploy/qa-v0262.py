#!/usr/bin/env python3
"""强制同步改异步的验收（v0.26.2 / P4-2 第 1 项）。

验的是这条链：POST 只下命令（202）→ GET 看进度 → 结果在 last 里落地。

为什么必须真打接口：
  - 「快」这件事没法从代码里读出来。这个接口原来同步执行，目录一大就撞
    http.Server 的 WriteTimeout=15s：客户端只看到连接被关闭，后台其实干完了。
    当时的验收脚本因此绕开响应、直接轮询数据库 —— 等于这条接口的返回值
    从来没被验过。
  - 「单飞」（同一时刻只跑一轮）在 HTTP 层的表现是 generation 不重号，
    这是运行时行为，不是静态属性。
  - 审计是异步写的：请求早已返回，行是后台那一轮结束时才落库。
    「请求成功但审计丢了」只有真跑才看得见。

注意：本脚本会在生产节点上真的触发一轮同步。单节点环境下它是空转
（没有对端可拉），但会写一条 federation_force_sync 审计 —— 收尾会清掉。

用法：python3 deploy/qa-v0262.py
"""
import json
import os
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request

N0 = os.environ.get("N0", "http://127.0.0.1:8081")
ENV0 = os.environ.get("ENV0", os.path.expanduser("~/.config/dangerous/server.env"))

PW = "QaAsync!Pass01"
ADM = "qa262_adm"
USR = "qa262_usr"
PHONE = {ADM: "13900000262", USR: "13900000263"}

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


def healthz():
    try:
        with urllib.request.urlopen(N0 + "/healthz", timeout=10) as r:
            return r.status, json.loads(r.read())
    except Exception as e:  # noqa: BLE001
        return 0, {"err": str(e)}


def mint(username, role="admin"):
    call("POST", "/register", {"username": username, "password": PW,
                               "phone": PHONE.get(username, "")})
    aid = one("SELECT id FROM accounts WHERE username = '%s' LIMIT 1" % username)
    if not aid:
        return None, None
    sql("""UPDATE accounts SET account_status='active', role='%s', is_admin=%s,
                  approved_at=now(), must_change_password=false WHERE id=%s"""
        % (role, "true" if role == "admin" else "false", aid))
    st, body = call("POST", "/login", {"username": username, "password": PW})
    return aid, (body.get("token") if st == 200 else None)


def drop(aid):
    for q in (
        "DELETE FROM sessions WHERE account_id=%s" % aid,
        "DELETE FROM friendships WHERE owner_id=%s OR friend_id=%s" % (aid, aid),
        "DELETE FROM friend_requests WHERE from_id=%s OR to_id=%s" % (aid, aid),
        "DELETE FROM devices WHERE account_id=%s" % aid,
        "DELETE FROM admin_audit WHERE admin_id=%s" % aid,
        "UPDATE admin_audit SET target_id = NULL WHERE target_id=%s" % aid,
        "UPDATE accounts SET approved_by = NULL WHERE approved_by=%s" % aid,
        "DELETE FROM accounts WHERE id=%s" % aid,
    ):
        try:
            sql(q)
        except Exception as e:  # noqa: BLE001
            print("（清理 %s：%s）" % (aid, str(e).splitlines()[0]))


def wait_done(token, gen, limit=120):
    """轮询到「这一轮（generation=gen）跑完」。返回 last 快照。"""
    t0 = time.time()
    while time.time() - t0 < limit:
        st, body = call("GET", "/admin/federation/sync/status", token=token)
        if st != 200:
            return st, body, time.time() - t0
        cur = body.get("current") or {}
        last = body.get("last") or {}
        if not cur.get("running") and (last.get("generation") or 0) >= gen:
            return 200, last, time.time() - t0
        time.sleep(0.3)
    return 0, {"error": {"code": "timeout", "message": "等不到这一轮结束"}}, time.time() - t0


def main():
    print("=== 环境 ===")
    st, h = healthz()
    check("1. 节点在线且数据库可用", st == 200 and h.get("database") == "up", h)
    if st != 200:
        return finish()
    ver = h.get("version") or ""
    print("    版本 %s" % ver)

    # 清场
    for u in (ADM, USR):
        ids = [x for x in sql("SELECT id FROM accounts WHERE username='%s'" % u).splitlines() if x.strip()]
        for aid in ids:
            drop(aid)

    adm_id, adm = mint(ADM, "admin")
    usr_id, usr = mint(USR, "user")
    check("2. 造出一次性管理员与普通用户", bool(adm) and bool(usr), (adm_id, usr_id))

    # ── POST 只是下命令 ──
    t0 = time.time()
    st, body = call("POST", "/admin/federation/sync", body={}, token=adm)
    elapsed = time.time() - t0
    check("3. 🔴 POST 返回 202（不是 200）", st == 202, "status=%s body=%s" % (st, body))
    check("4. 🔴 POST 在 2 秒内返回（异步的核心）", elapsed < 2.0, "%.2fs" % elapsed)
    check("5. 响应带 accepted=true", body.get("accepted") is True, body)
    stt = body.get("status") or {}
    gen = stt.get("generation") or 0
    check("6. 响应带 status.generation ≥ 1", gen >= 1, stt)
    check("7. 🔴 响应里不再有 pulled/peers（结果只能从 status 拿）",
          "pulled" not in body and "peers" not in body, sorted(body.keys()))
    check("8. started 是布尔（false = 已有一轮在跑，照 status 等即可）",
          isinstance(body.get("started"), bool), body.get("started"))

    # ── GET 看进度 ──
    st, body = call("GET", "/admin/federation/sync/status", token=adm)
    cur = (body or {}).get("current") or {}
    last = (body or {}).get("last") or {}
    check("9. 状态接口 200 且含 current/last", st == 200 and "current" in body and "last" in body,
          "status=%s keys=%s" % (st, sorted((body or {}).keys())))
    check("10. current 有 running/reason/generation 三个字段",
          all(k in cur for k in ("running", "reason", "generation")), cur)

    st, last, waited = wait_done(adm, gen)
    check("11. 🔴 这一轮能在 120s 内等到结束", st == 200, "%.1fs %s" % (waited, last))
    if st == 200:
        check("12. 结束后 running=false 且有 finished_at",
              last.get("running") is False and bool(last.get("finished_at")), last)
        check("13. 结果里有 elapsed_ms / manifest_rev / peers",
              "elapsed_ms" in last and "manifest_rev" in last and "peers" in last, last)
        check("14. reason 标出来源（manual）", last.get("reason") == "manual", last.get("reason"))
        gen1 = last.get("generation") or 0
        check("15. last.generation 等于启动时那个号（前沿轮询不会等错轮次）",
              gen1 == gen, "start=%d last=%d" % (gen, gen1))
    else:
        gen1 = gen

    # ── 再来一次：generation 必须递增 ──
    st, body2 = call("POST", "/admin/federation/sync", body={}, token=adm)
    gen2 = ((body2.get("status") or {}).get("generation") or 0)
    check("16. 第二次 POST 仍是 202", st == 202, st)
    check("17. 🔴 generation 单调递增（不是重号）", gen2 > gen1, "gen1=%s gen2=%s" % (gen1, gen2))
    wait_done(adm, gen2)

    # ── 并发点击不会变成两轮并发 ──
    seen = []
    lock = threading.Lock()

    def fire():
        s, b = call("POST", "/admin/federation/sync", body={}, token=adm)
        g = ((b.get("status") or {}).get("generation") or 0)
        with lock:
            seen.append((s, bool(b.get("started")), g))

    ths = [threading.Thread(target=fire) for _ in range(6)]
    for t in ths:
        t.start()
    for t in ths:
        t.join()
    bad = [x for x in seen if x[0] != 202]
    started = [x for x in seen if x[1]]
    started_gens = [x[2] for x in started]
    check("18. 6 次并发 POST 全部 202", len(bad) == 0, bad[:3])
    check("19. 🔴 每个「已开始」的请求拿到不同的 generation（没有同号两轮）",
          len(set(started_gens)) == len(started_gens), started_gens)
    check("20. generation 跨度不超过请求数（没有凭空多跑几轮）",
          (max(started_gens) - min(started_gens) + 1) <= 6 if started_gens else False, started_gens)
    if started_gens:
        wait_done(adm, max(started_gens))

    # ── 权限 ──
    st, body = call("POST", "/admin/federation/sync", body={}, token=usr)
    check("21. 普通用户不能触发同步（403）", st == 403, "status=%s %s" % (st, body))
    st, body = call("GET", "/admin/federation/sync/status", token=usr)
    check("22. 普通用户不能看同步状态（403）", st == 403, "status=%s %s" % (st, body))
    st, body = call("GET", "/admin/federation/sync/status")
    check("23. 匿名不能看同步状态（401）", st == 401, "status=%s %s" % (st, body))

    # ── 审计（异步写的，所以要等一下） ──
    rows = []
    for _ in range(20):
        rows = [x for x in sql(
            "SELECT detail FROM admin_audit WHERE action='federation_force_sync' AND admin_id=%s"
            % adm_id).splitlines() if x.strip()]
        if rows:
            break
        time.sleep(0.3)
    check("24. 🔴 异步这一轮的审计真的落库了", len(rows) >= 1, "rows=%d" % len(rows))
    check("25. 审计 detail 带结果（adopted/rev/pulled/peers）",
          bool(rows) and all(k in rows[0] for k in ("adopted=", "rev=", "pulled=", "peers=")),
          rows[:1])

    # 收尾
    for aid in (adm_id, usr_id):
        if aid:
            drop(aid)
    left = one("SELECT count(*) FROM admin_audit WHERE action='federation_force_sync' AND admin_id IN (%s,%s)"
               % (adm_id or 0, usr_id or 0))
    check("26. 收尾干净（审计行已清）", left == "0", left)
    return finish()


def finish():
    ok = sum(1 for _, o, _ in results if o)
    bad = len(results) - ok
    print()
    print("=== 汇总：%d 项，通过 %d，失败 %d ===" % (len(results), ok, bad))
    if bad:
        print("失败项：")
        for n, o, d in results:
            if not o:
                print("  - %s  → %s" % (n, d))
        return 1
    print("全部通过。")
    return 0


if __name__ == "__main__":
    sys.exit(main())
