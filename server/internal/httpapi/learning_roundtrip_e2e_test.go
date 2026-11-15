//go:build e2e

package httpapi

// 学习条目（知识 + 记忆）跨节点往返的**端到端**验收（v0.55.0 / A-3）。
//
// ── 这个文件要回答的问题 ──
// v0.53.0 起就有一条「机器人知识 + 记忆跨节点复制」的通道，但到今天为止
// **没有任何一次真实的往返被证明过**。已有测试覆盖的是碎片：
//   · federation_learning_test.go：端点鉴权 + 线上格式的 JSON 往返；
//   · fedsync/learning_test.go：脏数据校验、游标 holdback、分页；
//   · store 侧的 UPSERT 闸。
// 没有一条把「A 真的写一条 → 走真实签名请求 → B 真的拉下来 → B 用本机 KEK
// 真的解开」串起来。而这四段每一段单独绿、连起来红，在本项目里是常态
// （v0.38.4 的 nudge、v0.52.0 的 23503 都是这么漏过去的）。
//
// ── 为什么是 Go 集成测试 + `-tags e2e`，而不是 deploy/ 里再写一个脚本 ──
// 1. **断言要能编译期检查**。这个验收的价值一半在「密文逐字节相等」「篡改
//    一个字节必须解不开」这类断言上，用 Python/shell 写只能比字符串，改一个
//    字段名两边都不会红。用同一套 store / learn 类型写断言，字段搬家会编译失败。
// 2. **它必须能进 CI**。仓库已有 DANGEROUS_TEST_DATABASE_URL 的用法
//    （stored_sha256_pg_test.go），真库测试的入口是现成的；而 deploy/ 下
//    那批 python 脚本依赖两台真机的 SSH 与隧道，谁都跑不了第二遍。
// 3. 用 `//go:build e2e` 而不是默认跑：它要两套真 PG（迁移 46 个文件 ×2），
//    不该压在日常 `go test ./...` 上。一条命令的入口见
//    deploy/verify-learning-roundtrip.sh（它负责起容器、导环境变量、跑这个测试）。
//
// ── 哪些层是真的，哪些不是（必须写清，否则"验过了"会被误读） ──
// 真的：
//   · **两个独立的 PostgreSQL 库**（各跑一遍全部迁移），两个独立的 pgx 连接池；
//   · **两个独立的节点身份**（各自 ed25519 私钥，各自一份清单条目）；
//   · **真实 TCP + 真实 HTTP**（httptest.NewServer 监听 127.0.0.1 的真实端口）；
//   · **真实的 S2S 签名与验签**（federation.SignS2S / app.authenticateS2S，
//     含时间戳窗口与 nonce 重放表）；
//   · **真实的清单链路**（B 用 store.SaveManifest 落库，SyncNow 从库里读，
//     planPeers 从清单算目标，不是测试里硬塞一个 URL）；
//   · **真实的 fedsync 拉取循环**（Syncer.SyncNow → syncPeer → syncLearning）；
//   · **真实的加密**（learn.Store.Create 在生产写路径里 Seal，learn.Store.Get
//     在生产读路径里 Open）。
// 不是真的（**这是本次验收的边界，不要读成"生产已验证"**）：
//   · **两个节点跑在同一个进程里**。所以「进程崩溃 / 重启丢内存状态」
//     「两个二进制版本不一致」「信号量 / 文件句柄耗尽」这三类问题这一版验不到。
//     拆成两个进程需要真实 TLS 证书、真实服务端 env、真实管理员口令，
//     成本与收益不成比例；而同进程不影响本验收要证明的那件事 ——
//     **密文有没有原样过线、另一端能不能解开**。
//   · **没有 TLS**。http://127.0.0.1 被 federation.checkScheme 明确放行
//     （见 s2s.go 的 checkScheme），所以这条路径走的是明文 HTTP。
//     TLS 层（证书校验、握手失败）这一版没验。
//   · **没有 nginx**。生产上 S2S 要过反向代理，代理改写 body / 丢头
//     （尤其是 X-Fed-* 与 Content-Length）这类问题这一版验不到。
//
// ── 怎么跑 ──
//
//	deploy/verify-learning-roundtrip.sh          # 起容器 + 跑完 + 拆容器
//	DANGEROUS_E2E_PG_URL=postgres://... go test -tags e2e -run TestE2ELearning ./internal/httpapi/ -v
//
// 测试会**自己创建并删除**两个临时库（名字带随机后缀），因此
// DANGEROUS_E2E_PG_URL 指向的账号需要有 CREATE DATABASE 权限。
// 它绝不复用 DANGEROUS_TEST_DATABASE_URL —— 那个变量的语义是"在这些表上跑
// 只读断言"，拿它去 DROP DATABASE 是灾难。

import (
	"bytes"
	"context"
	"crypto/ed25519"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/fedsync"
	"github.com/qclaw/dangerous/internal/store"
)

// e2ePGEnv 是**管理库**的连接串（一般指向 postgres 库）。测试会从它派生两个临时库。
//
// 变量名与 DANGEROUS_TEST_DATABASE_URL 刻意不同：那个变量的约定是"就用这个库"，
// 而这里要 DROP/CREATE DATABASE。
const e2ePGEnv = "DANGEROUS_E2E_PG_URL"

// e2eKEKHex 是两端**共用**的消息 KEK（32 字节的十六进制）。
//
// 🔴 这是测试专用常量，不是生产密钥。它写死在源码里是安全的，因为它没有任何
// 生产环境会读到它 —— 但也正因为它写死，"KEK 相同"这件事在本测试里是
// **被安排的**，不是被发现的。生产上两端 KEK 是否相同是运维事实
// （见 internal/httpapi/federation_blob.go 文件头的实测记录），代码不保证。
// 所以 phase 4 专门把两端 KEK 弄成**不同**，验一遍那时候会发生什么。
const e2eKEKHex = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

// e2eWrongKEKHex 是 phase 4 用的「另一个节点的 KEK」：与 e2eKEKHex 只差最后一个字节。
//
// 只差一个字节是刻意的：它模拟的是「复制 server.env 时改了一个字符」
// 这类真实事故，而不是"两把毫无关系的密钥"。密钥长度与算法完全相同，
// 所以这条路径上**没有任何一层会因为格式不对而报错** —— 这正是它危险的地方。
const e2eWrongKEKHex = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1e"

// e2e 的节点号。0 号是生产 n0 用的，这里刻意不用 0：
// 「只有 0 号能当源节点」这种误解在本项目的 planPeers 里真实存在过（见那里的注释），
// 用 1 → 2 能顺带证明这条通道不依赖 0 号。
const (
	e2eNodeA int16 = 1
	e2eNodeB int16 = 2
)

// e2eLearningPath 是导出端点的路径。响应体里是**密文**。
const e2eLearningPath = "/api/v1/federation/learning"

// TestE2ELearningRoundTrip 是本次验收的入口。
//
// 四个阶段共用同一对库（省掉两轮 46 个迁移），顺序有依赖：
//
//	phase 1  正常往返：A 写 → B 拉 → B 解开且逐字节相等
//	phase 2  篡改一个密文字节：B 必须解不开（AEAD 认证失败），而不是解出错明文
//	phase 3  bot_id 闸：指向普通用户的条目在真实双库配置下必须仍被拒
//	phase 4  两端 KEK 不同：拉取**成功**、落库、但永远解不开，且没人报错
//
// phase 4 是「回答问题」而不是「修复」：团队要求先证明它会静默失败，
// 修不修是另一个决定。
func TestE2ELearningRoundTrip(t *testing.T) {
	h := e2eNewHarness(t)

	t.Run("phase1_正常往返", func(t *testing.T) { h.phaseRoundTrip(t) })
	t.Run("phase2_篡改一个字节", func(t *testing.T) { h.phaseTamper(t) })
	t.Run("phase3_bot_id闸仍然拦得住", func(t *testing.T) { h.phaseBotKindGate(t) })
	t.Run("phase4_两端KEK不同", func(t *testing.T) { h.phaseKEKMismatch(t) })
}

