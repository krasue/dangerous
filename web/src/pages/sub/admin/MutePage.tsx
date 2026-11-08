// 管理后台 · 禁言管理（v0.12.0 重做版面，v0.12.1 换掉账号 ID 输入）。
//
// 旧版是「label 在上、输入框在下、满宽绿按钮」的网页表单，加一串 ISO 时间与
// 英文 scope。这一版：
//  · 时长换成档位选择，管理员不用心算 3600 = 1 小时；
//  · 想精确到某个时刻仍然可以，选「指定」才露出时间控件；
//  · 列表带被禁言者的昵称与头像（后端 v0.12.0 起 LEFT JOIN 出来），不再只显示「账号 44」；
//  · 剩余时间说人话：「还剩 23 小时」而不是 2026-11-15T00:06:25Z；
//  · v0.12.1：新建禁言不再让人填数据库主键，改成按昵称 / @用户名搜人（UserPicker）。
import { useEffect, useState } from 'react';
import { api } from '../../../api';
import { useAuth } from '../../../auth';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import { Avatar } from '../../../components/Avatar';
import { UserPicker } from '../../../components/UserPicker';
import { fmtDateTime, fmtRemain, muteScopeLabel } from '../../../format';
import type { AdminUser, MuteView } from '../../../types';

/** 时长档位：value 为秒，0 = 永久，-1 = 指定时刻。 */
const DURATIONS: { key: number; label: string }[] = [
  { key: 3600, label: '1 小时' },
  { key: 86400, label: '1 天' },
  { key: 604800, label: '7 天' },
  { key: 0, label: '永久' },
  { key: -1, label: '指定' },
];

