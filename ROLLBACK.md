# 回滚操作手册

> 🔴 **用户铁律**：每次升级迭代都必须能回滚到前一个版本。回滚能力是验收项，不是可选项。
> 每次发布前先跑 `./deploy/verify-release.sh`，确认 `releases/PREVIOUS` 指向的旧快照校验通过，才允许上线新版本。

## 版本状态文件（本机，`releases/` 下，不进 Git）

| 文件 | 含义 |
|---|---|
| `releases/CURRENT` | 当前已发布快照目录相对路径 |
| `releases/PREVIOUS` | **上一个**已发布快照目录相对路径（回滚目标） |
| `releases/<tag>_<时间戳>/` | 自包含快照：源码 + 依赖锁 + 配置模板 + 部署脚本 + `MANIFEST.json` + `SHA256SUMS` + `DEPLOY.md` |

`make-release.sh` 在打新 tag 时自动把旧 `CURRENT` 复制成 `PREVIOUS`，因此**永远保留前一版**。

---

## 路径 A · 代码回滚（开发时，回到上一版源码）

```bash
cd /Users/qclaw/workspace/其他文档/聊天软件项目/dangerous-src

./deploy/rollback.sh                 # 先看现状，默认 dry-run，不改任何东西
git tag --sort=-creatordate | head -5

# 确认后，回到上一 tag（会进入 detached HEAD）
PREV_TAG=$(basename "$(cat releases/PREVIOUS)" | sed -E 's/_[0-9]{8}_[0-9]{6}$//')
git checkout "$PREV_TAG"

# 若要把 main 也退回上一版（⚠️ 会丢弃之后的提交，先确认已备份）
# git checkout -B main "$PREV_TAG"
```

更安全的做法是**不改写历史**：用 `git revert <commit>` 撤销某次提交，再走一次正常的 `make-release.sh` 发新版。

---

## 路径 B · 部署回滚（服务器上，切回上一份快照）★ 最常用

```bash
# 1) 在开发机确认上一快照完整
./deploy/verify-release.sh "$(cat releases/PREVIOUS)"

# 2) 把上一快照同步到目标机（脚本默认同步 CURRENT，可显式指定快照）
./deploy/sync-to-server.sh user@host /opt/dangerous "$(cat releases/PREVIOUS)"

# 3) 在目标机切换（建议用软链做原子切换，而不是覆盖目录）
ssh user@host 'ln -sfn /opt/dangerous/<上一快照目录名> /opt/dangerous/current && sudo systemctl restart dangerous'

# 4) 验证
ssh user@host '/opt/dangerous/current/deploy/check-live.sh /opt/dangerous 8081'
```

> 🔴 **切完软链必须跑 `deploy/check-live.sh`，不要只看 healthz。**
> 2026-11-10 的真事故：v0.27.0 是「服务端改动、前端零改动」的版本，部署时只编译了
> 二进制、忘了把 `web/dist` 带进新 release 目录，而 nginx 的 root 指向
> `current/web/dist` —— **整个站点 404 了十几分钟，healthz 一直是绿的**。
> `dist` 不进 Git、也不由 `make-release.sh` 生成，它是这套流程里唯一没有来源保证的
> 产物，只能靠「从上一版拷过来」或「本机 `npm run build`」。
>
> 另外记住：`healthz` 里的 `version` 取自 `DANGEROUS_VERSION` 环境变量，
> **不是二进制自带**，所以它能证明「配置改了」，不能证明「二进制换了」。

> 部署目录建议始终用 `current` 软链，回滚就是改一次链接 + 重启，**不会丢上一版文件**。
> `sync-to-server.sh` 不使用 `--delete`，不会清掉目标机上的旧快照。

---

## 路径 C · 只切本机指针（不碰 Git 工作区、不碰服务器）

```bash
./deploy/rollback.sh --switch
```

交换 `CURRENT` / `PREVIOUS`，使后续 `sync-to-server.sh` 的默认目标变回上一版。
**只影响本机指针**，代码工作区保持不动；正式回退代码仍走路径 A。

---

## 数据层：⚠️ 不能自动降级

数据库 schema 变更走 `deploy/sql/` 里的**递增迁移**。代码可以瞬间回滚，**数据不能**：

- 只允许**向后兼容**的迁移（加可空列、加表、加索引），避免"删列 / 改类型"这类无法回退的操作。
- 若某次迭代必须做破坏性变更，拆成两次发布：先发兼容版 → 再发清理版，中间保留一个可回滚点。
- 回滚代码前，先确认目标服务器数据库版本与上一版代码兼容；必要时只回滚代码、保留新 schema。
- PostgreSQL 17 的备份/恢复策略另行制定，不属于 `make-release.sh` 的职责。

---

## v0.47.0 专项：角色卡有三层回退，别一上来就换二进制

角色卡把「机器人行为」拆成了「表里一行指针」和「二进制代码」两半，所以回退有三档，**从轻到重依次试**。

### 第 1 层 · 只关掉角色卡（不换二进制、不重启服务之外的动作）

```bash
# 在目标机执行（走 ssh + psql，同 qa 脚本的通道）
UPDATE bot_profiles SET persona_id = NULL WHERE persona_id IS NOT NULL;
```

`persona_id IS NULL` 在代码里等价于「按 v0.46 的方式组装 system」——这是**结构上保证**的，不是约定：`buildContext` 看到 NULL 就不产内容段，装配退化成只有 ④⑤。

这一层没有数据风险：`bot_personas` 的行还在，改回来只要重新 `UPDATE ... SET persona_id = <旧 id>`。

### 第 2 层 · 回滚代码，保留 0039 的表

