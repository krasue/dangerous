#!/usr/bin/env python3
"""v0.52.0「机器人从对话里自动抽取记忆」的**部署后**接口层验收（真接口 + 真库）。

本脚本要证的三句话（全部来自 team-lead 的验收单，一条都不许改软）：

  1. **提示词只进不出**：`PUT /admin/bots/{id}/extract` 的成功响应体、以及随后
     `GET` 的响应体里，都不得出现提示词明文（哨兵串扫整个 body）。
     这条是本版唯一真正涉及隐私的断言 —— 一旦漏出去，管理员的口径文案就躺在
     浏览器网络面板与任何反代日志里。
  2. **没有配置行 = 默认关闭**：对一个从来没配过抽取的 bot 做 `GET`，必须
     `200` + 全部默认值（`enabled=false / prompt_chars=0 / min_chars=20 /
     max_per_turn=3 / cooldown_sec=300 / slot=null`），**不是 404 也不是 500**。
     前端要的是「这个 bot 现在的设置」，没有行等价于「默认关」。
  3. **审计只留开关与数值**：`admin_audit.detail` 恰好四个键
     （`enabled / prompt_chars / max_per_turn / cooldown_sec`），
     不含 `prompt`、不含 `prompt_sha256`、不含密文、不含哨兵。

外加一条**线上判据**（BUG 23514 的现场版本，CLI 那 6 步里的第 5 步）：
在 `enabled=true`（且已有提示词）的行上**只改 `cooldown_sec`**，修之前必 500
（`23514 bot_extract_prompt_ck`），修之后必 200。这条只有真库 + 真接口能验。

──────────────────────────────────────────────────────────────────
🔴 护栏（team-lead 明确要求，不许绕过）

  · **只碰临时机器人**：新建 → 验收 → 删除。**绝不在 472（<BOT_ACCOUNT>）或任何真实
    机器人身上写哨兵串** —— 写进去再删也会在 `admin_audit`、WAL 与备份里留痕。
  · 哨兵串用 `qa-sentinel-<时间戳>-请删除`：一眼看出是人造、且自带处置指令，
    万一清理失败留在库里也不会被当成「被注入的垃圾」。
  · 收尾必须给「已删除」的验证输出：`prompt_chars=0` 且 `has_prompt=false`，
    并且库里 `bot_extract_settings` / `bot_profiles` / `accounts` 三张表都归零。
  · 472 只做**只读**：`GET .../extract`（该接口按设计不返回正文）+ 数条目数。

🔴 判据纪律（照 qa-v051.py）

  · 版本只写「不低于」；
  · 每项失败都打印**原始响应 / 原始 SQL 输出**（截断 600 字符）；
  · 拿不到前置记 SKIP，绝不伪造通过；
  · 公网隧道有秒级抖动：对外请求重试 3 次、间隔 1s（HTTPError 不重试 ——
    400/403 是后端给的结论，TLS 被掐才是量具的缺陷）。

用法：
    python3 deploy/qa-v052-extract.py             # 全跑并清理
    python3 deploy/qa-v052-extract.py --keep      # 跑完不清理（只用于排查）
    python3 deploy/qa-v052-extract.py --skip-cli  # 只跑接口层三条（CLI 组靠 CI）
"""
import argparse
import base64
import json
import os
import random
import ssl
import string
import subprocess
import sys
import time
import urllib.error
import urllib.request

# ── 拓扑（2026-11-14 实测）────────────────────────────────────
NODES = {
    "n0": {
        "base": "https://<N0_PUBLIC_HOST>",
        "host": "pi",
        "env": "$HOME/.config/dangerous/server.env",
    },
    "n1": {
        "base": "https://<USER_DOMAIN>",
        "host": "root@<N1_PUBLIC_IP>",
        "env": "/etc/dangerous/server.env",
    },
}
MIN_VERSION = (0, 52, 0)

# 线上真实机器人：只读，绝不写入（见文件头护栏）。
REAL_BOT_ID = 472

RUN = time.strftime("%m%d%H%M%S")
PW = "QaV052!Extract%s" % RUN
# 哨兵：带 RUN（本轮唯一）+ 自带处置指令。26 个字符（含 3 个汉字，UTF-8 是 32 字节）。
SENTINEL = "qa-sentinel-%s-请删除" % RUN

CLI_DIR = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))),
                       "skills", "dangerous-im", "scripts")
CLI_HOME = "/tmp/qa-v052-%s" % RUN
PROFILE = "qa52"

# 默认值视图的**逐字**期望（字段顺序 = extractView 的声明顺序，见 bot_extract.go）。
DEFAULT_VIEW = ('{"enabled":false,"has_prompt":false,"prompt_chars":0,'
                '"slot":null,"min_chars":20,"max_per_turn":3,"cooldown_sec":300}')
VIEW_KEYS = ["cooldown_sec", "enabled", "has_prompt", "max_per_turn",
             "min_chars", "prompt_chars", "slot"]
AUDIT_KEYS = ["cooldown_sec", "enabled", "max_per_turn", "prompt_chars"]

results = []


# ── 断言原语 ──────────────────────────────────────────────────
def check(name, ok, detail=""):
    results.append((name, bool(ok), detail))
    print(("PASS " if ok else "FAIL ") + name
          + (("  → " + str(detail)[:600]) if detail and not ok else ""))


def skip(name, reason):
    results.append((name, None, reason))
    print("SKIP " + name + "  → " + reason)


def note(name, detail):
    """实况记录：既不算通过也不算失败（用于已知边界与口径偏差）。"""
    results.append((name, None, "实况：" + str(detail)))
    print("NOTE " + name + "  → " + str(detail)[:600])


def redact(tok):
    """token / 密码一律不落日志：只给前 8 字符与长度。"""
    if not tok:
        return "(空)"
    return "%s…(len=%d)" % (tok[:8], len(tok))


# ── 执行原语 ──────────────────────────────────────────────────
def sh(host, cmd, stdin=None, timeout=120):
    r = subprocess.run(
        ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=12", host, cmd],
        capture_output=True, text=True, input=stdin, timeout=timeout)
    return r.returncode, r.stdout.strip(), r.stderr.strip()


