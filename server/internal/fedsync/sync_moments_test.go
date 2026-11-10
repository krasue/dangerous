package fedsync

import (
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// 这三条校验是「对端送来的东西能不能落库」的最后一道闸。
// 签名只证明「是清单里那台机器发的」，不证明「它发的东西合法」——
// 一台有 bug 或已被改过的节点可以送来任意归属、任意可见性。
func TestValidateRemoteMoment(t *testing.T) {
	author := int64(7)
	base := federation.WireMoment{
		ID: "mom_000000000000abcd1234", AuthorID: 7, HomeNode: 1,
		Visibility: store.MomentVisibilityFriends, FedSeq: 12,
	}
	if err := validateRemoteMoment(base, 1); err != nil {
		t.Fatalf("合法的动态被拒：%v", err)
	}

	cases := []struct {
		name   string
		mut    func(*federation.WireMoment)
		peer   int16
		wantIn string
	}{
		{"id 前缀不对", func(m *federation.WireMoment) { m.ID = "art_123" }, 1, "id 非法"},
		{"空 id", func(m *federation.WireMoment) { m.ID = "" }, 1, "id 非法"},
		{"归属不等于对端", func(m *federation.WireMoment) { m.HomeNode = 0 }, 1, "越权"},
		{"作者非法", func(m *federation.WireMoment) { m.AuthorID = 0 }, 1, "作者"},
		{"可见性非法", func(m *federation.WireMoment) { m.Visibility = "public" }, 1, "可见性"},
		{"fed_seq 为 0", func(m *federation.WireMoment) { m.FedSeq = 0 }, 1, "fed_seq"},
	}
	for _, c := range cases {
		m := base
		c.mut(&m)
		err := validateRemoteMoment(m, c.peer)
		if err == nil {
			t.Errorf("%s：应当拒绝，却通过了", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.wantIn) {
			t.Errorf("%s：错误信息里应提到 %q，实际 %q", c.name, c.wantIn, err.Error())
		}
	}

	// 私聊那种「接收者必须住本节点」的限制在这里不存在：朋友圈是广播型内容。
	priv := base
	priv.Visibility = store.MomentVisibilityPrivate
	if err := validateRemoteMoment(priv, 1); err != nil {
		t.Errorf("「仅自己」的动态也必须同步（可见性由读路径判，不靠不发来保密）：%v", err)
	}

	_ = author
}

func TestValidateRemoteMomentComment(t *testing.T) {
	base := federation.WireMomentComment{
		ID: "cmt_000000000000abcd1234", MomentID: "mom_000000000000abcd1234",
		HomeNode: 1, AuthorID: ptrI64(9), FedSeq: 30,
	}
	if err := validateRemoteMomentComment(base, 1); err != nil {
		t.Fatalf("合法的评论被拒：%v", err)
	}

	// 作者可空：账号被硬删后评论保留，作者置 NULL（与本地表一致）。
	anon := base
	anon.AuthorID = nil
	if err := validateRemoteMomentComment(anon, 1); err != nil {
		t.Errorf("作者为空的评论应当允许（账号已被硬删）：%v", err)
	}

	bad := []struct {
		name   string
		mut    func(*federation.WireMomentComment)
		wantIn string
	}{
		{"id 前缀不对", func(c *federation.WireMomentComment) { c.ID = "mom_x" }, "id 非法"},
		{"归属越权", func(c *federation.WireMomentComment) { c.HomeNode = 0 }, "越权"},
		{"没有所属动态", func(c *federation.WireMomentComment) { c.MomentID = "" }, "所属动态"},
		{"作者为负", func(c *federation.WireMomentComment) { c.AuthorID = ptrI64(-1) }, "作者"},
		{"fed_seq 为 0", func(c *federation.WireMomentComment) { c.FedSeq = 0 }, "fed_seq"},
	}
	for _, c := range bad {
		w := base
		c.mut(&w)
		err := validateRemoteMomentComment(w, 1)
		if err == nil {
			t.Errorf("%s：应当拒绝，却通过了", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.wantIn) {
			t.Errorf("%s：错误信息里应提到 %q，实际 %q", c.name, c.wantIn, err.Error())
		}
	}
}

func TestValidateRemoteMomentLike(t *testing.T) {
	base := federation.WireMomentLike{
		MomentID: "mom_000000000000abcd1234", AccountID: 7, HomeNode: 1, FedSeq: 50,
	}
	if err := validateRemoteMomentLike(base, 1); err != nil {
		t.Fatalf("合法的点赞被拒：%v", err)
	}
	// 取消赞的墓碑走同一套校验：它也是一条事件。
	removed := base
	removed.Removed = true
	if err := validateRemoteMomentLike(removed, 1); err != nil {
		t.Errorf("取消赞的墓碑应当允许：%v", err)
	}

	bad := []struct {
		name   string
		mut    func(*federation.WireMomentLike)
		wantIn string
	}{
		{"没有所属动态", func(l *federation.WireMomentLike) { l.MomentID = "" }, "所属动态"},
		{"账号非法", func(l *federation.WireMomentLike) { l.AccountID = 0 }, "账号"},
		{"归属越权", func(l *federation.WireMomentLike) { l.HomeNode = 3 }, "越权"},
		{"fed_seq 为 0", func(l *federation.WireMomentLike) { l.FedSeq = 0 }, "fed_seq"},
	}
	for _, c := range bad {
		w := base
		c.mut(&w)
		err := validateRemoteMomentLike(w, 1)
		if err == nil {
			t.Errorf("%s：应当拒绝，却通过了", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.wantIn) {
			t.Errorf("%s：错误信息里应提到 %q，实际 %q", c.name, c.wantIn, err.Error())
		}
	}
}

func ptrI64(v int64) *int64 { return &v }
