package store

import (
	"errors"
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
