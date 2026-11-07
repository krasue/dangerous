package media

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestValidateObjectPath(t *testing.T) {
	valid := []string{
		"avatars/12/abc.jpg",
		"images/2026/11/blob_1.bin",
		"a/b/c/d/e",
		"single.bin",
	}
	for _, p := range valid {
		if _, err := ValidateObjectPath(p); err != nil {
			t.Errorf("合法路径 %q 被拒绝: %v", p, err)
		}
	}
	invalid := []string{
		"",
		"/etc/passwd",
		"../secret",
		"a/../b",
		"a//b",
		"./a",
		`a\b`,
		"a/./b",
		"a/../../etc/passwd",
		"a/\x00b",
		"~root/file",
	}
	for _, p := range invalid {
		if _, err := ValidateObjectPath(p); !errors.Is(err, ErrInvalidObjectPath) {
			t.Errorf("非法路径 %q 应被拒绝，得到 %v", p, err)
		}
	}
}

func TestObjectStoreAtomicWriteAndRead(t *testing.T) {
	dir := t.TempDir()
	o, err := NewObjectStore(dir)
	if err != nil {
		t.Fatalf("NewObjectStore: %v", err)
	}
	if o.Root() != dir {
		t.Fatalf("Root = %q, want %q", o.Root(), dir)
	}
	rel := "images/2026/11/blob_1.bin"
	data := []byte{0xff, 0xd8, 0xff, 0x00, 0x01, 0x02}
	if err := o.Put(rel, data); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := o.Get(rel)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("Get = %v, want %v", got, data)
	}
	if !o.Exists(rel) {
		t.Fatal("Exists 应为 true")
	}
	// 覆盖写：原子 rename 不应残留临时文件。
	if err := o.Put(rel, []byte("new")); err != nil {
		t.Fatalf("Put(overwrite): %v", err)
	}
	got, _ = o.Get(rel)
	if string(got) != "new" {
		t.Fatalf("覆盖写结果 = %q", got)
	}
	entries, _ := os.ReadDir(filepath.Dir(filepath.Join(dir, rel)))
	for _, e := range entries {
		if e.Name() != "blob_1.bin" {
			t.Fatalf("残留临时文件: %s", e.Name())
		}
	}
	if err := o.Delete(rel); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := o.Get(rel); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("删除后 Get 应返回 ErrObjectNotFound，得到 %v", err)
	}
	// 删除幂等。
	if err := o.Delete(rel); err != nil {
		t.Fatalf("重复 Delete 应成功: %v", err)
	}
}

func TestObjectStoreRejectsTraversal(t *testing.T) {
	o, err := NewObjectStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../../etc/passwd", "/tmp/x", "a/../../b"} {
		if err := o.Put(p, []byte("x")); !errors.Is(err, ErrInvalidObjectPath) {
			t.Errorf("Put(%q) 应拒绝，得到 %v", p, err)
		}
		if _, err := o.Get(p); !errors.Is(err, ErrInvalidObjectPath) {
			t.Errorf("Get(%q) 应拒绝，得到 %v", p, err)
		}
		if err := o.Delete(p); !errors.Is(err, ErrInvalidObjectPath) {
			t.Errorf("Delete(%q) 应拒绝，得到 %v", p, err)
		}
		if o.Exists(p) {
			t.Errorf("Exists(%q) 应为 false", p)
		}
	}
}

func TestNewObjectStoreRejectsEmptyRoot(t *testing.T) {
	if _, err := NewObjectStore(""); err == nil {
		t.Fatal("空目录应返回错误")
	}
	if _, err := NewObjectStore("   "); err == nil {
		t.Fatal("空白目录应返回错误")
	}
}

func TestSHA256(t *testing.T) {
	a := SHA256([]byte("abc"))
	b := SHA256([]byte("abc"))
	c := SHA256([]byte("abd"))
	if len(a) != 32 || !bytes.Equal(a, b) || bytes.Equal(a, c) {
		t.Fatal("SHA256 结果异常")
	}
}

func TestNilObjectStoreIsSafe(t *testing.T) {
	var o *ObjectStore
	if o.Root() != "" {
		t.Fatal("nil Root 应为空")
	}
	if o.Exists("a") {
		t.Fatal("nil Exists 应为 false")
	}
	if _, err := o.Get("a"); !errors.Is(err, ErrObjectStoreNil) {
		t.Fatalf("nil Get 应返回 ErrObjectStoreNil，得到 %v", err)
	}
	if err := o.Put("a", nil); !errors.Is(err, ErrObjectStoreNil) {
		t.Fatalf("nil Put 应返回 ErrObjectStoreNil，得到 %v", err)
	}
}
