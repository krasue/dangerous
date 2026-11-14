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
import ssl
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


def api(base, method, path, body=None, token=None, timeout=40, retries=5):
    """调后端接口。**传输层异常必须重试**，这是 cpolar 隧道的既有性质。

    v0.49.0 首跑就在第 302 行（登录 n0）挂了：
        ssl.SSLEOFError: EOF occurred in violation of protocol
    而同一时刻 curl healthz 三次全 200、curl POST /login 正常返 401 ——
    说明隧道是好的、请求也到得了后端，只是**首次 TLS 握手**偶发被掐。

    这不是线上故障，是量具的缺陷。而「量具坏了」与「被测量对象坏了」的红
    长得一模一样：一次未捕获的握手异常，表现成整个验收脚本中断，
    和「n0 真的登上不去」分不开。所以重试放在 api() 里，一次都不外泄。

    重试 5 次、退避 1/2/3/4 秒（累计约 10 秒）：实测 cpolar 的抖动会连续
    抽两三下，3 次重试（约 3 秒）不够。

    HTTPError 不重试：那是后端给出的真实响应（401/403/409 都是结论，不是抖动）。
    """
    data = json.dumps(body).encode() if body is not None else None
    last_err = None
    for attempt in range(1, retries + 1):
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
        except (urllib.error.URLError, OSError, ssl.SSLError) as e:
            last_err = e
            if attempt < retries:
                time.sleep(min(attempt, 4))   # 1/2/3/4 秒，累计约 10 秒
    raise RuntimeError("%s %s 重试 %d 次仍失败（传输层，不是后端应答）：%r"
                       % (method, path, retries, last_err))


def healthz(base):
    """探活。同样必须重试 —— 首跑的 P0 就红在这里：

        P0 n0 版本 >= v0.49.0 → 0 {'error': '<urlopen error [SSL: UNEXPECTED_EOF…>'}

    healthz 返回 0 时，check 打印出来的是「版本 0」，看着像「n0 还在跑旧版本」
    或「n0 根本没起」。而实际上 n0 一切正常，只是那一次 TLS 握手被掐了。
    「零值」和「真值很差」在断言里同形，这是本项目反复踩的一类：
    先分清「拿不到」和「拿到了坏值」，否则会去修一个不存在的问题。
    """
    last = None
    for attempt in range(1, 4):
        try:
            with urllib.request.urlopen(base + "/healthz", timeout=12) as resp:
                return resp.status, json.loads(resp.read() or b"{}")
        except (urllib.error.HTTPError,) as e:      # 后端真的给了应答
            return e.code, {"error": "http %d" % e.code}
        except (urllib.error.URLError, OSError, ssl.SSLError) as e:
            last = e
            if attempt < 3:
                time.sleep(0.7 * attempt)
    # 三次都拿不到：明确标成「未取到」，不要伪装成 status=0 的坏值
    return 0, {"error": "传输层三次失败：%r" % (last,)}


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

def bot_last_log(host):
    """读该节点最近一条 bot_call_logs，用来回答「机器人为什么没回」。

    只说「没回话」的验收是有缺陷的。v0.49.0 首跑就吃了这个亏：
    A1b 只报「回复数 0 → 0」，而库里那条记录写着 http_status=NULL /
    error_class=unknown —— 一路把排查引向「跨节点复制没生效」，
    实际是上游 402 余额不足（补上 quota 分类之后才看得见）。

    验收的价值不在于判红，而在于判红时**已经知道往哪查**。
    """
    try:
        rows = psql(host,
                    "SELECT coalesce(http_status::text,'NULL'), coalesce(error_class,'-'), "
                    "outcome, coalesce(elapsed_ms::text,'-'), coalesce(answer_runes::text,'-') "
                    "FROM bot_call_logs WHERE bot_id=%d ORDER BY id DESC LIMIT 1;" % BOT_ID)
    except Exception as e:  # noqa: BLE001
        return "查询失败：%s" % e
    return rows[0] if rows else "无记录（连调用都没发起，问题在触发链路而非上游）"


