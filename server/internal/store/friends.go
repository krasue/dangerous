package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// 好友域业务错误（统一「用户不存在」文案由 handler 映射，防枚举）。
var (
	ErrSelfFriend     = errors.New("cannot add self")
	ErrUserNotFound   = errors.New("user not found")
	ErrAlreadyFriends = errors.New("already friends")
	ErrRequestPending = errors.New("request pending")
	ErrRequestLimit   = errors.New("too many pending requests")
	ErrNotRecipient   = errors.New("not recipient")
	ErrAlreadyHandled = errors.New("request already handled")
	ErrNotFriend      = errors.New("not friend")
)

const maxPendingRequests = 100

// FriendItem 是好友列表项（公开账号 + 自己的备注名）。
type FriendItem struct {
	Account PublicAccount
	Alias   string
}

// FriendRequestItem 是好友申请列表项。
type FriendRequestItem struct {
	ID        int64
	FromID    int64
	ToID      int64
	Note      string
	Status    string
	CreatedAt time.Time
	HandledAt *time.Time
}

// AreFriends 判断双向好友关系（任一侧 active 即视为好友；关系由两行表达）。
func (s *Store) AreFriends(ctx context.Context, a, b int64) (bool, error) {
	if s == nil || s.pool == nil || a == b {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM friendships
			 WHERE owner_id = $1 AND friend_id = $2 AND status = 'active'
		)`, a, b).Scan(&ok)
	return ok, err
}

// ListFriends 返回好友列表；JOIN 侧也过滤软删 / 非 active（关系保留、恢复后重现）。
func (s *Store) ListFriends(ctx context.Context, accountID int64) ([]FriendItem, error) {
	out := make([]FriendItem, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+publicAccountColumnsAliased("f")+`, fr.alias
		  FROM friendships fr
		  JOIN accounts f ON f.id = fr.friend_id
		 WHERE fr.owner_id = $1 AND fr.status = 'active'
		   AND f.account_status = 'active' AND f.deleted_at IS NULL
		 ORDER BY fr.created_at ASC`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list friends: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var it FriendItem
		if err := rows.Scan(appendScan(scanPublicAccount(&it.Account), &it.Alias)...); err != nil {
			return nil, fmt.Errorf("scan friend: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// Relationship 给出 viewer 对 target 的关系：self / friend / pending / none。
func (s *Store) Relationship(ctx context.Context, viewerID, targetID int64) (string, error) {
	if viewerID == targetID {
		return "self", nil
	}
	friend, err := s.AreFriends(ctx, viewerID, targetID)
	if err != nil {
		return "", err
	}
	if friend {
		return "friend", nil
	}
	if s == nil || s.pool == nil {
		return "none", nil
	}
	var pending bool
	err = s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM friend_requests
			 WHERE status = 'pending' AND from_id = $1 AND to_id = $2
		)`, viewerID, targetID).Scan(&pending)
	if err != nil {
		return "", err
	}
	if pending {
		return "pending", nil
	}
	return "none", nil
}

