package store

import (
	"context"
	"fmt"
	"strings"
)

// RoomMemberBriefRow 是「@ 选择器」用的成员最小信息。
//
// 只带 @ 提及真正需要的字段：账号 id / username（@ 的目标就是这个原样字符串）/
// 昵称与头像（给人认）/ account_kind（前端据此打「AI」标识）/ 群内角色。
// 🔴 绝不带 phone_* / role（全局角色）/ status —— 群成员列表不是通讯录。
type RoomMemberBriefRow struct {
	ID           int64
	Username     string
	Nickname     string
	AvatarObject *string
	AccountKind  string
	Role         string
}

// SearchRoomMembers 在群内按关键字搜索活跃成员（v0.20.0，@ 选择器专用）。
//
// 为什么单独一条查询而不是复用 ListRoomMembers：
//   - 群成员上限 2000，全量下发会让每次 @ 都拖一条大响应；
//   - 选择器是「边打字边出候选」，需要 ILIKE 子串匹配 + 强制限流。
//
// 排序：按入群时间倒序（最近进群的人最可能被 @），同时间按 id 稳定排序。
// q 为空时退化为「最近加入的 N 个成员」，直接打开选择器也有内容可点。
func (s *Store) SearchRoomMembers(ctx context.Context, roomID int64, q string, limit int) ([]RoomMemberBriefRow, error) {
	out := make([]RoomMemberBriefRow, 0, 8)
	if s == nil || s.pool == nil || roomID <= 0 {
		return out, nil
	}
	if limit <= 0 {
		limit = 30
	}
	if limit > 50 {
		limit = 50
	}
	q = strings.TrimSpace(q)
	// ILIKE 的通配符必须转义：否则用户输入 "%" 就能把整群成员捞出来，
	// "_" 也会变成「任意单字符」，与用户以为的「关键字搜索」不符。
	pattern := ""
	if q != "" {
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
		pattern = "%" + esc + "%"
	}
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.username, a.nickname, a.avatar_object, a.account_kind, rm.role
		  FROM room_members rm
		  JOIN accounts a ON a.id = rm.account_id
		 WHERE rm.room_id = $1 AND rm.left_at IS NULL
		   AND a.account_status = 'active' AND a.deleted_at IS NULL
		   AND ($2 = '' OR a.nickname ILIKE $3 ESCAPE '\' OR a.username ILIKE $3 ESCAPE '\')
		 ORDER BY rm.joined_at DESC, a.id ASC
		 LIMIT $4`, roomID, q, pattern, limit)
	if err != nil {
		return nil, fmt.Errorf("search room members: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m RoomMemberBriefRow
		if err := rows.Scan(&m.ID, &m.Username, &m.Nickname, &m.AvatarObject,
			&m.AccountKind, &m.Role); err != nil {
			return nil, fmt.Errorf("scan room member brief: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
