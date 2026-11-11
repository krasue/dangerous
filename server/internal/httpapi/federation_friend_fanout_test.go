package httpapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestFriendEventsBroadcastToAllNodes 钉住 v0.37.0 的核心改动：
// 好友事件从「精确投递给需要知道的那一台」改成「全网广播，每台都应用」。
//
// 为什么必须这样改：精确投递的前提是「用户只在自己家节点登录」。联邦存在的
// 意义恰好是异地登录，于是那个前提让整条链路断成两截 ——
//
//   - A 在 n1 登录（家在 n0）申请加 B，事件按矩阵投给 B 的家节点；
//   - B 若在 n0 登录，他在 n0 上看到的那条申请是真的，但**受理动作**要落到
//     n0 本地 —— 而 n0 上压根没有这条申请（它落在别处），accept 直接失败；
//   - 两边日志都干净，用户只看到「加了没反应 / 一直等待验证」。
//
// 与 v0.36.1 的代发测试同理，这里用源码断言：这条不变量一旦被谁"顺手优化"
// 回去（比如为了省 N-1 条出站任务改回按家节点投递），不会有任何单测变红，
// 只有真的两台机器 + 异地登录才会暴露。
func TestFriendEventsBroadcastToAllNodes(t *testing.T) {
	friends := mustRead(t, "friends.go")
	event := mustRead(t, "federation_friend_event.go")
	wire := mustRead(t, filepath.Join("..", "federation", "wire.go"))
	nudge := mustRead(t, filepath.Join("..", "fedsync", "nudge.go"))

	// 1) 本地动作必须走广播入口。四处调用点：申请、accept/reject、cancel、dissolve。
	if n := strings.Count(friends, "app.federateFriendEvent("); n < 3 {
		t.Errorf("friends.go 里 app.federateFriendEvent( 只出现 %d 次（期望 ≥3：申请 / 受理 / 解除）—— "+
			"少一处就是那个动作只在本机生效，异地登录看不到", n)
	}
	// 2) 按家节点单点投递的旧路子必须彻底消失。
	if strings.Contains(friends, "remoteHomeNode") {
		t.Error("friends.go 里又出现了 remoteHomeNode：好友事件被按家节点单点投递了，" +
			"异地登录时那条申请会落在用户不登录的机器上")
	}
	// 3) 接收端不能再按方向矩阵筛选。
	if strings.Contains(event, "PlacementOK") {
		t.Error("federation_friend_event.go 又在用 PlacementOK 过滤事件 —— 全网广播后每台都必须应用")
	}
	if !strings.Contains(event, ".AppliesHere(") {
		t.Error("federation_friend_event.go 缺少 AppliesHere 校验（至少应挡住「签名者是自己」）")
	}
	// 4) 广播要有节点清单来源。
	if !strings.Contains(event, "PeerNodeIDs(") {
		t.Error("federation_friend_event.go 缺少 PeerNodeIDs：广播没有收件人清单")
	}
	if !strings.Contains(nudge, "func (s *Syncer) PeerNodeIDs(") {
		t.Error("fedsync 里没有 PeerNodeIDs —— 广播无处取对端列表")
	}
	// 5) 自签自取必须被拒。
	if !strings.Contains(wire, "return self != peer") {
		t.Error("PushFriendEvent.AppliesHere 丢了 self != peer 否决项：自签自取的事件会被应用")
	}
}

// mustRead 读本包（或相对路径）下的源码；读不到就是测试基础设施坏了，直接 fail。
func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读 %s: %v", p, err)
	}
	return string(b)
}
