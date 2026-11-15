package httpapi

import (
	"bytes"
	"encoding/hex"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/media"
	"github.com/qclaw/dangerous/internal/store"
)

// 本文件钉住 v0.55 修掉的那条故障：**跨节点回源从 v0.27.0 起一次都没成功过**。
//
// 故障形状（生产实测，n1 journal）：
//
//	blob_01a1b659717818ea4c964cbe3d5a: 回源摘要不符：
//	期望 e8adbeee…（= n0 的 image_blobs.sha256，**上传原图**的摘要）
//	实际 9461432c…（= 回源拿到的明文，即 n0 **落盘**那份字节的摘要）
//
// 每 5 分钟一条，2026-11-11 到 11-15 20:38 累计 1307 条，涉及 blob 只有 1 个。
// 根因：上传路径把 `SHA256(Original)` 写进 sha256 列，却把 `decoded.Bytes`
// 加密落盘（httpapi/media.go:385 与 :398）；重编码过的图两个摘要必然不同。
// 正面证明在 media/reencode_digest_test.go。
//
// 这里覆盖的是**校验策略本身**的四条分支，全部是纯函数，不需要 DB / 网络。

// digestOf 返回 data 的 SHA256（32 字节，供构造夹具用）。
func digestOf(data []byte) []byte { return media.SHA256(data) }

// TestVerifyFetchedBlobAuthoritativePath 有 stored_sha256 且相等 → 放行、不告警。
// 这是 v0.55 之后**绝大多数**回源该走的路径。
func TestVerifyFetchedBlobAuthoritativePath(t *testing.T) {
	payloadBytes := []byte("落盘那份明文字节")
	stored := digestOf(payloadBytes)
	// 原图摘要故意与 stored 不同：模拟「上传时被重编码过」的图 ——
	// 这正是生产上那张图的状态。旧判据在这里必然红。
	originalDigest := digestOf([]byte("上传时的原图，已被重编码"))

	b := store.ImageBlobRow{BlobID: "blob_authoritative", SHA256: originalDigest, StoredSHA256: stored}
	warn, err := verifyFetchedBlob(b, federation.BlobPayload{Bytes: payloadBytes})
	if err != nil {
		t.Fatalf("权威路径不该拒收，实际 err = %v", err)
	}
	if warn != "" {
		t.Fatalf("权威路径不该告警，实际 warn = %q", warn)
	}
}

// TestVerifyFetchedBlobAuthoritativeMismatchRejects 有 stored_sha256 但不相等 → 拒收。
//
// 为什么这条必须拒收（而不是像退化路径那样放行）：stored_sha256 的含义是
// 「storage_path 指向的那份明文字节的摘要」，四个写入点都只会写这个事实
// （上传写 decoded.Bytes 的摘要、回源写刚收到的字节的摘要）。它不等，
// 就说明字节真的变了 —— 把一张对不上的图固化成「本地副本」，比这次看不到更糟。
func TestVerifyFetchedBlobAuthoritativeMismatchRejects(t *testing.T) {
	payloadBytes := []byte("实际收到的字节")
	wrongStored := digestOf([]byte("元数据说应该是这份"))

	b := store.ImageBlobRow{BlobID: "blob_mismatch", StoredSHA256: wrongStored}
	_, err := verifyFetchedBlob(b, federation.BlobPayload{Bytes: payloadBytes})
	if err == nil {
		t.Fatalf("stored_sha256 不符时必须拒收，实际放行了（期望 %x，实际 %x）",
			wrongStored, digestOf(payloadBytes))
	}
	// 错误文本里必须同时出现两个摘要，否则排查时还得自己去算。
	msg := err.Error()
	if !strings.Contains(msg, hex.EncodeToString(wrongStored)) {
		t.Fatalf("错误信息里没有期望摘要 %x：%q", wrongStored, msg)
	}
	if !strings.Contains(msg, hex.EncodeToString(digestOf(payloadBytes))) {
		t.Fatalf("错误信息里没有实际摘要 %x：%q", digestOf(payloadBytes), msg)
	}
}

