// QA 独立验证用例（严过关 / Edward）。
// 与工程师自带的 profile_test.go 相互独立，重点覆盖：
//   - 三态解析的边界（未提供 / 显式清空 / 有值 / 类型错 / 重复键 / null 字面量字符串）
//   - 处理器级错误路径（无需 PostgreSQL：App.Store == nil 时先做校验，再返回 503）
//   - 二维码响应的真实 payload、转义往返与脱敏
//   - SET 子句白名单 / SELECT * / JOIN 歧义的静态回归护栏
//   - 前后端字段契约（Go json tag 与 TS interface 逐字段对齐）
//   - 主题首帧脚本 / theme.ts / CSS / main.tsx 的 key 与语义一致性
package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/store"
)

// qaInt16Ptr 是本文件自用辅助函数，避免依赖工程师测试文件里的 int16Ptr。
func qaInt16Ptr(v int16) *int16 { return &v }

const (
	qaSecretHash   = "argon2$QA-SENTINEL-PASSWORD-HASH"
	qaSecretCipher = "QA-SENTINEL-PHONE-CIPHER"
	qaSecretPhone  = "QA-SENTINEL-PHONE-HASH"
)

// qaSecretAccount 构造一个含全部敏感字段的账号，用于验证任何响应都不会泄露它们。
func qaSecretAccount() store.Account {
	return store.Account{
		ID:           7,
		Username:     "alice",
		Nickname:     "爱丽丝",
		PasswordHash: qaSecretHash,
		PhoneCipher:  []byte(qaSecretCipher),
		PhoneHash:    []byte(qaSecretPhone),
		Status:       "active",
		Role:         "user",
	}
}

// ── 1. 三态解析边界 ────────────────────────────────────────────

func TestQAParseProfileBodyBoundaries(t *testing.T) {
	long := strings.Repeat("汉", 33)
	cases := []struct {
		name        string
		body        string
		wantNickSet bool
		wantNick    string
		wantGenSet  bool
		wantGender  *int16
		wantErrCode string
	}{
		// 未提供 / 显式清空 / 有值 三态
		{name: "空对象", body: `{}`},
		{name: "仅未知字段视为未提供", body: `{"foo":1,"nickname_typo":"x"}`},
		{name: "只给昵称", body: `{"nickname":"  小明  "}`, wantNickSet: true, wantNick: "小明"},
		{name: "昵称空串清空", body: `{"nickname":""}`, wantNickSet: true, wantNick: ""},
		{name: "昵称 null 清空", body: `{"nickname":null}`, wantNickSet: true, wantNick: ""},
		{name: "昵称带空白的 null 清空", body: "{ \"nickname\" : null }", wantNickSet: true, wantNick: ""},
		{name: "昵称纯空白清空", body: `{"nickname":" \t\n "}`, wantNickSet: true, wantNick: ""},
		{name: "字符串 null 不是清空", body: `{"nickname":"null"}`, wantNickSet: true, wantNick: "null"},
		{name: "只给性别", body: `{"gender":1}`, wantGenSet: true, wantGender: qaInt16Ptr(1)},
		{name: "性别 0 合法", body: `{"gender":0}`, wantGenSet: true, wantGender: qaInt16Ptr(0)},
		{name: "性别 2 合法", body: `{"gender":2}`, wantGenSet: true, wantGender: qaInt16Ptr(2)},
		{name: "性别 null 清空", body: `{"gender":null}`, wantGenSet: true, wantGender: nil},
		{name: "两项同时", body: `{"nickname":" 阿珍 ","gender":2}`, wantNickSet: true, wantNick: "阿珍", wantGenSet: true, wantGender: qaInt16Ptr(2)},
		{name: "两项同时清空", body: `{"nickname":null,"gender":null}`, wantNickSet: true, wantNick: "", wantGenSet: true, wantGender: nil},
		{name: "重复键取最后一个", body: `{"nickname":"甲","nickname":"乙"}`, wantNickSet: true, wantNick: "乙"},
		{name: "重复键 gender 后值为 null", body: `{"gender":1,"gender":null}`, wantGenSet: true, wantGender: nil},

		// 类型错：昵称必须 string
		{name: "昵称数字", body: `{"nickname":123}`, wantErrCode: "invalid_nickname"},
		{name: "昵称浮点", body: `{"nickname":1.5}`, wantErrCode: "invalid_nickname"},
		{name: "昵称布尔", body: `{"nickname":true}`, wantErrCode: "invalid_nickname"},
		{name: "昵称数组", body: `{"nickname":["x"]}`, wantErrCode: "invalid_nickname"},
		{name: "昵称对象", body: `{"nickname":{"a":1}}`, wantErrCode: "invalid_nickname"},
		{name: "昵称类型错时性别解析结果被丢弃", body: `{"nickname":123,"gender":1}`, wantErrCode: "invalid_nickname"},

		// 类型错：性别必须能装进 int16
		{name: "性别字符串", body: `{"gender":"1"}`, wantErrCode: "invalid_gender"},
		{name: "性别布尔", body: `{"gender":true}`, wantErrCode: "invalid_gender"},
		{name: "性别数组", body: `{"gender":[]}`, wantErrCode: "invalid_gender"},
		{name: "性别对象", body: `{"gender":{}}`, wantErrCode: "invalid_gender"},
		{name: "性别浮点 1.0 拒绝", body: `{"gender":1.0}`, wantErrCode: "invalid_gender"},
		{name: "性别科学计数 1e2 拒绝", body: `{"gender":1e2}`, wantErrCode: "invalid_gender"},
		{name: "性别超出 int16 拒绝", body: `{"gender":65536}`, wantErrCode: "invalid_gender"},
		{name: "性别类型错时昵称解析结果被丢弃", body: `{"nickname":"小明","gender":"男"}`, wantErrCode: "invalid_gender"},

		// 解析阶段不校验长度/取值范围，交由 validateProfileChange
		{name: "解析阶段接受 33 字符昵称", body: `{"nickname":"` + long + `"}`, wantNickSet: true, wantNick: long},
		{name: "解析阶段接受性别 3", body: `{"gender":3}`, wantGenSet: true, wantGender: qaInt16Ptr(3)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var req updateProfileRequest
			if err := json.Unmarshal([]byte(tc.body), &req); err != nil {
				t.Fatalf("测试样本 JSON 非法: %v", err)
			}
			got, code, _ := parseProfileBody(req)
			if code != tc.wantErrCode {
				t.Fatalf("错误码 = %q，期望 %q", code, tc.wantErrCode)
			}
			if tc.wantErrCode != "" {
				// 出错时必须返回零值参数，避免带着半解析结果继续走 DB。
				if got.NicknameSet || got.GenderSet || got.Nickname != "" || got.Gender != nil {
					t.Fatalf("出错时未返回零值参数: %+v", got)
				}
				return
			}
			if got.NicknameSet != tc.wantNickSet || got.Nickname != tc.wantNick {
				t.Fatalf("昵称 = (%v, %q)，期望 (%v, %q)", got.NicknameSet, got.Nickname, tc.wantNickSet, tc.wantNick)
			}
			if got.GenderSet != tc.wantGenSet {
				t.Fatalf("GenderSet = %v，期望 %v", got.GenderSet, tc.wantGenSet)
			}
			if (got.Gender == nil) != (tc.wantGender == nil) {
				t.Fatalf("Gender 空值不一致: got=%v want=%v", got.Gender, tc.wantGender)
			}
			if got.Gender != nil && *got.Gender != *tc.wantGender {
				t.Fatalf("Gender = %d，期望 %d", *got.Gender, *tc.wantGender)
			}
		})
	}
}

