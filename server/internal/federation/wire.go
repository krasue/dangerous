// S2S 消息投递的线上格式（v0.24.0 / P2）。
//
// 🔴 这里的 `text` 是**明文**。它只存在于一次 TLS 请求的生命周期内：
// 源节点从本机密文里解出来 → 签名发出 → 接收端立刻用**自己的** KEK 重新加密 →
// 明文变量随请求结束一起被 GC。两端都不落盘、不进日志、不进 outbox。
//
// 为什么必须传明文而不能转发密文：`messages.content_cipher` 用各节点自己的
// KEK 加密（AAD 还绑了 conversation_key 与 message_id）。n0 的密文到 n1
// 用 n1 的 KEK 解不开 —— 这不是实现偷懒，是「每个节点独立持有密钥」的必然结果。
// 要把密文搬过去，就得让所有节点共享一把 KEK，那等于全网任意一台机器
// 泄密即全网历史尽失。所以选择「受 TLS 保护的明文 + 接收端重加密」。
//
// 这条取舍的代价必须说清楚：**S2S 端点一旦被冒充，正文就会被读走**。
// 因此该端点只接受已签名清单里同 realm 节点的请求，且逐请求验签 + 防重放。
package federation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// PushMessage 是 POST /api/v1/federation/message 的请求体。
//
// 字段刻意「全量显式」而不是复用内部结构：线上格式与内部模型解耦，
// 内部加字段不会悄悄改变协议；真要改协议必须动这个结构体，改不动就说明不改。
type PushMessage struct {
	MessageID string `json:"message_id"`
	// ClientMsgID 是发送方客户端的幂等键。带给对端只为留痕，
	// 对端的幂等靠 MessageID —— 同一个 client_msg_id 在两台机器上不是同一件事。
	ClientMsgID      string `json:"client_msg_id,omitempty"`
	ConversationType string `json:"conversation_type"`
	ConversationKey  string `json:"conversation_key"`
	SenderID         int64  `json:"sender_id"`
	// PeerID 只在私聊里出现。群消息填 0（零值即「不适用」），
	// 接收端按 conversation_type 决定读哪个字段 —— 不看「哪个字段非零」，
	// 因为 0 号节点 / 0 号账号这类哨兵用法在本项目里已经埋过太多坑（v0.29.0）。
	PeerID int64 `json:"peer_id,omitempty"`
	// RoomID 只在群消息里出现（v0.29.0）。接收端必须用它去本地查群与成员，
	// **不能用消息里的成员列表**：那等于让发送方决定「这条消息该给谁看」。
	RoomID int64  `json:"room_id,omitempty"`
	Kind   string `json:"kind"`
	// DurationMS 只对 kind=voice 有意义（v0.39.0，毫秒，1..60000）。
	// 与 messages.duration_ms 同值：气泡宽度按它映射，接收端没有别的来源。
	// 接收端必须校验范围 —— 一条 duration=10^9 的语音会让前端算出荒谬的宽度。
	DurationMS int `json:"duration_ms,omitempty"`
	// Text 是替换过敏感词的明文（敏感词替换只在源节点做一次，
	// 接收端不再替换：重复替换会把「已替换」的内容再切一刀）。
	Text            string    `json:"text,omitempty"`
	QuotedMessageID string    `json:"quoted_message_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	HitCount        int       `json:"hit_count"`
	// OriginNode 必须等于签名者的节点号。接收端会逐一比对：
	// 允许「来源自称是别人」等于允许任何节点伪造他人消息。
	OriginNode string `json:"origin_node"`
	// Blob 只在 kind=image 时出现（v0.27.0）。
	// **只带元数据，不带字节**：字节由接收端在有人真的查看时回源拉取
	// （见 httpapi/federation_blob.go）。一张 2MB 的图扇给五个节点、
	// 而四个人根本不点开，是把隧道带宽当免费资源用。
	Blob *PushBlob `json:"blob,omitempty"`
}

// PushBlob 是图片消息随消息同步的那一点元数据。
//
// 刻意不含 storage_path / key_version / conversation_key：
//   - storage_path 是**源节点**的磁盘布局，对接收端毫无意义；
//   - key_version 是源节点 KEK 的版本，接收端用不上（它会用本机 KEK 重新加密）；
//   - conversation_key 由接收端从本地 messages 行推导，绝不让发送方指定
//     —— 那等于让对方自己扩权。
type PushBlob struct {
	ID       string `json:"id"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	Mime     string `json:"mime"`
	ByteSize int    `json:"byte_size"`
	// SHA256 是**上传用户原图**的摘要（十六进制）。
	//
	// 🔴 别用它校验回源字节（v0.55 修掉的正是这个错误）。上传路径会按 EXIF
	// 旋正 / 缩放 / 转码重编码，`image_blobs.sha256` 记的是重编码**之前**的原图，
	// 而回源拿到的是重编码**之后**落盘的那份 —— 两者只在「原样透传」的分支里相等。
	// 生产代价：n1 上这个校验每 5 分钟红一次、累计 1307 次，跨节点图片
	// 从 v0.27.0 起一次都没拉成功过。
	//
	// 它仍然要传：接收端把它写进本地的 `sha256` 列，本地幂等重传（同一张原图
	// 再传一次 → 命中同一 blob）靠的就是它。语义与 ImageBlobRow.SHA256 一致。
	SHA256 string `json:"sha256,omitempty"`
	// StoredSHA256 是**落盘那份明文字节**的摘要（十六进制，v0.55）。
	//
	// 这才是回源校验该比的东西。空串表示对端不知道（v0.55 之前的存量行，
	// 或者对端本身就是老版本）—— 接收端收到空串**不是错误**，按退化路径处理。
	//
	// 兼容性：`omitempty` 让老接收端完全忽略这个字段（encoding/json 默认
	// 丢弃未知字段），老发送端不发这个字段时接收端解出空串。两个方向都不会炸。
	StoredSHA256 string `json:"stored_sha256,omitempty"`
	// ExpiresAt 是**源节点**的过期时刻。接收端的 TTL 取两者较小值，
	// 免得源已经删了、这边还挂着一条永远 404 的记录。
	ExpiresAt time.Time `json:"expires_at"`
}

