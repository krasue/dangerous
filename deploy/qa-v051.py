#!/usr/bin/env python3
"""v0.51.x「给机器人喂数据」真接口端到端验收（v0.51.0 首验，v0.51.1 回归同一条脚本）。

本版要证的事只有一句话：**管理员喂进去的知识 / 记忆，机器人回话时能想得起来，
而且正文只以密文落库、不从列表接口漏出去。** 这条链路上每一段都能单独「看起来
正常」——

  · POST 返回 201，但库里存的是明文 → 接口绿、数据层漏水；
  · 列表接口多返一个 body 字段 → 管理端没人看，日志里却全是用户原话；
  · 检索接口恒返回最近 20 条（BM25 没生效）→ 「喂了就能记住」的假象；
  · 软删只改了内存标记、没改 state → 删掉的知识继续被拼进 prompt。

只有「真打 HTTP + 真查库 + 把两边的数字对上」能同时排掉这四种。

**护栏分两类，别混**（都不许当冗余删掉，但归因不同）：

  （a）修复护栏 —— **首验真红过**，v0.51.1 修完才绿：
      · L9c：归档后 `GET .../learning/{id}` 必须 404。首验时 `Get()` 漏了
        `state='active'`，表现为「软删之后还能读到解密后的全文」（v0.51.1 修）。
      · L9d：归档后检索不再召回。详情走 `Get`、检索走 `PickCandidates`，
        是两条独立的读路径，只钉 404 盖不住检索侧。
      · CLI9：非管理员喂数据时的文案必须是「你不是管理员」，不能落到通用表的
        「无权操作：这条内容不是你发的」（v0.51.1 修，只能从 CLI 侧验）。

  （b）既有契约护栏 —— **从来没有红过**，不是任何一次修复的证据：
      · L9e：对已归档条目再 DELETE 必须 404（**不是 204**）。
        v0.51.0 与 v0.51.1 都是 404，只是路径不同（前者走 `if !archived`，
        后者走前置 `Get` 的 ErrNotFound）。它防的是「以后有人把 `if !archived`
        那段优化掉」——归因写成「本轮修复新增的证据」会误导下一轮复核的人。

拓扑（2026-11-14 实测，两端均 >= v0.51.0）：
  n0 = 树莓派，ssh `pi`，env ~/.config/dangerous/server.env，入口 https://<N0_PUBLIC_HOST>
  n1 = 阿里云，ssh root@<N1_PUBLIC_IP>，env /etc/dangerous/server.env，入口 https://<USER_DOMAIN>
  两端 DB 串变量名都是 DANGEROUS_DB_DSN（不是 DATABASE_URL）。

用法：
    python3 deploy/qa-v051.py              # 全跑并清理
    python3 deploy/qa-v051.py --keep       # 跑完不清理（排查用）
    python3 deploy/qa-v051.py --only=n1    # 只跑 n1 主流程（跳过 n0 审计/跨节点组）

🔴 这是**线上**服务（真实用户 + 真实机器人 <BOT_ACCOUNT> / accounts.id=472）：
  · 所有造的数据都带本轮 run 码（qa_v51<run>_*），清理按 id / 精确用户名删；
  · 启动时记录 472 的条目数，收尾必须一模一样（多一条就是误伤）；
  · 绝不 DELETE 全表、绝不 UPDATE 别人的行。

🔴 设计原则（照 qa-v049.py 的规矩）：
  · 版本断言只写「不低于」，不写「等于」；
  · 每项失败都打印**原始响应 / 原始 SQL 输出**（截断 600 字符），不只打印「失败」；
  · 拿不到前置条件记 SKIP 并写明原因，**绝不伪造通过**；
  · 公网隧道（cpolar）有秒级抖动：所有对外请求重试 3 次、间隔 1s。
"""
import argparse
import base64
import hashlib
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

# ── 拓扑 ──────────────────────────────────────────────────────
NODES = {
    "n0": {
        "base": "https://<N0_PUBLIC_HOST>",
        "host": "pi",
        # 变量名是 DANGEROUS_DB_DSN（qa-v049 早期误写成 DATABASE_URL，取到空串）
        "env": "$HOME/.config/dangerous/server.env",
    },
    "n1": {
        "base": "https://<USER_DOMAIN>",
        "host": "root@<N1_PUBLIC_IP>",
        "env": "/etc/dangerous/server.env",
    },
}
MIN_VERSION = (0, 51, 0)

# 线上真实机器人：只读它的条目数做「没被误伤」的护栏，绝不碰它的数据。
REAL_BOT_ID = 472

RUN = time.strftime("%m%d%H%M%S")
PW = "QaV051!Learn%s" % RUN

CLI_DIR = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))),
                       "skills", "dangerous-im", "scripts")
CLI_HOME = "/tmp/qa-v051-%s" % RUN

results = []


# ── 断言三件套 ────────────────────────────────────────────────
def check(name, ok, detail=""):
    """PASS / FAIL。失败时必须能看到服务器的原始应答（截断 600 字符）。"""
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
    """用 base64 传 SQL，绕开 ssh 的三层引号地狱（照 qa-v049.py 的形状）。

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
    """调后端接口。传输层异常重试 3 次（间隔 1s）；HTTPError 不重试。

    HTTPError 是后端给出的真实结论（400/403/404 都是被测行为），
    而 TLS 握手被掐是量具的缺陷 —— 两者必须分开，否则「隧道抖了一下」
    会被写成「接口坏了」。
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


# ── 前置（P 组）───────────────────────────────────────────────
def group_p():
    """P 组：两端版本、迁移、库可达。任一节点不可用 → 后面的组整体 SKIP。"""
    print("\n=== P 组 · 前置 ===")
    alive = {}
    for tag in ("n0", "n1"):
        st, body = healthz(NODES[tag]["base"])
        v = body.get("version", "")
        ok = st == 200 and vnum(v) >= MIN_VERSION
        check("P1 %s /healthz 版本不低于 v0.51.0" % tag, ok, "%s %s" % (st, body))
        alive[tag] = ok
        try:
            rows = psql(tag, "SELECT version FROM schema_migrations "
                             "WHERE version LIKE '0041%';")
            check("P2 %s schema_migrations 含 0041_bot_learning.sql" % tag,
                  any("0041_bot_learning.sql" == r.strip() for r in rows),
                  "schema_migrations 查到的 0041 行 = %r" % (rows,))
        except Exception as e:  # noqa: BLE001
            skip("P2 %s 迁移 0041" % tag, "psql 不可用：%s" % e)
    return alive


