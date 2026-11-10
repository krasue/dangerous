package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/normalize"
	"github.com/qclaw/dangerous/internal/sensitive"
	"github.com/qclaw/dangerous/internal/store"
)

// loginPullBudget 是登录兜底拉取的时间上限。
//
// 不能给太长：用户此刻正盯着登录按钮。2.5 秒足够一次跨公网隧道往返加落库，
// 超过就当作「对端也拉不到」，照常返回 401 —— 那时用户重试一次即可，
// 而轻推通常早已把账号送过来了，兜底只是保险。
const loginPullBudget = 2500 * time.Millisecond

// pullDirectoryForLogin 为「本机查不到这个用户名」的登录请求，向对端补拉一次目录。
//
// 返回 true 表示确实写入了新账号，调用方应重试一次查询。
//
// 三道闸：联邦没开（单机部署）直接返回；上一次还在跑就跳过；距上次不足
// loginPullMinGap 也跳过 —— 见 App 里 loginPullMinGap 的注释（防放大攻击）。
func (app *App) pullDirectoryForLogin(ctx context.Context) bool {
	if app.FedSync == nil {
		return false
	}
	app.loginPullMu.Lock()
	if app.loginPullBusy || time.Since(app.loginPullAt) < loginPullMinGap {
		app.loginPullMu.Unlock()
		return false
	}
	app.loginPullAt = time.Now()
	app.loginPullBusy = true
	app.loginPullMu.Unlock()
	defer func() {
		app.loginPullMu.Lock()
		app.loginPullBusy = false
		app.loginPullMu.Unlock()
	}()

	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loginPullBudget)
	defer cancel()
	start := time.Now()
	n, err := app.FedSync.PullDirectoryOnly(cctx)
	if err != nil {
		// 对端挂着是常态，不是错误路径：这里只留一条 info 级的痕迹。
		slog.Info("登录兜底：向对端补拉目录未成功", "err", err)
		return false
	}
	if n > 0 {
		slog.Info("登录兜底：已从对端补到账号", "accounts", n,
			"elapsed_ms", time.Since(start).Milliseconds())
	}
	return n > 0
}

// containsRejectTerm 用统一词库快照判断归一化用户名/昵称是否命中 reject 词。
// 命中词本身绝不进入日志 / 错误详情。
func (app *App) containsRejectTerm(r *http.Request, norm string) bool {
	if app.Replacer != nil {
		hit, _ := app.Replacer.RejectHit(norm)
		return hit
	}
	terms, err := app.Store.ListRejectTerms(r.Context())
	if err != nil {
		return false
	}
	normalizedTerms := make([]string, 0, len(terms))
	for _, t := range terms {
		if n := normalize.Username(t); n != "" {
			normalizedTerms = append(normalizedTerms, n)
		}
	}
	hit, _ := sensitive.New(normalizedTerms).Hit(norm)
	return hit
}

type registerRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Phone    string `json:"phone"`
	Nickname string `json:"nickname"`
	Gender   *int16 `json:"gender"`
	// ApplyNote 是注册申请留言（v0.9.3）：管理员审批时据此判断申请人身份。
	ApplyNote string `json:"apply_note"`
}

type registerResponse struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Status   string `json:"status"`
}

