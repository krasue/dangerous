// 全网复制循环（v0.34.0 / P5-4）。
//
// 用户的原话：「都不在那个服务器上也要备份」「所有的账号头像资料必须所有服务器
// 都一样，我要的是一台服务器挂掉，资料一个字都不能丢」。
//
// 在此之前，联邦只保证「**用到时**能拿到」：
//   - 私聊消息按参与者定向下发（v0.34.0 起改为广播 + 副本）；
//   - 头像只同步对象键，字节留在归属节点；
//   - 聊天图片只同步元数据，字节懒拉。
// 三条的共同点是：**源节点在线时一切正常，源节点一挂就永久 404**。
// 而「一台机器挂掉不丢东西」要求的恰恰是**在它挂之前就把东西搬走**。
//
// 这个循环就是那个「搬」。它每 30 秒跑一轮，只做两件事：
//   1. 把邻居账号的头像 / 封面字节拉到本机（落对象存储 + 头像补一行 avatars）；
//   2. 把「只有元数据」的图片字节拉回来落盘（复用懒拉那条路径，含摘要校验）。
//
// 三条设计取舍：
//
//   - **放在 httpapi 而不是 fedsync**：它要用 Objects（落盘）、Images（读尺寸）、
//     MsgCipher（重新加密）、fedAPIToNode（查清单地址）—— 这些全在 App 上。
//     fedsync 刻意只懂「线协议 + 库」，把文件系统语义塞进去会让它依赖半个 App。
//
//   - **幂等，不记账**：不新增「已复制」表。头像看 avatars 行 + 文件在不在，
//     图片看 storage_path 是否为空。文件被误删、磁盘换过、快照没带全，
//     下一轮自动补回来 —— 「记账」做不到这一点，反而会记住一个假的完成状态。
//
//     ⚠️ v0.57.0 的例外：**失败**要记账（`fetch_attempts` / `fetch_gave_up_at`
//     四列）。上面那段说的是「成功状态不记账」—— 成功的真相永远是磁盘上那个
//     文件，记一笔反而会与磁盘失配。而失败的真相只有「试过、没成」这件事，
//     磁盘上什么都没有，不记就只能靠「每次再试一遍」去表达，于是永远失败的行
//     会一直占着队头（见本文件 replicateBlobBytes 与 blob_fetch_accounting.go）。
//
//   - **失败留痕，但不再无限重试**：源节点离线时每轮都会失败一次，日志按 5 分钟
//     节流成一行汇总。v0.57.0 起加了判死：原因终态（源端 404）当场放弃，
//     不可判（网络 / 5xx / 401）等满 7 天放弃。放弃只影响**这张图**，
//     一行一个状态，复活入口是 store.ReviveBlobFetches。
package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"log/slog"
	"time"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/media"
	"github.com/qclaw/dangerous/internal/store"
)

const (
	// replFirstDelay 是首次复制前的等待。
	// 不能 0：启动那几秒目录同步还没落，本地连「有哪些远端账号」都查不到；
	// 也不能太长：新节点第一次启动后要尽快把资料补齐。
	replFirstDelay = 20 * time.Second
	// replTick 是复制节奏。图片单张几百 KB、头像几十 KB，30 秒一批完全够；
	// 太勤会把 cpolar 那条小水管占满，聊天消息反而变慢。
	replTick = 30 * time.Second
	// replLogEvery 是失败汇总日志的节流窗口。
	replLogEvery = 5 * time.Minute
	// replMediaTimeout 是单个媒体（头像 / 封面）的取数上限。
	replMediaTimeout = 15 * time.Second
	// replBlobBatch 是每轮最多补几张图片。
	// 20 张 × 30 秒 ≈ 40 张/分钟，历史多的时候要跑一阵，但不会饿死消息通道。
	replBlobBatch = 20
)

