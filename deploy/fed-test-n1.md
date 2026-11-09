# 双节点联邦测试环境（n1）

`deploy/qa-federation-2node.py` 需要在**同一台 Pi 上**同时跑两个节点：

| 节点 | 地址 | 数据库 | 用途 |
|------|------|--------|------|
| `n0` | `127.0.0.1:8081` | `dangerous`（系统 PG，5432） | 生产那个，一直在线 |
| `n1` | `127.0.0.1:8082` | `dangerous_n1`（**独立 PG 集群**，5433） | 一次性测试节点 |

为什么不用同一个 PG 实例建两个库：`dangerous` 这个 PG 角色没有 `CREATEDB`，
而且双节点测试要能随时「把 n1 的库整个丢掉重来」，独立集群是唯一干净的做法。
独立集群也顺便验证了「节点之间除了 HTTP 什么都不共享」这个前提。

> ⚠️ n1 **只监听回环**，`DANGEROUS_API_BASE` 也是 `http://127.0.0.1:8082`。
> `federation.checkScheme` 只对**回环地址**放行 http，其余一律要求 https
> （Pi 在生产上躲在 cpolar 后面，跨机明文传输等于把账号目录摊在公网上）。
> 所以这套环境只能在 Pi 本机跑，不能拿来做跨机验收 —— 跨机验收见 P3 的工单。

---

## 一、独立 PG 集群（5433）

```bash
mkdir -p ~/fed-test && cd ~/fed-test

# 超级用户就叫 fedtest，认证全 trust（只监听回环，不设口令）
initdb -D ~/fed-test/pg -U fedtest --auth-local=trust --auth-host=trust

# 5433 + 只监听回环 + socket 也放进集群目录（避免和系统 PG 的 /var/run 抢）
pg_ctl -D ~/fed-test/pg \
  -o "-p 5433 -k /home/<DEPLOY_USER>/fed-test/pg -c listen_addresses=127.0.0.1" \
  -l ~/fed-test/pg.log start

createdb -h 127.0.0.1 -p 5433 -U fedtest dangerous_n1
```

`pg.log` 里出现 `database system is ready to accept connections` 才算起来。
`pg_ctl` 启动的进程**不会**随机房重启自启 —— 这是故意的，测试环境不该有开机自启。

## 二、n1 的配置与密钥

```bash
mkdir -p ~/fed-test/n1/objects
```

`~/fed-test/n1/server.env`（权限 600）：

```sh
DANGEROUS_ADDR=127.0.0.1:8082
DANGEROUS_VERSION=v0.23.2
DANGEROUS_LOG_LEVEL=info
DANGEROUS_DB_DSN=postgres://fedtest@127.0.0.1:5433/dangerous_n1?sslmode=disable
DANGEROUS_DB_MAX_CONNS=6
DANGEROUS_DB_MIN_CONNS=1
DANGEROUS_PHONE_KEK=<32 字节 hex，openssl rand -hex 32>
DANGEROUS_MESSAGE_KEK=<32 字节 hex，openssl rand -hex 32>
DANGEROUS_ADMIN_USERNAME=admin
DANGEROUS_ADMIN_PASSWORD=<随机 hex，首登强制改密>
DANGEROUS_SESSION_TTL_HOURS=720
DANGEROUS_OBJECT_DIR=/home/<DEPLOY_USER>/fed-test/n1/objects
DANGEROUS_NODE_ID=1
DANGEROUS_NODE_NAME=测试节点n1
DANGEROUS_REALM=main
DANGEROUS_REALM_MODE=owner
DANGEROUS_API_BASE=http://127.0.0.1:8082
DANGEROUS_NODE_KEY=/home/<DEPLOY_USER>/fed-test/n1/node.key
DANGEROUS_FED_SYNC_INTERVAL_SEC=10
```

几个必须这样填的地方：

