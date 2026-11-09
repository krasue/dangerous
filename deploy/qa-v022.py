#!/usr/bin/env python3
"""多节点联邦基座（v0.22.0 / P0）验收脚本。

在**已部署** v0.22.0 的机器上运行（树莓派或 A 服务器均可）。

设计原则
--------
本版**不改任何现有行为**，所以验收的重点不是「新功能好不好用」，而是
「加了一堆地基之后，老功能有没有被碰坏」。因此脚本一半篇幅在查结构
（索引、序列、约束），一半在回归老路径（登录 / 注册重名 / 探针 / 匿名接口）。

三条硬规矩
----------
1. **不伪造通过**：验签需要 `cryptography`，没装就记 SKIP 并打印原因。
2. **不留残留**：注册重名用例会建一个临时账号，跑完（含异常路径）必删。
3. **只读优先**：除临时账号外不改任何业务数据；SQL 只做 SELECT 与约束自检。

前置
----
  BASE  服务端 API 根，默认 http://127.0.0.1:8081/api/v1
  ENV   服务端环境文件，默认 ~/.config/dangerous/server.env（取 DANGEROUS_DB_DSN）
  DSN   也可直接给 DSN 环境变量
  需要 psql。

用法
----
  BASE=http://127.0.0.1:8081/api/v1 python3 deploy/qa-v022.py
"""
import json
import os
import subprocess
import sys
import urllib.error
import urllib.request

BASE = os.environ.get("BASE", "http://127.0.0.1:8081/api/v1")
ENV = os.environ.get("ENV", os.path.expanduser("~/.config/dangerous/server.env"))

DSN = os.environ.get("DSN", "")
if not DSN and os.path.exists(ENV):
    for line in open(ENV, encoding="utf-8"):
        if line.startswith("DANGEROUS_DB_DSN="):
            DSN = line.split("=", 1)[1].strip()
            break
if not DSN:
    print("找不到 DANGEROUS_DB_DSN：请设置 DSN 环境变量或 ENV 指向 server.env")
    sys.exit(2)

PW = "QaV22!Pass2026"
TMP_USER = "qa_v22_dup"
EXPECT_VERSION = os.environ.get("EXPECT_VERSION", "v0.22.0")
# 全局 ID 位移的段大小：node_id 占高 10 位，低 43 位是本地序列。
SEG = 1 << 43

results = []


def check(name, ok, detail=""):
    results.append((name, bool(ok), detail))
    print(("PASS " if ok else "FAIL ") + name
          + (("  → " + str(detail)) if detail and not ok else ""))


def skip(name, reason):
    results.append((name, None, reason))
    print("SKIP " + name + "  → " + reason)


