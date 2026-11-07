// Package media 提供本地内容寻址对象存储与过期清理。
// 头像以明文 JPEG 落盘；聊天图片以 MessageCipher 密文落盘。对象根目录下只有
// 白名单相对路径可访问，绝不拼接用户可控的绝对路径或 .. 片段。
package media

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	// ErrInvalidObjectPath 表示对象相对路径未通过白名单校验（含目录穿越尝试）。
	ErrInvalidObjectPath = errors.New("invalid object path")
	// ErrObjectNotFound 表示对象不存在。
	ErrObjectNotFound = errors.New("object not found")
	// ErrObjectStoreNil 表示在 nil *ObjectStore 上调用方法。
	ErrObjectStoreNil = errors.New("object store is not initialized")
)

// objectSegment 限定单段路径字符：必须以字母/数字开头，其后允许字母数字与 . _ -。
// 由此天然排除 "." / ".." / 空段 / 反斜杠 / NUL / 绝对路径等穿越形态。
var objectSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

const maxObjectPathLen = 512

// ValidateObjectPath 校验并返回规范化后的对象相对路径。
// 允许形如 avatars/12/abc.jpg、images/2026/11/blob_1.bin 的多段路径；
// 任何绝对路径、Windows 分隔符、控制字符、点段都一律拒绝。
func ValidateObjectPath(rel string) (string, error) {
	if rel == "" {
		return "", fmt.Errorf("%w: empty path", ErrInvalidObjectPath)
	}
	if len(rel) > maxObjectPathLen {
		return "", fmt.Errorf("%w: path too long", ErrInvalidObjectPath)
	}
	if strings.HasPrefix(rel, "/") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: absolute path", ErrInvalidObjectPath)
	}
	if strings.Contains(rel, `\`) || strings.ContainsRune(rel, 0) {
		return "", fmt.Errorf("%w: illegal separator", ErrInvalidObjectPath)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: empty or dot segment", ErrInvalidObjectPath)
		}
		if !objectSegment.MatchString(seg) {
			return "", fmt.Errorf("%w: illegal segment", ErrInvalidObjectPath)
		}
	}
	return filepath.FromSlash(rel), nil
}

// SHA256 返回明文字节的 SHA-256 摘要，供上传幂等重传与列 sha256 复用。
func SHA256(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}

// ObjectStore 是根目录受限的本地对象存储。零值不可用，须经 NewObjectStore 构造。
type ObjectStore struct {
	root string // 绝对路径，已 Clean
}

// NewObjectStore 解析并创建根目录，且以探针文件校验其可写。
// 启动时校验失败会直接返回错误，由 main 终止启动（避免运行期才发现不可写）。
func NewObjectStore(root string) (*ObjectStore, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("DANGEROUS_OBJECT_DIR is empty")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve object dir: %w", err)
	}
	abs = filepath.Clean(abs)
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, fmt.Errorf("create object dir: %w", err)
	}
	probe, err := os.CreateTemp(abs, ".writecheck-*")
	if err != nil {
		return nil, fmt.Errorf("object dir is not writable: %w", err)
	}
	probeName := probe.Name()
	if _, err := probe.Write([]byte{0}); err != nil {
		_ = probe.Close()
		_ = os.Remove(probeName)
		return nil, fmt.Errorf("object dir is not writable: %w", err)
	}
	if err := probe.Close(); err != nil {
		_ = os.Remove(probeName)
		return nil, fmt.Errorf("object dir is not writable: %w", err)
	}
	if err := os.Remove(probeName); err != nil {
		return nil, fmt.Errorf("object dir is not writable: %w", err)
	}
	return &ObjectStore{root: abs}, nil
}

// Root 返回对象根目录的绝对路径（只读，不暴露给用户）。
func (o *ObjectStore) Root() string {
	if o == nil {
		return ""
	}
	return o.root
}

// resolve 把白名单相对路径解析到根目录下的绝对路径，并二次确认未越界。
func (o *ObjectStore) resolve(rel string) (string, error) {
	if o == nil {
		return "", ErrObjectStoreNil
	}
	clean, err := ValidateObjectPath(rel)
	if err != nil {
		return "", err
	}
	full := filepath.Join(o.root, clean)
	back, err := filepath.Rel(o.root, full)
	if err != nil || back == ".." || strings.HasPrefix(back, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("%w: escaped root", ErrInvalidObjectPath)
	}
	return full, nil
}

// FullPath 返回对象在磁盘上的绝对路径（仅供内部审计/清理使用，不下发客户端）。
func (o *ObjectStore) FullPath(rel string) (string, error) { return o.resolve(rel) }

// Put 以「同目录临时文件 + Sync + Rename」原子写入，避免半写文件被读到。
func (o *ObjectStore) Put(rel string, data []byte) error {
	full, err := o.resolve(rel)
	if err != nil {
		return err
	}
	dir := filepath.Dir(full)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create object subdir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".obj-*")
	if err != nil {
		return fmt.Errorf("create temp object: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp object: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp object: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp object: %w", err)
	}
	if err := os.Rename(tmpName, full); err != nil {
		return fmt.Errorf("rename object: %w", err)
	}
	if err := os.Chmod(full, 0o640); err != nil {
		return fmt.Errorf("chmod object: %w", err)
	}
	return nil
}

// Get 读取对象内容；不存在时返回 ErrObjectNotFound。
func (o *ObjectStore) Get(rel string) ([]byte, error) {
	full, err := o.resolve(rel)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(full)
	if os.IsNotExist(err) {
		return nil, ErrObjectNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read object: %w", err)
	}
	return data, nil
}

// Exists 判断对象是否存在（路径非法一律视为不存在）。
func (o *ObjectStore) Exists(rel string) bool {
	full, err := o.resolve(rel)
	if err != nil {
		return false
	}
	_, err = os.Stat(full)
	return err == nil
}

// Delete 删除对象；对象不存在视为成功（幂等，便于清理任务重试）。
func (o *ObjectStore) Delete(rel string) error {
	full, err := o.resolve(rel)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("delete object: %w", err)
	}
	return nil
}
