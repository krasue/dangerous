#!/usr/bin/env python3
"""v0.13.0 界面验收用的最小数据面。在树莓派上直连 127.0.0.1:8081 运行。

造出「一眼能看出对不对」的场景：
  · 4 个账号：群主 / 两个群成员 / 站点管理员
  · 1 个聊天群「周末爬山队」：带公告、群说明、3 名成员
  · 群内 5 条消息，其中 1 条已撤回（要看得到那条居中灰字）
  · 群主侧：群会话置顶 + 有未读、私聊会话免打扰 + 有未读（要看到小圆点）

用法：
  python3 qa-v013-ui.py          # 建数据
  python3 qa-v013-ui.py --clean  # 删数据

密码统一 QaV13!Ui2026。跑完请在浏览器里登录 qa13_ui_a 逐页看版面。
"""
import json
import os
import subprocess
import sys
import urllib.error
import urllib.request

BASE = "http://127.0.0.1:8081/api/v1"
ENV = os.path.expanduser("~/.config/dangerous/server.env")
DSN = ""
for line in open(ENV, encoding="utf-8"):
    if line.startswith("DANGEROUS_DB_DSN="):
        DSN = line.split("=", 1)[1].strip()
        break

PW = "QaV13!Ui2026"
A = ("qa13_ui_a", "<OWNER_NAME>")
B = ("qa13_ui_b", "小林同学")
C = ("qa13_ui_c", "陈默")
ADM = ("qa13_ui_adm", "Dr.阿甘")
ROOM_NAME = "周末爬山队"
ANNOUNCE = "本周六 8:30 地铁 2 号线北新泾站 2 号口集合，带够水，穿防滑鞋。下雨顺延一周。"
DESC = "只聊周末爬山与露营，广告一律移除。"


def sql(q):
    r = subprocess.run(["psql", DSN, "-tAc", q], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError(r.stderr.strip() + "\nSQL: " + q)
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


def login(pair):
    st, data = call("POST", "/login", body={"username": pair[0], "password": PW})
    if st != 200:
        raise RuntimeError("登录失败 %s：%s %s" % (pair[0], st, data))
    return data["token"], data["account"]["id"]


def send(token, text, room_id=None, peer_id=None, client=None):
    body = {
        "client_msg_id": client or ("ui13_" + os.urandom(6).hex()),
        "conversation_type": "room" if room_id else "direct",
        "kind": "text", "text": text, "device_key": "qa13-ui-device",
    }
    if room_id:
        body["room_id"] = room_id
    if peer_id:
        body["peer_id"] = peer_id
    st, data = call("POST", "/messages", token, body)
    if st not in (200, 201):
        raise RuntimeError("发消息失败：%s %s" % (st, data))
    return data


def clean():
    sql("DELETE FROM messages WHERE sender_id IN "
        "(SELECT id FROM accounts WHERE username LIKE 'qa13\\_ui\\_%')")
    sql("DELETE FROM rooms WHERE owner_id IN "
        "(SELECT id FROM accounts WHERE username LIKE 'qa13\\_ui\\_%')")
    sql("DELETE FROM admin_audit WHERE admin_id IN "
        "(SELECT id FROM accounts WHERE username LIKE 'qa13\\_ui\\_%') "
        "OR target_id IN (SELECT id FROM accounts WHERE username LIKE 'qa13\\_ui\\_%')")
    sql("DELETE FROM accounts WHERE username LIKE 'qa13\\_ui\\_%'")
    print("已清理：剩余 qa13_ui_ 账号数 =",
          sql("SELECT count(*) FROM accounts WHERE username LIKE 'qa13\\_ui\\_%'"))


def seed():
    clean()
    for pair in (A, B, C, ADM):
        st, data = call("POST", "/register", body={
            "username": pair[0], "password": PW, "nickname": pair[1],
            "apply_note": "v0.13 界面验收专用账号，跑完即删",
        })
        print("注册", pair[0], st)
    sql("UPDATE accounts SET account_status='active' WHERE username LIKE 'qa13\\_ui\\_%'")
    # 站点管理员：直接改库，不动真实 admin 的口令
    sql("UPDATE accounts SET role='admin' WHERE username='qa13_ui_adm'")

    ta, ida = login(A)
    tb, idb = login(B)
    tc, idc = login(C)
    login(ADM)

    st, room = call("POST", "/rooms", ta, {"name": ROOM_NAME})
    if st != 201:
        raise RuntimeError("建房失败：%s %s" % (st, room))
    rid = room["id"]
    for acc in (idb, idc):
        sql("INSERT INTO room_members (room_id, account_id, role) VALUES (%d,%d,'member') "
            "ON CONFLICT (room_id, account_id) DO UPDATE SET role='member', left_at=NULL"
            % (rid, acc))

    st, data = call("PATCH", "/rooms/%d" % rid, ta,
                    {"announcement": ANNOUNCE, "description": DESC})
    print("群资料", st, data.get("name"))

    # 对话：留一点「像真的」的上下文
    send(tb, "这周六还爬山吗？", room_id=rid)
    send(ta, "爬，老时间老地方，我把公告更新了", room_id=rid)
    doomed = send(ta, "这条是发错的，等会儿撤回", room_id=rid)
    st, _ = call("POST", "/messages/%s/recall" % doomed["message_id"], ta)
    print("撤回", st)
    send(tb, "收到，周六见", room_id=rid)
    send(tc, "我也去，带个新朋友", room_id=rid)

    # 私聊：好友关系 + 一条对方发来的消息（制造未读，用来展示免打扰小圆点）
    call("POST", "/friend-requests", ta, {"to_account_id": idb, "note": "ui 互加"})
    st, box = call("GET", "/friend-requests?box=inbox", tb)
    pend = [r for r in box.get("requests", []) if r.get("status") == "pending"]
    if pend:
        call("POST", "/friend-requests/%d/accept" % pend[0]["id"], tb)
    send(ta, "群公告我改了，你看下时间对不对", peer_id=idb)
    send(tb, "看了，没问题", peer_id=ida)

    # 偏好：群会话置顶、私聊免打扰
    rkey = "r:%d" % rid
    dkey = "d:%d:%d" % (min(ida, idb), max(ida, idb))
    print("置顶", call("POST", "/conversations/prefs", ta,
                    {"conversation_key": rkey, "pinned": True})[0])
    print("免打扰", call("POST", "/conversations/prefs", ta,
                      {"conversation_key": dkey, "muted": True})[0])

    print("\n完成。用 qa13_ui_a / %s 登录；群 id = %d" % (PW, rid))


if __name__ == "__main__":
    if "--clean" in sys.argv:
        clean()
    else:
        seed()