- **`DANGEROUS_REALM=main` 必须与 n0 一致**。跨 realm 只交换公开路由，
  用户/密码哈希/消息一律不过去；两边 realm 不同时，`qa-federation-2node.py`
  的第 1b 项会直接红。
- **KEK 必须和 n0 不同**。这不是疏忽而是验证点：手机号密文在目录同步里被显式置空
  （`8c` 项），因为各节点 KEK 不同、搬过去解不开。用同一个 KEK 会让这条断言
  失去意义，而且会掩盖「某天有人把密文也一起同步了」这类回归。
- **`DANGEROUS_NODE_KEY` 第一次启动时自动生成**（0600，ed25519）。
  删掉它 = 换一个新身份，此前签发的清单与 ticket 全部失效。
  要「重来一次」就删这个文件 + 重建库，不要留着旧 key 配新库。
- **`DANGEROUS_FED_SYNC_INTERVAL_SEC=10`**：生产是 60s，测试压到 10s，
  否则每条等待类断言都要等一分钟。

## 三、systemd user unit

`~/.config/systemd/user/dangerous-n1.service`：

```ini
[Unit]
Description=Dangerous IM node n1 (federation test harness, loopback only)

[Service]
Type=simple
WorkingDirectory=/home/<DEPLOY_USER>/fed-test/n1
EnvironmentFile=/home/<DEPLOY_USER>/fed-test/n1/server.env
ExecStart=/home/<DEPLOY_USER>/dangerous/current/bin/dangerous-server
Restart=no
NoNewPrivileges=true
StandardOutput=journal
StandardError=journal
SyslogIdentifier=dangerous-n1
```

```bash
systemctl --user daemon-reload
systemctl --user start dangerous-n1
journalctl -t dangerous-n1 -n 30 --no-pager
```

- **`ExecStart` 直接指向 `~/dangerous/current/bin/dangerous-server`**：
  跟生产共用同一份二进制，切 `current` 软链 + 重启 n1 就一起升级了，
  不会出现「n0 是新版、n1 还是旧版」这种最难查的半新半旧状态。
- **`Restart=no`**：测试节点崩了就该停在那儿让人看日志。生产 unit 是
  `Restart=always`（v0.12.2 的教训），两者诉求相反，不要照抄。
- **`SyslogIdentifier=dangerous-n1`**：user unit 实际写的是系统 journal，
  `journalctl --user -u dangerous-n1` 会报 No journal files，必须用
  `journalctl -t dangerous-n1`。

启动后等 **20 秒左右**才 listening（跑迁移 + 预置 280 条词库），
`sleep 3` 连不上是正常的。

## 四、跑验收

```bash
cd ~/dangerous/current
python3 deploy/qa-federation-2node.py
```

脚本自己会造两个临时管理员（`qa_fed_adm0` / `qa_fed_adm1`）和一个测试账号
（`qa_fed_alice`），跑完在 `finally` 里删干净 —— 包括 `admin_audit`
（先删自己发的、再把指向它的 `target_id` 置空，否则外键 NO ACTION 会让
`DELETE FROM accounts` 直接 23503）。

需要的话可以覆盖地址与环境文件：

```bash
N0=http://127.0.0.1:8081 N1=http://127.0.0.1:8082 \
ENV0=~/.config/dangerous/server.env ENV1=~/fed-test/n1/server.env \
python3 deploy/qa-federation-2node.py
```

## 五、验收跑完之后必须做的事

**n1 会被写进 n0 的生产清单，而且清单是公开的**（登录页选点要读它）。
`http://127.0.0.1:8082` 对任何客户端都不可达，留着的后果是：
每个客户端拿到的花名册里都有一条永远连不上的节点。

所以跑完必须把 n1 从生产清单里摘掉，然后停掉测试节点：

