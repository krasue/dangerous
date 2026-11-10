// 清单推送落地端点（v0.31.0 / P5-1）。
//
// 用户要的是「联邦所有主机由管理员统一设置，一台服务器改了要立即同步到所有服务器」。
// 这句话拆成两个能力：
//
//	① 谁能改 —— 清单里写入 authority（唯一签发节点 + 它的公钥）；
//	② 多快生效 —— 签发节点在发布成功后**主动推**给所有邻居，秒级落地。
//
// 这个文件是 ② 的接收端。它与 60 秒一轮的拉取走**同一个校验函数**
// （federation.ValidateUpgrade）—— 两条路各写一套判断，早晚会出现
// 「推过去的收了、拉回来的拒了」，而现象是「有的节点更新了、有的没有」，
// 排查时两边日志都很干净。
package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/qclaw/dangerous/internal/federation"
)

func (app *App) handleFederationManifestApply(w http.ResponseWriter, r *http.Request) {
	body, ok := readFedBody(w, r)
	if !ok {
		return
	}
	peer, err := app.authenticateS2S(r, body)
	if err != nil {
		// 注意：这里用的是**本地当前清单**里的公钥。推送一份「新增了节点」的
		// 清单时，新节点还不在这台机器的清单里，但签发节点一定在 —— 所以鉴权
		// 仍然过得去。反过来说，任何不在当前清单里的机器都推不进来。
		fedAuthReject(w, err)
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本节点未就绪")
		return
	}
	var in federation.Manifest
	if err := decodeRawJSON(body, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_manifest", "请求体不是一份合法清单")
		return
	}

	ctx := r.Context()
	local, lerr := app.currentManifest(ctx)
	if lerr != nil {
		writeError(w, http.StatusServiceUnavailable, "federation_unavailable", "本地清单不可用")
		return
	}
	if err := federation.ValidateUpgrade(local, in, federation.TrustedKeys(local)); err != nil {
		switch {
		case errors.Is(err, federation.ErrManifestStale):
			// 不是故障：多半是这台机器自己刚更新过，或者另一条路径先推到了。
			// 回 200 + applied=false，让签发节点知道"我不用再等它"。
			writeJSON(w, http.StatusOK, map[string]any{
				"applied": false, "rev": local.Rev, "reason": err.Error(),
			})
		case errors.Is(err, federation.ErrManifestAuthority),
			errors.Is(err, federation.ErrManifestNoSig):
			// 这是安全事件级别：有人在冒充签发节点，或者签发权对不上。
			slog.Warn("联邦清单：推送被拒",
				"from", peer.ID, "rev", in.Rev, "issued_by", in.IssuedBy,
				"authority", in.Authority.Node, "err", err)
			writeError(w, http.StatusForbidden, "manifest_rejected", err.Error())
		default:
			writeError(w, http.StatusBadRequest, "bad_manifest", err.Error())
		}
		return
	}

	sig := ""
	if len(in.Signatures) > 0 {
		sig = in.Signatures[0].Sig
	}
	if err := app.Store.SaveManifest(ctx, in, sig); err != nil {
		slog.Error("联邦清单：推送落库失败", "from", peer.ID, "rev", in.Rev, "err", err)
		writeError(w, http.StatusInternalServerError, "save_failed", "清单落库失败")
		return
	}
	// 热生效：currentManifest 每次都读库，所以邻居列表、公钥、选点策略
	// 在下一个请求就用新的，不需要重启进程。（这条写进注释是因为曾经有人
	// 想给 App 加一个 manifest 缓存字段 —— 那样就得再做失效通知，何必。）
	slog.Info("联邦清单：已按推送生效",
		"from", peer.ID, "rev", in.Rev, "issued_by", in.IssuedBy,
		"authority", in.Authority.Node, "nodes", len(in.Nodes))
	writeJSON(w, http.StatusOK, map[string]any{"applied": true, "rev": in.Rev})
}