# ── 建/删测试数据 ─────────────────────────────────────────────
def make_account(node, role):
    """注册 → SQL 审批放行 + 设角色 → 登录。返回 (id, username, token)。

    任何一步失败都抛 SetupError（由调用方转成 SKIP），绝不伪造 token。
    """
    tag = "a" if role == "admin" else "u"
    name = "qa_v51%s_%s_%s" % (RUN, tag, rnd())
    base = NODES[node]["base"]
    # 注册与登录都给 5 次重试：n0 在 cpolar 隧道后面，3 次（约 3 秒）实测会被连续
    # 抽掉整轮 —— 那样 N0 组 / X1 / AUD n0 三条断言会一起变 SKIP，报告就看不出
    # 「n0 到底行不行」。用户名带本轮 run 码、全局唯一，所以响应丢失后重试必然
    # 撞 username_taken —— 那恰好证明**上一条其实写进去了**，按成功继续，不判失败。
    st, body, raw = api(base, "POST", "/register",
                        {"username": name, "password": PW}, retries=5)
    code = (body.get("error") or {}).get("code") if isinstance(body, dict) else None
    if st not in (200, 201) and code != "username_taken":
        raise RuntimeError("%s 注册失败 %s %s" % (node, st, raw))
    if code == "username_taken":
        print("  %s 注册返回 username_taken（上一次重试其实已写入，按成功继续）" % node)
    rows = psql(node, "SELECT id FROM accounts WHERE username='%s';" % name)
    if not rows:
        raise RuntimeError("%s 注册成功但库里查不到 %s" % (node, name))
    acc = int(rows[0])
    psql(node, "UPDATE accounts SET account_status='active', approved_at=now(), "
               "role='%s', must_change_password=false WHERE id=%d;" % (role, acc))
    st, body, raw = api(base, "POST", "/login",
                        {"username": name, "password": PW}, retries=5)
    tok = body.get("token") if st == 200 else None
    if not tok:
        raise RuntimeError("%s 登录失败 %s %s" % (node, st, raw))
    print("  %s %s id=%d token=%s" % (node, role, acc, redact(tok)))
    return acc, name, tok


def create_bot(node, token, name):
    """用 admin 接口建一个**停用**的 QA 机器人（绝不参与线上回话）。

    slots[0] 必须完整（base_url + model），否则后端 422 slot1_required；
    base_url 用 example.invalid，即使被误启用也打不到任何真实上游。
    """
    st, body, raw = api(NODES[node]["base"], "POST", "/admin/bots", {
        "username": name, "nickname": "QA51 验收机器人", "enabled": False,
        "slots": [{"slot": 1, "base_url": "https://example.invalid/v1",
                   "model": "qa-v051-model"}],
    }, token)
    if st not in (200, 201) or not body.get("id"):
        raise RuntimeError("%s 建机器人失败 %s %s" % (node, st, raw))
    print("  %s 机器人 id=%s username=%s" % (node, body["id"], body.get("username")))
    return int(body["id"]), body.get("username") or name


def learning_path(bot_id, suffix=""):
    return "/admin/bots/%d/learning%s" % (bot_id, suffix)


def delete_learning(node, bot, item, tok):
    """DELETE 一条学习条目。返回 (status, raw, via)。

    为什么不能只靠 HTTP 状态码判这一条：首跑（以及第二次跑）都在 DELETE 上遇到
    cpolar 的 `SSL: UNEXPECTED_EOF_WHILE_READING` —— 3 次重试（间隔 1s）全丢。
    而软删是**幂等**的：请求很可能已经到达并生效，只是响应在隧道上没了。
    这时若直接判 FAIL，红的是量具而不是被测对象。

    所以：传输层彻底失败时，改用**库状态**做独立判据（state='archived' 就说明
    真的生效了）。这不是伪造通过 —— 判据从「响应」换成「落库事实」，两者都
    可复现、都可复核，且会被打印成 NOTE 让人看见。
    """
    try:
        st, _body, raw = api(NODES[node]["base"], "DELETE",
                             learning_path(bot, "/%d" % item), None, tok, retries=5)
        return st, raw, "http"
    except RuntimeError as e:
        row = psql(node, "SELECT state FROM bot_learning_items WHERE id=%d AND bot_id=%d;"
                   % (item, bot))
        state = (row[0].strip() if row else "")
        if state == "archived":
            note("DELETE 的响应在隧道上丢失（%s）" % node,
                 "库状态已是 archived，请求确实到达并生效：%r" % (e,))
            return 204, "via-db", "db"
        raise


