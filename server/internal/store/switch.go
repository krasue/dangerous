// 跨节点会话交接：把「用掉 jti」与「建 session」放进同一个事务（v0.25.0 / P3）。
//
// 为什么必须是同一个事务：这两件事要么都成，要么都不成。
//   - 先建 session 再记 jti：中间失败 → 票已作废但用户没拿到 token，只能重登；
//   - 先记 jti 再建 session：中间失败 → token 没发出去，而这张票永远不能再用。
// 更要紧的是重放：`ON CONFLICT DO NOTHING` 的 RowsAffected 就是「这次是不是
// 第一个用这张票的人」，把它和发 token 放在一个事务里，结论才不会被并发窗口打破。
package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// consumeSwitchTicketSQL 抢 jti。冲突即「有人先用过了」。
//
// 🔴 这里**故意不加 RETURNING 之外的花样**：靠 RowsAffected 判定，
// 而不是「先 SELECT 再 INSERT」——后者在并发下是典型的 TOCTOU。
const consumeSwitchTicketSQL = `
	INSERT INTO switch_ticket_uses (jti, account_id, from_node, to_node)
	VALUES ($1, $2, $3, $4)
	ON CONFLICT (jti) DO NOTHING`

const insertSwitchSessionSQL = `
	INSERT INTO sessions (account_id, token_hash, expires_at) VALUES ($1, $2, $3)`

// ConsumeSwitchTicket 兑换一张会话交接票。
//
// 返回 (false, nil) 表示这张票已经被用过了 —— 调用方按 401 处理，
// 且**不要**区分「重放」与「伪造」，否则等于告诉攻击者「你猜对了 jti」。
func (s *Store) ConsumeSwitchTicket(
	ctx context.Context,
	jti string,
	accountID int64,
	fromNode, toNode int16,
	tokenHash []byte,
	expiresAt time.Time,
) (bool, error) {
	// 入参先判：坏入参无论库开没开都是坏的；而且库关着时单测才验得到这层。
	// 🔴 from/to 只判负数。0 是合法节点号（本项目第五次踩这个坑的地方）。
	if jti == "" || accountID <= 0 || fromNode < 0 || toNode < 0 || len(tokenHash) == 0 {
		return false, errors.New("store: 交接票据入参非法")
	}
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("consume switch ticket: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, consumeSwitchTicketSQL, jti, accountID, fromNode, toNode)
	if err != nil {
		return false, fmt.Errorf("consume switch ticket: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// 票已用过：直接回滚，不留任何副作用。
		return false, nil
	}
	if _, err := tx.Exec(ctx, insertSwitchSessionSQL, accountID, tokenHash, expiresAt); err != nil {
		return false, fmt.Errorf("consume switch ticket: create session: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("consume switch ticket: %w", err)
	}
	return true, nil
}

// PruneSwitchTicketUses 清掉过期的兑换记录。
//
// 票据只有 60 秒有效，所以这张表的行只服务于「防重放窗口」。留 7 天足够
// 事后核对一次「谁在什么时候换了节点」，再长就只是白占空间。
func (s *Store) PruneSwitchTicketUses(ctx context.Context, olderThan time.Duration) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	if olderThan <= 0 {
		olderThan = 7 * 24 * time.Hour
	}
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM switch_ticket_uses WHERE used_at < now() - $1::interval`,
		fmt.Sprintf("%d seconds", int64(olderThan.Seconds())))
	if err != nil {
		return 0, fmt.Errorf("prune switch ticket uses: %w", err)
	}
	return tag.RowsAffected(), nil
}
