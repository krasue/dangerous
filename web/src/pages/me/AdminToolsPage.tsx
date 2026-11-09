// 管理工具（v0.12.0 重做版面）：从「两个白面板 + 裸表单」改成
// 「身份卡 + 待审批卡片 + 分组菜单」。
//
// 取舍：
//  · 顶部三个数字全部来自真实接口（待审批 / 用户 / 禁言中），不摆假数据；
//    approver 没有禁言权限，第三个数字就不出现，而不是显示 0。
//  · 待审批卡片把「申请留言」当主角（管理员批不批主要看那句话），其余字段降为元信息。
//  · 设置角色用分段选择器替掉原生 select —— 只有三个选项，下拉是多余的。
import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { api } from '../../api';
import { useAuth } from '../../auth';
import type { MuteView, PendingItem } from '../../types';
import { roleLabel } from '../../types';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import { Avatar } from '../../components/Avatar';
import { IconUsers, IconMute, IconTerms, IconLog, IconShield, IconChat, IconNodes } from '../../components/UiIcons';
import { fmtDateTime } from '../../format';

export default function AdminToolsPage({ onBack }: { onBack: () => void }) {
  const { account } = useAuth();
  const nav = useSubNav();
  const canApprove = !!account && (account.is_admin || account.role === 'approver');
  const isAdmin = !!account && account.is_admin;

  const [pending, setPending] = useState<PendingItem[] | null>(null);
  const [userTotal, setUserTotal] = useState<number | null>(null);
  const [muteTotal, setMuteTotal] = useState<number | null>(null);
  const [error, setError] = useState('');

  async function loadPending() {
    try {
      setPending(await api<PendingItem[]>('/admin/pending'));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setPending([]);
    }
  }

  useEffect(() => {
    if (!canApprove) return;
    void loadPending();
    void api<{ total: number }>('/admin/users?page=1&limit=1')
      .then((d) => setUserTotal(d.total))
      .catch(() => setUserTotal(null));
    if (isAdmin) {
      void api<{ mutes: MuteView[] }>('/admin/mutes')
        .then((d) => setMuteTotal(d.mutes.length))
        .catch(() => setMuteTotal(null));
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [canApprove, isAdmin]);

  if (!canApprove && !isAdmin) {
    return (
      <SubPage title="管理工具" onBack={onBack}>
        <div className="ui-empty">当前账号没有管理权限</div>
      </SubPage>
    );
  }

  const waitCount = pending ? pending.length : null;
  const roleText = isAdmin ? '管理员' : '审批员';

  return (
    <SubPage title="管理工具" onBack={onBack}>
      <div className="ui-hero">
        <div className="ui-hero-name">管理控制台</div>
        <div className="ui-hero-meta">
          {account ? account.nickname || account.username : ''} · {roleText}
        </div>
        <div className="ui-stats">
          <div className="ui-stat">
            <b>{waitCount === null ? '—' : waitCount}</b>
            <span>待审批</span>
          </div>
          <div className="ui-stat">
            <b>{userTotal === null ? '—' : userTotal}</b>
            <span>用户</span>
          </div>
          {isAdmin && (
            <div className="ui-stat">
              <b>{muteTotal === null ? '—' : muteTotal}</b>
              <span>禁言中</span>
            </div>
          )}
        </div>
      </div>

      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      <div className="ui-sec">
        <span className="ui-sec-title">待审批申请</span>
        <span className="ui-sec-note">
          {pending === null ? '加载中…' : pending.length === 0 ? '暂无' : `${pending.length} 条`}
        </span>
      </div>
      <div className="ui-card">
        {pending === null ? (
          <div className="ui-empty">加载中…</div>
        ) : pending.length === 0 ? (
          <div className="ui-empty">没有等待处理的申请</div>
        ) : (
          pending.map((it) => (
            <ApplyCard key={it.id} item={it} onDone={() => void loadPending()} />
          ))
        )}
      </div>

      {isAdmin && (
        <>
          <div className="ui-sec">
            <span className="ui-sec-title">权限</span>
          </div>
          <div className="ui-card">
            <RolePanel />
          </div>
        </>
      )}

      <div className="ui-sec">
        <span className="ui-sec-title">管理</span>
      </div>
      <div className="ui-card">
        <button type="button" className="ui-row ui-row--tap" onClick={() => nav.push('admin_users')}>
          <span className="ui-ico" data-tone="blue"><IconUsers /></span>
          <span className="ui-main"><span className="ui-title">用户管理</span></span>
          <span className="ui-val">{userTotal === null ? '' : `${userTotal} 人`}</span>
          <span className="ui-arrow">›</span>
        </button>
        {isAdmin && (
          <>
            <button type="button" className="ui-row ui-row--tap" onClick={() => nav.push('admin_mute')}>
              <span className="ui-ico" data-tone="orange"><IconMute /></span>
              <span className="ui-main"><span className="ui-title">禁言管理</span></span>
              <span className="ui-val">{muteTotal === null ? '' : `${muteTotal} 条`}</span>
              <span className="ui-arrow">›</span>
            </button>
            <button type="button" className="ui-row ui-row--tap" onClick={() => nav.push('admin_terms')}>
              <span className="ui-ico" data-tone="purple"><IconTerms /></span>
              <span className="ui-main"><span className="ui-title">敏感词库</span></span>
              <span className="ui-arrow">›</span>
            </button>
            <button type="button" className="ui-row ui-row--tap" onClick={() => nav.push('admin_audit')}>
              <span className="ui-ico" data-tone="gray"><IconLog /></span>
              <span className="ui-main"><span className="ui-title">操作日志</span></span>
              <span className="ui-arrow">›</span>
            </button>
            <button type="button" className="ui-row ui-row--tap" onClick={() => nav.push('admin_bots')}>
              <span className="ui-ico" data-tone="blue"><IconChat /></span>
              <span className="ui-main">
                <span className="ui-title">机器人</span>
                <span className="ui-sub">AI 机器人 · 模型配置与启停</span>
              </span>
              <span className="ui-arrow">›</span>
            </button>
            <button type="button" className="ui-row ui-row--tap" onClick={() => nav.push('admin_site')}>
              <span className="ui-ico" data-tone="gray"><IconShield /></span>
              <span className="ui-main">
                <span className="ui-title">备案信息</span>
                <span className="ui-sub">登录页展示的 ICP 与公安备案号</span>
              </span>
              <span className="ui-arrow">›</span>
            </button>
            <button type="button" className="ui-row ui-row--tap" onClick={() => nav.push('admin_federation')}>
              <span className="ui-ico" data-tone="green"><IconNodes /></span>
              <span className="ui-main">
                <span className="ui-title">联邦节点</span>
                <span className="ui-sub">多台服务器组网 · 账号目录同步</span>
              </span>
              <span className="ui-arrow">›</span>
            </button>
          </>
        )}
      </div>

      <div className="ui-foot">
        {isAdmin ? '管理员可审批、封禁、禁言与维护词库，所有操作留痕' : '审批员可审批注册申请，其余操作需管理员'}
      </div>
    </SubPage>
  );
}

/** 单条待审批：留言当主角，其余是元信息，底部两个动作。 */
function ApplyCard({ item, onDone }: { item: PendingItem; onDone: () => void }) {
  const [busy, setBusy] = useState('');
  const [err, setErr] = useState('');

  async function review(action: 'approve' | 'reject') {
    if (busy) return;
    setBusy(action);
    setErr('');
    try {
      await api<{ status: string }>('/admin/review', {
        method: 'POST',
        body: JSON.stringify({ username: item.username, action }),
      });
      onDone();
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy('');
    }
  }

  const name = item.nickname || item.username;
  return (
    <div className="ui-apply">
      <div className="ui-apply-head">
        <span className="ui-ava">
          <Avatar objectKey={item.avatar_object} name={name} size={44} />
        </span>
        <span className="ui-main">
          <span className="ui-title">{name}</span>
          <span className="ui-sub">@{item.username}</span>
        </span>
        <span className="ui-chip" data-tone="amber">待审批</span>
      </div>

      {item.apply_note ? (
        <p className="ui-apply-note">{item.apply_note}</p>
      ) : (
        <p className="ui-apply-note" style={{ color: 'var(--text-3)' }}>（申请人没写留言）</p>
      )}

      <div className="ui-apply-meta">
        <span>手机号 {item.phone || '未填写'}</span>
        <span>申请于 {fmtDateTime(item.created_at)}</span>
      </div>

      {err && <div className="banner" data-kind="error">{err}</div>}

      <div className="ui-actions">
        <button
          type="button"
          className="ui-btn ui-btn--ghost"
          disabled={!!busy}
          onClick={() => void review('reject')}
        >
          {busy === 'reject' ? '处理中…' : '拒绝'}
        </button>
        <button
          type="button"
          className="ui-btn ui-btn--primary"
          disabled={!!busy}
          onClick={() => void review('approve')}
        >
          {busy === 'approve' ? '处理中…' : '批准'}
        </button>
      </div>
    </div>
  );
}

/** 设置角色：档位只有三个，用分段选择器，不用下拉。 */
function RolePanel() {
  const [username, setUsername] = useState('');
  const [role, setRole] = useState('user');
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState('');
  const [kind, setKind] = useState<'info' | 'error'>('info');

  async function submit(e: FormEvent) {
    e.preventDefault();
    const u = username.trim();
    if (!u || busy) return;
    setBusy(true);
    setMsg('');
    try {
      await api<{ status: string }>('/admin/set-role', {
        method: 'POST',
        body: JSON.stringify({ username: u, role }),
      });
      setKind('info');
      setMsg(`已把 @${u} 设为${roleLabel[role] ?? role}`);
      setUsername('');
    } catch (err) {
      setKind('error');
      setMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  const roles: { key: string; label: string }[] = [
    { key: 'user', label: '普通用户' },
    { key: 'approver', label: '审批员' },
    { key: 'admin', label: '管理员' },
  ];

  return (
    <form className="ui-form" onSubmit={submit}>
      <div className="ui-row" style={{ minHeight: 0, padding: '14px 0 0' }}>
        <span className="ui-ico" data-tone="green"><IconShield /></span>
        <span className="ui-main">
          <span className="ui-title">设置角色</span>
          <span className="ui-sub">输入用户名，选择档位后提交</span>
        </span>
      </div>
      <label className="ui-field">
        <span className="ui-label">用户名</span>
        <input
          className="ui-input"
          value={username}
          onChange={(e) => setUsername(e.target.value)}
          maxLength={32}
          placeholder="例如 <OWNER_ACCOUNT>"
          autoCapitalize="none"
          autoCorrect="off"
        />
      </label>
      <div className="ui-field">
        <span className="ui-label">角色</span>
        <div className="ui-seg">
          {roles.map((r) => (
            <button
              key={r.key}
              type="button"
              className={`ui-seg-item ${role === r.key ? 'is-on' : ''}`}
              onClick={() => setRole(r.key)}
            >
              {r.label}
            </button>
          ))}
        </div>
        <div className="ui-hint">审批员可以处理注册申请；管理员额外拥有封禁、禁言与词库权限。</div>
      </div>
      {msg && <div className="banner" data-kind={kind}>{msg}</div>}
      <button type="submit" className="ui-btn ui-btn--primary ui-btn--block" disabled={busy || !username.trim()}>
        {busy ? '提交中…' : '设置角色'}
      </button>
    </form>
  );
}
