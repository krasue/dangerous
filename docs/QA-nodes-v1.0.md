# 第二轮新功能验收报告 —— 节点目录 / 客户端选点 / 更新提醒 / 未读标记

- 版本：`VERSION` = **v0.43.0**（`cat VERSION` = `v0.43.0`）
- 验收对象：`fd30a83~1..b941477`（本轮 **11 个**提交；HEAD 之后另有本报告 1 个，合计 12）
- 仓库：`/Users/qclaw/workspace/其他文档/聊天软件项目/dangerous-src`
- 验收人：QA（software-qa-engineer-2-2）
- 验收方式：**真跑**。服务端编译真实二进制 + `curl` 打真实进程；前端跑 selftest + 自造向量 + 手写 DOM 桩；`go test` 一律带 `-count=1`（该包会读 `web/` 源码，缓存会骗人，见 §5.2）；不做「只读代码就算过」。

```
$ git log --oneline fd30a83~1..HEAD | cat
b941477 docs(prd): 节点目录/选点/更新/未读 增量 PRD v1.0
5ba0dd7 chore: VERSION 提到 v0.43.0；注释里不写被门禁扫描的禁用 API 形式
b82dc88 fix(web): version.ts 注释里去掉禁用 API 的调用括号，修兼容性门禁
2412da3 fix(web): 花名册里 api_base 可能是 null；没地址的节点不许进候选
43327da feat(web): 「我」页检查更新 + 未读的标题/favicon/系统角标标记 (v0.43.0)
e1e687e feat(web): 接入匿名节点花名册——一次请求拿到全网络负载，且 null 绝不等于 0
1408e90 fix(web): 单节点部署时不再平白展开「服务器设置」面板
41d5430 feat(web): 首次打开/连不上时的自救——内置种子节点、内联 ES5 救援页、手填地址与目录导入
a904527 fix(web): 规范串补上 authority 行——否则 v0.31.0 之后签的每一份清单都验不过
f810f40 test(federation): 跨语言规范串 golden 向量（Go/JS 共用判据）
fd30a83 feat(federation): 新增匿名节点花名册与版本接口 (v0.42.0)
```

> 说明：任务书给的 9 个提交之外，实际还有 `b82dc88`（门禁注释修正）、`5ba0dd7`（VERSION 提到 v0.43.0）以及 `b941477`（PM 把 PRD 提交进了 Git —— 原先「未跟踪」的前提已不成立，本报告未改动该文件）。

---

## 0. 结论总表

| 特性 | 结论 | 阻断级问题 | 一句话 |
|---|---|---|---|
| **F1 节点目录**（花名册接口 / 匿名 / null 语义 / 缓存 / SSRF / 老接口回归） | **PASS** | 0 | 真机实测：匿名 200、探不到也不省略、`null` 不是 `0`、15s 缓存生效、302 不跟随、`/federation/directory` 仍 401 |
| **F2 客户端选点**（规范串 / golden 向量 / 手填校验 / 种子 / ES5 救援页 / 验签不自动跳） | **PASS** | 0 | 「绿→红→绿」两次输出齐备；自造 51 条地址向量 + 41 条救援页断言全绿；自动切换路径严格 `trusted` |
| **F3 更新提醒**（版本比较 / 1h 节流 / 入口 / `min_client` 只提示） | **PASS（功能）** | 0 | 29 条版本向量全绿；`'update'` 是合法 `SubPageKey` 且路由已接；`min_client` 全仓库零拦截面。**但门禁红，见下** |
| **F4 未读标记**（标题 / favicon / 系统角标 / 幂等 / 驱动点） | **PASS** | 0 | 标题三种形态与「归零真恢复」有实测字符串；三支互不牵连；只有一个驱动点 |
| **门禁与一致性** | **FAIL** | **1** | `go test ./... -count=1` **红**：`TestQAMeTabHasNoDeadButtonsAndLayoutContract` 硬编码的 SubPageKey 白名单没跟着加 `'update'`（测试侧缺陷，见 §5.2 / K9-0）。其余：`npm run build` 全绿、零新依赖、禁用 API 扫描通过 |

**阻断级问题数：1**（K9-0：Go 测试的 SubPageKey 白名单过期，导致 `go test ./...` 红 → CI/发布过不去）。**功能本身没有缺陷**：`'update'` 在 `SubPage.tsx:42-43` 是合法键，`MainLayout.tsx:221-222` 已 `case 'update': return <UpdatePage />`，按钮点得进真实页面。

另需退回的非阻断项 **4 条**（见 §8），其中 1 条也会**阻断发布**（CHANGELOG 缺 v0.42.0/v0.43.0，`make-release.sh` 直接拒绝执行）。

> ⚠️ 更正一处我自己的错：本报告初稿写「`go test ./...` 全绿」，那是**命中了 Go 测试缓存**（`internal/httpapi (cached)`）。该包的测试会读 `web/` 源码做静态契约断言，而缓存键只对 `.go` 文件哈希敏感 —— 改了前端不会让缓存失效。带 `-count=1` 复跑后暴露 1 条红。这条坑 `profile_qa_test.go:678-680` 的注释里写着，我初稿没照做，已按 §5.2 全文更正。

---

## 1. F1 —— 服务端节点花名册

实测方式：`go build -o /tmp/qa-dangerous-server ./cmd/dangerous-server` 起真实进程（本机无 PG，走无数据库模式，节点密钥自动生成），`curl` 打在真实端口上。**没有**只靠 `httptest` 糊过去；PG 相关部分如实标注（见 §1.8）。

启动日志（真实二进制）：

```
time=2026-11-13T10:04:16.694+08:00 level=WARN msg="DANGEROUS_DB_DSN not set, running without database"
time=2026-11-13T10:04:16.696+08:00 level=INFO msg=节点签名密钥就绪 path=/tmp/qa-node.key pubkey_b64_len=44
time=2026-11-13T10:04:16.697+08:00 level=INFO msg="dangerous-server listening" addr=127.0.0.1:18099 version=dev database=false
```

### 1.1 `GET /api/v1/federation/nodes` 匿名可访问 —— PASS

命令（**不带任何 Authorization**）：

```
curl -sS --noproxy '*' -D /tmp/nodes.h1 http://127.0.0.1:18099/api/v1/federation/nodes
```

真实响应头：

```
HTTP/1.1 200 OK
Access-Control-Allow-Headers: Accept, Content-Type, If-None-Match
Access-Control-Allow-Methods: GET, OPTIONS
Access-Control-Allow-Origin: *
Access-Control-Expose-Headers: ETag, X-Fed-Version
Access-Control-Max-Age: 600
Cache-Control: no-store
Content-Type: application/json; charset=utf-8
X-Fed-Version: 1
Content-Length: 421
```

真实响应体（这一台故意配了一个不可达的 `api_base`：`DANGEROUS_API_BASE=http://127.0.0.1:1`）：

```json
{
  "generated_at": "2026-11-13T02:04:49Z",
  "manifest_rev": 1,
  "manifest_issued_at": "2026-11-13T02:04:49Z",
  "fed_version": "1",
  "nodes": [
    {
      "node_id": "n7",
      "name": "QA花名册节点",
      "api_base": "http://127.0.0.1:1",
      "realm": "main",
      "realm_mode": "owner",
      "weight": 50,
      "accept_new": true,
      "retired": false,
      "status": "unreachable",
      "online_users": null,
      "msg_per_min": null,
      "load1": null,
      "mem_used_ratio": null,
      "db_ping_ms": null,
      "observed_at": null
    }
  ]
}
```

### 1.2 探测失败不省略 + 运行时字段是 `null` 而不是 `0` —— PASS

同一条响应（上）已经同时回答了三个问题：

| 问题 | 实测 | 判 |
|---|---|---|
| `status` 是否为 `unreachable` | `"status": "unreachable"` | ✅ |
| 运行时字段是否 `null` 而非 `0` | `online_users/msg_per_min/load1/mem_used_ratio/db_ping_ms/observed_at` 六个全是 `null` | ✅ |
| 该节点是否仍在列表里 | `nodes` 数组长度 1，`node_id` = `n7` 仍在 | ✅ |
| 清单事实是否受探测失败影响 | `api_base` 仍保留、`weight`/`accept_new`/`realm` 照常 | ✅ |

对照组：另起一个实例，`DANGEROUS_API_BASE=http://127.0.0.1:18099`（指向活着的那台）：

```json
{
  "node_id": "n8",
  "api_base": "http://127.0.0.1:18099",
  "retired": false,
  "status": "online",
  "online_users": 0,
  "msg_per_min": 0,
  "load1": 0,
  "mem_used_ratio": 0,
  "db_ping_ms": 0,
  "observed_at": "2026-11-13T02:05:35Z"
}
```

即：**探到了才可能是数字（哪怕是 0），探不到一律 `null`**。这条是本次改动最关键的语义，服务端实现与线上 JSON 都对。

代码依据：`server/internal/httpapi/federation_nodes.go:71-105` 全部运行时字段用指针（`*int64` / `*float64` / `*string`），`:313-329` 探测失败只写 `Status`，不碰其余字段。

### 1.3 15s 缓存 + singleflight —— PASS

```
第1次 generated_at = 2026-11-13T02:04:49Z | status = unreachable
第2次 generated_at = 2026-11-13T02:04:49Z | status = unreachable
第3次 generated_at = 2026-11-13T02:04:49Z | status = unreachable
--- 等 16 秒后（超过 15s TTL）再取一次 ---
TTL 过期后 generated_at = 2026-11-13T02:05:09Z
```

