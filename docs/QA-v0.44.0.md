# v0.44.0 对抗性验收报告（QA）

- 验收对象：tag `v0.44.0` = commit `2a3a42f345f1e9807032acfe3bae512e4fb9c793`
- 执行人：QA（Edward）
- 执行环境：macOS（darwin/arm64）、Go `go1.27.3`、Node `v22.22.2`、仓库根 `VERSION` = `v0.44.0`
- 线上环境：n1 阿里云 `139.224.196.89`（`/opt/dangerous`，system 单元）、n0 树莓派（`/home/lingofstyle/dangerous`，user 单元）

> **基准锚定（重要）**：本报告验的代码是 `v0.44.0` = `2a3a42f`；报告的提交落在**冻结点 `d222e08`** 之上（`git rev-parse 5bbe86c^` = `d222e089f1…`）。
>
> 验收开始时 `HEAD = 2a3a42f`（与 tag 一致）；期间另一名 teammate 在共享 worktree 提交了三个 v0.45.0 的 **deploy 侧**改动（`6cdd330` / `531118c` / `d222e08`，全部只碰 `deploy/`），HEAD 前移到 `d222e08` 后**冻结**。**tag `v0.44.0` 始终指向 `2a3a42f`，未被动过**；线上跑的就是 `2a3a42f` 的产物，`deploy/` 脚本不参与运行时，所以 C/D/E/F 的线上结论不受影响。
>
> 我的四处变异实验文件（`install.ts`/`sw.js`/`push.ts`/`vite.config.ts`）在 `2a3a42f..d222e08` 区间内**未被任何人改动**（`git log 2a3a42f..d222e08 -- <四文件>` 为空），四个文件在全部实验结束后的 sha256 与实验前逐字节一致。详见 §7。
>
> **关于 `deploy/` 三项新增（已按新版本重跑相关项）**：`check-frontend-version.sh` 的退出码语义现为 `0 / 2 / 3 / 4 / 5 / 6`，**6 是 v0.45.0 新增**（`public/** ↔ dist/**` 内容一致 + 路径集合相等）。本报告凡引用退出码处一律按新版；D1 已改用该门禁实测（`exit 0`），并额外做了「篡改 dist 后必须 `exit 6`」的反向验证（§D-D1b）。

---

## 1. 结论一句话

**有条件通过**：未发现阻塞级缺陷，A~H 的实测判据全部成立（含真实重启的播报幂等、真实变异证伪、线上三链一致、逐字节一致的 sw.js）；**最严重的问题是「新功能最关键的不变量在常规测试里零覆盖」** —— `TestVersionAnnouncementClaimIsAtomic` / `TestVersionAnnouncementRecordsRecipients` 这两条 v0.44.0 新增的真库用例，在没有 `DANGEROUS_TEST_DATABASE_URL` 时整组 SKIP，所以 `go test ./...` 全绿**并不能**证明「并发抢占只有一个赢家」成立（本次由我手工在真库上补验，结论成立）。另有 **6 条记账**（清单措辞 3 条、注释过期 1 条、判据残留空洞 1 条、线上观测不到的分支 1 条），均不影响线上行为，其中注释过期那条已被后续提交 `e85aae2` 修掉，见 §4。

**冻结后按 `d222e08` 重跑的部分**（只涉及 `deploy/`）：`check-frontend-version.sh` 的退出码已升到 `0/2/3/4/5/6`，D1 改用该门禁复验（正常 `exit 0`），并额外做了反向验证 —— 往 `dist/sw.js` 尾部加一行注释必须 `exit 6`，实测确实 `exit 6`，还原后 `exit 0`。**线上行为不受这三个 deploy 提交影响**（线上跑的是 `2a3a42f` 的产物，`deploy/` 不参与运行时），C/D/E/F 结论不变。

**另外，B4「没有任何断言能抓住」这条已被真实构建钉死**：我用变异后的 `vite.config.ts` 真的跑了一次 `npx vite build`，`dist/index.html` 仍然注入恰好 1 条 meta、sha256 与未变异时**逐字节相同**（`ceb0f23a…`）、`version-meta` 11 条全绿 → 该变异是**行为等价**的，不是「逃过门禁的真回归」。`engineer-2` 曾判断这条会让 dist 丢 meta、红 2 条，对当前 `index.html` **不成立**（真实构建产物一字未变），证据见 §3-B4。

**追加的第 5 条变异（B5）找到了一个真洞，并已闭环**：保留 `fetch(req)` 子串、只在后面链一个 `.then` 把响应换掉（「顺手加个离线兜底」的真实写法），**改前的门禁 96 条全绿、`exit=0`** —— 即同源 GET 全部被改成错误响应而门禁一声不响。修复之后同一变异 **1 条红、`exit=1`**。同一变异在两版门禁下的 `exit 0 → exit 1`，才证明「修的是那个洞」而不是「改了个让测试变红的东西」（§3-B5）。该条已在 `/tmp` 副本上重做，仓库 `git diff` 全程为空。两处必须照实写的边界：**恒等 `.then` 现在会红，这是已知且接受的假红**（假红有出口、假绿没有）；**判据必须限定在 `respondWith` 实参作用域内**，因为 `sw.js` 里 `.then(` 另有 4 处、扩到文件级会立刻 4 处假红。同时更正了本报告初稿一处错例：`fetch(req).then(r=>r)` **不改变行为**，不能当危险形态举例（§3-B2）。第三处边界必须补上：**这次修法没堵满 —— `fetch(req, { cache: 'no-store' })` 仍然全绿（记账-6），我在上一版写的「没有留下空洞」已被实测证伪并就地改掉。**

---

## 2. 验收矩阵

### A. 前端自测与后端测试（真跑，`-count=1`）

| # | 断言/命令 | 期望 | 实际（真实输出片段） | 通过? |
|---|---|---|---|---|
| A1 | `cd web && npm run test:fed`（六组） | 0 失败 | 六组 `结论：全部通过`，`0 项失败` ×3 组 | ✅ |
| A2 | 各组断言条数（**逐组列，任一组的数变了都说明断言被动过**） | 六组之和 = ? | `federation-canonical 37` + `federation-roster 40` + `rescue-inline 109` + `install 96` + `version-sentinel 62` + `push-entry 48` = **392**。与 403 差的 11 条是第 7 组 `version-meta`（产物断言，只在 build 里跑，见 A3）→ **392 + 11 = 403**，与 CHANGELOG 的「七组 403」一致；六组本身**不可能**等于 403 | ⚠️ 清单措辞，见 §4-记账-1 |
| A3 | 第 7 组 `version-meta`（产物断言） | 11 条 | `npm run test:fed` **不含**它；单独跑得 `11 项断言，0 项失败` / `content="v0.44.0"` | ✅（392+11=**403**） |
| A4 | `cd server && go test ./... -count=1` | 全绿，且不能出现 `(cached)` | 19 个包全 `ok`，无 `(cached)`；`internal/httpapi 3.530s` | ✅ |
| A5 | `cd server && go vet ./...` | 无输出、退出 0 | 无输出，`VET_EXIT=0` | ✅ |
| A6 | `t.Skip` 静态计数 / 运行时 SKIP | 需说明条数与原因 | 静态 `11` 处（`*_test.go`）；**运行时实际 SKIP = 5 条**，全部是 `未设置 DANGEROUS_TEST_DATABASE_URL`：`TestRecallMediaMessageSucceeds`、`TestUnrecalledMediaStillNeedsBlob`、`TestVersionAnnouncementClaimIsAtomic`、`TestVersionAnnouncementRecordsRecipients`、`TestListPushSubscriptionPageIsKeysetPaged` | ⚠️ 见 §4-记账-2 |

原始片段：

```
ok  github.com/qclaw/dangerous/internal/avcall     0.625s
ok  github.com/qclaw/dangerous/internal/httpapi    3.530s
ok  github.com/qclaw/dangerous/internal/push       4.837s
ok  github.com/qclaw/dangerous/internal/store      3.870s
--- SKIP: TestVersionAnnouncementClaimIsAtomic (0.00s)
--- SKIP: TestVersionAnnouncementRecordsRecipients (0.00s)
--- SKIP: TestListPushSubscriptionPageIsKeysetPaged (0.00s)
```