// ── 2. 纯校验边界 ──────────────────────────────────────────────

func TestQAValidateProfileChangeBoundaries(t *testing.T) {
	cases := []struct {
		name string
		p    store.UpdateProfileParams
		want string
	}{
		{name: "空参数", p: store.UpdateProfileParams{}, want: "no_change"},
		{name: "NicknameSet 但未赋值", p: store.UpdateProfileParams{NicknameSet: true, Nickname: ""}, want: ""},
		{name: "GenderSet 但 nil", p: store.UpdateProfileParams{GenderSet: true, Gender: nil}, want: ""},
		{name: "32 汉字", p: store.UpdateProfileParams{NicknameSet: true, Nickname: strings.Repeat("汉", 32)}, want: ""},
		{name: "33 汉字", p: store.UpdateProfileParams{NicknameSet: true, Nickname: strings.Repeat("汉", 33)}, want: "invalid_nickname"},
		{name: "32 emoji 按 rune 计", p: store.UpdateProfileParams{NicknameSet: true, Nickname: strings.Repeat("😀", 32)}, want: ""},
		{name: "33 emoji 越界", p: store.UpdateProfileParams{NicknameSet: true, Nickname: strings.Repeat("😀", 33)}, want: "invalid_nickname"},
		// "e\u0301" 是 e + 组合重音，共 2 个 rune（utf8.RuneCountInString 按码点计）。
		// QA 首轮曾误按 grapheme cluster 计为 32 → 期望 ""，实际源码正确返回 invalid_nickname，
		// 属测试断言错误，已自行修正为按 rune 计数。
		{name: "32 组合字符序列按 rune 计越界", p: store.UpdateProfileParams{NicknameSet: true, Nickname: strings.Repeat("e\u0301", 32)}, want: "invalid_nickname"},
		{name: "16 组合字符序列合法", p: store.UpdateProfileParams{NicknameSet: true, Nickname: strings.Repeat("e\u0301", 16)}, want: ""},
		{name: "性别 0", p: store.UpdateProfileParams{GenderSet: true, Gender: qaInt16Ptr(0)}, want: ""},
		{name: "性别 1", p: store.UpdateProfileParams{GenderSet: true, Gender: qaInt16Ptr(1)}, want: ""},
		{name: "性别 2", p: store.UpdateProfileParams{GenderSet: true, Gender: qaInt16Ptr(2)}, want: ""},
		{name: "性别 3", p: store.UpdateProfileParams{GenderSet: true, Gender: qaInt16Ptr(3)}, want: "invalid_gender"},
		{name: "性别 -1", p: store.UpdateProfileParams{GenderSet: true, Gender: qaInt16Ptr(-1)}, want: "invalid_gender"},
		{name: "性别 32767", p: store.UpdateProfileParams{GenderSet: true, Gender: qaInt16Ptr(32767)}, want: "invalid_gender"},
		{name: "合法组合", p: store.UpdateProfileParams{NicknameSet: true, Nickname: "小明", GenderSet: true, Gender: qaInt16Ptr(1)}, want: ""},
		{name: "昵称越界优先报昵称", p: store.UpdateProfileParams{NicknameSet: true, Nickname: strings.Repeat("汉", 33), GenderSet: true, Gender: qaInt16Ptr(9)}, want: "invalid_nickname"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if code, _ := validateProfileChange(tc.p); code != tc.want {
				t.Fatalf("错误码 = %q，期望 %q", code, tc.want)
			}
		})
	}
}

// TestQACharacterizeControlCharNickname 是「特征化测试」：记录当前实现对控制字符的现状。
// 约定：昵称仅做 TrimSpace + rune 计数 + 敏感词校验，未拒绝 NUL / 换行等控制字符。
// PostgreSQL TEXT 不接受 0x00，因此含 NUL 的昵称会在 DB 层报错并返回 500 internal，
// 而不是契约约定的 400 invalid_nickname。此为报告中的低严重度发现 F-1，不建议长期固化此行为。
func TestQACharacterizeControlCharNickname(t *testing.T) {
	p := store.UpdateProfileParams{NicknameSet: true, Nickname: "小\x00明"}
	if code, _ := validateProfileChange(p); code != "" {
		t.Fatalf("现状被改变：控制字符现在返回 %q（如已修复请更新本用例为期望 400）", code)
	}
	norm := strings.TrimSpace(p.Nickname)
	t.Logf("F-1 现状记录：含 NUL 的昵称通过纯校验（rune=%d），将在 DB 层失败 → 500 internal", len([]rune(norm)))
}

