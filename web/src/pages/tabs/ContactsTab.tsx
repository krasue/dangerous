// 通讯录页：搜索入口 + 「新的朋友」+「聊天室邀请」+ 好友列表（GET /friends）。
// 「聊天室邀请」是 v0.9.0 补的入口：后端邀请收件箱一直存在，前端此前零调用，
// 被邀请人只能看到一条 toast 而无法同意。
import { useEffect, useState } from 'react';
import { api } from '../../api';
import { useSubNav } from '../SubPage';
import { Avatar } from '../../components/Avatar';
import type { FriendView, RoomInvitationView } from '../../types';

export default function ContactsTab() {
  const nav = useSubNav();
  const [friends, setFriends] = useState<FriendView[] | null>(null);
  const [pendingInvites, setPendingInvites] = useState(0);
  const [error, setError] = useState('');

  useEffect(() => {
    void api<{ friends: FriendView[] }>('/friends')
      .then((d) => setFriends(d.friends))
      .catch((err) => setError(err instanceof Error ? err.message : String(err)));
    void api<{ invitations: RoomInvitationView[] }>('/room-invitations?box=inbox')
      .then((d) => setPendingInvites(d.invitations.filter((i) => i.status === 'pending').length))
      .catch(() => setPendingInvites(0));
  }, []);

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

      <div className="list">
        <button type="button" className="cell" onClick={() => nav.push('friend_requests')}>
          <div className="avatar add-friend" aria-hidden="true">
            <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round">
              <circle cx="10" cy="8" r="3.5" />
              <path d="M3.5 20c0-3.3 2.7-5.3 6.5-5.3s6.5 2 6.5 5.3M18 8v5M15.5 10.5h5" />
            </svg>
          </div>
          <div className="body">
            <div className="name">新的朋友</div>
          </div>
        </button>

        <button type="button" className="cell" onClick={() => nav.push('room_invitations')}>
          <div className="avatar room-avatar" aria-hidden="true">
            <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round">
              <path d="M4 11l8-7 8 7" />
              <path d="M6 9.5V20h12V9.5" />
            </svg>
          </div>
          <div className="body">
            <div className="row1">
              <span className="name">聊天室邀请</span>
              {pendingInvites > 0 && <span className="badge">{pendingInvites > 99 ? '99+' : String(pendingInvites)}</span>}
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
