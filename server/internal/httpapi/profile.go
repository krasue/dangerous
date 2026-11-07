// Package httpapi · 个人资料与二维码名片接口。
//
// 约束：
//
//	-昵称不加密（v1.2 D22），但复用注册同款「归一化 + reject 敏感词」校验；
//	- 请求体用 json.RawMessage 区分「未提供 / 显式清空（null）/ 有值」，
//	  PATCH 语义下允许只提交其中一个字段；
//	- 响应统一走 viewAccount 脱敏，绝不返回 phone_cipher / phone_hash / password_hash。
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/normalize"
	"github.com/qclaw/dangerous/internal/sensitive"
	"github.com/qclaw/dangerous/internal/store"
)

// maxNicknameRunes 是昵称的字数上限（按 Unicode 字符计，非字节）。
const maxNicknameRunes = 32

// updateProfileRequest 是 PATCH /api/v1/me/profile 的请求体。
// 两个字段都是 RawMessage：缺省（nil）与显式 null（[]byte("null")）语义不同。
type updateProfileRequest struct {
	Nickname json.RawMessage `json:"nickname"`
	Gender   json.RawMessage `json:"gender"`
}

// isJSONNull 判断一段 RawMessage 是否为 JSON null（允许前后空白）。
func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// parseProfileBody 把请求体解析为 store 层的更新参数。
// 返回 (参数, 错误码, 错误文案)；错误码为空表示解析成功。
func parseProfileBody(req updateProfileRequest) (store.UpdateProfileParams, string, string) {
	p := store.UpdateProfileParams{}

	if len(req.Nickname) > 0 {
		// 昵称 null 视为「清空」，与提交空串等价；数字/对象等类型一律拒绝。
		if isJSONNull(req.Nickname) {
			p.NicknameSet = true
			p.Nickname = ""
		} else {
			var s string
			if err := json.Unmarshal(req.Nickname, &s); err != nil {
				return store.UpdateProfileParams{}, "invalid_nickname", "昵称必须是字符串"
			}
			p.NicknameSet = true
			p.Nickname = strings.TrimSpace(s)
		}
	}

	if len(req.Gender) > 0 {
		p.GenderSet = true
		if isJSONNull(req.Gender) {
			p.Gender = nil // 显式清空为 SQL NULL
		} else {
			var g int16
			if err := json.Unmarshal(req.Gender, &g); err != nil {
				return store.UpdateProfileParams{}, "invalid_gender", "性别只能是 0 / 1 / 2 或 null"
			}
			p.Gender = &g
		}
	}
	return p, "", ""
}

// validateProfileChange 做与数据库约束一致的纯校验，便于单元测试。
// 返回 (错误码, 错误文案)；错误码为空表示合法。
func validateProfileChange(p store.UpdateProfileParams) (string, string) {
	if !p.NicknameSet && !p.GenderSet {
		return "no_change", "没有需要更新的字段"
	}
	if p.NicknameSet && utf8.RuneCountInString(p.Nickname) > maxNicknameRunes {
		return "invalid_nickname", "昵称最多 32 个字符"
	}
	// accounts.gender 的 CHECK 约束为 (0, 1, 2) 或 NULL。
	if p.GenderSet && p.Gender != nil && (*p.Gender < 0 || *p.Gender > 2) {
		return "invalid_gender", "性别只能是 0 / 1 / 2 或 null"
	}
	return "", ""
}

// nicknameContainsReject 复用注册链路的 reject 词库与归一化规则校验昵称。
// 词库来自 sensitive_words（rule_type=reject, scope=username|both），
// 命中即拒绝，不泄露命中的具体词。
func (app *App) nicknameContainsReject(ctx context.Context, nickname string) (bool, error) {
	norm := normalize.Username(nickname)
	if norm == "" {
		// 纯符号/空白的昵称归一化后为空，没有可匹配内容。
		return false, nil
	}
	// 优先用统一词库原子快照（B2 热更新），未装配时回落 DB。
	if app.Replacer != nil {
		hit, _ := app.Replacer.RejectHit(norm)
		return hit, nil
	}
	terms, err := app.Store.ListRejectTerms(ctx)
	if err != nil {
		return false, err
	}
	normalizedTerms := make([]string, 0, len(terms))
	for _, t := range terms {
		if n := normalize.Username(t); n != "" {
			normalizedTerms = append(normalizedTerms, n)
		}
	}
	hit, _ := sensitive.New(normalizedTerms).Hit(norm)
	return hit, nil
}

// handleUpdateProfile 更新当前登录账号的昵称 / 性别，返回更新后的脱敏视图。
//
// 错误码：bad_request / invalid_nickname / sensitive_word / invalid_gender /
// no_change / not_found / db_unavailable / internal，均为 400 系业务错误（database 类除外）。
func (app *App) handleUpdateProfile(w http.ResponseWriter, r *http.Request, a store.Account) {
	var req updateProfileRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	p, code, message := parseProfileBody(req)
	if code != "" {
		writeError(w, http.StatusBadRequest, code, message)
		return
	}
	if code, message = validateProfileChange(p); code != "" {
		writeError(w, http.StatusBadRequest, code, message)
		return
	}
	if app.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
		return
	}

	if p.NicknameSet {
		hit, err := app.nicknameContainsReject(r.Context(), p.Nickname)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
			return
		}
		if hit {
			writeError(w, http.StatusBadRequest, "sensitive_word", "昵称包含敏感词，请更换")
			return
		}
	}

	updated, err := app.Store.UpdateProfile(r.Context(), a.ID, p)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNoProfileChange):
			writeError(w, http.StatusBadRequest, "no_change", "没有需要更新的字段")
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found", "账号不存在")
		default:
			writeError(w, http.StatusInternalServerError, "internal", "服务端错误")
		}
		return
	}
	writeJSON(w, http.StatusOK, viewAccount(updated))
}

// qrcodeResponse 是二维码名片的真实数据。
// payload 稳定、可解析、不含手机号 / 密码 / 会话令牌等任何敏感信息。
type qrcodeResponse struct {
	Payload  string `json:"payload"`
	Username string `json:"username"`
	Nickname string `json:"nickname"`
}

// handleMyQrcode 返回当前登录账号的二维码名片数据。
// payload 格式：dangerous://u/<username>，其中 username 经 url.PathEscape 转义，
// 消费方可先按 "/" 取最后一段、再 url.PathUnescape 还原；也可直接使用同名结构字段。
func (app *App) handleMyQrcode(w http.ResponseWriter, _ *http.Request, a store.Account) {
	writeJSON(w, http.StatusOK, qrcodeResponse{
		Payload:  "dangerous://u/" + url.PathEscape(a.Username),
		Username: a.Username,
		Nickname: a.Nickname,
	})
}