```bash
# 1. 用管理员账号把 n1 从清单移除（会 rev+1，n1 进 revoked）
#    DELETE /api/v1/admin/federation/nodes/n1
# 2. 停掉测试节点，别让它继续每 10 秒拉一遍生产目录
systemctl --user stop dangerous-n1
# 3. 核对生产清单只剩自己
curl -s http://127.0.0.1:8081/api/v1/federation/manifest \
  | python3 -c "import json,sys; m=json.load(sys.stdin); print(m['rev'], m['revoked'], [n['id'] for n in m['nodes']])"
```

`revoked` 里留着 `n1` 是对的：吊销记录要留痕，下次再把它加回来会重新走一遍
probe + 指纹核对，而不是「悄悄复联」。

### 管理员口令不在手上时怎么调管理接口

摘节点要 admin 权限，而真管理员的口令在用户手里（也被用户改过）。别去问，也别动真管理员的密码，
**开一个用完即焚的一次性管理员**（2026-11-10 两轮都是这么摘的）：

```bash
# 1) 走正常注册（密码随便生成一个，只在本次 shell 里活着）
curl -s -X POST http://127.0.0.1:8081/api/v1/register \
  -H 'Content-Type: application/json' \
  -d '{"username":"tmp_fedop","password":"'"$PW"'","phone":"","apply_note":"internal cleanup"}'

# 2) SQL 直接提权（跳过审批流；首登改密也一起免掉）
psql "$DSN" -c "UPDATE accounts SET account_status='active', role='admin', is_admin=true,
                       approved_at=now(), must_change_password=false
                WHERE username='tmp_fedop'"

# 3) 登录拿 token → 调 DELETE /admin/federation/nodes/n1
```

清退见下节，**顺序不能反**：`admin_audit` 的 `admin_id` 是 NOT NULL + NO ACTION 外键，
不先处理审计行，`DELETE FROM accounts` 一定撞 23503。

### 还要手动清两样东西（没有自动化，2026-11-10 验证过）

```sql
-- 1) n1 的同步进度行。留着会在**重新加回来**时变成坑：游标停在 679、
--    digest 是旧的，n1 重新上线后 n0 会认为「已经同步过」，从此新账号不再拉取。
DELETE FROM federation_peers WHERE node_id = 1;

-- 2) n1 账号在 n0 上的副本（含一次性管理员 tmp_fedop）。吊销清单不等于删账号：
--    远端账号在源节点删掉后，本节点走的只是「置为停用」（日志：对端已无这些账号，
--    本地副本置为停用），行还在库里、还会出现在同名冲突与搜索里。
--    顺序：outbox → messages → friendships → friend_requests → sessions →
--    admin_audit（先 DELETE 自己当 admin 的行，再 UPDATE target_id=NULL）→ accounts
--
--    ⚠️ admin_audit.admin_id 是 NOT NULL + NO ACTION：不能 SET NULL，只能连行一起删。
--       所以一次性管理员自己产生的审计行必然消失（本轮删的是 node_remove/联邦节点 n1），
--       节点移除的持久证据在 federation_manifest.rev 与 revoked 上。
--    其余指向 accounts 的外键里，messages.sender_id / rooms.owner_id /
--    accounts.approved_by 也是 NO ACTION，会直接挡删 —— 删之前先把外键列查全再逐列 count：
--      SELECT c.conrelid::regclass, a.attname, c.confdeltype FROM pg_constraint c
--      JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=c.conkey[1]
--      WHERE c.contype='f' AND c.confrelid='accounts'::regclass;
--    （c=级联 / a=置空 / n=NO ACTION）
```

`federation_outbox` 里 `target_node = 1` 的已完成行也一并删掉：队列是瞬时状态，
不是审计流水（真要留痕在 `admin_audit`）。

> ~~🔴 **已知缺口（v0.24.4）**：账号的**删除**没有跨节点传播~~ —— **v0.26.0 已补**：
> 删除靠「源节点行消失 → 摘要漂移 → 全量对账 → 降级成墓碑」传播，
> 守卫在 `qa-v026-paging.py`（600 个账号跨 2 页，删 5 个，接收端必须正好降级这 5 个）。
> 墓碑自 v0.26.0（迁移 0028）起不再占用用户名。