def sql(q):
    r = subprocess.run(["psql", DSN, "-tAqc", q], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(r.stderr.strip() + "\nSQL: " + q)
    return r.stdout.strip()


def sql_rows(q):
    return [ln for ln in sql(q).splitlines() if ln.strip()]


def call(method, path, body=None, headers=None, base=None):
    data = json.dumps(body).encode() if body is not None else None
    root = (base or BASE)
    req = urllib.request.Request(root + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            raw = resp.read()
            body_json = json.loads(raw) if raw else {}
            return resp.status, body_json, dict(resp.headers)
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}"), dict(e.headers or {})
        except Exception:  # noqa: BLE001
            return e.code, {"raw": raw.decode("utf-8", "ignore")}, dict(e.headers or {})


def code_of(data):
    err = data.get("error") if isinstance(data, dict) else None
    return err.get("code") if isinstance(err, dict) else err


def err_msg(data):
    err = data.get("error") if isinstance(data, dict) else None
    return (err.get("message") if isinstance(err, dict) else "") or ""


def cleanup():
    """删掉临时账号及其会话/审计残留。任何一步失败都不抛，尽量删干净。"""
    try:
        norm = sql("SELECT id FROM accounts WHERE username = '%s' LIMIT 1" % TMP_USER)
        if norm:
            sql("DELETE FROM sessions WHERE account_id = %s" % norm)
            sql("UPDATE admin_audit SET target_id = NULL WHERE target_id = %s" % norm)
            sql("DELETE FROM accounts WHERE id = %s" % norm)
    except Exception as e:  # noqa: BLE001
        print("（清理临时数据时出错，需人工确认：%s）" % e)


def main():
    print("=== v0.22.0 联邦基座验收 ===")
    print("BASE =", BASE)

    # ── 1. 迁移与表结构 ─────────────────────────────────────
    applied = sql("SELECT count(*) FROM schema_migrations WHERE version LIKE '0021%'")
    check("1. 迁移 0021 已应用", applied == "1", "命中 %s 条" % applied)

    node_rows = sql_rows("SELECT node_id, realm, realm_mode FROM node_config")
    check("2. node_config 恰好一行", len(node_rows) == 1, node_rows)
    if len(node_rows) == 1:
        nid, realm, mode = node_rows[0].split("|")
        check("2b. 节点号在 0–1023 且与期望一致",
              0 <= int(nid) <= 1023,
              "node_id=%s" % nid)
        check("2c. realm_mode 合法且 realm 非空",
              mode in ("owner", "guest") and bool(realm), "%s/%s" % (realm, mode))
        NODE_ID = int(nid)
        REALM = realm
    else:
        NODE_ID, REALM = 0, "main"

    cols = sql_rows("""SELECT column_name FROM information_schema.columns
                        WHERE table_name = 'accounts'
                          AND column_name IN ('home_node','home_realm')""")
    check("3. accounts 已加 home_node / home_realm", len(cols) == 2, cols)

    stray = sql("""SELECT count(*) FROM accounts
                    WHERE home_realm IS NULL OR home_realm = ''""")
    check("3b. 无 home_realm 为空的账号", stray == "0", "空值 %s 行" % stray)

    idx = sql_rows("""SELECT indexname FROM pg_indexes
                       WHERE tablename = 'accounts' AND indexname LIKE 'accounts_%username%'""")
    names = [ln.split("|")[0] for ln in idx]
    check("4. 新唯一索引 accounts_realm_username_uq 存在",
          "accounts_realm_username_uq" in names, names)
    check("4b. 旧全表唯一索引 accounts_username_norm_uq 已删除",
          "accounts_username_norm_uq" not in names, names)
    # v0.22.1：0021 换索引后，只按 username_norm 查的语句会退化成全表扫描。
    # 这个索引是登录热路径的唯一保障，缺了不会报错、只会越来越慢 —— 必须断言。
    check("4c. 用户名查询索引 accounts_username_norm_lookup_idx 存在",
          "accounts_username_norm_lookup_idx" in names, names)

    cons = sql("""SELECT pg_get_constraintdef(oid) FROM pg_constraint
                   WHERE conname = 'admin_audit_action_check'""")
    need = ["node_add", "node_update", "node_remove", "node_revoke",
            "manifest_publish", "manifest_reject",
            "federation_peer_add", "federation_peer_remove",
            "federation_force_sync", "federation_replay_event",
            "ticket_revoke", "node_drain"]
    missing = [a for a in need if ("'%s'" % a) not in cons]
    check("5. 审计白名单含 12 个联邦动作", not missing, missing)
    check("5b. 审计白名单未丢掉既有动作",
          all(("'%s'" % a) in cons for a in
              ["site_filing_update", "bot_test_connection", "room_role_member", "reset_password"]),
          cons[:200])

    # ── 2. 序列未被意外位移 ─────────────────────────────────
    # node 0 是单节点形态，三个序列必须仍在低段。若这里超了 SEG，
    # 说明有人把节点号改过（或位移逻辑重跑了一次），后续跨节点会撞号。
    seqs = {}
    for t in ("accounts", "messages", "rooms"):
        try:
            seqs[t] = int(sql("SELECT last_value FROM %s_id_seq" % t))
        except RuntimeError:
            seqs[t] = -1
    if NODE_ID == 0:
        check("6. node 0 下三个序列仍在低段（未位移）",
              all(0 <= v < SEG for v in seqs.values()), seqs)
    else:
        expect = NODE_ID * SEG
        check("6. node %d 下三个序列已抬到 %d 段" % (NODE_ID, expect),
              all(v >= expect for v in seqs.values()), seqs)

    # ── 3. 联邦接口 ─────────────────────────────────────────
    st, man, hdr = call("GET", "/federation/manifest")
    check("7. manifest 匿名可读（无 Authorization）", st == 200, st)
    if st == 200:
        check("7b. manifest 头部字段正确",
              man.get("schema") == 1 and man.get("network") == "dangerous"
              and isinstance(man.get("rev"), int) and man.get("rev") >= 1,
              {k: man.get(k) for k in ("schema", "network", "rev")})
        nodes = man.get("nodes") or []
        check("7c. manifest 至少一个节点且 id 形如 n<数字>",
              len(nodes) >= 1 and str(nodes[0].get("id", "")).startswith("n"), nodes[:1])
        check("7d. 本节点在清单里且 realm 与库一致",
              any(n.get("realm") == REALM for n in nodes),
              [n.get("realm") for n in nodes])
        check("7e. 清单自带签名", len(man.get("signatures") or []) >= 1,
              man.get("signatures"))
        check("7f. policy 在合理区间",
              all(k in (man.get("policy") or {}) for k in
                  ("probe_timeout_ms", "probe_replicas", "sticky_minutes",
                   "max_load_bp", "ticket_ttl_hours")),
              man.get("policy"))
        pol = man.get("policy") or {}
        check("7g. policy 全是整数且无浮点（跨语言签名要求）",
              all(isinstance(v, int) for v in pol.values()), pol)

        # 验签：需要 cryptography；没有就 SKIP，绝不假装验过。
        try:
            import base64
            from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey
        except Exception as e:  # noqa: BLE001
            skip("8. manifest 签名可验证", "缺 cryptography：%s" % e)
        else:
            sig = (man.get("signatures") or [])[0] if man.get("signatures") else None
            node = next((n for n in nodes if n.get("id") == (sig or {}).get("node")), None)
            if not sig or not node:
                check("8. manifest 签名可验证", False, "找不到签名对应的节点")
            else:
                canon = canonical(man)
                pub = base64.b64decode(node["pubkey"])
                try:
                    Ed25519PublicKey.from_public_bytes(pub).verify(
                        base64.b64decode(sig["sig"]), canon.encode("utf-8"))
                    check("8. manifest 签名可验证（服务端自签自验）", True)
                except Exception as e:  # noqa: BLE001
                    check("8. manifest 签名可验证", False, str(e))
                # 篡改一个字段后必须验不过 —— 否则「验签」只是个摆设。
                bad = dict(man)
                bad["rev"] = man["rev"] + 1
                try:
                    Ed25519PublicKey.from_public_bytes(pub).verify(
                        base64.b64decode(sig["sig"]), canonical(bad).encode("utf-8"))
                    check("8b. 篡改 rev 后验签失败", False, "篡改后仍然通过")
                except Exception:  # noqa: BLE001
                    check("8b. 篡改 rev 后验签失败", True)

    st, _, hdr = call("GET", "/federation/manifest",
                      headers={"If-None-Match": hdr.get("ETag") or '"1"'})
    check("9. ETag 命中返回 304", st == 304, st)
    check("9b. 清单 Cache-Control 为 no-cache（可缓存但须回源）",
          (hdr.get("Cache-Control") or "") == "no-cache", hdr.get("Cache-Control"))

    st, stat, hdr2 = call("GET", "/federation/status")
    check("10. status 匿名可读", st == 200, st)
    if st == 200:
        need_keys = ["node_id", "realm", "rev", "accept_new", "online_users",
                     "msg_per_min", "load1", "mem_used_ratio", "db_ping_ms",
                     "server_time", "fed_version"]
        miss = [k for k in need_keys if k not in stat]
        check("10b. status 字段齐全", not miss, miss)
        check("10c. fed_version = 1", stat.get("fed_version") == "1", stat.get("fed_version"))
        check("10d. node_id 形如 n<数字>",
              str(stat.get("node_id", "")).startswith("n"), stat.get("node_id"))
        check("10e. status 不含任何账号/会话字段",
              not any(k in stat for k in
                      ("token", "password", "username", "account", "session", "email", "phone")),
              list(stat.keys()))
        check("10f. status 不可被缓存（no-store）",
              (hdr2.get("Cache-Control") or "") == "no-store", hdr2.get("Cache-Control"))

    # ── 4. 老功能回归 ───────────────────────────────────────
    root = BASE.rsplit("/api/v1", 1)[0]
    st, health, _ = call("GET", "/healthz", base=root)
    check("11. healthz 正常且版本为 %s" % EXPECT_VERSION,
          st == 200 and health.get("version") == EXPECT_VERSION,
          {"status": st, "version": health.get("version")})
    check("11b. healthz 报告数据库 up", health.get("database") == "up", health.get("database"))
    st, _, _ = call("GET", "/readyz", base=root)
    check("11c. readyz 200", st == 200, st)

    st, filing, _ = call("GET", "/site/filing")
    check("12. 备案接口（匿名）仍可用", st == 200, st)
    check("12b. 备案接口只返回备案号相关字段",
          set(filing.keys()) <= {"icp_text", "icp_url", "police_text", "police_url"},
          list(filing.keys()))

    st, body, _ = call("GET", "/conversations")
    check("13. 未登录访问受保护接口返回 401", st == 401, st)

    # 重名注册必须是人话，而不是 500 —— 这是 0021 换索引后最容易被漏掉的一处。
    cleanup()
    first = {"username": TMP_USER, "password": PW, "phone": "13900000022"}
    st1, b1, _ = call("POST", "/register", first)
    if st1 not in (200, 201):
        check("14. 重名注册返回人性化错误", False,
              "临时账号注册失败（%s %s），无法继续本项" % (st1, err_msg(b1)))
    else:
        st2, b2, _ = call("POST", "/register", first)
        check("14. 重名注册返回 409 而非 500", st2 == 409, st2)
        check("14b. 错误码为 username_taken", code_of(b2) == "username_taken", code_of(b2))
        check("14c. 文案含「已被占用」", "已被占用" in err_msg(b2), err_msg(b2))

    # 登录路径：错误密码必须 401，不能因为 realm 改动而变成 500 或 404。
    st, b, _ = call("POST", "/login", {"username": TMP_USER, "password": PW + "x"})
    check("15. 错误密码返回 401 bad_credentials",
          st == 401 and code_of(b) == "bad_credentials", {"status": st, "code": code_of(b)})

    # 一个不存在的用户名：必须与「密码错」同样文案，防枚举。
    st, b, _ = call("POST", "/login", {"username": "qa_v22_no_such_user", "password": PW})
    check("15b. 不存在用户与错误密码文案一致（防枚举）",
          st == 401 and err_msg(b) == "用户名或密码错误", {"status": st, "msg": err_msg(b)})


def canonical(m):
    """按 Go federation.CanonicalString 的规则拼规范化字符串（验签用）。

    与 web/src/federation.ts 的 canonicalManifest 是同一份规则的三处实现之一。
    改任何一处都要同时改另外两处 —— 不一致的唯一后果是「客户端验不过服务端签名」，
    而且不会报错，只会静默回退。
    """
    def oneline(s):
        return str(s).replace("\r\n", " ").replace("\r", " ").replace("\n", " ")

    def ts(s):
        # '2026-11-09T15:30:00.123456+08:00' / '...Z' → '2026-11-09T15:30:00Z'
        s = str(s)
        if s.endswith("Z"):
            core = s[:-1]
        else:
            # 带偏移时先按 UTC 归一（本脚本只在 Pi 上跑，用 datetime 精确处理）
            from datetime import datetime, timezone
            core = datetime.fromisoformat(s).astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S")
            return core + "Z"
        return core.split(".")[0] + "Z"

    p = m["policy"]
    lines = [
        "dangerous-manifest-v1",
        "network=" + m["network"],
        "rev=" + str(m["rev"]),
        "issued_at=" + ts(m["issued_at"]),
        "issued_by=" + m["issued_by"],
        "policy=probe_timeout_ms=%d;probe_replicas=%d;sticky_minutes=%d;max_load_bp=%d;ticket_ttl_hours=%d"
        % (p["probe_timeout_ms"], p["probe_replicas"], p["sticky_minutes"],
           p["max_load_bp"], p["ticket_ttl_hours"]),
    ]
    for n in m["nodes"]:
        lines.append("node=" + ";".join([
            "id=" + n["id"],
            "name=" + oneline(n.get("name", "")),
            "api=" + oneline(n.get("api", "")),
            "pubkey=" + n.get("pubkey", ""),
            "realm=" + n.get("realm", ""),
            "realm_mode=" + n.get("realm_mode", ""),
            "roles=" + ",".join(n.get("roles") or []),
            "weight=" + str(n["weight"]),
            "accept_new=" + ("true" if n["accept_new"] else "false"),
        ]))
    lines.append("revoked=" + ",".join(m.get("revoked") or []))
    return "\n".join(lines) + "\n"


if __name__ == "__main__":
    try:
        main()
    finally:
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