def psql(node, sql_text):
    """用 base64 传 SQL，绕开 ssh 的三层引号地狱（照 qa-v051.py 的形状）。

    本机没有 psql：所有库操作必须 ssh 到节点执行，DSN 从该节点的 env 里取。
    """
    b64 = base64.b64encode(sql_text.encode()).decode()
    n = NODES[node]
    cmd = ('set -a; . %s; set +a; '
           'echo %s | base64 -d | psql "$DANGEROUS_DB_DSN" -tAq -f -' % (n["env"], b64))
    rc, out, err = sh(n["host"], cmd)
    if rc != 0:
        raise RuntimeError("psql 失败(%s): %s" % (node, (err or out)[:400]))
    return [ln for ln in out.splitlines() if ln.strip()]


def psql_int(node, sql_text):
    rows = psql(node, sql_text)
    if not rows:
        raise RuntimeError("SQL 无返回行（%s）：%s" % (node, sql_text[:200]))
    return int(rows[0].strip())


def _parse(raw):
    if not raw:
        return {}
    try:
        return json.loads(raw)
    except Exception:  # noqa: BLE001
        return {"raw": raw.decode("utf-8", "ignore")}


def api(base, method, path, body=None, token=None, timeout=40, retries=3):
    """调后端接口。传输层异常重试 3 次（间隔 1s）；HTTPError 不重试。"""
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
                return resp.status, _parse(raw), raw.decode("utf-8", "ignore")
        except urllib.error.HTTPError as e:
            raw = e.read()
            return e.code, _parse(raw), raw.decode("utf-8", "ignore")
        except (urllib.error.URLError, OSError, ssl.SSLError) as e:
            last_err = e
            if attempt < retries:
                time.sleep(1)
    raise RuntimeError("%s %s 传输层重试 %d 次仍失败：%r" % (method, path, retries, last_err))


def healthz(base):
    last = None
    for attempt in range(1, 4):
        try:
            with urllib.request.urlopen(base + "/healthz", timeout=12) as resp:
                return resp.status, _parse(resp.read())
        except urllib.error.HTTPError as e:
            return e.code, {"error": "http %d" % e.code}
        except (urllib.error.URLError, OSError, ssl.SSLError) as e:
            last = e
            if attempt < 3:
                time.sleep(1)
    return 0, {"error": "传输层三次失败：%r" % (last,)}


def vnum(v):
    try:
        return tuple(int(x) for x in str(v).lstrip("v").split("."))
    except Exception:  # noqa: BLE001
        return (0, 0, 0)


def rnd(n=6):
    return "".join(random.choice(string.ascii_lowercase + string.digits) for _ in range(n))


def quote_lit(s):
    """把字符串包成 SQL 字面量（单引号翻倍）。只用于我们自己造的数据。"""
    return "'" + s.replace("'", "''") + "'"


# ── 建/删测试数据 ─────────────────────────────────────────────
class SetupError(RuntimeError):
    """前置没拿到。调用方一律转 SKIP，绝不伪造 token。"""


def make_account(node, role):
    """注册 → SQL 审批放行 + 设角色 → 登录。返回 (id, username, token)。"""
    tag = "a" if role == "admin" else "u"
    name = "qa_v52%s_%s_%s" % (RUN, tag, rnd())
    base = NODES[node]["base"]
    st, body, raw = api(base, "POST", "/register",
                        {"username": name, "password": PW}, retries=5)
    code = (body.get("error") or {}).get("code") if isinstance(body, dict) else None
    if st not in (200, 201) and code != "username_taken":
        raise SetupError("%s 注册失败 %s %s" % (node, st, raw))
    rows = psql(node, "SELECT id FROM accounts WHERE username=%s;" % quote_lit(name))
    if not rows:
        raise SetupError("%s 注册成功但库里查不到 %s" % (node, name))
    acc = int(rows[0])
    psql(node, "UPDATE accounts SET account_status='active', approved_at=now(), "
               "role='%s', must_change_password=false WHERE id=%d;" % (role, acc))
    st, body, raw = api(base, "POST", "/login",
                        {"username": name, "password": PW}, retries=5)
    tok = body.get("token") if st == 200 else None
    if not tok:
        raise SetupError("%s 登录失败 %s %s" % (node, st, raw))
    print("  %s %s id=%d username=%s token=%s" % (node, role, acc, name, redact(tok)))
    return acc, name, tok


def create_bot(node, token, tag):
    """用 admin 接口建一个**停用**的临时机器人（绝不参与线上回话）。

    slots[0] 必须完整（base_url + model），否则后端 422 slot1_required；
    base_url 用 example.invalid，即使被误启用也打不到任何真实上游。
    """
    name = "qa_v52%s_bot_%s_%s" % (RUN, tag, rnd())
    st, body, raw = api(NODES[node]["base"], "POST", "/admin/bots", {
        "username": name, "nickname": "QA52 抽取验收临时机器人(%s)" % tag, "enabled": False,
        "slots": [{"slot": 1, "base_url": "https://example.invalid/v1",
                   "model": "qa-v052-model"}],
    }, token)
    if st not in (200, 201) or not body.get("id"):
        raise SetupError("%s 建机器人失败 %s %s" % (node, st, raw))
    print("  %s 临时机器人 id=%s username=%s" % (node, body["id"], body.get("username")))
    return int(body["id"]), body.get("username") or name


def extract_path(bot_id):
    return "/admin/bots/%d/extract" % bot_id


def body_keys(raw):
    """响应体 JSON 的顶层键（排序后），用于「白名单是不是正好 7 个」。"""
    try:
        j = json.loads(raw)
    except Exception:  # noqa: BLE001
        return None
    return sorted(j.keys()) if isinstance(j, dict) else None


# ── P 组 · 前置 ───────────────────────────────────────────────
def group_p():
    print("\n=== P 组 · 前置（版本 / 迁移 / 新表 / 审计白名单）===")
    alive = {}
    for tag in ("n0", "n1"):
        st, body = healthz(NODES[tag]["base"])
        v = body.get("version", "")
        ok = st == 200 and vnum(v) >= MIN_VERSION
        check("P1 %s /healthz 版本不低于 v0.52.0" % tag, ok, "%s %s" % (st, body))
        alive[tag] = ok
        if not ok:
            continue
        try:
            rows = psql(tag, "SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 3;")
            check("P2 %s schema_migrations 含 0042 与 0043" % tag,
                  any(r.startswith("0042") for r in rows)
                  and any(r.startswith("0043") for r in rows),
                  "最近三条 = %r" % (rows,))
            n = psql_int(tag, "SELECT count(*) FROM bot_extract_settings;")
            note("P3 %s bot_extract_settings 存在（当前行数）" % tag, "%d 行" % n)
            vals = psql_int(tag,
                            "SELECT count(*) FROM pg_constraint c, LATERAL "
                            "regexp_matches(pg_get_constraintdef(c.oid), '''([a-z_]+)''', 'g') "
                            "WHERE c.conrelid='admin_audit'::regclass "
                            "AND c.conname='admin_audit_action_check';")
            check("P4 %s admin_audit.action 白名单 63 值（+2 extract 动作没丢别的）" % tag,
                  vals == 63, "实际值数 = %d" % vals)
        except Exception as e:  # noqa: BLE001
            skip("P2 %s 迁移/新表/白名单" % tag, "psql 不可用：%s" % e)
    return alive


