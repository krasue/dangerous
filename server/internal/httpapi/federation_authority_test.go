package httpapi

import (
	"os"
	"strings"
	"testing"
)

// 这一组是**静态守卫**，钉的是"入口有没有检查签发权"（v0.31.0 / P5-1）。
//
// 为什么用扫源码而不是打接口：这三个接口都要连库、连节点密钥、连对端，
// 单测环境里造不出来；而这里要防的错特别朴素 —— 以后加一个新的改清单接口，
// 忘了写 requireAuthority。那种错不会报错，只会让某台机器悄悄还能改全网配置。

// handlerBody 取某个 handler 的函数体文本（到下一个顶层 func 为止）。
func handlerBody(t *testing.T, src, name string) string {
	t.Helper()
	start := strings.Index(src, "func (app *App) "+name+"(")
	if start < 0 {
		t.Fatalf("源码里找不到 handler %s", name)
	}
	rest := src[start:]
	if end := strings.Index(rest[1:], "\nfunc "); end >= 0 {
		return rest[:end+1]
	}
	return rest
}

func TestFederationMutatingHandlersRequireAuthority(t *testing.T) {
	raw, err := os.ReadFile("federation_admin.go")
	if err != nil {
		t.Fatalf("读取 federation_admin.go: %v", err)
	}
	src := string(raw)

	// 这三个是会改清单的入口。handleAdminAddNode 的检查必须出现在**探测之前** ——
	// 探测要打对端、最长 20 秒，没权限的节点不该先让人等 20 秒。
	for _, name := range []string{
		"handleAdminAddNode",
		"handleAdminRemoveNode",
		"handleAdminPublishManifest",
	} {
		body := handlerBody(t, src, name)
		if !strings.Contains(body, "requireAuthority") {
			t.Fatalf("%s 没有检查签发权：非签发节点也能改全网联邦配置", name)
		}
	}

	addBody := handlerBody(t, src, "handleAdminAddNode")
	gate := strings.Index(addBody, "requireAuthority")
	probe := strings.Index(addBody, "FetchStatus")
	if gate < 0 || probe < 0 || gate > probe {
		t.Fatal("handleAdminAddNode 的签发权检查排在了对端探测之后：没权限的人要先等 20 秒")
	}
}

// TestManifestApplyRouteIsSigned：推送端点必须注册，且必须走 authenticateS2S。
func TestManifestApplyRouteIsSigned(t *testing.T) {
	appSrc, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatalf("读取 app.go: %v", err)
	}
	if !strings.Contains(string(appSrc), `POST /api/v1/federation/manifest/apply`) {
		t.Fatal("清单推送端点没有注册：push 会全部 404，而拉取兜底会把它掩盖成「慢了一分钟」")
	}

	raw, err := os.ReadFile("federation_manifest_apply.go")
	if err != nil {
		t.Fatalf("读取 federation_manifest_apply.go: %v", err)
	}
	src := string(raw)
	if !strings.Contains(src, "authenticateS2S") {
		t.Fatal("清单推送端点没有做 S2S 验签：任何人都能把全网的信任根换掉")
	}
	// 与拉取共用同一个判据，否则会出现「推的收了、拉的拒了」。
	if !strings.Contains(src, "federation.ValidateUpgrade") {
		t.Fatal("推送端点没有复用 federation.ValidateUpgrade：两条路径的信任判据会漂移")
	}
}
