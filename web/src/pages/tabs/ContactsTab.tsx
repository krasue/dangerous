// 通讯录页：搜索入口 + 「新的朋友」+「聊天群邀请」+ 好友列表（GET /friends）。
// 两个入口的角标统一来自 RealtimeProvider 的待处理计数——
// 以前只有「聊天群邀请」自己拉一次数，好友申请进来完全没有任何提示。
import { useEffect, useState } from 'react';
import { api } from '../../api';
import { useSubNav } from '../SubPage';
import { useRealtime } from '../../realtime';
import { Avatar } from '../../components/Avatar';
import type { FriendView } from '../../types';

export interface ContactsTabProps {
  /** 下拉刷新时由 MainLayout 递增，触发重新拉取。 */
  refreshTick?: number;
}

export default function ContactsTab({ refreshTick = 0 }: ContactsTabProps) {
  const nav = useSubNav();
  const rt = useRealtime();
  const [friends, setFriends] = useState<FriendView[] | null>(null);
  const [error, setError] = useState('');

  useEffect(() => {
    void api<{ friends: FriendView[] }>('/friends')
      .then((d) => setFriends(d.friends))
      .catch((err) => setError(err instanceof Error ? err.message : String(err)));
    void rt.refreshPending();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [refreshTick]);

  return (
    <>
      <div className="search-bar" role="button" tabIndex={0} onClick={() => nav.push('search_user')} onKeyDown={(e) => e.key === 'Enter' && nav.push('search_user')}>
        <span className="search-icon" aria-hidden="true">
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round">
            <circle cx="11" cy="11" r="7" />
            <path d="M21 21l-4.5-4.5" />
          </svg>
        </span>
        <span>搜索</span>
      </div>

      {/* v0.17.0：微信通讯录顶部的彩色圆角方块入口（此前是两个 48px 绿方块）。 */}
      <div className="list">
        <button type="button" className="cell" onClick={() => nav.push('friend_requests')}>
          <span className="entry-icon" data-tone="orange" aria-hidden="true">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
              <circle cx="9.5" cy="8" r="3.4" />
              <path d="M3.4 19.6c0-3.2 2.7-5.1 6.1-5.1s6.1 1.9 6.1 5.1" />
              <path d="M18.6 6.6v5.2M16 9.2h5.2" />
            </svg>
          </span>
          <div className="body">
            <div className="row1">
              <span className="name">新的朋友</span>
              {rt.pendingFriendRequests > 0 && (
                <span className="badge">{rt.pendingFriendRequests > 99 ? '99+' : String(rt.pendingFriendRequests)}</span>
              )}
            </div>
          </div>
        </button>

        <button type="button" className="cell" onClick={() => nav.push('room_invitations')}>
          <span className="entry-icon" data-tone="green" aria-hidden="true">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round">
              <circle cx="8.8" cy="8.2" r="3" />
              <path d="M2.9 19c0-3.1 2.6-4.9 5.9-4.9s5.9 1.8 5.9 4.9" />
              <path d="M16.6 6a2.9 2.9 0 0 1 0 5.5M17.6 14.2c2.1.5 3.5 2 3.5 4.6" />
            </svg>
          </span>
          <div className="body">
            <div className="row1">
              <span className="name">群邀请</span>
              {rt.pendingRoomInvites > 0 && (
                <span className="badge">{rt.pendingRoomInvites > 99 ? '99+' : String(rt.pendingRoomInvites)}</span>
              )}
            </div>
          </div>
        </button>
      </div>

      {error && <div className="banner" data-kind="error">{error}</div>}

      {friends === null ? (
        <div className="empty">加载中…</div>
      ) : friends.length === 0 ? (
        <div className="empty">
          <div className="big">暂无好友</div>
          <div>通过「添加朋友」搜索用户名，添加好友</div>
        </div>
      ) : (
        <div className="list">
          {friends.map((f) => (
            <div
              className="cell"
              key={f.id}
              onClick={() =>
                nav.push('user_profile', {
                  account_id: String(f.id),
                  user: JSON.stringify(f as unknown as Record<string, unknown>),
                })
              }
            >
              <Avatar objectKey={f.avatar_object} name={f.nickname || f.username} />
              <div className="body">
                <div className="row1">
                  {/* 备注优先：微信里备注就是「我认这个人」的名字。 */}
                  <span className="name">{f.alias || f.nickname || f.username}</span>
                </div>
              </div>
            </div>
          ))}
        </div>
      )}
    </>
  );
}
