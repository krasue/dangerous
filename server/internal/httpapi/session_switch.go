// 跨节点会话交接的两个接口（v0.25.0 / P3）。
//
//   POST /api/v1/session/switch-ticket   （登录态：我要去 nX，给我一张票）
//   POST /api/v1/session/switch          （匿名：我拿着票来了，换一个 token）
//
// 为什么签发要登录态而兑换要匿名：兑换发生在**另一个 origin** 上，
// 那一刻浏览器里没有那边的 token（同源策略），所以它只可能匿名调用。
// 它凭什么被信任？凭票上的签名 —— 而验签的公钥来自已签名的清单。
package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

type issueSwitchTicketRequest struct {
	ToNode string `json:"to_node"`
}

type issueSwitchTicketResponse struct {
	Ticket     string `json:"ticket"`
	NodeID     string `json:"node_id"`
	Target     string `json:"target"`
	ExpiresIn  int    `json:"expires_in"`
	ExpiresAt  string `json:"expires_at"`
	MustChange bool   `json:"must_change_password"`
}

// handleIssueSwitchTicket 签发一张一次性交接票。
//
// 校验顺序按「越便宜越前」：目标存在 → 不是自己 → 同 realm → 有对外地址。
// 任何一条不过都不签：签出去就等于替用户认定「那个节点可以接住他」。
func (app *App) handleIssueSwitchTicket(w http.ResponseWriter, r *http.Request, a store.Account) {
	var req issueSwitchTicketRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(app.NodePriv) == 0 {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未加载节点密钥，无法签发交接票")
		return
	}
	toID, err := federation.ParseNodeID(strings.TrimSpace(req.ToNode))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_node", "目标节点号非法")
		return
	}
	if toID == app.Config.NodeID {
		// 同节点切换没有意义，但**不能**当成错误静默返回：调用方多半是
		// 把「当前节点」也放进了候选列表，它会一直重试到这里。
		writeError(w, http.StatusBadRequest, "same_node", "目标节点就是当前节点")
		return
	}

	m, err := app.currentManifest(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "联邦清单暂不可用")
		return
	}
	var target *federation.NodeEntry
	for i := range m.Nodes {
		if m.Nodes[i].ID == federation.NodeIDString(toID) {
			target = &m.Nodes[i]
			break
		}
	}
	if target == nil {
		writeError(w, http.StatusNotFound, "unknown_node", "网络里没有这个节点")
		return
	}
	for _, revoked := range m.Revoked {
		if revoked == target.ID {
			// 被吊销的节点可能还在应答，但不能再往它那里导流。
			writeError(w, http.StatusConflict, "node_revoked", "该节点已被移出网络")
			return
		}
	}
	if target.Unreachable() {
		writeError(w, http.StatusConflict, "node_unreachable", "该节点没有配置对外地址")
		return
	}
	if target.Realm != app.Config.Realm {
		// 跨 realm 换节点等于把账号交给另一套管理权，票据里连 realm 都不该出现第二种值。
		writeError(w, http.StatusForbidden, "cross_realm_switch_unsupported",
			"只能在同一个信任域内切换节点")
		return
	}

	jti, err := randomHex(16)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	exp := time.Now().Add(federation.SwitchTicketTTL)
	ticket, err := federation.SwitchTicket{
		V:     federation.SwitchTicketVersion,
		JTI:   jti,
		Acc:   itoa64(a.ID),
		From:  federation.NodeIDString(app.Config.NodeID),
		To:    target.ID,
		Realm: app.Config.Realm,
		Exp:   exp.Unix(),
	}.Encode(app.NodePriv)
	if err != nil {
		slog.Error("联邦：交接票签发失败", "err", err, "to", target.ID)
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}

	writeJSON(w, http.StatusOK, issueSwitchTicketResponse{
		Ticket:     ticket,
		NodeID:     target.ID,
		Target:     strings.TrimSuffix(strings.TrimSpace(target.API), "/"),
		ExpiresIn:  int(federation.SwitchTicketTTL / time.Second),
		ExpiresAt:  exp.UTC().Format(time.RFC3339),
		MustChange: a.MustChangePassword,
	})
}

type redeemSwitchTicketRequest struct {
	Ticket string `json:"ticket"`
}

