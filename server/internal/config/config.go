// Package config 集中读取进程配置。
//
// 🔴 生产凭据（数据库 DSN、对象存储密钥、管理员初始口令等）一律由环境变量
// 或外部密钥管理注入，绝不写入本仓库、快照或日志。
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// v0.8.0 密钥分离相关的哨兵错误。错误信息只描述冲突类型，绝不携带密钥内容。
var (
	// ErrMessageKEKMissing 表示未配置 DANGEROUS_MESSAGE_KEK，IM 消息加密功能降级。
	ErrMessageKEKMissing = errors.New("message KEK is not configured")
	// ErrPhoneKEKMissing 表示未配置 DANGEROUS_PHONE_KEK（沿用既有手机号功能降级语义）。
	ErrPhoneKEKMissing = errors.New("phone KEK is not configured")
	// ErrMessageKEKConflict 表示消息 KEK 与手机号 KEK 相同，必须终止启动。
	ErrMessageKEKConflict = errors.New("message KEK must differ from phone KEK")
)

// Config 是后端进程当前所需的全部配置。
type Config struct {
	Addr       string
	Version    string
	LogLevel   slog.Level
	DBDSN      string
	DBMaxConns int32
	DBMinConns int32
	DBTimeout  time.Duration

	// MinClient 是「建议的最低客户端版本」（DANGEROUS_MIN_CLIENT，可为空）。
	//
	// 🔴 只用于提示，**绝不可用于拒绝服务**：客户端是网页，服务端把它挡在门外
	// 等于强制升级，而网页客户端无法自我更新 —— 用户清缓存也救不回来。
	// 读取方只有 GET /api/v1/version，它把这个值原样返回给前端弹提示。
	MinClient string

	// 手机号加密 master KEK（32 字节 hex）。未配置时注册/审批的手机号功能不可用。
	PhoneKEK string
	// 初始管理员账号（D21：部署时注入，首登强制改密）。仅在 DB 无管理员时 seed 一次。
	AdminUsername string
	AdminPassword string
	// 会话有效期。
	SessionTTL time.Duration

	// ── v0.8.0 即时通讯基础设施 ──────────────────────────────
	// 消息加密 master KEK（32 字节 hex），与 PhoneKEK 严格分离；相等则启动失败。
	MessageKEK string
	// 轮换期的只读旧 KEK（可为空）。非空时 MessageCipher 用它解密历史密文。
	MessageKEKOld string
	// 本地对象存储根目录（头像明文 / 图片密文 blob）。
	ObjectDir string
	// ObjectDirDefaulted 为 true 表示未显式配置 DANGEROUS_OBJECT_DIR，
	// 当前落在临时目录；生产必须显式设置，否则重启后对象可能丢失。
	ObjectDirDefaulted bool
	// APKDir 是 /dl/ 静态分发目录（安卓安装包 + latest.json）。
	//
	// v0.46.0：缺省值是「数据目录下的 dl」，而数据目录按 ObjectDir 的父目录取
	// （生产 ObjectDir=/var/lib/dangerous/objects → APKDir=/var/lib/dangerous/dl）。
	// 这样它与对象目录同处一棵已被 systemd ReadWritePaths 覆盖的树，
	// 不必为一个新目录再改一次单元文件。
	APKDir string
	// WS 心跳间隔（秒），与 nginx proxy_read_timeout 3600s 配合。
	WsHeartbeatSeconds int
	// WS 一次性 ticket 有效期（秒）。
	WsTicketTTLSeconds int
	// 上线补推窗口（天）与单批上限。
	SyncWindowDays int
	SyncBatchLimit int
	// 图片 TTL（天）与上传体积上限（字节）。
	ImageTTLDays  int
	MaxImageBytes int
	// 朋友圈图片 TTL（天）。与聊天图片分开：聊天记录会滚走，朋友圈不该一个月就变灰。
	MomentImageTTLDays int
	// 搜索限流：单账号每分钟请求数。
	SearchRatePerMin int
	// 额外放行的 WS Origin（逗号分隔的 host 模式）。生产经 nginx 同源访问留空即可；
	// Vite 开发代理会改写 Host，需显式放行 127.0.0.1:5173 之类的本地来源。
	WsOriginPatterns []string

	// ── v0.14.0 Web Push ────────────────────────────────
	// VAPID 密钥对（base64url）。公钥会下发给浏览器，私钥只用于签 JWT：
	// 私钥等同「可冒充本站向任何已订阅设备推送」，只存在于部署机环境变量。
	// 任一为空则整个推送功能降级（不影响聊天、不影响 WS）。
	VAPIDPublicKey  string
	VAPIDPrivateKey string
	// VAPID 的 sub 声明（mailto: 或 https:），推送服务出问题时联系谁。
	VAPIDSubject string

	// ── v0.19.0 服务端内置 AI 机器人 ───────────────────────────
	// 进程级总开关（kill switch）：false 时 bot.Service 完全不装配、不触发、零 AI 调用。
	// 只影响「是否启用机器人子系统」，不影响真人消息链路与任何既有接口。
	BotEnabled bool
	// 进程级上限 / 缺省值：与 bot_profiles 的 per-bot 值取最小者（§11.2）。
	// 出站 HTTP 超时钳制在 [1000, 120000] ms；上下文条数钳制在 [0, 50]。
	// v2：BotMaxContextTurns 是「进程级硬上限」而非默认值。缺省 0 = 不额外钳制
	//（沿用 DDL CHECK 0..50），仅 >0 时才对 per-bot 值再取最小者。
	// 真正的 per-bot 默认值由 bot_profiles.context_turns DEFAULT 0 与
	// bot.DefaultContextTurns 决定：0 = 默认不读历史（§2.6-D）。
	BotDefaultTimeoutMS int
	BotMaxContextTurns  int
	BotMaxAnswerRunes   int
	BotRatePerMin       int
	BotRoomRatePerMin   int
	// 出站 HTTP 客户端的进程级硬上限（毫秒），防止单 bot 把连接池拖死。
	BotHTTPTimeoutCeilingMS int
	// 有界队列容量（异步触发，N1：绝不阻塞真人发送）。
	BotQueueSize int

	// ── v0.47.0 角色卡（P1）─────────────────────────────────────
	// BotPersonaMaxBytes 是上传角色卡的体积硬上限（字节）。只能调低：
	// bot.Parse 里还有一道 64 KiB 的同款检查，两处都过才收，配置不是唯一防线。
	// 之所以允许调低：小站可以把「一张卡 60 KB」这种明显异常的先挡在 IO 层。
	BotPersonaMaxBytes int
	// BotPersonaMaxPromptChars 是「②段进 prompt」的预算（字符）。
	//
	// 🔴 它只调低**告警阈值**与展示用的预算数字；真正的硬上限是
	// bot.PersonaMaxPromptRunes（6000，设计 §2）。不在 runtime 里改渲染器，
	// 是因为那会让一条环境变量就能突破 §2 的预算约束，而 §2 是产品约束。
	BotPersonaMaxPromptChars int

	// ── v0.22.0 多节点联邦基座 ──────────────────────────────
	// 本节点编号（0–1023）。0 = 单节点形态（现有部署），不位移任何序列。
	// 编号占全局 ID 的高 10 位：newID = NodeID<<43 | local_seq。
	NodeID int16
	// 节点显示名，只用于 manifest 与运维识别，不参与任何判定。
	NodeName string
	// 信任域：同一主人掌控的节点集合。跨 realm 只互通消息，不共享凭证与角色。
	// 这是安全边界，不是标签 —— 配错等于把外人拉进自己的信任域。
	Realm string
	// owner = 自己的机器（全量目录复制、role 全效）
	// guest = 别人的机器（只拿公开路由、只能用 ticket 登录）
	RealmMode string
	// 本节点对外可达基址（由部署机 DANGEROUS_API_BASE 注入，随部署域名变化），写进 manifest
	// 供客户端 probe 与选点。留空则 manifest 里标 unreachable，客户端跳过它。
	APIBase string
	// ed25519 节点私钥路径（0600）。首次启动自动生成；绝不入库、绝不出快照。
	// 它等同于「可代表本节点签署清单与票据」，泄漏后果与 DB 口令同级。
	NodeKeyPath string
	// ── v0.38.3 节点互联直连 ──────────────────────────────
	// PeerAPI 是「从**本机**怎么走到某个节点」的覆盖表，格式 "n0=http://127.0.0.1:18080"。
	//
	// 🔴 为什么必须放在本机配置里、而不是写进清单：
	// 清单是**全网共识**，同一个文件发到每台机器上。而「到某个节点怎么走」是
	// 每台机器各自的事实 —— 典型场景是 n0 在家庭宽带后面，n1 通过一条 SSH 反向
	// 隧道用 127.0.0.1:18080 访问它。这个地址只对 n1 成立，写进清单就等于
	// 告诉全网「n0 只能从阿里云的本机回环访问」，第三台节点会直接连不上。
	//
	// 它与 /etc/hosts 是同一层意思：清单说「谁在网里」，这里说「本机怎么走到它」。
	PeerAPI map[int16]string
	// PeerAPIRaw 保留原始串，交由 ValidateFederation 严格校验。
	// 不在 Load 里直接报错：Load 没有错误返回值，而配置错误必须**阻止启动**，
	// 不能「打条日志然后用默认值继续跑」——联邦的地址配错是静默掉线的源头。
	PeerAPIRaw string

	// ── v0.23.0 目录同步 ──────────────────────────────────
	// 是否启动后台同步循环。关掉它等于「只对外提供目录，不主动拉别人的」，
	// 联调 / 排障时有用（也可用来在出事时立刻止血）。
	FedSyncEnabled bool
	// 一轮同步之间的间隔。60 秒是「改动一分钟内可见」与「别把 cpolar 隧道
	// 当自家内网用」之间的折中；Pi 上行实测 77.5 Mbit/s，一轮增量通常只有几 KB。
	FedSyncInterval time.Duration

	// ── v0.39.0 音视频（语音消息 / 1v1 语音与视频通话）───────────
	//
	// 四个开关**默认全关**。这不是保守，是让「部署完成」与「功能上线」分成
	// 两个动作：代码随版本发到机器上，但没人点开之前，用户看到的行为与
	// v0.38 逐字一致。关掉 AvEnabled 时整个子系统不装配，7 条接口一律 503。
	//
	// 分层开关而不是一个大开关：语音消息是「文本链路 + blob」的延伸，风险远低于
	// 实时通话；视频又是语音之上的增量。出问题时能只关视频、只关中继，
	// 而不是把已经能用的语音消息一起停掉。
	AvEnabled          bool
	AvVideoEnabled     bool
	AvRelayEnabled     bool
	AvCrossNodeEnabled bool
	// TurnSecret 是 coturn `use-auth-secret` 的共享密钥。
	// 🔴 它等于「可以无限量使用本站中继」，只存在于部署机环境变量（chmod 600），
	// 绝不入库、绝不进日志、绝不出快照。为空时只下发 STUN，relay 视为不可用。
	TurnSecret string
	// TurnURLs 是逗号分隔的 TURN/STUN 地址（如 turn:example.com:3478?transport=udp）。
	TurnURLs []string
	// TurnTTLSeconds 是短期凭证有效期，钳 300..3600（PRD P0-10 ①）。
	TurnTTLSeconds int
	// AvRingTimeoutSeconds 是振铃超时（服务端定时器），钳 20..120，缺省 45。
	// 🔴 它只由服务端计时，与客户端本地 30s「用户没给权限」计时器是两件事。
	AvRingTimeoutSeconds int
	// CallSessionTTLDays 是 call_sessions 的保留天数（1..365）。
	CallSessionTTLDays int
}

