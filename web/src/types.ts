// 前后端共享的账号视图类型（脱敏，绝不含密码/手机号密文）。

export interface AccountView {
  id: number;
  username: string;
  nickname: string;
  gender: number | null;
  avatar_object: string | null; // 对象存储键，非访问地址；头像上传尚未开放
  status: string;
  role: string;
  is_admin: boolean;
}

export interface MeResponse extends AccountView {
  must_change_password: boolean;
}

export interface PendingItem extends AccountView {
  /** 手机号选填（v0.9.3）：未填时为空字符串。 */
  phone: string;
  created_at: string;
  /** 注册申请留言：管理员据此判断申请人身份。 */
  apply_note: string;
}

export interface LoginResponse {
  token: string;
  account: AccountView;
  must_change_password: boolean;
}

/** PATCH /me/profile 请求体：只提交发生变化的字段，gender: null 表示清空。 */
export interface UpdateProfileRequest {
  nickname?: string;
  gender?: number | null;
}

/** PATCH /me/profile 响应：与 /me 一致的脱敏账号视图。 */
export type UpdateProfileResponse = AccountView;

/** GET /me/qrcode 响应：真实名片数据，不含任何敏感信息。 */
export interface QrcodeResponse {
  payload: string;
  username: string;
  nickname: string;
}

/** 外观偏好：跟随系统（默认）/ 强制浅色 / 强制深色。 */
export type ThemePreference = 'auto' | 'light' | 'dark';

/** GET /me/privacy 响应 / PATCH /me/privacy 请求体（部分字段）。 */
export interface PrivacySettings {
  searchable_by_username: boolean;
  searchable_by_nickname: boolean;
  searchable_by_phone: boolean;
}

/**
 * 站点备案信息（GET /site/filing 响应，v0.21.0）。
 * icp_url / police_url 由服务端算好 —— 哪个查询平台、哪个参数名，前端不再抄一遍。
 * 两串文本都为空表示管理员没配，前端整块不渲染。
 */
export interface SiteFilingView {
  icp_text: string;
  icp_url: string;
  police_text: string;
  police_url: string;
}

export interface UpdatePrivacyRequest {
  searchable_by_username?: boolean;
  searchable_by_nickname?: boolean;
  searchable_by_phone?: boolean;
}

export const statusLabel: Record<string, string> = {
  active: '已通过',
  pending: '待审批',
  rejected: '已拒绝',
  disabled: '已封禁',
};

export const roleLabel: Record<string, string> = {
  admin: '管理员',
  approver: '审批员',
  user: '普通用户',
};

export const genderLabel: Record<string, string> = {
  '0': '保密',
  '1': '男',
  '2': '女',
};

/** 把后端的 gender 取值转成中文；null 表示未设置。 */
export function genderText(gender: number | null): string {
  if (gender === null) return '未设置';
  return genderLabel[String(gender)] ?? '未知';
}

// ─────────────────────────────────────────────────────────────
// v0.8.0 新增类型（与 server/internal/view/types.go 的 json tag 逐字对齐，snake_case）。
// 绝不出现 camelCase 转换。
// ─────────────────────────────────────────────────────────────

/** 好友项、房间成员、消息 sender、邀请人的最小白名单。 */
export interface PublicUser {
  id: number;
  username: string;
  nickname: string;
  avatar_object: string | null;
  /** v0.19.0：机器人 sender 的恒定 AI 标识；可选以兼容旧后端。 */
  is_bot?: boolean;
}

/** POST /users/search 结果：PublicUser + 关系 + 是否可申请。 */
export interface SearchUser extends PublicUser {
  relationship: 'none' | 'pending' | 'friend' | 'self';
  can_apply: boolean;
}

/** POST /rooms/{id}/invite-search 结果（v0.9.1）：候选人 + 是否好友 / 备注 / 是否已在群。 */
export interface InviteCandidate extends PublicUser {
  is_friend: boolean;
  alias: string;
  already_member: boolean;
}

/** 管理用户列表视图（无 phone 字段）。 */
export interface AdminUser {
  id: number;
  username: string;
  nickname: string;
  gender: number | null;
  avatar_object: string | null;
  status: string;
  role: string;
  is_admin: boolean;
  deleted_at: string | null;
  muted: boolean;
  mute_until: string | null;
  created_at: string;
}

/** v0.20.0：一条消息 @ 到的成员。username 是 @ 的原文，点它可再次 @。 */
export interface MentionView {
  account_id: number;
  username: string;
}