# ── L 组（n1 主流程）──────────────────────────────────────────
def group_l(ctx):
    """L 组：7 条后台接口 + 加密/去重/软删/边界的逐条断言。"""
    print("\n=== L 组 · 7 条 learning 接口（n1）===")
    node, tok = "n1", ctx["tok_n1"]
    bot = ctx["bot_n1"]
    base = NODES[node]["base"]
    tok1 = "V51TOKADM%s" % RUN          # 只出现在 L1 的正文里，绝不出现在标题里
    body1 = "退款政策：订单签收后七天内可申请无理由退款。内部校验串 %s。" % tok1
    title1 = "QA51 退款政策 %s" % RUN

    # 基线：本轮 bot 的条目数（应为 0，非 0 说明有别的会话在同一个 bot 上跑）
    try:
        before_all = psql_int(node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d;"
                              % bot)
        check("L0 QA 机器人起始无历史条目", before_all == 0, "bot_id=%d 已有 %d 行" % (bot, before_all))
    except Exception as e:  # noqa: BLE001
        skip("L0 起始条目数", "查询失败：%s" % e)
        return

    # L1 新增
    #
    # 🔴 这一条刻意用默认的 3 次重试，不上调：创建接口在**响应丢失后重试**时
    # 会返回 deduped=true（第一次其实已经写进去了），断言「首次必须 deduped=false」
    # 就会红。所以宁可让它偶尔红在「deduped=true 且 id 相同」上 —— 那个形态一眼
    # 能看出是重试假象而不是去重坏了，比放宽断言更可信。
    try:
        st, body, raw = api(base, "POST", learning_path(bot), {
            "scope": "bot", "kind": "knowledge", "title": title1, "body": body1}, tok)
        item1 = body.get("id")
        check("L1 POST learning（scope=bot/knowledge）→ 201 且 deduped=false",
              st == 201 and isinstance(item1, int) and body.get("deduped") is False,
              "%s %s" % (st, raw))
    except Exception as e:  # noqa: BLE001
        check("L1 POST learning", False, "请求异常：%r" % e)
        return
    if not isinstance(item1, int):
        skip("L2..L14 依赖 L1 的 id", "L1 没拿到条目 id")
        return

    # L2 去重
    try:
        st, body, raw = api(base, "POST", learning_path(bot), {
            "scope": "bot", "kind": "knowledge", "title": title1, "body": body1}, tok)
        same_id = body.get("id") == item1
        check("L2 同内容再 POST → deduped=true 且 id 相同",
              st == 201 and body.get("deduped") is True and same_id,
              "%s %s（首次 id=%s）" % (st, raw, item1))
        n = psql_int(node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d "
                           "AND scope='bot' AND state='active' "
                           "AND encode(body_sha256,'hex')='%s';" % (bot, sha_hex(body1)))
        check("L2b 库里该 (bot, sha256, active) 只有 1 行", n == 1, "count=%d" % n)
    except Exception as e:  # noqa: BLE001
        check("L2 去重", False, "异常：%r" % e)

    # L3 import dry_run：库行数前后不变
    md = import_markdown("A")
    try:
        before = psql_int(node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d;" % bot)
        st, body, raw = api(base, "POST", learning_path(bot, "/import"), {
            "scope": "bot", "kind": "knowledge", "text": md, "dry_run": True}, tok)
        chunks = body.get("chunks")
        chars = sum(int(p.get("chars", 0)) for p in (body.get("preview") or []))
        after = psql_int(node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d;" % bot)
        check("L3 import dry_run=true（含 # 块 / ## 块 / 空块）→ 报块数与字数、不写库",
              st == 200 and chunks == 2 and chars > 0 and before == after,
              "%s %s；库行数 %d → %d" % (st, raw, before, after))
    except Exception as e:  # noqa: BLE001
        check("L3 import dry_run", False, "异常：%r" % e)

    # L4 import 真跑：写入行数 == dry_run 报的块数；空块不产生行
    try:
        before = psql_int(node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d;" % bot)
        st, body, raw = api(base, "POST", learning_path(bot, "/import"), {
            "scope": "bot", "kind": "knowledge", "text": md, "dry_run": False}, tok)
        added, chunks = body.get("added"), body.get("chunks")
        after = psql_int(node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d;" % bot)
        check("L4 import 真跑 → added == dry_run 报的块数，库行数同增",
              st == 200 and added == chunks == 2 and after - before == chunks,
              "%s %s；库行数 %d → %d" % (st, raw, before, after))
        empty = psql_int(node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d "
                               "AND (body_chars=0 OR body_cipher IS NULL);" % bot)
        check("L4b 空块不产生行（无 body_chars=0 / 空密文的行）", empty == 0,
              "违规行数=%d" % empty)
        ext = psql_int(node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d "
                             "AND source='extract' AND state='active';" % bot)
        check("L4c import 写入的行 source='extract'", ext == 2,
              "source='extract' 的 active 行数 = %d（期望 2，即两个非空块）" % ext)
    except Exception as e:  # noqa: BLE001
        check("L4 import 真跑", False, "异常：%r" % e)

    # L5 列表：零正文（加密落库的护栏）
    try:
        st, body, raw = api(base, "GET", learning_path(bot) + "?limit=50", None, tok)
        items = body.get("items") or []
        with_body = [i.get("id") for i in items if "body" in i]
        check("L5a 列表每一条都不含正文字段",
              st == 200 and items and not with_body,
              "%s %s；含 body 的条目 = %r" % (st, raw, with_body))
        check("L5b 响应体里搜不到刚喂的独有明文串（搜到就是明文泄漏）",
              tok1 not in raw,
              "明文串 %r 出现在列表响应里：%s" % (tok1, raw))
        check("L5c 响应体里没有 body 键", '"body"' not in raw, raw)
    except Exception as e:  # noqa: BLE001
        check("L5 列表零正文", False, "异常：%r" % e)

    # L6 详情：正文逐字相等
    try:
        st, body, raw = api(base, "GET", learning_path(bot, "/%d" % item1), None, tok)
        got = body.get("body")
        check("L6 GET 详情 → body 与原文逐字相等、chars == len(body)",
              st == 200 and got == body1 and body.get("chars") == len(body1),
              "%s 期望 chars=%d body=%r；实得 chars=%r body=%r"
              % (st, len(body1), body1[:80], body.get("chars"), (got or "")[:80]))
    except Exception as e:  # noqa: BLE001
        check("L6 详情", False, "异常：%r" % e)

    # L7 检索：刚喂的那条必须是首位
    try:
        st, body, raw = api(base, "POST", learning_path(bot, "/search"),
                            {"query": "退款政策七天无理由 %s" % tok1, "limit": 10}, tok)
        hits = body.get("hits") or []
        top = hits[0] if hits else {}
        check("L7 search 用刚喂的独有词 → hits 首位就是刚喂的 id",
              st == 200 and top.get("id") == item1,
              "%s 期望首位 id=%s；实得 hit_ids=%r 原文=%s"
              % (st, item1, [h.get("id") for h in hits], raw))
    except Exception as e:  # noqa: BLE001
        check("L7 检索召回", False, "异常：%r" % e)

    # L11/L12/L13 边界（先做，避免影响 stats 的口径）
    try:
        st, body, raw = api(base, "POST", learning_path(bot), {
            "scope": "user", "kind": "fact", "body": "QA51 无主记忆 %s" % RUN}, tok)
        check("L11 scope=user 不给 owner → 400 owner_required",
              st == 400 and (body.get("error") or {}).get("code") == "owner_required",
              "%s %s" % (st, raw))
    except Exception as e:  # noqa: BLE001
        check("L11 owner_required", False, "异常：%r" % e)

    try:
        st, body, raw = api(base, "POST", learning_path(bot), {
            "scope": "user", "kind": "fact", "owner_username": "qa_no_such_user_%s" % RUN,
            "body": "QA51 无效 owner 记忆 %s" % RUN}, tok)
        check("L12 scope=user 带不存在的 owner → 404 owner_not_found",
              st == 404 and (body.get("error") or {}).get("code") == "owner_not_found",
              "%s %s" % (st, raw))
    except Exception as e:  # noqa: BLE001
        check("L12 owner_not_found", False, "异常：%r" % e)

    # 正路补一条 user 记忆（stats 的 user_items / users 才有意义）
    try:
        st, body, raw = api(base, "POST", learning_path(bot), {
            "scope": "user", "kind": "fact", "owner_username": ctx["acc_n1_name"],
            "body": "QA51 记忆：验收账号的工号是 Q%s。" % RUN}, tok)
        check("L12b scope=user 带真实 owner → 201（记忆按人存）",
              st == 201 and isinstance(body.get("id"), int) and body.get("deduped") is False,
              "%s %s" % (st, raw))
    except Exception as e:  # noqa: BLE001
        check("L12b user 记忆正路", False, "异常：%r" % e)

    # L13 4001 字符 → 400（不是 500，也不是静默截断）
    big = "V51TOKBIG%s" % RUN
    big_body = big + "甲" * (4001 - len(big))
    try:
        st, body, raw = api(base, "POST", learning_path(bot), {
            "scope": "bot", "kind": "knowledge", "body": big_body}, tok, timeout=60)
        code = (body.get("error") or {}).get("code")
        check("L13 正文 4001 字符 → 400（不 500、不截断）",
              st == 400 and code == "learning_invalid",
              "%s %s；提交字符数=%d" % (st, raw, len(big_body)))
        left = psql_int(node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d "
                              "AND encode(body_sha256,'hex')='%s';" % (bot, sha_hex(big_body)))
        check("L13b 4001 字符的行没有留在库里", left == 0, "命中行数=%d" % left)
    except Exception as e:  # noqa: BLE001
        check("L13 4001 字符", False, "异常：%r" % e)

    # L8 统计：四个计数与库里实际 count 一致
    try:
        st, body, raw = api(base, "GET", learning_path(bot, "/stats"), None, tok)
        row = psql(node, "SELECT "
                        "(SELECT count(*) FROM bot_learning_items WHERE bot_id=%d AND state='active' AND scope='bot'),"
                        "(SELECT count(*) FROM bot_learning_items WHERE bot_id=%d AND state='active' AND scope='user'),"
                        "(SELECT count(DISTINCT owner_user_id) FROM bot_learning_items WHERE bot_id=%d AND state='active' AND scope='user'),"
                        "(SELECT count(*) FROM bot_learning_items WHERE bot_id=%d AND state='active' AND created_at >= now() - interval '24 hours');"
                        % (bot, bot, bot, bot))
        db = [int(x) for x in (row[0] if row else "0|0|0|0").split("|")]
        got = [body.get("bot_items"), body.get("user_items"),
               body.get("users"), body.get("last_24h")]
        check("L8 GET stats → 四个计数与库里实际 count 一致",
              st == 200 and got == db,
              "%s 接口=%r 库=%r 原文=%s" % (st, got, db, raw))
    except Exception as e:  # noqa: BLE001
        check("L8 stats", False, "异常：%r" % e)

    # L9 软删：204 → 行还在（state=archived，密文没删）→ 详情 404
    try:
        st, raw, via = delete_learning(node, bot, item1, tok)
        check("L9a DELETE learning/{id} → 204", st == 204,
              "%s %s（判据来源=%s）" % (st, raw, via))
        row = psql(node, "SELECT state, body_chars, (body_cipher IS NOT NULL) "
                         "FROM bot_learning_items WHERE id=%d AND bot_id=%d;"
                   % (item1, bot))
        check("L9b 库里该行 state='archived' 且密文仍在（行没被物理删）",
              bool(row) and row[0].startswith("archived|") and row[0].endswith("|t"),
              "库行=%r" % (row,))
        st, body, raw = api(base, "GET", learning_path(bot, "/%d" % item1), None, tok)
        check("L9c 归档后再 GET 详情 → 404",
              st == 404 and (body.get("error") or {}).get("code") == "not_found",
              "%s %s（契约：learn.ErrNotFound 的注释写明「不存在 / 不属于这个 bot / "
              "已被归档」，与 bot_learning.go 删除路径的注释一致）" % (st, raw))
        # 同一契约的另一面：归档后不再参与检索（PickCandidates 的 WHERE state='active'）。
        # 只验详情 404 不够 —— 详情走 Get，检索走 PickCandidates，是两条独立的读路径。
        st, body, raw = api(base, "POST", learning_path(bot, "/search"),
                            {"query": "退款政策七天无理由 %s" % tok1, "limit": 10}, tok)
        hit_ids = [h.get("id") for h in (body.get("hits") or [])]
        check("L9d 归档后 search 不再召回该条", st == 200 and item1 not in hit_ids,
              "%s 期望 %d 不在命中里；实得 hit_ids=%r 原文=%s" % (st, item1, hit_ids, raw))
        # 对**已归档**条目再删一次：必须是 404，不是 204。
        # 这条是设计而不是缺陷 —— 「已删」与「不存在」在这个接口上不区分。
        # v0.51.0 与 v0.51.1 都是 404，只是路径不同（前者：Archive 返回 ok=false；
        # 后者：前置 Get 直接 ErrNotFound）。用真接口把这条钉住，省得下次靠读代码
        # 互相说服。刻意不用 delete_learning()：那个 helper 会把「响应丢了但库里已
        # archived」折算成 204，而这里期望的就是 404。
        st, body, raw = api(base, "DELETE", learning_path(bot, "/%d" % item1), None, tok,
                            retries=5)
        check("L9e 对已归档条目再 DELETE → 404（已删与不存在不区分）",
              st == 404 and (body.get("error") or {}).get("code") == "not_found",
              "%s %s（期望 404 not_found；204 才是错的）" % (st, raw))
    except Exception as e:  # noqa: BLE001
        check("L9 软删", False, "异常：%r" % e)

    # L10 软删后重喂同正文：201 + 新 id（部分唯一索引带 WHERE state='active'）
    try:
        st, body, raw = api(base, "POST", learning_path(bot), {
            "scope": "bot", "kind": "knowledge", "title": title1, "body": body1}, tok)
        new_id = body.get("id")
        check("L10 软删后重喂同正文 → 201、deduped=false、新 id != 旧 id",
              st == 201 and body.get("deduped") is False
              and isinstance(new_id, int) and new_id != item1,
              "%s %s（旧 id=%s 新 id=%r）" % (st, raw, item1, new_id))
    except Exception as e:  # noqa: BLE001
        check("L10 软删后重喂", False, "异常：%r" % e)

    # L14 非管理员
    if not ctx.get("tok_plain_n1"):
        skip("L14 非管理员 403", "没有可用的普通账号 token")
    else:
        try:
            st, body, raw = api(base, "GET", learning_path(bot), None, ctx["tok_plain_n1"])
            code = (body.get("error") or {}).get("code")
            check("L14 非管理员 token 调 learning → 403",
                  st == 403, "%s %s" % (st, raw))
            note("L14b 403 的错误码", "实测 code=%r message=%r。服务端契约仍是 withAdmin 的 "
                                     "'forbidden'（v0.51.1 决定不动服务端），CLI 侧已加 "
                                     "forbidden 键并保留 not_admin 作旧别名；真实文案见 CLI9"
                 % (code, (body.get("error") or {}).get("message")))
        except Exception as e:  # noqa: BLE001
            check("L14 非管理员 403", False, "异常：%r" % e)

    ctx["item1"] = item1
    ctx["tok1"] = tok1


def import_markdown(tag):
    """构造「一个 # 块 + 一个 ## 块 + 一个空块」的 Markdown。

    空块（标题下没有任何正文）必须被 SplitWithHeading 的 flush 丢掉：
    空条目不进 prompt，按设计也不该落库（body_chars>0 的 CHECK 兜底）。
    """
    return (
        "# QA51 %s 一级块 %s\n"
        "一级正文：签收后七天内可申请退款。唯一串 V51TOKIM%s-A%s\n"
        "\n"
        "## QA51 %s 二级块 %s\n"
        "二级正文：退款原路返回，3–5 个工作日到账。唯一串 V51TOKIM%s-B%s\n"
        "\n"
        "## QA51 %s 空块 %s\n"
        "\n"
    ) % (tag, RUN, tag, RUN, tag, RUN, tag, RUN, tag, RUN)


def quote_lit(s):
    """把字符串包成 SQL 字面量（单引号翻倍）。只用于我们自己造的数据。"""
    return "'" + s.replace("'", "''") + "'"


def sha_hex(s):
    """正文字节摘要的十六进制（与 store.go 的 BodySHA256 同一份输入）。

    在 Python 侧算而不是让 PG 算：`'中文'::bytea` 依赖 bytea 的输入格式，
    多字节内容在不同版本上行为不一致；而在本地算完只传 64 个 hex 字符，
    既没有编码问题，也避免把正文再拼进 SQL（正文不该出现在 SQL 日志里）。
    """
    return hashlib.sha256(s.encode("utf-8")).hexdigest()


# ── AUD 组（两端审计留痕）────────────────────────────────────
def group_audit(ctx):
    """审计：三条 action 落库，且 detail 里绝不含正文。"""
    print("\n=== AUD 组 · 审计留痕 ===")
    for node, admin_id, tokens, label in (
        ("n1", ctx.get("acc_n1"), [ctx.get("tok1", "")], "n1"),
        ("n0", ctx.get("acc_n0"), [ctx.get("tok_n0_1", "")], "n0"),
    ):
        if not admin_id:
            skip("AUD %s 审计" % label, "%s 没有可用的 QA 管理员" % label)
            continue
        try:
            rows = psql(node, "SELECT action, coalesce(detail,'') FROM admin_audit "
                              "WHERE admin_id=%d AND action LIKE 'bot_learning%%' ORDER BY id;"
                        % admin_id)
            actions = set(r.split("|", 1)[0] for r in rows)
            need = {"bot_learning_add", "bot_learning_delete", "bot_learning_import"}
            check("AUD1 %s admin_audit 有 add / delete / import 三条 action" % label,
                  need.issubset(actions),
                  "查到 = %r（期望含 %r）" % (actions, sorted(need)))
            leaked = [t for t in tokens
                      if t and any(t in r for r in rows)]
            check("AUD2 %s 审计 detail 里不含正文（本轮唯一串）" % label,
                  not leaked, "detail 里出现了明文串 %r；明细=%r" % (leaked, rows))
            long = [r for r in rows if len(r) > 400]
            check("AUD3 %s 审计 detail 只有 id/scope/kind/字数（无长正文）" % label,
                  not long, "过长明细=%r" % (long[:2],))
        except Exception as e:  # noqa: BLE001
            check("AUD %s 审计" % label, False, "查询失败：%r" % e)


# ── X 组（已知边界：不跨节点复制）────────────────────────────
def group_x(ctx):
    """learning 条目不跨节点复制：n1 喂的，n0 用同 bot id 查不到。

    这条**不是**缺陷而是本版语义（代码里除 learn 包外无人读写 bot_learning_items，
    没有任何联邦同步路径）。但必须真验一次：如果居然查到了，说明存在我们没
    料到的同步路径 —— 那比「查不到」更需要立刻上报。
    """
    print("\n=== X 组 · 跨节点（已知边界）===")
    bot = ctx.get("bot_n1")
    if not bot or not ctx.get("tok_n0"):
        skip("X1 跨节点不可见", "缺少 n1 机器人或 n0 管理员 token")
        return
    tok1 = ctx.get("tok1", "")
    # 先取库事实（ground truth），再打接口：接口在隧道上抖动时，
    # 「n0 库里到底有没有这些行」这条证据不能一起丢。
    try:
        n0_rows = psql_int("n0", "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d;" % bot)
        n1_rows = psql_int("n1", "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d;" % bot)
        note("X1b 库里本 bot 的条目数（n0 / n1）",
             "n0=%d、n1=%d —— n0 是 0 就说明条目根本没复制过去，检索自然空" % (n0_rows, n1_rows))
        check("X1a [已知边界] n0 库里没有 n1 喂的那些条目", n0_rows == 0,
              "n0 上有 %d 行（非 0 说明存在我们没料到的同步路径）" % n0_rows)
    except Exception as e:  # noqa: BLE001
        skip("X1a 库层跨节点检查", "查询失败：%r" % e)

    try:
        st, body, raw = api(NODES["n0"]["base"], "POST", learning_path(bot, "/search"),
                            {"query": "退款政策七天无理由 %s" % tok1, "limit": 10},
                            ctx["tok_n0"], retries=5)
        hits = body.get("hits") or []
        check("X1 [已知边界] n1 喂的条目在 n0 用同 bot id 检索 → 查不到",
              st == 200 and hits == [],
              "%s 期望 hits=[]（不跨节点复制）；实得 %r 原文=%s" % (st, hits, raw))
    except Exception as e:  # noqa: BLE001
        skip("X1 跨节点检索接口", "n0 的 search 在隧道上重试 5 次仍不可达：%r"
             "（库层证据见 X1a/X1b，不因此判失败）" % e)


# ── CLI 组（8 条命令端到端）──────────────────────────────────
def cli(args, stdin=None, timeout=120, profile="qa51"):
    env = dict(os.environ)
    env["DANGEROUS_AI_HOME"] = CLI_HOME
    r = subprocess.run(
        ["node", "dangerous.mjs", "--profile", profile] + args,
        cwd=CLI_DIR, capture_output=True, text=True, input=stdin,
        timeout=timeout, env=env)
    return r.returncode, r.stdout, r.stderr


def cli_json(rc, out, err):
    """CLI 正常时 stdout 是一份 JSON；否则抛出带原文的异常。"""
    txt = (out or "").strip()
    if not txt.startswith("{"):
        i = txt.find("{")
        if i < 0:
            raise RuntimeError("CLI 没有输出 JSON（rc=%s）stdout=%r stderr=%r"
                               % (rc, txt[:400], (err or "")[:400]))
        txt = txt[i:]
    return json.loads(txt)


def group_cli(ctx):
    """CLI 端到端：configure → login → bot-list → bot-teach → bot-search
    → bot-forget（不加 --yes 必须不发 DELETE 只打印）→ bot-forget --yes → bot-stats。

    状态隔离用 DANGEROUS_AI_HOME=/tmp/qa-v051-<run> + --profile qa51，
    绝不碰 ~/.config/dangerous-ai 里的真实身份。
    """
    print("\n=== CLI 组 · 8 条命令端到端（%s）===" % CLI_HOME)
    bot = ctx.get("bot_n1")
    if not bot or not ctx.get("acc_n1_name"):
        skip("CLI 组", "缺少 n1 机器人或 QA 管理员账号")
        return

    try:
        rc, out, err = cli(["configure", NODES["n1"]["base"]])
        j = cli_json(rc, out, err)
        check("CLI1 configure 指向 n1", j.get("ok") is True and j.get("base") == NODES["n1"]["base"],
              "rc=%s stdout=%r stderr=%r" % (rc, out[:300], err[:300]))
    except Exception as e:  # noqa: BLE001
        check("CLI1 configure", False, "%r" % e)
        return

    try:
        rc, out, err = cli(["login", ctx["acc_n1_name"], "--password-stdin"], stdin=PW)
        j = cli_json(rc, out, err)
        check("CLI2 login（密码走 stdin，不落盘）",
              j.get("ok") is True and j.get("account_id") == ctx.get("acc_n1"),
              "rc=%s stdout=%r stderr=%r" % (rc, out[:300], err[:300]))
    except Exception as e:  # noqa: BLE001
        check("CLI2 login", False, "%r" % e)
        return

    try:
        rc, out, err = cli(["bot-list"])
        j = cli_json(rc, out, err)
        ids = [b.get("id") for b in (j.get("bots") or [])]
        check("CLI3 bot-list 里能看到本轮 QA 机器人", j.get("ok") is True and bot in ids,
              "期望含 id=%s；实得 %r" % (bot, ids))
    except Exception as e:  # noqa: BLE001
        check("CLI3 bot-list", False, "%r" % e)

    cli_body = "CLI 喂的一条：青柠编号 V51TOKCLI%s，用户报这个号能查到订单。" % RUN
    cli_item = None
    try:
        rc, out, err = cli(["bot-teach", str(bot), "--scope", "bot", "--kind", "knowledge",
                            "--title", "QA51 CLI 条目 %s" % RUN, "--body", cli_body])
        j = cli_json(rc, out, err)
        cli_item = j.get("id")
        check("CLI4 bot-teach 喂一条 → ok 且拿到 id、deduped=false",
              j.get("ok") is True and isinstance(cli_item, int) and j.get("deduped") is False,
              "rc=%s stdout=%r stderr=%r" % (rc, out[:400], err[:300]))
    except Exception as e:  # noqa: BLE001
        check("CLI4 bot-teach", False, "%r" % e)

    if isinstance(cli_item, int):
        try:
            rc, out, err = cli(["bot-search", str(bot), "--query",
                                "青柠编号 V51TOKCLI%s 查订单" % RUN, "--limit", "10"])
            j = cli_json(rc, out, err)
            hit_ids = j.get("hit_ids") or []
            check("CLI5 bot-search 命中同一条 id（首位）",
                  bool(hit_ids) and hit_ids[0] == cli_item,
                  "期望首位=%s；实得 hit_ids=%r stdout=%r" % (cli_item, hit_ids, out[:400]))
        except Exception as e:  # noqa: BLE001
            check("CLI5 bot-search", False, "%r" % e)

        # CLI6 不加 --yes：必须只打印、绝不发 DELETE
        try:
            rc, out, err = cli(["bot-forget", str(bot), str(cli_item)])
            j = cli_json(rc, out, err)
            state = psql("n1", "SELECT state FROM bot_learning_items WHERE id=%d AND bot_id=%d;"
                         % (cli_item, bot))
            check("CLI6 bot-forget 不加 --yes → dry_run 只打印，库里仍是 active",
                  j.get("ok") is True and j.get("dry_run") is True
                  and j.get("deleted") is None and state and state[0].strip() == "active",
                  "stdout=%r；库 state=%r" % (out[:400], state))
        except Exception as e:  # noqa: BLE001
            check("CLI6 bot-forget dry_run", False, "%r" % e)

        # CLI7 --yes：真删 → 库里变 archived
        try:
            rc, out, err = cli(["bot-forget", str(bot), str(cli_item), "--yes"])
            j = cli_json(rc, out, err)
            state = psql("n1", "SELECT state FROM bot_learning_items WHERE id=%d AND bot_id=%d;"
                         % (cli_item, bot))
            check("CLI7 bot-forget --yes → 真软删，库里 state='archived'",
                  j.get("ok") is True and j.get("deleted") is True
                  and state and state[0].strip() == "archived",
                  "stdout=%r；库 state=%r" % (out[:400], state))
        except Exception as e:  # noqa: BLE001
            check("CLI7 bot-forget --yes", False, "%r" % e)

    # CLI8 bot-stats 与库里数字对得上
    try:
        rc, out, err = cli(["bot-stats", str(bot)])
        j = cli_json(rc, out, err)
        got = j.get("stats") or {}
        row = psql("n1", "SELECT "
                        "(SELECT count(*) FROM bot_learning_items WHERE bot_id=%d AND state='active' AND scope='bot'),"
                        "(SELECT count(*) FROM bot_learning_items WHERE bot_id=%d AND state='active' AND scope='user'),"
                        "(SELECT count(DISTINCT owner_user_id) FROM bot_learning_items WHERE bot_id=%d AND state='active' AND scope='user');"
                        % (bot, bot, bot))
        db = [int(x) for x in (row[0] if row else "0|0|0").split("|")]
        check("CLI8 bot-stats 三个计数与库里一致（bot_items / user_items / users）",
              j.get("ok") is True
              and [got.get("bot_items"), got.get("user_items"), got.get("users")] == db,
              "CLI=%r 库=%r stdout=%r" % (got, db, out[:300]))
        check("CLI8b bot-stats 的 last_24h == bot_items + user_items（本轮全是新写的）",
              got.get("last_24h") == db[0] + db[1],
              "last_24h=%r 期望 %d" % (got.get("last_24h"), db[0] + db[1]))
    except Exception as e:  # noqa: BLE001
        check("CLI8 bot-stats", False, "%r" % e)

    # CLI9 非管理员的错误文案：服务端给的是 403 forbidden，CLI 必须把它翻译成
    # 「你不是管理员」，而不是通用表里的「无权操作：这条内容不是你发的」——
    # 后者会让用户以为是自己发错了东西。用**独立 profile**，不污染 qa51 的 token。
    if not ctx.get("acc_plain_name"):
        skip("CLI9 非管理员文案", "没有可用的普通账号")
        return
    try:
        cli(["configure", NODES["n1"]["base"]], profile="qa51user")
        rc, out, err = cli(["login", ctx["acc_plain_name"], "--password-stdin"],
                           stdin=PW, profile="qa51user")
        jl = cli_json(rc, out, err)
        if jl.get("ok") is not True:
            check("CLI9 非管理员文案", False, "普通账号 CLI 登录失败：%r" % (out[:300],))
            return
        rc, out, err = cli(["bot-teach", str(bot), "--scope", "bot", "--kind", "knowledge",
                            "--body", "非管理员尝试喂数据 %s" % RUN], profile="qa51user")
        msg = out or ""
        j = {}
        try:
            j = cli_json(rc, out, err)
        except Exception:  # noqa: BLE001
            pass
        err_msg = ((j.get("error") or {}).get("message") or "")
        text = err_msg or msg
        check("CLI9 非管理员 bot-teach → 文案说「管理员」且不说「不是你发的」",
              rc != 0 and j.get("ok") is False
              and "管理员" in text and "不是你发的" not in text,
              "rc=%s 文案=%r 完整 stdout=%r" % (rc, text[:200], msg[:400]))
        check("CLI9b 403 原文码是 forbidden（CLI 侧按 forbidden 键翻译）",
              (j.get("error") or {}).get("code") == "forbidden",
              "error=%r" % (j.get("error"),))
    except Exception as e:  # noqa: BLE001
        check("CLI9 非管理员文案", False, "%r" % e)


# ── n0 侧最小真跑（为审计与「两端都能用」取证）───────────────
def group_n0(ctx):
    """在 n0 上用独立机器人跑一遍 create / import / delete。

    为什么单独跑：审计只能由**服务该请求的那个节点**写入，n1 的调用不会在 n0
    留下 admin_audit 行。而「两端部署都对」正是本版要验的。
    """
    print("\n=== N0 组 · n0 上最小的 create / import / delete ===")
    if not ctx.get("bot_n0") or not ctx.get("tok_n0"):
        skip("N0 组", "n0 没有可用的 QA 管理员 / 机器人")
        return
    base, bot, tok = NODES["n0"]["base"], ctx["bot_n0"], ctx["tok_n0"]
    tok_n0 = "V51TOKN0%s" % RUN
    try:
        # 写路径给 5 次重试：创建 / 导入后端都按正文去重（deduped），重试安全，
        # 而 n0 在 cpolar 隧道后面，3 次（约 3 秒）实测不够 —— 见 qa-v049.py 的同款注释。
        st, body, raw = api(base, "POST", learning_path(bot), {
            "scope": "bot", "kind": "knowledge", "title": "QA51 n0 条目 %s" % RUN,
            "body": "n0 侧正文，唯一串 %s。" % tok_n0}, tok, retries=5)
        item = body.get("id")
        check("N0-1 n0 上 POST learning → 201", st == 201 and isinstance(item, int),
              "%s %s" % (st, raw))
        st2, body2, raw2 = api(base, "POST", learning_path(bot, "/import"), {
            "scope": "bot", "kind": "knowledge", "text": import_markdown("N0"),
            "dry_run": False}, tok, retries=5)
        check("N0-2 n0 上 import 真跑 → added == chunks",
              st2 == 200 and body2.get("added") == body2.get("chunks"),
              "%s %s" % (st2, raw2))
        if isinstance(item, int):
            st3, raw3, via3 = delete_learning("n0", bot, item, tok)
            check("N0-3 n0 上 DELETE → 204", st3 == 204,
                  "%s %s（判据来源=%s）" % (st3, raw3, via3))
        ctx["tok_n0_1"] = tok_n0
    except Exception as e:  # noqa: BLE001
        check("N0 组", False, "%r" % e)


# ── 清理与残留 ────────────────────────────────────────────────
def cleanup(ctx, keep=False):
    print("\n=== 清理 ===")
    if keep:
        note("清理", "--keep：保留本轮数据（bot_n1=%r bot_n0=%r acc_n1=%r acc_n0=%r）"
             % (ctx.get("bot_n1"), ctx.get("bot_n0"), ctx.get("acc_n1"), ctx.get("acc_n0")))
        return
    bots = [b for b in (ctx.get("bot_n1"), ctx.get("bot_n0")) if b]
    accs = [a for a in (ctx.get("acc_n1"), ctx.get("acc_n0"),
                        ctx.get("acc_plain_n1")) if a]
    names = [n for n in (ctx.get("acc_n1_name"), ctx.get("acc_n0_name"),
                         ctx.get("acc_plain_name"), ctx.get("bot_n1_name"),
                         ctx.get("bot_n0_name")) if n]
    if not bots and not accs and not names:
        note("清理", "本次没有造出任何数据，无需清理")
        return

    def id_list(vals):
        return ",".join(str(v) for v in vals) if vals else "NULL"

    def name_list(vals):
        return ",".join(quote_lit(v) for v in vals) if vals else "NULL"

    sql = (
        # 1) 审计行必须先删：admin_audit 的两个外键都是 NO ACTION，
        #    不先删就删不掉账号（23503 foreign_key_violation）。
        "DELETE FROM admin_audit WHERE admin_id IN (%(accs)s) OR target_id IN (%(bots)s);\n"
        # 2) 学习条目（含 archived）：只按本轮 bot_id / owner 精确删
        "DELETE FROM bot_learning_items WHERE bot_id IN (%(bots)s) "
        "OR owner_user_id IN (%(accs)s);\n"
        # 3) 机器人附属行
        "DELETE FROM bot_model_slots WHERE bot_id IN (%(bots)s);\n"
        "DELETE FROM bot_profiles WHERE account_id IN (%(accs)s);\n"
        # 4) 账号：id 精确 + 本轮精确用户名（两种都写，防 id 未取到的半边数据）
        "DELETE FROM accounts WHERE id IN (%(accs)s) OR username IN (%(names)s);\n"
        "SELECT 'left_items', count(*) FROM bot_learning_items "
        "WHERE bot_id IN (%(bots)s) OR owner_user_id IN (%(accs)s);\n"
        "SELECT 'left_accounts', count(*) FROM accounts "
        "WHERE id IN (%(accs)s) OR username IN (%(names)s);\n"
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

    check("C1 残留：本轮 learning 行 = 0（两端）",
          left.get("n1_left_items") == 0 and left.get("n0_left_items") == 0,
          "残留统计 = %r" % (left,))
    check("C2 残留：本轮 QA 账号 = 0（两端）",
          left.get("n1_left_accounts") == 0 and left.get("n0_left_accounts") == 0,
          "残留统计 = %r" % (left,))

    # 真实机器人的数据一条都不能动
    for node, base in (("n1", ctx.get("baseline_472_n1")), ("n0", ctx.get("baseline_472_n0"))):
        try:
            now = psql_int(node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d;"
                           % REAL_BOT_ID)
            check("C3 %s 真实机器人 472 的条目数未被本次验收改动" % node,
                  base is not None and now == base,
                  "验收前 %r → 现在 %d" % (base, now))
        except Exception as e:  # noqa: BLE001
            skip("C3 %s 472 未受影响" % node, "查询失败：%s" % e)

    # 5 秒后复查一次：联邦目录同步如果把这批账号又推回来，立刻能在报告里看到。
    # 这是已知的清理局限（不是产品缺陷），所以记 NOTE 而不是 FAIL。
    time.sleep(5)
    for node in ("n1", "n0"):
        try:
            n_items = psql_int(node, "SELECT count(*) FROM bot_learning_items "
                                     "WHERE bot_id IN (%s) OR owner_user_id IN (%s);"
                               % (id_list(bots), id_list(accs)))
            n_accs = psql_int(node, "SELECT count(*) FROM accounts "
                                    "WHERE id IN (%s) OR username IN (%s);"
                              % (id_list(accs), name_list(names)))
            if n_items or n_accs:
                note("C4 %s 清理后 5 秒复查" % node,
                     "条目 %d 行、账号 %d 个又出现了 —— 联邦目录同步把行推回来了"
                     "（清理局限，不是数据泄漏）；用户名/ID = %r / %r"
                     % (n_items, n_accs, names, accs))
            else:
                note("C4 %s 清理后 5 秒复查" % node, "仍为 0 行 / 0 账号")
        except Exception as e:  # noqa: BLE001
            note("C4 %s 复查" % node, "查询失败：%r" % e)


# ── 主流程 ────────────────────────────────────────────────────
def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--keep", action="store_true", help="不清理本轮造的账号与条目")
    ap.add_argument("--only", choices=["n1"], help="只跑 n1 主流程（跳过 n0 取证与跨节点组）")
    args = ap.parse_args()

    print("v0.51.x 学习条目真接口验收（首验 v0.51.0，回归 v0.51.1+）  run=%s  节点 n0/n1" % RUN)
    print("CLI 状态目录：%s（--profile qa51）" % CLI_HOME)

    alive = group_p()
    ctx = {}
    if not alive.get("n1"):
        skip("全部 L/CLI 组", "n1 不可用（见 P 组）")
        return report()

    # 472 的基线：收尾用来证明「没误伤线上机器人」
    for node in ("n1", "n0"):
        try:
            ctx["baseline_472_%s" % node] = psql_int(
                node, "SELECT count(*) FROM bot_learning_items WHERE bot_id=%d;" % REAL_BOT_ID)
        except Exception as e:  # noqa: BLE001
            print("  取 472 基线失败（%s）：%s" % (node, e))

    # 建账号 / 机器人
    print("\n=== 建本轮测试身份 ===")
    try:
        ctx["acc_n1"], ctx["acc_n1_name"], ctx["tok_n1"] = make_account("n1", "admin")
        ctx["bot_n1"], ctx["bot_n1_name"] = create_bot(
            "n1", ctx["tok_n1"], "qa51bot%s_%s" % (RUN, rnd(4)))
    except Exception as e:  # noqa: BLE001
        skip("全部 L 组", "n1 身份/机器人创建失败：%s" % e)
        cleanup(ctx, args.keep)
        return report()

    try:
        ctx["acc_plain_n1"], ctx["acc_plain_name"], ctx["tok_plain_n1"] = \
            make_account("n1", "user")
    except Exception as e:  # noqa: BLE001
        ctx["tok_plain_n1"] = None
        skip("L14 非管理员 403", "普通账号创建失败：%s" % e)

    if alive.get("n0") and args.only is None:
        try:
            ctx["acc_n0"], ctx["acc_n0_name"], ctx["tok_n0"] = make_account("n0", "admin")
            ctx["bot_n0"], ctx["bot_n0_name"] = create_bot(
                "n0", ctx["tok_n0"], "qa51bot%s-n0%s" % (RUN, rnd(3)))
        except Exception as e:  # noqa: BLE001
            skip("N0 组", "n0 身份/机器人创建失败：%s" % e)
    elif not alive.get("n0"):
        skip("N0 组", "n0 不可用（见 P 组）")
    else:
        skip("N0 组", "--only=%s：跳过 n0 侧取证" % args.only)

    group_l(ctx)
    if args.only is None:
        group_n0(ctx)
        group_x(ctx)
        group_audit(ctx)
    else:
        skip("N0 组 / X 组 / AUD 组", "--only=%s：只跑主流程" % args.only)
    group_cli(ctx)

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
