// 跨节点群邀请的三个 S2S 入口（v0.30.0）。
//
// 起点是 v0.29.0 留下的一个真实缺口：房间与成员表的权威在归属节点，镜像只读，
// 于是「邀请成员」在镜像节点上被一起挡掉了。后果是一个在阿里云登录的群管理员
// 根本拉不了人 —— 他得跑到树莓派的域名下重登一次才能做这件事。
//
// 修法沿用同一条铁律：**成员只能由归属节点改，所以邀请也只能由归属节点落库**。
// 镜像节点上的三个动作全部转发过来执行，镜像自己只保存一份只读的邀请快照
// （跟着房间目录复制，见 store/room_directory.go）。
//
// 三条端点的信任模型与其它 S2S 入口一致：签名只证明「你是清单里那台机器」，
// 不证明「你说的话合法」。所以每条都要独立回答一个问题：
//   - room-invite：**这个邀请人存在吗、是群成员吗**？（v0.38.3 起不再问「住在哪」）
//   - room-invite-handle：**这条邀请确实是发给这个人的吗**？（同上，不问住在哪）
//   - room-invite-notify：只影响界面点亮，不写库，丢了不影响正确性。
//
// 🔴 v0.38.3 改掉了前两条里「家节点 == 签名节点」的判据。原判据的前提是
// 「用户只在自己家节点登录」，而联邦里这句话永远不成立 —— 详见各处的长注释。
// 这与 v0.36.1 的 sender_origin_mismatch、v0.37.0 的 PlacementOK 是同一个错误前提。
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

// roomInviteForwardTimeout 是转发调用的上限。
//
// 比消息投递短：这是一次**同步**的用户操作，人在屏幕后面等。20 秒还不回，
// 说明对端有问题，宁可让用户重试，也别把一个请求挂在隧道上。
const roomInviteForwardTimeout = 20 * time.Second

// forwardRoomInvite 把一次邀请转给归属节点执行。
//
// 失败一律当成「这次没送达」返回给用户（502 + 可重试的文案），不猜对端状态：
// 隧道抖动、对端重启、对端认为你不该发，从这里的角度看都是「调用没成功」。
func (app *App) forwardRoomInvite(ctx context.Context, home int16, req federation.RoomInviteRequest) (federation.RoomInviteAck, error) {
	var ack federation.RoomInviteAck
	if app.NodePriv == nil {
		return ack, errors.New("本节点密钥未加载")
	}
	api, err := app.fedAPIToNode(ctx, home)
	if err != nil {
		return ack, err
	}
	client := federation.NewClient(app.Config.NodeID, app.NodePriv)
	cctx, cancel := context.WithTimeout(ctx, roomInviteForwardTimeout)
	defer cancel()
	ack, err = client.ApplyRoomInvite(cctx, api, req)
	if err != nil {
		slog.Warn("群邀请：转发给归属节点失败",
			"node", federation.NodeIDString(home), "room", req.RoomID, "err", err)
	}
	return ack, err
}

// forwardRoomInviteHandle 把一次接受/拒绝转给归属节点执行。
func (app *App) forwardRoomInviteHandle(ctx context.Context, home int16, req federation.RoomInviteHandleRequest) (map[string]any, error) {
	if app.NodePriv == nil {
		return nil, errors.New("本节点密钥未加载")
	}
	api, err := app.fedAPIToNode(ctx, home)
	if err != nil {
		return nil, err
	}
	client := federation.NewClient(app.Config.NodeID, app.NodePriv)
	cctx, cancel := context.WithTimeout(ctx, roomInviteForwardTimeout)
	defer cancel()
	out, err := client.HandleRoomInvite(cctx, api, req)
	if err != nil {
		slog.Warn("群邀请：转发接受/拒绝失败",
			"node", federation.NodeIDString(home), "invitation", req.InvitationID, "err", err)
	}
	return out, err
}