// CreateFriendRequest 提交好友申请。
//   - 不能加自己；目标必须 active 且未软删（否则 ErrUserNotFound，防枚举）；
//   - 已是好友 → ErrAlreadyFriends；
//   - 目标是机器人（account_kind='bot'）→ 立即 accepted + 建立双向关系（v0.48.0）；
//   - 「A→B 待处理时 B→A 直接视为同意」（AC-02 / B4）：反向 pending 时自动建立双向好友；
//   - 待处理上限 100 → ErrRequestLimit；重复申请幂等返回当前状态。
func (s *Store) CreateFriendRequest(ctx context.Context, fromID, toID int64, note string) (int64, string, error) {
	if fromID == toID {
		return 0, "", ErrSelfFriend
	}
	if s == nil || s.pool == nil {
		return 0, "", ErrUserNotFound
	}
	// 接收方资料在这里就取出来：v0.48.0 起要按 target.AccountKind 分流
	// （机器人自动通过），不再是「只验证存在性」的一次性调用。
	target, err := s.GetActiveAccountByID(ctx, toID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return 0, "", ErrUserNotFound // 统一「用户不存在」
		}
		return 0, "", err
	}
	friend, err := s.AreFriends(ctx, fromID, toID)
	if err != nil {
		return 0, "", err
	}
	if friend {
		return 0, "", ErrAlreadyFriends
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// ── v0.48.0：目标是机器人 → 立即通过 ──────────────────────────
	//
	// 机器人没有 WS 会话、没有人去点「同意」，申请会永远停在 pending；
	// 而人类发单聊时 messages.go 判 AreFriends 失败 → 403 not_friend。
	// 所以机器人的申请在**提交那一刻**就算通过。
	//
	// 位置很关键：必须在「反向 pending 自动互加」那条分支**之前**。
	// 反过来（先走反向分支）在真机上碰不到（机器人不会主动申请人类），
	// 但它会让「人类申请机器人」这条唯一真实的路径绕到一条语义完全不同的
	// 代码上，将来改反向分支的人不会想到机器人也走这里。
	if target.AccountKind == "bot" {
		id, err := acceptFriendRequestFromBot(ctx, tx, fromID, toID, note)
		if err != nil {
			return 0, "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, "", err
		}
		return id, "accepted", nil
	}

	// 反向申请待处理 → 直接互相加为好友（双向两行），两条申请都置 accepted。
	var reverseID int64
	err = tx.QueryRow(ctx, `
		SELECT id FROM friend_requests
		 WHERE status = 'pending' AND from_id = $1 AND to_id = $2`, toID, fromID,
	).Scan(&reverseID)
	if err == nil {
		if _, err := tx.Exec(ctx, `
			UPDATE friend_requests SET status = 'accepted', handled_at = now()
			 WHERE id = $1`, reverseID); err != nil {
			return 0, "", err
		}
		if err := insertFriendshipPair(ctx, tx, fromID, toID); err != nil {
			return 0, "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, "", err
		}
		return reverseID, "accepted", nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, "", err
	}

	// 同向重复申请：幂等返回已存在的 pending 状态。
	var existingID int64
	err = tx.QueryRow(ctx, `
		SELECT id FROM friend_requests
		 WHERE status = 'pending' AND from_id = $1 AND to_id = $2`, fromID, toID,
	).Scan(&existingID)
	if err == nil {
		if err := tx.Commit(ctx); err != nil {
			return 0, "", err
		}
		return existingID, "pending", nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, "", err
	}

	var count int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM friend_requests
		 WHERE from_id = $1 AND status = 'pending'`, fromID).Scan(&count); err != nil {
		return 0, "", err
	}
	if count >= maxPendingRequests {
		return 0, "", ErrRequestLimit
	}

	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO friend_requests (from_id, to_id, note, status)
		VALUES ($1, $2, $3, 'pending') RETURNING id`, fromID, toID, note).Scan(&id)
	if err != nil {
		return 0, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, "", err
	}
	return id, "pending", nil
}

// acceptFriendRequestFromBot 在「人类申请机器人」时立刻建立好友关系（v0.48.0）。
//
// 两种来源，必须区分：
//
//	① 同向已有 pending 行 —— 旧版本（v0.47 及以前）留下的残留。线上一定有：
//	   那时候没人能同意，申请就永远挂着。这里**复用那一行**并置 accepted，
//	   绝不再插一条新的。
//	② 没有 pending 行 —— 直接插一条 accepted。
//
// 🔴 为什么①不能省：不复用的话，重发一次就变成「一条 accepted 新行 +
//    一条 pending 旧行」，管理端/用户的申请列表里同一对账号同时出现
//    「待处理」和「已通过」，而且那条 pending 永远消不掉（没人会再点它，
//    机器人也不会）。这是纯粹由历史数据触发的脏状态，测试库里永远复现不了。
//
// 🔴 不走 maxPendingRequests 计数：机器人不产生 pending 行，拿人类的上限去
//    限制「加机器人」没有意义，反而会让重度用户加满 100 个申请后加不了机器人。
func acceptFriendRequestFromBot(ctx context.Context, tx pgx.Tx, fromID, toID int64, note string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `
		SELECT id FROM friend_requests
		 WHERE status = 'pending' AND from_id = $1 AND to_id = $2`,
		fromID, toID).Scan(&id)
	switch {
	case err == nil:
		if _, err := tx.Exec(ctx, `
			UPDATE friend_requests SET status = 'accepted', handled_at = now()
			 WHERE id = $1`, id); err != nil {
			return 0, err
		}
	case errors.Is(err, pgx.ErrNoRows):
		if err := tx.QueryRow(ctx, `
			INSERT INTO friend_requests (from_id, to_id, note, status, handled_at)
			VALUES ($1, $2, $3, 'accepted', now()) RETURNING id`,
			fromID, toID, note).Scan(&id); err != nil {
			return 0, err
		}
	default:
		return 0, err
	}
	// 必须复用 insertFriendshipPair：它带 ON CONFLICT ... DO UPDATE，
	// 能把「解除过好友」的行恢复成 active。另写一条裸 INSERT 会让
	// 「删了好友再加回来」直接撞主键冲突（23505）。
	if err := insertFriendshipPair(ctx, tx, fromID, toID); err != nil {
		return 0, err
	}
	return id, nil
}

