package store

// 「机器人所在节点自愈」的**真库**用例（v0.49.0）。
//
// 需求场景（现场数据 accounts.id=472 × accounts.id=3）：
//
//	A 在 n1 加机器人 B（home_node=0）→ n1 自动通过并广播 accept(B,A)
//	→ n0 上**没有**那条 friend_requests（它不参与联邦复制），也**没有** friendships
//	→ 旧实现 return false，n0 缺双向好友行 → 用户从 n0 入口发单聊被判 403 not_friend。
//
// 四条用例分别对应三个坑：
//
//	1. 无 pending + 无好友行（人类 × 机器人）→ 建双向两行，返回 true（修复本身）
//	2. 无 pending + 已有 dissolved → 不复活，返回 false（坑 1）
//	3. 账号不存在 / 不 active → 返回 false 且不报错（坑 2）
//	4. 有 pending → 行为与改动前一致（坑 3，防回归）
//
// 另加两条：
//
//	· 「单边 dissolved」守的是 NOT EXISTS 而非 DO NOTHING —— 逐行 DO NOTHING 会让
//	  另一方向插进去，产出「一方已删除、另一方 active」的半关系。
//	· 「两个真人 + 无 pending + 无好友行」守的是 bot 前提（安全边界）：没有它，
//	  任意一台清单内节点签一条 accept 就能把两个素不相识的真人变成好友。
//
// 🔴 本机没有 PostgreSQL 时整组 SKIP（openRecallTestStore 的行为），
//    所以 `go test ./...` 全绿 ≠ 这些用例验证过。跑法：
//
//	DANGEROUS_TEST_DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable' \
//	  go test ./internal/store/ -run TestConfirmRemoteFriendAcceptHeal -v
//
// 为什么必须真库：四条全都在验**写进去之后的状态**（双向行、status 有没有被翻回
// active、申请行的终态）。源码级断言（friends_heal_no_pending_test.go）只能证明
// 「SQL 里有这句话」，证明不了它在 Postgres 上跑得通 —— 而这段 SQL 用了
// 两行 VALUES + NOT EXISTS + DO NOTHING 的组合，正是最容易写错的那一类。

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

// healTestFriendStatus 查某一方向的状态；不存在返回空串。
func healTestFriendStatus(t *testing.T, st *Store, owner, friend int64) string {
	t.Helper()
	var status string
	err := st.pool.QueryRow(context.Background(), `
		SELECT status FROM friendships WHERE owner_id = $1 AND friend_id = $2`,
		owner, friend).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("查 %d → %d 的好友行失败：%v", owner, friend, err)
	}
	return status
}

// healInsertDissolved 直接造一条 dissolved 行（模拟「用户删过好友」的终态）。
func healInsertDissolved(t *testing.T, st *Store, owner, friend int64) {
	t.Helper()
	if _, err := st.pool.Exec(context.Background(), `
		INSERT INTO friendships (owner_id, friend_id, status) VALUES ($1, $2, 'dissolved')`,
		owner, friend); err != nil {
		t.Fatalf("造 dissolved 行失败：%v", err)
	}
}

// healInsertActive 直接造一条 active 行（模拟「联邦复制先带来了一半」的状态）。
func healInsertActive(t *testing.T, st *Store, owner, friend int64) {
	t.Helper()
	if _, err := st.pool.Exec(context.Background(), `
		INSERT INTO friendships (owner_id, friend_id, status) VALUES ($1, $2, 'active')`,
		owner, friend); err != nil {
		t.Fatalf("造 active 行失败：%v", err)
	}
}