// handleFederationRoomInvite 在归属节点执行一次邀请（镜像节点转发过来）。
func (app *App) handleFederationRoomInvite(w http.ResponseWriter, r *http.Request) {
	body, ok := readFedBody(w, r)
	if !ok {
		return
	}
	peer, err := app.authenticateS2S(r, body)
	if err != nil {
		fedAuthReject(w, err)
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未就绪")
		return
	}
	var in federation.RoomInviteRequest
	if err := decodeRawJSON(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "请求体格式错误")
		return
	}
	if in.RoomID <= 0 || in.InviterID <= 0 || len(in.InviteeIDs) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "缺少房间或邀请对象")
		return
	}
	peerNode, perr := federation.ParseNodeID(peer.ID)
	if perr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "无法识别请求方节点")
		return
	}

	ctx := r.Context()
	room, err := app.Store.GetRoom(ctx, in.RoomID)
	if err != nil {
		writeError(w, http.StatusNotFound, "room_not_found", "聊天群不存在")
		return
	}
	// ① 只接受「归我管」的房间。镜像节点转发错了对象时，回 409 让它自己
	//    再去问一次清单，而不是由我们替另一个节点做决定。
	if room.HomeNode != app.Config.NodeID {
		writeError(w, http.StatusConflict, "room_not_home",
			"这个群不归本节点管，请把请求发给 "+federation.NodeIDString(room.HomeNode))
		return
	}
	if room.Status != "active" {
		writeError(w, http.StatusConflict, "room_dissolved", "聊天群已解散")
		return
	}
	// ② 邀请人必须真实存在（v0.38.3：不再要求「家节点 == 签名节点」）。
	//
	// 旧判据是 `inviterHome != peerNode → 403`。它的前提是「用户只在自己家节点
	// 登录」，联邦里这句话永远不成立：账号家节点在 n0、人却在 n1 登录时，
	// n1 转发过来的请求必然是 inviterHome=n0 / peerNode=n1，判据一命中就 403，
	// 用户在镜像节点上**永远拉不了人**，界面上只有一句「这次没能送达，请稍后重试」。
	//
	// 代价如实写在这里：签名只证明「你是清单里那台机器」，签不出「这个用户此刻
	// 在这台机器上按了按钮」。所以任一节点被攻破，就能替任意账号发邀请 ——
	// 与代发消息（v0.36.1）是同一个信任模型，不新增风险面，但确实存在。
	// 因此下面三条业务判据一条都不能省（群归我管 / 群活着 / 邀请人是群成员），
	// 并且在这里留一条可追溯的日志：家节点 ≠ 请求方节点 就说明这是一次「代发」。
	homes, err := app.Store.AccountsHomeNodes(ctx, []int64{in.InviterID})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "查询账号归属失败")
		return
	}
	inviterHome, okHome := homes[in.InviterID]
	if !okHome {
		writeError(w, http.StatusNotFound, "not_found", "邀请人不存在")
		return
	}
	if inviterHome != peerNode {
		slog.Info("群邀请：接受代发（邀请人不住在请求方节点）",
			"room", in.RoomID, "inviter", in.InviterID,
			"inviter_home", federation.NodeIDString(inviterHome),
			"relay", federation.NodeIDString(peerNode))
	}
	// ③ 邀请人必须是这个群的成员。与本地入口同一条判据 ——
	//    否则一个已经从群里被踢掉的人还能继续拉人进来。
	member, merr := app.Store.IsRoomMember(ctx, in.RoomID, in.InviterID)
	if merr != nil || !member {
		writeError(w, http.StatusForbidden, "not_room_member", "邀请人不是该群成员")
		return
	}

	created, skipped, err := app.Store.CreateRoomInvitations(ctx, in.RoomID, in.InviterID, in.InviteeIDs)
	if err != nil {
		if errors.Is(err, store.ErrRoomFull) {
			writeError(w, http.StatusConflict, "room_full", "聊天群已满")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	app.notifyRoomInvitees(ctx, in.RoomID, in.InviterID, in.InviteeIDs, skipped)
	// v0.38.4：邀请是转发过来做的，发起的那台机器手里还停留在「没有这条邀请」的
	// 快照上。只推界面提示不够 —— 被邀请人如果也登录在镜像节点，他要读的是**本机**
	// 的邀请列表，而那份数据靠拉取。所以落库之后必须请全网来拉一轮。
	app.nudgeRoomPeers()
	writeJSON(w, http.StatusOK, federation.RoomInviteAck{Created: created, Skipped: skipped})
}

// handleFederationRoomInviteHandle 在归属节点执行一次接受/拒绝。
func (app *App) handleFederationRoomInviteHandle(w http.ResponseWriter, r *http.Request) {
	body, ok := readFedBody(w, r)
	if !ok {
		return
	}
	peer, err := app.authenticateS2S(r, body)
	if err != nil {
		fedAuthReject(w, err)
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未就绪")
		return
	}
	var in federation.RoomInviteHandleRequest
	if err := decodeRawJSON(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "请求体格式错误")
		return
	}
	if in.InvitationID <= 0 || in.InviteeID <= 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "缺少邀请或被邀请人")
		return
	}
	if in.Action != "accept" && in.Action != "reject" {
		writeError(w, http.StatusBadRequest, "bad_request", "action 只能是 accept 或 reject")
		return
	}
	peerNode, perr := federation.ParseNodeID(peer.ID)
	if perr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "无法识别请求方节点")
		return
	}

	ctx := r.Context()
	inv, err := app.Store.GetRoomInvitation(ctx, in.InvitationID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "邀请不存在")
		return
	}
	// ① 只处理归我管的邀请。
	if inv.HomeNode != app.Config.NodeID {
		writeError(w, http.StatusConflict, "room_not_home",
			"这条邀请不归本节点管，请把请求发给 "+federation.NodeIDString(inv.HomeNode))
		return
	}
	// ② 请求体里的被邀请人必须就是这条邀请的被邀请人。
	//    不判这条的话，n1 可以拿自己的 invitee_id 去接受一条**别人**的邀请
	//    （下面的 Store 调用也确实会用 $2 过滤，但那是最后一层，不该是唯一一层）。
	if inv.InviteeID != in.InviteeID {
		writeError(w, http.StatusForbidden, "wrong_invitee", "邀请与被邀请人不匹配")
		return
	}
	// ③ 被邀请人必须真实存在（v0.38.3：同样不再要求「家节点 == 签名节点」）。
	//
	// 真正挡住「拿别人的邀请 id 把自己塞进群」的是上面那条
	// `inv.InviteeID != in.InviteeID`：它保证请求里这个被邀请人**就是**这条邀请
	// 的被邀请人。所以放开代发之后，一台机器能做的仍然是「替某个账号处理那个人
	// 自己的邀请」，而不是「用别人的邀请把自己加进群」。
	// 旧判据 `homes[InviteeID] != peerNode → 403` 只会让异地登录的人点不动
	// 「接受」——邀请明明在库里、人在屏幕前，按钮永远报错。
	homes, err := app.Store.AccountsHomeNodes(ctx, []int64{in.InviteeID})
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "查询账号归属失败")
		return
	}
	inviteeHome, okHome := homes[in.InviteeID]
	if !okHome {
		writeError(w, http.StatusNotFound, "not_found", "被邀请人不存在")
		return
	}
	if inviteeHome != peerNode {
		slog.Info("群邀请：接受代发（被邀请人不住在请求方节点）",
			"invitation", in.InvitationID, "invitee", in.InviteeID,
			"invitee_home", federation.NodeIDString(inviteeHome),
			"relay", federation.NodeIDString(peerNode))
	}

	if in.Action == "reject" {
		if err := app.Store.RejectRoomInvitation(ctx, in.InvitationID, in.InviteeID); err != nil {
			writeError(w, http.StatusConflict, "already_handled", "邀请已处理")
			return
		}
		// 拒绝也改了状态：镜像上的「待处理」要跟着消失，否则用户会反复看到一个
		// 已经处理过的红点，点进去又没有这条邀请。
		app.nudgeRoomPeers()
		writeJSON(w, http.StatusOK, map[string]string{"status": "rejected"})
		return
	}

	joinedAt, err := app.Store.AcceptRoomInvitation(ctx, in.InvitationID, in.InviteeID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrRoomFull):
			writeError(w, http.StatusConflict, "room_full", "聊天群已满")
		case errors.Is(err, store.ErrInviteExpired):
			writeError(w, http.StatusConflict, "invite_expired", "邀请已过期")
		default:
			writeError(w, http.StatusConflict, "already_handled", "邀请已处理")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "accepted", "joined_at": store.TimeString(joinedAt),
	})
	// 成员表变了：镜像节点要立刻知道，否则它会在自己的前置检查里继续认为
	// 「这个人还不是成员」，下一次邀请又会被本地挡掉。
	app.nudgeRoomPeers()
}

