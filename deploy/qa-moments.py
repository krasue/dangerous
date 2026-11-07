#!/usr/bin/env python3
"""朋友圈（v0.10.0）端到端验收。在树莓派上直连 127.0.0.1:8081 运行。

覆盖：发布 / 好友可见 / 非好友不可见 / 仅自己可见 / 点赞 / 评论 /
      图片上传与下载鉴权 / 越权删除被拒 / 作者删除成功。
跑完自动清理测试账号（级联删除动态、点赞、评论、blob 元数据）。
"""
import base64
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

PW = "QaMoments!2026"
USERS = {
    "a": ("qa_moments_a", "朋友圈QA甲"),
    "b": ("qa_moments_b", "朋友圈QA乙"),
    "c": ("qa_moments_c", "朋友圈QA丙"),
}
PNG_1X1 = base64.b64decode(
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
)

results = []


def check(name, ok, detail=""):
    results.append((name, bool(ok), detail))
    print(("PASS " if ok else "FAIL ") + name + (("  → " + str(detail)) if detail and not ok else ""))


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


def upload(token, path, filename, content, extra=None):
    boundary = "----qaMomentsBoundary"
    parts = []
    for k, v in (extra or {}).items():
        parts.append(
            ("--" + boundary + "\r\nContent-Disposition: form-data; name=\"" + k + "\"\r\n\r\n" + str(v) + "\r\n").encode()
        )
    parts.append(
        (
            "--" + boundary + "\r\nContent-Disposition: form-data; name=\"file\"; filename=\""
            + filename
            + "\"\r\nContent-Type: image/png\r\n\r\n"
        ).encode()
    )
    parts.append(content)
    parts.append(("\r\n--" + boundary + "--\r\n").encode())
    body = b"".join(parts)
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


def feed_texts(token, author_id=0):
    q = "/moments?limit=50" + (("&author_id=" + str(author_id)) if author_id else "")
    st, data = call("GET", q, token)
    if st != 200:
        return st, []
    return st, [m.get("text", "") for m in data.get("moments", [])]


