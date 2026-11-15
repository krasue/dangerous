package httpapi

// 回源记账的**纯函数**判据（v0.57.0 / 0047）。
//
// 这里钉三件事，三件都能在不连库的情况下验：
//  1. classifyBlobFetchErr 的判据来自 S2SError.Retryable()，不是自己再列一遍状态码；
//  2. blobGiveUpDecision 的两条阈值（终态立刻 / 不可判 7 天）与边界；
//  3. 7 天必须**严格小于** 30 天 TTL —— 否则「放弃」发生时行已经被物理清掉，
//     复活没有东西可救。
//
// 真库那一段（记账真的写进四列、放弃的行真的退出候选谓词）在
// store/blob_fetch_accounting_pg_test.go 与 blob_fetch_gaveup_e2e_test.go 里。

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
)

// TestClassifyBlobFetchErr 判据只来自 Retryable()。
//
// 为什么这条重要：如果这里自己列一遍「404/400 = 终态，5xx/401 = 重试」，
// 全仓就有了两份「这个状态码值不值得再试」的定义（另一份在
// federation.S2SError.Retryable，outbox 也在用）。两份早晚会不一致，
// 而不一致的表现是「同一张图在这里判死、在那里重试」，没人查得出来。
func TestClassifyBlobFetchErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool // 期望 terminal
	}{
		{"404 源端明说没有", &federation.S2SError{Path: "/blobs/x", Status: 404, Body: `{"code":"not_found"}`}, true},
		{"400 对端说请求不合法", &federation.S2SError{Path: "/blobs/x", Status: 400}, true},
		{"409 冲突是终态", &federation.S2SError{Path: "/blobs/x", Status: 409}, true},
		{"401 验签失败可能自愈（时钟漂移）", &federation.S2SError{Path: "/blobs/x", Status: 401}, false},
		{"429 太快了", &federation.S2SError{Path: "/blobs/x", Status: 429}, false},
		{"500 对端自己坏了", &federation.S2SError{Path: "/blobs/x", Status: 500}, false},
		{"502 网关", &federation.S2SError{Path: "/blobs/x", Status: 502}, false},
		{"503 对端未就绪", &federation.S2SError{Path: "/blobs/x", Status: 503}, false},
		{"504 网关超时", &federation.S2SError{Path: "/blobs/x", Status: 504}, false},
		{"网络层失败（不是 S2SError）", errors.New("dial tcp: i/o timeout"), false},
		{"本地摘要拒收（不是 S2SError）", errors.New("回源摘要不符（stored_sha256）"), false},
		{"被包装的 404 仍要认出来", fmt.Errorf("拉取图片失败: %w", &federation.S2SError{Status: 404}), true},
	}
	for _, c := range cases {
		got, reason := classifyBlobFetchErr(c.err)
		if got != c.want {
			t.Fatalf("%s：classifyBlobFetchErr = %v（reason %q），期望 terminal=%v",
				c.name, got, reason, c.want)
		}
		if got && reason == "" {
			t.Fatalf("%s：判成终态却没说理由 —— 这条理由会进日志与 fetch_last_error，"+
				"空理由等于放弃一张图却不告诉任何人为什么", c.name)
		}
		if !got && reason != "" {
			t.Fatalf("%s：不是终态却给了理由 %q（不该给：只有放弃才需要理由）", c.name, reason)
		}
	}
}

