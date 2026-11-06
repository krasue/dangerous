# 数据库迁移（PostgreSQL 17）

v1.2 指定 **PostgreSQL 17**，禁用 SQLite。

## 🔴 单一来源：迁移 SQL 在后端仓库里

自 v0.2.0 起，迁移文件的**唯一权威位置**是：

```
server/internal/store/migrations/0001_init.sql
```

由 `//go:embed` 编译进二进制，`store.Migrate()` 在服务启动时按文件名顺序执行，
DDL 与 `schema_migrations` 版本记录在同一事务提交，可重复执行（幂等）。
本目录**不再存放 SQL 副本**，只保留这份说明，避免两处定义漂移。

`deploy/make-release.sh` 会把最新迁移文件名写进每个快照的 `MANIFEST.json`
（`latest_migration` 字段），`verify-release.sh` 强制检查迁移文件确实在快照里。

## 命名与顺序

```
0001_init.sql
0002_friend_relation.sql
0003_...
```

- 四位序号、只增不改；**已发布的迁移文件永远不编辑**，修正一律写新文件。
- 新增迁移后必须重新 `go build`（embed 内容变了）并发布新版本快照。

## 🔴 向后兼容铁律（与 `ROLLBACK.md` 数据层一致）

代码可以瞬间回滚，**数据不能**。因此：

- 只允许加表、加可空列、加索引这类**向后兼容**的变更。
- 禁止在单次迭代里「删列 / 改类型 / 改约束」——这类操作会让上一版代码无法运行，等于丧失回滚能力。
- 破坏性变更必须拆成两次发布：先发兼容版（新旧字段并存）→ 观察 → 再发清理版，中间保留可回滚点。
- 每次迁移前在目标机做一次逻辑备份（`pg_dump`），备份文件**不进 Git、不进快照**。

## 连接配置

DSN 由 `DANGEROUS_DB_DSN` 环境变量注入，模板见 `deploy/config/server.env.example`。
未配置时服务以无数据库模式启动（`/healthz` 的 `database=disabled`）。
开发机上 PostgreSQL 5432 **绝对禁止内网穿透**，只在回环/局域网可达。
