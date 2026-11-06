import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../../api';
import { useAuth } from '../../auth';
import type { PendingItem } from '../../types';
import { roleLabel } from '../../types';

export default function MeTab() {
  const { account, logout } = useAuth();
  const navigate = useNavigate();
  if (!account) return null;

  const canApprove = account.is_admin || account.role === 'approver';
  const isAdmin = account.is_admin;
  const avatarText = (account.nickname || account.username).charAt(0).toUpperCase();

  return (
    <>
      <div className="me-head">
        <div className="avatar" aria-hidden="true">{avatarText}</div>
        <div style={{ flex: 1, minWidth: 0 }}>
          <div className="name">{account.nickname || account.username}</div>
          <div className="uname">微信号：{account.username}</div>
          <div className="uname">
            <span className="role-badge" data-role={account.role}>
              {roleLabel[account.role] ?? account.role}
            </span>
          </div>
        </div>
        <span className="chev chev-light" aria-hidden="true">›</span>
      </div>

      <div className="menu">
        <button type="button" className="menu-row" onClick={() => navigate('/change-password')}>
          <span className="icon" aria-hidden="true">
            <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round">
              <rect x="4" y="10" width="16" height="10" rx="2" />
              <path d="M8 10V7a4 4 0 0 1 8 0v3" />
            </svg>
          </span>
          <span className="label">修改密码</span>
          <span className="chev">›</span>
        </button>
        <button type="button" className="menu-row" onClick={() => void logout()}>
          <span className="icon" aria-hidden="true">
            <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round">
              <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4" />
              <path d="M16 17l5-5-5-5M21 12H9" />
            </svg>
          </span>
          <span className="label">退出登录</span>
          <span className="chev">›</span>
        </button>
      </div>

      {canApprove && <ReviewPanel />}
      {isAdmin && <RolePanel />}
    </>
  );
}

function ReviewPanel() {
  const [items, setItems] = useState<PendingItem[] | null>(null);
  const [msg, setMsg] = useState('');

  async function load() {
    try {
      setItems(await api<PendingItem[]>('/admin/pending'));
    } catch (err) {
      setMsg(err instanceof Error ? err.message : String(err));
    }
  }

  useEffect(() => {
    void load();
  }, []);

  async function review(username: string, action: string) {
    try {
      await api<{ status: string }>('/admin/review', {
        method: 'POST',
        body: JSON.stringify({ username, action }),
      });
      await load();
    } catch (err) {
      setMsg(err instanceof Error ? err.message : String(err));
    }
  }

  return (
    <div className="panel">
      <h2>待审批申请</h2>
      {msg && <div className="banner" data-kind="error">{msg}</div>}
      {items === null ? (
        <div style={{ color: 'var(--text-3)' }}>加载中…</div>
      ) : items.length === 0 ? (
        <div style={{ color: 'var(--text-3)' }}>暂无待审批申请</div>
      ) : (
        items.map((it) => (
          <div className="pending-li" key={it.id}>
            <div className="kv"><dt>用户名</dt><dd>{it.username}</dd></div>
            <div className="kv"><dt>手机号</dt><dd>{it.phone || '—'}</dd></div>
            <div className="actions">
              <button type="button" className="approve" onClick={() => void review(it.username, 'approve')}>批准</button>
              <button type="button" className="reject" onClick={() => void review(it.username, 'reject')}>拒绝</button>
            </div>
          </div>
        ))
      )}
    </div>
  );
}

function RolePanel() {
  const [username, setUsername] = useState('');
  const [role, setRole] = useState('user');
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState('');
  const [kind, setKind] = useState<'info' | 'error'>('info');

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setMsg('');
    try {
      await api<{ status: string }>('/admin/set-role', {
        method: 'POST',
        body: JSON.stringify({ username: username.trim(), role }),
      });
      setKind('info');
      setMsg('角色已更新');
      setUsername('');
    } catch (err) {
      setKind('error');
      setMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="panel">
      <h2>设置角色</h2>
      {msg && <div className="banner" data-kind={kind}>{msg}</div>}
      <form className="form" onSubmit={submit}>
        <label className="field">用户名
          <input value={username} onChange={(e) => setUsername(e.target.value)} maxLength={32} required />
        </label>
        <label className="field">角色
          <select value={role} onChange={(e) => setRole(e.target.value)}>
            <option value="user">普通用户</option>
            <option value="approver">审批员</option>
            <option value="admin">管理员</option>
          </select>
        </label>
        <button type="submit" className="btn-primary" disabled={busy}>设置角色</button>
      </form>
    </div>
  );
}
