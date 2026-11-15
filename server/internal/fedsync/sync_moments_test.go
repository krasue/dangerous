package fedsync

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/config"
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

// 对账只认「条数变少」。
//
// 这一条是 v0.35.3 真跑出来的：条数从 9 变 10（有人发动态）被当成漂移，
// 触发整轮全量重放。判据一旦写成「摘要不等」，活跃站点上就等于
// 「每发一条，全网重放一遍所有朋友圈」。
func TestMomentCountsDropped(t *testing.T) {
	cases := []struct {
		name        string
		before, now string
		want        bool
	}{
		{"首次同步（没有历史摘要）", "", "9-0-0", false},
		{"完全没变", "9-0-0", "9-0-0", false},
		{"有人发了动态", "9-0-0", "10-0-0", false},
		{"有人评论", "10-0-0", "10-1-0", false},
		{"有人点赞", "10-1-0", "10-1-1", false},
		{"动态被硬删", "10-1-1", "9-1-1", true},
		{"评论被硬删", "10-1-1", "10-0-1", true},
		{"点赞行被硬删", "10-1-1", "10-1-0", true},
		// 一增一减同时发生：仍然按"变少"处理 —— 宁可多对一次账。
		{"一条新增一条删除", "10-1-1", "10-0-2", true},
		// 版本切换期两种摘要格式并存：解析不了就当没减少，别每分钟重拉。
		{"旧格式（带最大号）", "10-1-1-30", "9-0-0", false},
		{"脏数据", "abc", "9-0-0", false},
	}
	for _, c := range cases {
		if got := momentCountsDropped(c.before, c.now); got != c.want {
			t.Errorf("%s：momentCountsDropped(%q,%q)=%v，应为 %v",
				c.name, c.before, c.now, got, c.want)
		}
	}
}