def ask_bot(label, base, token, n_host):
    """发一条私聊并数回复。A1 / A2 共用一套断言。

    共用不是为了少写几行，是为了让两处判据不会悄悄漂移 ——
    上一次两个分支各写一遍，A2 多了一句「只回一条」的 A3b，
    编号和 A1 的 A3 对不上，读报告时要猜。
    """
    try:
        before = count_bot_replies(base, token)
    except Exception as e:  # noqa: BLE001
        check("A%sa 读历史基线" % label, False, "读历史异常：%r" % e)
        return
    try:
        st, body = api(base, "POST", "/messages", {
            "client_msg_id": "qa49_a%s_%d" % (label, int(time.time() * 1000)),
            "conversation_type": "direct", "peer_id": BOT_ID,
            "kind": "text", "text": "这是来自 %s 的验收消息，请回一个短句。" % label,
        }, token)
    except Exception as e:  # noqa: BLE001
        check("A%sa 发消息被接受" % label, False, "请求异常：%r" % e)
        return
    check("A%sa 发消息被接受" % label, st in (200, 201), "%s %s" % (st, body))

    ok, last = wait_for(lambda: count_bot_replies(base, token) > before, timeout=90)
    try:
        after = count_bot_replies(base, token)
    except Exception as e:  # noqa: BLE001
        after = before
        last = (last or "") + "；收尾读历史异常：%r" % e
    detail = "回复数 %s → %s" % (before, after)
    if not ok:
        detail += "；%s 最近一次调用 http_status|error_class|outcome|ms|runes = %s" % (
            n_host, bot_last_log(n_host))
        if last:
            detail += "；轮询里的异常：%s" % last
    check("A%sb 机器人回话了" % label, ok, detail)
    check("A%sc 只回一条" % label, after - before == 1,
          "本条消息产生了 %d 条回复（期望 1）—— 双回比不回更像故障"
          % (after - before))


def bot_cfg(host):
    prof = psql(host, "SELECT account_id, enabled, primary_slot, failover_enabled, "
                      "context_turns, fallback_mode FROM bot_profiles WHERE account_id=%d;" % BOT_ID)
    slots = psql(host, "SELECT bot_id, slot, protocol, model, enabled, "
                       "(api_key_cipher IS NOT NULL), (headers_json_cipher IS NOT NULL) "
                       "FROM bot_model_slots WHERE bot_id=%d ORDER BY slot;" % BOT_ID)
    return prof, slots


def group_a(token_n1, token_n0):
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

    # A1：客户端在**非创建节点**（n1）时与机器人聊天 —— 这是用户的核心判据
    ask_bot("1", N1, token_n1, "n1")

    # A2：归属节点（n0）本身正常 —— 对照组。
    #
    # 🔴 v0.49.0 首跑这里用的是「同一账号登录 n0」，结果因目录未同步而 SKIP，
    #    整条判据白拿。同账号异节点登录是**另一项能力**（另有待验项），
    #    不该成为 A2 的前置：A2 要证的是「机器人在 n0 也能回话」，
    #    在 n0 注册一个本地账号同样能证，而且不受同步时序影响。
    #
    # 🔴 还必须从 **n0 自己的接口**读回复数：单聊消息未必跨节点复制，
    #    拿 n1 的会话历史去数 n0 上发生的回复，会把「没复制过来」误判成「机器人没回」。
    if not token_n0:
        skip("A2 从 n0 回话", "拿不到 n0 本地账号 token（见上文注册/登录失败原因）")
        return
    ask_bot("2", N0, token_n0, "n0")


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
    sql = ("SELECT owner_id, friend_id, status FROM friendships "
           "WHERE owner_id IN (%d,%d) AND friend_id IN (%d,%d) "
           "ORDER BY owner_id;" % (acc_id, BOT_ID, acc_id, BOT_ID))

    def snapshot():
        rows = psql("n0", sql)
        return [r for r in rows if r.split("|")[2] == "active"], rows

    try:
        # 🔴 必须等收敛，不能拍一次快照。v0.49.1/0.49.2 两次都在这条上误判：
        #    accept 事件走 outbox（秒级）、账号与关系表复制是分钟级。加完好友
        #    立刻查，看到的必然是「还在路上」的中间态。
        #    而 v0.49.3 之后事件本身也会因 accounts_not_synced 回 503 重试 ——
        #    状态机本来就不是瞬时的，判据也必须是「一段时间内收敛」。
        ok, _ = wait_for(lambda: len(snapshot()[0]) == 2, timeout=150)
        actives, rows = snapshot()
        check("C1 机器人所在节点有双向好友行", ok and len(actives) == 2,
              "n0 上 %d 条 active（期望 2）：%s；全部行：%s"
              % (len(actives), actives, rows))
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