// ────────────────────────── 夹具 ──────────────────────────

// e2eHarness 是两个节点 + 两套库 + 一个真实 HTTP 源节点的全部现场。
type e2eHarness struct {
	// 库
	adminDSN string
	dbA, dbB string
	storeA   *store.Store
	storeB   *store.Store

	// 两端各有自己的密码器。phase 1-3 相同，phase 4 把 B 换成另一把。
	cipherA *crypto.MessageCipher
	cipherB *crypto.MessageCipher

	learnA *learn.Store
	learnB *learn.Store

	// 节点身份
	privA, privB ed25519.PrivateKey
	pubA, pubB   string

	// 源节点（n1）
	appA    *App
	serverA *httptest.Server

	// 清单端点：n1 的 URL 要等 httptest 监听之后才知道，
	// 而清单要被两个地方生成（A 的 manifestSource、B 落库的那一份），
	// 所以两处共用一个 endpoints 取同一个值。
	ep *e2eEndpoints

	// 源节点响应体的拦截器（篡改 / 取证都用它）。
	tamper *e2eTamper

	// fedsync 的日志。phase 3 要靠它断言「是哪一道闸拦下的」。
	logs *e2eLogSink

	// A 库里的两个账号 + 两条条目。
	botID   int64
	ownerID int64
	// knowledgeID 是 scope='bot' 的知识条目，memoryID 是 scope='user' 的记忆条目。
	knowledgeID int64
	memoryID    int64
	// 正文原文留在内存里，供逐字节比对。**绝不写进日志**。
	knowledgeBody string
	memoryBody    string
}

// e2eEndpoints 让「n1 的 URL」在两个生成清单的地方保持一致。
type e2eEndpoints struct {
	mu   sync.RWMutex
	apiA string
}

func (e *e2eEndpoints) setA(u string) {
	e.mu.Lock()
	e.apiA = u
	e.mu.Unlock()
}

func (e *e2eEndpoints) getA() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.apiA
}

// e2eLogSink 是并发安全的日志收集器（fedsync 从同步协程里写）。
type e2eLogSink struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *e2eLogSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *e2eLogSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// e2eTamper 是套在源节点路由外面的拦截器，做两件事：
//
//  1. **取证**：把 /federation/learning 的响应体原文留一份，供「线上是不是密文」
//     这条断言用（看 JSON 里有没有明文）。
//  2. **篡改**：把指定 id 那条条目的 body_cipher 首字节取反。
//
// 为什么在 HTTP 层篡改而不是直接改库：改库验的是"库里的坏数据会怎样"，
// 而这里要验的是"**过线的**坏字节会怎样"。后者才是联邦场景里真实的那种
// ——对端有 bug、被改过、或者中间有个坏代理。
//
// 实现上必须走 json.Unmarshal → 改 → Marshal，而不是在 base64 字符串里
// 换一个字符：换字符有大概率变成非法 base64，于是失败原因变成
// "json 解析错"而不是"AEAD 认证失败"，两者完全不是一回事。
type e2eTamper struct {
	mu       sync.Mutex
	targetID int64
	lastBody []byte
}

func (tp *e2eTamper) setTarget(id int64) {
	tp.mu.Lock()
	tp.targetID = id
	tp.lastBody = nil
	tp.mu.Unlock()
}

func (tp *e2eTamper) lastLearningBody() []byte {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	out := make([]byte, len(tp.lastBody))
	copy(out, tp.lastBody)
	return out
}

func (tp *e2eTamper) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != e2eLearningPath {
			next.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		body := append([]byte(nil), rec.Body.Bytes()...)

		tp.mu.Lock()
		target := tp.targetID
		if target > 0 {
			var page federation.LearningPage
			if err := json.Unmarshal(body, &page); err == nil {
				flipped := false
				for i := range page.Items {
					if page.Items[i].ID == target && len(page.Items[i].BodyCipher) > 0 {
						// 🔴 改的是**最后一个**字节，不是第一个。
						//
						// 密文的布局是 `版本号(1) | nonce(12) | GCM 密文+标签`
						// （见 crypto/message.go 的 Seal）。改第一个字节等于把
						// 版本号改成 0，Open 会在**选密钥**那一步就失败
						// （ErrMessageKeyVersion），根本走不到认证 —— 那样验到的
						// 是"格式检查生效了"，不是"内容被改过会被发现"。
						// 最后一个字节一定落在 GCM 标签里，那才是本阶段要的。
						page.Items[i].BodyCipher[len(page.Items[i].BodyCipher)-1] ^= 0xff
						flipped = true
					}
				}
				if flipped {
					if nb, merr := json.Marshal(page); merr == nil {
						body = nb
					}
				}
			}
		}
		tp.lastBody = append([]byte(nil), body...)
		tp.mu.Unlock()

		for k, vs := range rec.Header() {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		// 篡改后长度会变（base64 分组边界），留着原来的 Content-Length
		// 会让客户端读到一个截断的 body。
		w.Header().Del("Content-Length")
		w.WriteHeader(rec.Code)
		_, _ = w.Write(body)
	})
}