/**
 * v0.20.0：引用块。服务端只存被引用消息的 id、不存原文快照，
 * 这里的内容是读时二次解密现算的 —— 原消息撤回后 recalled 为 true、
 * text 为空串，前端显示「原消息已撤回」而不是空白引用。
 */
export interface QuotedMessageView {
  message_id: string;
  /** 原消息发送者；null 表示对方已注销 / 已删除。 */
  sender: PublicUser | null;
  kind: string;
  /** 摘要，服务端已按 rune 截到 50 字；图片消息恒为空串。 */
  text: string;
  recalled: boolean;
}

/** REST / WS 统一下发的消息视图（已解密、已替换后的文本）。 */
export interface MessageView {
  message_id: string;
  client_msg_id: string | null;
  conversation_type: string;
  conversation_key: string;
  sender: PublicUser | null;
  sender_deleted: boolean;
  kind: string;
  text: string;
  blob_id: string | null;
  /**
   * v0.39.0：语音消息时长（毫秒）。
   *
   * 服务端只在 `kind === 'voice'` 时下发该字段（`omitempty`），非语音消息
   * 恒为 `undefined` —— 所以判断语音一律用 `kind`，**不能**用 `duration_ms != null`，
   * 否则老服务端（还没有这个字段）上的语音会被画成文字。
   */
  duration_ms?: number;
  /** v0.13.0：已撤回。为 true 时 text 恒为空串、blob_id 恒为 null。 */
  recalled: boolean;
  created_at: string;
  /** v0.20.0：@ 到的成员。没有提及时服务端不下发该字段（omitempty）。 */
  mentions?: MentionView[];
  /** v0.20.0：引用块。null / 缺省表示这条消息没有引用。 */
  quoted?: QuotedMessageView | null;
}

/** 会话列表项（私聊 + 房间统一）。 */
export interface ConversationView {
  conversation_key: string;
  conversation_type: string;
  peer?: PublicUser | null;
  room?: RoomView | null;
  last_message?: MessageView | null;
  unread: number;
  updated_at: string;
  /** v0.13.0：我把它置顶了。只影响我的排序。 */
  pinned: boolean;
  /** v0.13.0：我开了消息免打扰。只影响我的角标。 */
  muted: boolean;
  /** v0.20.0：未读里有多少条 @ 了我（是 unread 的子集）。 */
  mention_unread: number;
}

/** GET /friends 的每一项。 */
export interface FriendView extends PublicUser {
  alias: string;
}

/** 好友申请视图。 */
export interface FriendRequestView {
  id: number;
  from_user: PublicUser;
  to_user: PublicUser;
  note: string;
  status: string;
  created_at: string;
  handled_at: string | null;
}

/** 房间列表 / 详情基础视图。 */
export interface RoomView {
  id: number;
  name: string;
  owner: PublicUser | null;
  status: string;
  max_members: number;
  member_count: number;
  created_at: string;
  /** 群头像对象键（空串=未设置）。v0.9.0 起由群主上传。 */
  avatar_object: string;
  /** 群说明（≤200 字）。 */
  description: string;
  /** 群公告（≤500 字，v0.13.0）。空串=没设。 */
  announcement: string;
  /** 群公告最后更新时间；没设过公告时为 null。 */
  announcement_updated_at: string | null;
  /** 群的归属节点号（v0.28.0），如 "n0"。仅用于展示，判断"能不能改"请用 is_home。 */
  home_node?: string;
  /**
   * 这个群是否**归属本节点**（v0.29.0）。
   *
   * 只有归属节点能改群资料 / 头像 / 加人踢人 / 解散，其余节点是只读镜像。
   * 由服务端算好下发 —— 前端不需要知道"我连的是哪台服务器"，
   * 那件事在选点切换、会话交接之后会变，前端自己算必然有时机差。
   *
   * 老服务端不返回该字段时为 undefined，按"可编辑"处理（向后兼容）。
   */
  is_home?: boolean;
}

/** 房间成员项。 */
export interface RoomMemberView {
  user: PublicUser;
  role: string;
  joined_at: string;
}

/**
 * v0.20.0：@ 选择器的候选项（GET /rooms/{id}/members?q=）。
 * 扁平结构：username 是 @ 的原样目标，nickname 只用于展示。
 */
export interface RoomMemberBrief {
  id: number;
  username: string;
  nickname: string;
  avatar_object: string | null;
  /** human / bot：前端据此给机器人加「AI」标识。 */
  account_kind: string;
  /** 群内角色（owner / admin / member）。 */
  role: string;
}

/** 房间详情（含成员列表）。 */
export interface RoomDetailView extends RoomView {
  members: RoomMemberView[];
}

