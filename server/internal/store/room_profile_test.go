// 聊天群资料 / 容量回归用例（v0.9.0）。
//
// 这批改动的风险点不在算法，而在「三处必须一致」：DB 约束、store 默认值、接口传参。
// 任何一处仍写死 200，用户建群就会看到 200 人上限，且要到真机上才发现。
package store

import (
	"io/fs"
	"os"
	"strings"
	"testing"
)

// mustReadSource 读同包下的 .go 源文件（静态契约断言用）。
func mustReadSource(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", name, err)
	}
	return string(data)
}

// 新建群的默认容量必须是 2000（用户 2026-11-07 明确要求）。
func TestDefaultMaxMembersIs2000(t *testing.T) {
	if defaultMaxMembers != 2000 {
		t.Fatalf("defaultMaxMembers = %d，期望 2000", defaultMaxMembers)
	}
}

// 迁移 0007 必须同时做三件事：放开容量上限、加群资料列、建群头像表。
// 少任何一件，服务起来后要么建群 500，要么群头像无处可存。
func TestMigration0007Shape(t *testing.T) {
	data, err := fs.ReadFile(migrationFiles, "migrations/0007_room_profile.sql")
	if err != nil {
		t.Fatalf("读取迁移 0007 失败: %v", err)
	}
	sql := string(data)
	for _, want := range []string{
		"DROP CONSTRAINT IF EXISTS rooms_max_members_check",
		"BETWEEN 2 AND 2000",
		"SET DEFAULT 2000",
		"ADD COLUMN IF NOT EXISTS avatar_object",
		"ADD COLUMN IF NOT EXISTS description",
		"CREATE TABLE IF NOT EXISTS room_avatars",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("迁移 0007 缺少 %q", want)
		}
	}
	// 迁移必须可重复执行：不加 IF NOT EXISTS 的 ADD COLUMN 会在第二次启动时炸。
	if strings.Contains(sql, "ADD COLUMN avatar_object") {
		t.Fatal("ADD COLUMN 必须带 IF NOT EXISTS，否则重启即失败")
	}
}

// 群查询必须把新增两列一起读出来：少扫一列 = 运行时 scan 错位（500），
// 多扫一列 = 直接编译/运行报错。三条查询（Create/Get/List）都要覆盖。
func TestRoomQueriesSelectNewColumns(t *testing.T) {
	src := mustReadSource(t, "rooms.go")
	for _, fn := range []string{"INSERT INTO rooms", "FROM rooms r WHERE r.id = $1", "JOIN room_members me"} {
		idx := strings.Index(src, fn)
		if idx < 0 {
			t.Fatalf("找不到查询片段 %q", fn)
		}
		// 列清单可能在锚点之前（SELECT ... FROM），也可能在之后（INSERT ... RETURNING），
		// 所以前后各取一窗，避免跨函数误判。
		start := idx - 500
		if start < 0 {
			start = 0
		}
		end := idx + 400
		if end > len(src) {
			end = len(src)
		}
		chunk := src[start:end]
		if !strings.Contains(chunk, "avatar_object") || !strings.Contains(chunk, "description") {
			t.Fatalf("查询 %q 没有取 avatar_object / description", fn)
		}
	}
}
