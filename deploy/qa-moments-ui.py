#!/usr/bin/env python3
"""朋友圈视觉验收的演示数据（v0.11.0）。在树莓派上直连 127.0.0.1:8081 运行。

与 qa-moments.py 的区别：这个脚本**故意不清理**，因为接下来要用浏览器登录
两个账号、对着真实数据看版面（封面、九宫格、赞评区、余下 N 条）。
跑 `--clean` 才删除。

用法：
  python3 qa-moments-ui.py          # 建数据
  python3 qa-moments-ui.py --clean  # 删数据（账号 + 动态 + 封面对象）
"""
import io
import json
import os
import subprocess
import sys
import urllib.error
import urllib.request

from PIL import Image, ImageDraw, ImageFilter

BASE = "http://127.0.0.1:8081/api/v1"
ENV = os.path.expanduser("~/.config/dangerous/server.env")
DSN = ""
for line in open(ENV, encoding="utf-8"):
    if line.startswith("DANGEROUS_DB_DSN="):
        DSN = line.split("=", 1)[1].strip()
        break

PW = "QaUiPass2026"
A_USER, A_NICK = "qa_ui_a", "<OWNER_NAME>"
B_USER, B_NICK = "qa_ui_b", "Dr.阿甘"


def sql(q):
    r = subprocess.run(["psql", DSN, "-tAc", q], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(r.stderr.strip())
    return r.stdout.strip()


def call(method, path, token=None, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(BASE + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req) as resp:
            raw = resp.read()
            return resp.status, (json.loads(raw) if raw else {})
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}")
        except Exception:
            return e.code, {"raw": raw.decode("utf-8", "ignore")}


def upload(token, path, filename, content):
    boundary = "----qaUiBoundary"
    body = b"".join(
        [
            ("--" + boundary + "\r\nContent-Disposition: form-data; name=\"file\"; filename=\""
             + filename + "\"\r\nContent-Type: image/png\r\n\r\n").encode(),
            content,
            ("\r\n--" + boundary + "--\r\n").encode(),
        ]
    )
    req = urllib.request.Request(BASE + path, data=body, method="POST")
    req.add_header("Content-Type", "multipart/form-data; boundary=" + boundary)
    req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            return e.code, json.loads(raw or b"{}")
        except Exception:
            return e.code, {"raw": raw.decode("utf-8", "ignore")}


def jpeg(img, quality=88):
    buf = io.BytesIO()
    img.convert("RGB").save(buf, "JPEG", quality=quality)
    return buf.getvalue()


def sky(w, h, top, bottom, hills=True):
    """造一张「天空 + 山影」的照片样张，用来检查封面在真实明暗下的可读性。"""
    img = Image.new("RGB", (w, h), top)
    d = ImageDraw.Draw(img)
    for y in range(h):
        k = y / max(1, h - 1)
        d.line(
            [(0, y), (w, y)],
            fill=(
                int(top[0] + (bottom[0] - top[0]) * k),
                int(top[1] + (bottom[1] - top[1]) * k),
                int(top[2] + (bottom[2] - top[2]) * k),
            ),
        )
    if hills:
        d.ellipse([-w * 0.2, h * 0.62, w * 0.7, h * 1.3], fill=(28, 34, 30))
        d.ellipse([w * 0.42, h * 0.7, w * 1.3, h * 1.4], fill=(22, 28, 25))
    return img.filter(ImageFilter.GaussianBlur(1.2))


def portrait(bg, skin):
    """造一张「人像」头像样张：底色 + 头 + 肩，用来检查 40px 方角头像的观感。"""
    img = Image.new("RGB", (400, 400), bg)
    d = ImageDraw.Draw(img)
    d.ellipse([120, 80, 280, 250], fill=skin)
    d.ellipse([70, 250, 330, 470], fill=(235, 235, 240))
    return img


def solid(w, h, color, label=""):
    img = Image.new("RGB", (w, h), color)
    if label:
        d = ImageDraw.Draw(img)
        d.rectangle([w * 0.1, h * 0.1, w * 0.9, h * 0.9], outline=(255, 255, 255), width=6)
    return img


def ensure_account(username, nickname):
    st, data = call(
        "POST",
        "/register",
        body={
            "username": username,
            "password": PW,
            "nickname": nickname,
            "apply_note": "朋友圈版面目视账号，看版面用",
        },
    )
    if st not in (201, 409):
        raise RuntimeError("register %s: %s %s" % (username, st, data))
    sql("UPDATE accounts SET account_status='active' WHERE username='%s'" % username)
    st, data = call("POST", "/login", body={"username": username, "password": PW})
    if st != 200:
        raise RuntimeError("login %s: %s %s" % (username, st, data))
    return data["token"], data["account"]["id"]


def main():
    if "--clean" in sys.argv:
        paths = sql(
            "SELECT storage_path FROM image_blobs b JOIN accounts a ON a.id = b.owner_id "
            "WHERE a.username LIKE 'qa_ui_%'"
        ).split()
        covers = sql(
            "SELECT cover_object FROM accounts WHERE username LIKE 'qa_ui_%' AND cover_object IS NOT NULL"
        ).split()
        ids = sql("SELECT id FROM accounts WHERE username LIKE 'qa_ui_%'").split()
        sql("DELETE FROM accounts WHERE username LIKE 'qa_ui_%'")
        for p in paths:
            root = os.path.expanduser("~/dangerous/data")
            f = os.path.join(root, p)
            if os.path.exists(f):
                os.remove(f)
        for c in covers:
            for i in ids:
                f = os.path.expanduser("~/dangerous/data/covers/%s/%s.jpg" % (i, c))
                if os.path.exists(f):
                    os.remove(f)
        print("cleaned: accounts=%d blobs=%d covers=%d" % (len(ids), len(paths), len(covers)))
        return

    tok_a, id_a = ensure_account(A_USER, A_NICK)
    tok_b, id_b = ensure_account(B_USER, B_NICK)

    # 互加好友
    st, req = call("POST", "/friend-requests", tok_a, {"to_account_id": id_b, "note": "面视互加"})
    st, box = call("GET", "/friend-requests?box=inbox", tok_b)
    for r in box.get("requests", []):
        if r.get("status") == "pending":
            call("POST", "/friend-requests/%d/accept" % r["id"], tok_b)

    # 头像（圆角方形头像在 40px 下最考验观感，所以给它一张真人像样张）
    upload(tok_a, "/me/avatar", "a.jpg", jpeg(portrait((86, 108, 140), (232, 196, 172)), 90))
    upload(tok_b, "/me/avatar", "b.jpg", jpeg(portrait((120, 96, 84), (236, 204, 182)), 90))

    # 封面
    st, _ = upload(tok_a, "/me/moments-cover", "cover.jpg", jpeg(sky(1440, 900, (58, 44, 62), (232, 150, 70)), 90))
    print("cover A:", st)
    st, _ = upload(tok_b, "/me/moments-cover", "cover.jpg", jpeg(solid(1200, 800, (44, 62, 80), "x"), 90))
    print("cover B:", st)

    # 旧动态清掉，避免反复跑堆一堆
    st, feed = call("GET", "/moments?limit=50", tok_a)
    for m in feed.get("moments", []):
        if m.get("mine"):
            call("DELETE", "/moments/%s" % m["moment_id"], tok_a)
    st, feed = call("GET", "/moments?limit=50", tok_b)
    for m in feed.get("moments", []):
        if m.get("mine"):
            call("DELETE", "/moments/%s" % m["moment_id"], tok_b)

    # B 的动态（带 1 图 + 一段长文，检查换行与单图比例）
    st, up = upload(tok_b, "/moments/images", "p1.jpg", jpeg(solid(900, 1200, (120, 92, 140), "x")))
    blob_b = up.get("blob_id", "")
    st, mb = call(
        "POST",
        "/moments",
        tok_b,
        {
            "text": "“唯为” 把他压箱底的，珍藏的 1500 多本历史书籍拿来和大家分享！！\n电子版，私 📕",
            "blob_ids": [blob_b] if blob_b else [],
            "visibility": "friends",
        },
    )
    print("moment B:", st)

    # A 的动态 1：纯文字
    call("POST", "/moments", tok_a, {"text": "今天把朋友圈的版面重做了一遍，封面终于能换了。", "blob_ids": []})

    # A 的动态 2：九图
    blobs = []
    colors = [(196, 92, 74), (86, 132, 108), (74, 108, 150), (170, 140, 84),
              (120, 96, 140), (96, 130, 140), (150, 96, 96), (108, 118, 84), (90, 90, 100)]
    for i, c in enumerate(colors):
        st, up = upload(tok_a, "/moments/images", "n%d.jpg" % i, jpeg(solid(1000, 1000, c, "x")))
        if up.get("blob_id"):
            blobs.append(up["blob_id"])
    st, m9 = call("POST", "/moments", tok_a, {"text": "九宫格应该正好铺满三行。", "blob_ids": blobs})
    print("moment 9-grid:", st, len(blobs))

    # A 的动态 3：三图
    st, up1 = upload(tok_a, "/moments/images", "t1.jpg", jpeg(sky(1200, 800, (40, 60, 90), (210, 160, 110))))
    st, up2 = upload(tok_a, "/moments/images", "t2.jpg", jpeg(solid(1200, 800, (70, 110, 96), "x")))
    st, up3 = upload(tok_a, "/moments/images", "t3.jpg", jpeg(solid(1200, 800, (150, 120, 80), "x")))
    tri = [b for b in [up1.get("blob_id"), up2.get("blob_id"), up3.get("blob_id")] if b]
    st, m3 = call("POST", "/moments", tok_a, {"text": "三张图两列还是三列？微信是三列。", "blob_ids": tri})

    # A 的动态 4：仅自己可见（检查角标）
    call("POST", "/moments", tok_a, {"text": "这条只有我自己看得见。", "blob_ids": [], "visibility": "private"})

    # 点赞 + 评论：让 B 的那条有 4 条评论，触发「余下 N 条」
    st, feed = call("GET", "/moments?limit=50", tok_b)
    mid_b = ""
    for m in feed.get("moments", []):
        if m.get("mine"):
            mid_b = m["moment_id"]
            break
    if mid_b:
        call("POST", "/moments/%s/like" % mid_b, tok_a, {})
        call("POST", "/moments/%s/like" % mid_b, tok_b, {})
        for t in ["这本我也有电子版", "求个网盘地址 🙏", "收藏了，谢谢分享", "第四条评论应该被收起来"]:
            call("POST", "/moments/%s/comments" % mid_b, tok_a if len(t) % 2 else tok_b, {"text": t})

    # B 赞 + 评论 A 的九图动态
    st, feed_a = call("GET", "/moments?limit=50", tok_a)
    for m in feed_a.get("moments", []):
        if m.get("text", "").startswith("九宫格"):
            call("POST", "/moments/%s/like" % m["moment_id"], tok_b, {})
            call("POST", "/moments/%s/comments" % m["moment_id"], tok_b, {"text": "铺得挺齐"})
            break

    print("DONE", A_USER, "/", B_USER, "PW", PW)
    print("ids:", id_a, id_b)


if __name__ == "__main__":
    main()
