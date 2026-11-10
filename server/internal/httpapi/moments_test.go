package httpapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 朋友圈（v0.10.0）的静态契约。
//
// 这个功能把「好友关系」第一次用作内容可见性的判据，越权风险集中在三处：
//  1. 时间线查询 —— 可见性必须写在 SQL 的 WHERE 里，而不是查出来再在 Go 里过滤
//     （过滤漏一处就是别人的私密动态被端出去）；
//  2. 图片下载 —— /images/{blob_id} 原本只认会话成员，不补动态反查就会 403；
//     补错了则任何登录用户都能拿到别人的朋友圈照片；
//  3. 密文 —— 正文与评论必须与聊天消息同一套加密口径，落库不能有明文列。
//
// 这些都没法靠单测跑一遍 SQL 来证明（测试环境无数据库），只能钉住源码形状。
func TestMomentRoutesRegistered(t *testing.T) {
	app, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatalf("读取 app.go 失败：%v", err)
	}
	a := string(app)
	for _, want := range []string{
		`GET /api/v1/moments`,
		`POST /api/v1/moments`,
		`POST /api/v1/moments/images`,
		`DELETE /api/v1/moments/{id}`,
		`POST /api/v1/moments/{id}/like`,
		`POST /api/v1/moments/{id}/comments`,
		`DELETE /api/v1/moments/{id}/comments/{comment_id}`,
	} {
		if !strings.Contains(a, want) {
			t.Errorf("路由缺失 %q，朋友圈对应能力不可达", want)
		}
	}
	// 所有朋友圈接口都必须挂 withAccount：匿名不该看到任何动态。
	for _, line := range strings.Split(a, "\n") {
		if strings.Contains(line, "/api/v1/moments") && !strings.Contains(line, "app.withAccount") {
			t.Errorf("朋友圈路由未鉴权：%s", strings.TrimSpace(line))
		}
	}
}

// 数据层：四张表 + 可见性只有两档 + 正文/评论是密文列。
func TestMomentMigrationShape(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "store", "migrations", "0010_moments.sql"))
	if err != nil {
		t.Fatalf("读取迁移 0010 失败：%v", err)
	}
	m := string(raw)
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS moments",
		"CREATE TABLE IF NOT EXISTS moment_images",
		"CREATE TABLE IF NOT EXISTS moment_likes",
		"CREATE TABLE IF NOT EXISTS moment_comments",
		"content_cipher BYTEA  NOT NULL",
		"CHECK (visibility IN ('friends','private'))",
		"moment_id      TEXT NOT NULL UNIQUE",
	} {
		if !strings.Contains(m, want) {
			t.Errorf("迁移 0010 缺少 %q", want)
		}
	}
	// 不许出现明文字段：朋友圈正文一旦有 TEXT 列，DB dump 就能直接读。
	for _, forbidden := range []string{"content TEXT", "text TEXT", "body TEXT"} {
		if strings.Contains(m, forbidden) {
			t.Errorf("迁移里出现明文字段 %q，朋友圈正文必须只存密文", forbidden)
		}
	}
	// 图片引用不允许加外键到 image_blobs：blob 有 TTL，过期清理不能连带删动态。
	if strings.Contains(m, "REFERENCES image_blobs") {
		t.Error("moment_images 不应外键引用 image_blobs（blob 过期会误删动态图片引用）")
	}
}

// 可见性判定必须落在 SQL 里，且 private 只对作者开放。
func TestMomentTimelineFiltersVisibilityInSQL(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "store", "moments.go"))
	if err != nil {
		t.Fatalf("读取 store/moments.go 失败：%v", err)
	}
	s := string(raw)
	if !strings.Contains(s, "m.visibility = 'friends'") {
		t.Error("时间线 SQL 未过滤可见性，「仅自己」的动态会漏给好友")
	}
	if !strings.Contains(s, "FROM friendships f") {
		t.Error("时间线 SQL 未校验好友关系，任何登录用户都能刷到别人的朋友圈")
	}
	if !strings.Contains(s, "f.status = 'active'") {
		t.Error("好友关系必须是 active，已解除的好友不该继续可见")
	}
	if !strings.Contains(s, "a.deleted_at IS NULL") {
		t.Error("时间线应过滤已软删账号的动态")
	}
	// 🔴 v0.35.0 改变：点赞切换从「有则删、无则插」改为**置墓碑**
	// （removed_at）。仍然是单条 CTE（读改写会在连点时插重），但取消赞
	// 必须留行 —— 联邦同步是按事件号增量拉的，被删掉的行永远不会出现在
	// 任何一页里，对端会一直显示那个赞，而且两边都不报错。
	if !strings.Contains(s, "WITH upd AS") {
		t.Error("点赞切换应用单条 CTE（切换 + 兜底插入），读改写会在连点时插重")
	}
	if !strings.Contains(s, "SET removed_at = CASE WHEN removed_at IS NULL") {
		t.Error("取消赞必须置 removed_at 留墓碑，硬删会让跨节点同步永远学不到「他取消了」")
	}
	if strings.Contains(s, "DELETE FROM moment_likes") {
		t.Error("moment_likes 不该再用 DELETE：删掉的行不参与 fed_seq 编号，对端无法感知")
	}
	// 🔴 v0.10.0 首发事故：时间线 JOIN accounts 后 SELECT 列没加表前缀，
	// moments 与 accounts 都有 id / created_at ⇒ PostgreSQL 报
	// "column reference \"id\" is ambiguous"，GET /moments 直接 500。
	if !strings.Contains(s, "momentColumnsQualified") {
		t.Error("时间线查询必须用带 m. 前缀的列清单，否则 JOIN accounts 后列名歧义、接口 500")
	}
}

