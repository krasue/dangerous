// 管理后台 · 禁言管理：创建 / 查看 / 解除禁言。scope=global 不可带 room_id，不可禁言自己。
import { useEffect, useState } from 'react';
import { api } from '../../../api';
import { useAuth } from '../../../auth';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import type { MuteView } from '../../../types';

export default function MutePage() {
  const nav = useSubNav();
  const { account } = useAuth();
  const params = nav.current?.params ?? {};
  const presetId = params.account_id ? Number(params.account_id) : undefined;

  const [accountId, setAccountId] = useState<string>(presetId ? String(presetId) : '');
  const [scope, setScope] = useState<'global' | 'room'>('global');
  const [roomId, setRoomId] = useState('');
  const [duration, setDuration] = useState('');
  const [muteUntil, setMuteUntil] = useState('');
  const [reason, setReason] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [mutes, setMutes] = useState<MuteView[]>([]);
  const [removeId, setRemoveId] = useState<number | null>(null);

  async function loadMutes() {
    setError('');
    try {
      const data = await api<{ mutes: MuteView[] }>('/admin/mutes');
      setMutes(data.mutes);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  useEffect(() => {
    void loadMutes();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  async function submit() {
    const id = Number(accountId);
    if (!id) {
      setError('请填写账号 ID');
      return;
    }
    if (account && id === account.id) {
      setError('不能禁言自己');
      return;
    }
    setBusy(true);
    setError('');
    const body: Record<string, unknown> = { account_id: id, scope, reason: reason || '违规禁言' };
    if (scope === 'room') {
      const rid = Number(roomId);
      if (!rid) {
        setError('房间禁言需填写 room_id');
        setBusy(false);
        return;
      }
      body.room_id = rid;
    }
    if (muteUntil) body.mute_until = new Date(muteUntil).toISOString();
    else if (duration) body.duration = Number(duration);
    try {
      await api<MuteView>('/admin/mutes', { method: 'POST', body: JSON.stringify(body) });
      setAccountId('');
      setRoomId('');
      setDuration('');
      setMuteUntil('');
      setReason('');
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
    <SubPage title="禁言管理" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      <div className="menu-group-title">新建禁言</div>
      <div className="panel-form">
        <label className="field">账号 ID<input value={accountId} inputMode="numeric" onChange={(e) => setAccountId(e.target.value)} placeholder="目标用户 ID" /></label>
        <label className="field">范围
          <select value={scope} onChange={(e) => setScope(e.target.value as 'global' | 'room')}>
            <option value="global">全局</option>
            <option value="room">房间</option>
          </select>
        </label>
        {scope === 'room' && (
          <label className="field">房间 ID<input value={roomId} inputMode="numeric" onChange={(e) => setRoomId(e.target.value)} placeholder="room_id" /></label>
        )}
        <label className="field">时长（秒，可选）<input value={duration} inputMode="numeric" onChange={(e) => setDuration(e.target.value)} placeholder="例如 3600" /></label>
        <label className="field">或到期时间（可选）<input type="datetime-local" value={muteUntil} onChange={(e) => setMuteUntil(e.target.value)} /></label>
        <label className="field">原因<input value={reason} onChange={(e) => setReason(e.target.value)} placeholder="违规说明" /></label>
        <button type="button" className="btn-primary" onClick={() => void submit()} disabled={busy}>提交禁言</button>
      </div>

      <div className="menu-group-title">当前禁言（{mutes.length}）</div>
      {mutes.length === 0 ? (
        <div className="empty">暂无禁言记录</div>
      ) : (
        <div className="list">
          {mutes.map((m) => (
            <div className="cell" key={m.id}>
              <div className="body">
                <div className="row1"><span className="name">账号 {m.account_id}</span><span className="time">{m.scope}</span></div>
                <div className="row2"><span className="preview">{m.reason}{m.mute_until ? ` · 至 ${m.mute_until}` : ' · 永久'}</span></div>
              </div>
              <button type="button" className="mini reject" disabled={busy} onClick={() => setRemoveId(m.id)}>解除</button>
            </div>
          ))}
        </div>
      )}

      <ConfirmDialog open={removeId != null} title="解除禁言" confirmText="解除" danger onConfirm={() => removeId != null && void remove(removeId)} onCancel={() => setRemoveId(null)} />
    </SubPage>
  );
}
