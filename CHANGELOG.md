# CHANGELOG

> 格式：每个发布版本一节，倒序。版本号真源在 `VERSION`；打 tag 前必须先更新本文件。

## v0.7.0 — 2026-11-07

**性质：「我」页完全微信化 + 后端资料能力对接（增量功能）。**

### 新增
- 「我」页按微信 iOS 重做：白底资料头（64px 头像 / 名字 / 微信号 / 右侧二维码图标 / ›）、3 组分组菜单（彩色扁平图标块 + 组间灰间隔）；移除角色徽章与裸露在页面下方的审批/设置角色面板。
- 四个二级页面（**页面栈 state**，未改嵌套路由）：个人信息、我的二维码、设置、管理工具，统一微信式返回箭头顶栏。
  - 个人信息：昵称 / 性别可编辑，用户名 / 角色 / 账号状态只读；头像为占位并诚实标注「后续版本开放」，不做假按钮。
  - 我的二维码：`GET /api/v1/me/qrcode` 真实数据 + `qrcode` 库真编码 SVG（可扫码），卡片固定白底保对比度。
  - 设置：修改密码、退出登录、外观三档（跟随系统 / 浅色 / 深色），localStorage 持久化 + 首帧无闪屏。
  - 管理工具：审批与设置角色移入此处，仅 admin / approver 按权限可见。
- 后端 `PATCH /api/v1/me/profile`：用 `json.RawMessage` 三态解析（未提供 / 显式清空 / 有值）；昵称去首尾空格 + Unicode 字符数 ≤32 + 敏感词 `reject` 复用注册链路；性别 `null/0/1/2` 对齐 DB CHECK。`store.UpdateProfile` 用白名单列名 + 参数化 SET + `RETURNING accountColumns`。
- `accountView` 补 `avatar_object`；`/me`、`/login`、`/admin/pending` 同步返回，所有响应仍经 `viewAccount` 脱敏。
- QA 独立新增 112 个边界用例（三态解析 / 类型错 / 长度 / 脱敏 / 前后端字段契约 / 主题 / 页面栈 / pgx nil→NULL），合计 **157 用例全绿**。

### 变更
- 主题实现从 CSS `@media (prefers-color-scheme)` 改为 JS 解析后写 `<html data-theme>`，以支持「强制浅色 / 强制深色」覆盖系统；浅色仍为默认，auto 仍跟随系统。
- 新增前端依赖 `qrcode@1.5.4` / `@types/qrcode@1.5.5`；**Go 侧零新增依赖、零新增迁移**（`avatar_object` / `gender` 在 0001 已存在）。

### 本轮明确不做（边界）
- 头像上传 F4（对象存储 / EXIF 三档 / TTL）、好友与私聊 M2、图片消息；其他 Tab 的 8 处「即将上线」占位 toast 为既有范围，非本轮引入。

### 已知遗留
- 昵称含 NUL / 控制字符会绕过校验，在 DB 层失败并返回 500，约定应为 400 `invalid_nickname`（QA F-1，下一轮修）。
- 前端 `maxLength={32}` 按 UTF-16 码元、后端按 Unicode rune，emoji 场景前端更严（QA F-2）。
- 二维码名片尚无「扫码加好友」消费端（M2）；敏感词 reject 链路与 `gender=NULL` 真实落库需部署后冒烟覆盖。

## v0.6.0 — 2026-11-07

**性质：仿微信界面全量重构（视觉 + 交互）。**

### 变更
- 引入微信绿 `#07C160` 主色；浅色主题默认 + 深色跟随系统（`prefers-color-scheme`）。
- 底部 Tab 换成微信实心图标，选中变绿（移除白袖章 marker 竖条）。
- 顶部导航栏按 Tab 定制：微信页「+」下拉菜单（发起群聊/添加朋友/扫一扫/建房）、通讯录页「添加朋友」、我页无标题栏（深色头像头）。
- 会话列表项/通讯录（搜索框 + 新的朋友 + 字母分组）组件 + 未读红点样式备好，数据待后端接入。
- 「我」页深色头像头 + 角色徽章 + 分组菜单；「发现」页微信风分组菜单。
- 认证页绿色主按钮 + 微信绿圆标，白袖章保留为登录页点缀、警笛保留为警示态。
- toast 提示组件。

