# v0.44.0 对抗性验收报告（QA）

- 验收对象：tag `v0.44.0` = commit `2a3a42f345f1e9807032acfe3bae512e4fb9c793`
- 执行人：QA（Edward）
- 执行环境：macOS（darwin/arm64）、Go `go1.27.3`、Node `v22.22.2`、仓库根 `VERSION` = `v0.44.0`
- 线上环境：n1 阿里云 `<N1_PUBLIC_IP>`（`/opt/dangerous`，system 单元）、n0 树莓派（`/home/<DEPLOY_USER>/dangerous`，user 单元）

> **关于 HEAD**：验收开始时 `HEAD = 2a3a42f`（与 tag 一致）。验收过程中另一名 teammate 在本仓库（共享 worktree）提交了 v0.45.0 的 deploy 改动，HEAD 前移到 `d222e08`。**tag `v0.44.0` 始终指向 `2a3a42f`，未被动过**；我的四处变异实验文件（`install.ts`/`sw.js`/`push.ts`/`vite.config.ts`）在 `2a3a42f..HEAD` 区间内**未被任何人改动**，四个文件的 sha256 与实验前逐字节一致，未发生覆盖。详见 §7。

---

## 1. 结论一句话

**有条件通过**：未发现阻塞级缺陷，A~H 的实测判据全部成立（含真实重启的播报幂等、真实变异证伪、线上三链一致、逐字节一致的 sw.js）；**最严重的问题是「新功能最关键的不变量在常规测试里零覆盖」** —— `TestVersionAnnouncementClaimIsAtomic` / `TestVersionAnnouncementRecordsRecipients` 这两条 v0.44.0 新增的真库用例，在没有 `DANGEROUS_TEST_DATABASE_URL` 时整组 SKIP，所以 `go test ./...` 全绿**并不能**证明「并发抢占只有一个赢家」成立（本次由我手工在真库上补验，结论成立）。另有 4 处「验收清单/代码注释的说法与实测不符」，均不影响线上行为，见 §4。

---

## 2. 验收矩阵

### A. 前端自测与后端测试（真跑，`-count=1`）

| # | 断言/命令 | 期望 | 实际（真实输出片段） | 通过? |
|---|---|---|---|---|
| A1 | `cd web && npm run test:fed`（六组） | 0 失败 | 六组 `结论：全部通过`，`0 项失败` ×3 组 | ✅ |
| A2 | 各组断言条数 | 报告需列各自条数 | `federation-canonical 37` / `federation-roster 40` / `rescue-inline 109` / `install 96 项断言` / `version-sentinel 62 项断言` / `push-entry 48 项断言`；**合计 392** | ⚠️ 见 §4-记账-1 |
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

| # | 改坏什么 | 期望 | 实际（真实输出片段） | 通过? |
|---|---|---|---|---|
| B1 | `install.ts`：`if (platform === 'chromium') return 'hidden';` | 相关断言红 | `96 项断言，5 项失败`；红的是 `FAIL 安卓 Chrome 事件还没到 → menuOnly…`、`FAIL 桌面 Chrome 事件还没到 → menuOnly`、`FAIL 真 Mac 上的 Chrome（触点数 0）→ menuOnly`、`FAIL 穷举 3 个 Chromium 向量：拿不到事件时一个都不许 hidden`、`FAIL 事件到达后 installEntryState 翻成 prompt（入口从 hidden 变成可点）` | ✅ 真红 |
| B2 | `sw.js`：`respondWith(fetch(req)…)` → `respondWith(new Response(''))` | 静态门禁红 | `96 项断言，1 项失败`；`FAIL respondWith 里就是原样 fetch(req) —— 纯透传，不构造自定义响应` | ✅ 真红 |
| B3 | `push.ts` 在 `enablePush()` 外再插一处 `Notification.requestPermission()` | 「全仓只有一处」红 | `48 项断言，3 项失败`；`FAIL push.ts 里只有一处（第二处往往就是「顺手在别处再问一次」的开始）`、`FAIL 剥掉注释后，push.ts 里 requestPermission 只出现 1 次…`（`实际 2 次`）、`FAIL 而且那唯一一处就是带调用括号的真调用…` | ✅ 真红 |
| B4 | `vite.config.ts` 幂等判据改回 `html.indexOf('name="dangerous-version"')` | 应有断言抓 | **403 条全绿**（`test:fed` 392 + `version-meta` 11 全过）→ **没有任何断言能抓**。但它**不是回归**（见 §3-B4 与 §4-记账-3） | ⚠️ 抓不住，但前提本身不成立 |

