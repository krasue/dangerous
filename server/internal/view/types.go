// Package view 定义 REST / WS 统一下发的脱敏 DTO（§4.2 / §8.5）。
// 放在中立包，使 httpapi 与 realtime 都可引用而不会形成 import cycle。
// 所有字段 snake_case，与前端 TS 类型逐字对齐；绝不出现手机号字段 / 掩码 /
// password_hash / session token / 原始消息密文。
package view

// PublicUser 是好友项、房间成员、消息 sender、邀请人的最小白名单。
type PublicUser struct {
	ID           int64   `json:"id"`
	Username     string  `json:"username"`
	Nickname     string  `json:"nickname"`
	AvatarObject *string `json:"avatar_object"`
	// IsBot 为 true 表示该 sender 是 v0.19.0 服务端内置机器人；前端恒定展示「AI」标识。
	// omitempty 保证存量真人账号的下发 JSON 逐字不变（向后兼容旧前端）。
	IsBot bool `json:"is_bot,omitempty"`
}

// SearchUser 仅用于 POST /users/search 结果：PublicUser + relationship + can_apply。
// 绝不嵌入 accountView，因后者含 role / status（PRD §4.7 禁止）。
type SearchUser struct {
	PublicUser
	Relationship string `json:"relationship"` // none / pending / friend / self
	CanApply     bool   `json:"can_apply"`
}

// InviteCandidateView 是群邀请搜索的候选项（v0.9.1）。
// 只多带「是否好友 / 我的备注名 / 是否已在群里」——都是邀请时决定要不要勾的人所需，
// 依旧不含 phone_* / role / status。
type InviteCandidateView struct {
	PublicUser
	IsFriend      bool   `json:"is_friend"`
	Alias         string `json:"alias"`
	AlreadyMember bool   `json:"already_member"`
}

// AdminUser 是管理用户列表视图（无 phone 字段）。
type AdminUser struct {
	ID           int64   `json:"id"`
	Username     string  `json:"username"`
	Nickname     string  `json:"nickname"`
	Gender       *int16  `json:"gender"`
	AvatarObject *string `json:"avatar_object"`
	Status       string  `json:"status"`
	Role         string  `json:"role"`
	IsAdmin      bool    `json:"is_admin"`
	DeletedAt    *string `json:"deleted_at"`
	Muted        bool    `json:"muted"`
	MuteUntil    *string `json:"mute_until"`
	CreatedAt    string  `json:"created_at"`
}

// MessageView 是 REST / WS 统一下发的消息视图。Text 为解密后的「替换后」文本，
// 绝不携带替换前原文；sender 为 nil 且 SenderDeleted=true 表示「已注销用户」。
type MessageView struct {
	MessageID        string      `json:"message_id"`
	ClientMsgID      *string     `json:"client_msg_id"`
	ConversationType string      `json:"conversation_type"`
	ConversationKey  string      `json:"conversation_key"`
	Sender           *PublicUser `json:"sender"`
	SenderDeleted    bool        `json:"sender_deleted"`
	Kind             string      `json:"kind"`
	Text             string      `json:"text"`
	BlobID           *string     `json:"blob_id"`
	// DurationMS 是语音消息时长（v0.39.0）。omitempty：只有 kind='voice' 才有值，
	// 不填时下发的 JSON 与 v0.38 逐字一致 —— 老客户端不会被新字段影响，
	// 新客户端看到 nil 也不会把一条文本消息画成 0 秒语音。
	DurationMS *int `json:"duration_ms,omitempty"`
	// Recalled 为 true 表示已撤回（v0.13.0）：Text 恒为空串、BlobID 恒为 nil，
	// 客户端据此渲染「你撤回了一条消息」而不是空气泡。
	Recalled  bool   `json:"recalled"`
	CreatedAt string `json:"created_at"`
	// Mentions 是这条消息 @ 到的成员（v0.20.0）。omitempty：绝大多数字段为空，
	// 不带这条字段时下发 JSON 与 v0.19 逐字一致（旧前端零影响）。
	Mentions []MentionView `json:"mentions,omitempty"`
	// Quoted 是引用块（v0.20.0）。nil 表示这条消息没有引用。
	Quoted *QuotedMessageView `json:"quoted,omitempty"`
}

// MentionView 是「这条消息 @ 了谁」的一项。
//
// 只带 account_id 与 username：username 是 @ 的原文（前端点它可再次 @），
// 昵称 / 头像由前端按 account_id 从成员缓存里取，避免每条消息重复下发一遍。
type MentionView struct {
	AccountID int64  `json:"account_id"`
	Username  string `json:"username"`
}

