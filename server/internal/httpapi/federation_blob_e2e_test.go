//go:build e2e

package httpapi

// 图片字节跨节点回源的**端到端**验收（v0.55.0 / A-1）。
//
// 本文件由 QA（严过关）在 v0.55.0 验收时写出，工程师收编进仓库做长期回归。
// 她当时的理由，原样保留：纯函数用例（federation_blob_digest_test.go）只能
// 证明 verifyFetchedBlob 的决策表是对的，证明不了这几件事：
//
//   - 源节点真的把 X-Blob-Sha256 写进了应答头；
//   - 接收端真的把它读出来并交给了校验；
//   - 校验通过后字节真的落了盘、库里真的写回了 stored_sha256。
//
// 而这件事故的形状（一张被重编码过的图，Original != Bytes）只有走完
// 「真库 + 真对象目录 + 真 HTTP 往返 + 真 S2S 签名」才会出现。
//
// ── 夹具形态：一台机器两个节点 ──
//
//   - 源 App：node 0，跑真实 handleFederationBlob（真 S2S 验签），数据在库 A；
//   - 接收 App：node 1，跑真实 fetchBlobIntoLocal（真 S2S 签名），数据在库 B；
//   - **两者 KEK 不同**（源节点那把解不开接收端的密文）。
//
// 最后这条是本夹具最有价值的地方：它顺带证明了「回源不依赖两端 KEK 一致」。
// 生产上两端 KEK 到底一不一样是运维事实、不是设计保证（见
// httpapi/federation_blob.go 文件头的实测记录），所以这条不能靠"假设它们一样"
// 糊过去 —— 这里干脆让它们不一样，路径照样通。
//
// ── 为什么是 `//go:build e2e` ──
// 它与 learning_roundtrip_e2e_test.go 同一个 tag、同一套库准备逻辑
// （`DANGEROUS_E2E_PG_URL` + e2eCreateDB / e2eMigrate 那一组助手就在那个文件里）。
// 默认 `go test ./...` 不跑：这一组要两套真 PG，各跑一遍 47 个迁移文件。
//
// ── 跑法（一条命令）──
//
//	deploy/verify-e2e.sh
//
// 或者自己给库：
//
//	# ① 给一个**有 CREATE DATABASE 权限**的管理库，测试自己建两个临时库并迁移
//	DANGEROUS_E2E_PG_URL='postgres://postgres:pw@127.0.0.1:5432/postgres' \
//	  go test -tags e2e ./internal/httpapi/ -run '^TestE2EFedBlob' -v -count=1
//
//	# ② 或者直接给两个**已迁移到 0046** 的库
//	DANGEROUS_E2E_SRC_DSN='postgres://…/src?sslmode=disable' \
//	DANGEROUS_E2E_RCV_DSN='postgres://…/rcv?sslmode=disable' \
//	  go test -tags e2e ./internal/httpapi/ -run '^TestE2EFedBlob' -v -count=1
//
// 两个都没设 → SKIP（**不算通过**）。
//
// 🔴 夹具踩过的坑，写在这里免得下一个人再踩：blob_id 必须只含 `[a-f0-9]`
// （validBlobID，见 httpapi/media.go）。第一版用了 "blob_qa055" + 非 hex 前缀，
// 源节点直接 404 —— 于是「篡改被拒收」那条用例**因为错误的原因通过了**。
// 所以下面每条拒收断言都额外检查错误文本里的原因，不只看 err != nil。

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/media"
	"github.com/qclaw/dangerous/internal/store"
)

// fedBlobE2ESrcDSNEnv / fedBlobE2ERcvDSNEnv 是「直接给两个已迁移的库」那条路。
//
// 变量名不用 DANGEROUS_TEST_DATABASE_URL：那个变量的语义是"就用这一个库"，
// 而这条链路要**两个**库（源节点与接收节点各自一份元数据），
// 且要往里写/删行 —— 拿生产备份库跑会污染它。
const (
	fedBlobE2ESrcDSNEnv = "DANGEROUS_E2E_SRC_DSN"
	fedBlobE2ERcvDSNEnv = "DANGEROUS_E2E_RCV_DSN"
)

// fedBlobE2EOwnerID 是夹具里那个 owner 账号的 id（两个库各造一份，id 相同）。
// 用常量而不是各写一个 1：这条外键的失败信息（23503）不会告诉你在哪里写错了。
const fedBlobE2EOwnerID int64 = 1

// ── 夹具 ─────────────────────────────────────────────────────────

// fedBlobE2ENode 是一个节点在夹具里的全部现场。
type fedBlobE2ENode struct {
	app   *App
	store *store.Store
	priv  ed25519.PrivateKey
	pub   ed25519.PublicKey
}

// fedBlobE2EEnv 是两个节点 + 一条真实 HTTP 链路 + 一个中间人。
type fedBlobE2EEnv struct {
	src, rcv *fedBlobE2ENode
	srcURL   string // 真实 HTTP 基址（源节点）
	tamper   string // 中间人：把 body 改一个字节，头不动
}

// fedBlobE2EHexKEK 造一个 32 字节的 hex KEK（两个节点各用各的）。
//
// 用 SHA256 派生而不是写死常量：两个 KEK 之间没有任何"只差一个字节"之类的
// 巧合，所以「接收端能用它自己的 KEK 解开」这件事不可能是碰巧。
func fedBlobE2EHexKEK(tag string) string {
	return hex.EncodeToString(media.SHA256([]byte("fed-blob-e2e-kek-" + tag)))
}

// fedBlobE2EOpenStore 打开一个**已迁移好**的库。
func fedBlobE2EOpenStore(t *testing.T, dsn, tag string) *store.Store {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, config.Config{
		// NodeID 只影响 store 写入的归属字段；这条路不写任何带归属的行，
		// 填 1 是为了让 EnsureGlobalIDBase 之类的启动步骤在这里无副作用。
		DBDSN: dsn, DBMaxConns: 4, DBTimeout: 15 * time.Second, NodeID: 1,
	})
	if err != nil {
		t.Fatalf("[%s] 连不上真库：%v", tag, err)
	}
	if s == nil {
		t.Fatalf("[%s] store.Open 返回 nil（DSN 没生效？）", tag)
	}
	t.Cleanup(s.Close)
	return s
}