// Load 从环境变量读取配置，缺省值适用于本机开发。
func Load() Config {
	maxConns := int32(envInt("DANGEROUS_DB_MAX_CONNS", 4, 1, 40))
	minConns := int32(envInt("DANGEROUS_DB_MIN_CONNS", 0, 0, 40))
	if minConns > maxConns {
		minConns = maxConns
	}
	objectDir := env("DANGEROUS_OBJECT_DIR", defaultObjectDir())
	objectDirDefaulted := strings.TrimSpace(os.Getenv("DANGEROUS_OBJECT_DIR")) == ""
	// v0.46.0：/dl/ 分发目录。默认跟着对象目录走，绝不落到 /tmp ——
	// 安装包落在临时目录意味着「重启后更新接口开始 404」，而 404 在客户端是
	// 静默降级，症状是「有的人能更新、有的人不能」，极难定位。
	apkDir := strings.TrimSpace(env("DANGEROUS_APK_DIR", defaultAPKDir(objectDir)))
	peerAPIRaw := strings.TrimSpace(env("DANGEROUS_PEER_API", ""))
	return Config{
		Addr:    env("DANGEROUS_ADDR", "127.0.0.1:8081"),
		Version: env("DANGEROUS_VERSION", "dev"),
		// 空 = 不提示升级。留空是默认，因为绝大多数部署没有这个需求，
		// 而一个误填的值会让所有客户端弹更新条。
		MinClient:  strings.TrimSpace(env("DANGEROUS_MIN_CLIENT", "")),
		LogLevel:   parseLevel(env("DANGEROUS_LOG_LEVEL", "INFO")),
		DBDSN:      env("DANGEROUS_DB_DSN", ""),
		DBMaxConns: maxConns,
		DBMinConns: minConns,
		DBTimeout:  time.Duration(envInt("DANGEROUS_DB_TIMEOUT_MS", 1500, 100, 30000)) * time.Millisecond,

		PhoneKEK:      env("DANGEROUS_PHONE_KEK", ""),
		AdminUsername: env("DANGEROUS_ADMIN_USERNAME", ""),
		AdminPassword: env("DANGEROUS_ADMIN_PASSWORD", ""),
		SessionTTL:    time.Duration(envInt("DANGEROUS_SESSION_TTL_HOURS", 8760, 1, 8760)) * time.Hour,

		MessageKEK:         env("DANGEROUS_MESSAGE_KEK", ""),
		MessageKEKOld:      env("DANGEROUS_MESSAGE_KEK_OLD", ""),
		ObjectDir:          objectDir,
		ObjectDirDefaulted: objectDirDefaulted,
		APKDir:             apkDir,
		WsHeartbeatSeconds: envInt("DANGEROUS_WS_HEARTBEAT_SECONDS", 25, 5, 300),
		WsTicketTTLSeconds: envInt("DANGEROUS_WS_TICKET_TTL_SECONDS", 30, 5, 300),
		SyncWindowDays:     envInt("DANGEROUS_SYNC_WINDOW_DAYS", 30, 1, 365),
		SyncBatchLimit:     envInt("DANGEROUS_SYNC_BATCH_LIMIT", 500, 1, 2000),
		ImageTTLDays:       envInt("DANGEROUS_IMAGE_TTL_DAYS", 30, 1, 365),
		MaxImageBytes:      envInt("DANGEROUS_MAX_IMAGE_BYTES", 10<<20, 1<<20, 64<<20),
		MomentImageTTLDays: envInt("DANGEROUS_MOMENT_IMAGE_TTL_DAYS", 365, 1, 3650),
		SearchRatePerMin:   envInt("DANGEROUS_SEARCH_RATE_PER_MIN", 30, 1, 600),
		WsOriginPatterns:   envList("DANGEROUS_WS_ORIGIN_PATTERNS"),

		VAPIDPublicKey:  env("DANGEROUS_VAPID_PUBLIC_KEY", ""),
		VAPIDPrivateKey: env("DANGEROUS_VAPID_PRIVATE_KEY", ""),
		VAPIDSubject:    env("DANGEROUS_VAPID_SUBJECT", ""),

		// v0.19.0 机器人：全部走 env/envBool/envInt，带 fallback + min/max 钳制。
		BotEnabled:              envBool("DANGEROUS_BOT_ENABLED", true),
		BotDefaultTimeoutMS:     envInt("DANGEROUS_BOT_DEFAULT_TIMEOUT_MS", 30000, 1000, 120000),
		BotMaxContextTurns:      envInt("DANGEROUS_BOT_MAX_CONTEXT_TURNS", 0, 0, 50),
		BotMaxAnswerRunes:       envInt("DANGEROUS_BOT_MAX_ANSWER_RUNES", 5000, 1, 50000),
		BotRatePerMin:           envInt("DANGEROUS_BOT_RATE_PER_MIN", 10, 1, 600),
		BotRoomRatePerMin:       envInt("DANGEROUS_BOT_ROOM_RATE_PER_MIN", 20, 1, 600),
		BotHTTPTimeoutCeilingMS: envInt("DANGEROUS_BOT_HTTP_TIMEOUT_CEILING_MS", 120000, 1000, 600000),
		BotQueueSize:            envInt("DANGEROUS_BOT_QUEUE_SIZE", 256, 1, 4096),
		// v0.47.0 角色卡：上限 = 设计 §3.4 的 64 KiB / §2 的 6000 字符，只能往下调。
		BotPersonaMaxBytes:       envInt("DANGEROUS_BOT_PERSONA_MAX_BYTES", 65536, 1024, 65536),
		BotPersonaMaxPromptChars: envInt("DANGEROUS_BOT_PERSONA_MAX_PROMPT_CHARS", 6000, 500, 6000),

		// v0.22.0 联邦基座。这里只做「去空白 + 小写」，不做兜底纠正：
		// realm / realm_mode 是安全边界，配错必须启动失败而不是悄悄改成默认值，
		// 否则「以为在 main，实际在别的域」会一直没人发现。校验见 ValidateFederation。
		NodeID:      int16(envInt("DANGEROUS_NODE_ID", 0, 0, 1023)),
		NodeName:    strings.TrimSpace(env("DANGEROUS_NODE_NAME", "")),
		Realm:       strings.ToLower(strings.TrimSpace(env("DANGEROUS_REALM", "main"))),
		RealmMode:   strings.ToLower(strings.TrimSpace(env("DANGEROUS_REALM_MODE", "owner"))),
		APIBase:     strings.TrimRight(strings.TrimSpace(env("DANGEROUS_API_BASE", "")), "/"),
		NodeKeyPath: env("DANGEROUS_NODE_KEY", defaultNodeKeyPath()),

		FedSyncEnabled:  envBool("DANGEROUS_FED_SYNC", true),
		FedSyncInterval: time.Duration(envInt("DANGEROUS_FED_SYNC_INTERVAL_SEC", 60, 5, 3600)) * time.Second,

		// v0.38.3 节点互联直连。解析失败的条目在这里被跳过（Load 不返回错误），
		// 真正拦在 ValidateFederation —— 启动时必被调用。
		PeerAPI:    mustParsePeerAPILenient(peerAPIRaw),
		PeerAPIRaw: peerAPIRaw,

		// v0.39.0 音视频。四个开关默认全关：见 Config 里对应字段的说明。
		AvEnabled:            envBool("DANGEROUS_AV_ENABLED", false),
		AvVideoEnabled:       envBool("DANGEROUS_AV_VIDEO_ENABLED", false),
		AvRelayEnabled:       envBool("DANGEROUS_AV_RELAY_ENABLED", false),
		AvCrossNodeEnabled:   envBool("DANGEROUS_AV_CROSS_NODE_ENABLED", false),
		TurnSecret:           env("DANGEROUS_TURN_SECRET", ""),
		TurnURLs:             envList("DANGEROUS_TURN_URLS"),
		TurnTTLSeconds:       envInt("DANGEROUS_TURN_TTL_SECONDS", 3600, 300, 3600),
		AvRingTimeoutSeconds: envInt("DANGEROUS_AV_RING_TIMEOUT_SECONDS", 45, 20, 120),
		CallSessionTTLDays:   envInt("DANGEROUS_CALL_SESSION_TTL_DAYS", 30, 1, 365),
	}
}

