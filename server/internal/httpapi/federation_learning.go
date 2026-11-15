// 学习条目跨节点导出（v0.53.0）。
//
// GET /api/v1/federation/learning?since=&limit=
//
// 为什么需要这个接口：机器人的知识库与记忆在 bot_learning_items 里，而这张表
// 从来没有被复制过。后果是「知识属于写它的那台机器，不属于那台机器人」——
// 人在 n1 私聊一台住在 n0 的机器人，n1 的运行时查本地表一条都没有，机器人
// 照样回话、语气正常，但什么都不知道，两边日志全绿。
//
// 为什么必须签名：响应体里是 body_cipher / title_cipher。虽然都是密文，
// 但**两端共享同一把消息 KEK**，而且 AAD（learn:<bot_id>:<item_id>:<field>）
// 不含节点号 —— 等于说：谁能拿到这段响应，谁就拿到了那些知识与记忆的明文
// （"这个人是做什么的、他住哪、他上週说了什么"）。所以它和目录 / 好友图谱 /
// 机器人配置同级，只给清单内同 realm 的节点。
//
// 只导出**本节点拥有的**条目（store.ListLearningForNode 的 `home_node = $1`）。
// 收窄导出集合不是省流量，是防止回声：把自己从对端复制来的副本再吐回去，
// 两台机器会互相认定"对方还有这条"，行数一轮比一轮多。
//
// 分页是 fed_seq 游标（since），不是 offset：同步过程中随时会有新条目入库、
// 老条目被归档（两者都涨 fed_seq），offset 会漏行或重复行。
package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// fedLearningPageLimit 是学习条目单页的硬上限（服务端说了算，客户端只能要更小）。
//
// 一条正文最长 4000 字符（learn.MaxBodyChars），密文 base64 之后单条约 16KB；
// 50 条 ≈ 800KB，隧道上是可以接受的一口。**不放开到 500 条**：那是一页 8MB，
// 一次拉取就能把对端打挂（而超时是整轮重来，永远同步不完）。
const fedLearningPageLimit = 50

// handleFederationLearning 按 fed_seq 游标导出本节点自己的学习条目。
func (app *App) handleFederationLearning(w http.ResponseWriter, r *http.Request) {
	// 先验签再碰库存不存在：反过来的话，陌生人能通过 503/500 的差异探出这台
	// 机器有没有连库。这条对这个端点尤其重要 —— payload 里装着**某个真人的
	// 记忆**（可能是住址、病史、家庭关系），哪怕只是"能否探测到这台机器有
	// 学习条目"也已经是泄漏。
	//
	// 错误映射走 fedAuthReject（与 /federation/bots 同一个助手）：它覆盖
	// federation_articles.go:36-48 那五条（realm_mismatch / s2s_expired /
	// s2s_replay / s2s_unknown_node / s2s_bad_signature）之外还多两条
	// （s2s_no_headers、以及兜底的 s2s_rejected）。不在这里再抄一份 switch：
	// 三份逐字相同的映射，改一处漏两处，而漏掉的那条会让对端拿到 500 并
	// 每分钟重试一次。
	peer, err := app.authenticateS2S(r, nil)
	if err != nil {
		fedAuthReject(w, err)
		return
	}
	if peer.ID == "" {
		writeError(w, http.StatusForbidden, "unknown_node", "无法确认对端身份")
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
		return
	}

	q := r.URL.Query()
	since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
	if since < 0 {
		// 负游标没有语义（fed_seq 从 1 起）。归一到 0 = 全量第一页，
		// 而不是 400：对端算错游标时，让它重拉一遍全量比让它一直失败安全。
		since = 0
	}
	// 与 federation_articles.go:61-64 同款：缺省就取上限，客户端只能要更小。
	// 不接受"更大"—— 上限的意义就是不许对端决定我们一次吐多少。
	limit := fedLearningPageLimit
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 && v < limit {
		limit = v
	}

	items, cursor, more, err := app.Store.ListLearningForNode(r.Context(), app.Config.NodeID, since, limit)
	if err != nil {
		if errors.Is(err, store.ErrDisabled) {
			writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
			return
		}
		// 🔴 错误串里可能含 SQL 片段，绝不回给客户端。
		slog.Error("federation: list learning items failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "学习条目查询失败")
		return
	}

	out := federation.LearningPage{
		Node:   federation.NodeIDString(app.Config.NodeID),
		Realm:  app.Config.Realm,
		Cursor: cursor,
		More:   more,
		// 空数组而不是 nil：nil 在 JSON 里是 null，而对端要把
		// "本节点一条知识都没有"与"它是旧版本、压根没这个字段"分开处理。
		Items: make([]federation.WireLearningItem, 0, len(items)),
	}
	for _, it := range items {
		out.Items = append(out.Items, toWireLearningItem(it))
	}
	// no-store：这里面是知识与记忆的密文，任何中间层缓存都等于多存了一份。
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// toWireLearningItem 把内部行转成线上格式。
//
// 密文列**原样复制字节**（[]byte → base64），不解密也不重新加密：
// LearnAAD 只绑 (bot_id, item_id, field)，不含节点号，所以同一把 KEK 下
// 搬过去仍然解得开。重加密反而会引入"两端 KEK 不同"时更隐蔽的失败
// （能写进去，但只有一边能读）。
//
// 每一项都显式列出来（不用结构体直转）：两个结构体的字段增减不会静默通过，
// 而"少搬一个字段"的表现往往是"同步成功了，只是标题全没了"。
func toWireLearningItem(it store.RemoteLearningItem) federation.WireLearningItem {
	return federation.WireLearningItem{
		ID:          it.ID,
		BotID:       it.BotID,
		Scope:       it.Scope,
		OwnerUserID: it.OwnerUserID,
		Kind:        it.Kind,
		TitleCipher: it.TitleCipher,
		BodyCipher:  it.BodyCipher,
		BodySHA256:  it.BodySHA256,
		BodyChars:   it.BodyChars,
		Source:      it.Source,
		Confidence:  it.Confidence,
		State:       it.State,
		HomeNode:    it.HomeNode,
		FedSeq:      it.FedSeq,
		CreatedAt:   it.CreatedAt,
		UpdatedAt:   it.UpdatedAt,
		LastUsedAt:  it.LastUsedAt,
	}
}
