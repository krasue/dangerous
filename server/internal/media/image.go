package media

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // 注册 GIF 解码器
	_ "image/jpeg" // 注册 JPEG 解码器 / 编码器
	_ "image/png"  // 注册 PNG 解码器

	"github.com/disintegration/imaging"
)

var (
	// ErrInvalidImage 表示非图片 / 损坏 / 不支持的格式。
	ErrInvalidImage = errors.New("invalid image")
	// ErrImageTooLarge 表示原图体积或边长超限。
	ErrImageTooLarge = errors.New("image too large")
	// ErrImageFormat 表示格式不在 JPEG/PNG/GIF 白名单内。
	ErrImageFormat = errors.New("unsupported image format")
)

const (
	// MaxAvatarSourceBytes / MaxImageSourceBytes 是上传原图上限（10 MiB），
	// 由 httpapi 的 MaxBytesReader 先做硬拦截，这里做二次防御。
	MaxAvatarSourceBytes = 10 << 20
	MaxImageSourceBytes  = 10 << 20
	// AvatarMaxSide / ImageMaxSide 是解码后长边上限。
	AvatarMaxSide = 1024
	ImageMaxSide  = 1920
	// AvatarSize 是头像主图边长（256），另两档 128 / 64 实时缩放。
	AvatarSize   = 256
	avatarSizeSm = 128
	avatarSizeXs = 64

	// CoverMaxWidth / CoverMaxSide 是朋友圈封面的落库规格（v0.11.0）：
	// 宽度压到 1080（@2x 下足够铺满 540pt 宽屏），长边不超过 2400 挡住
	// 「360×20000 的竖长条」这类会把解码内存放大的输入。
	CoverMaxWidth = 1080
	CoverMaxSide  = 2400

	jpegQuality = 82
)

// ImageProc 是无状态图片编解码原语（B8）：EXIF 自动旋正 + 统一 JPEG + 缩放。
type ImageProc struct{}

// NewImageProc 构造处理器。
func NewImageProc() *ImageProc { return &ImageProc{} }

// DecodedImage 是解码与标准化后的结果。Bytes 为统一 JPEG（明文），
// 调用方据此算 SHA256、用 MessageCipher 加密成密文后写对象存储。
type DecodedImage struct {
	Bytes    []byte
	Width    int
	Height   int
	Original []byte // 原图字节（仅用于 SHA256 幂等重传，不下发）
}

// allowedFormats 是允许的输入格式（WebP 由前端 canvas 转 JPEG 后再传，服务端无需解码）。
var allowedFormats = map[string]bool{
	"jpeg": true, "png": true, "gif": true,
}

// DecodeAutoOrient 校验格式 / 体积 / 边长，解码并按 EXIF Orientation 自动旋正。
// 竖拍不会横躺；输入超过 maxBytes 或长边超过 maxSide 返回 ErrImageTooLarge。
func (p *ImageProc) DecodeAutoOrient(data []byte, maxBytes, maxSide int) (*DecodedImage, error) {
	if p == nil || len(data) == 0 {
		return nil, ErrInvalidImage
	}
	if maxBytes <= 0 {
		maxBytes = MaxImageSourceBytes
	}
	if maxSide <= 0 {
		maxSide = ImageMaxSide
	}
	if len(data) > maxBytes {
		return nil, ErrImageTooLarge
	}

	// 先只读元信息，避免为超大 / 非法输入分配完整像素缓冲。
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidImage, err)
	}
	if !allowedFormats[format] {
		return nil, fmt.Errorf("%w: %s", ErrImageFormat, format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, ErrInvalidImage
	}
	if cfg.Width > maxSide*4 || cfg.Height > maxSide*4 {
		return nil, ErrImageTooLarge
	}

	// 已经是「能直接用的 JPEG」就原样放行：格式是 JPEG、长边没超、且不带
	// EXIF 旋转。前端会先压到 1600/≤900KB 再传，这里再解码重编码一次会把
	// 体积反而顶大（实测 900KB → 1.19MB），存储和每次下发都亏。
	if format == "jpeg" && cfg.Width <= maxSide && cfg.Height <= maxSide {
		if orientation, ok := jpegOrientation(data); ok && orientation == 1 {
			return &DecodedImage{
				Bytes: data, Width: cfg.Width, Height: cfg.Height, Original: data,
			}, nil
		}
	}

	img, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidImage, err)
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, ErrInvalidImage
	}
	// 长边限制：等比缩小，不改变宽高比。
	if w > maxSide || h > maxSide {
		img = imaging.Fit(img, maxSide, maxSide, imaging.Lanczos)
		bounds = img.Bounds()
		w, h = bounds.Dx(), bounds.Dy()
	}

	jpegBytes, err := p.ToJPEG(img, jpegQuality)
	if err != nil {
		return nil, err
	}
	return &DecodedImage{Bytes: jpegBytes, Width: w, Height: h, Original: data}, nil
}

