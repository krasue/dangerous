package media

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/disintegration/imaging"
)

// 本文件钉住 v0.55 的根因：**`DecodedImage.Original` 与 `DecodedImage.Bytes`
// 不是同一份字节**，所以 `SHA256(Original)` 不是「落盘那份字节的摘要」。
//
// 背景（生产事故）：n1 上「从邻居拉字节」的路径自 v0.27.0 起**一次都没成功过**，
// 同一个 blob 每 5 分钟报一次「回源摘要不符」，累计 1307 次。原因不是图坏了，
// 而是元数据里的 sha256 记的是**上传用户的原图**，回源拿到的是**重编码后**的
// 字节 —— 这两个摘要只在「原样透传」的分支里才相等。
//
// 这些用例全部只依赖 media 包本身（无 DB、无网络），跑不跑 PG 都必跑。

// bigJPEG 造一张「长边超过 ImageMaxSide」的 JPEG —— 它必然落进
// DecodeAutoOrient 的第 4 个分支（解码 + 等比缩放 + 统一 JPEG 重编码）。
func bigJPEG(t *testing.T) []byte {
	t.Helper()
	w, h := ImageMaxSide+200, ImageMaxSide/2
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			// 渐变 + 棋盘：纯色图会被 JPEG 压得几乎无差，渐变才逼出真实体积。
			v := uint8((x*7 + y*13) % 256)
			if (x/8+y/8)%2 == 0 {
				v = 255 - v
			}
			img.Set(x, y, color.RGBA{R: v, G: uint8(x % 256), B: uint8(y % 256), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := imaging.Encode(&buf, img, imaging.JPEG, imaging.JPEGQuality(95)); err != nil {
		t.Fatalf("造测试图失败：%v", err)
	}
	return buf.Bytes()
}

// bigPNG 造一张「长边超过 ImageMaxSide」的 PNG。注意 PNG 只有在**达标**时才
// 透传；不达标会走第 4 分支被转成 JPEG。这里用它验证「缩放后必然是 JPEG」。
func bigPNG(t *testing.T) []byte {
	t.Helper()
	w, h := ImageMaxSide+200, ImageMaxSide/2
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 128, A: uint8(200 + (x+y)%56)})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("造测试 PNG 失败：%v", err)
	}
	return buf.Bytes()
}

// TestDecodeAutoOrientReencodesSoOriginalDigestDiffers 是**根因的正面证明**：
// 一张会被重编码的图，Original 与 Bytes 的 SHA256 **必须不同**。
//
// 这条断言若变红，说明 DecodeAutoOrient 的第 4 分支消失了（原样透传一切），
// 那时「用 Original 的摘要当落盘摘要」才可能是对的 —— 在那之前它一定是错的。
func TestDecodeAutoOrientReencodesSoOriginalDigestDiffers(t *testing.T) {
	p := NewImageProc()
	for _, tc := range []struct {
		name  string
		build func(*testing.T) []byte
	}{
		{"超长边JPEG", bigJPEG},
		{"超长边PNG", bigPNG},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := tc.build(t)
			out, err := p.DecodeAutoOrient(src, MaxImageSourceBytes, ImageMaxSide)
			if err != nil {
				t.Fatalf("DecodeAutoOrient 失败：%v", err)
			}
			origSum := SHA256(out.Original)
			storedSum := SHA256(out.Bytes)
			if bytes.Equal(origSum, storedSum) {
				t.Fatalf("这张图被重编码过，Original 与 Bytes 的摘要却相同（%x）——"+
					"根因假设需要复查：要么这条分支已改成透传，要么测试图没落进重编码分支", origSum)
			}
			// 再钉一层：重编码后 MIME 必为 JPEG，且宽高比被等比保留。
			if out.Mime != "image/jpeg" {
				t.Fatalf("重编码分支的 MIME 应为 image/jpeg，实际 %q", out.Mime)
			}
			if out.Width > ImageMaxSide || out.Height > ImageMaxSide {
				t.Fatalf("缩放后长边仍超过 %d：%dx%d", ImageMaxSide, out.Width, out.Height)
			}
		})
	}
}

// TestDecodeAutoOrientPassthroughDigestsMatch 是根因的**反面**：
// 三条透传分支（GIF / 达标 PNG / 达标无旋转 JPEG）里 Original 与 Bytes 是
// 同一份字节，摘要必然相同。
//
// 这条用例存在的意义：解释「为什么这个 bug 能藏 28 个版本」—— 前端会把图
// 压到 1600 以内再传，绝大多数图片正好走佳 JPEG 透传，摘要一直是对的；
// 只有超规格 / 带 EXIF 旋转 / 需要转格式的少数图片会撞上。
func TestDecodeAutoOrientPassthroughDigestsMatch(t *testing.T) {
	p := NewImageProc()

	// 小 JPEG（边长达标、无 EXIF 旋转）→ 原样透传。
	small := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := 0; y < 48; y++ {
		for x := 0; x < 64; x++ {
			small.Set(x, y, color.RGBA{R: uint8(x * 4), G: uint8(y * 5), B: 90, A: 255})
		}
	}
	var jb bytes.Buffer
	if err := imaging.Encode(&jb, small, imaging.JPEG, imaging.JPEGQuality(85)); err != nil {
		t.Fatalf("造小 JPEG 失败：%v", err)
	}

	// 小 PNG（达标）→ 原样透传，保 alpha。
	var pb bytes.Buffer
	if err := png.Encode(&pb, small); err != nil {
		t.Fatalf("造小 PNG 失败：%v", err)
	}

	for _, tc := range []struct {
		name string
		src  []byte
		mime string
	}{
		{"达标JPEG", jb.Bytes(), "image/jpeg"},
		{"达标PNG", pb.Bytes(), "image/png"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := p.DecodeAutoOrient(tc.src, MaxImageSourceBytes, ImageMaxSide)
			if err != nil {
				t.Fatalf("DecodeAutoOrient 失败：%v", err)
			}
			if !bytes.Equal(out.Original, out.Bytes) {
				t.Fatalf("透传分支的 Original 与 Bytes 应是同一份字节，实际不同（%d vs %d 字节）",
					len(out.Original), len(out.Bytes))
			}
			if out.Mime != tc.mime {
				t.Fatalf("透传分支应保持 MIME %q，实际 %q", tc.mime, out.Mime)
			}
		})
	}
}
