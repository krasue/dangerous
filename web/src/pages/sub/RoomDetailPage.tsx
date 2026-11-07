// 聊天群详情页（v0.9.0）：群头像 / 群名 / 群说明 / 成员列表 + 邀请（多选后点「邀请」）/
// 改群名 / 改群说明 / 转让 / 退出 / 解散 / 移除成员（按角色显隐）。
import { useEffect, useRef, useState } from 'react';
import { api, uploadXHR, toApiError } from '../../api';
import { useAuth } from '../../auth';
import { useRealtime } from '../../realtime';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import { Avatar } from '../../components/Avatar';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { SearchBox } from '../../components/SearchBox';
import type { RoomDetailView, RoomMemberView, SearchUser } from '../../types';

const MAX_DESC = 200;

export default function RoomDetailPage() {
  const nav = useSubNav();
  const rt = useRealtime();
  const { account } = useAuth();
  const params = nav.current?.params ?? {};
  const roomId = Number(params.room_id);

  const [room, setRoom] = useState<RoomDetailView | null>(null);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [busy, setBusy] = useState(false);

  // 邀请：多选 → 点「邀请」才发出。此前点搜索结果就直接邀请，
  // 对话框里只剩一个「关闭」，用户根本找不到邀请动作（2026-11-07 反馈）。
  const [inviteOpen, setInviteOpen] = useState(false);
  const [inviteQuery, setInviteQuery] = useState('');
  const [inviteResults, setInviteResults] = useState<SearchUser[]>([]);
  const [inviteSelected, setInviteSelected] = useState<number[]>([]);
  const [inviteMsg, setInviteMsg] = useState('');

  const [transferOpen, setTransferOpen] = useState(false);
  const [renameOpen, setRenameOpen] = useState(false);
  const [nameDraft, setNameDraft] = useState('');
  const [descOpen, setDescOpen] = useState(false);
  const [descDraft, setDescDraft] = useState('');
  const [confirmDissolve, setConfirmDissolve] = useState(false);
  const [confirmLeave, setConfirmLeave] = useState(false);
  const [memberToRemove, setMemberToRemove] = useState<RoomMemberView | null>(null);
  const avatarRef = useRef<HTMLInputElement | null>(null);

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
      <SubPage title="聊天群" onBack={nav.pop}>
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
      // 已在群里的人不必再出现在邀请列表里。
      const memberIds = new Set((room?.members ?? []).map((m) => m.user.id));
      setInviteResults(data.results.filter((u) => !memberIds.has(u.id)));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  function toggleInvitee(id: number) {
    setInviteMsg('');
    setInviteSelected((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]));
  }

  async function submitInvites() {
    if (inviteSelected.length === 0) {
      setInviteMsg('先选中要邀请的人');
      return;
    }
    setBusy(true);
    setInviteMsg('');
    try {
      const res = await api<{ invitations: number[]; skipped: number[] }>(`/rooms/${roomId}/invitations`, {
        method: 'POST',
        body: JSON.stringify({ invitee_ids: inviteSelected }),
      });
      const sent = res.invitations?.length ?? 0;
      const skipped = res.skipped?.length ?? 0;
      setInviteOpen(false);
      setInviteQuery('');
      setInviteResults([]);
      setInviteSelected([]);
      setNotice(
        skipped > 0
          ? `已发出 ${sent} 条邀请，${skipped} 人跳过（已在群里或已有待处理邀请）`
          : `已发出 ${sent} 条邀请`,
      );
      await load();
      void rt.refreshPending();
    } catch (err) {
      setInviteMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function uploadRoomAvatar(file: File | undefined) {
    if (!file) return;
    setBusy(true);
    setError('');
    try {
      const form = new FormData();
      form.append('file', file);
      const res = await uploadXHR(`/rooms/${roomId}/avatar`, form);
      if (!res.ok) throw await toApiError(res);
      await load();
      setNotice('群头像已更新');
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      if (avatarRef.current) avatarRef.current.value = '';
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
        // 同步会话列表里的群名，避免退回去还看到旧名字。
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

  async function saveDescription() {
    const next = descDraft.trim();
    setBusy(true);
    setError('');
    try {
      const updated = await api<RoomDetailView>(`/rooms/${roomId}`, {
        method: 'PATCH',
        body: JSON.stringify({ description: next }),
      });
      setDescOpen(false);
      setRoom((prev) => (prev ? { ...prev, description: updated.description } : prev));
      setNotice(next ? '群说明已更新' : '群说明已清空');
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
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
      {notice && <div className="banner sub-banner" data-kind="info">{notice}</div>}

      {/* 群资料头：头像 + 群名 + 人数 */}
      <div className="room-hero">
        <button
          type="button"
          className="room-hero-avatar"
          aria-label={isOwner ? '更换群头像' : '群头像'}
          disabled={!isOwner || busy}
          onClick={() => avatarRef.current?.click()}
        >
          <Avatar objectKey={room.avatar_object || null} name={room.name} size={64} scope="room" />
          {isOwner && <span className="room-hero-avatar-tip">换</span>}
        </button>
        <input
          ref={avatarRef}
          type="file"
          accept="image/*"
          hidden
          onChange={(e) => void uploadRoomAvatar(e.target.files?.[0])}
        />
        <div className="room-hero-body">
          <div className="room-hero-name">{room.name}</div>
          <div className="room-hero-meta">
            {room.member_count}/{room.max_members} 人
            {room.status !== 'active' && ` · 已${room.status === 'dissolved' ? '解散' : room.status}`}
          </div>
        </div>
      </div>

      <div className="menu-group-title">群说明</div>
      <div className="room-desc">
        <div className={`room-desc-text ${room.description ? '' : 'room-desc-text--empty'}`}>
          {room.description || '群主还没有填写群说明'}
        </div>
        {isOwner && (
          <button
            type="button"
            className="mini"
            onClick={() => {
              setDescDraft(room.description || '');
              setDescOpen(true);
            }}
          >
            编辑
          </button>
        )}
      </div>

      {isMember && (
        <div className="menu">
          <button type="button" className="menu-row" onClick={() => nav.push('chat', { conversation_type: 'room', room_id: String(roomId), title: room.name })}>
            <span className="label">进入聊天</span>
            <span className="chev">›</span>
          </button>
        </div>
      )}

      <div className="menu-group-title">群成员（{room.members.length}）</div>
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
          <button
            type="button"
            className="menu-row"
            onClick={() => {
              setInviteMsg('');
              setInviteSelected([]);
              setInviteQuery('');
              setInviteResults([]);
              setInviteOpen(true);
            }}
          >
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
            <span className="label">退出群聊</span>
          </button>
        )}
        {isOwner && (
          <button type="button" className="menu-row menu-row--danger" onClick={() => setConfirmDissolve(true)}>
            <span className="label">解散群聊</span>
          </button>
        )}
      </div>

      {/* 邀请对话框：搜索 → 多选 → 点「邀请」发出。 */}
      <ConfirmDialog
        open={inviteOpen}
        title="邀请成员"
        confirmText={busy ? '邀请中…' : inviteSelected.length > 0 ? `邀请（${inviteSelected.length}）` : '邀请'}
        onConfirm={() => void submitInvites()}
        onCancel={() => setInviteOpen(false)}
      >
        {inviteMsg && <div className="dialog-msg" style={{ color: 'var(--red)', marginBottom: 12 }}>{inviteMsg}</div>}
        <div className="search-wrap">
          <SearchBox value={inviteQuery} onChange={setInviteQuery} onSubmit={doInviteSearch} placeholder="搜索用户名 / 昵称" />
        </div>
        {inviteResults.length === 0 ? (
          <div className="dialog-hint">输入关键字搜索好友，选中后点下方「邀请」</div>
        ) : (
          <div className="dialog-list">
            {inviteResults.map((u) => {
              const picked = inviteSelected.includes(u.id);
              return (
                <button
                  type="button"
                  key={u.id}
                  className={`dialog-user ${picked ? 'dialog-user--picked' : ''}`}
                  disabled={busy}
                  onClick={() => toggleInvitee(u.id)}
                >
                  <Avatar objectKey={u.avatar_object} name={u.nickname || u.username} size={36} />
                  <span>{u.nickname || u.username}</span>
                  <span className="dialog-pick" aria-hidden="true">{picked ? '✓' : ''}</span>
                </button>
              );
            })}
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

      {/* 修改群说明对话框 */}
      <ConfirmDialog
        open={descOpen}
        title="群说明"
        confirmText="保存"
        onConfirm={() => void saveDescription()}
        onCancel={() => setDescOpen(false)}
      >
        <label className="field">
          说明（最多 {MAX_DESC} 字，留空即清空）
          <textarea
            className="note-area"
            value={descDraft}
            maxLength={MAX_DESC}
            disabled={busy}
            onChange={(e) => setDescDraft(e.target.value)}
            placeholder="例如：本群只聊周末爬山，广告一律移除"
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

      <ConfirmDialog open={confirmLeave} title="退出群聊" message="确定退出该群聊吗？" confirmText="退出" danger onConfirm={() => void leave()} onCancel={() => setConfirmLeave(false)} />
      <ConfirmDialog open={confirmDissolve} title="解散群聊" message="解散后所有成员将被移出，且不可恢复。" confirmText="解散" danger onConfirm={() => void dissolve()} onCancel={() => setConfirmDissolve(false)} />
      <ConfirmDialog open={memberToRemove != null} title="移除成员" message={`确定将 ${memberToRemove ? memberToRemove.user.nickname || memberToRemove.user.username : ''} 移出群聊吗？`} confirmText="移除" danger onConfirm={() => memberToRemove && void removeMember(memberToRemove.user.id)} onCancel={() => setMemberToRemove(null)} />
    </SubPage>
  );
}
