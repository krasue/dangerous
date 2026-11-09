// 跨节点会话交接票据（v0.25.0 / P3）。
//
// 解决的是「用户已登录，所在的服务器挂了」这件事：换节点意味着换 origin，
// localStorage 里的 token 带不过去（同源策略），而让用户重新输密码在
// 「服务器故障」这种时刻是最差的体验——他可能正在等人回消息。
//
// 做法：**由原节点签一张一次性票据，目标节点用清单里原节点的公钥验**。
// 关键取舍：
//
//  1. **不共享密钥、不建共享库。** 验签只需要公钥，而公钥在已签名的清单里。
//     所以节点之间不需要任何「会话共享」的通道 —— 也就没有多一个被攻破的面。
//  2. **一次性。** jti 必须由兑换方落库，重放直接拒。有效期只给 60 秒：
//     够一次浏览器跳转，不够任何人事后翻日志再利用。
//  3. **票据只证明「我是 n0 上的 242 号账号」，不证明「我被授权」。**
//     兑换方落 session 前仍要查本地账号副本的状态（active / 未软删），
//     所以 n0 被封的账号拿到票据也登不进 n1 —— 封禁传播（P1）才是权威。
//  4. **跨 realm 一律不签也不换。** 票据里带 realm，兑换方比对；
//     两边都不放行，因为「换个节点继续用」只该发生在同一主人掌控的机器之间。
package federation

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// SwitchTicketVersion 是票据格式版本。改语义必须进位，且兑换端要能拒旧版。
	SwitchTicketVersion = 1

	// SwitchTicketTTL 是一次性交接票据的有效期。
	// 60 秒不是随手取的：浏览器跳转 + 冷启动最多几秒，而票据会以 query 形式
	// 经过 nginx access log，短到「日志被人看到时它早就过期」才算安全。
	SwitchTicketTTL = 60 * time.Second

	// SwitchTicketTTLGrace 是允许的签发方时钟超前量。树莓派没有 RTC，
	// 断电后时间可能偏几分钟；只对「签发时间在未来」做宽松处理，
	// 过期判定仍然严格。
	SwitchTicketTTLGrace = 120 * time.Second
)

// ErrBadSwitchTicket 是所有票据格式类错误的统一出口（文案由 handler 决定）。
var ErrBadSwitchTicket = errors.New("federation: 交接票据格式非法")

// SwitchTicket 是一张「把会话从 from 搬到 to」的凭证。
//
// Acc 用**十进制字符串**而不是整数：票据要在浏览器里被搬运，虽然前端不解析，
// 但一旦哪天有人写了 `JSON.parse(ticket)`，int64 在 JS 里会掉精度 —— 而掉精度
// 的表现是「票据验签失败」，排查时会一路怀疑到签名实现上去。
type SwitchTicket struct {
	V     int    `json:"v"`
	JTI   string `json:"jti"`
	Acc   string `json:"acc"`
	From  string `json:"from"`
	To    string `json:"to"`
	Realm string `json:"realm"`
	Exp   int64  `json:"exp"`
}

// Validate 检查票据自洽性。**不验签、不看时间**，只保证字段能安全参与规范化。
func (t SwitchTicket) Validate() error {
	if t.V != SwitchTicketVersion {
		return fmt.Errorf("%w: 版本 %d 不受支持", ErrBadSwitchTicket, t.V)
	}
	if len(t.JTI) < 16 || len(t.JTI) > 64 {
		return fmt.Errorf("%w: jti 长度非法", ErrBadSwitchTicket)
	}
	acc, err := strconv.ParseInt(t.Acc, 10, 64)
	if err != nil || acc <= 0 {
		return fmt.Errorf("%w: acc 非法", ErrBadSwitchTicket)
	}
	if _, err := ParseNodeID(t.From); err != nil {
		return fmt.Errorf("%w: from 非法", ErrBadSwitchTicket)
	}
	if _, err := ParseNodeID(t.To); err != nil {
		return fmt.Errorf("%w: to 非法", ErrBadSwitchTicket)
	}
	if t.Realm == "" || t.Exp <= 0 {
		return fmt.Errorf("%w: realm / exp 缺失", ErrBadSwitchTicket)
	}
	// 规范化串是 \n 分隔的：任何一个字段里混进 \n（或别的控制字符）都能
	// 让「不同票据」产生「相同规范化串」，那正是签名的用武之地被绕过的方式。
	for _, s := range []string{t.JTI, t.From, t.To, t.Realm} {
		for i := 0; i < len(s); i++ {
			if s[i] < 0x20 || s[i] == 0x7f {
				return fmt.Errorf("%w: 字段含控制字符", ErrBadSwitchTicket)
			}
		}
	}
	return nil
}

