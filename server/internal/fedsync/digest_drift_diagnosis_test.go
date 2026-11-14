package fedsync

// 目录摘要判据的行为钉死（v0.52.0）。
//
// ── 这份文件的来历（一次被证伪的诊断，留着当前车之鉴）──
//
// n1 的 journal 里读到过一条持续 WARN：
//
//	msg=联邦：目录摘要漂移，转为全量重拉以对账 node=n0 cursor=1453 \
//	want_digest=18:1453 have_digest=2
//
// 我据此判「按现在这版判据，这组数字根本不该触发这条日志」，于是去查判据。
// **这个结论是错的**，错在读日志的方式：`cut -c1-220` 把 have 那段切掉了。
// 两端库里的真实值是 want_digest=`18:1453`、have_digest=`19:1616` ——
// **条数从 19 降到 18**，正命中「want.Count < have.Count」这一支。
// 也就是说这条日志是一次合理的一次性全量重拉（对端有人被硬删），不是抖动。
//
// 教训：拿日志里的**片段**去证明判据写错了，是在证明自己的截断。
// 判据本身没毛病，所以下面这三条断言留在这里守它的真值表。
//
// ── 判据（见 digest_advance.go）──
//
//	digestNeedsFullResync(before=have, now=want):
//	  · want.Count <  have.Count          → true（行被硬删，增量游标看不见）
//	  · want.Count == have.Count 且 want.MaxSeq > have.MaxSeq → true（就地改号）
//	  · 其余（含条数变多、解析失败）      → false
//
// 条数**变多**必须不 fire：新增行由增量游标负责，判成漂移就是每轮全量重拉
// （几百个账号 × 每分钟一轮），而那是这条判据唯一会造成实际伤害的写法。
// 条数**变少**必须 fire：不 fire 的话幽灵账号会永远留在本地。
//
// 定点排查只需要一条只读 SQL（别把「清掉账号」当验证）：
//
//	SELECT node_id, cursor, digest, length(digest) AS digest_len,
//	       last_sync_at, last_error, fail_count
//	  FROM federation_peers ORDER BY node_id;

import "testing"

func TestDigestNeedsFullResyncTruthTable(t *testing.T) {
	// 1) 真实的现场数字：19 条 → 18 条，对端有人被硬删，必须判漂移。
	//    这一条是本次诊断的结论本身，所以它排第一。
	if !digestNeedsFullResync("19:1616", "18:1453") {
		t.Fatal("🔴 条数变少没被判成漂移：被硬删的账号会永远留在本地（幽灵好友/幽灵用户）")
	}
	// 2) 条数变多：增量游标本来就负责新增，绝不许 fire。
	if digestNeedsFullResync("2:1453", "18:1453") {
		t.Fatal("🔴 条数变多被判成漂移：每轮全量重拉的代价是几百个账号 × 每分钟一轮")
	}
	// 3) 条数相同、最大序号变大（就地改号）：必须 fire。
	if !digestNeedsFullResync("18:1453", "18:1616") {
		t.Fatal("🔴 就地改号没被判成漂移：那批行的顺序号推进会被增量游标跳过")
	}
	// 4) 裸数字：解析不出 (条数, 序号) 一律 false —— 判据不吃「看起来像」的输入。
	if digestNeedsFullResync("2", "18:1453") {
		t.Fatal("🔴 无法解析的摘要被判成漂移：任何版本都不该 fire")
	}
}
