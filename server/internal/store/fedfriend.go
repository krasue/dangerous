// 好友关系跨节点同步（v0.24.0 / P2）。
//
// 设计取舍见迁移 0026 的注释。这里只强调三条落库规则：
//
//  1. **只接受 owner 属于对端的关系行**。owner 的归属节点对它负责；
//     让 n1 改写 n0 某人的好友列表，等于允许它替别人加好友。
//  2. **status 可以变（active / dissolved）**，所以是 upsert 而不是「只插不改」。
//     解除好友必须能跨节点生效，否则「拉黑"了还在收消息」。
//  3. **对账要删行**：这是唯一会把 friendships 行物理删掉的同步路径，
//     但删的只是「owner 属于对端的副本」，本节点用户自己的关系永远不在范围内。
package store

import (
	"context"
	"fmt"
	"time"
)

// FriendshipRow 是一条好友关系（owner 视角）。
type FriendshipRow struct {
	OwnerID   int64
	FriendID  int64
	Status    string
	CreatedAt time.Time
}

// listFriendshipsForNodeSQL 的 `a.home_node = $1` 是「只导出自己的」那条线。
// 少了它，本节点会把**别的节点用户**的好友列表也导出去 —— 对端据此就能
// 构建全网的社交图谱，而我们连"这条关系归谁管"都说不清。
const listFriendshipsForNodeSQL = `
		SELECT f.owner_id, f.friend_id, f.status, f.created_at
		  FROM friendships f
		  JOIN accounts a ON a.id = f.owner_id
		 WHERE a.home_node = $1
		   AND (f.owner_id > $2 OR (f.owner_id = $2 AND f.friend_id > $3))
		 ORDER BY f.owner_id, f.friend_id
		 LIMIT $4`

// ListFriendshipsForNode 按 (owner_id, friend_id) 键集分页，只列本节点自己用户的。
//
// 键集分页而不是 OFFSET：同步过程中对方随时可能加/删好友，
// OFFSET 分页会因此漏行或重复行，而键集分页只要求「键单调」这一点。
func (s *Store) ListFriendshipsForNode(ctx context.Context, nodeID int16,
	afterOwner, afterFriend int64, limit int) ([]FriendshipRow, bool, error) {
	if s == nil || s.pool == nil {
		return nil, false, ErrDisabled
	}
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, listFriendshipsForNodeSQL,
		nodeID, afterOwner, afterFriend, limit)
	if err != nil {
		return nil, false, fmt.Errorf("list friendships: %w", err)
	}
	defer rows.Close()
	out := make([]FriendshipRow, 0, limit)
	for rows.Next() {
		var r FriendshipRow
		if err := rows.Scan(&r.OwnerID, &r.FriendID, &r.Status, &r.CreatedAt); err != nil {
			return nil, false, fmt.Errorf("scan friendship: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate friendships: %w", err)
	}
	return out, len(out) == limit, nil
}

// upsertRemoteFriendshipSQL 的 WHERE EXISTS 是归属守卫：
// 只有「owner 确实属于这个对端」时才允许写。少了它，n1 能凭空给
// n0 的任意用户加好友 —— 而好友关系是所有私聊权限的根。
const upsertRemoteFriendshipSQL = `
		INSERT INTO friendships (owner_id, friend_id, status, created_at)
		SELECT $1, $2, $3, $4
		 WHERE EXISTS (SELECT 1 FROM accounts WHERE id = $1 AND home_node = $5)
		ON CONFLICT (owner_id, friend_id) DO UPDATE
		   SET status = EXCLUDED.status`