def main():
    # 1) 注册三个账号（已存在则跳过）
    for key, (username, nickname) in USERS.items():
        st, data = call(
            "POST",
            "/register",
            body={
                "username": username,
                "password": PW,
                "nickname": nickname,
                "apply_note": "朋友圈功能验收专用账号，跑完即删",
            },
        )
        check("注册 " + username, st in (201, 409), (st, data))

    # 2) 直接激活（不走管理员审批，避免动真实管理员口令）
    # 注意：username_norm 是「六步归一化」后的值，下划线会被去掉（qa_moments_a → qamomentsa），
    # 所以这里按原始 username 匹配，别用 norm 列。
    sql("UPDATE accounts SET account_status='active' WHERE username LIKE 'qa_moments_%'")

    tokens = {}
    ids = {}
    for key, (username, _) in USERS.items():
        st, data = call("POST", "/login", body={"username": username, "password": PW})
        check("登录 " + username, st == 200, (st, data))
        if st != 200:
            print(json.dumps(results, ensure_ascii=False))
            sys.exit(1)
        tokens[key] = data["token"]
        ids[key] = data["account"]["id"]

    A, B, C = tokens["a"], tokens["b"], tokens["c"]

    # 3) A 与 B 互加好友（C 保持陌生人）
    st, data = call("POST", "/friend-requests", A, {"to_account_id": ids["b"], "note": "qa 互加"})
    check("A→B 好友申请", st in (200, 201), (st, data))
    st, box = call("GET", "/friend-requests?box=inbox", B)
    pending = [r for r in box.get("requests", []) if r.get("status") == "pending"]
    check("B 收到待处理申请", len(pending) >= 1, pending)
    if pending:
        st, data = call("POST", "/friend-requests/%d/accept" % pending[0]["id"], B)
        check("B 同意好友申请", st == 200, (st, data))

    # 4) A 发「好友可见」动态
    st, m_friends = call(
        "POST", "/moments", A, {"text": "qa_moment_friends 今天天气不错", "blob_ids": [], "visibility": "friends"}
    )
    check("A 发布好友可见动态", st == 201, (st, m_friends))
    mid_friends = m_friends.get("moment_id", "")

    # 5) A 发「仅自己可见」动态
    st, m_private = call(
        "POST", "/moments", A, {"text": "qa_moment_private 只有我看得到", "blob_ids": [], "visibility": "private"}
    )
    check("A 发布仅自己可见动态", st == 201, (st, m_private))
    mid_private = m_private.get("moment_id", "")

    # 6) 可见性：B 能看到好友动态、看不到私密动态；C 什么都看不到
    st, texts_b = feed_texts(B)
    check("B 能看到 A 的好友动态", any("qa_moment_friends" in t for t in texts_b), texts_b)
    check("B 看不到 A 的私密动态", not any("qa_moment_private" in t for t in texts_b), texts_b)
    st, texts_c = feed_texts(C)
    check("C（非好友）看不到 A 的任何动态",
          not any("qa_moment_friends" in t or "qa_moment_private" in t for t in texts_c), texts_c)
    st, texts_a = feed_texts(A)
    check("A 自己能同时看到两条", any("qa_moment_friends" in t for t in texts_a)
          and any("qa_moment_private" in t for t in texts_a), texts_a)

    # 7) 点赞
    st, data = call("POST", "/moments/%s/like" % mid_friends, B, {})
    check("B 点赞", st == 200 and data.get("liked") is True, (st, data))
    st, data = call("POST", "/moments/%s/like" % mid_friends, B, {})
    check("B 再点一次 = 取消赞（幂等切换）", st == 200 and data.get("liked") is False, (st, data))
    st, data = call("POST", "/moments/%s/like" % mid_friends, B, {})
    check("B 重新点赞", st == 200 and data.get("liked") is True, (st, data))

    st, feed = call("GET", "/moments?limit=50", A)
    target = [m for m in feed.get("moments", []) if m.get("moment_id") == mid_friends]
    check("A 侧看到 1 个赞", target and len(target[0].get("likes", [])) == 1, target)

    # 8) 评论
    st, c1 = call("POST", "/moments/%s/comments" % mid_friends, B, {"text": "qa 评论第一条"})
    check("B 评论成功", st == 201 and c1.get("text") == "qa 评论第一条", (st, c1))
    comment_id = c1.get("comment_id", "")

    st, feed = call("GET", "/moments?limit=50", A)
    target = [m for m in feed.get("moments", []) if m.get("moment_id") == mid_friends]
    check("A 侧看到评论", target and any(c.get("text") == "qa 评论第一条" for c in target[0].get("comments", [])), target)

    # 9) 图片：B 上传并发布带图动态
    st, up = upload(B, "/moments/images", "qa.png", PNG_1X1)
    check("B 上传朋友圈图片", st == 201 and up.get("blob_id", "").startswith("blob_"), (st, up))
    blob = up.get("blob_id", "")

    st, m_img = call("POST", "/moments", B, {"text": "qa_moment_image 带图动态", "blob_ids": [blob]})
    check("B 发布带图动态", st == 201 and m_img.get("images") == [blob], (st, m_img))

    # 下载鉴权：A（好友）200，C（非好友）403/404
    def get_image(token):
        req = urllib.request.Request(BASE + "/images/" + blob)
        req.add_header("Authorization", "Bearer " + token)
        try:
            with urllib.request.urlopen(req) as resp:
                return resp.status, resp.headers.get("Content-Type", "")
        except urllib.error.HTTPError as e:
            return e.code, ""

    st_a, ct_a = get_image(A)
    check("A 能看好友动态里的图", st_a == 200 and ct_a.startswith("image/"), (st_a, ct_a))
    st_c, _ = get_image(C)
    check("C（非好友）取图被拒", st_c in (403, 404), st_c)

    # 10) 越权删除被拒，作者删除成功
    st, data = call("DELETE", "/moments/%s" % mid_friends, B)
    check("B 删 A 的动态被拒", st == 403, (st, data))

    st, data = call("DELETE", "/moments/%s/comments/%s" % (mid_friends, comment_id), C)
    check("C 删别人的评论被拒", st in (403, 404), (st, data))

    st, data = call("DELETE", "/moments/%s/comments/%s" % (mid_friends, comment_id), A)
    check("A（动态作者）可删自己动态下的评论", st == 200, (st, data))

    st, data = call("DELETE", "/moments/%s" % mid_friends, A)
    check("A 删自己的动态", st == 200, (st, data))

    _, texts_b = feed_texts(B)
    check("删除后 B 的 feed 不再有它", not any("qa_moment_friends" in t for t in texts_b), texts_b)

    # 11) 非法输入
    st, data = call("POST", "/moments", A, {"text": "", "blob_ids": []})
    check("空动态被拒", st == 400, (st, data))
    st, data = call("POST", "/moments", A, {"text": "x" * 2001})
    check("超 2000 字被拒", st == 400, (st, data))
    st, data = call("POST", "/moments", A, {"text": "冒充别人的图", "blob_ids": [blob]})
    check("引用别人的 blob 被拒", st == 400, (st, data))
    st, data = call("POST", "/moments", C, {"text": "qa 点赞越权测试"})
    c_mid = data.get("moment_id", "") if st == 201 else ""
    st, data = call("POST", "/moments/%s/like" % mid_private, B, {})
    check("B 对 A 的私密动态不可点赞", st in (403, 404), (st, data))

    # 12) 清理：删测试账号（级联清动态/点赞/评论/blob 元数据），再删磁盘对象
    paths = sql(
        "SELECT storage_path FROM image_blobs b JOIN accounts a ON a.id = b.owner_id "
        "WHERE a.username LIKE 'qa_moments_%'"
    )
    sql("DELETE FROM accounts WHERE username LIKE 'qa_moments_%'")
    left = sql("SELECT count(*) FROM accounts WHERE username LIKE 'qa_moments_%'")
    check("测试账号已清理", left == "0", left)
    obj_dir = ""
    for line in open(ENV, encoding="utf-8"):
        if line.startswith("DANGEROUS_OBJECT_DIR="):
            obj_dir = line.split("=", 1)[1].strip()
    if obj_dir:
        for rel in [p for p in paths.splitlines() if p.strip()]:
            fp = os.path.join(obj_dir, rel)
            try:
                os.remove(fp)
            except OSError:
                pass

    failed = [r for r in results if not r[1]]
    print("\n==== 结果：%d 通过 / %d 失败 ====" % (len(results) - len(failed), len(failed)))
    for name, ok, detail in failed:
        print("  FAILED: %s → %s" % (name, detail))
    sys.exit(0 if not failed else 1)


if __name__ == "__main__":
    main()
