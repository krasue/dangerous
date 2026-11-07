module github.com/qclaw/dangerous

go 1.26.0

// v0.2.0：pgx/v5 连接池 + 版本化迁移；go.sum 锁定版本，vendor/ 随快照离线编译。
// v0.8.0 T01：coder/websocket（WS 服务端）、disintegration/imaging（T02 图片管线）
// 已随 vendor/ 入库，保证 Pi 侧 git archive 快照可离线编译。

require (
	github.com/coder/websocket v1.8.15
	github.com/disintegration/imaging v1.6.2
	github.com/jackc/pgx/v5 v5.12.0
	golang.org/x/crypto v0.58.0
	golang.org/x/text v0.43.0
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	golang.org/x/image v0.0.0-20191009234506-e7c1f5e7dbb8 // indirect
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
)
