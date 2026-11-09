#!/usr/bin/env python3
"""多节点联邦 · 账号目录同步（v0.23.0 / P1）验收脚本。

在**已部署** v0.23.0 的机器上运行（树莓派）。

本版要验的是一句很硬的话：**账号目录能跨节点复制，但只有清单里的节点能拿到它。**
所以脚本的重点不是「同步跑起来了没有」，而是——

  1. 目录接口在**任何**一条未授权路径上都不能吐出密码哈希；
  2. 合法节点拿到的数据里**没有**手机号密文（跨节点 KEK 不同，搬过去只会是乱码）；
  3. 变更序号（fed_seq）真的会动，且「只改 last_seen_at」这种心跳不该触发同步；
  4. 管理端的加入/移除/发布/同步四个按钮确实接上了真实数据。

设计原则
--------
1. **不伪造通过**：验签需要 `cryptography`，没装就记 SKIP 并打印原因。
2. **签名要真签**：本脚本直接读 `~/.config/dangerous/node.key`（同机器、同权限），
   用真私钥签真请求。伪造成「随便给个头」的用例单独覆盖拒绝路径。
3. **不留残留**：两个临时账号（一个普通、一个管理员）跑完必删，含会话与审计。
4. **不改业务数据**：除临时账号外只做 SELECT；发布清单会让 rev+1，这是幂等的。

前置
----
  BASE        服务端 API 根，默认 http://127.0.0.1:8081/api/v1
  ENV         服务端环境文件，默认 ~/.config/dangerous/server.env（取 DSN / 节点密钥）
  DSN         也可直接给
  PROBE_URL   probe 用的地址，默认 http://127.0.0.1:8081（回环免 https，见 s2s.checkScheme）
  EXPECT_VERSION 默认 v0.23.0

用法
----
  python3 deploy/qa-v023.py
"""
import base64
import hashlib
import json
import os
import secrets
import subprocess
import sys
import time
import urllib.error
import urllib.request

BASE = os.environ.get("BASE", "http://127.0.0.1:8081/api/v1")
ENV = os.environ.get("ENV", os.path.expanduser("~/.config/dangerous/server.env"))
PROBE_URL = os.environ.get("PROBE_URL", "http://127.0.0.1:8081")


def _expect_version():
    """期望版本：优先环境变量，其次读脚本旁边的 VERSION 文件。

    不把版本号写死在脚本里：写死的话每发一版 script 都会「预期 v0.23.0、实际 v0.23.1」
    而红一项 —— 这种失败与代码无关，却会训练人忽略红色的 FAIL。
    """
    v = os.environ.get("EXPECT_VERSION", "")
    if v:
        return v
    p = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "VERSION")
    try:
        return open(p, encoding="utf-8").read().strip()
    except OSError:
        return ""


EXPECT_VERSION = _expect_version()

KEY_PATH = os.environ.get("NODE_KEY", os.path.expanduser("~/.config/dangerous/node.key"))
KEY_HEADER = "dangerous-node-key-v1-ed25519:"

PW = "QaV23!Pass2026"
TMP_USER = "qa_v23_acct"     # 用来验触发器的普通账号
TMP_ADMIN = "qa_v23_admin"   # 用来调管理端接口的管理员

S2S_VERSION = "dangerous-s2s-v1"
DIR_PATH = "/api/v1/federation/directory"

results = []


def check(name, ok, detail=""):
    results.append((name, bool(ok), detail))
    print(("PASS " if ok else "FAIL ") + name
          + (("  → " + str(detail)) if detail and not ok else ""))


def skip(name, reason):
    results.append((name, None, reason))
    print("SKIP " + name + "  → " + reason)


# ── 环境 ────────────────────────────────────────────────────
DSN = os.environ.get("DSN", "")
if not DSN and os.path.exists(ENV):
    for line in open(ENV, encoding="utf-8"):
        if line.startswith("DANGEROUS_DB_DSN="):
            DSN = line.split("=", 1)[1].strip()
            break
if not DSN:
    print("找不到 DANGEROUS_DB_DSN：请设置 DSN 环境变量或 ENV 指向 server.env")
    sys.exit(2)