// fedBlobE2EBuildApp 构造一个 App：真 Store + 真 ObjectStore + 真 MessageCipher + 真节点私钥。
func fedBlobE2EBuildApp(t *testing.T, tag string, nodeID int16, s *store.Store, kek string) *fedBlobE2ENode {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("生成节点密钥失败：%v", err)
	}
	cipher, err := crypto.NewMessageCipher(kek, "")
	if err != nil {
		t.Fatalf("[%s] 构造 MessageCipher 失败：%v", tag, err)
	}
	dir := t.TempDir()
	objects, err := media.NewObjectStore(filepath.Join(dir, "objects"))
	if err != nil {
		t.Fatalf("[%s] 构造 ObjectStore 失败：%v", tag, err)
	}
	app := &App{
		Store:     s,
		Objects:   objects,
		MsgCipher: cipher,
		NodePriv:  priv,
		Config: config.Config{
			NodeID:  nodeID,
			Realm:   "fed-blob-e2e",
			APIBase: "http://127.0.0.1:1",
		},
	}
	return &fedBlobE2ENode{app: app, store: s, priv: priv, pub: pub}
}

// fedBlobE2ECleanupRow 只按 blob_id **精确**删（不做范围删除）。
//
// 用 store.DB()（导出的连接池）而不是往 store 包里加一个 ExecForTest：
// 生产包不需要为测试长出一个"随便执行 SQL"的入口，而 DB() 本来就是
// 受信任子包复用的出口。
func fedBlobE2ECleanupRow(t *testing.T, s *store.Store, blobID string) {
	t.Helper()
	t.Cleanup(func() {
		pool := s.DB()
		if pool == nil {
			return
		}
		_, _ = pool.Exec(context.Background(),
			`DELETE FROM image_blobs WHERE blob_id = $1`, blobID)
	})
}

// fedBlobE2EJPEG 造一张长边超过 ImageMaxSide 的 JPEG：它必然落进
// DecodeAutoOrient 的「重编码」分支，即 Original != Bytes —— 这正是
// 生产那张卡了 4 天的图的形态。
func fedBlobE2EJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 251), G: uint8(y % 241), B: uint8((x + y) % 233), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("编码测试 JPEG 失败：%v", err)
	}
	return buf.Bytes()
}

// fedBlobE2EEnsureOwner 造一个 owner 账号行。
//
// 为什么要它：`image_blobs.owner_id` 有 `REFERENCES accounts(id)`（0004_im.sql:239），
// 而这条夹具要写真实行。第一版直接把 OwnerID 填 1 就栽在这条外键上：
//
//	ERROR: insert or update on table "image_blobs" violates foreign key
//	constraint "image_blobs_owner_id_fkey" (SQLSTATE 23503)
//	DETAIL: Key (owner_id)=(1) is not present in table "accounts".
//
// 两个选项都成立（owner_id 可空），选真账号是因为它更像生产形态：
// 上传路径一定写 owner，owner 为 NULL 的行在生产上不存在 —— 让夹具停在
// 一个不可能出现的形状上，将来这条链一旦真的用上 owner（例如接收端的用户级
// 鉴权 CanAccessImageBlob），夹具会先"绿着"骗人。
func fedBlobE2EEnsureOwner(t *testing.T, s *store.Store, tag string, id int64) {
	t.Helper()
	pool := s.DB()
	if pool == nil {
		t.Fatalf("[%s] 没有连接池", tag)
	}
	// home_node 不写：0045 给它补了 CHECK (BETWEEN 0 AND 1023)（NOT VALID，
	// 对新写入立刻生效），列默认值 0 在域内。
	_, err := pool.Exec(context.Background(), `
		INSERT INTO accounts (id, username, username_norm, password_hash,
		                      phone_cipher, nickname, account_status)
		VALUES ($1, $2, $2, 'e2e-not-a-real-hash', '\x00'::bytea, '', 'active')
		ON CONFLICT (id) DO NOTHING`,
		id, "blob-e2e-owner")
	if err != nil {
		t.Fatalf("[%s] 造 owner 账号失败：%v", tag, err)
	}
}