// TestConfirmRemoteFriendAcceptHeal 无 pending 时的幂等自愈。
func TestConfirmRemoteFriendAcceptHeal(t *testing.T) {
	st := openRecallTestStore(t)
	ctx := context.Background()

	t.Run("无 pending 无好友行（人类 × 机器人）→ 建双向两行并返回 true", func(t *testing.T) {
		human := insertFriendTestAccount(t, st, "human")
		bot := insertFriendTestAccount(t, st, "bot")

		changed, err := st.ConfirmRemoteFriendAccept(ctx, bot, human)
		if err != nil {
			t.Fatalf("自愈失败：%v", err)
		}
		if !changed {
			t.Fatal("🔴 返回 false：机器人所在节点不会建关系，用户换个入口发消息就是 403 not_friend")
		}
		// 双向两行，且两行都 active（缺一边 = 一方能发、另一方 403）。
		assertActivePair(t, st, human, bot)
		if reqs, friends := countFriendRows(t, st, human, bot); reqs != 0 || friends != 2 {
			t.Fatalf("friend_requests=%d friendships=%d，期望 0/2：自愈只补关系，不伪造申请行", reqs, friends)
		}
		// AreFriends 是单向判定，两个方向都要成立 —— 否则机器人的回复会被拦。
		for _, pair := range [][2]int64{{human, bot}, {bot, human}} {
			ok, err := st.AreFriends(ctx, pair[0], pair[1])
			if err != nil {
				t.Fatalf("AreFriends(%d,%d) 出错：%v", pair[0], pair[1], err)
			}
			if !ok {
				t.Fatalf("AreFriends(%d,%d) = false", pair[0], pair[1])
			}
		}

		// 幂等：事件重放第二次必须「什么都不做」。
		changed, err = st.ConfirmRemoteFriendAccept(ctx, bot, human)
		if err != nil {
			t.Fatalf("重放报错：%v", err)
		}
		if changed {
			t.Fatal("🔴 重放返回 true：调用方会重复推 NoticeFriendAccepted")
		}
		if _, friends := countFriendRows(t, st, human, bot); friends != 2 {
			t.Fatalf("重放后 friendships 行数 = %d，期望 2", friends)
		}
	})

	t.Run("两个真人 + 无 pending + 无好友行 → 仍然 false 且不建关系", func(t *testing.T) {
		// 🔴 这条是 bot 前提（安全边界）的唯一证据，删掉它等于没修那个洞：
		// 没有 bot 判据时，清单里任意一台节点签一条 accept(A,B) 就能把两个素不相识
		// 的真人变成好友 —— 而好友关系是所有私聊权限的根。
		// 真人之间的 accept 一定对应一条真申请（申请参与联邦复制），不需要自愈。
		alice := insertFriendTestAccount(t, st, "human")
		bob := insertFriendTestAccount(t, st, "human")

		changed, err := st.ConfirmRemoteFriendAccept(ctx, alice, bob)
		if err != nil {
			t.Fatalf("报错了：%v", err)
		}
		if changed {
			t.Fatal("🔴 返回 true：一条 accept 就把两个没申请过好友的真人绑在一起了")
		}
		if _, friends := countFriendRows(t, st, alice, bob); friends != 0 {
			t.Fatalf("🔴 建了 %d 条真人之间的好友行：伪造 accept 可以凭空造关系", friends)
		}
		if ok, _ := st.AreFriends(ctx, alice, bob); ok {
			t.Fatal("🔴 AreFriends = true：两个真人已经能互发消息了")
		}
	})

	t.Run("无 pending 但已 dissolved → 不复活，返回 false", func(t *testing.T) {
		a := insertFriendTestAccount(t, st, "human")
		b := insertFriendTestAccount(t, st, "bot")
		healInsertDissolved(t, st, a, b)
		healInsertDissolved(t, st, b, a)

		changed, err := st.ConfirmRemoteFriendAccept(ctx, b, a)
		if err != nil {
			t.Fatalf("报错了：%v", err)
		}
		if changed {
			t.Fatal("🔴 返回 true：已经删除的关系被重新建立，用户会看到「删了又自己回来」")
		}
		for _, pair := range [][2]int64{{a, b}, {b, a}} {
			if got := healTestFriendStatus(t, st, pair[0], pair[1]); got != "dissolved" {
				t.Fatalf("🔴 %d → %d 的状态 = %q，期望仍是 dissolved（联邦重放不能翻转用户主动删除的终态）",
					pair[0], pair[1], got)
			}
		}
		if ok, _ := st.AreFriends(ctx, a, b); ok {
			t.Fatal("🔴 AreFriends 又变回 true：删除过的好友重新获得发消息权限")
		}
	})

	t.Run("单边 dissolved → 不补齐另一边（不许产出半关系）", func(t *testing.T) {
		a := insertFriendTestAccount(t, st, "human")
		b := insertFriendTestAccount(t, st, "bot")
		// 只造一个方向：b→a 已删除、a→b 根本没有行。
		healInsertDissolved(t, st, b, a)

		changed, err := st.ConfirmRemoteFriendAccept(ctx, b, a)
		if err != nil {
			t.Fatalf("报错了：%v", err)
		}
		if changed {
			t.Fatal("🔴 返回 true：只存在一条关系行时不该有任何新动作")
		}
		if got := healTestFriendStatus(t, st, a, b); got != "" {
			t.Fatalf("🔴 a → b 被插成了 %q：半关系（一方 dissolved、一方 active）会让被删的一方反而能给删人者发消息", got)
		}
		if ok, _ := st.AreFriends(ctx, a, b); ok {
			t.Fatal("🔴 AreFriends(a,b) = true：半关系已经生效")
		}
	})

	t.Run("复制先到（只有一边 active）→ 补上缺的那边（v0.49.2）", func(t *testing.T) {
		a := insertFriendTestAccount(t, st, "human")
		b := insertFriendTestAccount(t, st, "bot")
		// 现场复刻：n0 上只存在 `8796093022331 → 472`（联邦好友行复制先到），
		// 随后 accept 事件到达。旧判据「任一方向存在 → 两行都不插」→ 零行，
		// 于是 `472 → 8796093022331` 永远缺失，机器人侧的好友列表在 n0 上不完整。
		healInsertActive(t, st, a, b)

		changed, err := st.ConfirmRemoteFriendAccept(ctx, b, a)
		if err != nil {
			t.Fatalf("报错了：%v", err)
		}
		if !changed {
			t.Fatal("🔴 返回 false：已存在一边 active 时应当补全另一边，否则复制先到的时序会永久留半关系")
		}
		for _, pair := range [][2]int64{{a, b}, {b, a}} {
			if got := healTestFriendStatus(t, st, pair[0], pair[1]); got != "active" {
				t.Fatalf("🔴 %d → %d 的状态 = %q，期望 active（缺的那边要被补上，已有的那边不动）",
					pair[0], pair[1], got)
			}
		}
		if ok, _ := st.AreFriends(ctx, b, a); !ok {
			t.Fatal("🔴 补全后 AreFriends(b,a) 仍为 false：机器人侧还是发不出去")
		}
	})

	t.Run("复制先到但另一边 dissolved → 不补（尊重删除）", func(t *testing.T) {
		a := insertFriendTestAccount(t, st, "human")
		b := insertFriendTestAccount(t, st, "bot")
		// a→b active（复制带来的）、b→a dissolved（用户删过）：
		// 这不是「复制不完整」，是两个人当前对彼此的关系不同，不许补。
		healInsertActive(t, st, a, b)
		healInsertDissolved(t, st, b, a)

		changed, err := st.ConfirmRemoteFriendAccept(ctx, b, a)
		if err != nil {
			t.Fatalf("报错了：%v", err)
		}
		if changed {
			t.Fatal("🔴 返回 true：dissolved 的那边被当成「缺失」补掉了，用户会看到删了又回来")
		}
		if got := healTestFriendStatus(t, st, b, a); got != "dissolved" {
			t.Fatalf("🔴 b → a 被改成了 %q，期望仍是 dissolved", got)
		}
	})

	t.Run("账号不 active → 返回 false 且不报错", func(t *testing.T) {
		// 两种「不可交互」都要覆盖：禁用（account_status）与软删（deleted_at）。
		for _, tc := range []struct {
			name string
			sql  string
		}{
			{"禁用", `UPDATE accounts SET account_status = 'disabled' WHERE id = $1`},
			{"软删", `UPDATE accounts SET deleted_at = now() WHERE id = $1`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				a := insertFriendTestAccount(t, st, "human")
				b := insertFriendTestAccount(t, st, "bot")
				if _, err := st.pool.Exec(ctx, tc.sql, b); err != nil {
					t.Fatalf("把账号置成%s失败：%v", tc.name, err)
				}

				changed, err := st.ConfirmRemoteFriendAccept(ctx, b, a)
				if err != nil {
					t.Fatalf("🔴 报错了：目录慢一步 / 账号被封都是瞬时状态，报错会把整批好友同步打红（%v）", err)
				}
				if changed {
					t.Fatal("🔴 返回 true：不可交互的账号被建了好友关系")
				}
				if _, friends := countFriendRows(t, st, a, b); friends != 0 {
					t.Fatalf("🔴 建了 %d 条好友行：应当一行都不建", friends)
				}
			})
		}
	})

	t.Run("账号不存在 → 返回 false 且不报错（不撞 23503）", func(t *testing.T) {
		a := insertFriendTestAccount(t, st, "human")
		// 故意用一个不存在的 id：对端目录还没同步到这个人的情形。
		const missing int64 = 1 << 60

		changed, err := st.ConfirmRemoteFriendAccept(ctx, missing, a)
		if err != nil {
			t.Fatalf("🔴 报错了（很可能是 23503 外键）：%v", err)
		}
		if changed {
			t.Fatal("🔴 返回 true：不存在的账号不应该被建关系")
		}
	})

	t.Run("有 pending → 行为与改动前一致", func(t *testing.T) {
		a := insertFriendTestAccount(t, st, "human")
		b := insertFriendTestAccount(t, st, "human")

		var reqID int64
		if err := st.pool.QueryRow(ctx, `
			INSERT INTO friend_requests (from_id, to_id, note, status)
			VALUES ($1, $2, '老路径', 'pending') RETURNING id`, a, b).Scan(&reqID); err != nil {
			t.Fatalf("造 pending 行失败：%v", err)
		}

		changed, err := st.ConfirmRemoteFriendAccept(ctx, a, b)
		if err != nil {
			t.Fatalf("确认失败：%v", err)
		}
		if !changed {
			t.Fatal("🔴 返回 false：有 pending 时本来就应该落实并返回 true")
		}
		var status string
		if err := st.pool.QueryRow(ctx,
			`SELECT status FROM friend_requests WHERE id = $1`, reqID).Scan(&status); err != nil {
			t.Fatalf("查申请行失败：%v", err)
		}
		if status != "accepted" {
			t.Fatalf("申请行状态 = %q，期望 accepted", status)
		}
		assertActivePair(t, st, a, b)

		// 老路径的幂等语义也要保持：再推一次返回 false。
		changed, err = st.ConfirmRemoteFriendAccept(ctx, a, b)
		if err != nil {
			t.Fatalf("重放报错：%v", err)
		}
		if changed {
			t.Fatal("🔴 重放返回 true：已 accepted 的申请不该再有动作")
		}
	})

	t.Run("有 pending + 已 dissolved → 老路径仍然复活（用户重新申请过）", func(t *testing.T) {
		// 这条是「DO NOTHING 不能顺手替换 insertFriendshipPair」的正向证据：
		// 有 pending 说明用户确实又申请了一次，复活 dissolved 是期望行为。
		a := insertFriendTestAccount(t, st, "human")
		b := insertFriendTestAccount(t, st, "human")
		healInsertDissolved(t, st, a, b)
		healInsertDissolved(t, st, b, a)
		if _, err := st.pool.Exec(ctx, `
			INSERT INTO friend_requests (from_id, to_id, note, status)
			VALUES ($1, $2, '重新申请', 'pending')`, a, b); err != nil {
			t.Fatalf("造 pending 行失败：%v", err)
		}

		changed, err := st.ConfirmRemoteFriendAccept(ctx, a, b)
		if err != nil {
			t.Fatalf("确认失败：%v", err)
		}
		if !changed {
			t.Fatal("🔴 返回 false：用户重新申请后必须复活关系")
		}
		assertActivePair(t, st, a, b)
	})
}
