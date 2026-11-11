package avcall

import (
	"context"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/ws"
)

// Deliverer 把一帧推给**本机**上的某个账号。
//
// 定义成接口而不是直接用 *ws.Hub，只有一个目的：让「幽灵呼叫 = 0」这条红线
// 可以被断言。那条红线的事实是「被叫侧一个 WS 帧都没收到」，而它必须靠
// **计数**证明 —— 肉眼看日志只能是抽样，抽样证明不了「零」。
// 测试注入一个记账的实现，生产注入 LocalDeliverer，两条路径的行为逐字相同。
type Deliverer interface {
	// Push 推给账号全部在线设备，返回成功写入的 device_key 列表。
	// exclude 里的设备跳过（「接听的那台不必再收到终态帧」）。
	Push(accountID int64, f ws.Frame, exclude []string) []string
	// PushDevices 只推给**指定的**设备，返回成功写入的 device_key 列表。
	//
	// 与 Push 分开而不是用「exclude 取补集」表达，是因为「补集」要先把在线表
	// 再读一遍 —— 而那份列表随时会变，两次读之间的差异会变成「占用了 d1
	// 却把 invite 也推给了 d2」。占用和投递必须是同一份名单。
	PushDevices(accountID int64, devices []string, f ws.Frame) []string
	// Online 返回账号当前的在线 device_key 列表（可能为空）。
	Online(accountID int64) []string
}

// LocalDeliverer 是基于 ws.Hub 的本机实现。
type LocalDeliverer struct {
	hub *ws.Hub
}

// NewLocalDeliverer 构造本机投递器。hub 为 nil 时所有方法安全降级为空操作。
func NewLocalDeliverer(hub *ws.Hub) *LocalDeliverer {
	return &LocalDeliverer{hub: hub}
}

// Push 逐设备推送（而不是 Hub.PushToAccount 一把梭）的唯一理由是 exclude：
// 接听的那台设备已经知道通话建立了，再收一条 call.state{ended} 会让它
// 把刚接通的界面立刻关掉。
func (d *LocalDeliverer) Push(accountID int64, f ws.Frame, exclude []string) []string {
	if d == nil || d.hub == nil || accountID <= 0 {
		return nil
	}
	skip := make(map[string]struct{}, len(exclude))
	for _, e := range exclude {
		skip[e] = struct{}{}
	}
	var sent []string
	for _, dev := range d.hub.OnlineDevices(accountID) {
		if _, ok := skip[dev]; ok {
			continue
		}
		if err := d.hub.PushToDevice(dev, f); err == nil {
			sent = append(sent, dev)
		}
	}
	return sent
}

// PushDevices 只推给指定设备。
//
// 不校验「这些设备现在还在线」：名单来自 ReserveFor 的返回值，那一刻它们都在线，
// 而这里逐个 PushToDevice 时若设备刚好断线，PushToDevice 返回 ErrDeviceOffline，
// 该设备就不会出现在 sent 里 —— 调用方据此判断「有没有真的送到」。
func (d *LocalDeliverer) PushDevices(accountID int64, devices []string, f ws.Frame) []string {
	if d == nil || d.hub == nil || accountID <= 0 {
		return nil
	}
	var sent []string
	for _, dev := range devices {
		if err := d.hub.PushToDevice(dev, f); err == nil {
			sent = append(sent, dev)
		}
	}
	return sent
}

// Online 直接读 Hub 的在线表。
func (d *LocalDeliverer) Online(accountID int64) []string {
	if d == nil || d.hub == nil {
		return nil
	}
	return d.hub.OnlineDevices(accountID)
}

// PeerSource 提供「从本机怎么走到某个节点」。
//
// 与 fedsync 的出站派发**共用同一张覆盖表**（config.PeerAPI 优先，其次清单里
// 的 API 地址）。分开维护两份地址必然出现「消息推得出去、呼叫打不通」，
// 而两边都不报错 —— 一边看延迟、一边看 409，谁都想不到是地址不一致。
type PeerSource interface {
	PeerAPIs(ctx context.Context) (map[int16]string, error)
}

// RemoteDeliverer 向**其他节点**投递一次呼叫信令。
//
// 🔴 它是同步的、不落盘的、不重试的 RPC，跑在既有的签名通道上（架构 §2.2）。
// 不用 fedsync outbox 的三条理由按重要性：outbox 拿不回同步裁决（→ 幽灵呼叫）、
// 它的 45s TTL 与 1h 重试窗口语义相反、组内串行会让电话的故障拖慢文字消息。
type RemoteDeliverer interface {
	// Peers 返回可达节点 → apiBase（**不含本机**）。
	Peers(ctx context.Context) map[int16]string
	// Signal 向单个节点发一次信令。拿不到回执就是没送到，不猜。
	Signal(ctx context.Context, apiBase string, req federation.CallSignal) (federation.CallSignalAck, error)
}

// FederatedDeliverer 是 RemoteDeliverer 的生产实现。
type FederatedDeliverer struct {
	client *federation.Client
	peers  PeerSource
	// self 是本机节点号：Peers 要把自己摘掉（自己那台走 LocalDeliverer，
	// 走 S2S 绕一圈会多 2 个超时窗口，而且签名校验面对自己的公钥也会过 ——
	// 于是「本地投递失败」会变成「跨节点投递成功」，排障时完全看不懂）。
	self int16
}

// NewFederatedDeliverer 构造跨节点投递器。
func NewFederatedDeliverer(client *federation.Client, peers PeerSource, self int16) *FederatedDeliverer {
	return &FederatedDeliverer{client: client, peers: peers, self: self}
}

// Peers 返回除本机外的全部可达节点。
//
// 清单读失败时返回空表而不是报错：呼叫是「现在就要」的交互，等一轮重试
// 已经超过 45s 了。返回空表的结果是 peer_offline —— 一个用户能看懂、
// 运维能据此去查清单的答案。
func (d *FederatedDeliverer) Peers(ctx context.Context) map[int16]string {
	out := make(map[int16]string)
	if d == nil || d.peers == nil {
		return out
	}
	all, err := d.peers.PeerAPIs(ctx)
	if err != nil {
		return out
	}
	for node, api := range all {
		if node == d.self || api == "" {
			continue
		}
		out[node] = api
	}
	return out
}

// Signal 发一次 S2S 信令。
func (d *FederatedDeliverer) Signal(ctx context.Context, apiBase string,
	req federation.CallSignal) (federation.CallSignalAck, error) {
	if d == nil || d.client == nil {
		return federation.CallSignalAck{}, errNoRemoteDeliverer
	}
	return d.client.PostCallSignal(ctx, apiBase, req)
}
