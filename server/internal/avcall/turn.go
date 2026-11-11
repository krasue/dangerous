package avcall

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/qclaw/dangerous/internal/config"
)

// IceServer 是下发给浏览器的 RTCIceServer 条目（字段名与 W3C 一致）。
//
// 不带 credentialType / 不带静态长期凭证：本项目用 coturn 的
// `use-auth-secret`（TURN REST API）模式，**共享密钥只存在于服务端环境变量里**，
// 下发的永远是「用户名 = 过期时间:账号，密码 = HMAC-SHA1(密钥, 用户名)」。
// 这样密钥泄露面从「所有客户端」收敛到「两台机器」。
type IceServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

// turnCredential 生成 coturn 的短期凭证。
//
// 算法只有三步（REST API 规范）：username = "<expiryUnix>:<accountID>"，
// credential = base64(HMAC-SHA1(secret, username))。coturn 侧拿到 username
// 先校验前缀时间戳没过期，再用同一把 secret 重算一遍密码。
//
// 🔴 `strings.TrimRight(..., "=")` **不能加**：coturn 用的是标准 base64
// （带 padding）。去掉 padding 会让大约 1/8 的凭证校验失败 —— 而这 1/8
// 是随机的，表现为「有的人能打通、有的人打不通」，最难查的一种。
func turnCredential(secret string, expiry time.Time, accountID int64) (username, credential string) {
	username = strconv.FormatInt(expiry.Unix(), 10) + ":" + strconv.FormatInt(accountID, 10)
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write([]byte(username))
	credential = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return username, credential
}

// BuildIceServers 组装下发给客户端的 iceServers。
//
// 三条取舍写死在这里，不要在 handler 里二次筛选：
//  1. **STUN 与 TURN 分开成两个条目**而不是塞进同一个 urls 数组：
//     TURN 条目带 username/credential，而 STUN 不需要凭证；混在一起会让
//     浏览器对 STUN 也带上凭证（无害但会进日志，泄露的是「谁在什么时候打了电话」）。
//  2. `relay=false`（开关关 / 密钥缺失）时**不下发任何 turn: 条目**：
//     客户端不该拿到一个明知不可用的中继 —— 拿到就会去 gather，gather 失败
//     会让 ICE 多花 3–5s，然后还是走直连。
//  3. 返回的 relay 布尔是**服务端视角的真实能力**（密钥+地址+开关三者齐全），
//     不是「用户配置里写了什么」。
func BuildIceServers(cfg config.Config, accountID int64, now time.Time) (bool, []IceServer) {
	stunURLs := make([]string, 0, len(cfg.TurnURLs))
	turnURLs := make([]string, 0, len(cfg.TurnURLs))
	for _, u := range cfg.TurnURLs {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(u), "stun:") {
			stunURLs = append(stunURLs, u)
			continue
		}
		turnURLs = append(turnURLs, u)
	}

	servers := make([]IceServer, 0, 2)
	if len(stunURLs) > 0 {
		servers = append(servers, IceServer{URLs: stunURLs})
	}
	relay := cfg.TurnConfigured() && len(turnURLs) > 0
	if relay {
		expiry := now.Add(cfg.TurnTTL())
		user, cred := turnCredential(cfg.TurnSecret, expiry, accountID)
		servers = append(servers, IceServer{URLs: turnURLs, Username: user, Credential: cred})
	}
	return relay, servers
}

// ValidateTurnURLs 在启动期做一次形状校验（不是安全边界，是误配置的早死点）。
//
// 写错一个 `turns:` 的前缀不会让服务起不来，只会让一部分网络环境下的通话
// 走不到中继 —— 而现象是「4G 下打不通、wifi 下正常」，用户只会说「时好时坏」。
// 启动日志里直接报出来，比事后翻配置文件便宜得多。
func ValidateTurnURLs(urls []string) error {
	for _, raw := range urls {
		u := strings.TrimSpace(raw)
		if u == "" {
			continue
		}
		lower := strings.ToLower(u)
		switch {
		case strings.HasPrefix(lower, "stun:"), strings.HasPrefix(lower, "stuns:"),
			strings.HasPrefix(lower, "turn:"), strings.HasPrefix(lower, "turns:"):
			continue
		default:
			return fmt.Errorf("avcall: 无法识别的 TURN/STUN 地址 %q（必须是 stun:/turn:/turns: 开头）", u)
		}
	}
	return nil
}
