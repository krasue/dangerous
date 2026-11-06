# CHANGELOG

> 格式：每个发布版本一节，倒序。版本号真源在 `VERSION`；打 tag 前必须先更新本文件。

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
