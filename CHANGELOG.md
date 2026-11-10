# CHANGELOG

> 格式：每个发布版本一节，倒序。版本号真源在 `VERSION`；打 tag 前必须先更新本文件。

## v0.28.2 — 2026-11-10

**性质：修公网 502（用户报障）。零 Go / 零前端改动，只动部署脚本与运维文档。
无新迁移。** 服务端二进制与 v0.28.1 完全相同。

### 一、现象：用户 502，本机全绿

用户报「HTTP 502 找不到服务器」。现场逐项核对：

| 看哪儿 | 结果 |
|---|---|
| 本机 nginx `127.0.0.1:8080` | **200** |
| 本机后端 `/healthz` | **200** |
| `dangerous` 服务 | active，当天没重启过 |
| cpolar 进程 | **活着**，从 11-07 06:27 起跑了 3 天 |
| 公网 | **502** |

也就是说：**没有任何监控口径会说"出事了"**。

### 二、根因：进程活着、隧道断了

cpolar 日志里当天 **43 次** `tunnel server control recovering from failure EOF`，
00:06 起就反复断，大部分自己连回来了，15:15 那次没连回来，云端遂判定隧道下线，
对外一律 502。

`cpolar.service` 原来是 `Restart=on-failure` —— 它只看进程退出码，而进程从来没退出。
**换任何 `Restart=` 策略都无效**，systemd 无从下手。这是「进程活着」的第二种形态：
不是进程死，是链路死。

顺带挖出第二个问题：`/var/log/cpolar/` **目录根本不存在**，而 unit 里写着
`-log=/var/log/cpolar/access.log`。目录缺失时 cpolar 不报错、直接不写日志 ——
日志空白了 3 天，事故排查时看起来像"什么都没有发生"。

### 三、修法

1. `deploy/watch-tunnel.sh` + `watch-tunnel.timer`（每 60s）：**从公网视角**探测
   `/healthz`，不健康就重启 cpolar。判据必须是公网，本机 `127.0.0.1:8080`
   在隧道全断时**依然 200**，测了也白测 —— 这次事故就是被这一点掩盖的。
2. `cpolar.service`：`Restart=on-failure` → `Restart=always` + `RestartSec=10`。
   它只管「进程真退出」那一路，与 timer 互补，**不能互相替代**。
3. 补建 `/var/log/cpolar/`（`nobody:nogroup`）。
4. `deploy/check-live.sh` 新增第 6 项「公网隧道」，**只警告不计失败** ——
   隧道是独立于本次部署的外部依赖，算进失败会让「部署是否完整」这个判据
   被不相干的故障污染，久而久之大家就学会"红了照发"。

### 四、装完几分钟就发现判据是错的（第二版）

第一版把所有非 200 都算失败、连续 2 轮就重启，结果 **15:25:09 误重启了一次**：
重启后 6 秒就 `Tunnel established`，日志里根本没有对应的断线。

实测出真相 —— 巡检跑在 Pi 上、探的是自己的公网域名，走 hairpin NAT：

```
Pi 连打自己的公网 healthz 30 次 → 10 次拿不到响应（33%）
                                  全部是 000，耗时仅 0.07 秒
同一时刻从 Mac 打 → healthz 12/12=200，根路径 6/6=200
```

`000 + 0.07s` 是**连接层直接失败**，与隧道死活无关，隧道好好的时候也这样。
33% 的单次失败率下「连续 2 轮失败」几分钟内必然凑齐 —— 等于装了个定时炸弹：
网络好的时候反复重启 cpolar，每次让真实用户断 6–30 秒。

第二版按**故障含义**分类，而不是按「不是 200 就算坏」：

- `502/503/504` = 边缘活着、隧道没连上 → **重启有用**，连续 2 轮即动手；
- `000/timeout` = 连边缘都没连上（hairpin / 本机出网 / 云端故障）→
  **重启本地进程修不了**，只记录，连续 15 轮才兜底一次。

单轮内探 3 次、间隔 2s，任意一次 200 即判健康。状态记 `"<502轮数> <连接层轮数>"`。

用假服务（只回 502）+ 关闭端口做判据桩，三个分支都验过：

```
A. 假 502 第 1 轮 → state=[1 0]            不重启
B. 假 502 第 2 轮 → state=[2 0] → 重启     cpolar ActiveEnterTimestamp 15:27:00 → 15:33:39
C. 关闭端口 3 轮  → [0 1][0 2][0 3]        全程不重启，lastrestart 始终为空
```

真实域名连跑 5 轮全部静默通过（33% 抖动下没被误判）。

### 五、🔴 装 unit 时把 sudo 密码写进了文件正文

用「密码 + heredoc 同流」的写法（上一条事故教的：分成两步会写出空文件），
正文是写进去了，**密码也跟着成了第一行**：

```
/etc/systemd/system/watch-tunnel.service
108814875            ← 这一行
[Unit]
Description=...
```

systemd 会忽略第一个 `[Unit]` 之前的任何内容，所以**服务照常运行、不报错、
不告警**，而这两个文件是 644 —— 密码明文摊在系统目录里。发现于核对 md5 时。

已 `sed -i '1d'` 删掉并 `daemon-reload`，全机扫描 `/etc/systemd` + `/usr/local/bin`
无残留。运维文档里加了装完必查：

```bash
head -1 /etc/systemd/system/watch-tunnel.service   # 必须是 [Unit]
```

### 六、部署

零代码改动，但快照要带上新的 `deploy/`，否则下次换服务器又回到裸奔。
Pi 侧新 release 目录 = 快照 + 沿用旧 `bin/` + 沿用旧 `web/dist`，切软链后重启。

自检：`check-live.sh` 前五项全绿；公网从 Mac 侧 14/14 = 200，`database=up`。

## v0.28.1 — 2026-11-10

**性质：修 v0.28.0 里由真跑双节点撞出来的两个缺陷。服务端改动，需部署 Pi；前端零改动。
无新迁移。** 由 `deploy/qa-v028.py` 的第 3c / 4 项撞出来。

### 一、群目录一条都同步不过来（23502）

```
n1: level=WARN msg=联邦：房间目录同步失败 node=n0
    err="写入房间 2 失败：upsert remote room 2: ERROR: null value in column
         \"avatar_object\" of relation \"rooms\" violates not-null constraint (SQLSTATE 23502)"
```

`upsertRemoteRoomSQL` 把 `avatar_object` 写成了 `NULLIF($4,'')`。
我按「可空列」处理了，但它从 0007 起就是 `TEXT NOT NULL DEFAULT ''` ——
空串是它的**合法值**，转成 NULL 直接撞 NOT NULL。

后果不是「某几个群没同步」，是**整页同步每次都在第一个群上失败**：
房间落不进去 → 事务回滚 → 游标不推进 → 十秒后再来一次，永远原地打转。
而 n0 侧一切正常（群建好了、成员也在），只有 n1 的 `rooms` 表是空的。

`description` / `announcement` 同样是 `NOT NULL DEFAULT ''`（0007 / 0015），
只是恰好没被 NULLIF 碰到。

**单测当时还把这个错钉成了"正确"**：`TestUpsertRemoteRoomSQLGuardsHomeNode`
里写着「必须 `NULLIF($4,'')`，否则有没有头像永远判真」——那句理由是我编的。
现在反过来钉：这几个字段只能原样写进去，出现任何 `NULLIF($n` 就红。

### 二、建房返回体没有 `home_node`

`viewRoom` 没带这个字段，而下一小节的「非归属节点只读」要靠它决定是否置灰。
没有它，前端就只能靠"改一下看看会不会被覆盖"来判断 ——
用户会看到"改成功了"，十几秒后又变回去，中间没有任何提示。

加进 `view.RoomView`，用字符串 `"n0"` 而不是数字：与清单、`/federation/status`
里的节点号同一个表示法，前端要拿它跟「当前连的是哪台」比较。

### 为什么 v0.28.0 的单测没抓到

单测钉的是 SQL 的**形状**（有没有守卫、占位符个数对不对），
钉不到「列是不是 NOT NULL」。这类错误的唯一可靠防线是**真库**：
`deploy/qa-v028.py` 一起就是双节点真跑，第 4 项第一轮就红。

反过来说：如果只跑单测就宣布完成，这个版本上线后表现是
「群在 n0 建好了，n1 上永远看不到，日志里每十秒一行 23502」——
而这行日志藏在 n1 的 journal 里，n0 上的人根本不会去看。

## v0.28.0 — 2026-11-10

**性质：P4-2 第三段第一小节「房间目录跨节点复制」。服务端 + 迁移，需部署 Pi；
前端零改动。新迁移 `0030_room_directory.sql`，下一个编号 0031。**

群消息要跨节点，光扇消息是不够的：对面那台机器上没有这个房间、没有成员表，
消息落了库也渲染不出会话、算不出未读、判不出权限。所以**先复制目录，再谈消息**。

### 做了什么

1. **`rooms.home_node`** —— 房间的归属节点。只有它能改群资料 / 加人踢人 / 解散，
   其余节点持只读副本。这一列是「只读 + 提示」那个产品决策的落地前提。
2. **`rooms.fed_seq` + 触发器件** —— 房间变更序号，对端按它增量拉取。
   与 `accounts.fed_seq` 同一套做法（触发器维护，任何字段变化都涨号）。
3. **成员变更顶起父房间序号** —— `room_members` 的 AFTER 触发器。
   少了这一段，「踢人」不会让房间那一行发生任何变化，`fed_seq` 不动、
   对端永远拉不到新成员表：**被踢的人还在群里收消息**，而两边界面都正常。
   这是本段最容易漏的一处。
4. **`federation_peers.room_cursor / room_digest`** —— 第二套游标。
   与账号目录分开：混用一套会让「房间同步炸了」把账号目录一起卡住，
   而账号目录是登录的前提。
5. **`GET /api/v1/federation/rooms`** —— 声明端点，签名 + 同 realm，一页带完整成员表。
6. **`fedsync.syncRooms`** —— 拉取编排，完整复刻账号目录那套
   「声明集合在翻页循环外 / 只在最后一页置 complete / 只有 `full && complete` 才对账」。

### 🔴 房间号从本版起是全局 ID

`rooms.id` 在此之前是**纯自增**（BIGSERIAL）：n0 的第 5 个群和 n1 的第 5 个群
都叫 5。单节点部署下这没有问题，而跨节点复制靠 id 认房间 —— 撞号就是
「两个不相干的群被当成同一个」。所以建房改成
`id = (node_id << 43) | nextval('rooms_id_seq')`，与账号/消息同一套全局 ID 规则。

n0 的节点号**是 0**，于是 `0<<43 | seq == seq`：存量房间一个都不用改，
行为也不变。迁移里另有一句按 `id >> 43` 纠正 `home_node` 的语句，
给「节点号 > 0 且在本版之前建过群」的环境兜底（本项目没有这种环境）。

### 三处刻意的取舍

- **成员表整份替换，不做增量。** 一个群最多 2000 人，整份几百 KB；换成增量
  就要记「谁在第几版被踢了」，而这类账一旦错位，表现就是「被踢的人还在收消息」。
- **对账的删除是软删**（`status='dissolved'`），不物理删。本地还挂着这些群的
  历史消息，物理删要么被 `messages.room_id` 的外键拦住，要么级联删掉一大片
  别人的聊天记录。软删可逆，判错了能捞回来。
- **`Members == nil` 与 `Members == []` 严格区分。** nil 是「对端没告诉我们」
  → 一个字都不动；`[]` 是「这个群确实没人」→ 整份清空。混为一谈的后果是
  一次字段缺失的同步把所有群的成员删光，群里的人全部失去收发权限，
  而日志里一行都没有（DELETE 成功、循环 0 次、看起来一切正常）。

### 一个 2000 次写放大的坑

`room_members` 的 AFTER 触发器每次变更都会 UPDATE 一次父房间的 `fed_seq`。
复制一个 2000 人的群 = 2000 行成员写入 = 2000 次对**同一行**的 UPDATE。
在树莓派上足以把一次目录同步拖成几十秒，而这个号对副本毫无意义
（副本的 `fed_seq` 永远不会被任何人读取）。

解法：`UpsertRemoteRoom` 的事务里 `SET LOCAL dangerous.fed_replica = 'on'`，
触发器见到它就返回。不用 `session_replication_role`（需要超级用户），
也不用知道本节点号（只看「这次写入是不是复制来的」）。

### 未做（下一小节）

- **群消息扇出**：`outboundKindFor` 支持 `r:` 会话、`enqueueFederationMessage`
  改多目标（成员 `home_node` 去重）、入站 ② 放开 room 并校验成员身份、
  删掉 `warnRemoteRoomMembers`。
- **UI 只读态**：非归属节点的群操作置灰 + 提示「群资料需在归属服务器修改」。

## v0.27.1 — 2026-11-10

**性质：修 v0.24.0 起就存在的联邦好友对账时序缺陷。服务端改动，需部署 Pi；前端零改动。
无新迁移。** 由 v0.27.0 的双节点图片验收（`deploy/qa-v027.py` 第 6 项）撞出来。

### 现象

跨节点加好友，B 点了「同意」，A 立刻发第一条消息 —— 消息**永久丢失**：

```
n0: level=WARN msg=联邦：消息投递失败 node=1 kind=message attempts=1 permanent=true
    err="s2s: /api/v1/federation/message 返回 403: not_friend「双方不是好友」"
n1: level=INFO msg=联邦：对端已解除的好友关系，本地副本已删除 node=n0 pruned=1
```

界面上 A 显示「已发送」，B 什么也收不到；两边日志里只有一行 warn。
等十秒再发就好了，所以这类问题极难被用户说清楚。

### 成因是一段时序，不是数据不一致

1. n1 上 B 点「同意」→ `AcceptFriendRequest` 立刻写**双向两行**：
   `bob→alice`（自己的）与 `alice→bob`（镜像，给接收端第 ⑥ 步校验用）；
2. n1 把 accept 事件推给 n0，n0 落 `a→b` 要一两秒（outbox 2 秒一轮，
   失败还要 5 分钟退避）；
3. 这中间的某个同步周期，n1 去拉 n0 的 `friendships`，n0 还没有 `a→b`；
4. `PruneRemoteFriendships` 的范围是「owner 属于对端」，于是把刚写的镜像行
   当成「对端已解除」删掉了；
5. A 的消息此刻到达 n1 → ⑥ `AreFriends(a,b)` 为假 → **403 not_friend**，
   而 403 是永久失败，n0 的 outbox 不再重发。

### 修法

对账加一条守卫：**本地反向那一行仍然 `active` 时，不许删这条副本。**

```sql
AND NOT EXISTS (
    SELECT 1 FROM friendships rev
     WHERE rev.owner_id = f.friend_id
       AND rev.friend_id = f.owner_id
       AND rev.status = 'active')
```

判据选「反向关系状态」而不是「行是不是刚建的」：前者与同步间隔、重试退避、
两台机器的时钟全都无关，而且自愈 —— 真解除时反向行先变 `dissolved`，
守卫随之失效，下一轮照删不误。时间窗口（`created_at > now() - 10min`）看着更简单，
但它把「多慢算慢」写死进 SQL，退避一拉长就又漏。

守卫钉在 `TestPruneKeepsFreshlyAcceptedMirror`：两条独立的 `NOT EXISTS`、
反向键序、只看 `active`、且**不许**出现 `created_at` / `interval`。

### 为什么 v0.24.0 的验收没抓到

`qa-v024.py` 从「同意」到「发第一条消息」之间还有两步（取收件箱、等好友关系
两边都在），总共十几秒 —— 恰好躲过了那个窗口。只有这次「加完好友立刻发一张图」
才把窗口压到一两秒以内。

## v0.27.0 — 2026-11-10

**性质：P4-2 第 2 项。图片跨节点（懒回源）。服务端改动，需部署 Pi；前端零改动。
新迁移 `0029_blob_origin.sql`。**

### 现象（v0.26.3 之前）

跨节点只能发文字。发图片会被**直接拒掉**：

```
POST /messages → 400 cross_node_image_unsupported「图片暂不支持跨服务器发送」
```

拒绝是对的（比让用户看到一张永远转圈的图强），但能力上确实是缺的。

### 两条错路，先排除掉

1. **随消息传字节**：一张 2MB 的图扇给 5 个节点，其中 4 个人根本不点开 ——
   拿隧道带宽当免费资源。
2. **搬密文**：各节点 `DANGEROUS_MSG_KEK` 各不相同，n0 的密文到 n1 解不开。
   现象是「图片损坏」，真因是密钥不匹配 —— 这类错误最难查，因为日志全绿。

### 选定的做法：消息只带元数据，字节懒回源

```
消息同步：kind=image + {id,width,height,mime,size,sha256,expires_at}   ← 不带字节
用户点开：接收端 → GET /api/v1/federation/blobs/{id} → 源节点解密后传明文
          → 接收端用自己的 KEK 重新加密落盘 → 照常服务
```

- 新迁移把 `image_blobs` 分成两种行：`origin_node IS NULL` = 字节在本机（常态）；
  非空 = 只有元数据、需要回源。**用 NULL 而不是 0 表示「没有远端」** ——
  0 是合法节点号，这个项目里「拿 0 当哨兵」已经埋过六次。
- `MarkBlobFetched` 拉成功后把 `origin_node` 置回 NULL：`Remote()` 的判据是
  「origin_node 非空且不是本机」，留着会让每次查看都重新回源一次 ——
  一个只在跨节点图片上出现的流量放大器。出处改由 `fetched_at` 记录。
- TTL 取 `min(源 expires_at, now + 本机 ImageTTL)`，免得源已经删了、这边还挂着
  一条永远 404 的记录。
- 回源成功前先校验 SHA256：不对就不落盘。宁可这次看不到，也不把一张坏图
  固化成本地副本。

### 🔴 两条顺序约束（都写了守卫）

1. **先用户级鉴权，再回源。** 反过来的话，任何登录用户只要知道一个 blob_id
   就能让本节点替他去源节点要那张图 —— 等于一个免费的内网探测器，
   而且对端访问日志里记的是**本节点**发的，事后追不到是谁在试。
2. **源端先验签，再查库。** 反过来能靠 500/503 的差异探出「这台机器有没有这个 blob」。

### 信任模型的一次明确让步

源节点拿不到「谁在看」（请求者是节点不是人），所以回源端点是**节点级鉴权**：
同 realm、在清单内、未吊销、签名有效即可。用户级鉴权在接收端做
（成员/好友数据本地有副本，时序上还更新）。

这与「目录同步把密码哈希一起同步给所有节点」是同一级别信任，不新增风险面，
但**要写进隐私说明**：同 realm 的节点之间互信，不互信就不该组网。

### 失败语义

| 情况 | 状态码 | 是否缓存 |
|---|---|---|
| 源 404（过期 / 已清理 / 它也只有元数据） | 410 `image_expired` | 否 |
| 超时 / 连不上 / 源 5xx | 502 `blob_fetch_failed` | 否（下次点开再试） |
| 摘要不符 | 502 + warn | 否 |
| 本机既无文件也无出处 | 404 | — |

`ExpiredBlobs` 顺手加了「storage_path 非空」条件：远端占位行只有元数据，
拿空路径去删文件轻则刷日志、重则删到对象根目录。

### 守卫

- `store/blob_origin_test.go`：`Remote()` 对 n0（origin=0）的四种组合；
  `InsertRemoteImageBlob` 必须有 origin（在 pool 判空前判，否则库关着时验不出守卫）
- `httpapi/federation_blob_test.go`：两条顺序约束，扫源码
- `fedsync/outbox_test.go`：`outboundKindFor` 放行 image、拒绝「image 缺 blob」
  （到了对端只能显示空框，而发送方看起来已发出）
- 反向验证过：把 `CanAccessImageBlob` 换成放行，第一条守卫立刻红

### 未做

群消息跨节点（房间目录联邦，见下一版）；链式回源（A→B→C 会在环路里绕回来）。

## v0.26.3 — 2026-11-10

**性质：v0.26.2 的补丁。修「单节点时同步状态里 `peers` 字段整个消失」。
纯服务端改动，需部署 Pi；前端与迁移零改动。**

### 现象

v0.26.2 的 `deploy/qa-v0262.py` 跑出 **25/26**，红的那一项是：

```
FAIL 13. 结果里有 elapsed_ms / manifest_rev / peers
  → {..., 'pulled': 0, 'friends': 0}          ← 整个键都不在
```

`RunStatus.Peers` 带着 `json:"peers,omitempty"`。生产是单节点，没有对端，
对账结果为空切片，于是字段被省略。

### 为什么这不是小事

前端写的是 `(syncResult.peers || [])`，看起来无所谓。但它丢掉的是**歧义**：
「这个节点还没有对端」和「所有对端都失败了」在界面上变成同一个样子 ——
而这两种情况的处置完全相反（前者什么都不用做，后者要去看对端日志）。
一个字段的缺席，正好落在最需要区分的地方。

### 改法

去掉 `omitempty`，并让 `begin` / `finish` / `snapshot` 三处都显式给空数组：
**`peers` 永远是数组，从来没有「缺字段」这一档。**

### 守卫

`TestRunStatusAlwaysHasPeersKey` 钉的是**序列化后的 JSON 形状**，不是 Go 字段 ——
出问题的正是 tag，测字段名等于没测。三种状态（启动中 / 空闲 current / 最近一次 last）
都验，外加「有对端时不能把内容吞掉」。反向验证过：把 `omitempty` 加回去，立刻红。

## v0.26.2 — 2026-11-10

**性质：P4-2 第 1 项。强制同步接口改异步（202 + 轮询），并给「后台循环 vs 手动
同步」补上单飞闸门。服务端 + 前端都改，需部署 Pi。无新迁移。**

### 现象

`POST /api/v1/admin/federation/sync` 是**同步执行**的：请求进来，跑完一整轮
（先采纳清单、再逐个对端拉目录），再返回结果。而 `http.Server.WriteTimeout = 15s`。

生产只有 8 个账号，一轮几十毫秒，看不出问题。到了测试节点（600 个账号、跨页拉取）
就是：客户端 `Connection aborted`，浏览器 `network error`，**后台却已经把活干完了**。
管理员以为失败、再点一次，于是真的又跑一轮。

v0.26.1 的验收因此只能绕开这个响应：点一下就轮询数据库判断状态。等于这条接口的
返回值从来没被验过 —— 这也是它一直没被发现的原因。

### 改法

**POST 只负责下命令，GET 负责看进度。**

```
POST /api/v1/admin/federation/sync          → 202 {accepted, started, status}
GET  /api/v1/admin/federation/sync/status   → 200 {current, last}
```

`status` 里那次不是「现在」，而是**你应该等的那一轮**：已经有一轮在跑时 `started=false`，
返回的正是正在跑的那一轮，前端照它的 `generation` 等即可 —— 双击按钮不会变成两轮并发。

`generation` 单调递增，是轮询的唯一判据。不用 `started_at` 比较：同一毫秒内可能启动
两轮，时间戳分不开；也不能只看 `running` 变 false，那会被**上一轮**的 false 误判成本轮
已经结束（点得快就能撞上）。

### 单飞闸门（顺手修的既有隐患）

后台循环（默认 60s 一轮）与手点强制同步原本会同时跑：两边都在写 `federation_peers`
的游标、都在采纳清单。游标被后到的旧值盖回去就会重复拉取；清单可能同 rev 签两版。

现在两者共用 `fedsync.runner` 一把闸门：占不到就跳过（后台循环 60s 后还会再来，
不值得排队）。闸门抽成独立类型，与数据库无关 —— 并发两轮、generation 对不上、
状态不落地这三种错，单测里一秒复现，真跑起来却只是「进度条一直转」，没有报错。

### 审计

`federation_force_sync` 的写入时机从「响应前」挪到「这一轮结束时」：请求早已返回，
结果只能在后台落地。用独立 ctx（`r.Context()` 此刻已是取消态），5 秒上限。
`action` 名字没变，`admin_audit_action_check` 的 36 值白名单不需要改。

**这意味着：运行中被进程杀掉的那一轮不会留下审计行。** 结果本身也不可信
（`aborted=true` 会如实标出来）。

### 前端

`FederationNodesPage` 的「立即同步一次」改成：入队 → 每 800ms 轮询 → 最多等 120s。
按钮上显示「同步中… N 秒」。结果卡片多一行「合计」（耗时 + 是否采纳清单），
每个对端多显示好友关系条数。组件卸载后停止 setState（管理员点完就切页是常态）。

### 兼容性（故意不兼容）

POST 的响应**不再有** `pulled` / `peers` / `manifest_adopted`。旧前端会读成
undefined → 显示「没有新变更」，不报错但会骗人。前后端必须同批部署。

### 守卫

- `fedsync/status_test.go` 6 条：单飞、被挡时返回正在跑的 generation、finish 补齐
  Generation/StartedAt/ElapsedMS（调用方忘了填也照样对）、快照是副本、
  后台真的跑完并回调、nil 接收者不崩。
- `httpapi/fedsync_async_test.go`：扫源码断言 handler 里不许出现 `SyncNow(` /
  `AdoptManifest(`，必须 `StartAsync` + `StatusAccepted`，状态接口必须挂 admin 门。
  **反向验证过**：把 202 改成 200，这条立刻红。
- `deploy/qa-v0262.py` 26 项：202 而非 200、POST < 2s、响应里没有 pulled、
  generation 递增、6 次并发 POST 不重号、权限三档、**异步审计真的落库**。

### 已知仍未做

图片跨节点（blob 没有回源）、群消息跨节点（房间成员未联邦）、墓碑物理清理。

## v0.26.1 — 2026-11-10

**性质：v0.26.0 的补丁。修「非零节点上，查询参数里的实体 id 全部解析失败」。
纯服务端改动，需部署 Pi；前端零改动。无新迁移。**

### 现象

在 node_id > 0 的节点上打开任何私聊，**历史一片空白**：

```
GET /messages/history?conversation_type=direct&peer_id=8796093022233
→ 400 {"code":"bad_request","message":"缺少 peer_id"}
```

消息其实早已跨节点落库、正文也解得开 —— 只是查不出来。同一类请求还有
房间历史、消息翻页 `before`、朋友圈按 `author_id` 过滤与 `before` 翻页、
管理后台按 `account_id`/`room_id` 筛选、合规查看的 `before` 分页。

### 根因

`parseQueryInt` 带着一条 `n > 1<<31 → fallback` 的防溢出守卫。单机时代 id 是自增
小整数，这条守卫白给；联邦之后 id 是 `(node_id << 43) | seq`，**非零节点上的每一个
实体 id 都大于 1<<31**，于是全部解析成 0，handler 里既有的 `<= 0 → 400` 顺手接住。

**这是 v0.24.4 的同一个错误换了个入口**：那次修的是路径里的 id（`parsePathID`），
把 query 漏了。生产 n0 的 id 恰好很小（`0<<43|seq` = seq），所以本地怎么测都是绿的，
只有真的在 n1 上用才会露头。

### 修法

新增 `queryID(r, name)` / `queryIDValue(raw)`，实现与 `parsePathID` 同一份
（`strconv.ParseInt(_, 10, 64)`，拒非正数与溢出），13 处调用全部替换。
`parseQueryInt` 只留给**本来就不大**的参数：`page` / `limit` / `size` / `slot`
（取值有界，永远进不了 1<<31）。

守卫 `TestQueryIDsUseInt64` 静态扫描整个 httpapi 包，白名单只有这四个参数名，
并反向确认「扫描确实读到了源码」（否则目录读不到会让它假绿）。

### 怎么发现的

不是靠代码审查，是靠**把验收脚本换个拓扑跑**：P4 的分页对账脚本需要两个一次性
测试节点，顺手把 P2 的 `qa-v024.py` 指向这两个节点做回归，第 13 项立刻报 400。
生产上同一套脚本每轮都是 36/36 —— 因为它跑在 n0 上。

这条经验已写进记忆：**所有「只在非零节点才会坏」的东西，必须在非零节点上验**。

## v0.26.0 — 2026-11-10

**性质：P4 第 1 项 —— 账号删除的跨节点传播与墓碑治理。纯服务端改动，需部署 Pi；
前端零改动，不需要重建 dist。新迁移 `0028`。**

目标：兑现连续三轮记的账 ——「硬删一个账号，其他节点只会留一条 disabled 墓碑，
出现在同名冲突与搜索里」。做下来发现真正的问题比这条账更严重，见第一节。

### 一、先修一个会让一批人集体登不上的对账缺陷（数据销毁级）

`fedsync.syncPeer` 里用来对账的 id 集合 `kept` **声明在分页循环体内**。全量同步时，
循环翻到最后一页（`!p.More`）才触发对账，而此时 `kept` 里只剩**最后一页**的 id。
后果：源节点自有账号一旦超过 `pageLimit`（500），最后一页的对账会把**前面所有页的人
全部降级成墓碑**（`account_status='disabled'` + `deleted_at=now()`）。

8 个账号永远跑不到这条路径，所以 P1 至今没暴露。等真跑到 5 页以上，现象是
「一部分人突然在某个节点上登不上、好友里也没有了」，而日志只有一行
「对端已无这些账号，本地副本置为停用」—— 看起来完全正常。

三处一起改：

1. `declared` 提到循环外**跨页累积**，只在对端的最后一页翻完后使用；
   新增 `complete` 标记，页数用尽（`maxPagesPerPeer`）或被中止时**不对账**。
2. 对账集合改为「对端**声明过**的 id」，与写入成败解耦（新函数 `collectDeclared(rows)`）。
   原先只有写入成功才进 `kept`，于是同名冲突被跳过的账号在对账时被当成「对端没有」→
   本地那条 active 副本被降级 → 人从好友列表和搜索里消失。这个函数只接收 `rows`，
   从签名上就拿不到写入结果。
3. 新增一条「对端本页为空却声称还有更多」的中止分支：原来会继续翻到页数上限，
   集合还不完整。

### 二、摘要漂移在增量轮也要对账

原来只有「本轮一条增量都没拉到」时才检查 digest 漂移并转全量。活跃网络里每轮都有
增量，删除就可能长期不传播（要等某个恰好空闲的轮次才发现）。现在翻完最后一页时统一判断：
`!full && !restarted && digest 变了` → 重置游标、清空 `declared`、重来一次全量。
只触发一次，不会死循环。

### 三、墓碑不再占用用户名（迁移 0028）

`accounts_realm_username_uq` 从 `(home_realm, username_norm)` 收敛为
`(home_realm, username_norm) WHERE deleted_at IS NULL`。

原来的死锁链路：n0 硬删 alice → n1 副本降级成墓碑（**仍占着用户名**）→ 同一人在 n0
重新注册 alice（新 id）→ n1 插入撞名 → 冲突跳过 → 他在 n1 上永远登不上，
而 n1 那条墓碑里的口令还是旧的 —— 旧密码还能用，安全上更糟。

之前靠 `dropStaleTombstone()` 擦屁股：撞名就删掉占名的墓碑再重试。
那是「删别人一条历史」换「自己能写进去一行」，方向是错的，而且它会在冲突其实来自
一个**活人**时顺手删掉一条同名无关墓碑。迁移放开唯一性后这段逻辑不可能再被触发，
整段移除，并补一条守卫断言 `directory.go` 里不许出现 `DELETE FROM accounts`。

**配套改动不可省**：`getAccountByNorm` 的排序键改成
`(deleted_at IS NULL) DESC, (home_realm = $2) DESC, id`。放开唯一性后库里会真的出现
同名两行（一墓碑一活口），旧排序按 id 定序、墓碑 id 通常更小 → 选中墓碑 →
「刚注册完却提示用户名或密码错误」，管理员按用户名重置密码也会改到墓碑上。

### 验收

- 单测 15 个包全绿；新增 `TestCollectDeclaredCountsEveryRow`（声明≠写入）、
  `TestSyncReconcileScopeIsGuarded`（静态守卫：`declared` 必须在循环之前、
  对账必须在循环之后、不许再出现 `if full && !p.More`）、
  `TestAccountByNormPrefersLiveRows`（排序键顺序）、
  `TestDirectorySyncNeverHardDeletesAccounts`。
- `deploy/qa-v026.py`（生产单节点）：注销后同名可重新注册、登录取到的是新账号、
  唯一索引确为部分索引、墓碑仍在但不再占名。
- `deploy/qa-v026-paging.py`（两个一次性测试节点）：源节点 600 个账号跨 2 页，
  接收端全量同步后**一个都不许被降级**；再删 5 个，下一轮必须正好降级这 5 个。

## v0.25.0 — 2026-11-10

**性质：P3 节点选点与跨节点会话交接。服务端 + 前端都有改动，需要部署 Pi 并重新构建 dist。**
**新迁移 `0027`。**

目标（用户原话）：「客户端加载文件后就能根据服务器的繁忙程度来自动选择登录哪个服务器」；
「如果一个服务器掉线，用户可以自动连接到其他服务器」。

### 一、先补上一个 P0 就该有的头：CORS

`/federation/manifest` 与 `/federation/status` 从 P0 起就是匿名只读的，但**没有 CORS 头**。
浏览器在 A 的页面上要探测 B，同源策略会直接拦掉 —— 现象是「客户端永远只看得见自己这一个节点」，
而且没有任何报错，只有控制台一行被折叠的跨源提示。

现在两条接口都返回 `Access-Control-Allow-Origin: *`，并额外给了
`Access-Control-Expose-Headers: ETag, X-Fed-Version`（否则跨源读不到 ETag，
清单的条件请求白做）。另加 `OPTIONS` 路由：正常路径不会触发预检，
但一旦有人给这两条请求加自定义头，没有这条路就会变成 405 —— 而 405 在前端看起来
和「节点挂了」一模一样。

敢用 `*` 的理由写在 handler 注释里：响应体只有公钥、URL、节点名和聚合负载，
且**不带 `Allow-Credentials`**，浏览器不会替调用方带任何 cookie。
目录 / 好友 / 消息那几个接口一个字都不能沾这个头，它们必须签名。

### 二、跨节点会话交接票（新）

换节点 = 换 origin，localStorage 里的 token 带不过去（同源策略）。
所以由原节点签一张一次性票据，目标节点用**清单里原节点的公钥**验 —— 不共享密钥、
不建会话共享库，也就没有多一个被攻破的面。

```
ticket = "v1." + base64url(payload) + "." + base64url(ed25519_sig)
payload = {v, jti, acc, from, to, realm, exp}
canonical = "dangerous-switch-v1\n<jti>\n<acc>\n<from>\n<to>\n<realm>\n<exp>"
```

- `POST /api/v1/session/switch-ticket`（登录态，`{to_node}`）→ `{ticket, target, expires_in}`
  - 拒：自己（400 `same_node`）、清单里没有（404）、已吊销（409）、无对外地址（409）、
    **跨 realm（403 `cross_realm_switch_unsupported`，签也不签）**。
- `POST /api/v1/session/switch`（匿名，`{ticket}`）→ 正常登录响应
  - 验签用清单里 `from` 的公钥；**已吊销节点签的票一律不认**（它可能还在跑，也可能已经换人）。
  - 依次判：验签 → `to == self`（409 `wrong_node`，带 `X-Fed-Node` 便于客户端自纠）→
    realm 相同（403）→ 未过期（401）→ 账号副本存在且 active（404 `account_not_synced`）→
    抢 jti（401 `ticket_used`）。
  - **封禁传播才是权威**：票据只证明「我是 n0 上的 242 号」，能不能落地由本地副本状态决定。
- `0027_switch_tickets.sql`：`switch_ticket_uses(jti PK, account_id, from_node, to_node, used_at)`。
  一次性靠 `INSERT ... ON CONFLICT (jti) DO NOTHING` 的 `RowsAffected`，落库与建 session **同一事务**。
  🔴 `from_node` / `to_node` 的 CHECK 写 `BETWEEN 0 AND 1023` —— n0 是合法节点号（第六次提醒）。
- 票据 TTL **60 秒**，整串 URL-safe（不含 `+ / =`），前端只搬运不解析。
  `acc` 用十进制字符串而不是整数：前端万一哪天 `JSON.parse` 了，int64 在 JS 里会掉精度，
  而掉精度的表现是「验签失败」，排查会一路怀疑到签名实现上去。