// fedBlobE2ESetup 起两个 App、两个库、一条真实 HTTP 链路和一个中间人。
//
// 两条取库路径（见文件头）。两条都会**跑一遍迁移**或要求库已迁移：
// 缺了 0046 的库会让 InsertImageBlob 直接报 42703（列不存在），
// 而那条报错长得像"代码坏了"而不是"库没迁"—— 所以下面显式检查一次。
func fedBlobE2ESetup(t *testing.T) *fedBlobE2EEnv {
	t.Helper()

	srcDSN := strings.TrimSpace(os.Getenv(fedBlobE2ESrcDSNEnv))
	rcvDSN := strings.TrimSpace(os.Getenv(fedBlobE2ERcvDSNEnv))

	if srcDSN == "" || rcvDSN == "" {
		// 回退到「给一个管理库，我们自己建两个临时库并迁移」。
		adminDSN := strings.TrimSpace(os.Getenv(e2ePGEnv))
		if adminDSN == "" {
			t.Skipf("未设置 %s（推荐，一条命令）或 %s / %s；"+
				"用 deploy/verify-e2e.sh 跑", e2ePGEnv, fedBlobE2ESrcDSNEnv, fedBlobE2ERcvDSNEnv)
		}
		srcDSN, rcvDSN = e2eProvisionTwoDatabases(t, adminDSN)
	}

	srcStore := fedBlobE2EOpenStore(t, srcDSN, "src")
	rcvStore := fedBlobE2EOpenStore(t, rcvDSN, "rcv")
	fedBlobE2ERequireColumn(t, srcStore, "src")
	fedBlobE2ERequireColumn(t, rcvStore, "rcv")
	fedBlobE2EEnsureOwner(t, srcStore, "src", fedBlobE2EOwnerID)
	fedBlobE2EEnsureOwner(t, rcvStore, "rcv", fedBlobE2EOwnerID)

	// 🔴 两把 KEK **必须不同**，而且这必须是断言，不是约定。
	//
	// 这组夹具唯一不可替代的主张就是「回源不依赖两端 KEK 一致」：生产上两端
	// KEK 到底一不一样是运维事实、不是设计保证（见 federation_blob.go 文件头）。
	// 如果哪天有人为了「简化」把这里改成同一个常量，五条用例**仍然全绿**，
	// 而那条主张会悄悄消失 —— 这比"因为错误的原因通过"更坏：连错误原因都没有，
	// 就是彻底不验了。所以让「简化」这个动作自己红。
	srcKEK := fedBlobE2EHexKEK("src")
	rcvKEK := fedBlobE2EHexKEK("rcv")
	if srcKEK == rcvKEK {
		t.Fatalf("🔴 两端 KEK 相同（前缀 %s）—— 这组夹具因此不再证明"+
			"「回源不依赖两端 KEK 一致」。要改就改成两个不同值，不要改成同一把", srcKEK[:8])
	}
	src := fedBlobE2EBuildApp(t, "src", 0, srcStore, srcKEK)
	rcv := fedBlobE2EBuildApp(t, "rcv", 1, rcvStore, rcvKEK)

	// 源节点：清单里必须有 n1，否则 authenticateS2S 找不到调用方公钥。
	srcB64 := base64.StdEncoding.EncodeToString(src.pub)
	rcvB64 := base64.StdEncoding.EncodeToString(rcv.pub)
	srcManifest := federation.Manifest{Nodes: []federation.NodeEntry{
		{ID: "n0", Name: "n0", API: "http://127.0.0.1:1", PubKey: srcB64, Realm: "fed-blob-e2e", RealmMode: "owner"},
		{ID: "n1", Name: "n1", API: "http://127.0.0.1:2", PubKey: rcvB64, Realm: "fed-blob-e2e", RealmMode: "guest"},
	}}
	src.app.manifestSource = func(context.Context) (federation.Manifest, error) { return srcManifest, nil }

	// 源节点只挂这一条路由（与 app.go 里注册的模式完全一致）。
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/federation/blobs/{blob_id}", src.app.handleFederationBlob)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// 中间人：先让真实 handler 生成完整应答（含 X-Blob-Sha256），再改一个字节。
	// 改的是**正文中间**那个字节：头不动、长度不变，所以这一格只能由
	// "两端各自实算摘要再比" 抓到。
	tamperMux := http.NewServeMux()
	tamperMux.HandleFunc("GET /api/v1/federation/blobs/{blob_id}", func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		before := append([]byte(nil), rec.Body.Bytes()...)
		body := append([]byte(nil), before...)
		// 断言「真的改到了」。没有这一步的话，这一格有两种静默失效：
		//   · 应答体是空的（源节点提前返回错误）→ 没得改，"篡改被拒收"其实
		//     是"空体被拒收"，仍然绿；
		//   · 将来应答变成流式 / 压缩 / 分块 → rec.Body 可能不是我们以为的那串
		//     字节，改了个空，仍然绿。
		// 用 Errorf 而不是 Fatalf：这段跑在 httptest 的服务 goroutine 上。
		if len(body) == 0 {
			t.Errorf("🔴 中间人没改到字节：源节点应答体是空的（HTTP %d）—— "+
				"这一格验的就不是篡改了", rec.Code)
		} else {
			body[len(body)/2] ^= 0xff
			if bytes.Equal(body, before) {
				t.Errorf("🔴 中间人没改到字节：改完与改前逐字节相同")
			}
		}
		for k, vs := range rec.Header() {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		// 长度没变，但留着原来的 Content-Length 更稳（改了字节数就不同了）。
		w.WriteHeader(rec.Code)
		_, _ = w.Write(body)
	})
	tamperSrv := httptest.NewServer(tamperMux)
	t.Cleanup(tamperSrv.Close)

	// 接收节点：清单里 n0 的 API 指向真实源节点。
	rcvManifest := federation.Manifest{Nodes: []federation.NodeEntry{
		{ID: "n0", Name: "n0", API: srv.URL, PubKey: srcB64, Realm: "fed-blob-e2e", RealmMode: "owner"},
		{ID: "n1", Name: "n1", API: "http://127.0.0.1:2", PubKey: rcvB64, Realm: "fed-blob-e2e", RealmMode: "guest"},
	}}
	rcv.app.manifestSource = func(context.Context) (federation.Manifest, error) { return rcvManifest, nil }

	return &fedBlobE2EEnv{src: src, rcv: rcv, srcURL: srv.URL, tamper: tamperSrv.URL}
}

// fedBlobE2ERequireColumn 断言库里有 stored_sha256（0046 跑过了）。
//
// 单独查一次而不是等 InsertImageBlob 报错：42703 的错误串是英文的
// `column "stored_sha256" … does not exist`，排错的人第一反应会是"代码写错了列名"，
// 而真因是"这个库停在 0045"。
func fedBlobE2ERequireColumn(t *testing.T, s *store.Store, tag string) {
	t.Helper()
	pool := s.DB()
	if pool == nil {
		t.Fatalf("[%s] 没有连接池", tag)
	}
	var exists bool
	err := pool.QueryRow(context.Background(), `
		SELECT EXISTS (
			SELECT 1 FROM pg_attribute
			 WHERE attrelid = 'image_blobs'::regclass
			   AND attname = 'stored_sha256' AND NOT attisdropped
		)`).Scan(&exists)
	if err != nil {
		t.Fatalf("[%s] 查 image_blobs 列失败：%v", tag, err)
	}
	if !exists {
		t.Fatalf("[%s] 库里没有 image_blobs.stored_sha256 —— 0046 没跑（这个库停在 0045？）", tag)
	}
}