// QuotedMessageView 是引用块：被引用消息的**最小快照**。
//
// 🔴 服务端只存 quoted_message_id、不存原文快照，这里的内容是每次读取时按 id
// 二次解密现算出来的。原消息被撤回后自然降级为 Recalled=true（Text 为空），
// 与「撤回即彻底不留原文」的承诺一致。
type QuotedMessageView struct {
	MessageID string `json:"message_id"`
	// Sender 为 nil 表示原消息发送方已注销 / 已删除。
	Sender *PublicUser `json:"sender"`
	Kind   string      `json:"kind"`
	// Text 是摘要（前 50 个字符，按 rune 截断，不会切半个汉字）。
	// 图片消息恒为空串，前端据 Kind=="image" 显示「[图片]」。
	Text string `json:"text"`
	// Recalled 为 true 表示原消息已撤回或已不可解密 —— 前端显示「原消息已撤回」。
	Recalled bool `json:"recalled"`
}

// ConversationView 是会话列表项（私聊 + 房间统一）。
type ConversationView struct {
	ConversationKey  string       `json:"conversation_key"`
	ConversationType string       `json:"conversation_type"`
	Peer             *PublicUser  `json:"peer,omitempty"`
	Room             *RoomView    `json:"room,omitempty"`
	LastMessage      *MessageView `json:"last_message"`
	Unread           int          `json:"unread"`
	UpdatedAt        string       `json:"updated_at"`
	// v0.13.0 用户侧偏好：置顶与免打扰。只影响本人的排序与角标。
	Pinned bool `json:"pinned"`
	Muted  bool `json:"muted"`
	// MentionUnread 是「未读里有多少条 @ 了我」（v0.20.0），是 Unread 的子集。
	MentionUnread int `json:"mention_unread"`
}

// FriendRequestView 是好友申请视图。
type FriendRequestView struct {
	ID        int64      `json:"id"`
	FromUser  PublicUser `json:"from_user"`
	ToUser    PublicUser `json:"to_user"`
	Note      string     `json:"note"`
	Status    string     `json:"status"`
	CreatedAt string     `json:"created_at"`
	HandledAt *string    `json:"handled_at"`
}

// RoomView 是房间列表 / 详情基础视图。
type RoomView struct {
	ID          int64       `json:"id"`
	Name        string      `json:"name"`
	Owner       *PublicUser `json:"owner"`
	Status      string      `json:"status"`
	MaxMembers  int         `json:"max_members"`
	MemberCount int         `json:"member_count"`
	CreatedAt   string      `json:"created_at"`
	// v0.9.0 群资料：群头像对象键（空串=没设）与群说明。
	AvatarObject string `json:"avatar_object"`
	Description  string `json:"description"`
	// v0.13.0 群公告（≤500 字）与最后更新时间（没有公告时为 nil）。
	Announcement          string  `json:"announcement"`
	AnnouncementUpdatedAt *string `json:"announcement_updated_at"`
	// HomeNode 是群的归属节点号（v0.28.0）。
	//
	// 🔴 必须下发给前端：只有归属节点能改群资料 / 加人踢人 / 解散，
	// 其余节点是只读副本。少这个字段，前端就只能靠"改一下看看会不会被覆盖"
	// 来判断——用户会看到"改成功了"，十几秒后又变回去，而中间没有任何提示。
	//
	// 用字符串 `"n0"` 而不是数字：与清单、status 里的节点号同一个表示法，
	// 前端要拿它跟「当前连的是哪台」比较，两处类型不一致必然出错。
	HomeNode string `json:"home_node"`
	// IsHome 表示「这个群归**本节点**所有」（v0.29.0）。
	//
	// 由服务端算好下发，而不是让前端拿 home_node 跟「我连的是哪台」比 ——
	// 前端要判断自己是哪台，就得再引一份节点号来源（登录时那台、选点后那台、
	// 交接之后又是另一台），三处一致才不出错，而这种一致性没有编译期保证。
	// 一个 bool 由知道答案的那一方给，永远是对的。
	IsHome bool `json:"is_home"`
}

// RoomMemberView 是房间成员项。
type RoomMemberView struct {
	User     PublicUser `json:"user"`
	Role     string     `json:"role"`
	JoinedAt string     `json:"joined_at"`
}

// RoomMemberBrief 是「@ 选择器」的候选项（v0.20.0）。
//
// 与 RoomMemberView 的区别：这里是扁平结构 + 只含 @ 所需的字段。
// 选择器要边打字边刷新，扁平结构前端少一层解包；username 是 @ 的原样目标，
// 必须单独给出（nickname 可以重复，username 才是唯一标识）。
type RoomMemberBrief struct {
	ID           int64   `json:"id"`
	Username     string  `json:"username"`
	Nickname     string  `json:"nickname"`
	AvatarObject *string `json:"avatar_object"`
	// AccountKind 是 human / bot：前端据此给机器人加「AI」标识（与 is_bot 同源）。
	AccountKind string `json:"account_kind"`
	// Role 是群内角色（owner / admin / member），与全局角色无关。
	Role string `json:"role"`
}

