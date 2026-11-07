// 聊天窗口：消费 RealtimeProvider 的会话消息；文本 / 图片发送；图片点击进查看器。
// 挂载时 openChat（加载历史 + 标记已读 + 设置 activeKey），卸载时清空 activeKey。
import { useEffect, useRef, useState } from 'react';
import { useAuth } from '../../auth';
import { useRealtime } from '../../realtime';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import { ImageMessage } from '../../components/ImageMessage';
import { uploadImage } from '../../upload';
import type { OpenChatParams } from '../../realtime';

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
  const fileRef = useRef<HTMLInputElement | null>(null);
  const bodyRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    const conversation_type = params.conversation_type ?? 'direct';
    const peer_id = params.peer_id ? Number(params.peer_id) : undefined;
    const room_id = params.room_id ? Number(params.room_id) : undefined;
    const convKey = params.conversation_key || undefined;
    const p: OpenChatParams = { conversation_type, conversation_key: convKey, peer_id, room_id };
    let k = convKey ?? '';
    if (!k) {
      if (conversation_type === 'room' && room_id != null) k = `r:${room_id}`;
      else if (conversation_type === 'direct' && peer_id != null && account) {
        k = `d:${Math.min(account.id, peer_id)}:${Math.max(account.id, peer_id)}`;
      }
    }
    setKey(k);
    void rt.openChat(p);
    return () => {
      rt.setActiveKey(null);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const messages = key ? rt.messagesFor(key) : [];

  useEffect(() => {
    const el = bodyRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [messages.length]);

  const conv = rt.conversations.find((c) => c.conversation_key === key);
  const title =
    params.title ||
    (conv?.peer ? conv.peer.nickname || conv.peer.username : '') ||
    (conv?.room ? conv.room.name : '') ||
    (key ? '聊天' : '加载中…');

  async function sendText() {
    const t = text.trim();
    if (!t || busy) return;
    setBusy(true);
    setError('');
    try {
      await rt.sendText({
        conversation_type: params.conversation_type ?? 'direct',
        peer_id: params.peer_id ? Number(params.peer_id) : undefined,
        room_id: params.room_id ? Number(params.room_id) : undefined,
        text: t,
      });
      setText('');
      setMuted(false);
    } catch (err) {
      const code = err instanceof Error ? (err as { code?: string }).code : undefined;
      if (code === 'muted') {
        setMuted(true);
        setError('你已被禁言，暂时无法发送消息');
      } else {
        setError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      setBusy(false);
    }
  }

  async function onPickImage(file: File | undefined) {
    if (!file || uploading) return;
    setUploading(true);
    setError('');
    try {
      const meta = {
        conversation_type: params.conversation_type ?? 'direct',
        peer_id: params.peer_id ? Number(params.peer_id) : undefined,
        room_id: params.room_id ? Number(params.room_id) : undefined,
      };
      const res = await uploadImage(file, meta);
      if (!res.blob_id) throw new Error('上传失败：未返回 blob_id');
      await rt.sendImage({ ...meta, blob_id: res.blob_id });
      setMuted(false);
    } catch (err) {
      const code = err instanceof Error ? (err as { code?: string }).code : undefined;
      if (code === 'muted') {
        setMuted(true);
        setError('你已被禁言，暂时无法发送消息');
      } else if (code === 'payload_too_large') {
        setError('图片过大，请选择更小的图片');
      } else {
        setError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      setUploading(false);
      if (fileRef.current) fileRef.current.value = '';
    }
  }

  return (
    <SubPage title={title} onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
      {muted && <div className="mute-banner">你已被禁言，暂时无法发送消息</div>}

      <div className="chat-win">
        <div className="msg-list" ref={bodyRef}>
          {messages.length === 0 && <div className="empty">还没有消息，打个招呼吧</div>}
          {messages.map((m) => {
            const mine = m.sender != null && account != null && m.sender.id === account.id;
            return (
              <div key={m.message_id} className={`msg-row ${mine ? 'mine' : 'other'}`}>
                <div className={`bubble ${m.kind === 'image' ? 'bubble--img' : ''}`}>
                  {m.kind === 'image' && m.blob_id ? (
                    <ImageMessage blobId={m.blob_id} onClick={() => nav.push('image_viewer', { blob_id: m.blob_id! })} />
                  ) : (
                    <span className="bubble-text">{m.text}</span>
                  )}
                </div>
              </div>
            );
          })}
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
            onChange={(e) => setText(e.target.value)}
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
