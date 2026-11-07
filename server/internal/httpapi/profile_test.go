package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/store"
)

// TestParseProfileBody 覆盖 PATCH 语义下「未提供 / 清空 / 有值」三种状态。
func TestParseProfileBody(t *testing.T) {
	cases := []struct {
		name         string
		body         string
		wantNickSet  bool
		wantNickname string
		wantGenSet   bool
		wantGender   *int16
		wantErrCode  string
	}{
		{name: "空对象", body: `{}`},
		{name: "只改昵称", body: `{"nickname":"  小明  "}`, wantNickSet: true, wantNickname: "小明"},
		{name: "昵称清空", body: `{"nickname":""}`, wantNickSet: true, wantNickname: ""},
		{name: "昵称 null 视为清空", body: `{"nickname":null}`, wantNickSet: true, wantNickname: ""},
		{name: "只改性别", body: `{"gender":1}`, wantGenSet: true, wantGender: int16Ptr(1)},
		{name: "性别清空", body: `{"gender":null}`, wantGenSet: true, wantGender: nil},
		{name: "同时改两项", body: `{"nickname":"阿珍","gender":2}`, wantNickSet: true, wantNickname: "阿珍", wantGenSet: true, wantGender: int16Ptr(2)},
		{name: "昵称类型非法", body: `{"nickname":123}`, wantErrCode: "invalid_nickname"},
		{name: "性别类型非法", body: `{"gender":"男"}`, wantErrCode: "invalid_gender"},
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
				return
			}
			if got.NicknameSet != tc.wantNickSet || got.Nickname != tc.wantNickname {
				t.Fatalf("昵称 = (%v, %q)，期望 (%v, %q)",
					got.NicknameSet, got.Nickname, tc.wantNickSet, tc.wantNickname)
			}
			if got.GenderSet != tc.wantGenSet {
				t.Fatalf("GenderSet = %v，期望 %v", got.GenderSet, tc.wantGenSet)
			}
			if (got.Gender == nil) != (tc.wantGender == nil) {
				t.Fatalf("Gender 是否为空不一致：got=%v want=%v", got.Gender, tc.wantGender)
			}
			if got.Gender != nil && tc.wantGender != nil && *got.Gender != *tc.wantGender {
				t.Fatalf("Gender = %d，期望 %d", *got.Gender, *tc.wantGender)
			}
		})
	}
}

// TestValidateProfileChange 覆盖字段组合、昵称长度与性别取值范围。
func TestValidateProfileChange(t *testing.T) {
	cases := []struct {
		name        string
		params      store.UpdateProfileParams
		wantErrCode string
	}{
		{name: "无字段", params: store.UpdateProfileParams{}, wantErrCode: "no_change"},
		{name: "合法昵称", params: store.UpdateProfileParams{NicknameSet: true, Nickname: "小明"}},
		{name: "清空昵称合法", params: store.UpdateProfileParams{NicknameSet: true, Nickname: ""}},
		{name: "32 个中文字符合法", params: store.UpdateProfileParams{NicknameSet: true, Nickname: strings.Repeat("字", maxNicknameRunes)}},
		{name: "33 个字符越界", params: store.UpdateProfileParams{NicknameSet: true, Nickname: strings.Repeat("字", maxNicknameRunes+1)}, wantErrCode: "invalid_nickname"},
		{name: "按字符而非字节计数", params: store.UpdateProfileParams{NicknameSet: true, Nickname: strings.Repeat("汉", maxNicknameRunes)}, wantErrCode: ""},
		{name: "性别 0 合法", params: store.UpdateProfileParams{GenderSet: true, Gender: int16Ptr(0)}},
		{name: "性别 2 合法", params: store.UpdateProfileParams{GenderSet: true, Gender: int16Ptr(2)}},
		{name: "性别清空合法", params: store.UpdateProfileParams{GenderSet: true, Gender: nil}},
		{name: "性别 -1 非法", params: store.UpdateProfileParams{GenderSet: true, Gender: int16Ptr(-1)}, wantErrCode: "invalid_gender"},
		{name: "性别 3 非法", params: store.UpdateProfileParams{GenderSet: true, Gender: int16Ptr(3)}, wantErrCode: "invalid_gender"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, _ := validateProfileChange(tc.params)
			if code != tc.wantErrCode {
				t.Fatalf("错误码 = %q，期望 %q", code, tc.wantErrCode)
			}
		})
	}
}

// TestIsJSONNull 确认 null 与前后空白的处理。
func TestIsJSONNull(t *testing.T) {
	if !isJSONNull(json.RawMessage(` null `)) {
		t.Fatal("带空白的 null 应被识别")
	}
	if isJSONNull(json.RawMessage(`0`)) || isJSONNull(nil) {
		t.Fatal("非 null 不应被识别")
	}
}

// TestMaxNicknameRunesUsesRunes 确认上限按 Unicode 字符计，避免中文被误判。
func TestMaxNicknameRunesUsesRunes(t *testing.T) {
	if utf8.RuneCountInString(strings.Repeat("汉", maxNicknameRunes)) != maxNicknameRunes {
		t.Fatal("字数上限应按 rune 计")
	}
}

func int16Ptr(v int16) *int16 { return &v }

// TestProfileRoutesAreProtected 确认两个新路由已注册且都挂在 withAccount 之后。
func TestProfileRoutesAreProtected(t *testing.T) {
	router := NewRouter(&App{}) // Store 为 nil，未带令牌必须在鉴权层被拦下
	cases := []struct {
		method string
		path   string
	}{
		{method: http.MethodPatch, path: "/api/v1/me/profile"},
		{method: http.MethodGet, path: "/api/v1/me/qrcode"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("状态码 = %d，期望 401（未认证）", w.Code)
			}
			var body errorBody
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("响应不是合法 JSON: %v", err)
			}
			if body.Error.Code != "unauthorized" {
				t.Fatalf("错误码 = %q，期望 unauthorized", body.Error.Code)
			}
		})
	}
}

// TestViewAccountHasNoSecrets 确认脱敏视图不含密码哈希 / 手机号密文与哈希，
// 且带上了前端需要的 avatar_object 字段。
func TestViewAccountHasNoSecrets(t *testing.T) {
	objectKey := "avatars/2026/11/abc"
	a := store.Account{
		ID:           1,
		Username:     "zhangsan",
		Nickname:     "张三",
		PasswordHash: "argon2$should-never-leak",
		PhoneCipher:  []byte("cipher-should-never-leak"),
		PhoneHash:    []byte("hash-should-never-leak"),
		AvatarObject: &objectKey,
		Status:       "active",
		Role:         "user",
	}
	raw, err := json.Marshal(viewAccount(a))
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("反序列化失败: %v", err)
	}
	for _, forbidden := range []string{"password_hash", "phone_cipher", "phone_hash"} {
		if _, ok := fields[forbidden]; ok {
			t.Fatalf("脱敏视图泄露了字段 %s", forbidden)
		}
	}
	for _, required := range []string{"id", "username", "nickname", "gender", "avatar_object", "status", "role", "is_admin"} {
		if _, ok := fields[required]; !ok {
			t.Fatalf("脱敏视图缺少字段 %s", required)
		}
	}
}
