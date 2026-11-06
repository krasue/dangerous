import { useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { api } from '../api';

export default function Register() {
  const navigate = useNavigate();
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [phone, setPhone] = useState('');
  const [nickname, setNickname] = useState('');
  const [gender, setGender] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError('');
    try {
      await api<{ status: string }>('/register', {
        method: 'POST',
        body: JSON.stringify({
          username: username.trim(),
          password,
          phone: phone.trim(),
          nickname: nickname.trim(),
          gender: gender === '' ? undefined : Number(gender),
        }),
      });
      navigate('/pending', { replace: true });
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
        <p className="sub">注册账号</p>
        {error && <div className="banner" data-kind="error">{error}</div>}
        <form className="form" onSubmit={onSubmit}>
          <label className="field">用户名
            <input value={username} onChange={(e) => setUsername(e.target.value)} maxLength={32} required />
          </label>
          <label className="field">密码
            <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} minLength={8} required />
          </label>
          <label className="field">微信手机号
            <input value={phone} onChange={(e) => setPhone(e.target.value)} inputMode="numeric" maxLength={11} required />
          </label>
          <label className="field">昵称（选填）
            <input value={nickname} onChange={(e) => setNickname(e.target.value)} maxLength={64} />
          </label>
          <label className="field">性别（选填）
            <select value={gender} onChange={(e) => setGender(e.target.value)}>
              <option value="">不填</option>
              <option value="1">男</option>
              <option value="2">女</option>
            </select>
          </label>
          <button type="submit" className="btn-primary" disabled={busy}>提交注册</button>
        </form>
        <p className="switch">已有账号？<Link to="/login">登录</Link></p>
      </div>
    </div>
  );
}