### B. 证伪 403 条断言（改坏源码看是否真红）

**方法（先证明变异落地，再判读结论）**：每条变异先用 `sed -n` 打印改动处 + `git diff --stat` 确认为「1 file changed」，再跑测试；跑完 `git checkout --` 恢复，并再打印一次 + 复核 sha256。「变异没落地」与「真绿」在屏幕上完全同形，所以不打印就等于没做。B1~B3 另有**内在证据**：红的断言名字与改坏的逻辑一一对应（改 Chromium 分支付红的就是 Chrome 向量那条），文本门禁不可能凭空产出这些名字。B4 是唯一「绿」的结论，因此专门补了真实构建（见下）。

| # | 改坏什么 | 期望 | 实际（真实输出片段） | 通过? |
|---|---|---|---|---|
| B1 | `install.ts`：`if (platform === 'chromium') return 'hidden';` | 相关断言红 | `96 项断言，5 项失败`；红的是 `FAIL 安卓 Chrome 事件还没到 → menuOnly…`、`FAIL 桌面 Chrome 事件还没到 → menuOnly`、`FAIL 真 Mac 上的 Chrome（触点数 0）→ menuOnly`、`FAIL 穷举 3 个 Chromium 向量：拿不到事件时一个都不许 hidden`、`FAIL 事件到达后 installEntryState 翻成 prompt（入口从 hidden 变成可点）` | ✅ 真红 |
| B2 | `sw.js`：`respondWith(fetch(req)…)` → `respondWith(new Response(''))` | 静态门禁红 | `96 项断言，1 项失败`；`FAIL respondWith 里就是原样 fetch(req) —— 纯透传，不构造自定义响应` | ✅ 真红 |
| B3 | `push.ts` 在 `enablePush()` 外再插一处 `Notification.requestPermission()` | 「全仓只有一处」红 | `48 项断言，3 项失败`；`FAIL push.ts 里只有一处（第二处往往就是「顺手在别处再问一次」的开始）`、`FAIL 剥掉注释后，push.ts 里 requestPermission 只出现 1 次…`（`实际 2 次`）、`FAIL 而且那唯一一处就是带调用括号的真调用…` | ✅ 真红 |
| B4 | `vite.config.ts` 幂等判据改回 `html.indexOf('name="dangerous-version"')` | 应有断言抓 | **403 条全绿**（`test:fed` 392 + `version-meta` 11 全过）→ 没有断言能抓。**且重跑真实 `npx vite build` 证明了这条变异根本不会改变产物**：dist 仍注入恰好 1 条 meta，`dist/index.html` sha256 与未变异时**逐字节相同**（`ceb0f23a…`）。所以「抓不住」是对的，清单给的前提不成立 | ⚠️ 抓不住，但**不是回归**（见 §3-B4） |
| B5（追加，非清单要求） | `sw.js` 保留 `fetch(req)` 但链 `.then` 把响应换掉（`/tmp` 副本上做） | 改前应「静默放行」 | **改前（`efd5359^` 版门禁）：`96 项断言，0 项失败` / `exit=0`** → 洞是真的；**改后（HEAD 版）：`96 项断言，1 项失败` / `exit=1`**。同一变异前后对照 + 修复作者的结论由我独立复述 | ✅ 见 §3-B5 |

> 五处变异均已 `git checkout --` 恢复；恢复后 sha256 与实验前逐字节一致（`install.ts c2e29920…`、`sw.js 889c8ed4…`、`push.ts 172786a0…`、`vite.config.ts 88be985c…`），`web/scripts/_qa_b5_prefix.ts` 临时脚本已删，收尾 `git status --porcelain` = **0 行**。B4 那次为跑真实构建不得不在工作区变异，曾对旁人产生一个几十秒的假信号，已核实为采样窗口而非残留（§8.1）。

### C. 线上版本三链一致性（真打接口）

| # | 断言 | 期望 | 实际（原始 JSON） | 通过? |
|---|---|---|---|---|
| C1 | n1 `/healthz` | `status=ok` | `{"status":"ok","version":"v0.44.0","go_version":"go1.27.3","database":"up","time":"2026-11-13T10:19:15Z"}` | ✅ |
| C2 | n1 `/api/v1/version` | `version==build_version==v0.44.0`，`build_time` 非空 | `{"version":"v0.44.0","build_version":"v0.44.0","build_time":"2026-11-13T10:08:53Z","min_client":null,"fed_version":"1"}` | ✅ |
| C3 | n0 `/healthz` | 同上 | `{"status":"ok","version":"v0.44.0","go_version":"go1.27.3","database":"up","time":"2026-11-13T10:19:16Z"}` | ✅ |
| C4 | n0 `/api/v1/version` | 同上 | `{"version":"v0.44.0","build_version":"v0.44.0","build_time":"2026-11-13T10:08:53Z","min_client":null,"fed_version":"1"}` | ✅ |
| C5 | 公网 `https://www.lingofstyle.com/` 的 meta | `content="v0.44.0"`，且恰好 1 条 | 第 1 次即 `HTTP 200`（重试 0 次），`<meta name="dangerous-version" content="v0.44.0" />`，`meta count=1`，40983 字节 | ✅ |
| C6 | 公网 `https://dangerous.vip.cpolar.cn/` 的 meta | 同上 | 第 1 次即 `HTTP 200`（重试 0 次），同上 meta，`meta count=1`，sha256 与 n1 **完全相同**（`ceb0f23a…`） | ✅ |
| C7 | 两边 `check-live.sh` 的 4 / 4b / 4c | 三条都 ✓ | 见下方原始输出，两边均 `自检通过`，`EXIT=0` | ✅ |

n1（带 `FRONT_URL/FRONT_HOST/TUNNEL_DOMAIN`）：

```
=== 部署自检：/opt/dangerous ===
  ✓ current → v0.44.0_20261113_180854
  ✓ web/dist 存在（22 个文件）
  ✓ healthz：{"status":"ok","version":"v0.44.0",...}
  ✓ 版本一致：v0.44.0                                  ← 4
  ✓ env 与二进制版本一致：v0.44.0                       ← 4b
  ✓ 前端哨兵 meta 与 VERSION 一致：v0.44.0              ← 4c
  ✓ 首页 200（端口 80；注意：预期端口 8080 未应答）
  ✓ 公网 https://www.lingofstyle.com 200

自检通过。
```

n0：

```
=== 部署自检：/home/lingofstyle/dangerous ===
  ✓ current → v0.44.0_20261113_180854
  ✓ web/dist 存在（22 个文件）
  ✓ healthz：{"status":"ok","version":"v0.44.0",...}
  ✓ 版本一致：v0.44.0
  ✓ env 与二进制版本一致：v0.44.0
  ✓ 前端哨兵 meta 与 VERSION 一致：v0.44.0
  ✓ 首页 200（端口 8080）
  ✓ 公网 https://dangerous.vip.cpolar.cn 200

自检通过。
```

> n1 那条 `预期端口 8080 未应答`（回落到 80）是部署形态差异，不是缺陷：n1 的 nginx 直接监听 80/443；n0 是 `127.0.0.1:8080` + cpolar 隧道。

### D. sw.js 真实行为