export default function MutePage() {
  const nav = useSubNav();
  const { account } = useAuth();
  const params = nav.current?.params ?? {};
  const presetId = params.account_id ? Number(params.account_id) : undefined;

  // 从「用户处置」页跳进来时会带 account_id，可能还带一份 user JSON。
  // 只有 ID 的老入口也不至于崩：拼一个占位对象，选人卡片上显示「账号 44」，
  // 但 status 留空 —— UserPicker 见到空 status 就不画状态胶囊，不编造状态。
  const [target, setTarget] = useState<AdminUser | null>(() => {
    if (params.user) {
      try {
        const u = JSON.parse(params.user) as AdminUser;
        if (u && typeof u.id === 'number') return u;
      } catch {
        /* 参数坏了就当没带 */
      }
    }
    if (presetId) {
      return {
        id: presetId, username: '', nickname: `账号 ${presetId}`, gender: null,
        avatar_object: null, status: '', role: '', is_admin: false,
        deleted_at: null, muted: false, mute_until: null, created_at: '',
      };
    }
    return null;
  });
  const [scope, setScope] = useState<'global' | 'room'>('global');
  const [roomId, setRoomId] = useState('');
  const [pick, setPick] = useState<number>(86400);
  const [muteUntil, setMuteUntil] = useState('');
  const [reason, setReason] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [mutes, setMutes] = useState<MuteView[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [removeId, setRemoveId] = useState<number | null>(null);

  async function loadMutes() {
    setError('');
    try {
      const data = await api<{ mutes: MuteView[] }>('/admin/mutes');
      setMutes(data.mutes);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoaded(true);
    }
  }

  useEffect(() => {
    void loadMutes();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  async function submit() {
    if (!target) {
      setError('请先选择要禁言的人');
      return;
    }
    const id = target.id;
    if (account && id === account.id) {
      setError('不能禁言自己');
      return;
    }
    if (pick === -1 && !muteUntil) {
      setError('请选择到期时间');
      return;
    }
    setBusy(true);
    setError('');
    const body: Record<string, unknown> = { account_id: id, scope, reason: reason.trim() || '违规禁言' };
    if (scope === 'room') {
      const rid = Number(roomId);
      if (!rid) {
        setError('群内禁言需填写群 ID');
        setBusy(false);
        return;
      }
      body.room_id = rid;
    }
    if (pick === -1) body.mute_until = new Date(muteUntil).toISOString();
    else if (pick > 0) body.duration = pick;
    try {
      await api<MuteView>('/admin/mutes', { method: 'POST', body: JSON.stringify(body) });
      setTarget(null);
      setRoomId('');
      setReason('');
      setMuteUntil('');
      await loadMutes();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function remove(id: number) {
    setBusy(true);
    setError('');
    try {
      await api<unknown>(`/admin/mutes/${id}`, { method: 'DELETE' });
      setRemoveId(null);
      await loadMutes();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <SubPage title="禁言管理" onBack={nav.pop} right={<span className="ui-val">{loaded ? `${mutes.length} 条生效中` : ''}</span>}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      <div className="ui-sec">
        <span className="ui-sec-title">当前禁言</span>
      </div>
      <div className="ui-card">
        {!loaded ? (
          <div className="ui-empty">加载中…</div>
        ) : mutes.length === 0 ? (
          <div className="ui-empty">没有正在生效的禁言</div>
        ) : (
          mutes.map((m) => {
            const name = m.account ? m.account.nickname || m.account.username : `账号 ${m.account_id}`;
            return (
              <div className="ui-row" key={m.id} style={{ alignItems: 'flex-start' }}>
                <span className="ui-ava">
                  <Avatar objectKey={m.account?.avatar_object ?? null} name={name} size={44} />
                </span>
                <span className="ui-main">
                  <span className="ui-title">{name}</span>
                  <span className="ui-sub" style={{ whiteSpace: 'normal' }}>{m.reason || '（未填写原因）'}</span>
                  <span className="ui-sub">
                    {fmtRemain(m.mute_until)}
                    {m.mute_until ? ` · 至 ${fmtDateTime(m.mute_until)}` : ''}
                  </span>
                </span>
                <span className="ui-row-side" style={{ flexDirection: 'column', alignItems: 'flex-end', gap: 8 }}>
                  <span className="ui-chip" data-tone={m.scope === 'global' ? 'red' : 'amber'}>
                    {muteScopeLabel(m.scope)}
                    {m.room_id ? ` #${m.room_id}` : ''}
                  </span>
                  <button
                    type="button"
                    className="ui-btn ui-btn--danger ui-btn--sm"
                    disabled={busy}
                    onClick={() => setRemoveId(m.id)}
                  >
                    解除
                  </button>
                </span>
              </div>
            );
          })
        )}
      </div>

      <div className="ui-sec">
        <span className="ui-sec-title">新建禁言</span>
        <span className="ui-sec-note">全局禁言仅管理员</span>
      </div>
      <div className="ui-card">
        <div className="ui-form">
          <div className="ui-field">
            <span className="ui-label">禁言对象</span>
            <UserPicker value={target} onPick={setTarget} placeholder="搜昵称 / @用户名 / 手机号" />
          </div>

          <div className="ui-field">
            <span className="ui-label">范围</span>
            <div className="ui-seg">
              <button type="button" className={`ui-seg-item ${scope === 'global' ? 'is-on' : ''}`} onClick={() => setScope('global')}>
                全局
              </button>
              <button type="button" className={`ui-seg-item ${scope === 'room' ? 'is-on' : ''}`} onClick={() => setScope('room')}>
                单个群
              </button>
            </div>
          </div>

          {scope === 'room' && (
            <label className="ui-field">
              <span className="ui-label">群 ID</span>
              <input
                className="ui-input"
                value={roomId}
                inputMode="numeric"
                onChange={(e) => setRoomId(e.target.value)}
                placeholder="例如 7"
              />
            </label>
          )}

          <div className="ui-field">
            <span className="ui-label">时长</span>
            <div className="ui-seg">
              {DURATIONS.map((d) => (
                <button
                  key={d.key}
                  type="button"
                  className={`ui-seg-item ${pick === d.key ? 'is-on' : ''}`}
                  onClick={() => setPick(d.key)}
                >
                  {d.label}
                </button>
              ))}
            </div>
            {pick === -1 && (
              <input
                className="ui-input"
                type="datetime-local"
                value={muteUntil}
                onChange={(e) => setMuteUntil(e.target.value)}
                style={{ marginTop: 8 }}
              />
            )}
            <div className="ui-hint">
              {pick === 0 ? '永久禁言要手动解除才会恢复发言。' : '到期自动解除，不需要再回来点一次。'}
            </div>
          </div>

          <label className="ui-field">
            <span className="ui-label">原因</span>
            <input
              className="ui-input"
              value={reason}
              onChange={(e) => setReason(e.target.value)}
              placeholder="违规说明，会留进操作日志"
              maxLength={100}
            />
          </label>

          <button type="button" className="ui-btn ui-btn--primary ui-btn--block" onClick={() => void submit()} disabled={busy}>
            {busy ? '提交中…' : '提交禁言'}
          </button>
        </div>
      </div>

      <div className="ui-foot">禁言只看是否到期，不跑定时任务：到点自动恢复。</div>

      <ConfirmDialog
        open={removeId != null}
        title="解除禁言"
        confirmText="解除"
        danger
        onConfirm={() => removeId != null && void remove(removeId)}
        onCancel={() => setRemoveId(null)}
      />
    </SubPage>
  );
}