// parsePeerAPI 解析 "n0=http://127.0.0.1:18080,n2=https://x.example" 形式的覆盖表。
//
// 键同时接受 `n0` 与 `0` 两种写法：清单里节点号一律带 n 前缀，而运维写
// systemd Environment 时常常漏掉那个 n。两种都认，比让一台上线时静默
// 退回公网隧道要好。
func parsePeerAPI(raw string) (map[int16]string, error) {
	out := map[int16]string{}
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		key, val, ok := strings.Cut(item, "=")
		if !ok {
			return nil, fmt.Errorf("DANGEROUS_PEER_API 的条目 %q 缺少 '='，应为 n0=http://地址", item)
		}
		key = strings.ToLower(strings.TrimSpace(key))
		key = strings.TrimPrefix(key, "n")
		num, err := strconv.Atoi(key)
		if err != nil || num < 0 || num > 1023 {
			return nil, fmt.Errorf("DANGEROUS_PEER_API 的节点号 %q 不是 0–1023", key)
		}
		val = strings.TrimRight(strings.TrimSpace(val), "/")
		if !strings.HasPrefix(val, "http://") && !strings.HasPrefix(val, "https://") {
			return nil, fmt.Errorf("DANGEROUS_PEER_API 里 n%d 的地址 %q 必须以 http:// 或 https:// 开头", num, val)
		}
		out[int16(num)] = val
	}
	return out, nil
}

