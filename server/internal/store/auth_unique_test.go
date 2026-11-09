package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestMapUniqueErrKnowsRealmIndex 锁定「重名注册 → 用户名已被占用」的映射。
//
// 🔴 这个测试存在的理由：0021 把唯一索引从 accounts_username_norm_uq 改名为
// accounts_realm_username_uq，而错误映射是按**约束名字符串**匹配的。
// 漏改不会编译失败、不会单测失败（除非有这一测），只会在线上表现成
// 「注册重名返回 500 服务器错误」—— 用户以为系统坏了，运维在日志里
// 只看到 "duplicate key"，很难一眼看出是约束改名导致。
func TestMapUniqueErrKnowsRealmIndex(t *testing.T) {
	cases := []struct {
		constraint string
		want       error
	}{
		{"accounts_realm_username_uq", ErrUsernameTaken}, // 0021 之后的新名字
		{"accounts_username_norm_uq", ErrUsernameTaken},  // 0021 之前的旧名字（兼容未迁移库）
		{"accounts_phone_hash_uq", ErrPhoneTaken},        // 0009 已删，兼容旧库
	}
	for _, c := range cases {
		err := mapUniqueErr(&pgconn.PgError{Code: "23505", ConstraintName: c.constraint})
		if !errors.Is(err, c.want) {
			t.Fatalf("约束 %q 映射为 %v，期望 %v", c.constraint, err, c.want)
		}
	}
}

// TestMapUniqueErrPassesThroughOthers 不认识的冲突原样返回，
// 绝不能因为「看起来像唯一冲突」就谎报成用户名占用。
func TestMapUniqueErrPassesThroughOthers(t *testing.T) {
	other := &pgconn.PgError{Code: "23505", ConstraintName: "some_other_uq"}
	if got := mapUniqueErr(other); !errors.Is(got, other) {
		t.Fatalf("未知唯一冲突被改写了：%v", got)
	}
	// 非 23505 的数据库错误同样原样返回。
	notUnique := &pgconn.PgError{Code: "23503", ConstraintName: "accounts_username_norm_uq"}
	if got := mapUniqueErr(notUnique); errors.Is(got, ErrUsernameTaken) {
		t.Fatal("非 23505 的错误被映射成了用户名占用")
	}
	if got := mapUniqueErr(errors.New("boom")); got == nil || got.Error() != "boom" {
		t.Fatalf("普通错误被吞掉了：%v", got)
	}
}

// TestAccountByNormPrefersLiveRows 静态守卫：按用户名查账号必须「活着 > 本域 > id」。
//
// 🔴 迁移 0028 把用户名唯一性收敛到 deleted_at IS NULL 之后，库里会真的出现
// 同名两行（一行注销、一行新注册）。此时若仍按 (home_realm=$2) DESC, id 定序，
// 墓碑的 id 通常更小 → 选中墓碑 → 用户「刚注册完却提示用户名或密码错误」，
// 而管理员按用户名重置密码会改到那条墓碑上（重置看起来成功，实际无人可用）。
//
// 这条路径只有真库 + 同名数据才暴露，单测测不到行为，只能盯语句顺序。
// 顺序错了不会编译失败、也不会让任何现有测试变红。
func TestAccountByNormPrefersLiveRows(t *testing.T) {
	if !strings.Contains(getAccountByNormSQL, "(deleted_at IS NULL) DESC") {
		t.Fatalf("🔴 getAccountByNorm 的第一排序键不是「未删除」：同名共存时会选中墓碑")
	}
	liveIdx := strings.Index(getAccountByNormSQL, "(deleted_at IS NULL) DESC")
	realmIdx := strings.Index(getAccountByNormSQL, "(home_realm = $2) DESC")
	if realmIdx < 0 {
		t.Fatalf("找不到本域优先排序，语句结构变了，守卫需要同步更新")
	}
	if liveIdx > realmIdx {
		t.Fatalf("🔴 「未删除」必须排在本域优先之前：否则跨域时会先取到墓碑")
	}
	if !strings.Contains(getAccountByNormSQL, "username_norm = $1") {
		t.Fatalf("查名条件不见了")
	}
}
