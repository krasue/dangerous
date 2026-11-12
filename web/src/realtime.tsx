// RealtimeProvider：持有唯一 WS 连接，把服务端帧转成会话 / 消息状态，
// 供各 Tab 与二级页通过 useRealtime() 消费（详见 DESIGN §4.4 / §8.4）。
// - 消息按 message_id 幂等去重；activeKey 内的会话不累计未读并即时 ack。
// - 断线由 ws.ts 负责指数退避重连；组件卸载关闭 WS。图片 URL 的 revoke 由各自组件负责。
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useRef,
  useState,
} from 'react';
import type { ReactNode } from 'react';
import { api, getDeviceKey } from './api';
import { newId } from './uuid';
import { useAuth } from './auth';
import { connectWs } from './ws';
import type { WsFrame, WsHandle, WsState, SyncBatchData, NoticeData } from './ws';
import type {
  ConversationView,
  DeviceView,
  MessageView,
  RoomView,
} from './types';

export interface OpenChatParams {
  conversation_type: string;
  conversation_key?: string;
  peer_id?: number;
  room_id?: number;
}

export interface SendTextParams {
  conversation_type: string;
  peer_id?: number;
  room_id?: number;
  text: string;
  /**
   * 客户端幂等键。重试必须复用同一个值 —— 服务端以 (sender, client_msg_id) 去重。
   * 不传则新生成；若每次重试都换新 UUID，服务端的幂等键就形同不存在，
   * 第一次其实已经成功、重试会再发一条一模一样的消息。
   */
  client_msg_id?: string;
  /**
   * v0.20.0：被引用消息的对外 ID。只在真带引用时传 ——
   * 空串会被服务端当成非法 ID 拒掉（invalid_quote），所以这里用「有值才加」。
   */
  quoted_message_id?: string;
}

export interface SendImageParams {
  conversation_type: string;
  peer_id?: number;
  room_id?: number;
  blob_id: string;
}

/**
 * 语音消息（v0.39.0）。
 *
 * 正文不在这里：服务端 `POST /messages` 的 voice 分支**拒绝**客户端上送的正文，
 * 由它自己合成 `[语音] N″` 作为老客户端的兜底显示（见
 * `server/internal/httpapi/messages.go`）。客户端多送一个 text 就是 400。
 */
export interface SendVoiceParams {
  conversation_type: string;
  peer_id?: number;
  room_id?: number;
  blob_id: string;
  /** 1–60000 毫秒。服务端按迁移 0037 的约束逐字校验，超范围 400。 */
  duration_ms: number;
}