// mustParsePeerAPILenient 只给 Load 用：非法条目跳过，把报错留给 ValidateFederation。
func mustParsePeerAPILenient(raw string) map[int16]string {
	m, err := parsePeerAPI(raw)
	if err != nil {
		// 返回半成品也无妨：ValidateFederation 会用原始串重新解析并让进程起不来。
		partial := map[int16]string{}
		for _, item := range strings.Split(raw, ",") {
			key, val, ok := strings.Cut(strings.TrimSpace(item), "=")
			if !ok {
				continue
			}
			key = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(key)), "n")
			num, aerr := strconv.Atoi(key)
			if aerr != nil || num < 0 || num > 1023 {
				continue
			}
			partial[int16(num)] = strings.TrimRight(strings.TrimSpace(val), "/")
		}
		return partial
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

// envBool 读取布尔环境变量；非法/空值一律回退 fallback，绝不把 "是"/"on" 之类猜成 true。
func envBool(key string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "true", "1":
		return true
	case "false", "0":
		return false
	default:
		return fallback
	}
}

// defaultObjectDir 给出开发用的缺省对象目录；生产由 DANGEROUS_OBJECT_DIR 显式注入。
func defaultObjectDir() string {
	return filepath.Join(os.TempDir(), "dangerous-objects")
}

