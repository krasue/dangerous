// Package federation 提供多节点联邦的基座：节点身份、清单签名、信任域判定。
//
// v0.22.0 只做到「一个节点也照常跑，但地基铺好」。这一版不发起任何 S2S 通信，
// 所有跨节点能力要等 P1（目录同步）与 P2（消息互通）。
package federation

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// keyFileHeader 是私钥文件的首行前缀。带版本前缀是为了将来换算法时
// 能明确区分（而不是靠长度猜）。
const keyFileHeader = "dangerous-node-key-v1-ed25519:"

// LoadOrCreateNodeKey 读取节点私钥，不存在则生成一个新密钥并以 0600 落盘。
//
// 🔴 这把私钥等同于「可代表本节点签署清单与票据」。泄漏后果与 DB 口令同级：
// 拿到它就能签一份把用户导去钓鱼服务器的清单，而客户端验签会通过。
// 因此：
//   - 文件权限必须是 0600，目录 0700；
//   - 私钥绝不写日志、绝不入库、绝不进 release 快照（快照只含源码）；
//   - 换机器部署必须**显式搬迁**这个文件，不能让它「自动重新生成」——
//     一旦换了密钥，本节点以前签发的清单与 ticket 全部失效。
func LoadOrCreateNodeKey(path string) (ed25519.PrivateKey, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("federation: node key path is empty")
	}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		return parseNodeKey(strings.TrimSpace(string(raw)))
	case errors.Is(err, os.ErrNotExist):
		// 首次启动：生成。
	default:
		return nil, fmt.Errorf("federation: read node key: %w", err)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("federation: generate node key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("federation: create key dir: %w", err)
	}
	// 用 0600 直接创建（而不是先 0644 再 chmod）：中间那一瞬也不能给别人读。
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		// 并发启动时可能被别人抢先创建：重新读一次即可。
		if errors.Is(err, os.ErrExist) {
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				return nil, fmt.Errorf("federation: read node key after race: %w", rerr)
			}
			return parseNodeKey(strings.TrimSpace(string(raw)))
		}
		return nil, fmt.Errorf("federation: create node key: %w", err)
	}
	defer f.Close()
	if _, err := f.WriteString(keyFileHeader + base64.StdEncoding.EncodeToString(priv.Seed()) + "\n"); err != nil {
		return nil, fmt.Errorf("federation: write node key: %w", err)
	}
	_ = pub // 公钥由 PublicKeyBase64 从私钥推导，不单独存
	return priv, nil
}

func parseNodeKey(s string) (ed25519.PrivateKey, error) {
	body := strings.TrimSpace(strings.TrimPrefix(s, keyFileHeader))
	if body == s {
		return nil, fmt.Errorf("federation: %s 格式不认识（缺 %q 前缀）", "node key", keyFileHeader)
	}
	seed, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return nil, fmt.Errorf("federation: node key base64 解码失败: %w", err)
	}
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("federation: node key 长度 %d，期望 %d", len(seed), ed25519.SeedSize)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// PublicKeyBase64 返回公钥的 base64（std padding），用于写进 manifest。
func PublicKeyBase64(priv ed25519.PrivateKey) string {
	if len(priv) != ed25519.PrivateKeySize {
		return ""
	}
	pub := priv.Public().(ed25519.PublicKey)
	return base64.StdEncoding.EncodeToString(pub)
}

// Fingerprint 返回公钥的人类可读指纹（SHA256 前 12 字节，分组显示）。
//
// 用途只有一个：让管理员在**两台机器上看到的字符串**能对得上。
// 所以它必须短到能念、又长到不能碰运气（96 位）。格式仿 SSH 的冒号分组，
// 因为「每 4 位一个冒号」是人眼比对时最不容易跳眼的写法。
func Fingerprint(pubKeyB64 string) string {
	raw, err := base64.StdEncoding.DecodeString(pubKeyB64)
	if err != nil || len(raw) == 0 {
		return ""
	}
	sum := sha256.Sum256(raw)
	short := hex.EncodeToString(sum[:12])
	var b strings.Builder
	for i := 0; i < len(short); i += 4 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(short[i : i+4])
	}
	return b.String()
}

// Sign 用节点私钥签一段规范化字符串，返回 base64 签名。
func Sign(priv ed25519.PrivateKey, canonical string) string {
	if len(priv) != ed25519.PrivateKeySize {
		return ""
	}
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(canonical)))
}

// Verify 用清单里的公钥验签。任何解析失败都返回 false，不返回半信半疑的结果。
func Verify(pubKeyB64, canonical, sigB64 string) bool {
	pub, err := base64.StdEncoding.DecodeString(pubKeyB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(ed25519.PublicKey(pub), []byte(canonical), sig)
}
