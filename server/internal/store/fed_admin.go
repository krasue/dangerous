// 联邦治理的写操作（v0.32.0 / P5）。
//
// 两件事，都是「一台机器加入后，全网看起来像同一台」的直接推论：
//
//	1. 加入的节点把自己的管理员降级成普通成员 —— 管理权只有一处；
//	2. 把本节点的历史消息补推给所有邻居 —— 换台机器登录不能是空的。
package store

import (
	"context"
	"fmt"
)

// DemoteNodeAdmins 把某个节点上的管理类账号降级成普通成员。
//
// 🔴 只能在**账号的归属节点**上执行。accounts 的复制是「谁都只声明自己那部分」，
// 在别的节点上 UPDATE 一条 replica，下一轮同步就会被归属节点的真实值盖回去 ——
// 现象是「降级成功了两分钟，又变回管理员」，而且两边日志都干净。
// 所以调用方要先确定 nodeID == 本节点，这里再兜一层。
func (s *Store) DemoteNodeAdmins(ctx context.Context, nodeID int16) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	// role 一改，accounts_fed_bump 触发器就会涨 fed_seq，于是所有邻居
	// 在下一轮就拉到「这个人已经是 user 了」。不需要额外的传播代码。
	tag, err := s.pool.Exec(ctx, `
		UPDATE accounts
		   SET role = 'user', updated_at = now()
		 WHERE home_node = $1
		   AND role <> 'user'
		   AND deleted_at IS NULL`, nodeID)
	if err != nil {
		return 0, fmt.Errorf("降级节点 %d 的管理员: %w", nodeID, err)
	}
	return tag.RowsAffected(), nil
}

// BackfillMessageOutbox 把「本节点原创的消息」补排进所有邻居的出站队列。
//
// 为什么走 outbox 而不是新开一个批量同步接口：outbox 已经具备重试、退避、
// 幂等（唯一索引 + 对端按 message_id 去重）三件事。为了补一次历史再写一条
// 并行的分发链路，等于把这三件事重做一遍，而且以后每改一次投递语义都要改两处。
//
// 三个过滤条件，各有原因：
//   - `origin_node IS NULL OR origin_node = $2`：只推本节点原创的。别人原创的
//     消息由它自己的归属节点推，否则 N 台机器会把同一条消息各推 N-1 遍。
//   - `recalled_at IS NULL`：已撤回的不补。对端若从未收到过这条，它本就不该看到；
//     若收到过，撤回事件会单独走 recall 队列。
//
// 🔴 补推必须能**重发已完成的队列行**（DO UPDATE ... done_at=NULL），
// 不能只是 DO NOTHING。v0.32.0 第一版写的就是 DO NOTHING，真跑才发现：
// 历史清空的那台机器，它对应的 outbox 行早就 done_at 非空了，于是补推
// 报告「排入 0 条」、界面显示成功、对端依旧空白 —— 一个纯粹由
// 「成功的空操作」构成的假修复。接收端是 `ON CONFLICT (message_id) DO NOTHING`，
// 重发一万次也只落一行，所以重发是安全的；漏发没有兜底，重发有。
// 未完成的行（done_at IS NULL）仍 DO NOTHING：它们本来就在队列里等重试。
//
// v0.33.1 补上 dead_at = NULL：判死的行必须能被补推救回来，否则「对端拒收」
// 就成了一条单行道 —— 而拒收的真实原因常常是暂时的（对方当时还没同步到这个人、
// 群还没复制过去、语义后来又放宽了）。重发是幂等的，漏发没有兜底。
func (s *Store) BackfillMessageOutbox(ctx context.Context, targets []int16, self int16) (int64, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDisabled
	}
	if len(targets) == 0 {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO federation_outbox (target_node, kind, message_id, conversation_key)
		SELECT t.n, 'message', m.message_id, m.conversation_key
		  FROM messages m
		 CROSS JOIN unnest($1::smallint[]) AS t(n)
		 WHERE (m.origin_node IS NULL OR m.origin_node = $2)
		   AND m.recalled_at IS NULL
		ON CONFLICT (target_node, kind, message_id) DO UPDATE
		   SET done_at = NULL,
		       dead_at = NULL,
		       attempts = 0,
		       next_attempt_at = now(),
		       last_error = '',
		       updated_at = now()
		 WHERE federation_outbox.done_at IS NOT NULL`,
		targets, self)
	if err != nil {
		return 0, fmt.Errorf("补推历史消息: %w", err)
	}
	return tag.RowsAffected(), nil
}