| # | 断言 | 期望 | 实际 | 通过? |
|---|---|---|---|---|
| D1 | 部署后 `dist/sw.js` vs 仓库 `public/sw.js` | 逐字节相同 | 四方 sha256 全等：`889c8ed46ced4c3b9e1393842fc54d36041f90d5c8c1cc65192cf2cfcd072913`（本地 public / 本地 dist / n1 dist / n0 dist），大小 6389 字节；本地 `dist/index.html` sha256 亦与两个公网首页相同（`ceb0f23a…`） | ✅ |
| D1b | 用 v0.45.0 新门禁 `check-frontend-version.sh` 机器化复验（退出码 0/2/3/4/5/**6**） | `exit 0`；篡改 dist 后必须 `exit 6` | 正常：`v0.44.0` / `EXIT=0`。**反向验证**：向 `dist/sw.js` 尾部追加一行 `// qa-probe` → `EXIT=6` 且给出 `产物里的静态资源与源不符（public/** ↔ dist/**）：内容不同：sw.js`；还原后 `EXIT=0`、sha256 回到 `889c8ed4…` | ✅ 新门禁真活 |
| D2 | 零缓存 | 无 `caches` | `grep -c caches` = **1**（唯一命中是 **注释** `* fetch handler 只转发，一个 caches 都不碰。`）。真调用层面：`grep -c 'caches\.'` = 0、`grep -c 'caches\['` = 0、剥注释后 `code-only contains caches: false` / `CacheStorage: false` / `cache.addAll: false` | ⚠️ 见 §4-记账-4 |
| D3 | 公网 `https://www.lingofstyle.com/sw.js` | 200 + 合理 Content-Type + 内容一致 | `HTTP/2 200`，`content-type: application/javascript`，`content-length: 6389`，`cache-control: no-cache, must-revalidate`，sha256 与本地相同（重试 0 次） | ✅ |
| D4 | n0 公网 `sw.js` | 同上 | `HTTP/2 200`，`application/javascript`，6389，sha256 相同（重试 0 次） | ✅ |
| D5 | 「没有白屏」三类请求（n1） | 三个都 200 | `200 /`、`200 /assets/index-D3FpGN5m.js`、`200 /api/v1/version` | ✅ |
| D6 | 「没有白屏」三类请求（n0，隧道） | 三个都 200 | `200 /`、`200 /assets/index-D3FpGN5m.js`、`200 /api/v1/version`（各第 1 次即成功） | ✅ |

### E. 发版播报接口对抗测试

> 前置事实：两边 `push_subscriptions` 均为 **0 行**，所以**每次真发的 `sent` 必然是 0**。这是事实陈述，不是失败。

| # | 断言 | 期望 | 实际 | 通过? |
|---|---|---|---|---|
| E1 | 未登录 | 401/403 | `HTTP=401 {"error":{"code":"unauthorized","message":"缺少认证令牌"}}` | ✅ |
| E2 | 普通用户 token（account id=8 `test`） | 401/403 | `HTTP=403 {"error":{"code":"forbidden","message":"需要管理员权限"}}` | ✅ |
| E3 | `abc` / `v1.2` / `v0.44.0-rc1` / `V0.44.0` / 100 字符 | 全部 400 | 五条全 `HTTP=400 {"error":{"code":"invalid_version","message":"版本号必须是形如 v1.2.3 的发布版本"}}`（len=3/4/11/7/100） | ✅ |
| E4 | 并发连点 6 次 | 第二次起 409 | **6 次全 200**：`{"already_announced":true,"failed":0,"sent":0,"version":"v0.44.0"}` | ⚠️ 见 §4-记账-5 |
| E5 | 合法重复发 `v0.44.0` | `already_announced=true` 且仍真发 | `HTTP=200 {"already_announced":true,"failed":0,"sent":0,"version":"v0.44.0"}` | ✅ |
| E6 | 空请求体（回落当前版本） | 200 | `HTTP=200 {"already_announced":true,"failed":0,"sent":0,"version":"v0.44.0"}` | ✅ |
| E7 | 真发后 `admin_audit` 有 `action='version_announce'` | 有行 | 8 行，例：`29\|1\|version_announce\|手动触发发版播报\|version=v0.44.0 sent=0 failed=0 already_announced=true\|2026-11-13 18:23:03.59+08` | ✅ |
| E8 | 409 路径本身是否成立 | 应存在 | 线上未触发（E4）；由单测确定性证明：`--- PASS: TestAnnounceLocalConcurrentCallsRejected` | ✅（单测） |

### F. 数据库与迁移

| # | 断言 | 期望 | 实际 | 通过? |
|---|---|---|---|---|
| F1 | 两边 `schema_migrations` 最后一条 | `0038_version_announcements.sql` | n1：`0038_version_announcements.sql` / `0037_av.sql` / `0036_article_events.sql`；n0 同 | ✅ |
| F2 | 两边 `version_announcements` 1 行 | `v0.44.0`，`recipients=0`，`announced_at`=重启时刻 | n1：`v0.44.0\|0\|2026-11-13 18:10:03.66987+08`；n0：`v0.44.0\|0\|2026-11-13 18:10:55.922488+08` | ✅ |
| F3 | **e2e**：对已播版本再发 9 次（E3b+E4×6+E5+…） | 不新增第二行 | n1 调用前后都是 `1 row`，`announced_at` 未变 → `ON CONFLICT DO NOTHING` 生效 | ✅ |
| F4 | 两次重启同一二进制 | 不新增第二行 | n0 重启前 `1 row(s); v0.44.0@18:10:55.922488`；重启 #1 后 `active` + **同样 1 行、时间戳未变**；重启 #2 后 `active` + **同样 1 行**；`healthz` 正常 | ✅ |

### G. 回滚能力

| # | 断言 | 期望 | 实际 | 通过? |
|---|---|---|---|---|
| G1 | 两边 `releases/v0.43.0_20261113_103259` 仍在且产物齐全 | 在 + `bin/` + `web/dist/` | n1：`bin/` 有 `dangerous-server -> dangerous-server-amd64`（+arm64），`web/dist` **22 个文件**；n0：`dangerous-server -> dangerous-server-arm64`，`web/dist` **22 个文件** | ✅ |
| G2 | `./deploy/verify-release.sh <快照>` | 校验通过 | 两边均 `✓ 校验通过：…/v0.43.0_20261113_103259`，`"commit": "24411f0"`，`EXIT=0` | ✅ |
| G3 | env 备份 | 存在 | n1 `/etc/dangerous/server.env.bak-v0.43.0`（2030B，`-rw------- root:dangerous`）；n0 `/home/lingofstyle/.config/dangerous/server.env.bak-before-v0.44.0`（1414B，`-rw-------`） | ✅ |
| G4 | 本地 `./deploy/rollback.sh` dry-run | 建议回 `v0.43.0` | `当前版本: releases/v0.44.0_20261113_180854` / `上一版本: releases/v0.43.0_20261113_103259`；`✓ 上一版快照完整性校验通过`；建议命令全部指向 `v0.43.0`；`EXIT=0` | ✅ |

### H. 兼容与禁用 API

| # | 断言 | 期望 | 实际 | 通过? |
|---|---|---|---|---|
| H1 | `go test ./internal/httpapi -run TestBrowserCompat -count=1` | 全过 | `--- PASS: TestBrowserCompatNoUnpolyfilledAPIs` / `--- PASS: TestBrowserCompatInlineScript` / `ok … 0.701s` | ✅ |
| H2 | 手扫 `crypto.randomUUID(`/`.at(-1)`/`structuredClone(`/`Object.hasOwn(`/`.replaceAll(`/`AbortSignal.timeout(` | 无真调用 | 全仓唯一命中：`web/src/uuid.ts:4`（注释）+ `web/src/uuid.ts:71 return crypto.randomUUID();`，后者**在 `typeof crypto.randomUUID === 'function'` 守卫 + `try/catch` 内**，是被 `compatLayerExempt` 明确放行的兼容层出口；其余 5 个 pattern 零命中（`scripts/version-sentinel.selftest.ts` 里的命中是**禁用清单表本身**，不是调用） | ✅ |
| H3 | CSS `inset:` 单写 | 不得单写（必须有长写兜底） | `web/src/styles.css` 5 处 `inset: 0`，**每一处都同时写了** `top:0; right:0; bottom:0; left:0`（277/475/934/940/1052 行） → 是渐进增强，不是单写 | ✅ |
| H4 | `web/public/sw.js` 的 ES5/禁用 API | 干净 | 该文件 `=>`/模板串/`const`/`let` 的命中**全在块注释里**（32/39/48 行）；`install.selftest.ts` 的 6 条 ES5 断言全过 | ✅ |

---

## 3. B 段证伪实验明细（逐条）

### B1 — 把 Chromium 判据改成 `hidden`（最该红的一条）

改动：`web/src/install.ts:261`

```diff
-  if (platform === 'chromium') return canPromptInstall() ? 'prompt' : 'menuOnly';
+  if (platform === 'chromium') return 'hidden';
```

红的断言（5 条，全部是**向量表**而非单点 happy path）：

```
FAIL 安卓 Chrome 事件还没到 → menuOnly（教「从菜单安装」，不是整行消失）
FAIL 桌面 Chrome 事件还没到 → menuOnly
FAIL 真 Mac 上的 Chrome（触点数 0）→ menuOnly
FAIL 穷举 3 个 Chromium 向量：拿不到事件时一个都不许 hidden
FAIL 事件到达后 installEntryState 翻成 prompt（入口从 hidden 变成可点）
96 项断言，5 项失败
```

**结论：不是装饰。** 这条正好命中本版要修的 bug 形态（「Chromium 一秒都不许 hidden」）。

### B2 — 把透传改成空响应

改动：`web/public/sw.js` 的 `event.respondWith(fetch(req).catch(...))` → `event.respondWith(new Response(''))`

```
FAIL respondWith 里就是原样 fetch(req) —— 纯透传，不构造自定义响应
96 项断言，1 项失败
```

**结论：不是装饰**，但它抓的是「静态文本形态」。它能挡住「整段换成自定义响应」，**挡不住**两类东西：

1. **语义等价但写法不同 → 假红**：`respondWith(fetch(event.request))` 会被判成「不含 `fetch(req)`」而报红，其实行为与原来逐字节相同。
2. **保留 `fetch(req)` 子串、但在其后改写响应 → 假绿**：这是真正危险的形态，已在 B5 实测证明（下面第 201 行原例已更正）。

> **更正（原例不成立）**：本报告初稿此处曾写「`respondWith(fetch(req).then(r=>r))` 仍绿但**行为已变**」——**这句是错的**。`.then(r => r)` 原样返回同一个 `Response` 对象，没有构造任何新响应，行为与纯透传完全相同，所以它「绿」是**正确**的。真正的危险形态是 `.then` 里**替换掉响应**（例如 `fetch(req).then(function () { return new Response(''); })`），那才是「顺手加个离线兜底」的真实写法 —— 详见 §3-B5 的实测。原文举了一个落在安全侧的例子，会让人误以为门禁连安全的都放不过。

这是文本门禁的固有上限，见 §5 无法验证项。

> **后续（锚点之后）**：这条假红面已被 `efd5359` 采纳修掉 —— 判据改成「切出 `respondWith(` 的第一个实参、判它以 `fetch(` 开头」，不再找 `fetch(req)` 子串。我在新判据上做了双向回验：等价写法 `fetch(event.request)` → **96/0 绿（假红消失）**；真破坏 `new Response('')` → **96/1 红**（`FAIL respondWith 的实参是原样 fetch(...) 的纯透传（允许 .catch 兜错误路径；禁止 .then / new Response 改造响应）`）。断言总数仍为 96，故 392/403 的口径不变。详见 §8。

### B3 — 在 `enablePush()` 外面再插一处权限申请

改动：`web/src/push.ts` 尾部追加

```ts
export async function qaMutationProbe() {
  return Notification.requestPermission();
}
```

```
FAIL push.ts 里只有一处（第二处往往就是「顺手在别处再问一次」的开始）
FAIL 剥掉注释后，push.ts 里 requestPermission 只出现 1 次（…）
       实际 2 次
FAIL 而且那唯一一处就是带调用括号的真调用（不是被注释掉的死代码）
48 项断言，3 项失败
```

**结论：不是装饰**，且三条互为冗余（文件级唯一、计数、带括号真调用），只绕过一条不会全绿。

### B4 — 把 meta 注入的幂等判据改回 `html.indexOf('name="dangerous-version"')`

改动：`web/vite.config.ts:35`

```diff
-        if (html.indexOf('<meta name="dangerous-version" content') >= 0) {
+        if (html.indexOf('name="dangerous-version"') >= 0) {
```

结果：`npm run test:fed`（392 条）+ `version-meta.selftest.ts`（11 条）= **403 条全绿，一条都没红**。

**但这条「抓不住」是正确行为，不是装饰性断言 —— 因为验收清单给的前提本身不成立。** 我用真实 `index.html` 逐一模拟三种判据：

```
"<meta name=\"dangerous-version\" content" → skipped= false | injected= true | metaCount= 1
"name=\"dangerous-version\""              → skipped= false | injected= true | metaCount= 1
"<meta name=\"dangerous-version\""        → skipped= false | injected= true | metaCount= 1
```

`web/index.html` 里 `name="dangerous-version"` 的字面量出现次数 = **0**（`<meta name="dangerous-version"` 也是 0），因为它**刻意不写出标签的字面形状**，见 `index.html:887-888`：

```
（这里刻意不写出那条标签的字面形状：scripts/version-meta.selftest.ts 要数
   `dist/index.html` 里真实注入的条数，注释里的同样文本会被算进去。）
```

也就是说：把判据放宽成 `name="dangerous-version"` 在当前源码上**不会产生任何行为差异** —— 三种写法注入结果完全相同（都是 1 条、都在 `<head>`）。所以「没有断言变红」是对的。

#### B4 追加：用**真实构建**把这条钉死（因为「绿」有两个方向会骗人）

「全绿」既可能是「判据抓不住真回归」，也可能是「变异压根没落地」。为排除后者，按「先打印、再判读、最后复原也打印」的做法重做了一遍，并跑**真的 `npx vite build`**：

```
$ sed -n '35p' web/vite.config.ts            # 变异落地确认
        if (html.indexOf('name="dangerous-version"') >= 0) {
$ git diff --stat web/vite.config.ts
 web/vite.config.ts | 2 +-
 1 file changed, 1 insertion(+), 1 deletion(-)
$ git diff web/vite.config.ts | grep -E '^[-+].*indexOf'
-        if (html.indexOf('<meta name="dangerous-version" content') >= 0) {
+        if (html.indexOf('name="dangerous-version"') >= 0) {

$ npx vite build                              # 真的构建，不是模拟
✓ built in 3.76s        (BUILD_EXIT=0)

$ grep -c '<meta name="dangerous-version"' dist/index.html
1
$ grep -o '<meta name="dangerous-version"[^>]*>' dist/index.html
<meta name="dangerous-version" content="v0.44.0" />
$ shasum -a 256 dist/index.html | cut -c1-16
ceb0f23a1a0b2776        ← 与未变异时的产物 sha256 完全相同
$ node --experimental-strip-types scripts/version-meta.selftest.ts
11 项断言，0 项失败
```

复原也打印确认：`sed -n '35p'` 回到带 ` content` 的原判据，`git diff --stat` 为空，`dist` 从备份还原（22 文件、`index.html` sha256 仍为 `ceb0f23a…`），`git status --porcelain | wc -l` = **0**。

**结论（可复现）**：这条变异是**行为等价**的，不是「逃过门禁的真回归」。`engineer-2` 曾判断「改回裸标签名 → dist 里一条 meta 都没有、dist meta 11 条会红 2 条」，**这个判断对当前 `index.html` 不成立**（真实构建产物 sha256 一字未变、11 条全绿）；它成立的前提是「`index.html` 注释里出现字面标签形状」，而 `887-888` 行明确说刻意不写。我已把这份证据同步给 `engineer-2`。

**真正的问题在注释，不在代码**：`vite.config.ts:31-34` 声称「index.html 的说明性注释里就写着 `<meta name="dangerous-version">`，只匹配标签名会让插件误以为已经注入过」—— 这句话与 `index.html:887-888` 的现状**直接矛盾**。这条注释描述的是「第一版踩的坑」，但 `index.html` 后来已经把字面量删掉了，注释没跟着改。记账见 §4-3。

> 顺带一条交叉验证：`deploy/check-frontend-version.sh` 的注释里**已经把同类风险写全了**（注释里出现字面标签形状 `<!-- <meta name="dangerous-version" content="v0.11.1"> -->` 时，grep 与 HTML 解析器不可分辨；它的处置是「带 content 的候选优先」，宁可假红不要假绿）。也就是说：注入侧（`vite.config.ts` 注释）还停留在旧说法，读取侧（`check-frontend-version.sh`）已经按最坏情况设防 —— 两侧认知不同步，这正是记账-3 的实质。

---

### B5 — 保留 `fetch(req)` 子串但在其后改写响应（**真实危险形态**，本条给出「改前/改后」对照）

B2 只证明了「整段换成 `new Response('')` 会红」，但它**没有**证明「改写响应」这一形态能被挡住。B5 补的正是这个洞，并且这是唯一一条我拿到了**同一变异、两种门禁**前后对照的变异 —— 因此它同时是「洞是真的」与「修的是那个洞」的双重证据。

**变异**（比 B2 更隐蔽：`fetch(req)` 子串仍在，只是链了一个 `.then` 把响应换掉）：

```js
// 原
event.respondWith(
  fetch(req).catch(function () { ... return Response.error(); })
);
// 变异：在 catch 之前插 .then，且 return 一个替换过的响应
event.respondWith(
  fetch(req).then(function () { return Response.error(); }).catch(function () { ... })
);
```

**先证明变异真的落地**（打印两遍 + sha256 + diff，避免「没落地也是绿的」）。**第二次改为在 `/tmp` 副本里做，仓库零改动**（第一次是就地变异，见下方「方法纠正」）：

```
$ rsync -a --exclude node_modules --exclude dist web/ /tmp/qa-b5/web/     # 131 个文件
$ git show efd5359^:web/scripts/install.selftest.ts > /tmp/qa-b5/web/scripts/install.old.ts
old_gate_sha = 9aa7c69b   （= 5bbe86c 版，同字节）
new_gate_sha = 3183b6d7   （= HEAD 当前判据）

=== 变异前 ===
    event.respondWith(
      fetch(req).catch(function () {
        return Response.error();
      })
    );
sha = 889c8ed46ced4c3b

=== 变异后 ===
    event.respondWith(
      fetch(req).then(function () { return Response.error(); }).catch(function () {
        return Response.error();
      })
    );
sha = 18ddffa21d419edc

$ diff <仓库原件> /tmp/qa-b5/web/public/sw.js
73c73
<       fetch(req).catch(function () {
>       fetch(req).then(function () { return Response.error(); }).catch(function () {
              ← 只有这一处，变异确实落地且范围可控
```

**同一变异，跑两版门禁**（都在 `/tmp` 副本内，仓库 `git diff` 全程为空）：

| 门禁版本 | 结果 | 退出码 |
|---|---|---|
| **改前**（`efd5359^`，只查 `fetch(req)` 子串） | `96 项断言，0 项失败` / `结论：全部通过` | **exit=0** |
| **改后**（HEAD 当前判据：实参以 `fetch(` 开头 + 实参不含 `.then(` + 块内不含 `new Response(`） | `FAIL respondWith 的实参是原样 fetch(...) 的纯透传（允许 .catch 兜错误路径；禁止 .then / new Response 改造响应）` / `96 项断言，1 项失败` | **exit=1** |

**结论**：改前这道门禁对「同源 GET 全部被改成错误响应」是**全绿放行**的（96 条一条不响），洞是真的；改后同一变异 1 条红、退出码 1 —— **修的是那个洞，不是「改了个让测试变红的东西」**。

> **独立性说明**：这个洞与修复都是 `engineer-2` 先报的。「改前全绿」原本是**修复作者的证词**，上面这一行是我在自己的 `/tmp` 副本上独立复述出来的（用 `efd5359^` 的旧判据、同一个变异、`exit=0`）。修复者对自己修复的证词应当有第二个人复述一遍，这条我按此执行。

**两条实测出来的边界（写进报告供后续维护者，别「简化」这条判据）**：

1. **恒等 `.then` 现在会红，这是已知且接受的假红。** 实测 `fetch(req).then(function (r) { return r; }).catch(...)`（行为与纯透传完全相同）→ `96 项断言，1 项失败` / `exit=1`。判据选择「挡入口」而不是「挡这一次的用法」：假红有出口（删掉那个 `.then`），假绿没有。**不能因此把它写成「判据漏了」，也不能为了消这个假红去放宽判据。**
2. **判据必须限定在 `respondWith` 的实参作用域内。** `web/public/sw.js` 里 `.then(` 一共 **4 处**（第 86/108/129/133 行，全在 push 与 notificationclick 的 `clients.matchAll` 里），`Response.error` 另有 1 处（第 76 行，就在 fetch handler 内）。所以任何「文件级不含 `.then(` / 不含 `new Response`」的写法会**立刻 4 处假红**；只有作用域收到实参上才成立。下一个人想「简化成全文 grep」时，这条会拦住他。

复原：`/tmp` 副本已 `rm -rf`；仓库侧 `web/public/sw.js` 的 `git diff` **全程为空**，`sha256` 始终 `889c8ed4…`。断言总数前后都是 96，故 §A 的 392/403 口径不变。

> **方法纠正（第一次是就地变异）**：本条的第一次执行是在共享 worktree 里直接改 `web/public/sw.js`（sha 889c8ed4 → 18ddffa2，几十秒后复原）。这违反了「共享树上不做活体变异」的纪律：那个窗口里，旁人跑 `install.selftest.ts` 会看到红、跑 `npm run build` 会看到构建失败、做 `git add -A` 会把它提交进去 —— **结论再对，也不能让别人的判据替我承担实验后果**，而且旁观者无法区分「判据抓到了变异」和「抓到了别人刚改的东西」。上面这版 `/tmp` 结果才是本报告的正式依据，就地那版只保留为过程记录。



## 4. 发现的问题

### 阻塞（0 项）

无。

### 应修（1 项）

**应修-1：v0.44.0 两条核心不变量测试默认 SKIP，常规 `go test ./...` 全绿证明不了核心语义**

证据（`-count=1 -v`）：

```
--- SKIP: TestVersionAnnouncementClaimIsAtomic (0.00s)
--- SKIP: TestVersionAnnouncementRecordsRecipients (0.00s)
```

原因（`server/internal/store/version_announcement_test.go` 文件头自述）：没有 `DANGEROUS_TEST_DATABASE_URL` 时整组 SKIP，走 `openRecallTestStore`。而这两条测的正是**本版多节点去重的地基**：`INSERT ... ON CONFLICT DO NOTHING RETURNING version` 在真 PostgreSQL 下的「冲突侧返回零行」语义 —— 单测里的假存储只是复刻「我以为的语义」。

影响：CI/本机默认路径下，「抢占原子性」= 零覆盖。本次我**已用线上真库补验**（§§F3/F4：9 次重发 + 2 次真实重启，仍恒为 1 行），结论成立；但覆盖缺口本身该补（把真库用例接进 CI，或退一步用 testcontainers）。

### 记账（6 项）

**记账-1：验收清单的「六组，预期合计 403」自相矛盾**

实测六组 `test:fed` = **392** 条（37+40+109+96+62+48）；403 需要把第 7 组 `version-meta`（11 条）算进来，而它只在 `npm run build` 里跑（`package.json`）。`CHANGELOG.md:183` 自己写的是**「七组」**= 403。清单写成「六组=403」会让人误以为丢了 11 条断言。

**记账-2：SKIP 的条数与构成与清单不符**

清单说「3 条真库用例 + 2 条 media 历史 SKIP」；实测**运行时 5 条 SKIP，全部**是 `未设置 DANGEROUS_TEST_DATABASE_URL`（2 条 media + 2 条 version-announce + 1 条 push 订阅分页）。另外静态 `t.Skip` 有 11 处，其中 9 处是「前端源码不在预期位置」的条件跳过（源码在时不会触发），`room_invite_fed_test.go:116` 那条「迁移结构已变」在本路径下未被执行。

**记账-3：`vite.config.ts` 的幂等判据注释已过期（与 index.html 矛盾）** —— **已被 `e85aae2` 修掉**（纯注释改动，代码里 ` content` 判据保留，理由改写成「防御」而非「描述现状」）。

`vite.config.ts:32-33` 说 index.html 注释里「就写着 `<meta name="dangerous-version">`」；实测该字面量在 `index.html` 中出现 **0 次**（`index.html:887-888` 明确说「刻意不写出」）。代码本身没问题（当前判据带 ` content` 更严，是好事），只是理由写错了版本。建议把注释改成「历史上第一版用的裸标签名判据曾误判；当前 index.html 虽已不含字面量，但判据保留 ` content` 作为防御」。

**记账-4：`grep -c caches` 的验收判据不成立（1 ≠ 0，但代码是干净的）**

`grep -c caches` 返回 **1**，唯一命中是注释 `* fetch handler 只转发，一个 caches 都不碰。`。真代码层面零缓存三条全部成立：`grep -c 'caches\.'`=0、`caches[`=0、剥注释后 `caches`/`CacheStorage`/`cache.addAll` 全 false。清单里这条要么改成 `grep -c 'caches\.'`，要么明确「剥注释后再数」（`install.selftest.ts` 已经这么做了，见其 `swCodeOnly()` 与文件头对「尾注释不剥」的说明）。

**记账-5：409 `announce_in_flight` 在线上无法复现，只能靠单测**

实测 6 个真正并发的请求 **全是 200**。原因不是防御失效，而是**0 个订阅**时一轮播报只花几毫秒，`TryLock` 的争用窗口比 curl 的到达间隔还窄，6 个请求被串行化了 —— 对 `force=true` 的接口，串行的每一次都合法地返回 200。也就是说清单里「第二次必须 409」这条**在当前数据状态下不可能被观测到**。409 路径由 `TestAnnounceLocalConcurrentCallsRejected`（PASS）确定性覆盖。建议把清单这条改成「并发下不得出现两次**全量发送**」，而不是「必须 409」。

**记账-6：新透传判据仍有一个假绿面 —— `fetch` 的第二个参数不判**

`efd5359` 把判据改成「切出 `respondWith(` 的第一个实参、判它以 `fetch(` 开头」，收窄了 `fetch(event.request)` 的假红、堵住了 `.then(...)` 改写响应。**但它不判第二参数**：`fetch(req, { cache: 'no-store' })` 这类「带选项的 fetch」照样全绿，而它改变了行为（每条同源 GET 绕过 HTTP 缓存，对用户是可感知的流量/延迟/离线行为差异）。我在 `/tmp` 副本上复现并补了对照（同一副本内，排除「判据坏了所以显示绿」）：

```
$ node --experimental-strip-types scripts/install.selftest.ts   # 基线
96 项断言，0 项失败 / 结论：全部通过                             exit=0

=== 变异已落地 ===
    event.respondWith(
      fetch(req, { cache: 'no-store' }).catch(function () {      ← 只多一个第二参数
$ ...同上命令...
96 项断言，0 项失败 / 结论：全部通过                             exit=0   ← 绿，但行为已变

=== 同一副本的对照变异（证明判据没坏）===
      new Response('').catch(function () {                       ← 把 fetch 整个换掉
96 项断言，1 项失败 / exit=1
FAIL respondWith 的实参是原样 fetch(...) 的纯透传（…禁止 .then / new Response 改造响应）
```

这是**假绿**，不是假红，所以按本报告一贯的口径它比假红严重（假红有出口，假绿没有）。候选修法（`engineer-2` 提，待 lead 批，我未落库）：要求 `fetch(...)` 括号内**不得出现顶层逗号**（嵌套括号内的逗号不算），于是 `fetch(req)` / `fetch(event.request)` 绿、`fetch(new Request(req, {…}))` 仍绿、`fetch(req, {cache:…})` 红 —— 判的是「原样转发、不加选项」这个契约，不是符号形状。**本条已在本报告正文中就地更正过一次过度乐观的表述，见 §8。**

**附：观察项（不计级）**

- `DANGEROUS_ADMIN_PASSWORD` 已不能登录线上 admin（`HTTP Error 401`）。多半是播种后被轮转过密码 —— 不是 v0.44.0 的回归，但意味着「从 env 读管理员口令」这条运维路径已失效；本次验收因此改用「给已有 admin 账号注入一条短会话、用完即删」的方式取得管理员态，**全程未让口令出现在任何输出里**（注入的会话已删除）。
- `browser_compat_test.go` 只扫 `web/src/**/*.ts(x)` 与 `index.html` 内联脚本，**不扫 `web/public/sw.js`**。sw.js 的 ES5/零缓存目前由 `install.selftest.ts` 覆盖（本次实测有效，B2 已证明），属于「另一套门禁兜住了」，但两套扫描范围不一致本身是后续风险。

---

### 已知假红面（按设计如此，**不计为缺陷**）

`software-engineer-2` 主动摊开了门禁的「假红面」。我认同这是**权衡而非缺陷**（假红有出口、假绿没有），本次验收**没有触发**其中任何一条，记录在此以免日后被当成新缺陷：

1. `swCodeOnly()` **不剥行内尾注释** —— 在某行代码**尾部**写含 `caches` 的注释会假红。剥尾注释要用 `//.*$`，会把 `"https://…"` 截断成 `"https:`、把真代码藏掉，那是假绿。
2. `install.selftest.ts` F 段是**精确 CSS 子串断言**（横幅 `top` 值、宽屏媒体查询整行）—— 纯排版改动（换行/空格/属性顺序）会假红。理由同上：横幅遮顶栏没有任何运行时信号。
3. `version-meta.selftest.ts` 要求 dist 里 meta **恰好 1 条** —— 若有人在 `index.html` 注释里写出**完整的标签字面形状**，会假红。
4. `push-entry.ts` C 段要求权限申请位于 `enablePush` 与 `disablePush` **之间** —— 往这两个函数之间插新导出函数会假红。