// TestVerifyFetchedBlobDegradedDoesNotReject 是**这次事故的回归守卫**。
//
// 退化路径 = 远端行没有 stored_sha256（v0.55 之前的存量行，或对端是老版本）。
// 此时元数据里只有「上传原图摘要」，而回源拿到的是「落盘那份字节」——
// 两者本来就不该相等。旧判据（拿它去比）在这里必然失败，于是那张图
// **永远**看不到（n1 上卡了 4 天）。
//
// 新语义：**不拒收 + 一次 WARN**。这条用例红了就等于把事故放回来了。
func TestVerifyFetchedBlobDegradedDoesNotReject(t *testing.T) {
	payloadBytes := []byte("落盘那份明文字节")
	originalDigest := digestOf([]byte("上传时的原图（重编码前）"))

	b := store.ImageBlobRow{BlobID: "blob_degraded", SHA256: originalDigest}
	warn, err := verifyFetchedBlob(b, federation.BlobPayload{Bytes: payloadBytes})
	if err != nil {
		t.Fatalf("🔴 退化路径必须放行：拒收等于那张图永远看不到（err = %v）", err)
	}
	if warn == "" {
		t.Fatalf("退化路径必须留一条告警，实际没有")
	}
	// 告警要能把「为什么两个摘要不同」说清楚，否则下一个人会以为又坏了。
	if !strings.Contains(warn, "重编码") {
		t.Fatalf("退化告警没说清「摘要不同是重编码所致，属预期」：%q", warn)
	}
	// 还要如实交代「传输一致性有没有校验」—— 不能让人以为全验过了。
	if !strings.Contains(warn, "传输一致性") {
		t.Fatalf("退化告警没有交代传输一致性是否已校验：%q", warn)
	}
}

// TestVerifyFetchedBlobDegradedWithoutLegacyDigest 老行连 sha256 都没有
// （v0.27.0 之前的 blob）：同样放行 + 告警，且不 panic。
func TestVerifyFetchedBlobDegradedWithoutLegacyDigest(t *testing.T) {
	payloadBytes := []byte("任意字节")
	b := store.ImageBlobRow{BlobID: "blob_ancient"}
	warn, err := verifyFetchedBlob(b, federation.BlobPayload{Bytes: payloadBytes})
	if err != nil {
		t.Fatalf("没有 sha256 的老行必须放行，实际 err = %v", err)
	}
	if warn == "" {
		t.Fatalf("没有 sha256 的老行必须留一条告警")
	}
}

// TestVerifyFetchedBlobTransportMismatchRejects 传输一致性校验：
// 源节点在 X-Blob-Sha256 头里报了「本次应答明文的摘要」，与实收不符就拒收。
//
// 这一层与「元数据里记的是不是原图摘要」**解耦** —— 它比的是同一串字节
// 在两端的摘要，所以永远不该被重编码问题误伤。
func TestVerifyFetchedBlobTransportMismatchRejects(t *testing.T) {
	payloadBytes := []byte("实际收到的字节")
	sourceReported := digestOf([]byte("源节点说它发的是这份"))

	b := store.ImageBlobRow{BlobID: "blob_transport"} // 退化路径，元数据没有 stored_sha256
	_, err := verifyFetchedBlob(b, federation.BlobPayload{
		Bytes:  payloadBytes,
		SHA256: hex.EncodeToString(sourceReported),
	})
	if err == nil {
		t.Fatalf("传输摘要不符必须拒收（源报 %x，实收 %x）", sourceReported, digestOf(payloadBytes))
	}
}

// TestVerifyFetchedBlobTransportMatchAccepted 传输摘要相符 → 放行，且告警里
// 必须写明「传输一致性已通过」。
func TestVerifyFetchedBlobTransportMatchAccepted(t *testing.T) {
	payloadBytes := []byte("收到且校验过的字节")
	b := store.ImageBlobRow{BlobID: "blob_transport_ok"}
	warn, err := verifyFetchedBlob(b, federation.BlobPayload{
		Bytes:  payloadBytes,
		SHA256: hex.EncodeToString(digestOf(payloadBytes)),
	})
	if err != nil {
		t.Fatalf("传输摘要相符却拒收了：%v", err)
	}
	if !strings.Contains(warn, "传输一致性已通过") {
		t.Fatalf("告警没说传输一致性已通过：%q", warn)
	}
}