// RunReplicator 启动全网复制循环，直到 ctx 取消。
//
// 未装配联邦（无节点私钥 / 无 DB / 无对象存储）时直接返回：
// 单机部署本来就没有「别的机器」要复制。
func (app *App) RunReplicator(ctx context.Context) {
	if app == nil || app.Store == nil || app.Objects == nil || len(app.NodePriv) == 0 {
		return
	}
	slog.Info("联邦内容复制已启动",
		"interval", replTick.String(), "first_delay", replFirstDelay.String())

	var (
		lastLog   time.Time
		lastSum   string
		lastMedia int
		lastBlob  int
	)
	// 失败日志节流：源节点离线时每轮都会失败，逐条打只会把 journal 刷满，
	// 而「同一句话重复 288 次」和「一次都不说」对排查的价值是一样的。
	report := func(force bool) {
		if !force && time.Since(lastLog) < replLogEvery {
			return
		}
		if lastSum == "" {
			return
		}
		slog.Warn("联邦内容复制：仍有内容只存在邻居上", "detail", lastSum)
		lastLog = time.Now()
		lastSum = ""
	}

	run := func() {
		lastMedia, lastSum = app.replicateAccountMedia(ctx)
		if lastSum != "" {
			report(false)
		}
		blobRes, blobSum := app.replicateBlobBytes(ctx)
		lastBlob, lastSum = blobRes.copied, blobSum
		if lastSum != "" {
			report(false)
		}
		if lastSum == "" && (lastMedia > 0 || lastBlob > 0) {
			slog.Info("联邦内容复制：本轮补齐完成", "media", lastMedia, "blobs", lastBlob)
		}
	}

	select {
	case <-ctx.Done():
		return
	case <-time.After(replFirstDelay):
	}
	run()

	t := time.NewTicker(replTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			slog.Info("联邦内容复制已停止")
			return
		case <-t.C:
			run()
		}
	}
}

// replicateAccountMedia 补齐邻居账号的头像与封面字节。
//
// 返回 (本轮成功复制数, 失败汇总)。汇总为空表示全部齐了。
func (app *App) replicateAccountMedia(ctx context.Context) (int, string) {
	items, err := app.Store.ListRemoteAccountMedia(ctx, app.Config.NodeID)
	if err != nil {
		return 0, "查询远端账号失败: " + err.Error()
	}
	if len(items) == 0 {
		return 0, ""
	}
	client := federation.NewClient(app.Config.NodeID, app.NodePriv)
	copied, failed := 0, 0
	var firstErr string
	for _, it := range items {
		// 头像：库里那一行和磁盘上那个文件缺一不可，缺哪个都补。
		//
		// 为什么两个都要判：`avatars` 行是 handleGetAvatar 找路径的依据，
		// 文件是它读的内容。只判行会漏掉「行在、文件没了」（误删 / 换盘），
		// 只判文件会漏掉「文件在、行没了」—— 两种都表现为头像 404。
		if it.AvatarKey != "" {
			row, aerr := app.Store.GetAvatar(ctx, it.AvatarKey)
			hasRow := aerr == nil && row.ObjectKey == it.AvatarKey
			if !hasRow || !app.Objects.Exists(avatarObjectPath(it.AccountID, it.AvatarKey)) {
				if err := app.copyAccountMedia(ctx, client, it, "avatar", it.AvatarKey); err != nil {
					failed++
					if firstErr == "" {
						firstErr = err.Error()
					}
				} else {
					copied++
				}
			}
		}
		// 封面：没有独立的元数据表，判据只能是文件在不在。
		if it.CoverKey != "" && !app.Objects.Exists(coverObjectPath(it.AccountID, it.CoverKey)) {
			if err := app.copyAccountMedia(ctx, client, it, "cover", it.CoverKey); err != nil {
				failed++
				if firstErr == "" {
					firstErr = err.Error()
				}
			} else {
				copied++
			}
		}
	}
	if failed == 0 {
		return copied, ""
	}
	return copied, fmt.Sprintf("%d 个账号媒体未复制（共 %d 个），首个错误：%s",
		failed, len(items), firstErr)
}

