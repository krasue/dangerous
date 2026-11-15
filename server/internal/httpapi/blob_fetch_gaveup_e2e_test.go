//go:build e2e

package httpapi

// 「放弃之后队头就让开了」的端到端验收（v0.57.0 / 0047）。
//
// 这条用例验的是本版**唯一的意义**：一张永远取不到的图，会不会停止占位。
//
// 为什么必须走完整的 e2e（真库 + 真对象目录 + 真 HTTP + 真 S2S 签名）：
//   - 纯函数用例只能证明「decision 的两条阈值算得对」；
//   - 真库用例（store/blob_fetch_accounting_pg_test.go）能证明「谓词排除了它」，
//     但证明不了「replicator 真的会把 404 认成终态并写进库」—— 那一步在
//     httpapi 里，需要真的收到一个 404。
//
// 形状与 v0.55.0 的 A-1 事故对应：源节点那张图过期了（404 blob_expired），
// 接收端每 30 秒重试一次、永远失败，占着队头的 20 个位置之一。
//
// ── 跑法 ──
//
//	deploy/verify-e2e.sh          # 起临时 PG 容器，跑完整组
//
// 或自己给库：
//
//	DANGEROUS_E2E_PG_URL='postgres://postgres:pw@127.0.0.1:5432/postgres' \
//	  go test -tags e2e ./internal/httpapi/ -run '^TestE2EFedBlobGaveUp' -v -count=1

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/media"
	"github.com/qclaw/dangerous/internal/store"
)

