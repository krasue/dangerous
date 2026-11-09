package store

import (
	"context"
	"fmt"
)

// MentionRow 是一条「谁在哪条消息里被 @ 了」（v0.20.0，迁移 0019）。
//
// 只存标识符，不存任何正文：@ 的语义是「点名」，正文始终由 messages 的密文承担。
type MentionRow struct {
	MessageID string // 对外 ID（msg_xxx）
	AccountID int64
	Username  string
}

// ResolveMentionedMembers 在指定群里把用户名解析成 account_id，忽略非成员/已退群/已删除账号。
//
// 语义与 bot.ResolveBotsByUsernames 对齐（同一套「@ 就是原始 username」的假设）：
//   - 精确匹配 accounts.username（**区分大小写**），不用 username_norm ——
//     被 @ 的人是从候选列表里点出来的，username 原样回填，不会手打出归一化差异；
//     用 username_norm 反而会把 @Alice 与 @alice 合并成同一个人，制造错误点名；
//   - 必须仍是活跃成员（rm.left_at IS NULL）且账号可用（active 且未软删），
//     否则「@ 了一个已退群的人」会产出永远送不到的提及与推送；
//   - 返回顺序与入参 usernames 一致（同名的重复项只出现一次），
//     便于调用方按顺序取前 N 与「被 @ 的未读」对齐。
func (s *Store) ResolveMentionedMembers(ctx context.Context, roomID int64, usernames []string) ([]int64, error) {
	out := make([]int64, 0, len(usernames))
	if s == nil || s.pool == nil || roomID <= 0 || len(usernames) == 0 {
		return out, nil
	}
	// 去重后查一次：ANY($2) 对重复值不敏感，但入参重复会让结果映射变得含糊。
	uniq := make([]string, 0, len(usernames))
	seen := make(map[string]bool, len(usernames))
	for _, name := range usernames {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		uniq = append(uniq, name)
	}
	if len(uniq) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.username
		  FROM accounts a
		  JOIN room_members rm ON rm.account_id = a.id AND rm.room_id = $1
		 WHERE rm.left_at IS NULL
		   AND a.username = ANY($2)
		   AND a.account_status = 'active' AND a.deleted_at IS NULL`,
		roomID, uniq)
	if err != nil {
		return nil, fmt.Errorf("resolve mentioned members: %w", err)
	}
	defer rows.Close()
	byName := make(map[string]int64, len(uniq))
	for rows.Next() {
		var id int64
		var username string
		if err := rows.Scan(&id, &username); err != nil {
			return nil, fmt.Errorf("scan mentioned member: %w", err)
		}
		byName[username] = id
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 按入参顺序回收，保证「按 @ 出现顺序取前 N」的语义（与机器人触发一致）。
	for _, name := range uniq {
		if id, ok := byName[name]; ok {
			out = append(out, id)
		}
	}
	return out, nil
}

// ListMessageMentions 批量取一页消息的提及（**一次查询**，禁止在循环里单查）。
//
// 返回 map[message_id][]MentionRow；没有提及的消息不会出现在 map 里。
// 排序按 account_id 升序，保证同一页多次渲染顺序稳定（避免 @ 列表跳动）。
func (s *Store) ListMessageMentions(ctx context.Context, messageIDs []string) (map[string][]MentionRow, error) {
	out := make(map[string][]MentionRow, len(messageIDs))
	if s == nil || s.pool == nil || len(messageIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT m.message_id, m.account_id, a.username
		  FROM message_mentions m
		  JOIN accounts a ON a.id = m.account_id
		 WHERE m.message_id = ANY($1)
		 ORDER BY m.message_id, m.account_id`, messageIDs)
	if err != nil {
		return nil, fmt.Errorf("list message mentions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r MentionRow
		if err := rows.Scan(&r.MessageID, &r.AccountID, &r.Username); err != nil {
			return nil, fmt.Errorf("scan message mention: %w", err)
		}
		out[r.MessageID] = append(out[r.MessageID], r)
	}
	return out, rows.Err()
}

// GetMessagesByPublicIDs 按对外 message_id 批量取消息行（引用块回填用）。
//
// 查不到的被引用消息（原消息已被硬删 / 已被清理）不会出现在 map 里 ——
// 调用方据此把引用块降级为「原消息已删除」，绝不因为一条历史引用让整页 500。
func (s *Store) GetMessagesByPublicIDs(ctx context.Context, messageIDs []string) (map[string]MessageRow, error) {
	out := make(map[string]MessageRow, len(messageIDs))
	if s == nil || s.pool == nil || len(messageIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+messageColumns+`
		  FROM messages m
		 WHERE m.message_id = ANY($1)`, messageIDs)
	if err != nil {
		return nil, fmt.Errorf("get quoted messages: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m MessageRow
		if err := rows.Scan(scanMessageRow(&m)...); err != nil {
			return nil, fmt.Errorf("scan quoted message: %w", err)
		}
		out[m.MessageID] = m
	}
	return out, rows.Err()
}
