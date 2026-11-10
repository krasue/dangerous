package fedsync

import (
	"testing"
	"time"
)

// TestNudgeOutboxNeverBlocks 连发一万次唤醒也不能阻塞调用方。
//
// 🔴 这个函数跑在**发送消息的请求线程**上。一旦它阻塞（比如实现成无缓冲 channel
// 的阻塞发送），派发器卡住就会让所有用户的「发送」按钮变慢 —— 一个纯粹的优化
// 直接变成新的故障点。容量 1 + default 的意义就在这里。
func TestNudgeOutboxNeverBlocks(t *testing.T) {
	s := &Syncer{nudge: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() {
		for i := 0; i < 10000; i++ {
			s.NudgeOutbox()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("NudgeOutbox 阻塞了：容量 1 的 channel 必须配 select/default")
	}
	// 合并语义：一万次唤醒只排队一次（派发器跑一趟就会把到期任务一起取走）。
	if len(s.nudge) != 1 {
		t.Fatalf("待处理唤醒 = %d，期望 1（应当合并）", len(s.nudge))
	}
}

// TestNotifyDirectoryChangedNeverBlocks 同理：注册/审批路径上不能因为对端挂了而卡住。
func TestNotifyDirectoryChangedNeverBlocks(t *testing.T) {
	s := &Syncer{dirNudge: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() {
		for i := 0; i < 10000; i++ {
			s.NotifyDirectoryChanged()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("NotifyDirectoryChanged 阻塞了")
	}
	if len(s.dirNudge) != 1 {
		t.Fatalf("待处理轻推 = %d，期望 1（应当合并）", len(s.dirNudge))
	}
}

// TestNilSyncerNudgeIsSafe 单机部署（未启用联邦）时 FedSync 为 nil，
// 调用点不该为此到处写 if；两个方法必须能在 nil 接收者上安全返回。
func TestNilSyncerNudgeIsSafe(t *testing.T) {
	var s *Syncer
	s.NudgeOutbox()
	s.NotifyDirectoryChanged()
	if n, err := s.PullDirectoryOnly(t.Context()); n != 0 || err != nil {
		t.Fatalf("nil Syncer 的 PullDirectoryOnly = (%d, %v)，期望 (0, nil)", n, err)
	}
}