// copyAccountMedia 从归属节点取一份账号媒体并存到本机。
//
// 顺序是「先落文件、再写库」：反过来的话，库里有行、盘上没文件，
// handleGetAvatar 会稳定 404 —— 一个「看起来配好了却永远打不开」的状态。
// 而先落文件后写库，最坏是留一个孤儿文件（本函数自己会回滚删掉）。
func (app *App) copyAccountMedia(ctx context.Context, client *federation.Client,
	it store.RemoteAccountMedia, kind, objectKey string) error {
	api, err := app.fedAPIToNode(ctx, it.HomeNode)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, replMediaTimeout)
	defer cancel()
	m, err := client.FetchAccountMedia(cctx, api, it.AccountID, kind, objectKey)
	if err != nil {
		return err
	}
	if len(m.Bytes) == 0 {
		// 空 200 是最坏的一种「成功」：落一个 0 字节的文件，头像变成一个坏图，
		// 而且下一轮 Exists 为真、再也不会重试。
		return fmt.Errorf("对端返回了 0 字节（%s）", kind)
	}
	var rel string
	switch kind {
	case "avatar":
		rel = avatarObjectPath(it.AccountID, objectKey)
	default:
		rel = coverObjectPath(it.AccountID, objectKey)
	}
	if err := app.Objects.Put(rel, m.Bytes); err != nil {
		return err
	}
	if kind != "avatar" {
		// 封面只落文件，没有元数据表要写。
		return nil
	}
	w, h := probeImageSize(m.Bytes)
	// 尺寸拿不到就租 0 —— 头像下发路径只用到 account_id 拼路径，
	// 宽高是给前端排版参考的，不该因为一张奇怪的 JPEG 就把整个复制卡住。
	mime := m.Mime
	if mime == "" {
		mime = "image/jpeg"
	}
	if err := app.Store.InsertAvatar(ctx, store.AvatarRow{
		ObjectKey: objectKey,
		AccountID: it.AccountID,
		Width:     w,
		Height:    h,
		ByteSize:  len(m.Bytes),
		Mime:      mime,
		SHA256:    media.SHA256(m.Bytes),
	}); err != nil {
		// 落库失败：文件已经写了，留着就是孤儿（没人引用它，也永远不会被清理）。
		_ = app.Objects.Delete(rel)
		return err
	}
	return nil
}

// blobReplOutcome 是一轮补图片的结果。分开计数是因为三件事的运维含义不同：
// copied 是「真的补回来了」；gaveUp 是「这一轮放弃了 N 张」（会永久退出队列）；
// failed 是「仍然取不到、下轮还会试」。
type blobReplOutcome struct {
	copied int
	gaveUp int
	failed int
}

// replicateBlobBytes 把「只有元数据」的图片字节补到本机。
//
// 复用懒拉那条路径（fetchBlobIntoLocal）：它已经做了摘要校验、
// 用本机 KEK 重新加密、失败不写盘三件事。再写一份「主动复制专用」的
// 取数逻辑，等于让同一个不变量有两个实现 —— 早晚会有一个忘了校验摘要。
//
// 🔴 v0.57.0：失败要记账，并在该判死时判死。这是**唯一**写
// fetch_attempts / fetch_first_failed_at / fetch_gave_up_at / fetch_last_error
// 的地方 —— 懒拉路径不写（读的人不该改变被读对象的寿命，见
// blob_fetch_accounting.go 文件头）。
func (app *App) replicateBlobBytes(ctx context.Context) (blobReplOutcome, string) {
	var out blobReplOutcome
	if app.MsgCipher == nil {
		// 没有消息密钥就没法把字节重新加密落盘。不算失败（是配置状态），
		// 安静跳过 —— 配好 KEK 之后下一轮自然会补。
		return out, ""
	}
	blobs, err := app.Store.ListBlobsMissingBytes(ctx, app.Config.NodeID, replBlobBatch)
	if err != nil {
		return out, "查询待补图片失败: " + err.Error()
	}
	var firstErr string
	for _, b := range blobs {
		if _, err := app.fetchBlobIntoLocal(ctx, b); err != nil {
			out.failed++
			if firstErr == "" {
				firstErr = b.BlobID + ": " + err.Error()
			}
			// 记账 + 判死。放弃之后这一行立刻退出候选谓词，下一轮的 20 个位置
			// 就轮到后面的图了 —— 这才是「队头不再被坏消息堵死」的实现。
			if app.recordBlobFetchFailure(ctx, b, err) {
				out.gaveUp++
			}
			continue
		}
		out.copied++
	}
	if out.failed == 0 {
		return out, ""
	}
	sum := fmt.Sprintf("%d 张图片字节未补齐（首批 %d 张），首个错误：%s",
		out.failed, len(blobs), firstErr)
	if out.gaveUp > 0 {
		sum += fmt.Sprintf("；其中 %d 张本轮已放弃回源", out.gaveUp)
	}
	return out, sum
}

// probeImageSize 只读图片头拿宽高，不解码像素。
//
// 用 image.DecodeConfig 而不是 app.Images.DecodeAutoOrient：后者会按需
// 缩放并**重新编码**，那会让本机这份头像的字节与源节点不一致 ——
// 而「两台机器上的头像逐字一致」正是这一版要验收的东西。
func probeImageSize(data []byte) (int, int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}