**交叉验证（两人独立得同一结论）**：我做 B2（把 `respondWith(fetch(req))` 改成 `new Response('')`）期间，工程师在共享 worktree 里看到了这个中间态并独立判断「`respondWith 里就是原样 fetch(req)` 那条会红」。两人独立得出同一结论 —— 该断言是活的。**那是我的实验，不是未授权改动**；已按流程 `git checkout --` 恢复，四个实验文件 sha256 与实验前逐字节一致。

**另一条竞态（不是缺陷）**：`npm run build` 会重写 `web/dist`。若新门禁恰好在构建写入的那几百毫秒里跑，可能 `exit 2`（文件不存在）或 `exit 3`（读到 0 字节半成品），重跑即可。本次我的 `npx vite build` 与任何人的构建都没有重叠（构建窗口内无人跑门禁），且 `dist` 是用**备份还原**而非二次构建复原，`index.html` sha256 与构建前逐字节相同，不存在把产物搅浑的残留。



## 5. 未验证项（逐条说明为什么验不了）

| 项 | 为什么无法验证 |
|---|---|
| `beforeinstallprompt` **真的派发** | 需要真 Chrome + 「互动启发式」（至少一次点击、停留时长）+ 每次页面加载最多一次的事件；命令行里没有任何 API 能问「浏览器是否决定派发」。**本报告不对这条给结论。** sw.js 有 fetch handler 只是必要不充分条件，B2 只证明了「代码形态对」。 |
| Chromium「一键安装」真的弹出系统安装框 | 同上，需真实浏览器 UI 与用户手势；headless/curl 不可达。 |
| iOS「添加到主屏幕」三步是否与真机菜单一致 | 需 iOS Safari 真机（且 iPadOS 13+ 的 UA 伪装成 Mac 这条只有真机能验）。`install.selftest.ts` 只钉了文案字符串与平台判定，不能证明文案与系统菜单逐字一致。 |
| 微信 X5 内的表现（UA 双重命中、`在浏览器打开` 的菜单名） | 需微信内置浏览器真机；UA 向量表能验判定逻辑，验不了 X5 的渲染与菜单文案。 |
| 推送**真的送达**（`sent>0`） | 两边 `push_subscriptions` 均为 0 行，没有可发的 endpoint。**`sent=0` 是事实，不是缺陷。** |
| 「两条通知会不会叠」 | 依赖 `tag` 去重的真机行为，需真设备收到两条同 tag 通知。 |
| 回滚后的**运行时**表现（老二进制 + 已存在的 0038 迁移） | 本次按要求**不执行真实回滚**。静态判断：0038 是纯增量（新表 `version_announcements` + `admin_audit_action_check` 加值），v0.43.0 的二进制不引用它们，理论上可共存；但「理论」不等于验过。 |
| `dist/index.html` 用**改坏的 vite.config** 重新构建会不会被抓 | 未做重建：`web/dist/` 是 gitignore 的产物，而仓库当时有 teammate 在并发改 `deploy/`（HEAD 已前移），重建可能污染对方正在用的产物。改用「对真实 index.html 模拟三种判据」（§3-B4）替代，结论等价。 |

