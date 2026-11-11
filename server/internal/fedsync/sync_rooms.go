// 房间目录的跨节点拉取（v0.28.0 / P4-2 第三段）。
//
// 为什么群消息要跨节点，第一步却是复制「房间 + 成员」：
// 对面那台机器上没有这个房间、没有成员表，消息落库了也渲染不出会话、
// 算不出未读、判不出权限。所以先把目录搬过去，再谈消息。
//
// 与账号目录**同构**，也踩过同一批坑。三处必须照抄、不能"顺手简化"：
//
//  1. `declared` 必须声明在**翻页循环之外**。v0.26.0 那个数据销毁级 bug
//     就是把它写在了循环里，全量对账拿"最后一页"的集合去算，
//     账号一旦超过一页（500）前面所有人被降级成墓碑。
//  2. `complete` 只在**翻到最后一页**才置真。页数用尽 / 被中断时集合不完整，
//     宁可这一轮不对账，也不能拿半份集合去删。
//  3. 只有 `full && complete` 才调用 Demote。增量轮的 declared 只覆盖游标之后
//     那一段，拿它对账 = 批量误删。
package fedsync

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// roomPageLimit 是房间目录单页条数。
//
// 与账号目录的 pageLimit=500 不同，这里是 100：一页带的是完整成员表，
// 一个 2000 人的群配 100 个群就是 20 万行。服务端也把上限压在 100，
// 传大了会被静默压回去 —— 而"静默压回去"这件事本身要写在这里，
// 否则调这个函数的人会以为一页真的拉了 500 个群，进而错算翻页次数。
const roomPageLimit = 100

// maxRoomPagesPerPeer 是一轮里单个对端最多翻多少页（100 × 50 = 5000 个群）。
//
// 有上限不是为了性能，是为了**避免死循环**：对端如果一直返回 more=true
// 而游标不推进，没有上限的循环会转到整轮超时，而日志里只有一行"同步中断"。
const maxRoomPagesPerPeer = 50