// TestBlobGiveUpDecision 两条阈值与它们的边界。
func TestBlobGiveUpDecision(t *testing.T) {
	now := time.Date(2026, 11, 16, 6, 0, 0, 0, time.UTC)

	cases := []struct {
		name       string
		terminal   bool
		firstFail  time.Time
		wantDue    bool
		wantReason string // 只看是否为空，避免把文案钉死
	}{
		{"终态当场放弃（哪怕刚失败）", true, now.Add(-time.Second), true, "终态"},
		{"终态优先于时间（首次失败才一天）", true, now.Add(-24 * time.Hour), true, "终态"},
		{"不可判、刚失败", false, now, false, ""},
		{"不可判、差一秒到 7 天", false, now.Add(-blobGiveUpAfterUnreachable + time.Second), false, ""},
		// 边界必须**严格大于**：迁移头写的是 `now() - first_failed_at > 7 天`。
		// 写成 >= 的话，「第 7 天整」的那一轮会提前放弃，而运维手册上写的是「满 7 天」——
		// 一个边界字读错，现象是「明明还没到 7 天就不试了」。
		{"不可判、正好 7 天（不放弃）", false, now.Add(-blobGiveUpAfterUnreachable), false, ""},
		{"不可判、7 天零一秒", false, now.Add(-blobGiveUpAfterUnreachable - time.Second), true, "7 天"},
		{"首次失败时刻为零值", false, time.Time{}, false, ""},
	}
	for _, c := range cases {
		due, why := blobGiveUpDecision(c.terminal, c.firstFail, now)
		if due != c.wantDue {
			t.Fatalf("%s：blobGiveUpDecision = %v（%q），期望 %v", c.name, due, why, c.wantDue)
		}
		if due && !strings.Contains(why, c.wantReason) {
			t.Fatalf("%s：理由 %q 里没有 %q —— 运维要凭这句话判断该不该复活", c.name, why, c.wantReason)
		}
		if !due && why != "" {
			t.Fatalf("%s：不放弃却给了理由 %q", c.name, why)
		}
	}
}

// TestBlobGiveUpWindowFitsInsideTTL 7 天必须落在 30 天 TTL **之内**。
//
// 这条不是洁癖：放弃发生在 TTL 之后的话，行已经被 ExpiredBlobs 物理清掉，
// 那时 ReviveBlobFetches 扫不到任何东西 —— 「可撤销的放弃」变成一个说法。
// 同一个道理要求它**大于** 24 小时：n0 挂在 cpolar 单点后面，超过 24 小时的
// 断网是现实可能，按 24h 判死会造出一批永久缺失的图。
func TestBlobGiveUpWindowFitsInsideTTL(t *testing.T) {
	const imageTTL = 30 * 24 * time.Hour // 0004_im.sql：expires_at = now() + 30 天
	if blobGiveUpAfterUnreachable >= imageTTL {
		t.Fatalf("🔴 判死窗口 %s 不小于图片 TTL %s —— 放弃时行已经没了，复活无从谈起",
			blobGiveUpAfterUnreachable, imageTTL)
	}
	if blobGiveUpAfterUnreachable <= 24*time.Hour {
		t.Fatalf("🔴 判死窗口 %s 不大于 24 小时 —— n0 挂在 cpolar 单点后面，"+
			"一次一天以上的断网就会把一批图判死，而用户只看到「图片加载失败」",
			blobGiveUpAfterUnreachable)
	}
}

// TestBlobFetchAccountingHasNoStatusList 记账文件里不许再出现状态码清单。
//
// 与 TestClassifyBlobFetchErr 互补：那条证明「当下的判据等于 Retryable()」，
// 这条拦「以后有人在别处又抄一份」。判据只能有一个定义处 ——
// 这是本项目反复栽过的坑（接收端判「账号行在不在」、store 判「active + 未软删」）。
//
// ⚠️ 本用例读磁盘。变异必须**真改文件**：`go test -overlay` 只替换编译输入，
// 磁盘上一个字都不变，用它做变异会**假绿**（v0.56.0 的教训，见
// federation_blob_digest_test.go 里 TestDegradedWarnCallSiteIsTheHelper 的注释）。
func TestBlobFetchAccountingHasNoStatusList(t *testing.T) {
	src, err := os.ReadFile("blob_fetch_accounting.go")
	if err != nil {
		t.Fatalf("读不到 blob_fetch_accounting.go：%v", err)
	}
	if strings.Contains(string(src), "http.Status") {
		t.Fatalf("🔴 blob_fetch_accounting.go 里出现了 http.Status —— 判据必须只来自 " +
			"S2SError.Retryable()。第二份状态码清单会让「同一张图在这里判死、在那里重试」，" +
			"而两份清单不一致时没有任何一处会报错")
	}
}

