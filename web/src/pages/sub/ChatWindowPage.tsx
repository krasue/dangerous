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
import { Avatar } from '../../components/Avatar';
import { ImageMessage } from '../../components/ImageMessage';
import { CHAT_IMAGE_OPTIONS, compressImage, uploadImage } from '../../upload';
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
  // 重试必须复用同一个 client_msg_id，否则服务端幂等键失效 → 重复消息。
  const pendingIdRef = useRef<string | null>(null);
  const fileRef = useRef<HTMLInputElement | null>(null);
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
                <div className={`msg-row ${mine ? 'mine' : 'other'}`}>
                  {!mine && (
                    <Avatar
                      objectKey={m.sender?.avatar_object ?? null}
                      name={senderName}
                      size={34}
                    />
                  )}
                  <div className="msg-main">
                    {!mine && isRoom && <div className="msg-sender">{senderName}</div>}
                    <div className={`bubble ${m.kind === 'image' ? 'bubble--img' : ''}`}>
                      {m.kind === 'image' && m.blob_id ? (
                        <ImageMessage
                          blobId={m.blob_id}
                          onClick={() => nav.push('image_viewer', { blob_id: m.blob_id! })}
                        />
                      ) : (
                        <span className="bubble-text">{m.text}</span>
                      )}
                    </div>
                  </div>
                  {mine && (
                    <Avatar
                      objectKey={account?.avatar_object ?? null}
                      name={account?.nickname || account?.username || '我'}
                      size={34}
                    />
                  )}
                </div>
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
          <input
            className="chat-input-text"
            value={text}
            onChange={(e) => updateText(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault();
                void sendText();
              }
            }}
            placeholder={uploading ? '图片上传中…' : '发送消息'}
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
    </SubPage>
  );
}
