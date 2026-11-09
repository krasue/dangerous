package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qclaw/dangerous/internal/federation"
)

// SaveManifest 落一版已签名的清单。rev 已存在时覆盖（同一 rev 重新签发的情形，
// 例如补签一个节点）。调用方负责保证 rev 单调。
func (s *Store) SaveManifest(ctx context.Context, m federation.Manifest, primarySig string) error {
	if s == nil || s.pool == nil {
		return ErrDisabled
	}
	body, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO federation_manifest (rev, body, issued_by, signature, issued_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (rev) DO UPDATE
		   SET body = EXCLUDED.body,
		       issued_by = EXCLUDED.issued_by,
		       signature = EXCLUDED.signature,
		       issued_at = EXCLUDED.issued_at`,
		m.Rev, body, m.IssuedBy, primarySig, m.IssuedAt)
	if err != nil {
		return fmt.Errorf("save manifest rev=%d: %w", m.Rev, err)
	}
	return nil
}

// LoadLatestManifest 取 rev 最大的一版。
//
// body 是 JSONB，读回来的键序已被 PostgreSQL 规范化 —— 但这不影响验签：
// 签名覆盖的是 federation.CanonicalString(结构体)，而不是 JSON 文本，
// 所以只要字段值能无损往返（本项目全是整数/字符串/布尔/[]string），
// 反序列化后重新拼出的规范化字符串与签名时逐字节相同。
func (s *Store) LoadLatestManifest(ctx context.Context) (federation.Manifest, error) {
	var m federation.Manifest
	if s == nil || s.pool == nil {
		return m, ErrDisabled
	}
	var raw []byte
	err := s.pool.QueryRow(ctx,
		`SELECT body FROM federation_manifest ORDER BY rev DESC LIMIT 1`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	if err != nil {
		return m, fmt.Errorf("load manifest: %w", err)
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return federation.Manifest{}, fmt.Errorf("unmarshal manifest: %w", err)
	}
	return m, nil
}

// CountMessagesSince 统计某时间点之后的消息条数，用于 /federation/status 的 msg_per_min。
//
// 用 created_at 而不是 id：跨节点副本落库时 id 是本节点生成的，
// 与消息真实发生时间无关（这是全局 ID 方案带来的必然结果，P0 就要习惯）。
func (s *Store) CountMessagesSince(ctx context.Context, since any) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	var n int64
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM messages WHERE created_at >= $1`, since).Scan(&n); err != nil {
		return 0, fmt.Errorf("count messages since: %w", err)
	}
	return n, nil
}

// PingLatency 测一次「库还能不能应答」的往返耗时。
//
// 用途：/federation/status 要把延迟报给客户端做选点打分，而不是自己编一个。
// 客户端真正关心的是「连上你这台之后请求会不会卡」，所以测的是 Ping 而不是
// 连接池等待时间 —— 池等待在低负载下恒为 0，看着好看但不反映真实手感。
func (s *Store) PingLatency(ctx context.Context) (time.Duration, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	start := time.Now()
	var one int
	if err := s.pool.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		return 0, err
	}
	return time.Since(start), nil
}
