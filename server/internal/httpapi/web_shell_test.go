package httpapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 主屏图标的静态契约。
//
// 用户把站点「添加到桌面」时，安卓只看 manifest、iOS 只看 apple-touch-icon，
// 两处任一缺失或尺寸写错，桌面上就会退回默认字母图标 —— 这个问题在本机
// 浏览器里完全看不出来，只能靠真机。所以把三件事钉死在测试里：
//   1. index.html 同时声明 apple-touch-icon 与 manifest；
//   2. manifest 提供 512 与 maskable（安卓圆形遮罩需要安全区）；
//   3. 被引用的图标文件真实存在，不是死链。
func TestWebShellDeclaresHomeScreenIcon(t *testing.T) {
	root := filepath.Join("..", "..", "..", "web")
	indexHTML, err := os.ReadFile(filepath.Join(root, "index.html"))
	if err != nil {
		t.Skipf("前端源码不在预期位置（只部署了 server 时可以跳过）：%v", err)
	}
	shell := string(indexHTML)
	for _, want := range []string{
		`rel="apple-touch-icon"`,
		`href="/icons/icon-180.png"`,
		`rel="manifest"`,
		`href="/manifest.webmanifest"`,
		`name="apple-mobile-web-app-title"`,
	} {
		if !strings.Contains(shell, want) {
			t.Errorf("index.html 缺少 %s，手机添加到桌面会没有图标/名称", want)
		}
	}

	manifest, err := os.ReadFile(filepath.Join(root, "public", "manifest.webmanifest"))
	if err != nil {
		t.Fatalf("读取 manifest 失败：%v", err)
	}
	m := string(manifest)
	for _, want := range []string{
		`"/icons/icon-192.png"`,
		`"/icons/icon-512.png"`,
		`"sizes": "512x512"`,
		`"maskable"`,
		`"display": "standalone"`,
	} {
		if !strings.Contains(m, want) {
			t.Errorf("manifest 缺少 %s", want)
		}
	}

	for _, name := range []string{
		"icon-16.png", "icon-32.png", "icon-180.png",
		"icon-192.png", "icon-512.png", "icon-512-maskable.png",
	} {
		info, err := os.Stat(filepath.Join(root, "public", "icons", name))
		if err != nil || info.Size() == 0 {
			t.Errorf("图标文件 icons/%s 缺失或为空：%v", name, err)
		}
	}
}

// 图片消息的静态契约：先压缩、再上传、压缩完立刻本地预览。
//
// 这三步的顺序是体验的根：先上传原图会卡在公网上行，压完不预览会让用户
// 盯着空气以为没发出去。都写在源码里，用位置比较钉住顺序。
func TestChatImageCompressesBeforeUpload(t *testing.T) {
	root := filepath.Join("..", "..", "..", "web")
	chatBytes, err := os.ReadFile(filepath.Join(root, "src", "pages", "sub", "ChatWindowPage.tsx"))
	if err != nil {
		t.Skipf("前端源码不在预期位置：%v", err)
	}
	chat := string(chatBytes)

	compressAt := strings.Index(chat, "await compressImage(file, CHAT_IMAGE_OPTIONS)")
	previewAt := strings.Index(chat, "URL.createObjectURL(compressed.blob)")
	uploadAt := strings.Index(chat, "await uploadAndSend(compressed.blob)")
	if compressAt < 0 {
		t.Fatal("选图后没有先压缩（找不到 compressImage 调用）")
	}
	if previewAt < 0 || previewAt < compressAt {
		t.Error("压缩后没有立刻本地预览（应在 compressImage 之后 createObjectURL）")
	}
	if uploadAt < 0 || uploadAt < compressAt {
		t.Error("上传的应是压缩结果，且发生在压缩之后")
	}
	if !strings.Contains(chat, "img-upload-mask") {
		t.Error("上传过程没有进度反馈（缺少 img-upload-mask）")
	}

	uploadBytes, err := os.ReadFile(filepath.Join(root, "src", "upload.ts"))
	if err != nil {
		t.Fatalf("读取 upload.ts 失败：%v", err)
	}
	upload := string(uploadBytes)
	for _, want := range []string{
		"imageOrientation: 'from-image'", // 不按 EXIF 解码，竖拍照片会躺倒
		"while (cw > dw * 2",             // 分步减半，避免 iOS 画布面积超限
		"ctx.fillStyle = '#ffffff'",      // JPEG 无 alpha，透明 PNG 不铺白会变黑块
	} {
		if !strings.Contains(upload, want) {
			t.Errorf("压缩管线缺少关键步骤：%s", want)
		}
	}
}
