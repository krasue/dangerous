# CHANGELOG

> 格式：每个发布版本一节，倒序。版本号真源在 `VERSION`；打 tag 前必须先更新本文件。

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
