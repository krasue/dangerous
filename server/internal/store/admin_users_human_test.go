// v0.19.2 B-2 回归：管理端「用户管理」列表只显示真人。
//
// 为什么用源码级断言而不是跑 SQL：store.Store.pool 是具体的 *pgxpool.Pool，
// 没有可注入的查询接口，纯内存测试无法捕捉 SQL 形状。这里改用与 QA 同款的
// 「读源文件 + 断言子句」手法，重点是锁住三件事：
//  1. 公共 clause 的前缀必须是 a.account_kind = 'human'（不是 TRUE）；
//  2. count(*) 与明细分页必须共用同一个 clause（不能一个过滤一个不过滤，
//     否则 total 与列表条数会不一致）；
//  3. 既有的 q / status / role / deleted / muted 筛选一个都不能丢。
package store

import (
	"os"
	"strings"
	"testing"
)

// adminFuncBody 截取以 signature 开头的函数体（到下一行顶部 func 为止）。
func adminFuncBody(t *testing.T, src, signature string) string {
	t.Helper()
	idx := strings.Index(src, signature)
	if idx < 0 {
		t.Fatalf("admin_ext.go 未找到 %s", signature)
	}
	rest := src[idx:]
	if end := strings.Index(rest[1:], "\nfunc "); end >= 0 {
		return rest[:end+1]
	}
	return rest
}

func readAdminExt(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("admin_ext.go")
	if err != nil {
		t.Fatalf("读取 admin_ext.go 失败: %v", err)
	}
	return string(raw)
}

// TestListAdminUsersOnlyHumans 是 B-2 的核心断言。
func TestListAdminUsersOnlyHumans(t *testing.T) {
	src := readAdminExt(t)
	body := adminFuncBody(t, src, "func (s *Store) ListAdminUsers(")

	// ① 公共 clause 的首条必须是「真人」。写成精确匹配，防止有人改成
	//    注释里的 a.account_kind 或另起一个 where 列表。
	if !strings.Contains(body, `where := []string{"a.account_kind = 'human'"}`) {
		t.Fatalf("ListAdminUsers 的 where 首条必须是 a.account_kind = 'human'：\n%s", body)
	}
	// ② 不允许残留 []string{"TRUE"}（那等于「不过滤」，机器人会混进用户列表）。
	if strings.Contains(body, `[]string{"TRUE"}`) {
		t.Error("ListAdminUsers 仍以 TRUE 起头，机器人会出现在用户管理列表里")
	}
	// ③ 只能有一个 where 列表：多一个就意味着 count 与明细可能各用一套条件。
	if n := strings.Count(body, "where := "); n != 1 {
		t.Errorf("ListAdminUsers 应只有 1 个 where 列表，实际 %d 个（total 与列表会走偏）", n)
	}
	// ④ count(*) 与明细分页必须都拼同一个 clause。
	if n := strings.Count(body, "clause := strings.Join(where"); n != 1 {
		t.Errorf("clause 只应由 where 拼一次，实际 %d 次", n)
	}
	if n := strings.Count(body, "+clause"); n != 2 {
		t.Errorf("count(*) 与明细查询应各引用一次 clause（共 2 次），实际 %d 次", n)
	}
	if !strings.Contains(body, "SELECT count(*) FROM accounts a WHERE `+clause") {
		t.Error("count(*) 没有走公共 clause，total 会与列表不一致")
	}
	if !strings.Contains(body, "FROM accounts a WHERE `+clause+`") {
		t.Error("明细分页没有走公共 clause")
	}
}

// TestListAdminUsersKeepsAllFilters：既有筛选行为不得因为加了真人条件而丢失。
func TestListAdminUsersKeepsAllFilters(t *testing.T) {
	body := adminFuncBody(t, readAdminExt(t), "func (s *Store) ListAdminUsers(")

	wants := []struct{ name, snippet string }{
		{"q 模糊匹配", "(username ILIKE $"},
		{"status 筛选", "a.account_status = $"},
		{"role 筛选", "a.role = $"},
		{"deleted=true", "a.deleted_at IS NOT NULL"},
		{"deleted=false", "a.deleted_at IS NULL"},
		{"muted=true", "EXISTS (SELECT 1 FROM mutes mu"},
		{"muted=false", "NOT EXISTS (SELECT 1 FROM mutes mu"},
		{"分页", "LIMIT $`+itoa(len(args)-1)+` OFFSET $`+itoa(len(args))"},
	}
	for _, w := range wants {
		if !strings.Contains(body, w.snippet) {
			t.Errorf("筛选 %s 丢失（找不到 %q）", w.name, w.snippet)
		}
	}
	// 新增的真人条件必须与既有条件同风格（带 a. 前缀），否则拼进 clause 会歧义。
	if !strings.Contains(body, `"a.account_kind = 'human'"`) {
		t.Error("真人条件必须写成 a.account_kind = 'human'（带表别名前缀）")
	}
}

// TestListAuditStillUnfiltered 是防「顺手改过头」的回归：同一个文件里
// 审计日志列表也有 where := []string{"TRUE"}，它**不该**被 B-2 波及。
func TestListAuditStillUnfiltered(t *testing.T) {
	body := adminFuncBody(t, readAdminExt(t), "func (s *Store) ListAudit(")
	if !strings.Contains(body, `where := []string{"TRUE"}`) {
		t.Error("ListAudit 不应被 B-2 影响（审计日志仍不按账号类型过滤）")
	}
	if strings.Contains(body, "account_kind = 'human'") {
		t.Error("ListAudit 出现了 account_kind 过滤：B-2 只针对 ListAdminUsers")
	}
}
