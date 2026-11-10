package fedsync

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// 这一组守的是「群目录复制」上的三条：越权、误删成员、以及对账集合的作用域。
// 与账号目录那组（sync_test.go）同构，但房间这边多一个真正危险的东西：
// **成员表是整份替换的**，一个错误的空集合就能把整个群的人清空。

// room 造一条合法远端房间（节点 1 的号段）。
func room() federation.WireRoom {
	return federation.WireRoom{
		ID:         (int64(1) << 43) + 7,
		Name:       "老同学",
		Status:     "active",
		MaxMembers: 2000,
		HomeNode:   1,
		FedSeq:     42,
		Members: []federation.WireRoomMember{
			{AccountID: (int64(1) << 43) + 1, Role: "owner"},
			{AccountID: 3, Role: "member"},
		},
		// v0.30.0：待处理邀请跟着房间一起同步，样本里带上一条，
		// 否则「邀请的校验与复制」永远不会被这组测试碰到。
		Invitations: []federation.WireRoomInvite{
			{ID: (int64(1) << 43) + 11, InviterID: (int64(1) << 43) + 1, InviteeID: 3},
		},
	}
}

// TestValidateRemoteRoomAccepts 正常房间必须放行。
func TestValidateRemoteRoomAccepts(t *testing.T) {
	if err := validateRemoteRoom(room(), 1); err != nil {
		t.Fatalf("合法房间被拒：%v", err)
	}
	// 已解散的房间也要能同步：否则对端解散了群，这边的人还能一直往里发消息。
	dis := room()
	dis.Status = "dissolved"
	if err := validateRemoteRoom(dis, 1); err != nil {
		t.Fatalf("已解散房间被拒：%v", err)
	}
	// 空成员表是合法的（群主注销后群可能一个人都不剩）。
	empty := room()
	empty.Members = []federation.WireRoomMember{}
	if err := validateRemoteRoom(empty, 1); err != nil {
		t.Fatalf("空成员表被拒：%v", err)
	}
}

// TestValidateRemoteRoomRejects 逐条钉住每道闸门。
//
// 这些都不是「格式不对」而拒，而是安全边界：签名只证明「是那台机器发的」，
// 不证明「它发的东西合法」。
func TestValidateRemoteRoomRejects(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*federation.WireRoom)
		want   string
	}{
		{"归属不是对端（越权改写别人的群）", func(w *federation.WireRoom) { w.HomeNode = 0 }, "越权"},
		{"归属是另一个远端节点", func(w *federation.WireRoom) { w.HomeNode = 2 }, "越权"},
		{"id 落在本地号段（会和本机的群撞号）", func(w *federation.WireRoom) { w.ID = 7 }, "号段"},
		{"id 落在别的远端号段", func(w *federation.WireRoom) { w.ID = (int64(2) << 43) + 7 }, "号段"},
		{"状态非法", func(w *federation.WireRoom) { w.Status = "archived" }, "状态"},
		{"群名为空", func(w *federation.WireRoom) { w.Name = "   " }, "群名"},
		{"fed_seq 为 0", func(w *federation.WireRoom) { w.FedSeq = 0 }, "fed_seq"},
		{"成员账号非法", func(w *federation.WireRoom) { w.Members[0].AccountID = 0 }, "成员账号"},
		{"成员角色非法", func(w *federation.WireRoom) { w.Members[0].Role = "root" }, "角色"},
		// v0.30.0：邀请的 id 缺了高位不算错（n0 的号段就是从 0 开始），
		// 但 0 / 负数一定是脏数据 —— 而库里有 CHECK (inviter_id <> invitee_id)，
		// 一旦放进去就是 23514 → **整页房间同步回滚**，不是「这条邀请没落库」。
		{"邀请 id 非法", func(w *federation.WireRoom) { w.Invitations[0].ID = 0 }, "邀请"},
		{"邀请人非法", func(w *federation.WireRoom) { w.Invitations[0].InviterID = -1 }, "邀请"},
		{"自己邀请自己", func(w *federation.WireRoom) {
			w.Invitations[0].InviteeID = w.Invitations[0].InviterID
		}, "自己邀请自己"},
	}
	for _, c := range cases {
		w := room()
		c.mutate(&w)
		err := validateRemoteRoom(w, 1)
		if err == nil {
			t.Fatalf("%s：应当被拒，实际通过", c.name)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：拒绝原因里没有 %q，实际是 %q", c.name, c.want, err.Error())
		}
	}
}

