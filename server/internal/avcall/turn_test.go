package avcall

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/config"
)

// TestTurnCredentialShape 断言凭证的三条硬约束：
//  1. username = "<expiryUnix>:<accountID>"（coturn 靠它判过期）；
//  2. credential = base64(HMAC-SHA1(secret, username))，**带 padding**；
//  3. 同样的输入必须得到同样的输出（coturn 会重算一遍，任何随机化都是致命的）。
func TestTurnCredentialShape(t *testing.T) {
	const secret = "s3cr3t-shared"
	expiry := time.Unix(1793900400, 0)
	accountID := int64(7)

	user, cred := turnCredential(secret, expiry, accountID)
	if user != "1793900400:7" {
		t.Fatalf("username 形状错误：%q", user)
	}

	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write([]byte(user))
	want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if cred != want {
		t.Fatalf("credential 不匹配：got %q want %q", cred, want)
	}
	// 不带 padding 的实现会让约 1/8 的凭证校验失败（随机分布），
	// 表现为「有的人能打通、有的人打不通」，所以这里显式钉住。
	if len(cred)%4 != 0 || !strings.HasSuffix(cred, "=") && len(cred)%4 != 0 {
		t.Fatalf("credential 必须是标准 base64（带 padding）：%q", cred)
	}

	if u2, c2 := turnCredential(secret, expiry, accountID); u2 != user || c2 != cred {
		t.Fatal("同样输入必须得到同样凭证")
	}
}

// TestBuildIceServersRelayOff 断言 relay 关闭时**不下发任何 turn: 条目**。
//
// 下发一个明知不可用的中继，客户端会去 gather，gather 失败要多花 3–5s，
// 然后还是走直连 —— 用户只会觉得「接得慢」，而没人会想到是配置问题。
func TestBuildIceServersRelayOff(t *testing.T) {
	cfg := config.Config{
		AvRelayEnabled: false,
		TurnSecret:     "s",
		TurnURLs:       []string{"stun:example.com:3478", "turn:example.com:3478?transport=udp"},
	}
	relay, servers := BuildIceServers(cfg, 7, time.Now())
	if relay {
		t.Fatal("relay 开关关闭时 relay 必须是 false")
	}
	if len(servers) != 1 || len(servers[0].URLs) != 1 || servers[0].URLs[0] != "stun:example.com:3478" {
		t.Fatalf("只应下发 STUN 条目，实际 %+v", servers)
	}
	if servers[0].Username != "" || servers[0].Credential != "" {
		t.Fatal("STUN 条目不该带凭证")
	}
}

// TestBuildIceServersRelayOn 断言 relay 可用时 STUN 与 TURN **分成两个条目**。
//
// 混进同一个 urls 数组会让浏览器对 STUN 也带上凭证（无害，但会进日志，
// 泄露的是「谁在什么时候打了电话」—— 对一个以隐私为定位的产品不该发生）。
func TestBuildIceServersRelayOn(t *testing.T) {
	cfg := config.Config{
		AvRelayEnabled: true,
		TurnSecret:     "s",
		TurnURLs: []string{
			"stun:example.com:3478",
			"turn:example.com:3478?transport=udp",
			"turn:example.com:5349?transport=tcp",
		},
		TurnTTLSeconds: 3600,
	}
	now := time.Unix(1793900000, 0)
	relay, servers := BuildIceServers(cfg, 7, now)
	if !relay {
		t.Fatal("三项齐全时 relay 应为 true")
	}
	if len(servers) != 2 {
		t.Fatalf("应有 STUN + TURN 两个条目，实际 %d 个", len(servers))
	}
	turn := servers[1]
	if len(turn.URLs) != 2 {
		t.Fatalf("TURN 条目应合并两个地址，实际 %v", turn.URLs)
	}
	exp, err := strconv.ParseInt(strings.SplitN(turn.Username, ":", 2)[0], 10, 64)
	if err != nil {
		t.Fatalf("username 前缀必须是过期时间戳：%q", turn.Username)
	}
	if exp != now.Add(time.Hour).Unix() {
		t.Fatalf("过期时间应为 now+TTL：got %d want %d", exp, now.Add(time.Hour).Unix())
	}
	if !strings.HasSuffix(turn.Username, ":7") {
		t.Fatalf("username 必须以账号号结尾：%q", turn.Username)
	}
}

// TestValidateTurnURLs 断言写错前缀会在启动期就被报出来。
func TestValidateTurnURLs(t *testing.T) {
	if err := ValidateTurnURLs([]string{"stun:a:1", "turn:a:2", "turns:a:3"}); err != nil {
		t.Fatalf("合法地址不该报错：%v", err)
	}
	if err := ValidateTurnURLs([]string{"http://a:3478"}); err == nil {
		t.Fatal("http:// 前缀必须被拒")
	}
}
