// 跨节点群邀请的源码断言（v0.38.3）。
//
// 这一版修的是同一类错误的第四次复发：**拿 home_node 去判「这个人能不能在这台
// 机器上做这件事」**。前三次分别是 v0.36.1 的 sender_origin_mismatch（异地登录
// 发消息被判 403 → 消息静默蒸发）、v0.37.0 的 PlacementOK 方向矩阵（异地登录
// 加好友失败）、v0.37.2 的 `if replica { return }`（消息落库但不推给浏览器）。
//
// 群邀请这一版有三处，两处是授权、一处是推送：
//   - room-invite：`inviterHome != peerNode` → 403 wrong_node
//   - room-invite-handle：`inviteeHome != peerNode` → 403 wrong_node
//   - notify：只对 `homes[id] == self` 的账号点亮
//
// 全都只在「账号家节点 ≠ 登录节点」时发作，而这恰恰是联邦的常态。
// 用源码断言而不是集成测试，理由与 article_events_test.go 相同：这类回归是
// 「接线接错了」，不连库、不起两台机器的单测跑不出任何症状。
package httpapi

import (
	"strings"
	"testing"
)

// TestRoomInviteNoHomeNodeAuthority 钉住「授权判据里不许出现家节点 == 签名节点」。
func TestRoomInviteNoHomeNodeAuthority(t *testing.T) {
	src := mustReadFile(t, "federation_room_invite.go")

	// 这两句是旧判据的指纹。它们一旦回来，异地登录的邀请/接受就会重新变成 403，
	// 而界面上只会显示「这次没能送达，请稍后重试」—— 排查的人会去查隧道，
	// 因为日志里 403 是「对端拒绝」，看起来像网络问题。
	for _, forbidden := range []string{
		`"邀请人不属于请求方节点，不能替其他节点的账号发邀请"`,
		`"被邀请人不属于请求方节点，不能替其他节点处理邀请"`,
		`if inviterHome != peerNode {` + "\n\t\twriteError",
	} {
		if strings.Contains(src, forbidden) {
			t.Errorf("群邀请的授权判据又按家节点拒人了（异地登录必失败）：%s", forbidden)
		}
	}

	// 代发必须留痕：家节点 != 请求方节点时写一条结构化日志，
	// 否则「谁替谁发的」在生产里完全不可追溯。
	for _, want := range []string{
		"接受代发（邀请人不住在请求方节点）",
		"接受代发（被邀请人不住在请求方节点）",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("群邀请的代发没有留痕日志：缺少 %q", want)
		}
	}

	// 🔴 这两条判据是「物件归属」，不是「人的归属」，必须保留：
	// 成员表只由房间的归属节点整份覆盖，谁都能改就会互相覆盖。
	for _, want := range []string{
		"if room.HomeNode != app.Config.NodeID {",
		"if inv.HomeNode != app.Config.NodeID {",
		// 真正的越权防线：请求里的被邀请人必须就是这条邀请的被邀请人。
		"if inv.InviteeID != in.InviteeID {",
		// 业务判据：邀请人必须是群成员，否则被踢出去的人还能继续拉人。
		"app.Store.IsRoomMember(ctx, in.RoomID, in.InviterID)",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("群邀请丢了一条必须保留的判据：%q", want)
		}
	}
}

// TestRoomInviteNoticeBroadcasts 钉住「邀请通知全网广播、各节点自认连接」。
func TestRoomInviteNoticeBroadcasts(t *testing.T) {
	src := mustReadFile(t, "federation_room_invite.go")

	// 推送必须按「谁连着本机」而不是「谁住在本机」。
	// 后者在异地登录时两头落空：家节点找不到连接，登录的节点又因为「不归我管」
	// 而跳过 —— 用户看到的就是「邀请要刷新才出现」。
	if strings.Contains(src, "homes[id]; !okHome || h != app.Config.NodeID") {
		t.Error("邀请通知又按家节点过滤了：异地登录时两端都不会点亮")
	}
	if !strings.Contains(src, "app.FedSync.PeerNodeIDs(ctx)") {
		t.Error("邀请通知没有广播给全网：只发给家节点会在异地登录时丢")
	}
	// 回执不能泄露在线状态（推给在线账号 true、离线 false 就是一个探测接口）。
	if !strings.Contains(src, "federation.PushAck{Created: true}") {
		t.Error("邀请通知的回执不该反映是否真的送到（等于给对端一个在线探测口子）")
	}
}