// handleFederationRoomInviteNotify 替对端给本机的在线用户点亮一条邀请通知。
//
// 只做界面提示：不写库、不落任何状态。所以这里的能力上限就是「让对方的人
// 收到一条多余的提示」—— 它连邀请都不创建，下一轮目录同步才是真正的数据来源。
func (app *App) handleFederationRoomInviteNotify(w http.ResponseWriter, r *http.Request) {
	body, ok := readFedBody(w, r)
	if !ok {
		return
	}
	if _, err := app.authenticateS2S(r, body); err != nil {
		fedAuthReject(w, err)
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未就绪")
		return
	}
	var in federation.RoomInviteNotice
	if err := decodeRawJSON(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, federation.FedErrBadMessage, "请求体格式错误")
		return
	}
	if in.RoomID <= 0 || len(in.Invitees) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "缺少房间或被邀请人")
		return
	}
	// v0.38.3：不再按「家节点」过滤。
	//
	// 旧写法只对 `homes[id] == app.Config.NodeID` 的账号点亮。可**浏览器连在哪台，
	// 与家节点毫无关系**（v0.37.2 的同一条教训）：被邀请人在 n0 注册、却在 n1
	// 登录时，n0 找不到他的连接、n1 又因为「不归我管」跳过 —— 两边都不亮，
	// 用户看到的就是「要刷新才出现邀请」。
	//
	// `PushToAccount` 对没连在本机的账号本来就是空操作，所以这里直接全推。
	// 回执恒定 true：让 Created 反映「有没有真的送到」等于给对端开一个探测在线的
	// 口子（推给在线账号返回 true、推给离线账号返回 false），而这条端点的职责
	// 只是「点亮一下界面」，不值得为它泄露一个在线状态查询接口。
	for _, id := range in.Invitees {
		app.pushNotice(id, ws.NoticeRoomInvite, marshalPayload(map[string]any{
			"room_id": in.RoomID, "inviter_id": in.Inviter,
		}))
	}
	writeJSON(w, http.StatusOK, federation.PushAck{Created: true})
}

