// 回源失败的记账与判死（v0.57.0 / 迁移 0047）。
//
// 这个文件回答一个问题：**一张永远取不到的图，什么时候该被放弃？**
//
// 在此之前 `replicator.go` 的文件头写着「不做失败计数 + 判死……永远重试才是
// 对的」—— 那句话在「失败可以是永久的」这个现实面前不成立。生产上的形状：
// 同一批回源失败从 2026-11-11 起每 5 分钟一条、累计 1307 条，没有任何一条消失过。
// 更要紧的是 `ListBlobsMissingBytes` 按 created_at 取最老的 20 条，
// 所以 20 张永远失败的图就能把 20 个位置全部占满，**排在它们后面的图一次都
// 轮不到**。这不是「重试得慢一点」，是队头把整条队伍堵死。
//
// ── 两条阈值，因为两类失败的代价不对称 ──
//
//	类别                    判早了                        判晚了
//	─────────────────────────────────────────────────────────────────────
//	原因终态（404 等）      几乎无代价：源端明说没有        日志噪音（被 5 分钟节流压着）
//	不可判（网络/5xx/401）  **永久缺图**：30 天 TTL 到期     日志噪音
//	                        连复活都没东西可救
//
// 所以终态**当场放弃**（重试只是把同一个「没有」再问一遍），不可判等满 7 天。
//
// ⚠️ 7 天不是「保守」，是必要的：n0 挂在 cpolar 单点后面，**超过 24 小时的
// 断网是现实可能**，不是极端假设。按 24h 判死，一次家庭宽带故障就变成一批
// 永久缺失的图，而用户点开时只看到「图片加载失败」，没有任何日志能说明原因。
// 反过来 `expires_at` 的 30 天保证 7 天**总是先于** TTL 发生，
// 所以「放弃」这个动作永远来得及被复活（store.ReviveBlobFetches）。
//
// ── 为什么不用「失败 N 次就放弃」──
// tick 间隔是个常量（replTick = 30s）。用次数表达「放弃」，等于把策略绑在
// tick 间隔上：哪天有人把 tick 调到 5 分钟，同一句「100 次」就从 50 分钟
// 变成 8 小时，**而且没有任何一处会报错**。所以 fetch_attempts 只用于排查，
// 不参与判死。
//
// ── 为什么记账只在这里 ──
// 懒拉路径（handleGetImage → fetchBlobIntoLocal）**不写**这四个字段：
// 读的人不该改变被读对象的寿命。用户点开一张图是「读」，它导致「这张图
// 以后不再尝试」是荒谬的 —— 一个人手贱点了几次，就能把一张图判死。
// 而 replicator 是后台主动补齐，它的失败才代表「这台机器拿不到这张图」。
package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/store"
)

// blobGiveUpAfterUnreachable 是「不可判的失败」等多久才放弃。
//
// 抄 0043_federation_friend_pending.sql 的 first_seen_at + 7 天，两处同一把
// 尺子 —— 同一个运维判断（「对方多久不回来就别等了」）不该有两个数字。
//
// 故意是常量而不是配置项：它需要与 expires_at 的 30 天保持「严格小于」的
// 关系，做成可配置就等于把这个约束交给运维去记。要改就改代码，那会过一次评审。
const blobGiveUpAfterUnreachable = 7 * 24 * time.Hour

// classifyBlobFetchErr 判断这次失败是不是「原因本身已经终态」。
//
// 判据不是状态码清单，而是 `S2SError.Retryable()` —— 那个方法是全仓
// 「这个状态码值不值得再试」的唯一定义（outbox 也用它）。这里再列一遍
// 404/400/409 就等于给同一件事写第二份判据，两份早晚会不一致。
//
// ⚠️ 回源这条路径上**没有 403**：v0.55.0 实测鉴权失败是 401（s2s_bad_signature），
// federation_blob.go 只出 503 / 404（not_found / blob_expired / blob_not_here）/ 500。
// 403 出现在 media.go 的**用户面**接口上，与这里无关。
//
// 返回的 reason 只用于日志与 fetch_last_error，不参与任何判断。
func classifyBlobFetchErr(err error) (terminal bool, reason string) {
	var s2e *federation.S2SError
	if !errors.As(err, &s2e) {
		// 网络层失败（连不上 / 超时）、本地摘要拒收、节点不在清单里 ——
		// 全都「不可判」：它们可能是暂时的，也可能是永久的，时间兜底负责。
		return false, ""
	}
	if s2e.Retryable() {
		return false, ""
	}
	return true, fmt.Sprintf("源节点回 %d，属终态", s2e.Status)
}

