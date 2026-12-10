# 分步入库：服务端接口清单（现成 / 需 §6 改造）

> 来源：v4.0 §5.4（分步入库表）+ §6（服务端改造清单）。
> 本文件标清**哪些接口现成可复用、哪些需服务端完成 v4.0 §6 改造后才可用**，以及每步谁做 / 调什么 / 输入输出 / 失败处理。
> `content.mjs upload-image` / `ingest-text` 封装了现成接口；对需改造的接口，脚本会**优雅报错并提示「需先完成服务端改造 §6」**。

---

## 0. 前置：配置开关 `ingest.server_v4_retrofit_done`

`config.example.json` 里 `ingest.server_v4_retrofit_done`（默认 `false`）控制脚本行为：

- `false`（服务端尚未完成 §6 改造）：`content.mjs ingest-text` / `upload-image` 的**所有非 `--dry-run` 调用**
  都会在发请求前优雅报错并提示「需先完成服务端改造 §6」——脚本用这一开关**保守拦截全部入库命令**，
  并不区分 E1/E2 现成接口与 E3/E4 新接口；`--dry-run` 仍可校验 payload 且不发请求。
  - 接口本身：E1 文字入库 / E2 图片上传是**现成接口**（前提是服务端完成 §6.1 的 `scrape` 白名单与
    `permanent` 列迁移）。若要在改造完成前使用它们，需由 agent **直接调用服务端 API**（不经本脚本 CLI），
    或由运维在确认服务端已具备 E1/E2 条件后单独评估；脚本 CLI 在此状态下不能单独跑 E1/E2。
- `true`（§6 改造完成）：脚本正常调用全部接口。

服务端是否就绪的判断依据：见本文 §5「服务端 §6 改造清单」；改造未完成前不要设 `true`。

---

## 1. 接口总表（标清现成/待改造）

| 步 | 能力 | 接口 | 状态 | 谁做 |
|---|---|---|---|---|
| E1 | 文字入库 | `POST /api/v1/admin/bots/{id}/learning`（`source=scrape`，带 `external_id`） | **现成可复用**（admin API 早已存在；需服务端把 `scrape` 加入 source 白名单 = §6.1 迁移） | skill→服务端 |
| E2 | 图片上传 | 图片上传 API（复用 `media.go:326-434` 管线） | **现成可复用**（需服务端加 `permanent` 列 = §6.1 迁移） | skill→服务端 |
| E3 | 关联写入 | 新 admin 接口写 `bot_learning_images` + `bot_learning_events` + `bot_learning_event_posts` | **需 §6 改造**（新接口，操作三张新表） | skill→服务端 |
| E4 | 判定证据 | 写 `ad_filter_decisions`，`item_id` 回填 | **需 §6 改造**（新表 + 新接口；服务端入口二次兜底校验依赖此表） | skill→服务端 |
| E5 | 联邦 | 并入 `WireLearningItem` | **需 §6 改造**（服务端 replicator，skill 不直接调） | 服务端 |

> **鉴权**：全部走 Bearer token（`~/.config/dangerous-ai/token` 或 `DANGEROUS_AI_TOKEN`），
> 只发往 config `base_url`。token 绝不进 multipart 表单 / 命令行 / 日志。

---

## 2. E1 文字入库（现成接口 + source 白名单迁移）

**接口**：`POST {base_url}/api/v1/admin/bots/{bot_id}/learning`

**请求要点**：
- `source`: `"scrape"`（**必须**；服务端需完成 §6.1 的 `source` CHECK 迁移，把 `scrape` 加入白名单，否则会被拒）。
- `kind`: `"episode"`（场景描述用 episode；也可 `knowledge`/`fact`/`relation`）。
- `scope`: `"bot"`，`body`: 结构化场景描述（`cog.result.v1.body`，≤4000 字）。
- `external_id`: **必带**，供服务端「二次兜底」校验（需 §6 改造后生效）。

**响应**：成功返回 `item_id`。撞唯一索引 23505（`bot_id, body_sha256`）→ `findByDigest` 查回既有 id，
返回 `deduped=true`（不报错、不 upsert）。

**失败处理**：
- 400 且提示「无 keep 判定证据」→ 补齐 `ad_filter_decisions` 的 keep 记录后重试（需 §6 改造）。
- 400 且提示 source 非法 → 服务端未做 `scrape` 白名单迁移，先完成 §6.1。
- 网络 5xx → 退避重试（脚本封装 4 次，4xx 不重试）。

**CLI**：`node content.mjs ingest-text --input units.jsonl [--dry-run]`
（`--dry-run` 只校验 payload 不真正 POST，便于先跑通格式）

---

## 3. E2 图片上传（现成管线 + permanent 迁移）

**接口**：图片上传 API（复用 `media.go:326-434`）：
`DecodeAutoOrient → SHA256(decoded.Original) → SHA256(decoded.Bytes) → ProbeBySHA256 → NewBlobID → Seal(bytes, ImageAAD) → Objects.Put → InsertImageBlob`

