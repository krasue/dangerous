// 图片字节的跨节点回源（v0.27.0 / P4-2-2）。
//
// 为什么要有这个文件：图片跨节点只同步**元数据**，字节留在源节点。
// 有人真的点开那张图时，本节点才向源节点要一次字节，拉回来用本机 KEK
// 重新加密落盘，然后照常服务。这套「懒拉」是为了不让隧道带宽为
// 「发出去但没人看」的图片买单。
//
// 🔴 **必须传明文，不能传密文。** 理由不是「各节点 KEK 一定不同」，而是
// 「**不假设各节点 KEK 相同**」：万一两端 `DANGEROUS_MESSAGE_KEK`
// （真实变量名，见 internal/config/config.go:231）不一致，把 n0 的密文搬到
// n1 用 n1 的 KEK 解就永远解不开 —— 现象是「图片损坏」，而真正的原因是
// 密钥不匹配。所以源节点解密后发（走 HTTPS），接收端用自己的 KEK 重新
// 加密落盘。代价是这段明文在源节点的内存里存在一瞬间，与私聊正文的 S2S
// 投递是同一套取舍（见 federation/wire.go 顶部说明）。
//
// ⚠️ 关于「两端 KEK 是否相同」的实测事实，别把它和设计保证搞混：
//
//   - 2026-11-15 实测，n0 与 n1 的 `^DANGEROUS_MESSAGE_KEK=` 行 sha256 前缀
//     都是 `4aae6f85e014`。也就是说**当前这套部署上两端 KEK 恰好是一样的**。
//     （n0 是本会话自己量的；n1 由并行的另一个会话量的，本会话没有 n1 的
//     登录权限，这一半属于未独立复核。）
//   - 这只是运维现状，**不是**代码层面的保证。KEK 由每个节点各自从自己的
//     环境变量读（config.go:231 只有本机 `env()`），联邦协议里没有任何字段
//     搬运或校验它；唯一沾边的是 federation/wire.go:606 那句「部署时人工
//     核对过 sha256」—— 那是流程，不是机制。
//   - 于是换机重装、只轮换一台、复制 server.env 时漏一行，都会让两端分叉，
//     而分叉后唯一的用户可见症状就是「图片坏了 / 机器人不回」。所以上面那条
//     约束对「KEK 相同」和「KEK 不同」两种情况都成立，不需要先知道答案。
//
// 🔴 **鉴权只到节点级。** 请求者是节点不是人，源节点根本不知道「谁在看」。
// 它只负责回答「这台可信节点要的这张图，我这儿有没有、过期没有」。
// 用户级鉴权在接收端做（CanAccessImageBlob）—— 那边的成员关系是本地副本，
// 时序上比源节点还新。
package httpapi

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"sync"
	"time"

	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/media"
	"github.com/qclaw/dangerous/internal/store"
)

// blobFetchTimeout 是回源的上限。一次回源要等用户看，不能无限挂：
// 用户在聊天窗口里点开一张图，等 10 秒还没反应就会退出去了。
const blobFetchTimeout = 10 * time.Second