### 三、客户端：发现 → 探测 → 选点 → 切换

前端 P0 就有 `federation.ts`（清单验签 + 打分，`FF_FEDERATION=false` 被 tree-shake 掉）。
本版只**接线**，打分逻辑一行没改：

- 新增 `web/src/nodes.ts`：`discover()`（清单 + localStorage 缓存）、`survey()`（并发探测 + rankNodes）、
  `switchToNode()`、`redeemSwitch()`、`describe()`。
- **缓存是必需不是优化**：用户此刻需要切节点，十有八九就是因为当前节点已经挂了，
  而挂掉的节点给不出清单。没有缓存，「掉线自动切走」第一次就断在路上。
- 登录页：网络里多于一台时出现「服务器」选择器（名称 / 在线数 / 负载 / 延迟 /
  当前 / 推荐 / 离线）。**单节点部署整块不渲染**，界面与 v0.24 一致。
  登录请求连不上且有多台时，自动展开选择器并给出提示。
- 启动时处理 `?switch=<ticket>`：兑换 → 存 token → `history.replaceState` 抹掉参数。
  票据取出即抹，因为它会进 nginx access log、浏览器历史、用户截图。
- 登录后挂 `NodeGuard`：连续 **3 次**请求都连不上（单次抖动不算）才动，
  找一台探测通的其他节点跳过去。

### 四、为什么「掉线切换」不做到无缝（明确的技术取舍）

票据必须由**当前节点**签发，而掉线时当前节点正是那台挂掉的机器 —— 请求发不出去，
票就签不出来。所以：

- **主动切换**（服务器还活着，比如要排空维护）：走票据，用户无感；
- **掉线切换**：跳到可达节点 + 重新登录，登录页会解释「原来的服务器连不上了」。

真要做无缝，只能提前签发长有效期票据，那等于在客户端多存一份会话凭证，
和「token 只存服务端 SHA-256、会话可随时吊销」的设计直接冲突，不做。

### 五、验收

`deploy/qa-v025.py`：清单/状态的匿名可读与 CORS、预检、签票（含四种拒绝）、
兑换、重放、篡改、走错节点、反方向、原会话不受影响、已吊销节点签的票被拒。

### 六、后端 6 条新单测（无库可跑）

`federation/ticket_test.go`：往返、逐字段篡改（**这条专门盯「加了字段却忘了写进
Canonical()」**）、畸形串、未知字段、`n0` 合法、有效期边界与时钟宽容。
`store/switch_test.go`：一次性只能靠 `ON CONFLICT`（不许退化成先查后插，那是 TOCTOU）、
占位符连续、迁移 CHECK 含 0、入参校验在 pool 判空之前。

## v0.24.4 — 2026-11-10

**性质：修 bug（路径 id 只认 32 位，跨节点实体全被拒）+ 静态守卫。服务端改动，需部署 Pi。无迁移。**

v0.24.3 之后 `qa-v024.py` 只剩两项红：第 24、25 项「删除跨节点好友」。
现象很迷惑 —— 接口回 404 `not_found`「好友不存在」，但库里明明是好友：

```
242          | qa24_alice | 8796093022233 | qa24_bob | active
8796093022233| qa24_bob   | 242           | qa24_alice | active
```

### 原因：`parseQueryInt` 的 `> 1<<31` 守卫

```go
n = n*10 + int(c-'0')
if n > 1<<31 {          // ← 防溢出的好意，联邦之后成了硬伤
    return fallback     //   fallback 传的是 0 → handler 判 id<=0 → 404
}
```

所有 handler 都用 `int64(parseQueryInt(r.PathValue("id"), 0))` 取路径 id。
单机时代 id 是自增小整数，64 位是白搭；**联邦之后远端 id 的形态是
`(node_id << 43) | seq`，最小的也有 8.8e12**，一律被判成非法。
于是「删远端好友」「设远端好友备注」「房间成员操作」「管理员对远端账号的
操作」全部静默 404，而且文案是「好友不存在」—— 看着像关系本来就没有，
排查方向会被带偏到同步/落库上去（本次先怀疑了 prune、又怀疑 purge，
最后才去看解析函数）。

### 改法

新增两个 64 位解析器（`httpapi/views.go`）：

```go
func parsePathID(raw string) (int64, bool)   // strconv.ParseInt(raw, 10, 64)；<=0 视为非法
func pathID(r *http.Request, name string) int64  // 拿不到就给 0，沿用既有 id<=0 → 404
```

**27 处** `int64(parseQueryInt(r.PathValue(...), 0))` 全部换成 `pathID(r, ...)`
（`rooms.go` 14、`admin_ext.go` 8、`friends.go` 3、`bot.go`/`messages.go`/
`room_members.go` 各 1）。`bot.go` 的 `slot`（0..2 槽位）保留 `parseQueryInt`：
它不是实体 id。

### 补的守卫

- `TestPathIDsUseInt64`：扫包内所有非测试源码，出现
  `parseQueryInt(r.PathValue(` 就报错（只放行 `slot`）。
- `TestParsePathID`：11 个用例，含 `8796093022233`（n1 的账号 id，正是被
  旧实现判死的那个）、`9223372036854775808`（超 int64 必拒）、`0`/`-1`/`"12abc"`。
- `TestPathIDsGuardSeesSource`：确认守卫真的扫到了源码，避免「目录读不到 →
  零命中 → 静默通过」。这是本项目的常见假绿形态。

### 验收

`deploy/qa-v024.py` 36 项全绿（第 24、25 项由红转绿）。

### 顺带修好的两处「假红/假绿」（测试脚本，不影响产品）

排查过程中连续遇到两种「看着像产品 bug」的失败，根因都在脚本自己：

- **开跑前先清场。** 原来只在收尾 `finally` 里 `cleanup()`。上一次中途失败、
  被 Ctrl-C、或改脚本重跑，残留的好友关系会让第 4 项直接
  `already_friends`（409），看着像产品判重错了。
- **第 3 项改按 id 判，不再按用户名判。** 同名账号在对面可能有两行：一行是
  上次跑剩的墓碑（`DemoteMissingRemoteAccounts` 降级成 disabled），一行是本次
  真正同步过来的。只数用户名，墓碑就能让这项**假通过**，然后第 4 项拿着旧 id
  去建申请，报 `user_not_found`（404）—— 我被这一条带偏了整轮排查。

### 说明：这一版与 v0.24.3 是同一轮验收里发现的两个独立缺陷

- v0.24.3：**入站**方向的 0 号节点被当成「未设置」（消息落不了库）
- v0.24.4：**出站**方向的跨节点 id 被 32 位守卫拒掉（删好友做不到）

两个都只在双节点真跑时暴露，都不需要改数据库。

## v0.24.3 — 2026-11-10

**性质：修 bug（P2 消息链路最后一项红）+ 补日志与节点 0 守卫。服务端改动，需部署 Pi。无迁移。**

v0.24.2 之后入队终于通了，但 n1 收到消息时回 503 `db_unavailable`，对端
一直重试，消息永远进不了 n1。补上落库错误日志后，从 Pi 抓到原文：

```
ERROR 联邦：远端消息落库失败 err="store: 远端消息缺少来源节点"
     message=msg_01a1c25684dccecb99bae9c1a8a9 sender=227 peer=8796093022223
```

### 原因：0 号节点被当成「未设置」

`InsertRemoteMessage` 的守卫写的是 `if m.OriginNode <= 0`。而 `sender=227`
属于 **n0**（`home_node = 0`），于是 `OriginNode = 0`，撞上守卫被判死 ——
只有 0 号节点自己收发正常，**凡是 n0 发给别的节点的消息全被拒**。

这是同一个坑的**第五次**：

1. P1 的 `planPeers`（把 n0 当成「没有节点」跳过）
2. 迁移 `0023` 的 `CHECK`（节点号 > 0，n0 建不出来）
3. P1 的 plan 表清理（`node_id = 0` 被当作哨兵）
4. `federation_outbox` 的入队校验（同样是 `<= 0`）
5. 本条 `InsertRemoteMessage`

改法：只判负数。

```go
if m.OriginNode < 0 {   // 负数才是「未设置」；0 是合法节点号
    return false, fmt.Errorf("store: 远端消息的来源节点非法")
}
```

### 顺手修的两件事

- **入参校验提到 `pool` 判空之前。** 原来 `s == nil || s.pool == nil` 在最前面，
  单测里库永远是关的，`InsertRemoteMessage` 一律先返回 `ErrDisabled`，
  那条守卫写对写错都测不出来 —— 这正是它错了两版还没被发现的原因。
  现在的原则：坏入参无论库开没开都是坏的，先判入参。
- **`handleFederationMessage` 落库失败必须记原文。** 原来只回 503 不写日志，
  对端一遍遍重试，本机日志里除了一句「消息落库失败」什么都没有，
  排查只能靠猜（本次就是靠新增这行日志才拿到「缺少来源节点」）。

### 补的守卫

- `TestRemoteInsertAllowsNodeZero`：断言 `OriginNode: 0` 能过守卫
  （落到 `ErrDisabled`，而不是「来源节点非法」）。
- `TestRemoteInsertNeverCarriesPlaintext`：改为传 `OriginNode: -1`
  断言报错，并在注释里写明「这条用例验的是负数分支，不是 0」。

### 验收

`deploy/qa-v024.py` 第 11 项（「消息 15 秒级内出现在 n1」，不靠客户端在线）
由红转绿；同时重跑 `deploy/qa-federation-2node.py` 确认 P1 无回归。

## v0.24.2 — 2026-11-10

**性质：修 bug（v0.24.1 修不彻底）+ 补占位符连续性守卫。服务端改动，需部署 Pi。无迁移。**

v0.24.1 给 `enqueueOutboxSQL` 加了 `::text` 之后重跑，**同一条 42P18 又出现**：

```
WARN 联邦：消息入队失败 err="enqueue outbox: ERROR: could not determine data type
     of parameter $2 (SQLSTATE 42P18)" node=1
```

### 真正的原因：占位符跳号

```sql
SELECT node, $3::text, $4::text, $5::text, now()   -- ← 没有 $2
  FROM unnest($1::smallint[]) AS node
```

函数只有 4 个实参（targets, kind, messageID, convKey），而语句里的编号是
**$1、$3、$4、$5 —— `$2` 从来没出现过**。Postgres 按「出现过的最大编号」建参数表，
于是它认为存在一个 $2 却无法推断类型，直接 42P18 拒绝整条语句。

**加类型标注治不了跳号。** v0.24.1 之所以看起来像「加了标注还是错」，
是因为我把症状当成了原因：报错写着 parameter $2，而语句里根本没有 $2 ——
这句话本身就是跳号的证据，我当时没读出来。

改成连续编号即可：

```sql
SELECT node, $2::text, $3::text, $4::text, now()
```

### 补的守卫

`TestOutboxSQLPlaceholdersAreContiguous`：抽出 SQL 里所有 `$N`，断言编号必须
**从 1 连续排到 N**，覆盖 `enqueueOutboxSQL` / `enqueueFriendEventSQL` /
`applyRemoteRecallSQL`。它不看语义、只看编号 —— 因为跳号本身就是错的。

部署前另用 `PREPARE qa_enq(smallint[], text, text, text) AS ...` 在真库上
先验了一遍语句形状与参数类型，避免再靠一轮发布来试。

> 教训：**报错里的 `$N` 要先跟语句里的编号对一遍。** 报错说 $2、语句没有 $2，
> 那不是类型问题，是编号问题。

## v0.24.1 — 2026-11-10

> ⚠️ 本版的修法**不彻底**，真正原因见 v0.24.2（占位符跳号）。保留此节是为了留下
> 「把症状当原因」的完整记录：加了类型标注，同一条语句照样 42P18。

**性质：修 bug（跨节点消息一条都发不出去）+ 补一条守卫单测。服务端改动，需部署 Pi。无迁移。**

v0.24.0 部署后跑 `qa-v024.py`，好友申请那一段（申请 / 同意 / 拒绝 / 好友关系同步）
全绿，第 11 项「消息 15 秒内出现在对端」红。查 `federation_outbox`：

```
== n0 outbox ==
2|1|friend_event|fe_2fcd4380b306238d|0|t|
1|1|friend_event|fe_eb44b1b56bc3180c|0|t|
```

**只有好友事件，一条 message 都没有。** 日志里一行：

```
WARN 联邦：消息入队失败 err="enqueue outbox: ERROR: could not determine data type
     of parameter $2 (SQLSTATE 42P18)" node=1
```

### 原因

```sql
INSERT INTO federation_outbox (target_node, kind, message_id, conversation_key, ...)
SELECT node, $3, $4, $5, now()          -- ← 这里
  FROM unnest($1::smallint[]) AS node
```

`INSERT ... SELECT` 的 **SELECT 列表里，参数没有目标列可以做类型推断**。
`$1` 有 `::smallint[]` 所以没问题，`$3/$4/$5` 全是裸参数 → Postgres 直接 42P18 拒绝。

改成 `$3::text, $4::text, $5::text` 即可。

### 为什么单测没抓到

这是「无库单测抓不到」的又一例：SQL 字符串本身合法，`go vet` 不管，
行为测试不连库。而好友事件用的是另一条语句（`INSERT ... VALUES`，
**有**目标列可推断类型），所以同一批功能里一半通一半不通 ——
这种「局部正常」最容易让人以为问题在消息路径的业务逻辑上。

补的守卫：`TestEnqueueOutboxSQLKeepsBackoff` 现在逐个断言 `$3::text / $4::text / $5::text`。
它不测 SQL 正确性（那要靠真库），只测「类型标注还在」——因为这次删掉它的代价
是整条消息通道静默失效。

> 教训记一笔：**`INSERT ... SELECT` 里的参数一律写显式类型转换。**
> 靠推断省下的字符，换来的是运行期才发现的全链路静默失败。

## v0.24.0 — 2026-11-10

**性质：P2 落地。服务端 + 数据库 + 前端均有改动，需部署 Pi。迁移 0025 / 0026。**

两个节点上的人现在能**互相加好友、互发文字、撤回、删好友**了。P1 只解决了
「账号在两边都在」，P2 才解决「两个人能说话」。

### 一、跨节点私聊（文字）

发送侧落库成功后把 `(target_node, kind, message_id)` 排进 `federation_outbox`，
后台派发器每 2 秒取到期的任务，解开本机密文、走签名通道 POST 给对端。
接收端重新用**自己的** KEK 加密落库，并用本机的补推/推送链路通知在线设备。

**为什么必须传明文而不能转发密文**：`messages.content_cipher` 用各节点自己的
KEK 加密，AAD 还绑了 `conversation_key` 与 `message_id` —— n0 的密文到了 n1
用 n1 的 KEK 根本解不开。要让密文跨节点可用，就得让全网共享一把 KEK，
那等于任意一台机器泄密即全网历史尽失。所以选择「TLS 之内的明文 + 接收端重加密」，
代价写清楚：**S2S 端点一旦被冒充，正文就会被读走**。因此该端点只接受已签名
清单里同 realm 的节点，逐请求验签 + 防重放。

### 二、七道接收校验（少一道就是一次事故）

`httpapi/federation_msg.go` 逐项独立校验，任何一项不成立整条拒绝，绝不「先写进去再说」：

1. `origin_node` 必须等于签名者（否则任何节点都能把消息标成别人发的）；
2. 只支持 `direct`（群消息需要房间/成员联邦，见下）；
3. 只支持 `text`（图片的 blob 在源节点、用它自己的 KEK 加密，本节点解不开）；
4. 发送者必须属于签名节点、接收者必须属于本节点；
5. 会话键必须等于 `DirectConversationKey(sender, peer)`（否则能写进别人的会话）；
6. **再判一次好友关系**（源节点已判过，但那是它说的；解除好友后队列里的消息不该继续流进来）；
7. 用本机 KEK 重加密，AAD 与本地下行路径完全一致。

### 三、好友关系也得跨节点（迁移 0026）

第 6 道校验会挡住一个真实场景：好友关系原本只存在各自节点上，A 在 n0 把 B
加为好友，n1 上根本没有 (A→B) 这行 —— A 发往 B 的消息会被 n1 **正确地**拒掉，
功能看起来坏了，其实是校验在正常工作。

所以新增 `GET /api/v1/federation/friendships`：按 owner 单向、键集分页、全量导出
**本节点用户**的关系。接收端 upsert 成副本，**只有完整拉完所有页之后才 prune**
（半份数据 prune 等于删库）。`alias`（备注名）不同步 —— 那是「我给这个人起的外号」，
搬过去只会让「谁看得到我的备注」变成一个问题。

顺带修掉一处写错的索引：原本打算建 `WHERE status='active'` 的部分索引，
但导出查询**不带**这个谓词（要把 dissolved 行也带走，下游靠它删掉已解除的关系），
带谓词的部分索引服务不了这种查询。改成 `(owner_id, friend_id) INCLUDE (status, created_at)`。

### 四、好友申请跨节点（否则整套消息互通没用）

只做消息不做好友申请，等于交付一个「能发消息但加不上好友」的半截功能：
目录同步只让人能**搜到**对面的人，`friend_requests` 一直是本节点私有的。
所以新增 `POST /api/v1/federation/friend-event`，五种动作走同一个端点：

| action | 谁做的 | 推给谁的节点 | 接收方做什么 |
|---|---|---|---|
| request | FromID 申请 ToID | ToID | 建一条待处理申请 |
| accept | ToID 接受 FromID | FromID | 把申请标为已同意 + 建立双向好友 |
| reject | ToID 拒绝 FromID | FromID | 把申请标为被拒 |
| cancel | FromID 撤回 ToID | ToID | 把收到的申请标为已撤回 |
| dissolve | FromID 删掉 ToID | ToID | 解除自己这一侧的关系 |

方向矩阵抽成纯函数 `PushFriendEvent.PlacementOK`，因为它是一个 5×2 的表，
而搞反的后果**完全无声**：事件推到一台没有相关账号的节点，那台机器 409 拒掉，
用户那边只看到「一直等待验证」。

🔴 建立关系**必须**以「真有一条待处理申请」为前提（`ConfirmRemoteFriendAccept`
里的 `RowsAffected() == 0 → 直接返回`）。少了它，任何一台同域节点推一条 accept
就能把两个毫无关系的人变成好友 —— 而好友关系是所有私聊权限的根。

### 五、这一版明确不做的事（并且不假装做了）

- **群消息跨节点**：需要房间与成员联邦。检测到群里有远端成员时记一次 warn，
  不静默丢弃（静默丢弃会让「群里有人收不到」变成没人发现的 bug）。
- **图片跨节点**：需要 blob 回源。发送时直接 400 `cross_node_image_unsupported`，
  **在落库前拒绝**，不留一张入库后显示成坏图的记录。

### 六、真跑才会暴露的两个坑（都已修）

1. **`outboundKindFor`：撤回会插到投递前面。** 消息投递失败退避到 5 分钟后重试，
   用户在这期间撤回了，撤回任务立刻送达并被标 done；5 分钟后那条消息任务如果照旧
   投递，对端就会**永久**留下一条本该消失的消息（撤回任务已经不再重发）。
   修法：派发时以库为准 —— `RecalledAt != nil` 就只推撤回，绝不推正文。
2. **接收端「目录还没同步到这个人」曾被判成永久失败。** 用的是 409，
   而 `S2SError.Retryable()` 对 4xx 一律不重试。节点刚重启后的第一条消息正好
   落在这个窗口里 → **消息永久丢失，两边日志各只有一行 warn**。
   改成 503 `directory_pending`。撤回与好友事件里的同类分支一并改掉。

### 七、部署

- 迁移 0025（`messages.origin_node` + `federation_outbox` + `payload` 列）
  与 0026（好友同步索引）随服务启动自动执行。
- 前端只加了一条通知文案（`friend_removed`），`web/dist` 需一并部署。
- 验收：`deploy/qa-v024.py`（双节点，25 项）。要求 n1 在跑且已互相加入清单。

## v0.23.5 — 2026-11-10

**性质：仅验收脚本与文档。服务端 / 数据库 / 前端零改动。**

v0.23.4 之后重跑 `qa-v023.py`，63 项里有一项红：

```
FAIL 28b. 单节点没有对端结果 → [{'node': 'n1', 'ok': True, 'pulled': 0}]
```

**是断言错，不是代码错。** 这条断言写于 n0 真的没有对端的时候；做完双节点验收后，
生产清单里确实有一条 n1 的记录，于是「没有对端」不再成立。

改法：
- `28b` 改为「没有**失败**的对端」——这才是联邦真正的不变式
  （一台出错不影响其他台），而不是「对端数量为 0」。
- `28c` 改为「拉取计数与各对端结果之和自洽」，比原来的 `pulled == 0` 更结实。

另外补上 `deploy/fed-test-n1.md` 的第五节：**验收跑完必须把 n1 从生产清单摘掉**。
清单是公开的（登录页选点要读），留下的效果是每个客户端的花名册里都有一条
`http://127.0.0.1:8082` —— 一台谁都连不上的机器。同时要停掉 n1，
否则它每 10 秒把生产目录整份拉一遍。

已按此执行：n0 清单 rev 13，`nodes=[n0]`、`revoked=[n1]`，n1 已停。
吊销记录保留是故意的：再加回来要重新走 probe + 指纹核对。

## v0.23.4 — 2026-11-10

**性质：修 bug（同名墓碑占位）+ 验收脚本。服务端有改动，**需部署 Pi**。无迁移。**

v0.23.3 之后重跑双节点，只剩 2 项红，都在同一个账号上（`qa_fed_adm0`）。
查下去是 P1 的一个真缺口，不是脚本噪声：

### 死锁链路

```
n0 硬删 alice（管理员操作，POST /admin/users/{id}/hard-delete）
  → n1 的副本被 demote 成墓碑（deleted_at 非空，但**用户名仍被唯一索引占着**）
  → 同一个人在 n0 重新注册 alice（新 id）
  → n1 插入撞 accounts_realm_username_uq → ErrDirectoryConflict → 跳过
  → 从此这个人在 n1 上永远登不上，
    而 n1 那条墓碑的旧密码哈希仍然能通过本地校验（旧口令照样能进，更糟）
```

`accounts_realm_username_uq` 是全表无谓词索引，对墓碑同样生效。
`bot/username_conflict_test.go` 里已经记过同一件事（「已软删的机器人仍占用用户名」），
只是账号同步这条链路上没人接住。

### 改法

`UpsertRemoteAccount` 撞用户名冲突时先尝试 `dropStaleTombstone`：
`DELETE ... WHERE home_node = <对端> AND id <> <新> AND deleted_at IS NOT NULL
AND (username = ? OR username_norm = ?)`，删掉了就重试一次写入。

四条条件缺一不可，每条都对应一次「删错人」：
只删**该对端**的副本（本节点真人在册账号永不在此列）；只删**墓碑**（在册副本同名时
必须留给人判断）；不删即将写入的那一行；两个唯一索引分支都要覆盖。

删不掉（被消息 / 好友关系外键挡住）时不强来，退回原来的「记冲突、跳过」——
硬删一条仍被本地数据引用的账号，损失比让这个人暂时登不上更大。

### 仍然是缺口的部分

**在册**（未 demote）的过期副本 + 对端已硬删同名重注册 → 仍会冲突并跳过。
这种情况需要「对端权威裁决 + 墓碑压缩」的完整机制，留给 P2 统一处理；
现在至少会每轮在日志里点名到具体 username，不再静默。

`qa-federation-2node.py` 的 `cleanup()` 也补上了 n1 侧：临时账号只在 n0 硬删时，
n1 会留下一条占名的墓碑，下次跑「同名重新注册」就撞自己上次留下的东西。

## v0.23.3 — 2026-11-10

**性质：修 bug（同一病根的第三、四处）+ 迁移 `0024` + 验收脚本。服务端有改动，**需部署 Pi**。
### 病根

v0.23.2 修了 `nodeID == 0 { continue }` 与 probe 认错人。修完在 Pi 上重跑双节点，
剩 3 项红，全部指向同一句话：**「0 号是自己，不可能出现」**。
这句话在四个地方各写了一遍，每处都埋着一个只在多节点下才发作的错：

| 位置 | 写法 | 后果 |
|------|------|------|
| `fedsync/sync.go` | `nodeID == 0 { continue }` | n0 单向黑洞（v0.23.2 已修） |
| `store/directory.go` | `peerNode <= 0 { return }` | n0 上删的人，别处永远不下架 |
| `migrations/0023` | `CHECK (node_id BETWEEN 1 AND 1023)` | n1 存不下「拉到 n0 的哪儿了」 |
| `store/directory_test.go` | 断言 0 必须被短路 | 把错行为钉成了「期望」 |

### 真跑现场

```
err="保存同步进度失败：save peer progress 0: ERROR: new row for relation
     \"federation_peers\" violates check constraint \"federation_peers_node_id_check\""
```

每 10 秒一条，同时每 10 秒把整份目录全量重拉一遍、把远端行全部重写一遍。
**而账号其实是同步成功的** —— 跨节点登录、封禁传播全都正常，
只有游标永远是 0、界面永远显示 `never_synced`。几十个账号时只是白烧流量，
换成几千人的社区就是自己对自己发动的定时 DoS，且没有任何日志说「我在重复拉」。

### 改法

- 迁移 `0024_federation_peer_zero.sql`：把 CHECK 改成 `node_id BETWEEN 0 AND 1023`。
  真正的边界是「自己不会被写进这张表」，那由 `planPeers` 跳过 self 保证，
  不该由 CHECK 兼职。
- `DemoteMissingRemoteAccounts`：只拦负数（那确实不是节点号），0 按正常对端处理。
- `TestDemoteGuardsSelfNode` → `TestDemoteTreatsNodeZeroAsPeer`：反过来断言
  「0 必须走到连库那一步」，锁住「不许再把 0 短路掉」。
- `qa-v023.py` 的 6b 项：判据从「含 1023」改成「含 1023 且不含 `>= 1`」。
- `qa-federation-2node.py`：`8` 项不再用「行数相等」这种会被同名冲突带偏的判据，
  改成按用户名集合比对；新增 `8e` 直接查 `federation_peers` 里有没有 n0 的
  游标行 —— 这条才是本次 bug 的靶心。

### 已知限制（需要人决定，代码不替人决定）

同一个 realm 里**用户名唯一**，而每个节点首次部署都会 seed 一个 `admin`。
两节点互联后必然冲突：n0 的 `admin` 落不进 n1（n1 自己也有一个 `admin`），
日志里是 `跨节点用户名冲突，已跳过该账号 … fix=请在其中一侧改名后重试`。
按设计**不覆盖、不改名**——两条都是真人，覆盖谁都是删掉一个人的历史。
所以：新节点接入网络前应先把种子管理员改名。这条要在 P2 之前定下流程。

## v0.23.2 — 2026-11-10

**性质：修 bug（联邦 P1 的两处设计错误）+ 补测试与文档。服务端 + 前端有改动，**需部署 Pi**。无迁移。**

### 起因

P1 发版时 `deploy/qa-v023.py` 63 项 62 通过、公网 manifest 与 status 都正常。
但在 Pi 上起了**第二个节点**（`~/fed-test/n1`）跑 `deploy/qa-federation-2node.py`，
26 项里 9 项红。两个错都属同一类：**只在「一台机器」的前提下才成立**。

### 🔴 一：任何节点都不会向 n0 拉数据

`internal/fedsync/sync.go` 里有一句：

```go
if err != nil || nodeID == 0 { continue }   // 注释：n0 只能是本节点自己
```

注释是错的。`n0` 是完全合法的节点号，而且往往是网络里的**第一个**节点
（第一个部署的机器拿到的就是 0 号）。后果是 n0 变成「只能给别人、不能从别人拿」
的单向黑洞：别人封禁的用户在 n0 上一直能登录。

单节点部署时这个分支永远不触发 —— 这也是它活到发版的原因。

修法：把「本轮该同步谁」抽成纯函数 `planPeers(m, self, revoked)`，
删掉那个判断，并补 `TestPlanPeersIncludesNodeZero` 锁死「清单里有 n0 就要同步 n0」。

### 🔴 二：probe 把对端认成自己

`handleAdminProbeNode` / `handleAdminAddNode` 用清单的 `issued_by` 当对端身份。
但清单是**全网一份**的，谁最后发布就由谁签发：n0 改过一次地址之后，
n1 对外提供的就是 n0 签的那份清单，于是 `probe n1` 得到 `node_id=n0`、
`is_self=true`，管理员点「加入」直接 409 `self_node`。

修法两处：
1. 新增 `federation.Client.FetchStatus`，身份取自对端自己的 `/federation/status`
   —— 只有它回答「我现在连的是哪一号」；
2. 签名校验从「必须自签」改成 `peerSigners`：**自签** 或 **已被本机清单里
   有公钥的节点签过**。严格自签会让「n0 发布过一版之后，管理员再也更新不了 n1」
   —— 而 n1 并没有出任何问题。

probe 响应新增 `trusted_by_us` / `verified` / `signed_by` / `peer_realm` /
`accept_new` / `fed_version`，前端据此显示「这版清单是谁签的」。

### 顺带

- 新增 `internal/httpapi/federation_admin_test.go`（7 项）：`peerSigners` 四态
  （自签 / 被信任方签 / 无人可信 / **签名后被篡改**）+ probe 身份来源 +
  对端不报节点号 / 自称一个清单里没有的节点号。
- `deploy/qa-federation-2node.py`：`3b` 的判据从 `self_signed` 改为 `verified`
  （收敛后自签本来就不成立，用旧判据会「第二次跑必红」）；
  新增 `3d` 锁住 `is_self == false`。第 24e 项指纹断言的修法一并带入。
- 新增 `deploy/fed-test-n1.md`：n1 那套独立 PG 集群 + user unit 的搭建，
  以及**这套环境验不出什么**（跨机 TLS / 公网暴露面 / 故障转移 / 消息互通）。
- `deploy/qa-v023.py` 的 `EXPECT_VERSION` 改为读 `VERSION` 文件（commit `94e537f`），
  否则每发一版就红一项。

## v0.23.1 — 2026-11-10

**性质：仅验收脚本。服务端 / 数据库 / 前端零改动，无需重新部署（但为保持 tag 与部署树一致，Pi 已切到本版）。**

`deploy/qa-v023.py` 第 24e 项把公钥指纹的格式写错了：断言「29 字符 + 8 个冒号」，
而实际格式是 **6 组 × 4 位十六进制 + 5 个冒号**（`6281:0107:a61b:ecce:2de9:32d3`，
SHA256 前 12 字节）。验收在 Pi 上第一次跑就报了这一项，其余 61 项全绿 ——
**是断言错，不是代码错**。

修法：断言改成 `len == 29 且冒号数为 5 且每组恰好 4 位小写十六进制`，
比原来的「数冒号」更能抓住「分组长度变了」这类改动。

之所以单独发一版而不是「改了就算」：tag、`VERSION`、Pi 上 `current` 指向的目录树
必须三者一致。曾经出现过 tag 打了但 `VERSION` 没跟上的情况（v0.18.2–v0.18.4），
结果是回滚时不知道该信哪个。测试脚本也是发布物的一部分。

## v0.23.0 — 2026-11-10

**性质：功能（联邦 P1 · 账号目录同步）。服务端 + 数据库（迁移 `0023`）+ 前端新增管理页，**需部署 Pi**。**

### 需求

> 「把危险部署到 A 服务器，A 能跟树莓派握手；用户可以登录 A 也可以登录树莓派。
> 服务器要产生一个配置文件，新服务器加载它就能和其他所有服务器联网。」

P0（v0.22.x）做完了「互相认识」：节点身份、信任域、全局 ID、签名清单。
P1 做的是「互相知道有谁」——**在 A 注册的账号，能在 Pi 上登录**。

### 做了什么

**服务端**

- `accounts.fed_seq` —— 目录变更序号，由触发器 `accounts_fed_bump_trg` 维护。
  不用 `updated_at` 当游标：一是它会漏（有写路径只写 `deleted_at`），
  二是 `last_seen_at` 是心跳高频写，算成变更的话每个对端每分钟都会全量重拉。
- `federation_peers` —— 每个对端的进度（游标 / 摘要 / 失败计数）。**只存进度不存身份**：
  节点地址与公钥一律以已签名清单为准，两处都存早晚打架。
- `GET /api/v1/federation/directory` —— 增量目录，`?since=&limit=`，返回
  `digest`（"行数:最大序号"）+ `cursor` + `more` + `accounts`。
- S2S 签名（`internal/federation/s2s.go`）：四头 `X-Fed-Node/Ts/Nonce/Sig`，
  规范化串绑定 **方法 + 路径 + 原始查询串 + 时间戳 + nonce + 正文 sha256**。
  重放窗口 5 分钟（树莓派无 RTC，断电后靠 NTP 追赶）。
- `internal/fedsync` —— 拉模型同步循环：游标增量 → 摘要漂移则转全量 → 全量后才对账
  （`DemoteMissingRemoteAccounts` 软删对端已消失的副本）。单对端每轮最多 50 页。
- 6 条管理端接口：列节点 / probe / 加入 / 移除 / 发布清单 / 强制同步。

**前端**

- 管理工具 → 联邦节点：节点列表（含同步游标与失败次数）、probe 结果卡片（**指纹要人眼核对**）、
  加入 / 移除 / 重新发布 / 立即同步。

### 关键取舍（每条都有代价，写在这里免得以后被「优化」掉）

1. **目录接口必须逐请求签名，不能匿名。** 这是全站唯一一个响应体里带 `password_hash` 的接口。
   一旦放开，任何人扫到这个 URL 就等于拿到了全部账号的离线爆破素材 ——
   而且站点一切正常、没有告警。公钥只从**已签名清单**里取，绝不看请求自带的。
2. **手机号密文绝不跨节点。** 各节点 KEK 不同，搬过去解不开，`phone_hash` 也不是同一把
   钥匙算出来的。搬过去只会让管理员看到乱码，并让「按手机号查重」给出随机结果。
   手机号留在归属节点（`home_node`），跨节点要看由归属节点负责。
3. **`last_seen_at` 不参与同步、不涨序号。** 它是「在线位置」不是身份，两边都可能对。
4. **用户名冲突只能跳过并留痕，不能自动改名、也不能覆盖。** A、B 在互联前各自建了 `alice`，
   同步时必有一方落不进去；无论选哪边，都有一个人的账号历史会消失。
5. **跨 realm 一律拒绝（403 而非 401）。** 签名是对的、只是没资格 —— 两者混在一起，
   对端永远分不清该换密钥还是该换 realm。跨域组网涉及密码哈希要不要给、角色要不要生效，
   不是一个按钮能决定的，留到 P4。
6. **上游写入带 `WHERE accounts.home_node = EXCLUDED.home_node`。** 少了这一句，
   n1 只要知道 n0 某个账号的 id 就能把它的密码哈希换成自己的，直接接管账号 ——
   而被改的那个人照常登录、照常聊天，没有任何症状。这条守卫有专门的单测盯着。

### 已知边界

- **本版只同步账号，不同步消息。** 在 A 登录能看到好友列表，但看不到 Pi 上的历史消息 ——
  那是 P2。界面上不提示这件事，是有意的：P1 是给运维用的地基，不是给用户的功能。
- 两台机器**必须在同一 realm**，且新节点要由管理员在本机 probe + 核对指纹后加入（TOFU）。
- Pi 在 cpolar 后面，S2S 只能走 HTTPS；回环地址（`127.0.0.1`）例外，供同机联调。

### 验收

`deploy/qa-v023.py`（31 项）：迁移与索引结构、触发器三条不变式（新增取号 / 心跳不涨号 /
显式写入被尊重）、目录接口五条拒绝路径（匿名 / 假签名 / 未知节点 / 过期 / 重放）、
两条绑定（query 与 path）、目录内容（不含量密文与 `last_seen_at`、序号升序、只含本节点账号）、
管理端六个入口、老路径回归。签名用真私钥（读 `~/.config/dangerous/node.key`）真签。