// handleRedeemSwitchTicket 兑换一张交接票，返回一个**本节点**的正常会话。
//
// 拒绝时的错误码刻意分开（bad_ticket / unknown_issuer / wrong_node /
// cross_realm / ticket_expired / ticket_used / account_not_synced）：
// 这一侧全部发生在「票本身已经验过签」之后，泄露的不是秘密，
// 而是**排障线索** —— 少了它们，「切换失败」只能靠猜是时钟、是域名还是没同步。
func (app *App) handleRedeemSwitchTicket(w http.ResponseWriter, r *http.Request) {
	var req redeemSwitchTicketRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	t, sig, err := federation.DecodeSwitchTicket(req.Ticket)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_ticket", "交接票格式非法")
		return
	}

	m, err := app.currentManifest(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "联邦清单暂不可用")
		return
	}
	var issuer *federation.NodeEntry
	for i := range m.Nodes {
		if m.Nodes[i].ID == t.From {
			issuer = &m.Nodes[i]
			break
		}
	}
	// 吊销名单里的节点不得再作为签发方：它可能还在跑，也可能已经换人。
	for _, revoked := range m.Revoked {
		if revoked == t.From {
			issuer = nil
			break
		}
	}
	if issuer == nil || issuer.PubKey == "" {
		writeError(w, http.StatusUnauthorized, "unknown_issuer", "签发节点不在已知网络里")
		return
	}
	if !federation.VerifySwitchTicket(t, sig, issuer.PubKey) {
		writeError(w, http.StatusUnauthorized, "bad_ticket", "交接票验签失败")
		return
	}
	if t.To != federation.NodeIDString(app.Config.NodeID) {
		// 走错门：告诉它该找谁，客户端就能自己纠正一次（不必让用户重登）。
		w.Header().Set("X-Fed-Node", federation.NodeIDString(app.Config.NodeID))
		writeError(w, http.StatusConflict, "wrong_node", "这张票不是签给本节点的")
		return
	}
	if t.Realm != app.Config.Realm {
		writeError(w, http.StatusForbidden, "cross_realm", "票据的信任域与本节点不同")
		return
	}
	if !federation.SwitchTicketFresh(t, time.Now()) {
		writeError(w, http.StatusUnauthorized, "ticket_expired", "交接票已过期")
		return
	}

	accID, err := parseDecimalInt64(t.Acc)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_ticket", "交接票里的账号非法")
		return
	}
	a, err := app.Store.GetActiveAccountByID(r.Context(), accID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// 最可能的真因：目录还没同步到这台机器（P1 的 10 秒窗口）。
			slog.Warn("联邦：交接票指向的账号在本节点不存在或不可用",
				"account", accID, "from", t.From)
			writeError(w, http.StatusNotFound, "account_not_synced",
				"该账号尚未同步到本节点，请稍后重试或直接登录")
			return
		}
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "服务端错误")
		return
	}
	if a.AccountKind == "bot" {
		writeError(w, http.StatusForbidden, "bot_no_login", "机器人账号不可登录")
		return
	}
	// 不再单独查一遍「这个账号属不属于本域」：前面两道已经把它钉死了 ——
	// 票据的 realm 必须等于本节点 realm，而目录同步（fedsync.validateRemote）
	// 只接收 home_realm 与本域一致的账号副本。再加一次查询只是多一次往返。

	token, hash, err := newToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	ttl := app.SessionTTL
	if ttl <= 0 {
		ttl = 30 * 24 * time.Hour
	}
	fromID, _ := federation.ParseNodeID(t.From)
	ok, err := app.Store.ConsumeSwitchTicket(r.Context(), t.JTI, a.ID,
		fromID, app.Config.NodeID, hash, time.Now().Add(ttl))
	if err != nil {
		slog.Error("联邦：交接票兑换失败", "err", err, "account", a.ID)
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "服务端错误")
		return
	}
	if !ok {
		// 票已被用过。这里**不**区分「重放」与「并发重复点击」：
		// 两者对调用方的处置是一样的（重新申请一张票）。
		writeError(w, http.StatusUnauthorized, "ticket_used", "交接票已被使用")
		return
	}

	slog.Info("联邦：会话已交接", "account", a.ID, "from", t.From,
		"to", federation.NodeIDString(app.Config.NodeID))
	writeJSON(w, http.StatusOK, loginResponse{
		Token:              token,
		Account:            viewAccount(a),
		MustChangePassword: a.MustChangePassword,
	})
}

// randomHex 取 n 字节熵并转成 hex。**失败必须冒泡**：jti 的可预测
// 等于「票据可被旁人抢先兑换」，那种错不能靠时间戳兜底。
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// parseDecimalInt64 解析票据里的十进制账号号。
// 单独写一个而不是 strconv 直调，是为了在错误信息里带上「这是票据字段」，
// 免得和别的 ParseInt 混在日志里分不清。
func parseDecimalInt64(s string) (int64, error) {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 {
		return 0, errors.New("非法十进制账号号")
	}
	return v, nil
}
