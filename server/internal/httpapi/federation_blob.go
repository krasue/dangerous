// 图片字节的跨节点回源（v0.27.0 / P4-2-2）。
//
// 为什么要有这个文件：图片跨节点只同步**元数据**，字节留在源节点。
// 有人真的点开那张图时，本节点才向源节点要一次字节，拉回来用本机 KEK
// 重新加密落盘，然后照常服务。这套「懒拉」是为了不让隧道带宽为
// 「发出去但没人看」的图片买单。
//
// 🔴 **必须传明文，不能传密文。** 各节点的 KEK 不同（`DANGEROUS_MSG_KEK` 各机各配），
// 把 n0 的密文搬到 n1 用 n1 的 KEK 解，永远解不开 —— 现象是「图片损坏」，
// 而真正的原因是密钥不匹配。所以源节点解密后发（走 HTTPS），接收端用
// 自己的 KEK 重新加密落盘。代价是这段明文在源节点的内存里存在一瞬间，
// 与私聊正文的 S2S 投递是同一套取舍（见 federation/wire.go 顶部说明）。
//
// 🔴 **鉴权只到节点级。** 请求者是节点不是人，源节点根本不知道「谁在看」。
// 它只负责回答「这台可信节点要的这张图，我这儿有没有、过期没有」。
// 用户级鉴权在接收端做（CanAccessImageBlob）—— 那边的成员关系是本地副本，
// 时序上比源节点还新。
package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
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
	// 摘要校验：清单与消息都是可信来源，但对端可能被改坏。
	// 这一句是「拉回来的字节确实是我要的那张图」的唯一凭据。
	// 老行没有 sha256（v0.27.0 之前的 blob），此时跳过而不是拒绝。
	if len(b.SHA256) == 32 {
		if got := media.SHA256(payload.Bytes); !bytes.Equal(got, b.SHA256) {
			return b, fmt.Errorf("回源摘要不符：期望 %x，实际 %x", b.SHA256, got)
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
	if err := app.Store.MarkBlobFetched(ctx, b.BlobID, rel, len(cipherBytes)); err != nil {
		// 落库失败：文件已经写了，留着就是孤儿。登记删除，交给清理队列。
		_ = app.Store.EnqueueObjectDelete(ctx, rel)
		return b, err
	}
	b.StoragePath = rel
	b.ByteSize = len(cipherBytes)
	b.OriginNode = nil
	if payload.Mime != "" {
		b.Mime = payload.Mime
	}
	return b, nil
}
