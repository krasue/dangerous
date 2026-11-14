package httpapi

// v0.48.0：「好友申请被通过」这条通知的收件人。
//
// 为什么要单独一条断言：这是一个**改错了也不报错**的地方 ——
// pushNotice 推给一个没有 WS 连接的账号就是一次空推，日志里连 warn 都没有，
// 前端只是「没收到提示」。而真正需要知道「你已经是好友了」的是申请人。

import (
	"strings"
	"testing"
)

// TestFriendAcceptedNoticeGoesToRequester 通过通知必须推给申请人。
//
// 背景（v0.48.0 改的）：原来推给 req.ToAccountID。在「反向 pending 自动互加」
// 那条路径上那是对的（被申请人确实在等回音），但机器人自动通过时
// 被申请人是机器人 —— 没有 WS 连接，这一推彻底落空，而申请人永远收不到
// 「已通过」。两个场景的收件人不同，所以只能选**始终有意义**的那一个：
// 申请人。payload 里的 account_id 仍然是被申请人（前端据此开单聊会话）。
func TestFriendAcceptedNoticeGoesToRequester(t *testing.T) {
	src := mustReadHTTPAPISource(t, "friends.go")
	if !strings.Contains(src, "app.pushNotice(a.ID, ws.NoticeFriendAccepted,") {
		t.Fatal("🔴 「已通过」通知没有推给申请人 a.ID：" +
			"推给 req.ToAccountID 时，目标是机器人就变成空推（机器人没有 WS 连接）")
	}
	if strings.Contains(src, "app.pushNotice(req.ToAccountID, ws.NoticeFriendAccepted,") {
		t.Fatal("🔴 还在推给被申请人：机器人自动通过这条路径上那是空推")
	}
	// payload 的语义是「谁成了你的好友」，所以仍然是被申请人。
	if !strings.Contains(src, `"account_id": req.ToAccountID, "request_id": id,`) {
		t.Fatal(`🔴 payload 的 account_id 必须是被申请人（req.ToAccountID）：` +
			`前端拿它开单聊会话；换成 a.ID 会让「去看新好友」点到自己的资料页`)
	}
}