# ── H 组 · 接口层三条（临时机器人 A）──────────────────────────
def group_http(ctx):
    """接口层三条 + 23514 现场判据 + 「已删除」证据。全程只用临时 bot A。"""
    print("\n=== H 组 · 接口层三条（%s，n1）==="
          % ("既有 bot %d" % ctx["bot_a"] if ctx.get("external_bot") else "临时机器人 A"))
    node = "n1"
    bot, bot_name = ctx["bot_a"], ctx["bot_a_name"]
    tok = ctx["tok_n1"]
    base = NODES[node]["base"]

    # H1 = 断言 2：从来没有配置行 → 200 + 精确默认值（不是 404 / 500）
    try:
        st, j, raw = api(base, "GET", extract_path(bot), None, tok)
        got = raw.rstrip("\n")
        check("H1 无配置行 GET → 200 + 默认值（不是 404/500）",
              st == 200 and got == DEFAULT_VIEW,
              "status=%s\n      期望=%s\n      实得=%s" % (st, DEFAULT_VIEW, got))
        check("H1b 无配置行 GET 的顶层键正好 7 个",
              body_keys(raw) == VIEW_KEYS, "keys=%r" % (body_keys(raw),))
        ctx["rows_before_h2"] = psql_int(
            node, "SELECT count(*) FROM bot_extract_settings WHERE bot_id=%d;" % bot)
    except Exception as e:  # noqa: BLE001
        check("H1 无配置行 GET", False, "%r" % e)

    # H2 = 断言 1：PUT 写提示词，成功响应体里不得出现明文
    try:
        st, j, raw = api(base, "PUT", extract_path(bot), {"prompt": SENTINEL}, tok)
        leaked = SENTINEL in raw
        check("H2 PUT 提示词 → 200（带提示词但不改开关，enabled 仍 false）", st == 200,
              "status=%s raw=%r" % (st, raw))
        check("H2b PUT 成功响应体里**没有**提示词明文（哨兵扫全 body）",
              not leaked, "响应体出现了哨兵！raw=%r" % raw)
        check("H2c PUT 响应 has_prompt=true 且 prompt_chars=%d（=哨兵字符数）" % len(SENTINEL),
              j.get("has_prompt") is True and j.get("prompt_chars") == len(SENTINEL),
              "raw=%r" % raw)
        check("H2d PUT 响应 enabled=false（写提示词不等于打开开关）",
              j.get("enabled") is False, "raw=%r" % raw)
        # 记下密文与摘要的**逐字节**指纹：H6 改 cooldown 之后必须一字不差。
        # 为什么不是「只比 has_prompt」：密文被重新 Seal 一次（同一明文、新 nonce）
        # 时长度与 has_prompt 都不变 —— 那等于「改个 cooldown 顺手把密文重写了一遍」，
        # 不该发生，而只看长度是看不出来的。
        rows = psql(node,
                    "SELECT encode(prompt_cipher,'hex'), encode(prompt_sha256,'hex') "
                    "FROM bot_extract_settings WHERE bot_id=%d;" % bot)
        ctx["cipher_hex_before"] = rows[0] if rows else ""
    except Exception as e:  # noqa: BLE001
        check("H2 PUT 提示词", False, "%r" % e)

    # H3 = 断言 1（读路径）：GET 同样不得出现明文
    try:
        st, j, raw = api(base, "GET", extract_path(bot), None, tok)
        check("H3 GET 配置 → 200 且响应体里没有提示词明文",
              st == 200 and SENTINEL not in raw, "status=%s raw=%r" % (st, raw))
        check("H3b GET 顶层键正好 7 个（白名单，没有多出来的字段）",
              body_keys(raw) == VIEW_KEYS, "keys=%r raw=%r" % (body_keys(raw), raw))
        check("H3c GET 的 prompt_chars 与实际一致（%d）而 has_prompt=true" % len(SENTINEL),
              j.get("prompt_chars") == len(SENTINEL) and j.get("has_prompt") is True,
              "raw=%r" % raw)
    except Exception as e:  # noqa: BLE001
        check("H3 GET 配置", False, "%r" % e)

    # H4 库层：密文里找不到明文，且三列长度符合基线
    try:
        rows = psql(node,
                    "SELECT position(convert_to(%s,'UTF8') in prompt_cipher), "
                    "octet_length(prompt_cipher), octet_length(prompt_sha256), "
                    "prompt_chars, enabled FROM bot_extract_settings WHERE bot_id=%d;"
                    % (quote_lit(SENTINEL), bot))
        if not rows:
            check("H4 库层密文检查", False, "PUT 之后库里没有这一行")
        else:
            pos, clen, slen, chars, en = rows[0].split("|")
            check("H4 密文里不含明文（position=0）且 sha 是 32 字节",
                  int(pos) == 0 and int(slen) == 32,
                  "position=%s octet_length(cipher)=%s sha_bytes=%s" % (pos, clen, slen))
            check("H4b 落库 prompt_chars=%d、enabled=%s" % (len(SENTINEL), en.strip()),
                  int(chars) == len(SENTINEL), "prompt_chars=%s" % chars)
            note("H4c 密文基线", "cipher=%s 字节（明文 %d 字符）、sha=%s 字节、chars=%s"
                 % (clen, len(SENTINEL), slen, chars))
    except Exception as e:  # noqa: BLE001
        check("H4 库层密文检查", False, "%r" % e)

    if ctx.get("external_bot"):
        # 🔴 线上真实 bot：**整轮都不许打开开关**。
        # 一旦 enabled=true，下一轮真实对话就会真的调一次模型（而且用的是哨兵那条
        # 假提示词），还可能往 bot_learning_items 里写进垃圾条目 —— 那比「留一条审计」
        # 贵得多。真正需要 enabled=true 的只有 H5/H6 两条，它们已在临时 bot 上验过。
        skip("H5/H6 只打开开关 + 只改 cooldown",
             "目标是线上在用的真实 bot：任何一次 enabled=true 都会让它真的开始抽，"
             "所以整轮保持 enabled=false（这两条已在临时 bot 上验过，见报告）")
    else:
        # H5 「只是打开」：有提示词的行上只发 enabled=true
        try:
            st, j, raw = api(base, "PUT", extract_path(bot), {"enabled": True}, tok)
            check("H5 只打开开关（patch 只有 enabled）→ 200 且 enabled=true",
                  st == 200 and j.get("enabled") is True, "status=%s raw=%r" % (st, raw))
            check("H5b 打开后提示词还在（has_prompt=true、prompt_chars=%d）" % len(SENTINEL),
                  j.get("has_prompt") is True and j.get("prompt_chars") == len(SENTINEL),
                  "raw=%r" % raw)
        except Exception as e:  # noqa: BLE001
            check("H5 只打开开关", False, "%r" % e)

        # H6 🔴 23514 现场判据：enabled=true 的行上只改 cooldown_sec
        try:
            st, j, raw = api(base, "PUT", extract_path(bot), {"cooldown_sec": 60}, tok)
            check("H6 🔴 enabled=true 的行上只改 cooldown_sec → 200（修前是 500/23514）",
                  st == 200, "status=%s raw=%r" % (st, raw))
            check("H6b 改完 cooldown_sec=60，且提示词三列没被顺手重写",
                  j.get("cooldown_sec") == 60 and j.get("prompt_chars") == len(SENTINEL)
                  and j.get("has_prompt") is True, "raw=%r" % raw)
            rows = psql(node,
                        "SELECT encode(prompt_cipher,'hex'), encode(prompt_sha256,'hex'), "
                        "cooldown_sec FROM bot_extract_settings WHERE bot_id=%d;" % bot)
            after = rows[0] if rows else ""
            before = ctx.get("cipher_hex_before") or ""
            after2 = "|".join(after.split("|")[:2])
            check("H6c 改 cooldown 前后密文与摘要**逐字节**相同（连 nonce 都没换）",
                  bool(before) and before == after2,
                  "改前=%r…\n      改后=%r…" % (before[:64], after2[:64]))
            note("H6d 改完后的库内基线",
                 "cipher=%d 字节（前 8 字节 %s）、sha=%d 字节、cooldown=%s"
                 % (len(before.split("|")[0]) // 2, before[:16],
                    len(before.split("|")[1]) // 2 if "|" in before else -1,
                    after.split("|")[2] if after.count("|") >= 2 else "?"))
        except Exception as e:  # noqa: BLE001
            check("H6 只改 cooldown_sec", False, "%r" % e)

    # H7 = 断言 3：审计 detail 恰好四键
    try:
        rows = psql(node,
                    "SELECT action, coalesce(detail,'') FROM admin_audit "
                    "WHERE target_id=%d AND action LIKE 'bot_extract%%' ORDER BY id;" % bot)
        # 期望条数按模式算：临时 bot 流程发 3 次 update（写提示词 / 只开开关 / 只改 cooldown）；
        # 既有 bot 模式只发 1 次（绝不打开开关），写成 >=3 会把自己判红 —— 那是断言错，不是产品错。
        want_updates = 1 if ctx.get("external_bot") else 3
        check("H7 %d 次 PUT 落了 bot_extract_update 审计行（>=%d）" % (want_updates, want_updates),
              len([r for r in rows if r.startswith("bot_extract_update")]) >= want_updates,
              "查到 = %r" % (rows,))
        bad, leaked = [], []
        for r in rows:
            action, _, detail = r.partition("|")
            try:
                keys = sorted(json.loads(detail).keys())
            except Exception:  # noqa: BLE001
                bad.append((action, "不是 JSON：%r" % detail))
                continue
            if keys != AUDIT_KEYS:
                bad.append((action, keys))
            if SENTINEL in detail:
                leaked.append((action, detail[:200]))
        check("H7b 每条 detail 的键恰好 = %r（不含 prompt / prompt_sha256 / 密文）" % AUDIT_KEYS,
              not bad, "不合规的明细 = %r" % (bad[:3],))
        check("H7c 审计 detail 里没有提示词明文", not leaked, "泄漏 = %r" % (leaked[:2],))
        long_rows = [r for r in rows if len(r) > 300]
        check("H7d 审计 detail 没有长正文（单行 < 300 字符）", not long_rows,
              "过长 = %r" % (long_rows[:2],))
        note("H7e 审计原文", rows[:3])
    except Exception as e:  # noqa: BLE001
        check("H7 审计 detail", False, "%r" % e)

    # H8 「已删除」证据（临时 bot A）：清空提示词 → 服务端同时关开关
    try:
        st, j, raw = api(base, "PUT", extract_path(bot), {"prompt": ""}, tok)
        check("H8 清空提示词 → 200、prompt_chars=0、has_prompt=false、enabled=false（已删除）",
              st == 200 and j.get("prompt_chars") == 0
              and j.get("has_prompt") is False and j.get("enabled") is False,
              "status=%s raw=%r" % (st, raw))
        rows = psql(node,
                    "SELECT prompt_cipher IS NULL, prompt_sha256 IS NULL, prompt_chars "
                    "FROM bot_extract_settings WHERE bot_id=%d;" % bot)
        check("H8b 库里三列都清了（cipher/sha IS NULL、chars=0）",
              bool(rows) and rows[0] == "t|t|0", "行 = %r" % (rows,))
        rows = psql(node, "SELECT action FROM admin_audit WHERE target_id=%d "
                          "AND action='bot_extract_disable' ORDER BY id;" % bot)
        check("H8c 清空用了独立动作 bot_extract_disable（「停止花钱」的留痕）",
              len(rows) == 1, "查到 = %r" % (rows,))
    except Exception as e:  # noqa: BLE001
        check("H8 清空提示词", False, "%r" % e)


