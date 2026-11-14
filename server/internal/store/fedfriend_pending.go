// 孤儿好友关系的挂起 / 重放（迁移 0043）。
//
// ── 这张表解决的具体故障 ──
// 跨节点好友关系落库的前提是两端账号在本地都有行（friendships 有两个外键指向
// accounts）。不成立时 INSERT 报 23503，而**调用方原先把它当成致命错误**：
//
//	fedsync/friends.go 早期写法：if err != nil { return written, err }
//
// 于是一条引用了「还没同步过来的账号」的关系会中止整轮好友同步 ——
// 后面的页永远拉不到、PruneRemoteFriendships 永远执行不到，而且每一轮都
// 死在同一行。现象是那一端的好友关系永不更新，日志里每分钟一行 WARN。
//
// 这里提供「先挂起、能重放就重放」的存储能力，把 23503 从「致命」降级成
// 「排队」。判死与可见性的设计理由见 0043 迁移的文件头。
package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// PendingFriendship 是一条挂起的好友关系（对端已声明、本地还写不进去）。
type PendingFriendship struct {
	// PeerNode 是这条关系的来源对端。重放要带回去写 friendships 的副本。
	PeerNode int16
	// Row 是关系的原文（status / created_at 必须原样写回，不许在重放时改写成
	// active：那会把一条「对端已解除」的关系复活成好友）。
	Row FriendshipRow
	// FirstSeenAt 是首次挂起时间，也是 7 天判死的起点（不随重试刷新）。
	FirstSeenAt time.Time
	// LastTryAt 是最近一次尝试时间。
	LastTryAt time.Time
	// Attempts 是尝试次数（挂起 +1、重放失败 +1），只用于排查，不参与判死。
	Attempts int
	// State 是 pending / dead。
	State string
	// LastError 是最后一次失败原因的片段（最多 300 字符）。
	LastError string
}

// 挂起状态的两种取值。提成常量是为了让 fedsync 与测试都不用硬编码字符串。
const (
	FriendSuspensionPending = "pending"
	FriendSuspensionDead    = "dead"
)

// IsMissingAccountErr 判断这次失败是不是「引用的账号在本地还不存在」（23503）。
//
// 为什么单独一个导出的判据：调用方要靠它把「迟早会好的」与「彻底坏了」分开。
// 23503 之外的一切错误都必须**continue 之外**处理 —— 真实的库故障被当成
// 「挂起等一下」会静默积压，那比卡死更难查。
func IsMissingAccountErr(err error) bool {
	return isForeignKeyErr(err)
}

// maxSuspensionErrLen 是 last_error 的截断长度（按 rune 计）。
//
// 按 rune 而不是按 byte 截断：PostgreSQL 的 text 列拒收非法 UTF-8（22021），
// 而错误串里经常带中文。截在半个汉字上会让「记录失败原因」这一步自己失败，
// 于是挂起整行都写不进去 —— 又是回到修复前的形状。
const maxSuspensionErrLen = 300

func truncateSuspensionErr(msg string) string {
	r := []rune(msg)
	if len(r) <= maxSuspensionErrLen {
		return msg
	}
	return string(r[:maxSuspensionErrLen])
}

// suspendRemoteFriendshipSQL 把一条写不进去的关系记下来。
//
// 🔴 `state` 不在 DO UPDATE 的赋值列表里：这是一条**刻意的不写**。
// dead 是「等够了、已经可见地判死」，而同一对关系每一轮都会被对端重新声明一次；
// 如果这里跟着把 state 刷回 pending，判死就永远不成立 —— 一条脏行会在
// pending/dead 之间每轮翻一次，dead 计数永远看到 1 又永远归不了零，
// 运维会以为它在自愈。判死之后只能由「重放成功」把行删掉，不能靠重挂复活。
//
// attempts 在挂起与重放失败两处都会 +1：它只用于排查，语义是
// 「这条关系被我们碰过多少次」，与判死无关（判死只看 first_seen_at）。
const suspendRemoteFriendshipSQL = `
		INSERT INTO federation_friend_pending
			(peer_node, owner_id, friend_id, row_status, row_created_at,
			 first_seen_at, last_try_at, attempts, state, last_error)
		VALUES ($1, $2, $3, $4, $5, now(), now(), 1, 'pending', $6)
		ON CONFLICT (peer_node, owner_id, friend_id) DO UPDATE
		   SET row_status     = EXCLUDED.row_status,
		       row_created_at = EXCLUDED.row_created_at,
		       last_try_at    = now(),
		       attempts       = federation_friend_pending.attempts + 1,
		       last_error     = EXCLUDED.last_error`

