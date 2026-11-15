package federation

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 本文件钉住 v0.55 的 **wire 层兼容性**：PushBlob 新增 stored_sha256。
//
// 两端会同时升级，但「对端没带这个字段」必须不炸 —— 那既可能是老版本节点，
// 也可能是 v0.55 节点上一次传存的存量行（stored_sha256 为 NULL）。
// 两个方向都要验：
//   · 老发送端 → 新接收端：JSON 里没有这个键，解出空串，不报错；
//   · 新发送端 → 老接收端：多一个键，encoding/json 默认丢弃未知字段，不报错。
//
// 断言的是**序列化后的字节**，不是结构体字段 —— 结构体对不代表线上格式对
// （tag 写错一个字符、omitempty 忘了加，都只在字节里看得出来）。

// TestPushBlobStoredSHA256Serialization 序列化文本必须**恰好**是这样。
func TestPushBlobStoredSHA256Serialization(t *testing.T) {
	sum := sha256.Sum256([]byte("落盘那份明文字节"))
	hexSum := hex.EncodeToString(sum[:])

	expires := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)

	// ① 两个摘要都有 → 两个键都必须在，且值原样。
	got := mustJSON(t, PushBlob{
		ID: "blob_x", Width: 100, Height: 50, Mime: "image/jpeg", ByteSize: 7,
		SHA256: hexSum, StoredSHA256: hexSum, ExpiresAt: expires,
	})
	for _, want := range []string{`"sha256":"` + hexSum + `"`, `"stored_sha256":"` + hexSum + `"`} {
		if !bytes.Contains(got, []byte(want)) {
			t.Fatalf("线上格式缺少 %q；实际字节 = %s", want, got)
		}
	}

	// ② stored_sha256 为空 → **这个键必须不出现**（omitempty）。
	// 为什么强制不出现而不是写成 ""：老对端解析 "" 与「没有这个字段」在
	// Go 里都是空串，但线上多一个空键会让「抓包看协议」的人以为对端知道、
	// 只是值是空 —— 而实际语义是「不知道」。语义差别必须留在协议层。
	got = mustJSON(t, PushBlob{
		ID: "blob_y", Mime: "image/jpeg", ByteSize: 7,
		SHA256: hexSum, ExpiresAt: expires,
	})
	if bytes.Contains(got, []byte(`"stored_sha256"`)) {
		t.Fatalf("stored_sha256 为空时不该出现在线上格式里；实际字节 = %s", got)
	}
	if !bytes.Contains(got, []byte(`"sha256":"`+hexSum+`"`)) {
		t.Fatalf("sha256 不该被 omitempty 波及；实际字节 = %s", got)
	}
}

// TestPushBlobFromOldPeerDecodes 老对端发来的 JSON（没有 stored_sha256）必须
// 解成空串而不报错。
func TestPushBlobFromOldPeerDecodes(t *testing.T) {
	const oldPeerJSON = `{"id":"blob_z","width":10,"height":20,"mime":"image/jpeg",` +
		`"byte_size":123,"sha256":"e8adbeee","expires_at":"2026-11-16T00:00:00Z"}`

	var pb PushBlob
	if err := json.Unmarshal([]byte(oldPeerJSON), &pb); err != nil {
		t.Fatalf("老对端的 JSON 解不开（兼容性破了）：%v", err)
	}
	if pb.StoredSHA256 != "" {
		t.Fatalf("老对端没带该字段时应解出空串，实际 %q", pb.StoredSHA256)
	}
	if pb.SHA256 != "e8adbeee" {
		t.Fatalf("sha256 解析错误：%q", pb.SHA256)
	}
}

// TestPushBlobUnknownFieldIgnored 新对端发来的 JSON 带未知字段时必须能解
// 而不报错（升级顺序不确定，先升级的节点要能被后升级的理解）。
func TestPushBlobUnknownFieldIgnored(t *testing.T) {
	const futureJSON = `{"id":"blob_w","width":1,"height":1,"mime":"image/png",` +
		`"byte_size":1,"stored_sha256":"0011","some_future_field":{"a":1},` +
		`"expires_at":"2026-11-16T00:00:00Z"}`

	var pb PushBlob
	if err := json.Unmarshal([]byte(futureJSON), &pb); err != nil {
		t.Fatalf("带未知字段的 JSON 解不开：%v", err)
	}
	if pb.StoredSHA256 != "0011" {
		t.Fatalf("stored_sha256 解析错误：%q", pb.StoredSHA256)
	}
}

// TestDecodeDigest 摘要解码的语义：**不合法一律当「不知道」，不是错误**。
//
// 这条语义是兼容性的地基。改成返回 error 的后果：对端某个字段格式 bug
// → 接收端 500 → 那条消息永远投不进去。而这次事故的形状正是
// 「一个不该拒收的校验把图片卡死了 4 天」。
func TestDecodeDigest(t *testing.T) {
	raw := sha256.Sum256([]byte("hello"))
	good := hex.EncodeToString(raw[:])

	cases := []struct {
		name string
		in   string
		want []byte
	}{
		{"正常小写 hex", good, raw[:]},
		{"大写 hex 也要认", strings.ToUpper(good), raw[:]},
		{"前后空白要容忍", "  " + good + "\n", raw[:]},
		{"空串 = 老对端没带", "", nil},
		{"纯空白 = 等同空串", "   ", nil},
		{"非 hex", "zzzz", nil},
		{"长度不足 32 字节", "aabb", nil},
		{"长度超过 32 字节", good + "aabb", nil},
	}
	for _, c := range cases {
		got := DecodeDigest(c.in)
		if !bytes.Equal(got, c.want) {
			t.Fatalf("%s：DecodeDigest(%q) = %x，期望 %x", c.name, c.in, got, c.want)
		}
	}
}

// TestBlobSHA256HeaderNameMatchesReader 头名常量必须与读取端用的同一个。
//
// 两边各写一个字面量时，拼错一个字母的症状与「老对端没有这个头」完全一样
// （退化路径静默生效），没有任何日志能区分 —— 所以钉住它。
func TestBlobSHA256HeaderNameMatchesReader(t *testing.T) {
	if HdrBlobSHA256 != "X-Blob-Sha256" {
		t.Fatalf("回源摘要响应头名变了：%q（改了就要同时改源节点与接收端）", HdrBlobSHA256)
	}
	// http.Header.Get 是大小写不敏感的（canonical MIME 形式），
	// 但**写**的时候用的是什么形态会被原样发出去。这里只断言常量本身。
	if strings.ToLower(HdrBlobSHA256) != "x-blob-sha256" {
		t.Fatalf("头名不是预期的 token：%q", HdrBlobSHA256)
	}
}

// mustJSON 序列化，失败即 Fatal。
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	return b
}
