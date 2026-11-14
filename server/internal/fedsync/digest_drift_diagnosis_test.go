package fedsync

// 一条现场日志的**可证伪性**存档（v0.52.0 诊断，不改行为）。
//
// ── 现场 ──
// QA 在 n1 的 journal 里读到一条持续 WARN（每 2–3 分钟一次）：
//
//	msg=联邦：目录摘要漂移，转为全量重拉以对账 node=n0 cursor=1453 \
//	want_digest=18:1453 have_digest=2
//
// 团队最初的猜测是「两端 QA 残留账号不对称，清掉就好」。本文件把这个猜测
// 钉死在判据上验一遍 —— 结论是：**按现在这版判据，这组数字根本不该触发这条日志**。
// 所以「清账号」既不能证明原因，也不能保证它不再出现。
//
// ── 判据（见 digest_advance.go）──
//
//	digestNeedsFullResync(before=have, now=want):
//	  · want.Count <  have.Count          → true（行被硬删，增量游标看不见）
//	  · want.Count == have.Count 且 want.MaxSeq > have.MaxSeq → true（就地改号）
//	  · 其余（含条数变多、解析失败）      → false
//
// 把现场的数字代进去：have 的条数 2 → want 的条数 18 是**变多**，两个分支都不命中。
// 唯一能产生这条日志的形状是反过来（want 的条数比 have 小）。
//
// ── 因此有三条候选解释，且都不是「清账号」──
//  1. 那台机器上跑的二进制不是这一版判据。旧判据是 `p.Digest != st.Digest`，
//     只要摘要字符串不等就 fire —— 条数变多当然也不等，于是每轮都报。
//     （`/healthz` 的 version 来自构建期/环境变量，不能当「跑的是这份代码」的证据。）
//  2. `federation_peers.digest` 里存的值不是 `formatDirectoryDigest` 产的。
//     该函数从 v0.23.0 起就是 `条数:最大序号`，一个字没改过；一个没有冒号的
//     值（现场看起来就是 "2"）不可能是它写的 —— 要么被手工改过库，
//     要么写过它的进程不认这个格式。任何版本的解析都会判它「格式损坏 → false」。
//  3. 读日志时的转录/截断把某一段丢了（比如 have 实际是 `2:1453`，
//     那就更不可能 fire —— 见下面第 2 条断言）。
//
// 定点排查只需要一条只读 SQL（不要把「清掉账号」当验证）：
//
//	SELECT node_id, cursor, digest, length(digest) AS digest_len,
//	       last_sync_at, last_error, fail_count
//	  FROM federation_peers ORDER BY node_id;
//
// 如果 digest 里没有 ':'，解释 2 成立；如果有 ':' 且条数是「比 want 小」，
// 那这条日志是合理的（行被硬删过），把那一轮的节点数对一遍即可；
// 两种都不是，就是解释 1 —— 去核那台机器上的二进制。

import "testing"

func TestJournalDigestDriftLineCannotComeFromThisPredicate(t *testing.T) {
	// 1) 现场原样的两个值：条数从 2 涨到 18，不该判漂移。
	//    这里的 have 用 "2:1453" 而不是裸 "2"：**故意给最宽松的一种解释**，
	//    即假设末尾那段只是被日志截断。就算这样，结论也不变。
	if digestNeedsFullResync("2:1453", "18:1453") {
		t.Fatal("🔴 条数变多被判成漂移：增量游标本来就负责新增，每轮全量重拉的代价是" +
			"几百个账号 × 每分钟一轮，而现场正是「每 2–3 分钟一次」")
	}
	// 2) 裸数字：任何版本都解析不出 (条数, 序号)，判据必须返回 false。
	//    它要是 fire 了，说明跑的不是这份代码。
	if digestNeedsFullResync("2", "18:1453") {
		t.Fatal("🔴 无法解析的摘要被判成漂移：这条日志不可能由 digest_advance.go 产生")
	}
	// 3) 唯一能产生这条日志的形状：**对端的条数变少**（有人被硬删）。
	//    也就是说，现场那条日志的 want 数字应当比 have 小。
	if !digestNeedsFullResync("18:1453", "2:1453") {
		t.Fatal("条数变少没被判成漂移：幽灵账号会永远留在本地（真 bug）")
	}
}
