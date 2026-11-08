// 设备绑定索引的回归用例（v0.12.2）。
//
// 背景：devices.device_key 曾经是「全表唯一」，而 UpsertDevice 的 ON CONFLICT
// 只声明了 (account_id, device_key)。同一个浏览器换账号登录时 device_key 不变，
// 后登录的账号必然撞 devices_key_uq → OnConnect 报错 → WS 连接被踢。
//
// 放开成「账号内唯一」之后，同一 device_key 会同时存在于多个账号下，
// 于是连接级内存索引也不能再用裸 device_key 当键 —— 本用例钉住这一点。
package realtime

import "testing"

// 同一 device_key 在两个账号下必须映射到各自的绑定，互不覆盖。
func TestDeviceMapKeyIsolatesAccounts(t *testing.T) {
	if deviceMapKey(7, "k") == deviceMapKey(8, "k") {
		t.Fatalf("deviceMapKey 未按账号区分：%q", deviceMapKey(7, "k"))
	}

	s := NewSync(nil, nil, nil, nil, SyncConfig{}, nil)
	s.devices[deviceMapKey(7, "shared-key")] = &deviceBinding{deviceID: 71, accountID: 7}
	s.devices[deviceMapKey(8, "shared-key")] = &deviceBinding{deviceID: 81, accountID: 8}

	if got := s.binding(7, "shared-key"); got.deviceID != 71 || got.accountID != 7 {
		t.Fatalf("账号 7 取到 %+v，期望 deviceID=71", got)
	}
	if got := s.binding(8, "shared-key"); got.deviceID != 81 || got.accountID != 8 {
		t.Fatalf("账号 8 取到 %+v，期望 deviceID=81", got)
	}
}

// 切账号时旧连接的 OnDisconnect 不能删掉新连接的绑定。
// 这正是裸 device_key 作键会踩的坑：旧连接后断开，把新连接的 binding 抹掉，
// 之后该连接的 ACK / sync_request 全部查不到 deviceID。
func TestDisconnectOfOneAccountKeepsOtherBinding(t *testing.T) {
	s := NewSync(nil, nil, nil, nil, SyncConfig{}, nil)
	s.devices[deviceMapKey(7, "shared-key")] = &deviceBinding{deviceID: 71, accountID: 7}
	s.devices[deviceMapKey(8, "shared-key")] = &deviceBinding{deviceID: 81, accountID: 8}

	// 模拟账号 7 的连接断开后的清理动作
	s.mu.Lock()
	key := deviceMapKey(7, "shared-key")
	delete(s.devices, key)
	delete(s.syncing, key)
	s.mu.Unlock()

	if got := s.binding(8, "shared-key"); got.deviceID != 81 {
		t.Fatalf("账号 7 断开后账号 8 的绑定被抹掉：%+v", got)
	}
	if got := s.binding(7, "shared-key"); got.deviceID != 0 {
		t.Fatalf("账号 7 的绑定应已清除，实际 %+v", got)
	}
}
