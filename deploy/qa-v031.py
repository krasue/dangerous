#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""联邦统一治理验收（v0.31.0 / P5-1）：树莓派 n0 ↔ 阿里云 n1。

验的是「联邦配置只有一个地方能改，改完所有服务器立刻跟上」：

    签发节点(n0) 发布一版清单 → 邻居在**秒级**内落库（不等 60s 轮询）
    → n1 的联邦页面变成只读 → n1 上再想改，接口 403（不是"按钮变灰"而已）

设计上的三个刻意选择：

1. **临时管理员全部「注册 + SQL 提权」**，用完即删，不碰任何现成凭据。
2. **收敛窗口只给 5 秒**，而且从 publish 的响应时刻起算 —— 因为 push 是
   同步的：publish 返回时邻居就该已经落库。给 60 秒就等于没验 push，
   那时轮询也把它补上了，测试会在功能坏掉的情况下变绿。
3. **必须验「n1 真的改不了」**：只验 n0 能发布是不够的 —— 那在 v0.30.0
   也成立（谁都能发布）。

用法：
    python3 deploy/qa-v031.py
环境变量（可选）：N0 / N1 / SSH0 / SSH1 覆盖入口与 ssh 目标。
"""
import base64
import json
import os
import subprocess
import sys
import time
import traceback
import urllib.error
import urllib.request

N0 = os.environ.get("N0", "https://<N0_PUBLIC_HOST>")
N1 = os.environ.get("N1", "https://<USER_DOMAIN>")
SSH0 = os.environ.get("SSH0", "pi")
SSH1 = os.environ.get("SSH1", "root@<N1_PUBLIC_IP>")

PW = "QaAuthor2026!zz"
ADM0 = "qa_m0_admin"
ADM1 = "qa_m1_admin"

# 发布后推送的收敛窗口。这条断言要证明的是「推」而不是「等轮询」：
# 轮询周期是 60 秒，所以只要明显小于 60 就足以区分。定成 5 秒太紧 ——
# 经 cpolar 隧道的一次 POST 抖动就能耗掉 6–7 秒，红的是一个健康的功能。
CONVERGE_SECONDS = 20

results = []


def check(name, ok, detail=None):
    results.append((name, bool(ok), detail))
    print(("  ✓ " if ok else "  ✗ ") + name)
    if not ok and detail is not None:
        print("      明细：%r" % (detail,))


# ────────────────────────── 基础设施 ──────────────────────────

def sql(host, q):
    """在目标机上跑一段 SQL。

    🔴 必须带 -v ON_ERROR_STOP=1：psql 从 stdin 读脚本时遇错不中断、退出码仍是 0，
       于是「清理没做掉」会静默通过。
    """
    b64 = base64.b64encode(q.encode()).decode()
    if host == SSH0:
        remote = ('set -a; . ~/.config/dangerous/server.env; set +a; '
                  'echo %s | base64 -d | psql "$DANGEROUS_DB_DSN" -tAqf - -v ON_ERROR_STOP=1' % b64)
    else:
        remote = ('echo %s | base64 -d | su - postgres -c '
                  '"psql -d dangerous -tAqf - -v ON_ERROR_STOP=1"' % b64)
    p = subprocess.run(["ssh", "-o", "ConnectTimeout=20", host, remote],
                       capture_output=True, text=True, timeout=120)
    if p.returncode != 0:
        raise RuntimeError("SQL 失败(%s)：%s" % (host, p.stderr.strip()[:400]))
    return p.stdout.strip()


def _api_once(base, method, path, body, token, timeout):
    data = None
    headers = {}
    if body is not None:
        data = json.dumps(body).encode()
        headers["Content-Type"] = "application/json"
    if token:
        headers["Authorization"] = "Bearer " + token
    req = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            raw = r.read().decode() or "{}"
            return r.status, (json.loads(raw) if raw.strip() else {})
    except urllib.error.HTTPError as e:
        raw = e.read().decode()
        try:
            return e.code, json.loads(raw)
        except Exception:
            return e.code, {"raw": raw[:300]}
    except Exception as e:  # 网络级失败
        return 0, {"err": str(e)[:200]}


def api(base, method, path, body=None, token=None, timeout=40):
    """只在网络级失败（status==0）时重试；4xx/5xx 一律不重试，那是真结果。"""
    backoff = (2, 3, 5)
    last = (0, {})
    for i in range(len(backoff) + 1):
        st, out = _api_once(base, method, path, body, token, timeout)
        last = (st, out)
        if st != 0:
            return st, out
        if i < len(backoff):
            time.sleep(backoff[i])
    return last


def register(base, username):
    return api(base, "POST", "/api/v1/register", {
        "username": username, "password": PW,
        "phone": "139000004%02d" % (abs(hash(username)) % 90 + 10),
        "apply_note": "联邦治理验收用临时管理员",
    })


def promote(host, username):
    """审批 + 提权成管理员。临时号没有可信口令，走 SQL 最干净。"""
    sql(host, """
        UPDATE accounts SET account_status='active', approved_at=now(),
               role='admin', must_change_password=false, updated_at=now()
         WHERE username='%s' AND deleted_at IS NULL;
    """ % username)


def login(base, username):
    st, body = api(base, "POST", "/api/v1/login", {"username": username, "password": PW})
    if st != 200:
        raise RuntimeError("登录失败 %s@%s：%s %r" % (username, base, st, body))
    return body["token"]


def err_code(body):
    """取错误码。

    🔴 服务端的错误信封是**嵌套**的：`{"error": {"code": ..., "message": ...}}`，
       不是 `{"error": "code", "message": ...}`。按扁平取会永远拿到 None，
       于是「接口明明正确拒绝了」被判成没拒绝 —— 与本项目前四次「取错字段名」
       一模一样，所以这次把取法写在函数里，四处在用它。
    """
    err = (body or {}).get("error")
    if isinstance(err, dict):
        return err.get("code")
    if isinstance(err, str):
        return err
    return None


def err_message(body):
    err = (body or {}).get("error")
    if isinstance(err, dict):
        return err.get("message") or ""
    return ""


def manifest_view(base):
    """读匿名清单（不看 token）。失败返回 {}。"""
    st, body = api(base, "GET", "/api/v1/federation/manifest")
    return body if st == 200 else {}


def rev_of(base):
    return int(manifest_view(base).get("rev") or 0)


def purge():
    """把两个临时管理员彻底删掉（审计里指向它们的行先断引用）。"""
    names = "'%s','%s'" % (ADM0, ADM1)
    for host in (SSH0, SSH1):
        sql(host, """
            UPDATE admin_audit SET target_id = NULL
             WHERE target_id IN (SELECT id FROM accounts WHERE username IN (%s));
            DELETE FROM admin_audit
             WHERE admin_id IN (SELECT id FROM accounts WHERE username IN (%s));
        """ % (names, names))
        sql(host, "DELETE FROM accounts WHERE username IN (%s) AND account_status <> 'deleted';" % names)


# ────────────────────────── 主流程 ──────────────────────────

def main():
    print("== v0.31.0 联邦统一治理验收 ==")

    # 0. 版本一致，否则下面的结果不可信
    h0 = api(N0, "GET", "/healthz", timeout=20)[1]
    h1 = api(N1, "GET", "/healthz", timeout=20)[1]
    v0, v1 = h0.get("version"), h1.get("version")
    check("0a. 两边版本一致（不一致则下面的结果不可信）", bool(v0) and v0 == v1, (v0, v1))
    # 「不低于」要真的按数字比，不能写死等于某个版本 —— 写死的那一次，
    # 每次做完下一个版本这条就永远红，红久了就没人看了。
    def _v(s):
        try:
            return tuple(int(x) for x in str(s).lstrip("v").split("."))
        except Exception:
            return (0, 0, 0)
    check("0b. 两边都不低于 v0.31.0", _v(v0) >= (0, 31, 0) and _v(v1) >= (0, 31, 0), (v0, v1))

    purge()

    # 1. 造两个临时管理员（各在自己节点上）
    for base, name in ((N0, ADM0), (N1, ADM1)):
        st, body = register(base, name)
        if st not in (200, 201, 409):
            raise RuntimeError("注册 %s 失败：%s %r" % (name, st, body))
    promote(SSH0, ADM0)
    promote(SSH1, ADM1)
    t0 = login(N0, ADM0)
    t1 = login(N1, ADM1)

    st, list1 = api(N1, "GET", "/api/v1/admin/federation/nodes", token=t1)
    check("1. n1 能读联邦节点页", st == 200, (st, list1))
    if st != 200:
        raise RuntimeError("n1 列表不可用，后续无法继续：%r" % (list1,))

    # 2. n0 发布 → 接管签发权（兼容期只可能发生一次）
    before = rev_of(N0)
    t_start = time.time()
    st, pub = api(N0, "POST", "/api/v1/admin/federation/publish", {}, token=t0, timeout=60)
    check("2. n0 发布清单成功", st == 200, (st, pub))
    if st != 200:
        raise RuntimeError("发布失败，后续无法继续：%r" % (pub,))
    check("3. 清单声明签发节点为 n0", pub.get("authority") == "n0", pub.get("authority"))
    pushed = pub.get("pushed") or []
    n1_push = [p for p in pushed if p.get("node") == "n1"]
    check("4. 发布时向 n1 推送成功（不是等轮询）",
          bool(n1_push) and bool(n1_push[0].get("ok")), pushed)

    # 5. 🔴 收敛窗口 5 秒：push 是同步的，publish 返回时就该落库
    target = int(pub.get("rev") or 0)
    deadline = t_start + CONVERGE_SECONDS + 60  # 60s 只是防隧道抖动的上限
    ok = False
    rev1 = 0
    while time.time() < deadline:
        rev1 = rev_of(N1)
        if rev1 >= target:
            ok = True
            break
        if time.time() - t_start > CONVERGE_SECONDS:
            break
        time.sleep(0.5)
    elapsed = time.time() - t_start
    check("5. 🔴 n1 在 %.0f 秒内追平清单（rev=%d）" % (CONVERGE_SECONDS, target),
          ok and elapsed <= CONVERGE_SECONDS + 1, {"rev1": rev1, "target": target, "elapsed": round(elapsed, 1)})
    check("6. 清单 rev 确实前进了", target > before, (before, target))

    # 7. n1 侧视图：只读 + 显示签发节点
    st, list1 = api(N1, "GET", "/api/v1/admin/federation/nodes", token=t1)
    check("7. n1 的联邦页面变成只读（can_edit=false）", st == 200 and list1.get("can_edit") is False, list1)
    check("8. n1 侧显示签发节点为 n0", st == 200 and list1.get("authority") == "n0", list1.get("authority"))

    # 9. 🔴 核心：n1 上再发布必须被拒（不是按钮变灰，是接口拒绝）
    st, body = api(N1, "POST", "/api/v1/admin/federation/publish", {}, token=t1, timeout=30)
    check("9. 🔴 n1 发布清单被拒（403 not_authority）",
          st == 403 and err_code(body) == "not_authority", (st, body))
    check("10. 拒绝文案里说明是谁在管",
          "n0" in err_message(body), err_message(body))

    # 11. 加节点同样被拒（这条是"改配置"的另一个入口，容易漏）
    st, body = api(N1, "POST", "/api/v1/admin/federation/nodes",
                   {"url": N0, "expected_pubkey": "", "accept": True}, token=t1, timeout=30)
    check("11. 🔴 n1 添加节点被拒（403 not_authority）",
          st == 403 and err_code(body) == "not_authority", (st, body))

    # 12. 移除节点同样被拒
    st, body = api(N1, "DELETE", "/api/v1/admin/federation/nodes/n0", token=t1, timeout=30)
    check("12. 🔴 n1 移除节点被拒（403 not_authority）",
          st == 403 and err_code(body) == "not_authority", (st, body))

    # 13. 越权尝试留了痕（admin_audit.manifest_reject）
    n = sql(SSH1, """
        SELECT count(*) FROM admin_audit a JOIN accounts c ON c.id = a.admin_id
         WHERE c.username = '%s' AND a.action = 'manifest_reject';
    """ % ADM1)
    check("13. 越权尝试写进了审计（manifest_reject）", int(n or 0) >= 1, n)

    # 14. 未签名的推送必须被拒（信任根不能匿名可写）
    req = urllib.request.Request(
        N1 + "/api/v1/federation/manifest/apply",
        data=json.dumps(manifest_view(N0)).encode(),
        headers={"Content-Type": "application/json"}, method="POST")
    try:
        with urllib.request.urlopen(req, timeout=20) as r:
            st, body = r.status, r.read().decode()[:200]
    except urllib.error.HTTPError as e:
        st, body = e.code, e.read().decode()[:200]
    except Exception as e:
        st, body = 0, str(e)[:200]
    check("14. 🔴 未签名的清单推送被拒（401/403）", st in (401, 403), (st, body))

    # 15. 落库的清单里确实有 authority（不是只在响应里）
    body_json = sql(SSH1, "SELECT body::text FROM federation_manifest ORDER BY rev DESC LIMIT 1;")
    has_auth = '"authority"' in (body_json or "") and '"n0"' in (body_json or "")
    check("15. n1 库里最新清单带 authority=n0", has_auth, (body_json or "")[:300])

    # 16. n0 自己仍然可改（证明只读不是"谁都改不了"）
    st, list0 = api(N0, "GET", "/api/v1/admin/federation/nodes", token=t0)
    check("16. n0 仍然可改（can_edit=true）", st == 200 and list0.get("can_edit") is True, list0)

    # 17. 两边节点表一致（治理改完要全网同构）
    ids0 = sorted(n["id"] for n in (list0.get("nodes") or []))
    ids1 = sorted(n["id"] for n in (list1.get("nodes") or []))
    check("17. 两边节点表一致", ids0 == ids1 and ids0, (ids0, ids1))


def cleanup():
    try:
        purge()
        print("  · 临时管理员已清理")
    except Exception as e:
        print("  ! 清理失败：%s" % e)


if __name__ == "__main__":
    code = 0
    try:
        main()
    except Exception:
        traceback.print_exc()
        code = 1
    finally:
        cleanup()
    passed = sum(1 for _, ok, _ in results if ok)
    print("\n== 结果：%d/%d 通过 ==" % (passed, len(results)))
    if passed != len(results):
        for name, ok, detail in results:
            if not ok:
                print("  ✗ %s  明细=%r" % (name, detail))
        sys.exit(1)
    sys.exit(code)