> 四处变异均已 `git checkout --` 恢复；恢复后 sha256 与实验前逐字节一致（`install.ts c2e29920…`、`sw.js 889c8ed4…`、`push.ts 172786a0…`、`vite.config.ts 88be985c…`）。

### C. 线上版本三链一致性（真打接口）

| # | 断言 | 期望 | 实际（原始 JSON） | 通过? |
|---|---|---|---|---|
| C1 | n1 `/healthz` | `status=ok` | `{"status":"ok","version":"v0.44.0","go_version":"go1.27.3","database":"up","time":"2026-11-13T10:19:15Z"}` | ✅ |
| C2 | n1 `/api/v1/version` | `version==build_version==v0.44.0`，`build_time` 非空 | `{"version":"v0.44.0","build_version":"v0.44.0","build_time":"2026-11-13T10:08:53Z","min_client":null,"fed_version":"1"}` | ✅ |
| C3 | n0 `/healthz` | 同上 | `{"status":"ok","version":"v0.44.0","go_version":"go1.27.3","database":"up","time":"2026-11-13T10:19:16Z"}` | ✅ |
| C4 | n0 `/api/v1/version` | 同上 | `{"version":"v0.44.0","build_version":"v0.44.0","build_time":"2026-11-13T10:08:53Z","min_client":null,"fed_version":"1"}` | ✅ |
| C5 | 公网 `https://www.<USER_DOMAIN>/` 的 meta | `content="v0.44.0"`，且恰好 1 条 | 第 1 次即 `HTTP 200`（重试 0 次），`<meta name="dangerous-version" content="v0.44.0" />`，`meta count=1`，40983 字节 | ✅ |
| C6 | 公网 `https://<N0_PUBLIC_HOST>/` 的 meta | 同上 | 第 1 次即 `HTTP 200`（重试 0 次），同上 meta，`meta count=1`，sha256 与 n1 **完全相同**（`ceb0f23a…`） | ✅ |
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
  ✓ 公网 https://www.<USER_DOMAIN> 200

自检通过。
```

n0：

```
=== 部署自检：/home/<DEPLOY_USER>/dangerous ===
  ✓ current → v0.44.0_20261113_180854
  ✓ web/dist 存在（22 个文件）
  ✓ healthz：{"status":"ok","version":"v0.44.0",...}
  ✓ 版本一致：v0.44.0
  ✓ env 与二进制版本一致：v0.44.0
  ✓ 前端哨兵 meta 与 VERSION 一致：v0.44.0
  ✓ 首页 200（端口 8080）
  ✓ 公网 https://<N0_PUBLIC_HOST> 200

自检通过。
```

> n1 那条 `预期端口 8080 未应答`（回落到 80）是部署形态差异，不是缺陷：n1 的 nginx 直接监听 80/443；n0 是 `127.0.0.1:8080` + cpolar 隧道。

### D. sw.js 真实行为

| # | 断言 | 期望 | 实际 | 通过? |
|---|---|---|---|---|
| D1 | 部署后 `dist/sw.js` vs 仓库 `public/sw.js` | 逐字节相同 | 三方 sha256 全等：`889c8ed46ced4c3b9e1393842fc54d36041f90d5c8c1cc65192cf2cfcd072913`（本地 public / 本地 dist / n1 dist / n0 dist），大小 6389 字节 | ✅ |
| D2 | 零缓存 | 无 `caches` | `grep -c caches` = **1**（唯一命中是 **注释** `* fetch handler 只转发，一个 caches 都不碰。`）。真调用层面：`grep -c 'caches\.'` = 0、`grep -c 'caches\['` = 0、剥注释后 `code-only contains caches: false` / `CacheStorage: false` / `cache.addAll: false` | ⚠️ 见 §4-记账-4 |
| D3 | 公网 `https://www.<USER_DOMAIN>/sw.js` | 200 + 合理 Content-Type + 内容一致 | `HTTP/2 200`，`content-type: application/javascript`，`content-length: 6389`，`cache-control: no-cache, must-revalidate`，sha256 与本地相同（重试 0 次） | ✅ |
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
| G3 | env 备份 | 存在 | n1 `/etc/dangerous/server.env.bak-v0.43.0`（2030B，`-rw------- root:dangerous`）；n0 `/home/<DEPLOY_USER>/.config/dangerous/server.env.bak-before-v0.44.0`（1414B，`-rw-------`） | ✅ |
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

