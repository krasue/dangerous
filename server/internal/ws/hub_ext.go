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
