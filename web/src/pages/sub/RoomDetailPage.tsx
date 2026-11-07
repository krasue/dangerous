// 聊天室详情页：成员列表 + 邀请 / 改群名 / 转让 / 退出 / 解散 / 移除成员（按角色显隐）。
import { useEffect, useState } from 'react';
import { api } from '../../api';
import { useAuth } from '../../auth';
import { useRealtime } from '../../realtime';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import { Avatar } from '../../components/Avatar';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { SearchBox } from '../../components/SearchBox';
import type { RoomDetailView, RoomMemberView, SearchUser } from '../../types';

export default function RoomDetailPage() {
  const nav = useSubNav();
  const rt = useRealtime();
  const { account } = useAuth();
  const params = nav.current?.params ?? {};
  const roomId = Number(params.room_id);

  const [room, setRoom] = useState<RoomDetailView | null>(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  const [inviteOpen, setInviteOpen] = useState(false);
  const [inviteQuery, setInviteQuery] = useState('');
  const [inviteResults, setInviteResults] = useState<SearchUser[]>([]);
  const [transferOpen, setTransferOpen] = useState(false);
  const [renameOpen, setRenameOpen] = useState(false);
  const [nameDraft, setNameDraft] = useState('');
  const [confirmDissolve, setConfirmDissolve] = useState(false);
  const [confirmLeave, setConfirmLeave] = useState(false);
  const [memberToRemove, setMemberToRemove] = useState<RoomMemberView | null>(null);

  async function load() {
    if (!roomId) return;
    setError('');
    try {
      const data = await api<RoomDetailView>(`/rooms/${roomId}`);
      setRoom(data);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  useEffect(() => {
    void load();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [roomId]);

  if (!room) {
    return (
      <SubPage title="聊天室" onBack={nav.pop}>
        {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
        <div className="empty">加载中…</div>
      </SubPage>
    );
  }

  const isOwner = room.owner?.id === account?.id;
  const isMember = isOwner || room.members.some((m) => m.user.id === account?.id);

  async function doInviteSearch(q: string) {
    const term = q.trim();
    if (!term) return;
    try {
      const data = await api<{ results: SearchUser[] }>('/users/search', {
        method: 'POST',
        body: JSON.stringify({ q: term }),
      });
      setInviteResults(data.results);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function invite(id: number) {
    setBusy(true);
    setError('');
    try {
      await api<unknown>(`/rooms/${roomId}/invitations`, {
        method: 'POST',
        body: JSON.stringify({ invitee_ids: [id] }),
      });
      setInviteOpen(false);
      setInviteQuery('');
      setInviteResults([]);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function leave() {
    setBusy(true);
    setError('');
    try {
      await api<unknown>(`/rooms/${roomId}/leave`, { method: 'POST' });
      nav.pop();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setBusy(false);
    }
  }

  async function dissolve() {
    setBusy(true);
    setError('');
    try {
      await api<unknown>(`/rooms/${roomId}/dissolve`, { method: 'POST' });
      nav.pop();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setBusy(false);
    }
  }

  async function transfer(targetId: number) {
    setBusy(true);
    setError('');
    try {
      // 后端字段是 to_account_id；此前前端发的是 account_id，
      // 解析成 0 后一律 403「无权转让或目标不是成员」——转让功能一直是坏的。
      await api<unknown>(`/rooms/${roomId}/transfer`, {
        method: 'POST',
        body: JSON.stringify({ to_account_id: targetId }),
      });
      setTransferOpen(false);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function rename() {
    const next = nameDraft.trim();
    if (!next) {
      setError('群名不能为空');
      return;
    }
    setBusy(true);
    setError('');
    try {
      const updated = await api<{ id: number; name: string }>(`/rooms/${roomId}`, {
        method: 'PATCH',
        body: JSON.stringify({ name: next }),
      });
      setRenameOpen(false);
      if (room) {
        const merged: RoomDetailView = { ...room, name: updated.name };
        setRoom(merged);
        // 同步会话列表里的房间名，避免退回去还看到旧名字。
        const { members: _members, ...roomView } = merged;
        rt.upsertRoomConversation(roomView);
      }
      await load();
    } catch (err) {
      const code = err instanceof Error ? (err as { code?: string }).code : undefined;
      if (code === 'sensitive_word') setError('群名包含敏感词，请更换');
      else setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function removeMember(id: number) {
    setBusy(true);
    setError('');
    try {
      await api<unknown>(`/rooms/${roomId}/members/${id}`, { method: 'DELETE' });
      setMemberToRemove(null);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <SubPage title={room.name} onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      <div className="room-summary">
        <div className="room-summary-name">{room.name}</div>
        <div className="room-summary-meta">
          {room.member_count}/{room.max_members} 人
          {room.status !== 'active' && ` · 已${room.status === 'dissolved' ? '解散' : room.status}`}
        </div>
      </div>

      {isMember && (
        <div className="menu">
          <button type="button" className="menu-row" onClick={() => nav.push('chat', { conversation_type: 'room', room_id: String(roomId), title: room.name })}>
            <span className="label">进入聊天</span>
            <span className="chev">›</span>
          </button>
        </div>
      )}

      <div className="menu-group-title">成员（{room.members.length}）</div>
      <div className="list">
        {room.members.map((m) => (
          <div
            className="cell"
            key={m.user.id}
            role="button"
            tabIndex={0}
            onClick={() =>
              nav.push('user_profile', {
                account_id: String(m.user.id),
                user: JSON.stringify(m.user),
              })
            }
            onKeyDown={(e) => {
              if (e.key === 'Enter') {
                nav.push('user_profile', {
                  account_id: String(m.user.id),
                  user: JSON.stringify(m.user),
                });
              }
            }}
          >
            <Avatar objectKey={m.user.avatar_object} name={m.user.nickname || m.user.username} />
            <div className="body">
              <div className="row1">
                <span className="name">{m.user.nickname || m.user.username}</span>
                {m.role === 'owner' && <span className="tag">群主</span>}
                {m.role === 'admin' && <span className="tag">管理员</span>}
              </div>
            </div>
            {isOwner && m.role !== 'owner' && m.user.id !== account?.id && (
              <button
                type="button"
                className="mini reject"
                disabled={busy}
                onClick={(e) => {
                  e.stopPropagation();
                  setMemberToRemove(m);
                }}
              >
                移除
              </button>
            )}
          </div>
        ))}
      </div>

      <div className="menu">
        {isMember && (
          <button type="button" className="menu-row" onClick={() => setInviteOpen(true)}>
            <span className="label">邀请成员</span>
            <span className="chev">›</span>
          </button>
        )}
        {isOwner && (
          <button
            type="button"
            className="menu-row"
            onClick={() => {
              setNameDraft(room.name);
              setRenameOpen(true);
            }}
          >
            <span className="label">修改群名</span>
            <span className="chev">›</span>
          </button>
        )}
        {isOwner && (
          <button type="button" className="menu-row" onClick={() => setTransferOpen(true)}>
            <span className="label">转让群主</span>
            <span className="chev">›</span>
          </button>
        )}
        {isMember && !isOwner && (
          <button type="button" className="menu-row menu-row--danger" onClick={() => setConfirmLeave(true)}>
            <span className="label">退出聊天室</span>
          </button>
        )}
        {isOwner && (
          <button type="button" className="menu-row menu-row--danger" onClick={() => setConfirmDissolve(true)}>
            <span className="label">解散聊天室</span>
          </button>
        )}
      </div>

      {/* 邀请对话框 */}
      <ConfirmDialog open={inviteOpen} title="邀请成员" confirmText="关闭" onConfirm={() => setInviteOpen(false)} onCancel={() => setInviteOpen(false)}>
        <div className="search-wrap">
          <SearchBox value={inviteQuery} onChange={setInviteQuery} onSubmit={doInviteSearch} placeholder="搜索用户名 / 昵称" />
        </div>
        {inviteResults.length === 0 ? (
          <div className="dialog-hint">输入关键字搜索，点击结果邀请</div>
        ) : (
          <div className="dialog-list">
            {inviteResults.map((u) => (
              <button type="button" key={u.id} className="dialog-user" disabled={busy} onClick={() => void invite(u.id)}>
                <Avatar objectKey={u.avatar_object} name={u.nickname || u.username} size={36} />
                <span>{u.nickname || u.username}</span>
              </button>
            ))}
          </div>
        )}
      </ConfirmDialog>

      {/* 修改群名对话框 */}
      <ConfirmDialog
        open={renameOpen}
        title="修改群名"
        confirmText="保存"
        onConfirm={() => void rename()}
        onCancel={() => setRenameOpen(false)}
      >
        <label className="field">
          群名（1–32 字）
          <input
            className="chat-input-text"
            value={nameDraft}
            maxLength={32}
            disabled={busy}
            onChange={(e) => setNameDraft(e.target.value)}
            placeholder="输入新的群名"
          />
        </label>
      </ConfirmDialog>

      {/* 转让对话框 */}
      <ConfirmDialog open={transferOpen} title="转让群主" confirmText="关闭" onConfirm={() => setTransferOpen(false)} onCancel={() => setTransferOpen(false)}>
        <div className="dialog-list">
          {room.members.filter((m) => m.role !== 'owner').map((m) => (
            <button type="button" key={m.user.id} className="dialog-user" disabled={busy} onClick={() => void transfer(m.user.id)}>
              <Avatar objectKey={m.user.avatar_object} name={m.user.nickname || m.user.username} size={36} />
                <span>{m.user.nickname || m.user.username}</span>
            </button>
          ))}
        </div>
      </ConfirmDialog>

      <ConfirmDialog open={confirmLeave} title="退出聊天室" message="确定退出该聊天室吗？" confirmText="退出" danger onConfirm={() => void leave()} onCancel={() => setConfirmLeave(false)} />
      <ConfirmDialog open={confirmDissolve} title="解散聊天室" message="解散后所有成员将被移出，且不可恢复。" confirmText="解散" danger onConfirm={() => void dissolve()} onCancel={() => setConfirmDissolve(false)} />
      <ConfirmDialog open={memberToRemove != null} title="移除成员" message={`确定将 ${memberToRemove ? memberToRemove.user.nickname || memberToRemove.user.username : ''} 移出聊天室吗？`} confirmText="移除" danger onConfirm={() => memberToRemove && void removeMember(memberToRemove.user.id)} onCancel={() => setMemberToRemove(null)} />
    </SubPage>
  );
}