func TestQAIsJSONNullBoundaries(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{raw: `null`, want: true},
		{raw: ` null `, want: true},
		{raw: "\t null \n", want: true},
		{raw: `NULL`, want: false},
		{raw: `"null"`, want: false},
		{raw: `nullx`, want: false},
		{raw: `[null]`, want: false},
		{raw: `0`, want: false},
		{raw: ``, want: false},
		{raw: `   `, want: false},
	}
	for _, tc := range cases {
		if got := isJSONNull(json.RawMessage(tc.raw)); got != tc.want {
			t.Errorf("isJSONNull(%q) = %v，期望 %v", tc.raw, got, tc.want)
		}
	}
	if isJSONNull(nil) {
		t.Error("isJSONNull(nil) 应为 false")
	}
}

// ── 3. 处理器级错误路径（无需数据库） ───────────────────────────

// TestQAHandleUpdateProfileErrorPaths 直接调用处理器（绕过 withAccount），
// 利用「校验先于 app.Store 判空」的顺序，在无 DB 环境下跑通全部 400/503 分支。
func TestQAHandleUpdateProfileErrorPaths(t *testing.T) {
	app := &App{} // Store == nil
	a := qaSecretAccount()

	cases := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{name: "空请求体", body: ``, status: 400, code: "bad_request"},
		{name: "截断的 JSON", body: `{`, status: 400, code: "bad_request"},
		{name: "顶层数组", body: `[]`, status: 400, code: "bad_request"},
		{name: "顶层字符串", body: `"hello"`, status: 400, code: "bad_request"},
		{name: "顶层 null → 无字段", body: `null`, status: 400, code: "no_change"},
		{name: "空对象", body: `{}`, status: 400, code: "no_change"},
		{name: "仅未知字段", body: `{"foo":1}`, status: 400, code: "no_change"},
		{name: "昵称数字", body: `{"nickname":123}`, status: 400, code: "invalid_nickname"},
		{name: "昵称布尔", body: `{"nickname":true}`, status: 400, code: "invalid_nickname"},
		{name: "昵称超长 33", body: `{"nickname":"` + strings.Repeat("汉", 33) + `"}`, status: 400, code: "invalid_nickname"},
		{name: "性别字符串", body: `{"gender":"男"}`, status: 400, code: "invalid_gender"},
		{name: "性别 3", body: `{"gender":3}`, status: 400, code: "invalid_gender"},
		{name: "性别 -1", body: `{"gender":-1}`, status: 400, code: "invalid_gender"},
		{name: "性别 65536", body: `{"gender":65536}`, status: 400, code: "invalid_gender"},
		{name: "合法请求 → 无 DB 返回 503", body: `{"nickname":"小明","gender":1}`, status: 503, code: "db_unavailable"},
		{name: "仅清空性别 → 无 DB 返回 503", body: `{"gender":null}`, status: 503, code: "db_unavailable"},
		{name: "仅清空昵称 → 无 DB 返回 503", body: `{"nickname":""}`, status: 503, code: "db_unavailable"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPatch, "/api/v1/me/profile", strings.NewReader(tc.body))
			app.handleUpdateProfile(w, r, a) // 不应 panic

			if w.Code != tc.status {
				t.Fatalf("状态码 = %d，期望 %d；body=%s", w.Code, tc.status, w.Body.String())
			}
			if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Errorf("Content-Type = %q", ct)
			}
			if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("Cache-Control = %q，期望 no-store", cc)
			}
			var body errorBody
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("响应不是合法 JSON: %v；body=%s", err, w.Body.String())
			}
			if body.Error.Code != tc.code {
				t.Fatalf("错误码 = %q，期望 %q", body.Error.Code, tc.code)
			}
			for _, secret := range []string{qaSecretHash, qaSecretCipher, qaSecretPhone} {
				if strings.Contains(w.Body.String(), secret) {
					t.Fatalf("错误响应泄露了敏感值 %q", secret)
				}
			}
		})
	}
}

// TestQAHandleUpdateProfileBodyLimit 验证 1 MiB 上限与尾部垃圾的容错。
func TestQAHandleUpdateProfileBodyLimit(t *testing.T) {
	app := &App{}
	a := qaSecretAccount()

	w := httptest.NewRecorder()
	oversized := `{"nickname":"` + strings.Repeat("x", 1<<20) + `"}`
	app.handleUpdateProfile(w, httptest.NewRequest(http.MethodPatch, "/api/v1/me/profile", strings.NewReader(oversized)), a)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("超 1 MiB 请求体状态码 = %d，期望 400", w.Code)
	}
	var body errorBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Error.Code != "bad_request" {
		t.Fatalf("超长请求体错误码异常: %s", w.Body.String())
	}
}

// ── 4. 二维码响应（成功路径，无需数据库） ───────────────────────

