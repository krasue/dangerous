package httpapi

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 手机浏览器兼容性的静态契约（v0.9.4）。
//
// 真实故障：用户在某手机浏览器上「按发送没反应、发图片也没反应」，控制台报
// `crypto.randomUUID is not a function`。randomUUID 只在安全上下文 + 新内核里
// 存在（Safari/iOS 需 15.4+，Chromium 需 92+），微信 X5 与旧安卓 WebView 长期
// 落后于此。发送文本与图片都要先生成 client_msg_id，所以一处缺失就打挂整个发送。
//
// 这类问题在本机 Chrome 上永远复现不出来，只能把「不许直接用新 API」钉进测试。
func TestBrowserCompatNoUnpolyfilledAPIs(t *testing.T) {
	root := filepath.Join("..", "..", "..", "web")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("前端源码不在预期位置：%v", err)
	}

	// 只允许在 uuid.ts 内部触碰 randomUUID，且必须包在 typeof 判断里。
	banned := map[string]string{
		"crypto.randomUUID(": "crypto.randomUUID 在 iOS<15.4 / Chromium<92 / 微信 X5 不存在，改走 src/uuid.ts 的 newId()",
		".at(-1)":           "Array.prototype.at 需 iOS 15.4 / Chrome 92，改用 [arr.length-1]",
		"structuredClone(":  "structuredClone 需 Safari 15.4 / Chrome 98，自己写深拷贝",
		"Object.hasOwn(":    "Object.hasOwn 需 Safari 15.4 / Chrome 93",
		".replaceAll(":        "String.replaceAll 需 Safari 13.1，用 split/join 或正则",
		// 必须带左括号：只匹配真实调用，别把「兼容性铁律」注释里列出的
		// API 名当成使用（v0.11.1 aspect-ratio 注释误报是同一类坑）。
		"AbortSignal.timeout(": "AbortSignal.timeout 需 Safari 16 / Chrome 103",
	}

	err := filepath.WalkDir(filepath.Join(root, "src"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !(strings.HasSuffix(path, ".ts") || strings.HasSuffix(path, ".tsx")) {
			return nil
		}
		// 兼容层自身必须调用这些 API，跳过。
		if filepath.Base(path) == "uuid.ts" {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		text := string(data)
		for needle, why := range banned {
			if strings.Contains(text, needle) {
				t.Errorf("%s 使用了 %q：%s", path, needle, why)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("遍历前端源码失败：%v", err)
	}

	// 兼容层必须保留三级降级，否则某个旧内核会再次拿不到 ID。
	uuidSrc, err := os.ReadFile(filepath.Join(root, "src", "uuid.ts"))
	if err != nil {
		t.Fatalf("读取 uuid.ts 失败：%v", err)
	}
	u := string(uuidSrc)
	for _, want := range []string{
		`typeof crypto.randomUUID === 'function'`, // 一级：原生
		"crypto.getRandomValues",                  // 二级：手搓 v4
		"Date.now().toString(16)",                 // 三级：时间戳兜底
	} {
		if !strings.Contains(u, want) {
			t.Errorf("uuid.ts 缺少降级步骤 %q，旧内核会拿不到 client_msg_id", want)
		}
	}

	// 构建目标必须够低：默认 'modules'（≈ES2020）的语法在老 X5 内核上是硬错误。
	viteSrc, err := os.ReadFile(filepath.Join(root, "vite.config.ts"))
	if err != nil {
		t.Fatalf("读取 vite.config.ts 失败：%v", err)
	}
	if !strings.Contains(string(viteSrc), "target: 'es2017'") {
		t.Error("vite build target 应为 es2017（或更低），否则老内核会语法报错白屏")
	}
}

// 遮罩层要保留 top/right/bottom/left 回退：inset 简写需 iOS 14.5 / Chrome 87。
func TestCSSInsetHasFallback(t *testing.T) {
	cssPath := filepath.Join("..", "..", "..", "web", "src", "styles.css")
	data, err := os.ReadFile(cssPath)
	if err != nil {
		t.Skipf("样式文件不在预期位置：%v", err)
	}
	css := string(data)
	count := strings.Count(css, "inset: 0;")
	if count == 0 {
		return
	}
	if got := strings.Count(css, "top: 0; right: 0; bottom: 0; left: 0; inset: 0;"); got != count {
		t.Errorf("有 %d 处 inset: 0，但只有 %d 处带四边回退；旧 Safari 上遮罩会失效", count, got)
	}
}
