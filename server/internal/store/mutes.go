package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// 禁言域业务错误。
var (
	ErrSelfMute        = errors.New("cannot mute self")
	ErrInvalidDuration = errors.New("invalid duration")
	ErrMuteForbidden   = errors.New("mute forbidden")
)

// MuteRow 是 mutes 表一行。MuteUntil=nil 表示永久。
type MuteRow struct {
	ID        int64
	AccountID int64
	Scope     string
	RoomID    *int64
	MuteUntil *time.Time
	Reason    string
	CreatedBy int64
	CreatedAt time.Time
	// 后台列表要显示「谁被禁言」，只丢一个账号 ID 管理员没法看（v0.12.0）。
	// 这两项只在 ListMutes 的 LEFT JOIN 里填，其余查询留零值。
	Username     string
	Nickname     string
	AvatarObject *string
}

// EffectiveMute 判定式查询（§8.8 #8）：全局优先；
// 「存在行 AND (mute_until IS NULL OR mute_until > now())」才有效，到期自动解禁、无需定时任务。
// scope: "global" 查所有私聊 + 所有房间；"room" 只查指定房间。
func (s *Store) EffectiveMute(ctx context.Context, accountID int64, roomID *int64) (*MuteRow, error) {
	if s == nil || s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, account_id, scope, room_id, mute_until, reason, created_by, created_at
		  FROM mutes
		 WHERE account_id = $1
		   AND (mute_until IS NULL OR mute_until > now())
		   AND (scope = 'global' OR (scope = 'room' AND room_id = $2))
		 ORDER BY CASE WHEN scope='global' THEN 0 ELSE 1 END,
		          CASE WHEN mute_until IS NULL THEN 0 ELSE 1 END,
		          mute_until DESC NULLS FIRST
		 LIMIT 1`, accountID, roomID)
	if err != nil {
		return nil, fmt.Errorf("query effective mute: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var m MuteRow
	if err := rows.Scan(&m.ID, &m.AccountID, &m.Scope, &m.RoomID, &m.MuteUntil,
		&m.Reason, &m.CreatedBy, &m.CreatedAt); err != nil {
		return nil, err
	}
	return &m, nil
}

// SetMuteParams 是设置禁言入参。MuteUntil=nil 永久；重复禁言取较晚到期（NULL 永久最晚）。
type SetMuteParams struct {
	AccountID int64
	Scope     string
	RoomID    *int64
	MuteUntil *time.Time
	Reason    string
	CreatedBy int64
}

// SetMute 写入 / 加强禁言，返回最终生效行。
// 同一 (account, scope, room) 只有一行（0004 唯一部分索引），用事务内
// SELECT FOR UPDATE + INSERT/UPDATE 实现，避免裸 ON CONFLICT DO NOTHING。
// 重复禁言取较晚到期：新为永久 → 永久；旧为永久 → 保持；否则取较大时间。
func (s *Store) SetMute(ctx context.Context, p SetMuteParams) (MuteRow, error) {
	var m MuteRow
	if s == nil || s.pool == nil {
		return m, ErrMuteForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return m, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	err = tx.QueryRow(ctx, `
		SELECT id, account_id, scope, room_id, mute_until, reason, created_by, created_at
		  FROM mutes
		 WHERE account_id = $1 AND scope = $2 AND room_id IS NOT DISTINCT FROM $3
		 FOR UPDATE`, p.AccountID, p.Scope, p.RoomID,
	).Scan(&m.ID, &m.AccountID, &m.Scope, &m.RoomID, &m.MuteUntil,
		&m.Reason, &m.CreatedBy, &m.CreatedAt)

	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `
			INSERT INTO mutes (account_id, scope, room_id, mute_until, reason, created_by)
			VALUES ($1,$2,$3,$4,$5,$6)
			RETURNING id, account_id, scope, room_id, mute_until, reason, created_by, created_at`,
			p.AccountID, p.Scope, p.RoomID, p.MuteUntil, p.Reason, p.CreatedBy,
		).Scan(&m.ID, &m.AccountID, &m.Scope, &m.RoomID, &m.MuteUntil,
			&m.Reason, &m.CreatedBy, &m.CreatedAt)
		if err != nil {
			return m, err
		}
		return m, tx.Commit(ctx)
	}
	if err != nil {
		return m, err
	}

	// 计算最终到期：取较晚者（NULL 永久最晚）。
	final := m.MuteUntil
	switch {
	case p.MuteUntil == nil:
		final = nil
	case final == nil:
		final = nil // 已是永久
	case p.MuteUntil.After(*final):
		final = p.MuteUntil
	}
	err = tx.QueryRow(ctx, `
		UPDATE mutes SET mute_until = $2, reason = $3, created_by = $4, created_at = now()
		 WHERE id = $1
		 RETURNING id, account_id, scope, room_id, mute_until, reason, created_by, created_at`,
		m.ID, final, p.Reason, p.CreatedBy,
	).Scan(&m.ID, &m.AccountID, &m.Scope, &m.RoomID, &m.MuteUntil,
		&m.Reason, &m.CreatedBy, &m.CreatedAt)
	if err != nil {
		return m, err
	}
	return m, tx.Commit(ctx)
}

// Unmute 解禁（删除行；判定式下删除即立刻生效），返回被解禁账号 ID 供 WS 通知。
func (s *Store) Unmute(ctx context.Context, muteID int64) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrNotFound
	}
	var accountID int64
	err := s.pool.QueryRow(ctx, `
		DELETE FROM mutes WHERE id = $1 RETURNING account_id`, muteID).Scan(&accountID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return accountID, err
}

// ListMutes 列出有效禁言（可按账号 / 房间过滤；过期的行仍保留但标注为不生效，
// 这里只返回尚未到期的行，符合「判定式自动解禁」的视图语义）。
func (s *Store) ListMutes(ctx context.Context, accountID int64, roomID *int64) ([]MuteRow, error) {
	out := make([]MuteRow, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT m.id, m.account_id, m.scope, m.room_id, m.mute_until, m.reason, m.created_by, m.created_at,
		       COALESCE(a.username, ''), COALESCE(a.nickname, ''), a.avatar_object
		  FROM mutes m
		  LEFT JOIN accounts a ON a.id = m.account_id
		 WHERE ($1 = 0 OR m.account_id = $1)
		   AND ($2::bigint IS NULL OR m.room_id = $2)
		   AND (m.mute_until IS NULL OR m.mute_until > now())
		 ORDER BY m.created_at DESC LIMIT 200`, accountID, roomID)
	if err != nil {
		return nil, fmt.Errorf("list mutes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var m MuteRow
		if err := rows.Scan(&m.ID, &m.AccountID, &m.Scope, &m.RoomID, &m.MuteUntil,
			&m.Reason, &m.CreatedBy, &m.CreatedAt,
			&m.Username, &m.Nickname, &m.AvatarObject); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// IsAccountMuted 供管理用户列表标注 muted 字段。
func (s *Store) IsAccountMuted(ctx context.Context, accountID int64) (bool, *time.Time, error) {
	m, err := s.EffectiveMute(ctx, accountID, nil)
	if err != nil || m == nil {
		return false, nil, err
	}
	return true, m.MuteUntil, nil
}
