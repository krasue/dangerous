// /dl/ 静态分发（v0.46.0）：托管安卓安装包与版本清单，供应用内更新使用。
//
// 🔴 本文件只做**静态文件**，一条业务语义都不碰：/api/v1/* 的现有路由与
// 行为完全不变（它们仍由 app.go 的 NewRouter 注册，本文件的 handler 只挂在 /dl/ 下）。
//
// 为什么不用 http.FileServer(http.Dir(dir))：
//  1. FileServer 会做**目录列表**：`GET /dl/` 直接返回一个 HTML 索引，把「我们发过
//     哪些包」连同文件名摊开给任何人看。文件名里带版本号，等于公开版本历史 ——
//     而这个项目的分发形态是自签名、无商店，版本历史本身就是给攻击面做索引。
//  2. FileServer 不控 Content-Type 与 Cache-Control。`.apk` 会被嗅探成
//     application/octet-stream，而有的下载器/WebView 据此判断「这到底是不是安装包」；
//     `latest.json` 一旦被缓存住，客户端会拿着**旧的** version_code 一直说「已是最新」。
//  3. 我们要的是「白名单 + 精确缓存策略 + Range」，三条都得自己写。
//
// Range 由 http.ServeContent 提供（它按 If-Range / Range 头返回 206 或 200，
// 并自动带上 Accept-Ranges），所以断点续传不需要自己解析区间 —— 自己解析
// 区间是这一块最容易写出「差一个字节」的地方。
package httpapi

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// dlFileRe 是 /dl/ 下唯一允许的文件名形状。
//
// 🔴 白名单而不是黑名单：黑名单（挡 ".." 之类）永远漏。这里只放行
// 「字母数字 . _ -」+「.apk / .json 结尾」，别的一律 404。
// 于是 `..%2f..%2fetc%2fpasswd`、`latest.json/../../x`、`a.apk%00.png`
// 这类变形连第一步都过不去。
var dlFileRe = regexp.MustCompile(`^[A-Za-z0-9._-]+\.(apk|json)$`)

// APK 与清单的缓存策略。
//
// .apk 的文件名带版本号（dangerous-0.46.0.apk），内容永不变 → 可以 immutable 一年。
// latest.json 是**索引**，一变就意味着有新版本 → 必须每次回源。反过来配（清单被缓存）
// 会让用户永远看不到更新，而且症状是「别人都有更新就我没有」，极难查。
const (
	dlCacheAPK  = "public, max-age=31536000, immutable"
	dlCacheJSON = "no-cache, must-revalidate"
)

// handleDownload 处理 GET/HEAD /dl/{file}。
//
// 匿名可访问：客户端第一次拿到 token 之前就要能下载，安装包与清单本身
// 也不是秘密（公钥指纹本来就公开给用户核验）。
func (app *App) handleDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")

	// 第一道：文件名白名单。同时挡掉任何含路径分隔符或 ".." 的形态。
	if !dlFileRe.MatchString(name) || strings.Contains(name, "..") ||
		strings.ContainsAny(name, `/\`) {
		// 不区分「文件名非法」与「文件不存在」：对外都是 404，
		// 免得把「目录里有什么」当成提示送出去。
		writeError(w, http.StatusNotFound, "not_found", "文件不存在")
		return
	}

	if strings.TrimSpace(app.APKDir) == "" {
		// 目录没配（通常是 env 漏了）。对外仍是 404，但日志必须说人话，
		// 否则运维只会看到「更新不好用」，不知道是配置缺失。
		slog.Warn("/dl/ 请求被拒：DANGEROUS_APK_DIR 为空（未配置 APK 分发目录）", "file", name)
		writeError(w, http.StatusNotFound, "not_found", "文件不存在")
		return
	}

	full := filepath.Join(app.APKDir, name)
	// 第二道：Join 之后必须仍然落在分发目录内。白名单已经挡了 ".."，
	// 这一条是给「白名单将来被放宽」留的保险 —— 两处独立判据，任一处漏了都还有另一处。
	if !pathWithin(app.APKDir, full) {
		slog.Warn("/dl/ 请求被拒：解析后的路径跑出了分发目录", "file", name, "resolved", full)
		writeError(w, http.StatusNotFound, "not_found", "文件不存在")
		return
	}

	f, err := os.Open(full)
	if err != nil {
		// 不存在 / 无权限 / 是目录，一律 404：不把文件系统的错误原文回给客户端。
		slog.Info("/dl/ 未命中", "file", name, "err", err)
		writeError(w, http.StatusNotFound, "not_found", "文件不存在")
		return
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil || st.IsDir() {
		slog.Info("/dl/ 未命中（不是普通文件）", "file", name)
		writeError(w, http.StatusNotFound, "not_found", "文件不存在")
		return
	}

	// Content-Type 必须按扩展名写死，不交给嗅探。
	switch {
	case strings.HasSuffix(name, ".apk"):
		w.Header().Set("Content-Type", "application/vnd.android.package-archive")
		w.Header().Set("Cache-Control", dlCacheAPK)
	default:
		// 白名单只剩 .json 一种。
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", dlCacheJSON)
	}

	// http.ServeContent 负责 Range / If-Modified-Since / Accept-Ranges。
	// 🔴 它自己会按扩展名改 Content-Type（.apk 它不认识，会退回 sniff），
	// 所以上面必须显式设置好 —— ServeContent 只在头为空时才填。
	http.ServeContent(w, r, name, st.ModTime(), f)
}

// pathWithin 判断 full 是否落在 dir 内（按路径段，不是按字符串前缀）。
//
// 为什么不能直接 strings.HasPrefix(full, dir)：/srv/dl 与 /srv/dl-backup
// 互为前缀，用字符串前缀判断会把后者判成「在目录内」。
func pathWithin(dir, full string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(full))
	if err != nil {
		return false
	}
	if rel == "." {
		return false // 指向目录本身，不是文件
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}