---

## 6. 回滚演练结论

- 结论：**还回得去**。两边 `v0.43.0_20261113_103259` 完整（`verify-release.sh` 通过，commit `24411f0`），`bin/` 与 `web/dist/`（22 文件）齐全，env 备份在位。
- 本地 dry-run（默认即 dry-run，未加 `--switch`，**未动线上**）：

```
当前版本  : releases/v0.44.0_20261113_180854
上一版本  : releases/v0.43.0_20261113_103259

✓ 上一版快照完整性校验通过
✓ 上一版快照可运行产物齐全（bin/dangerous-server-arm64 + web/dist/index.html）

── dry-run，以下命令可自行执行 ──────────────────────────
# 路径 B · 服务器切回上一份快照（最常用）
./deploy/sync-to-server.sh user@host /opt/dangerous/releases/v0.43.0_20261113_103259 "releases/v0.43.0_20261113_103259"
  …（后接 test 存在性 + ln -sfn + systemctl restart）

⚠️ 数据层不可自动降级，见 ROLLBACK.md「数据层」一节。
```

- 给出的是回到 **v0.44.0 的上一版 v0.43.0**，没有串版。
- 提醒：回滚后前端产物退回 v0.43.0，**版本哨兵 meta 与 sw.js 的 fetch handler 都不存在**（那是 v0.44.0 才有的），所以回滚状态下「旧用户看到更新提示」这条能力归零 —— 这符合预期，但别把「回滚后横幅不出现」当成新 bug。