// fedBlobE2ESeedSource 在源节点写一条**本机有字节**的 blob：
// 落盘的是 decoded.Bytes 的密文，元数据里 sha256 = 原图摘要、stored_sha256 = 落盘摘要。
func fedBlobE2ESeedSource(t *testing.T, env *fedBlobE2EEnv, blobID string, decoded *media.DecodedImage, withStored bool) store.ImageBlobRow {
	t.Helper()
	ctx := context.Background()
	owner := fedBlobE2EOwnerID
	expires := time.Now().UTC().Add(2 * time.Hour)
	rel := "images/2026/11/" + blobID + ".bin"

	cipherBytes, err := env.src.app.MsgCipher.Seal(decoded.Bytes, crypto.ImageAAD(blobID))
	if err != nil {
		t.Fatalf("源节点加密落盘失败：%v", err)
	}
	if err := env.src.app.Objects.Put(rel, cipherBytes); err != nil {
		t.Fatalf("源节点写对象失败：%v", err)
	}
	row := store.ImageBlobRow{
		BlobID: blobID, OwnerID: &owner, ConversationKey: "d:1:2",
		StoragePath: rel, ByteSize: len(cipherBytes),
		Width: decoded.Width, Height: decoded.Height, Mime: decoded.Mime,
		SHA256:     media.SHA256(decoded.Original), // 原图摘要（幂等重传用）
		KeyVersion: 1, ExpiresAt: expires,
	}
	if withStored {
		row.StoredSHA256 = media.SHA256(decoded.Bytes) // 落盘摘要（v0.55 新增）
	}
	fedBlobE2ECleanupRow(t, env.src.store, blobID)
	if err := env.src.store.InsertImageBlob(ctx, row); err != nil {
		t.Fatalf("源节点登记 blob 失败：%v", err)
	}
	return row
}

// fedBlobE2ESeedReceiver 在接收节点登记「只有元数据、字节在 n0」的行。
func fedBlobE2ESeedReceiver(t *testing.T, env *fedBlobE2EEnv, blobID string, srcRow store.ImageBlobRow, storedSHA []byte) store.ImageBlobRow {
	t.Helper()
	ctx := context.Background()
	owner := fedBlobE2EOwnerID
	origin := int16(0)
	row := store.ImageBlobRow{
		BlobID: blobID, OwnerID: &owner, ConversationKey: "d:1:2",
		Width: srcRow.Width, Height: srcRow.Height, Mime: srcRow.Mime,
		ByteSize: srcRow.ByteSize, KeyVersion: 1, ExpiresAt: srcRow.ExpiresAt,
		SHA256: srcRow.SHA256, StoredSHA256: storedSHA, OriginNode: &origin,
	}
	fedBlobE2ECleanupRow(t, env.rcv.store, blobID)
	if err := env.rcv.store.InsertRemoteImageBlob(ctx, row); err != nil {
		t.Fatalf("接收节点登记远端 blob 失败：%v", err)
	}
	return row
}

// fedBlobE2EAssertLanded 断言「接收节点真的把字节落盘了，且解密后与源节点发的一致」。
func fedBlobE2EAssertLanded(t *testing.T, env *fedBlobE2EEnv, blobID string, want []byte) {
	t.Helper()
	ctx := context.Background()
	got, err := env.rcv.store.GetImageBlob(ctx, blobID)
	if err != nil {
		t.Fatalf("回源后读库失败：%v", err)
	}
	if got.StoragePath == "" {
		t.Fatalf("回源成功却没有任何 storage_path")
	}
	if got.OriginNode != nil {
		t.Fatalf("回源成功后 origin_node 必须为 NULL，实际 %v", *got.OriginNode)
	}
	if got.FetchedAt == nil {
		t.Fatalf("回源成功后 fetched_at 必须有值")
	}

	cipherBytes, err := env.rcv.app.Objects.Get(got.StoragePath)
	if err != nil {
		t.Fatalf("接收节点磁盘上没有这份字节（rel=%s）：%v", got.StoragePath, err)
	}
	plain, err := env.rcv.app.MsgCipher.Open(cipherBytes, crypto.ImageAAD(blobID))
	if err != nil {
		t.Fatalf("接收节点用**自己的** KEK 解不开落盘密文：%v", err)
	}
	if !bytes.Equal(plain, want) {
		t.Fatalf("落盘字节与源节点发的明文不一致：期望 %d 字节，实际 %d 字节",
			len(want), len(plain))
	}
	if !bytes.Equal(got.StoredSHA256, media.SHA256(want)) {
		t.Fatalf("库里的 stored_sha256 与刚落盘字节的摘要不一致：期望 %x，实际 %x",
			media.SHA256(want), got.StoredSHA256)
	}
}

// fedBlobE2EBlobID 造一个合法的 blob_id，**并当场断言它合法**。
//
// 🔴 body 必须只含 [a-f0-9]：validBlobID（httpapi/media.go）就是这么判的。
// 第一版夹具用了 "blob_qa055"（含 q/5 等非 hex 字符），源节点直接 404，
// 于是「篡改被拒收」那条用例**因为错误的原因通过了** —— 所以：
//   1. 下面每条拒收断言都额外检查错误文本里的原因，不只看 err != nil；
//   2. 这里断言 validBlobID 为真。之前这件事实只靠"改夹具的人记得 hex 编码"
//      撑着，而它就是上面那次假绿的成因。断言放在这个唯一生成点上，
//      所有调用方都跑得到，不会有人新加一条用例时忘了加。
func fedBlobE2EBlobID(t *testing.T, tag string) string {
	t.Helper()
	id := "blob_" + hex.EncodeToString(media.SHA256([]byte("fed-blob-e2e-"+tag)))[:32]
	if !validBlobID(id) {
		t.Fatalf("🔴 夹具生成了非法 blob_id %q —— 源节点会 404，"+
			"于是每条「拒收」断言都会**因为错误的原因通过**（validBlobID 只认 [a-f0-9]）", id)
	}
	return id
}

// ── 用例 ─────────────────────────────────────────────────────────