// TestRoomMembersNilVsEmptySurviveJSON 🔴 nil 与空切片必须能在 JSON 里区分开。
//
// 这是本段最贵的一条：整份替换成员表的逻辑靠「r.Members == nil 就别动」
// 来防止一次字段缺失的同步把所有群的成员清空。而 nil 与 [] 的区别
// **只能**在 JSON 层保住 —— 中间任何一次「统一转成空切片」的顺手操作，
// 都会让这个保护静默失效，而且失效之后一切看起来都正常：
// DELETE 成功、upsert 循环 0 次、日志干净，只有群里的人突然都发不了消息。
func TestRoomMembersNilVsEmptySurviveJSON(t *testing.T) {
	var absent federation.WireRoom
	if err := json.Unmarshal([]byte(`{"id":1,"name":"x","members":null}`), &absent); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if absent.Members != nil {
		t.Fatalf("🔴 \"members\": null 必须解成 nil（= 对端没说），实际 %#v", absent.Members)
	}
	if d := toDirectoryRoom(absent); d.Members != nil {
		t.Fatalf("🔴 nil 成员表在转换后变成了空切片：清空保护会失效")
	}

	var empty federation.WireRoom
	if err := json.Unmarshal([]byte(`{"id":1,"name":"x","members":[]}`), &empty); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if empty.Members == nil {
		t.Fatalf("🔴 \"members\": [] 必须解成非 nil 空切片（= 这个群确实没人）")
	}
	d := toDirectoryRoom(empty)
	if d.Members == nil {
		t.Fatalf("🔴 空成员表在转换后变成了 nil：会被当成「对端没说」而永不执行清空")
	}
	if len(d.Members) != 0 {
		t.Fatalf("空成员表不该凭空长出成员：%+v", d.Members)
	}

	// 字段整个缺失也必须是 nil（旧版本对端不认识这个字段）。
	var missing federation.WireRoom
	if err := json.Unmarshal([]byte(`{"id":1,"name":"x"}`), &missing); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if missing.Members != nil {
		t.Fatalf("🔴 字段缺失必须解成 nil")
	}
}

// TestRoomInvitationsNilVsEmptySurviveJSON 🔴 邀请表的 nil / 空切片同样必须分得开。
//
// 与成员表那条是一个道理，但后果不同：成员表误清空是「群里的人发不了消息」，
// 邀请表误清空是「刚才还提示我进群，现在邀请没了」—— 后者用户会以为被人撤回了，
// 而且不会有人报障。所以 `invitations` 字段在 wire 上**不能带 omitempty**，
// 否则空数组会被省略，接收端解成 nil，于是「确实没有邀请」被当成「对端没说」。
func TestRoomInvitationsNilVsEmptySurviveJSON(t *testing.T) {
	// 发送侧：空邀请表必须编码成 []，不能被 omitempty 吃掉。
	raw, err := json.Marshal(federation.WireRoom{Invitations: []federation.WireRoomInvite{}})
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	if !strings.Contains(string(raw), `"invitations":[]`) {
		t.Fatalf("🔴 空邀请表被省略了，对端会当成「没告诉我」而不清空：%s", raw)
	}

	// 接收侧：字段缺失（旧版本对端）→ nil，转换后仍是 nil，store 才会跳过。
	// 这里必须同时给出 members：否则 toDirectoryRoom 会在成员表那一关就提前返回，
	// 于是「邀请表缺失」这条根本没被走到，测试假绿。
	var missing federation.WireRoom
	if err := json.Unmarshal([]byte(`{"id":1,"name":"x","max_members":3,"status":"active","fed_seq":1,"members":[]}`), &missing); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	if missing.Invitations != nil {
		t.Fatalf("🔴 字段缺失必须解成 nil")
	}
	if d := toDirectoryRoom(missing); d.Invitations != nil {
		t.Fatalf("🔴 缺失的邀请表在转换后变成了空切片：清空保护会失效")
	}

	// 显式空数组 → 非 nil 空切片，才能让 store 执行「清空待处理邀请」。
	var empty federation.WireRoom
	if err := json.Unmarshal([]byte(`{"id":1,"name":"x","members":[],"invitations":[]}`), &empty); err != nil {
		t.Fatalf("解析失败：%v", err)
	}
	d := toDirectoryRoom(empty)
	if d.Invitations == nil {
		t.Fatalf("🔴 \"invitations\": [] 必须解成非 nil 空切片（= 这个群确实没有待处理邀请）")
	}
	if len(d.Invitations) != 0 {
		t.Fatalf("空邀请表不该凭空长出邀请：%+v", d.Invitations)
	}
}

