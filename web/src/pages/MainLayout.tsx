import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import ChatsTab from './tabs/ChatsTab';
import ContactsTab from './tabs/ContactsTab';
import DiscoverTab from './tabs/DiscoverTab';
import MeTab from './tabs/MeTab';
import ProfilePage from './me/ProfilePage';
import QrcodePage from './me/QrcodePage';
import SettingsPage from './me/SettingsPage';
import AdminToolsPage from './me/AdminToolsPage';
import ChatWindowPage from './sub/ChatWindowPage';
import FriendRequestsPage from './sub/FriendRequestsPage';
import SearchUserPage from './sub/SearchUserPage';
import UserProfilePage from './sub/UserProfilePage';
import ImageViewerPage from './sub/ImageViewerPage';
import RoomsPage from './sub/RoomsPage';
import RoomDetailPage from './sub/RoomDetailPage';
import RoomInvitationsPage from './sub/RoomInvitationsPage';
import PrivacySettingsPage from './sub/PrivacySettingsPage';
import PrivacyNoticePage from './sub/PrivacyNoticePage';
import MomentsPage from './sub/MomentsPage';
import UserListPage from './sub/admin/UserListPage';
import UserDeletePage from './sub/admin/UserDeletePage';
import MutePage from './sub/admin/MutePage';
import SensitiveWordsPage from './sub/admin/SensitiveWordsPage';
import AuditLogPage from './sub/admin/AuditLogPage';
import RealtimeProvider, { useRealtime } from '../realtime';
import { useWideLayout } from '../useViewport';
import { PullToRefresh } from '../components/PullToRefresh';
import type { SubPageKey, SubPageStackItem, SubNav } from './SubPage';
import { SubNavContext } from './SubPage';

type TabKey = 'chats' | 'contacts' | 'discover' | 'me';

const TABS: { key: TabKey; label: string }[] = [
  { key: 'chats', label: '微信' },
  { key: 'contacts', label: '通讯录' },
  { key: 'discover', label: '发现' },
  { key: 'me', label: '我' },
];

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

function NavItem({ active, onClick, label, icon, badge }: { active: boolean; onClick: () => void; label: string; icon: ReactNode; badge?: number }) {
  return (
    <button type="button" className={`nav-item ${active ? 'active' : ''}`} onClick={onClick}>
      <span className="tab-icon">
        {icon}
        {badge != null && badge > 0 && (
          <span className="tab-badge" aria-label={`${badge} 条待处理`}>
            {badge > 99 ? '99+' : badge}
          </span>
        )}
      </span>
      <span>{label}</span>
    </button>
  );
}

function renderSub(key: SubPageKey, onBack: () => void): ReactNode {
  switch (key) {
    case 'profile':
      return <ProfilePage onBack={onBack} />;
    case 'qrcode':
      return <QrcodePage onBack={onBack} />;
    case 'settings':
      return <SettingsPage onBack={onBack} />;
    case 'admin-tools':
      return <AdminToolsPage onBack={onBack} />;
    case 'chat':
      return <ChatWindowPage />;
    case 'friend_requests':
      return <FriendRequestsPage />;
    case 'search_user':
      return <SearchUserPage />;
    case 'user_profile':
      return <UserProfilePage />;
    case 'rooms':
      return <RoomsPage />;
    case 'room_detail':
      return <RoomDetailPage />;
    case 'room_invitations':
      return <RoomInvitationsPage />;
    case 'image_viewer':
      return <ImageViewerPage />;
    case 'privacy_settings':
      return <PrivacySettingsPage />;
    case 'privacy_notice':
      return <PrivacyNoticePage />;
    case 'moments':
      return <MomentsPage />;
    case 'admin_users':
      return <UserListPage />;
    case 'admin_user_delete':
      return <UserDeletePage />;
    case 'admin_mute':
      return <MutePage />;
    case 'admin_terms':
      return <SensitiveWordsPage />;
    case 'admin_audit':
      return <AuditLogPage />;
    default:
      return null;
  }
}

