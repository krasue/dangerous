package httpapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 朋友圈视觉重做（v0.11.0）的静态契约。
//
// 这一版几乎全是「外观」，看起来不适合用测试钉住，但有三类东西必须钉：
//  1. 封面是新增的落库字段 —— 迁移、存储函数、对象路径三者任一缺失，
//     用户点「更换封面」会静默失败，或者更糟：封面串到别人账号上；
//  2. 微信版面的关键结构 —— 封面、骑线头像、「…」浮层、浅灰赞评区、
//     「余下 N 条」，这些一旦被改回按钮排列，就不是「像不像」的问题了，
//     而是产品要求没做到；
//  3. 老内核兼容 —— 新增样式/脚本里最容易顺手写回 aspect-ratio / inset 简写。
func TestMomentCoverRouteAndStorage(t *testing.T) {
	app, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatalf("读取 app.go 失败：%v", err)
	}
	for _, want := range []string{
		`GET /api/v1/me/moments-cover`,
		`POST /api/v1/me/moments-cover`,
		`DELETE /api/v1/me/moments-cover`,
		`GET /api/v1/covers/{object_key}`,
	} {
		if !strings.Contains(string(app), want) {
			t.Errorf("封面路由缺失 %q，换封面/读封面会 404", want)
		}
	}

	mig, err := os.ReadFile(filepath.Join("..", "store", "migrations", "0011_moment_cover.sql"))
	if err != nil {
		t.Fatalf("读取迁移 0011 失败：%v", err)
	}
	for _, want := range []string{
		"ADD COLUMN IF NOT EXISTS cover_object TEXT",
		"CREATE UNIQUE INDEX IF NOT EXISTS accounts_cover_object_uq",
	} {
		if !strings.Contains(string(mig), want) {
			t.Errorf("迁移 0011 缺少 %q", want)
		}
	}
	// 封面键必须唯一：GET /covers/{key} 靠反查归属账号来派生磁盘路径，
	// 键可重复就会把 A 的请求指到 B 的目录里。
	if !strings.Contains(string(mig), "UNIQUE") {
		t.Error("cover_object 必须有唯一索引，否则反查归属会取到别人的账号")
	}

	store, err := os.ReadFile(filepath.Join("..", "store", "media_meta.go"))
	if err != nil {
		t.Fatalf("读取 media_meta.go 失败：%v", err)
	}
	for _, want := range []string{
		"func (s *Store) GetCoverObject(",
		"func (s *Store) SetCoverObject(",
		"func (s *Store) FindAccountByCoverObject(",
	} {
		if !strings.Contains(string(store), want) {
			t.Errorf("store 层缺少 %q", want)
		}
	}

	handlers, err := os.ReadFile("media.go")
	if err != nil {
		t.Fatalf("读取 media.go 失败：%v", err)
	}
	for _, want := range []string{
		"func (app *App) handleUploadCover(",
		"func (app *App) handleGetCover(",
		"func (app *App) handleDeleteCover(",
		"func (app *App) handleGetMyCover(",
		"coverObjectPath(",
		// 宽度对齐、不裁切：封面是一张横幅照片，不是正方形头像。
		"FitWidthBytes(",
	} {
		if !strings.Contains(string(handlers), want) {
			t.Errorf("media.go 缺少 %q", want)
		}
	}
	// 换封面时旧对象必须清掉，否则每换一次就永久多留一张图。
	if !strings.Contains(string(handlers), "EnqueueObjectDelete") {
		t.Error("旧封面对象没有进入删除队列，会持续占用磁盘")
	}
}

// 前端：微信版面的关键结构 + 封面上传链路。
func TestMomentWeChatLikeLayout(t *testing.T) {
	root := filepath.Join("..", "..", "..", "web", "src")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("前端源码不在预期位置：%v", err)
	}

	page, err := os.ReadFile(filepath.Join(root, "pages", "sub", "MomentsPage.tsx"))
	if err != nil {
		t.Fatalf("读取朋友圈页面失败：%v", err)
	}
	p := string(page)
	for _, want := range []string{
		"mm-cover",         // 整屏封面
		"mm-cover-user",    // 昵称 + 骑在分界线上的头像
		"mm-cover-name",    //
		"mm-back",          // 浮在封面上的返回
		"mm-cam",           // 浮在封面上的相机（发表）
		"mm-pop",           // 「…」弹出的赞/评论浮层
		"mm-social",        // 浅灰底的赞与评论
		"mm-more-comments", // 「余下 N 条」
		"mm-composer",      // 整屏发表页
		"谁可以看",             // 可见范围入口（微信文案）
		"这一刻的想法",           // 正文占位
		"uploadMomentCover",
		"/me/moments-cover",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("朋友圈页面缺少 %q（微信版面结构）", want)
		}
	}
	// 导航栏应当被移除：朋友圈是封面开场，不是一条灰底标题栏。
	if strings.Contains(p, "<SubPage") {
		t.Error("朋友圈不应再套 SubPage 导航栏，微信朋友圈没有标题栏")
	}
	// 「余下 N 条」的折叠阈值必须存在，否则一屏被评论淹掉。
	if !strings.Contains(p, "VISIBLE_COMMENTS") {
		t.Error("评论缺少默认折叠（微信只先显示 3 条）")
	}

	upload, err := os.ReadFile(filepath.Join(root, "upload.ts"))
	if err != nil {
		t.Fatalf("读取 upload.ts 失败：%v", err)
	}
	for _, want := range []string{"COVER_IMAGE_OPTIONS", "export async function uploadMomentCover"} {
		if !strings.Contains(string(upload), want) {
			t.Errorf("upload.ts 缺少 %q", want)
		}
	}

	// 版面样式的关键选择器：少一个，页面就会退化成「一堆竖排元素」。
	css, err := os.ReadFile(filepath.Join(root, "styles.css"))
	if err != nil {
		t.Fatalf("读取 styles.css 失败：%v", err)
	}
	c := string(css)
	for _, want := range []string{
		".mm-cover {",
		".mm-cover-user {",
		".mm-cover-ava {",
		".mm-grid.is-1 {",
		".mm-grid.is-3 {",
		".mm-grid.is-3s {",      // 三张「左大右二」
		".mm-grid-split {",      // 右侧上下两小格
		".mm-ava-btn .avatar {", // 列表头像方角
		".mm-pop {",
		".mm-social::before",
		".mm-composer-text {",
		".mm-picked-plus",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("styles.css 缺少 %q", want)
		}
	}
	// 昵称必须整块落在封面上：底部留白要盖过头像骑线的 34px，否则白字压在白底上看不见。
	if !strings.Contains(c, "padding: 0 10px 42px 0;") {
		t.Error("封面昵称的底部留白不足，白字会跨到封面下的浅色区域")
	}
	// 老内核：aspect-ratio 要 Safari 15 / Chrome 88，方形栅格改用 padding-top 撑。
	// 只查属性写法（`aspect-ratio:`），注释里提到这个词是在解释为什么不用它。
	if strings.Contains(strings.ToLower(c), "aspect-ratio:") {
		t.Error("样式里出现 aspect-ratio 属性，旧内核上九宫格会塌成 0 高")
	}
	// 深色主题下朋友圈必须有自己的底色变量，否则白底白字。
	if !strings.Contains(c, `:root[data-theme="dark"] .mm-page`) {
		t.Error("朋友圈缺少深色主题覆盖，深色下会白底白字")
	}
}
