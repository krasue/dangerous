import { useState } from 'react';
import type { FormEvent } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../api';
import { useAuth } from '../auth';
import { SiteFiling } from '../components/SiteFiling';

export default function ChangePassword() {
  const navigate = useNavigate();
  const { refresh, mustChangePassword } = useAuth();
  const [oldPassword, setOldPassword] = useState('');
  const [newPassword, setNewPassword] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError('');
    try {
      await api<undefined>('/change-password', {
        method: 'POST',
        body: JSON.stringify({ old_password: oldPassword, new_password: newPassword }),
      });
      await refresh();
      navigate('/', { replace: true });
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="auth-scene">
      <div className="auth-card">
        <div className="armband" aria-hidden="true" />
        <h1>危险</h1>
        <p className="sub">修改密码</p>
        {error && <div className="banner" data-kind="error">{error}</div>}
        {mustChangePassword && <div className="banner" data-kind="info">首次登录请修改初始密码。</div>}
        <form className="form" onSubmit={onSubmit}>
          <label className="field">当前密码
            <input type="password" value={oldPassword} onChange={(e) => setOldPassword(e.target.value)} required autoFocus />
          </label>
          <label className="field">新密码
            <input type="password" value={newPassword} onChange={(e) => setNewPassword(e.target.value)} minLength={8} required />
          </label>
          <button type="submit" className="btn-primary" disabled={busy}>修改密码</button>
        </form>
        <SiteFiling />
      </div>
    </div>
  );
}
