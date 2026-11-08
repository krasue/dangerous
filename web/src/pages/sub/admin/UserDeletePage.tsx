// 管理后台 · 用户处置（v0.12.0 重做版面）：软删 / 恢复 / 硬删（强制输入账号名二次确认）/ 禁言。
// 硬删需 confirm_username 与服务端校验一致，否则返回 confirm_mismatch（400）。
//
// 版面：顶部是「这个人是谁」的卡片（头像 + 昵称 + 状态胶囊），
// 中间是常规操作（禁言），底部才是危险区 —— 危险按钮不和普通入口混在一张卡里。
import { useEffect, useState } from 'react';
import { api } from '../../../api';
import { useAuth } from '../../../auth';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import { Avatar } from '../../../components/Avatar';
import { IconMute } from '../../../components/UiIcons';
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
        <div className="ui-empty">仅管理员可处置账号</div>
      </SubPage>
    );
  }

  const name = user ? user.nickname || user.username : `用户 ${accountId}`;
  const banned = !!user?.deleted_at;

  return (
    <SubPage title="用户处置" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      <div className="ui-card" style={{ marginTop: 12 }}>
        <div className="rm-hero">
          <span className="ui-ava" style={{ flex: '0 0 56px', width: 56, height: 56 }}>
            <Avatar objectKey={user?.avatar_object ?? null} name={name} size={56} />
          </span>
          <div style={{ flex: '1 1 auto', minWidth: 0 }}>
            <div className="rm-hero-name">{name}</div>
            <div className="rm-hero-sub">@{user?.username ?? '—'}</div>
          </div>
          {user && (
            <span className="ui-chip" data-tone={banned ? 'red' : user.status === 'active' ? 'green' : 'amber'}>
              {banned ? '已封禁' : (statusLabel[user.status] ?? user.status)}
            </span>
          )}
        </div>
        {user && (
          <div className="ui-row" style={{ borderTop: '1px solid var(--ui-card-line)' }}>
            <span className="ui-main">
              <span className="ui-sub" style={{ marginTop: 0 }}>
                角色 {roleLabel[user.role] ?? user.role}
                {user.muted ? ' · 已禁言' : ''}
                {' · '}ID {user.id}
              </span>
            </span>
          </div>
        )}
      </div>

      <div className="ui-sec"><span className="ui-sec-title">管控</span></div>
      <div className="ui-card">
        <button
          type="button"
          className="ui-row ui-row--tap"
          onClick={() =>
            nav.push('admin_mute', {
              account_id: String(accountId),
              // 顺手把档案带过去：禁言页的选人卡片能直接显示昵称与头像，
              // 不用再回头查一次。参数坏了禁言页会自己降级，不影响使用。
              ...(user ? { user: JSON.stringify(user) } : {}),
            })
          }
        >
          <span className="ui-ico" data-tone="orange"><IconMute /></span>
          <span className="ui-main"><span className="ui-title">禁言管理</span></span>
          <span className="ui-arrow">›</span>
        </button>
        {!banned && (
          <button type="button" className="ui-row ui-row--tap" onClick={() => setSoftOpen(true)}>
            <span className="ui-main"><span className="ui-title">封禁账号</span></span>
            <span className="ui-arrow">›</span>
          </button>
        )}
        {banned && (
          <button type="button" className="ui-row ui-row--tap" onClick={() => setRestoreOpen(true)}>
            <span className="ui-main"><span className="ui-title">恢复账号</span></span>
            <span className="ui-arrow">›</span>
          </button>
        )}
      </div>

      <div className="ui-sec">
        <span className="ui-sec-title">危险操作</span>
        <span className="ui-sec-note">不可撤销</span>
      </div>
      <div className="ui-card">
        <button type="button" className="ui-row ui-row--tap" onClick={() => { setHardOpen(true); setConfirmName(''); }}>
          <span className="ui-main">
            <span className="ui-title" style={{ color: 'var(--red)' }}>永久删除账号</span>
            <span className="ui-sub">连同该用户的内容一起清除，无法恢复</span>
          </span>
          <span className="ui-arrow">›</span>
        </button>
      </div>

      <div className="ui-foot">所有处置都会写进操作日志，可在「操作日志」里回溯。</div>

      <ConfirmDialog open={softOpen} title="封禁账号" message="封禁后该用户将无法登录，资料保留以便恢复。" confirmText="封禁" danger onConfirm={() => void softDelete()} onCancel={() => setSoftOpen(false)}>
        <div className="ui-form" style={{ padding: 0 }}>
          <label className="ui-field" style={{ marginTop: 4 }}>
            <span className="ui-label">原因（选填）</span>
            <input className="ui-input" value={reason} onChange={(e) => setReason(e.target.value)} placeholder="违规说明，会写进日志" />
          </label>
        </div>
      </ConfirmDialog>

      <ConfirmDialog open={restoreOpen} title="恢复账号" confirmText="恢复" onConfirm={() => void restore()} onCancel={() => setRestoreOpen(false)}>
        <div className="ui-form" style={{ padding: 0 }}>
          <label className="ui-field" style={{ marginTop: 4 }}>
            <span className="ui-label">原因（选填）</span>
            <input className="ui-input" value={reason} onChange={(e) => setReason(e.target.value)} placeholder="恢复说明" />
          </label>
        </div>
      </ConfirmDialog>

      <ConfirmDialog open={hardOpen} title="永久删除账号" danger confirmText="确认硬删" onConfirm={() => void hardDelete()} onCancel={() => setHardOpen(false)}>
        <p className="danger-warn">硬删不可恢复，且会一并清除该用户的内容。为防止误操作，请输入该账号用户名：<b>{user?.username}</b></p>
        <div className="ui-form" style={{ padding: 0 }}>
          <label className="ui-field" style={{ marginTop: 4 }}>
            <span className="ui-label">账号名（必须完全一致）</span>
            <input
              className="ui-input"
              value={confirmName}
              onChange={(e) => setConfirmName(e.target.value)}
              placeholder="输入用户名"
              style={{ borderColor: 'rgba(250,81,81,0.4)' }}
            />
          </label>
        </div>
      </ConfirmDialog>
    </SubPage>
  );
}
