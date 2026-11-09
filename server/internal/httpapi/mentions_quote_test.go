package httpapi

// v0.20.0 @ 提及 / 消息引用 的纯内存单元测试。
//
// 只测「无 PostgreSQL 也能真证明」的部分：
//   - quoteReject 的四个分支（同会话 / 跨会话 / 已撤回 / system）与检查顺序；
//   - quotedMessageView 的三条降级路径（查不到 / 已撤回 / 解密失败）绝不 500；
//   - 引用摘要按 rune 截断，不会切出半个汉字（U+FFFD）；
//   - buildMessageViews 在「被引用消息查不到」时仍返回引用块并标记 Recalled。

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/view"
)

// ── 引用校验分支 ─────────────────────────────────────────────

func TestQuoteRejectBranches(t *testing.T) {
	now := time.Now().UTC()
	recalledAt := now
	base := store.MessageRow{
		ID: 1, MessageID: "msg_target", ConversationType: "room",
		ConversationKey: "r:7", Kind: "text", CreatedAt: now,
	}
	cases := []struct {
		name       string
		row        store.MessageRow
		convKey    string
		wantCode   string
		wantMsgHas string
	}{
		{"正常同会话", base, "r:7", "", ""},
		{
			"跨会话",
			store.MessageRow{MessageID: "msg_target", ConversationKey: "r:8", Kind: "text"},
			"r:7", "invalid_quote", "不在当前会话",
		},
		{
			"已撤回",
			store.MessageRow{MessageID: "msg_target", ConversationKey: "r:7", Kind: "text", RecalledAt: &recalledAt},
			"r:7", "invalid_quote", "已撤回",
		},
		{
			"系统消息",
			store.MessageRow{MessageID: "msg_target", ConversationKey: "r:7", Kind: "system"},
			"r:7", "invalid_quote", "系统消息",
		},
		{
			// 检查顺序：跨会话优先于撤回 —— 不能通过报错文案探知
			// 「别的会话里那条消息是否被撤回了」。
			"跨会话且已撤回",
			store.MessageRow{MessageID: "msg_target", ConversationKey: "r:8", Kind: "text", RecalledAt: &recalledAt},
			"r:7", "invalid_quote", "不在当前会话",
		},
	}
	for _, c := range cases {
		code, msg := quoteReject(c.row, c.convKey)
		if code != c.wantCode {
			t.Errorf("%s：code = %q，期望 %q", c.name, code, c.wantCode)
			continue
		}
		if c.wantMsgHas != "" && !strings.Contains(msg, c.wantMsgHas) {
			t.Errorf("%s：文案 = %q，应包含 %q", c.name, msg, c.wantMsgHas)
		}
		if c.wantCode == "" && msg != "" {
			t.Errorf("%s：通过时不应有文案，实际 %q", c.name, msg)
		}
	}
}

// ── 引用摘要：按 rune 截断 ───────────────────────────────────

func TestQuotedSummaryRunes(t *testing.T) {
	// 60 个汉字：按 byte 截断到 50 会切出半个字。
	long := strings.Repeat("引", 60)
	got := quotedSummary(long, quotedSummaryRunes)
	if !utf8.ValidString(got) {
		t.Fatalf("摘要不是合法 UTF-8：%q", got)
	}
	if strings.ContainsRune(got, utf8.RuneError) {
		t.Fatalf("摘要含 U+FFFD（按 byte 截断了汉字）：%q", got)
	}
	if n := utf8.RuneCountInString(got); n != quotedSummaryRunes+1 { // +1 是省略号
		t.Fatalf("摘要 rune 数 = %d，期望 %d（50 字 + …）", n, quotedSummaryRunes+1)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("截断后应带省略号：%q", got)
	}
	if want := strings.Repeat("引", 50); !strings.HasPrefix(got, want) {
		t.Fatalf("摘要前 50 字不是原文前缀：%q", got)
	}

	// 恰好等于上限：不截断、不加省略号。
	exact := strings.Repeat("字", quotedSummaryRunes)
	if got := quotedSummary(exact, quotedSummaryRunes); got != exact {
		t.Fatalf("未超限不应改动：%q", got)
	}
	// 短文本 / 空文本 / limit<=0。
	if got := quotedSummary("短", quotedSummaryRunes); got != "短" {
		t.Fatalf("短文本被改动了：%q", got)
	}
	if got := quotedSummary("", quotedSummaryRunes); got != "" {
		t.Fatalf("空文本应为空串：%q", got)
	}
	if got := quotedSummary("abc", 0); got != "" {
		t.Fatalf("limit<=0 应返回空串：%q", got)
	}
}

