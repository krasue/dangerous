package store

import (
	"context"
	"testing"
	"time"
)

// TestRemoteBlobOriginZeroIsLegal 0 是**合法节点号**，不能被当成「没有源节点」。
//
// 这是这个项目里第七次遇到同一件事：「拿 0 当哨兵」在这套全局 ID 里永远是错的。
// 具体到这个功能的后果：n0 发来的图片在接收端被判成「本机已有字节」，
// 于是永远不去回源，用户看到一张永远加载不出来的图，而两边日志都干净。
func TestRemoteBlobOriginZeroIsLegal(t *testing.T) {
	zero := int16(0)
	one := int16(1)
	// 放弃时刻：非 nil = 这张图不再回源（v0.57.0 / 0047）。
	gaveUp := time.Date(2026, 11, 16, 5, 0, 0, 0, time.UTC)

	cases := []struct {
		name   string
		origin *int16
		self   int16
		// 放弃态。与 origin 分开是两个独立维度：放弃是「不再试了」，
		// origin 是「字节在谁那儿」。混成一个字段就是 v0.55.0 那种
		// 「一个字段担两个语义」。
		gaveUpAt *time.Time
		want     bool
	}{
		// 源是 n0、本机是 n1 → 需要回源。
		{"n0 的图在 n1 上", &zero, 1, nil, true},
		// 源是 n0、本机也是 n0 → 字节就在本机（不该回源到自己）。
		{"n0 的图在 n0 上", &zero, 0, nil, false},
		{"n1 的图在 n0 上", &one, 0, nil, true},
		// 没有 source → 字节在本机（正常上传的行）。
		{"本地图", nil, 0, nil, false},
		{"本地图（非零节点）", nil, 7, nil, false},
		// 🔴 v0.57.0：已放弃的行**必须**返回 false。它在候选谓词里已被排除，
		// 若这里还返回 true，用户每点开一次就单独再打一次源节点 ——
		// 放弃变成「后台不试、前台还试」，而运维看到的「已放弃」是假的。
		{"n0 的图在 n1 上、已放弃", &zero, 1, &gaveUp, false},
		{"n1 的图在 n0 上、已放弃", &one, 0, &gaveUp, false},
	}
	for _, c := range cases {
		b := ImageBlobRow{OriginNode: c.origin, FetchGaveUpAt: c.gaveUpAt}
		if got := b.Remote(c.self); got != c.want {
			t.Fatalf("%s：Remote(%d) = %v，期望 %v", c.name, c.self, got, c.want)
		}
	}
}

// TestInsertRemoteImageBlobRequiresOrigin 没有源节点的「远端副本」是自相矛盾的：
// 看起来有图、永远拉不到，而且不会报错。
//
// 这条在 pool 判空**之前**返回，所以不需要数据库也能验 ——
// 与 v0.25.0 那条「入参校验要在 pool 判空之前」是同一个理由：
// 库关着的时候，守卫生效与否本来就看不出差别。
func TestInsertRemoteImageBlobRequiresOrigin(t *testing.T) {
	var s *Store
	err := s.InsertRemoteImageBlob(context.Background(), ImageBlobRow{BlobID: "blob_x"})
	if err == nil {
		t.Fatalf("🔴 没有 origin_node 的远端 blob 被接受了")
	}
}