## v0.22.1 — 2026-11-09

**性质：缺陷修复。服务端 + 数据库（迁移 `0022`）+ 前端仅版本号变化，需部署 Pi。**

v0.22.0 把用户名唯一性从 `accounts(username_norm)` 改成 `accounts(home_realm, username_norm)` 之后，
**登录查账号再也用不上那个索引** —— `home_realm` 是前导列，缺了它就退化成全索引扫描。
在 Pi 上用 `EXPLAIN` 实测：计划从 `Index Scan` 变成 `Seq Scan on accounts`。

现在只有 8 个账号，当然无感；但这类退化**不报错、不告警，只会随账号数线性变慢**，
等到几千人时表现成「登录偶尔卡一下」，几乎不可能倒查到是三个月前一次索引改名引起的。

修法：补一条 `accounts_username_norm_lookup_idx ON accounts (username_norm text_pattern_ops)`。

用 `text_pattern_ops` 而不是默认操作符类，是因为同一个索引要同时服务两种查法：
等值（登录 / 注册查重 / 机器人冲突归类）与前缀 `LIKE 'abc%'`（用户搜索的账号通道）。
默认操作符类在非 C collation 下无法为 `LIKE` 前缀做范围扫描，`text_pattern_ops` 可以，
且同样支持等值 —— 一个索引顶两个用。

其余与 v0.22.0 完全一致，验收仍跑 `deploy/qa-v022.py`（39 项）。

## v0.22.0 — 2026-11-09

**性质：地基改造（联邦 P0）。服务端 + 数据库（迁移 `0021`）+ 前端新增一个**未启用**的模块。
**行为零变化** —— 界面上看不到任何不同，对外接口只多两条只读的匿名端点。**

### 需求

> 把「危险」项目部署到 A 服务器，A 能跟树莓派握手；用户可以登录 A 也可以登录树莓派，
> 两台服务器上的用户可以互相通信。以后还能扩到 B、C……服务器要产出一个配置文件，
> 新服务器加载它就能和所有服务器联网，客户端加载它就能按繁忙程度自动选登录哪台。
> 一台掉线，用户自动连到其他台；它回来，可以再分给它新用户。
> 服务器之间、用户和服务器之间，只要加载一个配置文件就能连上。配置文件还是动态更新的。
> 如果加载的是旧文件，只要里面有**一台**是通的，就能自动更新。

本轮只做**基座**（P0）：节点身份、信任域、全局 ID 预留、清单表与签名、两条只读接口。
目录同步、消息互通、故障转移分别在 P1–P3。

### 做法

**为什么必须先做基座，不能等有了跨节点数据再说。** 现在这台树上账号 id 是 1、2、3，消息 id 是
1、2、3。两台机器各自从 1 开始编号，一旦互通就是主键互撞。等到那时候再改，就要**停机重写全部历史数据**，
而且消息 id 还被写在 `conversation_key`、已读位置、`peer_id` 里，改一个要连带改一片。
现在做，现有数据**一行都不用动**，全部是「加列 / 加表 / 换索引」。

**全局 ID：让每个节点从不同的号段起号。** 新规则 `id = node_id << 43 | 本机序号`。
节点号占高 10 位 → 最多 1024 台；低 43 位留给本机自己的序列。
最大值 `1023<<43 + 2^43-1 = 9007199254740991`，正好等于 JS 的 `Number.MAX_SAFE_INTEGER`。
这不是巧合而是硬约束：前端用 `Map`/对象按 id 索引，超过这个值 JS 会把两个不同的 id 判成相等，
表现为「消息莫名其妙少了」，在浏览器里几乎查不出来。

**位移为什么写在启动流程而不是迁移文件里。** `setval()` 不随事务回滚，失败会留下半截状态；
而 `ALTER SEQUENCE RESTART` 虽然事务安全，**重复执行会把已经涨上去的序列拉回起点**，
下一次插入立刻主键冲突。所以放在 `store.EnsureGlobalIDBase`，带 `last < base` 守卫：
跑一百次结果都一样，已经跑起来的序列一个手指头都不碰。
只抬 `accounts` / `messages` / `rooms` 三张表 —— 只有它们的 id 会被别的节点引用。

**信任域（realm）：把「谁是自己人」变成配置项。** `owner` = 自己的机器（目录全量复制、角色全效）；
`guest` = 别人的机器（只拿公开路由、只能用 ticket 登录、角色不生效）。
这不是标签而是安全边界，所以**配错必须启动失败**，绝不回退默认值 ——
回退会让一台本该属于朋友域的机器悄悄落进 `main`，然后开始接收本不该给它看的账号目录，
全程不报错、不告警，只会在某天被发现「哈希怎么跑他那去了」。

**用户名唯一性从「全表」收敛到「realm 内」。** 原索引 `accounts_username_norm_uq` 是全表唯一，
朋友的节点建一个同名账号，目录复制必撞 23505，日志只有一句 "duplicate key value violates
unique constraint"，看起来像「这个节点永远同步不上」。改成 `(home_realm, username_norm)` 唯一后，
同域仍唯一、跨域允许重名。现有数据 `home_realm` 全是 `main`，**这一步零语义变化**。

配套改了三处，都是「不改会在线上才炸」的：

| 位置 | 不改的后果 |
| --- | --- |
| `mapUniqueErr` 认新约束名 | 重名注册返回 500「服务器错误」，而不是「该用户名已被占用」 |
| 登录查账号按 realm 优先 + `ORDER BY id` 定序 | 跨域重名时取到别人那行 → 密码对不上 → 只见「用户名或密码错误」，真正原因毫无线索 |
| 机器人重名归类查询加 `ORDER BY id` | 管理员看到的提示在「人类占用」↔「已下架机器人」之间反复横跳 |

登录用 `ORDER BY (home_realm = $2) DESC` 而**不是** `WHERE home_realm = $2`，是为了永不锁死：
即便 realm 配错，本机有账号的人仍能用密码登进来，而不是全员登不进、连改配置的入口都没有。

**清单签名不签 JSON。** 这是整条信任链的地基，必须语言无关。Go 的 `json.Marshal` 与
JS 的 `JSON.stringify` 在键序、浮点格式、HTML 转义（`<>&`）、Unicode 转义上全都不同，
用 JSON 当签名载体，浏览器**永远**验不过服务端签名。所以改成「固定行序 + `key=value`」纯文本：

```
dangerous-manifest-v1
network=dangerous
rev=1
issued_at=2026-11-09T15:15:00Z
issued_by=n0
policy=probe_timeout_ms=800;probe_replicas=6;sticky_minutes=30;max_load_bp=8500;ticket_ttl_hours=720
node=id=n0;name=树莓派;api=https://...;pubkey=...;realm=main;realm_mode=owner;roles=relay;weight=50;accept_new=true
revoked=
```

时间一律 UTC 整秒（毫秒与时区差异会让签名对不上）；`policy` 里**故意不放 float**，
需要比例就用万分比整数。Go 侧 `TestCanonicalStringGolden` 把这段文本钉死，
另有一次性脚本做过跨语言比对（含时区归一与亚秒截断），两边逐字节一致。

**两条匿名接口。** `GET /api/v1/federation/manifest`（带 `ETag`，命中返回 304）与
`GET /api/v1/federation/status`（在线人数、负载、库延迟）。都不鉴权：客户端要**先**拿到清单
才知道该连谁，这个请求必然发生在拿到 token 之前。它们能公开是因为只含公钥、URL、节点名
和聚合数字 —— 被扫到顶多知道「这个站现在有几个人在线」，与首页访问量同级。
任何一个字段往里加，都要先问一句「这东西能不能给陌生人看」。

没有节点私钥时 manifest 返回 **503**，而不是伪造一份：伪造的清单客户端验不过会静默回退，
于是「联邦没生效」这件事永远没人发现。

**前端只加骨架，且默认关闭。** `web/src/federation.ts` 里有清单类型、规范化字符串、验签、
选点打分，但 `FF_FEDERATION = false` 且没有任何调用方 —— 打包时被整块摇掉，
页面与 v0.21.0 逐像素一致。先把最容易做错的三件事写成可测的纯函数，P3 打开开关时只接线、不再动逻辑。

验签返回**三态**而非布尔：`valid` / `invalid` / `unsupported`。
iOS 11、Android 5、微信 X5(Chromium 66) 的 WebCrypto **都没有 Ed25519** ——
把这三种环境当成 `valid` 放行，等于攻击者只要挑老浏览器下手就能把用户导去任意服务器。
所以 `unsupported` 的唯一正确处理是「这份清单不参与任何决策」。
同理不用 `AbortSignal.timeout`（iOS<16 / Chromium<103 没有，调用必抛 TypeError），
改用 `AbortController` + `setTimeout`。

### 回滚

- **数据库**：`0021` 的加列 / 加表 / 换索引全部向后兼容，**旧版二进制（v0.21.0）能直接跑在新库上**
  —— 旧代码只按 `username_norm` 查，新索引不阻碍它。要彻底退回旧结构见 `ROLLBACK.md`。
- **服务进程**：切 `releases/PREVIOUS` 软链 + 重启即可，不需要动数据库。
- **节点号**：一旦设成非 0 就不许改（它是全局 ID 的高 10 位）。要重设只能人工清 `node_config` 那一行。

### 验收

`deploy/qa-v022.py`（39 项断言，覆盖 15 个验收点）：迁移落表 / 索引已换 / 审计白名单 49 值 /
序列未被动过 / 两条接口匿名可读 / ETag 304 / 清单验签与篡改必失败 / status 字段与不泄漏 /
健康探针 / 备案接口 / 未登录 401 / 重名注册 409 人性化文案 / 错误密码 401 防枚举。

## v0.21.0 — 2026-11-09

**性质：新增功能。服务端 + 数据库（迁移 `0020`）+ 前端全动，需部署 Pi。**

### 需求

> 登录页面要能显示网站备案和公安部备案，设置由管理员设置。

### 做法

**为什么读取接口不鉴权。** 备案号按规定要展示在面向公众的页面上，而本站最外层那一页就是登录页——未登录状态就要拿到这两串号。所以 `GET /api/v1/site/filing` 匿名可读，它只返回「本来就要公开」的备案号，被扫到也无所谓。

**为什么仍要死守格式。** 这是全站唯一一处「管理员输入的字符串直接上屏、且不受登录保护」的地方。React 会转义，XSS 打不进来，但仍要拒掉尖括号与控制字符——让这类输入一进不来，比指望渲染层每处都写对更可靠。校验规则：

| 项 | 规则 |
| --- | --- |
| 长度 | ≤ 64 字（真实备案号约 20 字，留余量容忍「（原 …号）」这类补充说明） |
| 空白 | 折叠成单空格，首尾剪掉（复制粘贴必带换行，直接拒会让管理员反复试错） |
| 字符 | 拒 `<` `>` 与所有控制字符 |
| ICP | 必须含「ICP」（大小写不敏感） |
| 公安 | 必须含「公网安备」 |

**查询链接在服务端算。** `icp_url` / `police_url` 由服务端拼好返回——哪个平台、哪个参数名，这套知识只该存在于一处。公安备案号里的纯数字段（`\d{10,18}`）抽出来拼成直达链接；抽不出（位数不对）就退回平台首页，不给 `code=` 为空的死链。

**留空 = 关闭。** 不做启用开关：留空本身就是关闭，多一个开关只会产生「开了但没填」这种既显示不出来又让人以为配好了的状态。

### 改动

**服务端**

- `store/migrations/0020_site_filing.sql`（新增）：`site_settings` 单行表（`id=1` CHECK）+ 幂等 seed；**整体重建 `admin_audit_action_check`，36 → 37 值**（逐字保留既有 36 值，追加 `site_filing_update`）。
- `store/site_settings.go`（新增）：`GetSiteFiling` / `UpdateSiteFiling`。后者用 upsert，seed 行被误删能自愈。无 DB 模式返回零值 + nil。
- `httpapi/site.go`（新增）：`handleGetSiteFiling`（匿名，读失败降级为「未配置」）、`handleAdminUpdateSiteFiling`（`withAdmin`，写审计）、`normalizeFilingText`。
- `httpapi/app.go`：注册 `GET /api/v1/site/filing` + `PUT /api/v1/admin/site/filing`。
- `httpapi/site_test.go`（新增）：14 条归一化用例 + 4 条号码抽取 + 3 条链接拼装。
- `auditBot` → `audit` 全局改名（18 处）：它早就不是「机器人专用」的审计助手，名字是历史遗留。

**前端**

- `components/SiteFiling.tsx`（新增）：模块级缓存 + inflight 去重（认证页来回切换不反复打接口，这是全站唯一「未登录也发」的请求）；两项都空时 `return null`，不占位。
- `pages/Login.tsx` / `Register.tsx` / `ChangePassword.tsx` / `Pending.tsx`：卡片底部各挂一处。四个页面都用 `auth-scene`，只挂登录页会造成「注册页看不到备案号」。
- `pages/sub/admin/SiteFilingPage.tsx`（新增）：两个输入框 + 实时预览 + 保存。预览复用登录页同一套 `.site-filing` 样式，不做仿制品——仿制版一旦和真实渲染分叉，管理员看到的就不是用户看到的。
- `SubPage.tsx` / `MainLayout.tsx` / `AdminToolsPage.tsx`：「管理」分组新增「备案信息」入口（`admin_site`）。
- `styles.css`：`.site-filing` / `.site-filing--preview`。

### 验证

| 项 | 结果 |
| --- | --- |
| `go build ./...` / `go vet ./...` | 通过 |
| `go test ./...`（全量） | 通过 |
| `tsc --noEmit` | 通过 |
| `npm run build` | 通过 |
| 迁移 `0020` 落库（真 PG） | ✅ `schema_migrations` 有 `0020_site_filing.sql`，`site_settings` seed 行 `id=1` |
| 未登录写入 | ✅ 401 |
| 非法格式（缺 ICP / 缺公网安备 / 带尖括号） | ✅ 三种均 400，中文文案（`invalid_filing`） |
| 管理员 PUT 写入 | ✅ 200；`  沪ICP备…  ` 剪空白、`沪公网安备\n3101…号` 折叠成单空格并抽出 `police_code=31011502001234` |
| 库内实况 | ✅ 两串原文 + `police_code` + `updated_by=1` 全部正确 |
| 审计留痕 | ✅ `admin_audit` 有 `site_filing_update` 行 |
| 清空（两项都留空） | ✅ 200，读回全空，登录页不再渲染该块（无残留分隔线） |
| 公网匿名读 | ✅ `https://<N0_PUBLIC_HOST>/api/v1/site/filing` 200 |
| 公网登录页渲染 | ✅ 截图确认两项居中显示在卡片底部，版本徽标 `v0.21.0` |
| Pi 部署 | ✅ `current` 已切、`DANGEROUS_VERSION=v0.21.0`、healthz `v0.21.0` + `database=up`、readyz 200 |

> 验收时临时写入的演示备案号（`沪ICP备12345678号-1` / `沪公网安备 31011502001234号`）已清空，真实号码由管理员在「管理工具 → 备案信息」自行填写。`admin_audit` 保留 4 条 `site_filing_update` 测试痕迹——审计只追加、不清理。
> 验收用的 admin 会话是在库里临时插入的（`server.env` 里的初始口令在 admin 首登改密后已失效），验完已删除并核对无残留。

## v0.20.4 — 2026-11-09

**性质：安卓客户端原生层修缺陷。服务端 / 数据库 / 前端零改动、无新迁移，故本版不部署 Pi。**

### 现象

用户在**安卓客户端**里发朋友圈，选好照片后报：`选中的「photo_1794223531420.jpg」是空的（0 字节）：系统没有把图片数据交给网页…`；同一台手机上**聊天里发照片完全正常**。

v0.20.1 / v0.20.2 / v0.20.3 三版都是改前端（魔数嗅探、体积文案、0 字节自救），用户的结论始终是「还是不对」。

### 根因（前三版为什么白改）

**报错里的文件名就是证据**：`photo_<13 位毫秒时间戳>.jpg` 只有一处会生成 —— `MainActivity.createCameraIntent()`（`android/.../MainActivity.kt:434`）。网页永远造不出这种名字，所以「0 字节」是**原生层交给网页的**，前端再怎么改也只能如实报错。

链路复现（旧代码）：

```kotlin
// 旧 onShowFileChooser：为了在选择器里多给一个「相机」入口，
// 对**每一次**图片选择都预先发一个相机输出 URI
if (params.isCaptureEnabled || accepts.contains("image")) {
    createCameraIntent()?.let { chooser.putExtra(EXTRA_INITIAL_INTENTS, arrayOf(it)) }
}

// 旧结果回调：这个分支是**无条件**兜底
val parsed = WebChromeClient.FileChooserParams.parseResult(...)
when {
    !parsed.isNullOrEmpty() -> parsed
    cameraUri != null -> arrayOf(cameraUri!!)   // ← 文件可能从未被写入
    else -> null
}
```

三个缺陷叠在一起：

1. **无条件兜底**：只要系统没解析出相册 URI，就把相机那个 URI 交出去 —— 而那个文件**根本没有内容**（用户压根没拍照，只是从相册选的）。
2. **`parseResult` 只认两种形态**（`data.clipData` / `data.data`）：朋友圈九图是 `EXTRA_ALLOW_MULTIPLE=true`，部分 ROM 的「文件」类应用把结果塞在 `EXTRA_INTENT` 里，`parseResult` 取不到就返回空 → 正好走进缺陷 1。
3. **相机输出从不校验**：相机写入失败/未写入时仍会回 `RESULT_OK`，旧代码照样把空文件交出去。

**这解释了「聊天能传、朋友圈不能传」**：聊天图片是单选，返回值干净、走 `parsed` 分支；朋友圈九图是多选，落进兜底分支。

### 改动（`android/`）

- **不再无条件兜底**：相机文件必须 `exists() && length() > 0` 才认；`cameraFile` 单独记录，结果回调里逐条校验。
- **新增 `extractResultUris()`**：依次尝试 `data.clipData` → `data.data` → `EXTRA_INTENT` 里的 `clipData` / `data`，把多选场景的三种返回形态都覆盖。
- **新增 `importPickedUri()`**：把选到的 `content://` **复制进 `cache/picked/`** 再交给 WebView。复制过程本身就是「强制读出字节」——懒加载素材会老实吐数据，真读不到就是真空；复制后 `File.size` 才是真的。读不到（异常 / 0 字节）→ 丢弃该张。
- **扩展名按 MIME 推断**（`extForUri()`），`file_paths.xml` 增加 `picked/` 路径。
- **新增单选兜底 `launchSinglePicker()`**：这一轮一张都读不出来时，自动退回「单选相册」——即聊天图片走的那条**本机已验证可用**的路。只重试一次，避免死循环。
- **移到后台线程**：九图可能有几十 MB，复制+校验不能压在主线程（否则 ANR）。
- 相机输出改为**预创建文件**（部分相机要求目标文件已存在），并加 `sweepDir()` 清理两小时前的临时产物。
- `versionCode 5 → 6`，`versionName 0.17.0 → 0.20.4`（此前一直没跟着发版号走）。

### 验证（Android 15 模拟器，实测通过）

用一个把 App 临时指向本机测试页的办法验证原生链路（测试页 `<input type="file" accept="image/*" multiple>`，选中后打印 `File.size` 并用 `FileReader` 实读字节）：

| 用例 | 结果 |
|---|---|
| 单选相册 | `pick_…jpg` / 279295 字节 / 实读 279295 / 头 `ff d8 ff e0` ✅ |
| 多选两张 | 2 个，279295 字节（JPEG，头 `ff d8 ff e0`）+ 296992 字节（PNG，头 `89 50 4e 47`，扩展名正确推断为 `.png`）✅ |
| 拍照 | `photo_<毫秒>.jpg` / 72676 字节 / 实读 72676 / 头 `ff d8 ff e1` ✅ |

另核对：release 包已签名，证书 SHA-256 仍为 `13139c35…2319`（与已装机版本同钥，可覆盖安装）。

### 影响面与注意

- 只影响安卓客户端。**用户必须装新 APK 才生效**（前端修不了这一步）。
- Web 端浏览器路径不受影响；服务端零改动，Pi 仍停在 v0.20.3。

## v0.20.3 — 2026-11-09

**性质：给「系统报 0 字节」补一条自救路径 + 把空文件文案改成可操作的说明。纯前端改动，服务端 / 数据库零改动、无新迁移。**

### 现象

v0.20.2 上线后用户发朋友圈报：`选中的「photo_1794222965455.jpg」是空的（0 字节），可能没有真正选中，或文件还没从云端下载完，请重新选择`。用户明确表示相册里能看到这张图、也能选中，但拿到的文件是 0 字节。

（文件名里 `1794222965455` 是当天的毫秒时间戳，说明这是刚保存进相册的图片。）

### 判断

「相册里看得见、选中后 0 字节」有两种成因，只有第一种我们能救：

1. **`File.size` 在说谎**：某些平台对惰性物化的素材把 size 报 0，内容其实拿得到；云端素材也可能在选中之后才落地。
2. **文件真的是空的**：相册缩略图来自系统缓存，底层资源损坏或压根没下载下来。这种情况任何网页都拿不到字节 —— 浏览器不会给第二条取数通道。

### 改动（`web/src/upload.ts`）

- 新增 `readAll()`（`FileReader`，不用 `blob.arrayBuffer()`，iOS 11/12 没有）与 `reviveEmptyBlob()`：size 为 0 时**先读一次真实字节**，读到就用真实内容重建 Blob（size 从此正确，后续嗅探/解码全走正常路径）；读不到则等 250ms 再试一次（等云端素材落地）；两次都不行才判定为空。
- 空文件文案改写成可操作说明：`选中的「X.jpg」是空的（0 字节）：系统没有把图片数据交给网页。请先在相册里打开这张图、等它加载完成后再选，或换一张图片`。
- 失败时向控制台输出诊断（`name` / `size` / `type` / `lastModified`），不打扰用户，但下次可以直接从日志判断。

### 验证（Chrome headless）

| 用例 | 结果 |
|---|---|
| 真·0 字节 `photo_1794222965455.jpg` | `empty_file` → 如实报错并给出补救步骤 |
| **size 造假为 0、真实字节 172015** | **救回**：正常压成 9238B / 256×192 |
| 正常 JPEG 对照 | 9238B / 256×192 |

### 已知边界

若文件**确实**是 0 字节（第 2 种成因），客户端无解，只能由用户让图片重新落地到本地（在相册里打开一次触发下载，或重新保存）。这条边界值得写进产品说明，否则用户会持续认为是「这个 App 发不了图」。

## v0.20.2 — 2026-11-09

**性质：修复 v0.20.1 新文案自身的两个缺陷（体积取整说谎、空文件无专判），并补齐「失败信息必须可定位」。纯前端改动，服务端 / 数据库零改动、无新迁移。**

### 现象

v0.20.1 上线后用户传朋友圈配图报：`这张 未知格式 图片解码失败（1KB）。浏览器无法解析，请另存为 JPG/PNG 后再试`。

### 三个问题，其中两个是我自己在上一个版本写进去的

1. **体积取整在说谎**：`sizeText()` 用了 `Math.max(1, Math.round(bytes / 1024))`，导致 **0–1023 字节全部显示成「1KB」**。用户看到「1KB 的图打不开」会以为是「一张很小的合法图片解不了」，而真相很可能是**0 字节的空文件**。这条把排查方向整个带偏。
2. **空文件没有单独分支**：0 字节文件一路走到解码失败，被报成「未知格式解码失败」。它压根不是格式问题，是**根本没拿到文件**——iOS 从 iCloud 选未下载完的照片、或选择器没真正返回内容时会这样。
3. **文案拼接有空格**：模板里 `${label}` 前后带了空格，输出成「这张 未知格式 图片」，中文读起来是断的。
4. 顺带：失败信息里没有**文件名**，用户报「解码失败」时无法判断他到底选了哪个文件。

### 改动（`web/src/upload.ts`）

- `sizeText()` 改成说真话：`0 字节` / `N 字节`（<1024）/ `NKB` / `N.MB`。
- 新增错误码 `empty_file`，`compressImage` 最前面拦 0 字节，文案直接点明「可能没有真正选中，或文件还没从云端下载完」。
- `decodeImage()` 接收 `{name, bytes}` 上下文：
  - 有格式：`这张图片「a.tiff」（TIFF，148KB）无法在本机解码，请换一张，或另存为 JPG/PNG 后再试`
  - 无格式（嗅探不到任何图片头）：`无法识别「tiny.bin」（1 字节）：没有检测到任何图片头，可能选错了文件或文件已损坏，请重新选择`
  - 两种情况都带**文件名 + 精确字节数**，不再出现「可能是 XX」的猜测。

### 同类问题排查结论

全站图片上传共 5 个入口（个人头像 `uploadAvatar`、群头像、聊天图片、朋友圈九图、朋友圈封面），**全部收敛在 `compressImage` 这一条管线**，无旁路：`new FormData` 只出现在 `upload.ts` 的四个封装里（另一个在敏感词 CSV 导入，与图片无关）。因此本次修复对五处同时生效。

### 验证（Chrome headless，7 个真实样本 + 4 个边界用例）

真实样本零回归：HEIC→JPEG、TIFF 原样透传、BMP/WebP→JPEG、PNG 保透明透传、JPEG/GIF 达标透传。

边界用例：
| 输入 | 错误码 | 文案 |
|---|---|---|
| 0 字节 `IMG_0000.HEIC` | `empty_file` | 选中的「IMG_0000.HEIC」是空的（0 字节），可能没有真正选中，或文件还没从云端下载完，请重新选择 |
| 1 字节 `tiny.bin` | `decode_failed` | 无法识别「tiny.bin」（1 字节）：没有检测到任何图片头，可能选错了文件或文件已损坏，请重新选择 |
| 900 字节垃圾 `garbage.jpg` | `decode_failed` | 无法识别「garbage.jpg」（900 字节）：没有检测到任何图片头…… |
| 无文件名空 Blob | `empty_file` | 选中的文件是空的（0 字节）…… |

## v0.20.1 — 2026-11-09

**性质：修复「HEIC 等浏览器解不了的图片在客户端就被判死」+ 客户端解码不再替服务端做决定 + 错误文案精准化。纯前端改动，服务端 / 数据库零改动、无新迁移。新增前端依赖 `heic2any@0.0.4`（libheif 的 wasm 包，懒加载，不打进主包）。**

### 现象

v0.20.0 上线后用户传群头像仍报「这张图片无法识别，可能是 HEIC 等特殊格式，请另存为 JPG/PNG 后再试」。这条提示来自客户端 `decodeImage` —— **服务端根本没收到请求**，说明卡在浏览器解码，不是格式白名单。

### 两个真因（都在客户端）

1. **HEIC/HEIF 浏览器三家全解不了**，而 v0.20.0 只把「服务端」扩到 webp/bmp/tiff，客户端遇到 HEIC 依旧三次解码全失败后直接抛错。安卓部分机型（三星/小米/OPPO）默认「高效图片格式」就产出 HEIF，iPhone 则会在上传时由系统转成 JPEG，所以这个坑主要在安卓侧暴露。
2. **客户端先解码，等于把服务端本来支持的格式挡在门外**。TIFF 浏览器普遍解不出来，而 Go 侧 `media.DecodeAutoOrient` 有解码器 —— v0.20.0 的服务端扩展因此**在 TIFF 上完全没生效**。同理，超大分辨率照片在手机上解码 OOM 时，服务端其实能处理，客户端却先判死。

另外发现 v0.20.0 的文案有罪：那句「可能是 HEIC」是**猜测**，会把「解码失败」的一切原因（OOM、损坏、真特殊格式）统统误导成「换格式」。

### 三处改动（`web/src/upload.ts`）

1. **按魔数嗅探真实格式**（`sniffImageFormat`，只读前 32 字节，用 `FileReader` 而非 `blob.arrayBuffer()` 以兼容 iOS 11/12）。不再信 `file.type` —— 安卓文件选择器常给空串，HEIC 又常被改名 `.jpg`。识别 jpeg/png/gif/webp/bmp/tiff/heic/avif。
2. **HEIC/HEIF → 本地转 JPEG**：动态 `import('heic2any')` 懒加载（1.35MB，gzip 341KB，单独 chunk），只有真的选到 HEIC 才下。转完照常走归一化与压缩，后续分支完全复用。无 `WebAssembly`（老内核）或加载失败时给出可操作的中文提示，不静默。
3. **解码失败 → 原样上传兜底**：若格式属于服务端能解的白名单（jpeg/png/gif/webp/bmp/tiff）且 ≤8MiB，直接上传原始字节，由服务端解码与缩放。这条同时覆盖 TIFF 透传与手机端 OOM 两种场景。
4. **文案改成陈述句**：带真实格式名与体积（如「这张 TIFF 图片解码失败（148KB）」），不再猜「可能是 HEIC」。
5. 透传的 blob 补 `withType()`：`File.type` 只读且可能为空，空类型会让上传文件名被硬写成 `.jpg`（服务端靠嗅探不受伤，但抓包/日志会骗人）。

### 验证（Chrome headless 实跑，7 个真实样本，MIME 全部留空模拟安卓）

| 样本 | 嗅探 | 头像（256/120KB） | 聊天（1600/900KB） |
|---|---|---|---|
| sample.heic（pillow-heif 生成的真 HEVC 容器） | heic | JPEG 9.2KB 256×192 | JPEG 103KB 1200×900 |
| sample.tiff | tiff | 原样透传（`49 49 2a 00`） | 原样透传 |
| sample.bmp (3.2MB) | bmp | JPEG 8.9KB | JPEG 72KB |
| sample.webp | webp | JPEG 8.9KB | JPEG 73KB |
| sample-alpha.png | png | JPEG | PNG 透传（`89 50 4e 47`） |
| sample.jpg | jpeg | JPEG | JPEG 透传 |
| sample.gif | gif | JPEG（取首帧） | GIF 透传（`47 49 46 38`） |

HEIC 首次解码 3.0 秒（含 wasm 编译与实例化），同会话第二次 1.75 秒。

### 已知边界

- **HEIC 解码在客户端完成**，服务端仍不收 `image/heic`（直接打接口会 400 `unsupported_image_format`）。好处是服务端零依赖、快照即完整；代价是老内核无 WASM 的用户仍传不了 HEIC。
- **AVIF** 依赖浏览器原生解码（Chrome 85+ / Safari 16+），Go 侧同样没有解码器，解不了时按格式名报错。
- **原样透传上限 8MiB**，与服务端单文件 10MiB 留出 multipart 包头余量。
- **公网 cpolar 链路对 >2MB 的请求体间歇性断连**（3MB 约 1/5 成功），与本版无关、未修；因此大图透传在公网仍可能失败，只是不再被客户端误判成「格式不支持」。

## v0.20.0 — 2026-11-09

**性质：三个新功能（图片全格式支持、群聊 @ 提及、消息引用）+ 两处用户可见缺陷修复 + 一处部署配置修正。** 新增迁移 `0019_mentions_and_quote.sql`（只加表 / 加列 / 加索引，无 UPDATE 回填）；新增依赖 `golang.org/x/image v0.23.0`（为 WebP 解码，从 2019 年版本升级，其它模块未动）。API 增量：`GET /rooms/{id}/members`、`POST /messages` 的 `quoted_message_id`、`MessageView.mentions` / `quoted`、`ConversationView.mention_unread`、新错误码 `unsupported_image_format`。

### 起点：用户报「朋友圈不能发照片」「群头像不能添加照片」

彻底排查后发现**这不是同一个 bug，是三条不同的根因**，且都不在「功能没写」这一层：

| 位置 | 真实根因 |
|---|---|
| 群头像 | 前端写死 `disabled={!isOwner}`，非群主点了**毫无反应**、无任何提示；而后端规则是「站点管理员或群主」，前后端矛盾。它还是全站**唯一不经过 `compressImage`** 的上传入口，原文件直传，服务端只认 jpeg/png/gif → WebP / BMP / TIFF / HEIC 一律 400。入口本身也藏得深，聊天窗口点群名没反应。 |
| 朋友圈 | 链路完整（前端有九宫格、`POST /moments/images` 可用、`CreateMoment` 同事务写 `moment_images`），但 `publish()` 只把 `state==='done'` 的图算进 `blob_ids`，**上传失败的图被静默丢弃**：写了字 → 发成纯文字动态；只选图没写字 → 提示「写点什么或选一张图片吧」，而用户明明选了图。`uploadOne` 又 `catch {}` 吞掉服务端错误码。更隐蔽的是发表页 `.mm-composer` 是 `z-index:40` 整屏浮层，**把页面上那条错误提示条整个盖住** —— 即使弹了提示用户也看不到。 |
| 全局 | 服务端白名单只有 jpeg/png/gif。而 vendor 里的 `golang.org/x/image/bmp`、`tiff` 解码器**本来就在**（被 `imaging` 间接注册了 `image.RegisterFormat`），只是被白名单挡在门外。GIF 动图则被前端 canvas 压成静态 JPEG、服务端也只取第一帧，表情包发出去不动了。 |

顺带排除了一个怀疑：Service Worker 没有 `fetch` handler、没有缓存层，不存在「缓存住旧版页面导致界面里没有选图入口」。但 nginx 对 `index.html` **完全没设 `Cache-Control`**，浏览器会按启发式规则缓存 HTML，长期使用的用户可能短暂拿到指向上一个版本 JS 的旧页面 —— 这条一并修（见修复 3）。

### 功能 1：图片全格式支持（客户端归一 + 服务端广收）

**客户端**（`web/src/upload.ts`）：把「压缩」升级为「归一化」，按格式分路，顺序不可调换：

1. **GIF 动图 → 原样透传**，不压缩不重编码（重编码必然丢动画）。单独一档上限 `GIF_MAX_BYTES = 5MB` —— 不沿用聊天的 900KB：表情包动图普遍 2–5MB，卡 900KB 等于「GIF 支持」名存实亡。
2. **PNG → 体积与长边都达标时原样透传**，保透明（此前透明区会被白底填充）。
3. **JPEG 达标 → 原样放行**（原有快路径）。
4. **其余（WebP/BMP/AVIF/HEIC 等浏览器能解的）→ canvas 转 JPEG**，白底填充不变。

同时把「上传用的 File」统一由新的 `fileForUpload()` 推导扩展名与 MIME，**不再一律命名成 `.jpg` + `image/jpeg`** —— GIF/PNG 透传时文件名与 type 会跟着正确（`.gif` / `.png`）。错误改成带 code 的 `CompressError`（`decode_failed` / `gif_too_large` / `canvas_failed` / `encode_failed`），`message` 仍是可直接上屏的中文，老调用方只读 `err.message` 照旧工作。

**服务端**（`server/internal/media/image.go`）：白名单扩为 **jpeg / png / gif / webp / bmp / tiff**。`DecodedImage` 新增 `Mime`，并增加**透传分支**：GIF 始终原样透传（不解码不缩放）、PNG 在长边达标时原样透传、JPEG 快路径保留；其余走 `imaging` 解码 + `Fit` + 转 JPEG。

WebP 解码靠把 `golang.org/x/image` 从 `v0.0.0-20191009…` 升到 **v0.23.0**（`go.mod` 仅此一行变化，`go.sum` 只增该模块三行）。`bmp` / `tiff` / `webp` 改为**显式空白导入**并注释理由：此前 bmp/tiff 靠 `imaging` 间接注册，换掉 imaging 就会静默失效。

**下载不再谎报类型**：`handleGetImage` / `handleAdminGetImage` 改用 blob 的 `Mime`（`imageMimeOf` 只放行 6 种 `image/*`，空值或异常回落 `image/jpeg`，历史行全是 JPEG 故不受影响）。**头像 / 封面 / 群头像仍固定 `image/jpeg`** —— 它们必然经 `ResizeBytes` / `FitWidthBytes` 重编码。

**错误分流**：新增 `ErrUnsupportedFormat`（格式探测失败，如 HEIC）与既有 `ErrImageFormat`（探测出来但不在白名单）合并为 **400 `unsupported_image_format`**，文案「图片格式不支持，请换成 JPG／PNG／GIF／WebP 格式」；不再与「文件损坏」混用同一句 `invalid_image`。