// e2eNewHarness 建两套真库、两套节点身份、一个真实的源节点。
//
// 任何一步失败都是 t.Fatalf —— 这是验收入口，不许静默降级成"跳过"。
// 唯一的例外是没配 DANGEROUS_E2E_PG_URL：那时 t.Skip 并说明怎么配，
// 与 stored_sha256_pg_test.go 的约定一致。
func e2eNewHarness(t *testing.T) *e2eHarness {
	t.Helper()

	adminDSN := strings.TrimSpace(os.Getenv(e2ePGEnv))
	if adminDSN == "" {
		t.Skipf("未设置 %s；用 deploy/verify-learning-roundtrip.sh 一条命令跑，"+
			"它负责起 PG 容器并导出这个变量", e2ePGEnv)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)

	suffix, err := e2eRandomSuffix()
	if err != nil {
		t.Fatalf("生成库名后缀: %v", err)
	}
	dbA := "dangerous_e2e_" + suffix + "_a"
	dbB := "dangerous_e2e_" + suffix + "_b"

	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("连管理库失败（%s）: %v", e2ePGEnv, err)
	}
	// 用 defer 而不是 t.Cleanup：t.Fatalf 走的是 runtime.Goexit，defer 会执行，
	// 所以中途失败也不会漏掉 Close（而下面那段注册到 t.Cleanup 的删库逻辑
	// 故意用**新连接**，不受这里影响）。
	defer func() { _ = admin.Close(context.Background()) }()

	// 🔴 先注册清理，再建库：t.Cleanup 是 LIFO，所以它会**最后**执行，
	// 保证那时连接池已经关干净了。
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		c, cerr := pgx.Connect(cctx, adminDSN)
		if cerr != nil {
			t.Logf("清理：连管理库失败，临时库 %s / %s 留着了：%v", dbA, dbB, cerr)
			return
		}
		defer func() { _ = c.Close(context.Background()) }()
		for _, db := range []string{dbA, dbB} {
			if derr := e2eDropDB(cctx, c, db); derr != nil {
				t.Logf("清理：删库 %s 失败（可以手动 DROP）：%v", db, derr)
			}
		}
	})

	for _, db := range []string{dbA, dbB} {
		if err := e2eCreateDB(ctx, admin, db); err != nil {
			t.Fatalf("建库 %s 失败: %v", db, err)
		}
	}

	h := &e2eHarness{
		adminDSN: adminDSN,
		dbA:      dbA,
		dbB:      dbB,
		ep:       &e2eEndpoints{},
		tamper:   &e2eTamper{},
		logs:     &e2eLogSink{},
	}

	// ── 两端各自的库 ──
	dsnA := e2eDSNForDB(t, adminDSN, dbA)
	dsnB := e2eDSNForDB(t, adminDSN, dbB)

	cfgA := config.Config{
		NodeID:    e2eNodeA,
		NodeName:  "e2e-n1",
		Realm:     "main",
		RealmMode: "owner",
		DBDSN:     dsnA,
		// DBTimeout 必须显式给：store 的每个方法都包一层 context.WithTimeout，
		// 零值会让语句**立刻**超时（看起来像"库坏了"）。
		DBTimeout:  15 * time.Second,
		DBMaxConns: 8,
		DBMinConns: 1,
	}
	cfgB := cfgA
	cfgB.NodeID = e2eNodeB
	cfgB.NodeName = "e2e-n2"
	cfgB.DBDSN = dsnB
	cfgB.FedSyncInterval = 60 * time.Second
	cfgB.APIBase = "https://n2.e2e.invalid"

	// 迁移 46 个文件 ×2。这一步慢（几秒到几十秒），是"真库"的代价。
	for _, node := range []struct {
		cfg  config.Config
		name string
	}{
		{cfgA, "n1"},
		{cfgB, "n2"},
	} {
		st, oerr := store.Open(ctx, node.cfg)
		if oerr != nil {
			t.Fatalf("%s 打开库失败: %v", node.name, oerr)
		}
		if st == nil {
			t.Fatalf("%s 的 store 是 nil（DBDSN 没生效？）", node.name)
		}
		if _, merr := st.Migrate(ctx); merr != nil {
			t.Fatalf("%s 跑迁移失败: %v", node.name, merr)
		}
		// 抬全局 ID 水位。**没有这一步，两边账号 id 都是 1、2、3**，
		// 于是 phase 1 会栽在 store 的号段闸上（bot_id 不在 n1 的号段内）——
		// 而那条闸是对的，错的是夹具。生产上这一步在 main.go 的启动序列里，
		// 漏掉它的症状是「本机账号永远进不了联邦」。
		if gerr := st.EnsureGlobalIDBase(ctx, node.cfg.NodeID); gerr != nil {
			t.Fatalf("%s 抬全局 ID 水位失败: %v", node.name, gerr)
		}
		if node.name == "n1" {
			h.storeA = st
		} else {
			h.storeB = st
		}
		t.Cleanup(st.Close)
	}

	// ── 两端的密码器（phase 1-3 相同）──
	h.cipherA = e2eMustCipher(t, e2eKEKHex)
	h.cipherB = e2eMustCipher(t, e2eKEKHex)

	h.learnA = learn.NewStore(h.storeA.DB(), h.cipherA, e2eNodeA)
	h.learnB = learn.NewStore(h.storeB.DB(), h.cipherB, e2eNodeB)

	// ── 两端的节点身份 ──
	if h.privA, err = federation.LoadOrCreateNodeKey(filepath.Join(t.TempDir(), "n1.key")); err != nil {
		t.Fatalf("生成 n1 节点密钥: %v", err)
	}
	if h.privB, err = federation.LoadOrCreateNodeKey(filepath.Join(t.TempDir(), "n2.key")); err != nil {
		t.Fatalf("生成 n2 节点密钥: %v", err)
	}
	h.pubA = federation.PublicKeyBase64(h.privA)
	h.pubB = federation.PublicKeyBase64(h.privB)

	// ── n1 的 HTTP 服务（真实端口）──
	h.appA = &App{
		Version:   "e2e",
		Store:     h.storeA,
		Config:    cfgA,
		NodePriv:  h.privA,
		MsgCipher: h.cipherA,
		// Learn 不参与导出（/federation/learning 直接读 Store），但装配上更接近生产。
		Learn:       h.learnA,
		FedVerifier: federation.NewVerifier(),
	}
	h.appA.manifestSource = func(context.Context) (federation.Manifest, error) {
		return h.buildManifest()
	}
	h.serverA = httptest.NewServer(h.tamper.wrap(NewRouter(h.appA)))
	t.Cleanup(h.serverA.Close)
	h.ep.setA(h.serverA.URL)

	// ── n1 的数据：一台机器人 + 它的主人 + 两条条目 ──
	h.seedNodeA(ctx, t)

	// ── n2 采纳清单（这不是测试特权：生产上清单就是这样落库的）──
	m, err := h.buildManifest()
	if err != nil {
		t.Fatalf("生成清单: %v", err)
	}
	if err := h.storeB.SaveManifest(ctx, m, ""); err != nil {
		t.Fatalf("n2 落清单失败: %v", err)
	}

	return h
}

// buildManifest 造一份「n1 + n2」的清单并由 n1 签名。
//
// 两个节点各自的公钥、各自的 api —— 与一份真的两节点清单结构相同。
// n2 的 api 是一个不可能解析的域名：B 从不给自己发请求，而万一哪天
// planPeers 的「跳过自己」坏了，测试会因为连不上而立刻红，而不是静默通过。
func (h *e2eHarness) buildManifest() (federation.Manifest, error) {
	apiA := h.ep.getA()
	if apiA == "" {
		return federation.Manifest{}, errors.New("n1 的 URL 还没就绪（httptest 没起来？）")
	}
	m := federation.SelfManifest(e2eNodeA, "e2e-n1", apiA, h.pubA, "main", "owner", 50, true)
	m.Rev = 2
	m.IssuedBy = federation.NodeIDString(e2eNodeA)
	m.IssuedAt = time.Now().UTC().Truncate(time.Second)
	m.Nodes = append(m.Nodes, federation.NodeEntry{
		ID:        federation.NodeIDString(e2eNodeB),
		Name:      "e2e-n2",
		API:       "https://n2.e2e.invalid",
		PubKey:    h.pubB,
		Realm:     "main",
		RealmMode: "owner",
		Roles:     []string{"relay"},
		Weight:    50,
		AcceptNew: true,
	})
	federation.SignWith(&m, e2eNodeA, h.privA)
	return m, nil
}

// seedNodeA 在 n1 上建一个真人 + 一台机器人，并用**生产写路径**
// （learn.Store.Create，内部自己 Seal）写两条条目。
func (h *e2eHarness) seedNodeA(ctx context.Context, t *testing.T) {
	t.Helper()

	// 密码哈希只要形如 argon2id 就会被 fedsync 的 validateRemote 放行；
	// 这里不需要它能校验通过（没有登录步骤），但形状必须对，
	// 否则这条账号在 n2 上会被拒收，phase 1 就会以"父行缺失"卡住 ——
	// 那时的报错长得像"知识没同步"，其实是"账号没同步"。
	const fakeArgon2 = "$argon2id$v=19$m=65536,t=3,p=4$c2FsdHNhbHQ$aGFzaGhhc2hoYXNo"

	bot, err := h.storeA.CreateAccount(ctx, store.CreateAccountParams{
		Username:     "e2e_bot",
		UsernameNorm: "e2e_bot",
		PasswordHash: fakeArgon2,
		Nickname:     "验收机器人",
		Status:       "active",
		Role:         "user",
		AccountKind:  "bot",
		HomeNode:     e2eNodeA,
		HomeRealm:    "main",
	})
	if err != nil {
		t.Fatalf("建机器人账号失败: %v", err)
	}
	h.botID = bot.ID

	owner, err := h.storeA.CreateAccount(ctx, store.CreateAccountParams{
		Username:     "e2e_owner",
		UsernameNorm: "e2e_owner",
		PasswordHash: fakeArgon2,
		Nickname:     "验收用户",
		Status:       "active",
		Role:         "user",
		AccountKind:  "human",
		HomeNode:     e2eNodeA,
		HomeRealm:    "main",
	})
	if err != nil {
		t.Fatalf("建主人账号失败: %v", err)
	}
	h.ownerID = owner.ID

	// 正文刻意**逐字节可辨认**：含中文、换行、以及一段 base64 里不会出现的组合。
	// 断言用 bytes.Equal 比原文，所以它能抓到"解密出来但被 trim / 被截断"这类
	// 只在长度上看起来正常的错。
	h.knowledgeBody = "营业时间：周一至周五 09:00-18:00。\n周末不营业，急事请拨打 400-000-0000。\n#e2e-knowledge"
	h.memoryBody = "他叫小林，在成都工作，养了一只叫豆豆的猫。\n他不太喜欢被称呼全名。\n#e2e-memory"

	id, deduped, err := h.learnA.Create(ctx, learn.Item{
		BotID:      h.botID,
		Scope:      learn.ScopeBot,
		Kind:       learn.KindKnowledge,
		Title:      "营业时间",
		Body:       h.knowledgeBody,
		Source:     learn.SourceAdmin,
		Confidence: 0.9,
		State:      learn.StateActive,
	})
	if err != nil {
		t.Fatalf("写知识条目失败: %v", err)
	}
	if deduped {
		t.Fatalf("知识条目被判成重复（库里本来就有同正文的行？这是新建的库）")
	}
	h.knowledgeID = id

	ownerRef := h.ownerID
	id, deduped, err = h.learnA.Create(ctx, learn.Item{
		BotID:       h.botID,
		Scope:       learn.ScopeUser,
		OwnerUserID: &ownerRef,
		Kind:        learn.KindFact,
		Title:       "关于小林",
		Body:        h.memoryBody,
		Source:      learn.SourceExtract,
		Confidence:  0.75,
		State:       learn.StateActive,
	})
	if err != nil {
		t.Fatalf("写记忆条目失败: %v", err)
	}
	if deduped {
		t.Fatalf("记忆条目被判成重复")
	}
	h.memoryID = id
}

