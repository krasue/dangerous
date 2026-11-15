package httpapi

import (
	"os"
	"strings"
	"testing"
)

// 本文件钉住**写路径**：stored_sha256 必须来自 `decoded.Bytes`（落盘那份明文字节），
// 不能来自 `decoded.Original`（原图）。
//
// 为什么必须单独钉：上面那组 verifyFetchedBlob 用例只验**读**路径。
// 如果有人把上传侧改回 `media.SHA256(decoded.Original)`，所有读路径用例仍然全绿，
// 但线上会退化成「stored_sha256 = 原图摘要」—— 也就是 v0.55 修掉的那个 bug
// 换了个列名复活，而且**比原来更糟**：现在权威路径会严格比较，不符就**拒收**，
// 于是那张图会永久无法回源，连退化路径的「至少还能看」都没有。
//
// 为什么用源码守卫而不是真跑 handler：这四个 handler 都需要 DB + 对象存储 + KEK。
// 本仓对同类「顺序 / 取值来源」不变量一直用源码守卫（见 federation_blob_test.go）。

// uploadSites 是四个本地写入 image_blobs 的 handler 及其所在文件。
// 新增写入点时必须同步加进来，否则这里会变成一份不完整的清单。
//
// source 是「落盘摘要从哪来」那一行必须逐字出现的文本：
//   · 三个图片入口：`decoded.Bytes`（重编码之后的字节）；
//   · 语音入口：`data` 本身（语音不重编码，密文里就是它）。
// 分开写而不是统一成一条正则：语音那两个摘要**同源**这件事本身是个前提，
// 混进同一条断言里就看不见了。
var uploadSites = []struct {
	file   string
	fn     string
	source string
	assign string
}{
	{"media.go", "handleUploadImage", "storedSHA := media.SHA256(decoded.Bytes)", "StoredSHA256: storedSHA"},
	{"moments.go", "handleUploadMomentImage", "storedSHA := media.SHA256(decoded.Bytes)", "StoredSHA256: storedSHA"},
	{"articles.go", "handleUploadArticleImage", "storedSHA := media.SHA256(decoded.Bytes)", "StoredSHA256: storedSHA"},
	{"voices.go", "handleUploadVoice", "digest := media.SHA256(data)", "StoredSHA256: digest"},
}

// TestUploadWritesStoredDigestFromEncodedBytes 四个上传点都必须把
// **落盘那份明文字节**的摘要写进 stored_sha256。
func TestUploadWritesStoredDigestFromEncodedBytes(t *testing.T) {
	for _, site := range uploadSites {
		t.Run(site.file, func(t *testing.T) {
			src, err := os.ReadFile(site.file)
			if err != nil {
				t.Fatalf("读不到 %s：%v", site.file, err)
			}
			body := string(src)

			// ⓪ handler 还在（改了名字就要来改这张表，否则守卫会静默失效）。
			if sig := "func (app *App) " + site.fn + "("; !strings.Contains(body, sig) {
				t.Fatalf("🔴 %s 里找不到 %q —— handler 改名了？请同步更新 uploadSites 这张表", site.file, sig)
			}

			// ① 摘要的取值来源必须逐字对得上。
			if !strings.Contains(body, site.source) {
				t.Fatalf("🔴 %s 里没有 %q —— 落盘摘要的取值来源被改了？"+
					"（若改成了 decoded.Original，就是把 v0.55 修的 bug 换个列名复活）", site.file, site.source)
			}
			// ② 必须真的写进那一行。
			if !strings.Contains(body, site.assign) {
				t.Fatalf("🔴 %s 里没有 %q —— 这一行会永远走退化路径", site.file, site.assign)
			}
			// ③ 反向断言：不允许出现「把原图摘要赋给 storedSHA」这种半改法。
			if bad := "storedSHA := media.SHA256(decoded.Original)"; strings.Contains(body, bad) {
				t.Fatalf("🔴 %s 里出现了 %q —— 落盘摘要被赋成了原图摘要", site.file, bad)
			}
		})
	}
}

// TestVoiceDigestSourcesAreEqual 语音不重编码：两个摘要同源，必须都是 SHA256(data)。
//
// 这条与上面那条分开，因为语音的写法不一样（没有 decoded，直接 Seal(data)）。
// 它存在的意义：如果有人给语音也加上重编码，两条摘要就会分叉，
// 而这里会立刻红 —— 提醒他把 storedSHA 改成重编码后的字节。
func TestVoiceDigestSourcesAreEqual(t *testing.T) {
	src, err := os.ReadFile("voices.go")
	if err != nil {
		t.Fatalf("读不到 voices.go：%v", err)
	}
	body := string(src)
	// 密文里装的必须是 data 本身（不重编码）。
	if !strings.Contains(body, "app.MsgCipher.Seal(data, crypto.ImageAAD(blobID))") {
		t.Fatalf("🔴 voices.go 的 Seal 入参不再是 data —— 若改成重编码后的字节，" +
			"stored_sha256 与 SHA256 的「同源」前提就不成立了，必须同步改")
	}
	if !strings.Contains(body, "digest := media.SHA256(data)") {
		t.Fatalf("🔴 voices.go 的 digest 不再是 SHA256(data)")
	}
}