func TestQAHandleMyQrcodeResponse(t *testing.T) {
	app := &App{}
	usernames := []string{
		"alice",
		"a/b",        // PathEscape 必须转义 '/'
		"a?b#c",      // '?' '#'
		"中文 名",       // 非 ASCII + 空格
		"a%2Fb",      // 字面量 %2F 不能被二次解释成 '/'
		"x:y@z",      // ':' '@' 在 path segment 内可不转义
		"user\nname", // 控制字符
		"a;b,c",      // ';' ','
		"😀emoji",
	}

	for _, username := range usernames {
		t.Run(username, func(t *testing.T) {
			a := qaSecretAccount()
			a.Username = username
			a.Nickname = "昵称<script>&\""

			w := httptest.NewRecorder()
			app.handleMyQrcode(w, httptest.NewRequest(http.MethodGet, "/api/v1/me/qrcode", nil), a)

			if w.Code != http.StatusOK {
				t.Fatalf("状态码 = %d，期望 200", w.Code)
			}
			if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("Cache-Control = %q，期望 no-store", cc)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil {
				t.Fatalf("响应不是合法 JSON: %v", err)
			}
			// 字段集合必须恰好是 3 个，不能多也不能少。
			if len(fields) != 3 {
				t.Fatalf("响应字段数 = %d，期望 3；字段=%v", len(fields), fields)
			}
			for _, k := range []string{"payload", "username", "nickname"} {
				if _, ok := fields[k]; !ok {
					t.Fatalf("响应缺少字段 %q", k)
				}
			}
			var resp qrcodeResponse
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("反序列化失败: %v", err)
			}
			wantPayload := "dangerous://u/" + url.PathEscape(username)
			if resp.Payload != wantPayload {
				t.Fatalf("payload = %q，期望 %q", resp.Payload, wantPayload)
			}
			if resp.Username != username || resp.Nickname != a.Nickname {
				t.Fatalf("username/nickname = %q/%q", resp.Username, resp.Nickname)
			}
			// 消费方可按 "/" 取最后一段再 PathUnescape 还原（注释里承诺的契约）。
			segments := strings.Split(resp.Payload, "/")
			last := segments[len(segments)-1]
			decoded, err := url.PathUnescape(last)
			if err != nil || decoded != username {
				t.Fatalf("payload 往返失败: last=%q decoded=%q err=%v", last, decoded, err)
			}
			for _, forbidden := range []string{
				qaSecretHash, qaSecretCipher, qaSecretPhone,
				"password_hash", "phone_cipher", "phone_hash", "token",
			} {
				if strings.Contains(w.Body.String(), forbidden) {
					t.Fatalf("二维码响应出现敏感内容 %q", forbidden)
				}
			}
		})
	}
}

// ── 5. 路由与方法边界 ──────────────────────────────────────────

func TestQAProfileRouteMethodBoundaries(t *testing.T) {
	router := NewRouter(&App{})
	cases := []struct {
		method, path string
		want         int
	}{
		{http.MethodPatch, "/api/v1/me/profile", http.StatusUnauthorized},
		{http.MethodGet, "/api/v1/me/qrcode", http.StatusUnauthorized},
		{http.MethodGet, "/api/v1/me", http.StatusUnauthorized},
		// 方法不匹配时 Go 1.22+ ServeMux 返回 405，而不是落到别的处理器。
		{http.MethodGet, "/api/v1/me/profile", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/v1/me/profile", http.StatusMethodNotAllowed},
		{http.MethodPatch, "/api/v1/me/qrcode", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/v1/me/qrcode", http.StatusMethodNotAllowed},
		// 未注册的路径不应误命中新路由。
		{http.MethodGet, "/api/v1/me/qrcode/extra", http.StatusNotFound},
		{http.MethodGet, "/api/v1/me/profile/extra", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.want {
				t.Fatalf("状态码 = %d，期望 %d；body=%s", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

// ── 6. 脱敏：所有账号相关响应 ─────────────────────────────────

func TestQAAllAccountResponsesAreDesensitized(t *testing.T) {
	a := qaSecretAccount()
	objectKey := "avatars/2026/11/abc"
	a.AvatarObject = &objectKey
	a.Gender = qaInt16Ptr(1)

	// 覆盖 /me、/login、/admin/pending、PATCH /me/profile、GET /me/qrcode、注册响应。
	responses := map[string]any{
		"accountView":      viewAccount(a),
		"meResponse":       meResponse{accountView: viewAccount(a), MustChangePassword: true},
		"loginResponse":    loginResponse{Token: "tok", Account: viewAccount(a), MustChangePassword: false},
		"pendingView":      pendingView{accountView: viewAccount(a), Phone: "13800138000", CreatedAt: "2026-11-07T00:00:00Z"},
		"qrcodeResponse":   qrcodeResponse{Payload: "dangerous://u/alice", Username: a.Username, Nickname: a.Nickname},
		"registerResponse": registerResponse{ID: a.ID, Username: a.Username, Status: a.Status},
		"pendingViewSlice": []pendingView{{accountView: viewAccount(a), Phone: "13800138000"}},
	}
	for name, v := range responses {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("序列化失败: %v", err)
			}
			for _, secret := range []string{qaSecretHash, qaSecretCipher, qaSecretPhone,
				"password_hash", "phone_cipher", "phone_hash", "username_norm"} {
				if strings.Contains(string(raw), secret) {
					t.Fatalf("%s 泄露了 %q: %s", name, secret, raw)
				}
			}
		})
	}

	// avatar_object / gender 为 nil 时必须显式序列化成 JSON null（前端类型是 | null）。
	raw, err := json.Marshal(viewAccount(qaSecretAccount()))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"gender", "avatar_object"} {
		v, ok := fields[k]
		if !ok || string(v) != "null" {
			t.Fatalf("%s 应显式为 null，实际 = %q (present=%v)", k, v, ok)
		}
	}
}

// ── 7. 前后端契约：Go json tag ↔ TS interface ───────────────────

func qaReadRepoFile(t *testing.T, rel string) string {
	t.Helper()
	// 本测试运行时 cwd = server/internal/httpapi，向上 3 级为仓库根。
	p := filepath.Join("..", "..", "..", rel)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", p, err)
	}
	return string(b)
}

// qaSubPageKeys 从 `web/src/pages/SubPage.tsx` 的 `export type SubPageKey = …;`
// 里抠出**声明的键全集**。
//
// 为什么不把这份清单硬编码进断言：硬编码白名单每加一个二级页就漂一次。
// v0.43.0 加「检查更新」（键 `update`）时 MeTab 加了一行入口、白名单没跟，
// 本测试随即误报「未定义的 SubPageKey」。改成从源码推导之后，加键只要
// SubPage.tsx 声明了就自动被承认，不需要有人记得回来改测试。
func qaSubPageKeys(t *testing.T, src string) map[string]bool {
	t.Helper()
	const anchor = "export type SubPageKey ="
	i := strings.Index(src, anchor)
	if i < 0 {
		t.Fatalf("SubPage.tsx 里找不到 %q：union 定义被改名/挪走了，本测试的锚点需要同步", anchor)
	}
	rest := src[i+len(anchor):]
	end := strings.Index(rest, ";")
	if end < 0 {
		t.Fatalf("SubPage.tsx 的 SubPageKey 声明没有以 ; 结尾，无法界定 union 范围")
	}
	body := rest[:end]
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`\| '([a-z0-9_-]+)'`).FindAllStringSubmatch(body, -1) {
		keys[m[1]] = true
	}
	if len(keys) == 0 {
		t.Fatalf("SubPageKey 里一个键都没抠出来，正则或源码格式变了：%q", body)
	}
	return keys
}

// qaSubPageCases 从 `web/src/pages/MainLayout.tsx` 的 renderSub 函数体里抠出
// 所有 `case '...'`，即**实际渲染的二级页集合**。
//
// 只截「function renderSub(」到「function MainShell(」这一段：MainLayout 前面的
// TabIcon / NavItem 里也有 `case '...'`（tab 分支），全文件扫描会把它们算进来，
// 于是断言变成 28 个页面键对 30+ 个 case，永远看不出真正的缺口。
func qaSubPageCases(t *testing.T, layout string) map[string]bool {
	t.Helper()
	const start = "function renderSub("
	const stop = "function MainShell("
	i := strings.Index(layout, start)
	if i < 0 {
		t.Fatalf("MainLayout.tsx 里找不到 %q：renderSub 被改名/挪走了", start)
	}
	j := strings.Index(layout[i:], stop)
	if j < 0 {
		t.Fatalf("MainLayout.tsx 的 renderSub 之后找不到 %q，无法界定函数体", stop)
	}
	body := layout[i : i+j]
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`case '([a-z0-9_-]+)':`).FindAllStringSubmatch(body, -1) {
		keys[m[1]] = true
	}
	if len(keys) == 0 {
		t.Fatalf("renderSub 里一个 case 都没抠出来，锚点或源码格式变了")
	}
	return keys
}