三次连续请求 `generated_at` 字节相同；超过 15 秒后变为新值。缓存 TTL 常量在 `federation_nodes.go:40`（`nodeDirectoryTTL = 15 * time.Second`），singleflight 语义在 `:187-226`（`building chan struct{}` + 唤醒后重新判缓存）。

并发去重单独由已有测试守住并实跑通过：

```
=== RUN   TestFederationNodesCacheAndSingleflight
--- PASS: TestFederationNodesCacheAndSingleflight (0.00s)
=== RUN   TestFederationNodesColdSingleflight
--- PASS: TestFederationNodesColdSingleflight (0.00s)
```

（`TestFederationNodesColdSingleflight` 断言冷缓存下 8 个并发请求**只探 2 次**，即 n0+n3 各一次 —— 这条断言只有统计探测次数才能验证，只看响应体是查不出来的。）

### 1.4 老接口没被污染（回归）—— PASS

真实二进制上匿名请求老的账号目录接口：

```
$ curl -sS --noproxy '*' -i http://127.0.0.1:18099/api/v1/federation/directory
HTTP/1.1 401 Unauthorized
Cache-Control: no-store
Content-Type: application/json; charset=utf-8
Content-Length: 72

{"error":{"code":"s2s_unknown_node","message":"节点不在清单中"}}
```

响应体**不含 `nodes` 字段**（只有 `error` 对象）。对应单测：

```
=== RUN   TestFederationDirectoryStillRequiresSignature
--- PASS: TestFederationDirectoryStillRequiresSignature (0.00s)
```

该测试除了断言 401，还额外解一遍 JSON 检查有没有 `nodes` 键（`federation_nodes_test.go:345-352`），防止有人把花名册挂到这条路径上。路由层也写了注释说明为什么路径必须叫 `/federation/nodes`（`app.go:161-166`）。

### 1.5 SSRF 防护 —— PASS（读代码 + 真机实测 302 不跟随）

**代码依据：**

1. `statusEndpoint`（`federation_nodes.go:394-410`）：
   - `u.Scheme != "http" && u.Scheme != "https"` → 直接报错（`file:///etc/passwd`、`gopher://` 进不来）；
   - `u.Host == ""` → 报错（`https://` 这种空主机拒掉）；
   - 还多一层：`config.ValidateFederation`（`config.go:359-361`）在**启动时**就要求 `DANGEROUS_API_BASE` 必须以 `http://` 或 `https://` 开头，配错直接 `os.Exit(1)`。
2. `nodeProbeClient`（`federation_nodes.go:137-149`）：`CheckRedirect: func(...) error { return http.ErrUseLastResponse }` —— **不跟随重定向**，理由写在 `:129-136`（一台被攻陷的节点把我 302 到内网，就是一次拿我们当跳板的 SSRF）。
3. 其他约束：`req` 不带任何凭据（`:366-368`）；响应体 `io.LimitReader` 限 64KB（`:381`，常量 `:57`）；超时从清单 `probe_timeout_ms` 取并夹到 100ms–10s（`:51-52`、`:334-348`）。

**实测（不只是读代码）**：起一个只回 302 的假节点（`127.0.0.1:18101` → `Location: http://127.0.0.1:18099/api/v1/federation/status`），再让被验收的实例把 `api_base` 指向它。

先确认目标本身是活的：

```
$ curl -o /dev/null -w "%{http_code}" http://127.0.0.1:18099/api/v1/federation/status
200
```

经 302 节点探测的结果：

```
status = unreachable | api_base = http://127.0.0.1:18101 | load1 = None | observed_at = None
```

服务端 DEBUG 日志给出确切原因：

```
level=DEBUG msg="federation: node probe failed" node=n9 api=http://127.0.0.1:18101 err="status 302"
```

即：302 被当成失败，**没有**去请求 Location 指向的那个 200 地址。重定向跳板这条路是堵上的。

> 残留风险（已记入「已知边界」§7.4）：`statusEndpoint` 不校验 userinfo，也不拒绝私网/链路本地地址。因为 `api_base` 来自**已签名**清单（信任根是签发权那把 Ed25519），且响应只取几个数字字段、不落原文，所以判定为可接受；但如果将来清单签发权下放到 realm 管理员，这里就需要补私网黑名单。

### 1.6 `retired` 判定（`revoked` 名单 或 `api` 为空）—— PASS

代码：`federation_nodes.go:272` `Retired: revoked[n.ID] || n.Unreachable()`。

用四形态夹具（在线 / 不可达 / 无对外基址 / 已除名）实跑：

```
=== RUN   TestFederationNodesRoster
--- PASS: TestFederationNodesRoster (0.00s)
```

该测试逐条断言：`n2`（`api=""`）→ `retired: true` 且 `api_base: null`；`n3`（在 `Revoked` 里）→ `retired: true` 但**仍在名单里**；`n0` → `retired: false`；`n1`（不可达但有地址）→ `retired: false` 且 `status: unreachable`。节点顺序与清单一致（`n0,n1,n2,n3`），因为客户端按顺序做粘滞/回退。

### 1.7 `GET /api/v1/version` —— PASS

匿名请求的**完整响应头 + body**：

```
HTTP/1.1 200 OK
Access-Control-Allow-Headers: Accept, Content-Type, If-None-Match
Access-Control-Allow-Methods: GET, OPTIONS
Access-Control-Allow-Origin: *
Access-Control-Expose-Headers: ETag, X-Fed-Version
Access-Control-Max-Age: 600
Cache-Control: no-store
Content-Type: application/json; charset=utf-8
Content-Length: 90

{"version":"dev","build_time":"2026-11-13T02:04:47Z","min_client":null,"fed_version":"1"}
```

- 匿名 ✅（无 Authorization，200）
- `Cache-Control: no-store` ✅
- 四个字段齐全 ✅
- `min_client` 未配置时是 **`null`**（不是空串、不是缺字段）✅

配了最低版本时（`DANGEROUS_MIN_CLIENT=v0.44.0 DANGEROUS_VERSION=v0.43.0`）：

```
{"version":"v0.43.0","build_time":"2026-11-13T02:05:30Z","min_client":"v0.44.0","fed_version":"1"}
```

（`version` 为 `dev` 是因为手起进程没设 `DANGEROUS_VERSION`；生产由发布流程注入。）单测 `TestVersionEndpoint` / `TestVersionEndpointMinClient` / `TestVersionEndpointPreflight` 全 PASS。

### 1.8 未验证项（如实标注）

| 项 | 状态 | 原因 |
|---|---|---|
| 多节点清单（≥2 台真实机器）在**真机二进制**上的花名册 | **NOT VERIFIED（真机）** | 本机无 PostgreSQL，多节点清单需要落库（`store.LoadLatestManifest`）后由 `/admin/federation/publish` 发布。真机只验证了「单节点 + 探测失败/成功」两种形态；**多节点四形态**用 `httptest` 夹具覆盖（`TestFederationNodesRoster` 实跑 PASS），未宣称在真机上验过 |
| `internal/store` 的真库用例 | **NOT VERIFIED** | 无 PG，测试自己打 `SKIP`：`未设置 DANGEROUS_TEST_DATABASE_URL，跳过真库用例` |
| `probeTimeout` 夹取到 10s 上限的实际效果 | 未实测 | 需要一份 `probe_timeout_ms` 越界的清单，而 `Policy.Validate` 在入库/发布时就会拒掉，造不出来（代码里那层夹取是「万一漏校验」的兜底） |

---

## 2. F2 —— 客户端选点

### 2.1 `authority=` 规范串 —— PASS（绿 → 红 → 绿，两次输出齐备）

**绿（改前，HEAD 原样）：**

```
$ node --experimental-strip-types scripts/federation-canonical.selftest.ts
ok   golden legacy_without_authority
ok   golden legacy_without_authority：UTF-8 字节数 = 552
ok   golden legacy_without_authority：sha256 与 Go 侧一致
ok   golden revoked_and_retired_nodes
ok   golden revoked_and_retired_nodes：UTF-8 字节数 = 768
ok   golden revoked_and_retired_nodes：sha256 与 Go 侧一致
ok   golden issued_at_offset_normalized
ok   golden issued_at_offset_normalized：UTF-8 字节数 = 438
ok   golden issued_at_offset_normalized：sha256 与 Go 侧一致
...
ok   有 authority：整串逐字节相等
ok   有 authority：9 行 + 末尾换行（split 出 10 段，最后一段为空）
ok   authority 行在 issued_by 之后、policy 之前
ok   authority 必须在 policy 之前（顺序错了签名一样对不上）
ok   老清单（无 authority 键）：hasAuthority 为 false
ok   老清单：整串逐字节相等（与 Go fixedManifest 的 golden 同形）
ok   老清单：规范串里**不出现** authority=
ok   authority.node 为空串：hasAuthority 为 false
ok   空 authority：整串与老清单一致
ok   authority.node 只有空白：hasAuthority 为 false
ok   空白 authority：整串与老清单一致
...
结论：全部通过
EXIT_CODE=0
```

**红（把 `web/src/federation.ts:238-241` 那三行临时注释掉，`canonicalManifest` 里不再 push `authority=` 行）：**