// ── 引用块的三条降级路径 ─────────────────────────────────────

func newQuoteTestCipher(t *testing.T, keyHex string) *crypto.MessageCipher {
	t.Helper()
	c, err := crypto.NewMessageCipher(strings.Repeat(keyHex, 32), "")
	if err != nil {
		t.Fatalf("构造 MessageCipher 失败: %v", err)
	}
	return c
}

func sealedRow(t *testing.T, cipher *crypto.MessageCipher, id, convKey, kind, text string) store.MessageRow {
	t.Helper()
	ct, err := cipher.Seal([]byte(text), crypto.MessageAAD(convKey, id))
	if err != nil {
		t.Fatalf("加密失败: %v", err)
	}
	return store.MessageRow{
		ID: 1, MessageID: id, ConversationKey: convKey, Kind: kind,
		ContentCipher: ct, CreatedAt: time.Now().UTC(),
	}
}

func TestQuotedMessageViewDegrades(t *testing.T) {
	cipher := newQuoteTestCipher(t, "a1")
	app := &App{MsgCipher: cipher}
	senderID := int64(9)
	senders := map[int64]store.PublicAccount{
		senderID: {ID: senderID, Username: "alice", Nickname: "爱丽丝", AccountKind: "human"},
	}

	// ① 正常文本：带 sender，摘要按 rune 截断。
	row := sealedRow(t, cipher, "msg_q1", "r:7", "text", strings.Repeat("引", 60))
	row.SenderID = &senderID
	qv := app.quotedMessageView("msg_q1", map[string]store.MessageRow{"msg_q1": row}, senders)
	if qv.Recalled || qv.Text == "" {
		t.Fatalf("正常引用不应降级：%+v", qv)
	}
	if qv.Sender == nil || qv.Sender.Username != "alice" {
		t.Fatalf("引用块应带原消息发送者：%+v", qv)
	}
	if n := utf8.RuneCountInString(qv.Text); n != quotedSummaryRunes+1 {
		t.Fatalf("摘要 rune 数 = %d", n)
	}

	// ② 图片消息：Text 恒空（前端据 kind 显示「[图片]」）。
	img := sealedRow(t, cipher, "msg_q2", "r:7", "image", "")
	qv = app.quotedMessageView("msg_q2", map[string]store.MessageRow{"msg_q2": img}, senders)
	if qv.Recalled || qv.Text != "" || qv.Kind != "image" {
		t.Fatalf("图片引用应为空文本 + kind=image：%+v", qv)
	}

	// ③ 已撤回：Recalled=true、Text 空（0013 覆写密文后原文不可恢复）。
	recalledAt := time.Now().UTC()
	rec := sealedRow(t, cipher, "msg_q3", "r:7", "text", "")
	rec.RecalledAt = &recalledAt
	qv = app.quotedMessageView("msg_q3", map[string]store.MessageRow{"msg_q3": rec}, senders)
	if !qv.Recalled || qv.Text != "" {
		t.Fatalf("已撤回的原消息应降级：%+v", qv)
	}

	// ④ 查不到（硬删 / 清理）：仍然返回一个引用块，标记已撤回，绝不 500。
	qv = app.quotedMessageView("msg_missing", map[string]store.MessageRow{}, senders)
	if qv == nil || !qv.Recalled || qv.MessageID != "msg_missing" {
		t.Fatalf("缺失的原消息应降级为 Recalled：%+v", qv)
	}

	// ⑤ 解密失败（KEK 轮换期旧密文 / 密文损坏）：同样降级，不报错。
	other := newQuoteTestCipher(t, "b2")
	foreign := sealedRow(t, other, "msg_q4", "r:7", "text", "用另一把钥匙加密")
	qv = app.quotedMessageView("msg_q4", map[string]store.MessageRow{"msg_q4": foreign}, senders)
	if !qv.Recalled {
		t.Fatalf("解密失败必须降级为 Recalled，实际 %+v", qv)
	}
}

