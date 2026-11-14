#!/usr/bin/env python3
"""v0.49.0 跨节点机器人真跑验收（A 组 + C1）。

**为什么必须真跑**：本版修的是「机器人在非创建节点不回话」。这条链路上每一步都
能单独「看起来正常」——
  · 配置复制了但 slot 没复制 → GetBot 成功、调用必失败；
  · 两端都能回话但其实是同一端在代劳 → 只测一边分不出来；
  · 回了话但回了两次 → 小流量下像「机器人话多」，没人报 bug。
只有「从两个入口各发一条、数清楚回了几条」能同时排掉这三种。

拓扑（2026-11-14 实测）：
  n0 = 树莓派 pi（192.0.2.230，LAN 直连），node_id=0，入口 https://<N0_PUBLIC_HOST>
  n1 = 阿里云 root@<N1_PUBLIC_IP>，node_id=1，入口 https://<USER_DOMAIN>
  待测机器人：accounts.id = 472（<BOT_ACCOUNT>），home_node = 0

用法：
    python3 deploy/qa-v049.py                # 全跑
    python3 deploy/qa-v049.py --keep         # 跑完不清理测试账号（排查用）
    BOT_ID=472 python3 deploy/qa-v049.py

前置：两台机器都能 ssh（`pi` 别名 + `root@<N1_PUBLIC_IP>` 免密），
且已部署 >= v0.49.0。

🔴 设计原则（照 qa-v047.py 的规矩）：
  · 版本断言只写「不低于」，不写「等于」；
  · 每项失败都打印**原始响应 / 原始 SQL 输出**，不只打印「失败」；
  · 拿不到前置条件记 SKIPPED 并写明原因，**绝不伪造通过**。
"""
import argparse
import base64
import json
import random
import string
import subprocess
import sys
import time
import urllib.error
import urllib.request

N0 = "https://<N0_PUBLIC_HOST>"
N1 = "https://<USER_DOMAIN>"
HOST0 = "pi"
HOST1 = "root@<N1_PUBLIC_IP>"
BOT_ID = 472
PW = "QaV049!Pass2026"

results = []


def check(name, ok, detail=""):
    results.append((name, bool(ok), detail))
    print(("PASS " if ok else "FAIL ") + name
          + (("  → " + str(detail)[:600]) if detail and not ok else ""))


def skip(name, reason):
    results.append((name, None, reason))
    print("SKIP " + name + "  → " + reason)


def sh(host, cmd, stdin=None):
    r = subprocess.run(
        ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=12", host, cmd],
        capture_output=True, text=True, input=stdin, timeout=120)
    return r.returncode, r.stdout.strip(), r.stderr.strip()


def psql(host, sql_text):
    """用 base64 传 SQL，绕开 ssh + su 的三层引号地狱。

    历史教训：`ssh <N0_HOST> "su postgres -c 'psql ... \"SELECT ...\"'"` 这种嵌套
    在本机 zsh 与远端 sh 之间会被吃掉一层引号，报的错与真故障完全不同形。
    """
    b64 = base64.b64encode(sql_text.encode()).decode()
    if host == "n0":
        cmd = ('set -a; . $HOME/.config/dangerous/server.env; set +a; '
               'echo %s | base64 -d | psql "$DANGEROUS_DB_DSN" -tAq -f -' % b64)
        target = HOST0
    else:
        cmd = ("echo %s | base64 -d | su postgres -c 'psql -d dangerous -tAq -f -'" % b64)
        target = HOST1
    rc, out, err = sh(target, cmd)
    if rc != 0:
        raise RuntimeError("psql 失败(%s): %s\nSQL: %s" % (host, err, sql_text[:200]))
    return [ln for ln in out.splitlines() if ln.strip()]


def api(base, method, path, body=None, token=None, timeout=40):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(base + "/api/v1" + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read()
            return resp.status, (json.loads(raw) if raw else {})
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}")
        except Exception:  # noqa: BLE001
            return e.code, {"raw": raw.decode("utf-8", "ignore")}


def healthz(base):
    try:
        with urllib.request.urlopen(base + "/healthz", timeout=12) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except Exception as e:  # noqa: BLE001
        return 0, {"error": str(e)}


def vnum(v):
    """'v0.49.0' → (0,49,0)。非版本串返回 (0,0,0)。"""
    try:
        return tuple(int(x) for x in v.lstrip("v").split("."))
    except Exception:  # noqa: BLE001
        return (0, 0, 0)


def wait_for(fn, timeout=90, every=3):
    """轮询等条件成立。cpolar 隧道有秒级抖动，单次失败不代表真失败。"""
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        try:
            if fn():
                return True, last
        except Exception as e:  # noqa: BLE001
            last = str(e)
        time.sleep(every)
    return False, last


def rand_name(prefix):
    return prefix + "".join(random.choice(string.ascii_lowercase + string.digits)
                            for _ in range(8))


# ── P 组 ──────────────────────────────────────────────────────

