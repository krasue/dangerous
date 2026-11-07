package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// RoomAvatarRow 是 room_avatars 表一行（群头像元数据）。
//
// 与个人头像（avatars）分表存放：avatars.account_id 是 NOT NULL，
// 若给群复用同一张表就得塞一个假账号 ID，语义会被污染。
type RoomAvatarRow struct {
	ObjectKey string
	RoomID    int64
	Width     int
	Height    int
	ByteSize  int
	Mime      string
	SHA256    []byte
	CreatedAt time.Time
}

// InsertRoomAvatar 写入群头像元数据；旧头像对象由接口层在换新后删除。
func (s *Store) InsertRoomAvatar(ctx context.Context, a RoomAvatarRow) error {
	if s == nil || s.pool == nil {
		return ErrNotFound
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO room_avatars (object_key, room_id, width, height, byte_size, mime, sha256)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (object_key) DO NOTHING`,
		a.ObjectKey, a.RoomID, a.Width, a.Height, a.ByteSize, a.Mime, a.SHA256)
	return err
}

// GetRoomAvatar 按对象键查群头像元数据（含 room_id，用于对象路径）。
func (s *Store) GetRoomAvatar(ctx context.Context, objectKey string) (RoomAvatarRow, error) {
	var a RoomAvatarRow
	if s == nil || s.pool == nil {
		return a, ErrNotFound
	}
	err := s.pool.QueryRow(ctx, `
		SELECT object_key, room_id, width, height, byte_size, mime, sha256, created_at
		  FROM room_avatars WHERE object_key = $1`, objectKey,
	).Scan(&a.ObjectKey, &a.RoomID, &a.Width, &a.Height, &a.ByteSize,
		&a.Mime, &a.SHA256, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// DeleteRoomAvatarRecord 删除群头像元数据（对象文件删除由 Cleaner 队列负责）。
func (s *Store) DeleteRoomAvatarRecord(ctx context.Context, objectKey string) error {
	if s == nil || s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `DELETE FROM room_avatars WHERE object_key = $1`, objectKey)
	return err
}