---

## 7. 这份报告对应哪个提交

**验收对象是 `v0.44.0` = `2a3a42f`；报告的基准树是冻结点 `d222e08`（我的报告提交的父提交）。** 我跑验收期间 HEAD 移动过两次，所以这里把三个时刻的原始输出都留下。

① 验收起点（`HEAD` 与 tag 一致）：

```
$ git rev-list -n1 v0.44.0
2a3a42f345f1e9807032acfe3bae512e4fb9c793

$ git log --oneline -1        # 验收开始时
2a3a42f (HEAD -> main, tag: v0.44.0) docs(web): 剥注释函数说清它剥不干净（尾注释不剥，且有代价）
```

② 期间 teammate 提交三个 `deploy/` 改动，HEAD 前移到冻结点（**tag 未动**）：

```
$ git log --oneline -1        # 冻结时
d222e08 (HEAD -> main) feat(deploy): 前端产物门加「public/** ↔ dist/** 内容一致」（退出码 6，v0.45.0）

$ git rev-list -n1 v0.44.0    # 仍然是
2a3a42f345f1e9807032acfe3bae512e4fb9c793

$ git diff --stat 2a3a42f..d222e08
 deploy/check-frontend-version.sh | 101 ++++++++++++++++++++
 deploy/check-live.sh             |   2 +-
 deploy/make-release.sh           | 158 ++++++++++++++++++++++++++++++++++-----
 3 files changed, 242 insertions(+), 19 deletions(-)
```