// newSyncer 造一个「从 n2 出发」的同步器。
//
// cipher 是要注入给它的密码器。phase 1-3 传 B 的那把真 KEK；phase 4 传错的。
func (h *e2eHarness) newSyncer(cipher *crypto.MessageCipher) *fedsync.Syncer {
	return fedsync.New(fedsync.Options{
		Store:  h.storeB,
		Config: e2eCfgB(h),
		Priv:   h.privB,
		Logger: newE2ELogger(h.logs),
		// Cipher 是"打开本机密文后投给对端"，Sealer 是"把对端送来的明文用本机
		// KEK 加密落库"。学习条目这条通道**两者都不用**（它搬的是密文），
		// 但目录 / 文章 / 朋友圈那几段要用，缺了会让整轮报错、掩盖 learning 的结果。
		Cipher: cipher,
		Sealer: cipher,
	})
}

// ────────────────────────── phase 1 ──────────────────────────

// phaseRoundTrip 是本次验收的核心：**密文原样过线，对端能逐字节解开**。
func (h *e2eHarness) phaseRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	h.tamper.setTarget(0) // 关掉篡改
	res := h.newSyncer(h.cipherB).SyncNow(ctx)

	if len(res) != 1 {
		t.Fatalf("本轮同步了 %d 个对端，期望 1 个：%+v", len(res), res)
	}
	r := res[0]
	if r.LearningError != "" {
		t.Fatalf("学习条目同步报错（learning_error）：%s —— 这时下面的断言都会假绿", r.LearningError)
	}
	// ⚠️ 这个数字会随夹具变化（现在是 1 知识 + 1 记忆）。写成字面量而不是
	// ">=1"，是为了让"夹具多了一条却没被同步"也红 —— 但它的含义是
	// "本轮写入 2 条"，改夹具时要一起改。用常量避免两处不同步。
	const wantApplied = 2
	if r.Learning != wantApplied {
		t.Fatalf("本轮写入的学习条目 = %d，期望 %d（一行日志摘要：%s）",
			r.Learning, wantApplied, h.logs.String())
	}

	// ① 线上传的是**密文**，不是明文。
	//
	// 这条断言对照的是朋友圈那条通道（它搬的是解密后的 Text）。学习条目
	// 之所以能搬密文，是因为 LearnAAD 只绑 learn:<bot_id>:<item_id>:<field>、
	// 不含节点号 —— 这条理由必须被验一次，否则"搬密文"就只是一句注释。
	//
	// ⚠️ 它比看上去弱得多，边界按 QA 的实测写清楚（她做了一张四格表）：
	//
	//     场景                                  Contains(正文明文)
	//     []byte → base64                       false
	//     string + 正文**含换行**                false   ← JSON 把换行编成字面 \n
	//     string + 正文含 < & >                  false   ← 默认转义成 \u003c
	//     string + 无换行 + 无 HTML 特殊字符       true    ← 只有这一格命中
	//
	// 而**本夹具那条正文正好属于「含换行」那一类**（h.knowledgeBody 里是真换行），
	// 也就是无论字段类型是 []byte 还是 string，这两条 Contains 都不会响。
	// 上一版注释写「改成 string 就会咬住」，那是错的 —— 只对上面第四格成立。
	//
	// 所以它现在真正值钱的只有两件事，两件都留着：
	//   1. 有人**新增一个明文 body_text 字段**并把它塞进线上格式时，这里会红；
	//   2. 下面 `"body_cipher"` 那行键存在性检查 —— 线路格式改名 / 漏字段会红。
	// 真正咬住「落库与过线的是密文」的是 ② 那条按字节比的断言 —— 变异实验证实过：
	// 把 learn.Store.Create 改成「正文原样当密文落库」，红的是 ②（:683），① 全程不响。
	raw := h.tamper.lastLearningBody()
	if len(raw) == 0 {
		t.Fatal("没抓到 /federation/learning 的响应体，①号断言失效")
	}
	if bytes.Contains(raw, []byte(h.knowledgeBody)) {
		t.Fatal("🔴 响应体里出现了知识正文的明文：这条通道把明文送出了节点")
	}
	if bytes.Contains(raw, []byte(h.memoryBody)) {
		t.Fatal("🔴 响应体里出现了记忆正文的明文")
	}
	if !bytes.Contains(raw, []byte(`"body_cipher"`)) {
		t.Fatalf("响应体里没有 body_cipher 键（线路格式变了？）：%s", e2eClip(raw))
	}

	// ② 密文逐字节相同：两端存的是**同一段字节**，不是"各自加密一次"。
	//
	// 这条比"能解开"更强。重新加密也能解开，但那样一来 A 侧的密文和 B 侧的
	// 密文就不同了，一旦将来有人按密文做去重 / 校验，两边会永远对不上。
	ctA := h.ciphertextOf(t, h.dbA, h.knowledgeID)
	ctB := h.ciphertextOf(t, h.dbB, h.knowledgeID)
	if !bytes.Equal(ctA, ctB) {
		t.Fatalf("知识条目的 body_cipher 两端不同：A=%d 字节，B=%d 字节。\n"+
			"A=%x\nB=%x", len(ctA), len(ctB), e2eClipBytes(ctA), e2eClipBytes(ctB))
	}
	if bytes.Contains(ctB, []byte(h.knowledgeBody)) {
		t.Fatal("🔴 库里的 body_cipher 里竟然是明文")
	}

	// ③ B 用**生产读路径**（learn.Store.Get）解开，正文逐字节相等。
	//
	// 不用 cipher.Open 手搓：那样验的是"AEAD 能开"，而这里要验的是
	// "B 的机器人真的能读到这条知识"。Get 里还有 bot_id 隔离与 state 过滤。
	got, err := h.learnB.Get(ctx, h.botID, h.knowledgeID)
	if err != nil {
		t.Fatalf("B 解不开知识条目 %d: %v", h.knowledgeID, err)
	}
	if !bytes.Equal([]byte(got.Body), []byte(h.knowledgeBody)) {
		t.Fatalf("B 解出来的正文与 A 写入的不一致：\nwant=%q\ngot =%q", h.knowledgeBody, got.Body)
	}
	if got.Title != "营业时间" {
		t.Fatalf("B 解出来的标题 = %q，期望「营业时间」", got.Title)
	}
	// 归属与元数据也必须原样：它们是做权限与检索判据的输入。
	if got.HomeNode != e2eNodeA {
		t.Fatalf("B 上这条的 home_node = %d，期望 %d（改判归属会导致 A 再也导不出它）",
			got.HomeNode, e2eNodeA)
	}
	if got.Scope != learn.ScopeBot || got.Kind != learn.KindKnowledge {
		t.Fatalf("scope/kind 走样：%q/%q", got.Scope, got.Kind)
	}

	// ④ 记忆（scope='user'）同样往返，且 owner 没丢。
	//
	// owner 丢了不会让 Get 失败（它是元数据），但会让这条记忆在 B 上变成
	// "某个人的记忆" —— 谁？没人知道。所以必须单独断言。
	mem, err := h.learnB.Get(ctx, h.botID, h.memoryID)
	if err != nil {
		t.Fatalf("B 解不开记忆条目 %d: %v", h.memoryID, err)
	}
	if !bytes.Equal([]byte(mem.Body), []byte(h.memoryBody)) {
		t.Fatalf("B 解出来的记忆与 A 写入的不一致：\nwant=%q\ngot =%q", h.memoryBody, mem.Body)
	}
	if mem.OwnerUserID == nil || *mem.OwnerUserID != h.ownerID {
		t.Fatalf("记忆条目的 owner 走样：%v，期望 %d", mem.OwnerUserID, h.ownerID)
	}

	// ⑤ 父行（账号）是走目录通道过来的，不是夹具塞进去的。
	//
	// 这条断言的意义：如果哪天有人把"学习条目必须在账号之后同步"的顺序改坏，
	// phase 1 现在会以 parent_missing 卡住游标（不报错、只是不再前进），
	// 而这条断言会先红在一个更说得清的位置。
	var botKind string
	var botHome int16
	if err := h.queryRow(ctx, h.dbB,
		`SELECT account_kind, home_node FROM accounts WHERE id = $1`, h.botID,
	).Scan(&botKind, &botHome); err != nil {
		t.Fatalf("B 上查不到机器人账号 %d（目录同步没到？）: %v", h.botID, err)
	}
	if botKind != "bot" || botHome != e2eNodeA {
		t.Fatalf("B 上机器人账号是 kind=%q home=%d，期望 bot/%d", botKind, botHome, e2eNodeA)
	}
}