// Resize 等比缩放至不超过 size×size（头像 128 / 64 档实时生成）。
func (p *ImageProc) Resize(img image.Image, size int) image.Image {
	if img == nil || size <= 0 {
		return img
	}
	return imaging.Fit(img, size, size, imaging.Lanczos)
}

// ResizeBytes 把 JPEG 字节解码并缩放到指定档位，重新编码为 JPEG。
func (p *ImageProc) ResizeBytes(jpegData []byte, size int) ([]byte, error) {
	if size <= 0 {
		return nil, errors.New("invalid size")
	}
	img, err := imaging.Decode(bytes.NewReader(jpegData))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidImage, err)
	}
	return p.ToJPEG(p.Resize(img, size), jpegQuality)
}

// ToJPEG 统一编码为 JPEG（头像明文 / 图片密文前的明文字节）。
func (p *ImageProc) ToJPEG(img image.Image, quality int) ([]byte, error) {
	if img == nil {
		return nil, ErrInvalidImage
	}
	if quality <= 0 || quality > 100 {
		quality = jpegQuality
	}
	var buf bytes.Buffer
	if err := imaging.Encode(&buf, img, imaging.JPEG, imaging.JPEGQuality(quality)); err != nil {
		return nil, fmt.Errorf("encode jpeg: %w", err)
	}
	return buf.Bytes(), nil
}

// FitWidthBytes 按宽度等比缩放（不裁切、不改变宽高比），用于朋友圈封面。
//
// 与 ResizeBytes 的区别：那个是「塞进 size×size 的方框」，宽图会被压成一张
// 小图；封面要的是「宽度对齐、高度随原图比例」，所以单独走一条。
// 已经不比 maxWidth 宽时原样返回，避免无意义的二次编码。
func (p *ImageProc) FitWidthBytes(jpegData []byte, maxWidth int) ([]byte, int, int, error) {
	if maxWidth <= 0 {
		return nil, 0, 0, errors.New("invalid width")
	}
	img, err := imaging.Decode(bytes.NewReader(jpegData))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("%w: %v", ErrInvalidImage, err)
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, 0, 0, ErrInvalidImage
	}
	if w > maxWidth {
		img = imaging.Resize(img, maxWidth, 0, imaging.Lanczos)
		b = img.Bounds()
		w, h = b.Dx(), b.Dy()
	}
	out, err := p.ToJPEG(img, jpegQuality)
	if err != nil {
		return nil, 0, 0, err
	}
	return out, w, h, nil
}

// AvatarSizes 返回头像三档边长（256 主图 + 128 / 64）。
func AvatarSizes() [3]int { return [3]int{AvatarSize, avatarSizeSm, avatarSizeXs} }

// NormalizeAvatarSize 把 query 的 size 归一到 256/128/64，非法返回 0。
func NormalizeAvatarSize(size int) int {
	switch size {
	case AvatarSize, avatarSizeSm, avatarSizeXs:
		return size
	default:
		return 0
	}
}
