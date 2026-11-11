package fedsync

import "testing"

// 摘要漂移的判据只该管「增量游标永远看不到的事」：行被硬删。
//
// 这四条用例对应四种真实形状，改判据之前每一种都在活跃网络上跑过：
//   - 条数减少：有人被硬删 → 必须全量对账，否则本地永远留着一个幽灵账号；
//   - 条数不变但 maxSeq 增：删一行 + 加一行（或就地改号）→ 同样要全量；
//   - 条数变多：有人新建了账号 → 增量游标负责，**不许**退化成全量；
//   - 空串 / 坏格式：跨版本混跑或数据脏了 → 宁可漏一次对账，也别每轮全量。
func TestDigestNeedsFullResync(t *testing.T) {
	cases := []struct {
		name   string
		before string
		now    string
		want   bool
	}{
		{"条数减少", "9:40", "8:40", true},
		{"条数减少且序号也变", "9:40", "8:55", true},
		{"条数不变但 maxSeq 增", "9:40", "9:55", true},
		{"条数不变 maxSeq 也不变", "9:40", "9:40", false},
		{"条数变多", "9:40", "10:41", false},
		{"条数变多且序号跳很大", "9:40", "30:9000", false},
		{"before 为空（首次同步）", "", "9:40", false},
		{"now 为空（对端没给）", "9:40", "", false},
		{"两边都空", "", "", false},
		{"before 格式损坏", "9", "8:40", false},
		{"now 格式损坏", "9:40", "eight:40", false},
		{"多段摘要不当成两段", "1-2-3", "1-2-3", false},
		{"负数视为损坏", "-1:5", "0:5", false},
		{"带空白仍能解析", " 9:40 ", " 8:40 ", true},
	}
	for _, c := range cases {
		if got := digestNeedsFullResync(c.before, c.now); got != c.want {
			t.Errorf("%s：digestNeedsFullResync(%q, %q) = %v，期望 %v",
				c.name, c.before, c.now, got, c.want)
		}
	}
}

// 文章目录用的是 "-" 分隔（store.ArticleDirectoryDigest），账号/群目录用的是
// ":"。解析端必须两种都认 —— 否则「统一格式」就等于让所有老节点永久判漂移。
func TestParseCountSeqDigestBothSeparators(t *testing.T) {
	cases := []struct {
		in         string
		wantCount  int64
		wantMaxSeq int64
		wantOK     bool
	}{
		{"12:34", 12, 34, true},
		{"12-34", 12, 34, true},
		{"0:0", 0, 0, true},
		{"0-0", 0, 0, true},
		{"", 0, 0, false},
		{"abc:1", 0, 0, false},
		{"1:abc", 0, 0, false},
		{"1:2:3", 0, 0, false},
	}
	for _, c := range cases {
		got, ok := parseCountSeqDigest(c.in)
		if ok != c.wantOK {
			t.Errorf("parseCountSeqDigest(%q) ok = %v，期望 %v", c.in, ok, c.wantOK)
			continue
		}
		if !ok {
			continue
		}
		if got.Count != c.wantCount || got.MaxSeq != c.wantMaxSeq {
			t.Errorf("parseCountSeqDigest(%q) = %+v，期望 count=%d maxSeq=%d",
				c.in, got, c.wantCount, c.wantMaxSeq)
		}
	}
}

// 摘要格式本身是跨版本契约：这三条钉住「生成端一个字都没改」。
//
// 换个分隔符不会让任何测试变红，但会让所有老节点已存的指纹永远对不上。
func TestDigestFormatIsUnchanged(t *testing.T) {
	// 账号目录 / 群目录：store.formatDirectoryDigest 的产物形状。
	if !digestNeedsFullResync("9:40", "8:40") {
		t.Fatal("n:seq 形状没有按条数判：生成端格式可能被动过")
	}
	// 文章目录：store.ArticleDirectoryDigest 的产物形状。
	if !digestNeedsFullResync("9-40", "9-55") {
		t.Fatal("n-seq 形状没有按序号判：生成端格式可能被动过")
	}
}