// notifyRoomInvitees 把「你被邀请了」推给被邀请人，跨节点的话广播给所有对端。
//
// 分工：**权威数据走房间目录复制，实时提示走这里**。所以这个函数里的一切失败
// 都只记日志、不回滚 —— 邀请已经落库了，推不到只是界面晚一分钟亮。
// 反过来把「通知失败」升级成「邀请失败」，会让一次隧道抖动变成一条丢掉的邀请。
//
// 🔴 v0.38.3：从「按家节点分组单点投递」改成「本地全推 + 对端全网广播」。
// 旧写法查 `AccountsHomeNodes` 后只发给被邀请人的家节点 —— 前提同样是
// 「用户只在自己家节点登录」。人一旦在别的节点登录，那台机器上没有他的连接，
// 通知发过去等于扔进黑洞，界面只能等下次刷新。而登录在哪台，本机根本无从知道
// （也没有在线状态表），唯一可靠的判据是「挨个问一遍，谁那儿有连接谁点亮」。
//
// 多发的代价很小：请求体只有 room_id + 一串 id，各节点对没连本机的账号是空操作。
func (app *App) notifyRoomInvitees(ctx context.Context, roomID, inviterID int64, inviteeIDs, skipped []int64) {
	if app.Store == nil || len(inviteeIDs) == 0 {
		return
	}
	want := make([]int64, 0, len(inviteeIDs))
	for _, id := range inviteeIDs {
		if containsInt64(skipped, id) {
			continue
		}
		want = append(want, id)
	}
	if len(want) == 0 {
		return
	}
	// 本机连着的人立刻点亮（没连着的 id 是空操作，不必先查归属）。
	for _, id := range want {
		app.pushNotice(id, ws.NoticeRoomInvite, marshalPayload(map[string]any{
			"room_id": roomID, "inviter_id": inviterID,
		}))
	}
	// 再把同一份 id 清单广播给全网，让每个人登录的那台机器自己去点亮。
	if app.NodePriv == nil || app.FedSync == nil {
		return
	}
	client := federation.NewClient(app.Config.NodeID, app.NodePriv)
	notice := federation.RoomInviteNotice{
		RoomID: roomID, Inviter: inviterID, Invitees: want,
	}
	for _, node := range app.FedSync.PeerNodeIDs(ctx) {
		api, aerr := app.fedAPIToNode(ctx, node)
		if aerr != nil {
			slog.Warn("群邀请：找不到对端地址，实时通知已跳过",
				"node", federation.NodeIDString(node), "err", aerr)
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, roomInviteForwardTimeout)
		nerr := client.NotifyRoomInvite(cctx, api, notice)
		cancel()
		if nerr != nil {
			slog.Warn("群邀请：跨节点实时通知失败（邀请本身已落库）",
				"node", federation.NodeIDString(node), "err", nerr)
		}
	}
}