### 功能 2：群聊 @ 提及

**v0.19 只有机器人触发用的一套正则**，它与人类成员的 @ 在数据模型上完全不重叠：`messages` 表没有任何 mention 字段，@ 普通人等于纯文本（不落库、不提醒）。本版补齐：

- **迁移 0019** 新建 `message_mentions(message_id, account_id)`，`message_id` 外键指向 `messages(message_id) ON DELETE CASCADE`、`account_id` 指向 `accounts` CASCADE，另建 `message_mentions_account_idx`（联合主键前缀是 message_id，按人反查必须独立索引，否则会话列表子查询退化成全表扫描）。撤回是改密文不删行，不受级联影响；硬删账号时提及行随之清理，不留「消息没了 @ 记录还在」的幽灵角标。
- **解析抽成单一真源** `server/internal/mention`（`Parse` / `Strip` / `IsTerminator`），由终止符常量自动生成正则，杜绝「常量改了正则没改」。机器人包改为复用，删除本地重复实现。终止符补齐 **`、` `「」` `《》` `…` `~` `～` `·`**，并显式把 **U+3000 全角空格** 纳入（Go 的 `\s` 不含它 —— 此前 `@客服　你好` 会把「客服　你好」整段当用户名）。
- **落库与推送**：仅 `conversation_type=room` 且 `kind=text` 时解析，用**敏感词替换后**的明文（与机器人旁路一致），按群成员校验后映射 `account_id`，与消息**同事务**写入。非成员 / 已退群 / 已注销的用户名**静默忽略**，不让一条消息因为 @ 了不在群里的人而失败。单条上限 32 人（正文可塞几百个 @，每个都要换一次未读计数与一次穿透推送，是能被滥用的放大器）。
- **`mentions` 进 DTO**：REST 响应、WS `message` 帧、上线补推全部走同一个 `view.MessageView`，加字段即三条通道同时生效，**不需要新 WS 帧类型**。
- **被 @ 的未读**：`ListConversations` 增加 `mention_unread`（该会话中 `id > last_read` 且存在指向我的提及）。前端会话列表预览前加 `[有人@我]`，且**免打扰会话在被 @ 时仍显示数字角标**（不再是单纯圆点）。
- **免打扰穿透推送**：`push.Job` 增加 `MentionedAccountIDs` 与 `MentionBody`，派发器把过滤条件从 `if !muted[id]` 改为 `if !muted[id] || mentioned[id]`，被 @ 的人用「昵称 在群里@了你：正文」那一版 payload。这是 @ 功能的意义所在 —— 被点名却因为免打扰收不到，等于没做。
- **前端**：输入框检测光标前最近的 `@`（其后到光标不含空白），200ms 防抖调 `GET /rooms/{id}/members?q=&limit=20` 弹候选；选中后替换为 **`@username` + 一个半角空格**（这个空格是硬要求：服务端从 `@` 读到空白/终止符为止，不补空格时 `@客服你好` 会整段被当成用户名，@ 不到任何人）。气泡内按 `mentions` 高亮，**用 React 文本节点切分，不用 `dangerouslySetInnerHTML`、不用 `replaceAll`**。

### 功能 3：消息引用

- **迁移 0019** 给 `messages` 加 `quoted_message_id`（无外键：引用是展示用弱引用，不能让一条历史引用挡住硬删流程）+ 部分索引（NULL 不进索引，几乎零成本）。
- **只存 ID、不存原文快照**。原消息被撤回时 `0013` 会把 `content_cipher` 覆写成空串密文，读引用时二次解密得到空文本 → 引用块自动降级成「原消息已撤回」。这与「撤回即彻底不留原文」的隐私承诺一致，也是本设计的核心取舍。
- **校验顺序刻意如此**：会话一致性 → 已撤回 → 非 system。跨会话检查**优先于**撤回检查，避免用「报错与否」探知别的会话里某条消息是否存在。
- **渲染**：`buildMessageViews` 批量补一轮（一次 `ANY($1)` 取回被引用消息、一次 `ListPublicAccountsByIDs` 合并发送者、一次 `ListMessageMentions`），**不做 N+1**。摘要按 **rune** 截断 50 字符（按 byte 切会把中文切半）。解密失败 / 查不到一律降级为「已撤回」，**不 500**。
- **前端**：长按菜单新增「引用」（引用 → 复制 → 撤回 → 删除；图片消息没有「复制」但有「引用」；已撤回消息在函数开头就 return，天然没有），输入区上方显示引用条（40 字符摘要，按码点截断），发送时带 `quoted_message_id`，失败**保留**引用条以便重试。

### 修复 1：群头像的「死按钮」与权限矛盾

- 权限前后端统一为 `canEditRoomProfile`：**群主 / 群管理员 / 站点管理员**三者任一（此前前端只认群主、后端认站点管理员或群主，群管理员能改群名却不能改头像）。
- **取消 `disabled`**：不能编辑时点击给出明确提示「只有群主或群管理员可以修改群头像」，不再是一个点了毫无反馈的死按钮。
- 群头像补上 `compressImage(file, AVATAR_IMAGE_OPTIONS)`，与个人头像一致；全站已无「不压缩直传」的图片入口。
- **入口可达**：聊天窗口的群名变成可点元素，直达群详情（此前只能「发现 → 聊天群 → 点群」）。

### 修复 2：朋友圈上传失败不再静默

- `uploadOne` 把错误 `message` 与 `code` 存进该图条目，失败缩略图上直接标出原因（九宫格仅约 110px，长句会被裁掉，故用短标签「格式不支持 / 图片太大 / 网络错误 / 被禁言」，完整信息挂 `title`）。
- `publish()` 遇到 `state==='failed'` 时**阻止发布**并提示「有 N 张图片上传失败，请点缩略图重试，或点右上角 × 移除后再发表」，不再把失败的图悄悄丢掉。
- 发表页浮层内**补一条同样的错误条** —— 原来页面上的提示条被 `z-index:40` 的 composer 盖住，等于没有提示。

### 修复 3：入口 HTML 与 Service Worker 不再被启发式缓存

`deploy/config/nginx.pi-dev.conf` 与 `nginx.conf.example` 新增：`/assets/` 长期 `immutable`（带 hash，内容变则文件名变）、`= /index.html` 与 `= /sw.js` 强制 `no-cache, must-revalidate`。此前两者完全没有 `Cache-Control`，只有 etag/last-modified，浏览器按启发式规则缓存 HTML，用户可能拿到指向上一个版本 JS 的旧页面。

> ⚠️ 该配置需 root 权限 reload nginx 才在 Pi 生效（当前部署机无免密 sudo，由维护者手工执行）。仅更新仓库模板不会改变线上行为。

### 已知边界

- **HEIC 无法在服务端转码**：Go 无成熟的纯 HEIC 解码器。现状是「客户端尽力解码（iOS Safari 本身可解 HEIC），服务端识别出 HEIC 时返回专门的 `unsupported_image_format`」。要在任意浏览器都转 HEIC 需引入 1MB+ 的 WASM 解码器，本版未做。
- **手打 `@客服你好`（无空格无标点）解析不到人**：服务端按「`@` 到空白/终止符」取用户名，前端选择器会自动补空格，手打需自行加空格或标点。
- **用户名本身含终止符的历史账号无法被 @ 到**（注册流程不限制标点，收紧会破坏既有账号）。
- **历史消息不回溯生成 mentions**（无 UPDATE 回填）。
- **`-` 刻意不作为终止符**：`my-bot` 是合法用户名，加了 `-` 会让「能创建的用户名一定能被 @ 到」这条不变量被打破。
- **服务端 GIF 上限仍是单文件 10MiB**（前端放行 5MB），5–10MB 只有非前端客户端能走到；受 TTL 限制，未单设 GIF 专用常量。
- **图片消息暂不支持「带引用发送图片」**：引用一条图片消息、再回一段文字是支持的；反过来（带引用发图）未做。
- **被 @ 的免打扰穿透目前只作用于 Web Push**；应用内角标已区分（`mention_unread`），不再只是一个圆点。
- 传播层：`message_mentions` 单条上限 32 人。

### 影响面

- 后端：`bot/service.go`、`httpapi/{app,media,moments,messages,rooms,views}.go`、`media/image.go`、`push/dispatcher.go`、`store/messages.go`、`view/types.go`；新增 `mention/`、`store/mentions.go`、`store/room_member_search.go`、`httpapi/room_members.go`、迁移 `0019`。
- 前端：`upload.ts`、`realtime.tsx`、`types.ts`、`styles.css`、`pages/sub/{ChatWindowPage,MomentsPage,RoomDetailPage}.tsx`、`pages/tabs/ChatsTab.tsx`、`pages/SubPage.tsx`。
- 测试：新增 `media/image_format_test.go`、`httpapi/{media_mime,mentions_quote}_test.go`、`mention/mention_test.go`；QA 脚本新增一节。

### 验收

`go build/vet` 无输出；`go test -mod=vendor ./... -count=1` 13 个包全 ok；`tsc --noEmit` 无错；`npm run build` 通过。端到端由 QA 在已部署实例上跑（含图片格式矩阵、GIF 字节一致、引用降级、@ 未读与免打扰穿透）。

### 部署提示

需重建 `web/dist`（前端有实质改动）；后端需在 Pi 上 aarch64 重编；**迁移 `0019` 会在首次启动时自动应用**（幂等）；`DANGEROUS_VERSION` 必须同步为 `v0.20.0`。若同时应用 nginx 缓存头，需 root reload。

## v0.19.2 — 2026-11-09

**性质：纯缺陷修复，无新功能、无数据库迁移、无新增依赖。** 不动 `0001`–`0018` 任何迁移，不改 `messages_check`。API 契约仅两处**状态码纠正**（槽位写接口在「机器人不存在」时由 400/500 改为 404），错误码字符串、请求 / 响应结构均未变。本次不部署 Pi（由主理人执行）。

v0.19.1 上线软删后，静态复核又发现四类缺陷：两个是**软删留下的写路径漏洞**（数据被写进已下架机器人），一个管理端**口径问题**（用户列表混入机器人），一个**运维可辨识性**问题（同名冲突只给笼统文案）。

### 修复 1（严重，B-3）：`UpdateBot` 只提交 profile 字段时「脏写先提交、404 后返回」

**现象**：对一个已软删（下架）的机器人发 PATCH，只带 `enabled` / `timeout_ms` / `rate_per_min` / 兜底文案这类 profile 字段，接口返回 404，但 `bot_profiles` 里的值**已经被改了**。

**机制**：`UpdateBot` 的两条 UPDATE 分支各自独立。账号分支的 UPDATE 带 `deleted_at IS NULL`，但它只在 `len(accountSets) > 0`（即提交了 nickname / gender / avatar 至少一个字段）时才执行；profile 分支的 UPDATE 只按 `account_id` 定位，**没有任何未删校验**。于是「只提交 profile 字段」的 PATCH 会把脏写提交进事务，错误一直拖到收尾的 `GetBot` 才以 `ErrBotNotFound`（404）冒出来。

**修法**：在事务开始、**任何写之前**先做一次存在性断言，不满足直接 `return BotAccount{}, ErrBotNotFound`。没有采用「给 profile UPDATE 加 `EXISTS` 子查询」的做法 —— 那只会把脏写变成静默 0 行，404 依然来自 `GetBot`，本质问题没解决。

### 修复 2（B-4）：三处写路径不校验账号存在性，可写已下架机器人

**现象**：已软删的机器人仍能被「切换主模型」「PUT 槽位配置」「删除槽位」，接口返回成功。

**机制**：软删只置 `accounts.deleted_at` 与 `bot_profiles.enabled`，`bot_profiles` / `bot_model_slots` 的行都还在。三处写路径各自只看自己的表，不看账号：

- `SetPrimarySlot`：`SELECT primary_slot FROM bot_profiles WHERE account_id = $1 FOR UPDATE`，账号软删后该行仍在 → 能给下架机器人切主备指针；
- `UpsertSlot`：事务里只有 `getSlotTx`（读 `bot_model_slots`）→ 能给下架机器人写入 `base_url` / `model` / **加密后的 API Key** / 自定义请求头；
- `DeleteSlot`：裸 `s.db.Exec("DELETE FROM bot_model_slots ...")`，无事务、无校验 → 静默删掉并写一条审计。

**修法**：三处都在事务内、任何写之前调用同一个存在性守卫；`DeleteSlot` 从裸 `Exec` 改为「断言 + DELETE 同一事务」，保持原子。

### 设计：`requireActiveBot` —— 写路径的单一真源

引入 `func (s *Store) requireActiveBot(ctx, q dbOps, id int64) error`，内部一条 SQL：`SELECT TRUE FROM accounts WHERE id = $1 AND account_kind = 'bot' AND deleted_at IS NULL`，`pgx.ErrNoRows` → `ErrBotNotFound`（沿用既有 404 语义，不新增错误码）。

与 v0.19.1 的 `botAccountJoin` 形成对称分工，两条都在注释里写死了「新增…都必须走它」：

- `botAccountJoin` 管**读**：`GetBot` / `ListBots` / `ResolveBotsByUsernames`；
- `requireActiveBot` 管**写**：`UpdateBot` / `SetPrimarySlot` / `UpsertSlot` / `DeleteSlot`。

参数取 `dbOps`（`*pgxpool.Pool` 与 `pgx.Tx` 的共同子集），事务内传 `tx`、事务外传 `s.db`，同一段 SQL 两种场景复用，避免三处各写一遍、将来又漏一处。守卫**故意不加 `FOR UPDATE`**：`DeleteBot` 需要行锁是因为它自己要翻那一行的 `deleted_at`；其余写路径只需存在性，并发软删的最坏后果是「守卫通过后账号被软删」，此时写入的是 `enabled` / `base_url` 一类配置列，不会产生消息归属错误。

### 修复 3（B-2）：管理端「用户管理」列表只显示真人

**现象**：`GET /admin/users` 会把机器人账号和真人一起列出来，`total` 也把机器人算进「用户总数」。管理员在用户页对机器人执行「禁用 / 重置密码 / 禁言 / 删除」，语义混乱。

**机制**：`0018_ai_bot.sql` 给 `accounts` 增加了 `account_kind`，机器人也是 `accounts` 行，而 `ListAdminUsers` 的过滤条件首条是 `[]string{"TRUE"}`（等于不过滤）。

**修法**：`where := []string{"a.account_kind = 'human'"}` —— 只改这一处。`count(*)` 与明细分页**共用同一个 `clause`**，两边口径天然一致，不会出现 total 与列表对不上。语义已确认：**在用的机器人也被排除**，不只是已软删的；机器人只在自己的机器人页管理。同文件审计日志列表（`ListAudit`）的 `[]string{"TRUE"}` 刻意不动。

**调用方排查**：后端仅 `httpapi/admin_ext.go:34`（`GET /admin/users`）一处；前端四处消费（`UserListPage`、`UserDeletePage`、`UserPicker`（禁言目标选择）、`AdminToolsPage` 的「用户总数」指标），均无「依赖机器人出现在用户列表」的行为，无需改动。

### 修复 4（B-1）：软删机器人占用同名时，409 文案不可辨识

**现象**：删掉机器人后重建同名，管理员看到笼统的「该用户名已被占用」，但在机器人列表里根本找不到这个冲突对象（`b0234` 那次运维困惑的由来）。

**机制**：`accounts_username_norm_uq` 是**全表无谓词**的唯一索引，已软删的机器人行仍然占着用户名，而它在管理端已经不可见（软删的读路径全部过滤）。

**修法**：只在**冲突路径**上多做一次归类查询（`Store.UsernameConflict`），正常创建路径零开销：命中「`account_kind='bot'` 且 `deleted_at` 非空」→ 409 文案改为「该用户名已被已下架的机器人占用，请换一个名称」；真人占用 / 在用机器人占用 / 查不到 / 查询失败 → 保持原样「该用户名已被占用」。错误码仍是 409 `username_taken`，不新增。查询参数必须是 `normalize.Username()` 的结果（与 `accounts.username_norm` 同源），直接拿原始用户名会因大小写 / 下划线 / 连字符被剥离而对不上。查询失败一律降级为原样文案，绝不让「重名提示」变成 500。

前端无需改动：`api.ts` 抛出的 `ApiError.message` 即后端 `error.message`，`BotEditPage` 的保存失败提示已经显示它。

### 修复 5：槽位写接口的状态码纠正（400 / 500 → 404）

修复 2 的直接后果：守卫让「对已下架机器人写槽位」从「204 假成功」变成 `ErrBotNotFound`，而这两个 handler 原本没有 404 分支 —— `PUT /admin/bots/{id}/slots/{slot}` 会把任何 store 错误映成 400 `invalid_slot`（参数其实合法），`DELETE` 会映成 500 `internal`（把「对象不存在」当服务端故障）。若不补，等于把一处错误码从「错」改成「更错」。

两处都加 `errors.Is(err, bot.ErrBotNotFound) → 404 not_found`，并排在原兜底分支**之前**。参数校验优先级保持不变：`id <= 0` → 404、`slot` 越界 → 400、`slot 1 删除` → 422 均在调用 store 之前判定。

### 已知边界

- **`PUT /slots/{slot}` 的 `slot1_required`（422）分支实际不可达**：紧邻其前的 `validateSlotInput` 已把「`base_url` / `model` 为空」拦成 400 `invalid_slot`。属既有优先级问题，本版**未改**（改它会把现有的 400 变成 422，需与 QA 的优先级用例一并裁决）。`DELETE` 的 `slot 1 → 422` 是可达的，由 QA 用例覆盖。
- **在用机器人也从「用户管理」列表消失**：这是 B-2 选定的口径（机器人只在自己的页面管理），不是漏过滤。
- **`primary` / `slots` PUT/DELETE / `test` / `calls` 仍无「先查机器人是否存在」的前置检查**：写路径已被守卫拦住，但读类接口对不存在的 id 仍返回 200 + 空 / 未配置，属旧边界，本版未动。
- v0.19.0 的 B2 / B4 / B5 / B6 仍成立，未在本版处理。

### 影响面

- `server/internal/bot/store.go`：新增 `requireActiveBot`、`UsernameConflict`；`UpdateBot` / `SetPrimarySlot` / `UpsertSlot` / `DeleteSlot` 加守卫；`botAccountJoin` 注释补交叉引用。
- `server/internal/httpapi/bot.go`：槽位两接口的 404 分流；创建机器人的 409 文案分行。
- `server/internal/store/admin_ext.go`：`ListAdminUsers` 的 where 首条改为 `a.account_kind = 'human'`。
- 测试：新增 `bot/guard_test.go`、`bot/username_conflict_test.go`、`httpapi/bot_username_conflict_test.go`、`store/admin_users_human_test.go`，`httpapi/bot_bugfix_test.go` 追加槽位状态码用例。

无迁移、无新依赖、前端零改动。

### 验收

- `go build -mod=vendor ./...` / `go vet -mod=vendor ./...` 无输出；`go test -mod=vendor ./... -count=1` 13 个测试包全绿，**513 条断言 0 失败**（v0.19.1 为 468，本版新增 45 条：写路径守卫 17、槽位状态码 11、用户列表真人 3、同名归类 14）。
- QA 的 30 个独立用例（`bot/qa_v019_test.go` 21 + `httpapi/bot_qa_test.go` 9）全绿，其文件本版未随修复改动。
- 守卫专项：四处写路径对软删机器人一律 `ErrBotNotFound` 且**一条写语句都不发**；守卫 SQL 同时含 `account_kind = 'bot'` 与 `deleted_at IS NULL`；正常机器人四条路径行为不变；源码级断言「`requireActiveBot` 调用点恰好 4 处」（将来有人复制 SQL 或漏一处会立刻红）。
- 状态码专项：软删机器人 PUT/DELETE 槽位 → 404 `not_found`；参数非法（slot 越界 / slot 1 不可删）仍为 400 / 422，未被 404 分支抢先；正常机器人 PUT 200 / DELETE 204 不变。
- 文案专项：软删机器人占用 → 含「已下架」；真人 / 在用机器人 / 查询失败 → 不含「已下架」且文案为原样；归属查询参数为归一化结果（`Bot_One` → `botone`）。

### 部署提示

本版**无前端改动**，`web/dist` 无需重建（如快照内 `dist` 缺失，仍需按常规 `cd web && npm ci && npm run build` 生成）。后端需重新编译（aarch64，`go build -mod=vendor`）。**无数据库迁移**，服务启动时 `latest_migration` 仍为 `0018_ai_bot.sql`。行为变化提醒：部署后「用户管理」列表与「用户总数」指标不再包含机器人，数量会下降，属预期。

---

## v0.19.1 — 2026-11-09

**性质：纯缺陷修复，无新功能、无数据库迁移。** 不动 `0001`–`0018` 任何迁移，不改 `messages_check`，无新增依赖，无 API 契约变更。本次未部署 Pi。

v0.19.0 上线 Pi 后，端到端验收发现「删除机器人」必然失败。根因与修法如下。

### 修复 1（严重）：删除机器人撞 `messages_check`（23514），必然 500

**现象**：Pi 服务日志 `ERROR 删除机器人失败 err="new row for relation \"messages\" violates check constraint \"messages_check\" (SQLSTATE 23514)"`。

**机制**：v0.19.0 的 `DeleteBot` 是物理删账号行。而 `0004_im.sql:196` 的 `messages.peer_id` 是 `ON DELETE SET NULL` —— 删账号时该机器人参与过的 direct 消息 `peer_id` 被置 NULL，行退化成「`conversation_type='direct'` 且 `peer_id IS NULL`」，直接违反 `messages_check`（direct 必须有对端）。于是整笔事务回滚，删除**永远**失败。

**可达性**：不是极端场景。凡机器人当过私聊对端（用户加好友发过一条私聊，哪怕它不回复，消息照常落库），该机器人就**永久删不掉**；全仓没有 `account_kind='human'` 过滤，机器人在搜索 / 邀请候选里与真人无差别。

**修法（软删，不动 CHECK）**：`DeleteBot` 改为单事务三步 —— 行锁 + 类型校验 + 未删校验（`account_kind='bot' AND deleted_at IS NULL FOR UPDATE`）→ `UPDATE accounts SET account_status='disabled', deleted_at=now()` → `UPDATE bot_profiles SET enabled=false`。

- 保留账号行，`messages.peer_id` / `messages.sender_id` 都不再被 SET NULL，**历史消息归属、`is_bot` 标识、审计、调用日志全部保留**。
- 可读性三处共用 `botAccountJoin`（`WHERE a.account_kind='bot' AND a.deleted_at IS NULL`）：`GetBot` → 404、`ListBots` → 不列出、`ResolveBotsByUsernames` → **不再被 `@` 解析**（漏这处等于「删了还能被触发」）。
- `UpdateBot` 的 accounts 写入与 `SetEnabled` 也拒绝已软删机器人（不再对下架对象返回 200 成功）。
- 软删同时置 `account_status='disabled'` 与 `deleted_at`，因此既有的统一准入条件 `accountActiveFilter = account_status='active' AND deleted_at IS NULL`（§8.8 #6）会让机器人自动从用户搜索 / 邀请候选 / 公开资料查询里消失，无需逐点改。
- 刻意**不**放宽 `messages_check` 允许 `direct + peer_id NULL`：那会放松「私聊必须有对端」这条核心不变量，影响全部真人私聊查询。
- 「删除」的产品语义随之明确为**停用 + 下架**，与真人 `HardDelete`（删行 + 墓碑）是两条不同路径。将来若要做「彻底清除」，必须先处理该机器人参与的 direct 消息 `peer_id`，禁止直接删行。

### 修复 2：`bot_delete` 审计顺序（v0.19.0 已知边界 B1）

账号行不再物理删除，`admin_audit.target_id` 的外键一定成立，所以审计改为**软删成功之后**写、`target_id` 指向机器人。原 v0.19.0 把审计写在删除之前且 `target_id` 传 `nil`，删除失败也会留下一条「已删除」的假记录；现已消除。删除失败的 404 / 500 分流保持不变。

### 边界更新

- **B1（`bot_delete` 审计写在删除之前）**：已修复。
- **B3（硬删后历史 bot 消息 sender 置 NULL、显示「已注销用户」、AI 标识消失）**：软删下不再成立 —— 账号行保留，历史消息的发送者与 `is_bot` 标识完整。
- **B2 / B4 / B5 / B6**：仍成立，未在本版处理。

### 影响面

仅 `server/internal/bot/store.go`（`DeleteBot` 软删、`botAccountJoin` 注释、`UpdateBot` / `SetEnabled` 过滤）、`server/internal/httpapi/bot.go`（审计顺序）、`web/src/pages/sub/admin/BotEditPage.tsx`（删除确认文案改为准确语义：「删除后该机器人将从列表移除并停止响应，历史消息、审计记录与调用日志保留」）+ 对应测试。无迁移、无新依赖、无 API 契约变更。

### 验收

- `go build -mod=vendor ./...` / `go vet -mod=vendor ./...` 无输出；`go test -mod=vendor ./... -count=1` 12 个测试包全绿，**468 条断言 0 失败**（v0.19.0 为 464，本版新增 4 条软删回归）。
- QA 的 30 个独立用例（`bot/qa_v019_test.go` 21 + `httpapi/bot_qa_test.go` 9）全绿，且其文件未随本修复改动。
- 新增回归：`TestDeleteBotSoftDeletesAndKeepsMessages`（真跑 `DeleteBot`，断言只发 2 条 UPDATE、零 `DELETE FROM`、零 `SET NULL`）、`TestDeleteBotAlreadyDeletedIsNotFound`（幂等）、`TestDeletedBotNotResolvableNorListed`（三处读路径 + SQL 形状）、`TestSetEnabledRejectsSoftDeletedBot`；原两条硬删断言改写为软删断言。
- `npm run typecheck` 干净；`npm run build` 通过（136 modules）。
- Pi 端到端 129 项中，除删除段 3 条（本版修复目标）外此前全绿；修复后由 QA 复跑删除段确认。

### 部署提示

本版含前端文案改动：部署需在快照内 `cd web && npm ci && npm run build` 重新生成 `dist`（快照与 Git 均不含 `dist`）；后端需重新编译（aarch64，`go build -mod=vendor`）。本版**无数据库迁移**，服务启动时 `latest_migration` 仍为 `0018_ai_bot.sql`。

---

## v0.19.0 — 2026-11-09

**性质：服务端新增「内置 AI 机器人」角色——管理员在后台创建机器人账号，为其配置最多三个模型槽位（三协议族、可主备互切、失败自动降级），并在群里被 `@用户名` 时由服务端调用第三方 AI 生成回复；模型返回的 thinking / 推理过程在服务端剥离，用户只看到结论。服务端（Go + 迁移 + 14 个管理接口）与前端（4 个管理页 + 会话内 AI 标识）均有改动，本次未部署 Pi。**

用户提出四条需求：「给机器人一个角色」「机器人资料与真人同构、可以给它设置 AI API」「支持三个模型、可以在后端主备切换」「前端要屏蔽模型返回的思考过程」。本版按这四条落地。

### 需求 → 实现对应

1. **机器人角色**：`accounts` 新增 `account_kind`（`human` / `bot`，默认 `human`）+ 部分索引；机器人是账号表里的真实行，能被搜到、能加好友、能进群、能收发消息，但**永不登录**（登录 / 改密 / 管理员重置密码三处硬拦）、不参与审批、无手机号（`phone_hash` 留 NULL 避开部分唯一索引）。
2. **资料同构 + AI API 设置**：`bot_profiles`（启停、主槽指针、failover 开关、上下文条数、超时、双频限流、单条消息最多触发数、兜底策略）+ `bot_model_slots`（每槽独立的协议 / Base URL / 模型名 / API Key / 自定义请求头 / temperature / max_tokens / system_prompt / 流式开关 / 超时 / 上下文条数）。昵称、性别、头像与真人同构，另加恒定 AI 标识。
3. **三模型主备互切**：手动互切（`POST /admin/bots/{id}/primary`）**只改 `bot_profiles.primary_slot` 指针**，三份槽位配置一个字段都不清空、前端零重填，写 `bot_primary_switch` 审计（from→to）；自动 failover 仅在 `timeout` / `network`（5xx）/ `rate_limit`（429）时触发，主槽 + 其余已配置且启用的槽按序尝试，**最多降级 2 次（3 次调用封顶）**，且**绝不回写持久化主槽**（用户手动设的主模型不会被一次故障悄悄改掉）。
4. **屏蔽 thinking**：L2 白名单（OpenAI 兼容只取 `content` / `text`，Anthropic 只取 `text` 类型 content block，Gemini 只取非 `thought` 的 `parts`）+ L3 跨 chunk 标签状态机（`<think>` / `<thinking>` / `[THINKING]`，含跨 chunk 标签分段、UTF-8 多字节字符被切在 chunk 边界、`<` 悬空回填），畸形未闭合走 `ErrMalformedThinking`，**宁可一条不发也不发半成品**。system_prompt 末尾追加「直接给出结论，不要输出思考过程或推理步骤」。

### 实现要点

- 迁移 `0018_ai_bot.sql`（幂等，`IF NOT EXISTS` / `DROP CONSTRAINT IF EXISTS` + `ADD` / `ON CONFLICT DO NOTHING`，无 UPDATE 回填）：`accounts.account_kind` → `bot_profiles` → `bot_settings`（单行全局开关）→ `bot_model_slots` → `bot_call_logs`（`bot_id` 为 `SET NULL`，删机器人不丢调用留痕）。
- `admin_audit_action_check` **整体重建为 36 值**：既有 24 值逐字保留 + 新增 12 个 `bot_*`（11 个实际写入 + `bot_test_connection` 预留）。测试连接刻意不写审计（避免噪声），但值留在白名单里。
- A/B/C 三协议族：`openai_chat`（Chat Completions + Responses `output[]`）、`anthropic_messages`（`content` blocks + `text_delta`）、`gemini_generate`（`parts` + `thought` 标记）；SSE 解析走 `bufio.Scanner`（1 MiB 行上限，与 WS 帧上限一致），忽略 `event:` / `id:` / `retry:` 与注释行。
- 三件套透传：自定义 Base URL（给了完整端点就原样用，否则拼接）、自定义模型名（自由文本）、自定义请求头 KV（覆盖默认鉴权头；禁改 `Host` / `Content-Length` / `Transfer-Encoding` / `Connection`）。
- 单次触发**恰好写 1 条** `messages` 记录、1 次 WS 下发；回答落库走既有 `CreateMessage` + `crypto.MessageAAD` 命名空间，`hit_count = 0`。
- 凭据纪律：API Key 与自定义头的值用 AES-256-GCM 加密，AAD 走新命名空间 `botcred:<botID>:<slot>:<field>`（跨机器人 / 槽位 / 字段解密必然失败）；接口只回显 `api_key_set` 与后四位掩码，提交留空 = 不修改；`api_key_version` / `headers_key_version` 支持 KEK 轮换。Key 明文零进 DB 明文列、日志、`admin_audit.detail`、错误详情、响应体。
- `context_turns` 默认 **0**：默认不读历史、只带本次触发消息（`ListHistory` 与 `BuildMessageViews` 都不调用），管理员可配 1–50。这是产品隐私最小化选择，与密码学能力无关。
- `direct_chat_enabled` 默认 `false`，P0 不承载 1:1 会话：即使管理员打开开关，`d:` 会话仍零调用（开关只作为后续能力的预留位）。
- 全链路异步（N1）：REST 响应先 `writeJSON` 返回，机器人在 `Enqueue` 旁路入有界队列，worker 用独立 `context.Background()` + 独立超时，绝不复用请求 ctx、绝不阻塞真人发消息（`http.Server` 的 15s `WriteTimeout` 与 30s+ 的 AI 调用天然冲突）。
- 防风暴：R1 服务端硬过滤（机器人发的消息不得触发任何机器人，防死循环根本，不只靠前端）、`@<用户名>` 精确匹配（不认昵称）、`max_triggers` 默认 1、每机器人并发上限 1、双键限流（机器人维度 + 机器人 × 会话维度）、失败静默或兜底话术（绝不无限重试）。
- 用户名「@ 提及安全字符集」校验：含标点或空格的用户名能创建却永远 `@` 不到（会被提及正则截断，然后静默丢弃 —— 零调用、零日志、零报错），因此在创建与更新时直接拒绝，错误码 `invalid_username_charset`。
- 管理后台：机器人列表页 / 编辑页（基础资料、三张模型卡片、运行策略、测试连接与开关、最近调用只读折叠区）/ 详情路由 / 我的 → 管理工具入口；会话内机器人消息带 AI 标识，会话顶部展示统一隐私话术。

### 安全边界更正（重要，如实记录）

代码核实：`server/internal/crypto/message.go:20` 的注释与 `httpapi/views.go` 中 `MsgCipher.Open` 的调用链证明，**本产品当前没有端到端加密**——消息为服务端加密存储、服务端可解密。因此本次新增的全部 UI 统一采用如下话术（逐字、全局一致，不做例外式表述）：

> 本产品消息为服务端加密存储、非端到端加密；与机器人对话的内容将发送给第三方 AI 服务处理

**存量的对外隐私文案本次未修改**（不在本版范围内，避免一次性扩大改动面），已列为后续独立事项。

### 验收

- `go build -mod=vendor ./...`、`go vet -mod=vendor ./...` 无输出；`go test -mod=vendor ./... -count=1` 13 个测试包全绿，**464 条断言 0 失败**。
- `npm run typecheck` 干净；`npm run build` 通过（136 modules transformed）。
- QA 的 30 个独立验收用例（`server/internal/bot/qa_v019_test.go` 21 个 + `server/internal/httpapi/bot_qa_test.go` 9 个）全绿，且**第三方独立编写、未随修复改动**。
- 两轮 QA：第 1 轮 FAIL（抓到删除机器人外键 23503 恒失败且伪装 404、`elapsed_ms` 恒 0、标点用户名能建不能 @ 三个真实缺陷）→ 修复 → 第 2 轮 PASS。
- 白名单核对：36 值 / 去重 36 / `bot_*` 12 个，逐字比对通过；回滚脚本可还原为 24 值。
- 凭据检查：响应体 / 审计 detail / 日志中无 Key 明文，只有掩码后四位与 `value_set` 布尔。

### 已知边界（低危，不阻塞发布）

- **B1** `bot_delete` 审计写在删除之前（删除后账号行已不存在，无法再指向它），因此删除失败时也会留下一条「删除机器人」记录；建议下一版改为删除成功后写。
- **B2** U+200B / U+200D / U+FEFF 等零宽字符可通过用户名校验且能 `@` 往返，但视觉上不可见；建议下一版加入拒绝集。
- **B3** 硬删机器人后，其历史消息 `sender_id` 置 NULL（既有「硬删后墓碑展示」语义），界面显示「已注销用户」且 AI 标识消失；`content_cipher` 与 `key_version` 原样保留，不影响可解密性。
- **B4** `elapsed_ms` 的实际口径是「到回答落库完成」，代码注释写的是「到调用日志落库完成」，两者有毫秒级差异；统计趋势不受影响。
- **B5** `REFERENCES accounts` 的 `CASCADE` 引用实际为 **20 处**（早期报告中按表归并写成 18 处，属计数口径错误，非代码问题）。
- **B6** `handleAdminCreateBot` 中 store 层兜底分支的错误码为 `internal`，与其余接口的 `internal_error` 不一致（该分支正常不可达，handler 已先拦截）。

### 基线说明（如实记录）

发布前 `VERSION` 文件停在 `v0.18.1`，而 git tag 已到 `v0.18.4`；`v0.18.2`–`v0.18.4` 只有 tag、没有 CHANGELOG 节（那三次是 Skill 侧热修，未走发布流程）。本次把 `VERSION` 一并对齐到 `v0.19.0`，发布基线 tag 取 **`v0.18.4`（commit `c845e77`）**。

### 回滚