// handleFederationBlob 源节点侧的回源接口：GET /api/v1/federation/blobs/{blob_id}
//
// 返回**明文**字节 + 元数据头（不是 JSON）：接收端要的就是那几 MB 原始字节，
// 套一层 base64 只是白白多 33% 的流量。
func (app *App) handleFederationBlob(w http.ResponseWriter, r *http.Request) {
	if _, err := app.authenticateS2S(r, nil); err != nil {
		fedAuthReject(w, err)
		return
	}
	if app.Store == nil || app.Objects == nil {
		writeError(w, http.StatusServiceUnavailable, "db_unavailable", "服务端未就绪")
		return
	}
	blobID := r.PathValue("blob_id")
	if !validBlobID(blobID) {
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	b, err := app.Store.GetImageBlob(r.Context(), blobID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	// 过期 / 已清理：给 404 而不是 410。
	// 410 是给**终端用户**看的语义（「这张图曾经存在，现在没了，别再问」）；
	// 对端拿到 410 会把它当成永久失败并留痕，404 与「本来就没有」同形，
	// 在日志里更容易被正确理解成「源已经没有了」。
	if b.PurgedAt != nil || !b.ExpiresAt.After(time.Now().UTC()) {
		writeError(w, http.StatusNotFound, "blob_expired", "图片已过期")
		return
	}
	if b.StoragePath == "" {
		// 本机也只有元数据（A→B→C 的链式回源）。明确 404，不做二段转发：
		// 链式转发会在环路里绕回来（A 问 B，B 问 C，C 问 A），
		// 而且要按跳数衰减 TTL，复杂度换不来一个真需要的功能。
		writeError(w, http.StatusNotFound, "blob_not_here", "本节点没有该图片的字节")
		return
	}
	cipherBytes, err := app.Objects.Get(b.StoragePath)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "图片不存在")
		return
	}
	plain, err := app.MsgCipher.Open(cipherBytes, crypto.ImageAAD(blobID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "图片解密失败")
		return
	}
	w.Header().Set("X-Blob-Mime", imageMimeOf(b))
	w.Header().Set("X-Blob-Width", strconv.Itoa(b.Width))
	w.Header().Set("X-Blob-Height", strconv.Itoa(b.Height))
	w.Header().Set("X-Blob-Expires", b.ExpiresAt.UTC().Format(time.RFC3339))
	// v0.55：回传「本次应答那串明文字节」的摘要，接收端用它做传输一致性自检。
	//
	// 为什么需要它：接收端**不一定**有 stored_sha256 可比（老行 / 老对端），
	// 那种情况下如果什么都不校验，就没有任何东西能证明「收到的这几百 KB
	// 就是该收到的那几百 KB」。有了这个头，「传输完整性」这一层保证与
	// 元数据里记的是不是原图摘要无关 —— 两者被彻底解耦，这正是 v0.55 的要点。
	//
	// 为什么算 required 而不是用 b.StoredSHA256：老行的 stored_sha256 是 NULL，
	// 而 `plain` 是刚解密出来的真实字节 —— 它的摘要永远是对的，也永远是
	// 接收端该相信的那个值。
	//
	// ⚠️ 这个头不在 S2S 签名范围内（签名只覆盖 method + path + query +
	// sha256(body)，GET 无 body），所以它是**一致性自检**，不是防篡改凭据。
	// 传输层的真实完整性由 TLS / SSH 反向隧道提供。
	w.Header().Set(federation.HdrBlobSHA256, hex.EncodeToString(media.SHA256(plain)))
	writeBinary(w, http.StatusOK, imageMimeOf(b), plain)
}

// fedAPIToNode 查某个节点在清单里的对外地址。
//
// 不在清单里就报错，绝不猜地址：猜一个地址去要图片，等于把「用户能看到什么」
// 交给 DNS 或配置事故决定。
func (app *App) fedAPIToNode(ctx context.Context, node int16) (string, error) {
	m, err := app.currentManifest(ctx)
	if err != nil {
		return "", err
	}
	for _, id := range m.Revoked {
		if mustParseNodeID(id) == node {
			return "", fmt.Errorf("节点 %s 已被吊销", id)
		}
	}
	// v0.38.3：本机覆盖优先。吊销判据仍在它前面 —— 覆盖表只能改「怎么走」，
	// 不能把一个已被除名的节点重新拉回网里。
	//
	// 典型部署：n1 用 DANGEROUS_PEER_API="n0=http://127.0.0.1:18080" 指向一条
	// 由 n0 主动建立的 SSH 反向隧道，S2S 完全不经过公网隧道 —— 少一跳、
	// 少一次 TLS 握手、也不会因为 cpolar 抖动把整轮验收染红。
	if api, ok := app.Config.PeerAPI[node]; ok && api != "" {
		return api, nil
	}
	for _, n := range m.Nodes {
		if mustParseNodeID(n.ID) == node {
			if n.API == "" {
				return "", fmt.Errorf("节点 %s 在清单里没有地址", n.ID)
			}
			return n.API, nil
		}
	}
	return "", fmt.Errorf("节点 %d 不在清单里", node)
}

