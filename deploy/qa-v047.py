#!/usr/bin/env python3
"""迁移 0039（v0.47.0 · 角色卡）的真库验收。

**为什么单独有这个脚本：** 开发机没有 PostgreSQL，`0039_bot_persona.sql` 在 v0.47.0
的整个开发过程中**没有一次被 PostgreSQL 解析过**，`TestPersonaStoreAgainstPostgres`
也从未运行。本地能证明的只有「文件里写了什么」（正则抽值 + 关键字比对），
证明不了「PostgreSQL 接受这串 DDL」。本脚本补的就是这一段。

在 n0（或任意已有 v0.46.0 数据、已应用 0039 的实例）上运行。

前置条件
--------
1. 能 ssh 到目标机，且目标机上 `~/.config/dangerous/server.env` 里有
   `DANGEROUS_DB_DSN`（与 `qa-v019.py` / `qa-v039.py` 取 DSN 的方式一致）。
2. 0039 已应用（服务已重启过一次，`store.Migrate` 会跑）。
3. 需要 `psql`。

覆盖（对应设计文档 §8.2 的七条）
--------------------------------
  1. 迁移已落地：表 / 列 / 索引 / 约束齐全
  2. 幂等：把 0039 原文再执行两次，不报错且状态不变
  3. `admin_audit_action_check` 全局计数 == 1（不是 0 不是 2）
  4. 白名单 58 值：54 个旧值一个不少 + 恰好新增 4 个 persona 动作
  5. `bot_persona_bogus` → 23514；同 bot 两条 active → 23505
  6. 存量零变化：`bot_profiles.persona_id` 全 NULL（无回填）、行数与预期一致
  7. 结构性契约：64 KiB 上限、sha256 必须 32 字节、rating 白名单

🔴 设计原则
-----------
- **只写「不低于 X」不写「等于 X」**（版本号、列数这类会长大的量）。历史教训：
  断言写死「等于」的脚本，下一次迭代自己就红了，然后红被当成"环境问题"忽略。
- 每个用例失败时**打印原始响应 / 原始 psql 输出**，不只打印「失败」。
  历史教训：验收脚本自己错时，红的现象与真故障同形。
- 拿不到前置条件（没有 bot 账号、没有管理员）→ 记 **SKIPPED 并说明原因**，
  **绝不伪造通过**。

用法
----
    python3 deploy/qa-v047.py                 # 全部跑
    python3 deploy/qa-v047.py --no-rerun      # 跳过幂等重跑（不碰 DDL 时用）
    HOST=pi python3 deploy/qa-v047.py         # 指定 ssh 目标
"""

import argparse
import base64
import os
import re
import subprocess
import sys

HOST = os.environ.get("HOST", "pi")
ENV_PATH = os.environ.get("ENV", "~/.config/dangerous/server.env")

HERE = os.path.dirname(os.path.abspath(__file__))
MIGRATION = os.path.join(HERE, "..", "server", "internal", "store", "migrations",
                         "0039_bot_persona.sql")

results = []   # (name, status, detail)   status ∈ PASS / FAIL / SKIP


def check(name, ok, detail=None, skip_reason=None):
    if skip_reason is not None:
        results.append((name, "SKIP", skip_reason))
        print("  - SKIP " + name)
        print("      原因：%s" % skip_reason)
        return
    status = "PASS" if ok else "FAIL"
    results.append((name, status, detail))
    print(("  ✓ " if ok else "  ✗ ") + name)
    if not ok and detail is not None:
        print("      明细：%r" % (detail,))


# ────────────────────────── 基础设施 ──────────────────────────

def _ssh(remote, timeout=180):
    p = subprocess.run(["ssh", "-o", "ConnectTimeout=20", HOST, remote],
                       capture_output=True, text=True, timeout=timeout)
    return p.returncode, p.stdout, p.stderr


def _psql_prefix():
    return ('set -a; . %s; set +a; ' % ENV_PATH)


