# 危险（Dangerous）· 源码仓库

> **本机（Mac）此目录是唯一权威源码副本。** 树莓派与其他服务器都是工作副本 / 部署目标。
> 建立于 2026-11-07，当前 `v0.8.0`：认证审批闭环 + 角色体系 + 仿微信界面（React；「我」页含资料编辑 / 二维码名片 / 设置 / 管理工具）+ **IM 业务全量落地**（好友 / 私聊 / 聊天室 / 图片 / 头像 / 敏感词后台 / 管理后台）已上线，Go ↔ PostgreSQL 17 ↔ React 前端端到端可运行；**消息采用服务端代持密钥加密落库**（服务端持密钥可解密用于敏感词替换与离线补推）。
> 树莓派开发机的部署、升级与回滚操作见 **[deploy/PI-DEV.md](deploy/PI-DEV.md)**。

## 一句话定位

有准入门槛的小社区 IM。技术方案见上级目录（`../`）的 11 份方案文档，主方案为 **v1.2**（2026-11-06）。
本目录只放**源代码与部署资产**；架构、协议、数据模型的文字规格仍在方案文档里，不搬进仓库。

## 技术栈（v1.2）

| 层 | 选型 | 本仓库位置 |
|---|---|---|
| 后端 | Go 1.26+（本机 1.27.3）+ `pgx/v5` + `coder/websocket` | `server/` |
| 前端 | TypeScript + Vite，纯网页仿微信 | `web/` |
| 类型契约 | Protobuf（前后端共享） | `proto/` |
| 数据库 | PostgreSQL 17（**禁用 SQLite**） | 迁移 SQL 在 `server/internal/store/migrations/`，说明在 `deploy/sql/` |
| 部署 | systemd + nginx，配置模板 | `deploy/config/` |
| 版本交付 | Git tag + 完整 release 快照 | `releases/` |

## 目录结构

```
dangerous-src/
├── server/                     Go 后端
│   ├── go.mod / go.sum          依赖锁（go.sum 必须入库）
│   ├── vendor/                  离线依赖，快照自带，无需外网
│   ├── cmd/dangerous-server/    进程入口
│   └── internal/
│       ├── config/              环境变量配置（凭据全外置）
│       ├── crypto/              Argon2id 密码 + AES-GCM 手机号 + HKDF 查重键
│       ├── normalize/           用户名六步归一化
│       ├── sensitive/           敏感词 reject 匹配器
│       ├── httpapi/             探针 + 注册/登录/审批/改密 + 好友/搜索/消息/聊天室/媒体 + 管理后台接口
│       └── store/               pgxpool 连接池 + 版本化迁移框架 + 数据访问层
│           └── migrations/      0001_init.sql / 0002_auth.sql / 0004_im.sql（唯一权威迁移源，0003 为角色体系）
├── web/                        TS 前端（Vite）
│   ├── package.json / tsconfig.json / vite.config.ts
│   ├── index.html
│   └── src/main.ts
├── proto/api/v1/               Protobuf 契约
├── deploy/
│   ├── config/                 *.example 配置模板（真实值绝不入库）
│   ├── sql/                    迁移规范与向后兼容约束（不存 SQL 副本）
│   ├── PI-DEV.md                ★ 树莓派部署 / 升级 / 回滚手册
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
go build -mod=vendor -o ../bin/dangerous-server ./cmd/dangerous-server
go test ./...
../bin/dangerous-server                 # 默认 127.0.0.1:8081，未设 DSN 时为无数据库模式

# 有 PostgreSQL 17 时（DSN 由本机 600 权限的 env 文件注入，勿写进仓库）
# export DANGEROUS_DB_DSN='postgres://<user>:<password>@127.0.0.1:5432/dangerous?sslmode=disable'
# export DANGEROUS_PHONE_KEK=$(openssl rand -hex 32)   # 手机号加密主密钥，务必固定备份
# export DANGEROUS_ADMIN_USERNAME=admin                 # 初始管理员，仅库中无管理员时 seed 一次
# export DANGEROUS_ADMIN_PASSWORD='<初始口令>'           # 首登强制改密
# 启动时自动执行迁移（0001_init.sql + 0002_auth.sql）

curl -s http://127.0.0.1:8081/healthz   # status / version / database / time
curl -s http://127.0.0.1:8081/readyz    # DB down 时返回 503

# 认证与审批接口（详见方案文档与后端 httpapi 层）
# POST /api/v1/register          注册（用户名归一化 + 敏感词 reject + Argon2id + AES-GCM 手机号）
# POST /api/v1/login             登录（Bearer token）
# GET  /api/v1/me                当前账号脱敏视图
# POST /api/v1/logout            登出
# POST /api/v1/change-password   改密（管理员 seed 首登强制）
# GET  /api/v1/admin/pending     待审批列表（管理员）
# POST /api/v1/admin/review      审批/封禁/解封（body: {username, action, note}）

# 前端（需 Node 22+）
cd web
npm ci
npm run dev                           # 127.0.0.1:5173，/api 代理到后端
npm run typecheck && npm run build     # 产出 web/dist/
```