// ── buildMessageViews：引用查不到时不 500 ───────────────────

func TestBuildMessageViewsKeepsUnknownQuote(t *testing.T) {
	cipher := newQuoteTestCipher(t, "c3")
	app := &App{MsgCipher: cipher} // Store=nil：模拟无 DB / 被引用消息已清理
	senderID := int64(5)
	row := sealedRow(t, cipher, "msg_self", "r:7", "text", "同意")
	row.SenderID = &senderID
	quoted := "msg_gone"
	row.QuotedMessageID = &quoted

	views, err := app.buildMessageViews(context.Background(), []store.MessageRow{row})
	if err != nil {
		t.Fatalf("buildMessageViews 返回错误（应降级而非 500）: %v", err)
	}
	if len(views) != 1 {
		t.Fatalf("视图条数 = %d", len(views))
	}
	if views[0].Text != "同意" {
		t.Fatalf("正文 = %q", views[0].Text)
	}
	if views[0].Quoted == nil || !views[0].Quoted.Recalled {
		t.Fatalf("查不到的原消息应降级为 Recalled：%+v", views[0].Quoted)
	}
	if views[0].Mentions != nil {
		t.Fatalf("没有提及就不该有 mentions 字段：%+v", views[0].Mentions)
	}
}

// TestBuildMessageViewsSkipsQuoteOnRecalledMessage：整条消息已撤回时不展示引用块
// （客户端只该看到「已撤回」提示行，多一个引用块是噪音）。
func TestBuildMessageViewsSkipsQuoteOnRecalledMessage(t *testing.T) {
	cipher := newQuoteTestCipher(t, "d4")
	app := &App{MsgCipher: cipher}
	recalledAt := time.Now().UTC()
	quoted := "msg_any"
	row := store.MessageRow{
		ID: 2, MessageID: "msg_recalled", ConversationKey: "r:7", Kind: "text",
		ContentCipher: []byte{}, RecalledAt: &recalledAt, QuotedMessageID: &quoted,
		CreatedAt: time.Now().UTC(),
	}
	views, err := app.buildMessageViews(context.Background(), []store.MessageRow{row})
	if err != nil {
		t.Fatalf("buildMessageViews 返回错误: %v", err)
	}
	if !views[0].Recalled || views[0].Quoted != nil {
		t.Fatalf("已撤回消息不应带引用块：%+v", views[0])
	}
}

// ── 提及与推送名单的小工具 ───────────────────────────────────

func TestMentionViewsKeepsOrder(t *testing.T) {
	rows := []store.MentionRow{
		{MessageID: "m1", AccountID: 7, Username: "bob"},
		{MessageID: "m1", AccountID: 3, Username: "alice"},
	}
	got := mentionViews(rows)
	want := []view.MentionView{{AccountID: 7, Username: "bob"}, {AccountID: 3, Username: "alice"}}
	if len(got) != len(want) {
		t.Fatalf("提及条数 = %d，期望 %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 项 = %+v，期望 %+v", i, got[i], want[i])
		}
	}
}

func TestIntersectIDs(t *testing.T) {
	if got := intersectIDs(nil, []int64{1}); got != nil {
		t.Fatalf("空 @ 名单应返回 nil，实际 %v", got)
	}
	if got := intersectIDs([]int64{1}, nil); got != nil {
		t.Fatalf("空收件人应返回 nil，实际 %v", got)
	}
	got := intersectIDs([]int64{3, 1, 9}, []int64{1, 3, 5})
	if len(got) != 2 || got[0] != 3 || got[1] != 1 {
		t.Fatalf("交集应保序为 [3 1]，实际 %v", got)
	}
	if got := intersectIDs([]int64{9}, []int64{1}); got != nil {
		t.Fatalf("无交集应返回 nil，实际 %v", got)
	}
}