// ────────────────────────── phase 2 ──────────────────────────

// phaseTamper 篡改一个密文字节，验「坏字节不会变成坏明文」。
//
// 这一版的传输层**不校验响应体**（S2S 签名只签请求：method+path+query+body，
// 响应和响应头都不在签名串里，见 federation/s2s.go）。所以一个被改过的
// 响应不会被传输层拦下 —— 它会被原样落库。那么"数据完整性"这件事
// 最后落在谁身上？落在 AEAD 的认证标签上。本阶段就是钉住这一点：
// **改一个字节，解密必须失败，而不是解出一段乱码。**
func (h *e2eHarness) phaseTamper(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// 新建一条，避免和 phase 1 已同步的那两条纠缠（游标已越过它们）。
	tamperedID, _, err := h.learnA.Create(ctx, learn.Item{
		BotID:      h.botID,
		Scope:      learn.ScopeBot,
		Kind:       learn.KindKnowledge,
		Title:      "会被篡改的那条",
		Body:       "这条会在过线的路上被改掉一个字节，B 必须解不开而不是解出错字。",
		Source:     learn.SourceAdmin,
		Confidence: 0.5,
		State:      learn.StateActive,
	})
	if err != nil {
		t.Fatalf("写待篡改条目失败: %v", err)
	}

	h.tamper.setTarget(tamperedID)
	res := h.newSyncer(h.cipherB).SyncNow(ctx)
	r := e2eOnlyPeer(t, res)

	// 🔴 拉取本身**会成功**，而且这是对的：拉取端没有任何办法知道
	// 这段字节是不是原样（响应不签名）。断言它成功，是为了让"完整性靠 AEAD"
	// 这个结论有依据 —— 如果这里失败，说明有别的机制在拦，那结论就得改写。
	if r.LearningError != "" {
		t.Fatalf("被篡改的一页在拉取阶段就报错了（learning_error=%s）——"+
			"这与「响应不签名、篡改只能在解密时暴露」的判断不符，需要重新核实", r.LearningError)
	}
	if r.Learning != 1 {
		t.Fatalf("本轮写入 %d 条，期望 1 条（被篡改的那条）", r.Learning)
	}

	// ① 落库的确实是**被改过**的那段字节：与 A 侧相比恰好差一个字节。
	ctA := h.ciphertextOf(t, h.dbA, tamperedID)
	ctB := h.ciphertextOf(t, h.dbB, tamperedID)
	if len(ctA) != len(ctB) {
		t.Fatalf("篡改后长度变了：A=%d，B=%d（夹具篡改方式有问题）", len(ctA), len(ctB))
	}
	diff := 0
	for i := range ctA {
		if ctA[i] != ctB[i] {
			diff++
		}
	}
	if diff != 1 {
		t.Fatalf("B 侧密文与 A 侧差 %d 个字节，期望恰好 1 个", diff)
	}
	last := len(ctA) - 1
	if ctB[last] != ctA[last]^0xff {
		t.Fatalf("差异不在末字节上（夹具或篡改实现变了）：A=%02x B=%02x", ctA[last], ctB[last])
	}

	// ② B 解不开，而且错在**解密认证**，不是"这条不存在"、也不是"密钥版本不认识"。
	//
	// 区分这三种是有意义的：ErrNotFound 会让人去查 bot_id / 归档状态；
	// ErrMessageKeyVersion 会让人去查 KEK 轮换历史；只有 ErrMessageAuth
	// 指向"密文被动过"。断言用 errors.Is 而不是字符串匹配，是因为
	// 那两类错误都是包出来的，字符串在不同版本里会变。
	_, gerr := h.learnB.Get(ctx, h.botID, tamperedID)
	if gerr == nil {
		t.Fatal("🔴 被篡改一个字节的密文竟然解开了 —— AEAD 认证没生效？")
	}
	if errors.Is(gerr, learn.ErrNotFound) {
		t.Fatalf("B 报的是「条目不存在」，但这条其实落了库（错的归因方向）：%v", gerr)
	}
	if !errors.Is(gerr, crypto.ErrMessageAuth) {
		t.Fatalf("B 的错误不是「认证失败」（期望 errors.Is(err, crypto.ErrMessageAuth)）：%v", gerr)
	}
	if !strings.Contains(gerr.Error(), "open learning body") {
		t.Fatalf("失败发生在别处（期望解正文时失败）：%v", gerr)
	}

	// ③ 篡改只影响那一条：phase 1 的两条仍然解得开。
	// （"一个坏字节毒死整个知识库"是另一个等级的故障，值得单独钉住。）
	if _, err := h.learnB.Get(ctx, h.botID, h.knowledgeID); err != nil {
		t.Fatalf("篡改一条把别的条目也弄坏了（%d）: %v", h.knowledgeID, err)
	}

	// ④ v0.56.0（P0-1）：这一条虽然「同步成功」，但必须被**报成解不开**。
	//
	// 篡改落在密文末字节 → GCM 认证失败 → reason=auth。断言两件事：
	//   a) PeerResult.LearningUndecryptable 涨了 —— 这是外部唯一能读到的信号
	//      （/federation/status 的 peers[].learning_undecryptable）；
	//   b) 日志里恰好一行可归因的 Warn，且**id 对得上**（不是别的条目）。
	//
	// 少任何一条，这条链路上的「同步成功」就与「真的能用」重新变成一回事 ——
	// 而 A-3 的结论正是这两者在 KEK 分叉 / 字节被改时**不是**一回事。
	if r.LearningUndecryptable != 1 {
		t.Fatalf("被篡改的条目没有被报成「解不开」（LearningUndecryptable=%d）—— "+
			"那它与正常落库在外部看起来一模一样", r.LearningUndecryptable)
	}
	if lines := e2eUndecryptWarnLines(h.logs.String(), tamperedID); len(lines) != 1 {
		t.Fatalf("期望恰好 1 行指向条目 %d 的「解不开」告警，实际 %d 行（日志：%s）",
			tamperedID, len(lines), h.logs.String())
	} else if !strings.Contains(lines[0], "reason=auth") {
		t.Fatalf("归因不是 auth（末字节被改应当是认证失败）：%s", lines[0])
	}

	h.tamper.setTarget(0)
}

// ────────────────────────── phase 3 ──────────────────────────

