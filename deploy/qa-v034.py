#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""全网复制（v0.34.0 / P5-4）双节点验收：树莓派 n0 ↔ 阿里云 n1。

验的是用户那句原话：「都不在那个服务器上也要备份」「所有的账号头像资料
必须所有服务器都一样，一台服务器挂掉，资料一个字都不能丢」。

三个断言，各自对应用户的一句话：

  1. 私聊副本 —— **两个都在 n0 的用户**之间的私聊，n1 上必须有。
     这一条最难，因为接收端原先会（理直气壮地）回 409 unknown_peer。
     判据不看库，看**人**：让 alice 在 n1 登录，用 n1 的接口把那段历史读出来。
     库里有一行、接口读不出来，等于没有。

  2. 头像字节 —— alice 的头像是 n0 上传的，n1 上必须有一份**逐字节相同**的副本
     （不是「重新编码后看起来一样」）。判据是两边取回的 sha256 相等。

  3. 图片字节 —— 聊天图片在 n1 必须已经落盘（storage_path 非空、origin_node 为 NULL）。
     origin_node 变 NULL 是「字节真的在本机」的唯一可信信号：
     懒拉路径只在成功落盘后才会清掉它。

用法：python3 deploy/qa-v034.py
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

PW = "QaReplica2026!zz"
# 🔴 每轮用**全新账号名**，不是固定的 qa_r0_alice。
#
# 固定名字的代价是真跑出来的：上一轮的头像对象文件还在磁盘上，而 `purge()`
# 只能删库里的行、删不掉对象存储里的文件（那要靠 Cleaner 队列，异步的）。
# 于是下一轮重新注册同名账号时，可能撞上「旧对象 + 新键」的残留，
# 头像那条断言会一片红 —— 而产品其实是对的（干净环境下两台机器字节完全一致，
# 我用一次性诊断脚本逐个文件比对过）。
# 验收脚本自己带状态，是这类「红得没道理」的最常见来源。
SUFFIX = "%d" % (int(time.time()) % 100000)
ALICE = "qa_r0_alice_" + SUFFIX
BOB = "qa_r0_bob_" + SUFFIX
ADM0 = "qa_r0_admin_" + SUFFIX

MARK = "QaReplica%d" % (int(time.time()) % 100000)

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
    """带重试的 JSON 调用。cpolar 偶尔会在 TLS 握手后直接 EOF，
    那不是功能坏了，重试两三次就过去了（v0.33.1 那次 10/14 就是这么来的）。"""
    last = (0, {})
    for i in range(4):
        st, out = _api_once(base, method, path, body, token, timeout)
        last = (st, out)
        if st != 0:
            return st, out
        if i < 3:
            time.sleep(2 + i)
    return last


def raw_get(base, path, token, timeout=120):
    """取二进制（头像 / 图片）并返回 (状态码, 字节)。

    🔴 三条硬规则，每一条都是真机踩出来的：

    1. **失败必须回 (0, b"")**，绝不把异常字符串当字节返回。
       v0.34.0 第一版写的是 `return 0, str(e).encode()`，于是「隧道抖了一下」
       会变成「拿一段 `<urlopen error ...>` 去算 sha256」—— 断言红得毫无道理，
       而上游完全正常。现象是「两台机器头像字节不一致」，真相是**第二次取数
       根本没取到**。3c75726c6f70656e 就是 `<urlope` 的十六进制。
    2. **状态码必须由调用方判**。只比 sha 不判状态，等于把「没取到」
       和「取到了但内容不同」混成一件事。
    3. **要重试**。cpolar 那条隧道偶发 TLS EOF，重试两次基本都能过。
    """
    last = (0, b"")
    for i in range(4):
        req = urllib.request.Request(base + path, method="GET")
        req.add_header("Authorization", "Bearer " + token)
        try:
            with urllib.request.urlopen(req, timeout=timeout) as r:
                return r.status, r.read()
        except urllib.error.HTTPError as e:
            # 4xx/5xx 是**服务端的回答**，重试没有意义，原样交回调用方判断。
            return e.code, e.read()
        except Exception:
            last = (0, b"")
            if i < 3:
                time.sleep(2 + i * 2)
    return last