// defaultAPKDir 给出 /dl/ 分发目录的缺省值：「数据目录」下的 dl。
//
// 「数据目录」按对象目录的父目录取，与对象目录同树 —— 生产显式配了
// /var/lib/dangerous/objects 就自动得到 /var/lib/dangerous/dl。
// 仍然可以用 DANGEROUS_APK_DIR 整个覆盖（例如希望安装包放在 web 根下由 nginx 直出）。
func defaultAPKDir(objectDir string) string {
	if strings.TrimSpace(objectDir) == "" {
		// 防御：正常不会发生（ObjectDir 永远有值），但空路径会让
		// filepath.Dir 返回 "."，于是分发目录变成当前工作目录 —— 那是把
		// 整个进程 cwd 暴露给 /dl/ 的第一步。宁可退回一个明确的名字。
		return filepath.Join(os.TempDir(), "dangerous-dl")
	}
	return filepath.Join(filepath.Dir(filepath.Clean(objectDir)), "dl")
}

// realmRe 与 0021 迁移里的 CHECK 保持一致：小写字母数字开头，其余可含 _ 与 -。
var realmRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ValidateFederation 严格校验联邦相关配置，任何一项不合法都必须终止启动。
//
// 为什么不用「非法就回退默认值」：Realm 是安全边界。回退会让一台本该属于
// 「朋友的域」的机器悄悄落进 main，于是它开始接收本不该给它看的账号目录。
// 这类错误不会报错、不会告警，只会在某天被发现「哈希怎么跑他那去了」。
func (c Config) ValidateFederation() error {
	if c.RealmMode != "owner" && c.RealmMode != "guest" {
		return fmt.Errorf("DANGEROUS_REALM_MODE 只能是 owner 或 guest，当前为 %q", c.RealmMode)
	}
	if !realmRe.MatchString(c.Realm) {
		return fmt.Errorf("DANGEROUS_REALM 须匹配 ^[a-z0-9][a-z0-9_-]{0,31}$，当前为 %q", c.Realm)
	}
	if c.NodeID < 0 || c.NodeID > 1023 {
		return fmt.Errorf("DANGEROUS_NODE_ID 须在 0–1023 之间，当前为 %d", c.NodeID)
	}
	if c.APIBase != "" && !strings.HasPrefix(c.APIBase, "https://") && !strings.HasPrefix(c.APIBase, "http://") {
		return fmt.Errorf("DANGEROUS_API_BASE 须以 http:// 或 https:// 开头，当前为 %q", c.APIBase)
	}
	// v0.38.3：节点互联覆盖表。这里必须真报错 —— 覆盖表写错而进程照常启动，
	// 现象是「这台机器永远同步不到某个节点」，日志里只有连接失败，没人会想到
	// 是环境变量里少了个 n 或者多了个斜杠。
	if c.PeerAPIRaw != "" {
		m, err := parsePeerAPI(c.PeerAPIRaw)
		if err != nil {
			return err
		}
		if _, ok := m[c.NodeID]; ok {
			return fmt.Errorf("DANGEROUS_PEER_API 不能包含本节点 n%d：这是「到别的节点怎么走」的覆盖表，"+
				"把本机写进去只会掩盖地址配错", c.NodeID)
		}
	}
	return nil
}

