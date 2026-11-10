// 发现页：朋友圈 + 聊天群。扫一扫 / 视频号不在本轮范围，不留死按钮与假 toast。
// v0.17.0：对照微信 iOS 改成「白色通栏分组 + 组间灰底空隙 + 彩色线性图标」，
// 不再是四周留圆的小卡片 + 统一灰图标。
import { useSubNav } from '../SubPage';
import { useRealtime } from '../../realtime';

export default function DiscoverTab() {
  const nav = useSubNav();
  const rt = useRealtime();
  return (
    <>
      <div className="wx-menu">
        <button type="button" className="menu-row" onClick={() => nav.push('moments')}>
          <span className="wx-icon" data-tone="green" aria-hidden="true">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round">
              <circle cx="12" cy="12" r="3.1" />
              <path d="M12 2.6v3.6M12 17.8v3.6M2.6 12h3.6M17.8 12h3.6" />
              <path d="M5.4 5.4l2.5 2.5M16.1 16.1l2.5 2.5M18.6 5.4l-2.5 2.5M7.9 16.1l-2.5 2.5" />
            </svg>
          </span>
          <span className="label">朋友圈</span>
          {rt.momentBadge > 0 && <span className="moment-dot" aria-label="有新的朋友圈" />}
          <span className="chev">›</span>
        </button>
      </div>

      <div className="wx-menu">
        <button type="button" className="menu-row" onClick={() => nav.push('articles')}>
          <span className="wx-icon" data-tone="red" aria-hidden="true">
            {/* v0.33.0：公众号。图标用「一页带折角的纸 + 一行标题」，
                与朋友圈的相机镜头、聊天群的两个人一眼能分开。 */}
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round">
              <path d="M5.5 3.5h9L18.5 7.5v13h-13z" />
              <path d="M14.5 3.5v4h4" />
              <path d="M8.5 11.5h7M8.5 15h7M8.5 18h4" />
            </svg>
          </span>
          <span className="label">公众号</span>
          <span className="chev">›</span>
        </button>
      </div>

      <div className="wx-menu">
        <button type="button" className="menu-row" onClick={() => nav.push('rooms')}>
          <span className="wx-icon" data-tone="blue" aria-hidden="true">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round">
              <circle cx="9" cy="8.5" r="3.2" />
              <path d="M2.8 19.2c0-3.4 2.8-5.3 6.2-5.3s6.2 1.9 6.2 5.3" />
              <path d="M16.4 6.2a3 3 0 0 1 0 5.7M17.6 14.4c2.2.5 3.6 2.1 3.6 4.8" />
            </svg>
          </span>
          <span className="label">聊天群</span>
          <span className="chev">›</span>
        </button>
        <button type="button" className="menu-row" onClick={() => nav.push('room_invitations')}>
          <span className="wx-icon" data-tone="orange" aria-hidden="true">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round">
              <rect x="3" y="5" width="18" height="14" rx="2" />
              <path d="M3.5 7l8.5 6 8.5-6" />
            </svg>
          </span>
          <span className="label">群邀请</span>
          {rt.pendingRoomInvites > 0 && (
            <span className="badge">{rt.pendingRoomInvites > 99 ? '99+' : String(rt.pendingRoomInvites)}</span>
          )}
          <span className="chev">›</span>
        </button>
      </div>
    </>
  );
}