// RoomDetailView 是房间详情（含成员列表）。
type RoomDetailView struct {
	RoomView
	Members []RoomMemberView `json:"members"`
}

// RoomInvitationView 是房间邀请视图。
type RoomInvitationView struct {
	ID        int64      `json:"id"`
	Room      *RoomView  `json:"room"`
	Inviter   PublicUser `json:"inviter"`
	Invitee   PublicUser `json:"invitee"`
	Status    string     `json:"status"`
	ExpiresAt string     `json:"expires_at"`
	CreatedAt string     `json:"created_at"`
}

// MuteView 是禁言视图。
type MuteView struct {
	ID        int64   `json:"id"`
	AccountID int64   `json:"account_id"`
	Scope     string  `json:"scope"`
	RoomID    *int64  `json:"room_id"`
	MuteUntil *string `json:"mute_until"`
	Reason    string  `json:"reason"`
	CreatedBy int64   `json:"created_by"`
	CreatedAt string  `json:"created_at"`
	// 被禁言者（v0.12.0）：后台列表要显示昵称与头像，只给 account_id 没法看。
	// 账号已注销时为 nil。
	Account *PublicUser `json:"account,omitempty"`
}

// TermView 是词库后台视图。
type TermView struct {
	ID          int64  `json:"id"`
	Term        string `json:"term"`
	RuleType    string `json:"rule_type"`
	Scope       string `json:"scope"`
	Category    string `json:"category"`
	MatchMode   string `json:"match_mode"`
	Replacement string `json:"replacement"`
	Source      string `json:"source"`
	Priority    int    `json:"priority"`
	Enabled     bool   `json:"enabled"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// AuditView 是操作日志视图。
type AuditView struct {
	ID        int64       `json:"id"`
	Admin     *PublicUser `json:"admin"`
	Target    *PublicUser `json:"target"`
	Action    string      `json:"action"`
	Note      string      `json:"note"`
	Detail    string      `json:"detail"`
	CreatedAt string      `json:"created_at"`
}

// DeviceView 是设备视图。
type DeviceView struct {
	ID         int64   `json:"id"`
	DeviceKey  string  `json:"device_key"`
	Name       string  `json:"name"`
	LastSeenAt string  `json:"last_seen_at"`
	RevokedAt  *string `json:"revoked_at"`
}

// ── 朋友圈（v0.10.0）────────────────────────────────────────

// MomentLikeView 是一条点赞：谁、什么时候。
type MomentLikeView struct {
	User      *PublicUser `json:"user"`
	CreatedAt string      `json:"created_at"`
}

// MomentCommentView 是一条评论。Text 为解密后的「替换后」文本，
// 绝不携带替换前原文；Author 为 nil 表示作者已注销。
type MomentCommentView struct {
	CommentID string      `json:"comment_id"`
	Author    *PublicUser `json:"author"`
	Text      string      `json:"text"`
	CreatedAt string      `json:"created_at"`
	Mine      bool        `json:"mine"`
}

// ArticleCommentView 是公众号评论的下发视图（v0.38.0）。
// 与 MomentCommentView 同构，但独立成型：两边的 Mine 判据来源不同
// （朋友圈靠 moment 作者，公众号靠 can_edit / 管理员），共用会逼出分支。
type ArticleCommentView struct {
	CommentID string      `json:"comment_id"`
	ArticleID string      `json:"article_id"`
	Author    *PublicUser `json:"author"`
	Text      string      `json:"text"`
	CreatedAt string      `json:"created_at"`
	// Mine 表示「这条是我写的」—— 前端据此显示删除入口。
	Mine bool `json:"mine"`
	// CanDelete 是「我能不能删这条」：评论作者、文章作者、站点管理员。
	// 判定只该有一处（后端），前端不要自己推角色。
	CanDelete bool `json:"can_delete"`
}

// MomentView 是朋友圈动态的统一下发视图（REST / WS 共用）。
// images 是 blob_id 列表（不是访问地址），前端按 /images/{blob_id} 带 Bearer 取图。
type MomentView struct {
	MomentID   string              `json:"moment_id"`
	Author     *PublicUser         `json:"author"`
	Text       string              `json:"text"`
	Images     []string            `json:"images"`
	Visibility string              `json:"visibility"`
	Likes      []MomentLikeView    `json:"likes"`
	Comments   []MomentCommentView `json:"comments"`
	LikedByMe  bool                `json:"liked_by_me"`
	CreatedAt  string              `json:"created_at"`
	Mine       bool                `json:"mine"`
}

// ArticleView 是公众号文章的统一下发视图（v0.33.0 / P5-3）。
//
// Body 只在详情接口里下发，列表接口留空（omitempty）：一页 20 篇文章的正文
// 加起来能有几 MB，而列表只需要标题、摘要、封面。
// images / cover_blob 都是 blob_id，前端按 /images/{blob_id} 带 Bearer 取图。
type ArticleView struct {
	ArticleID   string      `json:"article_id"`
	Author      *PublicUser `json:"author"`
	Title       string      `json:"title"`
	Summary     string      `json:"summary"`
	Body        string      `json:"body,omitempty"`
	CoverBlob   string      `json:"cover_blob"`
	Images      []string    `json:"images"`
	Status      string      `json:"status"`
	WordCount   int         `json:"word_count"`
	ViewCount   int64       `json:"view_count"`
	PublishedAt string      `json:"published_at"`
	CreatedAt   string      `json:"created_at"`
	UpdatedAt   string      `json:"updated_at"`
	Mine        bool        `json:"mine"`
	// CanEdit 只有作者本人为真；CanTakedown 只有管理员为真。
	// 前端靠这两个布尔决定显示哪些按钮，不再自己推角色 —— 角色判定只该有一处。
	CanEdit     bool `json:"can_edit"`
	CanTakedown bool `json:"can_takedown"`
	// LikeCount / CommentCount / Liked（v0.38.0）。
	//
	// 🔴 点赞数是**全网合并后**的计数：本机只统计库里这一份，而库里已经
	// 包含了各节点复制过来的行。所以它天然等于「所有服务器加起来」，
	// 不需要跨节点再求和一次 —— 那样反而会重复计数。
	LikeCount    int64 `json:"like_count"`
	CommentCount int64 `json:"comment_count"`
	Liked        bool  `json:"liked"`
	// CanComment 表示当前用户能不能在这篇下说话（只有已发布文章可以）。
	CanComment bool `json:"can_comment"`
}

// ── 音视频（v0.39.0）─────────────────────────────────────────

// CallSessionView 是一条通话记录（会话页的派生提示条，架构 §2.7）。
//
// 🔴 它**不是消息**：不进 messages 表、不累加未读、不走消息的送达/已读。
// 前端把它按 started_at 与已加载消息按时间合并渲染成居中提示条。
//
// 不带 IP / 不带 relay 字节数 / 不带节点号：这些只属于管理侧的用量视图，
// 普通用户的通话记录里出现它们除了增加泄露面没有任何用处。
type CallSessionView struct {
	CallID    string `json:"call_id"`
	MediaType string `json:"media_type"`
	Result    string `json:"result"`
	Reason    string `json:"reason"`
	// Mine 是 "caller" | "callee"：前端据此决定文案方向（「你打给」「打给你」）。
	// 由服务端算，不让前端拿自己的 id 跟 caller_id 比 —— 那要求前端知道
	// 「这条记录里哪个 id 是我」，而多设备/多账号切换时它经常是错的。
	Mine       string `json:"mine"`
	StartedAt  string `json:"started_at"`
	EndedAt    string `json:"ended_at"`
	DurationMS int    `json:"duration_ms"`
	PeerID     int64  `json:"peer_id"`
}

// IceServerView 是下发给浏览器的 RTCIceServer 条目。
// 字段名与 W3C 规范一致，前端可以直接 `pc = new RTCPeerConnection({iceServers})`。
type IceServerView struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

// AvConfigView 是 GET /api/v1/av/config 的响应体。
//
// 🔴 三个「开关」布尔（av / voice_call / video_call）是**功能开关**，
// **不是**能力原因码。能力判定有 14 个 reasonCode，它回答的是「这台设备行不行」；
// 这里是「站点开没开这个功能」。把它塞进 reasonCode 会污染「能力」语义，
// 也会让灰度期用户在探测页看到一堆红码 —— 而他们的设备其实完全没问题。
//
// VoiceMsg 与 VoiceCall 分开下发的原因：语音消息是「文本链路 + blob」的延伸，
// 风险远低于实时通话。出问题时能只关通话，别把已经能用的语音消息一起停掉。
type AvConfigView struct {
	Av            bool `json:"av"`
	VoiceMsg      bool `json:"voice_msg"`
	VoiceCall     bool `json:"voice_call"`
	VideoCall     bool `json:"video_call"`
	Relay         bool `json:"relay"`
	CrossNode     bool `json:"cross_node"`
	RingTimeoutMS int  `json:"ring_timeout_ms"`
	IceTTL        int  `json:"ice_ttl"`
	// IceServers 在 av=false 时是**空数组**（不是 null）：前端会直接把它传给
	// RTCPeerConnection，null 与 [] 在 JS 里的行为不同，前端不该为此写判空。
	IceServers []IceServerView `json:"ice_servers"`
}