// defaultNodeKeyPath 给出节点私钥的缺省位置：$XDG_CONFIG_HOME/dangerous/node.key。
// 与 server.env 同目录，方便运维一起备份、一起设 600。
func defaultNodeKeyPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "dangerous", "node.key")
}

// DatabaseEnabled 区分「未配置数据库」与「配置了但连不上」。
func (c Config) DatabaseEnabled() bool { return c.DBDSN != "" }

// WsHeartbeat 返回 WS 心跳间隔。
func (c Config) WsHeartbeat() time.Duration {
	return time.Duration(c.WsHeartbeatSeconds) * time.Second
}

// WsTicketTTL 返回 WS 一次性 ticket 的有效期。
func (c Config) WsTicketTTL() time.Duration {
	return time.Duration(c.WsTicketTTLSeconds) * time.Second
}

// ImageTTL 返回图片对象存活期。
func (c Config) ImageTTL() time.Duration {
	return time.Duration(c.ImageTTLDays) * 24 * time.Hour
}

// AvRingTimeout 返回振铃超时（服务端定时器）。
//
// 🔴 不要把它和客户端的 30s 合并成一个数：45s 的语义是「对方没接」，
// 30s 的语义是「用户没给麦克风权限」。合成一个数以后，用户没点权限弹窗
// 会被提示成「无人接听」—— 归因错了，用户会以为是对方的问题。
func (c Config) AvRingTimeout() time.Duration {
	sec := c.AvRingTimeoutSeconds
	if sec <= 0 {
		sec = 45
	}
	return time.Duration(sec) * time.Second
}