// TestBlobFetchAccountingOnlyInReplicator 四个记账列只许 replicator 链路写。
//
// 迁移 0047 的 D 段把这条写成硬约束：懒拉路径（用户点开一张图）**不写**
// 记账。理由是「读的人不该改变被读对象的寿命」—— 一个人点了几次，就能让
// 一张图被判死，是荒谬的。这条用例把它变成可执行的检查，而不是注释里的承诺。
//
// 同时钉住三件「接线没断」：
//   - 判死入口 recordBlobFetchFailure 必须真的被 replicator 调用；
//   - ReviveBlobFetches **不许**出现在自动路径里 —— 自动复活等于把
//     「20 张坏图占满队头」这个事故重新装回去（复活 → 立刻再失败 → 再放弃，
//     每轮两条日志、一次请求，与 v0.55 的 1307 条同形）；
//   - 四个 store 写入函数必须都真的存在（不许有「定义了没人用」的假交付，
//     v0.55.0 的 resetFedBlobWarnForTest 就是这么过了一轮发布）。
func TestBlobFetchAccountingOnlyInReplicator(t *testing.T) {
	// 允许出现 store 记账调用的文件。加到第三个文件时，请先想清楚它是
	// 「后台补齐」还是「用户读」—— 后者要的答案永远是「不许写」。
	allowed := map[string]bool{"blob_fetch_accounting.go": true}
	// 这两个必须真的被调用：记账与判死是自动路径的一部分。
	storeCalls := []string{"NoteBlobFetchFailure", "MarkBlobFetchGaveUp"}
	seen := map[string]bool{}
	// 复活反过来：**包内一处都不许有**。它是人工动作（对端修好了 / 隧道恢复 /
	// KEK 对齐了），入口是 psql 或运维脚本。自动复活等于把「20 张坏图占满队头」
	// 这个事故装回去：复活 → 立刻再失败 → 再放弃，每轮一次请求两条日志，
	// 与 v0.55 的 1307 条同形。所以「零调用」在这里是正确状态，不是死代码。
	reviveInPackage := ""
	recordCaller := ""

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("读包目录失败：%v", err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, rerr := os.ReadFile(name)
		if rerr != nil {
			t.Fatalf("读 %s 失败：%v", name, rerr)
		}
		body := string(src)
		if name == "replicator.go" && strings.Contains(body, "recordBlobFetchFailure(") {
			recordCaller = name
		}
		// 🔴 也要拦**包装函数**的调用点，不能只拦 store 那四个。
		// 变异实验抓到的第一个洞就是这个：在 media.go 的懒拉失败分支里加一句
		// `app.recordBlobFetchFailure(...)`，「只能从 replicator 写」那条断言
		// 照样全绿 —— 因为我只检查了 store 函数的直接调用。绕一层包装就能过，
		// 等于守卫可以被一行代码绕过而不报错。
		if strings.Contains(body, "recordBlobFetchFailure(") &&
			name != "blob_fetch_accounting.go" && name != "replicator.go" {
			t.Fatalf("🔴 %s 调用了 recordBlobFetchFailure —— 懒拉路径（用户点开一张图）"+
				"不许写记账：一个人点几次就能把一张图判死，而「读」改变被读对象的寿命"+
				"是 0047 D 段明令禁止的", name)
		}
		// 按**调用写法**判（`.ReviveBlobFetches(`），不是按名字出现：
		// 注释里提到「复活入口是 store.ReviveBlobFetches」是说明，不是接线。
		if strings.Contains(body, ".ReviveBlobFetches(") {
			reviveInPackage = name
		}
		for _, call := range storeCalls {
			if !strings.Contains(body, "Store."+call) {
				continue
			}
			seen[call] = true
			if !allowed[name] {
				t.Fatalf("🔴 %s 在 %s 里被调用。四个记账列只许 replicator 链路写："+
					"懒拉路径写它，等于让「读」改变被读对象的寿命（0047 的 D 段）", call, name)
			}
		}
	}
	for _, call := range storeCalls {
		if !seen[call] {
			t.Fatalf("🔴 全包没有一处调用 %s —— 记账/判死是自动路径的一部分，"+
				"零调用说明它没接上，而那正是 v0.55.0 栽过的形状"+
				"（resetFedBlobWarnForTest 定义后零调用，于是「接线」从未被任何用例证明过）", call)
		}
	}
	if recordCaller == "" {
		t.Fatalf("🔴 replicator.go 没有调用 recordBlobFetchFailure —— 记账函数写好了、" +
			"循环里却没接上，症状与「回源一直失败」完全一样：库里的四列永远是空的")
	}
	if reviveInPackage != "" {
		t.Fatalf("🔴 %s 里出现了 ReviveBlobFetches —— 复活是人工动作，不许接进自动路径。"+
			"自动复活会把「20 张坏图占满队头」装回去：复活→立刻失败→再放弃，"+
			"每轮一次请求两条日志，与 v0.55 的 1307 条同形", reviveInPackage)
	}
}
