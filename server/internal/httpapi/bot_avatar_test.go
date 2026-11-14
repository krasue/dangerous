package httpapi

// v0.48.0：机器人头像 2 条接口的纯内存断言（不连 PostgreSQL、不发网络）。
//
// 覆盖范围与「为什么只能测到这里」：
//   - 路由注册 + 鉴权拦截：NewRouter(&App{}) 无 token 必须 401。
//   - 两条路由都挂 withAdmin，且注册在 GET /admin/bots/{id} 之前 —— 静态断言。
//   - 上传内核只有一份实现：saveAvatarFor 抽出来之后，media.go 里不得再存在
//     第二处 InsertAvatar 调用（那是「人类头像与机器人头像悄悄分叉」的起点）。
//
// 需要真库 / 真图片编解码的部分（上传成功、404、头像可读）**未在此覆盖**，
// 它们要 PG + 对象存储 + 图片处理器，见报告里的未验证项。

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// botAvatarRouteCases 是 v0.48.0 新增的 2 条机器人头像接口。
func botAvatarRouteCases() []struct {
	method, path, pattern string
} {
	return []struct{ method, path, pattern string }{
		{http.MethodPost, "/api/v1/admin/bots/1/avatar", "POST /api/v1/admin/bots/{id}/avatar"},
		{http.MethodDelete, "/api/v1/admin/bots/1/avatar", "DELETE /api/v1/admin/bots/{id}/avatar"},
	}
}

// TestBotAvatarRoutesRegisteredAndGuarded 两条路由都注册了，且都在鉴权之后。
func TestBotAvatarRoutesRegisteredAndGuarded(t *testing.T) {
	router := NewRouter(&App{})
	for _, tc := range botAvatarRouteCases() {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotFound {
			t.Errorf("%s %s 未注册（404）", tc.method, tc.path)
			continue
		}
		// 无 token 必须被拦在门外（401），绝不直达 handler。
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s 无 token 状态 = %d，期望 401（必须挂在 withAdmin 之后）",
				tc.method, tc.path, rec.Code)
		}
	}
}

// TestBotAvatarRoutesDeclaredUnderWithAdmin 静态断言两条都套了 withAdmin。
//
// 为什么需要静态这一层：无 token 时 401 是 withAccount 给的 ——
// 即使有人把 withAdmin 误写成 withAccount（任何普通登录用户都能换掉机器人的脸），
// 无 token 的用例照样绿。头像本身不敏感，但同一组 handler 里还有 DELETE，
// 而且它是「改别人账号」的写操作，权限判错就是越权。
func TestBotAvatarRoutesDeclaredUnderWithAdmin(t *testing.T) {
	src := mustReadHTTPAPISource(t, "app.go")
	for _, tc := range botAvatarRouteCases() {
		line := `mux.HandleFunc("` + tc.pattern + `",`
		at := strings.Index(src, line)
		if at < 0 {
			t.Fatalf("app.go 里找不到路由 %q", tc.pattern)
		}
		// 取这条注册语句所在的两行（项目风格是参数换行写）。
		seg := src[at:]
		if end := strings.Index(seg, "\n\tmux."); end > 0 {
			seg = seg[:end]
		}
		if !strings.Contains(seg, "app.withAdmin(") {
			t.Fatalf("🔴 %q 没挂 withAdmin：机器人头像可被任何登录用户替换", tc.pattern)
		}
	}
}