// qaMediaBlock 返回 css 中 mediaQuery 之后、到下一个 @media 之前的内容。
// 用于「选择器必须出现在某个媒体块内」的断言：同一选择器在基础规则里也出现，
// 直接对全文做 strings.Contains 会假通过（v0.8.4 的 1024–1199px 死角就属于这类）。
func qaMediaBlock(css, mediaQuery string) (string, bool) {
	i := strings.Index(css, mediaQuery)
	if i < 0 {
		return "", false
	}
	rest := css[i+len(mediaQuery):]
	if end := strings.Index(rest, "@media"); end >= 0 {
		rest = rest[:end]
	}
	return rest, true
}

var qaTagRe = regexp.MustCompile(`json:"([^",]+)`)

func qaGoJSONTags(t *testing.T, src, structName string) []string {
	t.Helper()
	lines := strings.Split(src, "\n")
	start := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "type "+structName+" struct") {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("找不到 Go 结构体 %s", structName)
	}
	tags := []string{}
	for i := start + 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "}" {
			break
		}
		if m := qaTagRe.FindStringSubmatch(lines[i]); m != nil {
			tags = append(tags, m[1])
		}
	}
	return tags
}

var qaTSFieldRe = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)\??\s*:`)

func qaTSInterfaceFields(t *testing.T, src, ifaceName string) []string {
	t.Helper()
	lines := strings.Split(src, "\n")
	start := -1
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "export interface "+ifaceName+" ") {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("找不到 TS interface %s", ifaceName)
	}
	fields := []string{}
	for i := start + 1; i < len(lines); i++ {
		l := lines[i]
		if strings.TrimSpace(l) == "}" {
			break
		}
		if strings.HasPrefix(strings.TrimSpace(l), "//") {
			continue
		}
		if m := qaTSFieldRe.FindStringSubmatch(l); m != nil {
			fields = append(fields, m[1])
		}
	}
	return fields
}

func qaAssertSameSet(t *testing.T, label string, a, b []string) {
	t.Helper()
	sa, sb := map[string]bool{}, map[string]bool{}
	for _, x := range a {
		sa[x] = true
	}
	for _, x := range b {
		sb[x] = true
	}
	for k := range sa {
		if !sb[k] {
			t.Errorf("%s: TS 缺少字段 %q（Go 有）", label, k)
		}
	}
	for k := range sb {
		if !sa[k] {
			t.Errorf("%s: Go 缺少字段 %q（TS 有）", label, k)
		}
	}
	if len(a) != len(b) {
		t.Errorf("%s: 字段数不一致 Go=%d TS=%d", label, len(a), len(b))
	}
}

func TestQAFrontendBackendFieldContract(t *testing.T) {
	appGo := qaReadRepoFile(t, filepath.Join("server", "internal", "httpapi", "app.go"))
	authGo := qaReadRepoFile(t, filepath.Join("server", "internal", "httpapi", "auth.go"))
	adminGo := qaReadRepoFile(t, filepath.Join("server", "internal", "httpapi", "admin.go"))
	profileGo := qaReadRepoFile(t, filepath.Join("server", "internal", "httpapi", "profile.go"))
	typesTS := qaReadRepoFile(t, filepath.Join("web", "src", "types.ts"))

	qaAssertSameSet(t, "accountView↔AccountView",
		qaGoJSONTags(t, appGo, "accountView"),
		qaTSInterfaceFields(t, typesTS, "AccountView"))
	qaAssertSameSet(t, "qrcodeResponse↔QrcodeResponse",
		qaGoJSONTags(t, profileGo, "qrcodeResponse"),
		qaTSInterfaceFields(t, typesTS, "QrcodeResponse"))

	// 嵌入式响应：TS 用 extends，逐字段检查增量部分与整体标签。
	meTags := qaGoJSONTags(t, authGo, "meResponse")
	if len(meTags) != 1 || meTags[0] != "must_change_password" {
		t.Fatalf("meResponse 增量标签 = %v", meTags)
	}
	pendingTags := qaGoJSONTags(t, adminGo, "pendingView")
	// v0.9.3：手机号选填 + 新增注册申请留言，增量标签为 phone / created_at / apply_note。
	if len(pendingTags) != 3 || pendingTags[0] != "phone" || pendingTags[1] != "created_at" || pendingTags[2] != "apply_note" {
		t.Fatalf("pendingView 增量标签 = %v", pendingTags)
	}
	qaAssertSameSet(t, "loginResponse↔LoginResponse",
		qaGoJSONTags(t, authGo, "loginResponse"),
		qaTSInterfaceFields(t, typesTS, "LoginResponse"))

	for _, decl := range []string{
		"export interface MeResponse extends AccountView",
		"export interface PendingItem extends AccountView",
		"export interface UpdateProfileRequest",
		"export type UpdateProfileResponse = AccountView",
		"export type ThemePreference = 'auto' | 'light' | 'dark'",
	} {
		if !strings.Contains(typesTS, decl) {
			t.Errorf("types.ts 缺少声明 %q", decl)
		}
	}

	// gender / avatar_object 的可空类型必须对齐 Go 的指针类型。
	appGoTags := qaGoJSONTags(t, appGo, "accountView")
	_ = appGoTags
	if !strings.Contains(appGo, "Gender       *int16  `json:\"gender\"`") ||
		!strings.Contains(appGo, "AvatarObject *string `json:\"avatar_object\"`") {
		t.Error("accountView 的 gender / avatar_object 应分别为 *int16 / *string")
	}
	if !strings.Contains(typesTS, "gender: number | null;") ||
		!strings.Contains(typesTS, "avatar_object: string | null;") {
		t.Error("types.ts 的 gender / avatar_object 应分别为 number|null / string|null")
	}
}