export interface RealtimeContextValue {
  connection: WsState;
  syncing: boolean;
  conversations: ConversationView[];
  messagesFor: (key: string) => MessageView[];
  /** 该会话是否还有更早的消息可加载（由 history 接口的 has_more 驱动）。 */
  hasMoreFor: (key: string) => boolean;
  unreadFor: (key: string) => number;
  /** 全部会话的未读总数（Tab 栏「微信」角标）。免打扰会话不计入。 */
  unreadTotal: number;
  /** 待处理的好友申请数（「通讯录」角标）。 */
  pendingFriendRequests: number;
  /** 待处理的群邀请数（「通讯录」「发现」角标）。 */
  pendingRoomInvites: number;
  /** 好友新发朋友圈的条数（「发现」上的红点，进朋友圈页即清零）。 */
  momentBadge: number;
  /** 清空朋友圈红点（进入朋友圈页时调用）。 */
  clearMomentBadge: () => void;
  /**
   * 内容版本号（v0.38.0）：朋友圈 / 公众号后端一变就 +1，页面据此重新拉一次。
   *
   * 🔴 为什么不直接把内容塞进帧里：内容要按收件人过滤（草稿只有作者能看、
   * 朋友圈只有好友能看），而服务端推的是全体在线设备。所以推送只发**信号**，
   * 数据永远走带权限判定的拉接口。这也是「不刷新就能看到」的正确做法：
   * 帧到达 → 页面重拉 → 新内容出现，全程不刷新。
   */
  contentVersion: { moments: number; articles: number };
  /** 重新拉取上面两个待处理计数（好友申请 / 群邀请处理完或被通知后调用）。 */
  refreshPending: () => Promise<void>;
  activeKey: string | null;
  openChat: (params: OpenChatParams) => Promise<void>;
  loadMore: (params: OpenChatParams) => Promise<{ has_more: boolean }>;
  sendText: (params: SendTextParams) => Promise<void>;
  sendImage: (params: SendImageParams) => Promise<void>;
  /** 发一条语音消息（音频已由 `uploadVoice()` 上传拿到 blob_id）。 */
  sendVoice: (params: SendVoiceParams) => Promise<void>;
  /** 撤回自己发的消息（2 分钟窗口，服务端判定）。 */
  recallMessage: (messageId: string) => Promise<void>;
  /** 本地删除一条消息：只影响本机显示，服务端与对方都不受影响。 */
  removeLocalMessage: (key: string, messageId: string) => void;
  /** 会话置顶 / 免打扰（只影响自己）。 */
  setConversationPref: (key: string, patch: { pinned?: boolean; muted?: boolean }) => Promise<void>;
  setActiveKey: (key: string | null) => void;
  refreshConversations: () => Promise<void>;
  /** 创建房间成功后把该房间立即插入本地会话列表（不依赖 WS / 后端返回空房间）。 */
  upsertRoomConversation: (room: RoomView) => void;
  notice: string | null;
  dismissNotice: () => void;
  /**
   * 订阅**全部**下行帧（通用广播），返回退订函数。
   *
   * 🔴 这是 AV 层拿到 `call.*` 帧的唯一入口。`connectWs` 只接受一个 `onFrame`，
   * 而 WS ticket 是 30s TTL + 单次消费 —— 所以任何消费方都**不许自己再连一条
   * WS**（第二张 ticket 拿不到，且两条连接会让 seq 水位互相打架）。帧必须从
   * 这里分流。
   *
   * 🔴 为什么是通用广播，不是 `subscribeCallFrames`（按前缀过滤）：
   * 前缀过滤是「知道得更多才能做得更少」—— 它要求传输层懂 AV 的帧命名约定，
   * 于是帧类型改个前缀、加个子类型，就得改传输层。通用广播只把「这条我要不要」
   * 交给听众自己决定。**一个只知道「有帧来了」的传输层，比一个知道「哪些是
   * AV 帧」的传输层更难出错。**
   *
   * 🔴 订阅**必须**早于建连完成，否则第一条 `call.*` 帧会掉在窗口里。当前由
   * 两件**互不相干**的事共同保证：
   *   1. `CallProvider` 是 `RealtimeProvider` 的子 → React 的 effect 子先父后，
   *      订阅 effect 先跑；
   *   2. 建连本身要 `await` 拿 ticket，那个 `await` 让出后 effect 队列继续跑完
   *      订阅。
   * 这两条**都不是这条不变量自己的表达** —— 谁改其中任何一条（把建连改成同步、
   * 或者把订阅挪进 `useLayoutEffect`、或者把 Provider 换个位置），都要回来读
   * 这里，确认没有丢帧窗口。
   */
  subscribeFrames: (fn: (frame: WsFrame) => void) => () => void;
}

const EMPTY: MessageView[] = [];
/** 会让「待处理」计数变化的通知事件。 */
const PENDING_EVENTS = new Set([
  'friend_request',
  'friend_accepted',
  'room_invite',
  'room_invite_accepted',
]);
const NOTICE_TEXT: Record<string, string> = {
  friend_request: '收到新的好友请求',
  friend_accepted: '对方已通过你的好友请求',
  room_invite: '你被邀请加入聊天群',
  room_invite_accepted: '对方已接受聊天群邀请',
  muted: '你已被禁言',
  unmuted: '你的禁言已解除',
  soft_deleted: '你的账号已被封禁',
  room_dissolved: '聊天群已被解散',
  room_member_removed: '你已被移出聊天群',
  room_role_changed: '你在聊天群中的身份已变更',
  moment_new: '好友发了新的朋友圈',
  moment_like: '有人赞了你的朋友圈',
  moment_comment: '有人评论了你的朋友圈',
  // v0.24.0：跨节点解除好友时，由本节点替对方落库并告知本地用户。
  // 不写这一条的话，客户端会落到「收到一条新通知」的兜底文案 ——
  // 用户看得见提示，却不知道发生了什么。
  friend_removed: '对方已将你从好友中删除',
};