// handleRegister 处理注册：归一化 + 敏感词 reject + 密码哈希 + 手机号加密，落库为 pending。
func (app *App) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	// v0.9.3：手机号改为选填。空字符串表示「不填」，非空才做格式校验。
	req.Phone = strings.TrimSpace(req.Phone)
	req.ApplyNote = strings.TrimSpace(req.ApplyNote)

	// 基础校验（在归一化之前先挡明显非法输入）。
	if len(req.Username) < 1 || len([]rune(req.Username)) > 32 {
		writeError(w, http.StatusUnprocessableEntity, "invalid_username", "用户名长度需在 1–32 个字符之间")
		return
	}
	if len(req.Password) < 8 {
		writeError(w, http.StatusUnprocessableEntity, "weak_password", "密码至少 8 位")
		return
	}
	if req.Phone != "" && !validPhone(req.Phone) {
		writeError(w, http.StatusUnprocessableEntity, "invalid_phone", "手机号格式不正确；不填请留空")
		return
	}
	// 留言选填，但超长直接拒绝（与迁移 0009 的 CHECK 上限一致）。
	if len([]rune(req.ApplyNote)) > 200 {
		writeError(w, http.StatusUnprocessableEntity, "invalid_apply_note", "申请留言最多 200 个字符")
		return
	}
	if req.Gender != nil && (*req.Gender < 0 || *req.Gender > 2) {
		writeError(w, http.StatusUnprocessableEntity, "invalid_gender", "性别取值非法")
		return
	}

	// 归一化（R15：校验与唯一索引都建在归一化值上）。
	norm := normalize.Username(req.Username)
	if norm == "" {
		writeError(w, http.StatusUnprocessableEntity, "invalid_username", "用户名不能只含符号或空白")
		return
	}

	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
		return
	}
	if app.Phone == nil && req.Phone != "" {
		// 只有「填了手机号」才需要 KEK 加密；不填手机号不阻塞注册（v0.9.3）。
		writeError(w, http.StatusServiceUnavailable, "kek_missing", "手机号密钥未配置，请留空手机号后再试")
		return
	}

	// 敏感词 reject（服务端权威校验，第二道关口；客户端提示为第一道）。
	// 优先用 Replacer 的原子快照（词库热更新免重启）；未装配时回落 DB 查询，语义不回归。
	if app.containsRejectTerm(r, norm) {
		writeError(w, http.StatusUnprocessableEntity, "sensitive_word", "用户名包含敏感词，请更换")
		return
	}

	// 密码哈希 +（可选）手机号加密/查重。
	hash, err := crypto.HashPassword(req.Password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	var phoneCipher, phoneHash []byte
	if req.Phone != "" {
		phoneCipher, err = app.Phone.Encrypt(req.Phone)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
			return
		}
		phoneHash = app.Phone.LookupHash(req.Phone)
	}

	a, err := app.Store.CreateAccount(r.Context(), store.CreateAccountParams{
		Username:     req.Username,
		UsernameNorm: norm,
		PasswordHash: hash,
		PhoneCipher:  phoneCipher,
		PhoneHash:    phoneHash,
		Nickname:     strings.TrimSpace(req.Nickname),
		Gender:       req.Gender,
		Status:       "pending",
		ApplyNote:    req.ApplyNote,
		// v0.23.0：归属必须落在本节点 —— 否则这个人的目录由别的节点发布，
		// 而那边没有他的数据，他会永远只在注册的那台机器上存在。
		HomeNode:  app.Config.NodeID,
		HomeRealm: app.Config.Realm,
	})
	if err != nil {
		switch {
		case errors.Is(err, store.ErrUsernameTaken):
			writeError(w, http.StatusConflict, "username_taken", "该用户名已被占用")
		case errors.Is(err, store.ErrPhoneTaken):
			// 0009 起手机号允许重复，唯一索引已删；此分支仅在未迁移的旧库上兜底。
			writeError(w, http.StatusConflict, "phone_taken", "该手机号已注册过，请直接登录")
		default:
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		}
		return
	}

	writeJSON(w, http.StatusCreated, registerResponse{ID: a.ID, Username: a.Username, Status: a.Status})

	// v0.36.0：刚建的账号要**立刻**让对端知道，否则用户跑到另一台去登录，
	// 得到的是「用户名或密码错误」——而它其实只是还没同步过去。
	// 放在 writeJSON 之后：响应先出去，轻推是尽力而为，绝不拖慢注册。
	if app.FedSync != nil {
		app.FedSync.NotifyDirectoryChanged()
	}
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type loginResponse struct {
	Token              string      `json:"token"`
	Account            accountView `json:"account"`
	MustChangePassword bool        `json:"must_change_password"`
}

