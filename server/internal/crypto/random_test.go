package crypto

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRandomStringCharsetAndLength(t *testing.T) {
	cases := []int{-5, 0, 1, 2, 3, 8, 20, 100}
	for _, n := range cases {
		s, err := RandomString(n)
		if err != nil {
			t.Fatalf("RandomString(%d): %v", n, err)
		}
		want := n
		if want < 2 {
			want = 2
		}
		if want > 8 {
			want = 8
		}
		if utf8.RuneCountInString(s) != want {
			t.Fatalf("RandomString(%d) 长度 = %d, want %d", n, len(s), want)
		}
		for _, c := range s {
			if !strings.ContainsRune(randomAlphabet, c) {
				t.Fatalf("非法字符 %q", c)
			}
		}
		// 明确剔除 0 O 1 l I 与标点 / 空格 / 中文 / 零宽。
		for _, bad := range []rune{'0', 'O', '1', 'l', 'I', ' ', '.', '中', '\u200B'} {
			if strings.ContainsRune(s, bad) {
				t.Fatalf("随机串含禁用字符 %q", bad)
			}
		}
	}
}

func TestRandomStringIndependentPerCall(t *testing.T) {
	seen := make(map[string]bool, 200)
	for i := 0; i < 200; i++ {
		s, err := RandomString(8)
		if err != nil {
			t.Fatal(err)
		}
		if seen[s] {
			t.Fatalf("第 %d 次生成重复串 %q", i, s)
		}
		seen[s] = true
	}
}

func TestNewMessageIDFormat(t *testing.T) {
	id, err := NewMessageID()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(id, "msg_") || len(id) != len("msg_")+12+16 {
		t.Fatalf("message_id 格式异常: %q (len=%d)", id, len(id))
	}
	other, _ := NewMessageID()
	if id == other {
		t.Fatal("两次 NewMessageID 相同")
	}
}

func TestNewBlobIDFormat(t *testing.T) {
	id, err := NewBlobID()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(id, "blob_") {
		t.Fatalf("blob_id 格式异常: %q", id)
	}
}

func TestRandomHex(t *testing.T) {
	s, err := RandomHex(8)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 16 {
		t.Fatalf("RandomHex(8) = %q", s)
	}
	if _, err := RandomHex(0); err == nil {
		t.Fatal("非正长度应报错")
	}
}
