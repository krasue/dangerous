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
// v0.9.3：手机号改为选填（可能为空），并新增申请留言，供管理员判断申请人身份。
type pendingView struct {
	accountView
	Phone     string `json:"phone"`
	CreatedAt string `json:"created_at"`
	ApplyNote string `json:"apply_note"`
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
		v := pendingView{
			accountView: viewAccount(p),
			CreatedAt:   p.CreatedAt.Format(time.RFC3339),
			ApplyNote:   p.ApplyNote,
		}
		// 手机号选填：未填时密文为 NULL，直接留空，不能显示成「(解密失败)」。
		if len(p.PhoneCipher) > 0 && app.Phone != nil {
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
// 审批员可 approve/reject；封禁/解封（disable/enable）仅管理员。
func (app *App) handleAdminReview(w http.ResponseWriter, r *http.Request, operator store.Account) {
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
	if (action == "disable" || action == "enable") && !operator.IsAdmin() {
		writeError(w, http.StatusForbidden, "forbidden", "封禁/解封仅管理员可操作")
		return
	}

	norm := normalize.Username(strings.TrimSpace(req.Username))
	target, err := app.Store.GetAccountByUsernameNorm(r.Context(), norm)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "账号不存在")
		return
	}
	if target.ID == operator.ID {
		writeError(w, http.StatusBadRequest, "self_review", "不能审批自己")
		return
	}

	if err := app.Store.ReviewAccount(r.Context(), operator.ID, target.ID, action, strings.TrimSpace(req.Note)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "账号不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})

	// v0.36.0：审批/封禁/解封都会改 account_status，而对端的登录判据就是它 ——
	// 不推这一下，刚批准的人在另一台还是「等待管理员批准」。
	if app.FedSync != nil {
		app.FedSync.NotifyDirectoryChanged()
	}
}

type setRoleRequest struct {
	Username string `json:"username"`
	Role     string `json:"role"`
}

// roleLabelCN 把角色枚举翻成后台能看到的中文。
// 留痕 note 会原样显示在「操作日志」页，早先直接拼英文枚举，
// 中文界面里就蹦出一行 "set role to approver"（v0.12.1 改）。
func roleLabelCN(role string) string {
	switch role {
	case "admin":
		return "管理员"
	case "approver":
		return "审批员"
	case "user":
		return "普通用户"
	}
	return role
}

// handleSetRole 由管理员设置其他账号的角色（admin / approver / user），写 admin_audit 留痕。
// 不能修改自己的角色，避免把自己降级后锁死（保证始终至少有一名管理员）。
func (app *App) handleSetRole(w http.ResponseWriter, r *http.Request, admin store.Account) {
	var req setRoleRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	role := strings.TrimSpace(req.Role)
	switch role {
	case "admin", "approver", "user":
	default:
		writeError(w, http.StatusUnprocessableEntity, "invalid_role", "role 必须是 admin/approver/user")
		return
	}

	norm := normalize.Username(strings.TrimSpace(req.Username))
	target, err := app.Store.GetAccountByUsernameNorm(r.Context(), norm)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "账号不存在")
		return
	}
	if target.ID == admin.ID {
		writeError(w, http.StatusBadRequest, "self_role_change", "不能修改自己的角色")
		return
	}

	note := "设置角色为" + roleLabelCN(role)
	if err := app.Store.SetRole(r.Context(), admin.ID, target.ID, role, note); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "账号不存在")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
