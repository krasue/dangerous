// Package warnonce 提供「同一件事只说一次」的去重表。
//
// ── 为什么需要它 ──
// 本项目有两处「同一个对象会被反复遇到、每次都可能失败」的路径：
//
//	· fedsync.syncLearning：一条解不开的学习条目，只要游标没越过它
//	  （holdback / 失败不推进游标），每一轮同步都会重新拉到、重新解不开；
//	· learn.PickCandidates：一条解不开的条目，**每次回话**都会被扫到。
//
// 两处都不该沉默（沉默的后果是「机器人知道得比原来少，而日志里没有一个字」），
// 也都不能每次都说话 —— v0.55.0 之前那 1307 条日志的形状就是
// 「每轮重试同一条 + 每次都说」，它把真正的新问题埋掉了。
// 所以口径是：**说，但同一条只说一次**。
//
// ── 为什么是一个独立的小包，而不是各处各写一份 ──
// 这张表的语义只有三条（按 key 去重 / 满即清空 / nil 安全），但每一条都能写错，
// 而写错的表现只是「日志更多」或「日志更少」—— 两种都不会让别的测试变红。
// 两处各写一份，等于给同一个语义留两个可以各自走偏的实现。
//
// 🔴 它**不是**计数器，也**不是**指标：表的长度永远不该被当成「有多少条坏数据」
// 上报（那是一个完全不同的数字，见 fedsync 的 learningSyncStats 注释）。
// 它只回答一个问题：「这个 key 是不是第一次出现」。
package warnonce

import (
	"fmt"
	"strings"
	"sync"
)

// DefaultCapacity 是默认容量。2048 的依据：它要覆盖「一台机器上可能同时
// 坏掉的条目数」这个量级（单机器人几千条知识，单条正文上限 4000 字符），
// 而每个 key 只有几十字节 —— 2048 条不到 200KB。
const DefaultCapacity = 2048

// Table 是一张按 key 去重的「第一次」表。零值不可用，用 New 构造。
//
// 所有方法并发安全：fedsync 的同步协程与 learn 的请求协程都可能同时进。
type Table struct {
	mu       sync.Mutex
	seen     map[string]struct{}
	capacity int
}

// New 构造一张容量为 capacity 的表。capacity <= 0 时取 DefaultCapacity。
func New(capacity int) *Table {
	if capacity <= 0 {
		capacity = DefaultCapacity
	}
	return &Table{seen: make(map[string]struct{}, capacity), capacity: capacity}
}

// Key 把若干标识拼成一个去重键。
//
// 分隔符用 "|" 而不是 ":"：本项目里 ":" 是 AAD / 命名空间的分隔符
// （learn:<bot>:<item>:<field>），日志里两种混在一起时很难看出哪一层是对的。
//
// ⚠️ 拼接本身不做转义，所以调用方传进来的每一段都不该含 "|"。
// 现有两个调用点传的都是数字 id（节点号 / 条目 id / bot_id），没有这个问题。
func Key(parts ...any) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte('|')
		}
		fmt.Fprint(&b, p)
	}
	return b.String()
}

// First 报告 key 是不是第一次出现。**nil 接收者返回 true**。
//
// 为什么 nil 时返回 true（宁可吵，不要静默）：nil 只可能来自「装配漏了」。
// 装配漏了的时候，沉默会让「解不开」这件事彻底不可见 —— 而那正是这个包存在
// 的理由；吵会有人来修装配。生产路径上 Table 由构造函数创建，所以这个分支
// 不该出现（出现就是 bug，且会以日志过多的形式暴露自己）。
func (t *Table) First(key string) bool {
	if t == nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.seen[key]; ok {
		return false
	}
	if len(t.seen) >= t.capacity {
		// 满即清空：这张表只服务于「最近的重复」，不做 LRU 之类的淘汰算法。
		// 清空的代价是「很久以后同一条会再说一次」，远小于「表无限增长」
		// （几千条知识 × 永不重启的进程 = 内存只涨不落，而且没人会想到查这里）。
		t.seen = make(map[string]struct{}, t.capacity)
	}
	t.seen[key] = struct{}{}
	return true
}

// Len 返回表里当前的 key 数。**仅供测试与自检**，不要当指标上报
// （理由见包注释最后一段）。
func (t *Table) Len() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.seen)
}

// Reset 清空表。用于测试，以及「把已经说过的告警再打开一次」这类运维钩子。
func (t *Table) Reset() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seen = make(map[string]struct{}, t.capacity)
}