// TestVerifyFetchedBlobMalformedHeaderFallsThrough 对端把头写坏了（非 hex / 长度不对）：
// **不拒收**，按「没有这个头」处理并告警。
//
// 理由：一个对端格式 bug 不该让整条回源路径不可用 —— 那正是这次事故的教训
// （一个不该拒收的校验把图片卡了 4 天）。
func TestVerifyFetchedBlobMalformedHeaderFallsThrough(t *testing.T) {
	payloadBytes := []byte("随意")
	stored := digestOf(payloadBytes)

	for _, bad := range []string{"not-hex-at-all", "aabb", strings.Repeat("zz", 32)} {
		b := store.ImageBlobRow{BlobID: "blob_bad_hdr", StoredSHA256: stored}
		warn, err := verifyFetchedBlob(b, federation.BlobPayload{Bytes: payloadBytes, SHA256: bad})
		if err != nil {
			t.Fatalf("头 %q 无法解析时不该拒收，实际 err = %v", bad, err)
		}
		if warn == "" {
			t.Fatalf("头 %q 无法解析时必须留一条告警（否则这个格式 bug 永远没人发现）", bad)
		}
	}
}

// TestVerifyFetchedBlobBadStoredLengthWarns 库里 stored_sha256 长度不对
// （0046 刻意没加 CHECK，理论上写得进）：不拒收，但要人看。
func TestVerifyFetchedBlobBadStoredLengthWarns(t *testing.T) {
	payloadBytes := []byte("随意")
	b := store.ImageBlobRow{BlobID: "blob_short", StoredSHA256: []byte{1, 2, 3}}
	warn, err := verifyFetchedBlob(b, federation.BlobPayload{Bytes: payloadBytes})
	if err != nil {
		t.Fatalf("长度不对不该拒收（拒收 = 那张图永远看不到），实际 err = %v", err)
	}
	if !strings.Contains(warn, "长度为 3") {
		t.Fatalf("告警没有报出实际长度：%q", warn)
	}
	// 顺手断言：空切片（长度 0）走的是**退化路径**，不是「长度不对」。
	// 这两者必须分开 —— 一个是「我不知道」，一个是「数据坏了」。
	b2 := store.ImageBlobRow{BlobID: "blob_empty", StoredSHA256: []byte{}}
	warn2, err2 := verifyFetchedBlob(b2, federation.BlobPayload{Bytes: payloadBytes})
	if err2 != nil || !strings.Contains(warn2, "没有 stored_sha256") {
		t.Fatalf("空切片应走退化路径（warn 含「没有 stored_sha256」），实际 warn=%q err=%v", warn2, err2)
	}
}