const RealtimeContext = createContext<RealtimeContextValue | null>(null);

export function useRealtime(): RealtimeContextValue {
  const ctx = useContext(RealtimeContext);
  if (!ctx) throw new Error('useRealtime 必须在 RealtimeProvider 内使用');
  return ctx;
}

function sortByTime(arr: MessageView[]): MessageView[] {
  return [...arr].sort((a, b) => (a.created_at < b.created_at ? -1 : a.created_at > b.created_at ? 1 : 0));
}

export default function RealtimeProvider({ children }: { children: ReactNode }) {
  const { account } = useAuth();

  const myIdRef = useRef<number>(account?.id ?? 0);
  useEffect(() => {
    myIdRef.current = account?.id ?? 0;
  }, [account]);

  const seenRef = useRef<Set<string>>(new Set());
  const activeKeyRef = useRef<string | null>(null);
  const loadedRef = useRef<Set<string>>(new Set());
  const cursorRef = useRef<Record<string, number>>({});
  const hasMoreRef = useRef<Record<string, boolean>>({});
  const wsRef = useRef<WsHandle | null>(null);
  const deviceIdRef = useRef<number | null>(null);
  const frameRef = useRef<(f: WsFrame) => void>(() => {});
  // 帧订阅者集合（通用广播）。用 ref 而不是 state：订阅/退订不该触发重渲染，
  // 而且 `onFrame` 是在 connectWs 的回调里跑的，拿不到最新闭包 —— 只有 ref 可靠。
  const frameSubsRef = useRef<Set<(frame: WsFrame) => void>>(new Set());
  const stateRef = useRef<(s: WsState) => void>(() => {});
  const refreshPendingRef = useRef<() => Promise<void>>(async () => {});

  const [conversations, setConversations] = useState<ConversationView[]>([]);
  const [messagesByKey, setMessagesByKey] = useState<Record<string, MessageView[]>>({});
  const [connection, setConnection] = useState<WsState>('connecting');
  const [syncing, setSyncing] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  const [activeKey, setActiveKeyState] = useState<string | null>(null);
  const [pendingFriendRequests, setPendingFriendRequests] = useState(0);
  const [pendingRoomInvites, setPendingRoomInvites] = useState(0);
  // 朋友圈红点：好友发布时 +1，进页面清零。只做「有新内容」提示，不追求精确未读数
  // ——朋友圈没有「已读」语义，数错反而让人以为漏看了。
  const [momentBadge, setMomentBadge] = useState(0);
  const clearMomentBadge = useCallback(() => setMomentBadge(0), []);
  // 内容版本号：后端（本机或对端节点）改了朋友圈/公众号内容时 +1。
  // 页面把这两个数放进 useEffect 依赖里，就会「不刷新重拉」。
  const [contentVersion, setContentVersion] = useState({ moments: 0, articles: 0 });

  // 待处理计数：好友申请 / 群邀请各自算 pending 条数。
  // 这两个数是 Tab 角标的唯一来源——不要在别处再拉一遍，否则两处会不同步。
  const refreshPending = useCallback(async () => {
    const [fr, ri] = await Promise.all([
      api<{ requests: { status: string }[] }>('/friend-requests?box=inbox').catch(() => null),
      api<{ invitations: { status: string }[] }>('/room-invitations?box=inbox').catch(() => null),
    ]);
    if (fr) setPendingFriendRequests(fr.requests.filter((r) => r.status === 'pending').length);
    if (ri) setPendingRoomInvites(ri.invitations.filter((i) => i.status === 'pending').length);
  }, []);
  refreshPendingRef.current = refreshPending;

  const refreshConversations = useCallback(async () => {
    try {
      const data = await api<{ conversations: ConversationView[] }>('/conversations');
      setConversations(data.conversations);
    } catch {
      /* 网络错误忽略，下次补推 / 刷新会自愈 */
    }
  }, []);

  // 创建房间成功后立即把房间作为会话条目插入本地列表，避免「说话了才出现」。
  // 不依赖 WS / 后端是否返回空房间（/conversations 由消息派生，无消息房间不返回）。
  const upsertRoomConversation = useCallback((room: RoomView) => {
    const key = `r:${room.id}`;
    setConversations((prev) => {
      const idx = prev.findIndex((c) => c.conversation_key === key);
      const cv: ConversationView = {
        conversation_key: key,
        conversation_type: 'room',
        room,
        unread: 0,
        updated_at: room.created_at,
        last_message: undefined,
        pinned: false,
        muted: false,
        // 新建的群不可能有未读，更不可能有人 @ 我（v0.20.0）。
        mention_unread: 0,
      };
      if (idx >= 0) {
        const next = [...prev];
        next[idx] = { ...next[idx], room };
        return next;
      }
      return [cv, ...prev];
    });
  }, []);

  async function ensureDeviceId(): Promise<number | null> {
    if (deviceIdRef.current != null) return deviceIdRef.current;
    try {
      const data = await api<{ devices: DeviceView[] }>('/devices');
      const mine = data.devices.find((d) => d.device_key === getDeviceKey());
      if (mine) {
        deviceIdRef.current = mine.id;
        return mine.id;
      }
    } catch {
      /* ignore */
    }
    return null;
  }

  const ack = useCallback(async (ids: string[]) => {
    if (ids.length === 0) return;
    const ws = wsRef.current;
    if (ws) {
      ws.send('ack', { message_ids: ids });
      return;
    }
    // WS 不可用时的 REST 兜底（需数字 device_id）。
    try {
      const id = deviceIdRef.current ?? (await ensureDeviceId());
      if (id != null) {
        await api<{ acked: number }>('/messages/ack', {
          method: 'POST',
          body: JSON.stringify({ device_id: id, message_ids: ids }),
        });
      }
    } catch {
      /* 兜底失败忽略：下次补推会重发 */
    }
  }, []);

  function conversationKeyOf(params: {
    conversation_type?: string;
    conversation_key?: string;
    peer_id?: number;
    room_id?: number;
  }): string {
    if (params.conversation_key) return params.conversation_key;
    if (params.conversation_type === 'room' && params.room_id != null) return `r:${params.room_id}`;
    if (params.conversation_type === 'direct' && params.peer_id != null) {
      const me = myIdRef.current;
      const a = Math.min(me, params.peer_id);
      const b = Math.max(me, params.peer_id);
      return `d:${a}:${b}`;
    }
    return '';
  }

  function bumpUnread(key: string) {
    setConversations((prev) => {
      const idx = prev.findIndex((c) => c.conversation_key === key);
      if (idx < 0) {
        void refreshConversations();
        return prev;
      }
      const next = [...prev];
      next[idx] = { ...next[idx], unread: next[idx].unread + 1 };
      return next;
    });
  }

  // ── 已读（v0.9.1）──────────────────────────────────────
  //
  // 旧实现只把本地 unread 置 0，服务端的未读数来自「未 ACK 的送达行」：
  // 进会话只 ACK 首屏 50 条，于是超过 50 条未读的会话角标永远清不掉；
  // 而且 ACK 走 WS 异步，紧随其后的 /conversations 经常把旧值推回来，表现为「消了又回来」。
  //
  // 现在一律以服务端读标记为准：本地先清零（角标必须立刻消失，不能等网络），
  // 再 POST /conversations/read，成功后才重拉会话列表。
  // 同一会话的并发上报做合并：请求在飞时只记一个"待补发"，避免一屏消息打十次接口。
  const readInFlightRef = useRef<Set<string>>(new Set());
  const readAgainRef = useRef<Set<string>>(new Set());

  const postRead = useCallback(
    async (key: string): Promise<void> => {
      if (readInFlightRef.current.has(key)) {
        readAgainRef.current.add(key);
        return;
      }
      readInFlightRef.current.add(key);
      try {
        await api<unknown>('/conversations/read', {
          method: 'POST',
          body: JSON.stringify({ conversation_key: key }),
        });
        await refreshConversations();
      } catch {
        // 离线 / 5xx：本地已清零，下次进会话会再上报一次，不打扰用户。
      } finally {
        readInFlightRef.current.delete(key);
        if (readAgainRef.current.delete(key)) void postRead(key);
      }
    },
    [refreshConversations],
  );

  function markRead(key: string) {
    setConversations((prev) =>
      prev.map((c) =>
        // 已读同时清掉「有人 @ 我」的计数：mention_unread 是 unread 的子集，
        // 只清 unread 会留下一个永远消不掉的 @ 角标。
        c.conversation_key === key && (c.unread !== 0 || c.mention_unread !== 0)
          ? { ...c, unread: 0, mention_unread: 0 }
          : c,
      ),
    );
    void postRead(key);
  }

  function ingestMessages(msgs: MessageView[], isLive: boolean) {
    if (msgs.length === 0) return;
    const fresh = msgs.filter((m) => !seenRef.current.has(m.message_id));
    if (fresh.length === 0) return;

    setMessagesByKey((prev) => {
      const next: Record<string, MessageView[]> = { ...prev };
      for (const m of fresh) {
        const key = m.conversation_key;
        const arr = next[key] ? [...next[key]] : [];
        if (!arr.some((x) => x.message_id === m.message_id)) arr.push(m);
        next[key] = arr;
      }
      for (const k of Object.keys(next)) next[k] = sortByTime(next[k]);
      return next;
    });

    setConversations((prev) => {
      const next = prev.map((c) => {
        const hit = fresh.find((m) => m.conversation_key === c.conversation_key);
        if (hit) {
          return { ...c, last_message: hit, updated_at: hit.created_at };
        }
        return c;
      });
      return next;
    });

    for (const m of fresh) seenRef.current.add(m.message_id);

    if (isLive) {
      for (const m of fresh) {
        if (m.conversation_key !== activeKeyRef.current) bumpUnread(m.conversation_key);
        else markRead(m.conversation_key);
      }
    }

    const unknown = fresh.some(
      (m) => !conversations.some((c) => c.conversation_key === m.conversation_key),
    );
    if (unknown) void refreshConversations();

    void ack(fresh.map((m) => m.message_id));
  }

  function ingestLocal(m: MessageView) {
    if (seenRef.current.has(m.message_id)) return;
    seenRef.current.add(m.message_id);
    setMessagesByKey((prev) => {
      const key = m.conversation_key;
      const arr = prev[key] ? [...prev[key]] : [];
      if (!arr.some((x) => x.message_id === m.message_id)) arr.push(m);
      return { ...prev, [key]: sortByTime(arr) };
    });
    setConversations((prev) => {
      const idx = prev.findIndex((c) => c.conversation_key === m.conversation_key);
      if (idx >= 0) {
        const next = [...prev];
        next[idx] = { ...next[idx], last_message: m, updated_at: m.created_at };
        return next;
      }
      return prev;
    });
    void refreshConversations();
  }

  // 原地改一条已存在的消息（撤回 / 删除后的占位）。
  // 同步改会话列表里的 last_message：否则列表预览还停在原文，撤回等于没生效。
  function patchMessage(key: string, messageId: string, patch: Partial<MessageView>) {
    setMessagesByKey((prev) => {
      const arr = prev[key];
      if (!arr) return prev;
      let hit = false;
      const next = arr.map((m) => {
        if (m.message_id !== messageId) return m;
        hit = true;
        return { ...m, ...patch };
      });
      return hit ? { ...prev, [key]: next } : prev;
    });
    setConversations((prev) =>
      prev.map((c) =>
        c.last_message && c.last_message.message_id === messageId
          ? { ...c, last_message: { ...c.last_message, ...patch } }
          : c,
      ),
    );
  }

  function showNoticeFor(event: string) {
    const msg = NOTICE_TEXT[event] ?? '收到一条新通知';
    setNotice(msg);
    window.setTimeout(() => setNotice((n) => (n === msg ? null : n)), 2600);
  }

  function onFrame(frame: WsFrame) {
    switch (frame.type) {
      case 'sync_start':
        setSyncing(true);
        break;
      case 'sync_batch': {
        const d = frame.data as SyncBatchData;
        ingestMessages(d.messages ?? [], false);
        break;
      }
      case 'sync_end':
        setSyncing(false);
        void refreshConversations();
        break;
      case 'message': {
        const m = frame.data as MessageView;
        ingestMessages([m], true);
        break;
      }
      case 'notice': {
        const d = frame.data as NoticeData;
        if (d.event === 'message_recalled') {
          const p = (d.payload ?? {}) as { message_id?: string; conversation_key?: string };
          if (p.message_id && p.conversation_key) {
            patchMessage(p.conversation_key, p.message_id, { recalled: true, text: '', blob_id: null });
          }
          // 不弹提示条：气泡本身变成「已撤回」比弹一句 toast 更清楚，也不会盖住输入区。
          break;
        }
        showNoticeFor(d.event);
        // 会改变「待处理」数量的事件：申请来了 / 被处理了 / 收到群邀请。
        // 不需要精确识别每一条，凡涉及好友或群邀请就重拉一次（两个轻量 GET）。
        if (PENDING_EVENTS.has(d.event)) void refreshPendingRef.current();
        if (d.event === 'moment_new') setMomentBadge((n) => (n > 99 ? n : n + 1));
        break;
      }
      // v0.38.0：内容变了 → 版本号 +1，页面自己去重拉。
      // 三个帧走同一套处理：谁改的不重要（本机发的、对端同步过来的都会发），
      // 重要的是「屏幕别停在旧快照上」。
      case 'moments_changed':
        setContentVersion((v) => ({ ...v, moments: v.moments + 1 }));
        break;
      case 'articles_changed':
      case 'article_new':
        setContentVersion((v) => ({ ...v, articles: v.articles + 1 }));
        break;
      case 'error':
        // 非致命帧级错误：不关连接，忽略（可在此记日志）。
        break;
      default:
        // 🔴 这里的 `default` 是**必须**的：本函数是副作用分发器，未知帧什么
        // 都不做就是正确行为。对比 `av/frameToAction.ts` 的 switch —— 那里
        // **不许**有 default，因为它是返回值映射，未知帧必须让编译器报错。
        // 判据不是风格，是「这个 switch 的默认行为是『什么都不做』还是『出错了』」。
        break;
    }

    // 通用广播：交给订阅方自己决定要不要这条帧（见 subscribeFrames 的注释）。
    //
    // 🔴 顺序是「先主链路、后订阅者」：消息 / 未读这条路径的正确性排在前面，
    // 它必须先跑完。
    // 🔴 每个订阅者单独 try/catch：这个函数在 onFrame 里，异常冒出去会连带丢掉
    // 同一条帧对主链路的处理 —— 一次 AV 层的小错会被放大成「消息不刷新」。
    // 静默的代价是异常在这里消失；可接受，因为 AV 层有自己的终态与文案，它的
    // 错误不该由传输层替它处理，传输层只负责不让它扩散。
    for (const fn of frameSubsRef.current) {
      try {
        fn(frame);
      } catch {
        // 见上：只隔离，不处理。
      }
    }
  }

  const subscribeFrames = useCallback((fn: (frame: WsFrame) => void) => {
    frameSubsRef.current.add(fn);
    return () => {
      frameSubsRef.current.delete(fn);
    };
  }, []);

  frameRef.current = onFrame;
  stateRef.current = setConnection;

  useEffect(() => {
    const handle = connectWs({
      onFrame: (f) => frameRef.current(f),
      onState: (s) => stateRef.current(s),
    });
    wsRef.current = handle;
    void refreshConversations();
    void refreshPending();
    return () => {
      handle.close();
      wsRef.current = null;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [refreshConversations, refreshPending]);

  async function loadHistory(
    params: OpenChatParams,
    key: string,
    prepend = false,
  ): Promise<{ has_more: boolean }> {
    const qs = new URLSearchParams();
    qs.set('conversation_type', params.conversation_type);
    if (params.peer_id != null) qs.set('peer_id', String(params.peer_id));
    if (params.room_id != null) qs.set('room_id', String(params.room_id));
    if (prepend && cursorRef.current[key] != null) qs.set('before', String(cursorRef.current[key]));
    qs.set('limit', '50');
    const data = await api<{ messages: MessageView[]; has_more: boolean; next_cursor: number }>(
      `/messages/history?${qs.toString()}`,
    );
    setMessagesByKey((prev) => {
      const existing = prev[key] ?? [];
      const merged = prepend ? [...data.messages, ...existing] : [...existing, ...data.messages];
      const map = new Map<string, MessageView>();
      for (const m of merged) map.set(m.message_id, m);
      return { ...prev, [key]: sortByTime(Array.from(map.values())) };
    });
    for (const m of data.messages) seenRef.current.add(m.message_id);
    cursorRef.current[key] = data.next_cursor;
    hasMoreRef.current[key] = data.has_more;
    loadedRef.current.add(key);
    void ack(data.messages.map((m) => m.message_id));
    return { has_more: data.has_more };
  }

  async function openChat(params: OpenChatParams): Promise<void> {
    const key = conversationKeyOf(params);
    if (!key) return;
    activeKeyRef.current = key;
    setActiveKeyState(key);
    if (!loadedRef.current.has(key)) {
      await loadHistory(params, key);
    }
    // 进入即已读：本地清零 + 落服务端读标记（markRead 内部会重拉会话列表）。
    markRead(key);
  }

  function loadMore(params: OpenChatParams): Promise<{ has_more: boolean }> {
    const key = conversationKeyOf(params);
    if (!key) return Promise.resolve({ has_more: false });
    if (!hasMoreRef.current[key]) return Promise.resolve({ has_more: false });
    return loadHistory(params, key, true);
  }

  async function sendText(params: SendTextParams): Promise<void> {
    const body: Record<string, unknown> = {
      client_msg_id: params.client_msg_id ?? newId(),
      conversation_type: params.conversation_type,
      kind: 'text',
      text: params.text,
      device_key: getDeviceKey(),
    };
    if (params.conversation_type === 'direct' && params.peer_id != null) body.peer_id = params.peer_id;
    if (params.conversation_type === 'room' && params.room_id != null) body.room_id = params.room_id;
    // v0.20.0 引用：只有非空才放进 body —— 空串会被服务端判成非法 ID。
    if (params.quoted_message_id) body.quoted_message_id = params.quoted_message_id;
    const m = await api<MessageView>('/messages', { method: 'POST', body: JSON.stringify(body) });
    ingestLocal(m);
  }

  async function sendImage(params: SendImageParams): Promise<void> {
    const body: Record<string, unknown> = {
      client_msg_id: newId(),
      conversation_type: params.conversation_type,
      kind: 'image',
      blob_id: params.blob_id,
      device_key: getDeviceKey(),
    };
    if (params.conversation_type === 'direct' && params.peer_id != null) body.peer_id = params.peer_id;
    if (params.conversation_type === 'room' && params.room_id != null) body.room_id = params.room_id;
    const m = await api<MessageView>('/messages', { method: 'POST', body: JSON.stringify(body) });
    ingestLocal(m);
  }

  /**
   * 语音消息落库（v0.39.0）。
   *
   * 与 `sendImage` 只差 `kind` 与 `duration_ms`：音频已经走 `POST /voices` 上传完毕，
   * 这里只是把 blob_id 挂到一条消息上。**不送 text** —— 服务端 voice 分支
   * 对非空正文直接 400（正文由它合成，防止一条语音伪装成任意文字）。
   */
  async function sendVoice(params: SendVoiceParams): Promise<void> {
    const body: Record<string, unknown> = {
      client_msg_id: newId(),
      conversation_type: params.conversation_type,
      kind: 'voice',
      blob_id: params.blob_id,
      duration_ms: params.duration_ms,
      device_key: getDeviceKey(),
    };
    if (params.conversation_type === 'direct' && params.peer_id != null) body.peer_id = params.peer_id;
    if (params.conversation_type === 'room' && params.room_id != null) body.room_id = params.room_id;
    const m = await api<MessageView>('/messages', { method: 'POST', body: JSON.stringify(body) });
    ingestLocal(m);
  }

  function setActiveKey(key: string | null): void {
    activeKeyRef.current = key;
    setActiveKeyState(key);
  }

  // ── 撤回 / 本地删除 / 会话偏好（v0.13.0）─────────────────
  //
  // 撤回：服务端返回撤回后的消息视图（recalled=true、text 空），直接拿来覆盖本地那条，
  // 不重拉历史 —— 公网隧道下重拉一次整屏消息要好几秒。
  async function recallMessage(messageId: string): Promise<void> {
    const m = await api<MessageView>(`/messages/${encodeURIComponent(messageId)}/recall`, {
      method: 'POST',
    });
    patchMessage(m.conversation_key, m.message_id, { recalled: true, text: '', blob_id: null });
  }

  // 本地删除：只从内存里摘掉。故意不落 localStorage —— 刷新或重新进会话会重新拉回来，
  // 这是「暂时不想看见它」而不是「销毁证据」，撤回才是后者。
  function removeLocalMessage(key: string, messageId: string): void {
    setMessagesByKey((prev) => {
      const arr = prev[key];
      if (!arr) return prev;
      return { ...prev, [key]: arr.filter((m) => m.message_id !== messageId) };
    });
  }

  // 置顶 / 免打扰：先本地生效再上报。等网络回来才变，用户会以为「点了没反应」。
  // 上报失败就重拉会话列表回到服务端真相，不做静默漂移。
  async function setConversationPref(
    key: string,
    patch: { pinned?: boolean; muted?: boolean },
  ): Promise<void> {
    setConversations((prev) =>
      prev.map((c) => (c.conversation_key === key ? { ...c, ...patch } : c)),
    );
    try {
      await api<unknown>('/conversations/prefs', {
        method: 'POST',
        body: JSON.stringify({ conversation_key: key, ...patch }),
      });
    } catch {
      void refreshConversations();
    }
  }

  function messagesFor(key: string): MessageView[] {
    return messagesByKey[key] ?? EMPTY;
  }

  // has_more 存在 ref 里（写入是同步的、不触发重渲染），所以必须由调用方在
  // loadMore 返回后自行 setState；这里只提供只读查询，供聊天页判断是否显示
  // 「加载更早消息」入口。
  function hasMoreFor(key: string): boolean {
    return hasMoreRef.current[key] === true;
  }

  function unreadFor(key: string): number {
    return conversations.find((c) => c.conversation_key === key)?.unread ?? 0;
  }

  function dismissNotice(): void {
    setNotice(null);
  }

  const value: RealtimeContextValue = {
    connection,
    syncing,
    conversations,
    messagesFor,
    hasMoreFor,
    unreadFor,
    unreadTotal: conversations.reduce((sum, c) => sum + (c.unread > 0 && !c.muted ? c.unread : 0), 0),
    pendingFriendRequests,
    pendingRoomInvites,
    momentBadge,
    clearMomentBadge,
    contentVersion,
    refreshPending,
    activeKey,
    openChat,
    loadMore,
    sendText,
    sendImage,
    sendVoice,
    recallMessage,
    removeLocalMessage,
    setConversationPref,
    setActiveKey,
    refreshConversations,
    upsertRoomConversation,
    notice,
    dismissNotice,
    subscribeFrames,
  };

  return <RealtimeContext.Provider value={value}>{children}</RealtimeContext.Provider>;
}