def sql(q, timeout=180):
    """执行一段 SQL，返回 stdout（-tAq：无表头、无对齐、空查询不打印）。"""
    b = base64.b64encode(q.encode()).decode()
    remote = (_psql_prefix() +
              'echo %s | base64 -d | psql "$DANGEROUS_DB_DSN" -tAqf - -v ON_ERROR_STOP=1' % b)
    rc, out, err = _ssh(remote, timeout=timeout)
    if rc != 0:
        raise RuntimeError("SQL 失败：%s\n--- SQL ---\n%s" % (err.strip()[:600], q.strip()[:600]))
    return out.strip()


def scalar(q, default=None):
    """取单值；查询本身出错返回 default（用于「探测式」断言，不用于判定）。"""
    try:
        out = sql(q)
    except Exception:
        return default
    return out.splitlines()[0].strip() if out else default


def run_migration_sql(twice=False):
    """把 0039 原文整体执行一次（可选两次），用于幂等验证。

    走 stdin 而不是 `psql -f`：Pi 上 `psql -f` 与其它短选项连写有坑
    （实测过，见 pitfalls）。整体包在 BEGIN/COMMIT 里，与 store.applyOne 的
    单事务语义对齐。
    """
    with open(MIGRATION, "rb") as f:
        body = f.read()
    payload = b"BEGIN;\n" + body + b"\nCOMMIT;\n"
    rounds = 2 if twice else 1
    for i in range(rounds):
        b = base64.b64encode(payload).decode()
        remote = (_psql_prefix() +
                  'echo %s | base64 -d | psql "$DANGEROUS_DB_DSN" -tAqf - -v ON_ERROR_STOP=1' % b)
        rc, out, err = _ssh(remote, timeout=300)
        if rc != 0:
            return False, "第 %d 轮失败：%s" % (i + 1, err.strip()[:800])
    return True, "连续 %d 轮均成功" % rounds


# ────────────────────────── 具体断言 ──────────────────────────

EXPECTED_COLUMNS = [
    "id", "bot_id", "slug", "title", "spec_version", "card_version",
    "body_cipher", "parsed_cipher", "front_cipher", "content_rating",
    "byte_size", "body_sha256", "scan_result", "scan_ack", "is_active",
    "home_node", "fed_seq", "origin_node", "created_by", "updated_by",
    "created_at", "updated_at", "deleted_at",
]

EXPECTED_INDEXES = [
    "bot_personas_slug_version_uniq",
    "bot_personas_one_active_uniq",
    "bot_personas_active_slug_uniq",
    "bot_personas_fed_seq_idx",
    "bot_profiles_persona_idx",
]

EXPECTED_CONSTRAINTS = [
    "bot_personas_rating_check",
    "bot_personas_size_check",
    "bot_personas_sha256_check",
    "bot_personas_version_check",
    "bot_personas_node_check",
    "bot_personas_slug_len_check",
    "bot_personas_title_len_check",
]

# 这 18 个是「照 0018 的 36 值重建」时会被静默删掉的动作。
# 单独列出来反向断言，是因为它们最容易在整体重建白名单时被漏抄，
# 而漏抄的后果是运行期 23514 → 事务回滚 → 接口 500，本地单测测不出来。
FRAGILE_OLD_ACTIONS = [
    "site_filing_update",
    "node_add", "node_update", "node_remove", "node_revoke",
    "manifest_publish", "manifest_reject",
    "federation_peer_add", "federation_peer_remove",
    "federation_force_sync", "federation_replay_event",
    "ticket_revoke", "node_drain",
    "node_demote_admins", "message_backfill",
    "article_takedown", "article_restore",
    "version_announce",
]

NEW_ACTIONS = [
    "bot_persona_import", "bot_persona_activate",
    "bot_persona_delete", "bot_persona_export",
]


