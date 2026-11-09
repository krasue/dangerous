package httpapi

import (
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/store"
)

// 备案号的归一化与校验（v0.21.0）。
//
// 为什么这几条值得钉进测试：这两串东西是全站唯一「管理员输入的字符串直接上屏、
// 且渲染给未登录访客」的内容。React 会转义，XSS 打不进来，但格式校验是最后一道
// 闸门 —— 一旦这里放松，出错的表现不是报错，而是登录页底部出现一行看不懂的乱码。
func TestNormalizeFilingText(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		icp     bool
		want    string
		wantErr string
	}{
		{"ICP 正常", "沪ICP备12345678号-1", true, "沪ICP备12345678号-1", ""},
		{"ICP 小写也认", "沪icp备12345678号-1", true, "沪icp备12345678号-1", ""},
		{"ICP 缺关键字应拒", "沪备12345678号", true, "", "invalid_filing"},
		{"ICP 首尾空白被剪", "  沪ICP备12345678号-1  ", true, "沪ICP备12345678号-1", ""},
		{"ICP 中间换行折叠成单空格", "沪ICP备\n12345678号-1", true, "沪ICP备 12345678号-1", ""},
		{"ICP 连续空白只留一个", "沪ICP备 \t\n 12345678号-1", true, "沪ICP备 12345678号-1", ""},
		{"留空是合法的（等于清除）", "   ", true, "", ""},
		{"尖括号应拒", "沪ICP备12345678号<script>", true, "", "invalid_filing"},
		{"反尖括号单独也应拒", "沪ICP备>1号", true, "", "invalid_filing"},
		{"控制字符应拒", "沪ICP备\x0112345678号", true, "", "invalid_filing"},
		{"超长应拒", "沪ICP备" + strings.Repeat("9", 60) + "号", true, "", "invalid_filing"},
		{"公安正常", "沪公网安备 31011502001234号", false, "沪公网安备 31011502001234号", ""},
		{"公安缺关键字应拒", "沪备31011502001234号", false, "", "invalid_filing"},
		{"公安留空合法", "", false, "", ""},
	}

	for _, c := range cases {
		got, code, msg := normalizeFilingText(c.raw, c.icp)
		if code != c.wantErr {
			t.Fatalf("%s: 错误码 = %q（%s），期望 %q", c.name, code, msg, c.wantErr)
		}
		if code == "" && got != c.want {
			t.Fatalf("%s: 归一化结果 = %q，期望 %q", c.name, got, c.want)
		}
		if code != "" && msg == "" {
			t.Fatalf("%s: 拒了但没给文案，前端只能显示「HTTP 400」", c.name)
		}
	}
}

// 公安备案号里的纯数字段决定查询链接能不能直达本条目。
// 抓宽一点是刻意的：各地编号位数不统一，抓错顶多查不到，抓不到就是整条链接废掉。
func TestPoliceCodeExtraction(t *testing.T) {
	cases := map[string]string{
		"沪公网安备 31011502001234号":   "31011502001234",
		"京公网安备11010502030123号":    "11010502030123",
		"沪公网安备第1234567890123456号": "1234567890123456",
		"沪公网安备 123号":              "", // 位数不够，宁可不出链接
	}
	for raw, want := range cases {
		if got := policeCodeRe.FindString(raw); got != want {
			t.Fatalf("%q 抽出的数字段 = %q，期望 %q", raw, got, want)
		}
	}
}

// 视图层的契约：有备案号才给链接，没号码就不给死链。
// 前端靠 icp_url / police_url 是否为空决定渲染成 <a> 还是 <span>。
func TestSiteFilingViewLinks(t *testing.T) {
	empty := siteFilingView(store.SiteFiling{})
	if empty["icp_url"] != "" || empty["police_url"] != "" {
		t.Fatalf("两项都没配时不该给链接：%v", empty)
	}

	withCode := siteFilingView(store.SiteFiling{ICPText: "沪ICP备1号", PoliceText: "沪公网安备 31011502001234号", PoliceCode: "31011502001234"})
	if withCode["icp_url"] != icpQueryURL {
		t.Fatalf("ICP 链接 = %v，期望 %s", withCode["icp_url"], icpQueryURL)
	}
	if withCode["police_url"] != policeQueryURL+"31011502001234" {
		t.Fatalf("公安链接 = %v，期望带 code 的查询页", withCode["police_url"])
	}

	// 有备案号但没抽出数字：退回平台首页，而不是拼一个 code= 为空的死链。
	noCode := siteFilingView(store.SiteFiling{PoliceText: "沪公网安备 123号"})
	if noCode["police_url"] != policeHomeURL {
		t.Fatalf("抽不出号码时应退回首页，实际 = %v", noCode["police_url"])
	}
}