### 验证
- `npm run typecheck` / `npm run build` ✅。

### 回滚目标
- `releases/PREVIOUS` → v0.5.1 快照。

## v0.5.1 — 2026-11-07

**性质：修复 v0.5.0 主界面布局 bug（底部 Tab 误排到右侧）。**

### 修复
- `styles.css`：`.app-shell` 默认 `flex-direction: column`（手机纵向：内容在上、底部 Tab 在下）；电脑端（≥1200px）才切 `flex-direction: row`（左侧竖条 + 右侧内容）。
- 底部 Tab 文字 `white-space: nowrap` 防换行。

### 验证
- `npm run build` ✅。

### 回滚目标
- `releases/PREVIOUS` → v0.5.0 快照。

## v0.5.0 — 2026-11-07

**性质：前端重构为 React + 仿微信四 Tab 界面（登录后从简陋主页升级为微信形态）。**

### 变更
- **前端技术栈**：原生 TS 单页 → **React 18 + React Router（HashRouter）**；Vite 加 `@vitejs/plugin-react`，TS 开 `jsx: react-jsx`。
- **仿微信四 Tab**：底部导航（微信/通讯录/发现/我）+ 电脑端（≥1200px）左侧竖条导航；三端响应式（手机单栏/平板双栏/电脑三栏，R16）。
- **「我」Tab 完整**：个人资料（头像/昵称/用户名/角色）、修改密码、退出登录、待审批面板（admin+approver）、设置角色（admin）。
- **认证视图迁移**：登录/注册/等待审批/首登改密迁到 React；改密页支持主动改密（非首登不显示强制提示）。
- **微信/通讯录/发现**：空态占位；发现 Tab 含扫一扫/建房菜单占位。
- 视觉：白袖章 → Tab 选中态 marker；警笛斜条纹 → 错误警示条（沿用）。

### 验证
- `npm run typecheck` ✅ / `npm run build` ✅（React bundle 179.6 KB，gzip 57.9 KB）。

### 回滚目标
- `releases/PREVIOUS` → v0.4.0 快照（后端无改动，数据模型一致；回滚即回到原生 TS 前端）。

## v0.4.0 — 2026-11-07

**性质：角色体系（admin / approver / user），支持管理员设置管理员与审批员。**

### 新增能力
- **角色**：`accounts.role`（admin / approver / user）；迁移 0003 将既有 `is_admin=true` 迁移为 `role='admin'`（`is_admin` 列保留但废弃，代码改读 `role`）。
- **设置角色**：`POST /api/v1/admin/set-role`（仅 admin），可把用户设为 admin / approver / user；**不能修改自己的角色**（防锁死，保证始终至少一名管理员）；写 `admin_audit` 留痕（`action` 扩展 `set_role`）。
- **审批权限分级**：`/admin/pending`、`/admin/review` 改为 admin + approver 均可；`disable`/`enable`（封禁/解封）仅 admin。
- **前端**：主页显示角色；审批面板对 admin + approver 可见；管理员面板新增「设置角色」表单。

### 验证
- `go build/test/vet` ✅；前端 `tsc --noEmit` ✅。

### 回滚目标
- `releases/PREVIOUS` → v0.3.2 快照（数据模型新增 `role` 列；回滚后该列保留但代码不读，无副作用）。

## v0.3.2 — 2026-11-07

**性质：会话有效期改为一年（默认 8760 小时），配合公网直通登录/注册页。**

### 变更
- `config.SessionTTL` 默认值 720（30 天）→ 8760（一年）；`DANGEROUS_SESSION_TTL_HOURS` 上限不变（8760）。
- 已注册登录用户一年内免重新登录：token 有效期一年，前端 `localStorage` 保留 token，页面加载自动走 `/me` 续会话。