def err_code(body):
    err = (body or {}).get("error")
    if isinstance(err, dict):
        return err.get("code")
    if isinstance(err, str):
        return err
    return None


def png_bytes(w, h, rgba):
    raw = (b"\x00" + bytes(rgba) * w) * h

    def chunk(tag, payload):
        return (struct.pack(">I", len(payload)) + tag + payload
                + struct.pack(">I", zlib.crc32(tag + payload) & 0xFFFFFFFF))

    ihdr = struct.pack(">IIBBBBB", w, h, 8, 6, 0, 0, 0)
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr)
            + chunk(b"IDAT", zlib.compress(raw, 9)) + chunk(b"IEND", b""))


def multipart(fields, data, filename):
    boundary = "----qa34" + os.urandom(8).hex()
    parts = []
    for k, v in fields.items():
        parts.append(("--%s\r\nContent-Disposition: form-data; name=\"%s\"\r\n\r\n%s\r\n"
                      % (boundary, k, v)).encode())
    parts.append(("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n"
                  "Content-Type: application/octet-stream\r\n\r\n" % (boundary, filename)).encode())
    parts.append(data)
    parts.append(("\r\n--%s--\r\n" % boundary).encode())
    return b"".join(parts), "multipart/form-data; boundary=" + boundary


def upload(base, path, data, fields, token, filename="qa34.png"):
    """multipart 上传，带重试。

    🔴 重试不是可选项：cpolar 那条隧道在 TLS 握手后偶发 `UNEXPECTED_EOF`，
       v0.33.1 与 v0.34.0 两次验收各撞到一次。上传没有重试的话，
       一次隧道抖动会让后面**所有**依赖它的断言一起红 —— 一个准备动作失败
       被读成「功能坏了」，是最容易带偏排查方向的一种假红。
    """
    last = (0, {})
    for i in range(5):
        st, out = _upload_once(base, path, data, fields, token, filename)
        last = (st, out)
        if st != 0:
            return st, out
        if i < 4:
            # 上传走的是 cpolar 的小水管，TLS EOF 往往要等几秒才恢复；
            # 2 秒一次连试三次不够（实测三次全撞上），退避要跟着次数长。
            time.sleep(3 + i * 2)
    return last


def _upload_once(base, path, data, fields, token, filename="qa34.png"):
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


