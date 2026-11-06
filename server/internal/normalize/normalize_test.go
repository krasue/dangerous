package normalize

import "testing"

func TestUsernameNormalize(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"Alice", "alice"},       // 大小写折叠
		{"Ａｌｉｃｅ", "alice"},       // 全角 → NFKC
		{"al\u200bice", "alice"}, // 零宽字符
		{"a l-i_c.e", "alice"},   // 分隔符剥离
		{"张三", "张三"},             // 中文保留
		{"张 三", "张三"},            // 中文间空格
		{"", ""},
	}
	for _, c := range cases {
		if got := Username(c.in); got != c.want {
			t.Errorf("Username(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestUsernameIdempotent(t *testing.T) {
	in := "Ａｌｉ\u200Bcｅ-._x"
	once := Username(in)
	if got := Username(once); got != once {
		t.Errorf("normalize not idempotent: %q -> %q -> %q", in, once, got)
	}
}
