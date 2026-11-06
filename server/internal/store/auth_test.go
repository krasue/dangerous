package store

import (
	"strings"
	"testing"
)

// TestAccountColumnsAliased 校验带别名的列清单与原始列清单列数一致、
// 顺序一致、每列都带别名前缀。防止将来改动 accountColumns 时两处失同步，
// 或漏加前缀再次触发 JOIN 的「列引用歧义」。
func TestAccountColumnsAliased(t *testing.T) {
	raw := strings.Fields(accountColumns)
	aliased := accountColumnsAliased("a")
	parts := strings.Split(aliased, ", ")
	if len(parts) != len(raw) {
		t.Fatalf("列数不一致：raw=%d aliased=%d\nraw=%q\naliased=%q", len(raw), len(parts), raw, parts)
	}
	for i, p := range parts {
		if !strings.HasPrefix(p, "a.") {
			t.Fatalf("第 %d 列 %q 缺少别名前缀", i, p)
		}
		col := strings.TrimPrefix(p, "a.")
		want := strings.TrimSuffix(raw[i], ",")
		if col != want {
			t.Fatalf("第 %d 列顺序不一致：aliased=%q raw=%q", i, col, want)
		}
	}
}
