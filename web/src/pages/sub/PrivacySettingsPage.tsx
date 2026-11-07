// 隐私设置页：GET /me/privacy 读取，PATCH 逐项更新可被搜索的维度（用户名 / 昵称 / 手机号）。
import { useEffect, useState } from 'react';
import { api } from '../../api';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import type { PrivacySettings, UpdatePrivacyRequest } from '../../types';

export default function PrivacySettingsPage() {
  const nav = useSubNav();
  const [settings, setSettings] = useState<PrivacySettings | null>(null);
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [error, setError] = useState('');

  useEffect(() => {
    void api<PrivacySettings>('/me/privacy')
      .then(setSettings)
      .catch((err) => setError(err instanceof Error ? err.message : String(err)));
  }, []);

  async function toggle(key: keyof PrivacySettings) {
    if (!settings || busyKey) return;
    setBusyKey(key);
    setError('');
    const next = { ...settings, [key]: !settings[key] };
    setSettings(next);
    const body: UpdatePrivacyRequest = { [key]: next[key] };
    try {
      const updated = await api<PrivacySettings>('/me/privacy', {
        method: 'PATCH',
        body: JSON.stringify(body),
      });
      setSettings(updated);
    } catch (err) {
      setSettings(settings); // 回滚
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusyKey(null);
    }
  }

  // 三条都要注明「群邀请除外」：群邀请走的是熟人场景（v0.9.1 起按昵称 / 账号 / 手机号
  // 匹配即可邀请），如果文案写成绝对关闭，等用户被群邀请搜到时就成了隐私承诺落空。
  const rows: { key: keyof PrivacySettings; label: string; hint: string }[] = [
    { key: 'searchable_by_username', label: '允许通过用户名找到我', hint: '关闭后他人无法用你的用户名找到你（好友与群邀请除外）' },
    { key: 'searchable_by_nickname', label: '允许通过昵称找到我', hint: '关闭后他人无法用你的昵称找到你（好友与群邀请除外）' },
    { key: 'searchable_by_phone', label: '允许通过手机号找到我', hint: '关闭后他人无法用手机号找到你（好友与群邀请除外）' },
  ];

  return (
    <SubPage title="隐私设置" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      <div className="menu-group-title">谁可以通过搜索找到我</div>
      <div className="menu">
        {settings === null ? (
          <div className="menu-row"><span className="label">加载中…</span></div>
        ) : (
          rows.map((r) => (
            <div className="menu-row" key={r.key}>
              <div className="toggle-body">
                <span className="label">{r.label}</span>
                <span className="toggle-hint">{r.hint}</span>
              </div>
              <button
                type="button"
                className={`toggle ${settings[r.key] ? 'on' : ''}`}
                role="switch"
                aria-checked={settings[r.key]}
                aria-label={r.label}
                disabled={busyKey === r.key}
                onClick={() => void toggle(r.key)}
              >
                <span className="knob" />
              </button>
            </div>
          ))
        )}
      </div>

      <div className="menu">
        <button type="button" className="menu-row" onClick={() => nav.push('privacy_notice')}>
          <span className="label">隐私说明</span>
          <span className="chev">›</span>
        </button>
      </div>
    </SubPage>
  );
}
