// Package push 实现 Web Push（RFC 8030 传输 + RFC 8291 消息加密 + RFC 8292 VAPID）。
//
// 为什么自己写而不引第三方库：
//   - 协议本身只有三块（ES256 JWT、ECDH+HKDF+AES-128-GCM、一个 POST），
//     Go 标准库全都齐了，加密路径少于 200 行；
//   - 本项目后端靠 vendor/ 离线编译（Pi 上没网也能 git archive 出快照），
//     少一个依赖就少一处供应链与 vendor 体积；
//   - 加密这种「错了也看不出错」的地方，自己的测试向量比别人的实现更可信
//     —— 见 encrypt_test.go 里钉住的 RFC 8291 官方测试向量。
//
// 服务器在这里扮演「应用服务器」：只知道 endpoint 与设备公钥，加密后交给
// 浏览器的推送服务转发。消息体对推送服务是不可读的。
package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"time"
)

// rawURL 是 Web Push 全链路统一使用的 base64url（无填充）。
// 标准库的 URLEncoding 带 '=' 填充，浏览器给的 key 不带，混用会解不出来。
var rawURL = base64.RawURLEncoding

// vapidTTL 是 JWT 的有效期。规范上限 24 小时；12 小时足够且留出时钟偏差余量。
// 太长会让「私钥换掉后旧令牌仍可投递」的窗口变大，太短则每次推送都要重签。
const vapidTTL = 12 * time.Hour

// ErrVAPIDDisabled 表示服务端没有配置 VAPID 密钥，推送功能整体不可用。
var ErrVAPIDDisabled = errors.New("vapid keys are not configured")

// VAPID 持有应用服务器的签名身份。
//
// 私钥只存在于进程内存与部署机的环境变量里，绝不入库、绝不写日志。
type VAPID struct {
	public  string // base64url(65 字节未压缩点)，用于 Authorization 的 k= 与前端 subscribe
	private *ecdsa.PrivateKey
	subject string // mailto: 或 https: —— 推送服务出问题时联系谁
}

// NewVAPID 从 base64url 文本解析密钥对。任一参数为空则返回 ErrVAPIDDisabled。
//
// 公私钥必须成对且匹配：不匹配时签名会通过、但推送服务会拒收，
// 报错是 403 且不说明原因，极难排查 —— 所以在构造期就校验。
func NewVAPID(publicKey, privateKey, subject string) (*VAPID, error) {
	publicKey = strings.TrimSpace(publicKey)
	privateKey = strings.TrimSpace(privateKey)
	if publicKey == "" || privateKey == "" {
		return nil, ErrVAPIDDisabled
	}
	d, err := rawURL.DecodeString(privateKey)
	if err != nil {
		return nil, fmt.Errorf("vapid private key is not base64url: %w", err)
	}
	if len(d) != 32 {
		return nil, fmt.Errorf("vapid private key must be 32 bytes, got %d", len(d))
	}
	pub, err := rawURL.DecodeString(publicKey)
	if err != nil {
		return nil, fmt.Errorf("vapid public key is not base64url: %w", err)
	}
	if len(pub) != 65 || pub[0] != 0x04 {
		return nil, fmt.Errorf("vapid public key must be 65-byte uncompressed point, got %d bytes", len(pub))
	}

	priv := &ecdsa.PrivateKey{D: new(big.Int).SetBytes(d)}
	priv.Curve = elliptic.P256()
	priv.PublicKey.Curve = elliptic.P256()
	priv.PublicKey.X = new(big.Int).SetBytes(pub[1:33])
	priv.PublicKey.Y = new(big.Int).SetBytes(pub[33:])

	// 校验点确实在曲线上，且与私钥对应（D·G == 公钥）。
	if !priv.Curve.IsOnCurve(priv.PublicKey.X, priv.PublicKey.Y) {
		return nil, errors.New("vapid public key is not on P-256 curve")
	}
	expectX, expectY := priv.Curve.ScalarBaseMult(d)
	if expectX.Cmp(priv.PublicKey.X) != 0 || expectY.Cmp(priv.PublicKey.Y) != 0 {
		return nil, errors.New("vapid key pair does not match")
	}

	if strings.TrimSpace(subject) == "" {
		// 推送服务（尤其 Mozilla / Apple）要求 sub 是 mailto: 或 https:。
		// 缺省给一个明确「未配置」的值而不是编个邮箱，靠文档提示部署者改。
		subject = "https://dangerous.invalid"
	}
	return &VAPID{public: publicKey, private: priv, subject: subject}, nil
}

// PublicKey 返回可下发给浏览器的 applicationServerKey（base64url）。
func (v *VAPID) PublicKey() string { return v.public }

// Authorization 生成 RFC 8292 的 Authorization 头：vapid t=<JWT>,k=<公钥>。
//
// aud 必须是被推送服务的 origin（不是 endpoint 全路径）：推送服务会校验
// 「这个 JWT 是发给我的」，带路径会被判 403。
func (v *VAPID) Authorization(endpoint string) (string, error) {
	if v == nil || v.private == nil {
		return "", ErrVAPIDDisabled
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("parse push endpoint: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", errors.New("push endpoint has no origin")
	}
	aud := u.Scheme + "://" + u.Host

	header := map[string]string{"typ": "JWT", "alg": "ES256"}
	claims := map[string]any{
		"aud": aud,
		"exp": time.Now().Add(vapidTTL).Unix(),
		"sub": v.subject,
	}
	hb, err := json.Marshal(header)
	if err != nil {
		return "", fmt.Errorf("marshal vapid header: %w", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("marshal vapid claims: %w", err)
	}
	signingInput := rawURL.EncodeToString(hb) + "." + rawURL.EncodeToString(cb)
	digest := sha256.Sum256([]byte(signingInput))

	// RFC 7518 §3.4：ES256 的签名是 R||S 各 32 字节的定长拼接，
	// 不是 ASN.1 DER（这是手写 JWT 最常见的错，推上去只会得到 403）。
	r, s, err := ecdsa.Sign(rand.Reader, v.private, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign vapid jwt: %w", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])

	return "vapid t=" + signingInput + "." + rawURL.EncodeToString(sig) + ",k=" + v.public, nil
}

// GenerateVAPID 生成一对新的 VAPID 密钥（部署时用命令行工具跑一次）。
//
// 返回 base64url 的公钥与私钥；私钥等价于「能冒充本站向任何已订阅设备推送」，
// 必须落在 server.env（600）里，不进仓库、不进快照、不进聊天记录。
func GenerateVAPID() (publicKey, privateKey string, err error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate vapid key: %w", err)
	}
	d := make([]byte, 32)
	priv.D.FillBytes(d)
	pub := make([]byte, 65)
	pub[0] = 0x04
	priv.PublicKey.X.FillBytes(pub[1:33])
	priv.PublicKey.Y.FillBytes(pub[33:])
	return rawURL.EncodeToString(pub), rawURL.EncodeToString(d), nil
}