// syncRooms 拉一个对端的房间目录，返回本轮写入的房间数。
//
// 失败**不推进游标**（推进了就等于永久跳过那批房间，现象是"有些群在别的
// 节点上就是不存在"，极难归因）。它与账号目录共用同一个对端、同一轮，
// 但进度存在自己的两列（room_cursor/room_digest）——
// 混用一套会让"房间同步炸了"把账号目录一起卡住，而账号目录是登录的前提。
func (s *Syncer) syncRooms(ctx context.Context, nodeID int16, n federation.NodeEntry) (int, error) {
	st, err := s.store.GetPeerRoomState(ctx, nodeID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return 0, fmt.Errorf("读取房间同步进度失败：%w", err)
	}

	cursor := st.Cursor
	full := cursor == 0
	pulled := 0
	var lastDigest string

	// 见文件头 1.：跨页累积、与写入成败无关。
	declared := make([]int64, 0, roomPageLimit)
	complete := false
	restarted := false

	for page := 0; page < maxRoomPagesPerPeer; page++ {
		p, err := s.client.FetchRooms(ctx, n.API, cursor, roomPageLimit)
		if err != nil {
			return pulled, err
		}
		if p.Realm != s.cfg.Realm {
			// 清单说同域、它自己说不是：清单过期，或者这台机器被换过人。
			return pulled, fmt.Errorf("对端 realm=%q 与本节点 %q 不一致", p.Realm, s.cfg.Realm)
		}
		lastDigest = p.Digest

		if len(p.Rooms) == 0 && p.More {
			// 说还有更多、这一页一条不给：对端分页坏了。
			// 继续翻只会空转到页数上限，而且集合不完整，必须停手且不对账。
			return pulled, errors.New("对端本页为空却声称还有更多，已中止本轮")
		}

		for i := range p.Rooms {
			w := p.Rooms[i]
			// 先记"对端声明了什么"，再尝试写入 —— 顺序不能反。
			// 成员账号还没同步过来会被跳过，但对端确实有这个群，
			// 对账时不能当成"已删除"。
			declared = append(declared, w.ID)
			if err := validateRemoteRoom(w, nodeID); err != nil {
				// 结构性问题（越权 / 非法角色 / 号段不对）→ 拒绝整批。
				// 部分写入比不写更糟：一个群只落了一半成员，权限判断就会错，
				// 而现象是"某些人看不到这个群"这种没人报得上来的故障。
				return pulled, err
			}
			// applied（成员写入行数）在这里不用：pulled 统计的是房间数，
			// 成员是房间的快照，两边混在一起会让"同步了 3 个群"变成"同步了 734 行"。
			_, skipped, err := s.store.UpsertRemoteRoom(ctx, nodeID, toDirectoryRoom(w))
			if err != nil {
				return pulled, fmt.Errorf("写入房间 %d 失败：%w", w.ID, err)
			}
			if skipped > 0 {
				// 不是错误，但要让运维看得见：成员属于第三个节点、
				// 且那个节点还没同步过来时，这个人不会出现在群成员里。
				s.log.Warn("联邦：房间成员账号尚未同步，已跳过",
					"node", n.ID, "room", w.ID, "skipped", skipped)
			}
			pulled++
		}

		if p.More {
			if p.Cursor <= cursor {
				// 说还有更多、游标没动 → 它坏了。停手，否则就是死循环。
				return pulled, errors.New("对端分页游标未推进，已中止本轮")
			}
			cursor = p.Cursor
			continue
		}

		complete = true
		cursor = p.Cursor

		// 摘要漂移：对端删过群（行数变少），增量游标看不见删除。
		// 只在增量轮触发、且只触发一次；已经全量了还重来就是死循环。
		// v0.38.5：判据换成 digestNeedsFullResync（摘要格式不变，见该函数的注释）。
		if !full && !restarted && digestNeedsFullResync(st.Digest, p.Digest) {
			s.log.Warn("联邦：房间目录摘要漂移，转为全量重拉以对账",
				"node", n.ID, "cursor", cursor, "want_digest", p.Digest, "have_digest", st.Digest)
			full = true
			restarted = true
			cursor = 0
			complete = false
			declared = declared[:0]
			continue
		}
		break
	}

	// 🔴 只有"全量 + 翻完"才允许对账。见文件头 2. 与 3.。
	if full && complete {
		if demoted, err := s.store.DemoteMissingRemoteRooms(ctx, nodeID, declared); err != nil {
			s.log.Warn("联邦：房间对账失败", "node", n.ID, "err", err)
		} else if demoted > 0 {
			// 用 warn 而不是 info：群被标成"已解散"时，组里的人下一次发消息
			// 会收到"聊天群已解散"。这是需要人看一眼的事件，不是日常流水。
			s.log.Warn("联邦：对端已无这些房间，本地副本置为已解散",
				"node", n.ID, "count", demoted)
		}
	}

	if err := s.store.SavePeerRoomProgress(ctx, nodeID, cursor, lastDigest); err != nil {
		return pulled, fmt.Errorf("保存房间同步进度失败：%w", err)
	}
	if pulled > 0 {
		s.log.Info("联邦：房间目录已同步", "node", n.ID, "pulled", pulled, "cursor", cursor)
	}
	return pulled, nil
}

