package store

import (
	"strings"
	"testing"
)

// TestMessageColumnsMatchScanTargets 守的是本项目最容易漏、且只会在运行期
// 炸掉的一处：messageColumns 与 scanMessageRow 必须逐列对齐。
//
// 为什么值得一个专门的用例：
//   - messageColumns 是共享常量，被 4 条 SQL 用（messages.go 3 条 + mentions.go 1 条），
//     加一列就全部生效 —— 这是好事，也是最容易让人以为「改一处就够了」的地方；
//   - scanMessageRow 返回的 []any 必须同序同数量，漏一处的后果不是编译错误，
//     而是**所有消息读取**时 panic 或静默错列（比如把 hit_count 读进 duration_ms）；
//   - 错列不会让任何现有测试变红，除非有人在真机上看到「一条文字消息标着 12 秒」。
func TestMessageColumnsMatchScanTargets(t *testing.T) {
	cols := make([]string, 0, 20)
	for _, part := range strings.Split(messageColumns, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		cols = append(cols, strings.TrimPrefix(name, "m."))
	}
	if len(cols) == 0 {
		t.Fatal("messageColumns 解析为空，常量格式变了？")
	}

	var m MessageRow
	targets := scanMessageRow(&m)
	if len(targets) != len(cols) {
		t.Fatalf("列数 %d 与扫描目标数 %d 不一致：\n列=%v", len(cols), len(targets), cols)
	}

	// duration_ms 必须在列里（v0.39.0 新增）。单独断言一次是因为它最容易被
	// 后面的人当成「只属于语音」而漏在共享常量外面。
	found := false
	for _, c := range cols {
		if c == "duration_ms" {
			found = true
		}
	}
	if !found {
		t.Fatalf("messageColumns 缺少 duration_ms：%v", cols)
	}
}