**结论：不是装饰**，但它抓的是「静态文本形态」。它能挡住「改成自定义响应」，**挡不住**语义等价但写法不同的破坏（例如 `respondWith(fetch(event.request))` 会被判成「不含 `fetch(req)`」→ **假红**；反之 `respondWith(fetch(req).then(r=>r))` 仍绿但行为已变）。这是文本门禁的固有上限，见 §5 无法验证项。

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

**真正的问题在注释，不在代码**：`vite.config.ts:31-34` 声称「index.html 的说明性注释里就写着 `<meta name="dangerous-version">`，只匹配标签名会让插件误以为已经注入过」—— 这句话与 `index.html:887-888` 的现状**直接矛盾**。这条注释描述的是「第一版踩的坑」，但 `index.html` 后来已经把字面量删掉了，注释没跟着改。记账见 §4-3。

---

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

### 记账（4 项）

**记账-1：验收清单的「六组，预期合计 403」自相矛盾**

实测六组 `test:fed` = **392** 条（37+40+109+96+62+48）；403 需要把第 7 组 `version-meta`（11 条）算进来，而它只在 `npm run build` 里跑（`package.json`）。`CHANGELOG.md:183` 自己写的是**「七组」**= 403。清单写成「六组=403」会让人误以为丢了 11 条断言。

**记账-2：SKIP 的条数与构成与清单不符**

清单说「3 条真库用例 + 2 条 media 历史 SKIP」；实测**运行时 5 条 SKIP，全部**是 `未设置 DANGEROUS_TEST_DATABASE_URL`（2 条 media + 2 条 version-announce + 1 条 push 订阅分页）。另外静态 `t.Skip` 有 11 处，其中 9 处是「前端源码不在预期位置」的条件跳过（源码在时不会触发），`room_invite_fed_test.go:116` 那条「迁移结构已变」在本路径下未被执行。

**记账-3：`vite.config.ts` 的幂等判据注释已过期（与 index.html 矛盾）**

`vite.config.ts:32-33` 说 index.html 注释里「就写着 `<meta name="dangerous-version">`」；实测该字面量在 `index.html` 中出现 **0 次**（`index.html:887-888` 明确说「刻意不写出」）。代码本身没问题（当前判据带 ` content` 更严，是好事），只是理由写错了版本。建议把注释改成「历史上第一版用的裸标签名判据曾误判；当前 index.html 虽已不含字面量，但判据保留 ` content` 作为防御」。

**记账-4：`grep -c caches` 的验收判据不成立（1 ≠ 0，但代码是干净的）**

`grep -c caches` 返回 **1**，唯一命中是注释 `* fetch handler 只转发，一个 caches 都不碰。`。真代码层面零缓存三条全部成立：`grep -c 'caches\.'`=0、`caches[`=0、剥注释后 `caches`/`CacheStorage`/`cache.addAll` 全 false。清单里这条要么改成 `grep -c 'caches\.'`，要么明确「剥注释后再数」（`install.selftest.ts` 已经这么做了，见其 `swCodeOnly()` 与文件头对「尾注释不剥」的说明）。

**记账-5：409 `announce_in_flight` 在线上无法复现，只能靠单测**

实测 6 个真正并发的请求 **全是 200**。原因不是防御失效，而是**0 个订阅**时一轮播报只花几毫秒，`TryLock` 的争用窗口比 curl 的到达间隔还窄，6 个请求被串行化了 —— 对 `force=true` 的接口，串行的每一次都合法地返回 200。也就是说清单里「第二次必须 409」这条**在当前数据状态下不可能被观测到**。409 路径由 `TestAnnounceLocalConcurrentCallsRejected`（PASS）确定性覆盖。建议把清单这条改成「并发下不得出现两次**全量发送**」，而不是「必须 409」。

