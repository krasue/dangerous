#!/usr/bin/env python3
"""节点选点与跨节点会话交接验收（v0.25.0 / P3）—— 双节点真跑。

为什么必须双节点：选点与交接的每一件事都发生在**两台机器之间** ——
清单能不能跨源读到、票能不能被另一台验过、同一张票能不能兑换两次、
拿错节点的票会怎样。这些在单节点上一条都验不出来，
而无库单测只能验签名算法（Go 侧），验不了 HTTP 语义（谁该 401、谁该 409）。

拓扑：同一台 Pi 上两个节点
  n0 = 生产那个（127.0.0.1:8081，库 dangerous）
  n1 = 测试用（127.0.0.1:8082，库 dangerous_n1，端口 5433 的独立 PG 集群）

前置：n1 已按 deploy/fed-test-n1.md 搭好并在跑（两个节点都在 v0.25.0+）。

本脚本会先确保 n1 在 n0 的清单里（不在就 probe + 加入 + 同步），
所以「上一轮验收后把 n1 摘掉」的状态也能直接跑。

用法：python3 deploy/qa-v025.py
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
ADM0 = "qa25_adm0"
ADM1 = "qa25_adm1"
ALICE = "qa25_alice"      # 家节点 = n0
PHONE = {ADM0: "13900000055", ADM1: "13900000056", ALICE: "13900000057"}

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
DSN1 = dsn_of(ENV1)


def sql(dsn, q):
    r = subprocess.run(["psql", dsn, "-tAqc", q], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(r.stderr.strip() + "\nSQL: " + q)
    return r.stdout.strip()


def one(dsn, q, default=""):
    v = [ln for ln in sql(dsn, q).splitlines() if ln.strip()]
    return v[0] if v else default


def call(base, method, path, body=None, token=None, headers=None):
    """返回 (status, json, headers)。比 api() 多给一层响应头 —— CORS 只能看头。"""
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(base + "/api/v1" + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            raw = resp.read()
            try:
                return resp.status, (json.loads(raw) if raw else {}), dict(resp.headers)
            except Exception:  # noqa: BLE001
                return resp.status, {"raw": raw.decode("utf-8", "ignore")}, dict(resp.headers)
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            body = json.loads(raw or b"{}")
        except Exception:  # noqa: BLE001
            body = {"raw": raw.decode("utf-8", "ignore")}
        return e.code, body, dict(e.headers)
    except Exception as e:  # noqa: BLE001
        return 0, {"error": {"code": "network", "message": str(e)}}, {}


def api(base, method, path, body=None, token=None):
    st, b, _ = call(base, method, path, body, token)
    return st, b


def code_of(d):
    return (d or {}).get("error", {}).get("code", "")


def msg_of(d):
    return (d or {}).get("error", {}).get("message", "")


def healthz(base):
    try:
        with urllib.request.urlopen(base + "/healthz", timeout=10) as r:
            return r.status, json.loads(r.read())
    except Exception as e:  # noqa: BLE001
        return 0, {"err": str(e)}


def mint_admin(base, dsn, username):
    """注册 → SQL 提权 → 登录。不用现成 admin（口令在用户手里，且首登要改密）。"""
    api(base, "POST", "/register", {"username": username, "password": PW,
                                    "phone": PHONE.get(username, "")})
    aid = one(dsn, "SELECT id FROM accounts WHERE username = '%s' LIMIT 1" % username)
    if not aid:
        return None, None
    sql(dsn, """UPDATE accounts SET account_status='active', role='admin', is_admin=true,
                       approved_at=now(), must_change_password=false WHERE id=%s""" % aid)
    st, body = api(base, "POST", "/login", {"username": username, "password": PW})
    return aid, (body.get("token") if st == 200 else None)


def make_user(base, dsn, username):
    api(base, "POST", "/register", {"username": username, "password": PW,
                                    "phone": PHONE.get(username, "")})
    aid = one(dsn, "SELECT id FROM accounts WHERE username = '%s' LIMIT 1" % username)
    if not aid:
        return None, None
    sql(dsn, """UPDATE accounts SET account_status='active', role='user', is_admin=false,
                       approved_at=now(), must_change_password=false WHERE id=%s""" % aid)
    st, body = api(base, "POST", "/login", {"username": username, "password": PW})
    return aid, (body.get("token") if st == 200 else None)


def cleanup():
    for dsn in (DSN0, DSN1):
        for u in (ADM0, ADM1, ALICE):
            for aid in [ln for ln in sql(dsn, "SELECT id FROM accounts WHERE username='%s'" % u).splitlines() if ln.strip()]:
                for q in (
                    "DELETE FROM switch_ticket_uses WHERE account_id=%s" % aid,
                    "DELETE FROM sessions WHERE account_id=%s" % aid,
                    "DELETE FROM friendships WHERE owner_id=%s OR friend_id=%s" % (aid, aid),
                    "DELETE FROM admin_audit WHERE admin_id=%s" % aid,
                    "UPDATE admin_audit SET target_id = NULL WHERE target_id=%s" % aid,
                    "DELETE FROM accounts WHERE id=%s" % aid,
                ):
                    try:
                        sql(dsn, q)
                    except Exception as e:  # noqa: BLE001
                        print("（清理 %s/%s：%s）" % (u, aid, str(e).splitlines()[0]))


def ensure_peered(tok0, tok1):
    """确保 n0 清单里有 n1（上一轮验收后可能被摘掉）。返回是否就位。"""
    _, m0 = api(N0, "GET", "/federation/manifest")
    ids = [n.get("id") for n in m0.get("nodes", [])]
    _, s1 = api(N1, "GET", "/federation/status")
    want = s1.get("node_id")
    if want and want in ids:
        return True, ids
    st, pr = api(N0, "POST", "/admin/federation/probe", {"url": N1}, token=tok0)
    if st != 200:
        return False, {"probe": [st, pr]}
    st, add = api(N0, "POST", "/admin/federation/nodes",
                  {"url": N1, "expected_pubkey": pr.get("pubkey", ""), "accept": True}, token=tok0)
    if st != 200:
        return False, {"add": [st, add]}
    api(N1, "POST", "/admin/federation/nodes",
        {"url": N0, "expected_pubkey": (api(N1, "GET", "/federation/status")[1] or {}).get("pubkey", ""),
         "accept": True}, token=tok1)
    api(N0, "POST", "/admin/federation/sync", {}, token=tok0)
    api(N1, "POST", "/admin/federation/sync", {}, token=tok1)
    _, m0 = api(N0, "GET", "/federation/manifest")
    return True, [n.get("id") for n in m0.get("nodes", [])]


def main():
    print("=== 节点选点与会话交接（%s ↔ %s）===" % (N0, N1))

    st0, h0 = healthz(N0)
    st1, h1 = healthz(N1)
    if st0 != 200 or st1 != 200:
        check("0. 两个节点都在线", False, {"n0": [st0, h0], "n1": [st1, h1]})
        return
    check("0. 两个节点都在线（%s / %s）" % (h0.get("version"), h1.get("version")), True)
    check("0b. 两个节点版本一致", h0.get("version") == h1.get("version"),
          {"n0": h0.get("version"), "n1": h1.get("version")})

    # ── 1. 匿名可读 + CORS（选点的前提）────────────────────
    st, m0, hdrs = call(N0, "GET", "/federation/manifest")
    check("1. 清单匿名可读（不带任何 token）", st == 200, {"status": st, "code": code_of(m0)})
    check("1b. 🔴 清单允许跨源读（Access-Control-Allow-Origin: *）",
          hdrs.get("Access-Control-Allow-Origin") == "*",
          hdrs.get("Access-Control-Allow-Origin"))
    check("1c. 清单暴露 ETag 给跨源脚本（否则无法做条件请求）",
          "ETag" in (hdrs.get("Access-Control-Expose-Headers") or ""),
          hdrs.get("Access-Control-Expose-Headers"))
    pol = m0.get("policy") or {}
    need = ["probe_timeout_ms", "probe_replicas", "sticky_minutes", "max_load_bp", "ticket_ttl_hours"]
    check("1d. 清单带完整选点策略（客户端不写死任何阈值）",
          all(k in pol for k in need), {k: pol.get(k) for k in need})

    st, s0, sh = call(N0, "GET", "/federation/status")
    check("2. 状态匿名可读", st == 200, {"status": st})
    check("2b. 🔴 状态允许跨源读（没有它，客户端只看得见自己这一个节点）",
          sh.get("Access-Control-Allow-Origin") == "*",
          sh.get("Access-Control-Allow-Origin"))
    keys = ["node_id", "realm", "accept_new", "online_users", "load1", "mem_used_ratio", "db_ping_ms"]
    miss = [k for k in keys if k not in (s0 or {})]
    check("2c. 状态字段齐全（打分只用这些）", not miss, miss)

    st, _, oh = call(N0, "OPTIONS", "/federation/status")
    check("2d. 预检请求返回 204 且带 CORS", st == 204 and oh.get("Access-Control-Allow-Origin") == "*",
          {"status": st, "acao": oh.get("Access-Control-Allow-Origin")})

    _, s1 = api(N1, "GET", "/federation/status")
    check("3. 两台节点的 node_id 不同（%s / %s）" % (s0.get("node_id"), s1.get("node_id")),
          s0.get("node_id") and s1.get("node_id") and s0.get("node_id") != s1.get("node_id"))

    # ── 2. 准备账号与清单 ──────────────────────────────────
    aid0, tok0 = mint_admin(N0, DSN0, ADM0)
    aid1, tok1 = mint_admin(N1, DSN1, ADM1)
    if not tok0 or not tok1:
        check("4. 两边都拿到管理员 token", False, {"n0": bool(tok0), "n1": bool(tok1)})
        return
    check("4. 两边都拿到管理员 token", True)

    ok, info = ensure_peered(tok0, tok1)
    check("5. n0 的清单里有 n1（不在就自动接回来）", ok, info)
    if not ok:
        return
    _, m0 = api(N0, "GET", "/federation/manifest")
    ids = [n.get("id") for n in m0.get("nodes", [])]
    check("5b. 清单里至少两个节点（选点才有意义）", len(ids) >= 2, ids)

    alice_id, alice_tok = make_user(N0, DSN0, ALICE)
    if not alice_id or not alice_tok:
        check("6. alice 在 n0 就绪", False, alice_id)
        return
    check("6. alice 在 n0 就绪（id=%s）" % alice_id, True)

    def alice_on_n1():
        v = one(DSN1, "SELECT account_status FROM accounts WHERE id=%s" % alice_id)
        return v == "active", v

    ok = False
    for _ in range(30):
        ok, last = alice_on_n1()
        if ok:
            break
        time.sleep(1.5)
    check("6b. alice 的副本已同步到 n1（交接的前提）", ok, last)

    # ── 3. 签发 ────────────────────────────────────────────
    st, noauth = api(N0, "POST", "/session/switch-ticket", {"to_node": s1.get("node_id")})
    check("7. 🔴 未登录不能签票（401）", st == 401, {"status": st, "code": code_of(noauth)})

    st, same = api(N0, "POST", "/session/switch-ticket", {"to_node": s0.get("node_id")}, token=alice_tok)
    check("7b. 签给自己被拒（400 same_node）", st == 400 and code_of(same) == "same_node",
          {"status": st, "code": code_of(same)})

    st, bad = api(N0, "POST", "/session/switch-ticket", {"to_node": "n9"}, token=alice_tok)
    check("7c. 不存在的节点号被拒", st in (400, 404), {"status": st, "code": code_of(bad)})

    st, tk = api(N0, "POST", "/session/switch-ticket", {"to_node": s1.get("node_id")}, token=alice_tok)
    check("8. 🔴 alice 在 n0 签出一张去 n1 的交接票", st == 200 and tk.get("ticket"),
          {"status": st, "code": code_of(tk), "body": tk if st != 200 else ""})
    if st != 200:
        return
    parts = (tk.get("ticket") or "").split(".")
    check("8b. 票据格式 v1.payload.sig（整串 URL-safe）",
          len(parts) == 3 and parts[0] == "v1" and not any(c in tk["ticket"] for c in "+/="),
          {"parts": len(parts), "prefix": parts[0] if parts else ""})
    check("8c. 票据指向 n1 且给出目标地址",
          tk.get("node_id") == s1.get("node_id") and tk.get("target", "").startswith("http"),
          {"node_id": tk.get("node_id"), "target": tk.get("target")})
    check("8d. 有效期是 60 秒（够一次跳转，不够事后翻日志）", tk.get("expires_in") == 60,
          tk.get("expires_in"))

    # ── 4. 兑换 ────────────────────────────────────────────
    st, wrong = api(N0, "POST", "/session/switch", {"ticket": tk["ticket"]})
    check("9. 🔴 拿 n1 的票去 n0 兑换被拒（409 wrong_node）",
          st == 409 and code_of(wrong) == "wrong_node", {"status": st, "code": code_of(wrong)})

    tampered = tk["ticket"][:-2] + ("AA" if tk["ticket"][-2:] != "AA" else "BB")
    st, bad2 = api(N1, "POST", "/session/switch", {"ticket": tampered})
    check("9b. 篡改过的票被拒（401）", st == 401, {"status": st, "code": code_of(bad2)})

    st, rd = api(N1, "POST", "/session/switch", {"ticket": tk["ticket"]})
    check("10. 🔴 在 n1 匿名兑换成功，拿到本地会话", st == 200 and rd.get("token"),
          {"status": st, "code": code_of(rd)})
    if st != 200:
        return
    st, me = api(N1, "GET", "/me", token=rd["token"])
    check("10b. 🔴 换来的 token 在 n1 认得出是 alice",
          st == 200 and me.get("username") == ALICE,
          {"status": st, "username": me.get("username")})
    check("10c. 账号号是两个节点上同一个全局 id",
          str(me.get("id")) == str(alice_id), {"me": me.get("id"), "n0": alice_id})

    st, again = api(N1, "POST", "/session/switch", {"ticket": tk["ticket"]})
    check("11. 🔴 同一张票不能兑换第二次（401 ticket_used）",
          st == 401 and code_of(again) == "ticket_used", {"status": st, "code": code_of(again)})
    used = one(DSN1, "SELECT count(*) FROM switch_ticket_uses WHERE account_id=%s" % alice_id)
    check("11b. 兑换记录落库（jti 一次性由数据库兜底）", used != "0", used)

    # ── 5. 反向再来一次（对称性）──────────────────────────
    st, tk1 = api(N1, "POST", "/session/switch-ticket", {"to_node": s0.get("node_id")},
                  token=rd["token"])
    check("12. 🔴 反方向也签得出来（n1 → n0）", st == 200 and tk1.get("ticket"),
          {"status": st, "code": code_of(tk1)})
    if st == 200:
        st, rd1 = api(N0, "POST", "/session/switch", {"ticket": tk1["ticket"]})
        check("12b. 反方向兑换成功（回到 n0）", st == 200 and rd1.get("token"),
              {"status": st, "code": code_of(rd1)})
        if st == 200:
            st, me0 = api(N0, "GET", "/me", token=rd1["token"])
            check("12c. 回到 n0 后仍是 alice", st == 200 and me0.get("username") == ALICE,
                  {"status": st, "username": me0.get("username")})

    # ── 6. 交接不影响原会话 ────────────────────────────────
    st, me_still = api(N0, "GET", "/me", token=alice_tok)
    check("13. 原节点上的旧会话仍然有效（用户点「返回」不会突然掉线）",
          st == 200 and me_still.get("username") == ALICE, {"status": st})

    # ── 7. 撤销的节点不许再当签发方 ────────────────────────
    # 把 n1 从清单摘掉后，n1 签的票在 n0 应该验不过（issuer 不在网络里）。
    st, tk2 = api(N1, "POST", "/session/switch-ticket", {"to_node": s0.get("node_id")},
                  token=rd["token"])
    if st == 200:
        api(N0, "DELETE", "/admin/federation/nodes/%s" % s1.get("node_id"), {}, token=tok0)
        st, revoked = api(N0, "POST", "/session/switch", {"ticket": tk2["ticket"]})
        check("14. 🔴 已吊销节点签发的票被拒（401 unknown_issuer）",
              st == 401 and code_of(revoked) == "unknown_issuer",
              {"status": st, "code": code_of(revoked)})
        # 恢复清单，别把环境留在半拆状态
        ensure_peered(tok0, tok1)
    else:
        check("14. 已吊销节点签发的票被拒", False, {"sign": [st, code_of(tk2)]})


if __name__ == "__main__":
    try:
        main()
    finally:
        cleanup()
    total = len(results)
    passed = sum(1 for _, ok, _ in results if ok is True)
    failed = [n for n, ok, _ in results if ok is False]
    print("\n=== 汇总：%d 项，通过 %d，失败 %d ===" % (total, passed, len(failed)))
    if failed:
        print("失败：", "、".join(failed))
        sys.exit(1)
    print("全部通过。")
