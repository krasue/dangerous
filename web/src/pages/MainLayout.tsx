import { useState } from 'react';
import ChatsTab from './tabs/ChatsTab';
import ContactsTab from './tabs/ContactsTab';
import DiscoverTab from './tabs/DiscoverTab';
import MeTab from './tabs/MeTab';

type TabKey = 'chats' | 'contacts' | 'discover' | 'me';

const TABS: { key: TabKey; label: string }[] = [
  { key: 'chats', label: '微信' },
  { key: 'contacts', label: '通讯录' },
  { key: 'discover', label: '发现' },
  { key: 'me', label: '我' },
];

function Icon({ name }: { name: TabKey }) {
  const common = { fill: 'none', stroke: 'currentColor', strokeWidth: 1.8, strokeLinecap: 'round' as const, strokeLinejoin: 'round' as const };
  switch (name) {
    case 'chats':
      return (
        <svg width="24" height="24" viewBox="0 0 24 24" aria-hidden="true">
          <path {...common} d="M4 6a2 2 0 0 1 2-2h12a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H8l-4 4V6z" />
        </svg>
      );
    case 'contacts':
      return (
        <svg width="24" height="24" viewBox="0 0 24 24" aria-hidden="true">
          <circle {...common} cx="12" cy="8" r="3.5" />
          <path {...common} d="M5 20c0-3.3 3.1-5.5 7-5.5s7 2.2 7 5.5" />
        </svg>
      );
    case 'discover':
      return (
        <svg width="24" height="24" viewBox="0 0 24 24" aria-hidden="true">
          <circle {...common} cx="11" cy="11" r="6" />
          <path {...common} d="M20 20l-4.5-4.5" />
        </svg>
      );
    case 'me':
      return (
        <svg width="24" height="24" viewBox="0 0 24 24" aria-hidden="true">
          <circle {...common} cx="12" cy="8" r="4" />
          <path {...common} d="M4 21c0-4 3.6-6.5 8-6.5s8 2.5 8 6.5" />
        </svg>
      );
  }
}

function NavItem({ active, onClick, tab }: { active: boolean; onClick: () => void; tab: { key: TabKey; label: string } }) {
  return (
    <button type="button" className={`nav-item ${active ? 'active' : ''}`} onClick={onClick}>
      <Icon name={tab.key} />
      <span className="marker" aria-hidden="true" />
      <span>{tab.label}</span>
    </button>
  );
}

export default function MainLayout() {
  const [tab, setTab] = useState<TabKey>('chats');
  const current = TABS.find((t) => t.key === tab)!;

  return (
    <div className="app-shell">
      <aside className="side-nav">
        {TABS.map((t) => (
          <NavItem key={t.key} tab={t} active={tab === t.key} onClick={() => setTab(t.key)} />
        ))}
      </aside>

      <div className="main">
        <header className="topbar">
          <span className="title">{current.label}</span>
        </header>
        <div className="content">
          <div className="content-inner">
            {tab === 'chats' && <ChatsTab />}
            {tab === 'contacts' && <ContactsTab />}
            {tab === 'discover' && <DiscoverTab />}
            {tab === 'me' && <MeTab />}
          </div>
        </div>
      </div>

      <nav className="tab-bar">
        {TABS.map((t) => (
          <NavItem key={t.key} tab={t} active={tab === t.key} onClick={() => setTab(t.key)} />
        ))}
      </nav>
    </div>
  );
}
