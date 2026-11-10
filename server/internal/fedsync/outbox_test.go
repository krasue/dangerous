package fedsync

import (
	"testing"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// TestBackoffGrowsAndCaps 退避必须真的退避，而且有上限。
//
// 没有上限的指数退避会把「对端挂了一夜」变成「下一次重试在 4 小时后」，
// 用户等来的不是消息而是「对方第二天才看到」。
func TestBackoffGrowsAndCaps(t *testing.T) {
	cases := []struct {
		attempts int
		want     time.Duration
	}{
		{0, 1 * time.Second},
		{1, 2 * time.Second},
		{2, 4 * time.Second},
		{3, 8 * time.Second},
		{6, 64 * time.Second},
		{8, 256 * time.Second},
		{9, maxOutboxBackoff},   // 512s > 300s，被夹住
		{100, maxOutboxBackoff}, // 极端值也不溢出
		{-1, 1 * time.Second},   // 脏数据当 0 处理
	}
	for _, c := range cases {
		if got := backoffFor(c.attempts); got != c.want {
			t.Fatalf("backoffFor(%d) = %v，期望 %v", c.attempts, got, c.want)
		}
	}
}

// TestOutboundKindFor 派发那一刻的动作必须完全由库里的当前状态决定。
//
// 最贵的一条是「已撤回 → 只能推撤回」：消息投递失败退避到 5 分钟时用户撤回了，
// 撤回任务立刻送达并被标 done；5 分钟后那条消息任务如果照旧投递，
// 对端就会永久留下一条本该消失的消息（撤回任务已经不再重发）。
func TestOutboundKindFor(t *testing.T) {
	sender := int64(11)
	peer := int64(22)
	recalled := time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC)

	base := store.MessageRow{
		ConversationType: "direct", Kind: "text",
		SenderID: &sender, PeerID: &peer,
	}
	blobID := "blob_abc"
	room := int64((int64(1) << 43) | 7)

	cases := []struct {
		name string
		mut  func(*store.MessageRow)
		want string
	}{
		{"正常文字私聊", func(m *store.MessageRow) {}, store.OutboxKindMessage},
		{"已撤回", func(m *store.MessageRow) { m.RecalledAt = &recalled }, store.OutboxKindRecall},
		// v0.29.0：群消息可以跨节点了，但**必须带 room_id** ——
		// 接收端靠它查本地群与成员，缺了它这条消息不知道该落进哪个群。
		{"群消息（带 room_id）", func(m *store.MessageRow) {
			m.ConversationType, m.PeerID, m.RoomID = "room", nil, &room
		}, store.OutboxKindMessage},
		{"群消息（缺 room_id）", func(m *store.MessageRow) {
			m.ConversationType, m.PeerID = "room", nil
		}, ""},
		// 群里的图片同样只带元数据过网，判据与私聊一致。
		{"群消息图片（有 blob）", func(m *store.MessageRow) {
			m.ConversationType, m.PeerID, m.RoomID, m.Kind, m.BlobID = "room", nil, &room, "image", &blobID
		}, store.OutboxKindMessage},
		// v0.27.0：图片可以跨节点了，但必须带 blob_id —— 没有 blob 的图片
		// 到了对端只能显示一个空框，而发送方看起来「已发出」。
		{"图片（有 blob）", func(m *store.MessageRow) { m.Kind = "image"; m.BlobID = &blobID }, store.OutboxKindMessage},
		{"图片（缺 blob）", func(m *store.MessageRow) { m.Kind = "image" }, ""},
		{"图片（空 blob）", func(m *store.MessageRow) {
			empty := ""
			m.Kind = "image"
			m.BlobID = &empty
		}, ""},
		{"未知 kind", func(m *store.MessageRow) { m.Kind = "voice" }, ""},
		{"没有发送者", func(m *store.MessageRow) { m.SenderID = nil }, ""},
		{"没有接收者", func(m *store.MessageRow) { m.PeerID = nil }, ""},
		{"群消息且已撤回", func(m *store.MessageRow) {
			m.ConversationType, m.PeerID, m.RoomID = "room", nil, &room
			m.RecalledAt = &recalled
		}, store.OutboxKindRecall},
	}
	for _, c := range cases {
		m := base
		c.mut(&m)
		if got := outboundKindFor(m); got != c.want {
			t.Fatalf("%s：outboundKindFor = %q，期望 %q", c.name, got, c.want)
		}
	}
}

// TestS2SErrorRetryable 判据必须是「这次失败会不会自己好」。
//
// 分错两个方向的代价都很实在：
//   - 把 4xx 当可重试 → 一条不合法的消息每 5 分钟重试一次，永远不停；
//   - 把 5xx 当永久 → 对端重启 30 秒期间发的消息全部丢在半路。
func TestS2SErrorRetryable(t *testing.T) {
	retry := []int{401, 429, 500, 502, 503, 504}
	stop := []int{400, 403, 404, 409, 413, 422}
	for _, st := range retry {
		e := &federation.S2SError{Status: st}
		if !e.Retryable() {
			t.Fatalf("状态 %d 应可重试", st)
		}
	}
	for _, st := range stop {
		e := &federation.S2SError{Status: st}
		if e.Retryable() {
			t.Fatalf("状态 %d 应视为永久失败，不该无限重试", st)
		}
	}
}
