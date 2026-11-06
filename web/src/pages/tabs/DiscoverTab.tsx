import { useState } from 'react';

export default function DiscoverTab() {
  const [msg, setMsg] = useState('');

  return (
    <>
      <div className="menu">
        <button type="button" className="menu-row" onClick={() => setMsg('扫一扫（扫码进临时聊天室）即将上线')}>
          <span className="icon" aria-hidden="true">▢</span>
          <span className="label">扫一扫</span>
          <span className="chev">›</span>
        </button>
        <button type="button" className="menu-row" onClick={() => setMsg('建房（创建临时聊天室）即将上线')}>
          <span className="icon" aria-hidden="true">＋</span>
          <span className="label">建房</span>
          <span className="chev">›</span>
        </button>
      </div>
      {msg && <div className="empty">{msg}</div>}
    </>
  );
}