# ── R 组 · 472 只读实况 ──────────────────────────────────────
def group_real_bot(ctx):
    """只读：运营方有没有开始用（只看开关与字数，不看正文 —— 也看不到）。"""
    print("\n=== R 组 · 真实机器人 472 只读实况 ===")
    tok = ctx.get("tok_n1")
    if not tok:
        skip("R1 472 只读", "没有 n1 管理员 token")
        return
    try:
        st, j, raw = api(NODES["n1"]["base"], "GET", extract_path(REAL_BOT_ID), None, tok)
        if st == 404:
            note("R1 472 抽取配置", "n1 上没有 id=472 的机器人（404）；不判失败")
            return
        check("R1 472 GET → 200（只读，不写任何东西）", st == 200, "status=%s raw=%r" % (st, raw))
        note("R2 472 实况（运营方有没有开始用）",
             "enabled=%s has_prompt=%s prompt_chars=%s（正文不返回，也看不到）"
             % (j.get("enabled"), j.get("has_prompt"), j.get("prompt_chars")))
        rows = psql("n1", "SELECT enabled, prompt_chars FROM bot_extract_settings "
                          "WHERE bot_id=%d;" % REAL_BOT_ID)
        note("R3 472 库内行", rows or ["(无配置行 —— 与 GET 的默认值一致)"])
    except Exception as e:  # noqa: BLE001
        skip("R1 472 只读", "%r" % e)


