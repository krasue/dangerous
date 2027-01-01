# 树莓派开发机部署手册

> Mac 上的 `dangerous-src/` 是**唯一权威源码**，Pi 上永远是工作副本。
> 本文件随快照分发，换一台服务器时按同样步骤操作即可。
> 🔴 凭据（DB DSN、各类口令）只在目标机以 `600` 权限文件保存，绝不入库、不进快照。

## 1. 环境（2026-11-07 实测）

| 项 | 值 |
|---|---|
| 系统 | Debian 13 trixie aarch64，主机 `lingofstyle`，SSH 别名 `pi` |
| Go | 1.27.3，`~/.local/go` → `~/.local/bin/go` |
| Node / npm | 22.22.2 / 10.9.7，`~/.local/node` → `~/.local/bin/{node,npm,npx}` |
| PATH | `~/.profile` 原有 `$HOME/.local/bin` 规则 |
| npm 源 | `~/.npmrc` → `https://registry.npmmirror.com` |
| Go 依赖 | 快照自带 `server/vendor/`，`go build -mod=vendor` **无需外网** |
| PostgreSQL | **17.11 已装并接入**（南京大学 trixie 源）；`listen_addresses=localhost`，5432 仅 `127.0.0.1` / `::1`，服务 `database=up` |
| 数据库 | 角色/库均 `dangerous`；DSN 仅在 `~/.config/dangerous/server.env`（600），`0001_init.sql` 已落表 |

> 🔴 `DANGEROUS_VERSION` 由**部署配置**（`server.env`）注入，不随二进制走。
> 因此升级 / 回滚切软链时，**必须同步改 `server.env` 里的这一行**，否则 `/healthz` 会报旧版本号，回滚验收失真。

## 2. 目录约定

```
~/dangerous/
├── releases/v0.2.0_20261107_005239/    每版一份完整快照，永不删除
├── releases/v0.2.1_.../
├── releases/v0.2.2_.../
└── current -> releases/vX.Y.Z_...      软链；systemd 与 nginx 都指向它
~/.config/dangerous/server.env          600，环境变量（DSN 在这里）
~/.config/systemd/user/dangerous.service
```

切软链即换版本，**旧快照保留**，这是部署层回滚（ROLLBACK.md 路径 B）。

## 3. 首次部署

```bash
# ── 本机 Mac（权威仓库）──
cd "/Users/qclaw/workspace/其他文档/聊天软件项目/dangerous-src"
./deploy/sync-to-server.sh pi /home/lingofstyle/dangerous/releases/<SNAP_NAME>

# ── 树莓派 ──
export PATH="$HOME/.local/bin:$PATH"
cd ~/dangerous/releases/<SNAP_NAME>
mkdir -p bin
(cd server && go build -mod=vendor -o ../bin/dangerous-server ./cmd/dangerous-server)
(cd web && npm ci && npm run build)
ln -sfn "$PWD" ~/dangerous/current

mkdir -p ~/.config/dangerous ~/.config/systemd/user
cp deploy/config/server.env.example ~/.config/dangerous/server.env
chmod 600 ~/.config/dangerous/server.env
# 按 §3.1 初始化 PostgreSQL 并填入 DANGEROUS_DB_DSN（真实 DSN 只在此处）
# 留空则服务以无数据库模式运行（database=disabled），不报错

cp deploy/config/dangerous.service.example ~/.config/systemd/user/dangerous.service
# 用 user 单元时把 User/Group/WorkingDirectory/EnvironmentFile 改成 Pi 的绝对路径，
# 并去掉 ProtectSystem=strict / ProtectHome=true（会挡住 ~ 下的文件）。
export XDG_RUNTIME_DIR="/run/user/$(id -u)"
systemctl --user daemon-reload
systemctl --user enable --now dangerous
curl -fsS http://127.0.0.1:8081/healthz
```

### 3.1 数据库初始化（2026-11-07 已在 Pi 完成，换服务器照做）

```bash
sudo apt-get install -y postgresql-17
sudo sed -i -E "s/^#?[[:space:]]*listen_addresses[[:space:]]*=.*/listen_addresses = 'localhost'/" \
  /etc/postgresql/17/main/postgresql.conf
sudo systemctl restart postgresql
sudo -u postgres psql -c "CREATE ROLE dangerous LOGIN PASSWORD '<随机口令>';"
sudo -u postgres createdb -O dangerous dangerous
```

