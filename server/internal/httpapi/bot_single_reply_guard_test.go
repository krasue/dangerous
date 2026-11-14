package httpapi

// 「一条消息只回一次」的结构级守卫（v0.49.0）。
//
// 背景：本版把机器人配置复制到了所有节点，于是**每个节点都有机器人副本**。
// 现在不会双回复，只是因为 `app.Bot.Enqueue` 在全仓只有一个调用点 ——
// 本地发送路径（messages.go）。联邦消息入库（federation_msg.go）不触发。
//
// 这是一条**隐式约定**：没有任何东西阻止别人在入库处顺手加一行 Enqueue。
// 一旦加了，同一条消息会在「发生节点」和「收到副本的节点」各回一次 ——
// 而双回复在小流量下看起来只是「机器人话多」，不会有人报 bug，
// 只有对着聊天记录数条数才发现。所以在这里把它钉成显式断言。
//
// 两条断言的判据都必须能**在没有数据库的机器上跑**（本包其余测试也是这样），
// 且必须带自毁检查：解析不到东西时硬失败，绝不静默通过 ——
// 这类守卫的病一向是「文件改名 / 目录变了 → 扫到 0 个文件 → 全绿」。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// singleReplyStripComments 抹掉「整行以 // 开头」的注释（不改行尾）。
//
// 为什么必须抹：messages.go 里有一行注释写着
// `// 与机器人旁路（app.Bot.Enqueue 收到的是 textToSeal）保持一致：`，
// 不抹的话「恰好一次」会被数成两次，守卫立刻变成假红；
// 而放宽成「至少一次」又会漏掉真正的第二次调用。
// 只抹整行、不处理行尾，与 internal/bot/patch_wiring_test.go 同款理由：
// 行尾剥离需要识别字符串字面量里的 //，为测试引一套半吊子词法不划算。
func singleReplyStripComments(src string) string {
	lines := strings.Split(src, "\n")
	kept := make([]string, 0, len(lines))
	for _, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "//") {
			continue
		}
		kept = append(kept, ln)
	}
	return strings.Join(kept, "\n")
}

// countBotEnqueue 统计一个文件里（抹掉整行注释后）`Bot.Enqueue(` 的出现次数。
func countBotEnqueue(t *testing.T, name string) int {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("读取 %s 失败：%v", name, err)
	}
	return strings.Count(singleReplyStripComments(string(raw)), "Bot.Enqueue(")
}

// TestBotReplyHasSingleEntryPoint 全包只允许一个 Enqueue 调用点，且必须在本地发送路径。
//
// 为什么是「恰好 1 次」而不是「至少 1 次」：多出来的每一次都意味着某条路径也会
// 触发回复。本版每个节点都有机器人副本，联邦入库一旦触发，同一句话会被回两次。
//
// 🔴 只扫**非测试**文件：bot_test.go 里有 `strings.Index(src, "app.Bot.Enqueue(")`，
// 那是测试自己在读源码。扫到测试文件会数出 2 次，让守卫永远红（然后被人删掉）。
func TestBotReplyHasSingleEntryPoint(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("Glob 失败：%v", err)
	}
	if len(files) == 0 {
		// 自毁：工作目录不对（比如有人在别的目录跑测试）时，下面的循环会空转通过。
		t.Fatalf("在 %s 下一个 .go 都没找到：本测试必须在 internal/httpapi 目录里跑", mustGetwd(t))
	}

	scanned := 0
	byFile := make(map[string]int)
	total := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		scanned++
		if n := countBotEnqueue(t, f); n > 0 {
			byFile[f] = n
			total += n
		}
	}
	if scanned == 0 {
		t.Fatalf("一个非测试 .go 都没扫到：断言会空转，守卫已经失效")
	}

	if total != 1 {
		t.Fatalf("🔴 Bot.Enqueue 出现 %d 次（%v），期望恰好 1 次。"+
			"多出来的调用点会让同一条消息在多个节点各回一次 —— "+
			"本版每个节点都有机器人副本，而双回复看起来只是「话多」，不会有人报 bug", total, byFile)
	}
	if byFile["messages.go"] != 1 {
		t.Fatalf("🔴 唯一的 Enqueue 调用点不在 messages.go（实际分布 %v）："+
			"触发必须发生在**消息发生的节点**的本地发送路径上", byFile)
	}
	// 自毁：messages.go 读得到、但里面根本没有 Enqueue —— 说明判据锚点已失效
	// （函数被改名 / 旁路被挪走）。此时「恰好 1 次」是靠别处凑出来的，不能算绿。
	if countBotEnqueue(t, "messages.go") != 1 {
		t.Fatalf("messages.go 里找不到 Bot.Enqueue(：判据锚点失效，本守卫必须硬失败而不是静默通过")
	}
}

// TestFederationIngestDoesNotTriggerBotReply 联邦入库不许触发机器人。
//
// 联邦入库是「复制别人已经发生的事」：那条消息的触发已经在**消息发生的节点**
// 做过了。入库处再 Enqueue 一次，同一句话就会被两个节点各回一次 ——
// 而且两个节点都会把自己那条回复再广播一遍，双方看到两条回复、两条回复又各自
// 成为新消息（Enqueue 入口的 SenderKind=="bot" 硬过滤挡住的是死循环，不是重复回复）。
//
// 🔴 判据只认 `Bot.Enqueue(` / `app.Bot`，不能写成「不许出现 .Enqueue(」：
// 这份文件里本来就有 `app.Push.Enqueue`（离线推送）和 `app.Store.EnqueueOutbox`
// （联邦出站队列）。它们和机器人回复无关，宽泛的判据会立刻假红 ——
// 而假红的守卫最后都会被人删掉。
func TestFederationIngestDoesNotTriggerBotReply(t *testing.T) {
	const name = "federation_msg.go"
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("读取 %s 失败：%v", name, err)
	}
	code := singleReplyStripComments(string(raw))

	// 自毁：确认读到的确实是入库 handler 那份文件。文件被改名 / 内容被挪走时，
	// 下面两条「不含」会毫无意义地通过。
	if !strings.Contains(code, "func (app *App) handleFederationMessage(") {
		t.Fatalf("%s 里找不到 handleFederationMessage：文件被改名或挪走了，本断言已经失去意义", name)
	}

	// 判据必须精确到 Bot：这份文件里本来就有 `.Enqueue(` —— `app.Push.Enqueue`
	// （离线推送）与 `app.Store.EnqueueOutbox`（联邦出站队列）都是正当的入队，
	// 宽泛地禁 `.Enqueue(` 会立刻假红，然后被下一个人删掉。
	if strings.Contains(code, "Bot.Enqueue(") {
		t.Fatalf("🔴 %s 里出现了 Bot.Enqueue(：联邦入库只负责「复制别人已经发生的事」，"+
			"触发必须发生在消息发生的那台节点，否则同一句话会被两个节点各回一次", name)
	}
	if strings.Contains(code, "app.Bot") {
		t.Fatalf("🔴 %s 里出现了 app.Bot：入库路径不该持有机器人句柄 —— "+
			"这一行迟早会变成 Enqueue，把「一条消息只回一次」变成「每台节点各回一次」", name)
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		return "<unknown>"
	}
	return wd
}