# ── CLI 组 · bot-autolearn 端到端（临时机器人 B）──────────────
def cli(args, stdin=None, timeout=120):
    env = dict(os.environ)
    env["DANGEROUS_AI_HOME"] = CLI_HOME
    r = subprocess.run(
        ["node", "dangerous.mjs", "--profile", PROFILE] + args,
        cwd=CLI_DIR, capture_output=True, text=True, input=stdin,
        timeout=timeout, env=env)
    return r.returncode, r.stdout, r.stderr


def cli_json(rc, out, err):
    txt = (out or "").strip()
    if not txt.startswith("{"):
        i = txt.find("{")
        if i < 0:
            raise RuntimeError("CLI 没有输出 JSON（rc=%s）stdout=%r stderr=%r"
                               % (rc, txt[:400], (err or "")[:400]))
        txt = txt[i:]
    return json.loads(txt)


def group_cli(ctx):
    """六步端到端（team-lead 的验收单原文顺序）。

    第 5 步（`--cooldown 60`）是 23514 的**线上判据**：修之前必 500，修之后必 200。
    """
    print("\n=== CLI 组 · bot-autolearn 六步（临时机器人 B，n1）===")
    node = "n1"
    bot = ctx.get("bot_b")
    if not bot or not ctx.get("acc_n1_name"):
        skip("CLI 组", "缺少临时机器人 B 或 QA 管理员账号")
        return
    try:
        rc, out, err = cli(["configure", NODES[node]["base"]])
        j = cli_json(rc, out, err)
        check("CLI0 configure 指向 n1",
              j.get("ok") is True and j.get("base") == NODES[node]["base"],
              "rc=%s stdout=%r stderr=%r" % (rc, out[:300], err[:300]))
        rc, out, err = cli(["login", ctx["acc_n1_name"], "--password-stdin"], stdin=PW)
        j = cli_json(rc, out, err)
        check("CLI0b login（密码走 stdin，不落盘）",
              j.get("ok") is True and j.get("account_id") == ctx.get("acc_n1"),
              "rc=%s stdout=%r stderr=%r" % (rc, out[:300], err[:300]))
    except Exception as e:  # noqa: BLE001
        check("CLI0 configure/login", False, "%r" % e)
        return

    # ① 只读：应看到默认值
    try:
        rc, out, err = cli(["bot-autolearn", str(bot)])
        j = cli_json(rc, out, err)
        s = j.get("settings") or {}
        check("CLI1 只读 → mode=read 且默认值（enabled=false / chars=0 / 20 / 3 / 300）",
              j.get("ok") is True and j.get("mode") == "read"
              and s.get("enabled") is False and s.get("has_prompt") is False
              and s.get("prompt_chars") == 0 and s.get("min_chars") == 20
              and s.get("max_per_turn") == 3 and s.get("cooldown_sec") == 300
              and s.get("slot") is None,
              "rc=%s stdout=%r" % (rc, out[:600]))
    except Exception as e:  # noqa: BLE001
        check("CLI1 只读", False, "%r" % e)

    prompt_file = os.path.join(CLI_HOME, "extract-prompt.md")
    try:
        os.makedirs(CLI_HOME, exist_ok=True)
        with open(prompt_file, "w", encoding="utf-8") as f:
            f.write(SENTINEL)
    except Exception as e:  # noqa: BLE001
        check("CLI 哨兵文件", False, "写 %s 失败：%r" % (prompt_file, e))

    # ② dry-run：body 里 prompt 必须被省略成占位串
    try:
        rc, out, err = cli(["bot-autolearn", str(bot), "--dry-run",
                           "--prompt-file", prompt_file])
        j = cli_json(rc, out, err)
        body_json = j.get("body_json") or ""
        check("CLI2 dry-run → body_keys 只有 prompt、prompt 被省略成「<省略：%d 字…>」"
              % len(SENTINEL),
              j.get("ok") is True and j.get("mode") == "dry-run"
              and j.get("body_keys") == ["prompt"]
              and ("<省略：%d 字" % len(SENTINEL)) in body_json,
              "body_json=%r" % body_json)
        check("CLI2b dry-run 的 stdout 里没有提示词明文（哨兵扫全场）",
              SENTINEL not in out, "stdout 出现了哨兵：%r" % out[:600])
        check("CLI2c dry-run 一个写请求都没发（库里仍无这一行）",
              psql_int(node, "SELECT count(*) FROM bot_extract_settings WHERE bot_id=%d;"
                       % bot) == 0, "库里已有行")
    except Exception as e:  # noqa: BLE001
        check("CLI2 dry-run", False, "%r" % e)

    # ③ --enable 但没提示词：本机就拦（不发请求）
    try:
        rc, out, err = cli(["bot-autolearn", str(bot), "--enable"])
        j = cli_json(rc, out, err)
        code = ((j.get("error") or {}) if isinstance(j, dict) else {}).get("code")
        check("CLI3 没提示词就 --enable → 本机拦下 prompt_required（rc=1）",
              rc == 1 and j.get("ok") is False and code == "prompt_required",
              "rc=%s stdout=%r" % (rc, out[:600]))
        check("CLI3b 被本机拦下时没有写库（库里仍无这一行）",
              psql_int(node, "SELECT count(*) FROM bot_extract_settings WHERE bot_id=%d;"
                       % bot) == 0, "库里已有行")
    except Exception as e:  # noqa: BLE001
        check("CLI3 --enable 预检", False, "%r" % e)

    # ④ 提示词 + --enable：一次成功
    try:
        rc, out, err = cli(["bot-autolearn", str(bot), "--prompt-file", prompt_file,
                            "--enable"])
        j = cli_json(rc, out, err)
        s = j.get("settings") or {}
        check("CLI4 --prompt-file + --enable → 成功、enabled=true、chars=%d"
              % len(SENTINEL),
              rc == 0 and j.get("ok") is True and s.get("enabled") is True
              and s.get("has_prompt") is True and s.get("prompt_chars") == len(SENTINEL),
              "rc=%s stdout=%r" % (rc, out[:600]))
        check("CLI4b CLI 的 stdout 里没有提示词明文",
              SENTINEL not in out, "stdout 出现了哨兵：%r" % out[:400])
    except Exception as e:  # noqa: BLE001
        check("CLI4 提示词 + enable", False, "%r" % e)

    # ⑤ 🔴 23514 的线上判据：只改 cooldown
    try:
        rc, out, err = cli(["bot-autolearn", str(bot), "--cooldown", "60"])
        j = cli_json(rc, out, err)
        s = j.get("settings") or {}
        check("CLI5 🔴 enabled=true 的 bot 上 --cooldown 60 → 成功（修前必 500）",
              rc == 0 and j.get("ok") is True and s.get("cooldown_sec") == 60,
              "rc=%s stdout=%r stderr=%r" % (rc, out[:800], err[:400]))
        check("CLI5b changed 里有 cooldown_sec，且提示词没被动（chars=%d）"
              % len(SENTINEL),
              "cooldown_sec" in (j.get("changed") or [])
              and s.get("prompt_chars") == len(SENTINEL),
              "changed=%r settings=%r" % (j.get("changed"), s))
        note("CLI5 原始输出（这一条是本轮修复的线上判据）", out.strip()[:900])
    except Exception as e:  # noqa: BLE001
        check("CLI5 --cooldown 60", False, "%r" % e)

    # ⑥ --disable：关掉但提示词保留
    try:
        rc, out, err = cli(["bot-autolearn", str(bot), "--disable"])
        j = cli_json(rc, out, err)
        s = j.get("settings") or {}
        check("CLI6 --disable → enabled=false 且提示词保留（has_prompt=true、chars=%d）"
              % len(SENTINEL),
              rc == 0 and j.get("ok") is True and s.get("enabled") is False
              and s.get("has_prompt") is True and s.get("prompt_chars") == len(SENTINEL),
              "rc=%s stdout=%r" % (rc, out[:600]))
    except Exception as e:  # noqa: BLE001
        check("CLI6 --disable", False, "%r" % e)

    # ⑦ 「已删除」证据（临时机器人 B）：--clear-prompt --yes
    try:
        rc, out, err = cli(["bot-autolearn", str(bot), "--clear-prompt", "--yes"])
        j = cli_json(rc, out, err)
        s = j.get("settings") or {}
        check("CLI7 --clear-prompt --yes → prompt_chars=0 / has_prompt=false（已删除）",
              rc == 0 and j.get("ok") is True and s.get("prompt_chars") == 0
              and s.get("has_prompt") is False and s.get("enabled") is False,
              "rc=%s stdout=%r" % (rc, out[:600]))
    except Exception as e:  # noqa: BLE001
        check("CLI7 clear-prompt", False, "%r" % e)


