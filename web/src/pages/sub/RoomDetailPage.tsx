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
import { IconCam, IconChat, IconInvite, IconEdit, IconShield } from '../../components/UiIcons';
import type { RoomDetailView, RoomMemberView, InviteCandidate } from '../../types';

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

  // 邀请：输入即匹配（昵称 / 账号 / 完整手机号），多选 → 点「邀请」才发出。
  // 上一版要先按回车才搜、而且必须搜全名，用户反馈"得把所有字打全"就是这里。
  const [inviteOpen, setInviteOpen] = useState(false);
  const [inviteQuery, setInviteQuery] = useState('');
  const [inviteResults, setInviteResults] = useState<InviteCandidate[] | null>(null);
  const [inviteSearching, setInviteSearching] = useState(false);
  const [inviteSelected, setInviteSelected] = useState<number[]>([]);
  const [inviteMsg, setInviteMsg] = useState('');
  const inviteSeqRef = useRef(0);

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

  // 输入即搜：250ms 防抖，空输入直接列好友（邀请的第一选择永远是熟人）。
  // 用序号丢弃过期响应，避免慢的旧请求覆盖新结果。
  useEffect(() => {
    if (!inviteOpen || !roomId) return undefined;
    const seq = ++inviteSeqRef.current;
    const q = inviteQuery.trim();
    const timer = window.setTimeout(
      () => {
        void (async () => {
          setInviteSearching(true);
          try {
            const data = await api<{ candidates: InviteCandidate[] }>(`/rooms/${roomId}/invite-search`, {
              method: 'POST',
              body: JSON.stringify({ q }),
            });
            if (seq === inviteSeqRef.current) setInviteResults(data.candidates);
          } catch (err) {
            if (seq === inviteSeqRef.current) {
              setInviteResults([]);
              setInviteMsg(err instanceof Error ? err.message : String(err));
            }
          } finally {
            if (seq === inviteSeqRef.current) setInviteSearching(false);
          }
        })();
      },
      q ? 250 : 0,
    );
    return () => window.clearTimeout(timer);
  }, [inviteOpen, inviteQuery, roomId]);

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

  function toggleInvitee(c: InviteCandidate) {
    if (c.already_member) return; // 已在群里：置灰，不参与勾选
    setInviteMsg('');
    setInviteSelected((prev) =>
      prev.includes(c.id) ? prev.filter((x) => x !== c.id) : [...prev, c.id],
    );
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
      setInviteResults(null);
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

      {/* 群资料头：头像 + 群名 + 人数。头像角标做成右下角小相机，不再是一个黑底「换」方块。 */}
      <div className="ui-card" style={{ marginTop: 12 }}>
        <div className="rm-hero">
          <button
            type="button"
            className="rm-hero-ava"
            aria-label={isOwner ? '更换群头像' : '群头像'}
            disabled={!isOwner || busy}
            onClick={() => avatarRef.current?.click()}
            style={{ padding: 0, border: 0 }}
          >
            <Avatar objectKey={room.avatar_object || null} name={room.name} size={64} scope="room" />
            {isOwner && (
              <span className="rm-hero-cam" aria-hidden="true">
                <IconCam size={14} />
              </span>
            )}
          </button>
          <input
            ref={avatarRef}
            type="file"
            accept="image/*"
            hidden
            onChange={(e) => void uploadRoomAvatar(e.target.files?.[0])}
          />
          <div style={{ flex: '1 1 auto', minWidth: 0 }}>
            <div className="rm-hero-name">{room.name}</div>
            <div className="rm-hero-sub">
              {room.member_count} / {room.max_members} 人
              {room.status !== 'active' && ` · 已${room.status === 'dissolved' ? '解散' : room.status}`}
            </div>
          </div>
        </div>
      </div>

      <div className="ui-sec">
        <span className="ui-sec-title">群说明</span>
        {isOwner && (
          <button
            type="button"
            className="ui-log-toggle"
            style={{ marginLeft: 'auto' }}
            onClick={() => {
              setDescDraft(room.description || '');
              setDescOpen(true);
            }}
          >
            编辑
          </button>
        )}
      </div>
      <div className="ui-card">
        <div className={`rm-desc-box ${room.description ? '' : 'rm-desc-box--empty'}`}>
          {room.description || '群主还没有填写群说明'}
        </div>
      </div>

      {isMember && (
        <>
          <div className="ui-sec"><span className="ui-sec-title">操作</span></div>
          <div className="ui-card">
            <button
              type="button"
              className="ui-row ui-row--tap"
              onClick={() => nav.push('chat', { conversation_type: 'room', room_id: String(roomId), title: room.name })}
            >
              <span className="ui-ico" data-tone="green"><IconChat /></span>
              <span className="ui-main"><span className="ui-title">进入聊天</span></span>
              <span className="ui-arrow">›</span>
            </button>
          </div>
        </>
      )}

      <div className="ui-sec">
        <span className="ui-sec-title">群成员</span>
        <span className="ui-sec-note">{room.members.length} 人</span>
      </div>
      <div className="ui-card">
        {room.members.map((m) => {
          const name = m.user.nickname || m.user.username;
          return (
            <div className="ui-row" key={m.user.id}>
              <button
                type="button"
                className="ui-main"
                onClick={() =>
                  nav.push('user_profile', {
                    account_id: String(m.user.id),
                    user: JSON.stringify(m.user),
                  })
                }
                style={{ display: 'flex', alignItems: 'center', gap: 11, background: 'transparent', border: 0, padding: 0, textAlign: 'left', color: 'inherit' }}
              >
                <span className="ui-ava">
                  <Avatar objectKey={m.user.avatar_object} name={name} size={44} />
                </span>
                <span style={{ flex: '1 1 auto', minWidth: 0 }}>
                  <span className="ui-title">{name}</span>
                  <span className="ui-sub">@{m.user.username}</span>
                </span>
              </button>
              {m.role === 'owner' && <span className="ui-chip" data-tone="green">群主</span>}
              {m.role === 'admin' && <span className="ui-chip" data-tone="amber">管理员</span>}
              {isOwner && m.role !== 'owner' && m.user.id !== account?.id && (
                <button
                  type="button"
                  className="ui-btn ui-btn--danger ui-btn--sm"
                  disabled={busy}
                  onClick={() => setMemberToRemove(m)}
                >
                  移除
                </button>
              )}
            </div>
          );
        })}
      </div>

      <div className="ui-sec"><span className="ui-sec-title">管理</span></div>
      <div className="ui-card">
        {isMember && (
          <button
            type="button"
            className="ui-row ui-row--tap"
            onClick={() => {
              setInviteMsg('');
              setInviteSelected([]);
              setInviteQuery('');
              setInviteResults(null);
              setInviteOpen(true);
            }}
          >
            <span className="ui-ico" data-tone="blue"><IconInvite /></span>
            <span className="ui-main"><span className="ui-title">邀请成员</span></span>
            <span className="ui-arrow">›</span>
          </button>
        )}
        {isOwner && (
          <button
            type="button"
            className="ui-row ui-row--tap"
            onClick={() => {
              setNameDraft(room.name);
              setRenameOpen(true);
            }}
          >
            <span className="ui-ico" data-tone="gray"><IconEdit /></span>
            <span className="ui-main"><span className="ui-title">修改群名</span></span>
            <span className="ui-arrow">›</span>
          </button>
        )}
        {isOwner && (
          <button type="button" className="ui-row ui-row--tap" onClick={() => setTransferOpen(true)}>
            <span className="ui-ico" data-tone="purple"><IconShield /></span>
            <span className="ui-main"><span className="ui-title">转让群主</span></span>
            <span className="ui-arrow">›</span>
          </button>
        )}
        {isMember && !isOwner && (
          <button type="button" className="ui-row ui-row--tap" onClick={() => setConfirmLeave(true)}>
            <span className="ui-main"><span className="ui-title" style={{ color: 'var(--red)' }}>退出群聊</span></span>
          </button>
        )}
        {isOwner && (
          <button type="button" className="ui-row ui-row--tap" onClick={() => setConfirmDissolve(true)}>
            <span className="ui-main"><span className="ui-title" style={{ color: 'var(--red)' }}>解散群聊</span></span>
          </button>
        )}
      </div>

      <div className="ui-foot">群成员看到的是同一份群资料；头像与说明由群主维护。</div>

      {/* 邀请对话框：输入即搜 → 多选 → 点「邀请」发出。 */}
      <ConfirmDialog
        open={inviteOpen}
        title="邀请成员"
        confirmText={busy ? '邀请中…' : inviteSelected.length > 0 ? `邀请（${inviteSelected.length}）` : '邀请'}
        onConfirm={() => void submitInvites()}
        onCancel={() => setInviteOpen(false)}
      >
        {inviteMsg && <div className="dialog-msg" style={{ color: 'var(--red)', marginBottom: 12 }}>{inviteMsg}</div>}
        <div className="search-wrap">
          <SearchBox
            value={inviteQuery}
            onChange={setInviteQuery}
            placeholder="昵称 / 账号 / 11 位手机号"
          />
        </div>
        <div className="dialog-hint">
          {inviteQuery.trim()
            ? inviteSearching
              ? '匹配中…'
              : inviteResults && inviteResults.length === 0
                ? '没有匹配到人，换个关键字试试；手机号需输入完整 11 位'
                : '点击选中，可多选，再点下方「邀请」'
            : inviteSearching
              ? '加载好友…'
              : '不输入则列出你的好友；也可以输入昵称、账号（前缀即可）或完整手机号'}
        </div>
        {inviteResults && inviteResults.length > 0 && (
          <div className="dialog-list">
            {inviteResults.map((c) => {
              const picked = inviteSelected.includes(c.id);
              const shownName = c.alias || c.nickname || c.username;
              return (
                <button
                  type="button"
                  key={c.id}
                  className={`dialog-user ${picked ? 'dialog-user--picked' : ''}`}
                  disabled={busy || c.already_member}
                  onClick={() => toggleInvitee(c)}
                >
                  <Avatar objectKey={c.avatar_object} name={shownName} size={36} />
                  <span className="dialog-user-main">
                    <span className="dialog-user-name">
                      {shownName}
                      {c.is_friend && !c.already_member && <span className="dialog-tag">好友</span>}
                      {c.already_member && <span className="dialog-tag dialog-tag--muted">已在群聊</span>}
                    </span>
                    <span className="dialog-user-sub">
                      @{c.username}
                      {c.alias && c.nickname ? ` · 昵称 ${c.nickname}` : ''}
                    </span>
                  </span>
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