// handler：先替换敏感词再加密，且只能引用自己上传的图片。
func TestMomentHandlerSealsReplacedText(t *testing.T) {
	raw, err := os.ReadFile("moments.go")
	if err != nil {
		t.Fatalf("读取 moments.go 失败：%v", err)
	}
	h := string(raw)
	for _, want := range []string{
		"app.requireMsgCipher(w)",                         // 未配 KEK 必须 503，绝不写明文
		"app.Replacer.Replace(text)",                      // 敏感词替换
		"crypto.MomentAAD(momentID)",                      // 正文密文绑定动态 ID
		"crypto.MomentCommentAAD(",                        // 评论密文绑定评论 ID
		"blob.OwnerID == nil || *blob.OwnerID != ownerID", // 只能挂自己的图
		"maxMomentImages",                                 // 九图上限
		"app.ensureNotMuted(",                             // 禁言用户不能发内容
	} {
		if !strings.Contains(h, want) {
			t.Errorf("moments.go 缺少 %q", want)
		}
	}
	// 替换后的文本才允许进 Seal：确保落库入参用的是 textToSeal 而不是原始 text。
	if !strings.Contains(h, "ContentCipher: cipher") {
		t.Error("落库入参应为密文字段，不能是明文")
	}
	if !strings.Contains(h, "Text: textToSeal") {
		t.Error("响应应回显「替换后文本」，与落库内容保持一致")
	}
	// 删除权限：作者本人或管理员。
	if !strings.Contains(h, "m.AuthorID != a.ID && !a.IsAdmin()") {
		t.Error("删除动态必须限定为作者本人或站点管理员")
	}
	// 评论删除：评论作者 / 动态作者 / 管理员。
	if !strings.Contains(h, "isCommentAuthor && m.AuthorID != a.ID && !a.IsAdmin()") {
		t.Error("评论删除权限判定不完整（评论作者、动态作者、管理员三档）")
	}
}

// 图片下载鉴权必须补上朋友圈分支，否则好友看图 403 / 或放开过头。
func TestMomentImageAccessControl(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "store", "media_meta.go"))
	if err != nil {
		t.Fatalf("读取 media_meta.go 失败：%v", err)
	}
	s := string(raw)
	for _, want := range []string{
		"FROM moment_images mi",
		"JOIN moments mo ON mo.moment_id = mi.moment_id",
		"mo.deleted_at IS NULL",
		"mo.visibility = 'friends'",
		"FROM friendships f",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("图片鉴权缺少朋友圈条件 %q", want)
		}
	}
}

// 前端：发现页有入口、页面文件存在、走的是同一套加密图片接口。
func TestMomentFrontendWiring(t *testing.T) {
	root := filepath.Join("..", "..", "..", "web", "src")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("前端源码不在预期位置：%v", err)
	}
	disc, err := os.ReadFile(filepath.Join(root, "pages", "tabs", "DiscoverTab.tsx"))
	if err != nil {
		t.Fatalf("读取发现页失败：%v", err)
	}
	if !strings.Contains(string(disc), "moments") {
		t.Error("发现页没有朋友圈入口")
	}
	if !strings.Contains(string(disc), "朋友圈") {
		t.Error("发现页入口文案不是「朋友圈」")
	}

	page, err := os.ReadFile(filepath.Join(root, "pages", "sub", "MomentsPage.tsx"))
	if err != nil {
		t.Fatalf("朋友圈页面缺失：%v", err)
	}
	p := string(page)
	for _, want := range []string{
		"/moments",  // 时间线
		"blob_ids",  // 图片随动态一起提交
		"/like",     // 点赞
		"/comments", // 评论
		"告诉管理员",     // 占位文案不应出现在这里（防复制粘贴残留）
	} {
		if want == "告诉管理员" {
			if strings.Contains(p, want) {
				t.Error("朋友圈页面残留了注册页的占位文案")
			}
			continue
		}
		if !strings.Contains(p, want) {
			t.Errorf("朋友圈页面缺少 %q", want)
		}
	}

	// 入口要注册进主布局与页面栈，否则点了没反应。
	layout, err := os.ReadFile(filepath.Join(root, "pages", "MainLayout.tsx"))
	if err != nil {
		t.Fatalf("读取 MainLayout 失败：%v", err)
	}
	if !strings.Contains(string(layout), "MomentsPage") {
		t.Error("MainLayout 未挂载 MomentsPage，入口点不动")
	}
	sub, err := os.ReadFile(filepath.Join(root, "pages", "SubPage.tsx"))
	if err != nil {
		t.Fatalf("读取 SubPage 失败：%v", err)
	}
	if !strings.Contains(string(sub), "'moments'") {
		t.Error("SubPageKey 缺少 'moments'")
	}
	types, err := os.ReadFile(filepath.Join(root, "types.ts"))
	if err != nil {
		t.Fatalf("读取 types.ts 失败：%v", err)
	}
	for _, want := range []string{"interface MomentView", "moment_id: string", "liked_by_me: boolean"} {
		if !strings.Contains(string(types), want) {
			t.Errorf("types.ts 缺少 %q", want)
		}
	}
}