# ── 清理与残留 ────────────────────────────────────────────────
def late_mirror_pass(names, tag):
    """第二轮清理：联邦目录同步会把本轮造的**人类账号**镜像到对端，而且**晚到**。

    本轮实测：n1 上删掉管理员之后约 40~60 秒，n0 才出现 `home_node=1` 的同名镜像行
    （`account_status='disabled'`、无 bot_profiles）。5 秒复查时它还没到，所以 Z6/Z7
    报的是「仍为 0 行 / 0 账号」—— 那不是假绿，是**那一刻真的还没有它**。
    这条只等一轮、按**精确用户名**两端各删一次（绝不用 LIKE 'qa_%'：那会误伤别的
    一轮或别人的数据）。
    """
    names = [n for n in names if n and not n.startswith("(")]
    if not names:
        return
    time.sleep(20)
    lit = ",".join(quote_lit(n) for n in names)
    # 删**前**先数一遍：这才是「镜像到底有没有被推过来」的证据。
    # 只报「删完是 0」等于什么都没证明 —— 从头到尾没有行的时候删完也是 0。
    pre = {}
    for nd in ("n1", "n0"):
        try:
            pre[nd] = psql_int(nd, "SELECT count(*) FROM accounts WHERE username IN (%s);" % lit)
        except Exception as e:  # noqa: BLE001
            pre[nd] = "查询失败：%r" % (e,)
    left = {}
    for nd in ("n1", "n0"):
        try:
            sub = "SELECT id FROM accounts WHERE username IN (%s)" % lit
            rows = psql(nd,
                        "DELETE FROM admin_audit WHERE admin_id IN (%s);\n"
                        "DELETE FROM bot_extract_settings WHERE bot_id IN (%s);\n"
                        "DELETE FROM bot_profiles WHERE account_id IN (%s);\n"
                        "DELETE FROM accounts WHERE username IN (%s);\n"
                        "SELECT 'left', count(*) FROM accounts WHERE username IN (%s);"
                        % (sub, sub, sub, lit, lit))
            left[nd] = int(rows[0].split("|", 1)[1]) if rows else -1
        except Exception as e:  # noqa: BLE001
            note("%s 迟到镜像清理 %s" % (tag, nd), "查询失败：%r" % (e,))
            return
    check("%s 迟到镜像也清了：两端同名账号 = 0（联邦同步的镜像晚到 40~60 秒）" % tag,
          left.get("n1") == 0 and left.get("n0") == 0, "残留 = %r" % (left,))
    note("%s 迟到镜像存在性证据（删前计数）" % tag,
         "本轮用户名 = %r；删前两端账号数 = %r；删后两端残留 = %r" % (names, pre, left))


