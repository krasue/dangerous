import { useState } from 'react';

// 通讯录页：搜索框 + 「新的朋友」入口 + 好友列表（后端未接，先空态）。
export default function ContactsTab() {
  const [msg, setMsg] = useState('');

  return (
    <>
      <div className="search-bar">
        <span className="search-icon" aria-hidden="true">
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round">
            <circle cx="11" cy="11" r="7" />
            <path d="M21 21l-4.5-4.5" />
          </svg>
        </span>
        <span>搜索</span>
      </div>

      <div className="list">
        <button type="button" className="cell" onClick={() => setMsg('新的朋友（好友请求）即将上线')}>
          <div className="avatar add-friend" aria-hidden="true">
            <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round">
              <circle cx="10" cy="8" r="3.5" />
              <path d="M3.5 20c0-3.3 2.7-5.3 6.5-5.3s6.5 2 6.5 5.3M18 8v5M15.5 10.5h5" />
            </svg>
          </div>
          <div className="body">
            <div className="name">新的朋友</div>
          </div>
        </button>
      </div>

      <div className="empty">
        <div className="empty-icon" aria-hidden="true">
          <svg width="46" height="46" viewBox="0 0 24 24" fill="currentColor">
            <circle cx="12" cy="8" r="4" />
            <path d="M4 21c0-4.4 3.6-7 8-7s8 2.6 8 7H4z" />
          </svg>
        </div>
        <div className="big">暂无好友</div>
        <div>通过「添加朋友」搜索用户名，添加好友</div>
      </div>

      {msg && <div className="toast" role="status">{msg}</div>}
    </>
  );
}
