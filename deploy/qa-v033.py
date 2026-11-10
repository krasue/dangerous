#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""公众号（v0.33.0 / P5-3）双节点验收：树莓派 n0 ↔ 阿里云 n1。

验的是「写在 n0 的文章，在 n1 也能读、图也能看」这一条链路，
外加三条治理边界：草稿只有作者看得见、只有作者能改、只有管理员能下架。

为什么这四条要一起验：公众号的可见性有两层（文章状态 + 图片 blob 权限），
只验其中一层会出现「列表里有、点进去图裂」这种看起来像前端 bug 的故障。

用法：python3 deploy/qa-v033.py
环境变量（可选）：N0 / N1 / SSH0 / SSH1。
"""
import base64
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

PW = "QaArticle2026!zz"
AUTHOR = "qa_a0_writer"
READER = "qa_a1_reader"
ADM0 = "qa_a0_admin"

MARK = "QaPubMark%d" % (int(time.time()) % 100000)
BODY = """# {mark} 标题一

这是**加粗**、*斜体*、~~删除线~~ 与 `行内代码`。

> 引用一行

- 列表项一
- 列表项二

1. 有序项
2. 有序项

| 列 | 值 |
| --- | --- |
| a | 1 |

```go
fmt.Println("{mark}")
```

![配图](/api/v1/images/{blob})

