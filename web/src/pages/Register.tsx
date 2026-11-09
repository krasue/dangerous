import { useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { api } from '../api';
import { SiteFiling } from '../components/SiteFiling';

export default function Register() {
  const navigate = useNavigate();
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [phone, setPhone] = useState('');
  const [nickname, setNickname] = useState('');
  const [applyNote, setApplyNote] = useState('');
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
          // v0.9.3：手机号选填，留空就不传，后端不会当成非法号码。
          phone: phone.trim() || undefined,
          nickname: nickname.trim(),
          apply_note: applyNote.trim(),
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
          <label className="field">注册申请留言
            <textarea
              className="note-area"
              value={applyNote}
              onChange={(e) => setApplyNote(e.target.value)}
              placeholder="告诉管理员你是谁"
              maxLength={200}
              rows={3}
              required
            />
            <span className="field-hint">填写真实姓名或介绍人，方便管理员确认你的身份。</span>
          </label>
          <label className="field">微信手机号（选填）
            <input
              value={phone}
              onChange={(e) => setPhone(e.target.value)}
              inputMode="numeric"
              maxLength={11}
              placeholder="11 位手机号，可以不填"
            />
            <span className="field-hint">只用于管理员联系你；同一个手机号可以注册多个账号。</span>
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
        <SiteFiling />
      </div>
    </div>
  );
}