```
── 2. 钉死的期望串（含换行位置与字段顺序）──
FAIL 有 authority：整串逐字节相等
       实际 "dangerous-manifest-v1\nnetwork=dangerous\nrev=4\nissued_at=2026-11-09T15:30:00Z\nissued_by=n0\npolicy=probe_timeout_ms=800;...
       期望 "dangerous-manifest-v1\nnetwork=dangerous\nrev=4\nissued_at=2026-11-09T15:30:00Z\nissued_by=n0\nauthority=n0;pubkey=PUB0\npolicy=...
       第 6 行：实际 "policy=probe_timeout_ms=800;..." / 期望 "authority=n0;pubkey=PUB0"
FAIL 有 authority：9 行 + 末尾换行（split 出 10 段，最后一段为空）
FAIL authority 行在 issued_by 之后、policy 之前
FAIL oneLine：换行被压平，行数不变（9 行）
FAIL golden issued_at_offset_normalized：UTF-8 字节数 = 438
       实际 373
FAIL golden issued_at_offset_normalized：sha256 与 Go 侧一致
       实际 bc27b5bc63d34cba1785842c2af3f071c609ac332a3a2262e5dd5f87c6453ad7
       期望 42026894464043b9907526651e19a4d1df87e70713777f2544d4b90f1d4e36f0

结论：13 项失败 —— 规范化串与服务端不一致时，客户端会**静默**失去全部选点能力
```

**恢复后（`git checkout -- web/src/federation.ts`，确认无残留）：**

```
=== 恢复校验（应无 authority 注释残留）===
无残留 ✅
=== 绿（带真实退出码）===
EXIT_CODE=0
结论：全部通过
```

> 补充一条有价值的观察：**红的那一轮里「authority 自签：trusted=true / verify=valid」仍然是 ok**。原因是签名往返测试用同一个 `canonicalManifest` 既签又验，自己和自己对得上。也就是说：**真签名往返测不出这一类 bug，只有跨语言 golden 向量能测出来**。这正是 `f810f40` 那个提交存在的意义，建议保留并在注释里写明。

位置与条件（`web/src/federation.ts:228-248`）逐行核对：`lines` 依次 push `dangerous-manifest-v1` / `network` / `rev` / `issued_at` / `issued_by`，然后 `if (hasAuthority(m))` 才 push `authority=<node>;pubkey=<pubkey>`，再 push `policy` / 各 `node=` / `revoked=`。即：**在 `issued_by=` 之后、`policy=` 之前，且只在 `authority.node` 非空时输出**（`hasAuthority` 走 `trimSpace(node) !== ''`，`:177-179`）。

### 2.2 跨语言 golden 向量（同一份文件、逐字节比对）—— PASS

两侧确实读**同一个文件**：

- Go：`server/internal/federation/canonical_vectors_test.go:26` → `const canonicalVectorPath = "testdata/canonical_vectors.json"`（相对包目录 = `server/internal/federation/testdata/canonical_vectors.json`）
- JS：`web/scripts/federation-canonical.selftest.ts:39` → `join(REPO, 'server', 'internal', 'federation', 'testdata', 'canonical_vectors.json')`

文件本身：`sha256 = 28972a0030e5fa60ec6d02173413e137fa46e6b14ea5a66b056f29c782c3410b`，顶层 `{note, schema, format, vectors[]}`，每个 vector 带 `manifest` + `canonical` 原文 + `canonical_bytes` + `canonical_sha256_hex`。

JS 侧不只比字符串，还独立核字节数与 sha256（`selftest.ts:171-187`）：`golden xxx：UTF-8 字节数 = 552` / `golden xxx：sha256 与 Go 侧一致` —— 即**三重判据**：逐字节串、UTF-8 字节长度、sha256。Go 侧：

```
=== RUN   TestCanonicalVectors
--- PASS: TestCanonicalVectors (0.00s)
ok  	github.com/qclaw/dangerous/internal/federation	0.564s
```

JS 侧：`结论：全部通过`（见 §2.1 绿）。

### 2.3 手填地址校验 `web/src/node-origin.ts` —— PASS（自造 51 条全绿）

作者自带 40 条向量之外，QA **另写了 51 条独立向量**（脚本不进仓库，仅验收用）。规则逐条核：

```
── A. https 纯 origin ──
ok   "https://a.com" → "https://a.com"
ok   "https://a.com/" → "https://a.com"
ok   "https://A.COM" → "https://a.com"
ok   "https://a.com:443" → "https://a.com"
ok   "https://a.com:8443" → "https://a.com:8443"
ok   "  https://a.com  " → "https://a.com"
── B. 公网 http 必须拒 ──
ok   "http://a.com" → null
ok   "http://example.com:8080" → null
── C. 带 path / query / hash 一律拒 ──
ok   "https://a.com/path" → null
ok   "https://a.com?q=1" → null
ok   "https://a.com#frag" → null
ok   "https://a.com//" → null
── D. 内网 http 必须放行 ──
ok   "http://localhost:8080" → "http://localhost:8080"
ok   "http://127.0.0.1:3000" → "http://127.0.0.1:3000"
ok   "http://192.168.1.5:8000" → "http://192.168.1.5:8000"
ok   "http://10.0.0.7" → "http://10.0.0.7"
ok   "http://172.16.0.9:9000" → "http://172.16.0.9:9000"
ok   "http://172.31.255.254" → "http://172.31.255.254"
ok   "http://127.0.0.53" → "http://127.0.0.53"
ok   "http://localhost" → "http://localhost"
ok   "http://localhost:80" → "http://localhost"
── E. 内网边界：172.15 / 172.32 / 192.169 不属于私网 ──
ok   "http://172.15.0.1" → null
ok   "http://172.32.0.1" → null
ok   "http://192.169.0.1" → null
ok   "http://11.0.0.1" → null
ok   "http://localhost.evil.com" → null
── F. scheme 与畸形 ──
ok   "ftp://a.com" → null
ok   "javascript:alert(1)" → null
ok   "file:///etc/passwd" → null
ok   "https://" → null
ok   "" → null
ok   "   " → null
ok   "a.com" → null
ok   "//a.com" → null
── G. userinfo 钓鱼 ──
ok   "https://user:pass@a.com" → null
ok   "https://real.com@evil.com" → null
ok   "https://a.com@b.com" → null
── H. 端口边界 ──
ok   "https://a.com:" → null
ok   "https://a.com:0" → null
ok   "https://a.com:65536" → null
ok   "https://a.com:abc" → null
ok   "https://a.com:65535" → "https://a.com:65535"
── I. IPv6 ──
ok   "http://[::1]:8080" → "http://[::1]:8080"
ok   "http://[::1]" → "http://[::1]"
ok   "http://[::2]" → null
── J. parseServerOrigin 的拒绝理由必须具体（不含糊）──
ok   "" → ok=false error="请填写服务器地址"
ok   "https://a.com/x" → ok=false error="只填到域名或 IP，不要带路径、参数或 #"
ok   "http://a.com" → ok=false error="公网地址必须用 https（明文 http 会让登录凭证暴露在链路上）；内网地址可用 http"
ok   "ftp://a.com" → ok=false error="只支持 http / https 地址"
ok   "https://user:pass@a.com" → ok=false error="地址格式不对，示例：https://example.com"
ok   合法地址 → ok=true origin=https://a.com

共 51 条，失败 0 条
```

覆盖了任务书点名的全部 11 个用例，另外补了：默认端口归一化、`172.16-31` 三段边界（15/32 必须拒）、`localhost.evil.com` 前缀伪装、`192.169` 近似段、端口 0/65535/65536/非数字、IPv6 环回与非环回、大小写 scheme/host。纯函数、零依赖（`node-origin.ts` 只有正则与字符串操作，无 import）。

### 2.4 内置种子节点 —— PASS（与内联脚本逐字一致）

```
内联 DANGEROUS_SEEDS = ["https://<N0_PUBLIC_HOST>","https://<USER_DOMAIN>"]
src SEED_NODES      = ["https://<N0_PUBLIC_HOST>","https://<USER_DOMAIN>"]
逐字一致： ✅ 一致
数量： 2 (主 + 备 → ✅ 至少 2 个 )
全部是纯 origin 且 https： ✅
```

- `web/src/seed-nodes.ts:29-34` 是编译期常量数组（不是从网络/配置读的），主 = cpolar 隧道入口，备 = 另一台自建机；
- `web/index.html:295` 的 `var DANGEROUS_SEEDS = [...]` 与本文件**逐字一致**（含顺序）；
- 两份抄本的一致性由 `rescue-inline.selftest.ts:161-164` 的逐字节比对守住（实跑 PASS）。

### 2.5 内联 ES5 救援页 —— PASS（最坏形态实测通过）

**① 默认隐藏**

```
ok   CSS：`#dangerous-rescue { display: none; }` 存在
ok   只有 `[data-open=1]` 才把救援层放出来
ok   HTML 里没有预置 data-open（默认不显示）
```

**② 最坏形态（`/assets/*.js` 全部 502）真的跑起来了**

做法：把 `web/index.html` **单独**拿进一个空目录，只放这一个文件，用 `python3 -m http.server` 提供（等价于「所有 `/assets/*.js` 都不存在」），再把 HTML 里的内联脚本原文抠出来，在**QA 自己手写的最小 DOM 桩**里执行（与仓库自带 selftest 的实现各自独立，交叉验证）。

网络层先证明它自给自足：

```
$ curl -D - http://127.0.0.1:18123/index.html
HTTP/1.0 200 OK
Content-type: text/html
Content-Length: 31292

$ curl -o /dev/null -w "%{http_code}" http://127.0.0.1:18123/assets/index-abc.js
404        ← 模拟 bundle 全挂

送出的一份 HTML 里救援三要素都在：
ok   '#dangerous-rescue { display: none; }'
ok   'id="dangerous-rescue"'
ok   '/* @dangerous:rescue:begin */'
ok   'DANGEROUS_SEEDS'
```

行为层（无 React、`#root` 为空、三台候选全探不通）：

