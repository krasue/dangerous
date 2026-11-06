# 工具链版本登记

> 本文件随每个 release 快照分发。部署到其他服务器时**以锁文件为准**，不依赖开发机的全局工具版本。

| 组件 | v1.2 方案基线 | 本机 Mac 实测（2026-11-07） | 说明 |
|---|---|---|---|
| Go | 1.26.10 | **1.27.3** `darwin/arm64` | 用户级装于 `~/.local/go`，PATH 已写入 `~/.zshrc`；`server/go.mod` 声明 `go 1.26` 为最低要求，1.27 可编译 |
| Node.js | — | 22.22.2 | `web/package.json` 的 `engines: >=22` |
| npm | — | 10.9.7 | `engines: >=10`；目标机用 `npm ci` 复现 |
| TypeScript / Vite | — | 由 `web/package-lock.json` 锁定 | `npm run typecheck` / `npm run build` |
| Git | — | 2.50.1 | annotated tag + `git archive` 生成快照 |
| PostgreSQL | 17 | 本机未安装 | 部署机装 17；5432 绝对禁止内网穿透 |
| rsync | — | openrsync 29（Mac）/ 3.5.0（Pi） | 快照同步 |

## 已验证的构建命令（v0.1.2）

```bash
cd server && export PATH="$HOME/.local/go/bin:$PATH" && go build ./...
cd web    && npm ci && npm run typecheck && npm run build
```

- 后端目前只用标准库，**无 `go.sum`**；引入 `pgx/v5` 等依赖后必须提交 `go.sum`，否则快照不自包含。
- 前端 `package-lock.json` 已入库；`node_modules/` 与 `dist/` 不入库，目标机由 `npm ci` / `npm run build` 生成。
- 树莓派（部署开发机）当前仍无 Go / Node / PostgreSQL，正式部署前需按此表安装。

## 踩坑登记

- **macOS bash 3.2**：heredoc 中变量紧跟中文标点（如 `$VERSION。`）会把多字节字节吞进变量名，触发 `unbound variable`。
  `deploy/make-release.sh` 内所有 heredoc 变量一律写 `${VAR}`。