// TestE2EFedBlobReencodedImageFetches 核心验收：
// 一张**被重编码过**的图（Original != Bytes，生产事故的形状）必须能回源成功。
//
// 这是 v0.55 之前**必然失败**的场景：旧判据拿回源字节去比 b.SHA256（原图摘要）。
func TestE2EFedBlobReencodedImageFetches(t *testing.T) {
	env := fedBlobE2ESetup(t)
	proc := media.NewImageProc()
	decoded, err := proc.DecodeAutoOrient(fedBlobE2EJPEG(t, 3000, 2000), media.MaxImageSourceBytes, media.ImageMaxSide)
	if err != nil {
		t.Fatalf("构造重编码图失败：%v", err)
	}
	if bytes.Equal(decoded.Original, decoded.Bytes) {
		t.Fatalf("🔴 前置条件不成立：这张图没有被重编码（Original == Bytes），用例证明不了任何事")
	}
	t.Logf("前置条件成立：原图 %d 字节 → 落盘 %d 字节（%dx%d, %s），摘要必然不同",
		len(decoded.Original), len(decoded.Bytes), decoded.Width, decoded.Height, decoded.Mime)

	blobID := fedBlobE2EBlobID(t, "reencoded")
	srcRow := fedBlobE2ESeedSource(t, env, blobID, decoded, true)
	fedBlobE2ESeedReceiver(t, env, blobID, srcRow, media.SHA256(decoded.Bytes))

	row, err := env.rcv.store.GetImageBlob(context.Background(), blobID)
	if err != nil {
		t.Fatalf("读接收行失败：%v", err)
	}
	got, err := env.rcv.app.fetchBlobIntoLocal(context.Background(), row)
	if err != nil {
		t.Fatalf("🔴 重编码过的图**仍然回源失败**（事故未修好）：%v", err)
	}
	if got.StoragePath == "" {
		t.Fatalf("fetchBlobIntoLocal 返回了空 storage_path")
	}
	fedBlobE2EAssertLanded(t, env, blobID, decoded.Bytes)
	t.Logf("✅ 重编码图回源成功：%d 字节落盘，stored_sha256 已写回", len(decoded.Bytes))
}

// TestE2EFedBlobLegacyNullStoredSHAHeals 老行（v0.55 之前的形态：stored_sha256 为 NULL）
// 必须走退化路径**放行**、落盘成功，并把摘要写回库（自愈）。
func TestE2EFedBlobLegacyNullStoredSHAHeals(t *testing.T) {
	env := fedBlobE2ESetup(t)
	proc := media.NewImageProc()
	decoded, err := proc.DecodeAutoOrient(fedBlobE2EJPEG(t, 2400, 1600), media.MaxImageSourceBytes, media.ImageMaxSide)
	if err != nil {
		t.Fatalf("构造重编码图失败：%v", err)
	}
	if bytes.Equal(decoded.Original, decoded.Bytes) {
		t.Fatalf("🔴 前置条件不成立：这张图没有被重编码")
	}

	blobID := fedBlobE2EBlobID(t, "legacy-null")
	srcRow := fedBlobE2ESeedSource(t, env, blobID, decoded, false) // 源节点也没有 stored_sha256（老行）
	fedBlobE2ESeedReceiver(t, env, blobID, srcRow, nil)            // 接收端同样没有

	row, err := env.rcv.store.GetImageBlob(context.Background(), blobID)
	if err != nil {
		t.Fatalf("读接收行失败：%v", err)
	}
	if len(row.StoredSHA256) != 0 {
		t.Fatalf("前置条件不成立：远端行的 stored_sha256 应当为 NULL，实际 %x", row.StoredSHA256)
	}
	if _, err := env.rcv.app.fetchBlobIntoLocal(context.Background(), row); err != nil {
		t.Fatalf("🔴 老行被拒收了 —— 这正是事故形状（那张图永远看不到）：%v", err)
	}
	fedBlobE2EAssertLanded(t, env, blobID, decoded.Bytes)

	// 自愈：第一次回源成功后，库里必须有 stored_sha256，下次走权威路径。
	after, err := env.rcv.store.GetImageBlob(context.Background(), blobID)
	if err != nil {
		t.Fatalf("回源后读库失败：%v", err)
	}
	if !bytes.Equal(after.StoredSHA256, media.SHA256(decoded.Bytes)) {
		t.Fatalf("🔴 老行没有自愈：期望 stored_sha256 = %x，实际 %x",
			media.SHA256(decoded.Bytes), after.StoredSHA256)
	}
	t.Logf("✅ 老行退化路径放行并自愈：stored_sha256 已写回 %x", after.StoredSHA256)
}

// fedBlobE2EFetchViaTamper 让接收节点连中间人（body 被改一个字节、头不动），返回错误。
func fedBlobE2EFetchViaTamper(t *testing.T, env *fedBlobE2EEnv, blobID string) error {
	t.Helper()
	row, err := env.rcv.store.GetImageBlob(context.Background(), blobID)
	if err != nil {
		t.Fatalf("读接收行失败：%v", err)
	}
	// 把清单里的 n0 地址临时改成中间人。
	env.rcv.app.manifestSource = func(context.Context) (federation.Manifest, error) {
		return federation.Manifest{Nodes: []federation.NodeEntry{
			{ID: "n0", Name: "n0", API: env.tamper, Realm: "fed-blob-e2e", RealmMode: "owner"},
		}}, nil
	}
	_, err = env.rcv.app.fetchBlobIntoLocal(context.Background(), row)
	return err
}

// fedBlobE2EAssertRejectedCleanly 断言「拒收」之后本地**什么都没留下**：
// 不写盘、不写库（stored_sha256 必须还是种子值，不能被回源改写）。
// 把一张坏图固化成本地副本比这次看不到更糟。
func fedBlobE2EAssertRejectedCleanly(t *testing.T, env *fedBlobE2EEnv, blobID string, wantStored []byte) {
	t.Helper()
	row, err := env.rcv.store.GetImageBlob(context.Background(), blobID)
	if err != nil {
		t.Fatalf("读接收行失败：%v", err)
	}
	if row.StoragePath != "" {
		t.Fatalf("🔴 拒收却写了 storage_path = %q（把坏图固化成了本地副本）", row.StoragePath)
	}
	if row.OriginNode == nil {
		t.Fatalf("🔴 拒收却把 origin_node 清了（这条行会变成「本地有字节」的假象）")
	}
	if !bytes.Equal(row.StoredSHA256, wantStored) {
		t.Fatalf("🔴 拒收却改写了 stored_sha256：种子 %x，实际 %x", wantStored, row.StoredSHA256)
	}
	if row.FetchedAt != nil {
		t.Fatalf("🔴 拒收却写了 fetched_at = %v", row.FetchedAt)
	}
}

