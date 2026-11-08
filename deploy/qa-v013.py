#!/usr/bin/env python3
"""v0.13.0 / v0.13.1 七项功能的端到端验收。在树莓派上直连 127.0.0.1:8081 运行。

覆盖：消息撤回（越权 / 超时 / 幂等 / 密文真被覆写 / 历史里仍可见）、
      会话置顶与免打扰（排序 + 只看自己 + 增量更新不互相覆盖）、
      群公告（权限 / 长度 / 随会话列表下发）、
      群管理员（设 / 取消 / 越权 / 不能改群主 / 权限放宽一档）、
      管理员重置密码（一次性口令 / 旧 token 与旧密码同时失效 / 强制改密）。

为什么必须真打接口：admin_audit.action 的 CHECK 枚举、外键、唯一索引这类错误
编译期一律看不出来 —— v0.13.0 正是栽在这里：审计动作名不在枚举里，
整笔事务被约束挡下，接口 500 而密码根本没被重置。

跑完自动清理测试数据（消息 → 房间 → 审计 → 账号）。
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

PW = "QaV13!Pass2026"
NEW_PW = "QaV13!Temp2026"
OWNER = ("qa_v13_owner", "验收群主")
M1 = ("qa_v13_m1", "验收成员甲")
M2 = ("qa_v13_m2", "验收成员乙")
ROOM_NAME = "qa13 验收群"

results = []


def check(name, ok, detail=""):
    results.append((name, bool(ok), detail))
    print(("PASS " if ok else "FAIL ") + name + (("  → " + str(detail)) if detail and not ok else ""))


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


def code_of(data):
    """错误体是 {"error": {"code": "...", "message": "..."}}。"""
    err = data.get("error")
    return err.get("code") if isinstance(err, dict) else err


def register(pair):
    st, data = call("POST", "/register", body={
        "username": pair[0], "password": PW, "nickname": pair[1],
        "apply_note": "v0.13 验收专用账号，跑完即删",
    })
    return st in (201, 409), (st, data)


def login(pair, password=None):
    return call("POST", "/login", body={"username": pair[0], "password": password or PW})


def send_room_text(token, room_id, text):
    return call("POST", "/messages", token, {
        "client_msg_id": "qa13_" + os.urandom(6).hex(),
        "conversation_type": "room", "kind": "text", "text": text,
        "room_id": room_id, "device_key": "qa13-device",
    })


def conversations(token):
    st, data = call("GET", "/conversations", token)
    return st, data.get("conversations", [])


def main():
    # ── 0) 造账号 ────────────────────────────────────────────
    for pair in (OWNER, M1, M2):
        ok, info = register(pair)
        check("注册 " + pair[0], ok, info)
    # 直接激活，避免动真实管理员口令
    sql("UPDATE accounts SET account_status='active' WHERE username LIKE 'qa\\_v13\\_%'")

    tokens, ids = {}, {}
    for key, pair in (("owner", OWNER), ("m1", M1), ("m2", M2)):
        st, data = login(pair)
        check("登录 " + pair[0], st == 200, (st, data))
        if st != 200:
            print(json.dumps(results, ensure_ascii=False))
            sys.exit(1)
        tokens[key] = data["token"]
        ids[key] = data["account"]["id"]
    O, A, B = tokens["owner"], tokens["m1"], tokens["m2"]

    # ── 1) 建房 + 拉人（直接写表，避开邀请流程）─────────────
    st, room = call("POST", "/rooms", O, {"name": ROOM_NAME})
    check("创建聊天群", st == 201, (st, room))
    room_id = room.get("id", 0)
    for acc in (ids["m1"], ids["m2"]):
        sql("INSERT INTO room_members (room_id, account_id, role) VALUES (%d,%d,'member') "
            "ON CONFLICT (room_id, account_id) DO UPDATE SET role='member', left_at=NULL"
            % (room_id, acc))
    st, detail = call("GET", "/rooms/%d" % room_id, O)
    check("群成员 3 人", st == 200 and detail.get("member_count") == 3, (st, detail.get("member_count")))

    # ── 2) 消息撤回 ─────────────────────────────────────────
    st, msg = send_room_text(O, room_id, "qa13 这条等会儿要撤回")
    if st not in (200, 201):
        print("发消息失败，后续撤回无法验证：", st, msg)
        sys.exit(1)
    mid = msg.get("message_id", "")
    check("群主发送消息", st in (200, 201), (st, msg))
    check("新消息 recalled=false", msg.get("recalled") is False, msg.get("recalled"))

    st, data = call("POST", "/messages/%s/recall" % mid, A)
    check("别人不能撤回我的消息（403 not_sender）",
          st == 403 and code_of(data) == "not_sender", (st, data))

    st, data = call("POST", "/messages/%s/recall" % mid, O)
    check("本人撤回成功", st == 200 and data.get("recalled") is True, (st, data))
    check("撤回后 text 为空串", data.get("text") == "", data.get("text"))
    check("撤回后 blob_id 为 null", data.get("blob_id") is None, data.get("blob_id"))

    row = sql("SELECT octet_length(content_cipher), coalesce(blob_id::text,'-'), "
              "(recalled_at IS NOT NULL) FROM messages WHERE message_id='%s'" % mid)
    parts = row.split("|")
    cipher_len = int(parts[0]) if parts and parts[0].isdigit() else -1
    blob = parts[1] if len(parts) > 1 else "?"
    recalled = parts[2] if len(parts) > 2 else "?"
    check("数据库里 recalled_at 已写", recalled == "t", row)
    check("数据库里 blob_id 已断开", blob == "-", blob)
    # 「真撤回」的硬证据：密文被换成了空串的密文（1 字节 ver + 12 nonce + 16 tag = 29）
    check("数据库里密文已被覆写（只剩空串密文，29 字节）", cipher_len == 29, cipher_len)

    st, data = call("POST", "/messages/%s/recall" % mid, O)
    check("重复撤回幂等（仍 200）", st == 200 and data.get("recalled") is True, (st, data))

    st, old = send_room_text(O, room_id, "qa13 这条会超时")
    old_id = old.get("message_id", "")
    sql("UPDATE messages SET created_at = now() - interval '3 minutes' WHERE message_id='%s'" % old_id)
    st, data = call("POST", "/messages/%s/recall" % old_id, O)
    check("超 2 分钟撤回被拒（409 recall_expired）",
          st == 409 and code_of(data) == "recall_expired", (st, data))

    st, data = call("POST", "/messages/nope_not_exist/recall", O)
    check("不存在的消息（404）", st == 404, (st, data))

    st, data = call("GET", "/messages/history?conversation_type=room&room_id=%d&limit=50" % room_id, A)
    got = [m for m in data.get("messages", []) if m.get("message_id") == mid]
    check("历史里仍能查到这条且标记已撤回",
          bool(got) and got[0].get("recalled") is True, got)

    # ── 3) 会话置顶 + 免打扰 ────────────────────────────────
    rkey = "r:%d" % room_id
    # 让 m1 与 m2 成为好友并发一条私聊，制造第二个会话（否则「置顶排第一」无从验证）
    call("POST", "/friend-requests", A, {"to_account_id": ids["m2"], "note": "qa13 互加"})
    st, box = call("GET", "/friend-requests?box=inbox", B)
    pend = [r for r in box.get("requests", []) if r.get("status") == "pending"]
    if pend:
        call("POST", "/friend-requests/%d/accept" % pend[0]["id"], B)
    st, _ = call("POST", "/messages", A, {
        "client_msg_id": "qa13_dm_" + os.urandom(4).hex(), "conversation_type": "direct",
        "kind": "text", "text": "qa13 私聊，用来占列表位置",
        "peer_id": ids["m2"], "device_key": "qa13-device",
    })
    check("m1 → m2 私聊发送成功", st in (200, 201), st)

    st, convs = conversations(A)
    keys = [c["conversation_key"] for c in convs]
    check("m1 有两个会话（群 + 私聊）", rkey in keys and len(convs) >= 2, keys)
    check("默认都不置顶不静音",
          all(not c["pinned"] and not c["muted"] for c in convs),
          [(c["conversation_key"], c["pinned"], c["muted"]) for c in convs])

    st, data = call("POST", "/conversations/prefs", A, {"conversation_key": rkey, "pinned": True})
    check("置顶群会话", st == 200 and data.get("pinned") is True, (st, data))

    st, convs = conversations(A)
    check("置顶后排到第一位",
          bool(convs) and convs[0]["conversation_key"] == rkey,
          [c["conversation_key"] for c in convs])
    check("置顶项 pinned=true", bool(convs) and convs[0]["pinned"] is True,
          convs[0].get("pinned") if convs else None)

    st, data = call("POST", "/conversations/prefs", A, {"conversation_key": rkey, "muted": True})
    check("群会话开免打扰", st == 200 and data.get("muted") is True, (st, data))
    check("只改 muted 不会顺手把 pinned 清掉", data.get("pinned") is True, data)

    st, convs_b = conversations(B)
    b_room = [c for c in convs_b if c["conversation_key"] == rkey]
    check("别人的视图不受我置顶影响",
          bool(b_room) and b_room[0]["pinned"] is False and b_room[0]["muted"] is False,
          b_room[0] if b_room else None)

    st, data = call("POST", "/conversations/prefs", A, {"conversation_key": "d:1:2", "pinned": True})
    check("不能给不参与的会话写偏好（403）", st == 403, (st, data))
    st, data = call("POST", "/conversations/prefs", A, {"conversation_key": rkey})
    check("什么都不传被拒（400）", st == 400, (st, data))

    st, data = call("POST", "/conversations/prefs", A, {"conversation_key": rkey, "pinned": False})
    check("取消置顶", st == 200 and data.get("pinned") is False, (st, data))
    check("取消置顶后仍是免打扰", data.get("muted") is True, data)
    call("POST", "/conversations/prefs", A, {"conversation_key": rkey, "pinned": True})

    # ── 4) 群公告 ──────────────────────────────────────────
    st, data = call("PATCH", "/rooms/%d" % room_id, O, {"announcement": "qa13 周六 8:30 地铁站集合"})
    check("群主写公告",
          st == 200 and data.get("announcement") == "qa13 周六 8:30 地铁站集合", (st, data))
    check("公告带更新时间", bool(data.get("announcement_updated_at")),
          data.get("announcement_updated_at"))

    st, detail = call("GET", "/rooms/%d" % room_id, B)
    check("成员读得到公告",
          detail.get("announcement") == "qa13 周六 8:30 地铁站集合", detail.get("announcement"))

    st, convs = conversations(B)
    b_room = [c for c in convs if c["conversation_key"] == rkey]
    check("会话列表里的房间视图带着公告",
          bool(b_room) and (b_room[0].get("room") or {}).get("announcement") == "qa13 周六 8:30 地铁站集合",
          b_room[0].get("room") if b_room else None)

    st, data = call("PATCH", "/rooms/%d" % room_id, A, {"announcement": "成员想改公告"})
    check("普通成员不能改公告（403）", st == 403, (st, data))

    st, data = call("PATCH", "/rooms/%d" % room_id, O, {"announcement": "字" * 501})
    check("公告超 500 字被拒（400 invalid_room_announcement）",
          st == 400 and code_of(data) == "invalid_room_announcement", (st, data))

    st, data = call("PATCH", "/rooms/%d" % room_id, O, {"announcement": ""})
    check("公告可清空", st == 200 and data.get("announcement") == "", (st, data))
    call("PATCH", "/rooms/%d" % room_id, O, {"announcement": "qa13 周六 8:30 地铁站集合"})

    # ── 5) 群管理员 ────────────────────────────────────────
    st, data = call("POST", "/rooms/%d/members/%d/role" % (room_id, ids["m2"]), O, {"role": "admin"})
    check("群主设 m2 为管理员", st == 200 and data.get("role") == "admin", (st, data))

    st, detail = call("GET", "/rooms/%d" % room_id, O)
    roles = {m["user"]["id"]: m["role"] for m in detail.get("members", [])}
    check("m2 的角色已是 admin", roles.get(ids["m2"]) == "admin", roles)

    # 群管理员现在能改群资料（权限放宽一档）
    st, data = call("PATCH", "/rooms/%d" % room_id, B, {"description": "qa13 管理员改的群说明"})
    check("群管理员可改群说明",
          st == 200 and data.get("description") == "qa13 管理员改的群说明", (st, data))
    st, data = call("PATCH", "/rooms/%d" % room_id, B, {"name": "qa13 管理员改群名"})
    check("群管理员可改群名", st == 200 and data.get("name") == "qa13 管理员改群名", (st, data))

    st, data = call("POST", "/rooms/%d/members/%d/role" % (room_id, ids["m1"]), B, {"role": "admin"})
    check("群管理员不能任命别人（403）", st == 403, (st, data))

    st, data = call("POST", "/rooms/%d/members/%d/role" % (room_id, ids["m1"]), A, {"role": "admin"})
    check("普通成员不能设管理员（403）", st == 403, (st, data))

    st, data = call("POST", "/rooms/%d/members/%d/role" % (room_id, ids["owner"]), O, {"role": "member"})
    check("不能给自己设角色（400 invalid_target）",
          st == 400 and code_of(data) == "invalid_target", (st, data))

    st, data = call("POST", "/rooms/%d/members/%d/role" % (room_id, ids["m2"]), O, {"role": "owner"})
    check("role 只接受 admin/member（400 invalid_role）",
          st == 400 and code_of(data) == "invalid_role", (st, data))

    st, data = call("POST", "/rooms/%d/members/%d/role" % (room_id, 999999), O, {"role": "admin"})
    check("非成员（404）", st == 404, (st, data))

    st, data = call("POST", "/rooms/%d/members/%d/role" % (room_id, ids["m2"]), O, {"role": "member"})
    check("取消管理员", st == 200 and data.get("role") == "member", (st, data))
    st, detail = call("GET", "/rooms/%d" % room_id, O)
    roles = {m["user"]["id"]: m["role"] for m in detail.get("members", [])}
    check("m2 已回到 member", roles.get(ids["m2"]) == "member", roles)

    audit = sql("SELECT count(*) FROM admin_audit WHERE detail LIKE '%%\"room_id\":%d}%%'" % room_id)
    check("角色变更写了审计（0016 放行 room_role_*）",
          audit.isdigit() and int(audit) >= 2, audit)

    # ── 6) 管理员重置密码 ──────────────────────────────────
    # 把 m2 提成站点管理员（改库即可，不动真实 admin 的口令）
    sql("UPDATE accounts SET role='admin' WHERE id=%d" % ids["m2"])
    st, data = login(M2)
    check("m2 以站点管理员身份重新登录",
          st == 200 and data["account"]["role"] == "admin", st)
    if st != 200:
        print("m2 提权失败，跳过重置密码用例")
    else:
        BADM = data["token"]

        st, data = call("POST", "/admin/users/%d/reset-password" % ids["m1"], BADM)
        check("管理员重置 m1 的密码", st == 200, (st, data))
        temp = data.get("temp_password", "")
        check("返回 12 位一次性口令", len(temp) == 12, len(temp))
        check("口令不含易混字符 0/O/1/l/I", not any(c in temp for c in "0O1lI"), temp)
        check("self=false（重置的是别人）", data.get("self") is False, data.get("self"))
        check("返回的 username 正确", data.get("username") == M1[0], data.get("username"))

        st, data = call("GET", "/me", A)
        check("m1 的旧 token 已失效（401）", st == 401, (st, data))

        st, data = login(M1)
        check("m1 的旧密码登不进来（401）", st == 401, (st, data))

        st, data = login(M1, temp)
        check("用一次性口令能登录", st == 200, (st, data))
        check("登录后被要求改密", data.get("must_change_password") is True,
              data.get("must_change_password"))
        A = data["token"]

        st, data = call("POST", "/change-password", A, {"old_password": temp, "new_password": NEW_PW})
        check("改掉临时口令", st in (200, 204), (st, data))
        st, data = login(M1, NEW_PW)
        check("新密码可登录且不再要求改密",
              st == 200 and data.get("must_change_password") is False,
              (st, data.get("must_change_password")))
        A = data["token"]

        audit = sql("SELECT count(*) FROM admin_audit WHERE action='reset_password' AND target_id=%d"
                    % ids["m1"])
        check("重置密码写了审计（0016 放行 reset_password）",
              audit.isdigit() and int(audit) >= 1, audit)

        st, data = call("POST", "/admin/users/999999/reset-password", BADM)
        check("重置不存在的账号（404）", st == 404, (st, data))

        st, data = call("POST", "/admin/users/%d/reset-password" % ids["m2"], BADM)
        check("可以重置自己，且 self=true",
              st == 200 and data.get("self") is True, (st, data))

    # ── 7) 清理 ───────────────────────────────────────────
    sql("DELETE FROM messages WHERE sender_id IN "
        "(SELECT id FROM accounts WHERE username LIKE 'qa\\_v13\\_%')")
    sql("DELETE FROM rooms WHERE owner_id IN "
        "(SELECT id FROM accounts WHERE username LIKE 'qa\\_v13\\_%')")
    sql("DELETE FROM admin_audit WHERE admin_id IN "
        "(SELECT id FROM accounts WHERE username LIKE 'qa\\_v13\\_%') "
        "OR target_id IN (SELECT id FROM accounts WHERE username LIKE 'qa\\_v13\\_%')")
    sql("DELETE FROM accounts WHERE username LIKE 'qa\\_v13\\_%'")
    left = sql("SELECT count(*) FROM accounts WHERE username LIKE 'qa\\_v13\\_%'")
    check("测试数据已清理", left == "0", left)

    failed = [r for r in results if not r[1]]
    print("\n==== 结果：%d 通过 / %d 失败 ====" % (len(results) - len(failed), len(failed)))
    for name, ok, detail in failed:
        print("  FAILED: %s → %s" % (name, detail))
    sys.exit(0 if not failed else 1)


if __name__ == "__main__":
    main()