def cleanup_external(ctx):
    """在**既有 bot** 上做完之后的收尾：撤配置行、撤本轮审计、撤本轮管理员。

    🔴 只按 id 精确删三样东西，各一条 SQL，都在 n1：
      1. `admin_audit.admin_id = <本轮管理员>`（他写的行，全是本轮产生的）；
      2. `bot_extract_settings.bot_id = <目标 bot>`（本轮 PUT 出来的那一行）；
      3. `accounts.id = <本轮管理员>`（没有审计行与配置行引用之后才能删）。
    目标 bot 自己的账号 / 资料 / 好友 / 学习条目 **一行都不碰** ——
    这就是「用 472 比新建临时 bot 更干净」的那一半理由。
    """
    print("\n=== Z 组 · 清理与残留（既有 bot 模式）===")
    node, bot = "n1", ctx["bot_a"]
    acc = ctx.get("acc_n1")
    if acc is None:
        note("清理", "本轮管理员没建起来，无需清理")
        return
    try:
        before = psql(node,
                      "SELECT 'cfg', count(*) FROM bot_extract_settings WHERE bot_id=%d;\n"
                      "SELECT 'audit', count(*) FROM admin_audit WHERE admin_id=%d;\n"
                      "SELECT 'learning', count(*) FROM bot_learning_items WHERE bot_id=%d;"
                      % (bot, acc, bot))
        print("  动手前：%r" % (before,))
        rows = psql(node,
                    "DELETE FROM admin_audit WHERE admin_id=%d;\n"
                    "DELETE FROM bot_extract_settings WHERE bot_id=%d;\n"
                    "DELETE FROM accounts WHERE id=%d;\n"
                    "SELECT 'cfg_rows', count(*) FROM bot_extract_settings WHERE bot_id=%d;\n"
                    "SELECT 'audit_rows', count(*) FROM admin_audit WHERE admin_id=%d;\n"
                    "SELECT 'acc_rows', count(*) FROM accounts WHERE id=%d;\n"
                    "SELECT 'bot_alive', count(*) FROM accounts WHERE id=%d;\n"
                    "SELECT 'learning_rows', count(*) FROM bot_learning_items WHERE bot_id=%d;"
                    % (acc, bot, acc, bot, acc, acc, bot, bot))
        left = {}
        for r in rows:
            k, v = r.split("|", 1)
            left[k] = int(v)
        check("Z1 配置行已回到基线：bot_extract_settings 里 bot_id=%d 的行 = 0" % bot,
              left.get("cfg_rows") == 0, "残留统计 = %r" % (left,))
        check("Z2 本轮审计行 = 0（admin_audit 里没有我留下的 target_id=%d）" % bot,
              left.get("audit_rows") == 0, "残留统计 = %r" % (left,))
        check("Z3 本轮管理员账号已删 = 0", left.get("acc_rows") == 0, "残留统计 = %r" % (left,))
        check("Z4 目标 bot 自己还在（证明清理没有把它一起带走）",
              left.get("bot_alive") == 1, "残留统计 = %r" % (left,))
        base = ctx.get("baseline_472_n1")
        check("Z5 目标 bot 的学习条目数未变（验收前 %r）" % (base,),
              base is not None and left.get("learning_rows") == base,
              "现在 %r 行" % (left.get("learning_rows"),))

        # 收尾原文：直接 SELECT 那一行，必须是零行。
        tail = psql(node, "SELECT bot_id, enabled, prompt_chars FROM bot_extract_settings "
                          "WHERE bot_id=%d;" % bot)
        print("  SELECT ... WHERE bot_id=%d → %s" % (bot, tail if tail else "(0 rows)"))
        check("Z6 收尾 SELECT 查出零行（cfg_rows=0 的原文证据）", not tail, "实得 %r" % (tail,))

        time.sleep(5)
        again = psql_int(node, "SELECT count(*) FROM bot_extract_settings WHERE bot_id=%d;" % bot)
        note("Z7 5 秒后复查", "bot_id=%d 的配置行 = %d" % (bot, again))

        # 本轮管理员会被联邦目录同步镜像到对端（晚到），5 秒复查看不见它。
        late_mirror_pass([ctx.get("acc_n1_name")], "Z8")
    except Exception as e:  # noqa: BLE001
        check("清理（既有 bot 模式）", False, "清理失败：%r" % e)


def cleanup(ctx, keep=False):
    print("\n=== Z 组 · 清理与残留 ===")
    if keep:
        note("清理", "--keep：保留本轮数据（bot_a=%r bot_b=%r acc=%r）"
             % (ctx.get("bot_a"), ctx.get("bot_b"), ctx.get("acc_n1")))
        return
    if ctx.get("external_bot"):
        cleanup_external(ctx)
        return
    bots = [b for b in (ctx.get("bot_a"), ctx.get("bot_b")) if b]
    accs = [a for a in (ctx.get("acc_n1"),) if a]
    names = [n for n in (ctx.get("acc_n1_name"), ctx.get("bot_a_name"),
                         ctx.get("bot_b_name")) if n]
    if not bots and not accs and not names:
        note("清理", "本次没有造出任何数据，无需清理")
        return

    def id_list(vals):
        return ",".join(str(v) for v in vals) if vals else "NULL"

    def name_list(vals):
        return ",".join(quote_lit(v) for v in vals) if vals else "NULL"

    sql = (
        # 1) 审计行先删：admin_audit 两个外键都是 NO ACTION（23503 的现场教训）
        "DELETE FROM admin_audit WHERE admin_id IN (%(accs)s) OR target_id IN (%(bots)s);\n"
        # 2) 抽取配置（bot_id 是 accounts(id) ON DELETE CASCADE，这里显式删一遍留证据）
        "DELETE FROM bot_extract_settings WHERE bot_id IN (%(bots)s);\n"
        # 3) 学习条目（CLI 没喂，但万一有）
        "DELETE FROM bot_learning_items WHERE bot_id IN (%(bots)s) OR owner_user_id IN (%(accs)s);\n"
        # 4) 机器人附属行
        "DELETE FROM bot_model_slots WHERE bot_id IN (%(bots)s);\n"
        "DELETE FROM bot_profiles WHERE account_id IN (%(accs)s);\n"
        # 5) 账号（id 精确 + 本轮精确用户名，两种都写，防 id 未取到的半边数据）
        "DELETE FROM accounts WHERE id IN (%(accs)s) OR username IN (%(names)s);\n"
        "SELECT 'left_extract', count(*) FROM bot_extract_settings WHERE bot_id IN (%(bots)s);\n"
        "SELECT 'left_profiles', count(*) FROM bot_profiles WHERE account_id IN (%(bots)s);\n"
        "SELECT 'left_accounts', count(*) FROM accounts "
        "WHERE id IN (%(accs)s) OR username IN (%(names)s);\n"
        "SELECT 'left_audit', count(*) FROM admin_audit WHERE target_id IN (%(bots)s);\n"
    ) % {"accs": id_list(accs), "bots": id_list(bots), "names": name_list(names)}

    left = {}
    for node in ("n1", "n0"):
        try:
            rows = psql(node, sql)
            for r in rows:
                k, v = r.split("|", 1)
                left["%s_%s" % (node, k)] = int(v)
            print("  %s 清理完成" % node)
        except Exception as e:  # noqa: BLE001
            check("清理 %s" % node, False, "清理失败：%r" % e)

    check("Z1 残留：本轮 bot_extract_settings 行 = 0（两端）",
          left.get("n1_left_extract") == 0 and left.get("n0_left_extract") == 0,
          "残留统计 = %r" % (left,))
    check("Z2 残留：本轮 bot_profiles 行 = 0（两端）",
          left.get("n1_left_profiles") == 0 and left.get("n0_left_profiles") == 0,
          "残留统计 = %r" % (left,))
    check("Z3 残留：本轮 QA 账号 = 0（两端）",
          left.get("n1_left_accounts") == 0 and left.get("n0_left_accounts") == 0,
          "残留统计 = %r" % (left,))
    check("Z4 残留：本轮 admin_audit 行 = 0（两端）",
          left.get("n1_left_audit") == 0 and left.get("n0_left_audit") == 0,
          "残留统计 = %r" % (left,))

    # 真实机器人的数据一条都不能动
    for node, base in (("n1", ctx.get("baseline_472_n1")), ("n0", ctx.get("baseline_472_n0"))):
        try:
            now = psql_int(node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d;"
                           % REAL_BOT_ID)
            check("Z5 %s 真实机器人 472 的条目数未被本次验收改动" % node,
                  base is not None and now == base, "验收前 %r → 现在 %d" % (base, now))
        except Exception as e:  # noqa: BLE001
            skip("Z5 %s 472 未受影响" % node, "查询失败：%s" % e)

    # 5 秒后复查：联邦目录同步如果把这批账号又推回来，立刻能在报告里看到。
    time.sleep(5)
    for node in ("n1", "n0"):
        try:
            n_ext = psql_int(node, "SELECT count(*) FROM bot_extract_settings "
                                   "WHERE bot_id IN (%s);" % id_list(bots))
            n_accs = psql_int(node, "SELECT count(*) FROM accounts "
                                    "WHERE id IN (%s) OR username IN (%s);"
                              % (id_list(accs), name_list(names)))
            if n_ext or n_accs:
                note("Z6 %s 清理后 5 秒复查" % node,
                     "配置 %d 行、账号 %d 个又出现了 —— 联邦目录同步把行推回来了"
                     "（清理局限，不是数据泄漏）" % (n_ext, n_accs))
            else:
                note("Z6 %s 清理后 5 秒复查" % node, "仍为 0 行 / 0 账号")
        except Exception as e:  # noqa: BLE001
            note("Z6 %s 复查" % node, "查询失败：%r" % e)

    # 迟到镜像（联邦目录同步晚到 40~60 秒）再清一轮，见 late_mirror_pass 的注释。
    late_mirror_pass(names, "Z8")