```
── 2. 最坏形态：无 React bundle、全部探不通 ──
ok   救援层 data-open=1（界面出现）
ok   并发探了 3 个候选（当前 + 主种子 + 备种子），实际 3
ok   两个内置种子都被探过
ok   候选列表里当前 origin 标了「当前」
ok   候选里有主种子
ok   候选里有备种子
ok   显示救援层本身**不跳转**
ok   模拟前提成立：#root 为空（React 从未挂载）
```

三条路都走到（**这是任务书点名的必做项**）：

```
── 4. 手填地址三条分支 ──
ok   合法 https → 跳到 https://a.com/
ok   公网 http → 不跳转
ok   公网 http → 给出提示文案
ok   带路径 → 不跳转
ok   带路径 → 提示点名「不要带路径」
ok   内网 http → 允许跳转（内网自建是正常用法）
── 5. 粘贴目录文件 ──
ok   解析完成后一次导航都没发生（绝不自动跳）
ok   列出 2 个合法地址（公网 http 那条被跳过），实际 2
ok   每条都标了「未校验」
ok   提示里说明了跳过几个格式不对的地址
ok   手动点选后才跳转到所选地址
── 7. 文件导入 ──
ok   导入文件后一次导航都没发生
ok   从文件里解析出的地址进了列表
```

开关与 dev 端口：

```
ok   ?rescue=1 → 强制显示
ok   ?rescue=1 → 不必先探测（直接显示）
ok   ?rescue=0 → 强制隐藏
ok   ?rescue=0 → 一次探测都不发
ok   5173（vite dev）→ 不探测
ok   5173 → 救援层不出现，不挡热更新
```

合计 **41 条断言，失败 0 条**。

**③ 语法必须是 ES5 + 不含禁用 API**

```
内联脚本字节数: 19989
ok   ES5 无 箭头函数 =>
ok   ES5 无 模板字符串 `
ok   ES5 无 const
ok   ES5 无 let
ok   ES5 无 class 声明
ok   ES5 无 展开运算符 ...
ok   ES5 无 for...of
ok   ES5 无 async/await
ok   ES5 无 Promise
ok   ES5 无 默认参数 =
ok   禁用 API 'crypto.randomUUID(': 0 处
ok   禁用 API '.at(-1)': 0 处
ok   禁用 API 'structuredClone(': 0 处
ok   禁用 API 'Object.hasOwn(': 0 处
ok   禁用 API '.replaceAll(': 0 处
ok   禁用 API 'AbortSignal.timeout(': 0 处
违禁合计: 0
```

### 2.6 验签失败绝不自动跳 —— PASS（但见 §6 的口径差异）

自动跳转路径逐条核：

| 路径 | 代码位置 | 判据 | 判 |
|---|---|---|---|
| 登录页自动推荐 / 多节点下拉 | `Login.tsx:123-127` | `if (found.trusted) { setCandidates(list); return; }` —— **只有 `trusted === true` 才进 `candidates`** | ✅ |
| 登录页「推荐」标签 | `Login.tsx:149`、`:375` | `best` 只从 `candidates` 里筛；`candidates` 只有 trusted 分支才会被赋值 | ✅ |
| 登录页掉线后自动换节点 | `NodeGuard.tsx:52-56` | `if (!found || !found.trusted) { setNotice('暂时找不到可用的服务器，正在重试…'); return; }` —— **trusted 不成立就整段 return，连 probe 都不做** | ✅ |
| 登录前「点选某台服务器」 | `Login.tsx:152-160` | 只有 `onClick={() => pick(c)}` 触发（`:371` / `:488`），是**人的点击**，没有任何 effect 自动调用 | ✅ |
| 导入目录文件 | `nodes.ts:570-579`、`:643-648` | 只解析 + 验签，**不写缓存、不跳转**；`trusted` 原样返回给调用方；`Login.tsx:240-248` 未验过签时只标「未校验」 | ✅ |
| 救援页导入 | `index.html:633-688` | 注释即判据：「只做『解析 + 列出来』，**绝不自动跳转**」；实测 3 条导入路径导航次数均为 0 | ✅ |

`federation.ts` 侧：`verifyManifest`（`:366-410`）三态明确 —— 无签名 → `invalid`；无 Ed25519 → `unsupported`（**「验不了」绝不等于「验过了」**）；有 authority 时只认签发权那一把，找不到它自己的签名 → `invalid`。`loadManifest`（`:455-481`）任何失败返回 `null`，不抛异常。

**没有「验不过就随便连一个」的实现。** 唯一的放宽是：**未验签的候选会以「未校验」标签展示出来，等用户点一下**（`Login.tsx:131-141`）—— 这与 PRD §2.4 的明确要求一致（见 §6），但比任务书的口径宽，需要 team-lead 定夺。

---

## 3. F3 —— 更新提醒

### 3.1 `web/src/version.ts` 的四个函数 —— PASS（自造 29 条向量全绿）

```
── 1. compareVersions：必须逐段数值比较 ──
ok   v0.43.0 > v0.9.0（按字符串比会得到反的结论）
ok   v0.9.0 < v0.43.0
ok   v0.43 与 v0.43.0 相等（缺段补 0）
ok   无 v 前缀与有 v 前缀相等
ok   大写 V 前缀也认
ok   v0.43.0 < v0.43.1
ok   v1.0.0 > v0.99.99
ok   同版本相等
── 2. isVersionNewer：只是「两端版本号不一致」 ──
ok   相同 → 无新版本
ok   不同 → 有新版本
ok   服务端版本为空 → 不谎报（返回 false）
ok   本地版本为空 → 不谎报（返回 false）
ok   两侧空白被 trim 后相等
ok   边界：v0.43 与 v0.43.0 被判为「有新版本」（严格不等语义）
── 3. isBelowMinClient：只用于提示的那一行 ──
ok   v0.43.0 < min v0.44.0 → true
ok   等于最低要求 → false
ok   高于最低要求 → false
ok   min_client 为 null → false（不提示）
ok   min_client 为空串 → false
ok   v0.10.0 不低于 v0.9.0（字符串比会误报）
ok   本地版本为空 → false（不误报）
```

任务书点名的边界全部覆盖：`v0.43.0` vs `v0.9.0`（数值比，不是字符串比 ✅）、`v0.43` vs `v0.43.0`（`compareVersions` 相等；`isVersionNewer` 判为「有差异」，见 §8 边界）、非 `v` 前缀、null/空串。

### 3.2 `shouldAutoCheck` 的 1 小时节流 + 5 分钟强核 —— PASS

```
── 4. shouldAutoCheck：1 小时节流 + 刚更新重载 5 分钟强核 ──
ok   从未检查过（key 为空）→ 立即检查
ok   只读不写：shouldAutoCheck 不产生副作用
ok   writeLastCheckAt 落到 localStorage 的 dangerous.version.last_check_at
ok   59 分钟前检查过 → 节流，不查
ok   61 分钟前检查过 → 该查
ok   正好 1 小时 → 该查（边界含等号）
ok   10 秒前检查过 → 节流
ok   markReloadAttempted 落在 sessionStorage
ok   刚更新重载（5 分钟内）→ 强制再核一次（绕过 1 小时节流）
ok   清掉重载标记后 → 回到 1 小时节流
ok   重载标记超过 5 分钟 → 不再强制，回到节流
ok   4 分 59.999 秒前重载 → 仍在窗口内，强制再核
ok   隐私模式（storage 抛错）→ 内存兜底，首次可查
ok   隐私模式下内存兜底仍然节流（不会每次回前台都打接口）
```

键名与代码一致：`dangerous.version.last_check_at`（localStorage，`version.ts:55`）、`dangerous.version.reload_attempted_at`（sessionStorage，`:57`）。两个分支都实测了，包括「重载标记过期后回落到节流」这个容易写错的组合，以及隐私模式下 storage 抛异常的兜底。

### 3.3 「我」页的手动入口 —— PASS

`web/src/pages/tabs/MeTab.tsx:140-163`：**第三组** `<div className="menu me-menu">` 里第 4 行就是「检查更新」入口：

```tsx
<button type="button" className="menu-row" onClick={() => onOpen('update')}>
  <MenuIcon tone="green"><RefreshIcon /></MenuIcon>
  <span className="label">检查更新</span>
  {updateAvailable ? <span className="me-new">有新版本</span> : <span className="val">{APP_VERSION}</span>}
  <span className="chev">›</span>