// TestE2EFedBlobTamperedByteRejected 字节被篡改一个 bit 必须拒收。
// 权威路径（有 stored_sha256）：第 1 层（传输一致性）就该拦住。
func TestE2EFedBlobTamperedByteRejected(t *testing.T) {
	env := fedBlobE2ESetup(t)
	proc := media.NewImageProc()
	decoded, err := proc.DecodeAutoOrient(fedBlobE2EJPEG(t, 2000, 1400), media.MaxImageSourceBytes, media.ImageMaxSide)
	if err != nil {
		t.Fatalf("构造重编码图失败：%v", err)
	}
	blobID := fedBlobE2EBlobID(t, "tampered")
	srcRow := fedBlobE2ESeedSource(t, env, blobID, decoded, true)
	fedBlobE2ESeedReceiver(t, env, blobID, srcRow, media.SHA256(decoded.Bytes))

	err = fedBlobE2EFetchViaTamper(t, env, blobID)
	if err == nil {
		t.Fatalf("🔴 篡改了一个字节却回源成功 —— 完整性校验形同虚设")
	}
	// 🔴 必须检查原因：错误的原因通过/失败都是没验到（见文件头那个 404 的坑）。
	if !strings.Contains(err.Error(), "传输中不一致") {
		t.Fatalf("拒收理由不是完整性校验（说明是别的原因，这条用例不再覆盖本意）：%v", err)
	}
	fedBlobE2EAssertRejectedCleanly(t, env, blobID, media.SHA256(decoded.Bytes))
	t.Logf("✅ 篡改被拒收：%v", err)
}

// TestE2EFedBlobTamperedByteRejectedEvenForLegacyRow 老行（**没有** stored_sha256）被篡改
// 也必须拒收 —— 证明第 1 层（X-Blob-Sha256 传输一致性）独立成立，
// 不依赖元数据里有没有落盘摘要。
func TestE2EFedBlobTamperedByteRejectedEvenForLegacyRow(t *testing.T) {
	env := fedBlobE2ESetup(t)
	proc := media.NewImageProc()
	decoded, err := proc.DecodeAutoOrient(fedBlobE2EJPEG(t, 2000, 1400), media.MaxImageSourceBytes, media.ImageMaxSide)
	if err != nil {
		t.Fatalf("构造重编码图失败：%v", err)
	}
	blobID := fedBlobE2EBlobID(t, "tampered-legacy")
	srcRow := fedBlobE2ESeedSource(t, env, blobID, decoded, false)
	fedBlobE2ESeedReceiver(t, env, blobID, srcRow, nil)

	err = fedBlobE2EFetchViaTamper(t, env, blobID)
	if err == nil {
		t.Fatalf("🔴 老行被篡改却回源成功 —— 退化路径上唯一的完整性保证（传输一致性）失效了")
	}
	if !strings.Contains(err.Error(), "传输中不一致") {
		t.Fatalf("拒收理由不是传输一致性：%v", err)
	}
	fedBlobE2EAssertRejectedCleanly(t, env, blobID, nil)
	t.Logf("✅ 老行篡改被拒收（第 1 层独立生效）：%v", err)
}

