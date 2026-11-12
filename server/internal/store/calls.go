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
	CallID   string
	CallerID int64
	CalleeID int64
	// MediaType 取值 'audio' | 'video'，与 wire 上的 invite.media_type 同名同值。
	MediaType string
	Result    string
	Reason    string
	StartedAt time.Time
	EndedAt   time.Time
	// DurationMS 是**实际通话**时长，不含振铃时间。
	// 只有 ended / failed 两种终态允许非零（DDL 有 CHECK 兜住）。
	DurationMS int
	RelayUsed  bool
	// RelayBytesIn / RelayBytesOut 是客户端 getStats() 的本端视角汇总：
	// in = 收到，out = 发出。**只用于成本可见性**，绝不参与任何拦截判定（Q8）。
	// 没走中继时必须是 0（DDL 有 CHECK 兜住）。
	RelayBytesIn  int64
	RelayBytesOut int64
	// RecordedByNode 是写这一行的节点号。**纯排查用**，
	// 绝不参与路由 / 授权 / 推送判定。
	RecordedByNode int16
}

// InsertCallSession 写入一条通话事件，幂等。
//
// 🔴 用 ON CONFLICT DO NOTHING 而不是报错：终结路径可能被多个来源同时触发
// （客户端 hangup、45s 定时器、ICE 失败上报），它们拿到的是同一个 call_id。
//
// 返回 (true, nil) 表示本次真的插入了；(false, nil) 表示早已存在（幂等命中）。
//
// 🟡 关于这个 bool 的定位（别读成裁决接口）：它是**观测信号**，不是裁决。
//
// 历史沿革：这个 bool 的初版设计意图确实是「调用方据 RowsAffected 判断自己是
// 不是那个负责推终态帧的人」。那个意图**没有写错**，问题出在后来 —— 谁先赢
// 这件事被上移到了 Registry.Finish 里的 Won：更早（在落库之前就裁决）、更强
// （锁内 CAS，终态吸收一切）。于是这个 bool 在判决意义上被取代了，但没人回头
// 删掉这段注释。
//
// 它今天**仍然有用**，只是换了个岗位：relay 收端没有 Won 可看 —— 那条路径是
// 「对端节点把一条完整快照推过来」，终态由控制器裁决，本机这个会话不跑状态机，
// 于是 inserted 是唯一能看见「这条已经落过库了」的东西。所以别顺手把它改成
// error-only 签名：你删掉的是 relay 收端唯一的重复信号源。
func (s *Store) InsertCallSession(ctx context.Context, row CallSessionRow) (bool, error) {
	if s == nil || s.pool == nil {
		return false, ErrDisabled
	}
	if row.CallID == "" {
		return false, fmt.Errorf("store: 通话事件缺少 call_id")
	}
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO call_sessions
			(call_id, caller_id, callee_id, media_type, result, reason,
			 started_at, ended_at, duration_ms, relay_used,
			 relay_bytes_in, relay_bytes_out, recorded_by_node)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (call_id) DO NOTHING`,
		row.CallID, row.CallerID, row.CalleeID, row.MediaType, row.Result, row.Reason,
		row.StartedAt, row.EndedAt, row.DurationMS, row.RelayUsed,
		row.RelayBytesIn, row.RelayBytesOut, row.RecordedByNode)
	if err != nil {
		return false, fmt.Errorf("insert call session: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// ListCallSessionsByPeer 返回我与某个人的通话记录（新→旧），用于会话页的
// 派生提示条（架构 §2.7）。
//
// 查询键是**两个方向都算**：我打的和我接的都算「我与他的通话」。
// 只查 caller_id = 我 会让所有「他打给我、我没接」的记录在提示条里整条消失 ——
// 而那恰好是最需要被看见的一条。
//
// before 是键集分页游标（started_at 严格小于它）；零值表示首页。
// limit 钳在 1..200，缺省 50。
func (s *Store) ListCallSessionsByPeer(ctx context.Context, me, peer int64,
	limit int, before time.Time) ([]CallSessionRow, bool, error) {
	out := make([]CallSessionRow, 0)
	if s == nil || s.pool == nil {
		return out, false, ErrDisabled
	}
	if me <= 0 || peer <= 0 || me == peer {
		return out, false, nil
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	args := []any{me, peer, limit + 1}
	beforeClause := ""
	if !before.IsZero() {
		args = append(args, before)
		beforeClause = fmt.Sprintf(" AND started_at < $%d", len(args))
	}

	// 多取一行用来判 has_more，避免再跑一次 count。
	rows, err := s.pool.Query(ctx, `
		SELECT call_id, caller_id, callee_id, media_type, result, reason,
		       started_at, ended_at, duration_ms, relay_used,
		       relay_bytes_in, relay_bytes_out, recorded_by_node
		  FROM call_sessions
		 WHERE ((caller_id = $1 AND callee_id = $2)
		     OR (caller_id = $2 AND callee_id = $1))`+beforeClause+`
		 ORDER BY started_at DESC, call_id DESC
		 LIMIT $3`, args...)
	if err != nil {
		return nil, false, fmt.Errorf("list call sessions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r CallSessionRow
		if err := rows.Scan(&r.CallID, &r.CallerID, &r.CalleeID, &r.MediaType,
			&r.Result, &r.Reason, &r.StartedAt, &r.EndedAt, &r.DurationMS, &r.RelayUsed,
			&r.RelayBytesIn, &r.RelayBytesOut, &r.RecordedByNode); err != nil {
			return nil, false, fmt.Errorf("scan call session: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	return out, hasMore, nil
}

// DeleteCallSessionsBefore 删除 created_at 早于 cutoff 的行，返回删除条数。
//
// 用 created_at 而不是 started_at：TTL 的语义是「这份记录在我们这儿存了多久」，
// 与通话发生在什么时候无关。一条 started_at 很早但被补录的行不该立刻被清掉。
func (s *Store) DeleteCallSessionsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM call_sessions WHERE created_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("delete call sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

// RelayUsageRow 是中继用量聚合的一行。
//
// GroupBy=account 时 Bucket 为空串、按账号汇总；GroupBy=day 时 Bucket 是
// "2006-01-02"，AccountID 为 0（表示「这一天的全部账号」）。
//
// MediaType 一定非空：语音与视频分开计（PRD Q8 要求预留这个结构），
// 合成一个总数会让「视频把带宽吃光了」这件事在账面上看不出来。
type RelayUsageRow struct {
	Bucket        string
	AccountID     int64
	Username      string
	MediaType     string
	Calls         int64
	RelayMS       int64
	RelayBytesIn  int64
	RelayBytesOut int64
}

// RelayUsage 聚合某个时间窗内的中继用量。
//
// 三条口径写死在这里（不再往上散）：
//  1. **只统计 relay_used = true 的行**：没走中继的通话不花带宽，算进去会让
//     「成本」这个词失去意义。
//  2. **同一个 call_id 只计一次**：本表的主键就是 call_id，天然成立；
//     跨节点各写一行的两份记录分属不同库，admin 看到的是本机视角。
//  3. **不写审计、不做任何拦截**（Q8：不设硬上限）。本函数只出数。
//
// groupBy 只接受 "account" / "day"，其余按 "account" 处理 —— 这是**入参已由
// handler 校验**后的兜底，不是给前端留的开关。
func (s *Store) RelayUsage(ctx context.Context, from, to time.Time,
	groupBy string) ([]RelayUsageRow, error) {
	out := make([]RelayUsageRow, 0)
	if s == nil || s.pool == nil {
		return out, ErrDisabled
	}

	var q string
	switch groupBy {
	case "day":
		// 时区：统一按 UTC 切日。树莓派没有 RTC、节点可能在不同时区，
		// 用本地时区切日会让两台机器对「今天」给出不同答案。
		q = `
		SELECT to_char(date_trunc('day', started_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD') AS bucket,
		       0::bigint AS account_id, ''::text AS username, media_type,
		       count(*)::bigint AS calls,
		       COALESCE(sum(duration_ms),0)::bigint AS relay_ms,
		       COALESCE(sum(relay_bytes_in),0)::bigint AS bytes_in,
		       COALESCE(sum(relay_bytes_out),0)::bigint AS bytes_out
		  FROM call_sessions
		 WHERE relay_used AND started_at >= $1 AND started_at < $2
		 GROUP BY 1, media_type
		 ORDER BY 1 DESC, media_type ASC`
	default:
		q = `
		SELECT ''::text AS bucket, cs.caller_id AS account_id,
		       COALESCE(a.username, '') AS username, cs.media_type,
		       count(*)::bigint AS calls,
		       COALESCE(sum(cs.duration_ms),0)::bigint AS relay_ms,
		       COALESCE(sum(cs.relay_bytes_in),0)::bigint AS bytes_in,
		       COALESCE(sum(cs.relay_bytes_out),0)::bigint AS bytes_out
		  FROM call_sessions cs
		  LEFT JOIN accounts a ON a.id = cs.caller_id
		 WHERE cs.relay_used AND cs.started_at >= $1 AND cs.started_at < $2
		 GROUP BY cs.caller_id, a.username, cs.media_type
		 ORDER BY relay_ms DESC, cs.caller_id ASC`
	}

	rows, err := s.pool.Query(ctx, q, from, to)
	if err != nil {
		return nil, fmt.Errorf("relay usage: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r RelayUsageRow
		if err := rows.Scan(&r.Bucket, &r.AccountID, &r.Username, &r.MediaType,
			&r.Calls, &r.RelayMS, &r.RelayBytesIn, &r.RelayBytesOut); err != nil {
			return nil, fmt.Errorf("scan relay usage: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ShareActiveRoom 报告两个账号是否同属**至少一个活跃群**（v0.39.0，D4/Q5）。
//
// 这是「同群非好友也能互相呼叫」的唯一判据。三条写死的口径：
//   - 只认 `left_at IS NULL`：退群/被踢的人不该还能被同群的人叫起来；
//   - 只认 `status='active'`：已解散的群不算共同语境；
//   - 账号必须仍然 active 且未软删（JOIN 过滤）—— 否则给一个已注销的人
//     发呼叫会成功返回 201 然后对方永远不会响。
//
// 写成一次 EXISTS 而不是「先查我的群再查他是否在里面」：后者在群多的时候
// 是 N+1 次查询，而这条判断在每一次呼叫发起时都会跑。
func (s *Store) ShareActiveRoom(ctx context.Context, a, b int64) (bool, error) {
	if s == nil || s.pool == nil || a <= 0 || b <= 0 || a == b {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `		SELECT EXISTS (
			SELECT 1
			  FROM room_members m1
			  JOIN room_members m2 ON m2.room_id = m1.room_id
			  JOIN rooms r         ON r.id = m1.room_id
			  JOIN accounts a1     ON a1.id = m1.account_id
			  JOIN accounts a2     ON a2.id = m2.account_id
			 WHERE m1.account_id = $1 AND m1.left_at IS NULL
			   AND m2.account_id = $2 AND m2.left_at IS NULL
			   AND r.status = 'active'
			   AND a1.account_status = 'active' AND a1.deleted_at IS NULL
			   AND a2.account_status = 'active' AND a2.deleted_at IS NULL
		)`, a, b).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("share active room: %w", err)
	}
	return ok, nil
}
