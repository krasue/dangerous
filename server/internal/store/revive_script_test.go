package store

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// 「复活」这件事现在有两处实现：store.ReviveBlobFetches（Go 路径）和
// deploy/revive-blob-fetch.sh（运维路径，psql）。运维路径必须存在 ——
// 只有 Go 方法的话，现场要么写个临时程序，要么手敲 SQL，而手敲一定会漏列。
//
// 但两处实现意味着「改一处忘另一处」的风险，而这个风险的后果特别隐蔽：
// 只清 fetch_gave_up_at 而留着 fetch_first_failed_at，下一轮失败会立刻
// 看到「首次失败在 8 天前」→ 当场再判死；运维看到的现象是「复活没生效」，
// 而库里每一列都有值。0034 的 dead_at / done_at 是同一个坑。
//
// 所以这里不写死那四个列名，而是**动态比对两边的 SET 列集合**：
// 将来谁给 store 加了第五列、忘了改脚本，这条用例会自动红。
func TestReviveScriptSettlesSameColumnsAsStore(t *testing.T) {
	const scriptPath = "../../../deploy/revive-blob-fetch.sh"
	script, err := os.ReadFile(scriptPath)
	if err != nil {
		// 裁剪过的检出（只有 server/ 没有 deploy/）不算错，跳过并说清楚。
		t.Skipf("读不到 %s，这份检出没有 deploy/：%v", scriptPath, err)
	}

	src, err := os.ReadFile("media_meta.go")
	if err != nil {
		t.Fatalf("读 media_meta.go 失败：%v", err)
	}
	idx := strings.Index(string(src), "func (s *Store) ReviveBlobFetches")
	if idx < 0 {
		t.Fatalf("media_meta.go 里找不到 ReviveBlobFetches —— 它被改名或删了，" +
			"而这个脚本与它必须同步")
	}
	// 取函数体一段就够（SQL 在函数开头），不要扫整个文件：文件里还有
	// NoteBlobFetchFailure 和 MarkBlobFetchGaveUp 的 SET 段，会混进来。
	body := string(src)[idx:]
	if len(body) > 2500 {
		body = body[:2500]
	}

	wantStore := setColumnsOf(body)

	// 脚本侧必须先**定位到那句 UPDATE** 再提取，不能直接对整个文件跑正则：
	// 文件开头有 `set -uo pipefail`（小写 set，正则不区分大小写时会命中），
	// 参数解析段还有 `--dsn=*` / `--max=*` —— 第一次跑这条用例，抓出来的
	// 「列」是 [dsn max]，看起来像脚本写错了，其实是提取器锚错了。
	updIdx := strings.Index(string(script), "UPDATE image_blobs b")
	if updIdx < 0 {
		t.Fatalf("🔴 %s 里找不到 `UPDATE image_blobs b` —— 复活语句被改了形状，"+
			"这条守卫的锚点失效了（不是脚本功能坏了，但守卫确实瞎了）", scriptPath)
	}
	wantScript := setColumnsOf(string(script)[updIdx:])
	if len(wantStore) == 0 {
		t.Fatalf("没能从 ReviveBlobFetches 里解析出 SET 列（正则失效了，不是脚本的问题）")
	}
	if len(wantScript) == 0 {
		t.Fatalf("没能从 %s 里解析出 SET 列（正则失效了，不是 store 的问题）", scriptPath)
	}

	if strings.Join(wantStore, ",") != strings.Join(wantScript, ",") {
		t.Fatalf("🔴 两处「复活」清的列不一致：\n"+
			"  store.ReviveBlobFetches: %v\n"+
			"  脚本 %s: %v\n"+
			"只清一部分的后果是「复活看起来没生效」——下一轮失败立刻按旧的 "+
			"fetch_first_failed_at 再判死，而库里每一列都有值。",
			wantStore, scriptPath, wantScript)
	}

	// 默认必须是 dry-run。运维在服务器上敲命令时，最怕的是「查一下」这个动作
	// 顺手改了数据 —— 尤其是这个动作会把坏图重新塞回队头。
	if !strings.Contains(string(script), "APPLY=0") {
		t.Fatalf("🔴 脚本里没有 APPLY=0 —— 「默认不改数据」是它存在的理由之一")
	}
	if !strings.Contains(string(script), "--apply") {
		t.Fatalf("🔴 找不到 --apply 开关")
	}

	// 跳过过期 / 已清理的行：复活它们只会让候选谓词再排除一次，纯日志噪音。
	// 断言的是**判据还在**，不是文案。
	body2 := string(script)
	for _, want := range []string{"expires_at <= now()", "purged_at IS NOT NULL", "'revivable'"} {
		if !strings.Contains(body2, want) {
			t.Fatalf("🔴 脚本里找不到 %q —— 「哪些行值得复活」的判据被改掉了："+
				"过期行复活没有任何意义（7 天判死窗口总是先于 30 天 TTL，"+
				"能复活和还值得复活是同一个小窗口）", want)
		}
	}
}

// setColumnsOf 提取第一段 `SET ... WHERE` 里的列名，排序后返回。
//
// 用 `(\w+)\s*=` 抓「标识符后紧跟等号」，而不是按逗号切 —— 因为 SET 段
// 跨行、缩进不一，按逗号切会把换行和缩进带进列名。值里不会出现等号
// （这一段的取值只有 NULL / 0 / now()）。
func setColumnsOf(text string) []string {
	m := regexp.MustCompile(`(?is)\bSET\b(.*?)\bWHERE\b`).FindStringSubmatch(text)
	if m == nil {
		return nil
	}
	var out []string
	for _, c := range regexp.MustCompile(`([a-z_]+)\s*=`).FindAllStringSubmatch(m[1], -1) {
		out = append(out, c[1])
	}
	sort.Strings(out)
	return out
}