// insertFriendshipPairIfAbsentSQL 只在「两人之间一行 friendships 都没有」时建立双向两行。
//
// 与 insertFriendshipPair 的区别只有一个，但方向相反：
//
//	insertFriendshipPair            ON CONFLICT DO UPDATE SET status='active'（会**复活** dissolved）
//	insertFriendshipPairIfAbsentSQL ON CONFLICT DO NOTHING                （把 dissolved 原样留着）
//
// 🔴 为什么这里必须用 DO NOTHING：这条语句只服务于联邦事件重放（ConfirmRemoteFriendAccept 的
// 自愈分支）。而「A 删了 B」的终态就是 friendships 里的 dissolved —— 它不参与本地重新计算，
// 只靠事件复制。事件会重试、关系表还有每轮全量拉取，只要有一次把 dissolved 翻回 active，
// 用户看到的就是「删了又自己回来」。这类 bug 修复起来极难解释，代价远高于「这一轮少建两条行」。
// 反过来说，insertFriendshipPair 的 DO UPDATE 在「用户主动再加一次」的场景是对的（有 pending 行
// 为证），两者不可互换。
//
// 🔴 为什么 NOT EXISTS 不能省（哪怕有 DO NOTHING 兜底）：DO NOTHING 是**逐行**判定的。
// 一种历史/并发脏状态会漏进来：a→b 已 dissolved、b→a 没有行，
// 则 a→b 被 DO NOTHING 挡下、b→a 却插了进去 —— 结果是「一方已删除、另一方 active」，
// 而 AreFriends 是单向判定，b 反而能给刚删掉他的 a 发消息。
//
// 🔴 v0.49.2 改判据：从「两行绑在同一个谓词上」改成「逐行判断 + 反方向非 active 才拦」。
//
//	原写法（任一方向存在 → 两行都不插）在**复制先到**的时序下会漏：
//	联邦好友行复制把 a→b 先带了过来，accept 事件随后到达时谓词为假 → 零行插入，
//	  b→a 永远缺失。实测现场（n0）：只剩 `8796093022331|472`，缺 `472|8796093022331`。
//	  这不是理论竞态 —— 事件走 outbox（秒级）、关系表另有全量复制，两条路都到同一个人。
//
//	新判据逐行判断，因此分三种情形：
//	  两方向都无        → 都插（原行为不变）
//	  一行 active 一行缺 → 补上缺的那行（v0.49.2 修的就是这个）
//	  一行 dissolved     → 只插不出（保住「不复活」与「不产生半关系」）
//
// 原注释担心的「一方已删除、另一方 active」仍被第二条 NOT EXISTS 拦住：
// 反方向存在且 status <> 'active' 时不插。所以「补全」只发生在
// 「对方已经是 active 好友」的前提下 —— 那是复制不完整，不是关系变更。
const insertFriendshipPairIfAbsentSQL = `
		INSERT INTO friendships (owner_id, friend_id, status)
		SELECT v.o, v.f, 'active'
		  FROM (VALUES ($1::bigint, $2::bigint), ($2::bigint, $1::bigint))
		       AS v(o, f)
		 WHERE NOT EXISTS (
		       SELECT 1 FROM friendships x
		        WHERE x.owner_id = v.o AND x.friend_id = v.f)
		   AND NOT EXISTS (
		       SELECT 1 FROM friendships y
		        WHERE y.owner_id = v.f AND y.friend_id = v.o
		          AND y.status <> 'active')
		ON CONFLICT (owner_id, friend_id) DO NOTHING`

