// 「加入联邦即降级」的接收端（v0.32.0 / P5）。
//
// 产品规则：一台机器加入联邦后，它上面的管理员全部降级成普通成员 ——
// 管理权只有一处，否则「统一治理」立刻退化成「三台机器各管一摊」，
// 而用户看到的仍然是「我在这台批了人，那台还显示待审」。
//
// 为什么由**接收方**执行：
//   账号的归属节点是它的家。在别的机器上 UPDATE 一条 replica，下一轮目录同步
//   就会被真实值盖回来 —— 现象是「降级成功了两分钟又变回管理员」，
//   而且两边日志都干净。所以请求方只说「我要加入了」，降谁由接收方自己算。
package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/qclaw/dangerous/internal/federation"
)

func (app *App) handleFederationDemoteAdmins(w http.ResponseWriter, r *http.Request) {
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
	var in federation.DemoteAdminsRequest
	if err := decodeRawJSON(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求体格式错误")
		return
	}

	self := federation.NodeIDString(app.Config.NodeID)
	// ① 说的必须是我，不是别人。否则一个节点可以要求另一台降级别家节点的人。
	if in.Node != "" && in.Node != self {
		writeError(w, http.StatusBadRequest, "wrong_node",
			"这条请求针对的是 "+in.Node+"，本节点是 "+self)
		return
	}
	// ② 只有本网络的签发节点提这个要求才认。
	//
	// 这不是多余的：能过 S2S 验签只证明「你是清单里的某台机器」，不证明
	// 「你有权改我的权限结构」。加入联邦的顺序决定了这一刻本地清单已经
	// 收敛到含 authority 的版本（两边各自 probe + 确认指纹之后才可能互相发请求）。
	local, lerr := app.currentManifest(r.Context())
	if lerr != nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本地清单不可用")
		return
	}
	if !local.HasAuthority() || local.Authority.Node != peer.ID {
		writeError(w, http.StatusForbidden, "not_authority",
			"只有本网络的签发节点可以要求降级，当前签发节点是 "+authorityOrNone(local))
		return
	}

	n, err := app.Store.DemoteNodeAdmins(r.Context(), app.Config.NodeID)
	if err != nil {
		slog.Error("联邦：降级本节点管理员失败", "from", peer.ID, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "降级失败")
		return
	}
	slog.Info("联邦：本节点管理员已降级", "from", peer.ID, "demoted", n, "reason", in.Reason)
	writeJSON(w, http.StatusOK, map[string]any{"demoted": n})
}

// authorityOrNone 只用于把错误话说清楚（空值时说明还没定签发权）。
func authorityOrNone(m federation.Manifest) string {
	if m.HasAuthority() {
		return m.Authority.Node
	}
	return "（尚未确定）"
}
