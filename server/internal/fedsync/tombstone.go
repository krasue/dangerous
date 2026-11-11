// 墓碑的「委托声明」规则（v0.38.5）。
//
// ── 问题 ──
//
// 所有远端落库校验里都有一条「归属必须等于签名者」：一台节点只许声明自己
// 说了算的行。它对**内容**是对的（不然任何节点都能把别人的动态改掉），
// 但对**墓碑**会卡死一条真实路径：
//
//	A 点赞了一篇文章；家在 n0，人在 n1 登录。
//	这一行 like 的权威在 n0（origin_node = NULL），n1 上是一份副本（origin_node = 0）。
//	她在 n1 点了取消赞 → n1 把副本行的 removed_at 置上（本机立刻生效）、
//	fed_seq 涨号 → n1 把这条墓碑声明出去（导出条件已放宽成「本机权威或墓碑」）。
//	墓碑到达 n0 时带着 HomeNode = 0，而签名者是 n1 →
//	旧校验判「越权」，**整轮同步直接返回 error、游标不推进**。
//
// 后果比原来的 bug 更糟：不是「少一条赞」，而是这台对端的公众号互动 /
// 朋友圈同步**永久卡在那一条事件上**（每轮重试、每轮同样失败）。
//
// ── 规则 ──
//
// 墓碑可以来自「非归属节点」：它表达的是「这一行没了」，不含任何内容，
// 而且删除只单向置位（removed_at / deleted_at 一旦写了不会回到 NULL），
// 所以不存在「用墓碑反复覆盖」的空间 —— 最坏情况是一条本来就该消失的记录
// 提前消失，这与「节点被拿下 = 全网身份可被冒充」属于同一档已接受的风险
// （见 httpapi/federation_msg.go 的信任模型注释）。
//
// 非墓碑（内容 / 点赞活行）仍然必须 HomeNode == 签名者，一个字都没放宽。
package fedsync

// tombstoneClaimsAllowed 判断「这条事件允许的声明者」是否包含签名者。
//
// declaredHome 是 wire 里的 HomeNode，peerNode 是签名者，tombstone 表示
// 这一条是墓碑（动/评的 deleted_at 非空，或赞的 removed）。
func tombstoneClaimsAllowed(declaredHome, peerNode int16, tombstone bool) bool {
	if declaredHome == peerNode {
		return true
	}
	return tombstone
}