def register(base, username):
    return api(base, "POST", "/api/v1/register", {
        "username": username, "password": PW,
        "phone": "139000007%02d" % (abs(hash(username)) % 90 + 10),
        "apply_note": "全网复制验收用临时号",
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
    """直接插好友关系（两边都是 n0 账号，外键都在本机，不需要等目录同步）。"""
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
    # 按前缀清，不按固定名字清：账号名每轮都带时间后缀（见顶部说明），
    # 只清本轮会留下一堆「上几轮没删掉」的账号，越跑越乱。
    like = "qa_r0_%"
    for host in (SSH0, SSH1):
        sql(host, """
            UPDATE admin_audit SET target_id = NULL
             WHERE target_id IN (SELECT id FROM accounts WHERE username LIKE '%s');
            DELETE FROM admin_audit
             WHERE admin_id IN (SELECT id FROM accounts WHERE username LIKE '%s');
        """ % (like, like))
        # 消息与图片要先清：外键指向 accounts。
        sql(host, """
            DELETE FROM message_deliveries
             WHERE message_id IN (SELECT id FROM messages
                                   WHERE sender_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                                      OR peer_id   IN (SELECT id FROM accounts WHERE username LIKE '%(l)s'));
            DELETE FROM messages
             WHERE sender_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR peer_id   IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM avatars
             WHERE account_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM friendships
             WHERE owner_id  IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR friend_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM accounts WHERE username LIKE '%(l)s';
        """ % {"l": like})


def wait_for(fn, timeout=120, step=3):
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
    print("== v0.34.0 全网复制双节点验收 ==")
    h0 = api(N0, "GET", "/healthz", timeout=20)[1]
    h1 = api(N1, "GET", "/healthz", timeout=20)[1]
    v0, v1 = h0.get("version"), h1.get("version")

    def vtuple(s):
        try:
            return tuple(int(x) for x in str(s).lstrip("v").split("."))
        except Exception:
            return (0, 0, 0)

    check("0. 两边版本一致且不低于 v0.34.0",
          v0 == v1 and vtuple(v0) >= (0, 34, 0), (v0, v1))

    purge()

    # alice / bob / admin 全部注册在 n0 —— 这正是「两个人都住在同一台机器」
    # 的场景，也是 v0.33.x 之前 n1 上什么都没有的那种会话。
    for name in (ALICE, BOB, ADM0):
        st, body = register(N0, name)
        if st not in (200, 201, 409):
            check("1. 注册 %s" % name, False, (st, body))
            return
    for name, role in ((ALICE, "user"), (BOB, "user"), (ADM0, "admin")):
        activate(SSH0, name, role)

    ta = login(N0, ALICE)
    tb = login(N0, BOB)
    ida, idb = account_id(SSH0, ALICE), account_id(SSH0, BOB)
    befriend(SSH0, ida, idb)
    check("1. 三个账号都在 n0 上（alice/bob 同机），好友关系已建",
          bool(ida) and bool(idb), (ida, idb))

    # ── 2. 私聊：两个都在 n0 的人之间发一条 ──────────────
    st, sent = api(N0, "POST", "/api/v1/messages", {
        "client_msg_id": "qa34_%s" % os.urandom(6).hex(),
        "conversation_type": "direct", "peer_id": int(idb),
        "kind": "text", "text": MARK + " 只在 n0 的两个人之间的私聊",
    }, token=ta)
    mid = sent.get("message_id") if isinstance(sent, dict) else None
    check("2. alice 在 n0 发出私聊（双方都在 n0）",
          st in (200, 201) and bool(mid), (st, sent))
    if not mid:
        return

    # ── 3. n1 上有这一行的副本 ──────────────────────────
    def replica_row():
        v = sql(SSH1, "SELECT origin_node FROM messages WHERE message_id='%s';" % mid)
        return v if v else None

    ok, last = wait_for(replica_row, timeout=120)
    check("3. 🔴 n1 的 messages 表里有这条私聊的副本（来源节点 n0）",
          ok and last == "0", last)

    # ── 4. 用**人**验：alice 在 n1 登录，读历史 ─────────────
    #
    # 这一条比查库重要得多。「库里有行」和「用户登录后能读到」是两件事：
    # 交集判断、会话键、已读游标任何一处漏了，前者都成立而后者不成立。
    #
    # 登录前必须先等账号目录把 alice 送到 n1 —— 目录是 60 秒一轮的，
    # 刚注册完就登录会拿到 401，然后这条会以「登录失败」的形式假红。
    def alice_on_n1():
        v = sql(SSH1, "SELECT account_status FROM accounts "
                      "WHERE username='%s' AND deleted_at IS NULL;" % ALICE)
        return v if v == "active" else None

    wait_for(alice_on_n1, timeout=240)
    try:
        ta1 = login(N1, ALICE)
    except Exception as e:
        check("4. alice 能在 n1 登录（账号目录副本可用于登录）", False, str(e)[:200])
        ta1 = None

    if ta1:
        check("4. alice 能在 n1 登录（账号目录副本可用于登录）", True)

        def history_has_mark():
            st, b = api(N1, "GET",
                        "/api/v1/messages/history?conversation_type=direct&peer_id=%s" % idb,
                        token=ta1)
            items = (b or {}).get("messages") if isinstance(b, dict) else None
            if not items:
                return None
            for it in items:
                if MARK in (it.get("text") or ""):
                    return it
            return None

        ok, hit = wait_for(history_has_mark, timeout=90)
        check("4b. 🔴 alice 在 n1 登录后能读到这段历史（换台机器不再是空白）",
              ok, hit)
    else:
        check("4b. 🔴 alice 在 n1 登录后能读到这段历史（换台机器不再是空白）",
              False, "登录失败，见上一条")

    # ── 5. 头像字节：n0 上传，n1 必须有一份逐字节相同的 ────────
    avatar = png_bytes(96, 96, (200, 60, 90, 255))
    # 头像是「上传即处理」的：服务端解 PNG → 统一 JPEG 128×128。
    # 所以比对的不是上传的 PNG，而是**两台机器各自取回的 JPEG**。
    st, up = upload(N0, "/me/avatar", avatar, {}, ta)
    akey = up.get("avatar_object") if isinstance(up, dict) else None
    check("5. alice 在 n0 上传头像", st in (200, 201) and bool(akey), (st, up))
    if akey:
        def avatar_local():
            n = sql(SSH1, "SELECT count(*) FROM avatars WHERE object_key='%s';" % akey)
            return n == "1", n

        ok, last = wait_for(avatar_local, timeout=180)
        check("6. 🔴 n1 的 avatars 表里有这个头像（复制循环已跑过）", ok, last)

        s0, b0 = raw_get(N0, "/api/v1/avatars/" + akey, ta)
        # 🔴 基准必须**先确认取到了**再算 sha。少了这一句，一次隧道抖动会伪装成
        #    「两台机器的头像字节不一致」—— 一个根本不存在的故障。
        check("5b. n0 能取回这张头像（基准样本有效）", s0 == 200 and len(b0) > 0,
              {"status": s0, "len": len(b0)})
        sha0 = hashlib.sha256(b0).hexdigest() if s0 == 200 else ""

        tn1 = ta1 or ta
        ok, got = wait_for(
            lambda: (lambda r: r if r[0] == 200 and sha0 and hashlib.sha256(r[1]).hexdigest() == sha0 else None)(
                raw_get(N1, "/api/v1/avatars/" + akey, tn1)),
            timeout=180)
        st1, data1 = raw_get(N1, "/api/v1/avatars/" + akey, tn1)
        check("7. 🔴 n1 下发的头像与 n0 逐字节一致（sha256 相同）",
              ok and sha0 and hashlib.sha256(data1).hexdigest() == sha0,
              {"n0_sha": sha0, "n1_sha": hashlib.sha256(data1).hexdigest(),
               "n1_status": st1, "n1_len": len(data1), "n0_len": len(b0)})

    # ── 7. 图片字节：发图 → n1 落盘 → 直接从 n1 取回 ──────────
    pic = png_bytes(40, 30, (30, 160, 120, 255))
    st, up2 = upload(N0, "/images", pic,
                     {"conversation_type": "direct", "peer_id": str(idb)}, ta, "qa34_pic.png")
    blob = up2.get("blob_id") if isinstance(up2, dict) else None
    check("8. alice 在 n0 上传聊天图片", st in (200, 201) and bool(blob), (st, up2))
    if blob:
        st, sent2 = api(N0, "POST", "/api/v1/messages", {
            "client_msg_id": "qa34_%s" % os.urandom(6).hex(),
            "conversation_type": "direct", "peer_id": int(idb),
            "kind": "image", "blob_id": blob, "device_key": "qa34-device",
        }, token=ta)
        check("9. 图片消息已发出", st in (200, 201), (st, sent2))

        def blob_local():
            v = sql(SSH1, "SELECT storage_path, coalesce(origin_node::text,'NULL') "
                          "FROM image_blobs WHERE blob_id='%s';" % blob)
            if not v:
                return None
            sp, origin = v.split("|")
            return v if sp and origin == "NULL" else None

        ok, last = wait_for(blob_local, timeout=240)
        check("10. 🔴 n1 上的图片字节已落盘（storage_path 非空、origin_node 已清空）",
              ok, last)

        st1, data1 = raw_get(N1, "/api/v1/images/" + blob, ta1 or ta)
        check("11. 🔴 alice 在 n1 能直接取到这张图（不再依赖 n0 在线）",
              st1 == 200 and len(data1) > 0, {"status": st1, "len": len(data1)})

    # ── 8. 副本不打扰任何人：n1 上没有本地收件人时不该产生推送 ──
    #
    # 副本的 recipients 是空的。若实现里错误地把 peer_id 当成收件人，
    # n1 会给一个「不在本机的人」排 Web Push，队列里会留下永远发不出去的活。
    stuck = sql(SSH1, "SELECT count(*) FROM federation_outbox WHERE done_at IS NULL;")
    check("12. n1 的出站队列干净（副本不会反向制造投递任务）", stuck == "0", stuck)

    print("\n-- 清理 --")
    purge()
    print("  已清空")


if __name__ == "__main__":
    code = 0
    try:
        main()
    except Exception:
        traceback.print_exc()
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
