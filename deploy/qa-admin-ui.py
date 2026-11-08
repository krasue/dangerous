#!/usr/bin/env python3
"""聊天群 / 管理工具的版面验收数据（v0.12.0）。在树莓派上直连 127.0.0.1:8081 运行。

造出「能看出丑不丑」的最小数据面：
  · 6 个账号：管理员 / 审批员 / 两个普通群成员 / 两个待审批申请
  · 3 个聊天群：带群头像、说明、不同人数
  · 1 条禁言记录 + 若干条操作日志 + 几条敏感词
跑完用浏览器登录 qa_adm 逐页看版面；`--clean` 删除全部痕迹。

用法：
  python3 qa-admin-ui.py          # 建数据
  python3 qa-admin-ui.py --clean  # 删数据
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

PW = "QaAdmPass2026"
ADM = ("qa_adm", "<OWNER_NAME>")
APP = ("qa_app", "Dr.阿甘")
M1 = ("qa_m1", "小林同学")
M2 = ("qa_m2", "陈默")
N1 = ("qa_new1", "苏晚")
N2 = ("qa_new2", "许一鸣")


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


def upload(token, path, filename, content, field="file"):
    boundary = "----qaAdmBoundary"
    body = b"".join(
        [
            ("--" + boundary + "\r\nContent-Disposition: form-data; name=\"%s\"; filename=\"%s\"\r\n"
             "Content-Type: image/png\r\n\r\n" % (field, filename)).encode(),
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


def group_icon(bg, fg, mood):
    """群头像样张：色块 + 一点几何图形，比纯色更能看出 48px 下的辨识度。"""
    img = Image.new("RGB", (400, 400), bg)
    d = ImageDraw.Draw(img)
    if mood == "hills":
        d.ellipse([-80, 240, 300, 560], fill=fg)
        d.ellipse([150, 280, 520, 600], fill=tuple(max(0, c - 18) for c in fg))
    elif mood == "book":
        d.rectangle([90, 110, 310, 320], fill=fg)
        d.line([(200, 110), (200, 320)], fill=bg, width=10)
    else:
        d.ellipse([120, 120, 280, 280], fill=fg)
        d.ellipse([160, 160, 240, 240], fill=bg)
    return img.filter(ImageFilter.GaussianBlur(0.6))


def portrait(bg, skin):
    img = Image.new("RGB", (400, 400), bg)
    d = ImageDraw.Draw(img)
    d.ellipse([120, 80, 280, 250], fill=skin)
    d.ellipse([70, 250, 330, 470], fill=(235, 235, 240))
    return img


def ensure_account(username, nickname, note, active=True):
    st, data = call("POST", "/register", body={
        "username": username, "password": PW, "nickname": nickname, "apply_note": note,
    })
    if st not in (201, 409):
        raise RuntimeError("register %s: %s %s" % (username, st, data))
    if active:
        sql("UPDATE accounts SET account_status='active' WHERE username='%s'" % username)
    return


def login(username):
    st, data = call("POST", "/login", body={"username": username, "password": PW})
    if st != 200:
        raise RuntimeError("login %s: %s %s" % (username, st, data))
    return data["token"], data["account"]["id"]


def main():
    if "--clean" in sys.argv:
        paths = sql(
            "SELECT storage_path FROM image_blobs b JOIN accounts a ON a.id = b.owner_id "
            "WHERE a.username LIKE 'qa_%'"
        ).split()
        icons = sql(
            "SELECT avatar_object FROM accounts WHERE username LIKE 'qa_%' AND avatar_object IS NOT NULL"
        ).split()
        # 群与群头像：owned by qa_adm
        rooms = sql(
            "SELECT id FROM rooms WHERE owner_id IN (SELECT id FROM accounts WHERE username LIKE 'qa_%')"
        ).split()
        for rid in rooms:
            icons += sql("SELECT avatar_object FROM rooms WHERE id=%s AND avatar_object IS NOT NULL" % rid).split()
            sql("DELETE FROM rooms WHERE id=%s" % rid)
        # admin_audit 的 admin_id / target_id 是裸外键（0002_auth.sql，没有 ON DELETE），
        # 不先清掉就会卡在 "update or delete on table accounts violates foreign key
        # constraint admin_audit_target_id_fkey"。其余表都是 CASCADE / SET NULL，无需处理。
        sql(
            "DELETE FROM admin_audit WHERE "
            "admin_id IN (SELECT id FROM accounts WHERE username LIKE 'qa_%') "
            "OR target_id IN (SELECT id FROM accounts WHERE username LIKE 'qa_%')"
        )
        sql("DELETE FROM accounts WHERE username LIKE 'qa_%'")
        for p in paths + icons:
            f = os.path.expanduser("~/dangerous/data") + "/" + p if not p.startswith("/") else p
            if os.path.exists(f):
                os.unlink(f)
        print("cleaned: accounts/rooms/mutes/blobs done")
        return

    # ── 账号 ──
    ensure_account(*ADM, "管理员账号，看后台版面用", active=True)
    ensure_account(*APP, "审批员，看后台版面用", active=True)
    ensure_account(*M1, "普通用户，禁言对象", active=True)
    ensure_account(*M2, "普通用户，群成员", active=True)
    ensure_account(*N1, "想加入这个社区，做点安静的事。", active=False)
    ensure_account(*N2, "朋友推荐来的，平时喜欢拍照和读书。", active=False)

    sql("UPDATE accounts SET role='admin' WHERE username='%s'" % ADM[0])
    sql("UPDATE accounts SET role='approver' WHERE username='%s'" % APP[0])
    sql("UPDATE accounts SET role='user' WHERE username IN ('%s','%s')" % (M1[0], M2[0]))
    sql("UPDATE accounts SET role='user' WHERE username IN ('%s','%s')" % (N1[0], N2[0]))

    # 头像：让列表里的人有脸，不是一排首字母
    for u, bg, skin in [
        (ADM[0], (86, 104, 130), (240, 214, 190)),
        (APP[0], (72, 96, 84), (232, 200, 176)),
        (M1[0], (140, 106, 92), (245, 220, 198)),
        (M2[0], (92, 92, 120), (238, 208, 186)),
    ]:
        tok, _ = login(u)
        upload(tok, "/me/avatar", "a.png", jpeg(portrait(bg, skin)))

    tok, adm_id = login(ADM[0])

    # ── 聊天群 ──
    rooms = [
        ("周末爬山群", "每周六早上七点半出发，路线大家轮流出。", (58, 92, 74), (232, 238, 226), "hills"),
        ("读书会 · 深夜书房", "每月一本书，月末的周四晚上聊两小时。", (74, 66, 96), (226, 216, 236), "book"),
        ("产品讨论组", "需求、原型、上线节奏，都在这里吵。", (52, 78, 104), (214, 230, 244), "ring"),
    ]
    made = []
    for name, desc, bg, fg, mood in rooms:
        st, data = call("POST", "/rooms", token=tok, body={"name": name})
        if st != 201:
            raise RuntimeError("create room %s: %s %s" % (name, st, data))
        rid = data["id"]
        call("PATCH", "/rooms/%d" % rid, token=tok, body={"description": desc})
        upload(tok, "/rooms/%d/avatar" % rid, "g.png", jpeg(group_icon(bg, fg, mood)))
        made.append(rid)

    # 成员：直接用 SQL 落 membership（走邀请流程会停在「待接受」，人数不变）
    members = {
        made[0]: [ADM[0], APP[0], M1[0], M2[0]],
        made[1]: [ADM[0], M2[0]],
        made[2]: [ADM[0], APP[0], M1[0]],
    }
    for rid, users in members.items():
        for u in users:
            uid = sql("SELECT id FROM accounts WHERE username='%s'" % u)
            role = "owner" if u == ADM[0] else "member"
            sql(
                "INSERT INTO room_members (room_id, account_id, role) VALUES (%d, %s, '%s') "
                "ON CONFLICT DO NOTHING" % (rid, uid, role)
            )
    for rid in made:
        sql("UPDATE rooms SET max_members = 2000 WHERE id=%d" % rid)

    # ── 禁言：一条房间级、一条全局 ──
    m1_id = sql("SELECT id FROM accounts WHERE username='%s'" % M1[0])
    call("POST", "/admin/mutes", token=tok, body={
        "account_id": int(m1_id), "scope": "room", "room_id": made[0],
        "reason": "在群里连续刷屏", "duration": 86400,
    })
    m2_id = sql("SELECT id FROM accounts WHERE username='%s'" % M2[0])
    call("POST", "/admin/mutes", token=tok, body={
        "account_id": int(m2_id), "scope": "global", "reason": "发布违规外链", "duration": 604800,
    })

    # ── 审计日志：审批 / 设角色 / 禁言都会留痕 ──
    call("POST", "/admin/review", token=tok, body={"username": N2[0], "action": "approve"})
    call("POST", "/admin/review", token=tok, body={"username": N1[0], "action": "reject"})
    call("POST", "/admin/set-role", token=tok, body={"username": APP[0], "role": "approver"})
    # 审批完再把 N1 打回待审，让「待审批申请」面板里有人
    sql("UPDATE accounts SET account_status='pending' WHERE username='%s'" % N1[0])

    # ── 敏感词：几条不同分类 ──
    for term, rule_type, scope in [
        ("违禁词甲", "replace", "message"),
        ("违禁词乙", "reject", "username"),
        ("违禁词丙", "replace", "message"),
    ]:
        call("POST", "/admin/sensitive-words", token=tok, body={
            "term": term, "rule_type": rule_type, "scope": scope, "enabled": True,
        })

    print("DONE accounts=%s rooms=%s" % (",".join([ADM[0], APP[0], M1[0], M2[0], N1[0], N2[0]]), made))
    print("admin: %s / %s" % (ADM[0], PW))


if __name__ == "__main__":
    main()