</button>
```

- 右侧平时显示 `APP_VERSION`（`version.ts:43`，来自 `vite.config.ts:8/14` 读仓库根 `VERSION` 注入的 `__APP_VERSION__`），有新版本时换成红字「有新版本」；
- 数据源：`MainLayout.tsx:484` → `updateAvailable={versionSnapshot !== null && versionSnapshot.newer}`；
- 手动检查页 `UpdatePage.tsx` 有「当前版本 / 服务器版本 / 检查状态 / 重新检查」，`Recheck` 走 `checkVersion()`（不受节流限制，符合「手动绕过」的口径）。

自动检查接线也在：`MainLayout.tsx:375-399` —— 挂载时 `check()` 一次 + `visibilitychange` 回到前台再查，两者都过 `shouldAutoCheck()`，失败 `.catch(() => {})` 静默。

**功能 PASS，但这条入口把门禁弄红了**：`'update'` 是合法 `SubPageKey`（`SubPage.tsx:42-43`），`MainLayout.tsx:221-222` 也已 `case 'update': return <UpdatePage />`，`tsc --noEmit` 通过 —— 按钮点得进真实页面，不是死按钮。但上一轮遗留的契约测试 `TestQAMeTabHasNoDeadButtonsAndLayoutContract` 硬编码了一份 SubPageKey 白名单，本次没跟着加 `'update'`，于是 `go test ./... -count=1` 红（详见 §5.2 与 K9-0）。**结论：F3 功能没问题，测试要补两个字符串。**

### 3.4 `min_client` 只提示不拦截 —— PASS（全仓库调用点逐处说明）

全仓库 grep `min_client|minClient|MinClient|isBelowMinClient`，**服务端 2 处、前端 3 处**，没有第 4 类：

| # | 位置 | 作用 | 有没有拦截面 |
|---|---|---|---|
| 1 | `server/internal/config/config.go:44,196` | 读环境变量 `DANGEROUS_MIN_CLIENT` 存进 `Config.MinClient` | ❌ 只是配置字段，无判断 |
| 2 | `server/internal/httpapi/version.go:65-68` | 非空 → 塞进 `/api/v1/version` 的响应体 | ❌ 只写响应，不做拒绝 |
| 3 | `web/src/version.ts:189-192` | `isBelowMinClient()` 纯比较函数 | ❌ 无副作用 |
| 4 | `web/src/version.ts:240` | `fetchVersionInfo` 解析字段 | ❌ 无判断 |
| 5 | `web/src/version.ts:260` | `checkVersion` 把 `minClient` 放进快照 | ❌ 无判断 |
| 6 | `web/src/pages/sub/UpdatePage.tsx:135-136` | `const tooOld = ... isBelowMinClient(APP_VERSION, minClient)` | ❌ 只算布尔 |
| 7 | `web/src/pages/sub/UpdatePage.tsx:165-169` | `{tooOld && <p className="upd-warn">…</p>}` | ❌ **只渲染一行 `.upd-warn` 文本** |

关键反证：

- `.upd-warn` 里那句文案自己写明「**这只影响提示，不影响登录和收发消息**」（`UpdatePage.tsx:167`）；
- `Login.tsx` 全文**没有** `min_client` / `minClient` / `isBelowMinClient` 的任何引用（grep 结果为空）；
- `api.ts` / `MainLayout.tsx` / `App.tsx` / `RequireAuth` 里也都没有；
- 服务端 `version_test.go:86-97` 有一条专门的回归断言：配了 `min_client` 之后，既有匿名接口仍须全部 200 —— 它替我们把「有没有人偷偷把它塞进中间件」这件事钉住了。

**没有跳转、没有拦登录、没有拦发消息。** 结论成立。

---

## 4. F4 —— 未读标记

全部 64 条断言实跑通过（其中 badge 部分 41 条）。

### 4.1 标题前缀三种形态 + 归零真恢复 —— PASS（贴实际算出的字符串）

```
── 5. badge：标题前缀的三种形态 ──
ok   0 → 标题 = "危险"
ok   3 → 标题 = "(3) 危险"
ok   99 → 标题 = "(99) 危险"
ok   100 → 标题 = "(99+) 危险"
ok   120 → 标题 = "(99+) 危险"
ok   3 → 0：标题从 "(3) 危险" 恢复成 "危险"（不是 "(0) 危险"）
ok   归零后标题里不含 "(0)"
ok   自定义 baseTitle 生效
ok   归零恢复成自定义 baseTitle
ok   负数 → 当 0 处理
ok   NaN → 当 0 处理
ok   小数向下取整
```

- `0 → "危险"`、`3 → "(3) 危险"`、`120 → "(99+) 危险"` 三个点名的形态都实测出了确切字符串；
- **归零恢复的是 `baseTitle` 本身**（`badge.ts:73-77` `if (count <= 0) return baseTitle;`），不是 `"(0) 危险"`；
- 默认 `baseTitle` = `'危险'`（`badge.ts:26`），与 `web/index.html` 的 `<title>危险</title>` 一字不差（实测 `title = '危险'`）；`MainLayout.tsx:366` 调用时不传 opts，所以用的是这个默认值 —— 两处对得上。

### 4.2 favicon 红点 —— PASS

```
ok   favicon 已换成 canvas 合成的 data URL
ok   有未读 → 两个 link 都写 data URL
ok   第二个 link 也被替换
ok   归零 → 第 1 个 link setAttribute 回备份原文（含查询串）
ok   归零 → 第 2 个 link 也恢复原文
```

`badge.ts:141-176` 画红点（192×192 canvas，白描边 + 红心），`toDataURL('image/png')`；`:190-197` 归零时 `setAttribute('href', originalHref)` 写回**启动时备份的 attribute 原文**（不是硬编码路径），所以 `/icons/icon-192.png?v=1` 这种带查询串的 href 也能原样还原 —— 上表第 3 条实测就是这个用例。

### 4.3 `setAppBadge` 必须 `typeof === 'function'` —— PASS

```
── 8. badge：setAppBadge 必须 typeof === function 才调 ──
ok   环境没有 setAppBadge → 调用不抛错（不会 TypeError）
ok   没有 API 时一次都不调用
ok   有 setAppBadge → 被调用一次且参数是 7
ok   归零 → 调用 clearAppBadge
ok   setAppBadge 内部抛错（策略拒绝）→ 被 try/catch 吞掉，不冒泡到界面
ok   系统角标失败**不影响**标题分支
ok   canvas.getContext 抛错 → 被 try/catch 吞掉
ok   favicon 失败不影响标题分支
ok   favicon 失败不影响系统角标分支
```

还有一个容易漏的细节被测到了：`setAppBadge` 返回的 promise 如果被策略拒绝（`p.catch`），不会变成 unhandled rejection（`badge.ts:226-232`）。

### 4.4 幂等 —— PASS

做法：先 `applyUnreadBadge(3)`，再把 `document.title` 从外部改成别的值，然后用**同样的入参**再调一次。如果函数体真的又跑了一遍，标题会被写回 `(3) 危险`。

```
── 6. badge：幂等（入参不变不重画）──
ok   入参不变 → 直接 return：函数体没再执行（标题保留了外部改动）
ok   入参变化 → 正常重新应用
```

判据在 `badge.ts:262-267`：`n === lastCount && baseTitle === lastBaseTitle && dotColor === lastDotColor` → `return`。

### 4.5 驱动点只有一个 —— PASS

全仓库 grep `applyUnreadBadge`，命中只有 2 处：

```
web/src/badge.ts:257          定义
web/src/pages/MainLayout.tsx:37   import
web/src/pages/MainLayout.tsx:366  调用（在 useEffect([rt.unreadTotal]) 内）
```

```tsx
useEffect(() => {
  applyUnreadBadge(rt.unreadTotal);
}, [rt.unreadTotal]);
```

没有第二处调用点、没有别处再调一次。`unreadTotal` 的算法在 `realtime.tsx:754`（未读且未静音的会话求和），与「未读数」语义一致。

---

## 5. 门禁与一致性

### 5.1 `cd web && npm run build` —— PASS（全绿）

实际执行的是 `test:av && test:fed && tsc --noEmit && vite build`。最后 20 行：

```
ok   导入普通 JSON → 不列表、不跳转
ok   导入普通 JSON → 提示「这不是一份节点目录文件」
ok   导入非 JSON 文本 → 提示解析失败

结论：全部通过
vite v6.4.5 building for production...
transforming...
✓ 178 modules transformed.
rendering chunks...
computing gzip size...
dist/index.html                             31.39 kB │ gzip:  10.05 kB
dist/assets/index-CdwNBGma.css              96.56 kB │ gzip:  18.02 kB
dist/assets/ArticlesPage-NXbN6gr.js         4.00 kB │ gzip:   1.77 kB │ map:    14.21 kB
dist/assets/markdown-V-mekNHv.js            5.99 kB │ gzip:   2.30 kB │ map:    29.43 kB
dist/assets/ArticlePage-7DLwbsbl.js         11.71 kB │ gzip:   4.28 kB │ map:    39.22 kB
dist/assets/ArticleEditPage-DGyVr0P6.js     21.04 kB │ gzip:   7.45 kB │ map:    82.23 kB
dist/assets/index-skryU_R4.js              543.06 kB │ gzip: 169.32 kB │ map: 2,194.70 kB
dist/assets/heic2any-DezMJ13P.js         1,353.00 kB │ gzip: 341.30 kB │ map: 1,405.94 kB

