// 会话列表页（微信「微信」Tab）：消费 RealtimeProvider 的 conversations，点击进入聊天窗口。
import { useRealtime } from '../../realtime';
import { useSubNav } from '../SubPage';
import { Avatar } from '../../components/Avatar';
import type { ConversationView } from '../../types';

function formatTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const now = new Date();
  const sameDay = d.toDateString() === now.toDateString();
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  if (sameDay) return `${hh}:${mm}`;
  return `${d.getMonth() + 1}/${d.getDate()}`;
}

function previewOf(c: ConversationView): string {
  const m = c.last_message;
  if (!m) return '';
  if (m.kind === 'image') return '[图片]';
  return m.text;
}

function titleOf(c: ConversationView): string {
  if (c.conversation_type === 'room' && c.room) return c.room.name;
  if (c.peer) return c.peer.nickname || c.peer.username;
  return '聊天';
}

export default function ChatsTab() {
  const rt = useRealtime();
  const nav = useSubNav();
  const conversations = rt.conversations;

  if (conversations.length === 0) {
    return (
      <div className="empty">
        <div className="empty-icon" aria-hidden="true">
          <svg width="46" height="46" viewBox="0 0 24 24" fill="currentColor">
            <path d="M12 2C6.5 2 2 6.1 2 11.2c0 2.7 1.3 5.1 3.4 6.8l-.5 2c-.2.8.7 1.4 1.4 1l2.3-1.2c1 .3 2 .4 3.1.4 5.5 0 10-4.1 10-9.2S17.5 2 12 2z" />
          </svg>
        </div>
        <div className="big">暂无会话</div>
        <div>去「通讯录」添加好友，或「发现」里建房后开始聊天</div>
      </div>
    );
  }

  return (
    <div className="list">
      {conversations.map((c) => {
        const unread = rt.unreadFor(c.conversation_key);
        return (
          <div
            className="cell"
            key={c.conversation_key}
            onClick={() => {
              const params: Record<string, string> = {
                conversation_type: c.conversation_type,
                conversation_key: c.conversation_key,
                title: titleOf(c),
              };
              if (c.peer) params.peer_id = String(c.peer.id);
              if (c.room) params.room_id = String(c.room.id);
              nav.push('chat', params);
            }}
          >
            {c.conversation_type === 'room' ? (
              <span className="avatar room-avatar" aria-hidden="true">
                <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round">
                  <path d="M4 11l8-7 8 7" />
                  <path d="M6 9.5V20h12V9.5" />
                </svg>
              </span>
            ) : (
              <Avatar objectKey={c.peer?.avatar_object ?? null} name={titleOf(c)} />
            )}
            <div className="body">
              <div className="row1">
                <span className="name">{titleOf(c)}</span>
                <span className="time">{c.last_message ? formatTime(c.last_message.created_at) : ''}</span>
              </div>
              <div className="row2">
                <span className="preview">{previewOf(c)}</span>
                {unread > 0 && <span className="badge">{unread > 99 ? '99+' : String(unread)}</span>}
              </div>
            </div>
          </div>
        );
      })}
    </div>
  );
}