// TestDegradedWarnIsOncePerBlob 退化告警的**接线**（不只是那张表）。
//
// 为什么这条必须存在：v0.56.0 把 httpapi 自己那份 blobWarnOnce 合并进了
// internal/warnonce，同时删掉了原来那两条 TestBlobWarnOnce*（它们测的是
// **表本身**：去重 / 满表清空 / nil 安全 —— 那些语义现在由
// warnonce_test.go 覆盖，而且更全：并发 + Key 不撞）。
//
// 🔴 但删掉它们会留下一个洞：**没有任何用例证明「去重真的接在告警上」**。
// 把 warnFetchedBlobDegraded 里的 `if !First(...) { return }` 删掉、或者
// 让调用点绕开它直接 slog.Warn，原来那两条用例一条都不会红 —— 而线上的
// 现象就是 v0.55.0 那个形状：同一句话每 5 分钟一条，累计 1307 条。
// 所以这里测的是**连续两次调用只出一行日志**，也就是接线本身。
func TestDegradedWarnIsOncePerBlob(t *testing.T) {
	resetFedBlobWarnForTest()
	sink := captureDefaultSlog(t)

	const blobID = "blob_degraded_wire"
	warnFetchedBlobDegraded(blobID, 0, "detail-one")
	warnFetchedBlobDegraded(blobID, 0, "detail-one")
	if got := strings.Count(sink.text(), "退化路径"); got != 1 {
		t.Fatalf("同一条 blob 连续两次退化，打了 %d 行告警，期望 1 行 —— "+
			"去重没接在告警上（这就是 1307 条那个形状）:\n%s", got, sink.text())
	}

	// 另一条 blob 也必须说：去重不能退化成「全局只说一次」。
	// （与 warnonce 的"不同 key 仍返回 true"是同一条判据，但这里是在
	//  真实调用点上验的，能抓到"key 传错了变量"这种接线错误。）
	warnFetchedBlobDegraded("blob_degraded_wire_2", 0, "detail-two")
	if got := strings.Count(sink.text(), "退化路径"); got != 2 {
		t.Fatalf("第二条 blob 没有被告警（共 %d 行）: \n%s", got, sink.text())
	}

	// 诊断信息必须带上：只有一行「退化路径」而没有 blob / detail 的话，
	// 运维知道"有人退化了"，但不知道是哪一张、验到了什么。
	for _, want := range []string{"blob=" + blobID, "detail-one"} {
		if !strings.Contains(sink.text(), want) {
			t.Fatalf("告警行缺少 %q：\n%s", want, sink.text())
		}
	}
}

// TestDegradedWarnCallSiteIsTheHelper 是那条接线的**源码位置**证据。
//
// TestDegradedWarnIsOncePerBlob 证明 helper 自己会去重，但证明不了
// fetchBlobIntoLocal 走的是它 —— 调用点绕开 helper 直接 slog.Warn 的话，
// 上面那条用例依然全绿。所以这里钉两件事：
//  1. 退化路径那条分支调用 warnFetchedBlobDegraded；
//  2. 那个固定的告警文案在文件里只出现**一次**（在 helper 里）——
//     出现第二次就说明有人在别处又写了一遍 slog.Warn。
//
// 🔴 **本用例读磁盘，变异必须真改文件。**
// 它用 os.ReadFile("federation_blob.go") 读的是**文件系统**，而任何「只改
// 编译输入」的变异手段都改不到它：`go test -overlay`（overlay 只替换编译
// 输入，磁盘上的文件一个字不变）、build tag、环境变量，全都一样。用它们做
// 「调用点绕开 helper」的变异，这个守卫必然**假绿** —— 看起来像「守卫没牙」，
// 其实是变异根本没进被测对象。正确做法：改文件 → 跑这条用例 → `git checkout`
// 恢复（改前改后 `shasum -a 256` 必须一样，否则恢复没干净）。
// QA 在 v0.56.0 上正是先用 -overlay 得到绿、再真改文件才把它跑红的。
func TestDegradedWarnCallSiteIsTheHelper(t *testing.T) {
	src, err := os.ReadFile("federation_blob.go")
	if err != nil {
		t.Fatalf("读 federation_blob.go 失败：%v", err)
	}
	text := string(src)

	const msg = "联邦图片回源：退化路径"
	if got := strings.Count(text, msg); got != 1 {
		t.Fatalf("告警文案出现了 %d 次，期望 1 次（只在 warnFetchedBlobDegraded 里）"+
			"—— 多一处就是绕过去重的第二条路", got)
	}
	callAt := strings.Index(text, "warnFetchedBlobDegraded(b.BlobID")
	if callAt < 0 {
		t.Fatal("🔴 fetchBlobIntoLocal 的退化分支没有走 warnFetchedBlobDegraded：" +
			"要么告警没了，要么绕开去重直接 slog.Warn")
	}
	// 调用点必须落在「warn != \"\"」那一支里（不是别的地方凑巧出现）。
	branchAt := strings.Index(text, "} else if warn != \"\" {")
	if branchAt < 0 || branchAt > callAt {
		t.Fatal("🔴 调用 warnFetchedBlobDegraded 的位置不在 warn != \"\" 分支里")
	}
}

