// 管理后台 · 用户处置：软删 / 恢复 / 硬删（警笛红 + 强制输入账号名二次确认）/ 禁言。
// 硬删需 confirm_username 与服务端校验一致，否则返回 confirm_mismatch（400）。
import { useEffect, useState } from 'react';
import { api } from '../../../api';
import { useAuth } from '../../../auth';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import { statusLabel, roleLabel } from '../../../types';
import type { AdminUser } from '../../../types';

export default function UserDeletePage() {
  const nav = useSubNav();
  const { account } = useAuth();
  const isAdmin = !!account?.is_admin;
  const params = nav.current?.params ?? {};
  const accountId = Number(params.account_id);

  const [user, setUser] = useState<AdminUser | null>(null);
  const [error, setError] = useState('');
  const [, setBusy] = useState(false);

  const [softOpen, setSoftOpen] = useState(false);
  const [restoreOpen, setRestoreOpen] = useState(false);
  const [hardOpen, setHardOpen] = useState(false);
  const [reason, setReason] = useState('');
  const [confirmName, setConfirmName] = useState('');

  useEffect(() => {
    if (!accountId) return;
    void api<{ users: AdminUser[]; total: number }>('/admin/users?limit=200')
      .then((d) => setUser(d.users.find((u) => u.id === accountId) ?? null))
      .catch(() => setUser(null));
  }, [accountId]);

  async function softDelete() {
    setBusy(true);
    setError('');
    try {
      await api<{ status: string }>(`/admin/users/${accountId}/soft-delete`, {
        method: 'POST',
        body: JSON.stringify(reason ? { reason } : {}),
      });
      setSoftOpen(false);
      setReason('');
      nav.pop();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function restore() {
    setBusy(true);
    setError('');
    try {
      await api<{ status: string }>(`/admin/users/${accountId}/restore`, {
        method: 'POST',
        body: JSON.stringify(reason ? { reason } : {}),
      });
      setRestoreOpen(false);
      setReason('');
      nav.pop();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function hardDelete() {
    if (user && confirmName.trim() !== user.username) {
      setError('账号名输入不一致，无法执行硬删');
      return;
    }
    setBusy(true);
    setError('');
    try {
      await api<unknown>(`/admin/users/${accountId}/hard-delete`, {
        method: 'POST',
        body: JSON.stringify({ reason: reason || '管理员硬删', confirm_username: confirmName.trim() }),
      });
      setHardOpen(false);
      nav.pop();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setBusy(false);
    }
  }

  if (!isAdmin) {
    return (
      <SubPage title="用户处置" onBack={nav.pop}>
        <div className="banner sub-banner" data-kind="info">仅管理员可处置账号</div>
      </SubPage>
    );
  }

  return (
    <SubPage title="用户处置" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      <div className="profile-card">
        <div className="profile-card-name">{user ? user.nickname || user.username : `用户 ${accountId}`}</div>
        <div className="profile-card-uname">@{user?.username ?? ''}</div>
        {user && (
          <div className="profile-card-alias">
            {statusLabel[user.status] ?? user.status} · {roleLabel[user.role] ?? user.role}
            {user.deleted_at && ' · 已封禁'}
            {user.muted && ' · 已禁言'}
          </div>
        )}
      </div>

      <div className="menu">
        <button type="button" className="menu-row" onClick={() => nav.push('admin_mute', { account_id: String(accountId) })}>
          <span className="label">禁言管理</span>
          <span className="chev">›</span>
        </button>
      </div>

      <div className="menu">
        {!user?.deleted_at && (
          <button type="button" className="menu-row menu-row--danger" onClick={() => setSoftOpen(true)}>
            <span className="label">封禁（软删）</span>
          </button>
        )}
        {user?.deleted_at && (
          <button type="button" className="menu-row" onClick={() => setRestoreOpen(true)}>
            <span className="label">恢复账号</span>
          </button>
        )}
        <button type="button" className="menu-row menu-row--danger hard" onClick={() => { setHardOpen(true); setConfirmName(''); }}>
          <span className="label">硬删（永久删除）</span>
        </button>
      </div>

      <ConfirmDialog open={softOpen} title="封禁账号" message="封禁后该用户将无法登录，资料保留以便恢复。" confirmText="封禁" danger onConfirm={() => void softDelete()} onCancel={() => setSoftOpen(false)}>
        <label className="field">原因（选填）<input value={reason} onChange={(e) => setReason(e.target.value)} placeholder="违规说明" /></label>
      </ConfirmDialog>

      <ConfirmDialog open={restoreOpen} title="恢复账号" confirmText="恢复" onConfirm={() => void restore()} onCancel={() => setRestoreOpen(false)}>
        <label className="field">原因（选填）<input value={reason} onChange={(e) => setReason(e.target.value)} placeholder="恢复说明" /></label>
      </ConfirmDialog>

      <ConfirmDialog open={hardOpen} title="永久删除账号" danger confirmText="确认硬删" onConfirm={() => void hardDelete()} onCancel={() => setHardOpen(false)}>
        <p className="danger-warn">硬删不可恢复，且会一并清除该用户的内容。为防止误操作，请输入该账号用户名：<b>{user?.username}</b></p>
        <label className="field">账号名（必须完全一致）<input value={confirmName} onChange={(e) => setConfirmName(e.target.value)} placeholder="输入用户名" className="danger-input" /></label>
      </ConfirmDialog>
    </SubPage>
  );
}
