// Package httpapi 挂载 HTTP 路由。
package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/qclaw/dangerous/internal/avcall"
	"github.com/qclaw/dangerous/internal/bot"
	"github.com/qclaw/dangerous/internal/bot/extract"
	"github.com/qclaw/dangerous/internal/bot/learn"
	"github.com/qclaw/dangerous/internal/config"
	"github.com/qclaw/dangerous/internal/crypto"
	"github.com/qclaw/dangerous/internal/federation"
	"github.com/qclaw/dangerous/internal/fedsync"
	"github.com/qclaw/dangerous/internal/limiter"
	"github.com/qclaw/dangerous/internal/media"
	"github.com/qclaw/dangerous/internal/push"
	"github.com/qclaw/dangerous/internal/realtime"
	"github.com/qclaw/dangerous/internal/sensitive"
	"github.com/qclaw/dangerous/internal/store"
	"github.com/qclaw/dangerous/internal/ws"
)

// DBStateFunc 返回 "up" / "down"；nil 表示未配置数据库。
type DBStateFunc func(context.Context) string

// App 持有路由所需的全部依赖。
//
// v0.8.0 T01 新增字段均为「基础设施依赖」，全部可为 nil（无 DB / 单测 / 未配 KEK
// 的降级模式），NewRouter 与既有 12 条路由行为不受影响。T02/T03 会在此结构
// 继续追加 Replacer / Sync / 业务 handler 依赖，不改动本批已冻结的字段签名。
type App struct {
	Version    string
	Store      *store.Store        // 可能为 nil（无数据库模式）
	Phone      *crypto.PhoneCipher // 可能为 nil（未配 KEK 时注册/审批不可用）
	SessionTTL time.Duration
	DBState    DBStateFunc

	// 消息加密（独立 KEK）；本地对象存储；WS 连接池 / 票据 / 服务端；TTL 清理器。
	MsgCipher *crypto.MessageCipher
	Objects   *media.ObjectStore
	Hub       *ws.Hub
	Tickets   *ws.TicketBroker
	WsServer  *ws.WsServer
	Cleaner   *media.Cleaner

	// ── v0.8.0 T02/T03 追加字段（扩展，不改动 T01 已冻结的字段名 / 类型）──
	Replacer *sensitive.Replacer // 敏感词替换器（原子快照热更新）
	Limiter  *limiter.Limiter    // 搜索限流
	Images   *media.ImageProc    // 图片编解码 / EXIF / 缩放
	Sync     *realtime.Sync      // 上线补推 + 在线推送
	Config   config.Config       // 图片 TTL / 体积上限等只读参数

	// v0.14.0：Web Push 派发器。未配 VAPID 时为 nil 或 Enabled()==false，
	// 所有调用点都要按「可能不支持」处理，不得假设它一定发得出去。
	Push *push.Dispatcher

	// v0.44.0：发版播报器（启动时自动播一次 + 管理员接口手动重推）。
	// 为 nil（无 DB / 未配 VAPID / 单测）时 /admin/announce-version 返回 503。
	// 用具体类型而不是接口：push 不依赖 httpapi，引用它不会成环。
	Announcer *push.Announcer

	// v0.19.0：服务端内置 AI 机器人服务。未装配（无 DB / kill switch 关闭）时为 nil，
	// handleSendMessage 的旁路 Enqueue 与全部 /admin/bots 接口都按「可能不存在」处理。
	Bot *bot.Service

	// v0.51.0：学习条目（知识 + 记忆）数据层，与 bot.ServiceDeps.Learn 注入的是
	// **同一个实例**（运行时按它检索、后台按它增删查）。
	// nil（无 DB / 未迁移到 0041 / 单测）时 7 条接口一律 503 db_unavailable，
	// 而机器人照常回话 —— 只是 system 里没有知识与记忆块。
	Learn *learn.Store

	// v0.52.0：对话抽取配置数据层，与 bot.ServiceDeps.Extract 注入的是**同一个
	// 实例**（运行时按它读配置、后台按它改配置）。
	// nil（无 DB / 未迁移到 0042 / 单测）时 2 条接口一律 503 db_unavailable，
	// 而机器人照常回话 —— 只是不会自动沉淀记忆。
	Extract *extract.Store

	// v0.22.0：本节点 ed25519 私钥，常驻内存，**绝不落日志、绝不序列化**。
	// 为空表示密钥未加载（无 DB 开发模式 / 加载失败）——此时 /federation/manifest
	// 返回 503，而不是伪造一份没人能验过的清单：客户端拿到无法验签的清单
	// 会静默回退，故障就变成了「选点偶尔不灵」，比直接报错难查得多。
	NodePriv ed25519.PrivateKey

	// v0.23.0：入站 S2S 请求的重放校验器（进程内 nonce 表）。
	// 由 NewRouter 初始化；直接构造 App 的单测用它自己的实例。
	FedVerifier *federation.Verifier
	// v0.23.0：目录同步编排器。为 nil（未启用 / 无 DB / 无节点密钥）时
	// 管理接口返回 503，其余功能完全不受影响 —— 单节点部署本来就不需要它。
	//
	// 用具体类型而不是接口：fedsync 不依赖 httpapi，引用它不会成环；
	// 而 nil 接口值的坑（存了一个 nil 指针但接口不等于 nil）不值得踩一次。
	FedSync *fedsync.Syncer

	// v0.36.0：登录兜底拉取的节流闸（见 auth.go 的 pullDirectoryForLogin）。
	//
	// 为什么要节流：兜底是「本机查不到这个用户名 → 当场向对端要一次目录」，
	// 而它对**任何**用户名都会触发。不设闸，攻击者拿随机用户名刷 /login
	// 就能让我们按请求量放大成对每个节点各一次出站请求 —— 低延迟优化直接
	// 变成放大器。这里只允许每 loginPullMinGap 触发一次，其余请求走原来的 401。
	loginPullMu   sync.Mutex
	loginPullAt   time.Time
	loginPullBusy bool

	// v0.42.0：节点花名册的进程内缓存（15 秒 + singleflight）。
	// 零值可直接用；NewRouter 不需要初始化它。放这里而不是包级变量，
	// 是为了让单测各自拿到干净的缓存（包级缓存会让测试互相污染，
	// 表现为「单独跑过、一起跑挂」）。
	nodeDirCache nodeDirectoryCache

	// manifestSource 是**仅单测使用**的清单注入点：非 nil 时 currentManifest
	// 直接用它，绕开 store。
	//
	// 为什么需要它：花名册要按「多节点、部分不可达、含除名节点」来验证，
	// 而无 DB 运行时只能现场生成单节点清单。没有这个缝，那张最重要的
	// 降级行为（探测失败保留节点）就只能靠人工看日志确认。
	// 生产路径永远是 nil。
	manifestSource func(ctx context.Context) (federation.Manifest, error)

	// v0.39.0：通话编排。为 nil（AvEnabled=false / 无 DB）时 7 条通话接口
	// 一律 503 av_disabled，其余功能完全不受影响。
	//
	// 用具体类型而不是接口：avcall 不依赖 httpapi，引用它不会成环；
	// 而 nil 接口值的坑（存了 nil 指针但接口不等于 nil）不值得踩一次。
	Calls *avcall.Service

	// APKDir 是 /dl/ 的静态分发目录（安卓安装包 + 版本清单 latest.json）。
	//
	// v0.46.0：/dl/ 静态分发目录。为空表示未配置（通常是 env 漏了）——
	// 此时 handleDownload 一律 404 并打 Warn 日志，绝不退回「当前工作目录」，
	// 否则一个漏配的 env 会把进程 cwd 变成可下载目录。
	APKDir string
}