// validateRemoteRoom 是"这个远端房间能不能落库"的最后一道闸。
//
// 签名只证明"是清单里那台机器发的"，不证明"它发的东西合法"：
// 一台有 bug 或已被改过的节点可以送来任意 home_node、任意号段、任意角色。
//   - home_node 必须等于对端自己，否则就是改写别人的群（群主权限 = 踢人/解散）；
//   - id 必须落在该节点的号段里（node_id<<43 起），否则会和本节点的群撞号；
//   - status / role 必须在允许集合内 —— CHECK 会拦，但拦在事务里就是 500，
//     而且错误信息指不到"哪个对端送了脏数据"。
func validateRemoteRoom(w federation.WireRoom, peerNode int16) error {
	if w.HomeNode != peerNode {
		return fmt.Errorf("对端 %d 送来了归属为 %d 的房间 %d（越权）", peerNode, w.HomeNode, w.ID)
	}
	base := int64(peerNode) << 43
	if w.ID < base || w.ID >= base+(int64(1)<<43) {
		return fmt.Errorf("房间 %d 不在节点 %d 的号段内", w.ID, peerNode)
	}
	switch w.Status {
	case "active", "dissolved":
	default:
		return fmt.Errorf("房间 %d 的状态 %q 非法", w.ID, w.Status)
	}
	// 长度必须在这里判，不能在库里判。库里的 CHECK（name 32 / description 200 /
	// announcement 500 / max_members 2000）会在事务里抛 23514 —— 那不只是"这个房间
	// 没落库"，而是整页同步整体回滚，前面的房间白拉，而错误信息只说
	// "new row violates check constraint"，指不到是哪个对端送了脏数据。
	if n := utf8.RuneCountInString(w.Name); n < 1 || n > 32 || strings.TrimSpace(w.Name) == "" {
		return fmt.Errorf("房间 %d 的群名长度 %d 非法（1–32 且不能全空白）", w.ID, n)
	}
	if n := utf8.RuneCountInString(w.Description); n > 200 {
		return fmt.Errorf("房间 %d 的说明长度 %d 超限（≤200）", w.ID, n)
	}
	if n := utf8.RuneCountInString(w.Announcement); n > 500 {
		return fmt.Errorf("房间 %d 的公告长度 %d 超限（≤500）", w.ID, n)
	}
	if w.MaxMembers < 2 || w.MaxMembers > 2000 {
		return fmt.Errorf("房间 %d 的容量 %d 非法（2–2000）", w.ID, w.MaxMembers)
	}
	if w.FedSeq <= 0 {
		// 0 号的房间永远落在"游标 > 0"之后，对端一条都拉不到。
		return fmt.Errorf("房间 %d 的 fed_seq 非法（%d）", w.ID, w.FedSeq)
	}
	for _, m := range w.Members {
		if m.AccountID <= 0 {
			return fmt.Errorf("房间 %d 的成员账号 %d 非法", w.ID, m.AccountID)
		}
		switch m.Role {
		case "owner", "admin", "member":
		default:
			return fmt.Errorf("房间 %d 的成员 %d 角色 %q 非法", w.ID, m.AccountID, m.Role)
		}
	}
	// v0.30.0：邀请也要在这里判，理由与上面几个长度检查完全一样 ——
	// `room_invitations` 上有 CHECK (inviter_id <> invitee_id)，脏数据会在事务里
	// 抛 23514 —— 那不是「这条邀请没落库」，而是**整页房间同步整体回滚**，
	// 而错误信息只说 new row violates check constraint，指不到是谁送来的。
	for _, inv := range w.Invitations {
		if inv.ID <= 0 || inv.InviterID <= 0 || inv.InviteeID <= 0 {
			return fmt.Errorf("房间 %d 的邀请 %d 字段非法（inviter=%d invitee=%d）",
				w.ID, inv.ID, inv.InviterID, inv.InviteeID)
		}
		if inv.InviterID == inv.InviteeID {
			return fmt.Errorf("房间 %d 的邀请 %d 自己邀请自己（%d）", w.ID, inv.ID, inv.InviterID)
		}
	}
	return nil
}

// toDirectoryRoom 把线上格式转成 store 的写入模型。
//
// 逐字段写出来而不是两边共用同一个结构：线上格式增删字段时，这里会编译不过，
// 逼着人想一遍"多出来的东西要不要给对端"。共用结构则会让内部加列
// 悄悄变成协议变更 —— 而协议变更是要跟回滚兼容的东西。
//
// Members 的 nil 与空切片**必须分开**：
// nil = 对端没告诉我们成员表（字段缺失 / 旧版本），空 = 这个群确实没人。
// 混为一谈的后果是一次同步把所有群的成员清空，群里的人全部失去收发权限。
func toDirectoryRoom(w federation.WireRoom) store.DirectoryRoom {
	out := store.DirectoryRoom{
		ID:                    w.ID,
		Name:                  w.Name,
		Description:           w.Description,
		AvatarObject:          w.AvatarObject,
		Announcement:          w.Announcement,
		AnnouncementUpdatedAt: w.AnnouncementUpdatedAt,
		OwnerID:               w.OwnerID,
		Status:                w.Status,
		MaxMembers:            w.MaxMembers,
		HomeNode:              w.HomeNode,
		FedSeq:                w.FedSeq,
		CreatedAt:             w.CreatedAt,
		DissolvedAt:           w.DissolvedAt,
	}
	if w.Members == nil {
		// 成员表没给：把邀请也留成 nil，交给 store 一并跳过。
		// 两者都是「旧版对端没带这个字段」的同一种情形，分开判会让
		// 一段代码认为成员不可信、另一段却照旧清空邀请。
		return out
	}
	out.Members = make([]store.DirectoryRoomMember, 0, len(w.Members))
	for _, m := range w.Members {
		out.Members = append(out.Members, store.DirectoryRoomMember{
			AccountID: m.AccountID,
			Role:      m.Role,
			JoinedAt:  m.JoinedAt,
			LeftAt:    m.LeftAt,
		})
	}
	if w.Invitations == nil {
		return out
	}
	out.Invitations = make([]store.DirectoryRoomInvite, 0, len(w.Invitations))
	for _, inv := range w.Invitations {
		out.Invitations = append(out.Invitations, store.DirectoryRoomInvite{
			ID:        inv.ID,
			InviterID: inv.InviterID,
			InviteeID: inv.InviteeID,
			CreatedAt: inv.CreatedAt,
			ExpiresAt: inv.ExpiresAt,
		})
	}
	return out
}
