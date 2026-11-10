package httpapi

import (
	"os"
	"strings"
	"testing"
)

// TestForceSyncHandlerIsAsync 强制同步接口**必须**是「入队 + 立刻返回」。
//
// 为什么用扫源码这种笨办法：这个缺陷的全部症状都在「时长」上，而时长取决于
// 账号数量 —— 本机库里永远只有几个账号，写多漂亮的单测都测不出来。
// v0.26.1 之前它是同步执行的，600 个账号时撞 http.Server.WriteTimeout=15s，
// 客户端看到「连接被关闭」，后台其实把活干完了；验收脚本因此只能绕开响应、
// 靠轮询数据库判断结果，等于这条接口的返回值从来没被验过。
//
// 能锁的只有方向：handler 里不许出现阻塞等待整轮的动作，必须走 StartAsync，
// 并且必须返回 202。行为（快、可轮询）由 deploy/qa-v0262.py 真打接口验。
func TestForceSyncHandlerIsAsync(t *testing.T) {
	src, err := os.ReadFile("federation_admin.go")
	if err != nil {
		t.Fatalf("读不到 federation_admin.go：%v", err)
	}
	body := string(src)
	// 先证明真读到了正文，否则下面每个 Contains 都会 false，测试会因为
	// 「什么都没检查」而假绿（v0.26.0 踩过一次一样的坑）。
	if !strings.Contains(body, "func (app *App) handleAdminForceSync") {
		t.Fatalf("🔴 没读到 handler 正文，这条守卫不可信")
	}

	start := strings.Index(body, "func (app *App) handleAdminForceSync")
	end := strings.Index(body[start:], "\n// handleAdminSyncStatus")
	if end < 0 {
		t.Fatalf("🔴 找不到 handleAdminForceSync 的结束边界，守卫失效")
	}
	fn := body[start : start+end]

	for _, banned := range []string{"SyncNow(", "AdoptManifest("} {
		if strings.Contains(fn, banned) {
			t.Fatalf("🔴 强制同步 handler 里又出现阻塞调用 %s：它必须在 StartAsync 的后台里跑，"+
				"否则目录一大就撞 15s WriteTimeout", banned)
		}
	}
	if !strings.Contains(fn, "StartAsync(") {
		t.Fatalf("🔴 强制同步 handler 没有走 StartAsync")
	}
	if !strings.Contains(fn, "StatusAccepted") {
		t.Fatalf("🔴 强制同步必须返回 202：200 会让前端以为「已经同步完了」")
	}

	// 状态查询接口必须真的注册了，并且带 admin 门 —— 它会把「哪个对端拉了多少、
	// 什么时候拉的」全抖出来，不能给普通用户看。
	app, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatalf("读不到 app.go：%v", err)
	}
	apps := string(app)
	want := `mux.HandleFunc("GET /api/v1/admin/federation/sync/status", app.withAdmin(app.handleAdminSyncStatus))`
	if !strings.Contains(apps, want) {
		t.Fatalf("🔴 状态接口没注册（或没挂 admin 门）：%s", want)
	}
}