// phaseBotKindGate 验「bot_id 指向一个普通用户」在**真实双库配置**下仍然被拒。
//
// 为什么专门挑这道闸：它是三道里最容易在真库上"看起来没事"的一道。
// 号段闸（bot_segment）是纯比较、不碰库；归属闸（bot_home）查一行；
// 而类别闸（bot_kind）要求 accounts 那行**真的**是机器人 —— 只要目录通道
// 把 kind 搬丢了，这道闸就会静默失效，而症状是「某台机器人的知识跑到了
// 普通用户名下」，读路径永远不会召回它，所以谁都不会发现。
//
// 夹具能把这条做出来，是因为**源节点自己就能写一条挂错父行的条目**：
// learn.Store.Create 只校验 bot_id 存在（外键），不校验它是机器人。
// 也就是说这不是"伪造一个不可能的状态"，而是"源节点被改坏 / 有 bug 时的
// 真实产物"——联邦必须扛得住对端这样。
func (h *e2eHarness) phaseBotKindGate(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// bot_id = 主人账号（kind='human'，同属 n1 号段，home_node 也对）。
	// 三道号段/归属判据全部放行 —— 只有类别闸能拦。
	taintedID, _, err := h.learnA.Create(ctx, learn.Item{
		BotID:      h.ownerID,
		Scope:      learn.ScopeBot,
		Kind:       learn.KindKnowledge,
		Title:      "挂错父行的知识",
		Body:       "这条的 bot_id 指向一个普通用户，B 必须拒收。",
		Source:     learn.SourceAdmin,
		Confidence: 0.5,
		State:      learn.StateActive,
	})
	if err != nil {
		t.Fatalf("写挂错父行的条目失败（外键拦住了？那夹具就得换一种做法）: %v", err)
	}

	before := len(h.logs.String())
	res := h.newSyncer(h.cipherB).SyncNow(ctx)
	r := e2eOnlyPeer(t, res)
	if r.LearningError != "" {
		t.Fatalf("本轮 learning 报错：%s", r.LearningError)
	}
	if r.Learning != 0 {
		t.Fatalf("挂错父行的条目被写进去了（learning=%d）—— 类别闸失效", r.Learning)
	}

	// ① B 库里没有这一条。
	var n int
	if err := h.queryRow(ctx, h.dbB,
		`SELECT count(*) FROM bot_learning_items WHERE id = $1`, taintedID).Scan(&n); err != nil {
		t.Fatalf("查 B 库失败: %v", err)
	}
	if n != 0 {
		t.Fatalf("🔴 B 库里出现了挂错父行的条目 %d：机器人知识跑到了普通用户名下", taintedID)
	}

	// ② 拦下它的是**类别闸**，不是别的哪一道。
	//
	// 这一条必须靠日志：UpsertRemoteLearningItem 返回的 reason 只进日志
	// （PeerResult 上只有计数）。六道闸的 outcome 全是 LearningSkippedForeign，
	// 日志里不写 reason 的话这六种情况长得一模一样 —— 所以这里连 reason 一起钉住。
	line := e2eFindLearningRejectLine(t, h.logs.String()[before:], taintedID)
	if !strings.Contains(line, "reason=bot_kind") {
		t.Fatalf("拒绝原因不是 bot_kind。实际日志行：%s", strings.TrimSpace(line))
	}

	// ③ 这条被拒**没有卡住通道**：游标正常推进（终态拒绝 vs 可重试的挂起）。
	//
	// 这是 v0.53.0 最贵的一条设计：类别闸判 Foreign（推进游标），
	// 判成 ParentMissing 就会 holdback，而那条条目永远等不到父行 ——
	// 整台机器人的知识库会被一条脏数据焊死。
	cursor := h.learningCursor(t)
	var taintedSeq int64
	if err := h.queryRow(ctx, h.dbA,
		`SELECT fed_seq FROM bot_learning_items WHERE id = $1`, taintedID).Scan(&taintedSeq); err != nil {
		t.Fatalf("查 A 库 fed_seq 失败: %v", err)
	}
	if cursor < taintedSeq {
		t.Fatalf("游标 %d 卡在被拒条目 %d 的 fed_seq %d 之前 —— 这条脏数据把通道焊死了",
			cursor, taintedID, taintedSeq)
	}

	// ④ 通道还是通的：下一条正常条目仍然同步得过去。
	// （只有 ③ 的话，"游标推进了但其实整轮崩了"也能通过。）
	okID, _, err := h.learnA.Create(ctx, learn.Item{
		BotID:      h.botID,
		Scope:      learn.ScopeBot,
		Kind:       learn.KindKnowledge,
		Title:      "脏数据之后的那条",
		Body:       "这条必须还能同步过去，否则说明一条脏数据把整条通道堵住了。",
		Source:     learn.SourceAdmin,
		Confidence: 0.5,
		State:      learn.StateActive,
	})
	if err != nil {
		t.Fatalf("写后续条目失败: %v", err)
	}
	res = h.newSyncer(h.cipherB).SyncNow(ctx)
	r = e2eOnlyPeer(t, res)
	if r.LearningError != "" || r.Learning != 1 {
		t.Fatalf("脏数据之后的正常条目没同步过去（learning=%d err=%s）",
			r.Learning, r.LearningError)
	}
	if _, err := h.learnB.Get(ctx, h.botID, okID); err != nil {
		t.Fatalf("后续条目落库了但解不开: %v", err)
	}
}

// ────────────────────────── phase 4 ──────────────────────────