// TurnTTL 返回 TURN 短期凭证有效期（钳在 300..3600）。
func (c Config) TurnTTL() time.Duration {
	sec := c.TurnTTLSeconds
	if sec < 300 {
		sec = 300
	}
	if sec > 3600 {
		sec = 3600
	}
	return time.Duration(sec) * time.Second
}

// CallSessionTTL 返回通话事件保留期。
func (c Config) CallSessionTTL() time.Duration {
	days := c.CallSessionTTLDays
	if days <= 0 {
		days = 30
	}
	return time.Duration(days) * 24 * time.Hour
}

// TurnConfigured 表示中继真的可用：开关打开 **且** 密钥与地址都配了。
//
// 只看开关是不够的：开关打开但密钥为空时，coturn 会拒绝每一个 allocation，
// 客户端拿到一个「看起来能用、实际永远连不上」的 TURN 条目，
// 于是表现为「wifi 下能通、4G 下打不通」—— 这类问题最难归因。
// 所以凭据发不出来的情况必须对外表现为 relay=false、只发 STUN。
func (c Config) TurnConfigured() bool {
	return c.AvRelayEnabled && c.TurnSecret != "" && len(c.TurnURLs) > 0
}

// MomentImageTTL 返回朋友圈图片对象存活期（缺省 365 天）。
func (c Config) MomentImageTTL() time.Duration {
	days := c.MomentImageTTLDays
	if days <= 0 {
		days = 365
	}
	return time.Duration(days) * 24 * time.Hour
}

