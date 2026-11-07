// 设置页：修改密码（跳既有 /change-password）、退出登录（真实 logout）、
// 外观偏好（跟随系统 / 浅色 / 深色，localStorage + data-theme 真实生效）。
import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useAuth } from '../../auth';
import { getThemePreference, setThemePreference } from '../../theme';
import { genderText } from '../../types';
import type { ThemePreference } from '../../types';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';

const THEME_OPTIONS: { value: ThemePreference; label: string }[] = [
  { value: 'auto', label: '跟随系统' },
  { value: 'light', label: '浅色' },
  { value: 'dark', label: '深色' },
];

export default function SettingsPage({ onBack }: { onBack: () => void }) {
  const { account, logout } = useAuth();
  const navigate = useNavigate();
  const nav = useSubNav();
  const [theme, setTheme] = useState<ThemePreference>(getThemePreference);
  const [loggingOut, setLoggingOut] = useState(false);

  function chooseTheme(value: ThemePreference) {
    setThemePreference(value);
    setTheme(value);
  }

  async function onLogout() {
    if (loggingOut) return;
    setLoggingOut(true);
    // logout() 清空本地会话后，RequireAuth 会自动跳转到 /login。
    await logout();
  }

  return (
    <SubPage title="设置" onBack={onBack}>
      <div className="menu-group-title">账号</div>
      <div className="menu">
        <div className="menu-row menu-row--static">
          <span className="label">微信号</span>
          <span className="val">{account?.username ?? '—'}</span>
        </div>
        <div className="menu-row menu-row--static">
          <span className="label">性别</span>
          <span className="val">{genderText(account?.gender ?? null)}</span>
        </div>
        <button type="button" className="menu-row" onClick={() => navigate('/change-password')}>
          <span className="label">修改密码</span>
          <span className="chev">›</span>
        </button>
        <button type="button" className="menu-row" onClick={() => nav.push('privacy_settings')}>
          <span className="label">隐私设置</span>
          <span className="chev">›</span>
        </button>
        <button type="button" className="menu-row" onClick={() => nav.push('privacy_notice')}>
          <span className="label">隐私说明</span>
          <span className="chev">›</span>
        </button>
      </div>

      <div className="menu-group-title">外观</div>
      <div className="menu">
        {THEME_OPTIONS.map((option) => (
          <button key={option.value} type="button" className="menu-row" onClick={() => chooseTheme(option.value)}>
            <span className="label">{option.label}</span>
            <span className="theme-check" aria-hidden="true">{theme === option.value ? '✓' : ''}</span>
          </button>
        ))}
      </div>
      <p className="settings-hint">选择后立即生效；偏好保存在本机浏览器，不会上传到服务端。</p>

      <div className="menu">
        <button type="button" className="menu-row menu-row--danger" onClick={() => void onLogout()} disabled={loggingOut}>
          <span className="label">{loggingOut ? '正在退出…' : '退出登录'}</span>
        </button>
      </div>
    </SubPage>
  );
}