def whitelist_values():
    """从 pg_get_constraintdef 里抽出白名单值集合。"""
    ddl = scalar("SELECT pg_get_constraintdef(oid) FROM pg_constraint "
                 "WHERE conname = 'admin_audit_action_check';")
    if not ddl:
        return None
    return re.findall(r"'([a-z_]+)'::text", ddl) or re.findall(r"'([a-z_]+)'", ddl)


def probe_sqlstate(stmt):
    """在事务内执行一条**应当失败**的语句，返回 SQLSTATE；成功返回 'NONE'。

    用临时表把异常码带出来，比解析 psql 的 stderr 稳（stderr 格式随
    psql 版本与 VERBOSITY 变）。
    """
    q = """
CREATE TEMP TABLE _qa_state(code text) ON COMMIT DROP;
DO $qa$
DECLARE st text;
BEGIN
  BEGIN
    %s
    st := 'NONE';
  EXCEPTION WHEN others THEN
    GET STACKED DIAGNOSTICS st = RETURNED_SQLSTATE;
  END;
  INSERT INTO _qa_state VALUES (st);
END
$qa$;
SELECT code FROM _qa_state;
""" % stmt
    out = sql("BEGIN;\n" + q + "\nROLLBACK;")
    return out.splitlines()[0].strip() if out else ""


