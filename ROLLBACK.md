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

## 回滚后检查清单

- [ ] `./deploy/verify-release.sh <快照>` 的 SHA256 全通过
- [ ] `MANIFEST.json` 里的 tag / commit 与预期一致
- [ ] 目标机 `deploy/check-live.sh` 全绿（含 `current/web/dist/index.html` 存在、首页 200）
- [ ] 目标机 `/healthz` 返回的 `version` 是上一版
- [ ] `VERSION` 文件与 `CHANGELOG.md` 已按实际状态回写（若走 revert 发新版）
- [ ] 凭据未被快照携带（快照内只有 `*.example` 模板）
- [ ] `releases/PREVIOUS` 仍指向更早一版，连续回滚能力未被破坏

## 禁止事项

- ❌ 不要用 `git reset --hard` 作为常规回滚手段（会丢提交，破坏"能回到前一版"的保证）。
- ❌ 不要手工删 `releases/` 下的旧快照；那是回滚链本身。
- ❌ 不要把真实 `.env` / 口令打进快照或提交进 Git。
- ❌ 不要在未跑 `verify-release.sh` 的情况下宣布某版本"可回滚"。