// TestToDirectoryRoomCopiesEveryField 逐字段转换不许漏。
//
// 用一个「填满所有字段」的样本走一遍：任何一处漏赋值都会在下面被抓到。
// 漏的后果不是编译错，而是「某类群信息永远同步不过去」——
// 比如漏了 announcement，群公告在别的节点上永远是空的。
func TestToDirectoryRoomCopiesEveryField(t *testing.T) {
	owner := int64(99)
	w := federation.WireRoom{
		ID:           1234,
		Name:         "项目群",
		Description:  "说明",
		AvatarObject: "rooms/1234/a.jpg",
		Announcement: "周五团建",
		OwnerID:      &owner,
		Status:       "active",
		MaxMembers:   500,
		HomeNode:     3,
		FedSeq:       77,
	}
	w.Members = []federation.WireRoomMember{{AccountID: 5, Role: "admin"}}

	d := toDirectoryRoom(w)
	if d.ID != w.ID || d.Name != w.Name || d.Description != w.Description ||
		d.AvatarObject != w.AvatarObject || d.Announcement != w.Announcement ||
		d.Status != w.Status || d.MaxMembers != w.MaxMembers ||
		d.HomeNode != w.HomeNode || d.FedSeq != w.FedSeq {
		t.Fatalf("有字段没被复制：%+v", d)
	}
	if d.OwnerID == nil || *d.OwnerID != owner {
		t.Fatalf("owner_id 没被复制：v=%v", d.OwnerID)
	}
	if len(d.Members) != 1 || d.Members[0].AccountID != 5 || d.Members[0].Role != "admin" {
		t.Fatalf("成员没被复制：%+v", d.Members)
	}
	// 类型要对得上：反方向（httpapi.toWireRoom）也依赖这份一致性。
	var _ store.DirectoryRoom = d
}

// TestSyncRoomsReconcileScopeIsGuarded 静态守卫：房间对账集合必须跨页累积。
//
// 🔴 这条与 TestSyncReconcileScopeIsGuarded 守的是同一个缺陷的第二个副本。
// 账号那边在 v0.26.0 已经炸过一次（数据销毁级），房间这边是新写的代码，
// 最容易的做法就是「照抄的时候只抄了循环体、忘了集合的作用域」。
//
// 为什么群比账号更危险：账号误降级成墓碑 = 那个人登不上、搜不到；
// 群误降级成 dissolved = 整组人下一次发消息都收到「聊天群已解散」。
func TestSyncRoomsReconcileScopeIsGuarded(t *testing.T) {
	src, err := os.ReadFile("sync_rooms.go")
	if err != nil {
		t.Fatalf("读不到 sync_rooms.go：%v", err)
	}
	body := string(src)
	if !strings.Contains(body, "func (s *Syncer) syncRooms(") {
		t.Fatalf("🔴 没读到 syncRooms，这条守卫不可信")
	}

	declIdx := strings.Index(body, "declared := make([]int64")
	loopIdx := strings.Index(body, "for page := 0;")
	reconcileIdx := strings.Index(body, "if full && complete {")
	demoteIdx := strings.Index(body, "DemoteMissingRemoteRooms")
	for name, idx := range map[string]int{
		"declared 声明": declIdx, "分页循环": loopIdx,
		"对账判定": reconcileIdx, "对账调用": demoteIdx,
	} {
		if idx < 0 {
			t.Fatalf("🔴 找不到「%s」：源码结构变了，守卫需要同步更新，别直接删", name)
		}
	}
	if declIdx > loopIdx {
		t.Fatalf("🔴 declared 声明在分页循环之后：每页重置集合，全量对账会把前面所有群标成已解散")
	}
	if reconcileIdx < loopIdx || demoteIdx < reconcileIdx {
		t.Fatalf("🔴 对账必须在分页循环之后、由 if full && complete 把关")
	}
	if strings.Contains(body, "if full && !p.More {") || strings.Contains(body, "if full || complete {") {
		t.Fatalf("🔴 对账条件被放宽了：只有「全量且翻完」才允许对账")
	}
	if !strings.Contains(body, "declared = declared[:0]") {
		t.Fatalf("🔴 摘要漂移重拉时没有清空 declared")
	}
	// 声明集合必须在**写入之前**追加：写不进去（成员缺账号）不代表对端没有这个群。
	// 顺序反了，全量对账就会把「本节点暂时写不进去的群」标成已解散。
	appendIdx := strings.Index(body, "declared = append(declared, w.ID)")
	upsertIdx := strings.Index(body, "UpsertRemoteRoom")
	if appendIdx < 0 || upsertIdx < 0 || appendIdx > upsertIdx {
		t.Fatalf("🔴 declared 必须在写库之前追加：否则写失败的群会被对账误判成已删除")
	}
}

// TestRoomPageLimitsAreSane 分页参数不许被随手调大。
//
// roomPageLimit 与 maxRoomPagesPerPeer 一个是「一次拿多少」、
// 一个是「一轮翻多少」，配错任一个的后果都不是性能问题：
//   - 页太大 → 单页超过 s2s 的 8MB 读限 → 响应被截断 → JSON 解析失败 →
//     整轮同步永远失败，日志里只有一句语法错；
//   - 页数太多 → 对端分页坏掉时循环空转到轮次超时，而不是立刻停下。
func TestRoomPageLimitsAreSane(t *testing.T) {
	if roomPageLimit <= 0 || roomPageLimit > 100 {
		t.Fatalf("🔴 roomPageLimit=%d 超了服务端上限 100：一页体积会失控", roomPageLimit)
	}
	if maxRoomPagesPerPeer <= 0 || maxRoomPagesPerPeer > 100 {
		t.Fatalf("maxRoomPagesPerPeer=%d 不合理（防死循环的上限不该比 100 还大）", maxRoomPagesPerPeer)
	}
}