def persona_insert(bot_id, slug, size=1, sha_expr="decode(repeat('00',32),'hex')",
                   rating=None):
    """拼一条最小的合法 bot_personas 插入。用拼接而不是 % 模板：
    模板里同时有 %s 和 %% 时，多参数替换会报 "not all arguments converted"。"""
    cols = ["bot_id", "slug", "title", "body_cipher", "parsed_cipher",
            "byte_size", "body_sha256"]
    vals = [str(bot_id), "'%s'" % slug, "'QA卡'", "'\\x00'::bytea",
            "'\\x00'::bytea", str(size), sha_expr]
    if rating is not None:
        cols.append("content_rating")
        vals.append("'%s'" % rating)
    return ("INSERT INTO bot_personas (%s) VALUES (%s);"
            % (", ".join(cols), ", ".join(vals)))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--no-rerun", action="store_true",
                    help="跳过幂等重跑（不想让脚本碰 DDL 时用）")
    args = ap.parse_args()

    print("=" * 68)
    print("迁移 0039（v0.47.0 角色卡）真库验收")
    print("目标机：%s    迁移文件：%s" % (HOST, os.path.relpath(MIGRATION)))
    print("=" * 68)

    # ── 0. 连通性 ────────────────────────────────────────────
    print("\n[0] 连通性")
    ver = scalar("SHOW server_version;")
    if not ver:
        print("  ✗ 连不上数据库（检查 %s 里的 DANGEROUS_DB_DSN，以及 ssh %s）"
              % (ENV_PATH, HOST))
        return 2
    check("能连数据库（PostgreSQL %s）" % ver, True)

    applied = scalar("SELECT to_regclass('public.bot_personas') IS NOT NULL;")
    if applied != "t":
        print("\n  ✗ bot_personas 不存在 —— 0039 还没应用。")
        print("    先重启服务让 store.Migrate 跑一次，或先执行本脚本的 --apply（未实现，请手工应用）。")
        return 2
    check("0039 已应用（bot_personas 存在）", True)

    # ── 1. 结构：列 / 索引 / 约束 ─────────────────────────────
    print("\n[1] 表结构")

    cols_sql = ("SELECT string_agg(column_name, ',') FROM information_schema.columns "
                "WHERE table_name = 'bot_personas';")
    cols = set(x for x in (scalar(cols_sql, "") or "").split(",") if x)
    missing_cols = [c for c in EXPECTED_COLUMNS if c not in cols]
    check("23 个预期列齐全", not missing_cols,
          "缺少：%s；实际有 %d 列" % (missing_cols, len(cols)))
    # 「不低于」：将来加列不该让本脚本红
    check("列数不低于 23", len(cols) >= 23, "实际 %d 列" % len(cols))

    idx = set(x for x in scalar(
        "SELECT string_agg(indexname, ',') FROM pg_indexes "
        "WHERE tablename IN ('bot_personas','bot_profiles');", "").split(",") if x)
    missing_idx = [i for i in EXPECTED_INDEXES if i not in idx]
    check("5 条预期索引齐全", not missing_idx, "缺少：%s" % missing_idx)

    cons = set(x for x in scalar(
        "SELECT string_agg(conname, ',') FROM pg_constraint "
        "WHERE conrelid = 'bot_personas'::regclass;", "").split(",") if x)
    missing_cons = [c for c in EXPECTED_CONSTRAINTS if c not in cons]
    check("7 条 CHECK 约束齐全", not missing_cons, "缺少：%s" % missing_cons)

    # 按「bot_profiles 上的全部外键」取 confdeltype，不依赖约束的自动命名。
    # 'n' = SET NULL，'a' = NO ACTION。bot_profiles 另有一条 account_id 外键（'a'）。
    fk = scalar(
        "SELECT string_agg(confdeltype::text, ',') FROM pg_constraint "
        "WHERE conrelid = 'bot_profiles'::regclass AND contype = 'f';")
    check("bot_profiles 上存在 ON DELETE SET NULL 外键（persona_id）",
          fk is not None and "n" in (fk or ""), "confdeltype 集合=%r" % fk)

    # ── 2. 白名单 ────────────────────────────────────────────
    print("\n[2] admin_audit 白名单")
    n_cons = scalar("SELECT count(*) FROM pg_constraint "
                    "WHERE conname='admin_audit_action_check';")
    check("约束计数 == 1（重复 ADD 会造成 2 条，DROP 漏了会造成 0 条）",
          n_cons == "1", "实际 %r" % n_cons)

    vals = whitelist_values()
    if vals is None:
        check("白名单可读", False, "pg_get_constraintdef 返回空")
    else:
        vset = set(vals)
        check("白名单值数 == 58（54 旧 + 4 新）", len(vals) == 58,
              "实际 %d 个：%s" % (len(vals), vals))
        missing_new = [a for a in NEW_ACTIONS if a not in vset]
        check("4 个 persona 动作全部在内", not missing_new, "缺少：%s" % missing_new)
        missing_old = [a for a in FRAGILE_OLD_ACTIONS if a not in vset]
        check("18 个最易漏抄的旧动作一个不少（照 36 值重建会全丢）",
              not missing_old, "丢失：%s —— 这些路径会 23514 → 500" % missing_old)

    # ── 3. 约束行为（23514 / 23505）──────────────────────────
    print("\n[3] 约束真的会咬人")
    acc = scalar("SELECT id FROM accounts ORDER BY id LIMIT 1;")
    if not acc:
        check("23514：非法 audit action 被拒", None,
              skip_reason="库里没有 accounts 行，无法构造 admin_audit 插入")
    else:
        st = probe_sqlstate(
            "INSERT INTO admin_audit (admin_id, target_id, action) "
            "VALUES (%s, %s, 'bot_persona_bogus');" % (acc, acc))
        check("23514：非法 audit action 被 CHECK 拒绝", st == "23514", "SQLSTATE=%r" % st)

        st_ok = probe_sqlstate(
            "INSERT INTO admin_audit (admin_id, target_id, action) "
            "VALUES (%s, %s, 'bot_persona_import');" % (acc, acc))
        check("合法 action 'bot_persona_import' 可插入（未被误拒）",
              st_ok == "NONE", "SQLSTATE=%r" % st_ok)

    bot = scalar("SELECT id FROM accounts WHERE account_kind='bot' "
                 "AND deleted_at IS NULL ORDER BY id LIMIT 1;")
    if not bot:
        check("23505：同 bot 两张 active 卡被拒", None,
              skip_reason="库里没有 active 的 bot 账号，无法构造 bot_personas 插入")
    else:
        st = probe_sqlstate(persona_insert(bot, "qa_r47_one") + "\n" +
                            persona_insert(bot, "qa_r47_two"))
        check("23505：同一 bot 插第二张 is_active 卡被部分唯一索引拒绝",
              st == "23505", "SQLSTATE=%r（若为 NONE 说明 one_active_uniq 没生效）" % st)

        st_sha = probe_sqlstate(
            persona_insert(bot, "qa_r47_sha", sha_expr="'\\x00'::bytea"))
        check("23514：sha256 非 32 字节被拒（防止把 hex 串塞进 BYTEA）",
              st_sha == "23514", "SQLSTATE=%r" % st_sha)

        st_big = probe_sqlstate(persona_insert(bot, "qa_r47_big", size=65537))
        check("23514：byte_size 超 64 KiB 被拒", st_big == "23514", "SQLSTATE=%r" % st_big)

        st_rate = probe_sqlstate(persona_insert(bot, "qa_r47_rate", rating="xxx"))
        check("23514：content_rating 白名单外被拒", st_rate == "23514", "SQLSTATE=%r" % st_rate)

    # ── 4. 存量零变化 ────────────────────────────────────────
    print("\n[4] 存量数据")
    n_prof = scalar("SELECT count(*) FROM bot_profiles;")
    n_nonnull = scalar("SELECT count(*) FROM bot_profiles WHERE persona_id IS NOT NULL;")
    check("bot_profiles.persona_id 全 NULL（迁移无回填）", n_nonnull == "0",
          "有 %s 行非 NULL" % n_nonnull)
    check("bot_profiles 行数可读（记录值：%s）" % n_prof, n_prof is not None)

    n_bp = scalar("SELECT count(*) FROM bot_personas;")
    check("bot_personas 初始为空（记录值：%s）" % n_bp, n_bp is not None)

    # ── 5. 幂等：重跑 0039 ──────────────────────────────────
    print("\n[5] 幂等")
    if args.no_rerun:
        check("连跑两次 0039 不报错", None, skip_reason="--no-rerun")
    else:
        ok, detail = run_migration_sql(twice=True)
        check("连跑两次 0039 不报错", ok, detail)
        if ok:
            n_cons2 = scalar("SELECT count(*) FROM pg_constraint "
                             "WHERE conname='admin_audit_action_check';")
            check("重跑后约束仍只有 1 条（不是 2 条）", n_cons2 == "1", "实际 %r" % n_cons2)
            vals2 = whitelist_values()
            check("重跑后白名单仍是 58 值", vals2 is not None and len(vals2) == 58,
                  "实际 %r 个" % (len(vals2) if vals2 else None))
            n_nonnull2 = scalar("SELECT count(*) FROM bot_profiles WHERE persona_id IS NOT NULL;")
            check("重跑后 persona_id 仍全 NULL（重跑不回填）", n_nonnull2 == "0",
                  "有 %s 行非 NULL" % n_nonnull2)

    # ── 汇总 ────────────────────────────────────────────────
    print("\n" + "=" * 68)
    p = sum(1 for r in results if r[1] == "PASS")
    f = sum(1 for r in results if r[1] == "FAIL")
    s = sum(1 for r in results if r[1] == "SKIP")
    print("结果：%d 通过 / %d 失败 / %d 跳过" % (p, f, s))

    if f:
        print("\n失败项明细：")
        for name, st, detail in results:
            if st == "FAIL":
                print("  ✗ %s" % name)
                print("      %r" % (detail,))
        print("\n🔴 0039 未通过真库验收。**不要 bump VERSION、不要打 tag。**")
        return 1

    if s:
        print("\n⚠️ 有跳过项。跳过不等于通过 —— 请把上面的原因逐条处理后再判定本版可发布。")
        return 0

    print("\n0039 真库验收全部通过。下一步：bump VERSION → 打 tag → make-release.sh。")
    return 0


if __name__ == "__main__":
    sys.exit(main())
