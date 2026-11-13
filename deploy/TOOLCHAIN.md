# 工具链版本登记

> 本文件随每个 release 快照分发。部署到其他服务器时**以锁文件为准**，不依赖开发机的全局工具版本。

| 组件 | v1.2 方案基线 | 本机 Mac（权威源码） | 树莓派（开发/部署机） |
|---|---|---|---|
| 系统 | — | macOS arm64 | Debian 13 trixie aarch64 |
| Go | 1.26.10 | **1.27.3** `darwin/arm64` | **1.27.3** `linux/arm64` |
| Node.js | — | 22.22.2 | **22.22.2**（npmmirror 二进制） |
| npm | — | 10.9.7 | **10.9.7** |
| Git | — | 2.50.1 | 2.47.3 |
| PostgreSQL | 17 | 未安装 | **17.11**（南京大学 trixie 源）已装并接入，`listen_addresses=localhost` |
| rsync | — | openrsync 29 | 3.5.0 |

- Mac：`~/.local/go`，PATH 写入 `~/.zshrc`，另有 `~/.local/bin/{go,gofmt}` 软链。
- Pi：`~/.local/go`、`~/.local/node` → `~/.local/node-v22.22.2-linux-arm64`，PATH 由 `~/.profile` 提供（原有 `$HOME/.local/bin` 规则已存在）。
- `server/go.mod` 声明 `go 1.26` 为最低要求，1.27 可编译。
- PostgreSQL 17 的 `listen_addresses` 保持 `localhost`，5432 **绝对禁止内网穿透**；DSN 由环境变量注入。
- Pi 上 v0.2.x 已用 `go build -mod=vendor` 离线编译成功（15M 二进制）并以 `systemd --user` 运行；v0.2.2 起接入 PostgreSQL 17，`/healthz` 的 `database=up`；v0.3.0 起 `0002_auth.sql` 落表（`sessions`/`sensitive_words`/`admin_audit`）。完整步骤见 `deploy/PI-DEV.md`。

## 依赖锁（快照自包含）

| 锁文件 | 作用 |
|---|---|
| `server/go.sum` | pgx/v5 v5.12.0、x/crypto、x/text 及传递依赖的校验和 |
| `server/vendor/modules.txt` + `server/vendor/` | 目标机 `go build -mod=vendor` **无需外网** |
| `web/package-lock.json` | 前端 `npm ci` 离线复现 |

`node_modules/`、`web/dist/`、`server/bin/` 不入库，目标机自行生成。

## 已验证的构建命令（v0.7.0）

```bash
# 后端（Go 1.26+）
cd server
go build -mod=vendor ./...
go test ./...
go vet ./...
go build -mod=vendor -o ../bin/dangerous-server ./cmd/dangerous-server

# 前端（Node 22+）
cd web
npm ci
npm run typecheck
npm run build
```

- 国内拉 Go 模块可用 `GOPROXY=https://goproxy.cn,direct`；**发布快照后不需要**（vendor 已在）。
- Node 二进制国内源：`https://npmmirror.com/mirrors/node/v22.22.2/`。

## 运行与探针

```bash
# 无数据库模式（未设 DANGEROUS_DB_DSN）
DANGEROUS_VERSION=v0.7.0 ./bin/dangerous-server
curl -s http://127.0.0.1:8081/healthz      # status=ok, database=disabled
curl -s http://127.0.0.1:8081/readyz       # 200

# 有数据库模式：DSN 从部署机的 600 权限 env 文件注入
# /healthz  → 200，database=up / down（down 时 status=degraded）
# /readyz   → database=down 时 503，供流量摘挂
```

## 真库用例（默认 SKIP，手动触发）

`go test ./...` 全绿**不包含**这几条：没有 `DANGEROUS_TEST_DATABASE_URL` 时整组 SKIP。
必须单独跑，因为它们的判据不是 Go 分支，而是 PostgreSQL 对
`INSERT … ON CONFLICT DO NOTHING RETURNING version` 的**并发语义** ——
单测里的假存储只是复刻「我以为的语义」。

