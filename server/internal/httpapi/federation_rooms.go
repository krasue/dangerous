// 房间目录的对外声明端点（v0.28.0 / P4-2 第三段）。
//
// 与 /federation/directory（账号）同构，也同样**必须签名**：
// 响应体里有全部群名、群公告、群主、完整成员名单 —— 这是一张
// 「谁和谁在同一个群里」的关系图，比消息内容更敏感（内容是密文，图谱不是）。
//
// 与账号目录的一处差别：这里一页带的是**完整成员表**，所以页体积大一个数量级。
// limit 硬压到 100（store.ListDirectoryRooms 里也压一次，这里是第二道）：
// 只靠一层保护的东西，迟早会被另一个调用点绕过去。
package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// fedRoomPageLimit 是房间目录单页的硬上限。
const fedRoomPageLimit = 100

// handleFederationRooms 增量返回本节点自己的房间目录（含成员表）。
func (app *App) handleFederationRooms(w http.ResponseWriter, r *http.Request) {
	// 先验签再查库：反过来的话，陌生人也能通过 503/500 的差异探出
	// 「这台机器有没有连库」，而这条信息对他唯一的价值是排优先级。
	if _, err := app.authenticateS2S(r, nil); err != nil {
		switch {
		case errors.Is(err, errRealmMismatch):
			// 403 而不是 401：签名是对的，是「你没资格拿这个」。
			writeError(w, http.StatusForbidden, "realm_mismatch", "跨信任域不共享群目录")
		case errors.Is(err, federation.ErrS2SExpired):
			writeError(w, http.StatusUnauthorized, "s2s_expired", "请求时间戳超出窗口，请检查对端时钟")
		case errors.Is(err, federation.ErrS2SReplay):
			writeError(w, http.StatusUnauthorized, "s2s_replay", "请求重复")
		case errors.Is(err, ErrUnknownFedNode):
			writeError(w, http.StatusUnauthorized, "s2s_unknown_node", "节点不在清单中")
		default:
			slog.Warn("federation: rooms auth failed", "err", err)
			writeError(w, http.StatusUnauthorized, "s2s_bad_signature", "签名校验失败")
		}
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
		return
	}

	ctx := r.Context()
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	if since < 0 {
		since = 0
	}
	limit := fedRoomPageLimit
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v < limit {
		limit = v
	}

	digest, maxSeq, err := app.Store.RoomDirectoryDigest(ctx, app.Config.NodeID)
	if err != nil {
		slog.Error("federation: room digest failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "群目录摘要计算失败")
		return
	}
	rows, cursor, more, err := app.Store.ListDirectoryRooms(ctx, app.Config.NodeID, since, limit)
	if err != nil {
		slog.Error("federation: list rooms failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "群目录查询失败")
		return
	}
	// 对方的游标比我们最大值还大（它比我们新，或我们回滚过库）→ 拉回到最大值。
	// 不这么做，对端会一直以为「已经同步完了」，而我们这边的增量永远发不出去，
	// 现象是「新群在对端就是不存在」，双方日志都干净。
	if cursor > maxSeq {
		cursor = maxSeq
	}

	// 🔴 必须给空切片而不是 nil：nil 会被编码成 `"rooms": null`，
	// 而对端的 nil 有专门含义（「没告诉我们成员表，别动本地成员」）。
	// 两者混起来，一次"这一页恰好没有群"的响应就会被解读成"对端没说"，
	// 游标推进了但数据没到。
	rooms := make([]federation.WireRoom, 0, len(rows))
	for i := range rows {
		rooms = append(rooms, toWireRoom(rows[i]))
	}

	out := federation.RoomPage{
		Node:   federation.NodeIDString(app.Config.NodeID),
		Realm:  app.Config.Realm,
		Digest: digest,
		Cursor: cursor,
		More:   more,
		Rooms:  rooms,
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// toWireRoom 把库里的房间转成线上格式。
//
// 与 fedsync 的 toDirectoryRoom 是**一对反向转换**，两边都必须逐字段写出来：
// 用一个共用结构做（de）序列化，就会让「内部加一列」悄悄变成「协议多一个字段」。
// 协议是要跟回滚版本共存的，加字段必须是一次有意识的选择。
func toWireRoom(r store.DirectoryRoom) federation.WireRoom {
	out := federation.WireRoom{
		ID:                    r.ID,
		Name:                  r.Name,
		Description:           r.Description,
		AvatarObject:          r.AvatarObject,
		Announcement:          r.Announcement,
		AnnouncementUpdatedAt: r.AnnouncementUpdatedAt,
		OwnerID:               r.OwnerID,
		Status:                r.Status,
		MaxMembers:            r.MaxMembers,
		HomeNode:              r.HomeNode,
		FedSeq:                r.FedSeq,
		CreatedAt:             r.CreatedAt,
		DissolvedAt:           r.DissolvedAt,
	}
	// 空切片 = 「这个群确实一个人都没有」，会被对端当成"清空成员"执行；
	// nil = 「没告诉你」。这里永远是前者，因为 ListDirectoryRooms 会填好。
	out.Members = make([]federation.WireRoomMember, 0, len(r.Members))
	for _, m := range r.Members {
		out.Members = append(out.Members, federation.WireRoomMember{
			AccountID: m.AccountID,
			Role:      m.Role,
			JoinedAt:  m.JoinedAt,
			LeftAt:    m.LeftAt,
		})
	}
	// v0.30.0：待处理邀请跟着房间一起下发，理由与成员表相同 ——
	// 被邀请人可能住在别的节点，他得在自己那台机器上看见「有人邀我进群」。
	// 同样是「空切片 = 确实没有」，nil 只有旧版本对端才会产生。
	out.Invitations = make([]federation.WireRoomInvite, 0, len(r.Invitations))
	for _, inv := range r.Invitations {
		out.Invitations = append(out.Invitations, federation.WireRoomInvite{
			ID:        inv.ID,
			InviterID: inv.InviterID,
			InviteeID: inv.InviteeID,
			CreatedAt: inv.CreatedAt,
			ExpiresAt: inv.ExpiresAt,
		})
	}
	return out
}
