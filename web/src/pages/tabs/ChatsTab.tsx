// 会话列表页（微信「微信」Tab）：消费 RealtimeProvider 的 conversations，点击进入聊天窗口。
//
// v0.13.0：长按一条会话可以「置顶 / 消息免打扰」。这两个开关只影响自己，
// 与管理员禁言（mutes）完全是两件事 —— 后者限制发消息，前者只是阅读偏好。
import { useState } from 'react';
import { useRealtime } from '../../realtime';
import { useSubNav } from '../SubPage';
import { Avatar } from '../../components/Avatar';
import { ActionSheet } from '../../components/ActionSheet';
import { useLongPress } from '../../components/useLongPress';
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
  // 撤回后服务端下发的 text 是空串，必须显式给一句提示，否则预览区一片空白。
  if (m.recalled) return '撤回了一条消息';
  const body = m.kind === 'image' ? '[图片]' : m.text;
  // v0.17.0：群聊预览带发送者昵称（微信同款），否则一屏群消息全是同样的正文，
  // 分不清谁说的。私聊不加前缀。
  if (c.conversation_type === 'room' && m.sender) {
    const who = m.sender.nickname || m.sender.username;
    return `${who}：${body}`;
  }
  return body;
}

function titleOf(c: ConversationView): string {
  if (c.conversation_type === 'room' && c.room) return c.room.name;
  if (c.peer) return c.peer.nickname || c.peer.username;
  return '聊天';
}

/** 免打扰图标：一个划掉的铃铛（比放文字「勿扰」省位置，也不用 emoji）。 */
function MuteMark() {
  return (
    <svg
      width="13"
      height="13"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      aria-hidden="true"
      style={{ color: 'var(--text-3)' }}
    >
      <path d="M6 8a6 6 0 0 1 9.3-5" />
      <path d="M18 9v3l1.6 2.6A1 1 0 0 1 18.7 16H9" />
      <path d="M10.5 20a2 2 0 0 0 3 0" />
      <path d="M3 3l18 18" />
    </svg>
  );
}

function ConversationCell({
  c,
  onOpen,
  onTogglePin,
  onToggleMute,
}: {
  c: ConversationView;
  onOpen: () => void;
  onTogglePin: (next: boolean) => void;
  onToggleMute: (next: boolean) => void;
}) {
  const [sheetOpen, setSheetOpen] = useState(false);
  const lp = useLongPress(() => setSheetOpen(true));
  // v0.20.0：这批未读里有 @ 我的消息。mention_unread 是 unread 的子集，
  // ?? 0 是为了兼容「后端还没升级 / 老缓存」的会话对象（字段缺省也不炸）。
  const mentioned = (c.mention_unread ?? 0) > 0;

  return (
    <>
      <div
        className={`cell lp-target${c.pinned ? ' cell--pinned' : ''}`}
        {...lp.handlers}
        onClick={() => {
          // 长按松手后浏览器会补一个 click，不挡掉就会「弹菜单的同时跳进了会话」。
          if (lp.consume()) return;
          if (sheetOpen) return;
          onOpen();
        }}
      >
        {c.conversation_type === 'room' ? (
          <Avatar objectKey={c.room?.avatar_object || null} name={titleOf(c)} scope="room" />
        ) : (
          <Avatar objectKey={c.peer?.avatar_object ?? null} name={titleOf(c)} />
        )}
        <div className="body">
          <div className="row1">
            <span className="name">{titleOf(c)}</span>
            <span className="cell-flags">
              {c.muted && <MuteMark />}
              <span className="time">{c.last_message ? formatTime(c.last_message.created_at) : ''}</span>
            </span>
          </div>
          <div className="row2">
            <span className="preview">
              {/* v0.20.0：有人在群里 @ 我 —— 预览前给一个显式标记，
                  免打扰的人也不会漏掉「被点名」。 */}
              {mentioned && <span className="badge-mention">[有人@我]</span>}
              {previewOf(c)}
            </span>
            {c.unread > 0 &&
              (c.muted && !mentioned ? (
                // 免打扰只留一个小圆点：不显示数字，也不计入底部 Tab 的总数。
                // 例外（v0.20.0）：这批未读里有 @ 我 → 数字照常显示，
                // 免打扰的意图是「这群太吵」，不是「别叫我的名字」。
                <span className="badge badge--dot" aria-label="有新消息" />
              ) : (
                <span className="badge">{c.unread > 99 ? '99+' : String(c.unread)}</span>
              ))}
          </div>
        </div>
      </div>
      <ActionSheet
        open={sheetOpen}
        title={titleOf(c)}
        onClose={() => setSheetOpen(false)}
        actions={[
          {
            key: 'pin',
            label: c.pinned ? '取消置顶' : '置顶聊天',
            onSelect: () => onTogglePin(!c.pinned),
          },
          {
            key: 'mute',
            label: c.muted ? '开启消息提醒' : '消息免打扰',
            hint: c.muted ? '' : '只影响本机提示',
            onSelect: () => onToggleMute(!c.muted),
          },
        ]}
      />
    </>
  );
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
        <div>去「通讯录」添加好友，或「发现 · 聊天群」建群后开始聊天</div>
      </div>
    );
  }

  // 置顶区在前、其余保持服务端给的「最后消息倒序」。
  // 不用 Array.sort：老引擎的排序不保证稳定，置顶区内部的顺序会随机跳动；
  // 这里靠两次 filter 保住相对顺序，行为在任何引擎上都一样。
  const ordered = [
    ...conversations.filter((c) => c.pinned),
    ...conversations.filter((c) => !c.pinned),
  ];

  return (
    <div className="list">
      {ordered.map((c) => (
        <ConversationCell
          key={c.conversation_key}
          c={c}
          onOpen={() => {
            const params: Record<string, string> = {
              conversation_type: c.conversation_type,
              conversation_key: c.conversation_key,
              title: titleOf(c),
            };
            if (c.peer) params.peer_id = String(c.peer.id);
            if (c.room) params.room_id = String(c.room.id);
            nav.push('chat', params);
          }}
          onTogglePin={(next) => void rt.setConversationPref(c.conversation_key, { pinned: next })}
          onToggleMute={(next) => void rt.setConversationPref(c.conversation_key, { muted: next })}
        />
      ))}
    </div>
  );
}
