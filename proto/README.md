# Protobuf 类型契约

v1.2 架构要求**前后端类型靠 Protobuf 共享**。本目录是唯一契约来源。

## 当前状态（v0.1.0）

只放 `api/v1/common.proto` 一个占位契约（`HealthResponse`）。
Go 与 TS 两侧暂时手写了同构的结构体/接口，**接入代码生成后必须删除手写定义**，避免双份真源。

## 后续接入约定（待实现，非本版本内容）

- Go 侧：`protoc` / `buf` 生成到 `server/gen/api/v1/`，`gen/` 是否入库在接入时决定（建议入库，保证快照自包含）。
- TS 侧：生成到 `web/src/gen/api/v1/`，或用 `ts-proto` 产出纯类型。
- 生成命令与工具版本必须写进 `deploy/make-release.sh` 的快照说明，确保任一 tag 可离线重建。

## 约束

- 字段编号一经发布**不得复用或改动**；只追加可空/可选字段（与 `ROLLBACK.md` 的数据层向后兼容原则一致）。
- 契约变更视为一次独立迭代，必须走 `VERSION` + `CHANGELOG` + tag + release 快照流程。
