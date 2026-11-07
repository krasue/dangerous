package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// DeviceRow 是 devices 表一行。
type DeviceRow struct {
	ID         int64
	AccountID  int64
	DeviceKey  string
	Name       string
	LastSeenAt time.Time
	RevokedAt  *time.Time
}

// UpsertDevice 按 (account_id, device_key) 注册 / 刷新设备，返回数值 device_id。
// WS 握手时调用；device_key 是客户端稳定 UUID（localStorage），不上送长期 token。
func (s *Store) UpsertDevice(ctx context.Context, accountID int64, deviceKey string) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrNotFound
	}
	var id int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO devices (account_id, device_key, last_seen_at)
		VALUES ($1, $2, now())
		ON CONFLICT (account_id, device_key) DO UPDATE
		   SET last_seen_at = now(), revoked_at = NULL
		RETURNING id`, accountID, deviceKey).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("upsert device: %w", err)
	}
	return id, nil
}

// GetDeviceIDByKey 把 WS 连接的 device_key 映射为数值 device_id（补推 / ACK 用）。
func (s *Store) GetDeviceIDByKey(ctx context.Context, accountID int64, deviceKey string) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrNotFound
	}
	var id int64
	err := s.pool.QueryRow(ctx, `
		SELECT id FROM devices
		 WHERE account_id = $1 AND device_key = $2 AND revoked_at IS NULL`,
		accountID, deviceKey).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

// DeviceKeyByID 把数值 device_id 反查 device_key（在线推送定位连接用）。
func (s *Store) DeviceKeyByID(ctx context.Context, deviceID int64) (string, error) {
	if s == nil || s.pool == nil {
		return "", ErrNotFound
	}
	var key string
	err := s.pool.QueryRow(ctx,
		`SELECT device_key FROM devices WHERE id = $1 AND revoked_at IS NULL`, deviceID,
	).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return key, err
}

// ListActiveDeviceIDs 列出账号集合的未吊销设备数值 ID（逐设备送达行用）。
func (s *Store) ListActiveDeviceIDs(ctx context.Context, accountIDs []int64) (map[int64][]int64, error) {
	out := make(map[int64][]int64, len(accountIDs))
	if s == nil || s.pool == nil || len(accountIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, account_id FROM devices
		 WHERE account_id = ANY($1) AND revoked_at IS NULL ORDER BY id`, accountIDs)
	if err != nil {
		return nil, fmt.Errorf("list active devices: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, accountID int64
		if err := rows.Scan(&id, &accountID); err != nil {
			return nil, fmt.Errorf("scan device: %w", err)
		}
		out[accountID] = append(out[accountID], id)
	}
	return out, rows.Err()
}

// ListDevices 列出账号全部设备（含已吊销，管理视图）。
func (s *Store) ListDevices(ctx context.Context, accountID int64) ([]DeviceRow, error) {
	out := make([]DeviceRow, 0)
	if s == nil || s.pool == nil {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, account_id, device_key, name, last_seen_at, revoked_at
		  FROM devices WHERE account_id = $1 ORDER BY id`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d DeviceRow
		if err := rows.Scan(&d.ID, &d.AccountID, &d.DeviceKey, &d.Name,
			&d.LastSeenAt, &d.RevokedAt); err != nil {
			return nil, fmt.Errorf("scan device row: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// RevokeDevice 吊销本账号的指定设备（软吊销，保留送达历史）。
func (s *Store) RevokeDevice(ctx context.Context, accountID, deviceID int64) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE devices SET revoked_at = now()
		 WHERE id = $1 AND account_id = $2 AND revoked_at IS NULL`, deviceID, accountID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
