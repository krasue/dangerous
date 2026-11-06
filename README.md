# 危险（Dangerous）· 源码仓库

> **本机（Mac）此目录是唯一权威源码副本。** 树莓派与其他服务器都是工作副本 / 部署目标。
> 建立于 2026-11-07，当前 `v0.1.0`：可运行的工程骨架，**不含任何 v1.2 业务逻辑**。

## 一句话定位

有准入门槛的小社区 IM。技术方案见上级目录（`../`）的 11 份方案文档，主方案为 **v1.2**（2026-11-06）。
本目录只放**源代码与部署资产**；架构、协议、数据模型的文字规格仍在方案文档里，不搬进仓库。

## 技术栈（v1.2）

| 层 | 选型 | 本仓库位置 |
|---|---|---|
| 后端 | Go 1.26+（本机 1.27.3）+ `pgx/v5` + `coder/websocket` | `server/` |
| 前端 | TypeScript + Vite，纯网页仿微信 | `web/` |
| 类型契约 | Protobuf（前后端共享） | `proto/` |
| 数据库 | PostgreSQL 17（**禁用 SQLite**） | `deploy/sql/` |
| 部署 | systemd + nginx，配置模板 | `deploy/config/` |
| 版本交付 | Git tag + 完整 release 快照 | `releases/` |

## 目录结构

```
dangerous-src/
├── server/                     Go 后端
│   ├── go.mod
│   ├── cmd/dangerous-server/    进程入口
│   └── internal/{config,httpapi}/
├── web/                        TS 前端（Vite）
│   ├── package.json / tsconfig.json / vite.config.ts
│   ├── index.html
│   └── src/main.ts
├── proto/api/v1/               Protobuf 契约
├── deploy/
│   ├── config/                 *.example 配置模板（真实值绝不入库）
│   ├── sql/                    数据库迁移（按版本递增）
│   ├── TOOLCHAIN.md            工具链版本登记（随快照分发）
│   ├── make-release.sh         ★ 打 tag + 生成可部署快照
│   ├── rollback.sh             ★ 回滚到上一版本
│   ├── sync-to-server.sh       ★ 把快照同步到目标服务器
│   └── verify-release.sh       快照完整性校验
├── releases/                   【本机生成、不进 Git】版本快照
├── VERSION / CHANGELOG.md      版本真源与迭代记录
└── ROLLBACK.md                 ★ 回滚操作手册
```

## 快速开始（开发机）

```bash
# 后端（需 Go 1.26+；本机已装 1.27.3 于 ~/.local/go，见 deploy/TOOLCHAIN.md）
cd server
go run ./cmd/dangerous-server          # 默认 127.0.0.1:8081
curl -s http://127.0.0.1:8081/healthz

# 前端（需 Node 22+）
cd web
npm install
npm run dev                           # 127.0.0.1:5173，/api 代理到后端
npm run build                         # 产出 web/dist/
```

配置一律走环境变量，模板见 `deploy/config/server.env.example`。
**任何口令、authtoken、管理员初始账号都不得写入仓库**，`.gitignore` 已封死 `.env` 与 `*.env`。

## 版本与回滚（🔴 铁律）

用户要求：**每次升级迭代都必须能回滚到前一个版本**。这不是可选项，是验收项。

一次迭代的标准流程：

1. 改代码 → `git add/commit`
2. 更新 `VERSION` 与 `CHANGELOG.md`，再提交一次
3. `./deploy/make-release.sh v0.2.0`
   → 打 annotated tag、从 tag 导出纯净源码、生成 `releases/v0.2.0_时间戳/`
   → 内含 `MANIFEST.json` / `SHA256SUMS` / `DEPLOY.md`
   → 自动维护 `releases/CURRENT` 与 `releases/PREVIOUS`
4. `./deploy/verify-release.sh` 校验
5. `./deploy/sync-to-server.sh user@host /opt/dangerous` 部署到目标机

回滚三条路径与具体命令见 **[ROLLBACK.md](ROLLBACK.md)**。
`releases/` 不进 Git（避免仓库膨胀），但**任何 tag 都能用 make-release 的导出逻辑重建快照**。

## 部署到其他服务器

快照是**自包含**的：源码 + 依赖锁文件 + 配置模板 + 部署脚本 + 校验清单。
拷到新机器后按快照内 `DEPLOY.md` 操作即可，不依赖开发机上的临时状态。
凭据在目标机以环境变量注入，不随快照分发。

## 访问环境（现状，2026-11-07）

- 公网唯一入口 `https://<N0_PUBLIC_HOST>`（China VIP 固定二级域名，**必须全小写**），强制 HTTP Basic。
- 口令只存在树莓派 `/usr/local/etc/cpolar/cpolar.yml`（`640 root:nogroup`），**不写进本仓库、文档、日志或记忆**。
- 公网 SSH 已关闭；nginx 仅监听 `127.0.0.1:8080`；PostgreSQL 5432 绝对禁止穿透。
- 开发访问走 SSH 别名 `pi`（密钥免密）或 VS Code Remote-SSH / 端口转发，不增加公网暴露面。

## 相关文档（上级目录）

`危险 聊天软件设计方案与实施计划 v1.2修订…md` · `危险 UI 视觉与响应式设计规范…md` ·
`敏感词替代功能设计方案…md` · `决策待办…md` · `树莓派开发机部署规格…md`（附录 G–I）
