package httpapi

import (
	"os"
	"strings"
	"testing"
)

// 图片跨节点（v0.27.0）的两条顺序约束。两条都是「写反了功能照样跑，
// 只是把不该给的东西给出去了」的类型，只能靠扫源码钉住。

// TestBlobFetchHappensAfterAuthz 回源必须排在用户级鉴权**之后**。
//
// 写反的后果不是「看不到图」，而是：任何登录用户只要拿到一个 blob_id
// （哪怕是别人的、甚至是从别处听来的），都能让本节点替他去源节点要那张图。
// 等于给了一个免费的内网探测接口 —— 而且对端访问日志里记的是**本节点**发的，
// 事后追不到是谁在试。
func TestBlobFetchHappensAfterAuthz(t *testing.T) {
	src, err := os.ReadFile("media.go")
	if err != nil {
		t.Fatalf("读不到 media.go：%v", err)
	}
	body := string(src)
	start := strings.Index(body, "func (app *App) handleGetImage")
	if start < 0 {
		t.Fatalf("🔴 找不到 handleGetImage，守卫失效")
	}
	rest := body[start:]
	end := strings.Index(rest, "\n// handleProbeImage")
	if end < 0 {
		t.Fatalf("🔴 找不到 handleGetImage 的结束边界，守卫失效")
	}
	fn := rest[:end]

	authz := strings.Index(fn, "CanAccessImageBlob")
	fetch := strings.Index(fn, "fetchBlobIntoLocal")
	if authz < 0 {
		t.Fatalf("🔴 handleGetImage 里没有 CanAccessImageBlob —— 用户级鉴权被删了？")
	}
	if fetch < 0 {
		t.Fatalf("🔴 handleGetImage 里没有回源调用，跨节点图片永远显示不出来")
	}
	if fetch < authz {
		t.Fatalf("🔴 回源排在鉴权之前：任何登录用户都能借本节点的身份去对端要图")
	}
}

// TestFederationBlobEndpointGuards 源节点侧的回源端点必须：
//  1. 先验签（S2S），再碰数据库 —— 反过来的话，未授权的人能靠 500/503 的差异
//     探出「这台机器有没有这个 blob」；
//  2. 绝不从请求里读 conversation_key 之类的授权参数 —— 请求者是节点不是人，
//     让它自己声明「这张图属于哪个会话」等于让它自己扩权。
func TestFederationBlobEndpointGuards(t *testing.T) {
	src, err := os.ReadFile("federation_blob.go")
	if err != nil {
		t.Fatalf("读不到 federation_blob.go：%v", err)
	}
	body := string(src)
	start := strings.Index(body, "func (app *App) handleFederationBlob")
	if start < 0 {
		t.Fatalf("🔴 找不到 handleFederationBlob，守卫失效")
	}
	rest := body[start:]
	end := strings.Index(rest, "\n// fedAPIToNode")
	if end < 0 {
		t.Fatalf("🔴 找不到 handleFederationBlob 的结束边界，守卫失效")
	}
	fn := rest[:end]

	auth := strings.Index(fn, "authenticateS2S")
	db := strings.Index(fn, "GetImageBlob")
	if auth < 0 {
		t.Fatalf("🔴 回源端点没有验签：任何人只要知道 blob_id 就能拿到明文图片")
	}
	if db < 0 {
		t.Fatalf("🔴 回源端点没读 blob，守卫失效")
	}
	if db < auth {
		t.Fatalf("🔴 先查库后验签：能把「有没有这条 blob」当侧信道问出来")
	}
	for _, banned := range []string{"conversation_key", "ConversationKey =", "account_id"} {
		if strings.Contains(fn, banned) {
			t.Fatalf("🔴 回源端点从请求里取了 %q：授权参数只能由服务端自己推断", banned)
		}
	}
}
