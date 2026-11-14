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
// 幂等：重复事件只会命中已 accepted 的申请（RowsAffected=0），
// 而 insertFriendshipPair 是 ON CONFLICT DO UPDATE，重复执行结果一致。
//
// 🔴 建立关系**必须**以「真有一条待处理的申请」为前提。少了这个前提，
// 任何一台同域节点推一条 accept 就能把两个毫无关系的人变成好友
// （而好友关系是所有私聊权限的根）—— 签名只证明「是清单里那台机器发的」，
// 不证明「它说的这件事发生过」。没有待处理申请时只回 false，不建关系。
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
		// 没有待处理申请，或早就处理过。两种情况都不该新建关系，
		// 也不该报错 —— 复制的事件重放会落到这里。
		return false, nil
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
