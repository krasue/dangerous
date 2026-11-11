// 公众号互动跨节点同步的源码断言（v0.38.0）。
//
// 为什么用「读源码断言」而不是集成测试：这一版的核心价值在**两条鞭子都在**
// —— 数据落库 + 通知前端。少任何一条，现象都是「要刷新才看得见」，
// 而单测（不连库、不起 WS）永远发现不了。这类回归只能靠把接线本身钉住。
//
// 同时钉住一条更贵的教训：**不要用 home_node 做路由或授权判断**。
// v0.36.1 的 `sender_origin_mismatch`、v0.37.0 的 `PlacementOK` 方向矩阵、
// v0.37.2 的 `if replica { return }` 是同一个错误前提的三种表现。
package httpapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败：%v", path, err)
	}
	return string(b)
}

// TestArticleEventsMigrationIsComplete 钉住迁移里的四样东西。
func TestArticleEventsMigrationIsComplete(t *testing.T) {
	raw := mustReadFile(t, filepath.Join("..", "store", "migrations", "0036_article_events.sql"))
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS article_comments",
		"CREATE TABLE IF NOT EXISTS article_likes",
		"CREATE SEQUENCE IF NOT EXISTS article_event_seq",
		// 取消赞必须留墓碑。硬删的行不参与 fed_seq 编号，对端永远学不到「他取消了」。
		"removed_at",
		// 副本自带号必须被尊重，否则对端游标会被本机的号打乱。
		"IF NEW.fed_seq <> 0 THEN",
		// 两条游标与四个渠道（目录/房间/文章/朋友圈）分开存。
		"article_event_cursor",
		"article_event_digest",
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("0036 迁移缺少 %q", want)
		}
	}
	// 🔴 点赞绝不能硬删：这条在朋友圈上已经踩过，别在公众号重犯。
	if strings.Contains(raw, "DELETE FROM article_likes") {
		t.Error("article_likes 不该用 DELETE：删掉的行不参与 fed_seq 编号，对端无法感知")
	}
}

// TestContentChangeHasTwoWhips 钉住「落库 + 通知」两条鞭子都在。
func TestContentChangeHasTwoWhips(t *testing.T) {
	ev := mustReadFile(t, "article_events.go")
	for _, want := range []string{
		"func (app *App) notifyContentPeers(",
		"func (app *App) pushContentChanged(",
		"federation.NoticeMoments",
		"federation.NoticeArticles",
	} {
		if !strings.Contains(ev, want) {
			t.Errorf("article_events.go 缺少 %q", want)
		}
	}

	// 朋友圈的四个写路径（发动态 / 赞 / 评论 / 删评论）都必须轻推对端。
	moments := mustReadFile(t, "moments.go")
	if n := strings.Count(moments, "app.notifyContentPeers(\"moments\")"); n < 4 {
		t.Errorf("moments.go 里 notifyContentPeers(\"moments\") 只有 %d 处，至少要 4 处"+
			"（发动态 / 点赞 / 评论 / 删除）；少一处 = 那条变更要等 60 秒", n)
	}

	// 公众号：发文/改文、删除、下架/恢复、评论、点赞、删评论。
	articles := mustReadFile(t, "articles.go")
	if !strings.Contains(articles, "app.notifyContentPeers(\"articles\")") {
		t.Error("articles.go 里没有任何 notifyContentPeers(\"articles\")")
	}
	if n := strings.Count(ev, "app.notifyContentPeers(\"articles\")"); n < 3 {
		t.Errorf("article_events.go 里 notifyContentPeers(\"articles\") 只有 %d 处，至少要 3 处"+
			"（点赞 / 发评论 / 删评论）", n)
	}

	// 同步器一侧：本机落入了对端内容之后必须回调通知前端。
	syncSrc := mustReadFile(t, filepath.Join("..", "fedsync", "sync.go"))
	if !strings.Contains(syncSrc, "s.notifyContent(\"moments\"") {
		t.Error("fedsync/sync.go 在朋友圈落库后没有通知前端（用户会看到「要刷新」）")
	}
	if !strings.Contains(syncSrc, "s.notifyContent(\"articles\"") {
		t.Error("fedsync/sync.go 在公众号互动落库后没有通知前端")
	}

	// 前端必须真的处理这两个帧，否则后端推了等于没推。
	// 路径：server/internal/httpapi → ../../../web/src（仓库根下的 web）。
	rt := mustReadFile(t, filepath.Join("..", "..", "..", "web", "src", "realtime.tsx"))
	for _, want := range []string{"'moments_changed'", "'articles_changed'", "contentVersion"} {
		if !strings.Contains(rt, want) {
			t.Errorf("web/src/realtime.tsx 缺少 %q", want)
		}
	}
}

// TestArticleEventsNoHomeNodeRouting 钉住「别拿归属当路由」。
func TestArticleEventsNoHomeNodeRouting(t *testing.T) {
	for _, f := range []string{
		"federation_article_events.go",
		"article_events.go",
	} {
		src := mustReadFile(t, f)
		// 这两类文件里出现「按 home_node 分支」就说明又在把归属当授权了。
		if strings.Contains(src, "HomeNode != app.Config.NodeID") {
			t.Errorf("%s 用 home_node 做路由/授权判断：异地登录时会直接失效", f)
		}
	}

	// 声明端点必须只校验「归属等于签名者」，不做「这台机器该不该有它」的判断。
	decl := mustReadFile(t, "federation_article_events.go")
	if !strings.Contains(decl, "authenticateS2S") {
		t.Error("federation_article_events.go 没有验签：陌生人可读全网评论")
	}
	if strings.Contains(decl, "replica") {
		t.Error("federation_article_events.go 出现了 replica 分支：v0.37.2 的坑（声明与推送无关）")
	}
}
