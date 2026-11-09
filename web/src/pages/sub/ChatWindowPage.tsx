// 聊天窗口（v0.9.0 重做气泡区）。
//
// 本轮修的三处「装好了没通电」：
//   1. 群聊不渲染发送者 —— 5 人以上房间分不清谁在说话（只用了 m.sender 判左右）；
//   2. 历史只能看最近 50 条 —— 后端 before 游标 + has_more 一直可用，页面从不调用；
//   3. 时间无处可看 —— 气泡不渲染任何时间字段，找一句话要凭记忆。
//
// 分页的实现要点是「滚动锚点」：向前插入历史时必须把 scrollTop 补偿相同的增量，
// 否则内容一插入视图就跳回顶部，用户永远追不上自己刚才看的那条。
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { useAuth } from '../../auth';
import { useRealtime } from '../../realtime';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import { BOT_PRIVACY_NOTICE } from './admin/botApi';
import { Avatar } from '../../components/Avatar';
import { ImageMessage } from '../../components/ImageMessage';
import { ActionSheet } from '../../components/ActionSheet';
import { useLongPress } from '../../components/useLongPress';
import { CHAT_IMAGE_OPTIONS, compressImage, uploadImage } from '../../upload';
import { copyText } from '../../clipboard';
import { newId } from '../../uuid';
import type { MessageView } from '../../types';
import type { OpenChatParams } from '../../realtime';

/** 相邻两条消息间隔超过该值时插入时间分隔（与微信的会话节奏一致）。 */
const TIME_GAP_MS = 5 * 60 * 1000;
/** 距底部小于该像素即视为「贴底」，新消息才自动滚到底。 */
const STICK_THRESHOLD_PX = 80;
/** 草稿按会话键存 localStorage：切换会话再回来，打了一半的字还在。 */
const DRAFT_PREFIX = 'dangerous.draft.';

/**
 * 正在发送的照片。压缩完成后立刻用本地 objectURL 显示，不等服务器回包：
 * 手机照片压缩 + 公网上行要几秒，中间空着会让人以为没发出去。
 */
interface PendingPhoto {
  url: string;
  /** 0–1 的上行进度。 */
  progress: number;
  blob: Blob;
  failed: boolean;
}

function pad2(n: number): string {
  return String(n).padStart(2, '0');
}

