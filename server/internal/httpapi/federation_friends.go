// 好友关系跨节点导出（v0.24.0 / P2）。
//
// GET /api/v1/federation/friendships?after_owner=&after_friend=&limit=
//
// 为什么需要这个接口：接收端在落库一条跨节点私聊前会再判一次好友关系
// （federation_msg.go 第 ⑥ 步）。好友关系原本只存在各自的节点上 ——
// A 在 n0 把 B 加为好友，n1 上根本没有 (A→B) 这行，于是 A 发往 B 的消息
// 会被 n1 正确地拒掉。功能看起来坏了，其实是校验在正常工作。
//
// 为什么必须有签名：好友图谱是隐私。谁能和谁说话，本身就比消息内容更敏感 ——
// 消息内容还是密文，图谱是明文。所以这个接口和目录接口同级：只给同 realm 的
// 已签名节点，而且**只导出本节点用户的**关系（每条关系由 owner 的归属节点负责）。
package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// handleFederationFriendships 键集分页导出本节点用户的好友关系。
//
// 刻意**不做**「只导出跨节点的那部分」：导出集合一旦收窄，就必须和
// 接收端的 prune 语义严格对齐（prune 删的是「本轮没拉到且 owner 属于对端的行」）。
// 两边对不齐的后果是好友被静默删掉，而现象是「好友没了但谁也说不清为什么」。
// 小社区的 friendships 表只有几百行，全量导出换来的确定性远比那点流量值钱。
func (app *App) handleFederationFriendships(w http.ResponseWriter, r *http.Request) {
	// 先验签再碰库存不存在：否则陌生人能靠 503/500 的差异探出这台机器有没有连库。
	peer, err := app.authenticateS2S(r, nil)
	if err != nil {
		fedAuthReject(w, err)
		return
	}
	// 只问「是不是本节点」：对端当然只该拉我们负责的那部分，
	// 但它也可能误配成拉别人的 —— 那时返回空集比返回别人的数据安全。
	if peer.ID == "" {
		writeError(w, http.StatusForbidden, "unknown_node", "无法确认对端身份")
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
		return
	}

	q := r.URL.Query()
	afterOwner, _ := strconv.ParseInt(q.Get("after_owner"), 10, 64)
	afterFriend, _ := strconv.ParseInt(q.Get("after_friend"), 10, 64)
	if afterOwner < 0 {
		afterOwner = 0
	}
	if afterFriend < 0 {
		afterFriend = 0
	}
	limit := 0
	if v, err := strconv.Atoi(q.Get("limit")); err == nil {
		limit = v
	}

	rows, more, err := app.Store.ListFriendshipsForNode(r.Context(), app.Config.NodeID,
		afterOwner, afterFriend, limit)
	if err != nil {
		if errors.Is(err, store.ErrDisabled) {
			writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
			return
		}
		slog.Error("federation: list friendships failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "好友关系查询失败")
		return
	}

	// 🔴 more=true 但本页为空 = 对端游标算错或我们对 limit 的理解不一致。
	// 不在这里改写成 false：那会让接收端「以为拉完了」而去执行 prune，
	// 半份数据 prune 等于删库。保持 more 原样，让调用方自己停手并留痕。
	out := federation.FriendshipPage{
		Node:        federation.NodeIDString(app.Config.NodeID),
		Realm:       app.Config.Realm,
		Friendships: make([]federation.WireFriendship, 0, len(rows)),
		More:        more,
	}
	for _, f := range rows {
		out.Friendships = append(out.Friendships, federation.WireFriendship{
			OwnerID:   f.OwnerID,
			FriendID:  f.FriendID,
			Status:    f.Status,
			CreatedAt: f.CreatedAt,
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}