// ArticleImageTTL 返回公众号图片对象存活期（v0.33.0）。
//
// 复用朋友圈的天数配置：两者都是「常驻内容」，而多一个环境变量就多一处
// 部署时必须记得配的东西。真要分开时再加。
func (c Config) ArticleImageTTL() time.Duration {
	return c.MomentImageTTL()
}

// ValidateKeySeparation 落实 §1.2 硬约束 1：消息 KEK 与手机号 KEK 必须分离。
//
// 返回值的语义（main 依此决定启动行为）：
//   - ErrMessageKEKConflict：两者相等（且非空）→ 必须 os.Exit(1)，属配置错误；
//   - ErrMessageKEKMissing / ErrPhoneKEKMissing：任一未配置 → 相应功能降级，
//     不阻断进程启动（与既有 PHONE_KEK 缺省降级语义一致，便于无 DB 开发模式）。
//
// 错误只描述冲突类型，绝不拼接或打印任何密钥内容。
func (c Config) ValidateKeySeparation() error {
	if c.MessageKEK == "" {
		return ErrMessageKEKMissing
	}
	if c.PhoneKEK == "" {
		return ErrPhoneKEKMissing
	}
	if c.MessageKEK == c.PhoneKEK {
		return ErrMessageKEKConflict
	}
	return nil
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// envInt 越界或非法一律回退，避免无效配置把进程带进不可预期状态。
func envInt(key string, fallback, min, max int) int {
	s := strings.TrimSpace(os.Getenv(key))
	if s == "" {
		return fallback
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < min || n > max {
		return fallback
	}
	return n
}

// envList 解析逗号分隔的列表，去空白、丢空项。单项长度上限 253（DNS host 上限），
// 整表上限 32 项，避免误配置把 Origin 校验放大成通配符列表。
func envList(key string) []string {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		v := strings.TrimSpace(p)
		if v == "" || len(v) > 253 {
			continue
		}
		out = append(out, v)
		if len(out) == 32 {
			break
		}
	}
	return out
}

func parseLevel(s string) slog.Level {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "DEBUG":
		return slog.LevelDebug
	case "WARN", "WARNING":
		return slog.LevelWarn
	case "ERROR":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
