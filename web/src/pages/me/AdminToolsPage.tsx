// 管理工具页：审批 / 设置角色面板保留，并作为后台入口，跳转各管理二级页（按角色显隐）。
import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { api } from '../../api';
import { useAuth } from '../../auth';
import type { PendingItem } from '../../types';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';

export default function AdminToolsPage({ onBack }: { onBack: () => void }) {
  const { account } = useAuth();
  const nav = useSubNav();
  const canApprove = !!account && (account.is_admin || account.role === 'approver');
  const isAdmin = !!account && account.is_admin;

  return (
    <SubPage title="管理工具" onBack={onBack}>
      {!canApprove && !isAdmin && <div className="empty">当前账号没有管理权限</div>}
      {canApprove && <ReviewPanel />}
      {isAdmin && <RolePanel />}

      {canApprove && (
        <div className="menu-group-title">用户</div>
      )}
      {canApprove && (
        <div className="menu">
          <button type="button" className="menu-row" onClick={() => nav.push('admin_users')}>
            <span className="label">用户管理</span>
            <span className="chev">›</span>
          </button>
        </div>
      )}

      {isAdmin && (
        <>
          <div className="menu-group-title">内容治理</div>
          <div className="menu">
            <button type="button" className="menu-row" onClick={() => nav.push('admin_mute')}>
              <span className="label">禁言管理</span>
              <span className="chev">›</span>
            </button>
            <button type="button" className="menu-row" onClick={() => nav.push('admin_terms')}>
              <span className="label">敏感词库</span>
              <span className="chev">›</span>
            </button>
            <button type="button" className="menu-row" onClick={() => nav.push('admin_audit')}>
              <span className="label">操作日志</span>
              <span className="chev">›</span>
            </button>
          </div>
        </>
      )}
    </SubPage>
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
            <div className="kv"><dt>昵称</dt><dd>{it.nickname || '—'}</dd></div>
            <div className="kv"><dt>手机号</dt><dd>{it.phone || '未填写'}</dd></div>
            <div className="kv"><dt>申请留言</dt><dd>{it.apply_note || '（未填写）'}</dd></div>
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