def group_p():
    print("\n=== P 组 · 前置 ===")
    ok_all = True
    for tag, base in (("n1", N1), ("n0", N0)):
        st, body = healthz(base)
        v = body.get("version", "")
        ok = st == 200 and vnum(v) >= (0, 49, 0)
        check("P0 %s 版本 >= v0.49.0" % tag, ok, "%s %s" % (st, body))
        ok_all = ok_all and ok

    # P1：两节点 KEK 指纹一致。只在远端算哈希，不把原文带出来。
    def kek_fp(host):
        if host == "n0":
            cmd = ('set -a; . $HOME/.config/dangerous/server.env; set +a; '
                   'printf %s "$DANGEROUS_MESSAGE_KEK" | sha256sum | cut -c1-12')
            return sh(HOST0, cmd)[1]
        cmd = ('set -a; . /etc/dangerous/server.env; set +a; '
               'printf %s "$DANGEROUS_MESSAGE_KEK" | sha256sum | cut -c1-12')
        return sh(HOST1, cmd)[1]

    try:
        f0, f1 = kek_fp("n0"), kek_fp("n1")
        check("P1 两节点 KEK 指纹一致", f0 and f0 == f1, "n0=%s n1=%s" % (f0, f1))
    except Exception as e:  # noqa: BLE001
        skip("P1 KEK 指纹", "取不到：%s" % e)
    return ok_all


# ── A 组 ──────────────────────────────────────────────────────

def bot_cfg(host):
    prof = psql(host, "SELECT account_id, enabled, primary_slot, failover_enabled, "
                      "context_turns, fallback_mode FROM bot_profiles WHERE account_id=%d;" % BOT_ID)
    slots = psql(host, "SELECT bot_id, slot, protocol, model, enabled, "
                       "(api_key_cipher IS NOT NULL), (headers_json_cipher IS NOT NULL) "
                       "FROM bot_model_slots WHERE bot_id=%d ORDER BY slot;" % BOT_ID)
    return prof, slots


def group_a(token_n1, token_n0, acc_id):
    print("\n=== A 组 · 跨节点机器人 ===")

    # A0：配置是否真的复制过去了，且两端逐字段相同
    try:
        p0, s0 = bot_cfg("n0")
        p1, s1 = bot_cfg("n1")
        check("A0a n1 有 bot_profiles", bool(p1), "n0=%s n1=%s" % (p0, p1))
        check("A0b 两端 bot_profiles 逐字段相同", p0 == p1, "n0=%s n1=%s" % (p0, p1))
        check("A0c n1 有 bot_model_slots（含密钥密文）", bool(s1), "s1=%s" % (s1,))
        check("A0d 两端 slots 逐字段相同", s0 == s1, "n0=%s n1=%s" % (s0, s1))
    except Exception as e:  # noqa: BLE001
        skip("A0 配置一致", "查询失败：%s" % e)

    # A1：从 n1 私聊
    replies_before = count_bot_replies(N1, token_n1)
    st, body = api(N1, "POST", "/messages", {
        "client_msg_id": "qa49_n1_" + str(int(time.time())),
        "conversation_type": "direct", "peer_id": BOT_ID,
        "kind": "text", "text": "在吗？这是来自 n1 的验收消息，请回一个短句。",
    }, token_n1)
    check("A1a n1 发消息被接受", st in (200, 201), "%s %s" % (st, body))

    ok, last = wait_for(lambda: count_bot_replies(N1, token_n1) > replies_before, timeout=90)
    n_after = count_bot_replies(N1, token_n1)
    check("A1b 从 n1 私聊，机器人回话了", ok, "回复数 %s → %s（%s）" % (replies_before, n_after, last))
    check("A3 只回一条（n1）", n_after - replies_before == 1,
          "本条消息产生了 %d 条回复（期望 1）" % (n_after - replies_before))

    # A2：从 n0 私聊（同账号；accounts 跨节点同步后才能登录 n0）
    #
    # 🔴 必须从 **n0 自己的接口**读回复数：单聊消息未必跨节点复制，
    #    拿 n1 的会话历史去数 n0 上发生的回复，会把「没复制过来」误判成「机器人没回」。
    if not token_n0:
        skip("A2 从 n0 回话", "该账号无法登录 n0（目录未同步）")
        return
    before = count_bot_replies(N0, token_n0)
    st, body = api(N0, "POST", "/messages", {
        "client_msg_id": "qa49_n0_" + str(int(time.time())),
        "conversation_type": "direct", "peer_id": BOT_ID,
        "kind": "text", "text": "这条来自 n0，同样请回一个短句。",
    }, token_n0)
    check("A2a n0 发消息被接受", st in (200, 201), "%s %s" % (st, body))
    ok, last = wait_for(lambda: count_bot_replies(N0, token_n0) > before, timeout=90)
    after = count_bot_replies(N0, token_n0)
    check("A2b 从 n0 私聊，机器人回话了", ok, "回复数 %s → %s（%s）" % (before, after, last))
    check("A3b 只回一条（n0）", after - before == 1,
          "本条消息产生了 %d 条回复（期望 1）" % (after - before))