def sql(q):
    r = subprocess.run(["psql", DSN, "-tAqc", q], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(r.stderr.strip() + "\nSQL: " + q)
    return r.stdout.strip()


def sql_rows(q):
    return [ln for ln in sql(q).splitlines() if ln.strip()]


def call(method, path, body=None, headers=None, base=None, token=None):
    data = json.dumps(body).encode() if body is not None else None
    root = base or BASE
    req = urllib.request.Request(root + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    try:
        with urllib.request.urlopen(req, timeout=40) as resp:
            raw = resp.read()
            return resp.status, (json.loads(raw) if raw else {}), dict(resp.headers)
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


# ── S2S 签名 ────────────────────────────────────────────────
def load_seed():
    """读出节点私钥的 32 字节 seed。文件格式见 federation/keys.go。"""
    raw = open(KEY_PATH, encoding="utf-8").read().strip()
    if not raw.startswith(KEY_HEADER):
        raise RuntimeError("节点密钥文件缺少前缀 %r" % KEY_HEADER)
    return base64.b64decode(raw[len(KEY_HEADER):])


def s2s_headers(method, path, query="", body=b"", ts=None, nonce=None, sign_path=None, sign_query=None):
    """签一组 S2S 头。

    sign_path / sign_query 允许与**实际**请求不一致 —— 那正是「中间人改包」的
    样子，用来验证签名真的绑定了路径与查询串。
    """
    from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey

    priv = Ed25519PrivateKey.from_private_bytes(load_seed())
    ts = str(int(time.time())) if ts is None else str(ts)
    nonce = nonce or secrets.token_hex(16)
    canon = "\n".join([
        S2S_VERSION,
        method.upper(),
        sign_path if sign_path is not None else path,
        sign_query if sign_query is not None else query,
        ts,
        nonce,
        hashlib.sha256(body).hexdigest(),
    ])
    sig = base64.b64encode(priv.sign(canon.encode("utf-8"))).decode()
    return {
        "X-Fed-Node": NODE_STR,
        "X-Fed-Ts": ts,
        "X-Fed-Nonce": nonce,
        "X-Fed-Sig": sig,
    }


def hit_directory(query, headers):
    """带 query 打目录接口，返回 (status, body, headers)。"""
    path = "/federation/directory"
    if query:
        path += "?" + query
    return call("GET", path, headers=headers)


# ── 清理 ────────────────────────────────────────────────────
def cleanup():
    """删掉两个临时账号及其会话/审计。任何一步失败都不抛，尽量删干净。

    顺序不能反：admin_audit.admin_id 是 NOT NULL 外键（NO ACTION），
    先删账号会被 23503 拦住，而且那个错误长得像「账号不存在」。
    """
    for u in (TMP_ADMIN, TMP_USER):
        try:
            ids = sql_rows("SELECT id FROM accounts WHERE username = '%s'" % u)
        except Exception as e:  # noqa: BLE001
            print("（清理时查不到 %s：%s）" % (u, e))
            continue
        for aid in ids:
            try:
                sql("DELETE FROM admin_audit WHERE admin_id = %s" % aid)
                sql("UPDATE admin_audit SET target_id = NULL WHERE target_id = %s" % aid)
                sql("DELETE FROM sessions WHERE account_id = %s" % aid)
                sql("DELETE FROM accounts WHERE id = %s" % aid)
            except Exception as e:  # noqa: BLE001
                print("（清理账号 %s 时出错，需人工确认：%s）" % (aid, e))


def make_admin(username):
    """注册一个账号，再用 SQL 把它提成已批准的管理员。

    为什么不直接用现成的 admin：它的口令在 server.env 里，而且首登强制改密 ——
    两种情况都会让脚本在别人的机器上一跑就挂。造一个临时管理员更可靠，
    而且用完就删，不留痕。
    """
    call("POST", "/register", {"username": username, "password": PW, "phone": "13900000023"})
    aid = sql("SELECT id FROM accounts WHERE username = '%s' LIMIT 1" % username)
    if not aid:
        return None, None
    sql("""UPDATE accounts SET account_status = 'active', role = 'admin', is_admin = true,
                  approved_at = now(), must_change_password = false
            WHERE id = %s""" % aid)
    st, body, _ = call("POST", "/login", {"username": username, "password": PW})
    if st != 200:
        return aid, None
    return aid, body.get("token")


NODE_STR = ""


def main():
    global NODE_STR
    print("=== v0.23.0 联邦目录同步验收 ===")
    print("BASE =", BASE)

    # ── 1. 结构与迁移 ───────────────────────────────────────
    applied = sql("SELECT count(*) FROM schema_migrations WHERE version LIKE '0023%'")
    check("1. 迁移 0023 已应用", applied == "1", "命中 %s 条" % applied)

    cols = sql_rows("""SELECT column_name FROM information_schema.columns
                        WHERE table_name = 'accounts' AND column_name = 'fed_seq'""")
    check("2. accounts.fed_seq 存在", cols == ["fed_seq"], cols)

    zero = sql("SELECT count(*) FROM accounts WHERE fed_seq = 0")
    check("2b. 存量账号都已补号（无 fed_seq=0）", zero == "0", "还有 %s 行为 0" % zero)

    seqs = sql("SELECT count(*) FROM pg_class WHERE relkind = 'S' AND relname = 'accounts_fed_seq'")
    check("3. 序号序列 accounts_fed_seq 存在", seqs == "1", seqs)

    trig = sql_rows("""SELECT tgname FROM pg_trigger
                        WHERE tgrelid = 'accounts'::regclass AND NOT tgisinternal""")
    check("4. 触发器 accounts_fed_bump_trg 存在且挂在 accounts 上",
          "accounts_fed_bump_trg" in trig, trig)

    idx = sql_rows("""SELECT indexname FROM pg_indexes
                       WHERE tablename = 'accounts' AND indexname = 'accounts_home_node_fed_seq_idx'""")
    check("5. 索引 accounts_home_node_fed_seq_idx 存在", idx == ["accounts_home_node_fed_seq_idx"], idx)

    peer_cols = sql_rows("""SELECT column_name FROM information_schema.columns
                             WHERE table_name = 'federation_peers'
                             ORDER BY ordinal_position""")
    need = ["node_id", "cursor", "digest", "last_sync_at", "last_error", "fail_count"]
    miss = [c for c in need if c not in peer_cols]
    check("6. federation_peers 字段齐全", not miss, {"缺": miss, "实际": peer_cols})

    cons = sql("""SELECT pg_get_constraintdef(oid) FROM pg_constraint
                   WHERE conrelid = 'federation_peers'::regclass AND contype = 'c'""")
    # 🔴 这里必须限定 0..1023，不能是 1..1023。0023 当初写成 BETWEEN 1 AND 1023，
    # 注释说「0 是自己，不可能出现在这里」—— 而 0 是第一个部署的机器的节点号。
    # 结果是 n1 存不下「我拉到 n0 的哪儿了」，每 10 秒全量重拉一遍，
    # 界面上永远显示 never_synced（迁移 0024 修）。
    check("6b. federation_peers.node_id 限定 0..1023（0 也合法）",
          "1023" in cons and ">= 1" not in cons, cons)

    # ── 2. 触发器真行为（用真实注册路径，不用手写 INSERT）──
    cleanup()
    st, body, _ = call("POST", "/register", {"username": TMP_USER, "password": PW, "phone": "13900000024"})
    if st not in (200, 201):
        check("7. 新建账号自动取号", False, "临时账号注册失败（%s %s）" % (st, err_msg(body)))
    else:
        aid = sql("SELECT id FROM accounts WHERE username = '%s' LIMIT 1" % TMP_USER)
        seq0 = int(sql("SELECT fed_seq FROM accounts WHERE id = %s" % aid))
        check("7. 新建账号自动取号（fed_seq > 0）", seq0 > 0, seq0)

        # 心跳只改 last_seen_at，不该让全网重新同步一遍。
        sql("UPDATE accounts SET last_seen_at = now() WHERE id = %s" % aid)
        seq1 = int(sql("SELECT fed_seq FROM accounts WHERE id = %s" % aid))
        check("8. 只改 last_seen_at 不涨号（心跳不触发同步）", seq1 == seq0, "%s → %s" % (seq0, seq1))

        # 真改资料必须涨号，否则「改了昵称，别人永远看不到」。
        sql("UPDATE accounts SET nickname = 'verifier' WHERE id = %s" % aid)
        seq2 = int(sql("SELECT fed_seq FROM accounts WHERE id = %s" % aid))
        check("9. 改昵称会涨号（变更能传出去）", seq2 > seq1, "%s → %s" % (seq1, seq2))

        # 显式写 fed_seq 必须被尊重：管理员手工重排 / 数据搬迁时要靠这个。
        sql("UPDATE accounts SET fed_seq = 7 WHERE id = %s" % aid)
        seq3 = int(sql("SELECT fed_seq FROM accounts WHERE id = %s" % aid))
        check("10. 显式写入 fed_seq 被尊重（不覆盖成 nextval）", seq3 == 7, seq3)

    # ── 3. 目录接口鉴权 ─────────────────────────────────────
    st, man, _ = call("GET", "/federation/manifest")
    if st == 200 and man.get("nodes"):
        NODE_STR = man["nodes"][0].get("id", "")
        REALM = man["nodes"][0].get("realm", "")
    else:
        check("11. 能读到清单（后续用例的前提）", False, st)
        return
    check("11. 清单可读且拿到本节点号", NODE_STR.startswith("n"), NODE_STR)

    st, b, _ = call("GET", "/federation/directory")
    check("12. 匿名访问目录 → 401", st == 401, {"status": st, "body": b})
    check("12b. 错误码 s2s_unknown_node（不泄露有没有连库）",
          code_of(b) == "s2s_unknown_node", code_of(b))

    st, b, _ = hit_directory("", {"X-Fed-Node": NODE_STR})
    check("13. 只有节点号、没有签名 → 401", st == 401, st)

    try:
        import cryptography  # noqa: F401
    except Exception as e:  # noqa: BLE001
        skip("14. 真签名访问目录", "缺 cryptography：%s" % e)
        skip("15–20. 目录内容与绑定", "缺 cryptography")
    else:
        # 伪造签名：节点号对、签名垃圾，必须拒。
        st, b, _ = hit_directory("", {
            "X-Fed-Node": NODE_STR,
            "X-Fed-Ts": str(int(time.time())),
            "X-Fed-Nonce": secrets.token_hex(16),
            "X-Fed-Sig": base64.b64encode(secrets.token_bytes(64)).decode(),
        })
        check("14. 伪造签名 → 401 s2s_bad_signature",
              st == 401 and code_of(b) == "s2s_bad_signature", {"status": st, "code": code_of(b)})

        # 自称一个不在清单里的节点（用真私钥签，但节点号是假的）。
        hdr = s2s_headers("GET", DIR_PATH, "")
        hdr["X-Fed-Node"] = "n1023"
        st, b, _ = hit_directory("", hdr)
        check("14b. 不在清单里的节点号 → 401 s2s_unknown_node",
              st == 401 and code_of(b) == "s2s_unknown_node", {"status": st, "code": code_of(b)})

        # 过期时间戳：树莓派没 RTC，这条会明确告诉运维「去对时」。
        st, b, _ = hit_directory("", s2s_headers("GET", DIR_PATH, "",
                                                ts=int(time.time()) - 600))
        check("14c. 时间戳超窗 → 401 s2s_expired",
              st == 401 and code_of(b) == "s2s_expired", {"status": st, "code": code_of(b)})

        # 合法签名 → 200。
        q = "since=0&limit=5"
        hdr = s2s_headers("GET", DIR_PATH, q)
        st, page, phdr = hit_directory(q, hdr)
        check("15. 合法签名访问目录 → 200", st == 200, {"status": st, "body": page})

        if st == 200:
            for k in ("realm", "node", "digest", "cursor", "more", "accounts"):
                if k not in page:
                    check("15b. 响应字段齐全", False, "缺 %s" % k)
                    break
            else:
                check("15b. 响应字段齐全", True)
            check("15c. realm 与清单一致", page.get("realm") == REALM, page.get("realm"))
            check("15d. node 为本节点", page.get("node") == NODE_STR, page.get("node"))
            check("15e. 不可缓存（no-store）",
                  (phdr.get("Cache-Control") or "") == "no-store", phdr.get("Cache-Control"))

            digest = str(page.get("digest") or "")
            parts = digest.split(":")
            ok_shape = len(parts) == 2 and parts[0].isdigit() and parts[1].isdigit()
            check("16. digest 形如「行数:最大序号」", ok_shape, digest)
            rows_total = int(parts[0]) if ok_shape else -1
            max_seq = int(parts[1]) if ok_shape else -1
            check("16b. cursor 不超过最大序号（防对端游标越界）",
                  0 <= int(page.get("cursor", -1)) <= max_seq,
                  {"cursor": page.get("cursor"), "max_seq": max_seq})

            accts = page.get("accounts") or []
            check("17. limit 生效（本次 ≤5 条）", len(accts) <= 5, len(accts))
            check("17b. more 与总数自洽",
                  (len(accts) == 5 and page.get("more") is True) if rows_total > 5
                  else page.get("more") is False,
                  {"more": page.get("more"), "got": len(accts), "total": rows_total})

            if accts:
                a0 = accts[0]
                check("18. 每条记录带 id/username/password_hash（这就是必须签名的原因）",
                      all(k in a0 for k in ("id", "username", "password_hash")),
                      sorted(a0.keys()))
                check("18b. 只包含本节点自己的账号（home_node 一致）",
                      all(a.get("home_node") == int(NODE_STR[1:]) for a in accts),
                      [a.get("home_node") for a in accts])
                check("18c. 序号升序（游标推进才有意义）",
                      [a.get("fed_seq") for a in accts] == sorted(a.get("fed_seq") for a in accts),
                      [a.get("fed_seq") for a in accts])
                # 手机号密文绝不能跨节点：各节点 KEK 不同，搬过去解不开。
                leaked = [k for k in ("phone_cipher", "phone_hash") if k in a0]
                check("19. 响应里没有手机号密文/查重键", not leaked, leaked)
                check("19b. 响应里没有 last_seen_at（在线位置不是身份）",
                      "last_seen_at" not in a0, sorted(a0.keys()))
            else:
                check("18. 目录里有账号（本机至少一个）", False, "accounts 为空")

        # 重放同一个 nonce：第二次必须拒。
        q2 = "since=0&limit=1"
        hdr2 = s2s_headers("GET", DIR_PATH, q2)
        st_first, _, _ = hit_directory(q2, hdr2)
        st_second, b_second, _ = hit_directory(q2, hdr2)
        check("20. 首次请求通过、原样重放被拒",
              st_first == 200 and st_second == 401 and code_of(b_second) == "s2s_replay",
              {"first": st_first, "second": st_second, "code": code_of(b_second)})

        # 签名绑定查询串：签的时候不带 since，实际请求带 → 必须拒。
        # 不绑的话中间人可以改 since，让同步「永远拉不到最近变更」而请求仍然合法。
        st, b, _ = hit_directory("since=1", s2s_headers("GET", DIR_PATH, ""))
        check("20b. 改了 query 的请求 → 401（签名绑定了查询串）",
              st == 401 and code_of(b) == "s2s_bad_signature", {"status": st, "code": code_of(b)})

        # 签名绑定路径：把目录接口的签名搬到 status 上必须失效。
        st, b, _ = hit_directory("", s2s_headers("GET", DIR_PATH, "",
                                                sign_path="/api/v1/federation/status"))
        check("20c. 签名绑定路径（搬用到别的接口必失败）",
              st == 401, {"status": st, "code": code_of(b)})

    # ── 4. 单节点不该产生对端状态 ──────────────────────────
    self_id = int(NODE_STR[1:]) if NODE_STR[1:].isdigit() else -1
    cnt = sql("SELECT count(*) FROM federation_peers WHERE node_id = %d" % self_id) if self_id >= 0 else "-1"
    check("21. 不会把自己当对端同步（federation_peers 无本节点行）", cnt == "0", cnt)

    # ── 5. 管理端接口 ───────────────────────────────────────
    st, b, _ = call("GET", "/admin/federation/nodes")
    check("22. 未登录访问管理接口 → 401", st == 401, st)

    admin_id, token = make_admin(TMP_ADMIN)
    if not token:
        skip("23–30. 管理端接口", "临时管理员登录失败（%s）" % (admin_id and "已建账号但登录失败" or "注册失败"))
    else:
        st, view, _ = call("GET", "/admin/federation/nodes", token=token)
        check("23. 节点列表可读", st == 200, {"status": st, "body": view})
        if st == 200:
            nodes = view.get("nodes") or []
            selfnode = next((n for n in nodes if n.get("self")), None)
            check("23b. 列表里有本节点且标记 self", selfnode is not None, nodes[:1])
            check("23c. 本节点条目带公钥", bool((selfnode or {}).get("pubkey")), (selfnode or {}).get("pubkey"))
            check("23d. 清单 rev ≥ 1", isinstance(view.get("rev"), int) and view["rev"] >= 1, view.get("rev"))
            check("23e. 报告同步开关状态", isinstance(view.get("sync_enabled"), bool), view.get("sync_enabled"))
            check("23f. 不把公钥私钥混为一谈（响应里没有私钥字段）",
                  not any(k in view for k in ("priv", "private_key", "seed")), list(view.keys()))

        st, pr, _ = call("POST", "/admin/federation/probe", {"url": PROBE_URL}, token=token)
        check("24. 探针能读到自己", st == 200, {"status": st, "body": pr})
        if st == 200:
            check("24b. 探针认出自签有效", pr.get("self_signed") is True, pr.get("self_signed"))
            check("24c. 探针认出自个（is_self）", pr.get("is_self") is True, pr.get("is_self"))
            check("24d. 信任域一致", pr.get("same_realm") is True, pr.get("same_realm"))
            fp = str(pr.get("fingerprint") or "")
            # 6 组 × 4 位十六进制 + 5 个冒号 = 29 字符（SHA256 前 12 字节）。
            check("24e. 指纹格式为分组十六进制（xxxx:xxxx:… 共 6 组）",
                  len(fp) == 29 and fp.count(":") == 5
                  and all(len(g) == 4 and all(c in "0123456789abcdef" for c in g)
                          for g in fp.split(":")), fp)

        st, b, _ = call("POST", "/admin/federation/nodes",
                        {"url": PROBE_URL, "expected_pubkey": "", "accept": True}, token=token)
        check("25. 把自己加进来 → 409 self_node",
              st == 409 and code_of(b) == "self_node", {"status": st, "code": code_of(b)})

        st, b, _ = call("DELETE", "/admin/federation/nodes/" + NODE_STR, token=token)
        check("26. 删除本节点 → 409 self_node",
              st == 409 and code_of(b) == "self_node", {"status": st, "code": code_of(b)})

        st, b, _ = call("DELETE", "/admin/federation/nodes/notanode", token=token)
        check("26b. 非法节点号 → 400", st == 400, {"status": st, "body": b})

        rev_before = sql("SELECT COALESCE(max(rev), 0) FROM federation_manifest")
        st, pub, _ = call("POST", "/admin/federation/publish", {}, token=token)
        check("27. 重新发布清单成功", st == 200, {"status": st, "body": pub})
        if st == 200:
            rev_after = int(sql("SELECT COALESCE(max(rev), 0) FROM federation_manifest"))
            check("27b. rev 递增且与库里一致（清单真的落库了）",
                  rev_after == int(rev_before) + 1 == int(pub.get("rev")),
                  {"before": rev_before, "after": rev_after, "reported": pub.get("rev")})
            check("27c. 发布的清单带签名", bool(pub.get("signature")), pub.get("signature"))

        st, sy, _ = call("POST", "/admin/federation/sync", {}, token=token)
        check("28. 强制同步成功", st == 200, {"status": st, "body": sy})
        if st == 200:
            # 不能断言「没有对端」：本脚本跑在生产节点上，而生产节点的清单里
            # 可能真的有对端（比如做双节点验收时加进来的 n1）。
            # 该断言的是「没有失败的对端」——联邦的前提是一台出错不影响其他台。
            peers = sy.get("peers") or []
            bad = [p for p in peers if not p.get("ok")]
            check("28b. 没有失败的对端（%d 个对端）" % len(peers), not bad, bad)
            check("28c. 拉取计数与对端结果自洽",
                  sy.get("pulled") == sum(p.get("pulled", 0) for p in peers),
                  {"pulled": sy.get("pulled"), "peers": peers})

        acts = sql_rows("""SELECT DISTINCT action FROM admin_audit
                            WHERE admin_id = %s""" % admin_id)
        check("29. 管理动作留痕", "manifest_publish" in acts and "federation_force_sync" in acts, acts)

    # ── 6. 回归：老路径没被碰坏 ────────────────────────────
    root = BASE.rsplit("/api/v1", 1)[0]
    st, health, _ = call("GET", "/healthz", base=root)
    check("30. healthz 正常且版本为 %s" % EXPECT_VERSION,
          st == 200 and health.get("version") == EXPECT_VERSION,
          {"status": st, "version": health.get("version")})
    st, _, _ = call("GET", "/conversations")
    check("30b. 未登录访问受保护接口仍是 401", st == 401, st)
    st, b, _ = call("POST", "/login", {"username": TMP_USER, "password": PW})
    check("30c. 未批准账号登录仍被正确拦下（登录路径没被同步改动牵连）",
          st in (401, 403), {"status": st, "code": code_of(b)})

    # 跨 realm 的 403 需要第二台机器（另一 realm）才能真跑，单机造不出来。
    skip("31. 跨信任域取目录 → 403", "需要另一 realm 的节点；已在 httpapi 单测里覆盖")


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
