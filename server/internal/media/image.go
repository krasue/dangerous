package media

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // 注册 GIF 解码器
	_ "image/jpeg" // 注册 JPEG 解码器 / 编码器
	_ "image/png"  // 注册 PNG 解码器

	// 下面三个格式必须显式空白导入：image.DecodeConfig / image.Decode 只认
	// 「被 init() 注册过」的格式。bmp / tiff 此前是 imaging 间接注册的，换掉
	// imaging 就会静默失效；webp 则完全没有别处注册，不导入就永远认不出。
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	"github.com/disintegration/imaging"
)

var (
	// ErrInvalidImage 表示非图片 / 损坏 / 不支持的格式。
	ErrInvalidImage = errors.New("invalid image")
	// ErrImageTooLarge 表示原图体积或边长超限。
	ErrImageTooLarge = errors.New("image too large")
	// ErrImageFormat 表示格式能探测出来、但在白名单之外。
	ErrImageFormat = errors.New("unsupported image format")
	// ErrUnsupportedFormat 表示连格式都探测不出来（HEIC / HEIF / AVIF / 损坏的文件）。
	//
	// 与 ErrImageFormat 分开是为了让 handler 给出两个不同错误码：
	//   ErrInvalidImage（解码阶段坏了）      → invalid_image
	//   ErrUnsupportedFormat / ErrImageFormat → unsupported_image_format
	// 用户看到「格式不支持，请换 JPG/PNG/GIF/WebP」比「图片格式不支持或已损坏」
	// 更知道自己下一步该做什么。
	ErrUnsupportedFormat = errors.New("unrecognized image format")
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

// DecodedImage 是解码与标准化后的结果。
//
// Bytes 是「准备入库 / 入密文」的字节，可能是三种东西：
//   - 统一重编码后的 JPEG（最常见）；
//   - 原样透传的 JPEG（前端已压到目标规格）；
//   - 原样透传的 GIF / PNG（GIF 保动画、PNG 保透明）。
//
// 调用方必须用 Mime 决定 Content-Type —— 早期版本把 Content-Type 硬编码成
// image/jpeg，GIF 透传后会以错误的 MIME 下发。Original 永远是输入原字节，
// 只用于 SHA256 幂等重传，不下发。
type DecodedImage struct {
	Bytes    []byte
	Width    int
	Height   int
	Mime     string // image/jpeg / image/png / image/gif / image/webp / image/bmp / image/tiff
	Original []byte // 原图字节（仅用于 SHA256 幂等重传，不下发）
}

// allowedFormats 是允许的输入格式。
//
// 客户端（web/src/upload.ts）已经把所有入口归一化成 JPEG / PNG / GIF 三选一，
// 这里仍然广收 webp / bmp / tiff：非浏览器客户端、脚本直连 API、以及
// 老版本前端都可能直接抛原图上来，被 400 拒掉纯属自找麻烦 —— 解码器本来就有。
var allowedFormats = map[string]bool{
	"jpeg": true, "png": true, "gif": true,
	"webp": true, "bmp": true, "tiff": true,
}

// formatMime 把 image.DecodeConfig 认出的格式名映射成 MIME。
// 未知格式回落到 image/jpeg（调用方只在白名单内调用它）。
func formatMime(format string) string {
	switch format {
	case "jpeg":
		return "image/jpeg"
	case "png":
		return "image/png"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	case "bmp":
		return "image/bmp"
	case "tiff":
		return "image/tiff"
	default:
		return "image/jpeg"
	}
}

// DecodeAutoOrient 校验格式 / 体积 / 边长，解码并按 EXIF Orientation 自动旋正。
// 竖拍不会横躺；输入超过 maxBytes 或长边超过 maxSide 返回 ErrImageTooLarge。
//
// 分支顺序（不能乱）：
//  1. GIF —— 永远原样透传。解码再编码只剩第一帧，用户存的动图会变静图；
//  2. PNG 达标 —— 原样透传，保住 alpha 通道（转 JPEG 会把透明区刷成白底）；
//  3. JPEG 达标且不带旋转 —— 原样透传（避免重编码把体积顶大）；
//  4. 其余 —— 解码 + 等比缩到 maxSide + 统一 JPEG。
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
		// 探测不出格式：HEIC/HEIF/AVIF、被截断的文件、纯文本改名成 .jpg 都走这里。
		return nil, fmt.Errorf("%w: %v", ErrUnsupportedFormat, err)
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

	// GIF 动图：始终原样透传，不解码不缩放。任何重编码都会把多帧压成单帧。
	if format == "gif" {
		return &DecodedImage{
			Bytes: data, Width: cfg.Width, Height: cfg.Height,
			Mime: formatMime(format), Original: data,
		}, nil
	}

	// PNG 达标：原样透传，保住透明通道。
	if format == "png" && cfg.Width <= maxSide && cfg.Height <= maxSide {
		return &DecodedImage{
			Bytes: data, Width: cfg.Width, Height: cfg.Height,
			Mime: formatMime(format), Original: data,
		}, nil
	}

	// 已经是「能直接用的 JPEG」就原样放行：格式是 JPEG、长边没超、且不带
	// EXIF 旋转。前端会先压到 1600/≤900KB 再传，这里再解码重编码一次会把
	// 体积反而顶大（实测 900KB → 1.19MB），存储和每次下发都亏。
	if format == "jpeg" && cfg.Width <= maxSide && cfg.Height <= maxSide {
		if orientation, ok := jpegOrientation(data); ok && orientation == 1 {
			return &DecodedImage{
				Bytes: data, Width: cfg.Width, Height: cfg.Height,
				Mime: formatMime(format), Original: data,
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
	return &DecodedImage{
		Bytes: jpegBytes, Width: w, Height: h,
		Mime: "image/jpeg", Original: data,
	}, nil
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