// TestSourceNodeSendsBlobDigestHeader 源节点**必须**在应答里带上明文摘要头。
//
// 这条只能用源码守卫验：真正跑一遍 handleFederationBlob 需要 DB + 对象存储 +
// 节点私钥。守卫的判据是「这个常量被用来写头」—— 顺带保证写的和读的是
// **同一个**常量（两边各写一个字面量，拼错一个字母就永远对不上，
// 而症状与「老对端没有这个头」完全一样，无法区分）。
func TestSourceNodeSendsBlobDigestHeader(t *testing.T) {
	src, err := os.ReadFile("federation_blob.go")
	if err != nil {
		t.Fatalf("读不到 federation_blob.go：%v", err)
	}
	body := string(src)
	want := "w.Header().Set(federation.HdrBlobSHA256"
	if !strings.Contains(body, want) {
		t.Fatalf("🔴 源节点没有回传明文摘要头（期望出现 %q）——"+
			"退化路径就失去了唯一的传输完整性保证", want)
	}
	// 判据必须是「对 plain 算摘要」，不是对 b.SHA256 之类的东西再编码一遍。
	if !strings.Contains(body, "hex.EncodeToString(media.SHA256(plain))") {
		t.Fatalf("🔴 摘要头的值必须是对**本次应答的明文**算出来的（plain），不是别的字段")
	}
}

// TestVerifyFetchedBlobPrefersStoredOverLegacy 判据优先级守卫：两个摘要都在时，
// **只**用 stored_sha256 判，不允许退回去比 sha256。
//
// 场景：权威路径相符、但原图摘要（必然）不符。若实现写成「两个都要相符」，
// 这里就会红 —— 而线上表现就是这次事故原样复发。
func TestVerifyFetchedBlobPrefersStoredOverLegacy(t *testing.T) {
	payloadBytes := []byte("落盘那份明文字节")
	b := store.ImageBlobRow{
		BlobID:       "blob_both",
		SHA256:       digestOf([]byte("原图（重编码前）")),
		StoredSHA256: digestOf(payloadBytes),
	}
	if _, err := verifyFetchedBlob(b, federation.BlobPayload{Bytes: payloadBytes}); err != nil {
		t.Fatalf("🔴 stored_sha256 相符就该放行；若这里红，说明实现又去比原图摘要了：%v", err)
	}
}

// TestFetchedDigestIsWrittenBackToStore 守卫：回源成功后必须把「刚落盘那份字节」
// 的摘要写回库里（MarkBlobFetched 的第 4 个参数），否则老行永远停在退化路径。
func TestFetchedDigestIsWrittenBackToStore(t *testing.T) {
	src, err := os.ReadFile("federation_blob.go")
	if err != nil {
		t.Fatalf("读不到 federation_blob.go：%v", err)
	}
	if !strings.Contains(string(src), "MarkBlobFetched(ctx, b.BlobID, rel, len(cipherBytes), storedSHA)") {
		t.Fatalf("🔴 回源成功后没有把落盘摘要写回库（stored_sha256）—— 老行不会自愈")
	}
	if !bytes.Contains([]byte(src), []byte("storedSHA := media.SHA256(payload.Bytes)")) {
		t.Fatalf("🔴 写回的摘要必须是对 payload.Bytes 实算出来的，不能是元数据里搬过来的值")
	}
}

// ── 两道校验的优先级：必须被钉住，否则"谁说了算"可以随便改 ──
//
// 这两条是 QA 的变异实验逼出来的。当时把「传输不一致就拒收」改成
// 「只记 warn、交给身份校验放行」，**全仓 httpapi 用例仍然全绿** ——
// 也就是说两道校验的裁决顺序此前无人守。
//
// 为什么会漏：每一层各自都有一条「不符就拒收」的用例，但它们构造的场景
// 都是「另一层恰好也说得通」（退化路径没有 stored_sha256 / 传输头缺失）。
// 而真正会打架、也真正会决定线上行为的是那个交叉组合：
// **一层相符、另一层不符**。下面两条就是那个组合的两个方向。

