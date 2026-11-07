import { useRef, useState } from 'react';
import type { ReactNode } from 'react';
import ChatsTab from './tabs/ChatsTab';
import ContactsTab from './tabs/ContactsTab';
import DiscoverTab from './tabs/DiscoverTab';
import MeTab from './tabs/MeTab';
import ProfilePage from './me/ProfilePage';
import QrcodePage from './me/QrcodePage';
import SettingsPage from './me/SettingsPage';
import AdminToolsPage from './me/AdminToolsPage';
import type { SubPageKey } from './SubPage';

type TabKey = 'chats' | 'contacts' | 'discover' | 'me';

const TABS: { key: TabKey; label: string }[] = [
  { key: 'chats', label: '微信' },
  { key: 'contacts', label: '通讯录' },
  { key: 'discover', label: '发现' },
  { key: 'me', label: '我' },
];

// 微信风格图标（实心）
function TabIcon({ name }: { name: TabKey }) {
  switch (name) {
    case 'chats':
      return (
        <svg width="26" height="26" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
          <path d="M12 2C6.5 2 2 6.1 2 11.2c0 2.7 1.3 5.1 3.4 6.8l-.5 2c-.2.8.7 1.4 1.4 1l2.3-1.2c1 .3 2 .4 3.1.4 5.5 0 10-4.1 10-9.2S17.5 2 12 2z" />
        </svg>
      );
    case 'contacts':
      return (
        <svg width="26" height="26" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
          <path d="M12 3.5c-2.6-1.3-5.3-1.3-8.3-.4-.8.2-1.7.7-1.7 1.6v14.5c0 .9.9 1.4 1.7 1.2 2.9-.8 5.5-.8 8.3.5 2.8-1.3 5.4-1.3 8.3-.5.8.2 1.7-.3 1.7-1.2V4.7c0-.9-.9-1.4-1.7-1.6-3-.9-5.7-.9-8.3.4zm0 2v14" />
        </svg>
      );
    case 'discover':
      return (
        <svg width="26" height="26" viewBox="0 0 24 24" aria-hidden="true">
          <circle cx="12" cy="12" r="9" fill="none" stroke="currentColor" strokeWidth="1.7" />
          <path fill="currentColor" d="M15.8 8.2l-1.7 4.9-4.9 1.7 1.7-4.9 4.9-1.7z" />
        </svg>
      );
    case 'me':
      return (
        <svg width="26" height="26" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
          <circle cx="12" cy="8" r="4" />
          <path d="M4 21c0-4.4 3.6-7 8-7s8 2.6 8 7H4z" />
        </svg>
      );
  }
}

function PlusIcon() {
  return (
    <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" aria-hidden="true">
      <path d="M12 5v14M5 12h14" />
    </svg>
  );
}

function AddFriendIcon() {
  return (
    <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" aria-hidden="true">
      <circle cx="10" cy="8" r="3.5" />
      <path d="M3.5 20c0-3.3 2.7-5.3 6.5-5.3s6.5 2 6.5 5.3M18 8v5M15.5 10.5h5" />
    </svg>
  );
}

function NavItem({ active, onClick, label, icon }: { active: boolean; onClick: () => void; label: string; icon: ReactNode }) {
  return (
    <button type="button" className={`nav-item ${active ? 'active' : ''}`} onClick={onClick}>
      <span className="tab-icon">{icon}</span>
      <span>{label}</span>
    </button>
  );
}

// 全局 toast：MainLayout 内部用，各 Tab 通过回调触发
export type ToastFn = (msg: string) => void;

export default function MainLayout() {
  const [tab, setTab] = useState<TabKey>('chats');
  // 「我」页的二级页面栈：非空时隐藏顶部栏 / 侧栏 / 底部 Tab，由二级页自带微信式导航栏。
  const [subPage, setSubPage] = useState<SubPageKey | null>(null);
  const [toast, setToast] = useState('');
  const [menuOpen, setMenuOpen] = useState(false);
  const timer = useRef<number | undefined>(undefined);

  function showToast(msg: string) {
    setToast(msg);
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => setToast(''), 1800);
  }

  function switchTab(key: TabKey) {
    setTab(key);
    setSubPage(null);
    setMenuOpen(false);
  }

  function openSub(page: SubPageKey) {
    setSubPage(page);
    setMenuOpen(false);
  }

  function closeSub() {
    setSubPage(null);
  }

  const current = TABS.find((t) => t.key === tab)!;
  const plusMenu = [
    { label: '发起群聊', fn: () => showToast('发起群聊功能即将上线') },
    { label: '添加朋友', fn: () => showToast('添加朋友功能即将上线') },
    { label: '扫一扫', fn: () => showToast('扫一扫（扫码进临时聊天室）即将上线') },
    { label: '建房', fn: () => showToast('建房（创建临时聊天室）即将上线') },
  ];

  function topActions() {
    if (tab === 'chats') {
      return (
        <button type="button" className="top-icon" aria-label="更多" onClick={() => setMenuOpen((v) => !v)}>
          <PlusIcon />
        </button>
      );
    }
    if (tab === 'contacts') {
      return (
        <button type="button" className="top-icon" aria-label="添加朋友" onClick={() => showToast('添加朋友功能即将上线')}>
          <AddFriendIcon />
        </button>
      );
    }
    return null;
  }

  return (
    <div className="app-shell">
      {!subPage && (
        <aside className="side-nav">
          {TABS.map((t) => (
            <NavItem key={t.key} active={tab === t.key} label={t.label} icon={<TabIcon name={t.key} />} onClick={() => switchTab(t.key)} />
          ))}
        </aside>
      )}

      <div className="main">
        {subPage ? (
          <>
            {subPage === 'profile' && <ProfilePage onBack={closeSub} />}
            {subPage === 'qrcode' && <QrcodePage onBack={closeSub} />}
            {subPage === 'settings' && <SettingsPage onBack={closeSub} />}
            {subPage === 'admin-tools' && <AdminToolsPage onBack={closeSub} />}
          </>
        ) : (
          <>
            {tab !== 'me' && (
              <header className="topbar">
                <span className="title">{current.label}</span>
                <div className="top-actions">{topActions()}</div>
                {menuOpen && tab === 'chats' && (
                  <>
                    <div className="mask" onClick={() => setMenuOpen(false)} />
                    <div className="dropdown">
                      {plusMenu.map((m) => (
                        <button
                          key={m.label}
                          type="button"
                          onClick={() => {
                            setMenuOpen(false);
                            m.fn();
                          }}
                        >
                          {m.label}
                        </button>
                      ))}
                    </div>
                  </>
                )}
              </header>
            )}

            <div className="content">
              <div className="content-inner">
                {tab === 'chats' && <ChatsTab />}
                {tab === 'contacts' && <ContactsTab />}
                {tab === 'discover' && <DiscoverTab onToast={showToast} />}
                {tab === 'me' && <MeTab onOpen={openSub} />}
              </div>
            </div>
          </>
        )}
      </div>

      {!subPage && (
        <nav className="tab-bar">
          {TABS.map((t) => (
            <NavItem key={t.key} active={tab === t.key} label={t.label} icon={<TabIcon name={t.key} />} onClick={() => switchTab(t.key)} />
          ))}
        </nav>
      )}

      {toast && <div className="toast" role="status">{toast}</div>}
    </div>
  );
}