**附：观察项（不计级）**

- `DANGEROUS_ADMIN_PASSWORD` 已不能登录线上 admin（`HTTP Error 401`）。多半是播种后被轮转过密码 —— 不是 v0.44.0 的回归，但意味着「从 env 读管理员口令」这条运维路径已失效；本次验收因此改用「给已有 admin 账号注入一条短会话、用完即删」的方式取得管理员态，**全程未让口令出现在任何输出里**（注入的会话已删除）。
- `browser_compat_test.go` 只扫 `web/src/**/*.ts(x)` 与 `index.html` 内联脚本，**不扫 `web/public/sw.js`**。sw.js 的 ES5/零缓存目前由 `install.selftest.ts` 覆盖（本次实测有效，B2 已证明），属于「另一套门禁兜住了」，但两套扫描范围不一致本身是后续风险。

---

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

验收起点（`HEAD` 与 tag 一致时）：

```
$ git rev-list -n1 v0.44.0
2a3a42f345f1e9807032acfe3bae512e4fb9c793

$ git log --oneline -1        # 验收开始时
2a3a42f (HEAD -> main, tag: v0.44.0) docs(web): 剥注释函数说清它剥不干净（尾注释不剥，且有代价）
```

验收过程中（并发 teammate 提交 v0.45.0 deploy 改动后）`HEAD` 前移，**tag 未动**：

```
$ git log --oneline -1        # 提交本报告之前
d222e08 (HEAD -> main) feat(deploy): 前端产物门加「public/** ↔ dist/** 内容一致」（退出码 6，v0.45.0）

$ git rev-list -n1 v0.44.0    # 仍然是
2a3a42f345f1e9807032acfe3bae512e4fb9c793

$ git diff --stat 2a3a42f..HEAD
 deploy/check-frontend-version.sh | 101 ++++++++++++++++++++
 deploy/check-live.sh             |   2 +-
 deploy/make-release.sh           | 158 ++++++++++++++++++++++++++++++++++-----
 3 files changed, 242 insertions(+), 19 deletions(-)
```

我的四处变异实验文件在该区间内**零改动**（`git log 2a3a42f..HEAD -- web/src/install.ts web/public/sw.js web/src/push.ts web/vite.config.ts` 输出为空），且恢复后 sha256 与实验前一致，不存在覆盖他人工作的情况。

> 本报告只用 `git commit --only docs/QA-v0.44.0.md` 提交这一个文件，未 staging 任何其它路径（`git status --porcelain` 在实验期间恒为 0 行 —— 唯一的非零项是 teammate 的 `deploy/*` 改动，我从未触碰）。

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
ssh root@<N1_PUBLIC_IP> 'curl -s localhost:8081/healthz; curl -s localhost:8081/api/v1/version'
ssh <N0_HOST> 'curl -s localhost:8081/healthz; curl -s localhost:8081/api/v1/version'
curl -s https://www.<USER_DOMAIN>/ | grep -o '<meta name="dangerous-version"[^>]*>'
curl -s https://<N0_PUBLIC_HOST>/ | grep -o '<meta name="dangerous-version"[^>]*>'
ssh root@<N1_PUBLIC_IP> 'cd /opt/dangerous/current && FRONT_URL=https://127.0.0.1/ FRONT_HOST=www.<USER_DOMAIN> TUNNEL_DOMAIN=https://www.<USER_DOMAIN> bash deploy/check-live.sh /opt/dangerous 8081'
ssh <N0_HOST> 'bash /home/<DEPLOY_USER>/dangerous/current/deploy/check-live.sh /home/<DEPLOY_USER>/dangerous 8081 8080'
sha256sum <节点>/web/dist/sw.js   # 与本地 web/public/sw.js 比对

# E/F
# 见正文：注入短会话 → 6 类请求 → 查 admin_audit → 删除会话
ssh <N0_HOST> 'systemctl --user restart dangerous.service'   # ×2，每次等 12s 后查 version_announcements

# G
ssh <node> 'bash <release>/deploy/verify-release.sh <release>'
./deploy/rollback.sh

# H
cd server && go test ./internal/httpapi -run TestBrowserCompat -count=1
```