(!) Some chunks are larger than 500 kB after minification. Consider:
- Using dynamic import() to code-split the application
- Use build.rollupOptions.output.manualChunks to improve chunking
- Adjust chunk size limit for this warning via build.chunkSizeWarningLimit.
✓ built in 1.77s
```

（chunk 体积告警是既有的，本次无新增依赖、无新增 chunk 分类问题。）`web/dist/` 已被 `.gitignore:7` 忽略，构建未污染工作区。

**门禁真的能拦住吗？** 顺手验了一下链路完整性：失败时 `selftest` 设 `process.exitCode = 1`，

```
带 exitCode=1 的 node 退出码 = 1
(node -e "process.exitCode = 1" && echo "不该到这里") || echo "链已中断 → npm run build 会失败 ✅"
链已中断 → npm run build 会失败 ✅
```

即 §2.1 那次「红」如果发生在 CI 上，`npm run build` 会真的红，不会静默放行。

### 5.2 `cd server && go test ./...` —— **FAIL（带 `-count=1`）**

**先说我踩的坑**：第一次跑 `go test ./...` 时 `internal/httpapi` 显示 `ok (cached)`，我当成了全绿。但 `profile_qa_test.go` 是**读 `web/` 源码做静态契约断言**的测试 —— `go test` 的缓存键只看 `.go` 文件的哈希，改了前端不会让缓存失效。测试文件自己的注释就写着这条（`profile_qa_test.go:678-680`）：

```go
// 本测试读取 web/ 源码做契约断言，而 go test 的缓存只对 Go 文件哈希敏感，
// 因此改过 web/ 之后必须用 go test -count=1 复核，否则会拿到过期的 ok(cached)。
```

带 `-count=1` 重跑，**红了**：

```
$ cd server && go test ./... -count=1
...
ok  	github.com/qclaw/dangerous/internal/federation	1.995s
ok  	github.com/qclaw/dangerous/internal/fedsync	2.352s
2026/11/13 10:18:31 ERROR 读取机器人失败 bot_id=5 err="stub db: connection refused"
2026/11/13 10:18:32 ERROR federation: node directory unavailable err="node private key not loaded"
2026/11/13 10:18:32 ERROR federation: manifest unavailable err="node private key not loaded"
2026/11/13 10:18:32 WARN federation: directory auth failed err="s2s: 签名不匹配"
2026/11/13 10:18:32 WARN federation: directory auth failed err="s2s: 签名不匹配"
2026/11/13 10:18:32 WARN federation: directory auth failed err="s2s: 签名不匹配"
2026/11/13 10:18:32 WARN federation: directory auth failed err="node private key not loaded"
--- FAIL: TestQAMeTabHasNoDeadButtonsAndLayoutContract (0.00s)
    profile_qa_test.go:699: MeTab 出现未定义的 SubPageKey "update"
FAIL
FAIL	github.com/qclaw/dangerous/internal/httpapi	4.390s
ok  	github.com/qclaw/dangerous/internal/limiter	3.035s
ok  	github.com/qclaw/dangerous/internal/media	4.253s
ok  	github.com/qclaw/dangerous/internal/mention	3.665s
ok  	github.com/qclaw/dangerous/internal/normalize	4.115s
ok  	github.com/qclaw/dangerous/internal/push	4.291s
ok  	github.com/qclaw/dangerous/internal/realtime	4.155s
ok  	github.com/qclaw/dangerous/internal/sensitive	4.451s
ok  	github.com/qclaw/dangerous/internal/store	4.556s
?   	github.com/qclaw/dangerous/internal/store/seeds	[no test files]
?   	github.com/qclaw/dangerous/internal/view	[no test files]
ok  	github.com/qclaw/dangerous/internal/ws	5.047s
FAIL
```

单独复现（排除偶发）：

```
$ go test ./internal/httpapi/ -run 'TestQAMeTabHasNoDeadButtonsAndLayoutContract' -count=1 -v
=== RUN   TestQAMeTabHasNoDeadButtonsAndLayoutContract
    profile_qa_test.go:699: MeTab 出现未定义的 SubPageKey "update"
