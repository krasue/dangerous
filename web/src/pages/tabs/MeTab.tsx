// 「我」页：对齐微信 iOS 的视觉结构 —— 白底资料头（大头像 + 名字 + 微信号 + 二维码图标），
// 下面 3 组白色分组菜单（组间灰色间隔 + 彩色扁平圆角图标块）。
// 原则：页面上每一个可点项都有真实后端接口或真实本地行为，不摆设、不放「即将上线」占位。
import type { ReactNode } from 'react';
import { Avatar } from '../../components/Avatar';
import { useAuth } from '../../auth';
import { statusLabel } from '../../types';
import { APP_VERSION } from '../../version';
import type { SubPageKey } from '../SubPage';

interface MeTabProps {
  onOpen: (page: SubPageKey) => void;
  /**
   * 最近一次自动检查发现「服务端版本 ≠ 本机构建版本」（v0.43.0）。
   * 只在「检查更新」那一行右侧换一个小红字，不弹窗、不挡任何操作。
   */
  updateAvailable?: boolean;
}

type Tone = 'green' | 'blue' | 'gray' | 'purple' | 'orange';

function MenuIcon({ tone, children }: { tone: Tone; children: ReactNode }) {
  return <span className="me-icon" data-tone={tone} aria-hidden="true">{children}</span>;
}

function QrIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <rect x="3" y="3" width="7" height="7" rx="1" />
      <rect x="14" y="3" width="7" height="7" rx="1" />
      <rect x="3" y="14" width="7" height="7" rx="1" />
      <path d="M14 14h3v3h-3zM20 14v3M14 20h3M20 20h1" />
    </svg>
  );
}

function QrMiniIcon() {
  return (
    <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round">
      <rect x="3" y="3" width="7" height="7" rx="1" />
      <rect x="14" y="3" width="7" height="7" rx="1" />
      <rect x="3" y="14" width="7" height="7" rx="1" />
      <path d="M14 14h3v3h-3zM20 14v3M14 20h3M20 20h1" />
    </svg>
  );
}

function ProfileIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <circle cx="12" cy="8" r="3.6" />
      <path d="M4.5 20c0-3.9 3.4-6.2 7.5-6.2s7.5 2.3 7.5 6.2" />
    </svg>
  );
}

function StatusIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <circle cx="12" cy="12" r="9" />
      <path d="M8 12.3l2.6 2.6L16.5 9" />
    </svg>
  );
}

function SettingsIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <circle cx="12" cy="12" r="3" />
      <path d="M19.4 15a1.6 1.6 0 0 0 .3 1.8l.1.1-2.1 3.6-.1-.1a1.6 1.6 0 0 0-1.8-.3 1.6 1.6 0 0 0-1 1.5v.2h-4.2v-.2a1.6 1.6 0 0 0-1-1.5 1.6 1.6 0 0 0-1.8.3l-.1.1-2.1-3.6.1-.1a1.6 1.6 0 0 0 .3-1.8 1.6 1.6 0 0 0-1.5-1H3.3v-4.2h.2a1.6 1.6 0 0 0 1.5-1 1.6 1.6 0 0 0-.3-1.8l-.1-.1L6.7 4.3l.1.1a1.6 1.6 0 0 0 1.8.3 1.6 1.6 0 0 0 1-1.5v-.2h4.2v.2a1.6 1.6 0 0 0 1 1.5 1.6 1.6 0 0 0 1.8-.3l.1-.1 2.1 3.6-.1.1a1.6 1.6 0 0 0-.3 1.8 1.6 1.6 0 0 0 1.5 1h.2v4.2h-.2a1.6 1.6 0 0 0-1.5 1z" />
    </svg>
  );
}

function AdminIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <path d="M12 3l7.5 3v5.4c0 4.5-3.1 8.2-7.5 9.6-4.4-1.4-7.5-5.1-7.5-9.6V6L12 3z" />
      <path d="M9 12l2.2 2.2L15.5 10" />
    </svg>
  );
}

