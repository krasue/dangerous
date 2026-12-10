# AGENT-DEPLOY.md — Dangerous 自动部署协议（AI/Agent 可读）

> 本文件是给自动化 Agent 执行的**结构化部署规范**。人类请读 [DEPLOY.md](DEPLOY.md)。
> Agent 必须严格按 `steps` 顺序执行；每步有 `verify` 断言，失败即停并报告，不得跳过或猜测。
> 所有凭据由执行环境注入，**绝不允许写入仓库、日志、快照或本文件**。

---

## machine_manifest（机器可解析清单）

```yaml
project: dangerous
version_source: VERSION            # 唯一版本真源
health_endpoint: /healthz
ready_endpoint: /readyz
default_bind: 127.0.0.1:8081
db_port: 5432                      # 仅回环，禁止公网
tls_termination: external          # nginx 或内网穿透，后端不直接对外
deploy_unit: snapshot + symlink
symlink: /opt/dangerous/current
snapshot_root: /opt/dangerous/releases
env_file: /etc/dangerous/server.env
env_file_mode: "600"
service: dangerous.service
immutable_after_encrypt:
  - DANGEROUS_PHONE_KEK
  - DANGEROUS_MESSAGE_KEK
required_distinct:
  - [DANGEROUS_PHONE_KEK, DANGEROUS_MESSAGE_KEK]
secrets_never_in_repo: true
```

---

## execution_contract（执行契约）

1. **幂等**：同版本重复执行不得破坏现有数据；迁移幂等、快照覆盖安全。
2. **可回滚**：任何版本切换前记录 `previous_version` 与 `previous_snapshot`，保留旧快照。
3. **先验后改**：每步先 `verify`，通过才进入下一步；断言失败 → `abort(reason)` 并保留现场。
4. **真实验收**：以 `curl` 实际响应为准，不以「进程活着」「文件存在」代替「服务可用」。
5. **不伪造**：任何失败如实上报，禁止把跳过步骤标记为通过。

---

## inputs（执行前必须获得的参数）

Agent 执行前确认以下变量已由环境/调用方提供。缺失则 `abort("missing input: <name>")`。

| 参数 | 来源 | 示例 |
|---|---|---|
| `REPO_URL` | 调用方 | git 仓库地址 |
| `PUBLIC_HOST` | 调用方 | 对外域名 |
| `DB_PASSWORD` | 密钥管理 | 强随机 |
| `PHONE_KEK` | 密钥管理 | 32B hex |
| `MESSAGE_KEK` | 密钥管理 | 32B hex（≠PHONE_KEK） |
| `ADMIN_USERNAME` / `ADMIN_PASSWORD` | 调用方 | 首登强制改密 |
| `DEPLOY_USER` | 调用方 | 服务运行用户 |
| `OBJECT_DIR` | 调用方 | 对象存储目录 |

---

## steps（顺序执行）

### S1 · preflight 前置检查
```bash
go version; node --version; npm --version; psql --version
```
- verify: go≥1.26、node≥22、psql=17
- on_fail: abort("toolchain version mismatch")

### S2 · fetch 取源码
```bash
git clone "$REPO_URL" /opt/dangerous/src
cd /opt/dangerous/src && VERSION=$(cat VERSION)
```
- verify: VERSION 非空且形如 `vX.Y.Z`
- state: 记录 `VERSION`

### S3 · database 初始化
```bash
sudo -u postgres psql -c "CREATE ROLE dangerous LOGIN PASSWORD '$DB_PASSWORD';"
sudo -u postgres createdb -O dangerous dangerous
```
- verify: `sudo -u postgres psql -d dangerous -c 'select 1'` 返回 1
- idempotent: 若 role/db 已存在则跳过（先查 `SELECT 1 FROM pg_roles WHERE rolname='dangerous'`）
- on_fail: abort("database init failed")

### S4 · env 注入凭据
```bash
sudo cp deploy/config/server.env.example /etc/dangerous/server.env
sudo chmod 600 /etc/dangerous/server.env
# 用脚本精确写入以下键值（不得 source env，不得回显）
# DANGEROUS_ADDR=127.0.0.1:8081
# DANGEROUS_VERSION=$VERSION
# DANGEROUS_DB_DSN=postgres://dangerous:$DB_PASSWORD@127.0.0.1:5432/dangerous?sslmode=disable
# DANGEROUS_PHONE_KEK=$PHONE_KEK
# DANGEROUS_MESSAGE_KEK=$MESSAGE_KEK
# DANGEROUS_ADMIN_USERNAME=$ADMIN_USERNAME
# DANGEROUS_ADMIN_PASSWORD=$ADMIN_PASSWORD
# DANGEROUS_OBJECT_DIR=$OBJECT_DIR
```
- verify: `PHONE_KEK != MESSAGE_KEK`，均为 64 位 hex；`stat -c %a` = 600
- on_fail: abort("KEK conflict or env permissions wrong")
- 🔴 禁止 `source server.env` 读取 KEK（source 会因行覆盖导致值漂移）。用精确读取：`grep '^KEY='` 或 Python `re.search(r'^KEY=([^\r\n]*)')`。