// ── 8. 主题一致性（首帧脚本 / theme.ts / CSS / main.tsx） ────────

func TestQAThemeConsistency(t *testing.T) {
	html := qaReadRepoFile(t, filepath.Join("web", "index.html"))
	theme := qaReadRepoFile(t, filepath.Join("web", "src", "theme.ts"))
	main := qaReadRepoFile(t, filepath.Join("web", "src", "main.tsx"))
	css := qaReadRepoFile(t, filepath.Join("web", "src", "styles.css"))

	// key 必须一致
	if !strings.Contains(theme, "const THEME_KEY = 'dangerous.theme'") {
		t.Error("theme.ts 的 THEME_KEY 与约定不一致")
	}
	if !strings.Contains(html, "localStorage.getItem('dangerous.theme')") {
		t.Error("index.html 首帧脚本未使用同一个 localStorage key")
	}
	// 首帧脚本必须在 <head> 内、样式/body 之前
	head := strings.Index(html, "<head>")
	script := strings.Index(html, "setAttribute('data-theme'")
	body := strings.Index(html, "<body>")
	if !(head >= 0 && script > head && script < body) {
		t.Error("首帧主题脚本不在 <head> 内 / 晚于 <body>，会出现闪屏")
	}
	// 两端都只写 light / dark，绝不写 auto
	if !strings.Contains(css, `:root[data-theme="dark"]`) {
		t.Error("styles.css 缺少 :root[data-theme=\"dark\"] 深色令牌")
	}
	if strings.Contains(css, `@media (prefers-color-scheme: dark)`) {
		t.Error("styles.css 仍残留 @media 深色规则，会与 data-theme 双重定义冲突")
	}
	if !strings.Contains(html, "theme = dark ? 'dark' : 'light'") {
		t.Error("index.html 未把主题收敛为 light/dark")
	}
	if !strings.Contains(theme, "root.setAttribute('data-theme', theme)") {
		t.Error("theme.ts 未写入 data-theme")
	}
	// auto 只作为偏好存在，不落到 data-theme
	if !strings.Contains(theme, "resolveTheme(preference: ThemePreference): 'light' | 'dark'") {
		t.Error("theme.ts 的 resolveTheme 返回类型应为 'light' | 'dark'")
	}
	// 三档偏好与系统跟随
	for _, v := range []string{"'auto'", "'light'", "'dark'"} {
		if !strings.Contains(theme, v) {
			t.Errorf("theme.ts 缺少偏好 %s", v)
		}
	}
	if !strings.Contains(theme, "(prefers-color-scheme: dark)") ||
		!strings.Contains(html, "(prefers-color-scheme: dark)") {
		t.Error("theme.ts 与 index.html 的 matchMedia 语义不一致")
	}
	// main.tsx 必须在首帧渲染前 initTheme
	i := strings.Index(main, "initTheme()")
	c := strings.Index(main, "createRoot(")
	if i < 0 || c < 0 || i > c {
		t.Error("main.tsx 未在 createRoot 之前调用 initTheme()，会有闪屏")
	}
	// SettingsPage 三档 UI 与 theme.ts 共用同一套取值
	settings := qaReadRepoFile(t, filepath.Join("web", "src", "pages", "me", "SettingsPage.tsx"))
	for _, v := range []string{"'auto'", "'light'", "'dark'", "setThemePreference", "getThemePreference"} {
		if !strings.Contains(settings, v) {
			t.Errorf("SettingsPage 缺少 %q", v)
		}
	}
}