// blobGiveUpDecision 决定「这一次失败之后要不要放弃这张图」。
//
// 抽成纯函数是为了让两条阈值都能被用例钉住（这个仓没有本机 PG，
// 写进 SQL 的策略等于没法验）。参数只有三样：这次失败是不是终态、
// 首次失败的时刻、现在几点。
//
// 返回的 reason 是给人看的一句话，写进日志；不是给程序判断的。
func blobGiveUpDecision(terminal bool, firstFailedAt, now time.Time) (bool, string) {
	if terminal {
		return true, "原因终态（源节点明说没有这张图）"
	}
	if firstFailedAt.IsZero() {
		// 没有首次失败时刻 = 记账没写进去（或第一次就是这次）。等不到一个
		// 可靠的起点就不该判死：宁可多等，也不要凭一个零值算出「已经等了很久」。
		return false, ""
	}
	if now.Sub(firstFailedAt) > blobGiveUpAfterUnreachable {
		// 理由里写「天」而不是 String() 的 `168h0m0s`：这句话会进日志，
		// 运维看到 168h 还得自己换算，而换算错一天就决定了要不要复活。
		return true, fmt.Sprintf("不可达已超过 %d 天",
			int(blobGiveUpAfterUnreachable.Hours()/24))
	}
	return false, ""
}

// recordBlobFetchFailure 记一次失败，并在该判死时判死。
//
// 返回 true 表示这一行**刚刚**被标成「已放弃」（调用方据此计数并进汇总行）。
//
// 顺序不能反：先记账、再判死。反过来的话，判死那一刻看不到这次失败，
// 于是 fetch_attempts 少一次、fetch_first_failed_at 可能是 NULL ——
// 而复活时要清的就是这两列，清一个没写过的 NULL 什么也不会发生，
// 下一个人会以为「复活没生效」。
func (app *App) recordBlobFetchFailure(ctx context.Context, b store.ImageBlobRow, ferr error) bool {
	if app.Store == nil {
		return false
	}
	msg := ferr.Error()
	fs, err := app.Store.NoteBlobFetchFailure(ctx, b.BlobID, msg)
	switch {
	case errors.Is(err, store.ErrNotFound):
		// 行已经不在了（TTL 清理 / 撤回）。不是失败，不必留痕。
		return false
	case err != nil:
		// 记账写不进去时**不判死**：没有记账就没有时间起点，判死会变成
		// 「凭一次失败就永久放弃」，比多试几轮坏得多。
		slog.Warn("联邦图片回源：失败记账写入失败（本轮不判死）",
			"blob", b.BlobID, "err", err)
		return false
	}
	if fs.GaveUpAt != nil {
		// 已经是放弃态（并发下别的会话先判的，或候选谓词还没轮到更新）。
		// 不重复落库、不重复告警。
		return false
	}
	terminal, reason := classifyBlobFetchErr(ferr)
	due, why := blobGiveUpDecision(terminal, fs.FirstFailedAt, time.Now().UTC())
	if !due {
		return false
	}
	if err := app.Store.MarkBlobFetchGaveUp(ctx, b.BlobID, msg); err != nil {
		// 落库失败：下一轮候选**仍会**捞到这一行（fetch_gave_up_at 还是 NULL），
		// 于是会再判一次。所以这里只 Warn，不重试、不中断整轮。
		slog.Warn("联邦图片回源：判死落库失败（下一轮会重新判）",
			"blob", b.BlobID, "err", err)
		return false
	}
	var origin int16
	if b.OriginNode != nil {
		origin = *b.OriginNode
	}
	// Warn 而不是 Info：这是「这张图以后不会再自动补了」的运维事件。
	// 一条一条打不会刷屏 —— 放弃之后候选谓词立刻排除它，所以同一张图
	// 只会走到这里一次（不像 v0.55 那条摘要不符，每 5 分钟一遍、累计 1307 条）。
	slog.Warn("联邦图片回源：放弃这张图（不再自动重试）",
		"blob", b.BlobID, "origin_node", origin,
		"attempts", fs.Attempts,
		"reason", reason, "why", why,
		"first_failed_at", fs.FirstFailedAt.UTC().Format(time.RFC3339),
		"error", msg)
	return true
}
