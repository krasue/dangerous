package fedsync

// 好友事件「对端账号还没同步过来」必须可重试，但也必须有上限（v0.49.2）。
//
// 真跑现场（n0，机器人 472 × 人类 A）：
//
//	accept 事件走 outbox（秒级）→ 到达 n0 时 A 的账号还没复制过来（分钟级）
//	→ ConfirmRemoteFriendAccept 按契约返回 false,nil
//	→ 事件被标 done、永不重试
//	→ 之后 friendships 复制那一行又因归属守卫补不上反方向
//	→ 机器人侧在 n0 上永远看不到这个好友
//
// 修法是在接收端把「材料没到」回成 503（可重试），让它等账号落库后自己成功。
// 但「可重试」不能等于「永远重试」：账号真的不存在时，那条事件会一直挂在
// 队列里，运维面板上的积压就再也归不了零 —— 这正是本包反复强调的形状。

import (
	"net/http"
	"testing"

	"github.com/qclaw/dangerous/internal/federation"
)

func TestAccountsNotSyncedErrIsRetryableButBounded(t *testing.T) {
	notSynced := &federation.S2SError{
		Status: http.StatusServiceUnavailable,
		Body:   `{"error":{"code":"accounts_not_synced","message":"好友事件涉及账号尚未同步到本节点"}}`,
	}
	if !accountsNotSyncedErr(notSynced) {
		t.Fatal("🔴 503 + accounts_not_synced 未被识别：这条事件会被标 done，好友关系永久缺一半")
	}
	// 可重试：outboxOutcome 不该判死它。
	if dead, next := outboxOutcome(notSynced, 0); dead || next <= 0 {
		t.Fatalf("🔴 应当重试且给出退避，实际 dead=%v next=%v", dead, next)
	}
	// 有上限：重试到 maxDirectoryPendingAttempts 就该判死，否则积压永不归零。
	if !outboxRetriesExhausted(notSynced, maxDirectoryPendingAttempts-1) {
		t.Fatal("🔴 达到重试上限后仍未判死：账号真的不存在时这条事件会永远挂在队列里")
	}
	if outboxRetriesExhausted(notSynced, 0) {
		t.Fatal("🔴 第一次失败就判死：账号复制本来就要等一分钟，这会退化成「跟没修一样」")
	}
}

func TestAccountsNotSyncedErrDoesNotSwallowOthers(t *testing.T) {
	// 反向最重要：别把普通 503（数据库挂了）也当成「等账号」，那会掩盖真故障。
	cases := []struct {
		name string
		err  *federation.S2SError
	}{
		{"503 但不是账号问题", &federation.S2SError{
			Status: http.StatusServiceUnavailable,
			Body:   `{"error":{"code":"db_unavailable","message":"确认好友关系失败"}}`,
		}},
		{"403 directory_pending 不该被算成 accounts", &federation.S2SError{
			Status: http.StatusForbidden,
			Body:   `{"error":{"code":"directory_pending"}}`,
		}},
		{"200 正常应答", &federation.S2SError{Status: http.StatusOK, Body: "{}"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if accountsNotSyncedErr(c.err) {
				t.Fatalf("🔴 误判成 accounts_not_synced（状态 %d）：会把别的故障也拖进重试队列",
					c.err.Status)
			}
		})
	}
	// nil 与普通 error 都要安全。
	if accountsNotSyncedErr(nil) {
		t.Fatal("nil 被误判")
	}
}
