// 群变更轻推的源码断言（v0.38.4）。
//
// 为什么要钉：这条缺失的症状极其隐蔽。群里什么都没有报错 —— 只是「在 A 服务器
// 建的群，B 服务器上看不到」，以及更难受的「我明明是群主，B 服务器说我不是成员」。
// 后者的判据在镜像节点**本地**，不走 S2S，日志里连一条联邦记录都没有。
//
// 所以这里钉三件事：
//  1. 改群的路由必须包 withRoomNudge（否则漏一个入口就漏一条轻推）；
//  2. 轻推必须真的发出去，且用目录 kind（对端收到任何一种都是跑完整一轮）；
//  3. 转发路径（S2S）落库之后也要推 —— 邀请/接受是在归属节点做的，
//     发起那台机器手里还是旧快照。
package httpapi

import (
	"strings"
	"testing"
)

func TestRoomMutationsNudgePeers(t *testing.T) {
	routes := mustReadFile(t, "app.go")

	// 每一个「改了群」的入口都必须带轻推。列出来而不是数个数：数个数会把
	// 「删了一个再加一个」判成通过，而实际换掉的可能正是最要紧的那个。
	for _, path := range []string{
		`mux.HandleFunc("POST /api/v1/rooms", app.withRoomNudge(`,
		`mux.HandleFunc("PATCH /api/v1/rooms/{id}", app.withRoomNudge(`,
		`mux.HandleFunc("POST /api/v1/rooms/{id}/invitations", app.withRoomNudge(`,
		`mux.HandleFunc("POST /api/v1/room-invitations/{id}/accept", app.withRoomNudge(`,
		`mux.HandleFunc("POST /api/v1/room-invitations/{id}/reject", app.withRoomNudge(`,
		`mux.HandleFunc("POST /api/v1/rooms/{id}/leave", app.withRoomNudge(`,
		`mux.HandleFunc("DELETE /api/v1/rooms/{id}/members/{account_id}", app.withRoomNudge(`,
		`mux.HandleFunc("POST /api/v1/rooms/{id}/members/{account_id}/role", app.withRoomNudge(`,
		`mux.HandleFunc("POST /api/v1/rooms/{id}/transfer", app.withRoomNudge(`,
		`mux.HandleFunc("POST /api/v1/rooms/{id}/dissolve", app.withRoomNudge(`,
		`mux.HandleFunc("POST /api/v1/rooms/{id}/avatar", app.withRoomNudge(`,
	} {
		if !strings.Contains(routes, path) {
			t.Errorf("这条改群入口没有轻推对端：%s", path)
		}
	}

	// 只读入口不该包：包了等于每次打开群资料都让全网跑一轮。
	for _, path := range []string{
		`mux.HandleFunc("GET /api/v1/rooms/{id}", app.withRoomNudge(`,
		`mux.HandleFunc("GET /api/v1/rooms/{id}/members", app.withRoomNudge(`,
		`mux.HandleFunc("POST /api/v1/rooms/{id}/invite-search", app.withRoomNudge(`,
	} {
		if strings.Contains(routes, path) {
			t.Errorf("只读入口不该轻推：%s", path)
		}
	}
}

func TestRoomNudgeSendsDirectoryNotice(t *testing.T) {
	src := mustReadFile(t, "room_nudge.go")
	for _, want := range []string{
		"func (app *App) nudgeRoomPeers()",
		"app.FedSync.BroadcastNotice(federation.NoticeDirectory)",
		// 只在 2xx 时推：4xx/5xx 什么都没改成。
		"nw.status >= 200 && nw.status < 300",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("群变更轻推缺少 %q", want)
		}
	}
	// 🔴 必须走 BroadcastNotice（异步），不能在请求路径上同步发。
	// 群操作是人在屏幕后面等的同步请求，同步推送等于把一次隧道抖动变成一次
	// 「操作失败」——而这次失败与用户的操作毫无因果关系。
	if strings.Contains(src, "s.client.SendNotice") || strings.Contains(src, "NewClient(") {
		t.Error("轻推不能在请求路径上同步发，必须走 BroadcastNotice 的异步包装")
	}

	// S2S 转发路径同样要推：邀请/接受是在归属节点落库的，发起那台机器还是旧快照。
	s2s := mustReadFile(t, "federation_room_invite.go")
	if n := strings.Count(s2s, "app.nudgeRoomPeers()"); n < 3 {
		t.Errorf("S2S 侧只推了 %d 次，期望 ≥3（邀请落库 / 接受 / 拒绝）", n)
	}
}