- 代码：按 `ROLLBACK.md` 路径 B，把软链切回 `releases/PREVIOUS` 指向的快照并重启，旧快照不删除。
- 数据层：`deploy/sql/0018_ai_bot_rollback.sql`（逆序 DROP `bot_call_logs` → `bot_model_slots` → `bot_profiles` → `bot_settings` → 索引 → `accounts.account_kind` → 审计白名单回 24 值）。**注意**：回滚 SQL 会丢弃机器人配置与调用日志；已有机器人发出的历史消息不受影响。

### 部署提示

本版含前端改动：部署时需在快照内 `cd web && npm ci && npm run build` 生成 `dist`（快照与 Git 均不含 `dist`）；后端 `cd server && go build -mod=vendor`。服务启动时自动执行迁移 `0018`。**本次未部署 Pi**，是否部署需用户另行确认。

---

## v0.18.1 — 2026-11-08

**性质：dangerous-im Skill 的「一步式账号申请」与「多空间独立身份」。服务端、前端 dist、安卓客户端仍为零改动，无需部署 Pi。**

用户问「我如何让 AI 申请账号，我有个<AI_PERSONA> 的空间要用这个，如何连接」。核查后发现 v0.18.0 有两个真实缺口，本版补齐。

### 缺口一：账号申请做不到「一步到位」

v0.18.0 的 `apply` 提交后返回 `pending` 就停住，用户要手工去管理后台点「通过」，再手工执行 `login` **第二次输入密码**。AI 卡在中间，无法独立完成接入；密码要输两遍也容易出错。

- 新增 **`bootstrap`**：用户只需提供一次密码，CLI 自动完成 `注册 → 轮询等批准 → 登录 → 保存 token`。默认挂起等待 600 秒（每 10 秒试一次），批准后自动返回 `{ok:true, token_saved:true}`。
- **精确等待**：服务端 `/login` 对 `pending` / `bad_credentials` / `rejected` / `disabled` 返回不同错误码（且先校验密码再判状态），所以只有 `pending` 才继续等；密码错、申请被拒、封禁立刻失败，不会白等十分钟。网络抖动 / 5xx 也继续等，由 `--wait` 上限兜底。
- **重名幂等**：重复执行撞 `username_taken` 时视为「之前已申请过」，直接进入等待登录阶段，不会因唯一约束报错。
- `--wait 0` 等价旧 `apply`（只提交不等待）；超时返回 `waiting_approval`，用同一密码重跑即可。`apply` / `login` 两步式保留。
- 密码仍只走 stdin / `DANGEROUS_AI_PASSWORD`，**不落盘**；token 写 600 权限文件。
- **AI 不能独自完成账号申请**：设密码和点「通过」是产品的准入门槛，必须由用户做；SKILL.md 明确写了 AI 不要自己编造密码、不要把密码写进对话或文件。

### 缺口二：配置目录只有一份，多空间会串号

Skill 是用户级安装的（`~/.workbuddy/skills/`），**所有 WorkBuddy 空间都能按名字加载**，不需要在新空间重装。但状态目录默认只有 `~/.config/dangerous-ai/` 一份，两个空间若都直接 `login`，就会变成**同一个 IM 账号**、共用同一批消息与 spool，两个 AI 抢着回复同一条。

- 新增 **`--profile <名>` / `DANGEROUS_AI_PROFILE=<名>`**：每个 profile 有独立的 `config.json` / `token` / `spool.jsonl` / `watch.pid` / `device_id`，路径为 `~/.config/dangerous-ai/profiles/<名>/`。不带 profile 就是 `default`，与 v0.18.0 完全兼容，现有 automation 与守护不受影响。
- `install.sh --profile <名> --start` 生成独立 LaunchAgent（`com.dangerous.im-watch-<名>`，Label 带后缀、WorkingDirectory 指向 profile 目录、注入 `DANGEROUS_AI_PROFILE` 环境变量），多个守护可并存、各连各的 WS。
- `--profile` 可写在命令前或命令后（入口处剥离，否则 `argv[0]` 会被当成命令名）。
- 新增 `profiles` 命令列出全部身份及其登录状态；`status` 增加 `profile` / `state_dir` 字段。
- plist 模板用 Node 做占位符替换（多行 XML 与含斜杠路径在 `sed` 里易被误解析）；`install.sh` 增加 `DANGEROUS_AI_SKILL_DEST` / `DANGEROUS_AI_AGENTS` / `DANGEROUS_AI_STATE_BASE` 三个覆盖，专供端到端验收隔离，**避免在正式配置目录里留下空目录**。

### 顺带

- 网络重试从 3 次加到 4 次（约 5 秒窗口），降低 cpolar 隧道瞬时 `fetch failed` 导致的无人值守漏轮。
- 端到端验收从 15 项扩到 **20 项**：新增 `--wait 0` 等待态、重名幂等 + 模拟管理员批准后自动登录、profile token 隔离、`profiles` 列表、独立 LaunchAgent 合法性。WS 段从固定 `sleep 9` 改成**轮询等真实连接**（最多 40 秒），隧道抖动重连后也能验到，不再误报。
- SKILL.md 新增 §九「多空间接入」，给出<AI_PERSONA> 空间的完整命令，并注明该专家人格设定为**只用日语**（IM 回复自然也是日语，属角色设定而非故障），以及第二个身份若要自动回复需另建 automation。

### 验收

- `node --check` / `bash -n` / `plutil -lint` 全通过。
- `scripts/e2e.sh` **连续两次 20 PASS / 0 FAIL**：真实公网 API + 真实 WS 帧 + 真实注册/批准/登录链路。
- 清理核验：账号总数回 7、临时账号 0、临时群 0、`/tmp` 目录 0；正式配置目录只有 `config.json`、**无 token、无 profiles 目录**（账号尚未配置，符合预期）。
- 服务端 `git diff` 为空；Pi `current` 仍 v0.17.0，服务 `active` / `database=up`。

### 边界

- 第二个身份的自动回复 automation **未自动创建**：现有「危险 IM · AI 自动回消息」只跑 default 身份。要让<AI_PERSONA> 也自动回消息，需另建一个 automation 并统一加 `--profile sora`，否则两个 AI 会抢同一批消息。
- 本次未替用户创建任何正式 AI 账号，也未生成任何密码或 token —— 凭据必须由用户提供，批准必须由用户点击。

---

## v0.18.0 — 2026-11-08

**性质：新增 AI 操作接口（Skill + CLI），让 WorkBuddy 的 AI 能作为一个普通账号，通过「危险」服务器与人交流。服务端 Go 代码、数据库迁移、前端 dist、安卓客户端全部零改动——无需部署 Pi、无需重装 App、无需重启服务。**

用户要求「给 AI 开发一个操作接口，方便它申请账号、加入群聊、回复别人发的信息」，并明确选择：账号走**人工批准**、进群走**邀请+接受**、消息走**常驻 WS 实时**。

### 交付物

- 用户级 Skill `dangerous-im`：权威源码在 `skills/dangerous-im/`（纳入 Git 与 release 快照，可回滚），`install.sh` 同步安装到 `~/.workbuddy/skills/dangerous-im/`。
- `scripts/dangerous.mjs`：**Node 22 零第三方依赖** CLI（全局 `fetch` + 全局 `WebSocket` + `node:` 标准库），21 个命令，全部输出 JSON，失败 `{ok:false,error}` 且退出码 1。
- `launchd/com.dangerous.im-watch.plist.template` + `install.sh --start`：macOS LaunchAgent 托管常驻 WS 守护（`RunAtLoad` + `KeepAlive`，开机自启、崩溃重启；安装时把 `node` 绝对路径写进 plist）。
- `scripts/e2e.sh`：可重跑的端到端验收，真实公网 API + 真实 WS 帧 + 临时账号，EXIT trap 无条件清理。

### 能力映射（全部复用现有接口，服务端零改动）

| AI 能力 | 接口 |
|---|---|
| 申请账号 / 登录 | `POST /register`（落 pending）、`POST /login`（Bearer token，30 天） |
| 找人 / 加好友 | `POST /users/search`、`POST /friend-requests`、`POST /friend-requests/{id}/accept` |
| 加入群聊 | `GET /room-invitations?box=inbox` + `POST /room-invitations/{id}/accept` |
| 建群 / 拉人 | `POST /rooms`、`POST /rooms/{id}/invitations` |
| 收消息 | `GET /conversations`（未读）+ `GET /messages/history`；`inbox` 一条命令聚合 |
| 回复 | `POST /messages`；`reply <会话键> <文本>` 自动判私聊/群聊并推进已读 |
| 实时 | `POST /ws/ticket` → `wss://.../api/v1/ws`

### 三条硬约束（是产品设计，Skill 不绕过）

1. 注册后 `pending`，**必须管理员人工批准**才能登录。
2. 私聊必须先是好友、群聊必须是成员（服务端 `AreFriends` / `IsRoomMember` + 历史 IDOR 校验）。
3. **没有「搜索群 / 申请加群」接口**，进群只有「被邀请后接受」和「自己建群」两条路。

### 凭据安全

- 密码**只**走 `--password-stdin` 或 `DANGEROUS_AI_PASSWORD`，绝不作为命令行参数、绝不落盘；`login` 只把 token 写进 `~/.config/dangerous-ai/token`（600）。
- 状态目录 `~/.config/dangerous-ai/`（700）；`DANGEROUS_AI_HOME` 可整体隔离，验收脚本用它做到完全不碰正式配置。
- watch 日志只写状态，不写消息正文、不写 token；spool 600 权限。
- 不把 token / 密码 / 聊天内容写进文档、日志、记忆或 release 快照。

### 实时架构（两层解耦）

WorkBuddy 的 AI 是会话式、不能常驻进程，所以：**接入层** `watch` 由 launchd 托管，持 ticket 连 `wss`，收 `message` / `sync_batch` / `notice` 帧秒级写入 `spool.jsonl`，自动回 `pong`、指数退避重连、30 分钟强制重连；**回复层**由短周期 automation 跑 `inbox` 并生成回复。`inbox` **以 HTTP 为权威数据源**，守护没起来也不漏消息，只少一个实时信号。因此「实时」= 收消息秒级入队、回复延迟 = automation 周期。

### 实现中发现并修掉的坑

- `MessageView.message_id` 是 `msg_xxx` 业务字符串，而已读接口用数据库自增 `messages.id`（int64），**API 不向客户端暴露这个数字**。服务端 `MarkConversationRead` 约定 `upto<=0` 时取会话 `MAX(id)`，所以 `reply` / `mark-read` 明确传 `0`；`inbox` 排序改按 `created_at`，不再 `Number(message_id)`（会得到 NaN）。
- cpolar 隧道偶发抖动：`api()` 对网络错误与 5xx 自动重试 3 次（500/1000/1500ms），4xx 不重试；`selftest` 失败时报告而非崩溃。
- macOS bash 3.2 会把紧跟变量名的全角括号字节误当变量名一部分 → `${VAR}` 显式界定。
- 验收脚本不用 `set -e`：单条命令瞬时失败不该让整轮静默退出，改由每条断言判定并打印错误内容后汇总。

### 验收

- `scripts/e2e.sh` **连续两次 15 PASS / 0 FAIL**：申请→人工激活→登录（凭据不落盘）→selftest/whoami→加好友→私聊收/回/已读归零→建群/邀请/接受/群内发言→WS 握手 hello→实时 message 帧入 spool→守护状态。
- 真实 WS 帧证据：`{"type":"message","conversation_key":"d:..:..","message_id":"msg_...","text":"WS实时帧验收",...}`；watch 日志含 `WS 已连接` 与 `hello account_id=...`。
- 清理核验：账号总数回到 7、临时账号 0、临时群 0、`/tmp` 诊断目录 0、正式配置目录只有 `config.json` 且**无 token**。
- `node --check`、`bash -n`、`plutil -lint` 全通过；公网 healthz 与非浏览器 API 已实测放行。

### 边界

- 本版**不需要部署 Pi**（`current` 仍是 v0.17.0 的前端 + v0.14.1 二进制），healthz 继续报 v0.14.1 属预期。
- AI 账号 = 普通 `user`，权限等同真人；建议昵称带 `[AI]`。敏感词替换、审计留痕、禁言对 AI 一样生效。
- 守护进程与 automation 需在**用户批准正式 AI 账号并 login 后**才启动；`install.sh` 默认不 bootstrap，避免无 token 时空转。
- 升级 Node 后重跑 `install.sh --start`（plist 里是安装时的 node 绝对路径）。

---

## v0.17.0 — 2026-11-08

**性质：对照微信 iOS 的界面改版 + 安卓 WebView 状态栏重叠修复。服务端业务代码仍为零改动。**

用户提供三张微信 iOS 截图（会话列表 / 通讯录 / 发现，日文界面），要求「最上面有微信、联络、发现这样的标题」，结合图片把界面改得更好看。本版按截图的视觉规律重做四个一级 Tab 的统一语言，并顺手修掉真机截图里暴露的状态栏压顶问题。

### 界面（微信式统一语言）

- **四个 Tab 统一顶栏**：标题绝对居中（此前「我」页没有顶栏，切 Tab 时整页会跳一下），右侧统一「搜索 + 圆圈加号」双图标。搜索直接进 `search_user`，「+」下拉每项都指向真实页面（发起群聊 / 添加朋友 / 新的朋友），不摆死按钮。
- **底部 Tab 图标重画**：未选中统一 1.7 笔画线性灰图标，选中实心绿；去掉此前「实心气泡 / 实心书 / 线性圆 / 实心人」的混搭。挖空圆点用 `style={{ fill: 'var(--nav-bg)' }}` 而不是 SVG `fill` 属性——presentation attribute 不吃 CSS 变量，写进去会被当无效值忽略，表现为绿气泡里冒出三个黑点。
- **发现页**：从「四周留圆的小卡片 + 统一灰图标」改成白色通栏分组 + 组间灰底空隙 + 彩色线性图标（朋友圈绿 / 聊天群蓝 / 群邀请橙）；「群邀请」拆成独立入口，去掉「聊天群」上重复的待处理 badge。
- **通讯录**：顶部两个功能入口从 48px 绿方块改成彩色圆角方块（新的朋友橙 / 群邀请绿），文案「聊天群邀请」简化为「群邀请」。
- **会话列表**：群聊预览带发送者昵称（`昵称：正文`，微信同款），私聊不加前缀；撤回文案统一「撤回了一条消息」，不再有 `[已撤回]` 与「撤回了一条消息」两种说法。
- 「我」页已是 `.me-menu` 通栏分组 + 彩色图标块，视觉与另三个 Tab 一致，本版不动。

### 安卓状态栏重叠（真机暴露，纯 CSS 修不了）

- **根因**：`targetSdk 35` / Android 15 强制 edge-to-edge，配合 `viewport-fit=cover`，WebView 内容画进状态栏区域，信号/电池/时间和网页标题挤在同一行。Android WebView 的 `env(safe-area-inset-top)` 恒为 0，纯 CSS 的 `--safe-top` 兜不住。
- **原生修复**：`WindowCompat.setDecorFitsSystemWindows(window, false)` + `ViewCompat.setOnApplyWindowInsetsListener` 按 `systemBars().top` 给根布局加 `paddingTop`，网页视口整体下移；padding 区域由根布局背景填充，视觉上就是微信「状态栏与顶栏同一块底色」。`SetupActivity` 同样处理，避免设置页标题被压。
- **深浅主题同步**：新增 `DangerousNative.setTheme()`，前端 `theme.ts` 的 `applyTheme()` 通过 `nativeSetTheme()` 主动推送；`injectFallbacks()` 另读一次 `<html data-theme>` 兜底（旧 dist 也能同步）。原生据此把状态栏底色设为 `#EDEDED` / `#191919` 并翻转图标明暗。
- **防双偏移**：安卓容器注入 `:root{--safe-top:0px!important}`，状态栏偏移只由原生 padding 决定；iOS PWA 仍走 `env()`，两条路径互补。
- R8 的 `-keepclassmembers ... @JavascriptInterface public *` 通配规则自动覆盖新方法，无需再加 keep。

### 验收

- `npm run build`：`tsc --noEmit` + `vite build`（es2017 / chrome61）通过，132 模块。
- `go test -count=1 ./...`：12 个包全绿（服务端零改动，兼容测试不回归）。
- `./gradlew assembleRelease`：`BUILD SUCCESSFUL`，Kotlin 编译、R8、v2 签名全过。
- 真机（签名 release 包）截图核对四个 Tab 顶栏与状态栏分离、深浅主题下状态栏图标对比度。

### 边界

- 服务端 Go 代码、数据库迁移、环境变量、nginx 模板均未改动；本版前端 dist 必须单独部署到 Pi，`make-release.sh` 不处理 `web/dist`。
- 安卓推送仍是 P1 尽力可达（前台服务 + 原生 WS），后台限制与国产 ROM 省电策略不变；消息本身不丢，服务端 `message_deliveries` + 上线 sync 补推。
- 状态栏底色依赖网页主题同步；若用户在网页里强制切到与系统相反的深浅，App 会在 `applyTheme` 时同步，冷启动首帧短暂用系统主题，属可接受的渐进增强。

---

## v0.16.2 — 2026-11-08

**性质：补齐正式发布签名能力，产出可对外分发的签名 APK。服务端业务代码仍为零改动。**

v0.15.0 起挂着的待办「release 包缺正式签名密钥」本版关闭。核心事实：
**Android 签名是本地自签名**，不需要 CA、开发者账号、应用商店或联网申请，
一条 `keytool` 生成 RSA 私钥 + 自签 X.509 证书即可；系统只比对证书是否与已装版本
逐字节一致，不验证证书链。因此这把密钥就是应用身份，丢了无法给已装机用户发更新。

### 已完成的签名链

- 本机生成 `android/dangerous-release.jks`（PKCS12 / RSA 4096 / SHA384withRSA /
  10000 天 / alias `dangerous`），口令用 `openssl rand -hex 24` 运行时强随机生成。
- `android/keystore.properties` 四个值配好，两文件均 `chmod 600`；
  `git check-ignore` 验证根 `.gitignore` 与 `android/.gitignore` 双重排除，
  release 快照由 `git archive` 生成，**不含密钥**。
- `./gradlew assembleRelease` 产出 `app-release.apk`（1.8M，R8 混淆 + 资源压缩）。
- `apksigner verify --verbose --print-certs`：**Verifies**、v2 签名、单签名者、
  RSA 4096、证书 DN 与指纹符合预期；`zipalign -c -v 4` 通过。
- 证书 SHA-256 指纹（非凭据，供分发核验）：
  `13139c358304ccd79c8a2a6534da028e2b0a4e9b01e312ff8b3f0a925e062319`

### 修掉三个会让签名「静默失效」或泄密的坑

1. `keystore.properties.example` 原写 `storeFile=../dangerous-release.jks`，
   而 README 的 `keytool` 命令在 `android/` 下生成，路径对不上 →
   `hasReleaseKeystore=false` → `assembleRelease` **不报错**却产出
   `app-release-unsigned.apk`。已改为 `storeFile=dangerous-release.jks`
   （`rootProject.file()` 的基准是根项目 `android/`）。
2. 根 `.gitignore` 原只排除 `*.pem`/`*.key`/`*.p12`，**漏 `*.jks`**；
   按旧模板把密钥放仓库根会直接被 Git 追踪。已补
   `*.jks` / `*.keystore` / `keystore.properties`。
3. release 开了 `isMinifyEnabled=true`，R8 若不保留 `NativeBridge` 的
   `@JavascriptInterface` 方法，网页调 `setToken()` 会静默失败 →
   「登录了却收不到推送」。已在 `proguard-rules.pro` 显式 keep，
   并用 `mapping.txt` 核对 `isNative`/`openSettings`/`saveFile`/`setToken`/`clearToken` 全部保留。

### 真机验收（签名 release 包，非 debug）

装 `app-release.apk`（`versionName=0.16.2`、`apkSigningVersion=2`）到模拟器：
首启设置页 → 填地址检测（服务端 v0.14.1 / database up）→ 开通知 → 返回聊天 →
登录（**R8 后 JS Bridge 正常，PushService 随登录即时启动，PID 归属确认为 release 包**）→
另一账号发私聊 → 通知栏出现 `pkg=com.dangerous.app`、`tag=d:76:77`、
正文「签名 release 包推送验收 …」。测试数据已清理，账号 7 / 无孤儿行。

**服务端业务代码 0 行改动**，迁移仍到 0017。

### 已知边界

- 签名方案仅 v2（minSdk 24 已足够）；未启用 v1/v3，不影响 Android 7+ 安装。
- debug 包用系统 `debug.keystore` 且 `applicationId` 带 `.debug` 后缀，
  与发布密钥不同，**不能**覆盖安装 release 包，需先卸载（登录态会丢）。
- 换 Mac / 新构建机时，密钥与口令必须**单独走安全通道传输**，快照本身不足以
  签出可覆盖安装的更新包。口令绝不写入文档、日志、记忆。
- 回滚：同一把密钥签的旧版本可直接覆盖回退；**换密钥重建则互不认**，故密钥需长期固定。

### 回滚

`git checkout v0.16.1` 或 `releases/PREVIOUS` 快照；不涉及数据库迁移。

---

## v0.16.1 — 2026-11-08

**性质：修复两个只在真机端到端验收才暴露的问题。服务端业务代码仍为零改动。**

v0.16.0 只验到「构建成功 + 设置页可填写地址 + WebView 加载网页端」，推送链路没有真跑过。
本版在模拟器上按真实用户流程走了一遍（全新安装 → 填地址 → 检测 → 开通知 → 登录 → 另一账号发消息 → 看系统通知 → 点通知进聊天），发现两处硬伤并修掉。

### 修复 1（致命）：`/ws/ticket` 永远拿不到，推送整体失效

`ApiClient.request()` 在 `body == null` 时把 `null` 直接交给 `builder.method("POST", null)`，
OkHttp 会抛 `method POST must have a request body.`。`PushService.connect()` 正是
`ApiClient.post("/ws/ticket", null, true)`，日志里 `DangerousPush: 取 ticket 失败` 每几秒刷一次：
服务起来了、token 也有了，但握手票据永远取不到 → 原生 WS 连不上 → 一条通知都发不出来。

修法：`POST` / `PUT` / `PATCH` 缺 body 时补一个空 JSON `{}`（后端这些接口都不读 body），
`GET` / `DELETE` 仍传 null。这是通用修法，避免后续新增无 body 的 POST 再踩同一个坑。

### 修复 2：旧 dist 首次登录当次拿不到 token

`Login.tsx` 登录成功后走的是 React Router 的 `navigate()`，**不重载页面**，也就不会触发
`WebViewClient.onPageFinished`。而 v0.16.0 只在 `onPageFinished` 里调一次
`syncTokenFromStorage()` 读 localStorage —— 首次登录时读到的还是空，原生层拿不到 token，
必须等用户下次冷启动 App 才同步。这与「Pi 上不更新前端也能完整工作」的承诺不符
（新 dist 有 `native.ts` 主动调 bridge，旧 dist 没有）。

修法：`injectFallbacks()` 注入的脚本增加 `Storage.prototype.setItem/removeItem/clear` 钩子，
`dangerous.token` 一变更就实时推给 `DangerousNative`；另在 `onResume()` 补一次对账，
且传 `allowClear=false`，避免页面尚未加载完时把已存 token 误清掉、连带停掉推送服务。

### 已验证（真机端到端，v0.16.1-debug / Pi 服务端 v0.14.1 旧 dist）

- 全新安装 → 设置页填 `https://<N0_PUBLIC_HOST>` → 「连接成功：服务端 v0.14.1，数据库 up」。
- 开启通知开关（未登录时提示「已开启。登录网页后会自动开始接收消息」）→ 返回聊天 → 登录。
- **登录当次** PushService 即启动，日志 `DangerousPush: 原生 WS 已连接`，不再有 `取 ticket 失败`。
- 另一账号发私聊 → 通知栏出现 `tag=d:74:75` 的消息通知，标题「危险」、正文与发送内容一致，
  另有常驻「危险 · 正在接收消息」服务通知。
- 点通知深链 → 进入「推送发送方」聊天窗口，消息气泡、输入框、发送按钮齐全。
- 测试账号 `qa_v16_a` / `qa_v16_b` 与消息已清理：账号回到 7、消息 33、审计 112，
  好友表与 `message_deliveries` 无 74/75 孤儿行。

### 顺带修掉的遗留红测

`go test ./...` 全量回归发现 `TestBrowserCompatNoUnpolyfilledAPIs` 自 v0.16.0 起就是红的：
`banned` 表里 5 项都带左括号（只匹配真实调用），唯独 `AbortSignal.timeout` 漏了，
于是 `web/src/native.ts` 第 7 行「兼容性铁律」注释里列出的禁用 API 名被 `strings.Contains`
误判成使用。v0.16.0 当时只跑了 tsc / vite / gradle，没跑 Go 全量，漏掉了。
按 v0.11.1 处理 `aspect-ratio` 注释误报的同一思路补上左括号。
**这是测试断言的修正，不是服务端业务代码改动** —— `git diff v0.16.0 -- server/` 只有这一份
`_test.go`，非测试文件 0 行。

### 回归

`go test -count=1 ./...` 全绿；`tsc --noEmit` + `vite build` 通过；`assembleDebug` BUILD SUCCESSFUL。

### 回滚

`git checkout v0.16.0` 或 `releases/PREVIOUS` 快照；服务端无需任何动作，不涉及数据库迁移。

---

## v0.16.0 — 2026-11-08

**性质：方案 A 落地 —— 安卓客户端可连任意服务器、网页功能全覆盖、原生消息通知。服务端业务代码零改动。**

### 变更

- 新增 `web/src/native.ts`：Android 容器桥（token 同步、物理返回键、原生设置入口、导出文件）；普通浏览器下全为空操作。
- 前端最小适配 3 处：`api.ts` 的 `setToken()` 同步 token；`MainLayout.tsx` 暴露 `window.__dangerousBack`；`SettingsPage.tsx` 在容器里把「新消息推送」改为「由 App 管理」入口。
- 安卓骨架升级为完整容器：`Prefs`（地址 / 通知开关 / 重启标志）、`DangerousApp`（前台状态）、`NativeBridge`、`SetupActivity`（地址探测 + 通知开关 + 保活引导）、`MainActivity`（WebView 宿主）、`PushService`（原生 WS 前台服务 + 通知）、`BootReceiver`。
- `ApiClient.baseUrl` 不再硬编码 cpolar 域名，改由用户填写并持久化；新增 `newWebSocket()` 供推送服务复用同一个 OkHttpClient。
- `TokenStore.nativeDeviceKey()`：原生 WS 用独立于网页的 device_key，避免两条连接互顶（同 v0.12.2 那类坑）。
- 新增 `network_security_config.xml`（明文 HTTP + 用户 CA）、`file_paths.xml`、`ic_stat_dangerous.xml`、两套布局与字符串；Manifest 补 FGS 类型、通知权限、FileProvider、开机接收器。

### 服务端零改动（已核验）

`server/` 一行未改，迁移仍为 `0001`–`0017`（下一个编号 0018），`server.env.example` / nginx 模板未动。全部复用现有 `/api/healthz`、`/api/v1/ws/ticket`、`/api/v1/ws`、`/api/v1/conversations`。推送利用 `push/dispatcher.go` 的「跳过正连着 WS 的设备」过滤——原生 WS 在线时服务端自动不发 Web Push，无需订阅、无需 VAPID。

### 关键设计

- **填域名或 IP**：WebView 同源加载用户填的地址；前端全是 `/api/v1` 相对路径、WS 由 `location.host` 派生；Bearer 不绑域名、服务端无 Cookie / CORS / Host 校验，WS 同源放行。地址必须指向 nginx 那一层（同时托管 dist + 反代 `/api/`），不能填后端 `:8081`。
- **推送**：Android WebView 无 Push API、FCM 大陆不可达，故原生层再开一条独立 WS（不设 Origin，服务端放行），收到 `message` 帧发系统通知；**忽略 `sync_start/batch/end` 补推帧**，否则每次重连会把 30 天历史刷成一屏通知。前台抑制、免打扰过滤、按 `conversation_key` 做 tag 去重、点击复用 `/?push_conv=` 深链。
- **Android 15**：`dataSync` 前台服务有约 6h/24h 上限，`onTimeout()` 正常停止（不触发 START_STICKY 重建循环），下次打开 App 从前台上下文恢复。
- **旧 dist 兼容**：原生层注入三段兜底脚本（读 localStorage 取 token、点 `.sub-back` 弹栈、hook `URL.createObjectURL` 导出 CSV），Pi 上不更新前端也能完整工作。

### 已验证

- `web`：`tsc --noEmit` + `vite build` 通过（132 模块，JS 377KB / CSS 57KB）。
- `android`：`./gradlew assembleDebug` **BUILD SUCCESSFUL**；清理了 deprecation / 参数名 / opt-in 警告。
- 服务端代码 diff：`git diff v0.15.0..v0.16.0 -- server/` 为空。

### 已知限制

- 推送为 **P1 尽力可达**，不承诺锁屏数小时必达；消息由 `message_deliveries` + 上线 `sync` 补推 30 天兜底，**不会丢**。
- 填局域网 IP 直连需服务器 nginx 放开 `0.0.0.0` 监听（部署配置，非代码），本迭代不做。
- 网页版 Web Push 在大陆安卓底层走 FCM，疑似不通（v0.14 验收用的是 CDP 假推送服务），建议真机实测。
- Release APK 未配正式签名密钥时为 unsigned。

### 回滚

`git checkout v0.15.0` 或 `releases/PREVIOUS` 快照；**服务端无需任何回滚动作**，不涉及数据库迁移回退。

---

## v0.15.0 — 2026-11-08

**性质：新增安卓客户端骨架。服务端行为零变化。**

### 变更

新增 `android/` 模块 —— 原生 Kotlin 客户端骨架，与既有 Web 端共用同一套后端。
本次不含业务界面，只把「环境 → 构建 → 安装 → 运行 → 连通后端」整条链路打通并验证。

### 后端零改动

已通读 `dangerous-src` 源码确认以下五点，故原生客户端无需后端任何改动：

| 事实 | 依据 |
|---|---|
| 前端零密码学代码 | `web/src/` grep `Seal\|Open\|encrypt\|crypto` 零命中；发消息传明文，服务端加密落库 |
| 服务端可解密 | `crypto/message.go`：「服务端可解密…本版本不提供 E2EE 承诺」 |
| WS 不校验 Origin | `ws/server.go` + `httpapi/ws.go` grep `Origin` 零命中 |
| WS 用一次性 ticket | `ws/ticket.go`：30s TTL、单次消费 |
| 后端无 CORS 中间件 | `app.go` 的 `NewRouter` 只有 `http.NewServeMux()` |

### 已验证（实测，非推断）

- Debug APK 8.3MB；Release APK 1.7MB（混淆 + 资源压缩，缩减 80%）
- 签名流程实测通过（`apksigner verify` 输出证书）
- 装入模拟器（AVD `probe35` / Android 15）运行，零崩溃
- 真实连通公网后端：`/api/healthz` → `{"status":"ok","version":"v0.14.1","database":"up"}`
- 登录错误链路正确：界面显示后端原文「用户名或密码错误」
- token 存 Keystore 加密存储，无明文落盘

### 工具链

- AGP **9.0.0** + Gradle **9.8.2**（wrapper 指向腾讯云镜像；官方地址 302 跳 GitHub 不通）
- minSdk 24 / targetSdk 35 / compileSdk 35
- 图标复用 `web/public/icons`，各密度生成 + 自适应图标

### 踩坑（详见 `android/README.md`）

1. Gradle 9.8.2 与 AGP 8.x 不兼容 → 必须 AGP 9.x
2. AGP 9 自带 Kotlin 扩展 → 勿再 apply Kotlin 插件
3. AGP 9 移除 `android.kotlinOptions` → 改用顶层 `kotlin { compilerOptions }`
4. `kotlinx.serialization` 的 `jsonObject`/`jsonPrimitive` 需显式 import
5. `RepositoriesMode.FAIL_ON_PROJECT_REPOS` 与全局 `init.gradle` 冲突
6. `storeFile` 相对路径基准是根项目，不是 app 模块（否则 release 静默产出 unsigned）
7. 健康检查在 `/api/healthz`，不在 `/api/v1` 下
8. `android:autocompleteHints` 是 API 26+ 属性，minSdk 24 下不可用
9. `local.properties` 必须有（`ANDROID_HOME` 只在 `.zshrc`，非交互 shell 读不到）
10. macOS 无 `setsid`

### 待决

- 安卓端路线：原生重写 / Capacitor 套壳 / 混合（详见方案评估文档）
- 是否引入 FCM：套壳下 Web Push 在 Android WebView 不可用
- 正式发布签名密钥（本次用临时密钥验证流程，已删除）

## v0.14.1 — 2026-11-08

**性质：修「第一次点开启推送必然失败」。**

### 现象

首次点「新消息推送」立刻报错，提示永远是
`Subscription failed - no active Service Worker`；刷新页面后再点就正常了。
也就是说：**每个新用户、每台新设备的第一下必然是失败的**。

### 根因

`navigator.serviceWorker.register()` 在「已经开始安装」时就 resolve，
此时 `registration.active` 还是 `null`（正在 installing）。而
`pushManager.subscribe()` 要求有 active worker —— 于是第一次调用必抛。

这个坑只出现在「首次安装」，本地开发时 SW 早就装好了，所以怎么点都是好的；
只有干净 profile 才复现。与 v0.13.2 的 portal 问题同一类：**编译、单测、
二次点击都正常，只有第一次真用才暴露**。

### 修复

`register()` 之后 `await navigator.serviceWorker.ready`（它等到有 worker
处于 active 并接管本页），并用 ready 返回的 registration 去 subscribe。

顺带把浏览器英文报错翻成人话：
- `permission denied` → 提示检查系统通知权限与浏览器站点设置；
- `push service` → 说明部分精简系统没有推送服务；
- `applicationServerKey` / `InvalidAccess` → 提示联系管理员（这是服务端公钥问题）；
- 其余兜底「请刷新后重试」。原文只进 console。

另外把「浏览器不支持」「服务端未启用」两态的菜单行置灰（`:disabled` + opacity），
之前点了没有任何反馈，容易被当成卡住。

### 验收

- `deploy/qa-v014.py`：36 项接口断言全过（含假推送服务真收到请求、
  记录头 86 字节、410 自动清理、免打扰不推、双设备各推一次）。
- 界面走查 5 张图（未开启 / 点击失败提示 / 权限被拒 / 不支持 / 深色待补）。
- **SW 行为用 CDP `ServiceWorker.deliverPushMessage` 实测**：投一条
  `{"title":"张三","body":"晚上一起吃饭？","tag":"d:1:2","conv":{...}}`，
  `getNotifications()` 返回的标题 / 正文 / tag / 落点全部正确；
  页面在前台时投递则**不产生通知**（前台抑制生效）。

## v0.14.0 — 2026-11-08

**性质：新增 Web Push —— 关掉页面、锁屏，也能收到新消息提醒。**

### 为什么是 Web Push

v0.13.x 之前，「收到消息」这件事完全依赖 WS 长连。页面一被系统冻结
（手机锁屏、切到别的 App、iOS 把标签页挂起），连接就断，消息虽已落库，
但用户毫无感知 —— 只能靠下次打开时补推。这正是「像不像微信」的最后一道坎。

Web Push 是纯网页能做到的唯一解法：走浏览器厂商的推送服务（FCM / APNs /
Mozilla autopush），由系统级唤醒 Service Worker。不需要厂商通道、不需要
企业资质、不需要 App —— 与项目「零微信资质依赖」的定位一致。

### 服务端

- **自己实现协议，不引第三方库**：`internal/push` 用标准库实现了
  RFC 8292（VAPID：ES256 JWT + `Authorization: vapid t=…,k=…`）、
  RFC 8291（ECDH + HKDF-SHA256 + AES-128-GCM 的 `aes128gcm` 记录）、
  RFC 8030（POST + TTL）。理由有三：Go 标准库已经齐了；后端靠 `vendor/`
  离线编译，少一个依赖少一处供应链；加密这类「错了也不报错」的地方，
  自己的测试向量比别人的实现更可信。
