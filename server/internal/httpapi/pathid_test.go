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

// 查询参数里的实体 id 也必须用 64 位解析（v0.26.0）。
//
// 🔴 这是 v0.24.4 的**同一个错误换了入口**：那次修了路径里的 id，把 query 漏了。
// 症状：在 n1（node_id=1）上打开任何私聊，
//
//	GET /messages/history?conversation_type=direct&peer_id=8796093022233
//
// peer_id 被 parseQueryInt 判非法 → 0 → 400「缺少 peer_id」，会话历史一片空白，
// 而消息早已落库、正文也解得开。生产 n0 的 id 恰好很小，本地怎么测都是绿的，
// 只有双节点真跑才露头（P2 的第 13 项就是这么红的）。
//
// 放行名单只给「本来就不大」的参数：页号、每页条数、头像尺寸、机器人槽位。
// 它们取值有界（<= 几百），永远进不了 1<<31。
func TestQueryIDsUseInt64(t *testing.T) {
	// 允许继续用 parseQueryInt 的参数名（非实体 id）。
	allowed := []string{`"page"`, `"limit"`, `"size"`, `"slot"`}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("读包目录失败：%v", err)
	}
	bad := 0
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
			if !strings.Contains(line, "parseQueryInt(") {
				continue
			}
			if strings.Contains(line, "func parseQueryInt(") {
				continue
			}
			ok := false
			for _, a := range allowed {
				if strings.Contains(line, a) {
					ok = true
					break
				}
			}
			if ok {
				continue
			}
			bad++
			t.Errorf("%s:%d 查询参数用了 parseQueryInt（实体 id 跨节点一律 >1<<31，会被判成非法）：\n\t%s",
				name, i+1, strings.TrimSpace(line))
		}
	}
	if bad == 0 {
		// 反向确认扫描真的看到源码了：parseQueryInt 至少还应该在 limit/page 上出现。
		found := false
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			b, _ := os.ReadFile(e.Name())
			if strings.Contains(string(b), "func queryID(") {
				found = true
				break
			}
		}
		if !found {
			t.Fatal("没找到 func queryID，静态守卫等于没生效（扫描没读到源码？）")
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
