package federation

import (
	"testing"
)

// TestFriendEventAppliesEverywhere 好友事件的落点：全网广播，每台都应用。
//
// v0.37.0 之前这里是 5×2 的方向矩阵（哪个动作该由哪台处理）。它依赖「用户只在
// 自己家节点登录」，而联邦的核心用途就是异地登录 —— 矩阵一旦成立，异地加好友
// 必然失败，且不报错（申请落在一台他不登录的机器上）。
//
// 所以现在钉的是**反面**：五个动作，只要签名者不是自己，本节点就应当应用。
// 这条断言看着平淡，它的价值在于「谁把方向矩阵加回来，这里就红」。
func TestFriendEventAppliesEverywhere(t *testing.T) {
	const (
		self = int16(0) // 本节点（n0 是合法节点号，不是哨兵）
		peer = int16(1) // 签名者
		third = int16(2) // 第三台节点：三方联邦时，事件也会到这里
	)
	for _, action := range []string{FriendEventRequest, FriendEventAccept,
		FriendEventReject, FriendEventCancel, FriendEventDissolve} {
		ev := PushFriendEvent{Action: action, FromID: 11, ToID: 22}
		if !ev.AppliesHere(self, peer) {
			t.Fatalf("%s：对端发来的事件必须在本节点应用（全网广播）", action)
		}
		// 签名者是谁都不影响：异地登录时签名节点可能是第三台。
		if !ev.AppliesHere(self, third) {
			t.Fatalf("%s：第三台节点代签的事件同样要应用", action)
		}
		// 自签自取：一定是配置事故或冒充。
		if ev.AppliesHere(self, self) {
			t.Fatalf("%s：🔴 签名者等于本节点时必须拒绝", action)
		}
	}
}

// TestKnownFriendAction 动作是闭集：未知动作必须被拒，不能沉默。
//
// 沉默（200）会让「对端把协议改坏了」表现为「好友申请发出去没反应」，
// 而两边日志都干干净净 —— 这类故障只能靠人肉复现，代价极高。
func TestKnownFriendAction(t *testing.T) {
	for _, a := range []string{FriendEventRequest, FriendEventAccept, FriendEventReject,
		FriendEventCancel, FriendEventDissolve} {
		if !KnownFriendAction(a) {
			t.Fatalf("%q 应当被识别", a)
		}
	}
	for _, a := range []string{"", "REQUEST", "block", "unknown", "request "} {
		if KnownFriendAction(a) {
			t.Fatalf("%q 不该被识别为合法动作（大小写与空格都不放宽）", a)
		}
	}
}