// DecodeDigest 把线上传来的十六进制摘要（PushBlob 的 sha256 / stored_sha256）
// 解成 32 字节。
//
// 返回 nil 表示「不知道 / 不合法」，**不是错误**。这条语义是整个协议的
// 兼容性约定的一部分，别改成返回 error：
//   - 空串：老对端根本没带这个字段（v0.55 之前）；
//   - 长度不对或非 hex：某个对端有格式 bug。
//
// 两种情况接收端都按「没有这个摘要」处理 —— 回源时走退化路径。
// 把格式问题当错误拒收，等于让那张图**永远**看不到，而这次事故的形状
// 正是「一个不该拒收的校验把图片卡死了 4 天」。
//
// ⚠️ 关于 `strings.ToLower`（变异实验的实测结论，别照抄直觉）：
// `hex.DecodeString` **本身就大小写不敏感**，删掉 ToLower 后
// `TestDecodeDigest` 的「大写 hex 也要认」仍然通过（2026-11-15 在
// /tmp 的 worktree 里做过这条变异，8 条变异里只有这一条没被咬住）。
// 所以这一句**不是**「让大写能被解出来」的必需——它留着是为了让**返回值之外**
// 的用法（将来谁要拿 hex 字符串直接比较）不必各自记得归一化。
// 但它现在没有任何测试能钉住它；谁觉得多余，删掉是安全的，
// 只是别再写「删了就会解析失败」这种没核过的理由。
func DecodeDigest(s string) []byte {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return nil
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		return nil
	}
	return b
}

// PushRecall 是 POST /api/v1/federation/recall 的请求体。
//
// 不带正文：撤回的语义就是「把正文抹掉」，再传一遍正文毫无意义。
// SenderID 是撤回发起者，接收端用它做 `sender_id = ?` 的归属校验。
type PushRecall struct {
	MessageID       string `json:"message_id"`
	SenderID        int64  `json:"sender_id"`
	ConversationKey string `json:"conversation_key"`
}

// PushAck 是两种推送的响应体。
//
// Created=false 表示「本地早就有了」——对端重试时这是正常结果，不是错误。
// 把它和 200 一起返回，是为了让源节点的 outbox 能干净地收敛：
// 幂等命中也是成功，否则一次网络抖动就会留下永远重试的任务。
type PushAck struct {
	Created bool `json:"created"`
}