/** 检查更新用的顺时针箭头（环形 + 箭头，与系统「刷新 / 更新」语义一致）。 */
function RefreshIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <path d="M20 12a8 8 0 1 1-2.7-6" />
      <path d="M20 4v4.4h-4.4" />
    </svg>
  );
}

export default function MeTab({ onOpen, updateAvailable = false }: MeTabProps) {
  const { account } = useAuth();
  if (!account) return null; // RequireAuth 保证非空。

  const displayName = account.nickname || account.username;
  const hasTools = account.is_admin || account.role === 'approver';

  return (
    <>
      {/* 整行可点进个人信息；二维码小图标是行内独立的第二个真实入口。 */}
      <div className="me-head">
        <button type="button" className="me-head-hit" onClick={() => onOpen('profile')} aria-label="查看个人信息" />
        <div className="me-head-content">
          <Avatar objectKey={account.avatar_object} name={displayName} size={64} className="me-avatar" />
          <span className="me-head-info">
            <span className="me-name">{displayName}</span>
            <span className="me-uname">微信号：{account.username}</span>
          </span>
          <button type="button" className="me-qr-btn" onClick={() => onOpen('qrcode')} aria-label="我的二维码" title="我的二维码">
            <QrMiniIcon />
          </button>
          <span className="me-chev" aria-hidden="true">›</span>
        </div>
      </div>

      <div className="menu me-menu">
        <button type="button" className="menu-row" onClick={() => onOpen('qrcode')}>
          <MenuIcon tone="green"><QrIcon /></MenuIcon>
          <span className="label">我的二维码</span>
          <span className="chev">›</span>
        </button>
      </div>

      <div className="menu me-menu">
        <button type="button" className="menu-row" onClick={() => onOpen('profile')}>
          <MenuIcon tone="blue"><ProfileIcon /></MenuIcon>
          <span className="label">个人信息</span>
          <span className="chev">›</span>
        </button>
        <div className="menu-row menu-row--static">
          <MenuIcon tone="gray"><StatusIcon /></MenuIcon>
          <span className="label">账号状态</span>
          <span className="val">{statusLabel[account.status] ?? account.status}</span>
        </div>
      </div>

      <div className="menu me-menu">
        <button type="button" className="menu-row" onClick={() => onOpen('settings')}>
          <MenuIcon tone="purple"><SettingsIcon /></MenuIcon>
          <span className="label">设置</span>
          <span className="chev">›</span>
        </button>
        <button type="button" className="menu-row" onClick={() => onOpen('privacy_settings')}>
          <MenuIcon tone="gray"><StatusIcon /></MenuIcon>
          <span className="label">隐私设置</span>
          <span className="chev">›</span>
        </button>
        <button type="button" className="menu-row" onClick={() => onOpen('privacy_notice')}>
          <MenuIcon tone="gray"><StatusIcon /></MenuIcon>
          <span className="label">隐私说明</span>
          <span className="chev">›</span>
        </button>
        {/* v0.43.0：检查更新。右侧平时显示本机构建版本；服务端版本不一致时换成小红字，
            不做弹窗、不拦操作 —— 版本号只是提示。 */}
        <button type="button" className="menu-row" onClick={() => onOpen('update')}>
          <MenuIcon tone="green"><RefreshIcon /></MenuIcon>
          <span className="label">检查更新</span>
          {updateAvailable ? <span className="me-new">有新版本</span> : <span className="val">{APP_VERSION}</span>}
          <span className="chev">›</span>
        </button>
        {hasTools && (
          <button type="button" className="menu-row" onClick={() => onOpen('admin-tools')}>
            <MenuIcon tone="orange"><AdminIcon /></MenuIcon>
            <span className="label">管理工具</span>
            <span className="chev">›</span>
          </button>
        )}
      </div>
    </>
  );
}