--- FAIL: TestQAMeTabHasNoDeadButtonsAndLayoutContract (0.00s)
FAIL
FAIL	github.com/qclaw/dangerous/internal/httpapi	0.275s
FAIL
```

**性质判定：测试侧缺陷，不是产品缺陷。**

- 产品侧是**对的**：`'update'` 确实是合法键 ——
  ```
  web/src/pages/SubPage.tsx:42-44
    // v0.43.0：检查更新（「我 → 检查更新」，入口在 MeTab）
    | 'update';

  web/src/pages/MainLayout.tsx:221-222
    case 'update':
      return <UpdatePage />;
  ```
  且 `npm run build` 的 `tsc --noEmit` 全绿（如果键不合法，这里会先报错）。
- 测试侧是**过期的**：`profile_qa_test.go:691` 的正向清单和 `:702-706` 的 `switch` 白名单都只有 6 个键，本次新增的 `'update'` 没被加进去：
  ```go
  for _, key := range []string{"profile", "qrcode", "settings", "privacy_settings", "privacy_notice", "admin-tools"} {
  ...
  switch key {
  case "profile", "qrcode", "settings", "privacy_settings", "privacy_notice", "admin-tools":
  default:
      t.Errorf("MeTab 出现未定义的 SubPageKey %q", key)
  ```

即：**新增入口时该同步更新这条契约测试的白名单，漏了**。后果是 `go test ./...` 红、CI/发布过不去（详见 K9-0）。修法是两处各加一个 `"update"`（约 2 个字符的改动），不是改产品代码。

**因缺 PG 未验证的用例**（测试自己 SKIP，不是我跳过的）：

```
    recall_media_test.go:101: 未设置 DANGEROUS_TEST_DATABASE_URL，跳过真库用例
--- SKIP: TestRecallMediaMessageSucceeds (0.00s)
    recall_media_test.go:177: 未设置 DANGEROUS_TEST_DATABASE_URL，跳过真库用例
--- SKIP: TestUnrecalledMediaStillNeedsBlob (0.00s)
```

本机核查：`pg_isready` 不存在、`psql` 未安装 → 确实没有 PostgreSQL，所以 `internal/store` 的真库分支整体 NOT VERIFIED。

本轮相关单测单独实跑：

```
=== RUN   TestBrowserCompatNoUnpolyfilledAPIs
--- PASS: TestBrowserCompatNoUnpolyfilledAPIs (0.02s)
=== RUN   TestFederationNodesRoster
--- PASS: TestFederationNodesRoster (0.00s)
=== RUN   TestFederationNodesCacheAndSingleflight
--- PASS: TestFederationNodesCacheAndSingleflight (0.00s)
=== RUN   TestFederationNodesColdSingleflight
--- PASS: TestFederationNodesColdSingleflight (0.00s)
=== RUN   TestFederationNodesWithoutKey
--- PASS: TestFederationNodesWithoutKey (0.00s)
=== RUN   TestFederationDirectoryStillRequiresSignature
--- PASS: TestFederationDirectoryStillRequiresSignature (0.00s)
=== RUN   TestVersionEndpoint
--- PASS: TestVersionEndpoint (0.00s)
=== RUN   TestVersionEndpointMinClient
--- PASS: TestVersionEndpointMinClient (0.01s)
=== RUN   TestVersionEndpointPreflight
--- PASS: TestVersionEndpointPreflight (0.00s)
PASS
ok  	github.com/qclaw/dangerous/internal/httpapi	0.576s
```

### 5.3 `browser_compat_test.go` 的禁用 API 扫描 —— PASS（但 `uuid.ts` 的豁免强度不足，见下）

按你的要求带 `-count=1` 复跑（**这个包在 §5.2 里已经证明缓存会骗人，所以必须禁缓存**）：

```
$ cd server && go test ./internal/httpapi/ -run 'TestBrowserCompat|TestCSSInset' -count=1 -v
=== RUN   TestBrowserCompatNoUnpolyfilledAPIs
--- PASS: TestBrowserCompatNoUnpolyfilledAPIs (0.01s)
=== RUN   TestCSSInsetHasFallback
--- PASS: TestCSSInsetHasFallback (0.00s)
PASS
ok  	github.com/qclaw/dangerous/internal/httpapi	1.128s
```

（`TestCSSInsetHasFallback` 也在里面：它数 `inset: 0;` 与 `top: 0; right: 0; bottom: 0; left: 0; inset: 0;` 的出现次数是否相等，防旧 Safari 遮罩失效。）

禁用名单与代码一致（`browser_compat_test.go:26-35`）：`crypto.randomUUID(` / `.at(-1)` / `structuredClone(` / `Object.hasOwn(` / `.replaceAll(` / `AbortSignal.timeout(`。全部**带左括号**，只匹配真实调用，避免把注释里提到的 API 名当成使用。

#### `uuid.ts` 的豁免：我的判断是**「整文件跳过 + 3 条子串存在性断言」，强度不够**

代码实际是这样（`browser_compat_test.go:44-47` 与 `:64-78`）：

```go
// 兼容层自身必须调用这些 API，跳过。
if filepath.Base(path) == "uuid.ts" {
    return nil          // ← 对 uuid.ts 是**整文件**跳过全部 6 个 banned 检查
}
...
u := string(uuidSrc)
for _, want := range []string{
    `typeof crypto.randomUUID === 'function'`, // 一级：原生
    "crypto.getRandomValues",                  // 二级：手搓 v4
    "Date.now().toString(16)",                 // 三级：时间戳兜底
} {
    if !strings.Contains(u, want) { ... }      // ← 只判断「这三个子串在文件里出现过」
}
```

所以它并**没有**校验「调用被包在 `typeof` 判断里」，只校验「文件里存在这行字符串」。为了不靠推理、直接拿证据，我做了一次变体实验：把 `crypto.randomUUID()` 的调用**挪到守卫之外**（同时保留 `typeof crypto.randomUUID === 'function'` 那行字符串），看门禁会不会红。

```
=== 变体后跑门禁（-count=1）===
=== RUN   TestBrowserCompatNoUnpolyfilledAPIs
--- PASS: TestBrowserCompatNoUnpolyfilledAPIs (0.01s)
PASS
ok  	github.com/qclaw/dangerous/internal/httpapi	0.258s
=== 立即恢复 ===
(空=已恢复干净)      ← cp 备份回滚 + git status 确认无残留
```

**门禁仍然 PASS。** 也就是说：如果我（或将来任何人）把 `uuid.ts` 改成「无守卫地直接调 `randomUUID`」，这条门禁**抓不到** —— 而这正是它当初要防的那个线上故障（`crypto.randomUUID is not a function`，发送按钮整体失效）。

**但当前代码本身是对的**，我逐行读过 `web/src/uuid.ts:68-77`：

```ts
export function newId(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    try {
      return crypto.randomUUID();
    } catch {
      /* 某些内核在非安全上下文抛 SecurityError，继续降级 */
    }
  }
  return fromRandomValues() ?? fallbackId();
}
```

- 唯一的 `crypto.randomUUID()` 调用就在 `typeof === 'function'` 判断**内部**，且被 `try/catch` 包住（非安全上下文抛 `SecurityError` 也能降级）；
- 二级 `fromRandomValues()` 先判 `typeof crypto === 'undefined' || typeof crypto.getRandomValues !== 'function'`，再 `try/catch`；
- 三级 `fallbackId()` 只用 `Date.now()` + `Math.random()`，不依赖任何新 API；
- `hex2()` 刻意不用 `padStart`（注释写明，避免 ES2017 内置方法依赖）。

结论：**代码合格，门禁强度不合格**。这是「绿了但不能代表安全」，所以我没有因为它 PASS 就放过，单列为 K9-5（建议把豁免从「整文件跳过」改成「位置约束」）。

**门禁覆盖范围的另一个空白（顺手补上了）**：该测试只 `WalkDir(filepath.Join(root, "src"))`（`:37-41`）且只处理 `.ts` / `.tsx` —— **`web/index.html` 里的内联脚本不在扫描范围内**。本次我另用手写扫描补了这一块，结果 0 处（§2.5 ③）。建议后续把这个文件也纳入门禁（见 K9-3）。

### 5.4 零新依赖 —— PASS

```
$ git diff fd30a83~1..HEAD -- web/package.json server/go.mod server/go.sum
diff --git a/web/package.json b/web/package.json
index 0895f5a..a9b0315 100644
--- a/web/package.json
+++ b/web/package.json
@@ -10,9 +10,10 @@
   "scripts": {
     "dev": "vite",
     "typecheck": "tsc --noEmit",
-    "build": "npm run test:av && tsc --noEmit && vite build",
+    "build": "npm run test:av && npm run test:fed && tsc --noEmit && vite build",
     "preview": "vite preview",
-    "test:av": "node --experimental-strip-types scripts/av-pipeline.selftest.ts && ..."
+    "test:av": "node --experimental-strip-types scripts/av-pipeline.selftest.ts && ...",
+    "test:fed": "node --experimental-strip-types scripts/federation-canonical.selftest.ts && node --experimental-strip-types scripts/federation-roster.selftest.ts && node --experimental-strip-types scripts/rescue-inline.selftest.ts"
   },
   "devDependencies": {
```

- `dependencies` / `devDependencies` 两段**一个字符都没变**；唯一改动是 `scripts` 里加了 `test:fed` 并把它挂进 `build`（把新加的三个 selftest 接进门禁 —— 这是好事，不是依赖变更）。
- `server/go.mod` / `server/go.sum`：

```
$ git diff --stat fd30a83~1..HEAD -- server/go.mod server/go.sum
（空）
```

即**零改动**。

### 5.5 `deploy/make-release.sh` —— 未能跑通（有具体理由，未硬跑）

脚本在 `deploy/make-release.sh`（不在仓库根）。它自己会 `git tag -a` 并往 `releases/` 写目录，属于**有全局副作用**的操作，在共享 worktree 里不该由 QA 触发；即便愿意跑，它现在也跑不过：

逐条核对它的前置条件：

```
VERSION = v0.43.0                         ← 与参数一致 ✅
tag v0.43.0 不存在                        ← ✅（`git rev-parse -q --verify refs/tags/v0.43.0` 无输出；共 114 个 tag）
工作区干净（git status --porcelain 为空）  ← ✅（PRD 已被 PM 提交）
CHANGELOG.md 是否有 "## v0.43.0" 一节      ← ❌ 没有
```

`CHANGELOG.md` 的二级标题最新是：

```
## v0.41.0 之后（skill 侧，未 bump VERSION）   (行 5)
## v0.41.0 — 2026-11-12                        (行 111)
## v0.40.1 — 2026-11-12                        (行 241)
```

**v0.42.0 与 v0.43.0 两节都不存在**。脚本第 26 行 `grep -q "## $VERSION" CHANGELOG.md` 会失败并 `exit 1`：

```bash
if ! grep -q "## $VERSION" CHANGELOG.md; then
  echo "CHANGELOG.md 缺少 '## $VERSION' 一节" >&2
  exit 1
fi
```

结论：**`make-release.sh v0.43.0` 现在跑不通，原因是 CHANGELOG 缺两节**（不是代码问题，是发布准备没做完）。而且脚本后续用的是与 §5.1/§5.2 同一套 `npm run build` + `go build` 命令 —— 注意 §5.2 现在**是红的**，所以即使补了 CHANGELOG，也必须先修 K9-0 才能发布。

→ 记为 K9-1（**阻断发布**，不阻断功能）。

---

## 6. 与任务书口径的差异（需 team-lead 定夺，不计为缺陷）

任务书 §3.6 的口径是：「`trusted !== true` 时**直接 return / 不呈现多节点候选**」。
实现是：`trusted !== true` 时**不进入自动选点**，但**会以「未校验」标签列出候选，等用户手动点一下**（`Login.tsx:131-141`）。

查 PRD（`docs/PRD-nodes-v1.0.md` §2.4，未改动该文件）原文：

> | 老浏览器无 Ed25519（iOS 11–13 / 老 X5） | `verifyManifest` 返回 `unsupported` → 走「未通过校验」分支：只展示 + 手动点选。**不得因此把整个选点功能关掉**（现在旧行为是「不参与展示」，对老设备等于完全没有选点，本次要放宽到「展示但需确认」） |

即：**实现与 PRD 一致，与任务书口径不一致**。两者都守住了「绝不自动跳」这条安全红线（自动跳转路径 `NodeGuard.tsx:52` 严格要求 `trusted`），差别只在「未校验候选是否可见」。

我的判断：**实现的做法是对的**，理由是 iOS 11–13 / 老微信 X5 那批设备**没有 Ed25519**，如果「验不了就不展示」，那批用户等于完全没有选点能力 —— 而他们恰恰是最需要「换一台试试」的人。但这属于产品口径，**请 team-lead 确认后再定稿**；若最终要求按任务书收紧，改法是 `Login.tsx:131-141` 改成 `return`（约 6 行），并把 `extra` 那条路径一并去掉。

---

## 7. 已知边界（**不是缺陷**，必须写清）

### 7.1 微信 X5 里 `document.title` 前缀很可能不可见

X5 内嵌浏览器的顶栏是**原生导航栏**，多数版本不跟随 JS 修改 `document.title`，所以 `(3) 危险` 这个前缀在微信里**可能根本看不到**。工程师对此的回答是「不确定」，故：
**这是能力上限，不是产品承诺。** 对外描述应写成「在标准浏览器标签页可见；微信内是否可见取决于客户端版本，未做承诺」。

### 7.2 iOS 主屏图标数字角标做不到

iOS 的 Web App 不支持 `navigator.setAppBadge`（Badging API 在 iOS Safari 上未实现），加到主屏后**只能靠系统红点**，拿不到「数字角标」。安卓 Chrome / 桌面 Chrome 装了 PWA 才有数字。

### 7.3 纯网页没有后台推送

微信 X5 与 iOS 普通标签页都**没有 `PushManager`**，页面关掉就收不到任何消息。未读标记只在「页面还活着」时更新。真正的后台推送只能靠原生 App（本项目另一个交付面）。

### 7.4 其他能力边界（本轮实测中发现，一并写明）

| 边界 | 说明 |
|---|---|
| `isVersionNewer` 是「严格不等」，不是 semver 比较 | `v0.43` 与 `v0.43.0` 会被判成「有新版本」。目前服务端与前端都用同一个 `VERSION` 真源、格式恒为 `vX.Y.Z`，所以不会触发；一旦某天有人手工写成两段，会出现一次误报（点进去「重新加载」就好，无破坏性）。已实测：`isVersionNewer('v0.43','v0.43.0') === true` |
| `F1「随时可导出分发」没有一键导出入口 | 分发物就是 `GET /api/v1/federation/nodes` 的响应本身（匿名、`no-store`、CORS `*`），导入侧**明确认这个形状**（`nodes.ts:609-619` 把花名册识别为 `kind:'roster'`，走 `rosterToManifest`）。但没有「导出/下载」按钮，PRD 里设计的 `GET /api/v1/federation/directory?download=1` **没有实现**（那条路径必须继续要求 S2S 验签，不能匿名）。当前可行的操作是「浏览器打开该 URL → 另存为 → 发给别人」，能用但不是一键 |
| 救援页只有「解析 + 列出」，没有验签能力 | 内联脚本跑在 bundle 之外，拿不到 Ed25519 依赖，所以导入的地址一律标「未校验」且必须人工点选。这是刻意设计（`index.html:633-635` 注释），不是遗漏 |
| `statusEndpoint` 不校验 userinfo、不拒私网 | 见 §1.5 残留风险。当前信任根是已签名清单，可接受 |
| 花名册只认清单，不读本机 `node_config` | `federation_nodes.go:230-233` 刻意如此（「清单是全网共识，`node_config` 是本机以为」）。副作用：`/admin/federation/nodes` 里刚加但**还没发布**的节点，不会出现在花名册里 |
| 单节点部署时选点面板不展开 | `Login.tsx:131-135`：`others.length === 0` 就 return（`1408e90` 那条修复），客户端看起来与 v0.41 一致，不是功能缺失 |

---

## 8. 需工程师 / PM 修的清单

按严重度排列。**K9-0 是唯一阻断项**（门禁红，CI/发布过不去），K9-1 阻断发布，其余为建议。

### K9-0（**阻断门禁**，测试侧缺陷）`profile_qa_test.go` 的 SubPageKey 白名单漏了 `'update'`

- 文件：`server/internal/httpapi/profile_qa_test.go`
- 行号：`:691`（正向清单）、`:702-706`（`switch` 白名单）
- 现象：`go test ./... -count=1` 红 ——
  ```
  --- FAIL: TestQAMeTabHasNoDeadButtonsAndLayoutContract (0.00s)
      profile_qa_test.go:699: MeTab 出现未定义的 SubPageKey "update"
  FAIL	github.com/qclaw/dangerous/internal/httpapi	4.390s
  ```
- 根因：本轮在 `MeTab.tsx:158` 新增「检查更新」入口（`onOpen('update')`），`'update'` 也确实是合法键（`SubPage.tsx:42-43`、`MainLayout.tsx:221-222`、`tsc --noEmit` 通过），但这条契约测试硬编码的白名单还是上一轮的 6 个键
- **产品代码不需要改**；修法是两处各补 `"update"`：
  ```go
  for _, key := range []string{"profile", "qrcode", "settings", "privacy_settings", "privacy_notice", "admin-tools", "update"} {
  ...
  case "profile", "qrcode", "settings", "privacy_settings", "privacy_notice", "admin-tools", "update":
  ```
- 顺带建议：这条测试的白名单与 `SubPageKey` 联合类型是两份真相，长期必然漂。更稳的写法是从 `SubPage.tsx` 里用正则抽 `| 'xxx'` 得到全集再比对（`qaReadRepoFile` 已经在读 `web/` 了，成本不高）
- 归属：工程师（测试代码）

### K9-1（阻断发布）`CHANGELOG.md` 缺 v0.42.0 / v0.43.0 两节

- 文件：`CHANGELOG.md`
- 现象：最新二级标题是 `## v0.41.0`（行 111），没有 `## v0.42.0`，也没有 `## v0.43.0`
- 后果：`deploy/make-release.sh v0.43.0` 在第 26 行 `grep -q "## $VERSION" CHANGELOG.md` 失败 → `exit 1`，发不出去
- 修法：补两节，内容覆盖本轮 11 个提交（花名册接口 `/federation/nodes` + `/version`、规范串 authority 行、golden 向量、种子节点与 ES5 救援页、`api_base: null` 过滤、单节点不展开面板、「我」页检查更新与未读标记、VERSION 提到 v0.43.0）
- 归属：PM（内容）/ 工程师（提交）

### K9-2（口径待定，可能改代码）未校验候选是否可见

- 文件：`web/src/pages/Login.tsx:131-141`
- 现象：`trusted !== true` 时仍 `setExtra({... candidates: list, trusted: false})` 列给用户点选
- 判：**与 PRD §2.4 一致**，与任务书口径不一致；安全红线（不自动跳）未破
- 动作：等 team-lead 定口径。若要收紧，把该分支改成 `return`，并删掉 `extra` 的展示路径（约 6 行 + 1 处 JSX）

### K9-3（建议，非缺陷）兼容性门禁没扫 `web/index.html`

- 文件：`server/internal/httpapi/browser_compat_test.go:37-41`
- 现象：`WalkDir(filepath.Join(root, "src"))` + 只处理 `.ts/.tsx` → `web/index.html` 里的内联 ES5 脚本（19989 字节、必须长期保持 ES5）**不在门禁扫描范围内**
- 现状：靠 `web/scripts/rescue-inline.selftest.ts` 守住（我核过，当前 0 违规），但两套判据不同步的风险存在
- 建议：把 `index.html` 纳入同一个 `banned` 扫描（加一行 `if filepath.Base(path) == "index.html"` 的处理，只扫 `<script>` 块）

### K9-4（建议，非缺陷）`version.ts` 的 `isVersionNewer` 语义有坑

- 文件：`web/src/version.ts:183-186`
- 现象：用 `serverVersion.trim() !== localVersion.trim()` 判「有新版本」，`v0.43` vs `v0.43.0` 会误报
- 现状：不会触发（两侧同源 `VERSION`，格式恒为三段）
- 建议：至少把注释里的「两边都是 `vX.Y.Z` 形式的整串版本号」这条**前提**写进 `isVersionNewer` 的 JSDoc 和 `UpdatePage` 的调用处；或改成 `compareVersions(...) !== 0`

### K9-5（建议，非缺陷）`browser_compat_test.go` 对 `uuid.ts` 的豁免是「整文件跳过」，挡不住回归

- 文件：`server/internal/httpapi/browser_compat_test.go:44-47`（豁免）+ `:64-78`（所谓"条件"）
- 现象：`uuid.ts` 被 `return nil` **整文件跳过全部 6 个 banned 检查**；补充的"条件"只是 3 条**子串存在性**断言（`typeof crypto.randomUUID === 'function'` / `crypto.getRandomValues` / `Date.now().toString(16)`），**不校验调用是否在守卫内**
- 证据（变体实验）：把 `crypto.randomUUID()` 挪到 `typeof` 判断**之外**、保留那行守卫字符串 → 门禁仍然 `PASS`
  ```
  === RUN   TestBrowserCompatNoUnpolyfilledAPIs
  --- PASS: TestBrowserCompatNoUnpolyfilledAPIs (0.01s)
  ```
- 现状：**当前代码是对的**（`uuid.ts:69-77` 调用确实在守卫内 + `try/catch`），所以不影响本次验收
- 建议（两条都是纯文本判断，改动很小）：
  1. 位置约束：要求 `strings.Index(u, "crypto.randomUUID(")` **大于** `strings.Index(u, "typeof crypto.randomUUID === 'function'")`，即守卫必须出现在调用之前；
  2. 次数约束：`strings.Count(u, "crypto.randomUUID(") == 1`，避免再冒出一处无守卫的调用。
  这两条能挡住我上面那个变体，同时不误伤现行代码。
- 归属：工程师（测试代码）

---

## 9. 总结论

**第二轮四个新功能的「功能」结论：F1 / F2 / F3 / F4 全部 PASS，功能侧阻断问题 0 条。**

**但门禁现在是红的**：`go test ./... -count=1` 因一条**过期契约测试**失败（K9-0，`profile_qa_test.go` 的 SubPageKey 白名单没跟着加 `'update'`）。这是测试侧缺陷 —— `'update'` 是合法键、页面也已接通，产品不用改；但 CI/发布过不去，**必须先修这 2 处字符串才能发布**。我第一次跑 `go test ./...` 命中了缓存（`internal/httpapi (cached)`）而误判为全绿，本报告 §5.2 已全文更正，并把这条坑写进结论 —— 后续任何人复核都必须带 `-count=1`。

四个特性里最该守的三条硬约束都实测守住了：

1. **`null` 绝不等于 `0`** —— 真机二进制上，探不到的节点保留在列表里、`status=unreachable`、六个运行时字段全是 `null`；探到的才是数字（对照组 `load1: 0`）。这条如果写错，客户端会把「连不上」当成「最闲」而精准命中坏节点。
2. **规范串的 `authority=` 行** —— 绿 → 红（13 项失败，含 sha256 不符）→ 绿，两次输出齐备。同时发现「真签名往返测不出这类 bug，只有跨语言 golden 向量能测出」，建议保留该机制。
3. **验签失败绝不自动跳** —— 掉线自动换节点那条路径严格 `!found.trusted → return`；未验签候选只在登录页以「未校验」标签展示、等人工点选，与 PRD §2.4 一致（与任务书口径的差异已单列 §6，请定夺）。

待办汇总：**K9-0 阻断门禁**（测试侧 2 处字符串）→ **K9-1 阻断发布**（CHANGELOG 缺两节）→ K9-2 口径待定 → K9-3 / K9-4 / K9-5 三条建议。全见 §8。

未验证项已如实标注：本机无 PostgreSQL，多节点花名册的真机形态、`internal/store` 的真库用例均 **NOT VERIFIED**（后者是测试自己 SKIP）；多节点四形态由 `httptest` 夹具覆盖并实跑 PASS。

---

*附：本报告全部断言均可复现。真机部分用 `go build -o /tmp/qa-dangerous-server ./cmd/dangerous-server` + 无数据库模式起进程；前端部分用 `node --experimental-strip-types` 跑 `web/scripts/*.selftest.ts` 与 QA 自写脚本（未进仓库）。两次变体实验（注释掉 `federation.ts` 的 authority 行、把 `uuid.ts` 的 `randomUUID` 调用挪出守卫）都是「改 → 跑 → 立刻 `cp` 备份回滚 + `git status` 确认干净」，仓库里没有留下任何源码改动。*