// TestApplyRemoteMomentBouncedOwnTombstone 守 v0.53.1 那条线上故障的修复。
//
// 现场：n1 上「n0 那条动态的副本」被删掉后，n1 会产出一条 home_node=0 的墓碑
// 发给 n0。n0 的 validateRemoteMoment 用 tombstoneClaimsAllowed（墓碑放行），
// 而 applyRemoteMoment 当时是裸比较 `w.HomeNode != peerNode`（一律不放行）——
// 两份判据对同一个输入给出相反结论，于是 n0 报「越权」、syncMoments 不保存游标，
// 这条事件**永久**把 n0 对 n1 的整条朋友圈通道卡死（实测每 60 秒两条 WARN）。
//
// 修法是**只开一个**例外，三条同时成立才当作无操作跳过：
// 墓碑 + 归属是本机 + 本机这一行也已经删了。
//
// 🔴 表里必须有 case 期望**报错**，否则分不出「正确跳过」和「根本没走这条路」：
// 一个把整个分支删掉、或者无条件 return nil 的实现，只有报错的 case 会红。
func TestApplyRemoteMomentBouncedOwnTombstone(t *testing.T) {
	const self int16 = 0 // 故意用 0 号节点：0 是最容易被当成「空值/哨兵」的那个号
	const peer int16 = 1 // 送来这条事件的签名者：n1

	tombstonedAt := time.Date(2025, 11, 13, 4, 5, 6, 0, time.UTC)

	// wireTombstone 造一条「本机（n0）立的、已删的动态」墓碑。
	wireTombstone := func() federation.WireMoment {
		d := tombstonedAt
		return federation.WireMoment{
			ID: "mom_000000000000abcd1234", AuthorID: 7, HomeNode: self,
			Visibility: store.MomentVisibilityFriends, FedSeq: 12,
			Text: "", CreatedAt: tombstonedAt, DeletedAt: &d,
		}
	}

	cases := []struct {
		name string
		// wire 造输入；peerNode 可被改写（越权那几条要换签名者）。
		wire func() (federation.WireMoment, int16)
		// probe 是本机墓碑状态的查询口（模拟库）；nil 表示本用例不该查库。
		probe func() (store.MomentTombstoneState, error)
		// wantErr 非空表示**必须报错**，值是错误信息里必须出现的片段。
		wantErr string
		// wantProbes 是本用例期望的查库次数：拒绝非墓碑时不该查库
		// （每条越权事件都查一次库，等于给对端一个免费的打库放大器）。
		wantProbes int
	}{
		{
			name:       "三条全真：回弹的自家墓碑 → 无操作跳过",
			wire:       func() (federation.WireMoment, int16) { return wireTombstone(), peer },
			probe:      func() (store.MomentTombstoneState, error) { return store.MomentTombstoneState{Found: true, Deleted: true}, nil },
			wantProbes: 1,
		},
		{
			name: "非墓碑（活行传来但归属不是我）→ 必须报错",
			wire: func() (federation.WireMoment, int16) {
				w := wireTombstone()
				w.DeletedAt = nil
				return w, peer
			},
			wantErr: "越权",
		},
		{
			name: "是墓碑但归属是第三方 → 必须报错（谁都不能替别人立碑）",
			wire: func() (federation.WireMoment, int16) {
				w := wireTombstone()
				w.HomeNode = 2 // 既不是本机 0，也不是签名者 1
				return w, peer
			},
			wantErr: "越权",
		},
		{
			name: "墓碑 + 归属本机，但本机这一行没删 → 必须报错（这就是「对端删我的动态」）",
			wire: func() (federation.WireMoment, int16) { return wireTombstone(), peer },
			probe: func() (store.MomentTombstoneState, error) {
				return store.MomentTombstoneState{Found: true, Deleted: false}, nil
			},
			wantErr:    "未删",
			wantProbes: 1,
		},
		{
			name: "墓碑 + 归属本机，但本机根本没有这一行 → 必须报错（真的异常）",
			wire: func() (federation.WireMoment, int16) { return wireTombstone(), peer },
			probe: func() (store.MomentTombstoneState, error) {
				return store.MomentTombstoneState{}, nil // Found=false
			},
			wantErr:    "没有这一行",
			wantProbes: 1,
		},
		{
			name: "查库失败 → 必须报错，不能当成「没删」也不能当成「已删」",
			wire: func() (federation.WireMoment, int16) { return wireTombstone(), peer },
			probe: func() (store.MomentTombstoneState, error) {
				return store.MomentTombstoneState{}, errors.New("connection refused")
			},
			wantErr:    "墓碑状态",
			wantProbes: 1,
		},
	}

	for _, c := range cases {
		probes := 0
		w, peerNode := c.wire()
		// 生产路径上 sealer / store 都在，单测里故意都不填：只要上面那个例外
		// 判对了，applyRemoteMoment 就会在碰 sealer 之前返回（跳过的语义就是
		// 「什么都不做」）。反过来说，如果它走漏到下面，这里会直接 panic 而不是
		// 悄悄写入 —— 这种失败比"绿着但没测到"好得多。
		s := &Syncer{
			cfg: config.Config{NodeID: self},
			momentTombstones: func(_ context.Context, _ string) (store.MomentTombstoneState, error) {
				probes++
				if c.probe == nil {
					return store.MomentTombstoneState{}, errors.New("本用例不该查库")
				}
				return c.probe()
			},
		}

		err := s.applyRemoteMoment(context.Background(), w, peerNode)

		if probes != c.wantProbes {
			t.Errorf("%s：查库 %d 次，期望 %d 次", c.name, probes, c.wantProbes)
		}
		if c.wantErr == "" {
			if err != nil {
				t.Errorf("%s：应当当无操作跳过，却报错：%v", c.name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s：应当报错，却通过（🔴 这条失败意味着「墓碑一律放行」——"+
				"任何对端都能删本机归属的动态）", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s：错误信息里应提到 %q，实际 %q", c.name, c.wantErr, err.Error())
		}
	}
}