// loginPullMinGap 是兜底拉取的最小间隔。
//
// 500ms 的依据：真人连续输错密码的最短间隔约 1s；而两个人同时在一台新服务器
// 上登录同一个新注册账号的概率极低。真撞上了，第二个人最多再等 500ms 后的
// 下一次尝试 —— 这远好于把闸开成「每个请求一次」。
const loginPullMinGap = 500 * time.Millisecond

// NewRouter 组装全部路由。
func NewRouter(app *App) http.Handler {
	mux := http.NewServeMux()

	// v0.23.0：入站 S2S 的重放校验器，全进程一份（nonce 表必须共享）。
	if app.FedVerifier == nil {
		app.FedVerifier = federation.NewVerifier()
	}

	// 存活 / 就绪探针。
	mux.HandleFunc("GET /healthz", app.handleHealth)
	mux.HandleFunc("GET /api/healthz", app.handleHealth)
	mux.HandleFunc("GET /readyz", app.handleReady)
	mux.HandleFunc("GET /api/readyz", app.handleReady)

	// v0.21.0：站点备案信息（ICP / 公安联网备案）。
	// 🔴 读取**必须匿名**：登录页在未登录状态下就要展示备案号，鉴权会直接打不开。
	// 它只返回本来就要公开的备案号，写入侧另走 /admin/site/filing（仅管理员）。
	mux.HandleFunc("GET /api/v1/site/filing", app.handleGetSiteFiling)

	// v0.22.0：多节点联邦。两条都**匿名可读**——客户端要先拿到清单才知道该连谁，
	// 这个请求必然发生在拿到 token 之前；status 是选点打分依据，同理。
	// 它们只暴露公钥 / URL / 聚合负载，不含任何账号与会话信息。
	mux.HandleFunc("GET /api/v1/federation/manifest", app.handleFederationManifest)
	mux.HandleFunc("GET /api/v1/federation/status", app.handleFederationStatus)
	// v0.31.0：签发节点把新清单**推**过来，秒级生效（拉取仍是 60s 兜底）。
	// 🔴 必须签名：清单就是全网的信任根，谁能写它等于谁能接管网络。
	mux.HandleFunc("POST /api/v1/federation/manifest/apply", app.handleFederationManifestApply)
	// v0.32.0：加入联邦即降级 —— 请求方说「这个节点加入了」，降谁由接收方自己算
	// （账号的归属节点才知道谁是谁；在别人机器上改 replica 会被下一轮同步盖回去）。
	mux.HandleFunc("POST /api/v1/federation/demote-admins", app.handleFederationDemoteAdmins)
	// 选点探测的预检（跨源 GET 本不该预检，但自定义头一出现就会，见 handler 注释）。
	mux.HandleFunc("OPTIONS /api/v1/federation/manifest", app.handleFederationPreflight)
	mux.HandleFunc("OPTIONS /api/v1/federation/status", app.handleFederationPreflight)

	// v0.42.0：**节点**花名册（匿名只读）。签名清单里的节点列表 + 现场探测到的
	// 运行时状态，客户端「加载配置自动选点」与服务端「导出配置分发」共用这一个出口。
	//
	// 🔴 路径不是 /federation/directory —— 那个名字在本项目里已经固定指下面那条
	// **账号**目录同步接口（响应体含密码哈希，必须验签）。两条接口一个匿名一个
	// 必须签名，共用一个 URL 只有「覆盖注册」和「按请求头分派两种响应体」两种结局，
	// 前者丢功能、后者让配错头的对端静默解析失败。名字难听好过语义打架。
	mux.HandleFunc("GET /api/v1/federation/nodes", app.handleFederationNodes)
	mux.HandleFunc("OPTIONS /api/v1/federation/nodes", app.handleFederationPreflight)

	// v0.42.0：版本信息（匿名、no-store），客户端「检查更新」用。
	// 🔴 只做提示，任何鉴权路径都不得依据 min_client 拒绝服务（详见 version.go）。
	mux.HandleFunc("GET /api/v1/version", app.handleVersion)
	mux.HandleFunc("OPTIONS /api/v1/version", app.handleFederationPreflight)

	// v0.46.0：安卓安装包与版本清单的静态分发（见 dl.go）。
	//
	// 🔴 这里的**位置**是功能的一部分，不是风格问题：
	// 生产入口是 nginx，`location /dl/` 必须代理到本进程；而 nginx 里
	// `location /` 带着 `try_files $uri $uri/ /index.html`（SPA fallback）。
	// 只要 /dl/ 落进那个 location，`GET /dl/latest.json` 就会拿到 index.html
	// —— 客户端把它当「非法 JSON」静默降级，症状是「更新永远查不到」，
	// 而后端日志里一条请求都没有。所以：
	//   1) 本进程这一侧：/dl/ 必须是**显式路由**（这里），不能依赖任何兜底；
	//   2) nginx 那一侧：`location ^~ /dl/` 必须排在 `location /` 前面
	//      （^~ 前缀匹配胜过长前缀竞争，且不参与静态文件尝试）。
	// 两道任意一道缺失，都会退回「被 SPA fallback 接住」。
	//
	// HEAD 也要显式注册：下载器与部分 WebView 会先发 HEAD 探体积，
	// 只注册 GET 时 HEAD 会被 mux 判成 405，客户端据此认为「包不可用」。
	mux.HandleFunc("GET /dl/{file}", app.handleDownload)
	mux.HandleFunc("HEAD /dl/{file}", app.handleDownload)

	// v0.23.0：节点间目录同步。🔴 **必须签名**：响应体里含全部账号的密码哈希。
	// 匿名化它等于把整站的离线爆破素材放到公网上。
	mux.HandleFunc("GET /api/v1/federation/directory", app.handleFederationDirectory)

	// v0.28.0：群目录同步。🔴 同样必须签名 —— 响应体是「谁和谁在同一个群」的
	// 关系图加上完整成员名单，比消息内容更敏感（内容是密文，图谱不是）。
	mux.HandleFunc("GET /api/v1/federation/rooms", app.handleFederationRooms)

	// v0.33.0：公众号文章的增量声明。🔴 必须签名，而且这个端点返回的是
	// **解密后的正文** —— 它是本项目里唯一一个「签名通过就能拿到明文内容」
	// 的批量接口（消息走的是逐条推送）。所以它只在可信节点之间开放，
	// 节点身份完全由已签名清单决定。
	mux.HandleFunc("GET /api/v1/federation/articles", app.handleFederationArticles)

	// v0.35.0：朋友圈的三类事件（动态 / 评论 / 点赞）混在一页里。
	// 与文章一样是「签名通过就返回明文」，只对清单内的节点开放。
	mux.HandleFunc("GET /api/v1/federation/moments", app.handleFederationMoments)

	// v0.38.0：公众号互动（评论 / 点赞）单开一条通道。
	// 与 /federation/articles（正文）分开：正文一篇几十万字、互动一条几十字节，
	// 混在一条游标里会让「有人评论了」把整篇正文重拉一遍。
	mux.HandleFunc("GET /api/v1/federation/article-events", app.handleFederationArticleEvents)

	// v0.36.0：轻推。对端注册/审批完一个人，敲这里让我们**立刻**去拉目录，
	// 而不是等 60 秒的 ticker。🔴 必须验签：不验签的话谁都能让我们对着所有
	// 节点发起出站请求，是个免费的放大器。
	mux.HandleFunc("POST /api/v1/federation/notice", app.handleFederationNotice)

	// v0.30.0：群邀请的三个跨节点动作。三条都必须签名。
	//   room-invite        镜像节点把「邀请」转给归属节点执行（成员权威在那里）
	//   room-invite-handle 镜像节点把「接受/拒绝」转给归属节点执行
	//   room-invite-notify 归属节点请被邀请人所在节点点亮界面（只提示，不写库）
	mux.HandleFunc("POST /api/v1/federation/room-invite", app.handleFederationRoomInvite)
	mux.HandleFunc("POST /api/v1/federation/room-invite-handle", app.handleFederationRoomInviteHandle)
	mux.HandleFunc("POST /api/v1/federation/room-invite-notify", app.handleFederationRoomInviteNotify)

	// v0.24.0：跨节点消息投递。🔴 同样必须签名 —— 请求体里是**明文正文**。
	// 这也是本方案里唯一一处「正文离开源节点」的地方：TLS 之内是明文，
	// 落库前后两端都只存各自 KEK 加密的密文（详见 federation/wire.go 的说明）。
	mux.HandleFunc("POST /api/v1/federation/message", app.handleFederationMessage)
	mux.HandleFunc("POST /api/v1/federation/recall", app.handleFederationRecall)

	// v0.24.0：好友关系导出。🔴 也必须签名 —— 好友图谱是明文，
	// 而"谁能和谁说话"本身比消息内容更敏感（内容是密文，图谱不是）。
	mux.HandleFunc("GET /api/v1/federation/friendships", app.handleFederationFriendships)

	// v0.49.0：机器人配置导出。🔴 同样必须签名 —— 响应里带模型 API Key 的密文
	// 与人设正文的密文，而两端共享同一把 KEK，拿到它等于拿到明文。
	// 只导出本节点自己拥有的机器人（另一个节点复制来的副本不再吐回去）。
	mux.HandleFunc("GET /api/v1/federation/bots", app.handleFederationBots)

	// v0.53.0：学习条目（知识 + 记忆）导出。🔴 同样必须签名 —— 响应里是
	// body_cipher / title_cipher，而两端共享同一把 KEK、AAD 不含节点号，
	// 拿到它就等于拿到"这个人是做什么的、他住哪、他上週说了什么"。
	// 只导出本节点自己拥有的条目（复制来的副本不再吐回去，否则两边互相回声）。
	mux.HandleFunc("GET /api/v1/federation/learning", app.handleFederationLearning)

	// v0.24.0：好友事件（申请 / 同意 / 拒绝 / 撤销 / 解除）。同样必须签名。
	// 没有它，两个节点上的人永远加不上好友 —— 而"加不上好友"会让整套
	// 消息互通变成没用的东西（消息通道只在好友之间才开）。
	mux.HandleFunc("POST /api/v1/federation/friend-event", app.handleFederationFriendEvent)

	// v0.25.0：跨节点会话交接。签发要登录态（我得知道你是谁），
	// 兑换必须匿名（兑换发生在**另一个 origin**，那里没有本节点的 token）。
	// 🔴 兑换的安全性全部来自票上的节点签名 + jti 一次性，不来自「谁知道票」。
	mux.HandleFunc("POST /api/v1/session/switch-ticket", app.withAccount(app.handleIssueSwitchTicket))
	mux.HandleFunc("POST /api/v1/session/switch", app.handleRedeemSwitchTicket)

	// 认证。
	mux.HandleFunc("POST /api/v1/register", app.handleRegister)
	mux.HandleFunc("POST /api/v1/login", app.handleLogin)
	mux.HandleFunc("POST /api/v1/logout", app.withAccount(app.handleLogout))
	mux.HandleFunc("POST /api/v1/change-password", app.withAccount(app.handleChangePassword))
	mux.HandleFunc("GET /api/v1/me", app.withAccount(app.handleMe))
	// 个人资料与二维码名片（均需登录）。
	mux.HandleFunc("PATCH /api/v1/me/profile", app.withAccount(app.handleUpdateProfile))
	mux.HandleFunc("GET /api/v1/me/qrcode", app.withAccount(app.handleMyQrcode))

	// 审批（管理员 + 审批员）。
	mux.HandleFunc("GET /api/v1/admin/pending", app.withApprover(app.handleAdminPending))
	mux.HandleFunc("POST /api/v1/admin/review", app.withApprover(app.handleAdminReview))
	// 角色管理（仅管理员）。
	mux.HandleFunc("POST /api/v1/admin/set-role", app.withAdmin(app.handleSetRole))

	// v0.8.0 实时通道：票据签发走 Bearer 鉴权；Upgrade 走一次性 ticket。
	mux.HandleFunc("POST /api/v1/ws/ticket", app.withAccount(app.handleWsTicket))
	mux.HandleFunc("GET /api/v1/ws", app.handleWsUpgrade)

	// ── T02/B1–B8：搜索 / 隐私 / 好友 ──
	mux.HandleFunc("POST /api/v1/users/search", app.withAccount(app.handleUsersSearch))
	mux.HandleFunc("GET /api/v1/me/privacy", app.withAccount(app.handleGetPrivacy))
	mux.HandleFunc("PATCH /api/v1/me/privacy", app.withAccount(app.handlePatchPrivacy))
	mux.HandleFunc("GET /api/v1/friends", app.withAccount(app.handleListFriends))
	mux.HandleFunc("GET /api/v1/friend-requests", app.withAccount(app.handleListFriendRequests))
	mux.HandleFunc("POST /api/v1/friend-requests", app.withAccount(app.handleCreateFriendRequest))
	mux.HandleFunc("POST /api/v1/friend-requests/{id}/accept", app.withAccount(app.handleAcceptFriendRequest))
	mux.HandleFunc("POST /api/v1/friend-requests/{id}/reject", app.withAccount(app.handleRejectFriendRequest))
	mux.HandleFunc("POST /api/v1/friend-requests/{id}/cancel", app.withAccount(app.handleCancelFriendRequest))
	mux.HandleFunc("DELETE /api/v1/friends/{id}", app.withAccount(app.handleDeleteFriend))
	// v0.9.0：好友备注名（只改自己这一侧，alias 为空串即清除）。
	mux.HandleFunc("PATCH /api/v1/friends/{id}", app.withAccount(app.handleSetFriendAlias))

	// ── T02/B5–B6：消息 / 会话 / 历史 / ACK / 设备 ──
	mux.HandleFunc("POST /api/v1/messages", app.withAccount(app.handleSendMessage))
	// v0.13.0：撤回（2 分钟窗口，仅发送者）。
	mux.HandleFunc("POST /api/v1/messages/{message_id}/recall", app.withAccount(app.handleRecallMessage))
	mux.HandleFunc("GET /api/v1/conversations", app.withAccount(app.handleConversations))
	// v0.13.0：会话偏好（置顶 / 免打扰）。只影响本人视图，与管理员禁言无关。
	mux.HandleFunc("POST /api/v1/conversations/prefs", app.withAccount(app.handleSetConversationPref))
	// v0.9.1：会话已读上报（进会话 / 正在看的会话收到新消息时调用）。
	mux.HandleFunc("POST /api/v1/conversations/read", app.withAccount(app.handleMarkConversationRead))
	mux.HandleFunc("GET /api/v1/messages/history", app.withAccount(app.handleMessageHistory))
	mux.HandleFunc("POST /api/v1/messages/ack", app.withAccount(app.handleMessageAck))
	mux.HandleFunc("GET /api/v1/devices", app.withAccount(app.handleListDevices))
	mux.HandleFunc("DELETE /api/v1/devices/{id}", app.withAccount(app.handleDeleteDevice))

	// ── v0.14.0：Web Push（浏览器推送）──
	// 只管理「这台浏览器是否订阅」，真正的投递在消息落库后异步派发。
	mux.HandleFunc("GET /api/v1/push/config", app.withAccount(app.handlePushConfig))
	mux.HandleFunc("POST /api/v1/push/subscribe", app.withAccount(app.handlePushSubscribe))
	mux.HandleFunc("POST /api/v1/push/unsubscribe", app.withAccount(app.handlePushUnsubscribe))
	// 自测通知：跨 ECDH/HKDF/GCM/VAPID/厂商推送五段链路，点一下就知道哪段断了。
	mux.HandleFunc("POST /api/v1/push/test", app.withAccount(app.handlePushTest))
	// v0.44.0：手动触发一次「新版本已发布」播报（仅管理员）。
	// 启动时会自动播一次；这条路由只用于**重推**（上一次抢到了播报权却一条都没发出去），
	// 即使 version_announcements 里已有该版本，这里也照样真发一遍。
	mux.HandleFunc("POST /api/v1/admin/announce-version", app.withAdmin(app.handleAdminAnnounceVersion))

	// ── T02/B7：聊天群 / 邀请 / 成员 / 解散 ──
	// v0.38.4：凡「改了群」的入口一律走 withRoomNudge —— 成功后请全网立刻来拉一轮。
	// 否则镜像节点要等 60 秒 ticker，而这段时间它在自己的前置检查里还不认你是成员。
	mux.HandleFunc("POST /api/v1/rooms", app.withRoomNudge(app.handleCreateRoom))
	mux.HandleFunc("GET /api/v1/rooms", app.withAccount(app.handleListRooms))
	mux.HandleFunc("GET /api/v1/rooms/{id}", app.withAccount(app.handleGetRoom))
	// v0.9.0：改群名（房主 / 站点管理员）。此前建房打错字只能解散重建。
	mux.HandleFunc("PATCH /api/v1/rooms/{id}", app.withRoomNudge(app.handlePatchRoom))
	mux.HandleFunc("POST /api/v1/rooms/{id}/invitations", app.withRoomNudge(app.handleInviteRoom))
	// v0.9.1：邀请候选人搜索（昵称模糊 / 账号前缀 / 手机号精确，好友优先）。
	mux.HandleFunc("POST /api/v1/rooms/{id}/invite-search", app.withAccount(app.handleRoomInviteSearch))
	mux.HandleFunc("GET /api/v1/room-invitations", app.withAccount(app.handleListRoomInvitations))
	mux.HandleFunc("POST /api/v1/room-invitations/{id}/accept", app.withRoomNudge(app.handleAcceptRoomInvitation))
	mux.HandleFunc("POST /api/v1/room-invitations/{id}/reject", app.withRoomNudge(app.handleRejectRoomInvitation))
	mux.HandleFunc("POST /api/v1/rooms/{id}/leave", app.withRoomNudge(app.handleLeaveRoom))
	mux.HandleFunc("DELETE /api/v1/rooms/{id}/members/{account_id}", app.withRoomNudge(app.handleRemoveRoomMember))
	// v0.20.0：群成员轻量搜索（前端 @ 选择器用）。限流 + 强制分页，绝不吐全量成员。
	mux.HandleFunc("GET /api/v1/rooms/{id}/members", app.withAccount(app.handleSearchRoomMembers))
	// v0.13.0：群管理员设置 / 取消（仅群主）。role 只接受 admin / member。
	mux.HandleFunc("POST /api/v1/rooms/{id}/members/{account_id}/role", app.withRoomNudge(app.handleSetRoomMemberRole))
	mux.HandleFunc("POST /api/v1/rooms/{id}/transfer", app.withRoomNudge(app.handleTransferRoom))
	mux.HandleFunc("POST /api/v1/rooms/{id}/dissolve", app.withRoomNudge(app.handleDissolveRoom))
	// v0.9.0：群头像（群主可改，登录可见）。
	mux.HandleFunc("POST /api/v1/rooms/{id}/avatar", app.withRoomNudge(app.handleUploadRoomAvatar))
	mux.HandleFunc("GET /api/v1/room-avatars/{object_key}", app.withAccount(app.handleGetRoomAvatar))

	// ── v0.10.0：朋友圈 ──
	// 时间线：不带 author_id 是自己+好友，带 author_id 是某人主页（可见性在 SQL 层过滤）。
	mux.HandleFunc("GET /api/v1/moments", app.withAccount(app.handleListMoments))
	mux.HandleFunc("POST /api/v1/moments", app.withAccount(app.handleCreateMoment))
	// 图片上传先于 /moments/{id} 注册，避免 {id} 通配吃掉 images 段。
	mux.HandleFunc("POST /api/v1/moments/images", app.withAccount(app.handleUploadMomentImage))
	mux.HandleFunc("DELETE /api/v1/moments/{id}", app.withAccount(app.handleDeleteMoment))
	mux.HandleFunc("POST /api/v1/moments/{id}/like", app.withAccount(app.handleToggleMomentLike))
	mux.HandleFunc("POST /api/v1/moments/{id}/comments", app.withAccount(app.handleAddMomentComment))
	mux.HandleFunc("DELETE /api/v1/moments/{id}/comments/{comment_id}", app.withAccount(app.handleDeleteMomentComment))
	// v0.11.0：朋友圈封面（本人读写；封面图按对象键下发，登录可见）。
	mux.HandleFunc("GET /api/v1/me/moments-cover", app.withAccount(app.handleGetMyCover))
	mux.HandleFunc("POST /api/v1/me/moments-cover", app.withAccount(app.handleUploadCover))
	mux.HandleFunc("DELETE /api/v1/me/moments-cover", app.withAccount(app.handleDeleteCover))
	mux.HandleFunc("GET /api/v1/covers/{object_key}", app.withAccount(app.handleGetCover))

	// ── v0.33.0：公众号（P5-3）──
	// 列表与详情：全体会员可读（草稿只有作者、被下架只有作者与管理员）。
	mux.HandleFunc("GET /api/v1/articles", app.withAccount(app.handleListArticles))
	mux.HandleFunc("POST /api/v1/articles", app.withAccount(app.handleCreateArticle))
	// 图片上传先于 /articles/{id} 注册，避免 {id} 通配吃掉 images 段。
	mux.HandleFunc("POST /api/v1/articles/images", app.withAccount(app.handleUploadArticleImage))
	mux.HandleFunc("GET /api/v1/articles/{id}", app.withAccount(app.handleGetArticle))
	mux.HandleFunc("PATCH /api/v1/articles/{id}", app.withAccount(app.handleUpdateArticle))
	mux.HandleFunc("DELETE /api/v1/articles/{id}", app.withAccount(app.handleDeleteArticle))
	// 下架 / 恢复：只有 admin（handler 内判角色，approver 会收到明确的 403）。
	mux.HandleFunc("POST /api/v1/articles/{id}/takedown", app.withAccount(app.handleTakedownArticle))
	// v0.38.0：评论与点赞。评论的删除路径带 comment_id，必须单独注册，
	// 否则 {id} 通配会把 {id}/{comment_id} 整段吃掉。
	mux.HandleFunc("POST /api/v1/articles/{id}/like", app.withAccount(app.handleToggleArticleLike))
	mux.HandleFunc("GET /api/v1/articles/{id}/comments", app.withAccount(app.handleListArticleComments))
	mux.HandleFunc("POST /api/v1/articles/{id}/comments", app.withAccount(app.handleAddArticleComment))
	mux.HandleFunc("DELETE /api/v1/articles/{id}/comments/{comment_id}",
		app.withAccount(app.handleDeleteArticleComment))

	// ── T02/B8：头像 / 图片（multipart，绕开 decodeJSON 1 MiB）──
	mux.HandleFunc("POST /api/v1/me/avatar", app.withAccount(app.handleUploadAvatar))
	mux.HandleFunc("GET /api/v1/avatars/{object_key}", app.withAccount(app.handleGetAvatar))
	mux.HandleFunc("POST /api/v1/images", app.withAccount(app.handleUploadImage))
	mux.HandleFunc("GET /api/v1/images/probe", app.withAccount(app.handleProbeImage))
	mux.HandleFunc("GET /api/v1/images/{blob_id}", app.withAccount(app.handleGetImage))
	// v0.39.0 语音消息上传。下载**复用** GET /images/{blob_id} —— 不是省事，
	// 而是刻意让语音与图片共用同一条密文/TTL/跨节点懒拉管线（架构 §2.5）。
	mux.HandleFunc("POST /api/v1/voices", app.withAccount(app.handleUploadVoice))

	// ── v0.39.0：1v1 通话 ──
	// 一次拿齐「服务端开关 + 短期 TURN 凭证」。开关与凭证必须同时生效，
	// 分两个接口会出现「开关说开了、凭证还是关着时的空表」。
	mux.HandleFunc("GET /api/v1/av/config", app.withAccount(app.handleGetAVConfig))
	// 发起与信令。上行走 REST 不走 WS：WS 是单向推送，而「幽灵呼叫 = 0」
	// 要求发起必须**同步**拿到裁决（对方在不在线 / 忙不忙）。
	mux.HandleFunc("POST /api/v1/calls", app.withAccount(app.handleCreateCall))
	mux.HandleFunc("POST /api/v1/calls/{call_id}/signal", app.withAccount(app.handleCallSignal))
	// 通话记录（会话页派生提示条的数据源，架构 §2.7）。
	mux.HandleFunc("GET /api/v1/calls/sessions", app.withAccount(app.handleListCallSessions))
	// 中继用量聚合。只读、仅 admin、不写审计、不做拦截（Q8）。
	mux.HandleFunc("GET /api/v1/admin/calls/relay-usage", app.withAdmin(app.handleAdminRelayUsage))
	// 跨节点信令。🔴 必须签名，且**永远回 200 + 裁决体**（见 handler 注释）。
	mux.HandleFunc("POST /api/v1/federation/call/signal", app.handleFederationCallSignal)

	// ── T03/C2–C6：管理后台 ──
	mux.HandleFunc("GET /api/v1/admin/users", app.withApprover(app.handleAdminListUsers))
	mux.HandleFunc("POST /api/v1/admin/users/{id}/soft-delete", app.withAdmin(app.handleSoftDeleteUser))
	mux.HandleFunc("POST /api/v1/admin/users/{id}/restore", app.withAdmin(app.handleRestoreUser))
	mux.HandleFunc("POST /api/v1/admin/users/{id}/hard-delete", app.withAdmin(app.handleHardDeleteUser))
	// v0.13.0：管理员重置密码（忘记密码的唯一通道：无短信/邮件，走人工）。
	mux.HandleFunc("POST /api/v1/admin/users/{id}/reset-password", app.withAdmin(app.handleAdminResetPassword))
	// 单房间禁言允许 admin / 房主 / 房管（非全局 admin 亦可），故用 withAccount +
	// handler 内显式鉴权；approver 一律 403（C5）。
	mux.HandleFunc("POST /api/v1/admin/mutes", app.withAccount(app.handleCreateMute))
	mux.HandleFunc("DELETE /api/v1/admin/mutes/{id}", app.withAdmin(app.handleDeleteMute))
	mux.HandleFunc("GET /api/v1/admin/mutes", app.withAdmin(app.handleListMutes))
	mux.HandleFunc("GET /api/v1/admin/sensitive-words", app.withAdmin(app.handleListTerms))
	mux.HandleFunc("POST /api/v1/admin/sensitive-words", app.withAdmin(app.handleCreateTerm))
	mux.HandleFunc("POST /api/v1/admin/sensitive-words/preview", app.withAdmin(app.handlePreviewTerms))
	mux.HandleFunc("POST /api/v1/admin/sensitive-words/import-preset", app.withAdmin(app.handleImportPreset))
	mux.HandleFunc("POST /api/v1/admin/sensitive-words/import", app.withAdmin(app.handleImportTerms))
	mux.HandleFunc("GET /api/v1/admin/sensitive-words/export", app.withAdmin(app.handleExportTerms))
	mux.HandleFunc("GET /api/v1/admin/sensitive-words/categories", app.withAdmin(app.handleListTermCategories))
	mux.HandleFunc("PATCH /api/v1/admin/sensitive-words/{id}", app.withAdmin(app.handleUpdateTerm))
	mux.HandleFunc("DELETE /api/v1/admin/sensitive-words/{id}", app.withAdmin(app.handleDeleteTerm))
	mux.HandleFunc("POST /api/v1/admin/sensitive-words/{id}/toggle", app.withAdmin(app.handleToggleTerm))
	mux.HandleFunc("GET /api/v1/admin/audit", app.withAdmin(app.handleListAudit))
	mux.HandleFunc("GET /api/v1/admin/messages", app.withAdmin(app.handleAdminMessages))
	mux.HandleFunc("GET /api/v1/admin/images/{blob_id}", app.withAdmin(app.handleAdminGetImage))

	// ── v0.19.0：服务端内置 AI 机器人（§7，14 个接口，全部 withAdmin）──
	// 注意 /admin/bots/settings 必须注册在 /admin/bots/{id} 之前，
	// Go 1.22 ServeMux 会优先匹配更具体的字面量段（settings 不会被当成 id）。
	mux.HandleFunc("GET /api/v1/admin/bots/settings", app.withAdmin(app.handleAdminGetBotSettings))
	mux.HandleFunc("PATCH /api/v1/admin/bots/settings", app.withAdmin(app.handleAdminPatchBotSettings))
	mux.HandleFunc("GET /api/v1/admin/bots", app.withAdmin(app.handleAdminListBots))
	mux.HandleFunc("POST /api/v1/admin/bots", app.withAdmin(app.handleAdminCreateBot))
	// ── v0.47.0 / P1：角色卡 7 条（§5.5，全部 withAdmin、全部留痕）──
	// 🔴 必须注册在 GET /admin/bots/{id} **之前**，与上面 settings 那两条同理：
	// 这几条都是 /admin/bots/{id}/personas… 前缀，先注册具体前缀能避免
	// 「{id} 段吃掉后半截」这类路由歧义在改动接口时突然出现（Go 1.22 的
	// ServeMux 目前会选更具体的模式，但依赖它的隐含规则不如把顺序写死）。
	mux.HandleFunc("POST /api/v1/admin/bots/{id}/personas/preview",
		app.withAdmin(app.handleAdminPersonaPreview))
	mux.HandleFunc("GET /api/v1/admin/bots/{id}/personas",
		app.withAdmin(app.handleAdminPersonaList))
	mux.HandleFunc("POST /api/v1/admin/bots/{id}/personas",
		app.withAdmin(app.handleAdminPersonaImport))
	mux.HandleFunc("GET /api/v1/admin/bots/{id}/personas/{persona_id}",
		app.withAdmin(app.handleAdminPersonaGet))
	mux.HandleFunc("POST /api/v1/admin/bots/{id}/personas/{persona_id}/activate",
		app.withAdmin(app.handleAdminPersonaActivate))
	mux.HandleFunc("DELETE /api/v1/admin/bots/{id}/personas/{persona_id}",
		app.withAdmin(app.handleAdminPersonaDelete))
	mux.HandleFunc("GET /api/v1/admin/bots/{id}/personas/{persona_id}/export",
		app.withAdmin(app.handleAdminPersonaExport))
	// ── v0.48.0：机器人头像 2 条（同样必须在 GET /admin/bots/{id} 之前）──
	// 两条都是 /admin/bots/{id}/avatar 前缀，顺序理由与上面 persona 那批完全相同。
	mux.HandleFunc("POST /api/v1/admin/bots/{id}/avatar",
		app.withAdmin(app.handleAdminBotAvatarUpload))
	mux.HandleFunc("DELETE /api/v1/admin/bots/{id}/avatar",
		app.withAdmin(app.handleAdminBotAvatarDelete))
	// ── v0.51.0：学习条目 7 条（迁移 0041，全部 withAdmin、全部留痕）──
	// 🔴 同样必须注册在 GET /admin/bots/{id} **之前**：全部是 /admin/bots/{id}/learning…
	// 前缀，把具体前缀写在前面，就不必依赖 ServeMux「更具体优先」的隐含规则。
	// 顺序再细一层：`/learning` 与 `/learning/import`、`/learning/search`、`/learning/stats`
	// 都是字面量段，`/learning/{item_id}` 带通配 —— 先注册字面量，
	// 免得将来改接口时 {item_id} 吃掉 import / search / stats。
	mux.HandleFunc("POST /api/v1/admin/bots/{id}/learning/import",
		app.withAdmin(app.handleAdminLearningImport))
	mux.HandleFunc("POST /api/v1/admin/bots/{id}/learning/search",
		app.withAdmin(app.handleAdminLearningSearch))
	mux.HandleFunc("GET /api/v1/admin/bots/{id}/learning/stats",
		app.withAdmin(app.handleAdminLearningStats))
	mux.HandleFunc("GET /api/v1/admin/bots/{id}/learning",
		app.withAdmin(app.handleAdminLearningList))
	mux.HandleFunc("POST /api/v1/admin/bots/{id}/learning",
		app.withAdmin(app.handleAdminLearningCreate))
	mux.HandleFunc("GET /api/v1/admin/bots/{id}/learning/{item_id}",
		app.withAdmin(app.handleAdminLearningGet))
	mux.HandleFunc("DELETE /api/v1/admin/bots/{id}/learning/{item_id}",
		app.withAdmin(app.handleAdminLearningDelete))
	// ── v0.52.0：对话抽取配置 2 条（迁移 0042，全部 withAdmin、全部留痕）──
	// 🔴 同样必须在 GET /admin/bots/{id} **之前**：两条都是
	// /admin/bots/{id}/extract 前缀。这里只有字面量段，没有通配，
	// 但仍然按同一顺序规则摆放 —— 与 learning 那批保持一致，避免下次加
	// `/extract/{something}` 时踩到同样的坑。
	mux.HandleFunc("GET /api/v1/admin/bots/{id}/extract",
		app.withAdmin(app.handleAdminExtractGet))
	mux.HandleFunc("PUT /api/v1/admin/bots/{id}/extract",
		app.withAdmin(app.handleAdminExtractUpdate))
	mux.HandleFunc("GET /api/v1/admin/bots/{id}", app.withAdmin(app.handleAdminGetBot))
	mux.HandleFunc("PATCH /api/v1/admin/bots/{id}", app.withAdmin(app.handleAdminUpdateBot))
	mux.HandleFunc("DELETE /api/v1/admin/bots/{id}", app.withAdmin(app.handleAdminDeleteBot))
	mux.HandleFunc("PUT /api/v1/admin/bots/{id}/slots/{slot}", app.withAdmin(app.handleAdminUpsertBotSlot))
	mux.HandleFunc("DELETE /api/v1/admin/bots/{id}/slots/{slot}", app.withAdmin(app.handleAdminDeleteBotSlot))
	mux.HandleFunc("POST /api/v1/admin/bots/{id}/primary", app.withAdmin(app.handleAdminBotPrimary))
	mux.HandleFunc("POST /api/v1/admin/bots/{id}/enable", app.withAdmin(app.handleAdminBotEnable))
	mux.HandleFunc("POST /api/v1/admin/bots/{id}/disable", app.withAdmin(app.handleAdminBotDisable))
	mux.HandleFunc("POST /api/v1/admin/bots/{id}/slots/{slot}/test", app.withAdmin(app.handleAdminBotTestConnection))
	mux.HandleFunc("GET /api/v1/admin/bots/{id}/calls", app.withAdmin(app.handleAdminBotCalls))

	// v0.21.0：站点备案信息写入（仅管理员，留痕 site_filing_update）。
	mux.HandleFunc("PUT /api/v1/admin/site/filing", app.withAdmin(app.handleAdminUpdateSiteFiling))

	// ── v0.23.0：联邦节点管理（仅管理员，全部留痕）──
	// 这一组是「配置文件」的人工入口：加节点 = 改清单 + 递增 rev，其余节点下一轮自动采纳。
	mux.HandleFunc("GET /api/v1/admin/federation/nodes", app.withAdmin(app.handleAdminListNodes))
	mux.HandleFunc("POST /api/v1/admin/federation/probe", app.withAdmin(app.handleAdminProbeNode))
	mux.HandleFunc("POST /api/v1/admin/federation/nodes", app.withAdmin(app.handleAdminAddNode))
	mux.HandleFunc("DELETE /api/v1/admin/federation/nodes/{node}", app.withAdmin(app.handleAdminRemoveNode))
	mux.HandleFunc("POST /api/v1/admin/federation/publish", app.withAdmin(app.handleAdminPublishManifest))
	// v0.32.0：把某台邻居的管理员降级（加入时自动调一次，这里是补做入口）；
	// 以及把本节点原创的历史消息补推给所有邻居（换台机器登录不能是空的）。
	mux.HandleFunc("POST /api/v1/admin/federation/nodes/{node}/demote-admins",
		app.withAdmin(app.handleAdminDemoteNodeAdmins))
	mux.HandleFunc("POST /api/v1/admin/federation/backfill",
		app.withAdmin(app.handleAdminBackfillMessages))
	mux.HandleFunc("POST /api/v1/admin/federation/sync", app.withAdmin(app.handleAdminForceSync))
	// v0.26.2：强制同步改异步（202 + 轮询）。这条只读，供前端看进度。
	mux.HandleFunc("GET /api/v1/admin/federation/sync/status", app.withAdmin(app.handleAdminSyncStatus))
	// v0.27.0：图片字节回源（S2S，节点级鉴权；用户级鉴权在接收端）。
	// 返回的是原始字节而不是 JSON —— 多套一层 base64 只是白白多 33% 流量。
	mux.HandleFunc("GET /api/v1/federation/blobs/{blob_id}", app.handleFederationBlob)
	// v0.34.0：头像 / 封面字节。与上面同一条取舍（传原始字节、节点级鉴权），
	// 但对象不同：头像没有 image_blobs 行、没有 TTL，所以是独立通道。
	mux.HandleFunc("GET /api/v1/federation/accountmedia/{account_id}/{kind}/{object_key}",
		app.handleFederationAccountMedia)

	return mux
}