// insertFriendshipPair 在同一事务内写双向两行（ON CONFLICT 恢复 dissolved 关系）。
func insertFriendshipPair(ctx context.Context, tx pgx.Tx, a, b int64) error {
	const q = `
		INSERT INTO friendships (owner_id, friend_id, status) VALUES ($1, $2, 'active')
		ON CONFLICT (owner_id, friend_id) DO UPDATE
		   SET status = 'active', created_at = now()`
	if _, err := tx.Exec(ctx, q, a, b); err != nil {
		return fmt.Errorf("insert friendship a->b: %w", err)
	}
	if _, err := tx.Exec(ctx, q, b, a); err != nil {
		return fmt.Errorf("insert friendship b->a: %w", err)
	}
	return nil
}

// ListFriendRequests 列出收到 / 发出的申请；JOIN 侧过滤软删账号（关系保留）。
func (s *Store) ListFriendRequests(ctx context.Context, accountID int64, box string) ([]FriendRequestItem, error) {
	out := make([]FriendRequestItem, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	column := "to_id"
	if box == "outbox" {
		column = "from_id"
	}
	rows, err := s.pool.Query(ctx, `
		SELECT fr.id, fr.from_id, fr.to_id, fr.note, fr.status, fr.created_at, fr.handled_at
		  FROM friend_requests fr
		  JOIN accounts a ON a.id = fr.from_id AND a.deleted_at IS NULL
		  JOIN accounts b ON b.id = fr.to_id   AND b.deleted_at IS NULL
		 WHERE fr.`+column+` = $1
		 ORDER BY fr.created_at DESC LIMIT 200`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list friend requests: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var it FriendRequestItem
		if err := rows.Scan(&it.ID, &it.FromID, &it.ToID, &it.Note, &it.Status,
			&it.CreatedAt, &it.HandledAt); err != nil {
			return nil, fmt.Errorf("scan friend request: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// handleFriendRequest 是 accept / reject / cancel 的公共事务体。
// action: accepted / rejected / cancelled；operator 必须分别是 to_id / to_id / from_id。
// 返回申请双方 ID 供 handler 推 WS notice。
func (s *Store) handleFriendRequest(ctx context.Context, reqID, operatorID int64, action string) (int64, int64, error) {
	if s == nil || s.pool == nil {
		return 0, 0, ErrAlreadyHandled
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var fromID, toID int64
	var status string
	err = tx.QueryRow(ctx, `
		SELECT from_id, to_id, status FROM friend_requests WHERE id = $1 FOR UPDATE`, reqID,
	).Scan(&fromID, &toID, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, ErrAlreadyHandled
	}
	if err != nil {
		return 0, 0, err
	}
	if status != "pending" {
		return 0, 0, ErrAlreadyHandled
	}
	wantRecipient := action != "cancelled"
	if (wantRecipient && operatorID != toID) || (!wantRecipient && operatorID != fromID) {
		return 0, 0, ErrNotRecipient
	}

	tag, err := tx.Exec(ctx, `
		UPDATE friend_requests SET status = $1, handled_at = now()
		 WHERE id = $2 AND status = 'pending'`, action, reqID)
	if err != nil {
		return 0, 0, err
	}
	if tag.RowsAffected() == 0 {
		return 0, 0, ErrAlreadyHandled
	}
	if action == "accepted" {
		if err := insertFriendshipPair(ctx, tx, fromID, toID); err != nil {
			return 0, 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, err
	}
	return fromID, toID, nil
}

// AcceptFriendRequest 同意申请：置 accepted + 写双向两行，返回双方 ID。
func (s *Store) AcceptFriendRequest(ctx context.Context, reqID, operatorID int64) (int64, int64, error) {
	return s.handleFriendRequest(ctx, reqID, operatorID, "accepted")
}

// RejectFriendRequest 拒绝申请。
func (s *Store) RejectFriendRequest(ctx context.Context, reqID, operatorID int64) (int64, int64, error) {
	return s.handleFriendRequest(ctx, reqID, operatorID, "rejected")
}

// CancelFriendRequest 撤回申请（P1）。
func (s *Store) CancelFriendRequest(ctx context.Context, reqID, operatorID int64) (int64, int64, error) {
	return s.handleFriendRequest(ctx, reqID, operatorID, "cancelled")
}

// ConfirmRemoteFriendAccept 在对端替它的用户点了「同意」之后，把申请人这一侧落实（v0.24.0）。
//
// 场景：A 在 n0 申请加 B（B 在 n1）。n1 上 B 点了同意 —— 这一步只发生在 n1，
// n0 的 friend_requests 里 A→B 那条仍然是 pending，而 friendships 里还没有 A→B。
// 于是 A 的界面永远停在「等待验证」，A 也没法给 B 发消息（源节点就拦了）。
// 这个方法就是补这一步。
//
// 为什么连 friendships 一起建：`AreFriends(a,b)` 是**单向**判定
// （只看 owner_id = a 那一行）。A 要能给 B 发消息，就必须有 A→B 这一行。
//
// 幂等：重复事件要么命中已 accepted 的申请（RowsAffected=0，落到下面的自愈分支），
// 要么在自愈分支里被 DO NOTHING 挡下 —— 两条路径重复执行的结果都一致，
// 且第二次一律返回 false（「没有新动作」）。
//
// 🔴 建立关系**必须**有事实依据。少了这条约束，任何一台同域节点推一条
// accept 就能把两个毫无关系的人变成好友（而好友关系是所有私聊权限的根）——
// 签名只证明「是清单里那台机器发的」，不证明「它说的这件事发生过」。
// 事实依据有两种（v0.49.0 起）：
//
//	① 两人之间真有一条待处理申请 —— v0.24.0 起的原判据，见下方 UPDATE；
//	② 两人之间**一行 friendships 都没有**，**至少一方是机器人**，且两账号
//	   都 active 且未软删 —— 自愈分支，见 RowsAffected()==0 那段。
//
// ② 的「至少一方是机器人」不是优化，是把 ① 丢掉的证据补回来：本分支的唯一
// 现实成因是「机器人自动通过 + friend_requests 不参与联邦复制」。真人之间的
// accept 一定对应一条真申请（申请会复制），不需要自愈；而若允许真人-真人
// 自愈，任意一台清单内节点签一条 accept 就能把两个素不相识的真人变成好友 ——
// 那正是 ① 存在的原因。② 加上 bot 前提后，伪造 accept 最多造出「真人—机器人」，
// 而机器人自动通过本来就是公开行为。
//
// v0.37.0：判据从「A→B 那条 pending」放宽到「**两人之间**任意一条 pending」。
// 成因是「双方几乎同时互加」这个真实时序：B 的申请是从 n1 广播出来的，
// A 在自己那台点同意时，本地走的是 CreateFriendRequest 的反向分支（B→A pending
// 直接互加），广播出去的事件却是 accept(A,B)。若这里只认 A→B，n1 上那条 B→A
// 会永远停在 pending，而 `friendships` 的 b→a 行也不会建 —— 结果就是
// **B 在 n1 的好友列表里看不到 A**（`AreFriends` 是单向判定，消息能发，
// 列表却是空的）。放宽后两边都能各自收敛到「已接受 + 双向两行」。
func (s *Store) ConfirmRemoteFriendAccept(ctx context.Context, requesterID, targetID int64) (bool, error) {
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	if requesterID <= 0 || targetID <= 0 || requesterID == targetID {
		return false, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE friend_requests SET status = 'accepted', handled_at = now()
		 WHERE status = 'pending'
		   AND ((from_id = $1 AND to_id = $2) OR (from_id = $2 AND to_id = $1))`,
		requesterID, targetID)
	if err != nil {
		return false, fmt.Errorf("confirm remote accept: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// ── 没有待处理申请：从「沉默放弃」改为「幂等自愈」（v0.49.0）───────────
		//
		// 以前这里直接 return false：判据是「必须先有一条待处理的申请」。
		// 那个判据本身没错 —— 好友事件是全网广播的，签名只证明「是清单里那台
		// 机器发的」，不证明「它说的这件事发生过」；没有 pending 就建关系，
		// 等于允许任意一台同域节点凭空把两个人变成好友（而好友关系是所有
		// 私聊权限的根）。但它在**机器人**这条路径上必然不成立：
		//
		//	A 在 n1 加机器人 B（home_node=0）→ n1 的自动通过逻辑在本地建好双向
		//	两行 → 广播 accept(B→A)。而 friend_requests 从不参与联邦复制，
		//	n0 上根本没有 B→A 这条申请行，于是这里 no-op，n0 缺 a→b 与 b→a
		//	两条好友行。用户从 n0 的入口给机器人发单聊时，messages.go 的
		//	AreFriends 判不过 → 403 not_friend —— 现象是「明明加了好友，
		//	换个地方就说不是好友」。现场：accounts.id=472 × accounts.id=3。
		//
		// 自愈要成立，下面三道防线缺一不可（第四道是「上面的 pending 老路径
		// 一个字都不改」，返回值语义也不变：真建了关系 → true）。
		//
		// ① 只在「缺哪一个方向就补哪一个」的前提下建，且**绝不改动已存在的行**
		//    —— 见 insertFriendshipPairIfAbsentSQL。v0.49.0 原本是「两方向都
		//    不存在才建」，v0.49.2 改成逐行判断：复制可能先带来一半，
		//    那时若坚持「要么都插要么都不插」，缺的那一半就永远补不上。
		//    已存在（active 或 dissolved）的行一律不碰，直接 return false。
		//    原因：事件会重试、关系表还有每轮全量拉取，无条件 upsert 会把
		//    用户主动删掉的好友又加回来。
		//
		// ② 两个账号必须都 active 且未软删。friendships 两侧外键都指向
		//    accounts，对端目录还没同步过来时硬插会撞 23503，把整批好友同步
		//    打成红灯。而目录慢一步是**瞬时且可重试**的 —— 下一轮重放就会补上，
		//    所以这里不报错，只回 false。判据复用 accountActiveFilter 而不是
		//    手抄条件：准入规则只能有一处定义，否则将来加一种「不可交互」状态
		//    时，一定会漏掉这一处。
		//
		//    🔴 v0.49.4 补的一环：这里返回 false 之后，「事件该不该重试」
		//    必须由调用方按**同一个判据**判断（httpapi 的 bothAccountsUsable）。
		//    v0.49.3 那里只判「账号行在不在」，于是 pending 的账号被判成
		//    「已就绪」→ 回 200 → 事件 done → 自愈永久错过。两处判据不一致
		//    比没有判据更坏：它让 no-op 看起来像成功。
		//
		// ③ 至少一方必须是机器人。**这是安全边界，不是优化。**
		//
		//    把判据从「本地有一条 pending」放宽到「一行 friendships 都没有」，
		//    换掉的是「这件事在本地发生过」这个证据；而好友关系是所有私聊权限
		//    的根。若不加 ③，清单里任意一台节点只要签一条 accept(A,B)，就能把
		//    两个素不相识的真人变成好友 —— 那正是旧注释要挡的那件事。
		//
		//    ③ 把被换掉的证据补了回来：本分支的**唯一现实成因**是「机器人自动
		//    通过 + friend_requests 不参与联邦复制」。真人之间的 accept 一定对应
		//    一条真申请，而申请本身是会复制的（v0.37.0 把判据放宽到「两人之间
		//    任意一条 pending」正是为它），所以真人路径压根不需要自愈，回到
		//    「必须有 pending」的原严格度即可。加了 ③ 之后，伪造一条 accept
		//    也造不出真人之间的关系，最多造出「真人—机器人」，而机器人加好友
		//    本来就是自动通过的公开行为，不会泄露谁的隐私。
		var activeAccounts, botAccounts int
		// 一次往返拿两个计数（比拆成两条同样的事务内查询少一次来回）。
		// 两个计数的条件都是**故意**这样写的：
		//   · active 计数复用 accountActiveFilter，不手抄一份状态判断；
		//   · bot 计数**刻意不再叠加** accountActiveFilter —— 上一步已经确认
		//     两个账号都 active 且未软删，这里再叠一遍只是噪音（而且会让
		//     「为什么这条不写 active」变成后人反复怀疑的地方）。被禁用的机器人
		//     在 active 计数那一步就已经被拦下了。
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FILTER (WHERE `+accountActiveFilter+`),
			       count(*) FILTER (WHERE account_kind = 'bot')
			  FROM accounts WHERE id IN ($1, $2)`,
			requesterID, targetID).Scan(&activeAccounts, &botAccounts); err != nil {
			return false, fmt.Errorf("confirm remote accept: check accounts: %w", err)
		}
		if activeAccounts != 2 {
			// 对端目录还没到 / 账号被封或软删。这不是失败，是「还没轮到它」。
			return false, nil
		}
		if botAccounts == 0 {
			// 两个真人：必须有 pending，没有就不建。见上面 ③。
			return false, nil
		}
		healTag, err := tx.Exec(ctx, insertFriendshipPairIfAbsentSQL, requesterID, targetID)
		if err != nil {
			return false, fmt.Errorf("confirm remote accept: heal friendship: %w", err)
		}
		if healTag.RowsAffected() == 0 {
			// 关系行已经存在（多半是 dissolved；也可能是并发路径刚建好）。
			// 一行都不许动 —— 尤其不能把 dissolved 翻回 active。
			return false, nil
		}
		if err := tx.Commit(ctx); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := insertFriendshipPair(ctx, tx, requesterID, targetID); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// ResolveRemoteFriendRequest 把一条**待处理的申请**标成对端给出的结果（v0.24.0）。
//
// 两个用途共用一份实现，因为它们做的是同一件事 —— 改状态：
//   - reject：申请被对方拒了（本节点是申请人所在节点）；
//   - cancelled：申请人自己撤回了（本节点是被申请人所在节点）。
//
// 不动 friendships：这两种结果都不产生关系。已 accepted 的申请不会被改回来，
// 所以条件里必须有 `status = 'pending'`。
func (s *Store) ResolveRemoteFriendRequest(ctx context.Context, requesterID, targetID int64, status string) (bool, error) {
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	if status != "rejected" && status != "cancelled" {
		return false, nil
	}
	if requesterID <= 0 || targetID <= 0 || requesterID == targetID {
		return false, nil
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE friend_requests SET status = $3, handled_at = now()
		 WHERE from_id = $1 AND to_id = $2 AND status = 'pending'`,
		requesterID, targetID, status)
	if err != nil {
		return false, fmt.Errorf("resolve remote friend request: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// DissolveFriendship 删除好友（P2，置 status='dissolved' 保留历史）。
func (s *Store) DissolveFriendship(ctx context.Context, ownerID, friendID int64) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE friendships SET status = 'dissolved'
		 WHERE owner_id IN ($1,$2) AND friend_id IN ($1,$2) AND owner_id <> friend_id`,
		ownerID, friendID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetFriendAlias 设置「我给好友起的备注名」（v0.9.0）。
//
// 语义：
//   - 只改自己那一侧的 friendships 行（owner_id=本人），对方看到的仍是自己的备注；
//   - alias 为空串表示清除备注（表列 NOT NULL DEFAULT ''，无需 NULL 处理）；
//   - 非好友 / 关系已解除 → ErrNotFriend，handler 统一映射 404，不泄露关系状态。
//
// 备注名不进搜索索引：搜索走 accounts 的 username/nickname，本表不参与。
func (s *Store) SetFriendAlias(ctx context.Context, ownerID, friendID int64, alias string) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE friendships SET alias = $3
		 WHERE owner_id = $1 AND friend_id = $2 AND status = 'active'`,
		ownerID, friendID, alias)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFriend
	}
	return nil
}