// fetchBlobIntoLocal 把远端图片拉到本机并落盘，返回可用的 blob 行。
//
// 失败语义要分清，否则会出现「一次网络抖动 = 半个月的坏图」：
//   - 源 404（过期 / 清理）→ 直接判图片已过期，不缓存任何东西；
//   - 超时 / 5xx / 连接断 → 返回可重试错误，**不写库、不写盘**，下次点开再试；
//   - 摘要不符 → 同样不写盘。宁可这次看不到，也不把一张坏图固化成本地副本。
//
// 🔴 v0.55 修的正是最后那一条：原来的「摘要不符」判据本身是错的 ——
// 它拿回源字节去比 `b.SHA256`，而 `b.SHA256` 是**上传用户原图**的摘要。
// 上传路径会按 EXIF 旋正 / 缩放 / 转码重编码（httpapi/media.go:385 与 :398
// 落的是两份不同的字节），所以只要这张图被重编码过，比较必然失败：
// 生产上是**每 5 分钟一条告警、累计 1307 条、成功率 0**。
// 现在的判据见 verifyFetchedBlob，比的是 stored_sha256（落盘那份字节的摘要）。
func (app *App) fetchBlobIntoLocal(ctx context.Context, b store.ImageBlobRow) (store.ImageBlobRow, error) {
	if b.OriginNode == nil {
		return b, errors.New("blob 没有源节点")
	}
	if app.MsgCipher == nil {
		return b, errors.New("消息密钥未就绪")
	}
	api, err := app.fedAPIToNode(ctx, *b.OriginNode)
	if err != nil {
		return b, err
	}
	cctx, cancel := context.WithTimeout(ctx, blobFetchTimeout)
	defer cancel()

	client := federation.NewClient(app.Config.NodeID, app.NodePriv)
	payload, err := client.FetchBlob(cctx, api, b.BlobID)
	if err != nil {
		return b, err
	}
	// 校验「拉回来的字节能不能落盘」。返回 error 就**不写盘、不写库**；
	// 返回 warn 非空表示「可以落盘，但这次是退化路径，要说一句」。
	if warn, verr := verifyFetchedBlob(b, payload); verr != nil {
		return b, verr
	} else if warn != "" {
		// 去重：同一个 blob 的退化告警只打一次。replicator 每 30 秒一轮、
		// 每 5 分钟汇总一次，不去重就会变成这次事故里那种 1307 条一样的日志。
		if fedBlobDegradedOnce.first(b.BlobID) {
			// 标题只写「退化路径」，**不写「只做了传输一致性校验」**：
			// 对端是老版本时连那一层也没有。到底验了什么，看 detail。
			slog.Warn("联邦图片回源：退化路径（没有 stored_sha256 可比）",
				"blob", b.BlobID, "origin_node", *b.OriginNode, "detail", warn)
		}
	}
	// 不重新编码：源节点存的已经是统一处理过的字节（JPEG / 透传的 GIF、PNG），
	// 再编码一次会掉画质，还会把 GIF 变成静态图。
	now := time.Now().UTC()
	rel := path.Join("images", fmt.Sprintf("%04d", now.Year()),
		fmt.Sprintf("%02d", int(now.Month())), b.BlobID+".bin")
	cipherBytes, err := app.MsgCipher.Seal(payload.Bytes, crypto.ImageAAD(b.BlobID))
	if err != nil {
		return b, err
	}
	if err := app.Objects.Put(rel, cipherBytes); err != nil {
		return b, err
	}
	// 落盘摘要就是刚收到的那串字节的摘要 —— 写进库，让本行自愈成
	// 「有 stored_sha256」的形态（老行回源一次之后就不再走退化路径）。
	storedSHA := media.SHA256(payload.Bytes)
	// 记下「回源前这行有没有**可比的**摘要」，因为下面 b.StoredSHA256 会被覆盖。
	//
	// 三种长度必须分开记，否则日志会撒谎（QA Round 2 指出的）：
	//   · 32   → 权威路径，这次写回的值是**跟它比过**的，不是自愈；
	//   · 0    → 真的没有（NULL / v0.55 之前的存量行）→ 无任何东西可比，属自愈；
	//   · 其它 → **有过一个坏摘要**（0046 刻意没加 CHECK，写得进）。
	//     这一格不能说成「无可比摘要」：那会让排查的人以为这行一直是空的，
	//     于是漏掉「谁把它写坏了」这个真问题。
	hadStored := len(b.StoredSHA256)
	originNode := *b.OriginNode
	if err := app.Store.MarkBlobFetched(ctx, b.BlobID, rel, len(cipherBytes), storedSHA); err != nil {
		// 落库失败：文件已经写了，留着就是孤儿。登记删除，交给清理队列。
		_ = app.Store.EnqueueObjectDelete(ctx, rel)
		return b, err
	}
	// 🔴 自愈必须留痕（slog.Info，不是 Warn）。
	//
	// 为什么：写回的摘要**没有跟任何东西比过** —— 它的全部依据是「源节点发的
	// 那串字节」。而第 1 层（X-Blob-Sha256）是源节点对同一串字节算的，所以
	// 「源节点发错字节」时两层都拦不住；退化路径下连第 2 层都没有。
	// 也就是说这一行一旦写错，错值会被**固化**，还会随 PushBlob.StoredSHA256
	// 传给别的节点（fedsync/outbox.go 与 httpapi/federation_articles.go）。
	// 上限是 TTL 到期带走它 —— 可以接受，但那唯一的审计线索不该只挂在一条
	// 会被去重、重启还会重现的 WARN 上。
	//
	// 用 Info 而不是 Warn：这是**正常路径上的自愈**（老行第一次回源），
	// 打成 Warn 会让「真实告警」被淹没第二次。
	switch hadStored {
	case 32:
		// 权威路径：写回值刚跟旧值比过，不是「没有可比摘要」，不必单独一条。
		// （也不该打：权威路径每回源一次就写一次，Info 会把日志冲垮。）
	case 0:
		slog.Info("联邦图片回源：已写回落盘摘要（首次落盘时没有可比摘要，属自愈）",
			"blob", b.BlobID, "origin_node", originNode,
			"stored_sha256", hex.EncodeToString(storedSHA), "bytes", len(payload.Bytes))
	default:
		// 旧值长度非法：真正的措辞是「有过一个坏摘要」，不是「没有」。
		slog.Info("联邦图片回源：已写回落盘摘要（回源前的 stored_sha256 长度非法，"+
			"按无可比处理并覆盖；这一行的旧值是被写坏的）",
			"blob", b.BlobID, "origin_node", originNode,
			"prev_len", hadStored,
			"stored_sha256", hex.EncodeToString(storedSHA), "bytes", len(payload.Bytes))
	}
	b.StoragePath = rel
	b.ByteSize = len(cipherBytes)
	b.OriginNode = nil
	b.StoredSHA256 = storedSHA
	if payload.Mime != "" {
		b.Mime = payload.Mime
	}
	return b, nil
}

