#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""v0.38.0 内容互动全网同步验收：树莓派 n0 ↔ 阿里云 n1。

验的是用户那句话：「连朋友圈评论，公众号评论点赞等都要同步。所有都要感觉像一个服务器。」

改造前的实情分两半：
  · 朋友圈的评论/点赞**已经会同步**，但要等 60 秒一轮的 ticker，
    而且落库之后不给浏览器推任何东西 —— 现象是「过了半分钟才出来」+「还要刷新」；
  · 公众号**根本没有评论表和点赞表**，读者只能看不能说。

所以脚本按「一个服务器」的判据写，不看中间状态、只看端到端：

  1. A（家 n0）发朋友圈 → B（家 n1）那台库里有；
  2. B 在 **n1** 评论这条动态 → **n0** 的库里出现（测到达耗时，判据中位 ≤ 3000ms）；
  3. B 在 **n1** 点赞 / 取消赞 → n0 的赞行从「有效」变「墓碑」；
  4. A 在 **n0** 发公众号文章 → n1 的库里有（正文走 article_cursor）；
  5. B 在 **n1** 评论 / 点赞这篇文章 → n0 的库里出现，且两台 GET /articles/{id}
     的 like_count / comment_count **完全相等**（这是「像一台机器」最直接的证据）；
  6. B 删自己的评论 → 两台都软删（deleted_at 非空），不是只在本机消失。

⚠️ 朋友圈与公众号的复制都是**拉模式 + 轻推**。轻推丢了最多退回 60 秒，
   所以这里的等待上限给到 45 秒：偶发一次 40 秒应当记为「轻推丢了」而不是失败。

