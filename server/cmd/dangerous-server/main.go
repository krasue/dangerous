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
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/qclaw/dangerous/internal/bot"
	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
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
	} else {
		slog.Warn("DANGEROUS_DB_DSN not set, running without database")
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
		if err := seedAdmin(ctx, db, phone, cfg.AdminUsername, cfg.AdminPassword); err != nil {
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
	}

	// B6：上线补推器实现冻结的 ws.EventHandler；buildMessageViews 由 httpapi 注入，
	// 避免 realtime → httpapi 的循环依赖。挂到 WsServer 后握手即触发 sync_start/batch/end。
	syncer := realtime.NewSync(hub, db, msgCipher, app.BuildMessageViews,
		realtime.SyncConfig{WindowDays: cfg.SyncWindowDays, BatchLimit: cfg.SyncBatchLimit},
		slog.Default())
	app.Sync = syncer
	wsServer.SetEventHandler(syncer)

	// ── v0.19.0：服务端内置 AI 机器人 ─────────────────────────
	// 必须在 app.Sync = syncer 之后装配（BotService 依赖 Sync / Hub / Store / MsgCipher）。
	// 依赖注入避免 bot → httpapi 循环：Build 用 app.BuildMessageViews，Chat/Cipher/Hub
	// 直接复用既有实例；http.Server 超时参数一律不动（N1 靠完全异步规避）。
	var botService *bot.Service
	if cfg.BotEnabled && db != nil && msgCipher != nil {
		botStore := bot.NewStore(db.DB(), msgCipher)
		botService = bot.NewService(bot.ServiceDeps{
			Store:  botStore,
			Chat:   db,
			Cipher: msgCipher,
			Sync:   syncer,
			Hub:    hub,
			Build:  app.BuildMessageViews,
			Config: cfg,
			Logger: slog.Default(),
		})
		app.Bot = botService
		slog.Info("AI 机器人子系统已启用", "queue_size", cfg.BotQueueSize)
	} else {
		// kill switch / 无 DB / 未配消息 KEK：机器人完全停机，真人链路零影响。
		slog.Info("AI 机器人子系统未启用",
			"enabled", cfg.BotEnabled, "database", db != nil, "message_kek", msgCipher != nil)
	}

	// v0.14.0：Web Push。VAPID 未配置（或配置不合法）时 dispatcher 保持
	// Enabled()==false，前端不展示开关、后端不派发，其余功能完全不受影响。
	var webPush *push.Dispatcher
	if v, verr := push.NewVAPID(cfg.VAPIDPublicKey, cfg.VAPIDPrivateKey, cfg.VAPIDSubject); verr == nil {
		webPush = push.NewDispatcher(db, hub, push.NewSender(v, slog.Default()), slog.Default())
	} else {
		// 只记录「未启用」这一事实，绝不打印任何密钥片段。
		slog.Info("Web Push 未启用", "reason", verr)
	}
	app.Push = webPush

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

// seedAdmin 在尚无管理员时创建一个 active + is_admin + 首登改密 的账号。
// 管理员 seed 不经过注册校验，手机号用占位值加密（正式账号可后续补录）。
func seedAdmin(ctx context.Context, db *store.Store, phone *crypto.PhoneCipher, username, password string) error {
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
	})
	if err != nil {
		return err
	}
	if created {
		slog.Info("seeded initial admin", "username", username)
	}
	return nil
}
