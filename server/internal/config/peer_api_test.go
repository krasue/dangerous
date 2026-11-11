// 节点互联覆盖表（v0.38.3）的解析与校验。
//
// 为什么这些用例值得单独钉：覆盖表写错时进程**照常启动**、其它一切都绿，
// 症状只是「这台机器同步某个节点特别慢」或「一直连不上」。日志里是连接失败，
// 看起来像对端挂了。所以这里要求：能解析的必须精确解析，不能解析的必须报错
// 到起不来的程度。
package config

import (
	"strings"
	"testing"
)

func TestParsePeerAPI(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want map[int16]string
	}{
		{"空串", "", map[int16]string{}},
		{"单条带 n 前缀", "n0=http://127.0.0.1:18080", map[int16]string{0: "http://127.0.0.1:18080"}},
		// 运维写 systemd Environment 时常常漏掉 n。两种都认，否则一台机器上线后
		// 静默退回公网隧道，谁也不知道覆盖表没生效。
		{"单条不带 n 前缀", "0=http://127.0.0.1:18080", map[int16]string{0: "http://127.0.0.1:18080"}},
		{"多条含空白", " n1 = https://a.example/ , n2=http://b.example ",
			map[int16]string{1: "https://a.example", 2: "http://b.example"}},
		// 末尾斜杠必须去掉：拼路径时会出现 //api/v1/...，nginx 会把 // 当成
		// 一个不同的 location，表现为 404 —— 而 404 会被出站队列判成永久失败。
		{"去尾部斜杠", "n0=http://127.0.0.1:18080///", map[int16]string{0: "http://127.0.0.1:18080"}},
	}
	for _, c := range cases {
		got, err := parsePeerAPI(c.raw)
		if err != nil {
			t.Fatalf("%s：意外报错 %v", c.name, err)
		}
		if len(got) != len(c.want) {
			t.Fatalf("%s：条数 %d != %d（%v）", c.name, len(got), len(c.want), got)
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%s：n%d = %q，期望 %q", c.name, k, got[k], v)
			}
		}
	}
}

func TestParsePeerAPIRejects(t *testing.T) {
	for _, raw := range []string{
		"n0",                     // 没有 =
		"n1=ftp://x.example",     // 协议不对
		"n1024=http://x.example", // 超出节点号范围
		"nabc=http://x.example",  // 节点号不是数字
		"n0=127.0.0.1:18080",     // 少了协议头
	} {
		if _, err := parsePeerAPI(raw); err == nil {
			t.Errorf("%q 应该被拒绝，却解析成功了", raw)
		}
	}
}

// TestValidatePeerAPISelfRejected 把自己写进覆盖表必须启动失败。
//
// 自覆盖在语义上是空的（本机从不通过清单地址调自己），能写进去只说明
// 节点号配错了 —— 比如两台机器都用了 DANGEROUS_NODE_ID=0。这种错误如果
// 被静默容忍，表现是两台机器互相把对方当成「我自己」，数据全乱。
func TestValidatePeerAPISelfRejected(t *testing.T) {
	c := Config{Realm: "main", RealmMode: "owner", NodeID: 1,
		PeerAPIRaw: "n1=http://127.0.0.1:18080"}
	err := c.ValidateFederation()
	if err == nil || !strings.Contains(err.Error(), "本节点") {
		t.Fatalf("自覆盖应当被拒绝，实际 err=%v", err)
	}

	c.PeerAPIRaw = "n0=http://127.0.0.1:18080"
	if err := c.ValidateFederation(); err != nil {
		t.Fatalf("合法的覆盖表不该被拒绝：%v", err)
	}
}
