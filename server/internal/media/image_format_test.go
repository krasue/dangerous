package media

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"testing"
)

// flatImage 造一张纯色 RGBA 图（宽度 / 高度由调用方决定）。
func flatImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			// 半透明，用来验证「透传」不是「转 JPEG 后白底」
			img.SetRGBA(x, y, color.RGBA{R: 12, G: 200, B: 90, A: 96})
		}
	}
	return img
}

// encodePNG 编码一张 w×h 的 PNG。
func encodePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, flatImage(w, h)); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// encodeGIF 编码一张 w×h 的单帧 GIF（多帧与单帧在 DecodeConfig 路径上一致）。
func encodeGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{
		color.RGBA{R: 12, G: 200, B: 90, A: 255},
		color.RGBA{R: 0, G: 0, B: 0, A: 255},
	}
	img := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if (x+y)%2 == 0 {
				img.SetColorIndex(x, y, 1)
			}
		}
	}
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return buf.Bytes()
}

// PNG 保透明：达标就原样透传，字节必须与输入完全相同。
func TestDecodeAutoOrientPassesThroughPNG(t *testing.T) {
	p := NewImageProc()
	in := encodePNG(t, 1, 1)
	out, err := p.DecodeAutoOrient(in, MaxImageSourceBytes, ImageMaxSide)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Mime != "image/png" {
		t.Errorf("PNG 透传 Mime 应为 image/png，得到 %q", out.Mime)
	}
	if !bytes.Equal(out.Bytes, in) {
		t.Fatalf("PNG 被重编码：%d → %d 字节（透明区会被刷白）", len(in), len(out.Bytes))
	}
	if !bytes.Equal(out.Original, in) {
		t.Error("Original 必须是原图字节（幂等 SHA256 依赖它）")
	}
	if out.Width != 1 || out.Height != 1 {
		t.Errorf("尺寸应为 1x1，得到 %dx%d", out.Width, out.Height)
	}
}

// GIF 保动画：始终原样透传，绝不重编码。
func TestDecodeAutoOrientPassesThroughGIF(t *testing.T) {
	p := NewImageProc()
	in := encodeGIF(t, 8, 6)
	out, err := p.DecodeAutoOrient(in, MaxImageSourceBytes, ImageMaxSide)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Mime != "image/gif" {
		t.Errorf("GIF 透传 Mime 应为 image/gif，得到 %q", out.Mime)
	}
	if !bytes.Equal(out.Bytes, in) {
		t.Fatalf("GIF 被重编码：%d → %d 字节（动画会丢帧）", len(in), len(out.Bytes))
	}
	if out.Width != 8 || out.Height != 6 {
		t.Errorf("尺寸应为 8x6，得到 %dx%d", out.Width, out.Height)
	}
}

// 长边超标的 PNG 必须降级成 JPEG（不能透传一张 4000px 宽的图）。
func TestDecodeAutoOrientTranscodesOversizedPNG(t *testing.T) {
	p := NewImageProc()
	in := encodePNG(t, 4000, 10)
	out, err := p.DecodeAutoOrient(in, MaxImageSourceBytes, 1920)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Mime != "image/jpeg" {
		t.Errorf("超长边 PNG 应转码为 JPEG，得到 Mime=%q", out.Mime)
	}
	if bytes.Equal(out.Bytes, in) {
		t.Error("超长边 PNG 不能透传")
	}
	if out.Width != 1920 {
		t.Errorf("长边应缩到 1920，得到 %d", out.Width)
	}
	if out.Height < 1 {
		t.Errorf("高度不应被压成 0，得到 %d", out.Height)
	}
}

// 探测不出格式（HEIC 的 ftyp box 开头）必须返回 ErrUnsupportedFormat 且不 panic。
func TestDecodeAutoOrientRejectsUnknownHeader(t *testing.T) {
	p := NewImageProc()
	// 24 字节的 ISOBMFF 头：size + "ftypheic"，之后随便补一点内容。
	in := []byte{
		0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'h', 'e', 'i', 'c',
		0x00, 0x00, 0x00, 0x00, 'm', 'i', 'f', '1', 'h', 'e', 'i', 'c',
	}
	_, err := p.DecodeAutoOrient(in, MaxImageSourceBytes, ImageMaxSide)
	if !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("应返回 ErrUnsupportedFormat，得到 %v", err)
	}
}

// 纯垃圾字节同样归到 ErrUnsupportedFormat（不是 panic、不是 ErrInvalidImage）。
func TestDecodeAutoOrientRejectsGarbage(t *testing.T) {
	p := NewImageProc()
	_, err := p.DecodeAutoOrient([]byte("这不是图片，只是一段中文文本"), MaxImageSourceBytes, ImageMaxSide)
	if !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("应返回 ErrUnsupportedFormat，得到 %v", err)
	}
}

// JPEG 快路径不能被新加的 GIF/PNG 分支挤掉（回归测试）。
func TestDecodeAutoOrientJPEGStillPassesThrough(t *testing.T) {
	p := NewImageProc()
	in := baseJPEG(t, 64, 48)
	out, err := p.DecodeAutoOrient(in, MaxImageSourceBytes, ImageMaxSide)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Mime != "image/jpeg" {
		t.Errorf("JPEG 透传 Mime 应为 image/jpeg，得到 %q", out.Mime)
	}
	if !bytes.Equal(out.Bytes, in) {
		t.Fatalf("已达标 JPEG 被重编码：%d → %d 字节", len(in), len(out.Bytes))
	}
}

// 白名单必须真的收下 webp / bmp / tiff（客户端归一化之外的第二道口子）。
func TestAllowedFormatsCoverWidenedList(t *testing.T) {
	for _, f := range []string{"jpeg", "png", "gif", "webp", "bmp", "tiff"} {
		if !allowedFormats[f] {
			t.Errorf("允许格式应包含 %q", f)
		}
	}
	if allowedFormats["heic"] {
		t.Error("heic 不该在白名单里（Go 没有 HEIC 解码器）")
	}
	if got := formatMime("webp"); got != "image/webp" {
		t.Errorf("formatMime(webp) 应为 image/webp，得到 %q", got)
	}
	if got := formatMime("unknown-format"); got != "image/jpeg" {
		t.Errorf("未知格式应回落 image/jpeg，得到 %q", got)
	}
}
