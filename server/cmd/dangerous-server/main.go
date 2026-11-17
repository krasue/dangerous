// Command dangerous-server 是「危险」项目的后端进程入口。
//
// v0.3.0：在探针之上接入认证与审批闭环 —— 注册（Argon2id + 手机号 AES-GCM +
// 用户名归一化/敏感词 reject）、登录（会话 token）、管理员审批（admin_audit 留痕）。
// v0.8.0 T01：装配消息加密（独立 KEK）、本地对象存储、WS Hub / ticket / Server、
// 过期对象清理器；Migrate 后 SeedPresetTerms 幂等导入。
// v0.8.0 T02/T03：装配敏感词替换器（热更新快照）、搜索限流、图片处理器、
// 上线补推 Sync（ws.EventHandler）、C2–C7 管理/词库/审计/合规能力；SIGTERM 优雅关闭。
// 所有配置通过环境变量注入，仓库内不保存任何凭据。
package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/qclaw/dangerous/internal/avcall"
	"github.com/qclaw/dangerous/internal/bot"
	"github.com/qclaw/dangerous/internal/bot/extract"
	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/fedsync"
	"github.com/qclaw/dangerous/internal/httpapi"
	"github.com/qclaw/dangerous/internal/limiter"
	"github.com/qclaw/dangerous/internal/media"
	"github.com/qclaw/dangerous/internal/normalize"
	"github.com/qclaw/dangerous/internal/push"
	"github.com/qclaw/dangerous/internal/realtime"
	"github.com/qclaw/dangerous/internal/sensitive"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