```bash
# 1) 建一个**独立**测试库（不要用 dangerous；跑完 drop）
createdb -h 127.0.0.1 -U <role> dangerous_test

# 2) 跑（迁移由用例自己执行：openRecallTestStore 会调 st.Migrate）
cd server
DANGEROUS_TEST_DATABASE_URL='postgres://<user>:<pass>@127.0.0.1:5432/dangerous_test?sslmode=disable' \
  go test ./internal/store/ \
  -run 'TestVersionAnnouncement|TestListPushSubscriptionPageIsKeysetPaged' -count=1 -v

# 3) 清理
dropdb -h 127.0.0.1 -U <role> dangerous_test
```

覆盖：`TestVersionAnnouncementClaimIsAtomic`（8 个 goroutine 同一版本，只有一个赢）、
`TestVersionAnnouncementRecordsRecipients`、`TestListPushSubscriptionPageIsKeysetPaged`。

三条注意事项：

- **不要改成默认跑。** 默认跑会让没装 PG 的机器全红，而红的原因与代码无关。
  目标是「想跑的人知道怎么跑」，不是「所有人都被迫跑」。
- DSN 只从部署机 600 权限的 env 文件取：`set -a; . /etc/dangerous/server.env; set +a`。
  **不要写进仓库、日志或会话回显。**
- 跑完确认生产库没被动过：
  `psql "$DSN" -tAc "select count(*) from version_announcements"`。

## 踩坑登记

- **`grep` 的 BRE 交替（`\|`）不可假定可用**：某些环境（含 WorkBuddy 自带的 shim）
  对 `grep -c 'a\|b'` 返回 **0 个匹配且不报错**，`grep -cE 'a|b'` 才对。
  后果不是「报错」而是「看起来没有」—— 本轮据此误判过一次「脚本里没有位置参数」。
  写判据/自测一律用 `grep -E`（或 `-F` 单串），并保留一个正控（同一文件里
  grep 一个必定存在的串）来证明 pattern 本身没写坏。
- **zsh 没有 `PIPESTATUS`**：本机默认 shell 是 zsh，`${PIPESTATUS[0]}` 取到空串
  （zsh 用 `${pipestatus[1]}`）。自证输出里出现空退出码时，先怀疑这一条；
  稳妥写法是 `rc=$?`（在管道**之前**取，见 `pitfalls.md` 第 8 条）。
- **macOS bash 3.2**：heredoc 中变量紧跟中文标点（如 `$VERSION。`）会把多字节字节吞进变量名，触发 `unbound variable`。
  `deploy/make-release.sh` 内所有 heredoc 变量一律写 `${VAR}`。
  （全角括号同理：`echo "目录：$DIR（默认）"` 会让脚本第一行就 `DIR（: unbound variable`，
  实测于 `deploy/check-version.sh`；那一行现在写 `${DIR}`。）
- **TS strict**：异步闭包内会丢失 DOM 查询结果的空值收窄（TS18047），用返回非 null 类型的 `requireEl<T>()` 解决。
- **Pi sudo**：`sudo -n` 依赖 15 分钟时间戳缓存，过期后非交互会话会报 `a password is required`；装系统包需先在设备上刷新缓存或由用户提供一次性授权。口令只经 stdin 传给 `sudo -S -p ""`，不落到文件、日志或仓库。
- **`ss -lntp` 判断监听范围**：须取第 4 列 Local Address；直接 `grep 0.0.0.0` 会命中 Foreign Address 的 `0.0.0.0:*`，把「仅回环」误报成「全网卡监听」。
- **cpolar 隧道重连抖动**：重连瞬间无认证请求可能返回 `000`（连接失败），稍后复测恢复 `401` / 带认证 `200`；不是配置退化，判读前至少测三次。
- **`dangerous-server --help`**：入口不解析 flag，会直接启动服务并阻塞；冒烟只用 `curl /healthz`。
- **cpolar 固定域名**：`region` 必须与被保留区域一致（China VIP → `cn_vip`），`subdomain` 与 URL 一律纯小写，大写写法实测 404。