// UpsertRemoteFriendship 写入/更新一条远端好友关系。
// 返回 false 表示守卫拒绝（owner 不属于该对端）——调用方应记 warn 而不是重试。
func (s *Store) UpsertRemoteFriendship(ctx context.Context, peerNode int16, r FriendshipRow) (bool, error) {
	// 先判行本身的合法性，再看库在不在。
	//
	// 顺序有意为之：坏行无论库开没开都是坏行，先判它才能保证「这类行永远
	// 走不到 SQL」这件事与运行环境无关。反过来的话，单测里永远只能看到
	// ErrDisabled，而这层校验到底写没写对就没人验过。
	if r.OwnerID == r.FriendID || r.OwnerID <= 0 || r.FriendID <= 0 {
		return false, nil
	}
	switch r.Status {
	case "active", "dissolved":
	default:
		// 库里 CHECK 会拦，但拦在事务里就是 500；这里直接判掉并让调用方记 warn。
		return false, nil
	}
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	created := r.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	tag, err := s.pool.Exec(ctx, upsertRemoteFriendshipSQL,
		r.OwnerID, r.FriendID, r.Status, created, peerNode)
	if err != nil {
		return false, fmt.Errorf("upsert remote friendship: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// pruneRemoteFriendshipsSQL 删掉「对端已经没有、我们这边还留着」的副本。
//
// 🔴 范围严格限定 `a.home_node = $1`：本节点用户自己的好友关系永不在删除范围。
// 少了这个条件，一次不完整的拉取就会把所有人的好友列表清空 ——
// 而现象是「好友全没了」，比「同步不到」严重得多。
//
// 🔴 第二条守卫（v0.27.1）：**本地反过来还认为他们是好友时，不许删这条副本**。
//
// 成因是一段真实的时序，而不是数据不一致：
//  1. B 在 n1 点「同意」→ n1 的 AcceptFriendRequest 立刻写**双向两行**
//     （bob→alice 是自己的，alice→bob 是给接收端 ⑥ 校验用的镜像）；
//  2. n1 把 accept 事件推给 n0，n0 落库 a→b 需要一两秒（outbox 2s 一轮，
//     失败还要退避重试）；
//  3. 这中间的某个同步周期，n1 去拉 n0 的 friendships，n0 还没有 a→b；
//  4. 于是 prune 把刚写的那行镜像当「对端已解除」删掉。
//
// 后果不是「晚一点再同步回来」那么简单：这期间 A 发的消息到了 n1，
// ⑥ 判 AreFriends(a,b) 为假 → 403 not_friend，而 403 是**永久失败**，
// n0 的 outbox 不会重发 —— 第一条消息就这么没了，两边日志只有一行 warn。
//
// 判据选「反向那一行是否仍然 active」而不是「行是不是刚建的」：前者是
// 关系本身的状态，与两台的时钟、同步间隔、重试退避全都无关。而且它自愈 ——
// 真的解除时反向行会先变成 dissolved，守卫随之失效，下一轮照删不误。
const pruneRemoteFriendshipsSQL = `
		DELETE FROM friendships f
		 USING accounts a
		 WHERE a.id = f.owner_id
		   AND a.home_node = $1
		   AND NOT EXISTS (
		       SELECT 1
		         FROM friendships rev
		        WHERE rev.owner_id = f.friend_id
		          AND rev.friend_id = f.owner_id
		          AND rev.status = 'active')
		   AND NOT EXISTS (
		       SELECT 1
		         FROM unnest($2::bigint[], $3::bigint[]) AS k(owner_id, friend_id)
		        WHERE k.owner_id = f.owner_id AND k.friend_id = f.friend_id)`

// PruneRemoteFriendships 把本轮没拉到的远端关系副本删掉（对端已解除或删除）。
//
// keep 为空表示对端一条关系都没有：可能是真的（新社区），也可能是拉取失败。
// 调用方**只应在「完整拉完所有页」之后**调用它 —— 半份数据 prune 等于删库。
func (s *Store) PruneRemoteFriendships(ctx context.Context, peerNode int16, keep []FriendshipRow) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	owners := make([]int64, 0, len(keep))
	friends := make([]int64, 0, len(keep))
	for _, r := range keep {
		owners = append(owners, r.OwnerID)
		friends = append(friends, r.FriendID)
	}
	tag, err := s.pool.Exec(ctx, pruneRemoteFriendshipsSQL, peerNode, owners, friends)
	if err != nil {
		return 0, fmt.Errorf("prune remote friendships: %w", err)
	}
	return tag.RowsAffected(), nil
}

// countRemoteFriendshipsSQL 只数 active：验收关心的是「能互相发消息的关系」
// 有没有同步到位，dissolved 的副本留着是为了留痕，不该进数字。
const countRemoteFriendshipsSQL = `
		SELECT count(*) FROM friendships f
		  JOIN accounts a ON a.id = f.owner_id
		 WHERE a.home_node = $1 AND f.status = 'active'`

// CountRemoteFriendships 统计某对端在本地的副本数（验收用）。
func (s *Store) CountRemoteFriendships(ctx context.Context, peerNode int16) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	var n int64
	err := s.pool.QueryRow(ctx, countRemoteFriendshipsSQL, peerNode).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count remote friendships: %w", err)
	}
	return n, nil
}
