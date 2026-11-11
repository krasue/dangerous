package store

import (
	"context"
	"fmt"
	"time"
)

// CallSessionRow 是 call_sessions 的一行（迁移 0037）。
//
// 🔴 这张表**只在通话终结时**写一行（架构 §2.4）。所以它不描述「正在进行」，
// 描述的是「已经发生过什么」。正在进行的通话状态在 avcall 的内存登记表里，
// 进程重启就没了 —— 而那不是 bug，「重启后残留的僵尸呼叫」这种问题从结构上
// 就不存在。
//
// 🔴 本表不参与联邦复制。一通跨节点通话会在两个节点各写自己的一行，
// 两行的 RecordedByNode 不同、其余字段近似而不是逐字相同（各节点看到的时间
// 精度、是否走了中继的判定来源都不一样）。任何「按 call_id 跨节点去重」的
// 想法都会立刻撞上这个事实，所以别去重。
type CallSessionRow struct {
	CallID    string
	CallerID  int64
	CalleeID  int64
	Media     string
	Result    string
	Reason    string
	StartedAt time.Time
	EndedAt   time.Time
	// DurationMS 是**实际通话**时长，不含振铃时间。
	// 只有 ended / failed 两种终态允许非零（DDL 有 CHECK 兜住）。
	DurationMS int
	RelayUsed  bool
	// RecordedByNode 是写这一行的节点号。**纯排查用**，
	// 绝不参与路由 / 授权 / 推送判定。
	RecordedByNode int16
}

// InsertCallSession 写入一条通话事件，幂等。
//
// 🔴 用 ON CONFLICT DO NOTHING 而不是报错：终结路径可能被多个来源同时触发
// （客户端 hangup、45s 定时器、ICE 失败上报），它们拿到的是同一个 call_id。
// 第一个写入者赢，其余静默返回 nil —— 调用方据此判断「我是不是那个负责
// 推终态帧的人」（用 RowsAffected），避免同一通电话给两端各推两次终态。
//
// 返回 (true, nil) 表示本次真的插入了；(false, nil) 表示早已存在（幂等命中）。
func (s *Store) InsertCallSession(ctx context.Context, row CallSessionRow) (bool, error) {
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	if row.CallID == "" {
		return false, fmt.Errorf("store: 通话事件缺少 call_id")
	}
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO call_sessions
			(call_id, caller_id, callee_id, media, result, reason,
			 started_at, ended_at, duration_ms, relay_used, recorded_by_node)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (call_id) DO NOTHING`,
		row.CallID, row.CallerID, row.CalleeID, row.Media, row.Result, row.Reason,
		row.StartedAt, row.EndedAt, row.DurationMS, row.RelayUsed, row.RecordedByNode)
	if err != nil {
		return false, fmt.Errorf("insert call session: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}