// Canonical 是要被签名的那段字节。字段顺序与分隔符一旦发布就不能改，
// 否则滚动升级期间新旧节点互相验不过（症状是「切换随机失败」）。
func (t SwitchTicket) Canonical() string {
	return "dangerous-switch-v1\n" + t.JTI + "\n" + t.Acc + "\n" + t.From + "\n" +
		t.To + "\n" + t.Realm + "\n" + strconv.FormatInt(t.Exp, 10)
}

// Encode 签名并拼成 `v1.<payload>.<sig>`，整串 URL-safe（不出现 + / =）。
// 前端的责任只是把它塞进 query，不做任何解析。
func (t SwitchTicket) Encode(priv ed25519.PrivateKey) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("federation: 节点私钥不可用")
	}
	body, err := json.Marshal(t)
	if err != nil {
		return "", err
	}
	sig := ed25519.Sign(priv, []byte(t.Canonical()))
	return "v1." + base64.RawURLEncoding.EncodeToString(body) + "." +
		base64.RawURLEncoding.EncodeToString(sig), nil
}

// DecodeSwitchTicket 拆出票据与签名（不验签）。签名以 base64url 字符串返回，
// 由调用方配着清单里的公钥交给 VerifySwitchTicket。
func DecodeSwitchTicket(raw string) (SwitchTicket, string, error) {
	var zero SwitchTicket
	parts := strings.Split(strings.TrimSpace(raw), ".")
	if len(parts) != 3 || parts[0] != "v1" {
		return zero, "", ErrBadSwitchTicket
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return zero, "", ErrBadSwitchTicket
	}
	// 长度上限：票据正常不到 400 字节，超过说明有人在喂垃圾，
	// 别让 json.Unmarshal 去啃一个几 MB 的 body。
	if len(body) > 2048 {
		return zero, "", ErrBadSwitchTicket
	}
	var t SwitchTicket
	dec := json.NewDecoder(strings.NewReader(string(body)))
	// 未知字段直接拒：票据格式只由本文件定义，多出来的字段说明
	// 有人在试「加个字段看看会不会被忽略」。
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return zero, "", ErrBadSwitchTicket
	}
	if err := t.Validate(); err != nil {
		return zero, "", err
	}
	if _, err := base64.RawURLEncoding.DecodeString(parts[2]); err != nil {
		return zero, "", ErrBadSwitchTicket
	}
	return t, parts[2], nil
}

// VerifySwitchTicket 用签发方公钥验签。sigB64 是 base64url（Decode 的产物）。
func VerifySwitchTicket(t SwitchTicket, sigB64URL, pubKeyB64 string) bool {
	pub, err := base64.StdEncoding.DecodeString(pubKeyB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigB64URL)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(ed25519.PublicKey(pub), []byte(t.Canonical()), sig)
}

// SwitchTicketFresh 判断票据是否还在有效期内。
//
// 只对「签发时间在未来」放宽（Exp 相对现在过大 = 对方时钟快了），
// 过期一律按 now > exp 判死 —— 这一侧放宽等于给重放留窗口。
func SwitchTicketFresh(t SwitchTicket, now time.Time) bool {
	if t.Exp <= 0 {
		return false
	}
	exp := time.Unix(t.Exp, 0)
	if now.After(exp) {
		return false
	}
	return !now.Add(SwitchTicketTTLGrace + SwitchTicketTTL).Before(exp)
}