用法：python3 deploy/qa-v038.py [--keep]
环境变量（可选）：N0 / N1 / SSH0 / SSH1。
"""
import base64
import json
import os
import select
import subprocess
import sys
import time
import urllib.error
import urllib.request

N0 = os.environ.get("N0", "https://<N0_PUBLIC_HOST>")
N1 = os.environ.get("N1", "https://<USER_DOMAIN>")
SSH0 = os.environ.get("SSH0", "pi")
SSH1 = os.environ.get("SSH1", "root@<N1_PUBLIC_IP>")

PW = "QaR9Pass2026"
TAG = "%d" % (int(time.time()) % 100000)
A_USER = "qa_r10_a_" + TAG   # 家节点 n0
B_USER = "qa_r10_b_" + TAG   # 家节点 n1
MOMENT_MARK = "R10Mom%s" % TAG
ARTICLE_TITLE = "R10Art%s" % TAG
COMMENT_MOM = "R10CM%s" % TAG
COMMENT_ART = "R10CA%s" % TAG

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
    """带重试：cpolar 隧道偶发 SSL: UNEXPECTED_EOF，一次失败不等于功能坏。"""
    last = (0, {})
    for i in range(6):
        st, out = _api_once(base, method, path, body, token, timeout)
        last = (st, out)
        if st != 0:
            return st, out
        if i < 5:
            time.sleep(3 + i * 3)
    return last


def _poll_script(sq, node):
    if node == "n0":
        head = "set -a; . ~/.config/dangerous/server.env; set +a\n"
        tail = '  R=$(psql "$DANGEROUS_DB_DSN" -tAq -f /tmp/qa38_poll.sql)\n'
    else:
        head = ""
        tail = '  R=$(su - postgres -c "psql -d dangerous -tAq -f /tmp/qa38_poll.sql")\n'
    return (head
            + "cat > /tmp/qa38_poll.sql <<'SQL'\n%s\nSQL\n" % sq
            + "echo READY\n"
            + "S=$(date +%s%3N)\n"
            + "i=0\n"
            + "while [ $i -lt 900 ]; do\n"
            + tail
            + '  if [ -n "$R" ]; then E=$(date +%s%3N); echo "ARRIVED $((E-S))"; '
              'rm -f /tmp/qa38_poll.sql; exit 0; fi\n'
            + "  i=$((i+1)); sleep 0.05\n"
            + "done\n"
            + "rm -f /tmp/qa38_poll.sql\necho TIMEOUT\n")


def poller_start(host, sq, node):
    p = subprocess.Popen(["ssh", "-o", "ConnectTimeout=20", host, "bash -s"],
                         stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                         stderr=subprocess.PIPE)
    p.stdin.write(_poll_script(sq, node).encode())
    p.stdin.close()
    line = _readline(p, 40)
    if line != "READY":
        try:
            p.kill()
        except Exception:
            pass
        raise RuntimeError("对端轮询器没起来：%r" % (line,))
    return Poller(p)


class Poller:
    """一个「等对端出现某行」的计时器。

    🔴 为什么不能直接用远端 S 到现在的时间：写请求本身走 cpolar 隧道，
    偶发要几秒。若把那几秒算进「跨节点同步延迟」，同一份代码会时而 350ms
    时而 9.8s（真跑撞过），整份验收就没意义了。
    做法：远端从 READY 起表（同一台机器的时钟，无偏移），本地记下
    写请求花了多久，最后从远端差值里减掉 —— 只留「数据从落库到抵达对端」的时间。
    """

    def __init__(self, proc):
        self.p = proc
        self.t = time.time()

    def done(self, timeout=45):
        post_ms = int((time.time() - self.t) * 1000)
        dt = poller_wait(self.p, timeout)
        if dt is None:
            return None
        return max(0, dt - post_ms)


def _readline(p, secs):
    end = time.time() + secs
    while time.time() < end:
        r, _, _ = select.select([p.stdout], [], [], 0.2)
        if not r:
            continue
        line = p.stdout.readline()
        if not line:
            return None
        return line.decode("utf-8", "ignore").strip()
    return None


def poller_wait(p, timeout=60):
    line = _readline(p, timeout)
    try:
        p.kill()
    except Exception:
        pass
    if line and line.startswith("ARRIVED"):
        try:
            return int(line.split()[1])
        except Exception:
            return None
    return None


def wait_sql(host, sq, node, timeout=60):
    """在 host 上轮询一条 SQL，返回毫秒耗时；超时返回 None。"""
    return poller_wait(poller_start(host, sq, node), timeout)


def count_sql(host, sq):
    out = sql(host, sq).strip()
    try:
        return int(out.splitlines()[0])
    except Exception:
        return -1


# ────────────────────────── 账号与登录 ──────────────────────────

def register(base, username, phone):
    return api(base, "POST", "/api/v1/register", {
        "username": username, "password": PW, "phone": phone,
        "apply_note": "v0.38 内容互动验收用临时号",
    })


def login(base, username):
    st, body = api(base, "POST", "/api/v1/login", {"username": username, "password": PW})
    return st, (body.get("token") if isinstance(body, dict) else None), body


def account_id(host, username):
    return sql(host, "SELECT id FROM accounts WHERE username='%s' AND deleted_at IS NULL;" % username)


def set_active(host, username, role="user"):
    sql(host, """
        UPDATE accounts SET account_status='active', approved_at=now(),
               role='%s', must_change_password=false, updated_at=now()
         WHERE username='%s' AND deleted_at IS NULL;
    """ % (role, username))


def make_friends(host, a, b):
    """直接在库里建双向好友。

    朋友圈可见性判定在 SQL WHERE 里（含 friendships.status='active'），
    而好友关系本身在 v0.37.0 已经验收过广播，这里不重复测。
    """
    sql(host, """
        INSERT INTO friendships (owner_id, friend_id, status)
        VALUES (%s,%s,'active'), (%s,%s,'active')
        ON CONFLICT (owner_id, friend_id) DO UPDATE SET status='active';
    """ % (a, b, b, a))


def purge():
    like = "qa_r10_%"
    for host in (SSH0, SSH1):
        sql(host, """
            UPDATE admin_audit SET target_id = NULL
             WHERE target_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM admin_audit
             WHERE admin_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
        """ % {"l": like})
        sql(host, """
            DELETE FROM article_comments
             WHERE author_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM article_likes
             WHERE account_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM articles
             WHERE author_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM moment_comments
             WHERE author_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM moment_likes
             WHERE account_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM moments
             WHERE author_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM friendships
             WHERE owner_id  IN (SELECT id FROM accounts WHERE username LIKE '%(l)s')
                OR friend_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM conversation_prefs
             WHERE account_id IN (SELECT id FROM accounts WHERE username LIKE '%(l)s');
            DELETE FROM accounts WHERE username LIKE '%(l)s';
        """ % {"l": like})


# ────────────────────────── 主流程 ──────────────────────────

def main():
    print("═══ v0.38.0 内容互动全网同步验收（n0=树莓派 / n1=阿里云）═══")

    # ── 0. 两台都在 v0.38.0 ──
    print("\n[0] 两台版本与迁移")
    for name, base in (("n0", N0), ("n1", N1)):
        st, body = api(base, "GET", "/healthz")
        check("%s healthz 200" % name, st == 200, body)
        # 判「不低于 v0.38.0」而不是「等于」：补丁版（v0.38.1…）不该让整套验收作废。
        ver = str(body.get("version") or "")

        def vt(v):
            try:
                return tuple(int(x) for x in v.lstrip("v").split("."))
            except Exception:
                return (0, 0, 0)

        check("%s 版本 ≥ v0.38.0（实际 %s）" % (name, ver), vt(ver) >= (0, 38, 0), ver)
        check("%s 数据库 up" % name, body.get("database") == "up", body.get("database"))
    for host, name in ((SSH0, "n0"), (SSH1, "n1")):
        n = count_sql(host, "SELECT count(*) FROM information_schema.tables "
                            "WHERE table_name IN ('article_comments','article_likes');")
        check("%s 已落 0036 的两张表" % name, n == 2, n)
        n = count_sql(host, "SELECT count(*) FROM information_schema.columns "
                            "WHERE table_name='federation_peers' AND column_name='article_event_cursor';")
        check("%s 有 article_event_cursor" % name, n == 1, n)

    purge()

    # ── 1. 两个用户：A 家 n0，B 家 n1，互为好友 ──
    print("\n[1] 建号（A 家 n0 / B 家 n1）")
    st, b = register(N0, A_USER, "139%s001" % TAG.zfill(5))
    check("A 在 n0 注册", st in (200, 201), b)
    st, b = register(N1, B_USER, "139%s002" % TAG.zfill(5))
    check("B 在 n1 注册", st in (200, 201), b)
    # 审批各自在家节点做，然后等目录互相同步（轻推，秒级）。
    set_active(SSH0, A_USER)
    set_active(SSH1, B_USER)
    time.sleep(3)
    a0 = account_id(SSH0, A_USER)
    b1 = account_id(SSH1, B_USER)
    check("A 有 id", a0.isdigit(), a0)
    check("B 有 id", b1.isdigit(), b1)
    if not (a0.isdigit() and b1.isdigit()):
        # 建号失败就没有任何一条后续判据成立，直接收工并打印原因。
        return summary()
    # 两台都要认识这两个人，否则好友关系的外键会挂不上。
    for _ in range(20):
        have = count_sql(SSH0, "SELECT count(*) FROM accounts WHERE id IN (%s,%s);" % (a0, b1))
        if have == 2:
            break
        time.sleep(2)
    check("n0 同时认识 A 和 B", have == 2, have)
    for _ in range(20):
        have2 = count_sql(SSH1, "SELECT count(*) FROM accounts WHERE id IN (%s,%s);" % (a0, b1))
        if have2 == 2:
            break
        time.sleep(2)
    check("n1 同时认识 A 和 B", have2 == 2, have2)
    make_friends(SSH0, int(a0), int(b1))
    make_friends(SSH1, int(a0), int(b1))
    pair0 = sql(SSH0, """
        SELECT string_agg(status,'/' ORDER BY owner_id)
          FROM friendships WHERE owner_id IN (%s,%s) AND friend_id IN (%s,%s);
    """ % (a0, b1, a0, b1)).strip()
    check("n0 上是双向 active", pair0 == "active/active", pair0)

    st, ta, _ = login(N0, A_USER)
    check("A 在 n0 登录", st == 200 and bool(ta), st)
    st, tb, _ = login(N1, B_USER)
    check("B 在 n1 登录", st == 200 and bool(tb), st)
    if not (ta and tb):
        return summary()

    # ── 2. 朋友圈：动态跨节点 ──
    print("\n[2] 朋友圈动态跨节点")
    p0 = poller_start(SSH1, "SELECT 1 FROM moments WHERE content_cipher <> '' "
                            "AND author_id = %s LIMIT 1;" % a0, "n1")
    st, mv = api(N0, "POST", "/api/v1/moments", {
        "text": "%s 朋友圈跨节点验收" % MOMENT_MARK, "visibility": "friends",
    }, token=ta)
    check("A 在 n0 发朋友圈", st in (200, 201), mv)
    moment_id = (mv or {}).get("moment_id") or ""
    dt = p0.done(45)
    check("n1 在 5s 内拿到这条动态", dt is not None and dt <= 5000, {"ms": dt})
    if dt is not None:
        print("      n0→n1 动态到达：%dms" % dt)

    # ── 3. 朋友圈评论 / 点赞：B 在 n1 操作，看 n0 ──
    print("\n[3] 朋友圈评论 / 点赞（B 在 n1 写，n0 收）")
    lat = []
    for i in range(3):
        mark = "%s_%d" % (COMMENT_MOM, i)
        # 只认**这一轮**这个作者写下的评论：B 是新号，历史行不可能有。
        # 不加这个条件的话，上一次验收留下的评论会让轮询器立刻成功，
        # 于是「到达耗时」恒为几毫秒 —— 看起来完美，其实什么都没测。
        p0 = poller_start(SSH0,
                          "SELECT 1 FROM moment_comments WHERE author_id = %s "
                          "AND origin_node IS NOT NULL LIMIT 1 OFFSET %d;" % (b1, i), "n0")
        st, cv = api(N1, "POST", "/api/v1/moments/%s/comments" % moment_id,
                     {"text": mark}, token=tb)
        check("B 在 n1 评论朋友圈 #%d" % i, st in (200, 201), cv)
        dt = p0.done(45)
        if dt is not None:
            lat.append(dt)
    check("朋友圈评论 3 条都到达 n0", len(lat) == 3, lat)
    if lat:
        print("      n1→n0 评论到达：%s ms（中位 %d）" % (lat, sorted(lat)[len(lat) // 2]))
    check("朋友圈评论中位 ≤ 3000ms", lat and sorted(lat)[len(lat) // 2] <= 3000, lat)

    p0 = poller_start(SSH0, "SELECT 1 FROM moment_likes WHERE moment_id='%s' "
                            "AND origin_node IS NOT NULL AND removed_at IS NULL LIMIT 1;" % moment_id, "n0")
    st, lv = api(N1, "POST", "/api/v1/moments/%s/like" % moment_id, None, token=tb)
    check("B 在 n1 点赞", st == 200 and lv.get("liked") is True, lv)
    dt = p0.done(45)
    check("赞到达 n0（有效行）", dt is not None, dt)
    if dt is not None:
        print("      赞到达：%dms" % dt)

    p0 = poller_start(SSH0, "SELECT 1 FROM moment_likes WHERE moment_id='%s' "
                            "AND origin_node IS NOT NULL AND removed_at IS NOT NULL LIMIT 1;" % moment_id, "n0")
    st, lv = api(N1, "POST", "/api/v1/moments/%s/like" % moment_id, None, token=tb)
    check("B 取消点赞", st == 200 and lv.get("liked") is False, lv)
    dt = p0.done(45)
    check("取消赞以墓碑形式到达 n0", dt is not None, dt)

    # ── 4. 公众号：文章跨节点 ──
    print("\n[4] 公众号文章跨节点")
    p1 = poller_start(SSH1, "SELECT 1 FROM articles WHERE author_id = %s "
                            "AND status='published' LIMIT 1;" % a0, "n1")
    st, av = api(N0, "POST", "/api/v1/articles", {
        "title": ARTICLE_TITLE,
        "summary": "v0.38 互动验收",
        "body": "## 测试正文\n\n这篇文章用来验评论与点赞的跨节点同步。",
        "publish": True,
    }, token=ta)
    check("A 在 n0 发公众号文章", st in (200, 201), av)
    art_id = (av or {}).get("article_id") or ""
    dt = p1.done(45)
    check("n1 在 5s 内拿到这篇文章", dt is not None and dt <= 5000, {"ms": dt})
    if dt is not None:
        print("      n0→n1 文章到达：%dms" % dt)
    # 接口级：B 在 n1 打开这篇文章
    st, got = api(N1, "GET", "/api/v1/articles/%s" % art_id, None, token=tb)
    check("B 在 n1 能打开这篇文章", st == 200 and (got.get("article") or {}).get("title") == ARTICLE_TITLE,
          {"st": st, "title": (got.get("article") or {}).get("title")})
    check("新文章 can_comment=true", (got.get("article") or {}).get("can_comment") is True, got.get("article"))

    # ── 5. 公众号评论 / 点赞：B 在 n1 操作，看 n0 ──
    print("\n[5] 公众号评论 / 点赞（B 在 n1 写，n0 收）")
    lat = []
    for i in range(3):
        p0 = poller_start(SSH0,
                          "SELECT 1 FROM article_comments WHERE article_id='%s' "
                          "AND origin_node IS NOT NULL LIMIT 1 OFFSET %d;" % (art_id, i), "n0")
        st, cv = api(N1, "POST", "/api/v1/articles/%s/comments" % art_id,
                     {"text": "%s_%d" % (COMMENT_ART, i)}, token=tb)
        check("B 在 n1 评论公众号 #%d" % i, st in (200, 201), cv)
        dt = p0.done(45)
        if dt is not None:
            lat.append(dt)
    check("公众号评论 3 条都到达 n0", len(lat) == 3, lat)
    if lat:
        print("      n1→n0 评论到达：%s ms（中位 %d）" % (lat, sorted(lat)[len(lat) // 2]))
    check("公众号评论中位 ≤ 3000ms", lat and sorted(lat)[len(lat) // 2] <= 3000, lat)

    p0 = poller_start(SSH0, "SELECT 1 FROM article_likes WHERE article_id='%s' "
                            "AND origin_node IS NOT NULL AND removed_at IS NULL LIMIT 1;" % art_id, "n0")
    st, lv = api(N1, "POST", "/api/v1/articles/%s/like" % art_id, None, token=tb)
    check("B 在 n1 点赞公众号", st == 200 and lv.get("liked") is True, lv)
    dt = p0.done(45)
    check("公众号赞到达 n0", dt is not None, dt)

    # 计数一致：两台接口必须给出同一个数（「像一台机器」的最直接证据）
    time.sleep(2)
    _, v0 = api(N0, "GET", "/api/v1/articles/%s" % art_id, None, token=ta)
    _, v1 = api(N1, "GET", "/api/v1/articles/%s" % art_id, None, token=tb)
    c0 = (v0.get("article") or {}).get("like_count")
    c1 = (v1.get("article") or {}).get("like_count")
    check("两台 like_count 一致（n0=%s n1=%s）" % (c0, c1), c0 == c1 == 1, {"n0": c0, "n1": c1})
    m0 = (v0.get("article") or {}).get("comment_count")
    m1 = (v1.get("article") or {}).get("comment_count")
    check("两台 comment_count 一致（n0=%s n1=%s）" % (m0, m1), m0 == m1 == 3, {"n0": m0, "n1": m1})
    check("B 在 n1 看到的 liked=true", (v1.get("article") or {}).get("liked") is True, v1.get("article"))
    check("A 在 n0 看到的 liked=false", (v0.get("article") or {}).get("liked") is False, v0.get("article"))

    # 评论列表两台一致。
    # 🔴 这里必须**先判状态码**：上一版把「请求失败」当成「0 条评论」，
    # 而紧随其后的 `all(...)` 在空列表上恒为真 —— 于是两台不一致却判通过，
    # 下一个判据还在空列表上"验证"了正文。脚本自己的错与真故障同形，
    # 这正是 v0.37.x 反复踩过的那一类（判据比被测对象更容易错）。
    st0, cl0 = api(N0, "GET", "/api/v1/articles/%s/comments" % art_id, None, token=ta)
    st1, cl1 = api(N1, "GET", "/api/v1/articles/%s/comments" % art_id, None, token=tb)
    check("n0 读评论列表 200", st0 == 200, {"st": st0, "body": cl0})
    check("n1 读评论列表 200", st1 == 200, {"st": st1, "body": cl1})
    n0n = len(cl0.get("comments") or [])
    n1n = len(cl1.get("comments") or [])
    check("两台评论条数一致且为 3（n0=%d n1=%d）" % (n0n, n1n), n0n == n1n == 3,
          {"n0": n0n, "n1": n1n})
    texts0 = [c.get("text") for c in (cl0.get("comments") or [])]
    check("n0 上的评论正文已解密且带标记",
          len(texts0) > 0 and all(COMMENT_ART in (t or "") for t in texts0), texts0)

    # ── 6. 取消赞 + 删评论：两台一致 ──
    print("\n[6] 取消赞 / 删评论（全网一致）")
    p0 = poller_start(SSH0, "SELECT 1 FROM article_likes WHERE article_id='%s' "
                            "AND origin_node IS NOT NULL AND removed_at IS NOT NULL LIMIT 1;" % art_id, "n0")
    st, lv = api(N1, "POST", "/api/v1/articles/%s/like" % art_id, None, token=tb)
    check("B 取消点赞", st == 200 and lv.get("liked") is False, lv)
    dt = p0.done(45)
    check("取消赞以墓碑形式到达 n0", dt is not None, dt)
    time.sleep(2)
    _, v0 = api(N0, "GET", "/api/v1/articles/%s" % art_id, None, token=ta)
    check("取消后 n0 的 like_count 回到 0", (v0.get("article") or {}).get("like_count") == 0,
          (v0.get("article") or {}).get("like_count"))

    # 删评论：B 删自己那条，n0 必须也看不到
    my_comments = [c for c in (cl1.get("comments") or []) if c.get("mine")]
    check("B 能看到自己的评论且可删", len(my_comments) == 3 and all(c.get("can_delete") for c in my_comments),
          len(my_comments))
    if my_comments:
        cid = my_comments[0]["comment_id"]
        p0 = poller_start(SSH0, "SELECT 1 FROM article_comments WHERE comment_id='%s' "
                                "AND deleted_at IS NOT NULL LIMIT 1;" % cid, "n0")
        st, de = api(N1, "DELETE", "/api/v1/articles/%s/comments/%s" % (art_id, cid), None, token=tb)
        check("B 删自己的评论", st == 200, de)
        dt = p0.done(45)
        check("删除以软删形式到达 n0", dt is not None, dt)
        time.sleep(2)
        _, cl0 = api(N0, "GET", "/api/v1/articles/%s/comments" % art_id, None, token=ta)
        left = [c.get("comment_id") for c in (cl0.get("comments") or [])]
        check("n0 上这条评论已消失", cid not in left, left)
        check("n0 上剩 2 条", len(left) == 2, len(left))

    # ── 7. 权限：草稿不能评论 ──
    print("\n[7] 边界")
    st, dv = api(N0, "POST", "/api/v1/articles", {
        "title": ARTICLE_TITLE + "_draft", "body": "草稿", "publish": False,
    }, token=ta)
    draft_id = (dv or {}).get("article_id") or ""
    st, body = api(N1, "POST", "/api/v1/articles/%s/comments" % draft_id,
                   {"text": "不该成功"}, token=tb)
    check("对别人的草稿评论被拒", st in (400, 403, 404), {"st": st, "body": body})
    st, body = api(N1, "GET", "/api/v1/articles/%s/comments" % draft_id, None, token=tb)
    check("对别人的草稿读评论被拒（404，不泄露存在）", st == 404, st)

    return summary()


def summary():
    total = len(results)
    ok = sum(1 for _, v, _ in results if v)
    print("\n═══ 结果：%d/%d 通过 ═══" % (ok, total))
    if ok < total:
        print("失败项：")
        for name, v, detail in results:
            if not v:
                print("  ✗ %s  %r" % (name, detail))
    return 0 if ok == total else 1


if __name__ == "__main__":
    try:
        rc = main()
    except Exception:
        import traceback
        traceback.print_exc()
        rc = 2
    if "--keep" not in sys.argv:
        try:
            purge()
        except Exception as e:
            print("清理失败（不影响结论）：%s" % e)
    sys.exit(rc)
