package federation

import (
	"encoding/json"
	"testing"
)

// TestCallAckBusyInvariant 锁定 D2 的派生规则：
//
//	result == "busy"  ⟺  (result != "delivered" && busy == true)
//
// 🔴 为什么这条值得单独一张表：Result 与 Busy 由被叫节点的不同代码路径各自
// 填写，一个改到一半的部署很容易产出「result=busy 但 busy=false」。
// 那不是格式错误，是**语义自相矛盾**：控制器会少算一个忙节点，
// 最终把「对方在通话中」定案成「对方不在线」—— 两句给用户的话指向
// 两个完全不同的下一步动作。
func TestCallAckBusyInvariant(t *testing.T) {
	cases := []struct {
		name string
		ack  CallSignalAck
		want bool
	}{
		{"delivered 不忙", CallSignalAck{Result: CallResultDelivered}, true},
		{"delivered 且忙（不会产出，但公式上允许）",
			CallSignalAck{Result: CallResultDelivered, Busy: true}, true},
		{"busy 且忙（唯一合法形态）",
			CallSignalAck{Result: CallResultBusy, Busy: true}, true},
		{"busy 但不忙（矛盾一）", CallSignalAck{Result: CallResultBusy}, false},
		{"not_here 但忙（矛盾二）", CallSignalAck{Result: CallResultNotHere, Busy: true}, false},
		{"not_here 不忙", CallSignalAck{Result: CallResultNotHere}, true},
		{"unknown_call 不忙", CallSignalAck{Result: CallResultUnknownCall}, true},
	}
	for _, c := range cases {
		if got := c.ack.BusyMatchesResult(); got != c.want {
			t.Fatalf("%s: BusyMatchesResult() = %v，应为 %v", c.name, got, c.want)
		}
	}
}

// TestCallAckWireShape 锁住 busy 的 JSON 键名与省略行为。
//
// 省略规则不是美观问题：busy 为 false 时不出现，控制器的「缺省=不忙」
// 才能与旧节点互通（滚动升级期间 n1 已经会发 busy，n0 还不认识它）。
func TestCallAckWireShape(t *testing.T) {
	b, err := json.Marshal(CallSignalAck{Result: CallResultBusy, Busy: true,
		Devices: []string{"dev-b"}})
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("反序列化失败: %v", err)
	}
	if v, ok := m["busy"]; !ok || v != true {
		t.Fatalf("busy 字段必须出现在 wire 上，实际 %s", string(b))
	}
	if m["result"] != CallResultBusy {
		t.Fatalf("result 应为 busy，实际 %v", m["result"])
	}

	// busy=false 必须整个字段消失（omitempty），否则老对端会看到
	// 一个它不认识的键，而某些严格的解码器会因此整条拒绝。
	b2, err := json.Marshal(CallSignalAck{Result: CallResultDelivered})
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var m2 map[string]any
	if err := json.Unmarshal(b2, &m2); err != nil {
		t.Fatalf("反序列化失败: %v", err)
	}
	if _, ok := m2["busy"]; ok {
		t.Fatalf("busy=false 不该出现在 wire 上，实际 %s", string(b2))
	}
}
