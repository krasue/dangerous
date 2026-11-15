package fedsync

import (
	"sync"
	"time"
)

// 同步任务的闸门与状态寄存器（v0.26.2）。
//
// 为什么要多加这一层：强制同步原来是「请求进来 → 跑完 → 响应」。
// 一轮的时长取决于账号数量，600 个账号跨页拉完就超过 http.Server 的
// WriteTimeout=15s，客户端看到的是「连接被关闭」，而后台其实已经把活干完了。
// 用户以为失败、再点一次，于是真的又跑一轮。**把「下命令」和「看进度」
// 拆成两个请求，是这类接口唯一稳的形态。**
//
// 闸门还顺带修掉一个原本就存在的隐患：后台每 60s 一轮的循环与手点一次
// 强制同步会同时跑 —— 两边都在写 federation_peers 的游标、都在采纳清单。
// 现在两者共用同一把闸门，「任何时刻只有一轮在跑」成为结构性保证。
//
// 抽成独立的 runner 而不是散在 Syncer 里，是为了能在没有数据库的情况下
// 单测：Syncer 依赖 store，而闸门的错（并发两轮、状态不落地、generation
// 对不上）与数据库毫无关系。

// RunStatus 是一轮同步的状态快照（前端轮询直接吃这个结构）。
type RunStatus struct {
	// Running 为真时其余结果字段都还没有意义。
	Running bool `json:"running"`
	// Reason 是触发来源：manual（管理端「立即同步一次」）/ auto（后台循环）。
	Reason string `json:"reason"`
	// Generation 单调递增。前端靠它判断「我等的那一轮跑完了没有」——
	// 不能用 StartedAt 比较：同一毫秒内可能启动两轮，时间戳分不开。
	Generation uint64     `json:"generation"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	ElapsedMS  int64      `json:"elapsed_ms"`

	Adopted bool  `json:"manifest_adopted"`
	Rev     int64 `json:"manifest_rev"`
	Pulled  int   `json:"pulled"`
	Friends int   `json:"friends"`
	// Rooms 是本轮写入的房间副本数（v0.28.0）。与 Friends 一样单独计数：
	// 它和账号目录的 Pulled 是两种量纲，加在一起看不出任何东西。
	Rooms int `json:"rooms"`
	// Bots 是本轮写入的机器人配置副本数（v0.49.0）。同样单独计数 ——
	// 「机器人回不回话」和「账号同步了几条」是两件不同的事。
	Bots int `json:"bots"`
	// Learning 是本轮写入的学习条目副本数（知识 + 记忆，v0.53.0）。
	// 与 Bots 分开：机器人配置是几十行，知识库是几千条，混在一起看不出量级差。
	Learning int `json:"learning"`
	// Peers 故意不加 omitempty：**单节点时也要是 `[]` 而不是缺字段**。
	// 少了这个字段，前端 `(r.peers || [])` 与「对端全失败」看起来一模一样；
	// v0.26.2 的验收就是这么抓到它的（26 项里红了 1 项）。
	Peers []PeerResult `json:"peers"`

	// FriendPending / FriendPendingDead 是孤儿好友关系的两个计数（v0.52.0）。
	//
	// 为什么必须进这个结构体而不是只写日志：挂起是「一条关系还没落库」，
	// 它在 friendship 表里**什么都没有**，任何按表的指标都看不见它。
	// 只留一行 WARN 是不够的 —— 日志会轮转、会被忽略，而一个能随时读到的
	// 数字才有人盯。
	//
	// 两个数分开而不是给一个总数：pending = 还在等（正常），
	// dead = 等够了、大概率对端已把账号硬删（要人处理）。
	// 合成一个数会让一条 7 天前就该看的孤儿淹没在正常的等待里。
	//
	// 不加 omitempty：单节点 / 刚启动时也要显式给 0，
	// 理由与 Peers 那条相同 —— 缺字段和 0 在 JSON 上必须可区分。
	// 读失败时留 0 并把错误写进日志（见 fillFriendSuspensionCounts）：
	// 这个计数是可选信息，不该让整轮同步或健康检查因它失败。
	FriendPending     int `json:"friend_pending"`
	FriendPendingDead int `json:"friend_pending_dead"`

	// AdoptError 是清单采纳的失败原因。它**不阻断**同步（可能只是某个对端
	// 连不上，其余节点照样能同步），所以不能塞进 Error 让整轮判定为失败。
	AdoptError string `json:"adopt_error,omitempty"`
	// Error 是整轮的致命错误（目前只有「读清单失败」一种）。
	Error string `json:"error,omitempty"`
	// Aborted 表示这一轮被进程退出/超时中断，结果不可信 —— 让前端别把
	// 半轮的 pulled 当成「已经同步完了」。
	Aborted bool `json:"aborted,omitempty"`
}

// runner 是「一轮同步正在跑」的闸门 + 状态寄存器。
type runner struct {
	mu   sync.Mutex
	gen  uint64
	cur  RunStatus // 在跑的（或最后启动的那一轮的启动信息）
	last RunStatus // 最近一次结束的结果
	now  func() time.Time
}

func newRunner() *runner {
	return &runner{now: time.Now}
}

// begin 尝试占住闸门。ok 为假表示已有一轮在跑，此时返回的是**正在跑的那一轮**
// 的状态 —— 调用方（和前端）可以直接拿它的 generation 去等，不必自己判断。
func (r *runner) begin(reason string) (RunStatus, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur.Running {
		return r.cur, false
	}
	r.gen++
	r.cur = RunStatus{
		Running:    true,
		Reason:     reason,
		Generation: r.gen,
		StartedAt:  r.now(),
		Peers:      []PeerResult{},
	}
	return r.cur, true
}

// finish 收轮：补齐结束时间与耗时，写进 last，并让闸门放开。
//
// Generation / StartedAt / Reason 一律以 begin 时记下的为准，不接受 res 里带来的值 ——
// 少写一行赋值就会让前端「等的那个 generation 永远等不到」，而现象是
// 进度条一直转到超时，没有任何报错。
func (r *runner) finish(res RunStatus) RunStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	end := r.now()
	res.Running = false
	res.Generation = r.cur.Generation
	res.StartedAt = r.cur.StartedAt
	if res.Reason == "" {
		res.Reason = r.cur.Reason
	}
	res.FinishedAt = &end
	if !res.StartedAt.IsZero() {
		res.ElapsedMS = end.Sub(res.StartedAt).Milliseconds()
	}
	if res.Peers == nil {
		res.Peers = []PeerResult{}
	}
	r.cur = RunStatus{
		Running:    false,
		Reason:     res.Reason,
		Generation: res.Generation,
		StartedAt:  res.StartedAt,
		Peers:      []PeerResult{},
	}
	r.last = res
	return res
}

// snapshot 返回（在跑的那一轮 / 空闲时最后启动的那一轮，最近一次结束的结果）。
//
// 返回副本：调用方拿着它去拼 JSON，不能让它和正在跑的那一轮共享切片。
func (r *runner) snapshot() (RunStatus, RunStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.cur
	last := r.last
	// cur 只带启动信息，peers 与它无关；给空数组而不是 null，
	// 让「这一轮还没开始拉」和「对端列表为空」在 JSON 上同形，前端不用分两种判断。
	cur.Peers = []PeerResult{}
	last.Peers = append([]PeerResult{}, last.Peers...)
	return cur, last
}