- DSN 形如 `postgres://dangerous:<随机口令>@127.0.0.1:5432/dangerous?sslmode=disable`，**只写进** `~/.config/dangerous/server.env`（600）。
- 服务启动时自动执行 `server/internal/store/migrations/*.sql`，`schema_migrations` 记录版本，重复启动幂等；**禁止改写已发布的迁移文件**。
- 验收：`/healthz` 的 `database=up`、`/readyz` 200；`accounts` 表 11 列、`schema_migrations` 有 `0001_init.sql`。
- 🔴 5432 **绝对禁止内网穿透**；数据库口令与提权口令绝不入库 / 快照 / 文档 / 日志 / 记忆。

## 4. 升级（每次迭代）

1. 本机改代码 → 更新 `VERSION` / `CHANGELOG.md` → commit → `./deploy/make-release.sh vX.Y.Z`
2. `./deploy/verify-release.sh` 校验，`./deploy/verify-release.sh "$(cat releases/PREVIOUS)"` 确认上一版完好
3. `./deploy/sync-to-server.sh pi /home/lingofstyle/dangerous/releases/<新SNAP>`（**不带 `--delete`**，旧快照保留）
4. Pi 上编译新快照、`ln -sfn <新SNAP> ~/dangerous/current`、
   **同步改 `~/.config/dangerous/server.env` 的 `DANGEROUS_VERSION`**、`systemctl --user restart dangerous`
5. `curl /healthz` 的 `version` 必须等于新版本号，才算升级验收通过

## 5. 回滚到前一版

```bash
ln -sfn ~/dangerous/releases/<上一版SNAP> ~/dangerous/current
# 同步把 server.env 的 DANGEROUS_VERSION 改回上一版
systemctl --user restart dangerous
curl -fsS http://127.0.0.1:8081/healthz   # version 应回到上一版
```

- 也可从本机直接同步上一版快照：`./deploy/sync-to-server.sh pi <目标目录> "$(cat releases/PREVIOUS)"`。
- 代码层：`git checkout <上一 tag>`；本机指针层：`./deploy/rollback.sh --switch`。
- **数据层**：`0001_init.sql` 是纯新增表且幂等，回退到不连库的 v0.1.x 也无副作用；回滚时**保留 DSN**，服务重启不会重复执行迁移。后续迁移必须向后兼容，见 `deploy/sql/README.md`。

## 6. 公网暴露面（2026-11-07 已打通，变更需 root 授权 + 评估暴露面）

- `nginx` 已从占位页切换为**反向代理**：`/etc/nginx/sites-available/dangerous`（本仓库对应 `deploy/config/nginx.pi-dev.conf`），仍只监听 `127.0.0.1:8080`。
  - `/api/` → 后端 `127.0.0.1:8081`（保留 URI，前端 `/api/v1/*` 直通后端）
  - `= /healthz`、`= /readyz` → 后端探针
  - `/` → 前端静态产物 `/home/lingofstyle/dangerous/current/web/dist`（`current` 软链，切软链即切前端）
  - 🔴 为让 nginx 的 `www-data` 读到 dist，`/home/lingofstyle` 已 `chmod 711`（仅加 `o+x`，不可列目录）；换服务器重做时勿忘此步。
- 公网入口：由部署机 `deploy/deploy-origin.sh` 统一设定（同步 `DANGEROUS_API_BASE` 与 `DANGEROUS_VAPID_SUBJECT`）；前端跟随 `location.origin`，源码与快照不写死域名。
  - **HTTP Basic 已于 2026-11-07 移除**（隧道 `auth:` 字段删除，备份 `cpolar.yml.bak-20261107-remove-basic`），公网直达登录/注册页；准入改由「管理员审批」承担。
  - 内网主机自访问该公网域名会因 NAT hairpin 返回 000，属正常，不代表公网不通。
- PostgreSQL 17 只监听 `127.0.0.1:5432` / `[::1]:5432`，**不穿透、不对外**。
- 后端只监听 `127.0.0.1:8081`，**绝不要**直接把 8081 或 5432 穿透到公网。

## 7. 开机自启与断电恢复（2026-11-08 加固）

目标：拔电再来电，不用任何人登录，聊天软件自己跑起来。

### 7.1 关键坑：这是 user 单元，不是系统单元

Pi 上跑的是 `~/.config/systemd/user/dangerous.service`（用户级）。用户级 systemd 默认**只在有登录会话时存在** —— 一旦断电重启停在图形登录页，`lingofstyle` 没有会话，用户级 systemd 根本不会启动，那么 `systemctl --user enable dangerous` 就是摆设。

之前之所以「看起来能自启」，是因为 lightdm 在 `tty1` 上留着一个 `lingofstyle` 的会话（`loginctl list-sessions` 能看到 `seat0`），恰好把用户级 systemd 拉起来了。**这是巧合，不是配置。**