// TestBotAvatarRoutesRegisteredBeforeGetBot 两条都必须排在 GET /admin/bots/{id} 之前。
//
// Go 1.22 的 ServeMux 目前会优先匹配更具体的模式，所以顺序错了也能跑通 ——
// 但这条链路上有先例（settings 那两条注释写明了同一件事），依赖隐含规则
// 不如把顺序写死：某天升级 / 换 router 时，失败形态是「GET /admin/bots/1/avatar
// 被当成 id=1 的详情，返回一个机器人 JSON，状态码 200」，没有任何报错。
func TestBotAvatarRoutesRegisteredBeforeGetBot(t *testing.T) {
	src := mustReadHTTPAPISource(t, "app.go")
	getBotAt := strings.Index(src, `mux.HandleFunc("GET /api/v1/admin/bots/{id}",`)
	if getBotAt < 0 {
		t.Fatal("找不到 GET /api/v1/admin/bots/{id} 的注册")
	}
	for _, tc := range botAvatarRouteCases() {
		at := strings.Index(src, `mux.HandleFunc("`+tc.pattern+`",`)
		if at < 0 {
			t.Fatalf("app.go 里找不到路由 %q", tc.pattern)
		}
		if at > getBotAt {
			t.Fatalf("🔴 %q 注册在 GET /admin/bots/{id} 之后", tc.pattern)
		}
	}
}

// TestAvatarKernelHasSingleImplementation 上传内核只允许一份实现。
//
// 抽 saveAvatarFor 的唯一目的就是「人类和机器人走完全相同的链路」。
// 一旦有人在机器人 handler 里自己拼一遍（解码 → 缩放 → Put → InsertAvatar），
// 两份实现迟早分叉：常见分叉是**忘了删旧对象**（磁盘慢慢涨，没人发现）
// 或忘了 DeleteAvatarRecord（前端拿到新 key、avatars 表里多一行孤儿）。
// 这类缺陷只在「换了第二次头像」之后才出现，测试库里几乎碰不到。
func TestAvatarKernelHasSingleImplementation(t *testing.T) {
	media := mustReadHTTPAPISource(t, "media.go")
	botAvatar := mustReadHTTPAPISource(t, "bot_avatar.go")

	for name, src := range map[string]string{"media.go": media, "bot_avatar.go": botAvatar} {
		if n := strings.Count(src, "InsertAvatar("); n > 1 {
			t.Errorf("%s 里有 %d 处 InsertAvatar 调用：上传内核必须只有一份（saveAvatarFor）", name, n)
		}
	}
	if n := strings.Count(media, "InsertAvatar("); n != 1 {
		t.Errorf("media.go 里 InsertAvatar 调用 %d 处，期望恰好 1 处（在 saveAvatarFor 内）", n)
	}
	if strings.Contains(botAvatar, "InsertAvatar(") {
		t.Error("🔴 bot_avatar.go 自己写了 InsertAvatar：应该只调 saveAvatarFor")
	}
	// 两个 handler 都必须真的走内核。
	if n := strings.Count(botAvatar, "app.saveAvatarFor("); n != 1 {
		t.Errorf("bot_avatar.go 里 saveAvatarFor 调用 %d 处，期望 1 处", n)
	}
	// 人类头像也必须走内核（否则「抽出来」这件事没发生）。
	if !strings.Contains(media, "app.saveAvatarFor(r.Context(), a.ID, data)") {
		t.Error("🔴 handleUploadAvatar 没有改用 saveAvatarFor（还在自己拼一份）")
	}
}

// TestBotAvatarDeleteClearsPointerInsteadOfPatch 清除头像必须是独立动词。
//
// BotPatch.AvatarObject 是 *string：JSON null 解出来还是 nil，与「字段没出现」
// 无法区分；而 bot/store.go 只在非 nil 时写那一列。两者叠加的结果是
// **走 PATCH 永远清不掉头像**，返回 200、头像纹丝不动、没有任何报错。
// 所以这里钉住：DELETE handler 必须显式 SetAvatarObject(ctx, id, nil)。
func TestBotAvatarDeleteClearsPointerInsteadOfPatch(t *testing.T) {
	src := mustReadHTTPAPISource(t, "bot_avatar.go")
	if !strings.Contains(src, "app.Store.SetAvatarObject(r.Context(), id, nil)") {
		t.Fatal("🔴 DELETE handler 没有显式置空 avatar_object：PATCH 路线清不掉（null 与缺省无法区分）")
	}
}

// mustReadHTTPAPISource 读本包某个源文件。
func mustReadHTTPAPISource(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("读取 %s 失败：%v", name, err)
	}
	return string(raw)
}
