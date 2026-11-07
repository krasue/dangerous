// Package httpapi 挂载 HTTP 路由。
package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/store"
)

// DBStateFunc 返回 "up" / "down"；nil 表示未配置数据库。
type DBStateFunc func(context.Context) string

// App 持有路由所需的全部依赖。
type App struct {
	Version    string
	Store      *store.Store        // 可能为 nil（无数据库模式）
	Phone      *crypto.PhoneCipher // 可能为 nil（未配 KEK 时注册/审批不可用）
	SessionTTL time.Duration
	DBState    DBStateFunc
}

// NewRouter 组装全部路由。
func NewRouter(app *App) http.Handler {
	mux := http.NewServeMux()

	// 存活 / 就绪探针。
	mux.HandleFunc("GET /healthz", app.handleHealth)
	mux.HandleFunc("GET /api/healthz", app.handleHealth)
	mux.HandleFunc("GET /readyz", app.handleReady)
	mux.HandleFunc("GET /api/readyz", app.handleReady)

	// 认证。
	mux.HandleFunc("POST /api/v1/register", app.handleRegister)
	mux.HandleFunc("POST /api/v1/login", app.handleLogin)
	mux.HandleFunc("POST /api/v1/logout", app.withAccount(app.handleLogout))
	mux.HandleFunc("POST /api/v1/change-password", app.withAccount(app.handleChangePassword))
	mux.HandleFunc("GET /api/v1/me", app.withAccount(app.handleMe))
	// 个人资料与二维码名片（均需登录）。
	mux.HandleFunc("PATCH /api/v1/me/profile", app.withAccount(app.handleUpdateProfile))
	mux.HandleFunc("GET /api/v1/me/qrcode", app.withAccount(app.handleMyQrcode))

	// 审批（管理员 + 审批员）。
	mux.HandleFunc("GET /api/v1/admin/pending", app.withApprover(app.handleAdminPending))
	mux.HandleFunc("POST /api/v1/admin/review", app.withApprover(app.handleAdminReview))
	// 角色管理（仅管理员）。
	mux.HandleFunc("POST /api/v1/admin/set-role", app.withAdmin(app.handleSetRole))

	return mux
}

// accountView 是脱敏后的账号视图：绝不含密码哈希、手机号密文/哈希。
// avatar_object 只是对象存储的键（不暴露访问地址/凭据），可安全下发。
type accountView struct {
	ID           int64   `json:"id"`
	Username     string  `json:"username"`
	Nickname     string  `json:"nickname"`
	Gender       *int16  `json:"gender"`
	AvatarObject *string `json:"avatar_object"`
	Status       string  `json:"status"`
	Role         string  `json:"role"`
	IsAdmin      bool    `json:"is_admin"` // 兼容旧字段，等价 role == "admin"
}

func viewAccount(a store.Account) accountView {
	return accountView{
		ID:           a.ID,
		Username:     a.Username,
		Nickname:     a.Nickname,
		Gender:       a.Gender,
		AvatarObject: a.AvatarObject,
		Status:       a.Status,
		Role:         a.Role,
		IsAdmin:      a.IsAdmin(),
	}
}

// ── 鉴权中间件 ──────────────────────────────────────────────

// accountHandler 是已通过鉴权的处理函数，ctx 已注入账号。
type accountHandler func(http.ResponseWriter, *http.Request, store.Account)

// withAccount 校验 Bearer token，把账号传给下一层。
func (app *App) withAccount(next accountHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		if token == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "缺少认证令牌")
			return
		}
		if app.Store == nil {
			writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
			return
		}
		sum := sha256.Sum256([]byte(token))
		a, err := app.Store.GetAccountBySession(r.Context(), sum[:])
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "认证无效或已过期")
			return
		}
		if a.Status == "disabled" {
			writeError(w, http.StatusForbidden, "disabled", "账号已被封禁")
			return
		}
		next(w, r, a)
	}
}

// withAdmin 在 withAccount 之上再校验管理员身份。
func (app *App) withAdmin(next accountHandler) http.HandlerFunc {
	return app.withAccount(func(w http.ResponseWriter, r *http.Request, a store.Account) {
		if !a.IsAdmin() {
			writeError(w, http.StatusForbidden, "forbidden", "需要管理员权限")
			return
		}
		next(w, r, a)
	})
}

// withApprover 在 withAccount 之上校验审批权限（管理员或审批员）。
func (app *App) withApprover(next accountHandler) http.HandlerFunc {
	return app.withAccount(func(w http.ResponseWriter, r *http.Request, a store.Account) {
		if !a.CanApprove() {
			writeError(w, http.StatusForbidden, "forbidden", "需要审批权限")
			return
		}
		next(w, r, a)
	})
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	return ""
}

// ── 通用写响应 ──────────────────────────────────────────────

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Error: errorDetail{Code: code, Message: message}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// decodeJSON 限制请求体 1 MiB 并解析 JSON；失败时已写响应。
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求体格式错误")
		return false
	}
	return true
}
