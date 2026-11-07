//go:build tools

// 依赖固化文件（Go 官方 tools.go 惯例），仅在 -tags tools 时参与构建。
//
// imaging 及其传递依赖 golang.org/x/image 是 v0.8.0 图片处理管线
// （T02/B8 的 media/image.go：EXIF AutoOrientation + 缩放 + 统一 JPEG）的既定依赖。
// 本批 T01 尚未编写图片业务代码，若不显式声明，go mod tidy 会把它们从 go.mod
// 裁剪掉，导致 git archive 快照在 Pi 上离线编译时缺包（Pi 无法访问 proxy.golang.org）。
// 空白导入让 tidy/vendor 保留该依赖；//go:build tools 保证它不进入生产构建
// （无运行期副作用，也不提前引入任何业务实现）。T02 落地真实引用后可移除本文件。
package media

import _ "github.com/disintegration/imaging"
