// 发现页：建房（创建临时聊天室）。扫一扫不在本轮范围，已移除（不留死按钮 / 假 toast）。
import { useSubNav } from '../SubPage';

export default function DiscoverTab() {
  const nav = useSubNav();
  return (
    <div className="menu">
      <button type="button" className="menu-row" onClick={() => nav.push('rooms')}>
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