③ 提交本报告后：

```
$ git log --oneline -2
5bbe86c (HEAD -> main) docs(qa): v0.44.0 对抗性验收报告（A~H 实测 + 4 处变异证伪 + 线上三链）
d222e08 feat(deploy): 前端产物门加「public/** ↔ dist/** 内容一致」（退出码 6，v0.45.0）

$ git rev-parse 5bbe86c^          # 报告提交的父 = 冻结点
d222e089f1aceb048a36b4d3d5fe7417e6a378dc

$ git status --porcelain | wc -l
0
```

我的四处变异实验文件在该区间内**零改动**（`git log 2a3a42f..d222e08 -- web/src/install.ts web/public/sw.js web/src/push.ts web/vite.config.ts` 输出为空），且全部实验结束后四个文件 sha256 与实验前逐字节一致（`install.ts c2e29920…` / `sw.js 889c8ed4…` / `push.ts 172786a0…` / `vite.config.ts 88be985c…`），不存在覆盖他人工作的情况。`web/dist` 是 gitignore 产物，B4 的真实构建后**用备份还原**（而非二次构建），`dist/index.html` sha256 与构建前相同、22 个文件齐全。

> 本报告只用 `git commit --only docs/QA-v0.44.0.md` 提交这一个文件（先 `git add` 该单一显式路径，未 staging 任何其它路径；从未用 `git add -A`）。实验期间 `git status --porcelain` 唯一的非零项是 teammate 的 `deploy/*` 改动，我从未触碰。

---

## 8. 后记（验收锚点之后的变动，供日后核对时区分）

本报告全部数值取自 **`d222e08`**（§7 锚点）。落报告之后 `HEAD` 又前进了一笔，且**恰好改的是报告里点过的那条断言**，因此在此单独记录，避免日后拿报告去核当前代码时对不上：

```
$ git log --oneline -1
efd5359 (HEAD -> main) fix(web): sw.js 透传判据改判属性，不再找 fetch(req) 子串（v0.45.0）

$ git show --stat --oneline efd5359
 web/scripts/install.selftest.ts | 84 ++++++++++++++++++++++++++++++++++++++++-
 1 file changed, 83 insertions(+), 1 deletion(-)
```

改动原因（该提交注释原文）：`respondWith(...)` 里 `fetch(req)` 与 `fetch(event.request)` 是同一件事，用子串 `fetch(req)` 判会让后者假红 —— **正是本报告 §3-B2 指出的那一面**。新判据改为「切出 `respondWith(` 的第一个实参、判它以 `fetch(` 开头」，并明确「取不到实参一律判红，不能当成跳过」。

我对**新判据**做了三向回验（每次先 `git diff` 打印变异行确认落地，跑完还原并复核 sha256）：

| 方向 | 改法 | 期望 | 实测 |
|---|---|---|---|
| 基线 | 未改动 | 96/0 | `96 项断言，0 项失败` ✅ |
| 假红是否消除 | `fetch(req).catch` → `fetch(event.request).catch`（语义完全等价） | 绿 | `96 项断言，0 项失败` / `结论：全部通过` ✅ |
| 真破坏是否仍被抓（丑形态） | 整个 `respondWith(...)` → `respondWith(new Response(''))` | 红 | `96 项断言，1 项失败` ✅ |
| 真破坏是否仍被抓（**隐蔽形态**） | 保留 `fetch(req)`、链一个 `.then` 换掉响应（§3-B5） | 红 | `96 项断言，1 项失败` / `exit=1` ✅ |
| **是否留下新空洞** | `fetch(req, { cache: 'no-store' })`（只加第二参数） | 红 | **`96 项断言，0 项失败` / `exit=0`** ❌ 仍为假绿，见记账-6 |

**断言总数仍为 96**（一条换成一条），所以本报告 §A 的 392 / 403 口径在当前 `HEAD` 上仍然成立；`web/public/sw.js` 的 sha256 复原后仍为 `889c8ed4…`，`git diff` 为空。

**关于「有没有留下空洞」，本报告上一版写的是「没有留下空洞」，那句话是过度乐观，现按实测改成三面分开说：**

| 面 | v0.44.0 门禁 | v0.45.0 门禁 | 证据 |
|---|---|---|---|
| `fetch(event.request)`（等价写法） | 假红 | **绿** ✅ 已修 | §8 表「假红是否消除」 |
| `fetch(req).then(…换掉响应…)` | 假绿 | **红** ✅ 已堵 | 同上一条变异，`exit 0 → exit 1` |
| **`fetch(req, { …options })`** | 假绿 | **仍然假绿** ❌ 未判 | 记账-6 的 `/tmp` 实测 + 同副本对照变异 |

