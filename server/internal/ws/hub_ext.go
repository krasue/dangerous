package ws

// DisconnectDevice 强制断开单个设备的 WS 连接（设备吊销时调用）。
//
// 这是 T02 对 T01 冻结 Hub 的**新增方法**（不改动任何既有导出签名）：
// 设备吊销必须真正关闭连接，仅 Unregister 会让已建立的 WS 继续挂着。
// 返回是否命中并断开（1 / 0）。
func (h *Hub) DisconnectDevice(deviceID string) int {
	if h == nil || deviceID == "" {
		return 0
	}
	h.mu.RLock()
	c, ok := h.byDevice[deviceID]
	h.mu.RUnlock()
	if !ok {
		return 0
	}
	h.Unregister(deviceID, c)
	_ = c.Close("设备已吊销，连接已断开")
	return 1
}

// PushToAll 把一帧推给当前所有在线账号，返回成功写入的设备数（v0.33.0）。
//
// 用于「全体可见」的广播（公众号新文章）。与逐账号 PushToAccount 的区别只有
// 一点：先取一份账号快照，再解锁逐个推 —— 在持锁状态下推会阻塞注册/注销，
// 而一次推送要跨若干个网络写。
func (h *Hub) PushToAll(f Frame) int {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	ids := make([]int64, 0, len(h.byAccount))
	for id := range h.byAccount {
		ids = append(ids, id)
	}
	h.mu.RUnlock()
	sent := 0
	for _, id := range ids {
		sent += h.PushToAccount(id, f)
	}
	return sent
}