配置一律走环境变量，模板见 `deploy/config/server.env.example`。
**任何口令、authtoken、管理员初始账号都不得写入仓库**，`.gitignore` 已封死 `.env` 与 `*.env`。

## 版本与回滚（🔴 铁律）

用户要求：**每次升级迭代都必须能回滚到前一个版本**。这不是可选项，是验收项。

一次迭代的标准流程：

1. 改代码 → `git add/commit`
2. 更新 `VERSION` 与 `CHANGELOG.md`，再提交一次
3. `./deploy/make-release.sh v0.7.0`
   → 打 annotated tag、从 tag 导出纯净源码、生成 `releases/v0.7.0_时间戳/`
   → 内含 `MANIFEST.json`（含 `latest_migration` 与依赖锁清单）/ `SHA256SUMS` / `DEPLOY.md`
   → 源码 + `go.sum` + `vendor/` + `package-lock.json` + 迁移 SQL，目标机可离线编译
   → 自动维护 `releases/CURRENT` 与 `releases/PREVIOUS`
4. `./deploy/verify-release.sh` 校验
5. `./deploy/sync-to-server.sh user@host /opt/dangerous/releases/v0.7.0_时间戳` 部署到目标机

回滚三条路径与具体命令见 **[ROLLBACK.md](ROLLBACK.md)**。
`releases/` 不进 Git（避免仓库膨胀），但**任何 tag 都能用 make-release 的导出逻辑重建快照**。

## 部署到其他服务器

快照是**自包含**的：源码 + 依赖锁文件 + 配置模板 + 部署脚本 + 校验清单。
拷到新机器后按快照内 `DEPLOY.md` 操作即可，不依赖开发机上的临时状态。
凭据在目标机以环境变量注入，不随快照分发。

## 访问环境（现状，2026-11-07）

- 公网入口不写死在代码、前端产物或本仓库配置里：前端跟随 `location.origin`，
  服务端 `DANGEROUS_API_BASE` / `DANGEROUS_VAPID_SUBJECT` 由部署机 `deploy/deploy-origin.sh`
  统一设定；换域名无需重建前端或改源码。准入由管理员审批承担。
- 口令只存在树莓派 `/usr/local/etc/cpolar/cpolar.yml`（`640 root:nogroup`），**不写进本仓库、文档、日志或记忆**。
- 公网 SSH 已关闭；nginx 仅监听 `127.0.0.1:8080`；PostgreSQL 5432 绝对禁止穿透。
- 开发访问走 SSH 别名 `pi`（密钥免密）或 VS Code Remote-SSH / 端口转发，不增加公网暴露面。

## 关于隐私（v1.2 §9，逐字采用）

本版采用**服务端代持密钥**：消息与图片加密落库，但服务器持有 `DANGEROUS_MESSAGE_KEK`，可解密用于敏感词替换与离线补推。因此**服务器现在能读到消息内容**——它知道账号、手机号、好友图谱、头像、图片密文。

这**不是**「服务器不知道我是谁、我和谁有关」。这是产品定位决定的 trade-off，不是技术妥协。v1.2 的隐私性质已整体改变，相关方案文档（上级目录）已据此改写；敏感词命中后显示在客户端的是服务端替换后的随机串，**命中前的原文绝不落库 / 日志 / 审计 / 预览**。

## 相关文档（上级目录）

`危险 聊天软件设计方案与实施计划 v1.2修订…md` · `危险 UI 视觉与响应式设计规范…md` ·
`敏感词替代功能设计方案…md` · `决策待办…md` · `树莓派开发机部署规格…md`（附录 G–I）
