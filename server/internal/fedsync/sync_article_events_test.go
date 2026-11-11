// 公众号互动（v0.38.0）的纯函数单测。
//
// 只测不连库的部分：摘要解析与「条数是否减少」的判据。
// 这两段是**对账的开关**，错了的表现是「每点一次赞，所有节点重拉一遍全部互动」
// （v0.35.2 在朋友圈上真跑撞出来的：日志里 `摘要漂移` 每分钟刷屏，紧跟 `pulled=13`）。
package fedsync

import "testing"

func TestParseArticleEventDigest(t *testing.T) {
	cases := []struct {
		in   string
		want [2]int
		ok   bool
	}{
		{"9-0", [2]int{9, 0}, true},
		{"0-0", [2]int{0, 0}, true},
		{"123-456", [2]int{123, 456}, true},
		// 三种坏输入都必须判 false：版本切换期两种格式并存时宁可漏一次对账，
		// 也不要每分钟全量重拉一次。
		{"", [2]int{}, false},
		{"9", [2]int{}, false},
		{"9-0-0", [2]int{}, false},
		{"a-b", [2]int{}, false},
	}
	for _, c := range cases {
		got, ok := parseArticleEventDigest(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("parseArticleEventDigest(%q) = %v,%v；期望 %v,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestArticleEventCountsDropped(t *testing.T) {
	cases := []struct {
		before, now string
		want        bool
	}{
		// 只在**条数变少**时对账（硬删除）：增量游标本来就负责「变多了」。
		{"9-0", "10-0", false},
		{"10-0", "10-1", false},
		{"10-1", "10-1", false},
		{"10-1", "9-1", true},
		{"10-1", "10-0", true},
		// 首次同步（before 为空）永远不对账：那时还没有可比对的基线。
		{"", "0-0", false},
		// 解析不出来按「没减少」处理。
		{"bad", "10-1", false},
		{"10-1", "bad", false},
	}
	for _, c := range cases {
		if got := articleEventCountsDropped(c.before, c.now); got != c.want {
			t.Errorf("articleEventCountsDropped(%q,%q) = %v；期望 %v", c.before, c.now, got, c.want)
		}
	}
}