// fedBlobE2ESetExpiry 把源节点某条 blob 的过期时刻推到过去 / 未来。
//
// 单独抽出来是因为这条用例的判据就是「同一份输入，只差 expires_at，
// 结果必须不同」—— 两个方向必须用同一个改法，否则「不同」可能来自夹具差异。
func fedBlobE2ESetExpiry(t *testing.T, env *fedBlobE2EEnv, blobID string, expired bool) {
	t.Helper()
	pool := env.src.store.DB()
	if pool == nil {
		t.Fatal("源节点没有连接池")
	}
	sql := `UPDATE image_blobs SET expires_at = now() + interval '2 hours' WHERE blob_id = $1`
	if expired {
		sql = `UPDATE image_blobs SET expires_at = now() - interval '1 hour' WHERE blob_id = $1`
	}
	tag, err := pool.Exec(context.Background(), sql, blobID)
	if err != nil {
		t.Fatalf("改源行过期时刻失败：%v", err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("改过期时刻影响了 %d 行，期望 1 行（blob_id=%s）", tag.RowsAffected(), blobID)
	}
}

// TestE2EFedBlobExpiredNotFetched 源节点已过期 → 404（`code=blob_expired`），
// 接收端不写盘；**把同一行改回未过期 → 同一条 blob 必须拉成功**。
//
// 🔴 这条用例的判据是「两次输入只差 expires_at，结果必须不同」。
// 只断言 `err != nil` 是在替别的 bug 鼓掌 —— 连不上、签名错、库错、夹具字段
// 缺失，全都满足 `err != nil`，而它们与「过期」的处置完全不同。
//
// ⚠️ 关于这条弱断言的**来源**，写清免得下次又被当成实测数据引用：它不是谁的
// 变异实验结果，是**读代码读出来的**。QA 那轮做的变异是「两端改成同一把 KEK +
// 守卫改成 if false」，与过期路径无关；团队在后来的消息里自己更正过这一点。
// 所以定级别是「测试债」，不是「发布阻断」。
//
// 为什么断言**原因码**而不只是状态码：401（S2S 验签 / 节点号段，由
// federation_msg.go 的中间件给出）与 404（业务层：过期 / 不存在）运维含义不同；
// 404 里 `blob_expired`（源上曾经有、现在过期了）与
// `not_found`（源上本来就没有 / 已被清理）也不同 —— 前者说明 TTL 在正常工作，
// 后者说明元数据和字节对不上。只匹配 `404` 会把四种情况混成一格。
//
// 🔴 这条回源路径上**没有 403**：`federation_blob.go` 只返回 503 / 404（三个码）/
// 500，鉴权失败一律 401（`federation_msg.go:59-78` 那六个 `s2s_*` 码）。403 在别处
// 确实存在（如 `media.go:457` 的 `blob_forbidden`），但那是**用户面**取图接口，
// 不是这里。留这一句是因为「403」曾被当成这条链上的鉴权失败码写进断言说明 ——
// 猜一个不存在的码，下一个人就会去找一个永远不会出现的东西。
//
// 另外顺手钉住 `S2SError.Retryable()` 的判据：404 必须**不可重试**。这条是
// P0-2 的前提 —— 一旦 404 被判成可重试，就又会长出「每轮重试同一条、
// 4 天 1307 条」那个形状（见 federation_blob.go 文件头）。
func TestE2EFedBlobExpiredNotFetched(t *testing.T) {
	env := fedBlobE2ESetup(t)
	proc := media.NewImageProc()
	decoded, err := proc.DecodeAutoOrient(fedBlobE2EJPEG(t, 1200, 900), media.MaxImageSourceBytes, media.ImageMaxSide)
	if err != nil {
		t.Fatalf("构造图失败：%v", err)
	}
	blobID := fedBlobE2EBlobID(t, "expired")
	srcRow := fedBlobE2ESeedSource(t, env, blobID, decoded, true)
	fedBlobE2ESeedReceiver(t, env, blobID, srcRow, media.SHA256(decoded.Bytes))

	// ── A. 源行已过期 → 必须失败，且失败原因必须是「过期」──
	fedBlobE2ESetExpiry(t, env, blobID, true)

	row, err := env.rcv.store.GetImageBlob(context.Background(), blobID)
	if err != nil {
		t.Fatalf("读接收行失败：%v", err)
	}
	_, ferr := env.rcv.app.fetchBlobIntoLocal(context.Background(), row)
	if ferr == nil {
		t.Fatalf("🔴 源节点已过期却拉成功了")
	}
	var s2e *federation.S2SError
	if !errors.As(ferr, &s2e) {
		t.Fatalf("🔴 失败原因不是「对端返回了非 200」（期望 *federation.S2SError）：%v\n"+
			"这一格最容易假绿的一类：连不上 / 签名失败 / 库报错 / 夹具字段缺失，"+
			"它们的 err 也非 nil，但都不是这条用例想验的事", ferr)
	}
	if s2e.Status != http.StatusNotFound {
		t.Fatalf("🔴 源节点返回 %d，期望 404。401（S2S 验签 / 节点号段）与 404 的运维含义不同："+
			"前者说明「这台节点不认我」，后者说明「这张图没了」", s2e.Status)
	}
	// Body 是 handleFederationBlob 的 JSON 错误体（见 federation_blob.go 的
	// 过期分支）。断言**码**而不是人话：人话随时可能被人改文案。
	if !strings.Contains(s2e.Body, "blob_expired") {
		t.Fatalf("🔴 错误码不是 blob_expired（拿到的是 %q）。404 有两种以上含义："+
			"过期（TTL 正常）与不存在（元数据与字节对不上），处置不同", s2e.Body)
	}
	if s2e.Retryable() {
		t.Fatalf("🔴 404 被判成可重试 —— 这正是「每轮重试同一条、4 天 1307 条」的形状。"+
			"过期是终态：再问一万次源节点也不会有字节")
	}
	fedBlobE2EAssertRejectedCleanly(t, env, blobID, media.SHA256(decoded.Bytes))
	t.Logf("✅ 过期未被拉取：status=%d body=%s", s2e.Status, e2eClip([]byte(s2e.Body)))

	// ── B. 同一行改回未过期 → 同一条 blob 必须拉成功 ──
	//
	// 这一步不是为了多测一条成功路径，是为了否掉两种假绿：
	//   · 守卫没接上（那 A 段会因为别的原因红，B 段照样成功）；
	//   · 接上了但没影响结果（B 段会露出"拉不下来"）。
	// 只有「两次输入只差一个字段、结果必须不同」才能同时否掉它们。
	fedBlobE2ESetExpiry(t, env, blobID, false)

	row2, err := env.rcv.store.GetImageBlob(context.Background(), blobID)
	if err != nil {
		t.Fatalf("读接收行失败：%v", err)
	}
	got, err := env.rcv.app.fetchBlobIntoLocal(context.Background(), row2)
	if err != nil {
		t.Fatalf("🔴 同一行改回未过期后仍然拉不下来（%v）—— 说明 A 段的失败不是由 "+
			"expires_at 决定的，这条用例证明不了任何事", err)
	}
	if got.StoragePath == "" {
		t.Fatalf("拉取成功却返回空 storage_path")
	}
	fedBlobE2EAssertLanded(t, env, blobID, decoded.Bytes)
	t.Logf("✅ 同一行改回未过期后拉取成功（%d 字节落盘，stored_sha256 已写回）",
		len(decoded.Bytes))
}

// ── 库准备：一条管理库 DSN → 两个已迁移的临时库 ──────────────────

// e2eProvisionTwoDatabases 建两个临时库、各跑一遍**全部**迁移，返回两条 DSN。
//
// 为什么放在这个文件而不是 learning_roundtrip_e2e_test.go：那个文件是 A-3 的
// 交付物，已经验收过、不该为另一套夹具再动一次。两边共用的是**助手**
// （e2eRandomSuffix / e2eCreateDB / e2eDropDB / e2eDSNForDB，都在那个文件末尾，
// 同一个包同一个 build tag，链接时自然可见），不是同一个 harness 结构 ——
// 两套验收覆盖的对象本来就不同（那边是学习条目，这边是图片字节）。
//
// 迁移必须真跑：0046 没跑过的库上 InsertImageBlob 会报 42703 列不存在，
// 而那条错误长得像"代码写错了列名"。
func e2eProvisionTwoDatabases(t *testing.T, adminDSN string) (srcDSN, rcvDSN string) {
	t.Helper()
	// 5 分钟：46 个迁移 ×2 之外还要建库、建连接池。真超时说明库本身有问题。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)

	suffix, err := e2eRandomSuffix()
	if err != nil {
		t.Fatalf("生成库名后缀失败：%v", err)
	}
	// 前缀带 _blob 便于人工辨认「这是图片回源夹具留下的库」。
	dbSrc := "dangerous_blobe2e_" + suffix + "_src"
	dbRcv := "dangerous_blobe2e_" + suffix + "_rcv"

	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("连管理库失败（%s）：%v", e2ePGEnv, err)
	}
	// defer 而不是 t.Cleanup：t.Fatalf 走 runtime.Goexit，defer 照样执行，
	// 中途失败也不会漏掉这条管理连接（删库那段用的是**新**连接，不受它影响）。
	defer func() { _ = admin.Close(context.Background()) }()

	// 🔴 先注册清理、再建库：t.Cleanup 是 LIFO，所以删库会**最后**执行，
	// 那时 fedBlobE2EOpenStore 注册的 s.Close 已经跑完，池里的连接也断干净了，
	// DROP DATABASE … WITH (FORCE) 不会因为"还有会话在用"而失败。
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		c, cerr := pgx.Connect(cctx, adminDSN)
		if cerr != nil {
			t.Logf("清理：连管理库失败，临时库 %s / %s 留着了：%v", dbSrc, dbRcv, cerr)
			return
		}
		defer func() { _ = c.Close(context.Background()) }()
		for _, db := range []string{dbSrc, dbRcv} {
			if derr := e2eDropDB(cctx, c, db); derr != nil {
				t.Logf("清理：删库 %s 失败（可以手动 DROP）：%v", db, derr)
			}
		}
	})

	for _, db := range []string{dbSrc, dbRcv} {
		if err := e2eCreateDB(ctx, admin, db); err != nil {
			t.Fatalf("建库 %s 失败：%v", db, err)
		}
	}

	// 各跑一遍迁移。跑完立刻 Close：真正的连接由 fedBlobE2EOpenStore 另开，
	// 这里只是为了把 schema 建起来（顺便证明 0046 在**干净库**上能应用）。
	for _, item := range []struct{ name, db string }{
		{"src", dbSrc},
		{"rcv", dbRcv},
	} {
		dsn := e2eDSNForDB(t, adminDSN, item.db)
		st, oerr := store.Open(ctx, config.Config{
			DBDSN: dsn, DBMaxConns: 4, DBTimeout: 15 * time.Second, NodeID: 1,
		})
		if oerr != nil {
			t.Fatalf("[%s] 打开临时库失败：%v", item.name, oerr)
		}
		if st == nil {
			t.Fatalf("[%s] store.Open 返回 nil（DBDSN 没生效？）", item.name)
		}
		applied, merr := st.Migrate(ctx)
		st.Close()
		if merr != nil {
			t.Fatalf("[%s] 跑迁移失败：%v", item.name, merr)
		}
		if len(applied) == 0 {
			// 全新库里一条都没应用，只可能是 migrations 没被打进二进制
			// （go:embed 路径写错之类）—— 静默继续会让所有用例栽在 42703 上。
			t.Fatalf("[%s] 迁移返回 0 条新应用，但这是个刚建的库", item.name)
		}
	}

	return e2eDSNForDB(t, adminDSN, dbSrc), e2eDSNForDB(t, adminDSN, dbRcv)
}