### S5 · build 编译
```bash
(cd server && go build -mod=vendor -o ../bin/dangerous-server ./cmd/dangerous-server)
(cd web && npm ci && npm run build)
```
- verify: `test -x bin/dangerous-server` 且 `test -f web/dist/index.html`
- 🔴 顺序：先确认 env 的 `DANGEROUS_VERSION` 已更新，再 build（前端页脚取构建常量）
- on_fail: abort("build failed")

### S6 · snapshot + symlink
```bash
SNAP="/opt/dangerous/releases/${VERSION}_$(date +%Y%m%d_%H%M%S)"
sudo cp -a /opt/dangerous/src "$SNAP"
sudo chown -R "$DEPLOY_USER:$DEPLOY_USER" "$SNAP"
sudo ln -sfn "$SNAP" /opt/dangerous/current
```
- verify: `readlink /opt/dangerous/current` 指向本轮 SNAP
- state: 记录 `current_snapshot=$SNAP`；切换前已缓存 `previous_snapshot`

### S7 · service 注册
```bash
sudo cp "$SNAP/deploy/config/dangerous.service.example" /etc/systemd/system/dangerous.service
# 修正 User / WorkingDirectory=/opt/dangerous/current / EnvironmentFile
head -1 /etc/systemd/system/dangerous.service     # 必须 [Unit]
sudo systemctl daemon-reload
sudo systemctl enable --now dangerous
```
- verify: `head -1` = `[Unit]`；`systemctl is-active dangerous` = active
- on_fail: abort("service unit invalid")

### S8 · nginx + TLS
```bash
sudo cp "$SNAP/deploy/config/nginx.conf.example" /etc/nginx/sites-available/dangerous
# 填 server_name=$PUBLIC_HOST、证书路径、root=/opt/dangerous/current/web/dist
sudo nginx -t && sudo systemctl reload nginx
```
- verify: `nginx -t` 通过

### S9 · accept 验收（硬断言）
```bash
curl -fsS http://127.0.0.1:8081/healthz
# 断言：status=ok 且 database=up 且 version=$VERSION
curl -fsS -o /dev/null -w '%{http_code}' https://$PUBLIC_HOST/
# 断言：200
bash "$SNAP/deploy/check-live.sh"
# 断言：退出码 0（web/dist 已就位，非 404）
```
- verify: 三条全过
- on_fail: abort("acceptance failed")，保留快照与日志供排查；**不得回滚数据库**。
- 成功后输出：`DEPLOY_OK version=$VERSION snapshot=$SNAP`

---

## rollback_protocol（回滚）

触发条件：S9 失败且判断为版本问题。
```bash
sudo ln -sfn "$previous_snapshot" /opt/dangerous/current
# 把 env 的 DANGEROUS_VERSION 改回 previous_version
sudo systemctl restart dangerous
curl -fsS http://127.0.0.1:8081/healthz   # version 应等于 previous_version
```
- 数据库不回滚（迁移向后兼容）。
- 输出：`ROLLBACK_OK version=$previous_version`

---

## forbidden_actions（禁止）

- ❌ 把任何口令/KEK/DSN 写入仓库、快照、文档、日志、命令行历史
- ❌ 把 8081 或 5432 穿透到公网
- ❌ 用 `source server.env` 读 KEK
- ❌ 先 `npm run build` 后改 `VERSION`（顺序反了页脚版本对不上）
- ❌ 没跑 `check-live.sh` 就宣布成功（healthz 绿 ≠ 站点可用）
- ❌ 两个 KEK 设成相同值
- ❌ 用 `rm -rf` 删除旧快照（回滚依赖它）

---

## known_pitfalls（Agent 必读）

1. `n0`(=0) 是合法节点号，不是「未初始化」哨兵。
2. `DANGEROUS_VERSION` 来自 env，页脚版本来自构建常量，两者独立，必须同步。
3. 联邦复制不传播删除；新增管理员会复制到所有节点，用完须逐节点清理。
4. 新机器人协议须同步加入联邦同步白名单，否则对端整台机器人配置被跳过。
5. 异步收敛（outbox 秒级、关系复制分钟级）不能用一次快照判定失败。
6. 「操作成功」≠「事情发生」；「进程活着」≠「用户能用」；「文件到位」≠「已生效」。

完整历史坑位见 [pitfalls.md](pitfalls.md)；部署细节见 [DEPLOY.md](DEPLOY.md)。