function MainShell() {
  const rt = useRealtime();
  const [tab, setTab] = useState<TabKey>('chats');
  const [stack, setStack] = useState<SubPageStackItem[]>([]);
  const [toast] = useState('');
  const [menuOpen, setMenuOpen] = useState(false);
  // 通讯录页自己拉数据（好友 / 邀请），下拉刷新靠这个计数戳它重新拉一次。
  const [contactsTick, setContactsTick] = useState(0);

  function switchTab(key: TabKey) {
    setTab(key);
    setStack([]);
    setMenuOpen(false);
  }

  function pushSub(key: SubPageKey, params?: Record<string, string>) {
    setStack((s) => [...s, { key, params }]);
    setMenuOpen(false);
  }

  function popSub() {
    setStack((s) => s.slice(0, -1));
  }

  // 不用 Array.prototype.at 取末元素：它要 iOS 15.4 / Chrome 92 才有，
  // 老内核会直接抛 TypeError，整页白屏。
  const current = stack.length > 0 ? stack[stack.length - 1] : null;
  const nav: SubNav = { push: pushSub, pop: popSub, current };

  // v0.16.0：安卓物理返回键。把「弹掉一个二级页」暴露给原生容器；
  // 普通浏览器不读这个属性，零影响；旧 dist 下原生会兜底点击 .sub-back。
  useEffect(() => {
    const handler = () => {
      if (stack.length > 0) {
        setStack((s) => s.slice(0, -1));
        return true;
      }
      return false;
    };
    window.__dangerousBack = handler;
    return () => {
      if (window.__dangerousBack === handler) delete window.__dangerousBack;
    };
  }, [stack.length]);

  // v0.14.0：通知点击深链。两条路径都得接住：
  //   · 窗口已经开着  → Service Worker 用 postMessage 递 conv；
  //   · 冷启动（锁屏点通知）→ SW 用 ?push_conv=<json> 打开窗口。
  // 落点只做「跳到该会话」一件事：聊天页自己会拉历史，不需要 SW 参与。
  useEffect(() => {
    function openConv(raw: unknown) {
      if (!raw || typeof raw !== 'object') return;
      const conv = raw as { type?: string; peer_id?: number; room_id?: number; title?: string };
      const title = conv.title || '';
      if (conv.type === 'room' && conv.room_id) {
        setTab('chats');
        setStack([{ key: 'chat', params: { conversation_type: 'room', room_id: String(conv.room_id), title } }]);
      } else if (conv.type === 'direct' && conv.peer_id) {
        setTab('chats');
        setStack([{ key: 'chat', params: { conversation_type: 'direct', peer_id: String(conv.peer_id), title } }]);
      }
    }

    // 冷启动参数：消费后立刻从地址栏抹掉，免得刷新又跳一次。
    try {
      const q = new URLSearchParams(window.location.search).get('push_conv');
      if (q) {
        openConv(JSON.parse(q));
        window.history.replaceState(null, '', window.location.pathname);
      }
    } catch {
      /* 参数坏了就当没有：宁可停在会话列表，也不能白屏 */
    }

    if (!('serviceWorker' in navigator)) return;
    function onSwMessage(e: MessageEvent) {
      const data = e.data as { type?: string; conv?: unknown } | null;
      if (data && data.type === 'dangerous:open') openConv(data.conv);
    }
    navigator.serviceWorker.addEventListener('message', onSwMessage);
    return () => navigator.serviceWorker.removeEventListener('message', onSwMessage);
  }, []);

  // 「+」菜单：只保留真正不同的两件事。此前「发起群聊」和「建房」两个入口指向同一页面，
  // 用户点哪个都一样，是纯粹的重复项（2026-11-07 用户反馈「建房要改成聊天群」）。
  const plusMenu = [
    { label: '发起群聊', fn: () => pushSub('rooms') },
    { label: '添加朋友', fn: () => pushSub('search_user') },
  ];

  const shownToast = toast || rt.notice;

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
        <button type="button" className="top-icon" aria-label="新的朋友" onClick={() => pushSub('friend_requests')}>
          <AddFriendIcon />
        </button>
      );
    }
    return null;
  }

  const currentTabLabel = TABS.find((t) => t.key === tab)!.label;
  const wide = useWideLayout();

  // Tab 角标：微信=未读总数，通讯录=好友申请+群邀请，发现=群邀请。
  // 「我」不放角标——那里没有需要处理的待办。
  const badgeFor = (key: TabKey): number | undefined => {
    if (key === 'chats') return rt.unreadTotal;
    if (key === 'contacts') return rt.pendingFriendRequests + rt.pendingRoomInvites;
    if (key === 'discover') return rt.pendingRoomInvites;
    return undefined;
  };

  // 列表区（顶部导航栏 + 可滚动内容）。手机单栏时它就是整页；宽屏时它落在左侧 .pane-list。
  const listPane = (
    <>
      {tab !== 'me' && (
        <header className="topbar">
          <span className="title">{currentTabLabel}</span>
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
          <PullToRefresh
            onRefresh={
              tab === 'chats'
                ? () => rt.refreshConversations()
                : tab === 'contacts'
                  ? () => {
                      void rt.refreshPending();
                      setContactsTick((n) => n + 1);
                    }
                  : undefined
            }
          >
            {tab === 'chats' && <ChatsTab />}
            {tab === 'contacts' && <ContactsTab refreshTick={contactsTick} />}
            {tab === 'discover' && <DiscoverTab />}
            {tab === 'me' && <MeTab onOpen={pushSub} />}
          </PullToRefresh>
        </div>
      </div>
    </>
  );

  return (
    <SubNavContext.Provider value={nav}>
      <div className="app-shell">
        {(!current || wide) && (
          <aside className="side-nav">
            {TABS.map((t) => (
              <NavItem key={t.key} active={tab === t.key} label={t.label} icon={<TabIcon name={t.key} />} badge={badgeFor(t.key)} onClick={() => switchTab(t.key)} />
            ))}
          </aside>
        )}

        <div className="main">
          {wide ? (
            <>
              <div className="pane-list">{listPane}</div>
              <div className="pane-detail">
                {current ? renderSub(current.key, popSub) : <div className="pane-empty">选择一个会话开始聊天</div>}
              </div>
            </>
          ) : current ? (
            renderSub(current.key, popSub)
          ) : (
            listPane
          )}
        </div>

        {!current && !wide && (
          <nav className="tab-bar">
            {TABS.map((t) => (
              <NavItem key={t.key} active={tab === t.key} label={t.label} icon={<TabIcon name={t.key} />} badge={badgeFor(t.key)} onClick={() => switchTab(t.key)} />
            ))}
          </nav>
        )}

        {shownToast && <div className="toast" role="status">{shownToast}</div>}
      </div>
    </SubNavContext.Provider>
  );
}

export default function MainLayout() {
  return (
    <RealtimeProvider>
      <MainShell />
    </RealtimeProvider>
  );
}
