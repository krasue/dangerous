package store

import (
	"strings"
	"testing"
	"time"
)

// 评论分页游标的静态契约（v0.38.5）。
//
// 为什么需要这条测试：评论的 ORDER BY 是 (created_at DESC, comment_id DESC)，
// 而 created_at 来自 now()（事务开始时间），联邦同步批量写入的评论会共享同一个
// 时间戳。只比 created_at 时，一组同时间戳的评论被切在页边界上，这一组里还没
// 展示的评论会被永久跳过 —— 不报错、也翻不到，只能靠人肉发现「评论数对不上」。
//
// 本仓库没有可用的真库，所以这里钉两件事：
//  1. SQL 里必须留着 comment_id 的复合判据 + 只比时间的退化分支；
//  2. 游标拆参数时，「只给时间」必须真的退化成 NULL（不能传空串 —— 空串会让
//     `comment_id < ''` 恒假，那一组评论照样丢）。
func TestListArticleCommentsCursorIsComposite(t *testing.T) {
	sql := listArticleCommentsSQL

	for _, want := range []struct {
		frag string
		why  string
	}{
		{"comment_id < $4", "复合游标必须按 comment_id 续读，否则同时间戳的那一组会被跳过"},
		{"created_at = $3", "复合判据必须锚在「同一时间戳」上，否则同一组里前面的行会被重复返回"},
		{"$4::text IS NOT NULL", "老客户端只传 before 时必须退化成只比时间，不能传空串导致整页为空"},
		{"created_at < $3", "退化分支本身不能丢，否则老客户端的「查看更早」直接空页"},
		{"ORDER BY created_at DESC, comment_id DESC", "排序键与游标键必须是同一组，否则分页不连续"},
		{"deleted_at IS NULL", "已删评论不能出现在列表里"},
		{"LIMIT $2", "必须分页，不能整表返回"},
	} {
		if !strings.Contains(sql, want.frag) {
			t.Errorf("listArticleCommentsSQL 里找不到 %q：%s", want.frag, want.why)
		}
	}
}

func TestCommentCursorArgs(t *testing.T) {
	ts := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

	// 首屏：没有游标 → 两个参数都是 NULL → SQL 里 `$3 IS NULL` 成立，取最新一页。
	at, id := commentCursorArgs(nil)
	if at != nil || id != nil {
		t.Fatalf("无游标时应传两个 NULL，得到 at=%v id=%v", at, id)
	}

	// 老客户端：只有时间 → id 必须为 NULL（不是空串）。
	at, id = commentCursorArgs(&CommentCursor{CreatedAt: ts})
	if at == nil || !at.Equal(ts) {
		t.Fatalf("时间游标没有传下去：%v", at)
	}
	if id != nil {
		t.Fatalf("只有时间时 id 必须为 NULL，否则 `comment_id < ''` 恒假、整页为空；得到 %q", *id)
	}

	// 新客户端：时间 + id 都传。
	at, id = commentCursorArgs(&CommentCursor{CreatedAt: ts, CommentID: "acmt_abc"})
	if at == nil || !at.Equal(ts) {
		t.Fatalf("时间游标没有传下去：%v", at)
	}
	if id == nil || *id != "acmt_abc" {
		t.Fatalf("comment_id 游标没有传下去：%v", id)
	}
}

// 冒烟：SQL 的括号必须配平（拼错的括号只有在真库上才会炸，而这里没有真库）。
func TestListArticleCommentsSQLParens(t *testing.T) {
	depth := 0
	for _, r := range listArticleCommentsSQL {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				t.Fatal("listArticleCommentsSQL 右括号多于左括号")
			}
		}
	}
	if depth != 0 {
		t.Fatalf("listArticleCommentsSQL 括号不配平：还差 %d 个右括号", depth)
	}
}