// verifyFetchedBlob 判定「拉回来的字节能不能落盘」。
//
// 两道校验，顺序不能反 —— 先查**传输**（这串字节有没有在路上坏掉），
// 再查**身份**（这串字节是不是我们要的那张图）。
//
//  1. 传输一致性（依赖源节点的 X-Blob-Sha256 头，v0.55）：
//     头在就打、且**不匹配就拒收**。这是「我收到的这几百 KB 就是该收到的
//     那几百 KB」的凭据 —— **截断、代理改写**会在这一层露头。
//     头不在（老对端）→ 这一层没有，落到 warn 里说明。
//
//     ⚠️ 「对端发错 blob」**不**在这一层露头，这里原本写了那一项，是错的：
//     那个头是源节点在**同一个 handler 里**对它即将发出的那串字节算的
//     （`hex.EncodeToString(media.SHA256(plain))`，见 handleFederationBlob），
//     所以它发错图时，头与体是**自洽**的，第 1 层照样通过。
//     「发错」只有第 2 层能抓（有 stored_sha256 才有）。这条区别很重要：
//     它决定了「退化路径还剩什么保证」这句话的边界。
//
//  2. 身份校验（依赖 stored_sha256，v0.55）：
//     `stored_sha256` 是「落盘那份明文字节」的摘要，回源拿到的正是它，
//     所以**有它就必须相等**，不等就拒收。
//     没有它（v0.55 之前的存量行 / 对端是老版本）→ **退化路径**：
//     **不拒收**，返回一次 warn。为什么不能拒收：拒收等于那张图
//     **永远**看不到，而 n1 上已经有一条卡了 4 天（跨节点回源成功率 0）。
//     退化路径下还剩什么保证：第 1 层（传输一致性）仍然成立；
//     丢掉的只是「和元数据对得上」这一层，而那一层在没有 stored_sha256 时
//     本来就不存在 —— 元数据里只有原图摘要，拿它比只会像这次一样必然失败。
//
// 返回值：err 非 nil = 拒收；warn 非空 = 放行但需要说一句。
//
// 🔴 「谁有最终裁决权」这件事必须有用例钉住，因为两道校验各自独立的拒收
// 理由看上去都能解释同一个坏字节。v0.55 初版**没有**钉（QA 的变异实验：
// 把「传输不一致」改成只记 warn、由身份校验放行 → 全仓用例仍全绿）。
// 现在钉在两个方向上：
//   - TestVerifyFetchedBlobTransportOutranksIdentity
//     头不对、stored_sha256 相符 → **必须拒收**（传输优先）；
//   - TestVerifyFetchedBlobIdentityOutranksTransport
//     头相符、stored_sha256 不符 → **必须拒收**（身份优先）。
// 两条合起来才叫「互相独立」，少一条都是「改坏了也不会红」。
func verifyFetchedBlob(b store.ImageBlobRow, payload federation.BlobPayload) (warn string, err error) {
	got := media.SHA256(payload.Bytes)

	// ── 1. 传输一致性 ──
	transportOK := false
	if payload.SHA256 != "" {
		want, derr := hex.DecodeString(payload.SHA256)
		switch {
		case derr != nil || len(want) != 32:
			// 对端给了个解不开的值。**不拒收**：一个格式 bug 不该让整条
			// 回源路径不可用。按「没有这个头」处理，走 warn。
			//
			// 🔴 但这是一个**新增的可静默降级点**，必须在文案里点出来：
			// 对端哪天把头写成 base64（而不是 hex），全网回源会一起退化成
			// 「无传输校验」，而每台机器上只留一条 warn —— 没人会注意到
			// 防护等级下降了。所以这句话里要带「对端版本可能不兼容」。
			warn = fmt.Sprintf("对端的 %s 头无法解析（%q），已按「没有该头」处理"+
				"（对端版本可能不兼容：本端期望 64 位十六进制）",
				federation.HdrBlobSHA256, payload.SHA256)
		case !bytes.Equal(got, want):
			// 这是真的坏了：同一串字节在两端算出两个摘要。拒收。
			return "", fmt.Errorf("回源字节在传输中不一致（%s）：源节点报 %x，本地实算 %x",
				federation.HdrBlobSHA256, want, got)
		default:
			transportOK = true
		}
	}

	// ── 2. 身份校验 ──
	switch {
	case len(b.StoredSHA256) == 32:
		// 权威路径：有 stored_sha256 就必须相等。
		if !bytes.Equal(got, b.StoredSHA256) {
			return "", fmt.Errorf("回源摘要不符（stored_sha256）：期望 %x，实际 %x",
				b.StoredSHA256, got)
		}
		// warn 里可能还留着「对端头不可解析」那句，不能丢。
		return warn, nil
	case len(b.StoredSHA256) != 0:
		// 长度不对 = 库里那一列被写坏了（0046 没加 CHECK，理论上写得进）。
		// 不拒收，但要人看：这行永远走不到权威路径。
		return joinWarn(warn, fmt.Sprintf(
			"本地 stored_sha256 长度为 %d（应为 32），该行无法走权威校验；实际摘要 %x",
			len(b.StoredSHA256), got)), nil
	default:
		// 退化路径：不知道「落盘摘要应该是多少」。
		detail := fmt.Sprintf("远端行没有 stored_sha256；实际摘要 %x", got)
		if len(b.SHA256) == 32 && !bytes.Equal(got, b.SHA256) {
			// 这一句是给排查的人看的：**这个不等是正常的**，不是故障。
			detail += fmt.Sprintf("；与元数据里的原图摘要 %x 不同（重编码所致，属预期）", b.SHA256)
		}
		if transportOK {
			detail += "；传输一致性已通过"
		} else {
			detail += "；传输一致性**未**校验（对端没有该头或头不可解析）"
		}
		return joinWarn(warn, detail), nil
	}
}

