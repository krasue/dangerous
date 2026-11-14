// 用户资料页：查看好友 / 陌生人的资料；好友可发消息 / 设备注 / 删除，陌生人可发起好友申请。
// v0.9.0：备注名可编辑（PATCH /friends/{id}）。此前 alias 字段与显示都已就位，
// 唯独没有编辑入口，属于「半成品」——补完成的边际成本最低。
import { useEffect, useState } from 'react';
import { api } from '../../api';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import { Avatar } from '../../components/Avatar';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import type { FriendView, PublicUser, RoomView } from '../../types';
import { friendApplyOutcome } from './friendApplyLogic';

export default function UserProfilePage() {
  const nav = useSubNav();
  const params = nav.current?.params ?? {};
  const accountId = Number(params.account_id);

  const user: PublicUser | null = params.user ? safeParse<PublicUser>(params.user) : null;
  const baseName = user ? user.nickname || user.username : `用户${params.account_id ?? ''}`;
  const initialName = user ? user.nickname || user.username : baseName;

  const [isFriend, setIsFriend] = useState(false);
  const [alias, setAlias] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState('');
  const [applying, setApplying] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [aliasOpen, setAliasOpen] = useState(false);
  const [aliasDraft, setAliasDraft] = useState('');

  // 邀请进群（v0.9.1）：在好友资料页直接挑一个我所在的群把 TA 拉进去，
  // 不必先跑进群详情、再回头搜人。
  const [inviteOpen, setInviteOpen] = useState(false);
  const [inviteRooms, setInviteRooms] = useState<RoomView[] | null>(null);
  const [inviteRoomId, setInviteRoomId] = useState<number | null>(null);
  const [inviteMsg, setInviteMsg] = useState('');
  const [inviteNotice, setInviteNotice] = useState('');
  /** 加好友的当场结果提示（机器人自动通过时留在本页显示）。 */
  const [applyNotice, setApplyNotice] = useState('');

  // 展示优先级：我给对方起的备注 > 对方昵称 > 用户名。
  const name = alias || baseName;

  useEffect(() => {
    if (!accountId) return;
    void api<{ friends: FriendView[] }>('/friends')
      .then((data) => {
        const f = data.friends.find((x) => x.id === accountId);
        setIsFriend(!!f);
        setAlias(f?.alias ?? '');
      })
      .catch(() => setIsFriend(false));
  }, [accountId]);

  async function doApply() {
    if (!accountId) return;
    setBusy(true);
    setError('');
    setApplyNotice('');
    try {
      const res = await api<{ request_id?: number; status?: string }>('/friend-requests', {
        method: 'POST',
        body: JSON.stringify({ to_account_id: accountId, note: note.slice(0, 200) }),
      });
      setApplying(false);
      setNote('');
      if (friendApplyOutcome(res) === 'accepted') {
        // 机器人会自动通过（对方此前已向我申请过也会当场互为好友）。
        // 这种结局绝不能 nav.pop()：用户点完「发送申请」页面直接弹走，
        // 根本看不出到底加上没有 —— 就留在本页把好友态与成功提示摆出来。
        setIsFriend(true);
        setApplyNotice('已添加为好友');
      } else {
        // 待对方同意：沿用原有行为（返回上一页，申请出现在消息页的新申请里）。
        nav.pop();
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function saveAlias() {
    if (!accountId) return;
    const next = aliasDraft.trim();
    setBusy(true);
    setError('');
    try {
      const res = await api<{ alias: string }>(`/friends/${accountId}`, {
        method: 'PATCH',
        body: JSON.stringify({ alias: next }),
      });
      setAlias(res.alias ?? '');
      setAliasOpen(false);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function doDelete() {
    setBusy(true);
    setError('');
    try {
      await api<unknown>(`/friends/${accountId}`, { method: 'DELETE' });
      setConfirmDelete(false);
      nav.pop();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setBusy(false);
    }
  }

  async function openInvite() {
    setInviteOpen(true);
    setInviteMsg('');
    setInviteRoomId(null);
    if (inviteRooms) return;
    try {
      const data = await api<{ rooms: RoomView[] }>('/rooms');
      // 只列还能加人的群：已解散 / 已满的列出来也是白点。
      setInviteRooms(data.rooms.filter((r) => r.status === 'active' && r.member_count < r.max_members));
    } catch (err) {
      setInviteRooms([]);
      setInviteMsg(err instanceof Error ? err.message : String(err));
    }
  }

  async function doInviteToRoom() {
    if (!inviteRoomId || !accountId) {
      setInviteMsg('先选一个群');
      return;
    }
    setBusy(true);
    setInviteMsg('');
    try {
      const res = await api<{ invitations: number[]; skipped: number[] }>(
        `/rooms/${inviteRoomId}/invitations`,
        { method: 'POST', body: JSON.stringify({ invitee_ids: [accountId] }) },
      );
      const sent = res.invitations?.length ?? 0;
      setInviteOpen(false);
      if (sent > 0) {
        const room = inviteRooms?.find((r) => r.id === inviteRoomId);
        setInviteNotice(`已邀请 ${name} 加入「${room?.name ?? '聊天群'}」，等待对方同意`);
      } else {
        setInviteNotice(`${name} 已在群里，或已有一条待处理的邀请`);
      }
    } catch (err) {
      setInviteMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <SubPage title="资料" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
      {applyNotice && <div className="banner sub-banner" data-kind="info">{applyNotice}</div>}
      {inviteNotice && <div className="banner sub-banner" data-kind="info">{inviteNotice}</div>}

      <div className="profile-card">
        <Avatar objectKey={user?.avatar_object ?? null} name={initialName} size={72} />
        <div className="profile-card-name">{name}</div>
        <div className="profile-card-uname">@{user?.username ?? ''}</div>
        {isFriend && alias && <div className="profile-card-alias">昵称：{baseName}</div>}
      </div>

      <div className="menu">
        {isFriend ? (
          <>
            <button type="button" className="menu-row" onClick={() => nav.push('chat', { conversation_type: 'direct', peer_id: String(accountId), title: name })}>
              <span className="label">发消息</span>
              <span className="chev">›</span>
            </button>
            <button
              type="button"
              className="menu-row"
              onClick={() => {
                setAliasDraft(alias);
                setAliasOpen(true);
              }}
            >
              <span className="label">设置备注</span>
              <span className="chev">›</span>
            </button>
            <button type="button" className="menu-row" onClick={() => void openInvite()}>
              <span className="label">邀请加入聊天群</span>
              <span className="chev">›</span>
            </button>
            <button type="button" className="menu-row menu-row--danger" onClick={() => setConfirmDelete(true)}>
              <span className="label">删除好友</span>
            </button>
          </>
        ) : (
          <button type="button" className="menu-row" onClick={() => setApplying(true)}>
            <span className="label">添加好友</span>
            <span className="chev">›</span>
          </button>
        )}
      </div>

      <ConfirmDialog
        open={aliasOpen}
        title="设置备注"
        confirmText="保存"
        onConfirm={() => void saveAlias()}
        onCancel={() => setAliasOpen(false)}
      >
        <label className="field">
          备注名（≤32 字，仅自己可见）
          <input
            className="chat-input-text"
            value={aliasDraft}
            maxLength={32}
            disabled={busy}
            onChange={(e) => setAliasDraft(e.target.value)}
            placeholder="留空则清除备注"
          />
        </label>
      </ConfirmDialog>

      <ConfirmDialog
        open={applying}
        title={`添加 ${name}`}
        confirmText="发送申请"
        onConfirm={() => void doApply()}
        onCancel={() => setApplying(false)}
      >
        <label className="field">
          验证消息（选填，≤200 字）
          <textarea
            className="note-area"
            value={note}
            maxLength={200}
            onChange={(e) => setNote(e.target.value)}
            placeholder="例如：我是…"
            disabled={busy}
          />
        </label>
      </ConfirmDialog>

      <ConfirmDialog
        open={confirmDelete}
        title="删除好友"
        message={`确定删除与 ${name} 的好友关系吗？`}
        confirmText="删除"
        danger
        onConfirm={() => void doDelete()}
        onCancel={() => setConfirmDelete(false)}
      />

      {/* 邀请加入聊天群：选群 → 邀请。只有好友才有这个入口。 */}
      <ConfirmDialog
        open={inviteOpen}
        title={`邀请 ${name} 进群`}
        confirmText={busy ? '邀请中…' : inviteRoomId ? '邀请' : '请选择群'}
        onConfirm={() => void doInviteToRoom()}
        onCancel={() => setInviteOpen(false)}
      >
        {inviteMsg && <div className="dialog-msg" style={{ color: 'var(--red)', marginBottom: 12 }}>{inviteMsg}</div>}
        {inviteRooms == null ? (
          <div className="dialog-hint">加载我的聊天群…</div>
        ) : inviteRooms.length === 0 ? (
          <div className="dialog-hint">你还没有可加入的聊天群，先去「发现 · 聊天群」创建一个</div>
        ) : (
          <div className="dialog-list">
            {inviteRooms.map((r) => {
              const picked = inviteRoomId === r.id;
              return (
                <button
                  type="button"
                  key={r.id}
                  className={`dialog-user ${picked ? 'dialog-user--picked' : ''}`}
                  disabled={busy}
                  onClick={() => {
                    setInviteMsg('');
                    setInviteRoomId(r.id);
                  }}
                >
                  <Avatar objectKey={r.avatar_object || null} name={r.name} size={36} scope="room" />
                  <span className="dialog-user-main">
                    <span className="dialog-user-name">{r.name}</span>
                    <span className="dialog-user-sub">
                      {r.member_count}/{r.max_members} 人
                    </span>
                  </span>
                  <span className="dialog-pick" aria-hidden="true">{picked ? '✓' : ''}</span>
                </button>
              );
            })}
          </div>
        )}
      </ConfirmDialog>
    </SubPage>
  );
}

function safeParse<T>(s: string): T | null {
  try {
    return JSON.parse(s) as T;
  } catch {
    return null;
  }
}