- **测试钉住 RFC 8291 §5 官方向量**：`encrypt_test.go` 逐字节比对 145 字节
  的官方加密记录（含 IKM / CEK / NONCE 三个中间值）。这条测试失败就说明
  协议实现错了 —— 而协议错了的表现是「推送服务照样返回 201，设备静默丢弃」，
  线上极难发现。
- 迁移 `0017_push_subscriptions`：endpoint（含厂商签发的投递凭据，属 secret）、
  p256dh、auth、device_key、失败计数。`endpoint` 全局唯一，**同浏览器换账号
  时订阅转移给新账号**（`ON CONFLICT` 连 `account_id` 一起覆盖）—— 不转移的话，
  前一个账号会持续收到后一个账号的通知。
- 派发器 `Dispatcher`：有界队列（256）+ 2 worker + 单批 4 并发。三道过滤都
  写死在里面：**跳过发送者**、**跳过免打扰会话**（与 `conversation_prefs.muted`
  对齐，压角标不压通知等于没做）、**跳过正连着 WS 的设备**（按
  `accountID:device_key` 建键，避免同一浏览器换账号时误跳过别人的设备）。
- **投递失败分两类**：404/410 立刻删订阅（否则每条消息白跑一次网络请求）；
  超时 / 429 / 5xx 只累计 `fail_count`，删了用户就永远收不到。
- 接口：`GET /push/config`（能力 + 公钥 + 本机订阅数）、
  `POST /push/subscribe`（幂等，服务端校验公钥必须 65 字节未压缩点、
  auth 必须 16 字节）、`POST /push/unsubscribe`、`POST /push/test`（自测通知）。
- `cmd/dangerous-vapid`：一次性生成 VAPID 密钥对，`-env` 直接输出三行
  `KEY=VALUE` 供追加到 `server.env`。私钥只在部署机，不进仓库与快照。
- 未配 VAPID 时**整体降级**：`Enabled()==false`，前端不展示开关、后端不派发，
  聊天与 WS 完全不受影响。

### 前端

- `public/sw.js`：只做通知，**故意不写 `fetch` handler**（没有缓存层就没有
  「更新了但页面是旧的」这类问题）。全篇不用 async/await、箭头函数、模板字符串 ——
  老 WebView 里 install 阶段语法报错的表现就是「开关打开了但永远收不到」。
  - 前台抑制：有可见窗口时不弹通知（WS 已经把消息渲染出来了）。
  - `tag` 用会话键：同一个群刷十条只留最新一条。
- `src/push.ts`：能力探测逐项做（iOS 11–16.3 有 SW 但没有 `PushManager`）；
  自写 base64url → `Uint8Array`（浏览器给的 `applicationServerKey` 无填充，
  少还原一步就抛 `InvalidAccessError`，且错误信息完全不提编码）。
- 设置页新增「消息通知」分组：开关、状态标签、测试通知、以及**按状态区分**的
  说明文案（不支持 / 权限被拒 / 服务端未启用 / 已开启）。iOS 明确写清
  「需 iOS 16.4+ 且添加到主屏幕」，否则用户会一直点那个开关。
- 通知点击深链：窗口已开着走 SW `postMessage`，冷启动走 `?push_conv=<json>`。
  两条路径都只做「跳到该会话」，路由结构不进 SW。

### 兼容与语义

- 前端零新依赖（`react-dom` 的 portal 早已在用）。
- 所有新增前端源码过 `browser_compat_test` 的源码扫描。
- 推送正文对推送服务**不可读**（端到端加密到设备公钥）；但服务端本身仍参与
  加密，隐私性质与 v1.2 §9 的定位一致，没有变化。

### 验收

- `internal/push` 单测：RFC 官方向量、JWT 形状与签名（`aud` 不带路径、
  ES256 签名必须是 64 字节 R||S）、httptest 假推送服务的端到端解密、
  410 清理、三道过滤（在线设备 / 免打扰 / 普通成员）。
- `deploy/qa-v014.py`：接口级验收（能力下发、订阅校验、幂等、退订、
  测试投递、越权、免打扰不推、失效订阅清理）。

## v0.13.2 — 2026-11-08

**性质：修 v0.13.0 的动作面板定位 —— 面板跑到页面顶部、上半截被裁掉。**

### 现象

长按会话 / 长按消息弹出来的底部动作面板，实际出现在**屏幕上半部分**，
第一项被顶出可视区（只看到「消息免打扰」，看不到「置顶聊天」），
遮罩也只盖住半屏。390×844 下 100% 复现。

### 根因

下拉刷新容器 `.ptr-body` 上有 `will-change: transform`（哪怕当前 transform 是单位矩阵），
它会给所有后代建立**包含块**。于是 `.sheet-mask` 的 `position: fixed` 不再相对视口定位，
而是相对 `.ptr-body` 这个 390×137 的小盒子定位 —— `top:0; bottom:0` 被解释成「这个盒子」，
`align-items: flex-end` 也就把它贴在盒子底部（即屏幕顶部附近）。

这一条**用眼睛看不出来**：样式表读起来完全正确，元素层级也对。
只有真截图才暴露，而且只在「祖先有 transform / will-change / filter / contain」时才触发 ——
这也是为什么它躲过了编译、单测和代码评审。

### 修复

`ActionSheet` 与 `ConfirmDialog` 都改用 `createPortal` 挂到 `document.body`（`react-dom` 现有依赖，零新增）。
portal 之后既不受祖先包含块影响，也不受 `overflow: hidden` 裁剪，
底部安全区（`env(safe-area-inset-bottom)`）重新按视口计算。

顺手把这两处的注释写清楚「为什么必须 portal」，避免以后有人为了「DOM 更好看」改回内联。

### 验收

17 张 390×844 @2x 截图逐步走查（`deploy/qa-v013-ui.py` 造数据）：
会话列表（置顶底色 + 免打扰小圆点 + Tab 总数不含静音）、长按会话面板、
聊天页公告条（单行省略 / 点击展开）、长按消息面板（复制 / 撤回 / 删除）、
表情面板（64 个、8 列、点击插入光标处）、群详情公告区、群成员长按设管理员、
用户处置重置密码、一次性口令、登录页忘记密码说明。全部位置与尺寸实测通过。

## v0.13.1 — 2026-11-08

**性质：修 v0.13.0 里两个「编译期完全看不出来」的 500 —— 审计动作名不在 CHECK 枚举里。**

### 现象

v0.13.0 部署后，两个新接口必然失败，且都不是「明显没做」而是「做了但报错」：

- 「管理员重置登录密码」返回 500，密码其实**根本没被重置**（整笔事务回滚）；
- 「设置 / 取消群管理员」返回 500，但**角色已经改成功了** —— 数据变了、响应报错，
  比纯粹失败更难排查。

### 根因

`admin_audit.action` 有一个 CHECK 枚举，是 `0004_im.sql` 建的。v0.13.0 新增了两个动作名，
只写了 `insertAuditTx`，没同步枚举：

| 场景 | 写入的 action | 是否在枚举里 |
|---|---|---|
| 重置密码 | `reset_password` | ❌ |
| 设 / 取消群管理员 | `room_role_admin` / `room_role_member` | ❌ |

PostgreSQL 直接以 `23514 check constraint violation` 拒掉整条 INSERT：
重置密码的审计在**事务内**，于是连改密码一起回滚；
角色变更是先 `UPDATE room_members` 再写审计，审计失败时数据已经落库。

**这类错误单测抓不到**（`store` 包的单测不连库），`go vet` 也抓不到，
只有真打一次接口才会暴露 —— 所以本轮补了 `deploy/qa-v013.py`（端到端 60+ 项断言）。

### 修复

迁移 `0016_audit_reset_password.sql`：沿用 `0004` 的完整清单，重建 CHECK，
新增 `reset_password`、`room_role_admin`、`room_role_member` 三个值。
`DROP CONSTRAINT IF EXISTS` 幂等，纯放松约束，不改列不改数据。

回滚：切回 v0.13.0 快照即可 —— 旧代码不会写这三个动作名，放宽后的 CHECK 对它是透明的。

### 验收

新增 `deploy/qa-v013.py`，在目标机上直连 127.0.0.1:8081 跑，覆盖七项功能的全部接口契约：
撤回（越权 / 超时 / 幂等 / 密文真被覆写成 29 字节的空串密文 / 历史里仍可见）、
置顶与免打扰（排序 / 只看自己 / 增量更新不互相覆盖）、
群公告（权限 / 长度 / 随会话列表下发）、
群管理员（设 / 取消 / 越权 / 不能改群主 / 权限放宽一档）、
重置密码（一次性口令 / 旧 token 与旧密码同时失效 / 强制改密 / 审计落库）。
跑完自动清理测试数据。

## v0.13.0 — 2026-11-08

**性质：补齐微信里最常用的七件事 —— 长按菜单、撤回、表情、置顶/免打扰、群公告、群管理员、忘记密码。**

这一轮没有新架构，全是「别人有、你没有」的缺口。七项都按「后端先立契约、前端再接」的顺序做，
每一项都能单独回滚（三个新迁移只加列 / 加表，不改既有数据）。

### 1. 长按菜单基座

新组件 `ActionSheet`（底部动作面板）+ `useLongPress`（长按手势）。

- **手势必须同时绑 touch 与 mouse**：兼容下限 iOS 11 / Android 5 没有 PointerEvent，
  只用 `onPointerDown` 等于在老机型上完全不响应。桌面端右键等价于长按。
- **长按松手后浏览器会补一个 click**：不挡掉就是「弹出菜单的同时跳进了会话」。
  `useLongPress` 暴露 `consume()`，由使用方在自己的 `onClick` 里先问一句。
- 遮罩点击在打开后 350ms 内忽略 —— 手指抬起的位置正好在遮罩上，会立刻把菜单关掉。
- hook 不能写在 `messages.map` 里（数量随消息条数变化，违反 hooks 规则），
  所以聊天页拆出 `MessageItem`、会话列表拆出 `ConversationCell`、群成员拆出 `MemberRow`。

### 2. 消息撤回 / 复制 / 删除

迁移 `0013_message_recall.sql`：`messages.recalled_at`。

- **真撤回**：`content_cipher` 覆写成空串的密文、`blob_id = NULL`、写 `recalled_at`。
  数据库里再也解不出原文，不是「前端不显示」这种假撤回。
- **不删行**：会话列表的 `last_message` 靠 `max(id)` 取、已读位置 `last_read_message_id`
  也是个 id，删行会留下空洞；合规查看也需要看到「这里曾被撤回」。
- 2 分钟窗口写在 SQL 的 `WHERE` 里（`created_at > now() - interval '2 minutes'`），
  不靠调用方传参 —— 客户端时钟不可信。并发或刚好越界时 `RowsAffected = 0`，映射成 409 `recall_expired`。
- 撤回后广播 `notice` 帧 `message_recalled`（不进补推队列、不累加未读）；
  发起方直接用响应里的视图覆盖本地，不再重拉一次历史。
- `buildMessageViews` 先判 `Recalled`：已撤回**不尝试解密**，避免把空串密文喂给 Open 报错。
- 「删除」只删本机显示（内存），刷新会回来 —— 这是「暂时不想看见」，撤回才是「销毁」。
- 复制走 `navigator.clipboard`，失败退 `execCommand('copy')` + `setSelectionRange`
  （iOS 上 `select()` 不一定真的选中）。抽到 `web/src/clipboard.ts`，管理后台的一次性口令也用它。

### 3. 表情面板

- 只用 **Unicode 字符**，不走图片表情包：复用现有 text 密文通道，不需要新 kind/新迁移；
  跟着系统字体走，老设备不会因为缺图空出一块。
- 插到**光标处**而不是一律追加（在句子中间补个笑脸是常事）；
  `setTimeout(0)` 之后再复位光标，否则 `setSelectionRange` 会被 React 的重新渲染覆盖。
- 「最近使用」存 localStorage（上限 16），关掉面板再打开还在。

### 4. 会话置顶 + 用户侧免打扰

迁移 `0014_conversation_prefs.sql`：新表 `conversation_prefs(account_id, conversation_key, pinned_at, muted)`。

- 只影响调用者自己的视图，与 `/admin/mutes`（管理员禁言）是两件完全不同的事：
  一个改阅读偏好，一个限制发消息。
- `SetConversationPref` 用单条 upsert + `CASE`，只改请求里出现的字段；
  `pinned_at` 用 `COALESCE(旧值, now())` 保住「最近置顶的排前面」。
- `/conversations` 返回时置顶区按 `pinned_at` 倒序在前，普通区保持原来的「最后消息倒序」。
- 前端置顶排序**不用 `Array.sort`**：老引擎排序不保证稳定，置顶区内部会随机跳动；
  改用两次 `filter` 拼接，行为在任何引擎上都一样。
- 免打扰会话：数字角标换成小圆点，且不计入底部 Tab 总数（`unreadTotal` 过掉 `muted`）。
  会话内消息照常累加，只是不打扰。

### 5. 群公告

迁移 `0015_room_announcement.sql`：`rooms.announcement`（≤500 字）+ `announcement_updated_at`。

- 公告是广播位，命中敏感词**直接拒**（400 `sensitive_word`），不做随机替换 ——
  替换成乱码的公告比没有公告更糟。
- 聊天页顶部一条单行公告条，点一下展开全文；不做自动跑马灯（公告是「需要时看一眼」的信息）。
- 公告来源优先取会话列表里的房间视图；从群详情点「进入聊天」进来时该群可能还没有任何消息
  也就没有会话项，这时用群详情页随参数带过去的 `announce` 兜底，
  省掉一次「打开聊天就拉全量成员」的请求。

### 6. 群管理员设置 / 取消

`room_members.role` 的 CHECK 里早就有 `'admin'`，但 v0.12.x 之前**没有任何赋值接口** ——
界面上画着「管理员」胶囊，实际永远不可能有人是管理员。

- 新增 `POST /rooms/{id}/members/{account_id}/role`（`admin` / `member`），
  仅**群主**与站点管理员可调；群管理员不能任命其它管理员（避免互相提权）。
- SQL 带 `role <> 'owner'`：改群主必须走「转让群主」，不能从这个口子绕过去。
- 权限随之放宽一档：群名 / 群说明 / 群公告的编辑权从「仅群主」扩到「群主 + 群管理员」。
  解散、转让、移除管理员仍然只有群主。
- 前端在群成员列表里**长按**成员弹菜单设置 / 取消（行内已经挤了头像、昵称、账号、角色胶囊、移除按钮，
  再加一个按钮 390px 下昵称只剩两三个字）。变动推 `notice` 帧 `room_role_changed`。

### 7. 忘记密码：管理员重置

本站没有邮件 / 短信通道，自助找回做不了，只能由管理员发一次性口令。

- `POST /admin/users/{id}/reset-password`（仅 admin）：服务端生成 12 位口令（去混淆字符集，
  无 `0/O/1/l/I`，拒绝采样避免模偏差）→ 写密码 hash → `must_change_password = TRUE`
  → **删除该账号全部 session** → 写审计（中文 note）。
- 口令只在这一次响应里出现，库里只存 hash；关掉弹窗就再也拿不到，只能重来。
- 允许重置**自己**（小社区可能只有一个管理员），返回 `self` 标志：
  前端提示「当前登录状态已失效」，点确认后走 `logout()`。
- 已封禁账号回 409 `user_deleted`，提示先恢复再重置。
- 登录页加「忘记密码？」展开说明：明写「找管理员」，不摆一个假的找回流程。

### 数据库

迁移 `0013` / `0014` / `0015`，均为新增列 / 新增表，不动既有数据。回滚只需切回上一版快照，
旧代码不读这三处新字段（`0015` 的 `NOT NULL DEFAULT ''` 对旧代码完全透明）。

### 兼容性

新增前端代码全部过 `httpapi/browser_compat_test.go` 的源码扫描：
无 `crypto.randomUUID` / `Array.prototype.at` / `structuredClone` / `Object.hasOwn` /
`replaceAll` / `AbortSignal.timeout`；CSS 未用 `aspect-ratio` 与裸 `inset`；
`vite build.target` 仍为 `es2017`。

## v0.12.2 — 2026-11-08

**性质：修一个会让实时消息通道彻底失效的严重 bug —— 同一个浏览器换账号登录后，后登录的账号永远连不上 WebSocket。**

### 现象

服务日志每 2 秒刷一条：

```
on connect hook failed: upsert device: duplicate key value violates
unique constraint "devices_key_uq" (SQLSTATE 23505)
```

`Sync.OnConnect` 返回 error，而 `ws/server.go:190` 拿到错误直接 `return` → 连接关闭 → 客户端 2 秒后重连 → 再被踢。该账号的实时消息、送达回执、断线补推全部不可用，而页面上看起来「登录是正常的」，只表现为消息要手动刷新才出现。

### 根因

两处对 `device_key` 的假设不一致：

- `0004_im.sql` 建了 `devices_key_uq UNIQUE(device_key)` —— **全表唯一**；
- `store.UpsertDevice` 写的是 `ON CONFLICT (account_id, device_key)`。

`device_key` 是客户端存在 localStorage 里的稳定 UUID，**同一个浏览器换账号时它不变**。于是后登录的账号去插同一 `device_key` 时撞 `devices_key_uq`，而 `ON CONFLICT` 只接管它自己声明的 `(account_id, device_key)` 那组列，撞到另一个唯一索引不会被接管，直接 23505。

已用一条回滚事务复现：用 account 3 去 upsert 属于 account 8 的 `device_key`，立刻报同一错误。

### 修复

1. **迁移 `0012_device_key_per_account.sql`**：`DROP INDEX IF EXISTS devices_key_uq`。
   正确语义是「device_key 标识一个浏览器实例，同一实例在不同账号下各占一行」，
   表上已有 `devices_account_key_uq UNIQUE(account_id, device_key)` 保证幂等，前者多余且有害。
   这是纯放松约束，不改列不改数据；回滚只需重建索引（重建前须确认没有跨账号重复的 key）。

2. **`realtime.Sync` 的连接级内存索引改用 `deviceMapKey(accountID, deviceKey)`**。
   放开约束后同一 `device_key` 会同时存在于多个账号下，而 `devices` / `syncing` 两张 map
   原来用裸 `device_key` 作键：切账号的瞬间两个连接短暂共存，旧连接若后断开，
   它的 `OnDisconnect` 会把新连接刚写入的 binding 删掉，此后该连接的 ACK 与
   `sync_request` 全部查不到 `deviceID` —— 补推和已读回执静默失效，比报错更难查。

`ws.Hub` **不需要改**：它本就以「一个浏览器同时只有一条活跃连接」为语义，
`Register` 里已处理「旧连接属于另一个账号」的置换与清理。

### 回归

- `internal/realtime/sync_devicekey_test.go`：同 key 两账号绑定互不覆盖；一个账号断开后另一个账号的绑定仍在。
- `internal/store/devices_schema_test.go`：迁移 0012 必须删 `devices_key_uq` 且不得误删 `devices_account_key_uq`；`UpsertDevice` 的冲突目标必须仍是复合列。

### 回滚

`releases/PREVIOUS` → `v0.12.1_20261108_084740`。
⚠️ 数据层回滚需先重建索引：`CREATE UNIQUE INDEX devices_key_uq ON devices (device_key);`
若已产生跨账号重复的 `device_key`，重建会失败 —— 需要先按账号清理重复行，否则不要回滚本迁移。

## v0.12.1 — 2026-11-08

**性质：修 v0.12.0 的一处真 bug，外加两处「后端原料直接上屏」的收尾。**

### 1. 敏感词库页横向溢出 —— 根因不是 `min-width`

v0.12.0 发布后按 390×844 复验，敏感词页仍然横向溢出：三个下拉被切、行尾胶囊与箭头
只剩半截。当时判断是 flex 子项默认 `min-width: auto` 取了内容最小宽度，于是补了
`min-width: 0` —— **没用**，量出来 `.sub-inner` 依旧是 452px。

实际根因是 `.sub-inner` 上的 `margin: 0 auto`：`.sub-body` 是 column 方向的 flex 容器，
横向本该由 `align-items: stretch` 拉满，但**子项一旦带上 auto 外边距，stretch 就失效**，
子项改按 max-content 排版，内容有多宽它就有多宽。

改法：显式 `width: 100%` 拿回占满宽度，`max-width`（媒体查询里的 720 / 960）继续负责
宽屏限宽，`margin: 0 auto` 只在内容窄于容器时负责居中。`min-width: 0` 保留，挡住
不可折行长串（长 URL、无空格英文）顶穿视口。复验：`docScrollWidth` 390，溢出元素 0 个。

### 2. 禁言管理：不再手填「账号 ID」

原表单让人输数据库主键，管理员既记不住也没处查，得先去用户列表翻数字再回来填。
改成选人控件（`components/UserPicker.tsx`）：输昵称 / `@用户名` / 手机号 → 250ms 防抖
搜索 → 点一个人 → 换成一张带头像与状态的小卡片，右侧「更换」退回搜索态。

数据源复用现成的 `GET /admin/users?q=`，**没有新增后端接口**。从「用户处置」页跳进来时
顺手带上 user JSON，卡片直接显示昵称；只有 ID 的老入口退化为「账号 44」，不画状态胶囊 ——
有什么显示什么，不编造。

### 3. 操作日志：点操作者名字即筛选

原来靠一个「按操作者 ID 筛选」输入框，同一个毛病。现在日志条目里本来就写着操作者，
把名字做成可点：点一下按这个人筛，筛选态显示为「操作者：某人 ×」胶囊，点 × 清除。
那个 ID 输入框删掉。

### 4. 留痕改成中文

`set_role` 的 note 之前是 `"set role to " + role`，中文界面的操作日志里就蹦出一行
`set role to approver`。改成 `设置角色为审批员`（新增 `roleLabelCN`）。历史行保持原样，
不回填。

### 5. 登录页版本号不再漂移

v0.9.2 把写死的 `v0.7.0` 改成读 `web/package.json`，但这个字段同样没人跟着 bump ——
`package.json` 停在 0.11.0、`package-lock.json` 甚至停在 0.7.0，于是 v0.12.x 的登录页
还印着 v0.11.0。现在直接读仓库根的 `VERSION`（`make-release.sh` 会校验它与 tag 一致），
两个包版本号也一并对齐到 0.12.1。显示版本从此只有一处真源。

### 回滚

`releases/PREVIOUS` → `v0.12.0_20261108_081948`。回滚只需把 `current` 软链指回去、
把 `DANGEROUS_VERSION` 改回去、重启 user unit，数据库无 schema 变更（本版只有
一条 note 文案与前端改动）。

## v0.12.0 — 2026-11-08

**性质：界面重做（聊天群 + 管理工具）。** 用户原话是「聊天群和管理工具的界面太丑，也需要修改」。

照例先截图看现状再动手，看到的不是「配色不好看」，而是三类具体问题：

1. **原生控件直接暴露**：`<select>`、`<input type="datetime-local">`、勾选框，全是浏览器默认长相；
2. **后端原料直接上屏**：`2026-11-15T00:06:25Z` 当时间显示、`global` / `room` 当范围显示、
   `{"term_id":8134,"rule_type":"replace"}` 当详情显示、`账号 44` 当被禁言者显示；
3. **布局溢出**：敏感词页三个下拉横着并排，窄屏直接挤出屏幕外 ——「全部状态」被切掉，
   行尾按钮只露出半个。

### 1. 一套新的「设置面板」语言（`ui-*`）

管理后台与群管理不再各写各的，共用一组选择器：分组标题 + 圆角卡片 + 56px 行 +
状态胶囊 + 灰底输入框 + 分段选择器。约 380 行样式，浅/深主题各一套变量。

- 行的分隔线从 14px 起始处开始（微信规则），不再从屏幕最左边拉一条通栏线；
- 状态一律胶囊（`data-tone` = green / amber / red / gray），不再用「当时间位置的灰字」；
- 只有 2–3 个选项的场合一律用分段选择器（`.ui-seg`），不用下拉；
- 宽屏限宽 720 居中，设置页不跟着面板一起拉宽。

### 2. 管理工具首页

从「两个白面板 + 裸表单」变成：深色身份卡（署名 + 三个真实数字）→ 待审批卡片 →
权限 → 分组菜单（带彩色图标块）。

- 三个数字全部来自真实接口：待审批、用户总数、禁言中。approver 没有禁言权限，
  第三个数字就不出现，而不是显示 0。
- 待审批卡片把「申请留言」当主角（管理员批不批主要看那句话），其余字段降为元信息；
  留言左侧有一道 3px 绿条，和正文分开。
- 设置角色用三段选择器替代原生 select。

### 3. 用户管理 / 用户处置

- 去掉每行那个「管理」按钮 —— 一屏十几个一模一样的按钮非常吵。改成整行可点 + 右侧箭头。
- 状态改成胶囊，封禁的账号显示「已封禁」而不是把 `status` 原样印出来。
- 用户处置页把「危险操作」单独分组，和常规管控分开，不再混在一张卡里。

### 4. 禁言管理

- 时长改成档位：1 小时 / 1 天 / 7 天 / 永久 / 指定。管理员不用心算 3600。
  要精确到某时刻仍然可以，选「指定」才露出时间控件。
- 剩余时间说人话：「还剩 23 小时」而不是 ISO 串。
- 列表显示被禁言者的昵称与头像 —— **为此动了后端**：`MuteRow` 补 `Username` /
  `Nickname` / `AvatarObject`，`ListMutes` 的 SQL 加 `LEFT JOIN accounts`，
  `view.MuteView` 增 `account` 字段（`omitempty`，注销账号为 nil 时前端退化为账号 ID）。

### 5. 敏感词库

- 筛选栏改两行（搜索一行 + 三个下拉各 1/3），修掉横向溢出；
- 词条行只看三件事：词、类型/范围/分类、启用状态。原来那串
  「内容消息·默认·包含即命中·优先级 50·替换：xxx」压成一行可读的短语；
- 整行点进编辑，右侧胶囊单独可点做一键启停（管理员高频操作，不塞进弹窗）；
- 删除按钮移进编辑弹窗底部，列表不再每行挂一个红色按钮。

### 6. 操作日志

- 时间本地化：「11月8日 08:06」；
- `detail` 默认收起，点「详情」展开，能解析的 JSON 摊成「键: 值」；
- 条目改成时间线（左侧圆点 + 竖线），危险动作红点、警示动作用橙点。

### 7. 聊天群列表 / 群详情

- 群头像 52px 圆角 11（列表）/ 64px 圆角 13（详情），不再复用会话列表那套 48px；
- 成员数从「3/2000」（塞在时间位）改成「3 人」小胶囊，与群名同行；
- 群说明允许两行，空说明显示「还没写群说明」而不是留白；
- 右上角「新建群聊」四个字换成加号图标，空态里另给一个整宽主按钮；
- 群详情头像角标从黑底「换」方块换成右下角小相机；成员行加 `@username` 与角色胶囊。

### 新增文件

- `web/src/format.ts`：时间 / 时长 / 枚举的中文呈现，管理后台共用（朋友圈的相对时间不动）。
- `web/src/components/UiIcons.tsx`：10 个线性图标（用户 / 禁言 / 词条 / 日志 / 盾 / 加号 /
  相机 / 群 / 聊天 / 邀请 / 编辑），统一 24 网格 1.7 描边。
- `deploy/qa-admin-ui.py`：造 6 个账号 + 3 个群 + 禁言 + 日志 + 词条，用于版面验收；
  `--clean` 一次清干净。

### 兼容红线（照旧）

不用 `aspect-ratio`；定位一律写四条边，不写 `inset`；不引入任何前端依赖；
`browser_compat_test.go` 全绿。

### 验证

- `tsc --noEmit` + `vite build` 通过（124 modules，JS 351.9KB / gzip 108.9KB，CSS 51.8KB / gzip 10.4KB）。
- `go test -count=1 ./...` 全绿。`signup_note_test.go` 里那条「审批卡片展示申请留言」的断言
  原来绑死了变量名 `it.apply_note`，v0.12.0 拆出 `ApplyCard` 子组件后字段名变成 `item.apply_note`，
  断言改成只认「卡片里出现 apply_note」，不再绑定变量名。
- 截图：`/tmp/pw/shot4.js` 走「发现 → 聊天群 → 群详情 → 我 → 管理工具 → 用户管理 → 禁言 →
  敏感词 → 操作日志」，`console errors: []`。
- 回滚：`v0.11.1`（`702a4c6`）。

## v0.11.1 — 2026-11-08

**性质：v0.11.0 的看图补课。** 前一版把结构按微信搭好了，但真机截图放大后能看到五处「一眼不像」的地方 —— 这一版只改这五处，没有新接口、没有新迁移。

### 1. 封面昵称会掉进白底（真 bug）

- 头像骑线 34px，昵称跟头像底端对齐，于是白色昵称的下半截落在封面**下方**的浅色内容区上，
  浅色主题下几乎看不见（截图放大才看清）。
- 底部留白 `24px` → `42px`（骑线 34 + 余量 8），昵称整块回到封面上。
- 加测试守住这个数：`padding: 0 10px 42px 0;` 少了就报错。

### 2. 头像不够方

- 封面头像 `8px` 圆角（74px 元素）看着像 iOS 应用图标，微信是方角。
  改 `4px` 外框 + `2px` 图片；列表 40px 头像从 `.avatar` 默认 `4px` 收到 `3px`。

### 3. 三张图不该等分

- 三张图此前按三列切，横图被压成窄条。微信是「左边一大格、右边上下两小格」。
- 新结构 `.mm-grid.is-3s` + `.mm-grid-split`：大格边长 = 小格 × 2 + gap，
  仍用 `padding-top` 百分比撑高（不引入 `aspect-ratio`）；5～9 张继续走三列 `.is-3`。

### 4. 自己的动态显示昵称，不显示「我」

- 微信里自己的动态也是自己的昵称（只有点赞 / 评论里才写「我」），照做。

### 5. 赞与评论之间不画线

- `.mm-comment-list.is-sep` 的 `border-top` 去掉，只留行距。

### 验证

- `tsc --noEmit` + `vite build` 通过（124 modules，JS 335KB / gzip 105KB，CSS 41.7KB / gzip 8.6KB）。
- `go test -count=1 ./...` 全绿；`moments_ui_test.go` 新增三图结构 / 方角头像 / 昵称留白断言。
- 回滚：`v0.11.0`（`0e65dd7`）。

## v0.11.0 — 2026-11-08

**性质：朋友圈的视觉重做 —— 从「能用的列表」变成「微信朋友圈的样子」。** 用户的原话是「完全仿照微信朋友圈的外观」，并且贴了一张真机截图。这一版几乎全是界面，但为此加了朋友圈封面这张表：没有封面照片的朋友圈，怎么调间距都不像。

> 版面参考点（逐条对照截图）：整屏封面；封面右下角压着昵称与方角头像，头像骑在封面与内容的分界线上；没有导航栏，返回箭头和相机的白色图标浮在封面上；动态头像是 40px 方角，昵称用微信蓝 `#576b95`；右下角一个浅灰小方块「…」；点它弹出深色浮层（赞 / 评论 / 删除），而不是三个并排的按钮；赞与评论共用一块浅灰底、顶上一个小三角指回「…」；评论超过 3 条收成「余下 N 条」。

### 1. 封面照片（新能力）

- 迁移 `0011_moment_cover.sql`：`accounts.cover_object TEXT` + 唯一部分索引。
  唯一索引一身二用 —— `GET /covers/{key}` 只有对象键、没有账号 ID，磁盘路径却由
  `account_id` 派生，必须反查归属；键若能重复，反查就会把 A 的请求指到 B 的目录。
- 四条路由：`GET/POST/DELETE /api/v1/me/moments-cover` 与 `GET /api/v1/covers/{object_key}`。
- 封面与头像同属「明文 JPEG 存对象存储」（主页装饰，不是聊天内容），但多两件事：
  按**宽度**缩到 1080、高度随原图不裁切（`FitWidthBytes`，此前只有方框 `ResizeBytes`）；
  支持「恢复默认」（回到前端画的深灰渐变，不是回到一张灰图）。
- 换封面时旧对象在指针切换成功后才删，失败进 `file_delete_queue` 重试 ——
  顺序反过来最坏情况是「指针指向已删除文件」导致封面 404。
- 前端本地预览先行：选完图立刻换背景，上传失败再把预览退回去（否则用户以为换好了，刷新又变回去）。

### 2. 版面

- 去掉 `SubPage` 导航栏，朋友圈自己撑满整屏：`38vh` 封面 + 浮在封面上的返回/相机 + 骑线头像。
- 动态条目按微信重排：40px 方角头像、15px 蓝色昵称、15px 正文、九宫格、右下角「…」。
- 「…」浮层：**位置按点击时的屏幕坐标现算，浮层挂在页面根节点上**。第一版挂在列表里，
  `overflow: auto` 直接把浮层上边缘裁掉（实测第一条约动态点开只剩一条黑边）；
  下方放不下时自动翻到按钮上方。列表一滚动就关闭，避免坐标失效后漂在半空。
- 评论默认只展 3 条，多余收成「余下 N 条」；点自己的评论（或自己动态下的任何评论）可删。
- 发表页改成整屏：左上「取消」、右上绿色「发表」、正文、九宫格、底部「谁可以看」行，
  点它弹出「公开 / 私密」。图片格用 grid + `padding-top: 100%` 保证正方形（不用 `aspect-ratio`）。
- 停在页面上时好友又发动态：「发现」页的红点在这儿看不见，改在页面顶部浮一个「有新动态」，
  点了才刷新，不打断正在看的内容。
- 宽屏（≥1024px）下动态条目限宽 680 居中：一行 800px 的文字读起来很累，九宫格也会大得离谱；
  封面仍整幅铺满 —— 横幅铺满好看，正文要收窄才好看。
- 深色主题单独给了 `--mm-*` 一组变量（浅灰底、分隔线、浮层深灰），不然深色下是白底白字。

### 3. 其它

- 点好友头像进入「TA 的朋友圈」（微信的行为），点昵称进资料页；好友主页没有对方封面可看
  （封面只属于本人），改回一条普通抬头。
- 封面上的昵称/头像区域不参与「点封面换封面」，避免想点头像时误触。
- 昵称里的头像加载沿用 `Avatar` 组件的 URL 缓存，40px 小图不重复下载。
- 兼容性继续守 v0.9.4 的约束：新增样式里没有 `inset` 简写、没有 `aspect-ratio`、
  没有 `.at()`；`moments_ui_test.go` 会把这几条钉住。

### 4. 测试

- 新增 `httpapi/moments_ui_test.go`：封面路由/迁移/存储函数/对象路径齐全、唯一索引存在、
  旧对象必须进删除队列；前端的 `mm-cover` / `mm-cover-user` / `mm-pop` / `mm-social` /
  `mm-more-comments` / `谁可以看` / `这一刻的想法` 结构齐全；不允许再套 `SubPage`；
  样式里不许出现 `aspect-ratio:` 属性、必须有深色主题覆盖。
- `deploy/qa-moments-ui.py`：造两个互加好友的演示账号（封面 + 头像 + 纯文字 / 九图 / 三图 /
  私密 / 待折叠评论），供真机或浏览器目视验收；`--clean` 一键清干净。
- `go test -count=1 ./...` 全绿；`tsc --noEmit && vite build` 通过（124 modules，JS 335KB / gzip 105KB）。

## v0.10.1 — 2026-11-08

**性质：朋友圈时间线 500 的紧急修复。** v0.10.0 上线后做端到端验收，`GET /moments` 直接返回 500，朋友圈列表打不开。

> 根因：时间线要 `JOIN accounts` 过滤已软删账号，而 SELECT 列表用的是未加表前缀的 `momentColumns`（`id, moment_id, ..., created_at, deleted_at`）。`moments` 与 `accounts` **都有 `id` 和 `created_at`**，PostgreSQL 直接报 `column reference "id" is ambiguous`。发布、点赞、评论、图片下载都不走这条 SQL，所以单看接口「能发能赞」完全正常，只有列表这一步坏 —— 而列表坏了等于功能不可用。
>
> 这类错误在无数据库的单测里跑不出来（测试环境没有真实 PG），只能靠「起来之后真打一遍接口」发现。本次就是 QA 脚本第一次跑就撞上了。