// TestVerifyFetchedBlobTransportOutranksIdentity
// 头不符、stored_sha256 相符 → **必须拒收**。
//
// 为什么它必须由传输层赢：这一格正好是「源节点发错字节，而且它自己也
// 按这串错字节算了头」。身份校验此时相符（因为库里那行的摘要本来也是
// 同一串错字节 —— 种子数据/上一次写回），所以身份层会放行。
// 如果实现改成"身份相符就算过"，这个组合就会被**静默接受**，
// 而它恰恰是"把错图固化成本地副本"的唯一入口。
func TestVerifyFetchedBlobTransportOutranksIdentity(t *testing.T) {
	payloadBytes := []byte("元数据说就是这份，但头报的是另一份")
	b := store.ImageBlobRow{
		BlobID:       "blob_precedence_transport",
		StoredSHA256: digestOf(payloadBytes), // 身份：说得通
	}
	sourceReported := digestOf([]byte("源节点头里报的东西"))
	_, err := verifyFetchedBlob(b, federation.BlobPayload{
		Bytes:  payloadBytes,
		SHA256: hex.EncodeToString(sourceReported), // 传输：对不上
	})
	if err == nil {
		t.Fatal("🔴 头不符、身份相符竟然放行了 —— 传输层失去了裁决权，" +
			"「源节点发错字节」会变成静默接受")
	}
	if !strings.Contains(err.Error(), "传输中不一致") {
		t.Fatalf("拒收理由不是传输层（说明是别的层凑巧拦下，这条用例不再覆盖本意）：%v", err)
	}
}

// TestVerifyFetchedBlobIdentityOutranksTransport
// 头相符、stored_sha256 不符 → **必须拒收**。
//
// 这一格是「路上字节完好，但不是我们要的那张图」（源节点发错 blob，
// 且头是对它发的那串字节算的 —— 于是头与体自洽、传输层完全通过）。
// 只有身份层能抓，所以它必须独立有效：不能因为"传输已通过"就免检。
func TestVerifyFetchedBlobIdentityOutranksTransport(t *testing.T) {
	payloadBytes := []byte("路上没坏，但不是那张图")
	b := store.ImageBlobRow{
		BlobID:       "blob_precedence_identity",
		StoredSHA256: digestOf([]byte("我们要的是这串字节")), // 身份：对不上
	}
	_, err := verifyFetchedBlob(b, federation.BlobPayload{
		Bytes:  payloadBytes,
		SHA256: hex.EncodeToString(digestOf(payloadBytes)), // 传输：自洽
	})
	if err == nil {
		t.Fatal("🔴 头相符、身份不符竟然放行了 —— 「发错 blob」会变成静默接受")
	}
	if !strings.Contains(err.Error(), "stored_sha256") {
		t.Fatalf("拒收理由不是身份层（说明是别的层凑巧拦下）：%v", err)
	}
}

// resetFedBlobWarnForTest 清空进程内去重表。
//
// 放在 _test.go 里而不是 federation_blob.go：生产二进制里不需要一个
// "把告警去重表清空"的入口，而测试需要它来互不污染（同一个 blob id
// 在多个用例里出现时，第二条断言会看到空字符串）。
func resetFedBlobWarnForTest() {
	fedBlobDegradedOnce.Reset()
}

// captureDefaultSlog 把 slog.Default 换成接到 sink 的 TextHandler，用例结束恢复。
//
// fetchBlobIntoLocal 与 warnFetchedBlobDegraded 都用包级 slog.Warn（没有
// 注入 logger 的口子），所以只能换默认 handler —— 这也顺带证明告警真的
// 落在了生产用的那条路上（而不是某个只在测试里存在的通道）。
func captureDefaultSlog(t *testing.T) *blobWarnSink {
	t.Helper()
	sink := &blobWarnSink{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(sink, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return sink
}

// blobWarnSink 是并发安全的日志收集器（回源可能发生在多个请求协程里）。
type blobWarnSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *blobWarnSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *blobWarnSink) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}
