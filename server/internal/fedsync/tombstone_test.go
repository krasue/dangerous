package fedsync

import (
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// 墓碑可以来自非归属节点，内容不行。
//
// 这条边界是「取消赞/删除能不能传出去」的全部关键：副本行（origin_node 非空）
// 在本机被删时，它带着**原始家节点**的 HomeNode 被声明出去，而签名者是本机。
// 判成越权的后果不是「少一条」，而是对端整轮同步返回 error、游标不推进 ——
// 那一类事件永久卡住（见 tombstone.go 的注释）。
func TestTombstoneClaimsAllowed(t *testing.T) {
	cases := []struct {
		name     string
		declared int16
		peer     int16
		tomb     bool
		want     bool
	}{
		{"归属与签名者一致", 0, 0, false, true},
		{"归属不一致且不是墓碑", 0, 1, false, false},
		{"归属不一致但是墓碑", 0, 1, true, true},
		{"归属一致且是墓碑", 1, 1, true, true},
	}
	for _, c := range cases {
		if got := tombstoneClaimsAllowed(c.declared, c.peer, c.tomb); got != c.want {
			t.Errorf("%s：tombstoneClaimsAllowed(%d,%d,%v) = %v，期望 %v",
				c.name, c.declared, c.peer, c.tomb, got, c.want)
		}
	}
}

// 五个校验器的墓碑分支必须都放开，而活行一条都不许松 —— 逐个钉住，
// 免得以后有人「统一一下判据」把其中一条改回硬校验。
func TestValidatorsAllowTombstonesFromReplica(t *testing.T) {
	// 签名者是 n1，声明归属是 n0：这正是「副本在本机被删」的形状。
	const peer int16 = 1
	const replicasHome int16 = 0

	// ① 朋友圈动态
	m := federation.WireMoment{
		ID: "mom_000000000000abcd1234", AuthorID: 7, HomeNode: replicasHome,
		Visibility: store.MomentVisibilityFriends, FedSeq: 9,
	}
	if err := validateRemoteMoment(m, peer); err == nil {
		t.Error("动态活行来自非归属节点：应当判越权")
	}
	now := time.Now().UTC()
	m.DeletedAt = &now
	if err := validateRemoteMoment(m, peer); err != nil {
		t.Errorf("动态墓碑来自副本节点应当放行，实际：%v", err)
	}

	// ② 朋友圈评论
	c := federation.WireMomentComment{
		ID: "cmt_000000000000abcd1234", MomentID: m.ID, HomeNode: replicasHome, FedSeq: 10,
	}
	if err := validateRemoteMomentComment(c, peer); err == nil {
		t.Error("评论活行来自非归属节点：应当判越权")
	}
	c.DeletedAt = &now
	if err := validateRemoteMomentComment(c, peer); err != nil {
		t.Errorf("评论墓碑来自副本节点应当放行，实际：%v", err)
	}

	// ③ 朋友圈点赞
	ml := federation.WireMomentLike{MomentID: m.ID, AccountID: 7, HomeNode: replicasHome, FedSeq: 11}
	if err := validateRemoteMomentLike(ml, peer); err == nil {
		t.Error("朋友圈点赞活行来自非归属节点：应当判越权")
	}
	ml.Removed = true
	if err := validateRemoteMomentLike(ml, peer); err != nil {
		t.Errorf("取消赞（墓碑）来自副本节点应当放行，实际：%v", err)
	}

	// ④ 公众号评论
	ac := federation.WireArticleComment{
		ID: "acmt_000000000000abcd1234", ArticleID: "art_000000000000abcd1234",
		HomeNode: replicasHome, FedSeq: 12,
	}
	if err := validateRemoteArticleComment(ac, peer); err == nil {
		t.Error("公众号评论活行来自非归属节点：应当判越权")
	}
	ac.DeletedAt = &now
	if err := validateRemoteArticleComment(ac, peer); err != nil {
		t.Errorf("公众号评论墓碑来自副本节点应当放行，实际：%v", err)
	}

	// ⑤ 公众号点赞
	al := federation.WireArticleLike{
		ArticleID: "art_000000000000abcd1234", AccountID: 7, HomeNode: replicasHome, FedSeq: 13,
	}
	if err := validateRemoteArticleLike(al, peer); err == nil {
		t.Error("公众号点赞活行来自非归属节点：应当判越权")
	}
	al.Removed = true
	if err := validateRemoteArticleLike(al, peer); err != nil {
		t.Errorf("公众号取消赞（墓碑）来自副本节点应当放行，实际：%v", err)
	}
}