func main() {
	cfg := config.Load()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	})))

	// 硬约束 1：消息 KEK 与手机号 KEK 必须分离。相等属配置错误，直接终止启动；
	// 任一缺失只降级对应功能（IM / 手机号相关接口在后续批次返回 503 msg_kek_missing），
	// 不阻断无数据库开发模式与 /healthz 探针，保持既有启动语义不变。
	if err := cfg.ValidateKeySeparation(); err != nil {
		switch {
		case errors.Is(err, config.ErrMessageKEKConflict):
			// 只说「配置冲突」，绝不打印密钥本身。
			slog.Error("配置冲突：消息加密密钥与手机号加密密钥不得相同", "err", err)
			os.Exit(1)
		case errors.Is(err, config.ErrMessageKEKMissing):
			slog.Warn("DANGEROUS_MESSAGE_KEK 未配置：消息加密功能不可用")
		case errors.Is(err, config.ErrPhoneKEKMissing):
			slog.Warn("DANGEROUS_PHONE_KEK 未配置：手机号功能不可用")
		}
	}

	// v0.22.0：联邦配置校验必须在连库之前 —— realm / realm_mode 是安全边界，
	// 配错要立刻死，不能先跑起来再说（详见 config.ValidateFederation 注释）。
	if err := cfg.ValidateFederation(); err != nil {
		slog.Error("配置错误：联邦参数不合法", "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	openCtx, cancelOpen := context.WithTimeout(ctx, 10*time.Second)
	db, err := store.Open(openCtx, cfg)
	cancelOpen()
	if err != nil {
		slog.Error("database setup failed", "err", err)
		os.Exit(1)
	}
	defer db.Close()

	if db != nil {
		migrateCtx, cancelMigrate := context.WithTimeout(ctx, 30*time.Second)
		applied, err := db.Migrate(migrateCtx)
		cancelMigrate()
		if err != nil {
			slog.Error("migration failed", "err", err)
			os.Exit(1)
		}
		slog.Info("database ready", "migrations_applied", len(applied))

		// C1：0004 已完成，幂等导入内嵌预置词库（6 类约 280 条）。
		// 锚定 0002 既有 sensitive_words_term_uq，重复启动 inserted=0、不产生重复行。
		seedCtx, cancelSeed := context.WithTimeout(ctx, 30*time.Second)
		seedResult, err := db.SeedPresetTerms(seedCtx)
		cancelSeed()
		if err != nil {
			slog.Error("seed preset terms failed", "err", err)
			os.Exit(1)
		}
		slog.Info("preset terms ready", "inserted", seedResult.Inserted, "skipped", seedResult.Skipped)

		// v0.35.0：把「本机权威但归属号还是默认 0」的朋友圈存量行补上归属。
		// 0035 之前写库的行 home_node 一律是 0；在 n1 上这意味着它们
		// 既不会被本机声明、又会被对端按越权拒收 —— 一条都同步不出去，
		// 而且不报错。迁移文件是静态 SQL、拿不到本机 NodeID，所以这里补。
		// n0 上这一步是空跑（0 本来就是对的）。
		repairCtx, cancelRepair := context.WithTimeout(ctx, 30*time.Second)
		if err := db.RepairMomentHomeNode(repairCtx, cfg.NodeID); err != nil {
			// 不退出：修不了只影响朋友圈跨节点，不该让整个服务起不来。
			slog.Warn("repair moment home_node failed", "err", err)
		}
		// v0.38.5：公众号互动（评论 / 点赞）与朋友圈是同一种病 —— 0036 之前
		// 这两张表还不存在，但真跑里出现过「本机写的行 home_node=0 而本机是 n1」，
		// 于是它们既不被本机声明、又会被对端按越权拒收，一条都同步不出去。
		// 判据同样是 origin_node IS NULL（本机权威），副本永不参与。
		// 失败只 warn：修不了只影响公众号互动的跨节点复制。
		if err := db.RepairArticleEventHomeNode(repairCtx, cfg.NodeID); err != nil {
			slog.Warn("repair article event home_node failed", "err", err)
		}
		cancelRepair()
	} else {
		slog.Warn("DANGEROUS_DB_DSN not set, running without database")
	}

	// ── v0.22.0：本节点身份 + 全局 ID 基座 + 签名密钥 ──────────────
	//
	// 🔴 顺序不能反，且每一步都有为什么：
	//   1) UpsertNodeConfig 先落身份 —— 后面所有事都依赖「我是几号节点」；
	//   2) EnsureGlobalIDBase 再抬序列 —— 必须在**任何业务插入之前**，
	//      否则新账号会拿到本地段 id，与别的节点撞车；
	//   3) 密钥文件 I/O 放在 DB 之后 —— 它可能因为权限/磁盘失败，
	//      不该拖累一个本来能跑的库；反之亦然；
	//   4) 最后才是首次清单生成，它要同时用到 1) 和 3) 的结果。
	//
	// 无 DB 模式：前三步里只有密钥加载能跑（它只碰文件系统），
	// 于是 /federation/manifest 仍可返回清单——开发机也能验签名，不必先装 PG。
	nodePriv, err := setupFederation(ctx, cfg, db)
	if err != nil {
		slog.Error("联邦初始化失败", "err", err)
		os.Exit(1)
	}

	// 手机号 KEK（可选）。未配置时注册/审批中的手机号功能返回 503。
	var phone *crypto.PhoneCipher
	if cfg.PhoneKEK != "" {
		phone, err = crypto.NewPhoneCipher(cfg.PhoneKEK)
		if err != nil {
			slog.Error("invalid DANGEROUS_PHONE_KEK", "err", err)
			os.Exit(1)
		}
	}

	// 消息 KEK（独立）。未配置则 MsgCipher 为 nil，IM 消息功能降级为 503。
	var msgCipher *crypto.MessageCipher
	if cfg.MessageKEK != "" {
		msgCipher, err = crypto.NewMessageCipher(cfg.MessageKEK, cfg.MessageKEKOld)
		if err != nil {
			slog.Error("invalid DANGEROUS_MESSAGE_KEK", "err", err)
			os.Exit(1)
		}
	}

	// 初始管理员 seed（D21：环境变量注入，首登强制改密）。
	if db != nil && cfg.AdminUsername != "" && cfg.AdminPassword != "" {
		if err := seedAdmin(ctx, db, phone, cfg.AdminUsername, cfg.AdminPassword,
			cfg.NodeID, cfg.Realm); err != nil {
			slog.Error("seed admin failed", "err", err)
			os.Exit(1)
		}
	}

	// 本地对象存储：构造时即校验 DANGEROUS_OBJECT_DIR 可写。
	objects, err := media.NewObjectStore(cfg.ObjectDir)
	if err != nil {
		slog.Error("object store init failed", "err", err)
		os.Exit(1)
	}
	if cfg.ObjectDirDefaulted {
		slog.Warn("DANGEROUS_OBJECT_DIR 未显式配置，当前使用临时目录；生产必须设置为 /var/lib/dangerous/objects 并入库快照")
	}

	// 实时通道：连接池 / 一次性票据 / 帧服务端。
	hub := ws.NewHub()
	tickets := ws.NewTicketBroker(cfg.WsTicketTTL())
	wsServer := ws.NewWsServer(hub, tickets, cfg.WsHeartbeat(), slog.Default())
	wsServer.SetOriginPatterns(cfg.WsOriginPatterns)

	// B2：敏感词替换器。启动即从 DB 构建原子快照，词库 CRUD 后由 handler 调 Reload。
	// 无 DB 模式传 nil source，快照为空但 Replace 仍安全（不 panic）。
	var termSource sensitive.TermSource
	if db != nil {
		termSource = db
	}
	replacer := sensitive.NewReplacer(termSource)
	if termSource != nil {
		if err := replacer.Reload(ctx); err != nil {
			// 只记录「加载失败」事实，绝不打印任何词条内容。
			slog.Warn("词库快照加载失败，替换功能降级为空词库", "err", err)
		}
	}
	searchLimiter := limiter.New(cfg.SearchRatePerMin)
	images := media.NewImageProc()

	// 过期对象清理器：DB 未配置时不传 store，SQL 相关步骤自动跳过。
	var cleanerStore media.CleanerStore
	if db != nil {
		cleanerStore = db
	}
	cleaner := media.NewCleaner(objects, cleanerStore, media.DefaultCleanerInterval, slog.Default())
	cleaner.Start(ctx)

	app := &httpapi.App{
		Version:    cfg.Version,
		Store:      db,
		Phone:      phone,
		SessionTTL: cfg.SessionTTL,
		DBState:    db.StateFunc(),

		MsgCipher: msgCipher,
		Objects:   objects,
		Hub:       hub,
		Tickets:   tickets,
		WsServer:  wsServer,
		Cleaner:   cleaner,

		Replacer: replacer,
		Limiter:  searchLimiter,
		Images:   images,
		Config:   cfg,

		// v0.22.0：本节点签名私钥。为 nil 时 /federation/manifest 返回 503。
		NodePriv: nodePriv,

		// v0.46.0：/dl/ 静态分发目录（安卓安装包 + latest.json）。
		// 为空时 handleDownload 一律 404 —— 这里不做「猜一个目录」的兜底。
		APKDir: cfg.APKDir,
	}

	// v0.46.0：APK 分发目录必须**在日志里说清在不在**。
	//
	// 为什么非要单独打一行：目录不存在时 /dl/latest.json 是 404，而客户端对
	// 这个 404 的处理是**静默降级**（PRD 要求「查不到更新不弹窗」）。于是
	// 「忘了 mkdir / 忘了 scp」的表现是「更新功能好像没做」，日志里一条错都没有。
	// 这条日志是把那个静默故障变成可见故障的唯一成本极低的办法。
	if cfg.APKDir == "" {
		slog.Warn("APK 分发目录未配置（DANGEROUS_APK_DIR 为空），/dl/ 全部返回 404：应用内更新将不可用")
	} else if st, statErr := os.Stat(cfg.APKDir); statErr == nil && st.IsDir() {
		slog.Info("APK 分发目录：存在", "dir", cfg.APKDir)
	} else if statErr == nil {
		slog.Warn("APK 分发目录：不是目录（同名文件占位？），/dl/ 全部返回 404", "dir", cfg.APKDir)
	} else {
		slog.Warn("APK 分发目录：不存在（放安装包与 latest.json 前需先建目录），/dl/ 全部返回 404",
			"dir", cfg.APKDir, "err", statErr)
	}

	// B6：上线补推器实现冻结的 ws.EventHandler；buildMessageViews 由 httpapi 注入，
	// 避免 realtime → httpapi 的循环依赖。挂到 WsServer 后握手即触发 sync_start/batch/end。
	syncer := realtime.NewSync(hub, db, msgCipher, app.BuildMessageViews,
		realtime.SyncConfig{WindowDays: cfg.SyncWindowDays, BatchLimit: cfg.SyncBatchLimit},
		slog.Default())
	app.Sync = syncer
	wsServer.SetEventHandler(syncer)

	// v0.14.0：Web Push。VAPID 未配置（或配置不合法）时 dispatcher 保持
	// Enabled()==false，前端不展示开关、后端不派发，其余功能完全不受影响。
	//
	// v0.49.0：这段装配**上移**到机器人之前。原因是机器人的回答现在也要推
	// （bot/service.go 的 pushAnswer），而这必须经 NewService 注入 ——
	// 用一个 SetPush 事后补写字段，会让 worker goroutine 与写方并发读写同一个
	// 接口字段（数据竞争），而「启动瞬间恰好来了一条消息」正是最难复现的那类。
	// 顺序上没有反向要求：NewDispatcher 只要 db + hub，两者都早已就绪。
	var webPush *push.Dispatcher
	if v, verr := push.NewVAPID(cfg.VAPIDPublicKey, cfg.VAPIDPrivateKey, cfg.VAPIDSubject); verr == nil {
		webPush = push.NewDispatcher(db, hub, push.NewSender(v, slog.Default()), slog.Default())
	} else {
		// 只记录「未启用」这一事实，绝不打印任何密钥片段。
		slog.Info("Web Push 未启用", "reason", verr)
	}
	app.Push = webPush

	// ── v0.19.0：服务端内置 AI 机器人 ─────────────────────────
	// 必须在 app.Sync = syncer 之后装配（BotService 依赖 Sync / Hub / Store / MsgCipher）。
	// v0.49.0 起还必须在 webPush 之后（要注入 Push）。
	// 依赖注入避免 bot → httpapi 循环：Build 用 app.BuildMessageViews，Chat/Cipher/Hub
	// 直接复用既有实例；http.Server 超时参数一律不动（N1 靠完全异步规避）。
	var botService *bot.Service
	if cfg.BotEnabled && db != nil && msgCipher != nil {
		botStore := bot.NewStore(db.DB(), msgCipher)
		// 机器人也是账号，也要进目录：归属必须落在本节点，否则别的节点
		// 只看到「一个不存在的 id」在群里说话。
		botStore.SetNode(cfg.NodeID, cfg.Realm)
		// v0.51.0：学习条目（知识 + 记忆）。同一个实例给两条路径用：
		//   · 运行时 —— bot.ServiceDeps.Learn（回话时按当前消息检索、注入 system）
		//   · 后台 —— app.Learn（7 条管理接口）
		// 两处必须是同一个 Store：分开构造也「能用」，但对象各持一份 nodeID 与
		// 密文配置，读到的行没有区别 —— 直到有人改了其中一份的构造参数，
		// 而那种不一致的表现是「后台看得见、运行时查不到」，最难查。
		//
		// nodeID 传 0 是合法的（n0）：它参与 id = (node<<43)|seq 的合成，
		// 绝不能拿 0 当「未初始化」哨兵（见 learn/store.go 的文件头）。
		learnStore := learn.NewStore(db.DB(), msgCipher, cfg.NodeID)
		app.Learn = learnStore
		// v0.52.0：对话抽取配置。同一个实例给两条路径用：
		//   · 运行时 —— bot.ServiceDeps.Extract（回话成功后异步读配置、解密提示词）
		//   · 后台 —— app.Extract（GET / PUT 两条接口）
		// 与 learnStore 同理：必须是同一个实例，否则后台改了配置运行时看不到。
		extractStore := extract.NewStore(db.DB(), msgCipher, cfg.NodeID)
		app.Extract = extractStore
		botService = bot.NewService(bot.ServiceDeps{
			Store:  botStore,
			Chat:   db,
			Cipher: msgCipher,
			Sync:   syncer,
			Hub:    hub,
			// nil（未配 VAPID）= 不推送；回答照常落库并走 WS。
			// *push.Dispatcher 的 Enqueue 自身也判了 nil 接收者，所以这里
			// 不需要再包一层 nil 检查，也不需要造一个空实现。
			Push:    webPush,
			Learn:   learnStore,
			Extract: extractStore,
			Build:   app.BuildMessageViews,
			// v0.58.0：机器人回复的联邦广播。app.ReplicateMessage 内部复用真人
			// 发送路径的同一套 allPeerNodes + enqueueFederationMessage（广播给
			// 所有邻居），不新开分发链路 —— outbox 的重试/退避/幂等全在那套里。
			Replicate: app.ReplicateMessage,
			Config:    cfg,
			Logger:    slog.Default(),
		})
		app.Bot = botService
		slog.Info("AI 机器人子系统已启用", "queue_size", cfg.BotQueueSize,
			"web_push", webPush != nil && webPush.Enabled(),
			"node_id", cfg.NodeID,
			// 抽取默认关闭：这一行只是说「管线接线了」，不是说「会花钱」。
			"extract_wired", true)
	} else {
		// kill switch / 无 DB / 未配消息 KEK：机器人完全停机，真人链路零影响。
		slog.Info("AI 机器人子系统未启用",
			"enabled", cfg.BotEnabled, "database", db != nil, "message_kek", msgCipher != nil)
	}

	// ── v0.44.0：发版播报 ──────────────────────────────
	// 「服务端版本一变就给全体订阅者推一条通知」，点开是站点首页。
	//
	// 位置：必须在 webPush 装配之后（要用它发），在 srv.ListenAndServe 之前
	// （发版信息不该等到第一批请求之后才开始走）。
	//
	// 🔴 三条不能违反的性质：
	//  1) 它跑在**独立 goroutine** 里 —— 播报要发几千条 HTTP，同步做会把启动
	//     拖成几十秒（nginx 直接 502）。
	//  2) 失败绝不影响启动：AnnounceOnStartup 内部把所有错误吃掉只记日志，
	//     这里再包一层也拿不到 error（签名就是无返回值的）。
	//  3) 关停时要能等它收尾：announceWG 在 webPush.Close() 之前 Wait ——
	//     否则它可能拿着已经关闭的连接池（defer db.Close()）去发推送。
	//     announceWG 的完成靠 ctx（SIGTERM）取消，不会拖住优雅退出。
	var announceWG sync.WaitGroup
	if db != nil && webPush != nil {
		announcer := push.NewAnnouncer(db, webPush, slog.Default())
		app.Announcer = announcer
		announceWG.Add(1)
		go func() {
			defer announceWG.Done()
			// 内部：判版本形态 → 等 PG/订阅状态稳定的几秒 → 抢播报权 → 分批发。
			// 「这一版到底该不该播」的判据只有一处（push.AnnounceableVersion）。
			announcer.AnnounceOnStartup(ctx, cfg.Version)
		}()
	} else {
		slog.Info("发版播报未启用", "database", db != nil, "web_push", webPush != nil)
	}

	// ── v0.23.0：跨节点目录同步 ─────────────────────────
	// 位置不能提前：同步器要用到已装配好的 app（管理接口通过 app.FedSync 触发），
	// 也不能再往后：必须在 srv.ListenAndServe 之前跑起来，否则首个同步周期
	// 会在「服务已经在接待请求」之后才开始，验收脚本容易抓到空目录。
	if db != nil && cfg.FedSyncEnabled {
		opts := fedsync.Options{
			Store:  db,
			Config: cfg,
			Priv:   nodePriv,
			Logger: slog.Default(),
		}
		// 🔴 只在真有密钥时才装进去。把一个 nil 的 *crypto.MessageCipher 塞进
		// 接口，接口本身不为 nil（typed nil），下游的 `if cipher == nil` 判断
		// 全部失效，第一次 Open/Seal 就是空指针 panic —— 而现场只看到进程退出。
		if msgCipher != nil {
			// v0.24.0：出站派发要把本机密文解开再发给对端。
			opts.Cipher = msgCipher
			// v0.33.0：文章同步要把对端明文用本机 KEK 重新加密落库。
			opts.Sealer = msgCipher
		}
		// v0.38.0：本轮真写进了对端的朋友圈/公众号互动之后，让本机连着的
		// 浏览器**不刷新**就看到。这不是可有可无的装饰 —— 缺了它，数据在库里、
		// 屏幕上是旧的，用户看到的现象就是「还是要刷新」，而日志一切正常。
		// 回调只往 WS Hub 塞一个信号帧（不带内容，内容走带权限判定的拉渠道）。
		opts.OnContentApplied = func(kind string, count int) {
			slog.Debug("联邦：本机落入了对端内容，通知在线客户端", "kind", kind, "count", count)
			app.PushContentChanged(kind)
		}
		syncer := fedsync.New(opts)
		if syncer == nil {
			slog.Warn("联邦目录同步未启用（节点密钥未加载）")
		} else {
			app.FedSync = syncer
			// v0.36.0：把「出站队列有新任务」直接接到派发器的唤醒通道上。
			// 没有这一行，消息就只能等下一个 2 秒 tick —— 用户说的「发出去对方
			// 半天没反应」有一半是它。钩子必须在这里装：单机模式（下面的 else）
			// 不装，也就没有任何唤醒开销。
			db.SetOutboxHook(syncer.NudgeOutbox)
			go syncer.Run(ctx)
			// 出站派发用独立循环：目录是分钟级，消息是秒级，节奏差两个数量级。
			go syncer.RunOutbox(ctx)
		}
	} else {
		slog.Info("联邦目录同步未启用", "database", db != nil, "enabled", cfg.FedSyncEnabled)
	}

	// v0.34.0：全网内容复制（头像 / 封面字节 + 图片字节）。
	// 与目录同步用**不同的**判断条件：目录同步关掉的人，也可能还想让本机
	// 备一份内容。真正的门槛在 RunReplicator 里：没有节点私钥就直接返回
	// （单机部署没有「别的机器」要复制）。
	go app.RunReplicator(ctx)

	// ── v0.39.0：1v1 通话 ─────────────────────────────────
	// 🔴 AvEnabled 关闭时**整个子系统不装配**：app.Calls 保持 nil，
	// 6 条通话接口一律 503 av_disabled，/av/config 返回全 false。
	// 「代码随版本发到机器上」与「功能上线」是两件事，这个开关就是那条线。
	if cfg.AvEnabled && db != nil {
		if err := avcall.ValidateTurnURLs(cfg.TurnURLs); err != nil {
			// 只 warn：地址写错只影响一部分网络环境下的中继（现象是
			// 「4G 下打不通、wifi 正常」），不该让整个服务起不来。
			slog.Warn("TURN 地址配置可疑", "err", err)
		}
		reg := avcall.NewRegistry(hub, cfg.AvRingTimeout())
		var remote avcall.RemoteDeliverer
		if cfg.AvCrossNodeEnabled && nodePriv != nil {
			remote = avcall.NewFederatedDeliverer(
				federation.NewClient(cfg.NodeID, nodePriv),
				avPeerSource{db: db, cfg: cfg}, cfg.NodeID)
		} else {
			slog.Info("通话跨节点未启用：只能呼叫本节点的在线用户",
				"cross_node", cfg.AvCrossNodeEnabled, "node_key", nodePriv != nil)
		}
		app.Calls = avcall.New(avcall.Deps{
			Cfg:      cfg,
			Store:    db,
			Registry: reg,
			Local:    avcall.NewLocalDeliverer(hub),
			Remote:   remote,
			Logger:   slog.Default(),
		})
		// 通话记录 TTL 清理（默认 30 天）。与 media.Cleaner 同一种「独立循环」形态：
		// 它是按天的活，不该挂在请求路径上。
		avcall.NewSweeper(db, cfg.CallSessionTTL(), slog.Default()).Start(ctx)
		slog.Info("通话子系统已就绪",
			"video", cfg.AvVideoEnabled,
			"relay", cfg.TurnConfigured(),
			"ring_timeout_ms", cfg.AvRingTimeout()/time.Millisecond)
	} else {
		slog.Info("通话子系统未启用", "enabled", cfg.AvEnabled, "database", db != nil)
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           httpapi.NewRouter(app),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		// ⚠️ 不要把这里拉到 3600s：普通 REST 请求仍应保持 15s 写超时。
		// WS 长连由 ws.WsServer.ServeWS 在 Upgrade 前用
		// http.NewResponseController(w).SetWriteDeadline(time.Time{}) 显式清除，
		// 且 coder/websocket.Accept 的 Hijack 会再次 c.rwc.SetDeadline(time.Time{})，
		// 两者共同保证 15s 超时不误杀长连（见 internal/ws/server.go 注释）。
		WriteTimeout:   15 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("dangerous-server listening",
			"addr", cfg.Addr,
			"version", cfg.Version,
			"database", cfg.DatabaseEnabled(),
			"message_kek", msgCipher != nil,
			"web_push", webPush != nil && webPush.Enabled(),
			"object_dir", objects.Root(),
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		slog.Info("shutdown signal received")
	case err := <-errCh:
		slog.Error("server failed", "err", err)
		os.Exit(1)
	}

	// 优雅关闭顺序：先断开 WS（其连接已 Hijack，不受 srv.Shutdown 管理），
	// 再停清理器（避免它继续查库），然后 drain HTTP，最后由 defer 关闭连接池。
	hub.Close()
	cleaner.Stop()
	// v0.44.0：等发版播报收尾。ctx 此时已取消，AnnounceVersion 在下一批边界
	// 就会返回，所以在途的单条 HTTP 请求最多占一个 10s 客户端超时，不会卡住退出。
	announceWG.Wait()
	// 先停推送派发器：它拿着 DB 连接，关库前必须等它把在途批次跑完。
	if webPush != nil {
		webPush.Close()
	}
	// v0.19.0：停机器人调度循环并 cancel 在途 AI 调用（独立 ctx，不碰真人请求）。
	if botService != nil {
		botService.Close()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("graceful shutdown failed", "err", err)
		os.Exit(1)
	}
	slog.Info("stopped")
}

// setupFederation 建立本节点身份并返回签名私钥（v0.22.0）。
//
// 顺序与理由见调用点注释。这里只强调两件「看起来多余、其实不能省」的事：
//
//   - accept_new 与节点名在**已存在**时沿用库里的值，不用环境变量覆盖。
//     accept_new 将来是 P3 排空节点/接管的开关，每次重启都按 env 重置回 true，
//     会让「我刚把这台设成不接新用户」在重启后静默失效。
//   - 节点号一旦非 0 就不许改。它是全局 ID 的高 10 位，改了等于把本机已有数据的
//     归属段弃掉，而别的节点可能已经拿到了那段编号。要重设只能显式清掉
//     node_config 那一行（破坏性操作，必须人来做）。
func setupFederation(ctx context.Context, cfg config.Config, db *store.Store) (ed25519.PrivateKey, error) {
	// ── 1) 身份落库 ──
	nc := store.NodeConfig{
		NodeID:    cfg.NodeID,
		NodeName:  cfg.NodeName,
		Realm:     cfg.Realm,
		RealmMode: cfg.RealmMode,
		Roles:     []string{"relay"},
		APIBase:   cfg.APIBase,
		AcceptNew: true,
	}
	if db != nil {
		prevCtx, cancelPrev := context.WithTimeout(ctx, 10*time.Second)
		prev, prevErr := db.GetNodeConfig(prevCtx)
		cancelPrev()
		switch {
		case prevErr == nil:
			if prev.NodeID != 0 && prev.NodeID != cfg.NodeID {
				return nil, fmt.Errorf(
					"节点号不能从 %d 改成 %d：它决定本机全部新数据的全局 ID 段。"+
						"确需重设请先人工核对并清空 node_config 单行表", prev.NodeID, cfg.NodeID)
			}
			nc.AcceptNew = prev.AcceptNew
			if nc.NodeName == "" {
				nc.NodeName = prev.NodeName
			}
			if nc.Roles == nil || len(nc.Roles) == 0 {
				nc.Roles = prev.Roles
			}
		case errors.Is(prevErr, store.ErrNotFound), errors.Is(prevErr, store.ErrDisabled):
			// 首次启动的正常状态，不算异常。
		default:
			slog.Warn("读取本节点身份失败，按环境变量覆盖写入", "err", prevErr)
		}
		if nc.NodeName == "" {
			nc.NodeName = "节点 " + federation.NodeIDString(nc.NodeID)
		}

		writeCtx, cancelWrite := context.WithTimeout(ctx, 10*time.Second)
		saved, err := db.UpsertNodeConfig(writeCtx, nc)
		cancelWrite()
		if err != nil {
			return nil, fmt.Errorf("写入本节点身份: %w", err)
		}
		slog.Info("本节点身份", "node_id", federation.NodeIDString(saved.NodeID),
			"name", saved.NodeName, "realm", saved.Realm, "realm_mode", saved.RealmMode)

		// ── 2) 全局 ID 基座（必须早于任何业务插入）──
		baseCtx, cancelBase := context.WithTimeout(ctx, 30*time.Second)
		err = db.EnsureGlobalIDBase(baseCtx, saved.NodeID)
		cancelBase()
		if err != nil {
			return nil, fmt.Errorf("设置全局 ID 基座: %w", err)
		}
	}

	// ── 3) 签名密钥（只碰文件系统，无 DB 也能跑）──
	priv, err := federation.LoadOrCreateNodeKey(cfg.NodeKeyPath)
	if err != nil {
		return nil, err
	}
	pub := federation.PublicKeyBase64(priv)

	if db != nil {
		pubCtx, cancelPub := context.WithTimeout(ctx, 10*time.Second)
		err = db.SetNodePubKey(pubCtx, pub)
		cancelPub()
		if err != nil {
			return nil, fmt.Errorf("写入节点公钥: %w", err)
		}

		// ── 4) 首次启动写一版 rev=1 清单 ──
		// 已有清单就绝不动它：rev 只能由「发布新清单」这一显式动作推进，
		// 启动流程偷偷改写 rev 会让别的节点以为网络拓扑变了。
		loadCtx, cancelLoad := context.WithTimeout(ctx, 10*time.Second)
		_, loadErr := db.LoadLatestManifest(loadCtx)
		cancelLoad()
		if errors.Is(loadErr, store.ErrNotFound) {
			nodeName := nc.NodeName
			if nodeName == "" {
				nodeName = "节点 " + federation.NodeIDString(cfg.NodeID)
			}
			m := federation.SelfManifest(cfg.NodeID, nodeName, cfg.APIBase, pub,
				cfg.Realm, cfg.RealmMode, 50, nc.AcceptNew)
			federation.SignWith(&m, cfg.NodeID, priv)
			saveCtx, cancelSave := context.WithTimeout(ctx, 10*time.Second)
			saveErr := db.SaveManifest(saveCtx, m, m.Signatures[len(m.Signatures)-1].Sig)
			cancelSave()
			if saveErr != nil {
				return nil, fmt.Errorf("写入首版清单: %w", saveErr)
			}
			slog.Info("已生成首版联邦清单", "rev", m.Rev, "nodes", len(m.Nodes))
		} else if loadErr != nil {
			slog.Warn("读取已有清单失败，跳过首版生成", "err", loadErr)
		}
	}

	// 只打印公钥指纹长度，不打印任何密钥内容。
	slog.Info("节点签名密钥就绪", "path", cfg.NodeKeyPath, "pubkey_b64_len", len(pub))
	return priv, nil
}

// seedAdmin 在尚无管理员时创建一个 active + is_admin + 首登改密 的账号。
// 管理员 seed 不经过注册校验，手机号用占位值加密（正式账号可后续补录）。
func seedAdmin(ctx context.Context, db *store.Store, phone *crypto.PhoneCipher, username, password string,
	nodeID int16, realm string) error {
	hash, err := crypto.HashPassword(password)
	if err != nil {
		return err
	}
	var phoneCipher, phoneHash []byte
	if phone != nil {
		const placeholderPhone = "00000000000"
		phoneCipher, err = phone.Encrypt(placeholderPhone)
		if err != nil {
			return err
		}
		phoneHash = phone.LookupHash(placeholderPhone)
	}

	created, err := db.SeedAdmin(ctx, store.CreateAccountParams{
		Username:           username,
		UsernameNorm:       normalize.Username(username),
		PasswordHash:       hash,
		PhoneCipher:        phoneCipher,
		PhoneHash:          phoneHash,
		Status:             "active",
		Role:               "admin",
		MustChangePassword: true,
		// 管理员也要归属本节点，否则他不在任何节点的目录里。
		HomeNode:  nodeID,
		HomeRealm: realm,
	})
	if err != nil {
		return err
	}
	if created {
		slog.Info("seeded initial admin", "username", username)
	}
	return nil
}

// avPeerSource 提供「从本机怎么走到某个节点」，供通话信令扇出使用。
//
// 🔴 与 fedsync 的出站派发**共用同一张覆盖表**（config.PeerAPI 优先，
// 其次清单里的 API 地址）。分开维护两份地址必然出现「消息推得出去、
// 呼叫打不通」，而两边都不报错 —— 一边看延迟、一边看 409，
// 谁都想不到是地址不一致。
type avPeerSource struct {
	db  *store.Store
	cfg config.Config
}

func (p avPeerSource) PeerAPIs(ctx context.Context) (map[int16]string, error) {
	out := make(map[int16]string, len(p.cfg.PeerAPI))
	for k, v := range p.cfg.PeerAPI {
		if v != "" {
			out[k] = v
		}
	}
	if p.db == nil {
		return out, nil
	}
	m, err := p.db.LoadLatestManifest(ctx)
	if err != nil {
		// 清单读不到时仍然返回**覆盖表**里的地址：分布式 NAT 环境下
		// 覆盖表往往就是唯一可用的地址（清单里的 API 地址对内网不可达）。
		return out, err
	}
	for _, n := range m.Nodes {
		id, perr := federation.ParseNodeID(n.ID)
		if perr != nil || n.Unreachable() {
			continue
		}
		if _, ok := out[id]; ok {
			continue // 覆盖表优先
		}
		if n.API != "" {
			out[id] = n.API
		}
	}
	return out, nil
}