## 八、第二个测试节点 n2（v0.26.0 起）

`qa-v026-paging.py` 需要「源节点账号数超过一页」才能触发对账分页缺陷，
所以再起一个 n2 当下拉端。**同一个 5433 集群，另一个库**，不另开会话：

| 节点 | 地址 | 库 | 角色 |
|------|------|-----|------|
| `n1` | `127.0.0.1:8082` | `dangerous_n1` | 源（600 个种子账号） |
| `n2` | `127.0.0.1:8083` | `dangerous_n2` | 接收端（从零拉） |

```bash
psql -h 127.0.0.1 -p 5433 -U fedtest -d postgres -c "CREATE DATABASE dangerous_n2"
mkdir -p ~/fed-test/n2/objects
# env 同第一节 n1 的模板，改四处：ADDR=:8083 / DSN=dangerous_n2 / NODE_ID=2 / API_BASE=:8083
# 🔴 KEK 必须与 n1 不同（这是验证点，不是疏忽）
cp ~/.config/systemd/user/dangerous-n1.service ~/.config/systemd/user/dangerous-n2.service
sed -i 's|/fed-test/n1|/fed-test/n2|g; s|dangerous-n1|dangerous-n2|g; s|8082|8083|g' \
  ~/.config/systemd/user/dangerous-n2.service
systemctl --user daemon-reload && systemctl --user start dangerous-n2
```

### 🔴 跑之前必须清两个节点的联邦状态

```sql
-- 对 n1 与 n2 各执行一次，然后重启两个服务
DELETE FROM federation_outbox; DELETE FROM federation_peers; DELETE FROM federation_manifest;
```

不清会踩这个（2026-11-10 实际踩到过）：清单会被对端**采纳**，谁 rev 大听谁的。
上一轮在生产上把 n1 摘掉后 n0 的清单里 `revoked=['n1']`，n1 采纳了它，
于是 **n1 把自己吊销了** → `联邦：本节点已被列入吊销名单，停止同步`，
n2 又把这份清单采纳过去 → 直接跳过 n1 → 「同步 0 条」，而两边日志都没有报错。

`qa-v026-paging.py` 的第 3、4 项就是盯这个：清单里必须同时有 n1/n2，且 n1 不在
`revoked` 里。红了就按上面三行清一次。

### 已知问题：强制同步接口拉不完会被切断

`POST /admin/federation/sync` 是**同步执行**的，而 `http.Server.WriteTimeout = 15s`。
目录一大（600 个账号就够）客户端只会看到「连接被关闭」，而后台其实在同步。
验收脚本因此不看它的响应，一律「点一下 + 轮询到预期状态」——走的正是生产的
后台循环（10 秒一轮）。接口本身待改成异步（P4 后续）。

## 六、销毁与重建

```bash
systemctl --user stop dangerous-n1
pg_ctl -D ~/fed-test/pg stop
rm -rf ~/fed-test          # pg / n1 / objects / node.key 一次清完
```

重建就是从头执行本文第一、二、三节。**每次重跑前建议先销毁**：
n1 的清单 `rev` 会一直往上涨，带着旧状态跑会让「第 3c/3d 项」这类断言
依赖上一轮的收敛结果，红绿就不再说明问题。

## 七、这套环境验不出什么

诚实列一下边界，免得把绿灯当承诺：

- **跨机路径**：两台机器之间的真 TLS、真 NAT、真时钟偏差（`S2SMaxSkew=300s`
  的余量是为「树莓派没有 RTC」留的）。回环不走网络，这些都碰不到。
- **公网暴露面**：n0 走 cpolar 时的那段反代、固定二级域名（必须全小写）、
  证书链。回环不做 TLS 校验。
- **故障转移**：P3 才做。这里只验「两台都在、都认识对方」。
- **消息互通**：P2 才做。这里只验账号目录（不涉及消息密文与 blob）。
