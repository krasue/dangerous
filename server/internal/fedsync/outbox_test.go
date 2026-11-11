package fedsync

import (
	"errors"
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
		// v0.39.0：语音也是「元数据过网」，判据比图片多一条 —— 时长必须在范围内。
		// 对端的 messages_duration_ms_check 会拒绝越界值，于是任务无限重试，
		// 而本机日志只有一行「出站任务失败」。
		{"语音（blob + 时长齐全）", func(m *store.MessageRow) {
			ms := 12000
			m.Kind, m.BlobID, m.DurationMS = "voice", &blobID, &ms
		}, store.OutboxKindMessage},
		{"语音（缺 blob）", func(m *store.MessageRow) {
			ms := 12000
			m.Kind, m.DurationMS = "voice", &ms
		}, ""},
		{"语音（缺时长）", func(m *store.MessageRow) {
			m.Kind, m.BlobID = "voice", &blobID
		}, ""},
		{"语音（时长 0）", func(m *store.MessageRow) {
			ms := 0
			m.Kind, m.BlobID, m.DurationMS = "voice", &blobID, &ms
		}, ""},
		{"语音（时长 60001）", func(m *store.MessageRow) {
			ms := 60001
			m.Kind, m.BlobID, m.DurationMS = "voice", &blobID, &ms
		}, ""},
		{"未知 kind", func(m *store.MessageRow) { m.Kind = "file" }, ""},
		{"没有发送者", func(m *store.MessageRow) { m.SenderID = nil }, ""},
		{"没有接收者", func(m *store.MessageRow) { m.PeerID = nil }, ""},
		{"群消息且已撤回", func(m *store.MessageRow) {
			m.ConversationType, m.PeerID, m.RoomID = "room", nil, &room
			m.RecalledAt = &recalled
		}, store.OutboxKindRecall},
		// 🔴 撤回态的**媒体**消息（v0.39.0 修的真实缺陷）。
		//
		// RecallMessage 的实现是 `SET blob_id = NULL, recalled_at = now()`，
		// 所以「已撤回的语音/图片」必然没有 blob_id、也必然没有 duration_ms 的语义。
		// 若撤回判据写在 kind 判据**之后**，这三条会从 kind 分支静默 return ""：
		// 撤回任务不入队、不报错、**没有任何日志**，对端永久保留那条本该消失的消息。
		//
		// 这三条用例的价值不在今天，在于半年后有人「整理判断顺序」时它会红。
		{"图片（已撤回、blob 已置空）", func(m *store.MessageRow) {
			m.Kind, m.BlobID, m.RecalledAt = "image", nil, &recalled
		}, store.OutboxKindRecall},
		{"语音（已撤回、blob 与时长都已置空）", func(m *store.MessageRow) {
			m.Kind, m.BlobID, m.DurationMS, m.RecalledAt = "voice", nil, nil, &recalled
		}, store.OutboxKindRecall},
		{"群里的语音（已撤回）", func(m *store.MessageRow) {
			m.ConversationType, m.PeerID, m.RoomID = "room", nil, &room
			m.Kind, m.BlobID, m.RecalledAt = "voice", nil, &recalled
		}, store.OutboxKindRecall},
		{"已撤回但 blob 还在（半更新 / 旧数据）", func(m *store.MessageRow) {
			m.Kind, m.BlobID, m.RecalledAt = "voice", &blobID, &recalled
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

// TestOutboxOutcomeDeadOrRetry 把「判据」和「处置」接上线。
//
// 🔴 这是 v0.33.1 补的一条，因为上面那个测试**一直在通过，而线上一直在错**：
// Retryable() 早就正确回答了「这个 4xx 不值得重试」，可派发器拿到这个答案后
// 只是把下次重试时间推到 5 分钟后 —— 判据说对了话，没有人照它做。
// 单测钉住了判据的形状，钉不住「拿到判据之后干了什么」。
//
// 真实事故：n0 上 92 行 `409 unknown_peer`，attempts=10，每 5 分钟重来一次，
// 队列永不归零。所以这条测试断言的不是「Retryable 返回什么」，
// 而是「这条失败最终会不会从队列里消失」。
func TestOutboxOutcomeDeadOrRetry(t *testing.T) {
	cases := []struct {
		name string
		err  error
		dead bool
	}{
		{"409 接收者不属于本节点（v0.32.0 广播的必然产物）",
			&federation.S2SError{Path: "/api/v1/federation/message", Status: 409,
				Body: `{"error":{"code":"unknown_peer","message":"接收者不属于本节点"}}`}, true},
		{"403 双方不是好友", &federation.S2SError{Status: 403, Body: "not_friend"}, true},
		{"400 消息内容不合法", &federation.S2SError{Status: 400}, true},
		{"404 本机消息已不存在", &federation.S2SError{Path: "local", Status: 404}, true},
		// 可重试的一侧：判死就是「把一次重启变成一条永久丢失的消息」。
		{"503 目录还没同步到本节点", &federation.S2SError{Status: 503}, false},
		{"401 时钟漂移 / 对端换了密钥", &federation.S2SError{Status: 401}, false},
		{"429 对端限流", &federation.S2SError{Status: 429}, false},
		{"500 对端内部错误", &federation.S2SError{Status: 500}, false},
		// 网络层错误根本不是 S2SError，必须留在重试队伍里。
		{"网络错误", errors.New("dial tcp 10.0.0.2:8080: i/o timeout"), false},
	}
	for _, c := range cases {
		dead, next := outboxOutcome(c.err, 3)
		if dead != c.dead {
			t.Fatalf("%s：dead = %v，期望 %v", c.name, dead, c.dead)
		}
		if !dead && next <= 0 {
			t.Fatalf("%s：不判死就必须给出正的重试间隔，实际 %v", c.name, next)
		}
		if dead && next != 0 {
			t.Fatalf("%s：判死的行不该再带重试间隔，实际 %v", c.name, next)
		}
	}
}