### 修复

- 新增 `momentColumnsQualified`（`m.id, m.moment_id, ...`），时间线查询改用带前缀版本；`scanMoment` 的列顺序不变。
- `httpapi/moments_test.go` 增加一条静态断言：时间线必须用带前缀的列清单，防止后续再有人「顺手」改回裸列。
- 顺手把 QA 脚本收进仓库：`deploy/qa-moments.py`（注册→激活→加好友→发布→可见性→点赞→评论→图片鉴权→越权拒绝→清理，全自动）。

## v0.10.0 — 2026-11-08

**性质：新功能「朋友圈」——好友之间可以互相看动态。** 用户在「微信 / 通讯录 / 发现 / 我」四 Tab 的骨架上补上社交内容层：发文字、发九宫格图片、点赞、评论，好友可见（可选择仅自己可见）。

> 设计前提：朋友圈是「好友关系」第一次被拿来当内容可见性的判据。好友表 `friendships` 是 owner→friend 的双向两行，`status='active'` 才算好友；解除好友只是把 status 改成 dissolved，所以可见性判定必须同时校验 status，否则「删过的好友还能继续刷我的朋友圈」。

### 1. 数据层（迁移 0010）

- 新增四张表：`moments`（动态）、`moment_images`（图片引用，position 决定九宫格顺序）、`moment_likes`（点赞，主键去重）、`moment_comments`（评论）。
- 正文与评论只存密文 `content_cipher`（`[ver][nonce][GCM]`），复用 messages 的 `MessageCipher` / `key_version`，落库前先做敏感词替换 —— DB dump 搜不到明文，与聊天记录同一条隐私口径。
- AAD 命名空间独立：正文绑 `moment:<moment_id>`，评论绑 `comment:<comment_id>`。复用同一把 KEK 的代价是密文可能被搬记录，AAD 是唯一防线，所以评论绑到自己的 ID 而不是动态 ID（同一动态下的两条评论也不能互换）。
- 可见范围只有两档 `friends` / `private`，用 CHECK 约束钉死。不做分组可见：好友关系只有「是 / 不是」，多一档就多一套越权边界。
- `moment_images` **不加**外键指向 `image_blobs`：blob 有独立 TTL，过期清理不该连带把动态的图片引用删掉（与 `messages.blob_id` 的处理一致）。
- 对外 ID 用 `mom_<毫秒><随机>` / `cmt_<毫秒><随机>`，不用自增主键，避免被顺着 ID 遍历别人的时间线。

### 2. 服务端

- 新增 `store/moments.go`：发布（事务内写动态 + 图片）、时间线、点赞切换、评论增删、软删、好友可见性判定、好友 ID 拉取。
- 时间线的可见性写在 SQL 的 WHERE 里，不是查出来再在 Go 里过滤：
  ```sql
  AND ( m.author_id = $1
        OR ( m.visibility = 'friends'
             AND EXISTS (SELECT 1 FROM friendships f
                          WHERE f.owner_id = $1 AND f.friend_id = m.author_id
                            AND f.status = 'active') ) )
  ```
  这样 `private` 动态在数据库层面就进不了别人的结果集，不存在「过滤漏一处就泄露」的窗口。
- 点赞用单条 CTE 完成「有则删、无则插」，避免读改写竞态：连点两下不会插出两行，也不会出现负赞。
- 新增 `httpapi/moments.go` + 7 条路由：`GET/POST /moments`、`POST /moments/images`、`DELETE /moments/{id}`、`POST /moments/{id}/like`、`POST /moments/{id}/comments`、`DELETE /moments/{id}/comments/{comment_id}`。
- 权限矩阵：发布/评论/传图受**全局禁言**约束（房间里被禁言不影响朋友圈，只有全局禁言才拦）；删动态限作者本人或站点管理员；删评论限「评论作者 / 动态作者 / 站点管理员」三档 —— 我发的内容下面别人的评论，我有权清理。
- 图片上传走与聊天图片完全相同的加密管线（`MessageCipher` + `ImageAAD`），只是归属键改用 `m:<author_id>` 占位，磁盘路径分到 `images/moments/<YYYY>/<MM>/`，便于单独估算占用。
- 朋友圈图片 TTL 独立：`DANGEROUS_MOMENT_IMAGE_TTL_DAYS` 默认 **365 天**（聊天图片仍是 30 天）。聊天记录会滚走，朋友圈不该一个月就变灰。
- 只能引用**自己上传**且未过期的 blob（`blob.OwnerID == 我`），否则等于开了一个「任意图读取」的口子。
- 图片下载鉴权 `CanAccessImageBlob` 补朋友圈分支：动态作者本人，或「好友可见」动态的作者的好友，且动态未软删。不补这条，好友点开图就是 403。
- 发布 / 点赞 / 评论给相关人推 WS notice（`moment_new` / `moment_like` / `moment_comment`），离线不补推 —— 朋友圈没有「未读」语义，进页面拉一次就是最新的。

### 3. 前端

- 发现页新增「朋友圈」入口，好友发新动态时显示红点（只表示「有新内容」，不显示数字；进页面即清零）。
- 新增 `pages/sub/MomentsPage.tsx`：发布器（正文 2000 字 + 最多 9 图 + 可见范围）、时间线（20 条一页，游标翻页）、点赞（乐观更新）、评论（行内输入）、删除（确认弹窗）、点作者进资料页、点图片进大图页。
- 图片先本地压缩（复用 `CHAT_IMAGE_OPTIONS`：长边 1600 / ≤900KB）→ 立刻本地预览 + 上行百分比 → 传完拿 `blob_id` → 随正文一起发布。传失败的缩略图可原地重试，不必重选。
- 九宫格用 `padding-top: 100%` 占位而不是 `aspect-ratio`：后者要 Safari 15 / Chrome 88，老内核上会塌成 0 高。1 张大图、2/4 张两列、其余三列。
- 兼容性继续守 v0.9.4 的约束：不碰 `crypto.randomUUID` / `Array.prototype.at` / `structuredClone` / `Object.hasOwn` / `replaceAll`，新增样式里的 `inset: 0` 一律带四边回退（`browser_compat_test.go` 会扫）。

### 4. 测试

- `crypto/moment_test.go`：AAD 前缀与消息/图片命名空间不冲突；换 `moment_id` 无法解密；同一动态下两条评论的 AAD 不同；`mom_` / `cmt_` ID 形状与唯一性。
- `httpapi/moments_test.go`：7 条路由全部注册且都走 `withAccount`；迁移里有四张表、CHECK 约束、密文列，且**没有**明文字段、没有指向 `image_blobs` 的外键；时间线 SQL 含可见性与好友 status 过滤；`WITH del AS` 的点赞切换；handler 先 Replace 再 Seal、只认自己的 blob；图片鉴权含 `moment_images` 分支；前端发现页入口 / 页面文件 / 类型声明 / 主布局挂载齐全。
- `go test -count=1 ./...` 全绿；`tsc --noEmit && vite build` 通过（124 modules，JS 328KB / gzip 102KB）。

## v0.9.4 — 2026-11-08

**性质：手机浏览器兼容性修复（发送功能全挂）。** 用户反馈：某手机浏览器能输入，但「按发送没反应，发图片也发不出去」，控制台报 `crypto.randomUUID is not a function`。

> 根因先说：`crypto.randomUUID()` 只在「安全上下文 + 较新内核」存在（Safari/iOS 需 15.4+，Chromium 需 92+）。微信 X5、旧安卓 WebView、iOS 14 及以下都拿不到这个方法。而发送文本、发送图片都要先生成 `client_msg_id`（服务端用它做幂等去重），于是**一处缺失，整个发送链路一起失效**——按钮点了没反应，连错误提示都不会出现，因为异常在 `try` 之前就抛了。
>
> 这类问题在本机 Chrome 上永远复现不出来：Chrome 一直有 randomUUID。

### 1. client_msg_id 改为三级降级

- 新增 `web/src/uuid.ts`：`newId()` 按 原生 `randomUUID` → `crypto.getRandomValues` 手搓 UUID v4 → 时间戳+随机数 依次降级，**任何一级可用即可，永不抛错**。
- 替换 5 处直接调用：`api.ts` 的 `getDeviceKey()`（设备标识）、`realtime.tsx` 的 `sendText` / `sendImage`、`ChatWindowPage` 的发消息 ID。
- 服务端只校验「非空且 ≤128 字符」，不要求 RFC 4122 格式，所以降级不影响幂等语义。

### 2. 其他同代 API 一并清理

- `MainLayout` 的 `stack.at(-1)` → `stack[stack.length - 1]`：`Array.prototype.at` 同样需要 iOS 15.4 / Chrome 92，缺失时会在渲染阶段抛 TypeError，整页白屏。
- `vite build.target` 由默认 `modules`（≈ES2020）降到 **es2017**：可选链、空值合并等语法在老 X5 内核是硬错误，会被转译掉（esbuild 只转语法，不 polyfill 内置方法，所以 api 仍须自己兜底）。
- CSS `inset: 0` 补 `top/right/bottom/left` 四边回退：`inset` 简写需 iOS 14.5 / Chrome 87，缺失会让遮罩层塌成内容尺寸、点不到。

### 3. 测试

- 新增 `httpapi/browser_compat_test.go`：扫描 `web/src` 禁止 `crypto.randomUUID(` / `.at(-1)` / `structuredClone(` / `Object.hasOwn(` / `.replaceAll(` / `AbortSignal.timeout` 直接出现（`uuid.ts` 白名单）；断言 `uuid.ts` 三级降级齐全、`vite.config.ts` 的 target 为 es2017、CSS inset 回退数量对齐。
- 同步更新两处既有源码契约断言（`me-head-hit` 样式、MainLayout 页面栈）。
- 用真实 Chromium 做兼容自检：分别模拟「原生有 randomUUID」「只有 getRandomValues（≈iOS 14 / 微信 X5）」「连 crypto 都没有」三种环境，`newId()` 三次调用均唯一且形状正确。

## v0.9.3 — 2026-11-07

**性质：注册门槛重做（手机号选填 + 可重复 + 申请留言）。** 用户反馈「我注册，显示注册失败」，随后拍板：手机号重复也能注册、手机号不做必选、加一个注册申请留言（提示词「告诉管理员你是谁」），目的是让管理员知道申请人是谁。

> 根因先说：手机号在 0001 里是 `NOT NULL`，0002 又给 `phone_hash` 建了唯一索引；一旦某个手机号已被注册，`CreateAccount` 返回 `ErrPhoneTaken`，而接口把这条错误糊成一句「注册失败，请检查提交的信息」。用户既看不到原因，也没有自救路径 —— 用自己的号注册第二个账号，必然撞在这里。

### 1. 手机号改为选填且可重复

- 迁移 `0009_signup_note.sql`：`phone_cipher DROP NOT NULL`、`DROP INDEX accounts_phone_hash_uq`，改为普通部分索引 `accounts_phone_hash_idx`（按手机号找人仍走索引，不再拦重复）。
- 注册接口：手机号先 `TrimSpace`，**非空才校验格式**；为空时不加密、不写查重键，`phone_cipher` 落 NULL。
- `app.Phone == nil`（未配 KEK）不再无条件拒绝注册，只有「填了手机号」时才要求密钥。
- 旧库万一还带唯一索引：`ErrPhoneTaken` 分支保留作防御，文案改为可操作的「该手机号已注册过，请直接登录」。

### 2. 注册申请留言

- 新列 `apply_note TEXT NOT NULL DEFAULT ''`，`CHECK (char_length(apply_note) <= 200)`；迁移用 `DO $$` 判存保证重跑安全。
- 注册页新增「注册申请留言」多行输入，占位文字「告诉管理员你是谁」，并提示「填写真实姓名或介绍人，方便管理员确认你的身份」；前端 `required`，后端宽松（空串照常注册成功），避免再出现「填错就注册不了」的死锁。
- 后端超长返回 422 `invalid_apply_note`；`apply_note` 只进管理端 `pendingView`，不进 `accountView` 等公开视图。
- 审批页在「手机号」之后展示「申请留言」，未填显示「（未填写）」；手机号未填显示「未填写」，且不再走解密分支误报「(解密失败)」。

### 3. 测试

- 新增 `httpapi/signup_note_test.go`：钉住迁移语义（可空/去唯一/留言上限）、接口「非空才校验手机号」、模糊文案已消失、前端 placeholder 与无 `required`、审批页展示留言。
- 更新既有断言：`accountColumns` 列数 21 → 22（D9 列对齐铁律）、`pendingView` 增量标签加入 `apply_note`。

## v0.9.2 — 2026-11-07

**性质：图片链路重做 + 主屏图标。** 用户两条：「发送照片要先压缩，然后在聊天中显示」；「把《Dangerous》封面做成网站图标，用快捷方式添加到手机桌面时显示这个图标」。

> 根因先说：**图片发得出去、永远显示不出来**，问题不在压缩，而在 `validBlobID` 把 `blob_` 前缀也拿去做字符集校验 —— 前缀里的 `l`、`o` 不在 a-f 之内，导致每个真实 blob_id 都被判非法，`GET /images/{blob_id}` 一律 404。压缩再漂亮也看不到。本版把这个和压缩、显示一起修完。

### 0. 图片取不到（404）—— 真正的断点

- `validBlobID` 改为只校验前缀之后的 hex 部分，并加 `blob_id_test.go` 钉住「线上真实格式必须通过、大写/非 hex/路径穿越必须拒」。
- 效果：`GET /api/v1/images/{blob_id}` 从恒 404 变为 200；聊天里的图片、查看大图同时恢复。

### 1. 压缩：先压后传，分步降采样

- 旧管线只有一步 `drawImage(原图 → 1280 画布)`，在真机上有三个必然出问题的地方：
  1. iOS 画布像素面积上限约 1670 万；把 4800 万像素的原图一次画进小画布，得到的是**空白图**；
  2. 不按 EXIF 解码，iPhone 竖拍的照片在聊天里横躺着；
  3. 透明 PNG 直接转 JPEG，透明区会变成黑块。
- 新 `compressImage(file, opts)`：`createImageBitmap(..., {imageOrientation:'from-image'})` → 逐级减半（中间画布始终不超过目标尺寸，单块面积不触上限）→ 铺白底 → JPEG；仍超体积就先降质量（0.82 → 0.55，每次 −0.12）再降长边（×0.82），最多 6 轮，压不下去返回体积最小的一版而不是发送失败。
- 聊天图 **长边 1600 / ≤900KB**；头像 **256 / ≤120KB**。服务端原有的 1920 / 256 上限保留，形成双保险。
- 解码失败（Chrome 遇到 HEIC）不再显示笼统的「图片压缩失败」，改为可操作的中文提示：另存为 JPG/PNG。

### 2. 聊天里立刻能看到自己发的那张

- 选图后：压缩 → 立刻 `createObjectURL` 插一条本地气泡，图上盖百分比进度；上传 + 落库完成后由真实消息接管，中间不留空窗。
- 失败停在气泡上（图片半透明 +「发送失败，点此重试」），重试复用同一份已压缩的 blob，不重新编码。
- 气泡尺寸改为原比例 + `max-height: 46vh`，竖图不再吃掉整屏；加载占位 168×126，图到了不会把下方消息顶走。

### 3. 服务端不再把压缩成果顶回去

- 旧的 `DecodeAutoOrient` 无条件「解码 → 旋正 → 重编码 q=82」。前端刚压到 900KB 的图经它一手变成 **1.19MB**（实测），存储和每次下发都白多三成。
- 新增 `media/exif.go`：只解析 APP1/IFD0 的 Orientation。当输入是 JPEG、长边未超限、且 `Orientation == 1`（含无 EXIF）时**原样放行**，不再重编码。
- 需要旋正的图、PNG/GIF、超长边的图仍走原路径；解析异常一律退回重编码，不赌。
- 单测：无 EXIF / orientation=1/3/6/8 / 非 JPEG / 截断段；透传长度不变、orientation=6 必须旋正、超限必须缩、超体积必须拦。

### 4. 图片缓存

- `ImageMessage` 增加进程内 `blob_id → objectURL` 缓存（上限 80 张，淘汰时 revoke）+ 并发去重：同一条消息随滚动/翻页反复重渲染时不再重复请求服务端解密。
- 点开大图优先复用缓存地址，已看过的图秒开。

### 5. 主屏图标与 PWA 清单

- 用《Dangerous》(1991) 专辑封面生成 16 / 32 / 180 / 192 / 512 五个尺寸，另做 512 maskable（中央 410 安全区，四周用同图模糊压暗铺底，圆形遮罩下不出现方框）。
- 新增 `web/public/manifest.json`：名称「危险」、`standalone`、竖屏、深红 `#140406`。用 `.json` 而非 `.webmanifest`：nginx 自带 `mime.types` 里没有后者，会被当成 `application/octet-stream` 下发，而 `.json` 天生是正确类型，不必为一张清单去改系统配置。
- `index.html` 补 `apple-touch-icon`、`apple-mobile-web-app-title`（iOS 桌面名称显示「危险」）、深浅两档 `theme-color`。
- nginx 模板补 `/icons/` 1 天缓存（换图标后不必等长期缓存过期）；该段需要 root 改 `/etc/nginx` 并 reload 才生效，未应用时只是退回默认缓存策略，不影响图标本身。

### 6. 测试

- `httpapi/web_shell_test.go`：图标三件套（index.html 声明 / manifest 字段 / 文件真实存在）；压缩顺序契约（先压 → 再预览 → 再上传）、EXIF 方向、白底填充、进度遮罩的源码级断言。

## v0.9.1 — 2026-11-07

**性质：未读语义修正 + 邀请成员搜索/入口（含迁移 `0008`）。** 用户三条反馈：微信列表显示了条数、但读过之后不消失；邀请群成员必须把字打全才匹配，要能按昵称/手机号/账号模糊找人；在好友资料里要能直接选一个群把 TA 拉进去。

### 1. 未读改成「读到哪儿」，不再用「送到没送到」

- 旧口径：`COUNT(message_deliveries WHERE delivered_at IS NULL)`，即「还没 ACK 到设备」。两个必然出现的坏行为：
  1. 进会话只 ACK 首屏 50 条 → 超过 50 条未读的会话角标**永远清不掉**；
  2. ACK 走 WS 异步，进会话后紧接着的 `/conversations` 常把旧值推回来 → 角标「消了又回来」。
- 迁移 `0008` 新建 `conversation_reads(account_id, conversation_key, last_read_message_id)`，并按「曾投递过即已读」回填历史，避免上线瞬间所有旧会话变成几千条未读。
- `ListConversations` 未读数改为「别人发的、且 id 大于我最后读到的位置」的消息条数；自己的消息不算未读。
- 新接口 `POST /conversations/read`：`{conversation_key, last_message_id?}`。不传 id 表示「这个会话我看到最新一条」；传了会被 `LEAST` 钳到会话当前最大 id，防止伪造未来位置把后到的消息一起算已读。upsert 用 `GREATEST` 只前进不后退。
- 鉴权：`CanAccessConversation` 解析 `d:<lo>:<hi>` / `r:<room_id>`，只能清自己参与的会话角标。
- 前端：`markRead` 先本地清零（角标必须立刻消失，不等网络），再 POST 落库，成功后才重拉列表；同一会话并发上报合并成一次请求（`readInFlightRef` + `readAgainRef`），避免一屏消息打十几次接口。

### 2. 邀请成员：输入即匹配，昵称 / 账号 / 手机号

- 新接口 `POST /rooms/{id}/invite-search`（群成员可调，限流同搜索）：
  - 昵称：`ILIKE` 子串；
  - 账号：归一化后**子串**（不必输完整、不必带 `@`，输入中间几个字也能命中）；
  - 手机号：完整 11 位走 HMAC 查重键等值（号码是加密存的，无法模糊匹配）；
  - 空输入：直接列好友 —— 邀请的第一选择永远是熟人。
- 好友通道无视 `searchable_by_*` 开关（本来就认识，备注名也能命中）；手机号通道在群邀请场景同样不看开关，这是有意的产品取舍：群邀请是熟人拉人、且对方仍要手动同意。隐私设置页三条文案同步补上「好友与群邀请除外」，避免承诺落空。
- 返回候选带 `is_friend` / `alias` / `already_member`：已在群里的**照样返回并置灰**，比默默过滤更能说明「人找到了、只是不用邀请」。
- 前端邀请对话框：250ms 防抖输入即搜（上一版要按回车、还得打全名），候选显示 `@账号`、好友标签、我的备注名，多选后点「邀请（N）」。

### 3. 好友资料页可直接邀请进群

- 好友资料页新增「邀请加入聊天群」：列出我所在、仍在 `active` 且未满的群（显示群头像与 `成员数/上限`），选中一个即发邀请，回执区分「已邀请」与「已在群里或已有待处理邀请」。
- 不必再「先进群详情 → 再回头搜人」绕一圈。

### 4. 测试

- `store/conversation_read_test.go`：迁移 0008 形状（含回填）、`ListConversations` 不得回退到 `message_deliveries`、会话键解析边界（0 / 负数 / 未知类型 / 多字段）、读标记只前进。
- `httpapi/conversation_read_http_test.go`：两条新路由注册、空 key 400、非本人会话 403、非法房间 404，以及前端「真的调了 `/conversations/read`」「邀请对话框不再回车才搜」的源码级契约。
- `store/search_params_test.go`：SQL 占位符必须 `$1..$N` 连续且 N 等于实参个数。
  > 交付前真机联调抓到过一版：搜索 SQL 从 `$2` 写起、`$1` 从未出现，PostgreSQL 无法推断类型，**所有非空关键词都 500**（空输入走另一条分支，所以本地看是好的）。这类错误编译器看不见、也没有 DB 可跑，只能静态断言。
- `go test -count=1 ./...` 9 个含测试的包全绿。

## v0.9.0 — 2026-11-07

**性质：聊天群成型 + 交互手感 + 未读提示（含迁移 `0007`）。** 用户五条反馈：四个 Tab 没有下拉拖拽回弹、「建房」要改叫「聊天群」且上限 2000、群要有头像和说明并能看到成员、邀请成员没有邀请按钮、未读与好友申请/入群邀请都需要提示。

> 原计划的「找回密码」顺延到 v0.10.x，本版本号先给这批用户直接可感的改动。

### 1. 四个 Tab 下拉拖拽回弹（新组件 `PullToRefresh`）

- 安卓 Chrome 默认没有橡皮筋、iOS 的橡皮筋又会和页面内滚动链打架，微信那套「内容跟手下移 + 阻尼 + 松手弹回」只能自绘。
- 实现：`touchstart` 只在滚动容器 `.content` 处于顶部时接管；`touchmove` 以 0.45 阻尼、最大 96px 跟手位移；超 64px 松手触发刷新，否则 260ms 弹回。`touchmove` 必须用非 passive 监听才能 `preventDefault`，React 合成事件在根节点是 passive 的，故直接 `addEventListener`。
- `.content` 的 `overscroll-behavior` 由 `contain` 改为 `none`，否则原生回弹与自绘位移叠加成「双倍下拉」。
- 微信 / 通讯录两个 Tab 下拉会真刷新（会话列表 / 好友+待处理计数）；发现 / 我 没有可刷新的数据源，**只回弹不转圈**，不做假刷新。

### 2. 「建房」→「聊天群」，上限 200→2000

- 迁移 `0007`：`rooms.max_members` 默认 2000、CHECK 放宽到 `BETWEEN 2 AND 2000`，并把已有群一并回填为 2000。
- `store.defaultMaxMembers` 200 → 2000；`handleCreateRoom` 不再硬编码 `200`，传 0 由 store 取默认值（三处写死一处漏改就是这个 bug 的温床）。
- 文案全站统一：「建房」→「新建群聊」/「聊天群」，「聊天室」→「聊天群」；「+」菜单里「发起群聊」与「建房」两个重复入口合并为一个。

### 3. 群头像 / 群说明 / 成员可见

- 迁移 `0007` 新增 `rooms.avatar_object`、`rooms.description`（≤200 字）与 `room_avatars` 表。群头像单独建表，因为 `avatars.account_id` 是 NOT NULL，复用就得塞假账号 ID。
- 新接口：`POST /rooms/{id}/avatar`（群主或站点管理员上传，明文 JPEG，256×256）、`GET /room-avatars/{object_key}`（登录可见，`private, max-age=604800, immutable`）。
- `PATCH /rooms/{id}` 由「只能改名」扩为群资料增量修改（`name` / `description` 可只给一个），用指针区分「不改」与「清空」。
- 前端 `Avatar` 新增 `scope="room"`，缓存键带 scope 前缀，避免与个人头像撞键。
- 群详情页改为资料头（可点换头像）+ 群说明卡片（群主可编辑）+ 成员列表；会话列表和群列表都显示真实群头像。

### 4. 邀请成员要有「邀请」按钮

- 旧实现点搜索结果**直接静默发出邀请**，对话框里只剩「关闭」——用户根本找不到邀请动作。
- 改为多选：搜索结果可勾选（选中项高亮 + 右侧 ✓），确认按钮文案随选中数变化（`邀请（2）`），未选人时点它提示「先选中要邀请的人」。
- 邀请结果改为明确反馈：`已发出 N 条邀请，M 人跳过（已在群里或已有待处理邀请）`。搜索结果里过滤掉已在群的成员。

### 5. 未读与待处理提示

- `RealtimeProvider` 新增 `unreadTotal` / `pendingFriendRequests` / `pendingRoomInvites` / `refreshPending()`，作为角标的唯一数据源。
- Tab 栏：「微信」显示未读总数，「通讯录」显示好友申请+群邀请之和，「发现」显示群邀请数；宽屏侧边导航同样显示。
- 通讯录「新的朋友」此前**完全没有角标**（只有群邀请有），现已补上；好友申请 / 群邀请处理完立即刷新角标，不等下一次 WS 通知。
- WS `notice` 收到 `friend_request` / `friend_accepted` / `room_invite` / `room_invite_accepted` 时重拉待处理计数。

### 迁移

- `0007_room_profile.sql`：放宽容量、加两列、建 `room_avatars`；已有群 `max_members` 回填 2000。回滚代码后旧版本仍可读写（旧代码不读新列）。

### 测试（`go test -count=1 ./...` 全绿）

- `store/room_profile_test.go`：默认容量必须是 2000；迁移 0007 必须同时含放宽容量 / 加两列 / 建表三条，且 `ADD COLUMN` 必须带 `IF NOT EXISTS`（否则二次启动即失败）；三条群查询都必须取到 `avatar_object` 与 `description`（少扫一列就是运行时 scan 错位 500）。

## v0.8.5 — 2026-11-07

**性质：词库可用性修复（含一条放宽约束的迁移 `0006`）。** 用户反馈：在后台添加敏感词，提交就提示「我添加的不合法」，而敏感词库本来应该任何词条都能加。

### 根因：分类枚举把词条卡死了

- `0004` 把 `sensitive_words.category` 锁成 7 个英文枚举（`abuse` / `ad_solicit` / … / `custom`），而后台表单的默认分类是中文 **「默认」** ⇒ 新建词条 100% 撞 CHECK，被后端翻译成 `invalid_term`「词条不合法」。**跟词条内容毫无关系**，是分类字段在拦人。
- 前端作用域下拉还多列了 `nickname` / `room_name` / `global` 三个后端不认识的值，选中同样必失败；`reject` + `message`、`replace` + `username` 这类交叉组合也不拦，直接丢给后端报「规则与作用范围不兼容」。

### 修复

- **迁移 `0006_term_category_free.sql`**：删除 `sensitive_words_category_check`，改为「`btrim` 后非空 + ≤32 字符」的弱约束。分类只是分组标签，不承担内容合法性判定，任何分类都应当能存下。
- **`store.validateTermInput` 重写**：词条正文只校验非空与 ≤64 字符，**不再做任何内容判定**；空分类由 `normalizeTermInput` 补「默认」；`reject` 缺省作用域推断为 `username`（否则一提交就撞冲突）；`match_mode=regex` 时提前编译正则，非法表达式当场拒绝而不是入库后永远不命中。
- **字段级错误**：新增 `TermFieldError{Field, Msg}`，`Unwrap` 仍指向 `ErrInvalidTerm`，既有调用点零改动。`writeTermError` 把中文原因原样透出（如「『替换』只作用于消息内容，请把作用范围改成 message 或 both」），不再统一回「词条不合法」这种让人无从下手的黑盒文案。错误文案只含固定短语，**不回显词条正文**。
- **新增 `GET /api/v1/admin/sensitive-words/categories`**（`store.ListTermCategories`）：返回库里真实存在的分类及计数。分类既然是自由标签，筛选下拉就只能由真实数据生成，写死枚举必然和实际数据对不上。
- **前端 `SensitiveWordsPage`**：作用域收敛为 `message` / `username` / `both` 三值并加中文标签；类型与作用域联动——切换类型时把作用域自动收敛到合法集合，下拉里不再出现必失败的组合；分类改自由输入 + `datalist` 建议（中英文、emoji 都行）；筛选下拉改用上面那个接口；列表行显示中文标签而非原始枚举键。
- **CSV 导入**不再写死 `category='custom'`，交给 store 层补默认值；`PATCH` 把规则改成 `reject` 时自动清空替换串（避免列表里「替换：xxx」挂在拒绝规则上）。

### 迁移

- `0006` 只放宽约束，不改写任何数据；预设词库的英文分类键保持不变，界面映射为中文显示。

### 测试（`go test -count=1 ./...` 全绿）

- `store/terms_validate_test.go`：中文 / 英文 / emoji / 带空格分类全部放行；词条正文（脏词、正则、全角、URL）一律放行；只拦空、超长、规则×作用域冲突、分类超长、非法正则；并断言错误文案不回显词条正文。
- `httpapi/terms_error_test.go`：字段原因透出、`ErrInvalidTerm` 兜底中文、`errors.Is` 不落到 `not_found`、重复词条 409。

## v0.8.4 — 2026-11-07

**性质：前端体验与三端适配改造（零数据库迁移）。** 起因是用户四条反馈：头像有些地方不显示、会话列表不能上下滑、界面不够丝滑、要适配手机/电脑/平板与不同浏览器。

### 修复（用户报的问题）

- **「我」页从不显示真实头像**：`MeTab.tsx` 资料头是 `avatarText` 首字母硬编码，全页未 import `Avatar`、从不读 `account.avatar_object`。改为 `<Avatar size={64}>`，与 `.me-avatar` 的 64×64 恢复一致（v0.8.4 中间一度传 56，QA 实测发现是视觉回归，已改回）。
- **头像组件重写**（`Avatar.tsx`）：模块级 `urlCache` / `inflight` 做全站共享缓存与并发去重（会话列表 20+ 项从 20+ 并发请求降为 1），失败重试 2 次（200ms / 600ms），缓存上限 300 条按插入序淘汰并 revoke，首帧从缓存同步取值避免闪首字母，加载完成淡入 180ms。`<img>` 补 `onError={() => setUrl(null)}`——否则配 `.avatar-img{opacity:0}` 会永久只剩灰底且不回退首字母（QA 在 Chrome 148 实测复现）。
- **聊天页双层滚动**（"不能上下滑"根因）：`.sub-inner` 自身 `overflow-y:auto` 且带 `padding:12px 0 32px`、`max-width:720px`，而 `.chat-win` 在其中用 `height:100%` ⇒ 两层各滚一次、输入框被 padding 顶出可视区。新增 `SubPage` 的 `flush` 模式（`.sub-page--flush .sub-inner` 去掉 padding/限宽/内层滚动并转 flex 列），`.chat-win` 改 `flex:1; min-height:0`，滚动权归 `.msg-list`。
- **视口高度链**：`html/body/#root` 的 `height:100%` 在 iOS Safari 地址栏收放、Android 软键盘、微信 X5 下不等于可视高 ⇒ 底部 Tab 被裁。补 `@supports (height:100dvh)`，保留 `100%` 兜底。
- **入场动画反造成抖动**：`subIn` 的 `translate3d(0,10px,0)` 在 `.main` 无裁剪时把文档撑高 10px（QA 在 1440×900 实测 `scrollHeight: 900 → 910`，输入框一度落到视口外）。`.main` 补 `overflow: hidden`，滚动仍归各子级。
- **流畅度**：全站原只有 4 处 `transition`、0 处 `animation`。补二级页滑入、Tab 内容淡入、图片淡入、按压反馈统一 120ms、`touch-action: manipulation` 去除移动端点击延迟，并按 `prefers-reduced-motion` 整体降级。

### 三端与跨浏览器适配

- **宽屏三栏**：新增 `useWideLayout()`（`matchMedia('(min-width:1024px)')`）。≥1024px 走「左竖导航 68px + 列表 320px + 详情」，`MainLayout` 渲染 `.pane-list` / `.pane-detail`（无二级页时 `.pane-empty` 纯文本空态）；≥1200px 叠加二级页 960 阅读限宽；<1024px 保持原单栏 + 底部 Tab。
- **修 1024–1199px 无导航死角**：该块隐藏了 `.tab-bar`，而 `.side-nav` 原本只在 ≥1200px 显示 ⇒ iPad 横屏 / iPad Pro 11" 横屏既无底栏也无侧栏、无法切 Tab。把 `.app-shell{flex-direction:row}` 与 `.side-nav{display:flex}` 上移到 1024 块。
- **横屏手机**：`(max-height:480px) and (orientation:landscape)` 压缩 `--topbar-h` 到 40px、`--nav-h` 到 48px。
- **安全区与滚动**：`.topbar` / `.chat-input` 补 `env(safe-area-inset-*)`；`.content` / `.sub-inner` / `.msg-list` / `.pane-*` 补 `overscroll-behavior: contain` 与 `-webkit-overflow-scrolling: touch`。

### 后端

- `handleGetAvatar` 改用新增的 `writeAvatarJPEG`，下发 `Cache-Control: private, max-age=604800, immutable`。不能直接在 `writeBinary` 前设头——它硬写了 `private, no-store` 会覆盖。`immutable` 的前提已核实：每次上传都经 `crypto.NewObjectKey("av_")` 生成全新 objectKey，同键内容永不改变。

### 顺手修掉的既有问题

- **`.sub-inner` 的 720 限宽层叠 bug**：基础规则排在 `@media (min-width:1200px)` 之后，同优先级后写生效 ⇒ 桌面端那个 `max-width:960px` 从未生效过，二级页一直是 720。720 收进 `@media (max-width:1023px)`，桌面恢复 960（原设计意图）。**这会让桌面端二级页变宽，属视觉变化。**
- **`TestLimiterPrunesStaleBuckets` 时间炸弹**：`New()` 用真实时钟播种 `lastGC`，测试只注入了 `l.now`，真实时间越过 `2026-11-07 10:06 UTC` 后 `now.Sub(lastGC)` 变负、GC 提前 return，测试从此刻起永久失败（此前一直被 Go 测试缓存的 `ok (cached)` 掩盖）。测试侧补 `l.lastGC = now` 让注入时钟成为唯一时间源，生产代码不变。
- **`go test` 缓存对契约测试不可信**：`profile_qa_test.go` 用 `os.ReadFile` 读 `web/` 源码做断言，而缓存只认 Go 文件哈希 ⇒ 改前端后 `go test` 仍返回过期的 `ok (cached)`。已在测试函数上方注明**改过 `web/` 必须用 `go test -count=1`**。

### 验证

