// 机器人回复的联邦复制守卫（v0.58.0）。
//
// 背景（真实用户报障）：在 A 节点登录和机器人对话，换到 B 节点只看得到自己说的话，
// 看不到机器人的回复。根因是真人消息落库后会入联邦 outbox（messages.go），
// 而机器人回复的 sendAnswer 只做「本地落库 + WS/Web Push」，从未入 outbox ——
// 回复只存在于 A 的库里，B 的库压根没有这条消息。
//
// 🔴 这批测试是**行为级**而非源码级：真正调用 sendAnswer，注入一个记录调用的
// FederationReplicator，断言「落库成功后确实广播、参数对、失败时不广播、群聊也广播」。
// 只断言源码里出现一行 s.replicate(...) 是不够的 —— 那行可能在错误的位置（落库前、
// 错误分支里），或者参数传错（messageID 传成 trigger 的），源码断言全都看不出来。
package bot

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/store"
)

// captureReplicator 记录广播调用；不碰节点清单 / outbox，正是窄接口的用处。
type captureReplicator struct {
	calls []replicateCall
}

type replicateCall struct {
	convKey   string
	messageID string
}

func (c *captureReplicator) replicate(_ context.Context, convKey, messageID string) {
	c.calls = append(c.calls, replicateCall{convKey: convKey, messageID: messageID})
}

// failingReplicateChat 让写库失败，用来证明「写库失败就不广播」——
// 与 failingChat 同理：不能让一条不存在于库里的 messageID 被排进 outbox。
type failingReplicateChat struct{ *fakeChatStore }

func (f *failingReplicateChat) CreateMessage(ctx context.Context, p store.CreateMessageParams) (store.CreateMessageResult, error) {
	return store.CreateMessageResult{}, errors.New("db down")
}

func newReplicateTestService(t *testing.T, chat ChatStore, rep FederationReplicator) *Service {
	t.Helper()
	cipher, err := crypto.NewMessageCipher(strings.Repeat("d4", 32), "")
	if err != nil {
		t.Fatalf("构造 MessageCipher: %v", err)
	}
	svc := NewService(ServiceDeps{
		Chat: chat, Cipher: cipher, Replicate: rep,
		Sync: &captureSync{},
		// 不启 worker：只测 sendAnswer。
		Config: config.Config{BotEnabled: false},
	})
	t.Cleanup(svc.Close)
	return svc
}

// TestBotReplyEnqueuesFederationReplication 是本次修复的核心断言：
// 私聊回答必须恰好广播 1 次，且参数是「落库的那条回复」的会话键与 messageID。
//
// 关键：messageID 取自 chat.creates[0]，而不是 trigger 的 ev.MessageID ——
// 广播的是**回复**这条新消息（对端据此按 message_id 读密文），不是触发它的用户消息。
// 传错这个值的症状和没广播一样：B 永远看不到回复，只是换了个错法。
func TestBotReplyEnqueuesFederationReplication(t *testing.T) {
	chat := &fakeChatStore{}
	rep := &captureReplicator{}
	svc := newReplicateTestService(t, chat, rep.replicate)

	bot := baseTarget(1)
	ev := TriggerEvent{
		ConversationType: "direct", ConversationKey: "d:7:42",
		MessageID: "msg_trigger", PeerID: 42, SenderID: 42,
	}
	if err := svc.sendAnswer(context.Background(), bot, ev, "机器人回答"); err != nil {
		t.Fatalf("sendAnswer: %v", err)
	}

	if len(rep.calls) != 1 {
		t.Fatalf("广播调用 %d 次，期望恰好 1 次（0 = 回复只在本地，换节点看不到；"+
			">1 = 同一条回复发多份）", len(rep.calls))
	}
	call := rep.calls[0]
	if call.convKey != ev.ConversationKey {
		t.Errorf("广播 convKey = %q，期望 %q（必须落在原会话）", call.convKey, ev.ConversationKey)
	}
	if len(chat.creates) != 1 {
		t.Fatalf("落库 %d 条，期望 1 条", len(chat.creates))
	}
	wantID := chat.creates[0].MessageID
	if call.messageID != wantID {
		t.Errorf("广播 messageID = %q，期望 %q（落库那条回复的 ID，"+
			"不是 trigger 的 %q）", call.messageID, wantID, ev.MessageID)
	}
	if call.messageID == ev.MessageID {
		t.Errorf("广播用了 trigger 的 messageID：对端会按这个 ID 读不到回复的密文")
	}
}

// TestRoomReplyEnqueuesFederationReplication 群聊回复同样要广播 ——
// 机器人不只在私聊里说话，群里被 @ 的回答换节点也得看得到。
func TestRoomReplyEnqueuesFederationReplication(t *testing.T) {
	chat := &fakeChatStore{members: []int64{7, 42, 43}}
	rep := &captureReplicator{}
	svc := newReplicateTestService(t, chat, rep.replicate)

	bot := baseTarget(1)
	ev := TriggerEvent{
		ConversationType: "room", ConversationKey: "r:99",
		RoomID: 99, MessageID: "msg_trigger_room", SenderID: 42,
	}
	if err := svc.sendAnswer(context.Background(), bot, ev, "群里回答"); err != nil {
		t.Fatalf("sendAnswer: %v", err)
	}
	if len(rep.calls) != 1 || rep.calls[0].convKey != "r:99" {
		t.Fatalf("群聊回复广播 = %v，期望恰好 1 次且 convKey=r:99（群聊回复也必须跨节点）", rep.calls)
	}
}

// TestFailedCreateDoesNotReplicate 落库失败时不许广播。
// 派发器按 message_id 读密文；广播一条没落库的消息，对端会收到一个永远解不开的
// 幽灵 ID，而且本地日志一切正常 —— 最难查的那类空转。
func TestFailedCreateDoesNotReplicate(t *testing.T) {
	chat := &failingReplicateChat{fakeChatStore: &fakeChatStore{}}
	rep := &captureReplicator{}
	svc := newReplicateTestService(t, chat, rep.replicate)

	bot := baseTarget(1)
	ev := TriggerEvent{
		ConversationType: "direct", ConversationKey: "d:7:42",
		MessageID: "msg_trigger", PeerID: 42, SenderID: 42,
	}
	if err := svc.sendAnswer(context.Background(), bot, ev, "不会落库的回答"); err == nil {
		t.Fatal("sendAnswer 落库失败时应返回错误")
	}
	if len(rep.calls) != 0 {
		t.Fatalf("落库失败却广播了 %d 次：对端会拿到一个本地不存在的 messageID", len(rep.calls))
	}
}

// TestReplicatorNilIsNoop 未接线（单节点 / 单测）时 nil 不 panic ——
// 保留既有行为：所有没注入 Replicate 的测试与部署形态都不受影响。
func TestReplicatorNilIsNoop(t *testing.T) {
	svc := newReplicateTestService(t, &fakeChatStore{}, nil)
	bot := baseTarget(1)
	ev := TriggerEvent{
		ConversationType: "direct", ConversationKey: "d:7:42",
		MessageID: "msg_trigger", PeerID: 42, SenderID: 42,
	}
	if err := svc.sendAnswer(context.Background(), bot, ev, "单机回答"); err != nil {
		t.Fatalf("sendAnswer（Replicate=nil）不该因未接线而失败: %v", err)
	}
}