// joinWarn 把两段告警拼起来，空串跳过（避免出现「； 」开头这种半截话）。
func joinWarn(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "；" + b
	}
}

// blobWarnOnce 是「同一个 blob 的退化告警只打一次」的进程内去重表。
//
// 为什么需要它：这次事故的日志是同一个摘要不符每 5 分钟一条、累计 1307 条，
// 「同一句话重复 1307 次」和「一次都不说」对排查的价值是一样的。
// 修掉根因之后这个告警本来就不该再出现；它只在**老行 / 老对端**上打一次。
//
// 作用域是**进程内**：重启后同一条会再打一次。这是有意的 —— 宁可每次
// 部署后再看到一条，也不要把状态落库（那又多一张表要维护）。
type blobWarnOnce struct {
	mu   sync.Mutex
	seen map[string]struct{}
	max  int
}

// newBlobWarnOnce 构造去重表。max <= 0 时用 2048。
func newBlobWarnOnce(max int) *blobWarnOnce {
	if max <= 0 {
		max = 2048
	}
	return &blobWarnOnce{seen: make(map[string]struct{}, max), max: max}
}

// first 报告这个键是不是第一次出现。
//
// 表满时**整表清空**再记：内存有硬上界（max 个键），代价是极少数情况下
// 一条告警会重复打一次。反过来做（表满就不再记）会让去重悄悄失效，
// 那才是这次事故的形状。nil 接收者按「没在去重」处理（返回 true）——
// 单测里直接构造 App、忘了初始化时不会 panic。
func (w *blobWarnOnce) first(key string) bool {
	if w == nil {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.seen[key]; ok {
		return false
	}
	if len(w.seen) >= w.max {
		w.seen = make(map[string]struct{}, w.max)
	}
	w.seen[key] = struct{}{}
	return true
}

// fedBlobDegradedOnce 是全局去重表（一个进程一份）。
//
// 用包级变量而不是 App 字段：App 在大量单测里被直接构造，加字段就得在
// 每个构造点初始化，漏一个就是 nil map panic —— 而这里的语义本来就是
// 「本进程内这个 blob 说过没有」，与 App 实例无关。（first 对 nil 接收者
// 也做了兜底，即便将来改成 App 字段也不会炸。）
var fedBlobDegradedOnce = newBlobWarnOnce(2048)