// ────────────────────────── 夹具守卫的变异记录 ──────────────────────────
//
// 一套全绿的 e2e 里，**夹具错了**和**产品对了**在输出上是同一件事。所以下面
// 三条守卫（QA Round 3 要求补的）都当场做了变异，确认它们真的会红，而不是
// 写着好看。每条都是改一处 → 跑一条用例 → 从备份恢复（`cp file.bak file`，
// 不用 git checkout：当时这些改动还没提交，checkout 会把真改动一起丢掉）。
//
//	M-A  把 fedBlobE2EBlobID 的前缀改成 "blob_qa055"（复刻第一次那个坑）
//	    → 红在守卫本身：「🔴 夹具生成了非法 blob_id "blob_qa055dda5…" ——
//	      源节点会 404，于是每条「拒收」断言都会**因为错误的原因通过**」
//	M-B  把 rcvKEK 改成和 srcKEK 同一个值（模拟"简化"）
//	    → 红在守卫本身：「🔴 两端 KEK 相同（前缀 0dcb0f84）—— 这组夹具因此
//	      不再证明「回源不依赖两端 KEK 一致」」
//	    ⚠️ 注意这条变异**不会**让任何一条功能断言变红：五条照样全绿。
//	    这正是它必须存在的原因 —— 没有它，这个主张可以静默消失。
//	M-C  删掉中间人里翻字节那一行（模拟"应答变成流式/压缩，改了个空"）
//	    → 两处同时红：守卫「🔴 中间人没改到字节：改完与改前逐字节相同」
//	      与功能断言「🔴 篡改了一个字节却回源成功」。守卫的价值是把原因
//	      指出来 —— 否则读日志的人会去查校验逻辑，而真正坏的是夹具。
//
// 这三条都不覆盖：产品代码本身的拒收逻辑（那由 federation_blob_digest_test.go
// 的纯函数用例 + 本文件的功能断言管），也不覆盖"两个进程 / TLS / nginx"
// （边界见文件头）。

// ──────────────── 过期用例那条弱断言的变异（测试债，不是发布阻断）────────────────
//
// `TestE2EFedBlobExpiredNotFetched` 原来只断言 `err != nil`，而连不上、签名错、
// 库错、夹具字段缺失都满足它 —— 一条弱断言，**不是**谁变异出来的假绿（来源见
// 该用例上方的 ⚠️）。改成
// 「*federation.S2SError → Status=404 → Body 含 blob_expired → 不可重试」，
// 并补了同形状反例（同一行改回未过期必须拉成功）。两条变异都做了：
//
//	M-D  把源行的 expires_at 改回未来（源不过期）
//	    → 红在「🔴 源节点已过期却拉成功了」
//	M-E  在 fetch 前把源行删掉（源返回 404 但 code=not_found）
//	    → 红在「🔴 错误码不是 blob_expired（拿到的是 not_found）」，
//	      而**不是**红在状态码那一条 —— 证明断言真的分得清 404 的两种含义。
//	      如果当初只匹配 "404"，这一格会静默通过。
//
//	M-F  把接收端信任的公钥换成源节点自己那把（源端验签失败，返回 401 而非 404）
//	    → 修复前：**照绿**（弱断言阶段实测，`s2s_bad_signature` 被记成「过期已正确拒绝」）
//	    → 修复后：红在状态码那一条「🔴 源节点返回 401，期望 404」
//	      这一条原来记为「没做」，理由是怕污染夹具的鉴权前提；实测证明代价可控
//	      （只改接收端信任哪把公钥，不动任何产品代码），而它是唯一能证明
//	      「401 与 404 没有被混成一格」的变异，所以补做。
//
// 🔴 上一版这三行写的是「403（签名 / 号段）」。这条路径上没有 403 —— 鉴权失败是
// 401（`federation_msg.go:59-78`），`federation_blob.go` 只出 503 / 404 / 500。
// 一个猜出来的状态码写进断言说明，比不写更坏：它会让下一个人去找一个永远不存在的东西。


