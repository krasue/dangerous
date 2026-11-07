package httpapi

import "testing"

// blob_id 形状校验。
//
// 这条测试的来历值得写下来：旧实现把 `blob_` 前缀也拿去做字符集校验，
// 而 'l' / 'o' 不在 a-f 里，于是每个真实 blob_id 都被拒 → 图片永远 404。
// 单测固定住「真实 id 必须通过」，避免再被"顺手加固"改坏。
func TestValidBlobID(t *testing.T) {
	valid := []string{
		"blob_01a1b6937a8791fe6d3b07d01722", // 线上真实格式：blob_ + 28 hex
		"blob_0123456789abcdef",
		"blob_0",
	}
	for _, s := range valid {
		if !validBlobID(s) {
			t.Errorf("%q 应为合法 blob_id", s)
		}
	}

	invalid := []string{
		"",
		"blob_",
		"blob_0123456789ABCDEF", // 大写
		"blob_0123456789xyz",    // 非 hex
		"blob_../etc/passwd",
		"img_0123456789abcdef", // 前缀不对
		"blob_" + string(make([]byte, 70)),
	}
	for _, s := range invalid {
		if validBlobID(s) {
			t.Errorf("%q 应被判为非法", s)
		}
	}
}