### 配套（部署层，非代码）
- 移除 cpolar 隧道 HTTP Basic，公网 `https://<N0_PUBLIC_HOST>` 直达登录/注册页；准入改由「管理员审批」承担。

### 验证
- `go build/test/vet` ✅；部署后 `/healthz` 版本号切到 v0.3.2、公网首页返回登录页。

### 回滚目标
- `releases/PREVIOUS` → v0.3.1 快照（数据模型一致，仅默认值变更）。

## v0.3.1 — 2026-11-07

**性质：修复 session 鉴权的 JOIN 列歧义 bug（登录成功但带 token 调接口仍 401）。**

### 修复
- `store.GetAccountBySession` 用 `accountColumns`（无表前缀）做 `accounts JOIN sessions`，两表同名的 `id`、`created_at` 触发 Postgres「column reference is ambiguous」，查询报错 → 被当成「认证无效/已过期」返回 401。
- 新增 `accountColumnsAliased(alias)` 生成带 `a.` 前缀的列清单，JOIN 查询改用它；单表查询保持 `accountColumns` 不变。
- 补 `store/auth_test.go`：校验别名清单与原始清单列数/顺序一致、每列带前缀，防两处失同步回归。
- 该 bug 只有连真实库才暴露（store 层此前无集成测试、单测无 DB 覆盖不到），由端到端冒烟捕获。

### 验证
- `go build/test/vet` ✅；`/me`、`/admin/pending` 带 token 调用恢复 200。

### 回滚目标
- `releases/PREVIOUS` → v0.3.0 快照（含此 bug；数据模型一致，仅代码层修复）。

## v0.3.0 — 2026-11-07

**性质：实现认证与审批闭环（注册 → 管理员审批 → 登录），账号/会话/敏感词数据落 PostgreSQL。**

### 新增能力
- **注册**：必填用户名 / 密码 / 微信手机号，性别选填。用户名走六步归一化（NFKC → 去零宽 → 去分隔符 → 大小写折叠；简繁/谐音留待后续），归一化后做敏感词 `reject`（命中即拒绝注册），唯一索引建在归一化值上。
- **密码**：Argon2id 哈希，参数固化，验证用常数时间比较。
- **手机号**：`HKDF(KEK, phone)` 派生查重键（HMAC 形态）+ `AES-GCM` 密文存储；KEK 由环境变量注入，换 KEK 需重新加密历史密文。
- **审批状态机**：`pending → active / rejected`，`admin_audit` 留痕（谁在何时批准/拒绝、理由）。
- **登录/会话**：成功签发随机 Bearer token，落 `sessions` 表，TTL 可配；`/me` 返回脱敏视图。
- **管理员**：`/admin/pending`（列表，含手机号脱敏/明文可解密视图）、`/admin/approve`、`/admin/reject`；`SeedAdmin` 仅在库中无管理员时用环境变量注入创建（D21，首登强制改密）。
- **改密**：`/change-password`，管理员 seed 首登强制改密（`must_change_password`）。

### 数据层
- 迁移 `0002_auth.sql`：`accounts` 补列（`username_norm`、`phone_cipher`、`phone_hash`、`status`、`is_admin`、`must_change_password` 等）、新增 `sessions`、`sensitive_words`、`admin_audit`。
- `store/auth.go`：Account 读写、唯一冲突区分、状态流转 + 审计、pending 列表、session 增删查、reject 词加载、`SeedAdmin`。

### 前端
- 登录 / 注册 / 等待审批 / 首登改密 / 管理员审批面板（Dangerous 暗色 + 白袖章选中态 + 警笛警示条）。
- 所有外部数据走 `textContent` 写入防 XSS；token 存 `localStorage`，密码不落盘。

### 依赖
- 新增 `golang.org/x/crypto`（argon2）、`golang.org/x/text`（unicode/norm NFKC），`vendor/` 与 `go.sum` 已锁定，快照可离线编译。

### 回滚目标
- `releases/PREVIOUS` → v0.2.2 快照（无认证逻辑）。回滚后新表仍在（`0002` 为纯新增，幂等），不影响 v0.2.2 探针运行；数据层不自动降级。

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
