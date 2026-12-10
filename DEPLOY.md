# Dangerous · 部署说明书

> 面向人类运维。给 AI / Agent 用的结构化版本见 [AGENT-DEPLOY.md](AGENT-DEPLOY.md)。
> 项目是有准入门槛的**小社区 IM**：Go 后端 + PostgreSQL 17 + React 前端，单节点起步，可扩多节点联邦。
> 🔴 本文所有 `<...>` 占位符都要在部署机上替换为真实值；**任何口令、密钥、真实域名都不得写回仓库**。

---

## 0. 部署形态一览

```
公网用户
   │ HTTPS
   ▼
[反向代理 nginx :80/443]  ← TLS 终止 / 静态前端 / 反代 /api/ 与探针
   │ 127.0.0.1
   ▼
[Go backend :8081]  ──pgx──▶ [PostgreSQL 17 :5432 仅回环]
   │
   ├─ 对象存储目录（头像 / 图片密文 blob）
   └─ (可选) 联邦 outbox → 其它节点
```

- 后端**只监听回环** `127.0.0.1:8081`，绝不直接对外。
- 数据库**只监听回环** `127.0.0.1:5432`，绝不穿透公网。
- 公网入口可以是自有域名 + 证书，也可以是内网穿透（如 cpolar）给出的固定 HTTPS 域名。二者取其一。
- 部署单位 = **版本快照目录 + 软链 `current`**。切软链换版本，旧快照保留 → 可秒级回滚。

---

## 1. 前置条件

| 组件 | 版本要求 | 说明 |
|---|---|---|
| OS | Linux（Debian 12/13 或主流发行版）| systemd 或 OpenRC 均可，本文以 systemd 为例 |
| Go | ≥ 1.26（推荐 1.27.x） | 编译后端；依赖随 `server/vendor/` 离线自带，无需外网 |
| Node.js | ≥ 22，npm ≥ 10 | 构建前端（Vite + React 18） |
| PostgreSQL | **17**（禁用 SQLite） | 数据库；`listen_addresses=localhost` |
| nginx | 任意稳定版 | 反向代理 + TLS |
| rsync | 任意 | 同步快照（可选，也可直接 `git clone`） |

校验：
```bash
go version      # go1.27.x
node --version  # v22.x
npm --version   # 10.x
psql --version  # 17.x
```

---

## 2. 首次部署

### 2.1 取源码

```bash
git clone <REPO_URL> dangerous
cd dangerous
cat VERSION    # 当前版本，如 v0.61.0
```

### 2.2 准备数据库

```bash
sudo apt-get install -y postgresql-17
sudo sed -i -E "s/^#?[[:space:]]*listen_addresses[[:space:]]*=.*/listen_addresses = 'localhost'/" \
  /etc/postgresql/17/main/postgresql.conf
sudo systemctl restart postgresql

sudo -u postgres psql -c "CREATE ROLE dangerous LOGIN PASSWORD '<生成一个强随机口令>';"
sudo -u postgres createdb -O dangerous dangerous
```

生成强口令示例：`openssl rand -hex 24`。口令只写入下一步的 env 文件，不写入仓库。

### 2.3 生成环境变量文件（含全部凭据）

```bash
sudo mkdir -p /etc/dangerous
sudo cp deploy/config/server.env.example /etc/dangerous/server.env
sudo chmod 600 /etc/dangerous/server.env
sudo vi /etc/dangerous/server.env
```

必填项（其余保持模板注释即可）：

| 变量 | 取值 | 生成方式 |
|---|---|---|
| `DANGEROUS_ADDR` | `127.0.0.1:8081` | 固定，勿改 |
| `DANGEROUS_VERSION` | 与 `VERSION` 文件一致 | 如 `v0.61.0` |
| `DANGEROUS_DB_DSN` | `postgres://dangerous:<口令>@127.0.0.1:5432/dangerous?sslmode=disable` | 上一步口令 |
| `DANGEROUS_PHONE_KEK` | 32 字节 hex | `openssl rand -hex 32` |
| `DANGEROUS_MESSAGE_KEK` | 32 字节 hex（**必须与上面不同**） | `openssl rand -hex 32` |
| `DANGEROUS_ADMIN_USERNAME` | 初始管理员用户名 | 自定义 |
| `DANGEROUS_ADMIN_PASSWORD` | 初始管理员口令 | `openssl rand -hex 12`；首登强制改密 |
| `DANGEROUS_OBJECT_DIR` | 如 `/var/lib/dangerous/objects` | 需 `chown` 给服务用户 |

🔴 **密钥铁律**
- `DANGEROUS_PHONE_KEK` 与 `DANGEROUS_MESSAGE_KEK` 必须不同，相等时进程拒绝启动。
- KEK 一旦加密过数据就**不可更换**（换了解不开历史密文）。生成后立即离线备份，并确认两份 hex 一致。
- 初始管理员仅首次 seed；之后改密走 API，**不再读取**这两个变量。
- 多节点联邦时，各节点的 KEK 必须一致（机器人知识/角色卡密文原样跨节点传输）。

### 2.4 编译

```bash
# 后端（vendor 离线，无需外网）
(cd server && go build -mod=vendor -o ../bin/dangerous-server ./cmd/dangerous-server)

# 前端
(cd web && npm ci && npm run build)   # 产物在 web/dist/
```