// accountView 是脱敏后的账号视图：绝不含密码哈希、手机号密文/哈希。
// avatar_object 只是对象存储的键（不暴露访问地址/凭据），可安全下发。
type accountView struct {
	ID           int64   `json:"id"`
	Username     string  `json:"username"`
	Nickname     string  `json:"nickname"`
	Gender       *int16  `json:"gender"`
	AvatarObject *string `json:"avatar_object"`
	Status       string  `json:"status"`
	Role         string  `json:"role"`
	IsAdmin      bool    `json:"is_admin"` // 兼容旧字段，等价 role == "admin"
}

func viewAccount(a store.Account) accountView {
	return accountView{
		ID:           a.ID,
		Username:     a.Username,
		Nickname:     a.Nickname,
		Gender:       a.Gender,
		AvatarObject: a.AvatarObject,
		Status:       a.Status,
		Role:         a.Role,
		IsAdmin:      a.IsAdmin(),
	}
}

// ── 鉴权中间件 ──────────────────────────────────────────────

// accountHandler 是已通过鉴权的处理函数，ctx 已注入账号。
type accountHandler func(http.ResponseWriter, *http.Request, store.Account)

// withAccount 校验 Bearer token，把账号传给下一层。
func (app *App) withAccount(next accountHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		if token == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "缺少认证令牌")
			return
		}
		if app.Store == nil {
			writeError(w, http.StatusServiceUnavailable, "db_unavailable", "数据库未配置")
			return
		}
		sum := sha256.Sum256([]byte(token))
		a, err := app.Store.GetAccountBySession(r.Context(), sum[:])
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "认证无效或已过期")
			return
		}
		// 🔴 v0.38.5：这里原来是 `if a.Status == "disabled"`。
		//
		// 会话状态只有四种（0001 的 CHECK）：pending / active / rejected / disabled。
		// 写成黑名单，只拦 disabled 的话，**pending 与 rejected 的账号一样能拿到
		// 令牌、能用全部接口** —— 审批还没通过的人、被驳回的人，只要手上有一枚
		// 会话令牌（注册即发，或历史遗留）就能正常使用。这是一条「白名单才对」
		// 的判断，写成黑名单就必然漏。
		//
		// 但错误码不能统一：前端与运维脚本按 `"disabled"` 这个码判「已被封禁」，
		// 改了会让封禁提示变成一句陌生的「账号当前不可用」。所以 disabled 分支
		// 原样保留，其余非 active 状态走新的 "inactive"。
		if a.Status != "active" {
			if a.Status == "disabled" {
				writeError(w, http.StatusForbidden, "disabled", "账号已被封禁")
				return
			}
			writeError(w, http.StatusForbidden, "inactive", "账号当前不可用，请联系管理员")
			return
		}
		// B1：软删账号一律视为认证无效（GetAccountBySession 已在 SQL 层过滤，
		// 这里再兜底一层，防止任何残留会话 / 缓存绕过）。
		if a.DeletedAt != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "认证无效或已过期")
			return
		}
		next(w, r, a)
	}
}

// withAdmin 在 withAccount 之上再校验管理员身份。
func (app *App) withAdmin(next accountHandler) http.HandlerFunc {
	return app.withAccount(func(w http.ResponseWriter, r *http.Request, a store.Account) {
		if !a.IsAdmin() {
			writeError(w, http.StatusForbidden, "forbidden", "需要管理员权限")
			return
		}
		next(w, r, a)
	})
}

// withApprover 在 withAccount 之上校验审批权限（管理员或审批员）。
func (app *App) withApprover(next accountHandler) http.HandlerFunc {
	return app.withAccount(func(w http.ResponseWriter, r *http.Request, a store.Account) {
		if !a.CanApprove() {
			writeError(w, http.StatusForbidden, "forbidden", "需要审批权限")
			return
		}
		next(w, r, a)
	})
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	return ""
}

// ── 通用写响应 ──────────────────────────────────────────────

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Error: errorDetail{Code: code, Message: message}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// decodeJSON 限制请求体 1 MiB 并解析 JSON；失败时已写响应。
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求体格式错误")
		return false
	}
	return true
}