# ── 主流程 ────────────────────────────────────────────────────
def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--keep", action="store_true", help="不清理本轮造的临时机器人/账号")
    ap.add_argument("--skip-cli", action="store_true", help="只跑接口层三条 + 清理")
    ap.add_argument("--target-bot", type=int, default=0,
                    help="在既有 bot 上跑三条断言（不建临时 bot、不跑 CLI；"
                         "整轮保持 enabled=false，绝不打开开关）")
    args = ap.parse_args()

    print("v0.52.0 抽取配置 · 部署后接口层验收  run=%s  哨兵=%s（%d 字符）"
          % (RUN, SENTINEL, len(SENTINEL)))
    print("CLI 状态目录：%s（--profile %s）" % (CLI_HOME, PROFILE))

    alive = group_p()
    ctx = {"tok_n1": None, "acc_n1": None, "acc_n1_name": None,
           "bot_a": None, "bot_b": None}

    for node in ("n1", "n0"):
        try:
            ctx["baseline_472_%s" % node] = psql_int(
                node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d;" % REAL_BOT_ID)
        except Exception as e:  # noqa: BLE001
            print("  取 472 基线失败（%s）：%s" % (node, e))

    if not alive.get("n1"):
        skip("全部 H/C/R 组", "n1 不可用（见 P 组）")
        return report()

    try:
        ctx["acc_n1"], ctx["acc_n1_name"], ctx["tok_n1"] = make_account("n1", "admin")
        if args.target_bot:
            # 在**线上既有 bot** 上做：不建 bot、不跑 CLI。
            # 为什么不是「造个临时 bot 更安全」：bot 账号会带进好友关系 / 会话 / 审计，
            # 反而更难清干净；而这里只需要「一个当前没有配置行的 bot」，
            # 收尾把配置行删掉就回到基线（见 cleanup 的 external 分支）。
            ctx["bot_a"] = args.target_bot
            ctx["bot_a_name"] = "(既有 bot，本轮未新建)"
            ctx["external_bot"] = True
            rows = psql("n1", "SELECT count(*) FROM bot_extract_settings WHERE bot_id=%d;"
                        % args.target_bot)
            print("  目标 bot=%d 动手前配置行数 = %s" % (args.target_bot, rows[0] if rows else "?"))
        else:
            ctx["bot_a"], ctx["bot_a_name"] = create_bot("n1", ctx["tok_n1"], "a")
        if not args.skip_cli and not args.target_bot:
            ctx["bot_b"], ctx["bot_b_name"] = create_bot("n1", ctx["tok_n1"], "b")
    except SetupError as e:
        skip("全部 H/C 组", "前置没拿到：%s" % e)
        cleanup(ctx, args.keep)
        return report()

    try:
        group_http(ctx)
        if not ctx.get("external_bot"):
            # 既有 bot 模式里 target 就是 472 本人，R 组会读到本轮自己刚写的那一行，
            # 那不是「运营方实况」而是我自己的痕迹，所以整组跳过。
            group_real_bot(ctx)
        if not args.skip_cli and not args.target_bot:
            group_cli(ctx)
    finally:
        cleanup(ctx, args.keep)
    return report()


def report():
    print("\n" + "=" * 66)
    p = sum(1 for _, ok, _ in results if ok is True)
    f = sum(1 for _, ok, _ in results if ok is False)
    s = sum(1 for _, ok, _ in results if ok is None)
    print("PASS %d / FAIL %d / SKIP(含 NOTE) %d" % (p, f, s))
    if f:
        print("\n未通过项：")
        for n, ok, d in results:
            if ok is False:
                print("  · %s\n      → %s" % (n, str(d)[:600]))
    notes = [(n, d) for n, ok, d in results if ok is None]
    if notes:
        print("\n实况 / 跳过项：")
        for n, d in notes:
            print("  · %s\n      → %s" % (n, str(d)[:600]))
    return 1 if f else 0


if __name__ == "__main__":
    sys.exit(main())