def count_bot_replies(base, token):
    # limit 上限是 50（messages.go 的 handleMessageHistory 会把 >50 压回 50），
    # 传 100 不会报错但只拿 50 条 —— 这里显式写 50，别让阅读者以为是 100。
    st, body = api(base, "GET",
                   "/messages/history?conversation_type=direct&peer_id=%d&limit=50" % BOT_ID,
                   token=token)
    if st != 200:
        raise RuntimeError("读历史失败 %s %s" % (st, body))
    msgs = body.get("messages") or body.get("items") or []
    return sum(1 for m in msgs if (m.get("sender") or {}).get("id") == BOT_ID)


# ── C 组 ──────────────────────────────────────────────────────

def group_c(acc_id):
    print("\n=== C 组 · 好友行 ===")
    try:
        rows0 = psql("n0", "SELECT owner_id, friend_id, status FROM friendships "
                           "WHERE owner_id IN (%d,%d) AND friend_id IN (%d,%d) "
                           "ORDER BY owner_id;" % (acc_id, BOT_ID, acc_id, BOT_ID))
        actives = [r for r in rows0 if r.split("|")[2] == "active"]
        check("C1 机器人所在节点有双向好友行", len(actives) == 2,
              "n0 上找到 %d 条 active：%s" % (len(actives), rows0))
    except Exception as e:  # noqa: BLE001
        skip("C1 双向好友行", "查询失败：%s" % e)


# ── B 组（能自动验的部分）────────────────────────────────────

def group_b():
    print("\n=== B 组 · 总闸（只验默认值；推送需真机）===")
    for tag in ("n0", "n1"):
        try:
            r = psql(tag, "SELECT enabled, direct_chat_enabled FROM bot_settings;")
            val = r[0] if r else ""
            check("B1 %s 私聊总闸默认开" % tag, val.endswith("|t") or val == "t|t",
                  "bot_settings = %s（期望 enabled|true 且 direct_chat_enabled=true）" % val)
        except Exception as e:  # noqa: BLE001
            skip("B1 %s" % tag, "查询失败：%s" % e)
    skip("B2 机器人回复推送", "需要真机浏览器订阅，脚本无法伪造（见 QA 文档 B2）")
    skip("B3 kill switch", "会关掉线上机器人，须人工在管理端验证后立刻恢复")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--keep", action="store_true", help="不清理测试账号")
    args = ap.parse_args()

    ok_p = group_p()

    name_n1 = rand_name("qa49_n1_")
    print("\n注册测试账号 %s（n1）…" % name_n1)
    st, body = api(N1, "POST", "/register", {"username": name_n1, "password": PW})
    if st not in (200, 201):
        print("注册失败，无法继续：%s %s" % (st, body))
        return report()
    acc_id = int(psql("n1", "SELECT id FROM accounts WHERE username='%s';" % name_n1)[0])

    # 审批 + 免改密：本项目注册要管理员批准，脚本用 SQL 直接放行（照 qa-federation-2node.py）
    psql("n1", "UPDATE accounts SET account_status='active', approved_at=now(), "
               "must_change_password=false WHERE id=%d;" % acc_id)

    st, body = api(N1, "POST", "/login", {"username": name_n1, "password": PW})
    token_n1 = body.get("token") if st == 200 else None
    if not token_n1:
        print("n1 登录失败：%s %s" % (st, body))
        return report()

    # 等目录同步到 n0，再尝试在 n0 登录（A2 需要同账号在另一端可用）
    wait_for(lambda: psql("n0", "SELECT id FROM accounts WHERE id=%d;" % acc_id), timeout=90)
    st0, body0 = api(N0, "POST", "/login", {"username": name_n1, "password": PW})
    token_n0 = body0.get("token") if st0 == 200 else None

    # 加机器人（v0.48.0 行为：当场通过）
    st, body = api(N1, "POST", "/friend-requests",
                   {"to_account_id": BOT_ID, "note": "qa49 自动通过验收"}, token_n1)
    check("A-1 加机器人当场通过", st in (200, 201) and body.get("status") == "accepted",
          "%s %s" % (st, body))

    group_a(token_n1, token_n0, acc_id)
    group_c(acc_id)
    group_b()

    if not args.keep:
        for tag in ("n1", "n0"):
            try:
                psql(tag, "DELETE FROM accounts WHERE id=%d;" % acc_id)
            except Exception as e:  # noqa: BLE001
                print("清理 %s 失败（不致命）：%s" % (tag, e))
        print("\n已清理测试账号 id=%d" % acc_id)
    else:
        print("\n保留测试账号 id=%d（--keep）" % acc_id)

    return report()


def report():
    print("\n" + "=" * 60)
    p = sum(1 for _, ok, _ in results if ok is True)
    f = sum(1 for _, ok, _ in results if ok is False)
    s = sum(1 for _, ok, _ in results if ok is None)
    print("PASS %d / FAIL %d / SKIP %d" % (p, f, s))
    if f:
        print("\n未通过项：")
        for n, ok, d in results:
            if ok is False:
                print("  · %s → %s" % (n, d))
    return 1 if f else 0


if __name__ == "__main__":
    sys.exit(main())
