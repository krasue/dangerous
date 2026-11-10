#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""朋友圈跨节点复制（v0.35.0 / P5-4 收尾）双节点验收：树莓派 n0 ↔ 阿里云 n1。

验的是用户那句话的最后一块：「一台服务器挂掉，资料一个字都不能丢」。
v0.34.0 已经把私聊、头像、封面、图片字节做到全网各存一份，唯独朋友圈
四张表一条都不过去。这个脚本钉的就是那四张表。

与 qa-v034.py 的三个差别，值得单独说：

  1. **判据优先看"人"**。库里有一行，不等于用户换台机器能看见。
     alice 在 n0 发的动态，必须能在 n1 登录后用 n1 的接口读到正文，
     连 bob 的评论也要一起读到 —— 这才是「感觉不到登录的是两个服务器」。
  2. **取消赞必须传播**。旧实现 `DELETE FROM moment_likes` 是硬删，
     被删的行永远不会出现在任何一页增量里，n1 会一直显示那个赞。
     这里同时验「赞」和「取消赞」两条。
  3. **删除必须传播**。动态软删后 n1 的副本要 deleted_at 非空，
     而且不能因为一次重拉又"复活"。

用法：python3 deploy/qa-v035.py
环境变量（可选）：N0 / N1 / SSH0 / SSH1。
"""
import base64
import hashlib
import json
import os
import struct
import subprocess
import sys
import time
import traceback
import urllib.error
import urllib.request
import zlib

N0 = os.environ.get("N0", "https://<N0_PUBLIC_HOST>")
N1 = os.environ.get("N1", "https://<USER_DOMAIN>")
SSH0 = os.environ.get("SSH0", "pi")
SSH1 = os.environ.get("SSH1", "root@<N1_PUBLIC_IP>")

PW = "QaMoments2026!zz"
# 每轮全新账号名：固定名字会撞上「上一轮的对象文件还在磁盘、purge() 只删库行」
# 这种跨轮残留（v0.34.1 花了一整轮才定位到）。
SUFFIX = "%d" % (int(time.time()) % 100000)
ALICE = "qa_r5_alice_" + SUFFIX
BOB = "qa_r5_bob_" + SUFFIX

MARK = "QaMomentsFed%d" % (int(time.time()) % 100000)
CMARK = "QaMomentsCmt%d" % (int(time.time()) % 100000)

results = []


def check(name, ok, detail=None):
    results.append((name, bool(ok), detail))
    print(("  ✓ " if ok else "  ✗ ") + name)
    if not ok and detail is not None:
        print("      明细：%r" % (detail,))


# ────────────────────────── 基础设施 ──────────────────────────

def sql(host, q):
    b64 = base64.b64encode(q.encode()).decode()
    if host == SSH0:
        remote = ('set -a; . ~/.config/dangerous/server.env; set +a; '
                  'echo %s | base64 -d | psql "$DANGEROUS_DB_DSN" -tAqf - -v ON_ERROR_STOP=1' % b64)
    else:
        remote = ('echo %s | base64 -d | su - postgres -c '
                  '"psql -d dangerous -tAqf - -v ON_ERROR_STOP=1"' % b64)
    p = subprocess.run(["ssh", "-o", "ConnectTimeout=20", host, remote],
                       capture_output=True, text=True, timeout=180)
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
            raw = r.read() or b"{}"
            return r.status, json.loads(raw)
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}")
        except Exception:
            return e.code, {"raw": raw[:300].decode("utf-8", "ignore")}
    except Exception as e:
        return 0, {"err": str(e)[:200]}


def api(base, method, path, body=None, token=None, timeout=60):
    """带重试的 JSON 调用。

    cpolar 隧道偶发 `UNEXPECTED_EOF`，恢复时间从几秒到几十秒不等，
    所以退避要跟着次数长 —— 4 次 × 2 秒（共 10 秒）在真机上不够，
    v0.35.3 验收时一次抖动就把「注册 bob」这一步打成失败（alice 已过）。
    """
    last = (0, {})
    for i in range(6):
        st, out = _api_once(base, method, path, body, token, timeout)
        last = (st, out)
        if st != 0:
            return st, out
        if i < 5:
            time.sleep(3 + i * 3)
    return last


def raw_get(base, path, token, timeout=120):
    """取二进制并返回 (状态码, 字节)。失败必须回 (0, b"")，绝不把异常字符串当字节。"""
    last = (0, b"")
    for i in range(4):
        req = urllib.request.Request(base + path, method="GET")
        req.add_header("Authorization", "Bearer " + token)
        try:
            with urllib.request.urlopen(req, timeout=timeout) as r:
                return r.status, r.read()
        except urllib.error.HTTPError as e:
            return e.code, e.read()
        except Exception:
            last = (0, b"")
            if i < 3:
                time.sleep(2 + i * 2)
    return last


def png_bytes(w, h, rgba):
    raw = (b"\x00" + bytes(rgba) * w) * h

    def chunk(tag, payload):
        return (struct.pack(">I", len(payload)) + tag + payload
                + struct.pack(">I", zlib.crc32(tag + payload) & 0xFFFFFFFF))

    ihdr = struct.pack(">IIBBBBB", w, h, 8, 6, 0, 0, 0)
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr)
            + chunk(b"IDAT", zlib.compress(raw, 9)) + chunk(b"IEND", b""))


def multipart(fields, data, filename):
    boundary = "----qa35" + os.urandom(8).hex()
    parts = []
    for k, v in fields.items():
        parts.append(("--%s\r\nContent-Disposition: form-data; name=\"%s\"\r\n\r\n%s\r\n"
                      % (boundary, k, v)).encode())
    parts.append(("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n"
                  "Content-Type: application/octet-stream\r\n\r\n" % (boundary, filename)).encode())
    parts.append(data)
    parts.append(("\r\n--%s--\r\n" % boundary).encode())
    return b"".join(parts), "multipart/form-data; boundary=" + boundary


def _upload_once(base, path, data, fields, token, filename="qa35.png"):
    body, ctype = multipart(fields, data, filename)
    req = urllib.request.Request(base + "/api/v1" + path, data=body, method="POST")
    req.add_header("Content-Type", ctype)
    req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=180) as resp:
            raw = resp.read()
            return resp.status, (json.loads(raw) if raw else {})
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}")
        except Exception:
            return e.code, {"raw": raw[:300].decode("utf-8", "ignore")}
    except Exception as e:
        return 0, {"err": str(e)[:200]}


def upload(base, path, data, fields, token, filename="qa35.png"):
    """multipart 上传，带重试 —— 一次隧道抖动不该让后面所有断言一起红。"""
    last = (0, {})
    for i in range(5):
        st, out = _upload_once(base, path, data, fields, token, filename)
        last = (st, out)
        if st != 0:
            return st, out
        if i < 4:
            time.sleep(3 + i * 2)
    return last


def register(base, username):
    return api(base, "POST", "/api/v1/register", {
        "username": username, "password": PW,
        "phone": "139000006%02d" % (abs(hash(username)) % 90 + 10),
        "apply_note": "朋友圈复制验收用临时号",
    })


def activate(host, username, role="user"):
    sql(host, """
        UPDATE accounts SET account_status='active', approved_at=now(),
               role='%s', must_change_password=false, updated_at=now()
         WHERE username='%s' AND deleted_at IS NULL;
    """ % (role, username))


def login(base, username):
    st, body = api(base, "POST", "/api/v1/login", {"username": username, "password": PW})
    if st != 200:
        raise RuntimeError("登录失败 %s@%s：%s %r" % (username, base, st, body))
    return body["token"]


def account_id(host, username):
    return sql(host, "SELECT id FROM accounts WHERE username='%s' AND deleted_at IS NULL;" % username)


def befriend(host, a, b):
    sql(host, """
        INSERT INTO friendships (owner_id, friend_id, status, created_at)
        SELECT %s::bigint, %s::bigint, 'active', now()
        WHERE NOT EXISTS (SELECT 1 FROM friendships
                           WHERE owner_id=%s::bigint AND friend_id=%s::bigint);
        INSERT INTO friendships (owner_id, friend_id, status, created_at)
        SELECT %s::bigint, %s::bigint, 'active', now()
        WHERE NOT EXISTS (SELECT 1 FROM friendships
                           WHERE owner_id=%s::bigint AND friend_id=%s::bigint);
    """ % (a, b, a, b, b, a, b, a))


def purge():
    like = "qa_r5_%"
    for host in (SSH0, SSH1):
        sql(host, """
            UPDATE admin_audit SET target_id = NULL
             WHERE target_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM admin_audit
             WHERE admin_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
        """ % {"l": like})
        # 顺序：评论 / 点赞 / 动态图片 / 动态 —— 都有外键指向 moments 与 accounts。
        sql(host, """
            DELETE FROM moment_comments
             WHERE author_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR moment_id IN (SELECT moment_id FROM moments
                                  WHERE author_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s'));
            DELETE FROM moment_likes
             WHERE account_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR moment_id IN (SELECT moment_id FROM moments
                                  WHERE author_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s'));
            DELETE FROM moment_images
             WHERE moment_id IN (SELECT moment_id FROM moments
                                  WHERE author_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s'));
            DELETE FROM moments
             WHERE author_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM avatars
             WHERE account_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM friendships
             WHERE owner_id  IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR friend_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM accounts WHERE username LIKE '%(l)s';
        """ % {"l": like})


def wait_for(fn, timeout=180, step=4):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        try:
            last = fn()
            if last:
                return True, last
        except Exception:
            pass
        time.sleep(step)
    return False, last


# ────────────────────────── 主流程 ──────────────────────────

def main():
    print("== v0.35.0 朋友圈跨节点复制验收 ==")
    h0 = api(N0, "GET", "/healthz", timeout=20)[1]
    h1 = api(N1, "GET", "/healthz", timeout=20)[1]
    v0, v1 = h0.get("version"), h1.get("version")

    def vtuple(s):
        try:
            return tuple(int(x) for x in str(s).lstrip("v").split("."))
        except Exception:
            return (0, 0, 0)

    check("0. 两边版本一致且不低于 v0.35.0",
          v0 == v1 and vtuple(v0) >= (0, 35, 0), (v0, v1))

    purge()

    for name in (ALICE, BOB):
        st, body = register(N0, name)
        if st not in (200, 201, 409):
            check("1. 注册 %s" % name, False, (st, body))
            return
    for name in (ALICE, BOB):
        activate(SSH0, name)

    ta = login(N0, ALICE)
    tb = login(N0, BOB)
    ida, idb = account_id(SSH0, ALICE), account_id(SSH0, BOB)
    befriend(SSH0, ida, idb)
    check("1. alice / bob 都在 n0 上（同机好友），好友关系已建",
          bool(ida) and bool(idb), (ida, idb))

    # 评论与点赞的外键指向 accounts，副本落地前对端必须已经有这两个人。
    def accounts_on_n1():
        v = sql(SSH1, "SELECT count(*) FROM accounts WHERE username IN "
                      "('%s','%s') AND deleted_at IS NULL AND account_status='active';" % (ALICE, BOB))
        return v if v == "2" else None

    ok, last = wait_for(accounts_on_n1, timeout=300, step=6)
    check("2. alice / bob 的账号目录副本已到 n1（评论与点赞的外键前提）", ok, last)

    # ── 3. 发一条带图动态（图片先上传，再引用 blob_id）──────────
    pic = png_bytes(48, 48, (40, 150, 120, 255))
    st, up = upload(N0, "/moments/images", pic, {}, ta, "qa35_moment.png")
    blob = up.get("blob_id") if isinstance(up, dict) else None
    check("3. alice 在 n0 上传朋友圈图片", st in (200, 201) and bool(blob), (st, up))

    st, made = api(N0, "POST", "/api/v1/moments", {
        "text": MARK + " 这条动态只在 n0 发过",
        "blob_ids": [blob] if blob else [],
        "visibility": "friends",
    }, token=ta)
    mid = made.get("moment_id") if isinstance(made, dict) else None
    check("4. alice 在 n0 发出动态（带 1 张图）",
          st in (200, 201) and bool(mid), (st, made))
    if not mid:
        return

    # ── 5. n1 上有动态副本 ───────────────────────────────
    def replica_row():
        v = sql(SSH1, "SELECT origin_node FROM moments WHERE moment_id='%s';" % mid)
        return v if v else None

    ok, last = wait_for(replica_row, timeout=240)
    check("5. 🔴 n1 的 moments 表里有这条动态的副本（来源节点 n0）", ok and last == "0", last)

    def images_row():
        v = sql(SSH1, "SELECT count(*) FROM moment_images WHERE moment_id='%s';" % mid)
        return v if v and v != "0" else None

    ok, last = wait_for(images_row, timeout=240)
    check("6. 🔴 n1 上这条动态的图片引用也到位（moment_images）", ok, last)

    if blob:
        def blob_local():
            v = sql(SSH1, "SELECT storage_path, coalesce(origin_node::text,'NULL') "
                          "FROM image_blobs WHERE blob_id='%s';" % blob)
            if not v:
                return None
            sp, origin = v.split("|")
            return v if sp and origin == "NULL" else None

        ok, last = wait_for(blob_local, timeout=300)
        check("7. 🔴 n1 上的朋友圈图片字节已落盘（storage_path 非空、origin_node 已清空）",
              ok, last)

    # ── 6. 用**人**验：alice 在 n1 登录读自己的动态 ────────────
    try:
        ta1 = login(N1, ALICE)
    except Exception as e:
        check("8. alice 能在 n1 登录", False, str(e)[:200])
        ta1 = None

    if ta1:
        check("8. alice 能在 n1 登录", True)

        def seen_on_n1():
            st, b = api(N1, "GET", "/api/v1/moments?author_id=%s&limit=50" % ida, token=ta1)
            for it in ((b or {}).get("moments") or []):
                if MARK in (it.get("text") or ""):
                    return it
            return None

        ok, hit = wait_for(seen_on_n1, timeout=120)
        check("9. 🔴 alice 在 n1 登录后能读到这条动态（换台机器不再是空白）", ok,
              {"hit": bool(hit)})
    else:
        check("9. 🔴 alice 在 n1 登录后能读到这条动态（换台机器不再是空白）", False, "登录失败")

    # ── 7. 评论：bob 在 n0 评论，n1 必须有副本 ──────────────────
    st, cmt = api(N0, "POST", "/api/v1/moments/%s/comments" % mid,
                  {"text": CMARK + " 这条评论只在 n0 发过"}, token=tb)
    cid = cmt.get("comment_id") if isinstance(cmt, dict) else None
    check("10. bob 在 n0 评论 alice 的动态", st in (200, 201), (st, cmt))

    if cid:
        def comment_replica():
            v = sql(SSH1, "SELECT origin_node FROM moment_comments WHERE comment_id='%s';" % cid)
            return v if v else None

        ok, last = wait_for(comment_replica, timeout=240)
        check("11. 🔴 n1 的 moment_comments 表里有这条评论的副本", ok and last == "0", last)

        if ta1:
            def comment_visible():
                st, b = api(N1, "GET", "/api/v1/moments?author_id=%s&limit=50" % ida, token=ta1)
                for it in ((b or {}).get("moments") or []):
                    if MARK not in (it.get("text") or ""):
                        continue
                    for c in (it.get("comments") or []):
                        if CMARK in (c.get("text") or ""):
                            return c
                return None

            ok, hit = wait_for(comment_visible, timeout=180)
            check("12. 🔴 alice 在 n1 能读到 bob 的评论（评论跟着动态一起过去了）",
                  ok, {"hit": bool(hit)})

    # ── 8. 点赞与取消赞：两条都要传播 ──────────────────────────
    st, liked = api(N0, "POST", "/api/v1/moments/%s/like" % mid, {}, token=tb)
    check("13. bob 在 n0 点赞", st == 200 and (liked or {}).get("liked") is True, (st, liked))

    def like_row(expect_active):
        def probe():
            v = sql(SSH1, "SELECT removed_at IS NULL FROM moment_likes "
                          "WHERE moment_id='%s' AND account_id=%s;" % (mid, idb))
            if not v:
                return None
            return v if v == ("t" if expect_active else "f") else None
        return probe

    ok, last = wait_for(like_row(True), timeout=240)
    check("14. 🔴 n1 上有这个赞的副本（removed_at 为空）", ok, last)

    st, unliked = api(N0, "POST", "/api/v1/moments/%s/like" % mid, {}, token=tb)
    check("15. bob 在 n0 取消赞", st == 200 and (unliked or {}).get("liked") is False, (st, unliked))

    ok, last = wait_for(like_row(False), timeout=240)
    check("16. 🔴 取消赞也传播到 n1（removed_at 非空，不是把行删掉）", ok, last)

    # ── 9. 删除传播 ────────────────────────────────────────
    st, dele = api(N0, "DELETE", "/api/v1/moments/%s" % mid, token=ta)
    check("17. alice 在 n0 删除动态", st in (200, 201) and (dele or {}).get("deleted") is True,
          (st, dele))

    def deleted_row():
        v = sql(SSH1, "SELECT deleted_at IS NOT NULL FROM moments WHERE moment_id='%s';" % mid)
        if not v:
            return None
        return v if v == "t" else None

    ok, last = wait_for(deleted_row, timeout=240)
    check("18. 🔴 删除传播到 n1（副本 deleted_at 非空，不会因为重拉又复活）", ok, last)

    # 删除后 alice 在 n1 也读不到 —— 两端界面一致。
    if ta1:
        st, b = api(N1, "GET", "/api/v1/moments?author_id=%s&limit=50" % ida, token=ta1)
        still = any(MARK in (it.get("text") or "") for it in ((b or {}).get("moments") or []))
        check("19. alice 在 n1 也读不到这条已删除的动态（两端一致）", not still, {"still": still})

    stuck = sql(SSH1, "SELECT count(*) FROM federation_outbox WHERE done_at IS NULL;")
    check("20. n1 的出站队列干净（副本不会反向制造投递任务）", stuck == "0", stuck)

    # v0.35.1 的坑：游标在打转时「数据其实都同步过去了」，只是每轮从 0 重来一遍
    # （日志里 pulled=1991，库里一条没多）。只看「副本在不在」发现不了，
    # 必须看游标有没有真的推进。
    cur = sql(SSH1, "SELECT moment_cursor FROM federation_peers WHERE node_id=0;")
    try:
        cur_ok = int(cur or 0) > 0
    except Exception:
        cur_ok = False
    check("21. 🔴 n1 的朋友圈游标真的推进了（不是每轮从 0 重拉）", cur_ok, cur)

    print("\n-- 清理 --")
    purge()
    print("  已清空")


if __name__ == "__main__":
    code = 0
    try:
        main()
    except Exception:
        traceback.print_exc()
        # 🔴 中断也要记一条失败。只打 traceback 就退，最后的汇总会印
        #    「全部通过」——因为 results 里只有中断前那几条成功的。
        #    （v0.35.2 真跑踩到：隧道 EOF 让登录抛异常，汇总却说全过。）
        check("中断：main() 抛异常，本轮未跑完", False)
        code = 1
    print()
    bad = [n for n, ok, _ in results if not ok]
    print("=== 汇总：%d 项，通过 %d，失败 %d ===" % (len(results), len(results) - len(bad), len(bad)))
    if bad:
        for n in bad:
            print("  失败：" + n)
        sys.exit(1)
    print("全部通过。")
    sys.exit(code)