// SuspendRemoteFriendship 挂起一条写不进去的关系（幂等：同一对关系只留一行）。
//
// cause 只取它的文本进 last_error；判据由调用方用 IsMissingAccountErr 先做，
// 这个函数不做「该不该挂起」的判断 —— 那种混在一起的分支最后一定错一处。
func (s *Store) SuspendRemoteFriendship(ctx context.Context, peerNode int16,
	r FriendshipRow, cause error) error {
	// 坏行无论库在不在都是坏行：先判掉，保证这类行永远走不到 SQL。
	// 与 UpsertRemoteFriendship 的顺序一致（理由见那里的注释）。
	if r.OwnerID == r.FriendID || r.OwnerID <= 0 || r.FriendID <= 0 {
		return nil
	}
	switch r.Status {
	case "active", "dissolved":
	default:
		return nil
	}
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	created := r.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	msg := ""
	if cause != nil {
		msg = truncateSuspensionErr(cause.Error())
	}
	if _, err := s.pool.Exec(ctx, suspendRemoteFriendshipSQL,
		peerNode, r.OwnerID, r.FriendID, r.Status, created, msg); err != nil {
		return fmt.Errorf("suspend remote friendship %d→%d: %w", r.OwnerID, r.FriendID, err)
	}
	return nil
}

// listRemoteFriendshipSuspensionsSQL 取「现在就可能写得进去」的挂起行。
//
// 两个 EXISTS 是重放的**准入条件**，不是优化：
//   - owner 必须存在**且属于该对端** —— 与 UpsertRemoteFriendship 的归属守卫
//     同一条判据，否则重放会被守卫拒掉（ok=false），白白每分钟试一次；
//   - friend 必须存在（不限 home_node）—— 跨节点好友关系里 friend 本来
//     就应该是本地用户，但第三方节点的关系也可能先到，所以只判存在。
//
// state 允许 dead：判死的含义是「不再盲试、进告警」，不是「埋掉一条还能修好的
// 数据」。账号真到了仍然要能自愈 —— 否则一个关机一周的对端回来之后，
// 那些关系就永久停在 dead，而唯一的补救手段是人工改库。
const listRemoteFriendshipSuspensionsSQL = `
		SELECT p.peer_node, p.owner_id, p.friend_id, p.row_status, p.row_created_at,
		       p.first_seen_at, p.last_try_at, p.attempts, p.state, p.last_error
		  FROM federation_friend_pending p
		 WHERE p.peer_node = $1
		   AND p.state IN ('pending','dead')
		   AND EXISTS (SELECT 1 FROM accounts o
		                WHERE o.id = p.owner_id AND o.home_node = p.peer_node)
		   AND EXISTS (SELECT 1 FROM accounts f WHERE f.id = p.friend_id)
		 ORDER BY p.first_seen_at, p.friend_id
		 LIMIT $2`

