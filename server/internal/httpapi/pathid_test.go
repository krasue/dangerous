package httpapi

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 路径 id 必须按 64 位解析（v0.24.4）。
//
// 真实故障：双节点验收里「alice 在 n0 删除 bob」恒 404 not_found，
// 而库里 friendships 两行都是 active。原因是路径 id 走的是 parseQueryInt，
// 它有一条 `n > 1<<31 → 非法` 的守卫；联邦之后远端 id 的形态是
// `(node_id << 43) | seq`，最小的也有 8.8e12，全被判非法。
//
// 这个坑无库单测、单节点手测都碰不到 —— 只有真的有两台机器才会出现，
// 所以把「路径 id 不许用 parseQueryInt」钉成静态契约。
func TestPathIDsUseInt64(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("读包目录失败：%v", err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("读 %s 失败：%v", name, err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			if !strings.Contains(line, "parseQueryInt(r.PathValue(") {
				continue
			}
			// slot 是机器人配置槽位（0..2），不是实体 id，允许。
			if strings.Contains(line, `r.PathValue("slot")`) {
				continue
			}
			t.Errorf("%s:%d 路径 id 用了 parseQueryInt（>1<<31 会被判非法，跨节点 id 一律 8.8e12 起）：\n\t%s",
				name, i+1, strings.TrimSpace(line))
		}
	}
}

func TestParsePathID(t *testing.T) {
	cases := []struct {
		raw   string
		want  int64
		valid bool
		why   string
	}{
		{"8796093022233", 8796093022233, true, "n1 的账号 id（node<<43|seq），正是被旧实现判死的那个"},
		{"8796093022208", 8796093022208, true, "n1 号段起点，seq=0"},
		{"1", 1, true, "本节点小 id 照旧"},
		{"9223372036854775807", 9223372036854775807, true, "int64 上限"},
		{"9223372036854775808", 0, false, "超出 int64，必须拒"},
		{"0", 0, false, "0 不是合法实体 id"},
		{"-1", 0, false, "负数不是合法实体 id"},
		{"", 0, false, "空串"},
		{"abc", 0, false, "非数字"},
		{"12abc", 0, false, "半数字"},
		{" 12", 0, false, "带空格"},
	}
	for _, c := range cases {
		got, ok := parsePathID(c.raw)
		if ok != c.valid || got != c.want {
			t.Errorf("parsePathID(%q) = (%d,%v)，期望 (%d,%v)：%s",
				c.raw, got, ok, c.want, c.valid, c.why)
		}
	}
}

// 守卫本身要能跑起来（避免上面那条测试因为包目录读不到而静默通过）。
func TestPathIDsGuardSeesSource(t *testing.T) {
	found := 0
	_ = filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, _ := os.ReadFile(path)
		if strings.Contains(string(b), "func pathID(") {
			found++
		}
		return nil
	})
	if found == 0 {
		t.Fatal("没在包目录里找到 func pathID，静态守卫等于没生效")
	}
}
