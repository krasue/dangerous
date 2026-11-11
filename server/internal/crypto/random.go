package crypto

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// randomAlphabet 是去混淆可见 ASCII 字符集：A-Z a-z 2-9，
// 显式剔除易混淆的 0 / O / 1 / l / I，且不含标点、空格、中文、零宽字符。
// 用于敏感词命中后的随机替换串（AC-15）。
const randomAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// randomAlphabetLimit 是拒绝采样上界，消除取模偏差（256 - 256%len）。
const randomAlphabetLimit = byte(256 - (256 % len(randomAlphabet)))

var errRand = errors.New("crypto/rand read failed")

// RandomString 生成长度钳制在 [2,8] 的随机替换串。
// 每次调用都独立读取 crypto/rand，保证同一词连续两次命中得到不同结果（AC-14）。
// 长度按调用方给出的「命中词归一化后 Unicode 字符数」钳制 [2,8]（AC-15）。
func RandomString(n int) (string, error) {
	if n < 2 {
		n = 2
	}
	if n > 8 {
		n = 8
	}
	out := make([]byte, n)
	buf := make([]byte, n*2)
	filled := 0
	for filled < n {
		if _, err := rand.Read(buf); err != nil {
			return "", fmt.Errorf("%w: %v", errRand, err)
		}
		for _, b := range buf {
			if b >= randomAlphabetLimit {
				continue // 拒绝采样，避免模偏差
			}
			out[filled] = randomAlphabet[int(b)%len(randomAlphabet)]
			filled++
			if filled == n {
				break
			}
		}
	}
	return string(out), nil
}

// RandomHex 返回 n 个随机字节的 hex（2n 字符）。
func RandomHex(n int) (string, error) {
	if n <= 0 {
		return "", errors.New("random hex length must be positive")
	}
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("%w: %v", errRand, err)
	}
	return hex.EncodeToString(b), nil
}

// RandomPassword 生成临时口令（v0.13.0）。长度钳制在 [12,64]。
//
// 与 RandomString 的区别：那个是敏感词替换串，被钳到 [2,8] 以保证替换后长度接近原词；
// 临时口令要能抵抗暴力破解，至少 12 位。字符集沿用去混淆的一套
// （去掉 0/O/1/l/I），因为管理员要口头或纸条转交，念错一个字符就登不进去。
func RandomPassword(n int) (string, error) {
	if n < 12 {
		n = 12
	}
	if n > 64 {
		n = 64
	}
	out := make([]byte, n)
	buf := make([]byte, n*2)
	filled := 0
	for filled < n {
		if _, err := rand.Read(buf); err != nil {
			return "", fmt.Errorf("%w: %v", errRand, err)
		}
		for _, b := range buf {
			if b >= randomAlphabetLimit {
				continue // 拒绝采样，避免模偏差
			}
			out[filled] = randomAlphabet[int(b)%len(randomAlphabet)]
			filled++
			if filled == n {
				break
			}
		}
	}
	return string(out), nil
}

// NewMessageID 生成 §8.2 约定的对外消息 ID：
// "msg_" + unixMilli(hex 12) + crypto/rand 8B(hex 16)，全局唯一、可按 ID 幂等去重。
func NewMessageID() (string, error) {
	suffix, err := RandomHex(8)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("msg_%012x%s", time.Now().UnixMilli(), suffix), nil
}

// NewBlobID 生成图片 blob 对外 ID："blob_" + unixMilli(hex 12) + 8B 随机 hex。
func NewBlobID() (string, error) {
	suffix, err := RandomHex(8)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("blob_%012x%s", time.Now().UnixMilli(), suffix), nil
}

// NewObjectKey 生成对象存储内使用的随机键（不含路径分隔符）。
func NewObjectKey(prefix string) (string, error) {
	suffix, err := RandomHex(16)
	if err != nil {
		return "", err
	}
	return prefix + suffix, nil
}

// NewMomentID 生成朋友圈动态的对外 ID："mom_" + unixMilli(hex 12) + 8B 随机 hex。
// 不用自增主键对外暴露，避免被人顺着 ID 遍历别人的时间线。
func NewMomentID() (string, error) {
	suffix, err := RandomHex(8)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("mom_%012x%s", time.Now().UnixMilli(), suffix), nil
}

// NewCommentID 生成朋友圈评论的对外 ID："cmt_" + unixMilli(hex 12) + 8B 随机 hex。
// 它同时是评论密文的 AAD 绑定锚（见 crypto.MomentCommentAAD）。
func NewCommentID() (string, error) {
	suffix, err := RandomHex(8)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("cmt_%012x%s", time.Now().UnixMilli(), suffix), nil
}

// NewCallID 生成通话的对外 ID（v0.39.0）："call_" + unixMilli(hex 12) + 8B 随机 hex。
//
// 与消息 / blob 同一套形状，理由也一样：不自增、不暴露顺序、可按 ID 幂等去重。
// 不用 uuid 类型 / uuid 字符串：全站 ID 都是「带前缀的 TEXT」，混进一种新格式
// 只会让日志与排障多一次格式判断（PRD 里说的 "uuid" 指语义唯一，不是 PG 类型）。
func NewCallID() (string, error) {
	suffix, err := RandomHex(8)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("call_%012x%s", time.Now().UnixMilli(), suffix), nil
}

// NewArticleCommentID 生成公众号评论的对外 ID（v0.38.0）：
// "acmt_" + unixMilli(hex 12) + 8B 随机 hex。
//
// 🔴 前缀**必须**与朋友圈评论的 `cmt_` 分开。两个领域的接收端各自只校验
// 自己那一个前缀，混用会让「把一条朋友圈评论塞进 article_comments」这种
// 越权写入直接通过格式校验，只剩外键那一道闸 —— 而外键只保证「有这篇文章」，
// 不保证「这条评论该由你发」。
func NewArticleCommentID() (string, error) {
	suffix, err := RandomHex(8)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("acmt_%012x%s", time.Now().UnixMilli(), suffix), nil
}