**请求要点**：
- `permanent=true` + `expires_at=9999-12-31T23:59:59+00:00`（需服务端加 `permanent` 列 = §6.1 迁移，
  否则字段被忽略或报错）。一次 INSERT 搞定，不靠后续 UPDATE。
- **两摘要铁律（H8）**：
  - `digest = SHA256(decoded.Original)` → 写 `image_blobs.sha256`（原图摘要，幂等重传键）；
  - `storedSHA = SHA256(decoded.Bytes)` → 写 `image_blobs.stored_sha256`（落盘字节摘要，回源校验）。
  - **绝不混用**。抓取侧若缩放，必须重算 `stored_sha256`。
- `origin_node`：只在配置指定节点落字节；**NULL=字节在本机，绝不能用 0**（H6）。

**响应**：`blob_id`（`NewBlobID`）。`InsertImageBlob` 以 `blob_id` 幂等（`ON CONFLICT DO NOTHING`）。

**失败处理**：单图失败 → 关联行 `state='pending'` 留待补抓，**不阻塞文字入库**。

**CLI**：`node content.mjs upload-image --file <path> [--blob-id <id>] [--dry-run]`

---

## 4. E3/E4 关联与证据写入（需 §6 改造）

### E3 关联写入（新接口）
**写入**：`bot_learning_images`（item↔blob 绑定 + 图注 `caption_cipher`，AAD `learnimg:`）、
`bot_learning_events`（事件分组 + 摘要 `summary_cipher`，AAD `learnsrc:`）、
`bot_learning_event_posts`（事件-帖关系）。

**要点**：
- 事务保证（失败回滚）：一个场景记忆单元的 item + N 图 + event 一起写。
- 唯一约束：`UNIQUE(item_id, blob_id)`、`UNIQUE(item_id, ordinal)`、`UNIQUE(bot_id, dedup_key)`。
  无 `UNIQUE(blob_id)`——一张图可被多条 item 引用（多行实现）。
- 一件事不限数量：一个 event 通过多行 `event_posts` 关联任意多条 item，每条 item 通过多行
  `bot_learning_images` 关联任意多张图。
- AAD 新命名空间 `learnimg:` / `learnsrc:`，**严禁复用** `learn:` / `image:`（H1）。

### E4 判定证据写入（新接口）
**写入**：`ad_filter_decisions`，字段见 `ad-filter-rules.md` 尾表。
`decision=keep` 且入库成功后回填 `item_id`，形成「判定证据 → 知识条目」一对一审计链。

**服务端入口二次兜底**（E1 创建入口 + `bot/learn/store.go`）：
对 `source=scrape` 的条目，服务端要求请求携带 `external_id` + 对应 `ad_filter_decisions` 记录
且 `decision=keep`；缺失 / 不一致 → **400 拒绝入库**。即使 skill 被绕过 / 出 bug，广告也进不了库。

**失败处理**：关联 / 证据接口未就绪（服务端报 404 或「需 §6 改造」）→ skill 优雅报错；
此时可先只做 E1/E2（文字 + 图片），待接口上线后补写关联 / 证据，或整体暂停入库。

---

## 5. 服务端 §6 改造清单（判断 `server_v4_retrofit_done` 是否可设 true）

只有下列全部完成，才可把 `ingest.server_v4_retrofit_done` 设为 `true`：

**数据库迁移**：
- [ ] `migrations/XXXX_scrape_source.sql`：`bot_learning_items.source` CHECK 加 `scrape`。
- [ ] `migrations/XXXX_permanent.sql`：`image_blobs ADD permanent BOOLEAN NOT NULL DEFAULT false` + 部分索引。
- [ ] `migrations/XXXX_learning_graph.sql`：建 `bot_learning_images`/`bot_learning_events`/`bot_learning_event_posts`/`ad_filter_decisions` 四表 + 独立序列 + 唯一约束。
- [ ] `store/media.go` 的 `ExpiredBlobs` WHERE 加 `AND NOT permanent`（永久图不被 cleaner 清掉）。
- [ ] `Source.Valid()` + 联邦 `validateRemoteLearningItem` 加 `scrape` 枚举（**联邦白名单三处同改** H5）。

**E1 兜底 / E3 E4 新接口**：
- [ ] `httpapi/bot_learning.go` 创建入口对 `source=scrape` 校验 `external_id` + keep 证据，缺失 → 400。
- [ ] 新 admin 接口：写关联三表 + 判定证据表，事务保证。

**联邦（skill 不直接调，但需完成才能端到端）**：
- [ ] 关联行并入 `WireLearningItem` 同包同步（免开新 wire）；`ad_filter_decisions` 默认不联邦。
- [ ] 三节点 KEK 一致 + 白名单三处同改 + 同时升级（v0.61.0 `codebuddy_cli` 静默丢弃教训）。

**守卫复验**：`TestNoHardcodedSystemPrompt` / `replication_wiring_test.go` / `upload_digest_guard_test.go` /
`browser_compat_test.go` 全绿；v4.0 §9.2 的 N1–N15 全绿。

> 改造细节以 v4.0 §6 正文为准；本 skill 不改服务端任何文件，这里只列「依赖哪些改造」。