// phaseKEKMismatch 回答团队预先提的那个问题：
//
//	如果两端 KEK 真的不同，这条路径会不会变成「拉得下来、解不开、没人知道」？
//
// 代码读下来答案是"会"，而且比"没人知道"更糟一点：**拉取会明确报成功**，
// 数据库里有那一行，管理端列表里也能看到（标题为空），只有真正要用的那一刻
// （PickCandidates / Get）才会失败 —— 而那两个失败点都不上报。
//
// 行号按 QA 逐条核过的写（基线 learning_roundtrip_e2e_test.go = d90ed76f；
// 这些行号要进 CHANGELOG，错一个就是又一条错论据）：
//
//	PickCandidates  bot/learn/store.go:587 函数、:623 openField、
//	                :624–627 `continue`（无日志、无计数）、:630 标题解不开就留空
//	List            bot/learn/store.go:390 函数、:453 解不开就写空串
//	Get             bot/learn/store.go:483 函数、:503 标题 / :507 正文，
//	                derr != nil 时**直接 return err**（三个读点里只有它报）
//	落库侧（接收端） store/bot_learning_fed.go:492 `pool.Exec`，不试解
//	校验侧（拉取端） fedsync/learning.go:246 validateRemoteLearningItem、
//	                :300 只查 len(BodyCipher) == 0
//
// 🔴 这条链上**唯一完全无痕迹**的失败形态就是「静默少一条」，全流程复盘：
//
//	learn/store.go:624–627 不记日志地少一条
//	  → 若候选因此变空，learn/budget.go:95–98 的 len(items) == 0 直接 return ""
//	    （**整个知识段不产出**，连一句"我没知识"都没有）
//	  → bot/service.go:1007 拿到的是 err=nil
//	  → 走 :1015 正常 BuildSegment，没有降级、没有提示
//
// 对比：PickCandidates **真报错**时 bot/service.go:1011 至少还有一行
// `Warn("bot learning pick failed")`。也就是说"坏得有声音"和"坏得没声音"
// 之间，唯一的分界就是 store.go:624 那个 continue —— 它把错误吞成了"没这条"。
// 最坏形态：运营方特意教过的那条被稳定跳过，机器人照常给出相反的回答。
//
// 本阶段把这个判断**变成实测**，因为"读代码得出的结论"在这个项目里已经错过
// 不止一次（v0.49.1 的 error_class=unknown 就是靠读码推出来的错误结论）。
//
// 🔴 这里**不修**。它是一条需要决策的发现：要么给学习条目加"解密自检 +
// 上报"，要么规定 KEK 必须全网一致并有机制保证。两条都不该顺手做。
//
// ── v0.56.0（P0-1）之后 ──
// 上面 ①–⑤ 描述的是**当时**（v0.55.0）的行为，它们仍然是这条路径的事实
// （落库照旧、Get 照旧报错、List 照旧不报、PickCandidates 照旧跳过那一条）。
// 新增的是第 ⑥ 条：同步端现在会**试解一次正文**，把「解不开」计数并归因
// 告警（见 fedsync/learning_undecrypt.go）。所以本阶段从「证明它无声」
// 变成「证明它有声音、只响一次、且不改变写入语义」。
// 🔴 仍然**不修**密钥策略本身：P0-1 只做可见性。「自检出来之后怎么处置」
// 与「KEK 必须全网一致」这两个选择还没做，本阶段只是让它们不可回避。
func (h *e2eHarness) phaseKEKMismatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	mismatchID, _, err := h.learnA.Create(ctx, learn.Item{
		BotID:      h.botID,
		Scope:      learn.ScopeBot,
		Kind:       learn.KindKnowledge,
		Title:      "两端 KEK 不同时的那条",
		Body:       "这条在 B 上永远解不开，但同步会报成功。",
		Source:     learn.SourceAdmin,
		Confidence: 0.5,
		State:      learn.StateActive,
	})
	if err != nil {
		t.Fatalf("写条目失败: %v", err)
	}

	// B 换成另一把 KEK（只差一个字节）。
	wrongCipher := e2eMustCipher(t, e2eWrongKEKHex)
	h.learnB = learn.NewStore(h.storeB.DB(), wrongCipher, e2eNodeB)

	res := h.newSyncer(wrongCipher).SyncNow(ctx)
	r := e2eOnlyPeer(t, res)

	// ① 同步"成功"：没有 error，还数了一条写入。
	if r.LearningError != "" {
		t.Fatalf("KEK 不同居然在拉取阶段报错了（%s）—— 那结论要改写：至少有人会知道",
			r.LearningError)
	}
	if r.Learning != 1 {
		t.Fatalf("learning=%d，期望 1（这条的失败不在拉取阶段）", r.Learning)
	}

	// ② 那一行确实在 B 的库里（"存下来了"）。
	var n int
	if err := h.queryRow(ctx, h.dbB,
		`SELECT count(*) FROM bot_learning_items WHERE id = $1`, mismatchID).Scan(&n); err != nil {
		t.Fatalf("查 B 库失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("B 库里有 %d 行，期望 1 行", n)
	}

	// ③ 解不开，且报的是**认证失败**（密钥已经按版本取到了，是 AEAD 自己发现的）。
	if _, gerr := h.learnB.Get(ctx, h.botID, mismatchID); gerr == nil {
		t.Fatal("🔴 两把不同的 KEK 竟然解开了同一条密文 —— 密钥根本没参与？")
	} else if !errors.Is(gerr, crypto.ErrMessageAuth) {
		t.Fatalf("错误不是认证失败（期望 crypto.ErrMessageAuth）：%v", gerr)
	}

	// ④ 列表**不报错**（这就是"没人知道"的机制）：
	//    标题解不开时 List 留空、不抛错（store.go:453），所以管理端看得到一行
	//    标题为空的知识，而它不会触发任何告警。
	if _, _, lerr := h.learnB.List(ctx, learn.ListQuery{
		BotID: h.botID, Scope: learn.ScopeBot, Limit: 20,
	}); lerr != nil {
		t.Fatalf("List 因为解不开而报错了（%v）—— 如果它报错，那这事反而有人知道，"+
			"本阶段的结论要改写", lerr)
	}

	// ⑤ 全文：Get 是**唯一**会报错的地方（store.go:507），而它的调用方是
	//    管理端单条详情。机器人回话走 PickCandidates，那里对解不开的行是
	//    `continue`（store.go:623–627），一声不吭地少一条知识。
	//    这条断言钉住"少一条"这件事：候选集里没有它，但没有错误。
	cands, cerr := h.learnB.PickCandidates(ctx, h.botID, learn.ScopeBot, nil, 50)
	if cerr != nil {
		t.Fatalf("PickCandidates 报错了（%v）—— 结论要改写", cerr)
	}
	for _, c := range cands {
		if c.ID == mismatchID {
			t.Fatalf("解不开的条目 %d 出现在了候选集里（%q）", mismatchID, c.Body)
		}
	}

	// ⑥ v0.56.0（P0-1）：本阶段存在的意义就是「这件事原本无声」。
	//    P0-1 之后它必须**有声**，而且是可归因的两种声音：
	//      a) PeerResult.LearningUndecryptable = 1（运维在面板 / 状态接口上能读到）；
	//      b) 一行 reason=auth 的 Warn（日志里能查到，且**不再每轮重复** —— 去重
	//         表在 fedsync 里，跨轮存活；这一阶段的单元用例见
	//         fedsync/learning_undecrypt_test.go）。
	//
	//    注意这**不是**修好了密钥问题：落库照旧、召回照旧跳过那一条。
	//    P0-1 只做可见性 —— 「要么加解密自检与上报，要么规定 KEK 必须全网一致」
	//    这两个真正的选择仍然要做，而做选择的前提是这个问题先能被看见。
	if r.LearningUndecryptable != 1 {
		t.Fatalf("两端 KEK 不同却没有被报成「解不开」（LearningUndecryptable=%d）—— "+
			"「拉得下来、解不开、没人知道」这个结论没有被修掉", r.LearningUndecryptable)
	}
	if lines := e2eUndecryptWarnLines(h.logs.String(), mismatchID); len(lines) != 1 {
		t.Fatalf("期望恰好 1 行指向条目 %d 的「解不开」告警，实际 %d 行（日志：%s）",
			mismatchID, len(lines), h.logs.String())
	} else if !strings.Contains(lines[0], "reason=auth") {
		t.Fatalf("归因不是 auth（两把不同的 KEK 应当表现为认证失败）：%s", lines[0])
	}

	// 恢复：后面的收尾不该受这把错 KEK 影响。
	h.learnB = learn.NewStore(h.storeB.DB(), h.cipherB, e2eNodeB)
}

// ────────────────────────── 小工具 ──────────────────────────

// e2eCfgB 返回 n2 的配置。与夹具里那份必须逐字段一致（尤其是 NodeID 与 Realm），
// 抽出来是为了让"同步器用的配置"和"当初 Open 库用的配置"不可能分叉。
func e2eCfgB(h *e2eHarness) config.Config {
	return config.Config{
		NodeID:          e2eNodeB,
		NodeName:        "e2e-n2",
		Realm:           "main",
		RealmMode:       "owner",
		APIBase:         "https://n2.e2e.invalid",
		DBDSN:           e2eDSNForDB(nil, h.adminDSN, h.dbB),
		DBTimeout:       15 * time.Second,
		DBMaxConns:      8,
		DBMinConns:      1,
		FedSyncInterval: 60 * time.Second,
	}
}