// ListRemoteFriendshipSuspensions 取某个对端「现在就该重放」的挂起行。
//
// limit <= 0 或 > 1000 时按 200 处理：重放发生在同步轮里，一轮不能因为
// 挂起表被灌满就把这轮拖到超时。剩下的下一轮继续。
func (s *Store) ListRemoteFriendshipSuspensions(ctx context.Context,
	peerNode int16, limit int) ([]PendingFriendship, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDisabled
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := s.pool.Query(ctx, listRemoteFriendshipSuspensionsSQL, peerNode, limit)
	if err != nil {
		return nil, fmt.Errorf("list friend suspensions: %w", err)
	}
	defer rows.Close()
	out := make([]PendingFriendship, 0, limit)
	for rows.Next() {
		var p PendingFriendship
		if err := rows.Scan(&p.PeerNode, &p.Row.OwnerID, &p.Row.FriendID,
			&p.Row.Status, &p.Row.CreatedAt, &p.FirstSeenAt, &p.LastTryAt,
			&p.Attempts, &p.State, &p.LastError); err != nil {
			return nil, fmt.Errorf("scan friend suspension: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate friend suspensions: %w", err)
	}
	return out, nil
}

// resolveRemoteFriendshipSuspensionSQL 删掉一条已经落地的挂起行。
//
// 带上 peer_node：id 是全局的唯一没错，但「这条关系属于哪个对端」必须由 SQL
// 断言 —— 否则一个对端的重放能顺手删掉另一个对端的挂起行，
// 那条关系就再也不会被重试，且没有任何痕迹。
const resolveRemoteFriendshipSuspensionSQL = `
		DELETE FROM federation_friend_pending
		 WHERE peer_node = $1 AND owner_id = $2 AND friend_id = $3`

// ResolveRemoteFriendshipSuspension 删掉一条挂起行（重放成功或判定永不该写）。
// 返回是否真的删到了行。
func (s *Store) ResolveRemoteFriendshipSuspension(ctx context.Context,
	peerNode int16, ownerID, friendID int64) (bool, error) {
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	tag, err := s.pool.Exec(ctx, resolveRemoteFriendshipSuspensionSQL,
		peerNode, ownerID, friendID)
	if err != nil {
		return false, fmt.Errorf("resolve friend suspension: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// touchRemoteFriendshipSuspensionSQL 记一次「试过但还是不行」。
//
// 🔴 不碰 state、不碰 first_seen_at：
//   - state 不在赋值里 → 判死的行不会因为重放失败而变回 pending（理由见
//     suspendRemoteFriendshipSQL 的注释）；
//   - first_seen_at 不动 → 判死起点不会被重试无限推后，否则一条每轮都在
//     重试的坏行永远到不了 7 天。
const touchRemoteFriendshipSuspensionSQL = `
		UPDATE federation_friend_pending
		   SET last_try_at = now(),
		       attempts    = attempts + 1,
		       last_error  = $4
		 WHERE peer_node = $1 AND owner_id = $2 AND friend_id = $3`

// TouchRemoteFriendshipSuspension 记录一次重放失败（不改变挂起/判死状态）。
func (s *Store) TouchRemoteFriendshipSuspension(ctx context.Context,
	peerNode int16, ownerID, friendID int64, cause error) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	msg := ""
	if cause != nil {
		msg = truncateSuspensionErr(cause.Error())
	}
	if _, err := s.pool.Exec(ctx, touchRemoteFriendshipSuspensionSQL,
		peerNode, ownerID, friendID, msg); err != nil {
		return fmt.Errorf("touch friend suspension: %w", err)
	}
	return nil
}

// expireRemoteFriendshipSuspensionsSQL 把等够了的挂起行标成 dead。
//
// `$1` 是秒数（调用方传 friendSuspensionTTL 的秒），用 make_interval 而不是
// 拼 `interval '7 days'` 字符串：拼字符串意味着这个阈值有两个真源（Go 常量与
// SQL 文本），而两边对不上时的表现是「代码里写 7 天、库里按 1 天判死」，
// 一眼看不出来。
//
// 只动 state='pending'：已经 dead 的行不该被反复 UPDATE（每次都会写 WAL、
// 刷新 dead_at 之外什么都没变）。
const expireRemoteFriendshipSuspensionsSQL = `
		UPDATE federation_friend_pending
		   SET state = 'dead', dead_at = now()
		 WHERE state = 'pending'
		   AND first_seen_at < now() - make_interval(secs => $1::double precision)`

// ExpireRemoteFriendshipSuspensions 把挂起超过 olderThan 的行标成 dead，返回条数。
//
// 到期**只标死、不删行**：删了就没人知道这里曾经丢过一条关系，而 dead 计数
// 是运维唯一能发现「这台机器上有人好友关系一直没同步上」的入口。
func (s *Store) ExpireRemoteFriendshipSuspensions(ctx context.Context,
	olderThan time.Duration) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	if olderThan <= 0 {
		return 0, errors.New("store: 判死阈值必须为正")
	}
	tag, err := s.pool.Exec(ctx, expireRemoteFriendshipSuspensionsSQL,
		olderThan.Seconds())
	if err != nil {
		return 0, fmt.Errorf("expire friend suspensions: %w", err)
	}
	return tag.RowsAffected(), nil
}

// countRemoteFriendshipSuspensionsSQL 一条 SQL 两个计数。
//
// 分开数而不是只数总数：pending 是「还在等，正常」，dead 是「等够了，要人看」。
// 合成一个数字的话，一条 7 天前就该处理的孤儿会淹没在正常的等待里。
const countRemoteFriendshipSuspensionsSQL = `
		SELECT count(*) FILTER (WHERE state = 'pending'),
		       count(*) FILTER (WHERE state = 'dead')
		  FROM federation_friend_pending`

// CountRemoteFriendshipSuspensions 返回（等待中，已判死）两个计数。
//
// 供同步状态接口暴露：这是「可见地清掉」里的「可见」那一半 ——
// 只在日志里 WARN 一次是不够的，日志会被轮转、会被忽略，
// 而一个能随时读到的数字才有人盯。
func (s *Store) CountRemoteFriendshipSuspensions(ctx context.Context) (pending, dead int64, err error) {
	if s == nil || s.pool == nil {
		return 0, 0, ErrDisabled
	}
	if err := s.pool.QueryRow(ctx, countRemoteFriendshipSuspensionsSQL).
		Scan(&pending, &dead); err != nil {
		return 0, 0, fmt.Errorf("count friend suspensions: %w", err)
	}
	return pending, dead, nil
}
