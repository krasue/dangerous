package federation

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLoadOrCreateNodeKeyCreatesAndReloads 首次生成、二次读取必须是同一把钥匙。
//
// 「二次读取拿到同一把」听起来是废话，但它是**部署正确性的核心**：
// 如果每次启动都重新生成，本节点签发的清单与 ticket 会在每次重启后全部失效，
// 而客户端只会看到「验证失败 → 静默回退」，没有任何显式报错。
func TestLoadOrCreateNodeKeyCreatesAndReloads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "node.key")

	first, err := LoadOrCreateNodeKey(path)
	if err != nil {
		t.Fatalf("首次生成: %v", err)
	}
	second, err := LoadOrCreateNodeKey(path)
	if err != nil {
		t.Fatalf("二次读取: %v", err)
	}
	if !first.Equal(second) {
		t.Fatal("两次读取拿到的私钥不同")
	}
	if PublicKeyBase64(first) == "" || PublicKeyBase64(first) != PublicKeyBase64(second) {
		t.Fatal("公钥推导不稳定")
	}
}

// TestNodeKeyPermissions 目录 0700、文件 0600。
// 这把私钥泄漏等于别人能签发「把用户导去钓鱼站」的清单，而客户端验签会通过。
func TestNodeKeyPermissions(t *testing.T) {
	dir := t.TempDir()
	// 必须用一个**还不存在**的子目录：t.TempDir() 本身已存在，
	// MkdirAll 对它什么也不做，测出来的权限是测试框架给的，不是我们的。
	keyDir := filepath.Join(dir, "dangerous")
	path := filepath.Join(keyDir, "node.key")
	if _, err := LoadOrCreateNodeKey(path); err != nil {
		t.Fatalf("生成: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("私钥文件权限 = %o，期望 600", perm)
	}
	di, err := os.Stat(keyDir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if perm := di.Mode().Perm(); perm != 0o700 {
		t.Fatalf("密钥目录权限 = %o，期望 700", perm)
	}
}

// TestNodeKeyFileFormat 落盘格式必须带版本前缀，便于将来换算法时区分。
func TestNodeKeyFileFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.key")
	if _, err := LoadOrCreateNodeKey(path); err != nil {
		t.Fatalf("生成: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读文件: %v", err)
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, keyFileHeader) {
		t.Fatalf("文件未以 %q 开头：%q", keyFileHeader, line)
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, keyFileHeader))
	if err != nil {
		t.Fatalf("seed 不是合法 base64: %v", err)
	}
	if len(seed) != 32 {
		t.Fatalf("seed 长度 = %d，期望 32", len(seed))
	}
}

// TestLoadOrCreateNodeKeyRejectsBrokenFile 损坏文件必须报错，绝不允许「静默重新生成」。
//
// 静默重建是最坏的处理方式：用户会以为一切正常，直到发现所有客户端
// 都不再信任这台机器 —— 而那时原始私钥已经被覆盖、无法挽回。
func TestLoadOrCreateNodeKeyRejectsBrokenFile(t *testing.T) {
	cases := map[string]string{
		"缺前缀":    base64.StdEncoding.EncodeToString(make([]byte, 32)) + "\n",
		"非base64": keyFileHeader + "!!!not-base64!!!\n",
		"长度不对":   keyFileHeader + base64.StdEncoding.EncodeToString([]byte("short")) + "\n",
		"空文件":    "",
	}
	for name, body := range cases {
		path := filepath.Join(t.TempDir(), "node.key")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("%s: 写测试文件: %v", name, err)
		}
		if _, err := LoadOrCreateNodeKey(path); err == nil {
			t.Fatalf("%s: 损坏的密钥文件被接受了", name)
		}
		// 文件内容不得被覆盖。
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: 复读: %v", name, err)
		}
		if string(after) != body {
			t.Fatalf("%s: 损坏文件被改写了，原内容已丢失", name)
		}
	}
}

// TestLoadOrCreateNodeKeyEmptyPath 空路径必须报错而不是写到当前目录。
func TestLoadOrCreateNodeKeyEmptyPath(t *testing.T) {
	if _, err := LoadOrCreateNodeKey("   "); err == nil {
		t.Fatal("空路径被接受了")
	}
}

// TestSignVerifyPrimitives 签名原语的边界：坏 key / 坏签名一律 false。
func TestSignVerifyPrimitives(t *testing.T) {
	priv, err := LoadOrCreateNodeKey(filepath.Join(t.TempDir(), "node.key"))
	if err != nil {
		t.Fatalf("生成: %v", err)
	}
	const canonical = "dangerous-manifest-v1\nnetwork=dangerous\n"
	sig := Sign(priv, canonical)
	if sig == "" {
		t.Fatal("签名结果为空")
	}
	pub := PublicKeyBase64(priv)
	if !Verify(pub, canonical, sig) {
		t.Fatal("验签失败")
	}
	if Verify(pub, canonical+"tampered", sig) {
		t.Fatal("内容被改后仍验签通过")
	}
	if Verify("", canonical, sig) {
		t.Fatal("空公钥下验签通过")
	}
	if Verify(pub, canonical, "") {
		t.Fatal("空签名下验签通过")
	}
	if Verify(pub+"AAAA", canonical, sig) {
		t.Fatal("错位公钥下验签通过")
	}
	// 长度不对的私钥不得产生签名（而不是 panic）。
	if got := Sign(nil, canonical); got != "" {
		t.Fatalf("nil 私钥产生了签名 %q", got)
	}
	if got := PublicKeyBase64(nil); got != "" {
		t.Fatalf("nil 私钥产生了公钥 %q", got)
	}
}