def make_account(label, n_host, base_url):
    """在指定节点注册一个可用账号（注册 → SQL 审批 → 登录）。返回 (id, token, 错误)。

    审批用 SQL 直接放行，是因为本项目的注册要管理员批准；
    这只是省一步人工点击，不改变判定（照 qa-federation-2node.py 的既有做法）。

    🔴 任何一步失败都**不能抛出去**：v0.49.3 那轮就是因为 n0 登录撞上隧道
       连续三次抖动，RuntimeError 直接把整个脚本打断 —— 后面 B 组、C 组
       一行没跑就被判「验收失败」。单项拿不到就让它 SKIP，其余项照跑，
       报告才有信息量。这是「量具坏了不该伪装成被测对象坏了」的另一面。
    """
    name = rand_name("qa49_%s_" % label)
    print("\n注册测试账号 %s（%s）…" % (name, n_host))
    try:
        st, body = api(base_url, "POST", "/register", {"username": name, "password": PW})
        if st not in (200, 201):
            return None, None, "%s 注册失败：%s %s" % (n_host, st, body)
        rows = psql(n_host, "SELECT id FROM accounts WHERE username='%s';" % name)
        if not rows:
            return None, None, "%s 注册成功但库里查不到 %s" % (n_host, name)
        acc = int(rows[0])
        psql(n_host, "UPDATE accounts SET account_status='active', approved_at=now(), "
                     "must_change_password=false WHERE id=%d;" % acc)
        st, body = api(base_url, "POST", "/login", {"username": name, "password": PW})
        tok = body.get("token") if st == 200 else None
        if not tok:
            return acc, None, "%s 登录失败：%s %s" % (n_host, st, body)
        return acc, tok, None
    except Exception as e:  # noqa: BLE001
        return None, None, "%s 建账号时异常（不中断本次验收）：%r" % (n_host, e)


def befriend_bot(base_url, token, label):
    """加机器人为好友（v0.48.0 起机器人当场通过）。失败只记 FAIL，不抛。"""
    try:
        st, body = api(base_url, "POST", "/friend-requests",
                       {"to_account_id": BOT_ID, "note": "qa49 自动通过验收"},
                       token)
    except Exception as e:  # noqa: BLE001
        check("%s 加机器人当场通过" % label, False, "请求异常：%r" % e)
        return
    check("%s 加机器人当场通过" % label,
          st in (200, 201) and body.get("status") == "accepted", "%s %s" % (st, body))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--keep", action="store_true", help="不清理测试账号")
    args = ap.parse_args()

    group_p()

    acc_n1, token_n1, err_n1 = make_account("n1", "n1", N1)
    if not token_n1:
        print("n1 账号不可用，A1 无法验：%s" % err_n1)
    else:
        befriend_bot(N1, token_n1, "A1 n1")

    # A2 用 n0 本地账号，不依赖「同账号异节点登录」（那是另一项能力，见 group_a 注释）
    acc_n0, token_n0, err_n0 = make_account("n0", "n0", N0)
    if not token_n0:
        print("n0 账号不可用，A2 将 SKIP：%s" % err_n0)
    else:
        befriend_bot(N0, token_n0, "A2 n0")

    group_a(token_n1, token_n0)
    if acc_n1:
        group_c(acc_n1)
    group_b()

    if not args.keep:
        for tag, acc in (("n1", acc_n1), ("n0", acc_n0)):
            if not acc:
                continue
            try:
                psql(tag, "DELETE FROM accounts WHERE id=%d;" % acc)
            except Exception as e:  # noqa: BLE001
                print("清理 %s 失败（不致命）：%s" % (tag, e))
        print("\n已清理测试账号：n1=%s n0=%s" % (acc_n1, acc_n0))
    else:
        print("\n保留测试账号：n1=%s n0=%s（--keep）" % (acc_n1, acc_n0))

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
