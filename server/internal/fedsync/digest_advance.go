// 目录摘要的「该不该全量重拉」判据（v0.38.5）。
//
// ── 这一层要解决的问题 ──
//
// 三处目录（账号、文章、群）的同步都是「增量游标 + 一行摘要」，摘要格式
// 历来是 `<条数><分隔符><最大序号>`（formatDirectoryDigest 是 `n:seq`，
// 文章目录是 `n-seq`）。消费端原先写的是 `p.Digest != st.Digest` ——
// 只要摘要有一丝变化就判定漂移、退回全量重拉。
//
// 但摘要里含 max(fed_seq)，而 fed_seq 在**每次写行**时都会涨：有人改了昵称、
// 有人发了篇文章、有人进了群……于是活跃网络里几乎每一轮对账都是全量。
// 日志长这样（v0.35.3 在朋友圈上抓到的同一类）：
//
//	摘要漂移，转为全量重拉以对账  want_digest=...  have_digest=...
//
// 全量重拉不是错的数据，只是白花的力气：几百个账号 × 每分钟一轮。
//
// ── 判据 ──
//
// 「条数变少」= 有行被硬删，这是增量游标永远看不到的，必须全量对账。
// 「条数不变但最大序号变大」= 有行被就地改号（删一行 + 加一行，条数恰好抵消），
// 增量的 declared 集合可能仍然缺人，同样要全量。
// 其余一律不信：特别是「条数变多」（新增行），增量游标本来就负责这件事。
//
// 解析不出来（空串、格式不认识、跨版本两种格式并存）→ 返回 false：
// 宁可漏一次对账，也不要每轮全量重拉。
//
// 🔴 摘要的**生成**函数一个字都不许改：它被写进 federation_peers.*_digest
// 存盘、跨版本跨机器比较。改格式会让所有老节点的已存指纹永远对不上，
// 表现成「每次同步都判定漂移」，而且没人看得出原因。所以这一层只加解析。
package fedsync

import (
	"strconv"
	"strings"
)

// countAndSeq 是从摘要字符串里解析出来的两个数。
type countAndSeq struct {
	// Count 是该目录的行数。
	Count int64
	// MaxSeq 是该目录的最大事件序号。
	MaxSeq int64
}

// digestNeedsFullResync 判断对端这一轮的摘要是否意味着「本地可能漏了行」。
//
// before 是本机存的上一轮摘要（federation_peers.*_digest），now 是对端刚声明的。
// before 为空表示首次同步 / 上次被跳过 —— 那种情况由调用方的 `st.Digest != ""`
// 语义处理，这里也返回 false，保持「首次不判漂移」的既有行为。
func digestNeedsFullResync(before, now string) bool {
	if strings.TrimSpace(before) == "" {
		return false
	}
	b, okBefore := parseCountSeqDigest(before)
	n, okNow := parseCountSeqDigest(now)
	if !okBefore || !okNow {
		return false
	}
	if n.Count < b.Count {
		return true
	}
	if n.Count == b.Count && n.MaxSeq > b.MaxSeq {
		return true
	}
	return false
}

// parseCountSeqDigest 解析 `<条数><分隔符><最大序号>`。
//
// 两种分隔符都要认，而且必须都认：
//   - 账号目录 / 群目录用 ":"（store.formatDirectoryDigest，被单测钉死）；
//   - 文章目录用 "-"（store.ArticleDirectoryDigest）。
//
// 两种格式同时存在是历史事实，谁来统一都是「改格式让老节点判漂移」，
// 所以解析端兼容两种、生成端一个不动。
func parseCountSeqDigest(s string) (countAndSeq, bool) {
	var out countAndSeq
	s = strings.TrimSpace(s)
	if s == "" {
		return out, false
	}
	var sep string
	if strings.Contains(s, ":") {
		sep = ":"
	} else if strings.Contains(s, "-") {
		sep = "-"
	} else {
		return out, false
	}
	parts := strings.Split(s, sep)
	// 只认「恰好两段」：三段的字符串是别的表的摘要（例如朋友圈的
	// `动态数-评论数-点赞数`），解析成两段会得到一个毫无意义的结果。
	if len(parts) != 2 {
		return out, false
	}
	count, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil {
		return out, false
	}
	maxSeq, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	if err != nil {
		return out, false
	}
	if count < 0 || maxSeq < 0 {
		return out, false
	}
	out.Count = count
	out.MaxSeq = maxSeq
	return out, true
}