// WireFriendship 是一条好友关系的线上格式（v0.24.0 / P2）。
//
// 只有 (owner, friend, status, created_at) 四个字段：`alias`（备注名）**不同步**。
// 备注是"我给这个人起的外号"，属于本节点的私有视图；同步过去会让对方看到
// 别人怎么叫他，而且两边同时改还会互相覆盖 —— 为一个纯展示字段付出这种代价不值。
type WireFriendship struct {
	OwnerID   int64     `json:"owner_id"`
	FriendID  int64     `json:"friend_id"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// FriendshipPage 是 GET /api/v1/federation/friendships 的响应体。
//
// 分页用键集游标（owner_id, friend_id）而不是 offset：
// 拉取过程中对方随时可能加/删好友，offset 分页会因此漏行或重复行。
// 调用方拿**本页最后一行的**两个 id 作为下一页的 after_*。
type FriendshipPage struct {
	Node        string           `json:"node"`
	Realm       string           `json:"realm"`
	Friendships []WireFriendship `json:"friendships"`
	// More=true 表示"还有下一页"。此时 friendships 必非空 ——
	// 空页 + more=true 是对端实现有 bug，调用方必须停手而不是空转。
	More bool `json:"more"`
}

// 好友关系事件的线上格式（v0.24.0 / P2）。
//
// 为什么好友申请必须跨节点：目录同步让 A 能**搜到**对面节点上的 B，
// 但 friend_requests 一直是本节点私有的 —— A 发出的申请只在 n0 落一行，
// n1 上的 B 永远看不到。于是「两边的人可以互相通信」这件事，卡在了
// 第一步「怎么成为好友」上：加不上好友，后面的消息通道再通也没用。
//
// 五个动作，方向和接收方都不同，这里一次说清（最容易搞反的地方）：
//
//	action    Who acts        各节点要做的事
//	request   FromID 申请 ToID  建一条待处理的申请
//	accept    ToID 接受 FromID  把自己的申请标为已同意 + 建立双向好友
//	reject    ToID 拒绝 FromID  把自己的申请标为被拒
//	cancel    FromID 撤回 ToID  把收到的申请标为已撤回
//	dissolve  FromID 删掉 ToID  解除两人之间的好友关系
//
// 🔴 v0.37.0 起：**事件发往全网所有节点，每台都应用**，不再按「谁需要知道」精确投递。
// 理由见 AppliesHere 的注释 —— 精确投递的前提「用户只在自己家节点登录」在联邦里
// 根本不成立，一旦异地登录，申请就投给了一台他永远不登录的机器。
type PushFriendEvent struct {
	Action string `json:"action"`
	FromID int64  `json:"from_id"`
	ToID   int64  `json:"to_id"`
	// Note 是申请留言（只有 request 用）。它是「给对方看的一句话」，
	// 不是聊天正文，所以走明文并随事件落库是合理的。
	Note       string    `json:"note,omitempty"`
	OccurredAt time.Time `json:"occurred_at"`
}

// 五种好友事件。
const (
	FriendEventRequest  = "request"
	FriendEventAccept   = "accept"
	FriendEventReject   = "reject"
	FriendEventCancel   = "cancel"
	FriendEventDissolve = "dissolve"
)

// AppliesHere 报告「本节点是否应当应用这条好友事件」。
//
// v0.37.0 之前这里是 5×2 的方向矩阵：request 只推给 ToID 的家节点、accept 只推给
// FromID 的家节点……它隐含一个前提——**用户只在自己家节点登录**。联邦存在的意义
// 恰恰是打掉这个前提，于是矩阵变成了故障：
//
//   - A 在 n1 登录（家在 n0）向 n1 上的 B 发申请 → 若按矩阵推给 B 的家节点，
//     而 B 正好在 n0 登录，那条待处理申请就在一台 B 不看的机器上；
//   - B 在 n0 点「同意」→ n0 上根本没有那条申请（申请落在别处），受理直接失败。
//
// 现象是「加了没反应 / 一直等待验证」，两边日志都干净 —— 与方向矩阵写反时的
// 症状一模一样，所以这层要是再留着，迟早还会以别的样子回来。
//
// 现在的模型：**全网广播 + 每台都应用**。每台节点都留一份完整的好友事件状态，
// 谁在哪台登录都能看到、都能受理 —— 这才是「像一台服务器」。
// 于是这里只剩一个否决项：**签名者不能是本节点自己**（自签自取没有合法用途，
// 只可能是配置事故或冒充）。
//
// 信任模型与消息一致（v0.36.1 已认下这个代价）：签名只证明「是清单里那台机器发的」，
// 不证明「它说的事件真的发生过」。好友域仍保留两道结构性约束，缺一不可：
//  1. 消费者必须真有一条**待处理的申请**才建关系（store.ConfirmRemoteFriendAccept），
//     否则任何一台同域机器推一条 accept 就能把两个陌生人变成好友；
//  2. 参与方必须先同步到本机目录，否则 503 让对方重试，而不是凭空造行。
func (e PushFriendEvent) AppliesHere(self, peer int16) bool {
	return self != peer
}

// KnownFriendAction 报告 action 是不是闭集里的值。
//
// 闭集很重要：接收端如果对未知 action 保持沉默（200），一个改坏的对端
// 就能让所有好友事件静默消失；而它自己那边看起来全都成功。
func KnownFriendAction(a string) bool {
	switch a {
	case FriendEventRequest, FriendEventAccept, FriendEventReject,
		FriendEventCancel, FriendEventDissolve:
		return true
	default:
		return false
	}
}

// 跨节点消息接口里的错误码（对端会原样记进 outbox.last_error，便于归因）。
const (
	FedErrBadMessage   = "bad_message"
	FedErrUnknownPeer  = "unknown_peer"
	FedErrNotFriend    = "not_friend"
	FedErrOriginClaim  = "origin_mismatch"
	FedErrUnsupported  = "unsupported"
	FedErrSenderOrigin = "sender_origin_mismatch"
	// FedErrDirPending 表示「这个人我还没同步到」，配 503 返回 ——
	// 它是**可重试**的瞬时状态（节点刚起来、目录还没拉完），
	// 用 4xx 会让对端把它当成永久失败而永久丢消息。
	FedErrDirPending = "directory_pending"
	// FedErrWrongTarget 表示这条事件推给了不该处理它的节点（路由/归属错）。
	FedErrWrongTarget = "wrong_target"
)

// ────────────── 房间目录（v0.28.0 / P4-2）──────────────

// WireRoomMember 是一条房间成员的线上格式。
//
// 与好友关系不同，成员表**整份下发**、不做增量：一个群最多 2000 人，
// 整份几百 KB；换成增量就要记「谁在第几版被踢了」，而这类账一旦错位，
// 表现就是「被踢的人还在收消息」—— 一个只有当事人能发现的故障。
//
// LeftAt 非空表示这个人已经退群/被踢。**不能只是「不下发」**：
// 不下发等于让对端永远以为他还在群里。
type WireRoomMember struct {
	AccountID int64      `json:"account_id"`
	Role      string     `json:"role"`
	JoinedAt  time.Time  `json:"joined_at"`
	LeftAt    *time.Time `json:"left_at,omitempty"`
}

// WireRoom 是一个房间 + 它的整份成员表的线上格式。
//
// 刻意逐字段写出来，不复用 store 的内部结构：线上格式与内部模型解耦，
// 内部加字段不会悄悄改变协议。这里少一个字段（比如 home_node）= 对端
// 无法判断谁能改这个群；多一个字段（比如把密文列带出去）= 泄密。
type WireRoom struct {
	ID                    int64            `json:"id"`
	Name                  string           `json:"name"`
	Description           string           `json:"description"`
	AvatarObject          string           `json:"avatar_object,omitempty"`
	Announcement          string           `json:"announcement,omitempty"`
	AnnouncementUpdatedAt *time.Time       `json:"announcement_updated_at,omitempty"`
	OwnerID               *int64           `json:"owner_id,omitempty"`
	Status                string           `json:"status"`
	MaxMembers            int              `json:"max_members"`
	HomeNode              int16            `json:"home_node"`
	FedSeq                int64            `json:"fed_seq"`
	CreatedAt             time.Time        `json:"created_at"`
	DissolvedAt           *time.Time       `json:"dissolved_at,omitempty"`
	Members               []WireRoomMember `json:"members"`
	// Invitations 是这个群里**待处理**的入群邀请（v0.30.0）。
	//
	// 为什么不是单独一个端点：邀请与成员是同一类东西 —— 都只能由房间的归属节点
	// 决定，都要让另一台机器上的人看得见。合成一页的好处是快照自洽：
	// 不会出现「成员拉到新的、邀请还是旧的」这种中间态。
	//
	// 不带 omitempty：空数组与「字段缺失」在接收端含义完全不同
	// （前者=确实没有待处理邀请，后者=对端是旧版本，别动本地的），
	// 一个 omitempty 就能把这两件事悄悄合并掉。
	Invitations []WireRoomInvite `json:"invitations"`
}

// WireRoomInvite 是一条待处理的入群邀请。
//
// 不带 status 字段：这个通道只传 pending。已处理的历史留在归属节点，
// 传过去只会让「同步」和「历史」两件事混在一起。
type WireRoomInvite struct {
	ID        int64     `json:"id"`
	InviterID int64     `json:"inviter_id"`
	InviteeID int64     `json:"invitee_id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// RoomPage 是 GET /api/v1/federation/rooms 的响应体。
//
// Rooms 用具体类型而不是 json.RawMessage（账号目录用的是后者）：房间带成员表，
// 一层 RawMessage 套一层数组，解错时的报错会指向「第 3 页的第 7 个元素的
// members」，而实际字段拼错在可见层。这里让类型直接对上。
type RoomPage struct {
	Node   string     `json:"node"`
	Realm  string     `json:"realm"`
	Digest string     `json:"digest"`
	Cursor int64      `json:"cursor"`
	More   bool       `json:"more"`
	Rooms  []WireRoom `json:"rooms"`
}

// ────────────────────── 公众号（v0.33.0 / P5-3）──────────────────────

// WireArticle 是一篇文章的线上格式。
//
// 🔴 这里传的是**明文**（Title / Summary / Body），不是密文。
// 各节点的 KEK 各机各配，把 n0 的密文搬到 n1 用 n1 的 KEK 解永远解不开 ——
// 现象是「文章打开是一片乱码」。接收端拿到明文后用**自己的** KEK 重新加密落库。
// 这条取舍与私聊正文的 S2S 投递、图片的懒拉回源完全一致：信任由四头签名
// 与 HTTPS 承担，落盘永远是本机密文。
//
// 逐字段写而不是复用 store.ArticleRow：内部加一列不该悄悄变成协议变更。
type WireArticle struct {
	ID       string `json:"id"`
	AuthorID int64  `json:"author_id"`
	HomeNode int16  `json:"home_node"`
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	Body     string `json:"body"`
	// Cover / Images 带的是**元数据**（PushBlob），不含字节。
	// 字节留在源节点，接收端登记"元数据 + 出处"，真的有人点开时再回源
	// （见 federation_blob.go 的懒拉）。与图片消息同一套取舍。
	Cover *PushBlob `json:"cover,omitempty"`
	// Images 按正文出现顺序排列。
	Images      []PushBlob `json:"images"`
	Status      string     `json:"status"`
	WordCount   int        `json:"word_count"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	TakenDownAt *time.Time `json:"taken_down_at,omitempty"`
	DeletedAt   *time.Time `json:"deleted_at,omitempty"`
	FedSeq      int64      `json:"fed_seq"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// ArticlePage 是 GET /api/v1/federation/articles 的响应体。
type ArticlePage struct {
	Node     string        `json:"node"`
	Realm    string        `json:"realm"`
	Digest   string        `json:"digest"`
	Cursor   int64         `json:"cursor"`
	More     bool          `json:"more"`
	Articles []WireArticle `json:"articles"`
}

// ─────────────────────────── 朋友圈复制（v0.35.0 / P5-4）───────────────────────────
//
// 朋友圈比公众号多一层结构：一件事有三种形态（动态 / 评论 / 点赞），
// 三张表共用一个事件号序列，所以一页响应里三种都可能有 —— 接收端必须
// 先落动态、再落评论与点赞（后两者都有指向 moments 的外键）。
//
// 与文章同一条铁律：正文传的是**明文**，接收端用自己的 KEK 重新加密落库。
// 各机 KEK 不同，搬密文过去只会得到「打开是乱码」。

// WireMoment 是一条动态。AAD 绑 moment:<id>，接收端按同一个字符串重加密。
type WireMoment struct {
	ID       string `json:"id"`
	AuthorID int64  `json:"author_id"`
	HomeNode int16  `json:"home_node"`
	// Text 是**敏感词已替换**的正文（源节点那一步已经做过）。
	// 传原话会绕过接收端的词库，两家机器上的替换结果就不一样了。
	Text string `json:"text"`
	// HitCount 是替换命中数，纯元数据，不含任何原词。
	HitCount   int        `json:"hit_count"`
	Visibility string     `json:"visibility"`
	Images     []PushBlob `json:"images"`
	CreatedAt  time.Time  `json:"created_at"`
	DeletedAt  *time.Time `json:"deleted_at,omitempty"`
	FedSeq     int64      `json:"fed_seq"`
}

// WireMomentComment 是一条评论。AAD 绑 comment:<comment_id>。
type WireMomentComment struct {
	ID       string `json:"id"`
	MomentID string `json:"moment_id"`
	// AuthorID 可空：账号被硬删后评论保留，作者置 NULL（与本地表一致）。
	AuthorID  *int64     `json:"author_id,omitempty"`
	HomeNode  int16      `json:"home_node"`
	Text      string     `json:"text"`
	HitCount  int        `json:"hit_count"`
	CreatedAt time.Time  `json:"created_at"`
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
	FedSeq    int64      `json:"fed_seq"`
}

// WireMomentLike 是一个赞。Removed=true 表示这条是「取消赞」的墓碑。
type WireMomentLike struct {
	MomentID  string    `json:"moment_id"`
	AccountID int64     `json:"account_id"`
	HomeNode  int16     `json:"home_node"`
	Removed   bool      `json:"removed"`
	CreatedAt time.Time `json:"created_at"`
	FedSeq    int64     `json:"fed_seq"`
}

// MomentPage 是 GET /api/v1/federation/moments 的响应体。
type MomentPage struct {
	Node     string              `json:"node"`
	Realm    string              `json:"realm"`
	Digest   string              `json:"digest"`
	Cursor   int64               `json:"cursor"`
	More     bool                `json:"more"`
	Moments  []WireMoment        `json:"moments"`
	Comments []WireMomentComment `json:"comments"`
	Likes    []WireMomentLike    `json:"likes"`
}

// ────────────── 公众号互动（v0.38.0）──────────────
//
// 与朋友圈的三件套同构，但少了「动态」那一类：文章正文走自己的
// article_cursor（/federation/articles），这里只运评论与点赞。
// 分成两条通道是**有意的** —— 正文一篇几十万字，互动一条几十字节，
// 混在一个游标里会让「有人评论了」把整篇正文重拉一遍。

// WireArticleComment 是一条公众号评论。
type WireArticleComment struct {
	ID        string     `json:"id"`
	ArticleID string     `json:"article_id"`
	AuthorID  *int64     `json:"author_id,omitempty"`
	HomeNode  int16      `json:"home_node"`
	Text      string     `json:"text"`
	HitCount  int        `json:"hit_count"`
	CreatedAt time.Time  `json:"created_at"`
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
	FedSeq    int64      `json:"fed_seq"`
}

// WireArticleLike 是一个赞。Removed=true 表示这是「取消赞」的墓碑。
type WireArticleLike struct {
	ArticleID string    `json:"article_id"`
	AccountID int64     `json:"account_id"`
	HomeNode  int16     `json:"home_node"`
	Removed   bool      `json:"removed"`
	CreatedAt time.Time `json:"created_at"`
	FedSeq    int64     `json:"fed_seq"`
}

// ArticleEventPage 是 GET /api/v1/federation/article-events 的响应体。
type ArticleEventPage struct {
	Node     string               `json:"node"`
	Realm    string               `json:"realm"`
	Digest   string               `json:"digest"`
	Cursor   int64                `json:"cursor"`
	More     bool                 `json:"more"`
	Comments []WireArticleComment `json:"comments"`
	Likes    []WireArticleLike    `json:"likes"`
}

// ────────────── 通话信令（v0.39.0）──────────────
//
// 🔴 呼叫信令**不走 outbox**（架构 §2.2）：outbox 是「最终一定送达」的模型
// （1 小时重试窗口、组内串行），而呼叫是「45 秒内有效」的模型。把 invite
// 塞进 outbox 的后果是：① 拿不回同步裁决 → 无法判断是否真的响了 → 幽灵呼叫；
// ② 一条 45s 就过期的事件允许在 1 小时内被重发 20 次 → 一次呼叫两个终态；
// ③ 组内串行 + 25s 首次超时，会让电话的故障拖慢文字消息。
//
// 所以这里是**同步的、不落盘的、不重试的** S2S RPC，跑在既有签名通道上。

// CallSignal 是 POST /api/v1/federation/call/signal 的请求体。
//
// Mode 的两个取值语义完全不同，接收端必须先看它：
//   - "ring"：目标账号可能不在这台机器上 → `not_here` 是**正常答案**；
//   - "relay"：通话已建立、目标被钉在这台机器上 → 找不到会话答 `unknown_call`。
//
// 这两个错误如果混用，跨节点呼叫会变成「有时响有时不响」，而两边日志都干净。
type CallSignal struct {
	Mode        string `json:"mode"`
	CallID      string `json:"call_id"`
	Seq         uint64 `json:"seq"`
	Action      string `json:"action"`
	FromAccount int64  `json:"from_account"`
	ToAccount   int64  `json:"to_account"`
	MediaType   string `json:"media_type"`
	// Frame 是要原样下发的 call.* data（**不含 type**）。
	// 用 any 而不是具体结构：这层的职责是搬运，解析它的知识属于 avcall。
	Frame any `json:"frame,omitempty"`
	// FrameType 只在「帧的 type 无法由 action 推出」时填 —— 目前唯一的情况是
	// answered_elsewhere 那条状态帧（action 仍是 hangup，type 是 call.state）。
	FrameType string `json:"frame_type,omitempty"`
	// ExcludeDevices 支持「接听的那台不必再收到终态帧」。
	ExcludeDevices []string `json:"exclude_devices,omitempty"`
	// DeviceKey 是**发起这次上行的设备**（relay 模式下必填）。
	//
	// 控制器需要它做两件事，缺一个都会出错：
	//  1. accept 的 CAS 要收敛 CalleeDevices 到接听的那一台，否则两台设备
	//     都去建 PC（「手机接了、笔记本也在接、两边都没声音」）；
	//  2. 把帧转回被叫侧时要排除发起设备，否则被叫会收到**自己发的**候选
	//     （表现为「ICE 一直在重协商」）。
	// 它和 ExcludeDevices 不是冗余：Exclude 可能为空（比如 hangup 谁都不用收），
	// 而 DeviceKey 永远回答「是谁发的」。
	DeviceKey string `json:"device_key,omitempty"`
	// Session 只在终态帧上出现：对端节点据此落**自己那一行** call_sessions。
	// 不带它的话，跨节点通话只有在主叫节点查得到记录，被叫那边永远空白。
	Session *CallSessionSnapshot `json:"session,omitempty"`
}

// CallSessionSnapshot 是控制器算好的终态事实，供对端节点照抄落库。
//
// 🔴 时间与时长的**唯一计算方**是控制器（服务端），对端节点只抄不算。
// 两边各算一次的话，同一通电话在两台机器上会有两个 duration_ms，
// 而管理侧的 relay 用量聚合会因此对不上账。
type CallSessionSnapshot struct {
	Result        string    `json:"result"`
	Reason        string    `json:"reason"`
	StartedAt     time.Time `json:"started_at"`
	EndedAt       time.Time `json:"ended_at"`
	DurationMS    int       `json:"duration_ms"`
	RelayUsed     bool      `json:"relay_used"`
	RelayBytesIn  int64     `json:"relay_bytes_in"`
	RelayBytesOut int64     `json:"relay_bytes_out"`
}

// CallSignalAck 是 S2S 通话信令的**永远 200** 的裁决体。
//
// 四种裁决：delivered / not_here / busy / unknown_call。
// 不用 4xx 表达「我这台机器上没有这个人」：那会被 S2SError.Retryable() 归成
// 一类，调用方还得解析 body 才知道原因（directoryPendingErr 的那个坑）。
//
// 🔴 关于「要不要再加一个正交的 busy:bool」：**不加**（v0.39.0 定案）。
// busy 永远只在 delivered=false 时出现，而 delivered 一旦为真就压过一切
// （定案优先级第一档）—— 没有任何消费方需要区分「真忙」与「不在我这」。
// 加一个没人消费的字段，只会让后来的人以为「两节点都回 busy 才叫忙」，
// 写出一条从没被验证过的分支。
type CallSignalAck struct {
	Result string `json:"result"`
	// Devices 回执让控制器知道「振铃打到了哪几个设备」，
	// 用于 accept 之后向其余设备推 answered_elsewhere。
	Devices []string `json:"devices,omitempty"`
}

// S2S 通话裁决的闭集。
const (
	CallResultDelivered   = "delivered"
	CallResultNotHere     = "not_here"
	CallResultBusy        = "busy"
	CallResultUnknownCall = "unknown_call"
)

// KnownCallResult 报告裁决值是否在闭集里（接收端防御：一个改坏的对端
// 回了一个陌生值，不能被当成 delivered 继续走下去）。
func KnownCallResult(r string) bool {
	switch r {
	case CallResultDelivered, CallResultNotHere, CallResultBusy, CallResultUnknownCall:
		return true
	default:
		return false
	}
}

// ────────────── 机器人配置复制（v0.49.0）──────────────
//
// 为什么需要这条通道：账号行是跨节点同步的（accounts 表），但机器人的配置
// 全在**另外三张从不同步的表**里 —— bot_profiles / bot_model_slots /
// bot_personas。于是用户在 n1 私聊一台住在 n0 的机器人时，n1 的
// bot.Service.dispatchDirect 调 GetBot 拿不到行（GetBot 是
// `accounts JOIN bot_profiles`），直接 return —— 一声不吭，两边日志都干净。
//
// 🔴 与消息 / 文章 / 朋友圈的**关键区别**：这里传的是**密文原样**，不是明文。
// 前提是两端共享同一把 DANGEROUS_MESSAGE_KEK（部署时人工核对过 sha256）。
// 密文列（api_key_cipher / headers_json_cipher / body_cipher / parsed_cipher /
// front_cipher）逐字节搬运，接收端用本机 KEK 就能解开 —— 因为
// crypto.BotCredentialAAD 只绑 (bot_id, slot, field)，PersonaAAD 只绑
// (bot_id, persona_id, field)，两者都不含节点号、也不含消息 id，所以搬过去
// 之后 AAD 仍然成立。
//
// 不要"顺手"改成"传明文 + 接收端重加密"：API Key 是**长期凭据**，一旦以明文
// 出现在第二个进程的堆上、日志里、错误串里，泄露面立刻翻倍；而密文搬运的
// 额外成本是零。真出现两端 KEK 不一致，症状是"解密失败"（可定位、可修复），
// 比"凭据在另一台机器的日志里"好查一万倍。
//
// 为什么一个机器人一页一个对象、三张表捆在一起：接收端要求「一个机器人的
// 三张表在同一事务里写完」（见 store.UpsertRemoteBot）。拆成三个端点就会
// 出现「profile 有、slot 还没到」的中间态 —— 那时 GetBot 成功、调用必然失败，
// 症状是「机器人收到消息但不回」，是本项目最难查的一类。

// WireBotProfile 是 bot_profiles 一行的线上格式。
//
// 逐字段写而不是复用 bot.BotProfile：线上格式与内部模型解耦，内部加一列
// 不该悄悄变成协议变更（真要改协议必须动这个结构体，改不动就说明不改）。
type WireBotProfile struct {
	AccountID int64 `json:"account_id"`
	// HomeNode 是归属节点。接收端必须校验它等于签名者 —— 一条「归属为 n0」
	// 的配置由 n1 送来，说明要么对端有 bug，要么有人在伪造请求。
	HomeNode        int16  `json:"home_node"`
	Enabled         bool   `json:"enabled"`
	PrimarySlot     int    `json:"primary_slot"`
	FailoverEnabled bool   `json:"failover_enabled"`
	ContextTurns    int    `json:"context_turns"`
	TimeoutMS       int    `json:"timeout_ms"`
	RatePerMin      int    `json:"rate_per_min"`
	RoomRatePerMin  int    `json:"room_rate_per_min"`
	MaxTriggers     int    `json:"max_triggers"`
	FallbackMode    string `json:"fallback_mode"`
	FallbackText    string `json:"fallback_text"`
	// PersonaID 可空：nil = 这台机器人没有角色卡（v0.46 行为）。
	//
	// 🔴 接收端写它之前必须**先**把 persona 行落库，否则会撞
	// bot_profiles.persona_id → bot_personas(id) 的外键，整个事务回滚，
	// 结果是「这台机器人一条配置都没有」。
	PersonaID *int64    `json:"persona_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// WireBotSlot 是 bot_model_slots 一行的线上格式（含密文）。
//
// api_key_cipher / headers_json_cipher 是 **base64 的密文字节**（Go 对 []byte
// 的默认 JSON 编码），nil 与空串都表示"没设置"。
type WireBotSlot struct {
	Slot        int    `json:"slot"`
	Enabled     bool   `json:"enabled"`
	Protocol    string `json:"protocol"`
	ProviderKey string `json:"provider_key"`
	BaseURL     string `json:"base_url"`
	Model       string `json:"model"`
	// APIKeyCipher 是 BotCredentialAAD(bot_id, slot, "api_key") 下的密文。
	APIKeyCipher  []byte `json:"api_key_cipher,omitempty"`
	APIKeyLast4   string `json:"api_key_last4"`
	APIKeyVersion int    `json:"api_key_version"`
	// HeadersJSONCipher 是 BotCredentialAAD(bot_id, slot, "headers") 下的密文。
	HeadersJSONCipher []byte `json:"headers_json_cipher,omitempty"`
	HeadersKeyVersion int    `json:"headers_key_version"`
	// TemperaturePresent 与 Temperature 必须成对看：前者为假时后者即使有值
	// 也不生效（与库里的 temperature_present 语义一致，见 0018 迁移）。
	TemperaturePresent bool      `json:"temperature_present"`
	Temperature        *float64  `json:"temperature,omitempty"`
	MaxTokens          *int      `json:"max_tokens,omitempty"`
	SystemPrompt       string    `json:"system_prompt"`
	Stream             bool      `json:"stream"`
	TimeoutMS          *int      `json:"timeout_ms,omitempty"`
	ContextTurns       *int      `json:"context_turns,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// WireBotPersona 是 bot_personas 一行的线上格式（含三份密文）。
//
// 🔴 ID 必须原样保留对端给的值：(node_id << 43) | local_seq 是全局 ID 规则
// （见 0039 迁移的文件头）。接收端若用本地序列重新生成，两端 id 就不同，
// 而 bot_profiles.persona_id 指向的是源节点的那个 id —— 结果是"卡同步过来了，
// 但指针指向一张不存在的卡"，运行时永远读不到人设，且没有任何报错。
//
// 三份密文的 AAD 都含 persona_id（PersonaAAD），所以 id 一旦变了，密文也解不开了。
type WireBotPersona struct {
	ID            int64  `json:"id"`
	BotID         int64  `json:"bot_id"`
	Slug          string `json:"slug"`
	Title         string `json:"title"`
	SpecVersion   string `json:"spec_version"`
	CardVersion   int    `json:"card_version"`
	BodyCipher    []byte `json:"body_cipher"`
	ParsedCipher  []byte `json:"parsed_cipher"`
	FrontCipher   []byte `json:"front_cipher,omitempty"`
	ContentRating string `json:"content_rating"`
	ByteSize      int    `json:"byte_size"`
	BodySHA256    []byte `json:"body_sha256"`
	// ScanResult 是原样的 JSON（库里是 jsonb）。用 RawMessage 而不是 string：
	// 接收端要把它写成 jsonb，包一层字符串就得先转义再转义回来。
	ScanResult json.RawMessage `json:"scan_result"`
	ScanAck    bool            `json:"scan_ack"`
	IsActive   bool            `json:"is_active"`
	HomeNode   int16           `json:"home_node"`
	FedSeq     int64           `json:"fed_seq"`
	// OriginNode 是副本来源节点：NULL 表示源节点自己产生的行。
	OriginNode *int16     `json:"origin_node,omitempty"`
	CreatedBy  *int64     `json:"created_by,omitempty"`
	UpdatedBy  *int64     `json:"updated_by,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	DeletedAt  *time.Time `json:"deleted_at,omitempty"`
}

// WireBot 是一台机器人的完整配置（三张表捆成一个对象）。
type WireBot struct {
	Profile  WireBotProfile   `json:"profile"`
	Slots    []WireBotSlot    `json:"slots"`
	Personas []WireBotPersona `json:"personas"`
}

// BotPage 是 GET /api/v1/federation/bots 的响应体。
//
// 分页用键集游标 after_account_id（按 account_id 升序），不用 offset：
// 同步过程中对端随时可能新建/删除机器人，offset 会漏行或重复行。
//
// More=true 时 Bots 必非空 —— 空页 + more=true 是对端游标算错，调用方必须
// 停手（并跳过 prune），而不是空转。
//
// Personas 带 **deleted_at 非空的历史卡**：它们是软删的，接收端保留它们才能
// 满足 bot_profiles.persona_id 的外键（指针可能正好指向一张被软删的卡），
// 也才能让"回滚到上一版人设"在镜像节点上不是空的。
type BotPage struct {
	Node  string    `json:"node"`
	Realm string    `json:"realm"`
	Bots  []WireBot `json:"bots"`
	More  bool      `json:"more"`
}

// ─────────────────── 学习条目复制（v0.53.0）───────────────────
//
// 单开一条通道，不塞进 WireBot：机器人的知识库可以有几千条，而 WireBot 的分页
// 游标是 account_id（一次翻 20 台机器人）。塞进去的后果是「一台带三千条知识的
// 机器人会让它那一页变成几十 MB」，整轮同步直接撞隧道超时，而超时是整轮重来。
//
// 与文章 / 朋友圈的关键差别：**这里搬的是密文，不是明文**。
// 学习条目的 AAD 是 learn:<bot_id>:<item_id>:<field>（不含节点号），两端共享
// 同一把消息 KEK，所以同一份 body_cipher 在接收端仍然解得开。好处是正文
// **从不以明文离开源节点**（连 TLS 之内也不是），坏处是"两端 KEK 必须一致"
// 从一条纪律变成了一条硬前提 —— 不一致时表现为"同步成功、条数对、正文解不开"，
// 所以真实判据只能靠真库用例解密一次（见 learning_pg_test.go）。

// WireLearningItem 是一条学习条目（bot_learning_items 一行）的线上格式。
//
// 🔴 ID 必须原样保留：(node_id << 43) | local_seq 是全局 ID 规则，
// 而 LearnAAD 里含 item_id —— 接收端若用本地序列重新生成，两端 id 不同，
// 密文就永远解不开（GCM 认证失败），表现为「知识同步过去了但一条都用不了」。
//
// State 带 archived 的条目：归档是软删，复制它是对端"这条被删了"的唯一信号
// （见 store/bot_learning_fed.go 的文件头第 3 条）。
type WireLearningItem struct {
	ID          int64  `json:"id"`
	BotID       int64  `json:"bot_id"`
	Scope       string `json:"scope"`
	OwnerUserID *int64 `json:"owner_user_id,omitempty"`
	Kind        string `json:"kind"`
	// TitleCipher 可空：按段落切出来的知识块没有标题（LearnAAD field = title）。
	TitleCipher []byte `json:"title_cipher,omitempty"`
	// BodyCipher 是 LearnAAD(bot_id, item_id, "body") 下的密文，原样搬运。
	BodyCipher []byte `json:"body_cipher"`
	// BodySHA256 是**明文正文**的摘要（32 字节），两端必须逐字节相同：
	// 它是去重键（bot_learning_bot_uniq / bot_learning_user_uniq）的输入。
	BodySHA256 []byte    `json:"body_sha256"`
	BodyChars  int       `json:"body_chars"`
	Source     string    `json:"source"`
	Confidence float64   `json:"confidence"`
	State      string    `json:"state"`
	HomeNode   int16     `json:"home_node"`
	FedSeq     int64     `json:"fed_seq"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	// LastUsedAt 只在"本机使用统计"有意义，接收端**不写出**（见 upsert SQL 的注释），
	// 留在线上格式里是为了让两端结构对得上、便于排查"这条到底被谁用过"。
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// LearningPage 是 GET /api/v1/federation/learning 的响应体。
//
// 分页用 fed_seq 游标（`since`）：这张表的增量信号就是 fed_seq，
// 与 articles / moments 同款。More=true 时 Items 必非空 ——
// 空页 + more=true 是对端游标算错，调用方必须停手而不是空转。
type LearningPage struct {
	Node   string             `json:"node"`
	Realm  string             `json:"realm"`
	Cursor int64              `json:"cursor"`
	Items  []WireLearningItem `json:"items"`
	More   bool               `json:"more"`
}
