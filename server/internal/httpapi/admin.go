package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/normalize"
	"github.com/qclaw/dangerous/internal/store"
)

// pendingView 是管理员看到的待审批账号视图，含解密后的手机号（便于联系申请者）。
type pendingView struct {
	accountView
	Phone     string `json:"phone"`
	CreatedAt string `json:"created_at"`
}

// handleAdminPending 列出待审批账号（管理员专属）。
func (app *App) handleAdminPending(w http.ResponseWriter, r *http.Request, _ store.Account) {
	pending, err := app.Store.ListPending(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	out := make([]pendingView, 0, len(pending))
	for _, p := range pending {
		v := pendingView{accountView: viewAccount(p), CreatedAt: p.CreatedAt.Format(time.RFC3339)}
		if app.Phone != nil {
			if phone, err := app.Phone.Decrypt(p.PhoneCipher); err == nil {
				v.Phone = phone
			} else {
				v.Phone = "(解密失败)"
			}
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

type reviewRequest struct {
	Username string `json:"username"`
	Action   string `json:"action"`
	Note     string `json:"note"`
}

// handleAdminReview 审批/封禁/解封账号，写 admin_audit 留痕。
func (app *App) handleAdminReview(w http.ResponseWriter, r *http.Request, admin store.Account) {
	var req reviewRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	action := strings.TrimSpace(req.Action)
	switch action {
	case "approve", "reject", "disable", "enable":
	default:
		writeError(w, http.StatusBadRequest, "invalid_action", "action 必须是 approve/reject/disable/enable")
		return
	}

	norm := normalize.Username(strings.TrimSpace(req.Username))
	target, err := app.Store.GetAccountByUsernameNorm(r.Context(), norm)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "账号不存在")
		return
	}
	if target.ID == admin.ID {
		writeError(w, http.StatusBadRequest, "self_review", "不能审批自己")
		return
	}

	if err := app.Store.ReviewAccount(r.Context(), admin.ID, target.ID, action, strings.TrimSpace(req.Note)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "账号不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
