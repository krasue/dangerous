package learn

// 读路径「解不开」告警的用例（v0.56.0 / P0-1 第 6 条）。
//
// 为什么值得单独一个文件：`PickCandidates` 里那个 `continue` 是整条链路上
// **唯一完全无痕迹**的失败形态（A-3 phase 4 的实测结论：List 不报、Get 报但
// 它的调用方是管理端单条详情、而回话走的是 PickCandidates）。给这个 continue
// 配上告警之后，最容易被后来者"顺手优化掉"的也正是这几行 —— 因为它看起来
// 只是日志。所以这里钉三件事：
//
//	1. 同一条 (bot, 条目) 反复命中只告警一次（否则每次回话都刷一行）；
//	2. 不同的条目 / 不同的 bot 各说各的（去重不能退化成"全局只说一次"）；
//	3. 日志里**没有**正文 / 标题（只允许 id 与错误）；
//	4. 告警调用点真的在 PickCandidates 的 `continue` 之前（源码位置钉住 ——
//	   没有任何功能测试会发现"这行被删了"，现象只是"又不说话了"）。

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
)

// warnSink 是并发安全的日志收集器（slog 可能在请求协程里写）。
type warnSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *warnSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *warnSink) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// captureDefaultLogger 把 slog.Default 换成接到 sink 的 TextHandler，
// 并在用例结束时恢复。warnUndecryptOnce 用默认 logger 是刻意的：
// learn.Store 没有 logger 字段（加一个会牵动所有装配点），
// 而生产上 main 已经把默认 handler 配好了。
func captureDefaultLogger(t *testing.T) *warnSink {
	t.Helper()
	sink := &warnSink{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(sink, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return sink
}

// TestWarnUndecryptOnceDedupesPerItem 钉住"说一次，而不是每次都说"。
func TestWarnUndecryptOnceDedupesPerItem(t *testing.T) {
	sink := captureDefaultLogger(t)
	st := NewStore(nil, nil, 0) // 不需要库：这个告警点只碰去重表
	const botID, itemID = int64(1) << 43, int64(1)<<43 | 7
	errAuth := errors.New("message authentication failed: whatever")

	// 一次回话里同一条被扫到 5 次（分页 / 多次检索），只该说一次。
	for i := 0; i < 5; i++ {
		st.warnUndecryptOnce(botID, itemID, errAuth)
	}
	if got := strings.Count(sink.text(), "解不开"); got != 1 {
		t.Fatalf("同一条目告警 %d 次，期望 1 次（这份日志会随每次回话增长）：\n%s",
			got, sink.text())
	}

	// 另一条也坏了 → 必须也说出来（否则"去重"变成"只说第一条"）。
	st.warnUndecryptOnce(botID, itemID+1, errAuth)
	if got := strings.Count(sink.text(), "解不开"); got != 2 {
		t.Fatalf("第二条坏数据没有被告警（共 %d 条）", got)
	}

	// 同一个条目 id 但换一个 bot → 是另一件事（A 的知识与 B 的知识互不相干）。
	st.warnUndecryptOnce(botID+1, itemID, errAuth)
	if got := strings.Count(sink.text(), "解不开"); got != 3 {
		t.Fatalf("换了 bot 还是同一条没被告警（共 %d 条）—— 去重键少了 bot 那一维", got)
	}

	// 🔴 日志里不允许出现任何内容字段的名字或值。
	for _, banned := range []string{"body", "title", "cipher"} {
		if strings.Contains(sink.text(), banned) {
			t.Fatalf("日志里出现了 %q —— 正文 / 标题绝不能进日志：\n%s", banned, sink.text())
		}
	}
}

// TestWarnUndecryptOnceNilStoreIsSafe 验 nil 接收者不 panic。
//
// 它不该被走到（PickCandidates 在 unavailable 时早返回），但 nil Store 上的
// 方法 panic 会带走整个回话 —— 而这条路径只为了一行日志，代价完全不对等。
func TestWarnUndecryptOnceNilStoreIsSafe(t *testing.T) {
	sink := captureDefaultLogger(t)
	var st *Store
	st.warnUndecryptOnce(1, 2, errors.New("boom"))
	if got := strings.Count(sink.text(), "解不开"); got != 1 {
		t.Fatalf("nil Store 静默了（%d 条）—— 装配漏了要吵，不要沉默", got)
	}
}

// TestPickCandidatesWarnsOnUndecryptableRow 是"这条告警真的接在读路径上"的
// **源码位置**证据（与 fedsync 的 TestSyncLearningNeverAdvancesCursorBeforeItIsSafe
// 同一个手法）。
//
// 为什么不用功能测试：PickCandidates 要 pgx.Rows，而本包的无库用例只实现了
// QueryRow / Exec。为一个纯日志改动去造一个 pgx.Rows 假实现，成本远大于收益；
// 而这里真正要防的回归是"这行被删了 / 被挪到 continue 之后"—— 位置钉住就够。
func TestPickCandidatesWarnsOnUndecryptableRow(t *testing.T) {
	src, err := os.ReadFile("store.go")
	if err != nil {
		t.Fatalf("读 store.go 失败：%v", err)
	}
	text := string(src)

	fnAt := strings.Index(text, "func (s *Store) PickCandidates(")
	if fnAt < 0 {
		t.Fatal("找不到 PickCandidates，本用例失效（函数被改名了？）")
	}
	// 只看函数体前半段：从函数开头到 bodysha 那段无关内容之前。
	next := strings.Index(text[fnAt+1:], "\n// warnUndecryptOnce")
	if next < 0 {
		t.Fatal("找不到 warnUndecryptOnce 的定义位置，本用例失效")
	}
	body := text[fnAt : fnAt+1+next]

	warnAt := strings.Index(body, "s.warnUndecryptOnce(it.BotID, it.ID, berr)")
	if warnAt < 0 {
		t.Fatal("🔴 PickCandidates 里解不开的分支不再告警了 —— 那行知识会「静默少一条」，" +
			"而这正是 P0-1 要消灭的状态")
	}
	// 找语句而不是找词：注释里也会出现 "continue" 这个字（上面那段说明就提到了
	// 它），用 `continue\n` 才能锁定那一行语句。
	contAt := strings.Index(body, "continue\n")
	if contAt < 0 || warnAt > contAt {
		t.Fatal("🔴 告警调用不在 continue 之前：要么它走不到，要么有人把顺序改了")
	}
	// 告警必须在 `if berr != nil {` 里面，不能挪到循环外（那样只会说一次，
	// 而且说的是"最后一条"）。
	guard := "if berr != nil {"
	guardAt := strings.Index(body, guard)
	if guardAt < 0 || guardAt > warnAt {
		t.Fatal("🔴 告警调用不在 `if berr != nil` 分支里")
	}
}

// TestStoreNewWiresPickWarn 钉住构造期装配：表建了，且零值语义没变。
func TestStoreNewWiresPickWarn(t *testing.T) {
	st := NewStore(nil, nil, 3)
	if st.pickWarn == nil {
		t.Fatal("NewStore 没有建去重表 —— 每次回话都会刷一行日志")
	}
	if st.NodeID() != 3 {
		t.Fatalf("NodeID()=%d，期望 3（0 与未初始化必须区分开）", st.NodeID())
	}
	// 无库模式下 PickCandidates 仍然是 ErrUnavailable，而不是因为新字段变成别的东西。
	if _, err := st.PickCandidates(context.Background(), 1, ScopeBot, nil, 10); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("无库模式下 PickCandidates 的错误变了：%v", err)
	}
}
