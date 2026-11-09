package federation

import (
	"testing"
)

// TestFriendEventPlacement 好友事件的方向矩阵。
//
// 这是 P2 下半场唯一一处「写反了也不报错」的地方：事件推到没有相关账号的
// 节点，那台机器以 409 拒掉，而用户那边只看到「一直等待验证」。
// 所以把 5 个动作 × 该节点是否是接收方 全部枚举钉死。
func TestFriendEventPlacement(t *testing.T) {
	const (
		self = int16(0) // 本节点
		peer = int16(1) // 签名者
	)
	// 五个动作里，「接收方是申请人（FromID）的家节点」的只有 accept / reject。
	cases := []struct {
		action    string
		recvIsReq bool
	}{
		{FriendEventRequest, false},
		{FriendEventAccept, true},
		{FriendEventReject, true},
		{FriendEventCancel, false},
		{FriendEventDissolve, false},
	}
	for _, c := range cases {
		ev := PushFriendEvent{Action: c.action, FromID: 11, ToID: 22}
		if got := ev.ReceiverIsRequester(); got != c.recvIsReq {
			t.Fatalf("%s：ReceiverIsRequester = %v，期望 %v", c.action, got, c.recvIsReq)
		}
		if c.recvIsReq {
			// 申请人（FromID）在本地，对方（ToID）在远端 → 该我处理。
			if !ev.PlacementOK(self, peer, self, peer) {
				t.Fatalf("%s：申请人属于本节点时应当由本节点处理", c.action)
			}
			// 方向反了（申请人在远端）→ 不该我处理。
			if ev.PlacementOK(peer, self, self, peer) {
				t.Fatalf("%s：🔴 申请人在远端时不该由本节点处理（会被 409 拒而用户只看到「等待验证」）", c.action)
			}
		} else {
			// 对方（FromID）在远端，我的人（ToID）在本地 → 该我处理。
			if !ev.PlacementOK(peer, self, self, peer) {
				t.Fatalf("%s：当事人之一在本节点时应当由本节点处理", c.action)
			}
			if ev.PlacementOK(self, peer, self, peer) {
				t.Fatalf("%s：🔴 两个当事人都不在本节点时不该处理", c.action)
			}
		}
		// 签名者自称是本节点：一律不处理。
		if ev.PlacementOK(self, self, self, self) || ev.PlacementOK(peer, self, self, self) {
			t.Fatalf("%s：🔴 签名者等于本节点时必须拒绝", c.action)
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
