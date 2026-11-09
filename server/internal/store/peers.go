package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// PeerSyncState 是对端在本地的同步进度（v0.23.0，表 federation_peers）。
//
// 这里**只放进度**，不放节点身份（地址 / 公钥 / realm）：那些一律以已签名的
// 清单为准。两处都存身份，早晚会打架，而打架时没有任何办法判断该信哪个。
type PeerSyncState struct {
	NodeID     int16
	Cursor     int64
	Digest     string
	LastSyncAt *time.Time
	LastError  string
	FailCount  int
}

// GetPeerState 读一个对端的进度。没有记录返回 ErrNotFound（首次同步的正常状态）。
func (s *Store) GetPeerState(ctx context.Context, nodeID int16) (PeerSyncState, error) {
	var st PeerSyncState
	if s == nil || s.pool == nil {
		return st, ErrDisabled
	}
	err := s.pool.QueryRow(ctx, `
		SELECT node_id, cursor, digest, last_sync_at, last_error, fail_count
		  FROM federation_peers WHERE node_id = $1`, nodeID).
		Scan(&st.NodeID, &st.Cursor, &st.Digest, &st.LastSyncAt, &st.LastError, &st.FailCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return PeerSyncState{NodeID: nodeID}, ErrNotFound
	}
	if err != nil {
		return st, fmt.Errorf("get peer state %d: %w", nodeID, err)
	}
	return st, nil
}

// ListPeerStates 列出全部对端进度（运维面板与验收用）。
func (s *Store) ListPeerStates(ctx context.Context) ([]PeerSyncState, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDisabled
	}
	rows, err := s.pool.Query(ctx, `
		SELECT node_id, cursor, digest, last_sync_at, last_error, fail_count
		  FROM federation_peers ORDER BY node_id`)
	if err != nil {
		return nil, fmt.Errorf("list peer states: %w", err)
	}
	defer rows.Close()
	out := make([]PeerSyncState, 0, 8)
	for rows.Next() {
		var st PeerSyncState
		if err := rows.Scan(&st.NodeID, &st.Cursor, &st.Digest, &st.LastSyncAt,
			&st.LastError, &st.FailCount); err != nil {
			return nil, fmt.Errorf("scan peer state: %w", err)
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// SavePeerProgress 记录一次成功同步：推进游标、记下对端摘要、清空失败计数。
//
// 清空 fail_count 而不是减一：能连续失败多次说明是持续性问题，
// 一次成功就说明环境恢复了。留着历史计数只会让「这个对端到底健不健康」
// 变成一道需要翻日志的算术题。
func (s *Store) SavePeerProgress(ctx context.Context, nodeID int16, cursor int64, digest string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO federation_peers (node_id, cursor, digest, last_sync_at, last_error, fail_count)
		VALUES ($1, $2, $3, now(), '', 0)
		ON CONFLICT (node_id) DO UPDATE
		   SET cursor = EXCLUDED.cursor,
		       digest = EXCLUDED.digest,
		       last_sync_at = now(),
		       last_error = '',
		       fail_count = 0,
		       updated_at = now()`, nodeID, cursor, digest)
	if err != nil {
		return fmt.Errorf("save peer progress %d: %w", nodeID, err)
	}
	return nil
}

// SavePeerError 记录一次失败。游标不动 —— 失败的那一段下次会重拉，
// 推进游标就等于永久跳过这批数据。
func (s *Store) SavePeerError(ctx context.Context, nodeID int16, msg string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	if len(msg) > 500 {
		msg = msg[:500] // 只留够判断的片段，别把整段堆栈反复写进库
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO federation_peers (node_id, cursor, digest, last_error, fail_count)
		VALUES ($1, 0, '', $2, 1)
		ON CONFLICT (node_id) DO UPDATE
		   SET last_error = EXCLUDED.last_error,
		       fail_count = federation_peers.fail_count + 1,
		       updated_at = now()`, nodeID, msg)
	if err != nil {
		return fmt.Errorf("save peer error %d: %w", nodeID, err)
	}
	return nil
}

// ResetPeerCursor 把游标归零，强制下一轮走全量。
//
// 什么时候需要：对端报的摘要有变化、但增量拉取拿不到新行（触发器漏跑、
// 有人直接改库、或对端换过库）。这时增量已经不可信，只能整份重来。
func (s *Store) ResetPeerCursor(ctx context.Context, nodeID int16) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE federation_peers
		   SET cursor = 0, digest = '', updated_at = now()
		 WHERE node_id = $1`, nodeID)
	if err != nil {
		return fmt.Errorf("reset peer cursor %d: %w", nodeID, err)
	}
	return nil
}
