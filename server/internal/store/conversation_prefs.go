package store

import (
	"context"
	"fmt"
	"time"
)

// ConversationPref 是「我」对某个会话的本地偏好（v0.13.0，迁移 0014）。
//
// 与 mutes 的区别必须守住：
//   - mutes 是管理员禁言，限制我发消息；
//   - 这里是纯阅读偏好，只影响我自己的排序与角标，不限制任何人、也不被别人看到。
type ConversationPref struct {
	ConversationKey string
	// Pinned 表示是否置顶。
	Pinned bool
	// PinnedAt 是置顶时刻：置顶区内部按它倒序（最近置顶的在前）。未置顶为 nil。
	PinnedAt *time.Time
	Muted    bool
}

// ListConversationPrefs 返回该账号全部会话偏好。
//
// 返回 map 而不是切片：会话列表要按 conversation_key 逐个查「置顶了吗」，
// 用 map 一次 O(1) 命中，避免在 50 个会话上做 50 次查询。
func (s *Store) ListConversationPrefs(ctx context.Context, accountID int64) (map[string]ConversationPref, error) {
	out := make(map[string]ConversationPref)
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT conversation_key, (pinned_at IS NOT NULL), pinned_at, muted
		  FROM conversation_prefs WHERE account_id = $1`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list conversation prefs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var p ConversationPref
		if err := rows.Scan(&p.ConversationKey, &p.Pinned, &p.PinnedAt, &p.Muted); err != nil {
			return nil, fmt.Errorf("scan conversation pref: %w", err)
		}
		out[p.ConversationKey] = p
	}
	return out, rows.Err()
}

// SetConversationPref 增量更新置顶 / 免打扰：nil 表示该项不改。
//
// 用 COALESCE + CASE 在一条 upsert 里表达「只改传了的字段」：
// 不先读再写，就不会出现两个并发请求互相覆盖的窗口。
//
// 置顶时间只在「从未置顶 → 置顶」时写一次（COALESCE(pinned_at, now())），
// 重复点置顶不会把它的位置又顶到最前面 —— 与微信一致。
func (s *Store) SetConversationPref(ctx context.Context, accountID int64, key string,
	pinned, muted *bool) (ConversationPref, error) {
	var p ConversationPref
	if s == nil || s.pool == nil {
		return p, fmt.Errorf("database not configured")
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO conversation_prefs (account_id, conversation_key, pinned_at, muted, updated_at)
		VALUES ($1, $2,
		        CASE WHEN $3::bool THEN now() ELSE NULL END,
		        COALESCE($4::bool, FALSE),
		        now())
		ON CONFLICT (account_id, conversation_key) DO UPDATE
		   SET pinned_at = CASE
		         WHEN $3::bool IS NULL THEN conversation_prefs.pinned_at
		         WHEN $3::bool THEN COALESCE(conversation_prefs.pinned_at, now())
		         ELSE NULL END,
		       muted = COALESCE($4::bool, conversation_prefs.muted),
		       updated_at = now()
		RETURNING conversation_key, (pinned_at IS NOT NULL), pinned_at, muted`,
		accountID, key, pinned, muted,
	).Scan(&p.ConversationKey, &p.Pinned, &p.PinnedAt, &p.Muted)
	if err != nil {
		return p, fmt.Errorf("set conversation pref: %w", err)
	}
	return p, nil
}