// handleLogin 校验凭据后按账号状态分流：active 发 token，其余状态返回对应 code。
func (app *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
		return
	}

	norm := normalize.Username(strings.TrimSpace(req.Username))
	// v0.22.0：登录按 (realm, norm) 优先取本域账号 —— 跨 realm 允许重名。
	a, err := app.Store.GetAccountByUsernameNormPreferred(r.Context(), norm, app.Config.Realm)
	if err != nil || a.ID == 0 {
		// v0.36.0：本机没有这个人 —— 但可能是刚在**另一台**注册/审批的。
		// 当场向对端要一次目录增量，拿到就重试一次。这样「一个服务器注册，
		// 另一个马上能用它登录」不再依赖轻推是否送达。
		if app.pullDirectoryForLogin(r.Context()) {
			a, err = app.Store.GetAccountByUsernameNormPreferred(r.Context(), norm, app.Config.Realm)
		}
	}
	if err != nil || a.ID == 0 {
		// 统一文案防用户名枚举。
		writeError(w, http.StatusUnauthorized, "bad_credentials", "用户名或密码错误")
		return
	}
	// v0.19.0 / D1：机器人账号永不登录、无密码、不占登录态。
	// 三处登录链早退之一；必须放在校验密码之前，杜绝任何以 bot 身份拿 token 的可能。
	if a.AccountKind == "bot" {
		writeError(w, http.StatusForbidden, "bot_no_login", "机器人账号不可登录")
		return
	}
	ok, err := crypto.VerifyPassword(req.Password, a.PasswordHash)
	if err != nil || !ok {
		writeError(w, http.StatusUnauthorized, "bad_credentials", "用户名或密码错误")
		return
	}
	// B1/C3：软删账号一律用统一的 bad_credentials 拒绝（防枚举，与「密码错误」完全一致）。
	if a.DeletedAt != nil {
		writeError(w, http.StatusUnauthorized, "bad_credentials", "用户名或密码错误")
		return
	}

	switch a.Status {
	case "pending":
		writeError(w, http.StatusForbidden, "pending", "账号等待管理员批准")
		return
	case "rejected":
		writeError(w, http.StatusForbidden, "rejected", "申请未通过")
		return
	case "disabled":
		writeError(w, http.StatusForbidden, "disabled", "账号已被封禁")
		return
	case "active":
		// 正常登录。
	default:
		writeError(w, http.StatusForbidden, "unknown_status", "账号状态异常")
		return
	}

	token, hash, err := newToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	ttl := app.SessionTTL
	if ttl <= 0 {
		ttl = 30 * 24 * time.Hour
	}
	if err := app.Store.CreateSession(r.Context(), a.ID, hash, time.Now().Add(ttl)); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	writeJSON(w, http.StatusOK, loginResponse{
		Token:              token,
		Account:            viewAccount(a),
		MustChangePassword: a.MustChangePassword,
	})
}

// handleLogout 注销当前会话。
func (app *App) handleLogout(w http.ResponseWriter, r *http.Request, _ store.Account) {
	token := bearerToken(r)
	sum := sha256.Sum256([]byte(token))
	if err := app.Store.DeleteSession(r.Context(), sum[:]); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type changePasswordRequest struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
}

// handleChangePassword 校验旧密码后更新，并清除首登改密标记。
func (app *App) handleChangePassword(w http.ResponseWriter, r *http.Request, a store.Account) {
	// v0.19.0 / D1：机器人账号没有登录主体，禁止改密（三处早退之一）。
	if a.AccountKind == "bot" {
		writeError(w, http.StatusForbidden, "bot_no_login", "机器人账号不可修改密码")
		return
	}
	var req changePasswordRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.NewPassword) < 8 {
		writeError(w, http.StatusUnprocessableEntity, "weak_password", "密码至少 8 位")
		return
	}
	ok, err := crypto.VerifyPassword(req.OldPassword, a.PasswordHash)
	if err != nil || !ok {
		writeError(w, http.StatusUnauthorized, "bad_credentials", "旧密码错误")
		return
	}
	hash, err := crypto.HashPassword(req.NewPassword)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	if err := app.Store.UpdatePassword(r.Context(), a.ID, hash); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// meResponse 是 /me 的响应，额外携带首登改密标记。
type meResponse struct {
	accountView
	MustChangePassword bool `json:"must_change_password"`
}

// handleMe 返回当前登录账号的脱敏视图与首登改密标记。
func (app *App) handleMe(w http.ResponseWriter, r *http.Request, a store.Account) {
	writeJSON(w, http.StatusOK, meResponse{
		accountView:        viewAccount(a),
		MustChangePassword: a.MustChangePassword,
	})
}

// newToken 生成 32 字节随机 token（hex），并返回其 SHA-256 摘要用于落库。
func newToken() (string, []byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	token := hex.EncodeToString(b)
	sum := sha256.Sum256([]byte(token))
	return token, sum[:], nil
}

// validPhone 校验中国大陆手机号：11 位、1 开头、全数字。
func validPhone(phone string) bool {
	if len(phone) != 11 || phone[0] != '1' {
		return false
	}
	for _, c := range phone {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
