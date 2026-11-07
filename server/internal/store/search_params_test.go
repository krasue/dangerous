// 邀请候选搜索的参数编号回归（v0.9.1）。
//
// 真实事故：SQL 从 $2 写起、$1 从未出现，pgx 把 6 个参数整串发过去，
// PostgreSQL 报 "could not determine data type of parameter $1"，
// 接口对所有非空关键词都回 500（空输入走的是另一条分支，所以没暴露）。
// 这类错误编译器看不见、单测也碰不到 DB，只能对源码做「参数必须连续」的静态断言。
package store

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var sqlPlaceholderRe = regexp.MustCompile(`\$(\d+)`)

// assertContiguousPlaceholders 断言 SQL 里的 $1..$N 连续且 N 等于实际传入的参数个数。
func assertContiguousPlaceholders(t *testing.T, name, sql string, argCount int) {
	t.Helper()
	seen := map[int]bool{}
	for _, m := range sqlPlaceholderRe.FindAllStringSubmatch(sql, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatalf("%s: 无法解析占位符 %q", name, m[0])
		}
		seen[n] = true
	}
	if len(seen) == 0 {
		t.Fatalf("%s: 没有任何占位符", name)
	}
	idxs := make([]int, 0, len(seen))
	for n := range seen {
		idxs = append(idxs, n)
	}
	sort.Ints(idxs)
	for want := 1; want <= idxs[len(idxs)-1]; want++ {
		if !seen[want] {
			t.Fatalf("%s: 缺少占位符 $%d（已用 %v）。PostgreSQL 无法推断未出现参数的类型，运行时必 500",
				name, want, idxs)
		}
	}
	if idxs[len(idxs)-1] != argCount {
		t.Fatalf("%s: 最大占位符 $%d 与传入参数个数 %d 不一致", name, idxs[len(idxs)-1], argCount)
	}
}

func TestSearchInviteCandidatesPlaceholders(t *testing.T) {
	src := mustReadSource(t, "search.go")
	start := strings.Index(src, "func (s *Store) SearchInviteCandidates")
	if start < 0 {
		t.Fatal("找不到 SearchInviteCandidates")
	}
	end := strings.Index(src[start:], "// scanInviteCandidates")
	if end < 0 {
		t.Fatal("找不到 scanInviteCandidates 边界")
	}
	body := src[start : start+end]

	// 两条查询：好友列表（$1 viewerID / $2 limit）与关键词搜索（5 个参数）。
	blocks := strings.Split(body, "s.pool.Query(ctx, `")
	if len(blocks) != 3 {
		t.Fatalf("预期两条 SQL，实际解析到 %d 条", len(blocks)-1)
	}
	argCounts := []int{2, 5}
	for i, blk := range blocks[1:] {
		sqlText := blk[:strings.Index(blk, "`")]
		assertContiguousPlaceholders(t, "SearchInviteCandidates", sqlText, argCounts[i])
	}
}
