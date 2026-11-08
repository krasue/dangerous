// devices 表的迁移契约（v0.12.2）。
//
// 这里钉的是一个「两处必须一致」的坑：UpsertDevice 的 ON CONFLICT 目标
// 必须与唯一的索引列完全对应。历史上 0004 建了 device_key 全表唯一，
// 而 SQL 写的是 ON CONFLICT (account_id, device_key) —— 撞到前者时
// PostgreSQL 不会走 DO UPDATE，直接抛 23505。
package store

import (
	"io/fs"
	"strings"
	"testing"
)

// 迁移 0012 必须删掉全局唯一索引，且不能顺手删掉复合唯一索引。
func TestMigration0012DropsGlobalDeviceKeyIndex(t *testing.T) {
	data, err := fs.ReadFile(migrationFiles, "migrations/0012_device_key_per_account.sql")
	if err != nil {
		t.Fatalf("读取迁移 0012 失败: %v", err)
	}
	sql := string(data)
	if !strings.Contains(sql, "DROP INDEX IF EXISTS devices_key_uq") {
		t.Fatalf("迁移 0012 没有删除 devices_key_uq，换账号登录仍会被 23505 踢掉")
	}
	if strings.Contains(sql, "DROP INDEX IF EXISTS devices_account_key_uq") {
		t.Fatalf("迁移 0012 误删了 devices_account_key_uq —— 那是幂等性唯一的保证")
	}
}

// UpsertDevice 的冲突目标必须与复合唯一索引一致。
func TestUpsertDeviceConflictTarget(t *testing.T) {
	src := mustReadSource(t, "devices.go")
	if !strings.Contains(src, "ON CONFLICT (account_id, device_key) DO UPDATE") {
		t.Fatalf("UpsertDevice 的 ON CONFLICT 目标变了，必须与 devices_account_key_uq 一致")
	}
}
