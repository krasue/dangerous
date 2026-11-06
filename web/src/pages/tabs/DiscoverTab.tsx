import type { ToastFn } from '../MainLayout';

// 发现页：微信风分组菜单。扫一扫/建房为项目特色（扫码进临时聊天室）。
export default function DiscoverTab({ onToast }: { onToast: ToastFn }) {
  return (
    <div className="menu">
      <button type="button" className="menu-row" onClick={() => onToast('扫一扫（扫码进临时聊天室）即将上线')}>
        <span className="icon" aria-hidden="true">
          <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round">
            <rect x="4" y="4" width="6.5" height="6.5" rx="1.5" />
            <rect x="13.5" y="4" width="6.5" height="6.5" rx="1.5" />
            <rect x="4" y="13.5" width="6.5" height="6.5" rx="1.5" />
            <path d="M17 13.5v6.5M13.75 16.75h6.5" />
          </svg>
        </span>
        <span className="label">扫一扫</span>
        <span className="chev">›</span>
      </button>
      <button type="button" className="menu-row" onClick={() => onToast('建房（创建临时聊天室）即将上线')}>
        <span className="icon" aria-hidden="true">
          <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round">
            <path d="M4 11l8-7 8 7" />
            <path d="M6 9.5V20h12V9.5" />
          </svg>
        </span>
        <span className="label">建房</span>
        <span className="chev">›</span>
      </button>
    </div>
  );
}