/** 房间邀请视图。 */
export interface RoomInvitationView {
  id: number;
  room: RoomView | null;
  inviter: PublicUser;
  invitee: PublicUser;
  status: string;
  expires_at: string;
  created_at: string;
}

/** 禁言视图。v0.12.0 起带 account（列表接口 LEFT JOIN 出来的被禁言者）。 */
export interface MuteView {
  id: number;
  account_id: number;
  scope: string;
  room_id: number | null;
  mute_until: string | null;
  reason: string;
  created_by: number;
  created_at: string;
  account?: PublicUser | null;
}

/** 词库后台视图。 */
export interface SensitiveTerm {
  id: number;
  term: string;
  rule_type: string;
  scope: string;
  category: string;
  match_mode: string;
  replacement: string;
  source: string;
  priority: number;
  enabled: boolean;
  created_at: string;
  updated_at: string;
}

/** 操作日志视图。 */
export interface AuditRecord {
  id: number;
  admin: PublicUser | null;
  target: PublicUser | null;
  action: string;
  note: string;
  detail: string;
  created_at: string;
}

/** 设备视图。 */
export interface DeviceView {
  id: number;
  device_key: string;
  name: string;
  last_seen_at: string;
  revoked_at: string | null;
}

/** 上传结果（头像 / 图片）通用形状。 */
export interface UploadResult {
  avatar_object?: string;
  width?: number;
  height?: number;
  blob_id?: string;
  expires_at?: string;
  byte_size?: number;
  deduplicated?: boolean;
}

// ─────────────────────────────────────────────────────────────
// v0.10.0 朋友圈（与 server/internal/view/types.go 的 json tag 逐字对齐）
// ─────────────────────────────────────────────────────────────

/** 点赞：谁、什么时候。user 为 null 表示该账号已注销。 */
export interface MomentLikeView {
  user: PublicUser | null;
  created_at: string;
}

/** 评论：text 已是服务端「敏感词替换后」的文本。 */
export interface MomentCommentView {
  comment_id: string;
  author: PublicUser | null;
  text: string;
  created_at: string;
  mine: boolean;
}

/**
 * 一条朋友圈动态。
 * images 是 blob_id 列表（不是 URL）—— 取图仍要带 Bearer 走 /images/{blob_id}。
 * visibility: friends（好友可见）/ private（仅自己）。
 */
export interface MomentView {
  moment_id: string;
  author: PublicUser | null;
  text: string;
  images: string[];
  visibility: string;
  likes: MomentLikeView[];
  comments: MomentCommentView[];
  liked_by_me: boolean;
  created_at: string;
  mine: boolean;
}

/** GET /moments 响应。 */
export interface MomentFeed {
  moments: MomentView[];
  has_more: boolean;
  next_cursor: number;
}

/**
 * GET/POST/DELETE /me/moments-cover 的响应（v0.11.0）。
 * cover_object 为 null 表示「用默认封面」——前端画一层深色渐变，不是坏图。
 */
export interface MomentCover {
  cover_object: string | null;
  width?: number;
  height?: number;
}

/**
 * 公众号文章（v0.33.0）。
 *
 * body 只在详情接口出现（列表接口省略）——一页 20 篇的正文加起来能有几 MB。
 * images / cover_blob 都是 blob_id，取图统一走带 Bearer 的 /images/{blob_id}。
 * can_edit / can_takedown 由服务端算好，前端不再自己推角色。
 */
export interface ArticleView {
  article_id: string;
  author: PublicUser | null;
  title: string;
  summary: string;
  body?: string;
  cover_blob: string;
  images: string[];
  status: 'draft' | 'published' | 'taken_down';
  word_count: number;
  view_count: number;
  published_at: string;
  created_at: string;
  updated_at: string;
  mine: boolean;
  can_edit: boolean;
  can_takedown: boolean;
  /** v0.38.0：点赞数与「我赞过没」。计数是**全网合并后**的（各节点副本已在库里）。 */
  like_count: number;
  liked: boolean;
  comment_count: number;
  /** 只有已发布且未删的文章能评论：草稿/下架的评论区会变成「无主评论」。 */
  can_comment: boolean;
}

/** 公众号评论（v0.38.0）。can_delete 由后端判定：评论作者、文章作者、管理员。 */
export interface ArticleCommentView {
  comment_id: string;
  article_id: string;
  author: PublicUser | null;
  text: string;
  created_at: string;
  mine: boolean;
  can_delete: boolean;
}

/** GET /articles 响应。next 为空表示没有下一页。 */
export interface ArticleFeed {
  articles: ArticleView[];
  next: string;
  mine: boolean;
}