🔴 **顺序铁律**：先升级 `VERSION`/env 里的 `DANGEROUS_VERSION`，**再** `npm run build`；前端页脚版本号来自构建常量，与后端 healthz 来源不同，顺序错了会对不上。

### 2.5 布置快照与软链

```bash
sudo mkdir -p /opt/dangerous/releases
SNAP="/opt/dangerous/releases/$(cat VERSION)_$(date +%Y%m%d_%H%M%S)"
sudo cp -a . "$SNAP"
sudo ln -sfn "$SNAP" /opt/dangerous/current
sudo chown -R dangerous:dangerous "$SNAP"
sudo mkdir -p /var/lib/dangerous/objects
sudo chown dangerous:dangerous /var/lib/dangerous/objects
```

### 2.6 注册 systemd 服务

```bash
sudo cp deploy/config/dangerous.service.example /etc/systemd/system/dangerous.service
sudo vi /etc/systemd/system/dangerous.service   # 核对 User/WorkingDirectory/EnvironmentFile
sudo systemctl daemon-reload
sudo systemctl enable --now dangerous
```

🔴 写 unit 后**必查首行**必须是 `[Unit]`：
```bash
head -1 /etc/systemd/system/dangerous.service
```

### 2.7 nginx 反向代理 + TLS

```bash
sudo cp deploy/config/nginx.conf.example /etc/nginx/sites-available/dangerous
sudo vi /etc/nginx/sites-available/dangerous   # 改 server_name、证书路径、web/dist 绝对路径
sudo ln -s /etc/nginx/sites-available/dangerous /etc/nginx/sites-enabled/
sudo nginx -t && sudo systemctl reload nginx
```

关键路由：
- `/api/` → `http://127.0.0.1:8081`（保留 URI）
- `= /healthz`、`= /readyz` → 后端探针
- `/` → `current/web/dist/`（静态前端）

若前端目录在用户 home 下，需给 nginx 用户执行权限（如 `chmod 711 /home/<deploy_user>`），否则静态 404。

### 2.8 验收

```bash
curl -fsS http://127.0.0.1:8081/healthz
# 期望：status=ok、database=up、version=<与 VERSION 一致>
curl -fsS -o /dev/null -w '%{http_code}\n' http://127.0.0.1/   # 期望 200（前端可达）
curl -fsS https://<你的域名>/healthz                          # 公网链路通
```

🔴 **切完软链/改完配置必跑 `deploy/check-live.sh`**：`web/dist` 不在 Git 里，构建漏带会出现「healthz 全绿但站点 404」。

---

## 3. 升级

1. 改代码 → 更新 `VERSION` + `CHANGELOG.md` → commit + tag。
2. 生成新快照（保留旧快照，不带 `--delete`）。
3. 新快照上编译、建目录、切 `current` 软链。
4. **同步改 `server.env` 的 `DANGEROUS_VERSION`**（否则 healthz 报旧版本）。
5. `systemctl restart dangerous` → `curl /healthz` 校验版本已更新。
6. 跑 `deploy/check-live.sh` 验证前端非 404。

---

## 4. 回滚

```bash
sudo ln -sfn /opt/dangerous/releases/<上一版快照> /opt/dangerous/current
sudo vi /etc/dangerous/server.env      # DANGEROUS_VERSION 改回上一版
sudo systemctl restart dangerous
curl -fsS http://127.0.0.1:8081/healthz # version 应回到上一版
```

- 数据库迁移均向后兼容（纯新增/幂等），回退代码无需回滚数据库，保留 DSN 即可。
- 代码层回滚：`git checkout <上一 tag>`。
- 详见 [ROLLBACK.md](ROLLBACK.md)。

---

## 5. 可选能力

| 能力 | 开关 | 备注 |
|---|---|---|
| 机器人 | `DANGEROUS_BOT_ENABLED` | 真实 API Key 由管理员后台录入，服务端加密入库 |
| 语音/视频通话 | `DANGEROUS_AV_ENABLED` 等 4 个开关 | 默认全关；逐个开启；需 coturn 中继与防火墙放行 3478/udp、5349/tcp、49152–65535/udp |
| 联邦多节点 | 每节点唯一 `NODE_ID` + `REALM` | 各节点 KEK 必须一致；清单/对账机制见 `docs/` |
| 内网穿透 | 外部工具 | 只暴露 80/443，绝不穿透 8081/5432 |

---

## 6. 安全清单（上线前逐项确认）

- [ ] `server.env` 权限 600，属主 root:dangerous
- [ ] 两个 KEK 不同、已离线备份、一致
- [ ] DB 口令 / TURN 密钥 / API Key 均未进 Git、快照、日志
- [ ] 5432 与 8081 仅回环监听
- [ ] 前端 `web/dist` 已生成且随快照就位
- [ ] `DANGEROUS_VERSION` 与 `VERSION` 一致
- [ ] systemd unit 首行 `[Unit]`
- [ ] `/healthz` 返回 `database=up`
- [ ] 公网域名 HTTPS 可访问首页与探针

更多历史坑见 [pitfalls.md](pitfalls.md)。