// newE2ELogger 把 fedsync 的日志收进 sink（phase 3 要靠它断言 reason）。
//
// 用 TextHandler 而不是 JSON：断言里要匹配 `reason=bot_kind` 这个形态，
// 它是 slog 的 TextHandler 对 string 类型 attr 的固定输出。
func newE2ELogger(sink *e2eLogSink) *slog.Logger {
	return slog.New(slog.NewTextHandler(sink, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// e2eMustCipher 从十六进制 KEK 造一个消息密码器。
func e2eMustCipher(t *testing.T, hexKEK string) *crypto.MessageCipher {
	t.Helper()
	c, err := crypto.NewMessageCipher(hexKEK, "")
	if err != nil {
		t.Fatalf("构造 MessageCipher 失败（KEK 长度或格式不对）: %v", err)
	}
	return c
}

// e2eOnlyPeer 断言"本轮只有一个对端"，并把它返回。
func e2eOnlyPeer(t *testing.T, res []fedsync.PeerResult) fedsync.PeerResult {
	t.Helper()
	if len(res) != 1 {
		t.Fatalf("本轮同步了 %d 个对端，期望 1 个：%+v", len(res), res)
	}
	return res[0]
}

// ciphertextOf 直接读某库里某条条目的 body_cipher 原始字节。
//
// 为什么要绕过 store 层：store 没有"只取密文"的导出方法（它对上层永远是
// 解开的正文），而"两端密文是否逐字节相同"这条断言恰恰需要那层没被解开的字节。
func (h *e2eHarness) ciphertextOf(t *testing.T, db string, itemID int64) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var ct []byte
	if err := h.queryRow(ctx, db, `SELECT body_cipher FROM bot_learning_items WHERE id = $1`, itemID).
		Scan(&ct); err != nil {
		t.Fatalf("读库 %s 的条目 %d 密文失败: %v", db, itemID, err)
	}
	return ct
}

// learningCursor 读 n2 上「n1 的学习条目游标」。
func (h *e2eHarness) learningCursor(t *testing.T) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var cursor int64
	err := h.queryRow(ctx, h.dbB,
		`SELECT learning_cursor FROM federation_peers WHERE node_id = $1`, e2eNodeA).Scan(&cursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	if err != nil {
		t.Fatalf("读 n2 的学习游标失败: %v", err)
	}
	return cursor
}

// e2eFindLearningRejectLine 在 fedsync 日志里找「拒绝写入」那一行。
//
// 找的是本轮新增的那段日志（调用方传 slice），且必须包含目标 id ——
// 否则会命中上一阶段留下的同名 Warn。
func e2eFindLearningRejectLine(t *testing.T, logs string, itemID int64) string {
	t.Helper()
	needle := "item=" + e2eItoa(itemID)
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "学习条目被拒绝写入") && strings.Contains(line, needle) {
			return line
		}
	}
	t.Fatalf("日志里找不到条目 %d 被拒绝的那一行。本轮日志：\n%s", itemID, logs)
	return ""
}

// e2eUndecryptWarnLines 找出「正文解不开」的告警行，且只算指向 itemID 的那些。
//
// 为什么必须过滤 id：phases 共用一个日志 sink，phase 2 与 phase 4 都会产出
// 这个形状的行。只按消息匹配会命中上一阶段的，于是「这一阶段有没有说实话」
// 变成「历史上有没有说过」—— 那是假绿。
//
// needle 后面带一个空格：TextHandler 的下一个 attr 一定是 `reason=`（见
// fedsync 的 args 顺序），带空格才不会把 item=123 与 item=1234 混为一谈。
func e2eUndecryptWarnLines(logs string, itemID int64) []string {
	needle := "item=" + e2eItoa(itemID) + " "
	out := make([]string, 0, 2)
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "学习条目正文解不开") && strings.Contains(line, needle) {
			out = append(out, line)
		}
	}
	return out
}

// e2eItoa 是 strconv.FormatInt 的小包装，避免为一处引用多导一个包。
func e2eItoa(n int64) string {	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// e2eClip 把响应体裁到可读长度（错误信息里不能倒出几 MB 的密文）。
func e2eClip(b []byte) string {
	const max = 400
	if len(b) <= max {
		return string(b)
	}
	return string(b[:max]) + "…(截断)"
}

// e2eClipBytes 同理，用于把密文打进错误信息时只留前 16 字节。
func e2eClipBytes(b []byte) []byte {
	const max = 16
	if len(b) <= max {
		return b
	}
	return b[:max]
}

// e2eRandomSuffix 生成库名后缀（8 位十六进制）。
//
// 不用时间戳：同一秒内并行跑两个测试会撞名，而撞名的后果是
// 第二个 DROP 掉第一个正在用的库 —— 表现为一堆莫名其妙的连接错误。
func e2eRandomSuffix() (string, error) {
	buf := make([]byte, 4)
	if _, err := cryptorand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// e2eCreateDB 建一个空库。先 DROP 是给"上一条跑挂了没清干净"兜底。
func e2eCreateDB(ctx context.Context, conn *pgx.Conn, name string) error {
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)"); err != nil {
		return err
	}
	_, err := conn.Exec(ctx, "CREATE DATABASE "+ident)
	return err
}

func e2eDropDB(ctx context.Context, conn *pgx.Conn, name string) error {
	_, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	return err
}

// e2eDSNForDB 把管理库的 DSN 换成指向某个具体库。
func e2eDSNForDB(t *testing.T, adminDSN, db string) string {
	u, err := url.Parse(adminDSN)
	if err != nil {
		if t == nil {
			return adminDSN
		}
		t.Fatalf("解析 %s 失败: %v", e2ePGEnv, err)
	}
	u.Path = "/" + db
	return u.String()
}

// queryRow 打开一条短连接读一行。
//
// 每个断言自己开一条连接（而不是复用 store 的池）是为了不依赖 store 的内部
// 字段：这个测试在 httpapi 包里，看不到 store.pool。
func (h *e2eHarness) queryRow(ctx context.Context, db, sql string, args ...any) pgx.Row {
	conn, err := pgx.Connect(ctx, e2eDSNForDB(nil, h.adminDSN, db))
	if err != nil {
		return e2eErrRow{err: err}
	}
	// 行读完就关：这些查询都在断言之间，调用频率是几十次，连接开销可忽略。
	return &e2eClosingRow{Row: conn.QueryRow(ctx, sql, args...), conn: conn}
}

// e2eErrRow 让"连库失败"以 Scan 错误的形式浮到断言处，而不是 panic。
type e2eErrRow struct{ err error }

func (r e2eErrRow) Scan(_ ...any) error { return r.err }

// e2eClosingRow 在 Scan 之后关掉连接。
type e2eClosingRow struct {
	pgx.Row
	conn *pgx.Conn
}

func (r *e2eClosingRow) Scan(dest ...any) error {
	err := r.Row.Scan(dest...)
	_ = r.conn.Close(context.Background())
	return err
}

// ────────────────────────── 变异实验记录 ──────────────────────────
//
// 一套全绿的验收测试只有在"改坏了它会红"被证明过之后才算数。下面五条是
// 2026-11-15 在隔离 worktree（/tmp，`git worktree add --detach`）里逐条做的，
// 每条都跑一次完整 e2e、然后 `git checkout --` 还原。记在这里而不是只写在
// 交付说明里，是因为下一次改动这些代码的人打开的就是这个文件。
//
//	M1  删掉 store.UpsertRemoteLearningItem 的 `botKind != "bot"` 分支
//	    → phase3 红：「挂错父行的条目被写进去了（learning=1）—— 类别闸失效」
//	M2  httpapi.toWireLearningItem 少搬 BodyCipher
//	    → 四个 phase 全红（线上没有正文密文 → 对端按"缺少正文密文"拒收）
//	M3  learn.Store.Get 吞掉 openField("body") 的错误（`_ = err`）
//	    → phase2 红：「被篡改一个字节的密文竟然解开了 —— AEAD 认证没生效？」
//	M4  fedsync.syncLearning 把 LearningSkippedForeign 改成 holdback
//	    → phase3 红：「游标 3 卡在被拒条目 … 的 fed_seq 4 之前 —— 通道焊死」
//	M5  learn.Store.Create 把正文原样当密文落库（`[]byte(it.Body)`）
//	    → phase1 红：「库里的 body_cipher 里竟然是明文」（②号断言，不是①号）
//
// **没被变异覆盖的**（别以为绿就是全覆盖）：
//   · phase1 ①号（响应体不含明文）在**本夹具的正文上根本不会响**，而且不是
//     "改成 string 就行"：正文含换行 → JSON 编成 \n 字面，含 <>& → 编成 \u003c。
//     四格实测表在 phase1 ①号的注释里。所以我没为它构造变异，也没把它当覆盖率。
//   · phase4 的 ④⑤（List 不报错 / PickCandidates 静默跳过）是**观察性**断言：
//     它们记录"现在的代码会静默"，而不是"应该静默"。若哪天有人给这两处
//     加上报错，这两条会红 —— 那时要判断的是"这是修复还是回归"，不是改测试。
//   · 迁移 0046 的自检段另有独立验证（见该文件的 E 段），不在这个 e2e 里。