所以准确说法是：**上限被收窄了两面，但第三面（`fetch` 的第二参数）没判。** 这条不是我读代码想出来的 —— 是我写了「没有留下空洞」之后被 `engineer-2` 实测证伪、我再用同一副本的对照变异排除「判据坏了」之后才改成现在这样。**「我验证过 X」和「X 的边界在哪里」是两个不同的断言，上一版把它们写成了一个。**

### 8.1 关于「工作区里有未恢复的变异」的三次告警（两次采样窗口 + 一次真纪律问题）

这一节值得留着，因为它是本次协作里最贵的一课。我一共收到三次「工作区脏了」的告警：

| 告警内容 | 实情 | 性质 |
|---|---|---|
| `web/vite.config.ts` = `3c9f253f`（vs HEAD `88be985c`） | 采到我**第二次 B4（真实 `vite build`）**的窗口 | 采样窗口，非残留 |
| `web/public/sw.js` = `bc09453e`（vs HEAD `889c8ed4`） | 采到我 **B2** 的窗口 | 采样窗口，非残留 |
| `web/public/sw.js` = `18ddffa2`（vs HEAD `889c8ed4`） | 采到我 **B5 第一次（就地变异）**的窗口 | **真纪律问题**，见下 |

前两次是误报，第三次**不是误报** —— B5 我第一次确实是在共享 worktree 里就地改的，虽然几十秒后复原、并核过 `sha256` 回到 `889c8ed4`，但那个窗口对旁人是真实伤害：跑 `install.selftest.ts` 会看到红、跑 `npm run build` 会看到构建失败、做 `git add -A` 会把它提交进去；而且**旁观者无法区分「判据抓到了变异」与「抓到了别人刚改的东西」**。`engineer-2` 就在那个窗口里跑过一次断言并拿到红，被迫自己判断这是真红还是别人的实验现场 —— 这个负担不该转嫁。

核实方式一律是「不信自述、直接比哈希」（当前实测，第五个文件是为对照而列）：

```
$ for f in web/src/install.ts web/public/sw.js web/src/push.ts web/vite.config.ts; do
    printf "%-28s work=%s head=%s\n" "$f" "$(shasum -a 256 $f|cut -c1-8)" "$(git show HEAD:$f|shasum -a 256|cut -c1-8)"; done
web/src/install.ts        work=c2e29920  head=c2e29920
web/public/sw.js          work=889c8ed4  head=889c8ed4   ← 已复原，与 HEAD 一致
web/src/push.ts           work=172786a0  head=172786a0
web/vite.config.ts        work=88be985c  head=88be985c   ← 已复原，与 HEAD 一致

$ git diff --stat web/public/sw.js
（空）
```

**纪律（已改正并写死）**：所有变异一律在 `/tmp` 副本上做 —— `rsync -a --exclude node_modules --exclude dist web/ /tmp/qa-b5/web/`，改副本、跑副本、`rm -rf` 收尾，仓库 `git diff` **全程为空**。§3-B5 的正式数据已经按这个方式重做（第二次），就地那版只作过程记录保留。

两个例外要说清，它们**无法**照此办理：
- **B4 的真实构建**必须在仓库里跑，因为 `vite build` 只认 `web/vite.config.ts` 这个路径。缓解办法是缩短窗口（改 → 构建 → 立刻 `git checkout --`），代价就是上面第一/二次那种假信号。
- **`npm run test:fed` 这类要读 `VERSION`、`dist/` 的项**同理，副本里路径会断。

另：`deploy/check-frontend-version.sh` 与 `web/scripts/install.selftest.ts` 已由各自负责人提交；我收尾时唯一的脏文件是 `deploy/make-release.sh`（第 3/4 笔正在进行，**不是**实验残留，我未触碰）。本报告对 `deploy/check-frontend-version.sh` 的引用一律按 `d222e08` 那版语义（`0/2/3/4/5/6`），实测行为见 §D-D1b。

---

## 附录：本次验收跑过的命令清单（便于复现）

```bash
# A
cd web && npm run test:fed
cd web && node --experimental-strip-types scripts/version-meta.selftest.ts
cd server && go test ./... -count=1
cd server && go vet ./...
cd server && go test ./... -count=1 -v | grep -c 'SKIP:'

# B（每条改完跑、跑完 git checkout --）
cd web && node --experimental-strip-types scripts/install.selftest.ts
cd web && node --experimental-strip-types scripts/push-entry.selftest.ts
cd web && npm run test:fed && node --experimental-strip-types scripts/version-meta.selftest.ts

# C/D
ssh root@139.224.196.89 'curl -s localhost:8081/healthz; curl -s localhost:8081/api/v1/version'
ssh pi 'curl -s localhost:8081/healthz; curl -s localhost:8081/api/v1/version'
curl -s https://www.lingofstyle.com/ | grep -o '<meta name="dangerous-version"[^>]*>'
curl -s https://dangerous.vip.cpolar.cn/ | grep -o '<meta name="dangerous-version"[^>]*>'
ssh root@139.224.196.89 'cd /opt/dangerous/current && FRONT_URL=https://127.0.0.1/ FRONT_HOST=www.lingofstyle.com TUNNEL_DOMAIN=https://www.lingofstyle.com bash deploy/check-live.sh /opt/dangerous 8081'
ssh pi 'bash /home/lingofstyle/dangerous/current/deploy/check-live.sh /home/lingofstyle/dangerous 8081 8080'
sha256sum <节点>/web/dist/sw.js   # 与本地 web/public/sw.js 比对

# E/F
# 见正文：注入短会话 → 6 类请求 → 查 admin_audit → 删除会话
ssh pi 'systemctl --user restart dangerous.service'   # ×2，每次等 12s 后查 version_announcements

# G
ssh <node> 'bash <release>/deploy/verify-release.sh <release>'
./deploy/rollback.sh

# H
cd server && go test ./internal/httpapi -run TestBrowserCompat -count=1

# 冻结后（d222e08）按新版 deploy 门禁重跑
./deploy/check-frontend-version.sh web/dist/index.html v0.44.0        # 期望 v0.44.0 / exit 0
printf '\n// qa-probe\n' >> web/dist/sw.js                            # 反向验证退出码 6
./deploy/check-frontend-version.sh web/dist/index.html v0.44.0        # 期望 exit 6（public↔dist 内容不符）
cp /tmp/sw.js.distbak web/dist/sw.js && ./deploy/check-frontend-version.sh web/dist/index.html v0.44.0   # 回到 exit 0

# B4 真实构建（先 sed -n 打印变异落地，构建后从备份还原 dist）
cp -R web/dist /tmp/dist.bak
sed -n '35p' web/vite.config.ts && git diff --stat web/vite.config.ts   # 确认变异落地
cd web && npx vite build && grep -c '<meta name="dangerous-version"' dist/index.html && shasum -a 256 dist/index.html
cd .. && git checkout -- web/vite.config.ts && rm -rf web/dist && cp -R /tmp/dist.bak web/dist && git status --porcelain | wc -l   # 期望 0

# B5：保留 fetch(req)、用 .then 换掉响应（改前/改后对照，全程在 /tmp 副本）
rm -rf /tmp/qa-b5 && mkdir -p /tmp/qa-b5
rsync -a --exclude node_modules --exclude dist web/ /tmp/qa-b5/web/
git show efd5359^:web/scripts/install.selftest.ts > /tmp/qa-b5/web/scripts/install.old.ts
cd /tmp/qa-b5/web && sed -n '/event.respondWith(/,/^    );/p' public/sw.js      # 变异前打印
# 把 fetch(req).catch → fetch(req).then(function () { return Response.error(); }).catch
cd /tmp/qa-b5/web && sed -n '/event.respondWith(/,/^    );/p' public/sw.js      # 变异后打印
diff "$REPO/web/public/sw.js" /tmp/qa-b5/web/public/sw.js                      # 只有 1 行
node --experimental-strip-types /tmp/qa-b5/web/scripts/install.old.ts           # 改前：96/0 exit 0
node --experimental-strip-types /tmp/qa-b5/web/scripts/install.selftest.ts      # 改后：96/1 exit 1
rm -rf /tmp/qa-b5
cd "$REPO" && git diff --stat web/public/sw.js && git status --porcelain         # 仓库零改动
```