结尾：{mark}
""".replace("{mark}", MARK)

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
    """取二进制（图片）用。不能用 _api_once —— 它对 PNG 做 json.loads 会抛。"""
    req = urllib.request.Request(base + path, method="GET")
    req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.status, len(r.read())
    except urllib.error.HTTPError as e:
        return e.code, len(e.read())
    except Exception as e:
        return 0, str(e)[:160]


def err_code(body):
    """错误信封是嵌套的：{"error":{"code","message"}}。本项目已经栽过五次。"""
    err = (body or {}).get("error")
    if isinstance(err, dict):
        return err.get("code")
    if isinstance(err, str):
        return err
    return None


def png_bytes(w, h, rgba):
    """造一个合法 PNG。PNG 在服务端是透传的，所以能顺带验证字节没被二次编码。"""
    raw = (b"\x00" + bytes(rgba) * w) * h

    def chunk(tag, payload):
        return (struct.pack(">I", len(payload)) + tag + payload
                + struct.pack(">I", zlib.crc32(tag + payload) & 0xFFFFFFFF))

    ihdr = struct.pack(">IIBBBBB", w, h, 8, 6, 0, 0, 0)
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr)
            + chunk(b"IDAT", zlib.compress(raw, 9)) + chunk(b"IEND", b""))


def upload(base, path, data, token, filename="qa33.png"):
    """multipart 上传，带重试。

    🔴 重试不是可选项（v0.34.1 学到的）：cpolar 隧道在 TLS 握手后偶发
    `UNEXPECTED_EOF`。上传没有重试时，一次抖动会让**后面所有**依赖它的断言
    一起红（正文图片 404、字节不一致、回源没落盘），而产品完全正常 ——
    一个准备动作失败被读成「功能坏了」，是最容易带偏排查方向的一种假红。
    """
    last = (0, {})
    for i in range(5):
        st, out = _upload_once(base, path, data, token, filename)
        last = (st, out)
        if st != 0:
            return st, out
        if i < 4:
            time.sleep(3 + i * 2)
    return last


def _upload_once(base, path, data, token, filename="qa33.png"):
    boundary = "----qa33" + os.urandom(8).hex()
    parts = [("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n"
              "Content-Type: application/octet-stream\r\n\r\n" % (boundary, filename)).encode()]
    parts.append(data)
    parts.append(("\r\n--%s--\r\n" % boundary).encode())
    body = b"".join(parts)
    req = urllib.request.Request(base + "/api/v1" + path, data=body, method="POST")
    req.add_header("Content-Type", "multipart/form-data; boundary=" + boundary)
    req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req, timeout=180) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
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
        "phone": "139000006%02d" % (abs(hash(username)) % 90 + 10),
        "apply_note": "公众号验收用临时号",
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


def purge():
    names = "','".join([AUTHOR, READER, ADM0])
    for host in (SSH0, SSH1):
        sql(host, """
            UPDATE admin_audit SET target_id = NULL
             WHERE target_id IN (SELECT id FROM accounts WHERE username IN ('%s'));
            DELETE FROM admin_audit
             WHERE admin_id IN (SELECT id FROM accounts WHERE username IN ('%s'));
        """ % (names, names))
        sql(host, """
            DELETE FROM article_images
             WHERE article_id IN (SELECT id FROM articles
                                   WHERE author_id IN (SELECT id FROM accounts
                                                        WHERE username IN ('%s')));
            DELETE FROM articles
             WHERE author_id IN (SELECT id FROM accounts WHERE username IN ('%s'));
            DELETE FROM accounts WHERE username IN ('%s');
        """ % (names, names, names))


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
    print("== v0.33.0 公众号双节点验收 ==")
    h0 = api(N0, "GET", "/healthz", timeout=20)[1]
    h1 = api(N1, "GET", "/healthz", timeout=20)[1]
    v0, v1 = h0.get("version"), h1.get("version")

    def vtuple(s):
        try:
            return tuple(int(x) for x in str(s).lstrip("v").split("."))
        except Exception:
            return (0, 0, 0)

    check("0. 两边版本一致且不低于 v0.33.0",
          v0 == v1 and vtuple(v0) >= (0, 33, 0), (v0, v1))

    purge()
    for base, name in ((N0, AUTHOR), (N0, ADM0), (N1, READER)):
        st, body = register(base, name)
        if st not in (200, 201, 409):
            raise RuntimeError("注册 %s 失败：%s %r" % (name, st, body))
    activate(SSH0, AUTHOR)
    activate(SSH0, ADM0, role="admin")
    activate(SSH1, READER)

    ta = login(N0, AUTHOR)
    tr = login(N1, READER)
    tadm = login(N0, ADM0)

    # 读者账号要同步到 n0（文章列表里要显示作者，读者本人也要能读图）
    ok, _ = wait_for(lambda: sql(SSH0, "SELECT count(*) FROM accounts WHERE username='%s';" % READER) not in ("", "0"))
    check("1. 读者账号已同步到 n0（跨节点可见的前提）", ok)

    # ── ① 传图 + 发文 ──
    png = png_bytes(64, 48, (200, 60, 60, 255))
    st, up = upload(N0, "/articles/images", png, ta)
    check("2. 文章图片上传成功", st in (200, 201) and bool(up.get("blob_id")), (st, up))
    blob = up.get("blob_id") or ""

    body_text = BODY.replace("{blob}", blob)
    st, created = api(N0, "POST", "/api/v1/articles", {
        "title": MARK + " 验收文章",
        "summary": "",
        "body": body_text,
        "cover_blob": blob,
        "publish": True,
        "blob_ids": [blob],
    }, token=ta)
    check("3. 发布文章成功", st == 201 and bool(created.get("article_id")), (st, created))
    aid = created.get("article_id") or ""

    # ── ② 两端都能在列表里看到 ──
    def in_feed(base, token):
        st2, feed = api(base, "GET", "/api/v1/articles?limit=20", token=token)
        if st2 != 200:
            return False
        return any(a.get("article_id") == aid for a in (feed.get("articles") or []))

    check("4. 作者在 n0 的列表里看到它", in_feed(N0, ta))
    ok, _ = wait_for(lambda: in_feed(N1, tr), timeout=150)
    check("5. 🔴 读者在 n1 的列表里也看到它（文章已复制到另一台机器）", ok, aid)

    # ── ③ 详情：正文逐字一致 ──
    st, det = api(N1, "GET", "/api/v1/articles/%s" % aid, token=tr)
    got = (det.get("article") or {}).get("body") or ""
    check("6. 🔴 n1 上解出的正文与原文逐字一致", st == 200 and got == body_text,
          (st, len(got), len(body_text)))
    check("7. 摘要自动从正文首行生成", bool((det.get("article") or {}).get("summary")),
          (det.get("article") or {}).get("summary"))

    # ── ④ 图片：n1 上没有字节，必须懒回源 ──
    st, img = raw_get(N1, "/api/v1/images/%s" % blob, tr)
    # 阈值不能拍一个「看起来像图片」的数字：一张 64×48 的纯色 PNG 压缩后只有
    # 一百多字节，写 >1000 会让一个完全正常的功能永远红（这一版就红过一次）。
    check("8. 🔴 读者在 n1 能取到正文图片（懒回源 + 本机 KEK 重加密）", st == 200 and img > 40,
          (st, img))
    check("8b. 取回的字节与上传的一致（PNG 在服务端透传、回源没有二次编码）",
          st == 200 and img == len(png), (img, len(png)))
    has_bytes = sql(SSH1, "SELECT count(*) FROM image_blobs WHERE blob_id='%s' AND storage_path <> '';" % blob)
    check("9. 回源后 n1 本地确实落了密文字节", has_bytes == "1", has_bytes)

    # ── ⑤ 落库是密文 ──
    # 🔴 不能 convert_from(body_cipher,'UTF8') —— 密文不是合法 UTF-8，
    # psql 会直接 22021 invalid byte sequence，把一次正常检查变成脚本崩溃。
    # 要问的是「密文里有没有明文那串字节」，position(bytea in bytea) 正好。
    leak = sql(SSH0, "SELECT count(*) FROM articles WHERE id='%s' AND position(convert_to('%s','UTF8') in body_cipher) > 0;" % (aid, MARK))
    check("10. 🔴 库里正文是密文（搜不到明文关键词）", leak == "0", leak)

    # ── ⑥ 草稿只有作者可见 ──
    st, draft = api(N0, "POST", "/api/v1/articles", {
        "title": MARK + " 草稿", "body": "草稿正文 " + MARK,
        "publish": False, "blob_ids": [],
    }, token=ta)
    did = draft.get("article_id") or ""
    st_author, _ = api(N0, "GET", "/api/v1/articles/%s" % did, token=ta)
    st_reader, _ = api(N1, "GET", "/api/v1/articles/%s" % did, token=tr)
    check("11. 草稿：作者能读（%s），别人 404（%s）" % (st_author, st_reader),
          st_author == 200 and st_reader == 404, (st_author, st_reader))

    # ── ⑦ 只有作者能改 ──
    st, b = api(N1, "PATCH", "/api/v1/articles/%s" % aid,
                {"title": "改别人的", "body": "x", "publish": True}, token=tr)
    check("12. 非作者修改被拒（403 article_not_author）",
          st == 403 and err_code(b) == "article_not_author", (st, b))

    # ── ⑧ 管理员下架 / 恢复 ──
    st, td = api(N0, "POST", "/api/v1/articles/%s/takedown" % aid, {"action": "takedown"}, token=tadm)
    check("13. 管理员下架成功", st == 200 and td.get("status") == "taken_down", (st, td))

    # 🔴 下架要先同步到 n1 才拦得住那边的读者。文章的跨节点同步是**拉模式**
    # （fedsync 一轮 60 秒），所以这里必须轮询 —— 一锤子断言会把
    # 「同步还没跑到」判成「下架没生效」，而这两件事的处置完全不同。
    # 同时这也是本版的一个已知边界：下架在另一台机器上最长延迟一个同步周期。
    def reader_blocked():
        s2, _ = api(N1, "GET", "/api/v1/articles/%s" % aid, token=tr)
        return s2 == 404

    ok_block, last_block = wait_for(reader_blocked, timeout=150, step=5)
    st_author, det2 = api(N0, "GET", "/api/v1/articles/%s" % aid, token=ta)
    check("14. 🔴 下架同步到 n1 后读者 404、作者仍能看到（且状态是 taken_down）",
          ok_block and st_author == 200
          and (det2.get("article") or {}).get("status") == "taken_down",
          (last_block, st_author))
    aud = sql(SSH0, "SELECT count(*) FROM admin_audit WHERE action='article_takedown';")
    check("15. 下架留了审计（article_takedown）", aud not in ("", "0"), aud)

    st, rs = api(N0, "POST", "/api/v1/articles/%s/takedown" % aid, {"action": "restore"}, token=tadm)
    ok_back, last_back = wait_for(
        lambda: api(N1, "GET", "/api/v1/articles/%s" % aid, token=tr)[0] == 200, timeout=150, step=5)
    check("16. 恢复后读者又能读（同样等一次同步）", st == 200 and ok_back, (st, last_back))

    # ── ⑨ 删除 ──
    st, _ = api(N0, "DELETE", "/api/v1/articles/%s" % did, token=ta)
    st_gone, _ = api(N0, "GET", "/api/v1/articles/%s" % did, token=ta)
    check("17. 作者删掉草稿后自己也读不到", st == 200 and st_gone == 404, (st, st_gone))


def cleanup():
    try:
        purge()
        print("  · 临时账号与文章已清理")
    except Exception as e:
        print("  ! 清理失败：%s" % e)


if __name__ == "__main__":
    cut = 0
    try:
        main()
    except Exception:
        traceback.print_exc()
        cut = 1
    finally:
        cleanup()
    passed = sum(1 for _, ok, _ in results if ok)
    print("\n== 结果：%d/%d 通过 ==" % (passed, len(results)))
    if passed != len(results):
        for name, ok, detail in results:
            if not ok:
                print("  ✗ %s  明细=%r" % (name, detail))
        sys.exit(1)
    sys.exit(cut)
