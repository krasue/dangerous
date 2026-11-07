// 用户资料页：查看好友 / 陌生人的资料；好友可发消息 / 设备注 / 删除，陌生人可发起好友申请。
// v0.9.0：备注名可编辑（PATCH /friends/{id}）。此前 alias 字段与显示都已就位，
// 唯独没有编辑入口，属于「半成品」——补完成的边际成本最低。
import { useEffect, useState } from 'react';
import { api } from '../../api';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import { Avatar } from '../../components/Avatar';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import type { FriendView, PublicUser } from '../../types';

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
    try {
      await api<unknown>('/friend-requests', {
        method: 'POST',
        body: JSON.stringify({ to_account_id: accountId, note: note.slice(0, 200) }),
      });
      setApplying(false);
      setNote('');
      setError('');
      nav.pop();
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

  return (
    <SubPage title="资料" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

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