必须开用户常驻（一次性，标记落在 `/var/lib/systemd/linger/`，掉电不丢）：

```bash
loginctl enable-linger lingofstyle
loginctl show-user lingofstyle -p Linger     # 期望 Linger=yes
ls -l /var/lib/systemd/linger/               # 期望有以用户名命名的空文件
```

### 7.2 单元加固

`Restart=on-failure` → `Restart=always`（进程被信号收尾也要拉起来），并在 `[Unit]` 段加 `StartLimitIntervalSec=0`：默认 10 秒内失败 5 次就判 `start-limit-hit` 永久放弃，而断电后 PostgreSQL 要做崩溃恢复，几十秒内 `store.Open` 连不上会 `os.Exit(1)`，会被误判成起不来。放宽后由 systemd 每 5 秒重试，直到数据库就绪。

改完 `systemctl --user daemon-reload`。备份：`~/.config/systemd/user/dangerous.service.bak-20261108`。

### 7.3 依赖组件状态（已确认 `enabled`）

| 组件 | 单元 | 作用 |
|---|---|---|
| PostgreSQL 17 | `postgresql.service` | 数据库，仅回环 5432 |
| nginx | `nginx.service` | 127.0.0.1:8080 反代 |
| cpolar | `cpolar.service` | 公网隧道（域名由部署配置决定） |
| 后端 | `dangerous.service`（user） | 127.0.0.1:8081 |

⚠️ `cpolar.service` 是 `After=network.target`（不是 `network-online.target`），而本机只有 wlan0（Wi-Fi DHCP），断电后 Wi-Fi 关联要十几秒 —— cpolar 有可能在没网时就启动。它是常驻 daemon，通常自己重连，实测能恢复；若某次公网打不开而本机正常，先查 `systemctl status cpolar`。

### 7.4 验证方法

一键自检（不需要 root，任何一项 ✗ 退出码非 0）：

```bash
bash ~/dangerous/check-autostart.sh
```

脚本会核对 linger、四个服务的 enabled/active、后端是否在开机后 300 秒内自己启动（超出说明是被人手动拉起来的）、本机与公网探针，并附带本次开机的后端日志。脚本源码在 `deploy/check-autostart.sh`。

手动核对：

```bash
# 断电/reboot 后（不要登录桌面，直接 SSH 进来查）
systemctl --user is-active dangerous      # active
systemctl is-active postgresql nginx cpolar
curl -s http://127.0.0.1:8081/api/healthz  # database=up
curl -s "$(head -1 ~/.config/dangerous/deploy-origin)/api/healthz"
journalctl -t dangerous -b --no-pager | tail -20
```

🔴 查日志要用 `journalctl -t dangerous`（靠 unit 里的 `SyslogIdentifier`），**不要**用 `journalctl --user -u dangerous` —— 用户单元设了 `StandardOutput=journal`，日志实际落在系统 journal 里，前者会报 `No journal files were found`。

  这条坑 2026-11-16 又踩了一次（v0.57.0 部署时据此误判「n0 日志完全不可见」，
  实际当时已有 29425 行）。看到 `No journal files were found` 时，先分清它说的是
  「**没有 user-<uid>.journal 这个文件**」还是「**没有日志**」—— 这是两件事。

### 7.4.1 n0 的日志改成落盘（2026-11-16）

树莓派的 journald 是 `Storage=volatile`（Pi OS 的
`/usr/lib/systemd/journald.conf.d/40-rpi-volatile-storage.conf`），日志只在
`/run/log/journal`（tmpfs），**一次断电就全没了**。改成 persistent **不可行** ——
有 root 之后实测过：`Storage=persistent` 能被解析（写成 `bogus-value` 会报
`Failed to parse`，写 `persistent` 不报错），但 journald 启动时 strace 显示它
**只 `newfstatat("/run/log/journal")`、从不碰 `/var/log/journal`**，
`/var/log/journal/<machine-id>/` 始终为空，日志照旧落 /run。
（`systemd-analyze cat-config` 显示最后应用的是 `Storage=persistent` —— 配置层
没问题，是这一版 systemd 的行为，成因未定。）

所以 n0 的 user unit 改用落盘，**不经 journald**：

```ini
StandardOutput=append:/home/lingofstyle/.local/share/dangerous/logs/server.log
StandardError=inherit
```

- 路径放在 `~/.local/share/dangerous/logs/`，**不要**用 `~/dangerous/logs/` ——
  后者是软链，切换 release 时会跟着指到新版本目录，日志会被打散进各版本快照。
