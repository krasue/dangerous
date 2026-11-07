// 发现页：朋友圈 + 聊天群。扫一扫 / 视频号不在本轮范围，不留死按钮与假 toast。
import { useSubNav } from '../SubPage';
import { useRealtime } from '../../realtime';

export default function DiscoverTab() {
  const nav = useSubNav();
  const rt = useRealtime();
  return (
    <div className="menu">
      <button type="button" className="menu-row" onClick={() => nav.push('moments')}>
        <span className="icon" aria-hidden="true">
          <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round">
            <circle cx="12" cy="12" r="8.2" />
            <circle cx="12" cy="12" r="3.2" />
            <path d="M12 3.8v3.4M12 16.8v3.4M3.8 12h3.4M16.8 12h3.4" />
          </svg>
        </span>
        <span className="label">朋友圈</span>
        {rt.momentBadge > 0 && <span className="moment-dot" aria-label="有新的朋友圈" />}
        <span className="chev">›</span>
      </button>
      <button type="button" className="menu-row" onClick={() => nav.push('rooms')}>
        <span className="icon" aria-hidden="true">
          <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round">
            <path d="M4 11l8-7 8 7" />
            <path d="M6 9.5V20h12V9.5" />
          </svg>
        </span>
        <span className="label">聊天群</span>
        {rt.pendingRoomInvites > 0 && (
          <span className="badge">{rt.pendingRoomInvites > 99 ? '99+' : String(rt.pendingRoomInvites)}</span>
        )}
        <span className="chev">›</span>
      </button>
    </div>
  );
}