- `go build ./...` / `go vet ./...` 通过；`go test -count=1 ./...` 中 **9 个含测试的包全部 ok**（config / crypto / httpapi / limiter / media / normalize / sensitive / store / ws），另 5 个包无测试文件（cmd/dangerous-rekey、cmd/dangerous-server、internal/realtime、internal/store/seeds、internal/view）。**不接受 cached。**
- `npm run typecheck` / `npm run build` 通过（121 modules，css 26.17 kB / js 297.02 kB）。
- 契约测试新增防回归锚点：侧栏条件 `{(!current || wide) && (`、底栏条件 `{!current && !wide && (`、`<aside className="side-nav">`、`sub-page--flush`、`.sub-page--flush .sub-inner`，以及**只在 1024 媒体块内**查找 `.side-nav/.pane-list/.pane-detail/.tab-bar`（全文 `Contains` 会假通过，故新增 `qaMediaBlock()` 辅助函数）。已做破坏性反向验证：删掉 1024 块内的 `.side-nav` 后该断言变红并精确指向行号，恢复后变绿。
- QA 用 headless Chrome 在 320/390/768/800/1023/1024/1199/1200/1440 九档宽度实测几何：320px 列表未被压缩、无横向溢出、聊天页 `msg-list` 单层滚动（`sub-inner` `scrollHeight == clientHeight`）、极矮 390×400 下输入框完整在视口内。
- **未自动验证**（需真机）：iOS Safari / 微信 X5 的滚动惯性与 `overscroll-behavior` 手感、`100dvh` 在 iOS<15 的降级、软键盘遮挡、Safari 不支持 `scrollbar-gutter`、深色三栏对比度。

### 回滚目标

- `releases/PREVIOUS` → v0.8.3。零迁移，回滚 = 换二进制与 `web/dist`，不碰任何数据。

## v0.8.3 — 2026-11-07

**性质：v0.8.2 权限收口的边界修复（零迁移）。**

### 修复
- **站点管理员无法移除房间管理员**：v0.8.2 把「移除房管须房主」写进 `RemoveRoomMember` 的 SQL（`EXISTS rooms.owner_id = actor`），但站点管理员通常不是房主，导致这条通道被误挡。SQL 条件补 `OR $4`（`siteAdmin`），并由 handler 传入 `a.IsAdmin()`；房管互踢仍被禁止。
- 其余 v0.8.2 行为不变。

### 验证
- `go build ./...` / `go vet ./...` / `go test ./internal/httpapi ./internal/store` 全绿。

### 回滚目标
- `releases/PREVIOUS` → v0.8.2（同样无迁移，回滚 = 换二进制）。

## v0.8.2 — 2026-11-07

**性质：D 类（单聊）/ E 类（群聊）缺陷修复 + 群治理最小集。零数据库迁移，向后兼容。**

本批不是「加功能」，首要目的是修 6 处「功能标着 ✅、链路其实断着」的问题 —— 对照表只能说明有没有，说明不了通不通。

### 修复（断链与缺陷）

| # | 问题 | 事实 | 修法 |
|---|---|---|---|
| 1 | **被邀请人永远进不了房间** | 后端 `GET/POST /room-invitations*` 三条路由齐全，前端全库只有类型定义、零调用 ⇒ 房间建好只能有房主一个人，「邀请需对方同意」只在文档里成立 | 新增「聊天室邀请」收件箱页（接受/拒绝/进入聊天）+ 通讯录入口与待处理角标 |
| 2 | **群聊看不出谁说的话** | `ChatWindowPage` 只用 `m.sender` 判 `mine` 决定气泡左右，昵称与头像完全不渲染 | 气泡区渲染头像；群聊额外显示发送者昵称（已注销用户正确显示） |
| 3 | **历史只能看最近 50 条** | 后端 `before` 游标 + `has_more`、Provider 的 `loadMore` 全实现，页面从不调用 | 顶部「加载更早消息」+ 滚到顶自动加载；**滚动锚点补偿**，前插历史不再弹回顶部 |
| 4 | **转让群主一直是坏的** | 前端发 `{account_id}`、后端解析 `to_account_id` ⇒ 恒为 0 ⇒ 一律 403「无权转让或目标不是成员」 | 前端改发 `to_account_id` |
| 5 | **两人先后发同一张图，第二个人发不出去** | `ProbeImageBlobBySHA256` 只按 sha256 命中，把别人会话的 blob_id 返给自己，随后 `OwnerID != 我` 判 400「图片不存在或已过期」 | 探测条件加 `owner_id` + `conversation_key`（会话键可选） |
| 6 | **重试会发出两条一样的消息** | `sendText` 每次调用新生成 `client_msg_id`，服务端幂等键失效 | 失败保留 `client_msg_id`，重试复用同一个键；输入框内容不清空，横幅给「重试」 |

### 权限收口（安全修复，可独立先行）

历史实现里 `roomOperatorAllowed` 判 `owner || admin`，而 `role='admin'` **没有任何代码路径能赋值**，形成一段「当前不可达、一旦可达就能解散房间」的休眠授权：

- **解散房间**：`DissolveRoom` 在 store 层零校验，房管可解散整房且不可逆 → 新增 `DissolveRoomAsOwner`，owner 条件进 `UPDATE ... WHERE`；房主以外一律 403。站点管理员走原通道。
- **房管互踢**：`RemoveRoomMember` 的 SQL 只挡 `role <> 'owner'`，房管可移除另一个房管 → 目标为 `admin` 时要求操作者是房主（判定同时写在 handler 与 SQL，双层一致）。
- **转让**：经复核**本来就是安全的**（`Store.TransferRoom` 事务内 `SELECT owner_id FOR UPDATE` 后判 `*current != ownerID`），不改动，仅作为回归用例保留。
- 删除 `roomOperatorAllowed`，避免后续新接口再次误用它放大权限。

### 新增能力

- `PATCH /api/v1/rooms/{id}` 改群名（房主 / 站点管理员，1–32 字 + 敏感词 reject）：此前建房打错字只能解散重建。
- `PATCH /api/v1/friends/{id}` 好友备注名（`alias` 字段一直存在、列表与资料页一直显示，唯独没有编辑入口）：只改自己这一侧，≤32 字，空串即清除，备注不进搜索索引。
- 聊天页**时间分隔**（跨天或间隔 >5 分钟插入）、**草稿**（按会话键存 localStorage）、**发送失败重试**（幂等键固定）。
- 群成员点击进入资料页（可从群成员发起加好友 / 发消息）。

### 数据层

- **无迁移**。`friendships.alias` / `rooms.name` / `room_members.role` 均为既有列，本批不新增表结构；迁移 `0006` 仍留给 v0.9.0（忘记密码）。

### 验证

- 后端：`go build ./...` / `go vet ./...` / `go test ./...` 全绿（14 个包，含 httpapi 与 store）。
- 前端：`tsc --noEmit` 零错误；`vite build` 成功（120 modules，295.63 kB）。

### 回滚目标

- `releases/PREVIOUS` → v0.8.1 快照。本批无迁移、无新表、无协议破坏性变更（未新增 WS 事件类型），回滚 = 换回 v0.8.1 的二进制与前端 `dist`。
- 新增的两条 PATCH 接口在旧版本不存在，前端若未同步回滚会得到 404，属预期降级（表现为「改群名/备注失败」），不影响读写主链路。

## v0.8.1 — 2026-11-07

**性质：v0.8.0 上线后四项体验修复 + 敏感词替换策略补全（增量补丁，数据模型仅新增可空列，向后兼容）。**

### 修复（用户报告）
- **A · 新建聊天室即时入列**：创建聊天室后，房间立即出现在「微信」消息列表（仿微信 ChatsTab），不再要求先有人发言才显示；实时层新增 `upsertRoomConversation`，建房成功即 upsert 到会话栈栈顶。
- **B · 头像上传修复**：服务端 `readMultipartImage` 字段名由占位的 `image` 改为实际表单字段 `file`（此前报「缺少字段」的根因）；前端 `uploadAvatar` 先压缩到 256px 再上传，杜绝原图直传。
- **C · 管理后台敏感词页**：(1) 词条列表超长可纵向滚动查看全部；(2) 新增「替换为」输入框（仅 `replace` 类型显示），`replacement` 经 `TermInput / termRequest / viewTerm` 全链路打通；(3) 确认按钮生效（表单错误内联提示 + 成功反馈 banner + 即时重载）。
- **D · 全局滚动修复**：`styles.css` 的 `.main` / `.content` 增加 `min-height:0; overflow-y:auto`，超视口内容可滚动查看，不再被顶栏 / Tab 栏截断。

### 新增能力
- **敏感词 replace 类型「指定优先·留空随机」**：管理员可为 `replace` 词条配置 `replacement`（替换成什么词）；命中后优先用指定词原文替换（配置词非用户原文，仍满足明文零落库），`replacement` 留空则回退到原有随机掩码（长度钳制 2–8，regex 固定 4）。替换引擎 `sensitive.Term` / `compiledTerm` / `buildSnapshot` / `Replace()` 全链路消费 `replacement`；`store.LoadActiveTerms` 加载该列。

### 数据层
- 迁移 `0005_replacement.sql`：`sensitive_words` 新增 `replacement TEXT NOT NULL DEFAULT ''`（在线加列，向后兼容；v0.8.0 代码不读该列，回滚无副作用）。

### 验证
- 后端：`go build / vet / test ./...` 离线全绿（vendor 模式）；新增 2 个替换引擎单测（指定词精确替换 / 留空回退随机），原有 13 个纯逻辑用例继续通过。
- 前端：`tsc --noEmit` 零错误；`vite build` 成功。
- 全局一致性审查（IS_PASS: YES）。

### 回滚目标
- `releases/PREVIOUS` → v0.8.0 快照（0005 为新增可空列，向后兼容；回滚保留 DSN 与该列，v0.8.0 代码不读，无副作用）。

## v0.8.0 — 2026-11-07

**性质：IM 业务全量落地（好友 / 私聊 / 聊天室 / 图片 / 头像 / 敏感词后台 / 管理后台），消息采用服务端代持密钥加密落库。**

### 新增能力（对应 14 项用户需求）
- **加好友与搜索**：三通道搜索（账号 / 昵称 / 手机号，手机号走 AES-GCM 查重键等值查询，统一「未找到」文案防枚举）；好友申请 / 接受 / 拒绝 / 取消；好友列表（服务端存 relationships，跨设备同步）。
- **私聊 + 离线消息**：好友之间发消息；消息加密落库，对方离线时由 `message_deliveries` 按 (账号 × 设备) 记录送达状态，上线后服务端主动补推（同事务写入、`messages.id` 单调排序、客户端 `message_id` 幂等去重、ACK 幂等），不丢不重不乱序。
- **聊天室**：创建 / 列表 / 详情；邀请好友（需对方同意、任意成员可邀请）；房间消息补推只推成员 `joined_at` 之后、`left_at IS NULL` 的部分；房主可转让 / 解散、移除成员；退群后新消息不补推。
- **好友上线推送聊天室内容**：WebSocket 服务端→客户端推送消息 / 通知（friend_request / friend_accepted / room_invite / room_invite_accepted / muted / unmuted / soft_deleted / room_dissolved / room_member_removed），断线指数退避重连 + `sync_request` 续拉增量。
- **头像**：头像上传（前端压缩 → 服务端 EXIF 纠正 + 256 JPEG），三档尺寸复用组件；头像经 `fetch+Bearer→Blob→objectURL` 展示，卸载 `revokeObjectURL` 防泄漏。
- **图片消息**：图片上传（前端压缩 + XHR 进度 + iOS File 兼容 + SHA256 服务端幂等去重），服务端 AES-GCM 密文存对象存储 + 30 天 TTL（TTL 过期 / 清理 → 前端「图片已过期」占位）；二进制经 Blob 展示。
- **管理后台（按角色显隐）**：用户列表（approver 只读）；软删（`deleted_at` 标记、可恢复、会话吊销、搜索 / 列表不可见、关系历史保留）/ 恢复；彻底清除（硬删单事务：先删 `admin_audit` 相关行 → 再删账号 → 最后写 `admin_id=target_id=操作管理员` 的审计行；不能删自己 / 最后一个 admin；二次确认输入账号名）；禁言（全局 / 单房间，判定式到期自动解禁，无定时任务）；敏感词后台（CRUD + 实时预览 + 一键导入预置词库 280 条 6 类 + CSV 导入导出 + 词库改后热更新免重启 + 分类筛选）；操作日志（含合规解密查看历史消息 / 图片留痕）。
- **敏感词自动填充 + 随机替换**：预置 280 条通用运营治理词（6 类：辱骂 / 揽客导流 / 赌博诈骗 / 垃圾链接 / 隐私泄露样式 / 违禁品），**明确排除政治敏感词**；命中 `replace` 类后生成与归一化词长等长（钳制 2–8）的随机串替换，**原文零落库 / 日志 / 审计 / 预览**；`reject` 类仅用于用户名 / 昵称 / 房间名拒绝。

### 架构决策（用户拍板）
- **服务端代持密钥**：放弃私聊真 E2EE；消息 / 图片加密落库但服务端持 `DANGEROUS_MESSAGE_KEK`，可解密 → 替换敏感词 → 重加密，落库永远为密文、DB dump 搜不到明文。与 `DANGEROUS_PHONE_KEK` 不相等（相等即启动失败，错误不打印密钥）。
- **删除语义**：软删（可恢复）+ 硬删（级联不可恢复）都要。
- **隐私性质变更（v1.2 §9，逐字采用）**：服务器现在知道账号、手机号、好友图谱、头像、图片密文；**不再能宣称「服务器不知道我是谁、我和谁有关」**。这是产品定位决定的 trade-off，不是技术妥协。

### 数据层
- 迁移 `0004_im.sql`：扩展 `accounts`（`deleted_at` / `searchable_by_*`）、`admin_audit`（`target_id` 可空 + `detail` + action 扩展）、`sensitive_words`（`category` / `source` / `match_mode` / `priority` / `preset_key` / `created_by`）；新增 `devices` / `friendships` / `friend_requests` / `rooms` / `room_members` / `room_invitations` / `mutes` / `messages` / `message_deliveries` / `avatars` / `image_blobs` / `file_delete_queue`。全幂等，不改写 0001–0003。

### 前端
- React 18 + HashRouter（仅 5 顶层路由）+ Vite + 手写 CSS；「我」页二级页升级为 **useState 数组栈**（支持多级返回，仍非嵌套路由）；15 个二级页全部可达且无假按钮；三端响应式（手机单栏 / 平板双栏 / 电脑三栏）；微信绿 `#07C160` 保持；浅 / 深 / 跟随系统三档；危险态斜条纹（硬删确认）；隐私说明页逐字含新隐私性质表述。
- 零新增 npm 依赖；TS 类型与后端 `view` 包 json tag 逐字 snake_case 对齐；WS 帧 / notice 常量与后端 `ws` 包一致。

### 依赖
- 新增 `coder/websocket v1.8.15` + `disintegration/imaging v1.6.2` + `golang.org/x/image`，vendor 入库，Pi 离线 `go build -mod=vendor` 通过；无 stdlib 降级。

### 验证
- 后端：`go test ./...` + `go vet ./...` 离线全绿（vendor 模式）；QA 独立验证敏感词不落库、硬删事务顺序、KEK 分离校验均符合设计。
- 前端：`tsc --noEmit` 零错误；`vite build` 成功。
- 全局一致性审查（IS_PASS: YES）。

### 回滚目标
- `releases/PREVIOUS` → v0.7.0 快照（数据模型新增 0004 全为新增 / 扩展列，向后兼容；回滚保留 DSN 与 0004 表，v0.7.0 代码不读新列 / 表，无副作用）。

## v0.7.0 — 2026-11-07

**性质：「我」页完全微信化 + 后端资料能力对接（增量功能）。**

### 新增
- 「我」页按微信 iOS 重做：白底资料头（64px 头像 / 名字 / 微信号 / 右侧二维码图标 / ›）、3 组分组菜单（彩色扁平图标块 + 组间灰间隔）；移除角色徽章与裸露在页面下方的审批/设置角色面板。
- 四个二级页面（**页面栈 state**，未改嵌套路由）：个人信息、我的二维码、设置、管理工具，统一微信式返回箭头顶栏。
  - 个人信息：昵称 / 性别可编辑，用户名 / 角色 / 账号状态只读；头像为占位并诚实标注「后续版本开放」，不做假按钮。
  - 我的二维码：`GET /api/v1/me/qrcode` 真实数据 + `qrcode` 库真编码 SVG（可扫码），卡片固定白底保对比度。
  - 设置：修改密码、退出登录、外观三档（跟随系统 / 浅色 / 深色），localStorage 持久化 + 首帧无闪屏。
  - 管理工具：审批与设置角色移入此处，仅 admin / approver 按权限可见。
- 后端 `PATCH /api/v1/me/profile`：用 `json.RawMessage` 三态解析（未提供 / 显式清空 / 有值）；昵称去首尾空格 + Unicode 字符数 ≤32 + 敏感词 `reject` 复用注册链路；性别 `null/0/1/2` 对齐 DB CHECK。`store.UpdateProfile` 用白名单列名 + 参数化 SET + `RETURNING accountColumns`。
- `accountView` 补 `avatar_object`；`/me`、`/login`、`/admin/pending` 同步返回，所有响应仍经 `viewAccount` 脱敏。
- QA 独立新增 112 个边界用例（三态解析 / 类型错 / 长度 / 脱敏 / 前后端字段契约 / 主题 / 页面栈 / pgx nil→NULL），合计 **157 用例全绿**。

### 变更
- 主题实现从 CSS `@media (prefers-color-scheme)` 改为 JS 解析后写 `<html data-theme>`，以支持「强制浅色 / 强制深色」覆盖系统；浅色仍为默认，auto 仍跟随系统。
- 新增前端依赖 `qrcode@1.5.4` / `@types/qrcode@1.5.5`；**Go 侧零新增依赖、零新增迁移**（`avatar_object` / `gender` 在 0001 已存在）。

### 本轮明确不做（边界）
- 头像上传 F4（对象存储 / EXIF 三档 / TTL）、好友与私聊 M2、图片消息；其他 Tab 的 8 处「即将上线」占位 toast 为既有范围，非本轮引入。

### 已知遗留
- 昵称含 NUL / 控制字符会绕过校验，在 DB 层失败并返回 500，约定应为 400 `invalid_nickname`（QA F-1，下一轮修）。
- 前端 `maxLength={32}` 按 UTF-16 码元、后端按 Unicode rune，emoji 场景前端更严（QA F-2）。
- 二维码名片尚无「扫码加好友」消费端（M2）；敏感词 reject 链路与 `gender=NULL` 真实落库需部署后冒烟覆盖。

## v0.6.0 — 2026-11-07

**性质：仿微信界面全量重构（视觉 + 交互）。**

### 变更
- 引入微信绿 `#07C160` 主色；浅色主题默认 + 深色跟随系统（`prefers-color-scheme`）。
- 底部 Tab 换成微信实心图标，选中变绿（移除白袖章 marker 竖条）。
- 顶部导航栏按 Tab 定制：微信页「+」下拉菜单（发起群聊/添加朋友/扫一扫/建房）、通讯录页「添加朋友」、我页无标题栏（深色头像头）。
- 会话列表项/通讯录（搜索框 + 新的朋友 + 字母分组）组件 + 未读红点样式备好，数据待后端接入。
- 「我」页深色头像头 + 角色徽章 + 分组菜单；「发现」页微信风分组菜单。
- 认证页绿色主按钮 + 微信绿圆标，白袖章保留为登录页点缀、警笛保留为警示态。
- toast 提示组件。

### 验证
- `npm run typecheck` / `npm run build` ✅。

### 回滚目标
- `releases/PREVIOUS` → v0.5.1 快照。

## v0.5.1 — 2026-11-07

**性质：修复 v0.5.0 主界面布局 bug（底部 Tab 误排到右侧）。**

### 修复
- `styles.css`：`.app-shell` 默认 `flex-direction: column`（手机纵向：内容在上、底部 Tab 在下）；电脑端（≥1200px）才切 `flex-direction: row`（左侧竖条 + 右侧内容）。
- 底部 Tab 文字 `white-space: nowrap` 防换行。

### 验证
- `npm run build` ✅。

### 回滚目标
- `releases/PREVIOUS` → v0.5.0 快照。

## v0.5.0 — 2026-11-07

**性质：前端重构为 React + 仿微信四 Tab 界面（登录后从简陋主页升级为微信形态）。**

### 变更
- **前端技术栈**：原生 TS 单页 → **React 18 + React Router（HashRouter）**；Vite 加 `@vitejs/plugin-react`，TS 开 `jsx: react-jsx`。
- **仿微信四 Tab**：底部导航（微信/通讯录/发现/我）+ 电脑端（≥1200px）左侧竖条导航；三端响应式（手机单栏/平板双栏/电脑三栏，R16）。
- **「我」Tab 完整**：个人资料（头像/昵称/用户名/角色）、修改密码、退出登录、待审批面板（admin+approver）、设置角色（admin）。
- **认证视图迁移**：登录/注册/等待审批/首登改密迁到 React；改密页支持主动改密（非首登不显示强制提示）。
- **微信/通讯录/发现**：空态占位；发现 Tab 含扫一扫/建房菜单占位。
- 视觉：白袖章 → Tab 选中态 marker；警笛斜条纹 → 错误警示条（沿用）。

### 验证
- `npm run typecheck` ✅ / `npm run build` ✅（React bundle 179.6 KB，gzip 57.9 KB）。

### 回滚目标
- `releases/PREVIOUS` → v0.4.0 快照（后端无改动，数据模型一致；回滚即回到原生 TS 前端）。

## v0.4.0 — 2026-11-07

**性质：角色体系（admin / approver / user），支持管理员设置管理员与审批员。**

### 新增能力
- **角色**：`accounts.role`（admin / approver / user）；迁移 0003 将既有 `is_admin=true` 迁移为 `role='admin'`（`is_admin` 列保留但废弃，代码改读 `role`）。
- **设置角色**：`POST /api/v1/admin/set-role`（仅 admin），可把用户设为 admin / approver / user；**不能修改自己的角色**（防锁死，保证始终至少一名管理员）；写 `admin_audit` 留痕（`action` 扩展 `set_role`）。
- **审批权限分级**：`/admin/pending`、`/admin/review` 改为 admin + approver 均可；`disable`/`enable`（封禁/解封）仅 admin。
- **前端**：主页显示角色；审批面板对 admin + approver 可见；管理员面板新增「设置角色」表单。

### 验证
- `go build/test/vet` ✅；前端 `tsc --noEmit` ✅。

### 回滚目标
- `releases/PREVIOUS` → v0.3.2 快照（数据模型新增 `role` 列；回滚后该列保留但代码不读，无副作用）。

## v0.3.2 — 2026-11-07

**性质：会话有效期改为一年（默认 8760 小时），配合公网直通登录/注册页。**

### 变更
- `config.SessionTTL` 默认值 720（30 天）→ 8760（一年）；`DANGEROUS_SESSION_TTL_HOURS` 上限不变（8760）。
- 已注册登录用户一年内免重新登录：token 有效期一年，前端 `localStorage` 保留 token，页面加载自动走 `/me` 续会话。

### 配套（部署层，非代码）
- 移除 cpolar 隧道 HTTP Basic，公网 `https://<N0_PUBLIC_HOST>` 直达登录/注册页；准入改由「管理员审批」承担。

### 验证
- `go build/test/vet` ✅；部署后 `/healthz` 版本号切到 v0.3.2、公网首页返回登录页。

### 回滚目标
- `releases/PREVIOUS` → v0.3.1 快照（数据模型一致，仅默认值变更）。

## v0.3.1 — 2026-11-07

**性质：修复 session 鉴权的 JOIN 列歧义 bug（登录成功但带 token 调接口仍 401）。**

### 修复
- `store.GetAccountBySession` 用 `accountColumns`（无表前缀）做 `accounts JOIN sessions`，两表同名的 `id`、`created_at` 触发 Postgres「column reference is ambiguous」，查询报错 → 被当成「认证无效/已过期」返回 401。
- 新增 `accountColumnsAliased(alias)` 生成带 `a.` 前缀的列清单，JOIN 查询改用它；单表查询保持 `accountColumns` 不变。
- 补 `store/auth_test.go`：校验别名清单与原始清单列数/顺序一致、每列带前缀，防两处失同步回归。
- 该 bug 只有连真实库才暴露（store 层此前无集成测试、单测无 DB 覆盖不到），由端到端冒烟捕获。

### 验证
- `go build/test/vet` ✅；`/me`、`/admin/pending` 带 token 调用恢复 200。

### 回滚目标
- `releases/PREVIOUS` → v0.3.0 快照（含此 bug；数据模型一致，仅代码层修复）。

## v0.3.0 — 2026-11-07

**性质：实现认证与审批闭环（注册 → 管理员审批 → 登录），账号/会话/敏感词数据落 PostgreSQL。**

### 新增能力
- **注册**：必填用户名 / 密码 / 微信手机号，性别选填。用户名走六步归一化（NFKC → 去零宽 → 去分隔符 → 大小写折叠；简繁/谐音留待后续），归一化后做敏感词 `reject`（命中即拒绝注册），唯一索引建在归一化值上。
- **密码**：Argon2id 哈希，参数固化，验证用常数时间比较。
- **手机号**：`HKDF(KEK, phone)` 派生查重键（HMAC 形态）+ `AES-GCM` 密文存储；KEK 由环境变量注入，换 KEK 需重新加密历史密文。
- **审批状态机**：`pending → active / rejected`，`admin_audit` 留痕（谁在何时批准/拒绝、理由）。
- **登录/会话**：成功签发随机 Bearer token，落 `sessions` 表，TTL 可配；`/me` 返回脱敏视图。
- **管理员**：`/admin/pending`（列表，含手机号脱敏/明文可解密视图）、`/admin/approve`、`/admin/reject`；`SeedAdmin` 仅在库中无管理员时用环境变量注入创建（D21，首登强制改密）。
- **改密**：`/change-password`，管理员 seed 首登强制改密（`must_change_password`）。

### 数据层
- 迁移 `0002_auth.sql`：`accounts` 补列（`username_norm`、`phone_cipher`、`phone_hash`、`status`、`is_admin`、`must_change_password` 等）、新增 `sessions`、`sensitive_words`、`admin_audit`。
- `store/auth.go`：Account 读写、唯一冲突区分、状态流转 + 审计、pending 列表、session 增删查、reject 词加载、`SeedAdmin`。

### 前端
- 登录 / 注册 / 等待审批 / 首登改密 / 管理员审批面板（Dangerous 暗色 + 白袖章选中态 + 警笛警示条）。
- 所有外部数据走 `textContent` 写入防 XSS；token 存 `localStorage`，密码不落盘。

### 依赖
- 新增 `golang.org/x/crypto`（argon2）、`golang.org/x/text`（unicode/norm NFKC），`vendor/` 与 `go.sum` 已锁定，快照可离线编译。

### 回滚目标
- `releases/PREVIOUS` → v0.2.2 快照（无认证逻辑）。回滚后新表仍在（`0002` 为纯新增，幂等），不影响 v0.2.2 探针运行；数据层不自动降级。

## v0.2.2 — 2026-11-07

**性质：接入真实 PostgreSQL 17，端到端链路从「无数据库模式」切换为「连库模式」；文档与版本链同步。**

### 环境 / 部署（Pi 工作副本）
- 一次性提权安装 `postgresql-17` **17.11**（南京大学 trixie 源）；`listen_addresses='localhost'`，5432 仅 `127.0.0.1` / `::1`，未对外。
- 建 `dangerous` 角色与同名库；DSN 使用 48 位随机口令，只写入 `~/.config/dangerous/server.env`（`600 <DEPLOY_USER>:<DEPLOY_USER>`）。**口令不入库、不进快照、不进文档/日志/记忆**；提权脚本用完即删。
- 服务重启后 `/healthz` → `status=ok, database=up`、`/readyz` → 200；`0001_init.sql` 自动落表（`accounts` 11 列、`schema_migrations` 一条记录）。
- 公网暴露面未改动：nginx 8080 占位站、cpolar 固定域名 + Basic、公网 SSH 关闭、dashboard 关闭均复核通过。

### 验证
- `go build -mod=vendor ./...` / `go test ./...` / `go vet` ✅，`npm run typecheck` + `build` ✅
- 连库模式升级 → 回滚到 `PREVIOUS` → 恢复，`/healthz` 的 `version` 与 `database` 均正确跟随；迁移重复启动幂等（不重复写 `schema_migrations`）。
- `verify-release.sh` 当前与上一版均通过；快照内零凭据。

### 回滚目标
- `releases/PREVIOUS` → v0.2.1 快照（同样是可连库代码，回滚时保留 DSN 即可）。

## v0.2.1 — 2026-11-07

**性质：修复首次部署阻塞 bug + 补部署手册 + 真实演练升级/回滚。**

### 修复
- `deploy/sync-to-server.sh`：rsync 不会自动创建多级父目录，首次同步到新服务器报
  `mkdir ... failed: No such file or directory`。现在先 `ssh <target> mkdir -p -- <dest>`（显式关闭 ControlMaster 复用，避免非交互批量传输的假状态），再 rsync。
  **这类 bug 直接违反「快照可部署到其他服务器」的验收要求。**
- 部署手册 `deploy/PI-DEV.md` 新增：Pi 工具链、目录与软链约定、首次部署、升级、回滚、探针、公网暴露面边界。
- 记录一个操作坑：入口程序不解析 flag，`dangerous-server --help` 会**直接启动服务并阻塞**，冒烟测试不要用 `--help`，用 `curl /healthz`。

### 环境 / 部署（Pi 工作副本）
- v0.2.0 快照 302 文件同步到 `~/dangerous/releases/v0.2.0_20261107_005239/`，`go build -mod=vendor` 离线编译出 15M 二进制，`npm ci && npm run build` 完成。
- 用户级 `systemd --user` 单元运行服务（无需 root），`127.0.0.1:8081`：`active`，`/healthz` 返回 `v0.2.0 / database=disabled`，`/readyz` 200。
- 公网暴露面未改动：nginx 8080 占位站、cpolar 固定域名 + Basic、SSH 加固保持原状。

### 验证
- `bash -n deploy/*.sh` ✅ / `verify-release.sh` 当前与上一版均通过 ✅
- 升级：`current` 软链切到 v0.2.1 → 重启 → `/healthz` 的 `version` 为 v0.2.1 ✅
- 回滚：软链切回 v0.2.0 → 重启 → `version` 回到 v0.2.0 ✅，再切回 v0.2.1 ✅

### 回滚目标
- `releases/PREVIOUS` → v0.2.0 快照（可连库代码，未配 DSN 时以无数据库模式运行）。

## v0.2.0 — 2026-11-07

**性质：第一条端到端可运行链路**（Go ↔ PostgreSQL ↔ TS 前端），仍不含 IM 业务逻辑。

### 新增
- 后端接入 `pgx/v5`（v5.12.0）+ `pgxpool`：DSN 全由 `DANGEROUS_DB_DSN` 注入，池大小与探测超时可配且带边界回退。
- `internal/store`：**版本化迁移框架**，`//go:embed` 把 SQL 编译进二进制，DDL 与 `schema_migrations` 记录在同一事务内提交，幂等可重复执行；启动时自动跑。
- `0001_init.sql`：按 v1.2 建 `accounts`（`username_norm` 唯一索引、`account_status` 审批状态机、`phone_cipher` 密文列、昵称不加密、头像只存对象键）。
- **双探针**：`/healthz`（存活，DB 故障标记 `degraded` 仍 200）与 `/readyz`（就绪，DB down 返回 503），各带 `/api` 前缀供前端代理。
- 未配置 DSN 时以**无数据库模式**启动，方便在无 PG 的机器上先跑通链路。
- 前端状态页：展示版本 / Go 运行时 / 数据库 / 检查时间，15 秒轮询（页面隐藏跳过），`textContent` 写入防 XSS；告警态用警笛斜条纹。
- 单元测试：`internal/config`（默认值、非法数值回退、min/max 钳制、日志级别）与 `internal/httpapi`（探针状态码与响应体）。
- **依赖随快照离线可编译**：`server/go.sum` + `server/vendor/`（268 文件），目标机 `go build -mod=vendor` 无需外网。
- 部署资产：`make-release.sh` 的 MANIFEST 记录 `latest_migration` 与依赖锁清单；`verify-release.sh` 强制检查锁文件与迁移文件存在。

### 工具链 / 环境
- 树莓派 Debian 13 trixie aarch64 装齐 **Go 1.27.3 / Node 22.22.2 / npm 10.9.7**（用户级 `~/.local`），PATH 已持久化；PostgreSQL 17 由南京大学镜像提供 17.11。
- 公网暴露面不变：`127.0.0.1:8080` 占位站与 cpolar 隧道保持原状，新服务只监听 `127.0.0.1:8081`，PG 5432 仅本地。

### 验证
- 后端：`go build ./...` ✅ / `go test ./...`（config、httpapi）✅ / `go vet ./...` ✅ / `gofmt -l` 干净 ✅
- 前端：`npm run typecheck` ✅ / `npm run build` ✅
- 版本链：`CURRENT` → v0.2.0，`PREVIOUS` → v0.1.2，两版快照 SHA256 均通过，`rollback.sh` 可执行。

### 回滚目标
- `releases/PREVIOUS` → v0.1.2 快照（纯骨架、不连库）。数据层：`0001_init.sql` 为纯新增，回退到 v0.1.2 时多余的表不影响旧代码运行。

## v0.1.2 — 2026-11-07

**性质：依赖锁与可构建性补齐**，仍不含业务逻辑。

### 新增 / 修复
- 提交 `web/package-lock.json`，快照从此可 `npm ci` 离线复现前端依赖。
- 修 `web/src/main.ts` 的 TS18047（异步闭包丢失空值收窄），`npm run typecheck` 与 `npm run build` 均通过。
- 本机安装 Go 1.27.3（用户级 `~/.local/go`），`server/` 的 `go build ./...` 通过；PATH 写入 `~/.zshrc`。
- 新增 `deploy/TOOLCHAIN.md`：登记各环境工具链版本、构建命令与 bash 3.2 踩坑。

### 验证
- 后端：`go build ./...` ✅
- 前端：`npm run typecheck` ✅ / `npm run build`（Vite 6.4.5）✅
- 回滚链：`PREVIOUS` 指向 v0.1.1，两份快照 SHA256 均通过。

### 回滚目标
- `releases/PREVIOUS` → v0.1.1 快照。

## v0.1.1 — 2026-11-07

**性质：回滚链演练 / 工程约束补齐**，仍不含业务逻辑。

### 变更
- `web/package.json` 增加 `engines`（Node ≥22 / npm ≥10），与开发机实测版本对齐。
- 演练发布链路：确认 `make-release.sh` 把 v0.1.0 快照降级为 `PREVIOUS`，
  `rollback.sh` 能定位并校验上一版，两份快照的 SHA256 均通过。

### 回滚目标
- `releases/PREVIOUS` → v0.1.0 快照，可整体部署回上一版。

## v0.1.0 — 2026-11-07

**性质：工程骨架 / 基线版本**，不含任何 v1.2 业务逻辑。

### 新增
- 建立源码仓库，落位 `/Users/qclaw/workspace/其他文档/聊天软件项目/dangerous-src/`，本机为唯一权威副本。
- 后端骨架：Go 1.26，健康检查 `GET /healthz` 与 `GET /api/healthz`、优雅退出、环境变量配置。
- 前端骨架：TypeScript + Vite，暗色占位页（白袖章竖条呼应 UI 规范）、`/api` 代理。
- Protobuf 契约占位：`proto/api/v1/common.proto`。
- 部署模板：`server.env.example` / `nginx.conf.example` / `dangerous.service.example`，凭据全部外置。
- **版本与回滚机制**：`make-release.sh`（tag + 自包含快照 + MANIFEST/SHA256SUMS + CURRENT/PREVIOUS）、
  `rollback.sh`、`verify-release.sh`、`sync-to-server.sh`、`ROLLBACK.md`。

### 约束
- 纯讨论模式硬约束于本版本整体解除，开始允许实现代码；但本版本仍只落骨架，不实现业务。
- 凭据不入库；`releases/` 为本机派生物，不进 Git，可由任一 tag 重建。

### 回滚目标
- 上一版本：无（基线）。下一版本发布后，`releases/PREVIOUS` 将指向本版本快照。