- `append:` 以 `O_APPEND` 打开，所以 logrotate 的 `copytruncate` 不会留空洞，
  也不需要重启服务（重启会断 WebSocket）。规则在 `/etc/logrotate.d/dangerous`
  （daily / rotate 14 / maxsize 50M / copytruncate / su lingofstyle）。
- **实测**：`logrotate -f` 轮转后 `server.log.1` 归档 1577B、`server.log` 归零，
  紧接着重启服务，新日志写进 `server.log` 而不是 `.1`，`.1` 稳定在 1577B。
- 代价：`journalctl` 的 `--since` / `-p` / `-b` / `--vacuum-size` 在这台机器上
  对 dangerous 不再可用。n1（阿里云）的 journald 正常持久化（4191 行、最早
  11-10，跨重启保留），**不要**把 append 抄到 n1。

日常查 n0：

```bash
tail -n 200 ~/.local/share/dangerous/logs/server.log     # 不需要 sudo
tail -f ~/.local/share/dangerous/logs/server.log
```

### 7.5 换服务器时

- 用**系统单元**（`deploy/config/dangerous.service.example`）就**不需要 linger**，且能 `After=postgresql.service` 正确排依赖，比 user 单元更省心；模板里已同步加上 `Restart=always` + `StartLimitIntervalSec=0`。
- 仍用 user 单元时，`enable-linger` 是**必做项**，漏了就只有「有人登录才跑」。

### 7.6 硬件层面

根分区是 SD 卡（`/dev/mmcblk0p2` ext4）。频繁硬断电有坏卡与文件系统损坏风险，journald 已写 `/var/log/journal`（占 22MB），长期建议加 UPS 或限制 `SystemMaxUse`，避免写满导致服务起不来。

## 8. 探针

| 路径 | 语义 | DB 故障时 |
|---|---|---|
| `GET /healthz`、`/api/healthz` | 存活 | 200，`status=degraded`、`database=down` |
| `GET /readyz`、`/api/readyz` | 就绪 | **503**，供流量摘挂 |
| `healthz` 的 `database` | `up` / `down` / `disabled`（未配 DSN） | — |

## 9. 运维：复活已放弃回源的图片（v0.57.0）

判死之后（源端 404 当场放弃，或连续不可达满 7 天），那一行会被候选谓词排除，
不再尝试。**「放弃」是可撤销的**，但入口只有这个脚本 —— 不要手敲 SQL：
漏清一列（尤其是 `fetch_first_failed_at`）会让下一轮失败立刻按「首次失败在 8 天前」
再判死一次，现象是「复活没生效」，而库里每一列都有值。

```bash
# 只看计数，什么都不改
~/dangerous/tools/revive-blob-fetch.sh --stats

# 列出已放弃的行（含放弃原因、剩余 TTL、state）。永不写库。
~/dangerous/tools/revive-blob-fetch.sh --list

# 复活指定几条（仍是预览），确认后加 --apply
~/dangerous/tools/revive-blob-fetch.sh blob_xxx blob_yyy
~/dangerous/tools/revive-blob-fetch.sh blob_xxx blob_yyy --apply

# 批量：默认只取最早的 20 条，--max 上限 200
~/dangerous/tools/revive-blob-fetch.sh --all --apply
```

**默认 dry-run，`--apply` 才落库。** 这是刻意的：查一下不该顺手改数据，
尤其这个动作会把图重新塞回队头。

**自动跳过两类行**：`purged_at` 非空（字节已被 TTL 清理）与 `expires_at <= now()`
（源端也过期了）。7 天判死窗口总是先于 30 天 TTL，所以「能复活」和「还值得复活」
是同一个小窗口；复活一条注定被清的行，只会让候选谓词再排除一次。脚本**不提供**
`--include-expired`。

复活后会发生什么：下一轮复制循环（30 秒）重新拉；拉到了就落盘、`stored_sha256`
写回；**源端仍是 404 会当场再判死** —— 那是预期，不是失败，别再反复复活。

### 两端路径

| 节点 | 脚本位置 | DSN 自动来自 |
|---|---|---|
| n0 树莓派 | `~/dangerous/tools/revive-blob-fetch.sh` | `~/.config/dangerous/server.env` |
| n1 阿里云 | `/opt/dangerous/tools/revive-blob-fetch.sh` | `/etc/dangerous/server.env` |

正本是仓库的 `deploy/revive-blob-fetch.sh`。`tools/` 里那份是给「还没发版」用的
运维副本（脚本只依赖 bash + psql，生命周期独立于服务版本）；改了仓库那份之后
记得 `scp` 覆盖一次。输出里的 DSN 一律脱敏成 `user:***@host/db`。
