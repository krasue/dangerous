package media

import (
	"bytes"
	"encoding/binary"
	"image/color"
	"testing"

	"github.com/disintegration/imaging"
)

// baseJPEG 生成一张最小可用的 JPEG。
func baseJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := imaging.New(w, h, color.RGBA{R: 200, G: 40, B: 40, A: 255})
	var buf bytes.Buffer
	if err := imaging.Encode(&buf, img, imaging.JPEG); err != nil {
		t.Fatalf("encode: %v", err)
	}
	return buf.Bytes()
}

// jpegWithOrientation 往 JPEG 的 SOI 之后插一段只含 Orientation 的 APP1，
// orient=0 表示不插（模拟前端 canvas 的产物）。
func jpegWithOrientation(t *testing.T, orient uint16) []byte {
	t.Helper()
	base := baseJPEG(t, 48, 32)
	if orient == 0 {
		return base
	}
	tiff := make([]byte, 8)
	copy(tiff, "II")
	binary.LittleEndian.PutUint16(tiff[2:], 42)
	binary.LittleEndian.PutUint32(tiff[4:], 8) // IFD0 紧跟在 header 后

	ifd := make([]byte, 2+12+4)
	binary.LittleEndian.PutUint16(ifd[0:], 1)      // 1 个条目
	binary.LittleEndian.PutUint16(ifd[2:], 0x0112) // Orientation
	binary.LittleEndian.PutUint16(ifd[4:], 3)      // SHORT
	binary.LittleEndian.PutUint32(ifd[6:], 1)      // count
	binary.LittleEndian.PutUint16(ifd[10:], orient)

	body := append([]byte("Exif\x00\x00"), append(tiff, ifd...)...)
	segLen := len(body) + 2
	app1 := []byte{0xFF, 0xE1, byte(segLen >> 8), byte(segLen)}
	app1 = append(app1, body...)

	out := make([]byte, 0, len(base)+len(app1))
	out = append(out, base[:2]...)
	out = append(out, app1...)
	out = append(out, base[2:]...)
	return out
}

func TestJPEGOrientation(t *testing.T) {
	if got, ok := jpegOrientation(baseJPEG(t, 40, 30)); !ok || got != 1 {
		t.Errorf("无 EXIF 的 JPEG 应为 1/true，得到 %d/%v", got, ok)
	}
	for _, want := range []int{1, 3, 6, 8} {
		got, ok := jpegOrientation(jpegWithOrientation(t, uint16(want)))
		if !ok || got != want {
			t.Errorf("orientation=%d 解析为 %d/%v", want, got, ok)
		}
	}
	if _, ok := jpegOrientation([]byte("not a jpeg")); ok {
		t.Error("非 JPEG 输入必须返回 ok=false，让调用方走重编码")
	}
	if _, ok := jpegOrientation([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x02}); ok {
		t.Error("APP1 长度为 2（空段）应判为不可解析")
	}
}

// 核心契约：前端压好的 JPEG 原样入库，不再被服务端重编码顶大。
func TestDecodeAutoOrientPassesThroughReadyJPEG(t *testing.T) {
	p := NewImageProc()
	in := jpegWithOrientation(t, 0)
	out, err := p.DecodeAutoOrient(in, MaxImageSourceBytes, ImageMaxSide)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !bytes.Equal(out.Bytes, in) {
		t.Fatalf("已达标 JPEG 被重编码：%d → %d 字节", len(in), len(out.Bytes))
	}
	if out.Width != 48 || out.Height != 32 {
		t.Errorf("尺寸不应变化，得到 %dx%d", out.Width, out.Height)
	}
	if !bytes.Equal(out.Original, in) {
		t.Error("Original 必须是原图字节（幂等 SHA256 依赖它）")
	}
}

// 带 EXIF 旋转的图必须走解码旋正，不能透传——透传会让图片躺倒。
func TestDecodeAutoOrientRotatesEXIF(t *testing.T) {
	p := NewImageProc()
	in := jpegWithOrientation(t, 6)
	out, err := p.DecodeAutoOrient(in, MaxImageSourceBytes, ImageMaxSide)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if bytes.Equal(out.Bytes, in) {
		t.Fatal("orientation=6 的图被原样放行，图片会横躺")
	}
	// 90° 旋正后宽高互换。
	if out.Width != 32 || out.Height != 48 {
		t.Errorf("旋正后应为 32x48，得到 %dx%d", out.Width, out.Height)
	}
}

// 长边超过上限仍要缩，不能因为「是 JPEG」就跳过。
func TestDecodeAutoOrientResizesOversizedJPEG(t *testing.T) {
	p := NewImageProc()
	in := baseJPEG(t, 240, 160)
	out, err := p.DecodeAutoOrient(in, MaxImageSourceBytes, 100)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Width != 100 || out.Height != 66 {
		t.Errorf("应等比缩到 100x66，得到 %dx%d", out.Width, out.Height)
	}
	if bytes.Equal(out.Bytes, in) {
		t.Error("超限图片不能透传")
	}
}

// 体积超限仍然拦。
func TestDecodeAutoOrientRejectsOversizedBytes(t *testing.T) {
	p := NewImageProc()
	if _, err := p.DecodeAutoOrient(baseJPEG(t, 40, 30), 100, ImageMaxSide); err != ErrImageTooLarge {
		t.Errorf("应返回 ErrImageTooLarge，得到 %v", err)
	}
}