// ── 9. 页面结构：假按钮 / 页面栈 / 命中区 ───────────────────────

// 本测试读取 web/ 源码做契约断言，而 go test 的缓存只对 Go 文件哈希敏感，
// 因此改过 web/ 之后必须用 go test -count=1 复核，否则会拿到过期的 ok(cached)。
func TestQAMeTabHasNoDeadButtonsAndLayoutContract(t *testing.T) {
	me := qaReadRepoFile(t, filepath.Join("web", "src", "pages", "tabs", "MeTab.tsx"))
	layout := qaReadRepoFile(t, filepath.Join("web", "src", "pages", "MainLayout.tsx"))
	subPage := qaReadRepoFile(t, filepath.Join("web", "src", "pages", "SubPage.tsx"))
	css := qaReadRepoFile(t, filepath.Join("web", "src", "styles.css"))

	// 「我」页所有 onClick 都必须映射到真实的 SubPageKey。
	onClickRe := regexp.MustCompile(`onClick=\{\(\) => onOpen\('([a-z0-9_-]+)'\)\}`)
	found := map[string]int{}
	for _, m := range onClickRe.FindAllStringSubmatch(me, -1) {
		found[m[1]]++
	}
	// 正向清单**故意硬编码**：这 6 个键是「「我」页必须有这些入口」的产品要求。
	// 从源码推导它会变成同义反复 —— 源码删掉入口，测试照样通过，等于没有断言。
	for _, key := range []string{"profile", "qrcode", "settings", "privacy_settings", "privacy_notice", "admin-tools"} {
		if found[key] == 0 {
			t.Errorf("MeTab 缺少指向 %q 的真实入口", key)
		}
	}
	// 反向检查改成从源码推导全集：以前这里是第二份硬编码白名单，每加一个页面就漂
	// 一次（v0.43.0 加 'update' 时已经漂过一次，本测试因此误报产品代码有 Bug）。
	// 现在只有一个判据：这个键在 SubPage.tsx 的 union 里声明过吗。
	declaredKeys := qaSubPageKeys(t, subPage)
	for key := range found {
		if !declaredKeys[key] {
			t.Errorf("MeTab 出现未定义的 SubPageKey %q（SubPage.tsx 的 union 里没有）", key)
		}
	}
	// 双向对齐：声明的键 ∩ renderSub 的 case。单侧检查都会漏 ——
	// 只查「MeTab 的键 ⊆ 声明的键」抓不到「加了键、忘了加渲染分支」（点了是死入口，
	// 白屏）；只查「case ⊆ 声明的键」抓不到「声明了却没人渲染」。两边都比一遍，
	// 以后谁加页面漏了哪一步，这里都会红。
	caseKeys := qaSubPageCases(t, layout)
	for key := range declaredKeys {
		if !caseKeys[key] {
			t.Errorf("SubPageKey %q 没有对应的 renderSub case：点了会是死入口", key)
		}
	}
	for key := range caseKeys {
		if !declaredKeys[key] {
			t.Errorf("renderSub 的 case %q 不是 SubPageKey 的成员（类型层会先炸，这里兜住）", key)
		}
	}
	// 去掉注释再检查：MeTab 文件头注释本身写着「不放『即将上线』占位」，
	// 直接 Contains 会误报（QA 首轮即因此误判，已修正为仅扫描有效代码行）。
	var meCode strings.Builder
	for _, line := range strings.Split(me, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		meCode.WriteString(line)
		meCode.WriteByte('\n')
	}
	if strings.Contains(meCode.String(), "即将上线") || strings.Contains(meCode.String(), "敬请期待") ||
		strings.Contains(meCode.String(), "showToast") {
		t.Error("MeTab 有效代码里仍有占位/假按钮文案或 toast 占位调用")
	}
	// 每个 onClick 都必须落在两类之一：
	//
	//   ① 导航：`onClick={() => onOpen('key')}`，键必须是真实的 SubPageKey
	//      （上面已逐条查过「声明的键 ∩ renderSub 的 case」）；
	//   ② 非导航的**真实动作**：必须在下方的 meNonNavActions 白名单里逐条登记。
	//
	// 为什么不写成「总数对得上就行」：本用例存在的唯一理由是「不许有假按钮」。
	// 放宽成「随便什么都算已识别」之后，MeTab 里塞一个 `onClick={() => {}}`
	// 也照样绿 —— 门禁就废了。分成两类之后，新增一个非导航按钮**必须**在这里
	// 留一行登记，登记的时候作者被迫回答「它到底做了什么、为什么不导航」。
	//
	// 当前唯一的非导航动作（v0.44.0，0f37bcc 引入）：
	//   · handleInstall() —— 「安装到桌面」。它是一次**动作**（Chromium 上弹系统
	//     安装框；iOS / 微信下只展开本地文字步骤），不跳转、不进页面栈，
	//     所以没有 SubPageKey 可映射。这不是「假按钮」，是契约需要扩展的一条新类别。
	//
	// 新增一条（v0.44.0）：handleEnablePush() —— 「开启通知」。它同样是一次**动作**：
	// 注册 Service Worker、在用户手势里申请通知权限、subscribe、上报服务端。
	// 它**必须**是 onClick 而不是 useEffect —— 没有用户手势的 Notification.requestPermission
	// 会被 Chrome 静默降级甚至把域名拉黑。所以这一行不是「宽限期」而是红线：
	// 谁把它挪进 effect，web/scripts/push-entry.selftest.ts 的 C 段会先报红，这里也不该放宽。
	meNonNavActions := []string{
		`onClick=\{\(\) => void handleInstall\(\)\}`,
		`onClick=\{\(\) => void handleEnablePush\(\)\}`,
	}
	navHits := len(onClickRe.FindAllStringSubmatch(meCode.String(), -1))
	actionHits := 0
	for _, pattern := range meNonNavActions {
		n := len(regexp.MustCompile(pattern).FindAllString(meCode.String(), -1))
		// 白名单条目必须真的在源码里出现至少一次。否则它会变成一条永不失败的
		// 免责声明：动作被删掉了，登记还挂着，谁也不知道这条白名单已经过期。
		if n == 0 {
			t.Errorf("非导航动作白名单里的 %q 在 MeTab 里一次都没出现：它已经不存在了，请删掉这条登记", pattern)
		}
		actionHits += n
	}
	allOnClick := regexp.MustCompile(`onClick=`).FindAllString(meCode.String(), -1)
	if len(allOnClick) != navHits+actionHits {
		t.Errorf("MeTab 有 %d 个 onClick，其中导航 %d 个 + 已登记的非导航动作 %d 个，对不上：多出来的那个既没映射到 SubPageKey，也没在非导航白名单里登记",
			len(allOnClick), navHits, actionHits)
	}
	// 静态展示行必须是 div，不是可点 button。
	if !strings.Contains(me, `<div className="menu-row menu-row--static">`) {
		t.Error("账号状态应为不可点的静态行")
	}
	// 二维码小按钮与整行命中区不能互相屏蔽：前者显式恢复 pointer-events。
	if !strings.Contains(css, ".me-qr-btn {") || !strings.Contains(css, "pointer-events: auto;") {
		t.Error("二维码按钮未恢复 pointer-events，可能被整行命中区吞掉")
	}
	// v0.9.4：inset 简写需 iOS 14.5 / Chrome 87，故同时写四边回退。
	if !strings.Contains(css, ".me-head-hit { position: absolute;") || !strings.Contains(css, "inset: 0;") {
		t.Error("整行命中区样式缺失")
	}

	// 页面栈：二级页时隐藏侧栏/底栏，切 Tab 清空栈，返回闭合。
	for _, need := range []string{
		"const [stack, setStack] = useState<SubPageStackItem[]>([])",
		"function pushSub(key: SubPageKey, params?: Record<string, string>)",
		"function popSub()",
		// v0.9.4：Array.prototype.at 需 iOS 15.4 / Chrome 92，改写为下标访问。
		"const current = stack.length > 0 ? stack[stack.length - 1] : null;",
		// v0.35.5：renderSub 由「只收 key」改为收整个栈顶项 —— 聊天分支要用
		// params 里的 conversation_key 做 React key，否则桌面端换会话不重建实例。
		"renderSub(current, popSub)",
		// v0.35.5：桌面端点第二个会话仍显示第一个人的消息 —— 修法就是给 chat 分支
		// 一个随会话变化的 key（换会话 = 换实例）。这条一旦被删掉，bug 会原样回来。
		"key={chatKeyOf(current.params)}",
		// v0.8.4：宽屏（≥1024px）改为「导航 + 列表 + 详情」三栏，侧栏必须与二级页并存，
		// 故侧栏条件由 `!current` 放宽为 `!current || wide`。
		"{(!current || wide) && (",
		// 底部 Tab 栏仍只在「无二级页且窄屏」时出现，宽屏交给左侧竖导航。
		"{!current && !wide && (",
	} {
		if !strings.Contains(layout, need) {
			t.Errorf("MainLayout 缺少页面栈契约 %q", need)
		}
	}
	// v0.8.4 宽屏布局锚点：≥1024px 必须有左侧竖导航，否则「底栏已隐藏 + 侧栏未显示」= 无法切 Tab。
	if !strings.Contains(layout, `<aside className="side-nav">`) {
		t.Error("MainLayout 缺少左侧竖导航 <aside className=\"side-nav\">，≥1024px 将没有 Tab 入口")
	}
	// v0.8.4 聊天页锚点：flush 模式消除「.sub-inner 与 .msg-list 各自滚动」的双层滚动。
	// （subPage 已在函数开头读取，这里复用，不再重复读一次文件。）
	if !strings.Contains(subPage, "sub-page--flush") {
		t.Error("SubPage 缺少 flush 模式（sub-page--flush 类名）")
	}
	if !strings.Contains(css, ".sub-page--flush .sub-inner") {
		t.Error("styles.css 缺少 .sub-page--flush .sub-inner 规则，聊天页会退回双层滚动")
	}
	// v0.8.4 三端自适应的防回归锚点：≥1024px 的媒体块隐藏了 .tab-bar，
	// 因此**必须**在同一块里补出 .side-nav 与双栏容器，否则就是「底栏被隐藏、侧栏没显示」
	// = iPad 横屏 / 平板横屏无法切换 Tab 的死角（v0.8.4 第一次提交就这么错过一回）。
	// 只在媒体块内查找：.side-nav / .pane-list 在基础规则里也存在，对全文 Contains 会假通过。
	if block, ok := qaMediaBlock(css, "@media (min-width: 1024px)"); !ok {
		t.Error("styles.css 缺少 @media (min-width: 1024px) 宽屏块，≥1024px 将既无底栏也无侧栏")
	} else {
		for _, sel := range []string{".side-nav", ".pane-list", ".pane-detail", ".tab-bar"} {
			if !strings.Contains(block, sel) {
				t.Errorf("styles.css 的 @media (min-width: 1024px) 块内缺少 %q"+
					"（该块隐藏了底栏，缺侧栏即无法切 Tab）", sel)
			}
		}
	}
	// 桌面端不应塌陷
	if !strings.Contains(css, "@media (min-width: 1200px)") || !strings.Contains(css, ".sub-inner { max-width: 960px; }") {
		t.Error("桌面 ≥1200px 的二级页样式缺失")
	}
}
