// 装配守卫（v0.58.0）：机器人回复的联邦广播必须「端到端接线」。
//
// 光有 bot 侧的行为测试不够：它注入的是假 Replicator，即使 main.go 把 Replicate
// 接成一个空函数（或干脆漏配，nil 也不 panic），bot 侧测试照样全绿 —— 而线上
// 依旧是「换节点看不到机器人回复」。这正是本项目反复踩过的「测了零件、没测装配」。
//
// 本文件用源码断言钉住整条装配链的三个环节，缺任一环即红：
//
//	① main.go 把 Replicate 接到 app.ReplicateMessage（不是空实现 / 不是 nil）
//	② federation_msg.go 的 ReplicateMessage 真的调了 allPeerNodes + enqueueFederationMessage
//	③ bot/service.go 的 sendAnswer 在落库成功后调了 s.replicate
//
// 判据必须能在没有数据库的机器上跑（本包其余守卫同款），且带自毁检查：
// 文件读不到 / 锚点函数改名 → 硬失败，绝不静默通过。
package httpapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustReadSource(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败：%v", path, err)
	}
	return string(raw)
}

// funcBody 抽取「起始串到下一个顶层 }」之前的函数体近似（够守卫用）。
// 抹掉整行注释后再取，避免注释里的字样满足判据。
func funcBodyNoComments(t *testing.T, src, anchor string) string {
	t.Helper()
	lines := strings.Split(src, "\n")
	kept := make([]string, 0, len(lines))
	for _, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "//") {
			continue
		}
		kept = append(kept, ln)
	}
	code := strings.Join(kept, "\n")
	start := strings.Index(code, anchor)
	if start < 0 {
		t.Fatalf("源码里找不到锚点 %q（改名请同步本守卫）", anchor)
	}
	rest := code[start:]
	end := strings.Index(rest, "\n}")
	if end < 0 {
		t.Fatalf("锚点 %q 之后找不到函数结尾，判据可能失效", anchor)
	}
	return rest[:end]
}

// TestBotReplicationFullyWired 断言机器人回复的广播从装配到落库全链路接通。
func TestBotReplicationFullyWired(t *testing.T) {
	// ── ① main.go 装配：Replicate 必须接到 app.ReplicateMessage ──
	mainSrc := mustReadSource(t, filepath.Join("..", "..", "cmd", "dangerous-server", "main.go"))
	replicateLine := ""
	for _, ln := range strings.Split(mainSrc, "\n") {
		if strings.Contains(ln, "Replicate:") {
			replicateLine = strings.TrimSpace(ln)
			break
		}
	}
	if replicateLine == "" {
		t.Fatalf("main.go 找不到 Replicate 装配行：机器人回复没接广播，换节点必然看不到")
	}
	if !strings.Contains(replicateLine, "app.ReplicateMessage") {
		t.Fatalf("Replicate 装配成了 %q，期望 app.ReplicateMessage。"+
			"接到空实现 / 假实现会让 bot 侧测试全绿而线上照样丢回复", replicateLine)
	}

	// ── ② ReplicateMessage 必须真的查邻居并入 outbox ──
	fedSrc := mustReadSource(t, "federation_msg.go")
	repBody := funcBodyNoComments(t, fedSrc, "func (app *App) ReplicateMessage(")
	for _, needed := range []string{"allPeerNodes(", "enqueueFederationMessage("} {
		if !strings.Contains(repBody, needed) {
			t.Errorf("ReplicateMessage 函数体里找不到 %s：装配看似接上，实际没入 outbox", needed)
		}
	}

	// ── ③ sendAnswer 必须在落库成功后调 s.replicate ──
	botSrc := mustReadSource(t, filepath.Join("..", "bot", "service.go"))
	sendBody := funcBodyNoComments(t, botSrc, "func (s *Service) sendAnswer(")
	createAt := strings.Index(sendBody, "CreateMessage(")
	replAt := strings.Index(sendBody, "s.replicate(")
	if createAt < 0 {
		t.Fatalf("sendAnswer 里找不到 CreateMessage：落库锚点失效，本守卫必须硬失败")
	}
	if replAt < 0 {
		t.Fatalf("sendAnswer 里找不到 s.replicate(：回复不会广播")
	}
	if replAt < createAt {
		t.Fatalf("s.replicate( 出现在 CreateMessage( 之前：会在落库前广播一个还不存在的 messageID")
	}
}