按路径 B 切回上一份快照即可。旧代码的 `SELECT` 里没有 `persona_id`，`bot_personas` 表**留着不读就是零影响**——这是本次迁移只做「加表 / 加可空列 / 加索引」换来的。

**不要**为了「干净」去 DROP 表：回滚再前滚时，表没了但 `bot_profiles.persona_id` 还指着它，指针会变成脏数据。

### 第 3 层 · 彻底退回（连 0039 一起撤）

只有确认永远不再前滚时才做。DROP 语句清单在 `server/internal/store/migrations/0039_bot_persona.sql` 的**文件末尾注释**里，按顺序执行即可。

> ⚠️ **顺序不能反**：先删 `bot_profiles.persona_id` 这一列（连带外键），再删 `bot_personas` 表。反了会因外键依赖报错。
> 然后必须把 `admin_audit_action_check` 按 `0038_version_announcements.sql` 的 54 值重建——否则库里留着 4 个代码已不再产生的动作值，不会报错，但白名单与代码不一致，下一次有人重建时会以为那 4 个是遗留脏数据而删掉。

### ⚠️ 0039 尚未在真库执行过

开发机没有 PostgreSQL，`0039_bot_persona.sql` **至今没有被任何 PostgreSQL 解析过**，`TestPersonaStoreAgainstPostgres` 也从未运行。本节的回滚步骤是按 DDL 静态推导的。

**因此：在 n0 上跑通 `deploy/qa-v047.py` 之前，不要把本版当成「已验证可回滚」。** 执行 0039 之前先做一次库备份；若迁移中途失败，`store.Migrate` 的单事务会整体回滚，但「回滚成功」这件事本身也要在真库上确认一次。

---

## v0.48.0 专项：零 DDL，只需换二进制

v0.48.0（机器人加好友 / 单聊触发 / 机器人头像 / 两处前端静默失败）**没有任何迁移**，所以没有第 2 层、第 3 层之分：按路径 B 切回上一份快照即可，不需要碰数据库。

```bash
ssh <N0_HOST> 'ls -l /opt/dangerous/'
# 切回上一份快照的软链（路径以 releases/PREVIOUS 为准）
ssh <N0_HOST> 'ln -sfn /opt/dangerous/releases/<上一份快照目录> /opt/dangerous/current.new && mv -Tf /opt/dangerous/current.new /opt/dangerous/current'
ssh <N0_HOST> 'sudo systemctl restart dangerous && sleep 3 && systemctl is-active dangerous'
curl -s https://<n0>/healthz
ssh <N0_HOST> '/opt/dangerous/current/deploy/check-live.sh /opt/dangerous 8081'
```

### 它写进库里的数据，旧代码读得懂

回滚最容易忽略的不是 schema，是**新代码写下的行**。v0.48.0 只往两张既有表里写，且形状都是旧代码本来就认识的：

| 写入 | 旧代码（v0.47 及以前）看到它是什么 |
|---|---|
| `friend_requests` 一行 `status='accepted'` + `handled_at` | 一条「已通过」的普通申请。列表照常渲染，无新列、无新枚举值 |
| `friendships` 双向两行 `status='active'` | 一对正常好友。单聊/拉群照常 |

所以**不需要**在回滚时清理这些行，也**不要**去手工把它们改回 `pending`：改回去只会让那一对账号重新变成「申请永远没人处理」的老状态。

唯一的行为差异：回滚后机器人不再回复单聊（D8 恢复），但好友关系还在，重新加会被 `ErrAlreadyFriends` 挡回 409 —— 这是诚实的，不是故障。

### 头像文件不会自动回退

机器人的头像写在对象存储的 `avatars/<bot_id>/<object_key>.jpg`，与人类头像同一套清理器管。回滚后**头像仍然显示**（旧代码读同一列 `accounts.avatar_object`），这是预期行为，不要把它当成「回滚没生效」。

若确实要清掉某张头像，用回滚前的 v0.48 二进制调 `DELETE /api/v1/admin/bots/{id}/avatar`，或直接在库里 `UPDATE accounts SET avatar_object = NULL WHERE id = <bot_id>`（对象文件留给 `file_delete_queue` / 清理器）。

### 这一版不需要「先备份再试」

0039 那节要求先 `pg_dump` 是因为要跑迁移。本版没有 DDL，库结构不会变，所以回滚不必以备份为前置——但**发布**仍然要走 A0 备份，因为同一次部署里带着 0039。

---

## 回滚后检查清单

- [ ] `./deploy/verify-release.sh <快照>` 的 SHA256 全通过
- [ ] `MANIFEST.json` 里的 tag / commit 与预期一致
- [ ] 目标机 `deploy/check-live.sh` 全绿（含 `current/web/dist/index.html` 存在、首页 200）
- [ ] 目标机 `/healthz` 返回的 `version` 是上一版
- [ ] `VERSION` 文件与 `CHANGELOG.md` 已按实际状态回写（若走 revert 发新版）
- [ ] 凭据未被快照携带（快照内只有 `*.example` 模板）
- [ ] `releases/PREVIOUS` 仍指向更早一版，连续回滚能力未被破坏
- [ ] **v0.47.0 起**：回退到 v0.46 后跑一次 `deploy/qa-v047.py --no-rerun`，确认 `bot_profiles.persona_id` 全 NULL（或愿意保留），且 `bot_personas` 表仍在——**不要 DROP 它**，否则指针变脏

## 禁止事项

- ❌ 不要用 `git reset --hard` 作为常规回滚手段（会丢提交，破坏"能回到前一版"的保证）。
- ❌ 不要手工删 `releases/` 下的旧快照；那是回滚链本身。
- ❌ 不要把真实 `.env` / 口令打进快照或提交进 Git。
- ❌ 不要在未跑 `verify-release.sh` 的情况下宣布某版本"可回滚"。
