import { useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { api, ApiError, setToken } from '../api';
import { useAuth } from '../auth';
import { SiteFiling } from '../components/SiteFiling';
import type { LoginResponse } from '../types';

export default function Login() {
  const navigate = useNavigate();
  const { setAccount } = useAuth();
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [forgotOpen, setForgotOpen] = useState(false);

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError('');
    try {
      const r = await api<LoginResponse>('/login', {
        method: 'POST',
        body: JSON.stringify({ username: username.trim(), password }),
      });
      setToken(r.token);
      setAccount(r.account);
      navigate(r.must_change_password ? '/change-password' : '/', { replace: true });
    } catch (err) {
      if (err instanceof ApiError && err.code === 'pending') {
        navigate('/pending', { replace: true });
      } else {
        setError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="auth-scene">
      <div className="auth-card">
        <div className="armband" aria-hidden="true" />
        <span className="logo-mark" aria-hidden="true">危</span>
        <h1>危险</h1>
        <p className="sub">Dangerous · {__APP_VERSION__}</p>
        {error && <div className="banner" data-kind="error">{error}</div>}
        <form className="form" onSubmit={onSubmit}>
          <label className="field">用户名
            <input value={username} onChange={(e) => setUsername(e.target.value)}
              autoComplete="username" required autoFocus />
          </label>
          <label className="field">密码
            <input type="password" value={password} onChange={(e) => setPassword(e.target.value)}
              autoComplete="current-password" required />
          </label>
          <button type="submit" className="btn-primary" disabled={busy}>登录</button>
        </form>
        <p className="switch">还没有账号？<Link to="/register">注册</Link></p>
        {/* 「忘记密码」的出口只有一条：本站没有邮件 / 短信通道，
            自助找回必须绑手机号或邮箱，而这两样我们都没有。所以明写「找管理员」。 */}
        <p className="switch" style={{ marginTop: 8 }}>
          <button type="button" className="linklike" onClick={() => setForgotOpen((v) => !v)}>
            忘记密码？
          </button>
        </p>
        {forgotOpen && (
          <div className="forgot-note">
            本站不通过邮件或短信找回密码。请找任意一位管理员，在「用户处置 · 重置登录密码」里
            为你生成一次性口令；用该口令登录后会要求你立即设置新密码。
          </div>
        )}
        <SiteFiling />
      </div>
    </div>
  );
}