func TestE2EFedBlobGaveUpStopsRetryingAndRevives(t *testing.T) {
	env := fedBlobE2ESetup(t)
	proc := media.NewImageProc()
	decoded, err := proc.DecodeAutoOrient(fedBlobE2EJPEG(t, 1200, 900), media.MaxImageSourceBytes, media.ImageMaxSide)
	if err != nil {
		t.Fatalf("构造图失败：%v", err)
	}
	blobID := fedBlobE2EBlobID(t, "gaveup")
	srcRow := fedBlobE2ESeedSource(t, env, blobID, decoded, true)
	fedBlobE2ESeedReceiver(t, env, blobID, srcRow, media.SHA256(decoded.Bytes))
	ctx := context.Background()

	// ── 0. 先把 404 的形状钉死 ──
	// 源行过期 → handleFederationBlob 走 `blob_expired` 分支回 404。
	// 先单独验一次这个失败，而不是直接看「replicator 判死了没有」：
	// 后者会因为任何原因（连不上 / 签名错 / 库报错）而红，那些原因与
	// 「终态判定」无关，却会让人以为判死逻辑坏了。
	fedBlobE2ESetExpiry(t, env, blobID, true)
	row, err := env.rcv.store.GetImageBlob(ctx, blobID)
	if err != nil {
		t.Fatalf("读接收行失败：%v", err)
	}
	// 0-a：失败必须是 404 + blob_expired，且**不可重试**。
	// 这一步只验「输入的形状」，与被测逻辑无关 —— 少了它，后面「当场判死」
	// 的断言可能在验一件完全不相干的事（连不上 / 签名错 / 库报错都非 nil）。
	_, ferr := env.rcv.app.fetchBlobIntoLocal(ctx, row)
	var s2e *federation.S2SError
	if !errors.As(ferr, &s2e) {
		t.Fatalf("🔴 失败原因不是「对端返回非 200」（期望 *federation.S2SError）：%v", ferr)
	}
	if s2e.Status != http.StatusNotFound || !strings.Contains(s2e.Body, "blob_expired") {
		t.Fatalf("🔴 期望 404 + blob_expired，实际 %d %s", s2e.Status, e2eClip([]byte(s2e.Body)))
	}
	if s2e.Retryable() {
		t.Fatalf("🔴 404 被判成可重试 —— 判死的第一条路（原因终态）就永远不会触发")
	}

	// 🔴 走**handler 入口**（handleGetImage），不是直接调 fetchBlobIntoLocal。
	//
	// 第一版这里调的是 fetchBlobIntoLocal，于是「懒拉路径不许写记账」这条断言
	// 是**空转的**：它只能证明 fetchBlobIntoLocal 自己不写，证明不了 handler
	// 不写。变异实验直接暴露了这一点 —— 在 media.go 的失败分支里加一句
	// `app.recordBlobFetchFailure(...)`，用例照样全绿。
	// 这与 v0.55「探针通、生产不通」同一形状：差异在装配，而我只测了零件。
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/images/"+blobID, nil)
	req.SetPathValue("blob_id", blobID)
	env.rcv.app.handleGetImage(rec, req, store.Account{ID: fedBlobE2EOwnerID})
	if rec.Code != http.StatusGone {
		t.Fatalf("🔴 用户面拿到 %d，期望 410（源节点 404 → image_expired）。"+
			"回源失败在用户面是「过期」，在节点间是「没有」—— 两个语义不许混", rec.Code)
	}
	// 懒拉这条路径**不许**写记账（0047 的 D 段：读的人不该改变被读对象的寿命）。
	// 上面那次是用户点开一张图的完整路径：鉴权 → 回源 → 失败 → 410。
	afterLazy, err := env.rcv.store.GetImageBlob(ctx, blobID)
	if err != nil {
		t.Fatalf("读接收行失败：%v", err)
	}
	if afterLazy.FetchAttempts != 0 || afterLazy.FetchGaveUpAt != nil {
		t.Fatalf("🔴 懒拉路径写了记账（attempts=%d gave_up=%v）—— 一个人点开一张图，"+
			"就能让这张图永久不再尝试", afterLazy.FetchAttempts, afterLazy.FetchGaveUpAt)
	}

	// ── 1. replicator 跑一轮：必须当场放弃（终态，与时间无关）──
	res, sum := env.rcv.app.replicateBlobBytes(ctx)
	if res.failed != 1 || res.gaveUp != 1 {
		t.Fatalf("🔴 一轮之后 failed=%d gaveUp=%d，期望 1/1（汇总：%s）", res.failed, res.gaveUp, sum)
	}
	got, err := env.rcv.store.GetImageBlob(ctx, blobID)
	if err != nil {
		t.Fatalf("读接收行失败：%v", err)
	}
	if got.FetchGaveUpAt == nil {
		t.Fatalf("🔴 库里 fetch_gave_up_at 还是 NULL —— 下一轮还会捞它")
	}
	if got.FetchAttempts != 1 {
		t.Fatalf("fetch_attempts = %d，期望 1（一次失败记一次，不多不少）", got.FetchAttempts)
	}
	if got.FetchFirstFailedAt == nil {
		t.Fatalf("🔴 fetch_first_failed_at 没写 —— 时间兜底（7 天）从此没有起点")
	}
	if !strings.Contains(got.FetchLastError, "404") {
		t.Fatalf("fetch_last_error 里没有 404（拿到 %q）—— 这是排查时唯一能看出"+
			"「为什么放弃」的字段", got.FetchLastError)
	}
	if got.Remote(1) {
		t.Fatalf("🔴 已放弃的行 Remote() 仍为 true —— 用户每点开一次就再打一次源节点")
	}
	if got.StoragePath != "" {
		t.Fatalf("🔴 放弃的行居然有 storage_path（%q）—— 判死不该顺手改数据", got.StoragePath)
	}
	if got.OriginNode == nil {
		t.Fatalf("🔴 origin_node 被清成 NULL 了 —— 「放弃」不许借 origin_node 表达，" +
			"那是「字节真的在本机」的唯一可信信号（qa-v034.py check 10 拿它当判据）")
	}

	// ── 2. 第二轮：它必须**不再出现在候选里**（这才是整件事的意义）──
	// 形状：v0.55 那 1307 条告警的成因就是「每一轮都捞同一批、永远失败」。
	// res2.failed == 0 说明这个位置让出来了。
	res2, sum2 := env.rcv.app.replicateBlobBytes(ctx)
	if res2.failed != 0 || res2.gaveUp != 0 {
		t.Fatalf("🔴 第二轮仍在重试已放弃的行（failed=%d gaveUp=%d，汇总：%s）。"+
			"队头没让开 —— 20 张坏图就能把后面所有图堵死", res2.failed, res2.gaveUp, sum2)
	}
	t.Logf("✅ 判死生效：第一轮 failed=1 gaveUp=1，第二轮 failed=%d（候选已排除）", res2.failed)

	// ── 3. 复活是有效的，而且「复活之后真的能拉回来」──
	// 只验「库里列清空了」是不够的：清空之后仍然拉不回来，说明放弃造成了
	// 别的副作用（例如对象目录 / 行状态被改坏），而列看起来都干净。
	n, err := env.rcv.store.ReviveBlobFetches(ctx, []string{blobID})
	if err != nil {
		t.Fatalf("ReviveBlobFetches 失败：%v", err)
	}
	if n != 1 {
		t.Fatalf("复活影响行数 = %d，期望 1", n)
	}
	fedBlobE2ESetExpiry(t, env, blobID, false) // 源端把 TTL 改回来（等于「对端修好了」）

	res3, sum3 := env.rcv.app.replicateBlobBytes(ctx)
	if res3.copied != 1 {
		t.Fatalf("🔴 复活 + 源端恢复后仍然没拉回来（copied=%d，汇总：%s）。"+
			"那么「放弃可撤销」就只是一句话", res3.copied, sum3)
	}
	fedBlobE2EAssertLanded(t, env, blobID, decoded.Bytes)

	// 复活后的那一行必须是「正经本地行」：origin_node 清了、fetched_at 有值、
	// 记账四列不再是放弃态（MarkBlobFetched 不清记账，所以这里断言的是
	// 「复活时清干净了」这件事，而不是「成功顺手清了」）。
	final, err := env.rcv.store.GetImageBlob(ctx, blobID)
	if err != nil {
		t.Fatalf("读接收行失败：%v", err)
	}
	if final.OriginNode != nil {
		t.Fatalf("回源成功后 origin_node 必须置 NULL，实际 %v", *final.OriginNode)
	}
	if final.FetchGaveUpAt != nil {
		t.Fatalf("🔴 拉回来了但 fetch_gave_up_at 还有值 —— 库里同时说「字节在本机」和「别再试了」")
	}
	t.Logf("✅ 复活生效：%d 字节落盘，stored_sha256 已写回", len(decoded.Bytes))
}
