package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qclaw/dangerous/internal/store"
)

// imageMimeOf 是「照片/动图下载 Content-Type」的唯一口径：
// GIF/PNG 透传上线后，写端（InsertImageBlob 的 mime 列）与读端（这里）必须一致，
// 否则动图会以 image/jpeg 下发、<img> 里不动。这里用纯内存断言把白名单与回落钉死。
func TestImageMimeOf(t *testing.T) {
	cases := []struct {
		name string
		mime string
		want string
	}{
		{"jpeg", "image/jpeg", "image/jpeg"},
		{"png", "image/png", "image/png"},
		{"gif 透传（保动画）", "image/gif", "image/gif"},
		{"webp", "image/webp", "image/webp"},
		{"bmp", "image/bmp", "image/bmp"},
		{"tiff", "image/tiff", "image/tiff"},
		{"历史行 mime 为空", "", "image/jpeg"},
		{"非图片类型", "text/html", "image/jpeg"},
		{"图片但不在白名单（svg）", "image/svg+xml", "image/jpeg"},
	}
	for _, c := range cases {
		got := imageMimeOf(store.ImageBlobRow{Mime: c.mime})
		if got != c.want {
			t.Errorf("%s: imageMimeOf(%q) = %q，应为 %q", c.name, c.mime, got, c.want)
		}
	}
}

// handleGetImage 的最后一行是 writeBinary(..., imageMimeOf(b), plain)。
// 这里复现那一行，断言 GIF 的下载头真的是 image/gif，空 mime 回落 image/jpeg。
func TestImageDownloadContentTypeFollowsBlobMime(t *testing.T) {
	cases := []struct {
		name string
		mime string
		want string
	}{
		{"GIF 动图", "image/gif", "image/gif"},
		{"PNG 透明图", "image/png", "image/png"},
		{"普通 JPEG", "image/jpeg", "image/jpeg"},
		{"空 mime 回落", "", "image/jpeg"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		writeBinary(rec, http.StatusOK, imageMimeOf(store.ImageBlobRow{Mime: c.mime}), []byte("GIF89a"))
		if got := rec.Header().Get("Content-Type"); got != c.want {
			t.Errorf("%s: Content-Type = %q，应为 %q", c.name, got, c.want)
		}
		// 聊天图片必须 private, no-store：不能让中间层缓存解密后的明文。
		if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Errorf("%s: Cache-Control = %q", c.name, got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: 缺 nosniff，得到 %q", c.name, got)
		}
	}
}