function dividerText(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const now = new Date();
  const hm = `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  const sameDay = d.toDateString() === now.toDateString();
  if (sameDay) return hm;
  const yesterday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1);
  if (d.toDateString() === yesterday.toDateString()) return `昨天 ${hm}`;
  if (d.getFullYear() === now.getFullYear()) return `${d.getMonth() + 1}月${d.getDate()}日 ${hm}`;
  return `${d.getFullYear()}年${d.getMonth() + 1}月${d.getDate()}日 ${hm}`;
}

function shouldShowDivider(prev: MessageView | undefined, cur: MessageView): boolean {
  if (!prev) return true;
  const a = new Date(prev.created_at).getTime();
  const b = new Date(cur.created_at).getTime();
  if (Number.isNaN(a) || Number.isNaN(b)) return false;
  if (new Date(prev.created_at).toDateString() !== new Date(cur.created_at).toDateString()) return true;
  return b - a > TIME_GAP_MS;
}

/** 撤回窗口，与服务端 store.RecallMessage 里的 2 分钟保持一致。 */
const RECALL_WINDOW_MS = 2 * 60 * 1000;

/**
 * 常用表情。刻意只用 Unicode 字符，不用图片表情包：
 *  · 走现有的 text 密文通道，不需要新 kind、不需要迁移；
 *  · 跟着系统字体走，老设备上不会因为缺图片空出一块；
 *  · 对方即使没有对应字形，也能看到系统给的兜底方块，而不是永远加载中的图。
 */
const EMOJIS = [
  '😀', '😁', '😂', '🤣', '😊', '😍', '😘', '😜',
  '🤔', '🤨', '😐', '😶', '🙄', '😏', '😒', '😔',
  '😞', '😣', '😖', '😫', '😤', '😡', '🤯', '😳',
  '🥺', '😭', '😢', '😥', '😓', '🤗', '🤝', '👍',
  '👎', '👌', '✌️', '🙏', '💪', '👏', '🎉', '🎊',
  '🔥', '💯', '⭐️', '✨', '❤️', '💔', '🌹', '🌞',
  '🌙', '☕️', '🍺', '🍚', '🍜', '🍉', '🍎', '🎂',
  '🎁', '🚀', '⚽️', '🏀', '✅', '❌', '👀', '💤',
];
const EMOJI_RECENT_KEY = 'dangerous.emoji.recent';
const EMOJI_RECENT_MAX = 16;

function loadRecentEmoji(): string[] {
  try {
    const raw = localStorage.getItem(EMOJI_RECENT_KEY);
    if (!raw) return [];
    const arr = JSON.parse(raw) as unknown;
    if (!Array.isArray(arr)) return [];
    return arr.filter((x): x is string => typeof x === 'string').slice(0, EMOJI_RECENT_MAX);
  } catch {
    return [];
  }
}

/**
 * 复制文本。抽到 src/clipboard.ts 是因为管理后台的一次性口令也要复制 ——
 * 两处都要处理「老内核没有 navigator.clipboard」这个坑，不该各写一遍。
 */

interface MessageItemProps {
  m: MessageView;
  mine: boolean;
  isRoom: boolean;
  senderName: string;
  myAvatar: string | null;
  myName: string;
  onOpenImage: () => void;
  onRecall: () => void;
  onDelete: () => void;
  onToast: (msg: string) => void;
}

/**
 * 一条消息。长按弹菜单：复制 / 撤回（自己的、2 分钟内）/ 删除（仅本机）。
 *
 * 拆成独立组件不是为了复用，而是因为 useLongPress 是 hook ——
 * 在 messages.map 里直接调 hook 会违反 hooks 规则（数量随消息条数变化）。
 */
function MessageItem({
  m, mine, isRoom, senderName, myAvatar, myName, onOpenImage, onRecall, onDelete, onToast,
}: MessageItemProps) {
  const [sheetOpen, setSheetOpen] = useState(false);
  const lp = useLongPress(() => setSheetOpen(true));

  // 已撤回：不画气泡，居中一条灰字（与时间分隔同一节奏），
  // 这样它既不像一条正常消息，也还能看出「这里原本有条消息」。
  if (m.recalled) {
    return (
      <div className="msg-recalled">
        <span>{mine ? '你撤回了一条消息' : `${senderName} 撤回了一条消息`}</span>
      </div>
    );
  }

  const createdMs = new Date(m.created_at).getTime();
  const canRecall =
    mine && m.kind !== 'system' && !Number.isNaN(createdMs) &&
    Date.now() - createdMs <= RECALL_WINDOW_MS;
  const isImage = m.kind === 'image' && !!m.blob_id;
  // v0.19.0 / R7：机器人 sender 恒定展示「AI」标识，不可关闭。
  const fromBot = !!m.sender?.is_bot;

  const actions = [];
  if (!isImage) {
    actions.push({
      key: 'copy',
      label: '复制',
      onSelect: () => {
        void copyText(m.text).then((ok) => onToast(ok ? '已复制' : '复制失败，请长按文字手动选择'));
      },
    });
  }
  if (canRecall) {
    actions.push({
      key: 'recall',
      label: '撤回',
      hint: '2 分钟内',
      danger: true,
      onSelect: onRecall,
    });
  }
  actions.push({
    key: 'delete',
    label: '删除',
    hint: '仅本机',
    danger: true,
    onSelect: onDelete,
  });

  return (
    <>
      <div className={`msg-row ${mine ? 'mine' : 'other'}`}>
        {!mine && (
          <Avatar objectKey={m.sender?.avatar_object ?? null} name={senderName} size={34} />
        )}
        <div className="msg-main">
          {!mine && isRoom && (
            <div className="msg-sender">
              {senderName}
              {fromBot && <span className="bot-ai-chip">AI</span>}
            </div>
          )}
          {!mine && !isRoom && fromBot && (
            <div className="msg-sender"><span className="bot-ai-chip">AI</span></div>
          )}
          <div
            className={`bubble lp-target ${isImage ? 'bubble--img' : ''}`}
            {...lp.handlers}
          >
            {isImage ? (
              <ImageMessage
                blobId={m.blob_id!}
                onClick={() => {
                  // 长按弹出的菜单与「点开大图」不能同时发生。
                  if (lp.consume()) return;
                  onOpenImage();
                }}
              />
            ) : (
              <span className="bubble-text">{m.text}</span>
            )}
          </div>
        </div>
        {mine && <Avatar objectKey={myAvatar} name={myName} size={34} />}
      </div>
      <ActionSheet
        open={sheetOpen}
        onClose={() => setSheetOpen(false)}
        actions={actions}
      />
    </>
  );
}

export default function ChatWindowPage() {
  const nav = useSubNav();
  const rt = useRealtime();
  const { account } = useAuth();
  const params = nav.current?.params ?? {};

  const [key, setKey] = useState('');
  const [text, setText] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [muted, setMuted] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [pendingPhoto, setPendingPhoto] = useState<PendingPhoto | null>(null);
  const [hasMore, setHasMore] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [sendFailed, setSendFailed] = useState(false);
  const [emojiOpen, setEmojiOpen] = useState(false);
  const [recentEmoji, setRecentEmoji] = useState<string[]>(() => loadRecentEmoji());
  const [hint, setHint] = useState('');
  const [announceOpen, setAnnounceOpen] = useState(false);
  // 重试必须复用同一个 client_msg_id，否则服务端幂等键失效 → 重复消息。
  const pendingIdRef = useRef<string | null>(null);
  const fileRef = useRef<HTMLInputElement | null>(null);
  const textRef = useRef<HTMLInputElement | null>(null);
  const bodyRef = useRef<HTMLDivElement | null>(null);
  // 滚动锚点：向前插入历史前记录 scrollHeight，插入后按增量补偿 scrollTop。
  const anchorHeightRef = useRef<number | null>(null);
  const stickBottomRef = useRef(true);
  const loadingMoreRef = useRef(false);
  // 首屏加载完成前不允许「滚到顶自动加载」，否则会一次把全部历史拉回来。
  const readyRef = useRef(false);
  const hasMoreRef = useRef(false);
  // 待发送照片的本地预览地址：卸载 / 发送完成时必须 revoke，否则内存里的
  // Blob 会一直挂着（连续发十几张就是几十 MB）。
  const pendingUrlRef = useRef<string | null>(null);

  const conversationType = params.conversation_type ?? 'direct';
  const peerId = params.peer_id ? Number(params.peer_id) : undefined;
  const roomId = params.room_id ? Number(params.room_id) : undefined;
  const chatParams: OpenChatParams = {
    conversation_type: conversationType,
    conversation_key: params.conversation_key || undefined,
    peer_id: peerId,
    room_id: roomId,
  };

  useEffect(() => {
    let k = params.conversation_key ?? '';
    if (!k) {
      if (conversationType === 'room' && roomId != null) k = `r:${roomId}`;
      else if (conversationType === 'direct' && peerId != null && account) {
        k = `d:${Math.min(account.id, peerId)}:${Math.max(account.id, peerId)}`;
      }
    }
    setKey(k);
    stickBottomRef.current = true;
    void (async () => {
      await rt.openChat(chatParams);
      readyRef.current = true;
      const more = rt.hasMoreFor(k);
      hasMoreRef.current = more;
      setHasMore(more);
    })();
    return () => {
      rt.setActiveKey(null);
      readyRef.current = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const messages = key ? rt.messagesFor(key) : [];

  // 草稿：进入会话时恢复，切换会话时各自保存（localStorage，不落服务端）。
  useEffect(() => {
    if (!key) return;
    try {
      setText(localStorage.getItem(DRAFT_PREFIX + key) ?? '');
    } catch {
      setText('');
    }
    pendingIdRef.current = null;
    setSendFailed(false);
  }, [key]);

  function updateText(v: string) {
    setText(v);
    try {
      if (v) localStorage.setItem(DRAFT_PREFIX + key, v);
      else localStorage.removeItem(DRAFT_PREFIX + key);
    } catch {
      /* 隐私模式写不进去：只是丢草稿，不影响发送 */
    }
  }

  useLayoutEffect(() => {
    const el = bodyRef.current;
    if (!el) return;
    const anchor = anchorHeightRef.current;
    if (anchor != null) {
      el.scrollTop += el.scrollHeight - anchor;
      anchorHeightRef.current = null;
      return;
    }
    if (stickBottomRef.current) el.scrollTop = el.scrollHeight;
  }, [messages]);

  // 本地预览插入时也要贴底，否则缩略图出现在视口外，用户以为没发出去。
  useLayoutEffect(() => {
    if (!pendingPhoto || !stickBottomRef.current) return;
    const el = bodyRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [pendingPhoto?.url]);

  // 表情面板一展开，可视区就矮了一截。此时如果用户原本贴着底，
  // 必须重新贴底，否则最后一条消息被新出现的面板挤到看不见的地方。
  useLayoutEffect(() => {
    if (!emojiOpen) return;
    const el = bodyRef.current;
    if (el) el.scrollTop = el.scrollHeight;
    stickBottomRef.current = true;
  }, [emojiOpen]);

  const loadEarlier = useCallback(async () => {
    if (loadingMoreRef.current || !hasMoreRef.current) return;
    const el = bodyRef.current;
    anchorHeightRef.current = el ? el.scrollHeight : null;
    loadingMoreRef.current = true;
    setLoadingMore(true);
    try {
      const res = await rt.loadMore(chatParams);
      hasMoreRef.current = res.has_more;
      setHasMore(res.has_more);
    } catch (err) {
      anchorHeightRef.current = null;
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      loadingMoreRef.current = false;
      setLoadingMore(false);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [rt, conversationType, peerId, roomId]);

  function onScroll() {
    const el = bodyRef.current;
    if (!el) return;
    stickBottomRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < STICK_THRESHOLD_PX;
    if (readyRef.current && el.scrollTop < 24) void loadEarlier();
  }

  const conv = rt.conversations.find((c) => c.conversation_key === key);
  const title =
    params.title ||
    (conv?.peer ? conv.peer.nickname || conv.peer.username : '') ||
    (conv?.room ? conv.room.name : '') ||
    (key ? '聊天' : '加载中…');
  // 群聊要渲染发送者身份；私聊只有对方一个人，不必重复昵称。
  const isRoom = conversationType === 'room';
  // v0.19.0 / v2：含机器人的会话展示统一全局性隐私话术；
  // 不写例外式表述、不暗示其他会话是端到端加密、不把默认关闭解释成密码学限制。
  const hasBotMessages = messages.some((m) => !!(m.sender && m.sender.is_bot));
  // 群公告优先取会话列表里的房间视图（/conversations 的每个房间项都带最新公告）；
  // 从群详情点「进入聊天」进来时该群可能还没有任何消息、也就没有会话项，
  // 这时用群详情页传来的 announce 兜底 —— 省掉一次「打开聊天就拉全量成员」的请求。
  const roomAnnounce = (conv?.room?.announcement || params.announce || '').trim();

  /** 一闪而过的提示（复制成功等）。不复用错误横幅：那是红色、且会一直挂着。 */
  function showHint(msg: string) {
    setHint(msg);
    window.setTimeout(() => setHint((h) => (h === msg ? '' : h)), 1600);
  }

  /** 把表情插到光标处，而不是一律追加到末尾 —— 在句子中间补一个笑脸是常事。 */
  function insertEmoji(emoji: string) {
    const el = textRef.current;
    const start = el && el.selectionStart != null ? el.selectionStart : text.length;
    const end = el && el.selectionEnd != null ? el.selectionEnd : text.length;
    updateText(text.slice(0, start) + emoji + text.slice(end));
    // 等 React 把新值刷进 input 之后再摆光标，否则 setSelectionRange 会被覆盖。
    window.setTimeout(() => {
      if (!el) return;
      el.focus();
      const pos = start + emoji.length;
      try {
        el.setSelectionRange(pos, pos);
      } catch {
        /* 老内核不支持：光标留在末尾，不影响继续输入 */
      }
    }, 0);
    const next = [emoji, ...recentEmoji.filter((e) => e !== emoji)].slice(0, EMOJI_RECENT_MAX);
    setRecentEmoji(next);
    try {
      localStorage.setItem(EMOJI_RECENT_KEY, JSON.stringify(next));
    } catch {
      /* 隐私模式写不进去：只是丢「最近使用」 */
    }
  }

  async function sendText(retry = false) {
    const t = text.trim();
    if (!t || busy) return;
    const clientMsgId = retry && pendingIdRef.current ? pendingIdRef.current : newId();
    pendingIdRef.current = clientMsgId;
    setBusy(true);
    setError('');
    setSendFailed(false);
    stickBottomRef.current = true;
    try {
      await rt.sendText({
        conversation_type: conversationType,
        peer_id: peerId,
        room_id: roomId,
        text: t,
        client_msg_id: clientMsgId,
      });
      updateText('');
      pendingIdRef.current = null;
      setMuted(false);
    } catch (err) {
      const code = err instanceof Error ? (err as { code?: string }).code : undefined;
      if (code === 'muted') {
        setMuted(true);
        setError('你已被禁言，暂时无法发送消息');
      } else {
        setError(err instanceof Error ? err.message : String(err));
        // 网络类失败：文字留在输入框，允许用同一个 client_msg_id 重试。
        setSendFailed(true);
      }
    } finally {
      setBusy(false);
    }
  }

  /** 丢弃本地预览（发送成功或彻底失败时调用），顺带释放 objectURL。 */
  const dropPending = useCallback(() => {
    if (pendingUrlRef.current) {
      URL.revokeObjectURL(pendingUrlRef.current);
      pendingUrlRef.current = null;
    }
    setPendingPhoto(null);
  }, []);

  // 卸载（退出会话）时把预览地址还回去。
  useEffect(() => dropPending, [dropPending]);

  /** 上传 + 落消息。失败留在气泡上，允许原样重试（blob 还在内存里）。 */
  const uploadAndSend = useCallback(
    async (blob: Blob) => {
      const meta = { conversation_type: conversationType, peer_id: peerId, room_id: roomId };
      try {
        setPendingPhoto((cur) => (cur ? { ...cur, failed: false, progress: 0 } : cur));
        const res = await uploadImage(blob, meta, (p) => {
          const ratio = p.total > 0 ? p.loaded / p.total : 0;
          setPendingPhoto((cur) =>
            cur && !cur.failed ? { ...cur, progress: Math.min(1, ratio) } : cur,
          );
        });
        if (!res.blob_id) throw new Error('上传失败：未返回 blob_id');
        setPendingPhoto((cur) => (cur ? { ...cur, progress: 1 } : cur));
        await rt.sendImage({ ...meta, blob_id: res.blob_id });
        dropPending();
        setMuted(false);
      } catch (err) {
        const code = err instanceof Error ? (err as { code?: string }).code : undefined;
        if (code === 'muted') {
          setMuted(true);
          setError('你已被禁言，暂时无法发送消息');
          dropPending();
        } else if (code === 'payload_too_large') {
          setError('图片过大，请选择更小的图片');
          dropPending();
        } else {
          setError(err instanceof Error ? err.message : String(err));
          // 网络类失败：保留预览，点一下图上的「重试」重发同一份 blob。
          setPendingPhoto((cur) => (cur ? { ...cur, failed: true } : cur));
        }
      }
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [rt, conversationType, peerId, roomId, dropPending],
  );

  async function onPickImage(file: File | undefined) {
    if (!file || uploading) return;
    setUploading(true);
    setError('');
    stickBottomRef.current = true;
    try {
      // 先本地压缩（长边 1600 / ≤900KB）：上行体积小一个数量级，手机流量也省。
      const compressed = await compressImage(file, CHAT_IMAGE_OPTIONS);
      if (pendingUrlRef.current) URL.revokeObjectURL(pendingUrlRef.current);
      const url = URL.createObjectURL(compressed.blob);
      pendingUrlRef.current = url;
      setPendingPhoto({ url, progress: 0, blob: compressed.blob, failed: false });
      await uploadAndSend(compressed.blob);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setUploading(false);
      if (fileRef.current) fileRef.current.value = '';
    }
  }

  return (
    <SubPage title={title} onBack={nav.pop} flush>
      {(error || sendFailed) && (
        <div className="banner sub-banner" data-kind="error">
          <span>{error || '发送失败，请重试'}</span>
          {sendFailed && (
            <button type="button" className="banner-retry" disabled={busy} onClick={() => void sendText(true)}>
              重试
            </button>
          )}
        </div>
      )}
      {muted && <div className="mute-banner">你已被禁言，暂时无法发送消息</div>}

      {/* v0.19.0 / v2 §1.2.1-2：含机器人的会话恒定展示全局性隐私说明（不可关闭）。
          逐字采用统一话术，不写例外式表述、不暗示其他会话是端到端加密。
          本次新增的隐私变化是「内容发送给第三方 AI 厂商」，与加密模型无关。 */}
      {hasBotMessages && (
        <div className="bot-warn bot-warn--chat">{BOT_PRIVACY_NOTICE}</div>
      )}

      {/* 群公告条：只占一行，点一下展开全文。不做自动滚动跑马灯 ——
          公告是「需要时看一眼」的信息，不该在眼前一直动。 */}
      {isRoom && roomAnnounce && (
        <button
          type="button"
          className="room-announce"
          onClick={() => setAnnounceOpen((v) => !v)}
          aria-expanded={announceOpen}
        >
          <span className="room-announce-icon" aria-hidden="true">
            <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
              <path d="M3 11l14-7v16L3 13z" />
              <path d="M7 12v6a2 2 0 0 0 4 0v-4" />
            </svg>
          </span>
          <span className="room-announce-body">
            <span className="room-announce-tag">群公告</span>
            <span className={`room-announce-text${announceOpen ? ' room-announce-text--open' : ''}`}>
              {roomAnnounce}
            </span>
          </span>
        </button>
      )}

      <div className="chat-win">
        <div className="msg-list" ref={bodyRef} onScroll={onScroll}>
          {hasMore && (
            <button type="button" className="load-earlier" disabled={loadingMore} onClick={() => void loadEarlier()}>
              {loadingMore ? '加载中…' : '加载更早消息'}
            </button>
          )}
          {messages.length === 0 && <div className="empty">还没有消息，打个招呼吧</div>}
          {messages.map((m, i) => {
            const mine = m.sender != null && account != null && m.sender.id === account.id;
            const prev = i > 0 ? messages[i - 1] : undefined;
            const senderName = m.sender_deleted
              ? '已注销用户'
              : (m.sender?.nickname || m.sender?.username || '未知用户');
            return (
              <div key={m.message_id}>
                {shouldShowDivider(prev, m) && (
                  <div className="msg-time-divider">
                    <span>{dividerText(m.created_at)}</span>
                  </div>
                )}
                <MessageItem
                  m={m}
                  mine={mine}
                  isRoom={isRoom}
                  senderName={senderName}
                  myAvatar={account?.avatar_object ?? null}
                  myName={account?.nickname || account?.username || '我'}
                  onOpenImage={() => nav.push('image_viewer', { blob_id: m.blob_id! })}
                  onRecall={() => {
                    void rt
                      .recallMessage(m.message_id)
                      .then(() => showHint('已撤回'))
                      .catch((err: unknown) => {
                        const code = err instanceof Error ? (err as { code?: string }).code : undefined;
                        setError(
                          code === 'recall_expired'
                            ? '超过 2 分钟，消息无法撤回'
                            : err instanceof Error
                              ? err.message
                              : '撤回失败，请重试',
                        );
                      });
                  }}
                  onDelete={() => rt.removeLocalMessage(key, m.message_id)}
                  onToast={showHint}
                />
              </div>
            );
          })}

          {pendingPhoto && (
            <div className="msg-row mine">
              <div className="msg-main">
                <div className="bubble bubble--img">
                  <div
                    className={`img-msg img-msg--local${pendingPhoto.failed ? ' img-msg--failed' : ''}`}
                  >
                    <img src={pendingPhoto.url} alt={pendingPhoto.failed ? '发送失败' : '正在发送'} />
                    {!pendingPhoto.failed && (
                      <div className="img-upload-mask">
                        <span>{Math.round(pendingPhoto.progress * 100)}%</span>
                      </div>
                    )}
                    {pendingPhoto.failed && (
                      <button
                        type="button"
                        className="img-retry"
                        onClick={() => void uploadAndSend(pendingPhoto.blob)}
                      >
                        发送失败，点此重试
                      </button>
                    )}
                  </div>
                </div>
              </div>
              <Avatar
                objectKey={account?.avatar_object ?? null}
                name={account?.nickname || account?.username || '我'}
                size={34}
              />
            </div>
          )}
        </div>

        {/* 表情面板：Unicode 字符走文本通道，不需要新消息类型。
            刻意不做「点外面关闭」——面板占了输入法原来的位置，
            手指要去点消息区时会被遮罩吃掉一次点击，反而烦。 */}
        {emojiOpen && (
          <div className="emoji-panel">
            {recentEmoji.length > 0 && (
              <>
                <div className="emoji-head">
                  <span>最近使用</span>
                </div>
                <div className="emoji-grid">
                  {recentEmoji.map((e) => (
                    <button
                      key={`recent-${e}`}
                      type="button"
                      className="emoji-btn"
                      onClick={() => insertEmoji(e)}
                    >
                      {e}
                    </button>
                  ))}
                </div>
              </>
            )}
            <div className="emoji-head">
              <span>常用</span>
            </div>
            <div className="emoji-grid">
              {EMOJIS.map((e) => (
                <button key={e} type="button" className="emoji-btn" onClick={() => insertEmoji(e)}>
                  {e}
                </button>
              ))}
            </div>
          </div>
        )}

        <div className="chat-input">
          <button
            type="button"
            className="chat-input-icon"
            aria-label="发送图片"
            onClick={() => fileRef.current?.click()}
            disabled={uploading}
          >
            <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
              <rect x="3" y="4" width="18" height="16" rx="2" />
              <circle cx="9" cy="10" r="2" />
              <path d="M21 16l-5-5L5 20" />
            </svg>
          </button>
          <button
            type="button"
            className="chat-input-icon"
            aria-label={emojiOpen ? '收起表情' : '表情'}
            aria-expanded={emojiOpen}
            onClick={() => setEmojiOpen((v) => !v)}
          >
            <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
              <circle cx="12" cy="12" r="9" />
              <path d="M8.5 14.5a4.5 4.5 0 0 0 7 0" />
              <path d="M9 9.5h.01M15 9.5h.01" />
            </svg>
          </button>
          <input
            className="chat-input-text"
            ref={textRef}
            value={text}
            onChange={(e) => updateText(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault();
                void sendText();
              }
            }}
            placeholder={uploading ? '图片上传中…' : (isRoom ? '发送消息，@机器人用户名 提问' : '发送消息')}
            disabled={busy || uploading}
          />
          <button
            type="button"
            className="chat-send"
            onClick={() => void sendText()}
            disabled={busy || uploading || !text.trim()}
          >
            发送
          </button>
          <input
            ref={fileRef}
            type="file"
            accept="image/*"
            hidden
            onChange={(e) => void onPickImage(e.target.files?.[0])}
          />
        </div>
      </div>

      {hint && <div className="toast">{hint}</div>}
    </SubPage>
  );
}
