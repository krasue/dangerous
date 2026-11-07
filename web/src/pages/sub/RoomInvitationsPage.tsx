// 聊天群邀请收件箱（v0.9.0，E-NEW-1）。
//
// 为什么必须有这一页：后端 /room-invitations 的 GET / accept / reject 三条路由早已齐全，
// 但前端此前零调用 —— 被邀请人只看到一条 2.6 秒的 toast，永远无法同意，
// 结果「邀请需对方同意」这条硬规则只在文档里成立，房间里永远只有房主一个人。
import { useCallback, useEffect, useState } from 'react';
import { api } from '../../api';
import { useRealtime } from '../../realtime';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import type { RoomInvitationView } from '../../types';

const STATUS_TEXT: Record<string, string> = {
  pending: '待处理',
  accepted: '已加入',
  rejected: '已拒绝',
  expired: '已过期',
};

function timeText(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const now = new Date();
  const sameDay = d.toDateString() === now.toDateString();
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  if (sameDay) return `${hh}:${mm}`;
  return `${d.getMonth() + 1}/${d.getDate()}`;
}

export default function RoomInvitationsPage() {
  const nav = useSubNav();
  const rt = useRealtime();
  const [items, setItems] = useState<RoomInvitationView[] | null>(null);
  const [error, setError] = useState('');
  const [busyId, setBusyId] = useState<number | null>(null);

  const load = useCallback(async () => {
    setError('');
    try {
      const data = await api<{ invitations: RoomInvitationView[] }>('/room-invitations?box=inbox');
      // 待处理排前面，其余按时间倒序（后端已按 created_at desc 返回，这里只稳定分区）。
      const list = [...data.invitations];
      list.sort((a, b) => {
        const ap = a.status === 'pending' ? 0 : 1;
        const bp = b.status === 'pending' ? 0 : 1;
        if (ap !== bp) return ap - bp;
        return a.created_at < b.created_at ? 1 : -1;
      });
      setItems(list);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setItems([]);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  async function accept(inv: RoomInvitationView) {
    setBusyId(inv.id);
    setError('');
    try {
      await api<{ status: string }>(`/room-invitations/${inv.id}/accept`, { method: 'POST' });
      // 后端的会话列表由消息派生，空房间不会出现在 /conversations。
      // 接受后先本地插入条目，用户点「进入聊天」时不会落到一片空白。
      if (inv.room) rt.upsertRoomConversation(inv.room);
      await rt.refreshConversations();
      await load();
      void rt.refreshPending();
    } catch (err) {
      const code = err instanceof Error ? (err as { code?: string }).code : undefined;
      if (code === 'room_full') setError('聊天群已满，暂时无法加入');
      else if (code === 'invite_expired') setError('邀请已过期，请联系邀请人重新邀请');
      else setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusyId(null);
    }
  }

  async function reject(inv: RoomInvitationView) {
    setBusyId(inv.id);
    setError('');
    try {
      await api<{ status: string }>(`/room-invitations/${inv.id}/reject`, { method: 'POST' });
      await load();
      void rt.refreshPending();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusyId(null);
    }
  }

  const pending = (items ?? []).filter((i) => i.status === 'pending');
  const handled = (items ?? []).filter((i) => i.status !== 'pending');

  function renderItem(inv: RoomInvitationView) {
    const roomName = inv.room?.name ?? '聊天群';
    const inviterName = inv.inviter?.nickname || inv.inviter?.username || '有人';
    const isPending = inv.status === 'pending';
    return (
      <div className="list" key={inv.id}>
        <div className="cell cell--invite">
          <span className="avatar room-avatar" aria-hidden="true">
            <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round">
              <path d="M4 11l8-7 8 7" />
              <path d="M6 9.5V20h12V9.5" />
            </svg>
          </span>
          <div className="body">
            <div className="row1">
              <span className="name">{roomName}</span>
              <span className="time">{timeText(inv.created_at)}</span>
            </div>
            <div className="row2">
              <span className="preview">
                {inviterName} 邀请你加入
                {!isPending && ` · ${STATUS_TEXT[inv.status] ?? inv.status}`}
              </span>
            </div>
            {isPending ? (
              <div className="invite-actions">
                <button type="button" className="mini" disabled={busyId === inv.id} onClick={() => void accept(inv)}>
                  接受
                </button>
                <button type="button" className="mini reject" disabled={busyId === inv.id} onClick={() => void reject(inv)}>
                  拒绝
                </button>
              </div>
            ) : inv.status === 'accepted' && inv.room ? (
              <div className="invite-actions">
                <button
                  type="button"
                  className="mini"
                  onClick={() =>
                    nav.push('chat', {
                      conversation_type: 'room',
                      room_id: String(inv.room!.id),
                      title: inv.room!.name,
                    })
                  }
                >
                  进入聊天
                </button>
              </div>
            ) : null}
          </div>
        </div>
      </div>
    );
  }

  return (
    <SubPage title="聊天群邀请" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      {items === null ? (
        <div className="empty">加载中…</div>
      ) : items.length === 0 ? (
        <div className="empty">
          <div className="big">暂无邀请</div>
          <div>被邀请加入聊天群时，邀请会出现在这里</div>
        </div>
      ) : (
        <>
          {pending.length > 0 && (
            <>
              <div className="menu-group-title">待处理（{pending.length}）</div>
              {pending.map(renderItem)}
            </>
          )}
          {handled.length > 0 && (
            <>
              <div className="menu-group-title">已处理</div>
              {handled.map(renderItem)}
            </>
          )}
        </>
      )}
    </SubPage>
  );
}
