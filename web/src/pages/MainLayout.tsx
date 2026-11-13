import { lazy, Suspense, useEffect, useState } from 'react';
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
import UpdatePage from './sub/UpdatePage';
import MomentsPage from './sub/MomentsPage';
import UserListPage from './sub/admin/UserListPage';
import UserDeletePage from './sub/admin/UserDeletePage';
import MutePage from './sub/admin/MutePage';
import SensitiveWordsPage from './sub/admin/SensitiveWordsPage';
import AuditLogPage from './sub/admin/AuditLogPage';
import BotListPage from './sub/admin/BotListPage';
import BotEditPage from './sub/admin/BotEditPage';
import SiteFilingPage from './sub/admin/SiteFilingPage';
import FederationNodesPage from './sub/admin/FederationNodesPage';
import RealtimeProvider, { useRealtime } from '../realtime';
import { CallProvider } from '../av/CallProvider';
import { CallOverlay } from '../av/CallOverlay';
import { useWideLayout } from '../useViewport';
import { PullToRefresh } from '../components/PullToRefresh';
import { UpdateBanner } from '../components/UpdateBanner';
import { ClientUpdatePrompt } from '../components/ClientUpdatePrompt';
import { applyUnreadBadge } from '../badge';
import { checkVersion, shouldAutoCheck } from '../version';
import type { VersionSnapshot } from '../version';
import type { SubPageKey, SubPageStackItem, SubNav } from './SubPage';
import { SubNavContext } from './SubPage';

// v0.33.0：公众号三页懒加载 —— 编辑器带渲染器与上传逻辑，没必要塞进首屏包。
const ArticlesPage = lazy(() => import('./sub/ArticlesPage'));
const ArticlePage = lazy(() => import('./sub/ArticlePage'));
const ArticleEditPage = lazy(() => import('./sub/ArticleEditPage'));


type TabKey = 'chats' | 'contacts' | 'discover' | 'me';

const TABS: { key: TabKey; label: string }[] = [
  { key: 'chats', label: '微信' },
  { key: 'contacts', label: '通讯录' },
  { key: 'discover', label: '发现' },
  { key: 'me', label: '我' },
];

// v0.17.0：对照微信 iOS —— 未选中是统一 1.7 笔画的线性灰图标，
// 选中是实心绿图标（微信的强视觉锚点）。四个 Tab 用同一套语言，
// 不再有此前「实心气泡 / 实心书 / 线性圆 / 实心人」的混搭。
function TabIcon({ name, active }: { name: TabKey; active: boolean }) {
  const line = {
    width: 26,
    height: 26,
    viewBox: '0 0 24 24',
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: 1.7,
    strokeLinecap: 'round' as const,
    strokeLinejoin: 'round' as const,
    'aria-hidden': true as const,
  };
  const solid = {
    width: 26,
    height: 26,
    viewBox: '0 0 24 24',
    fill: 'currentColor',
    'aria-hidden': true as const,
  };
  switch (name) {
    case 'chats':
      return active ? (
        <svg {...solid}>
          <path d="M12 2C6.5 2 2 6.1 2 11.2c0 2.7 1.3 5.1 3.4 6.8l-.5 2c-.2.8.7 1.4 1.4 1l2.3-1.2c1 .3 2 .4 3.1.4 5.5 0 10-4.1 10-9.2S17.5 2 12 2z" />
          <circle cx="8.3" cy="11" r="1.15" style={{ fill: 'var(--nav-bg)' }} />
          <circle cx="12" cy="11" r="1.15" style={{ fill: 'var(--nav-bg)' }} />
          <circle cx="15.7" cy="11" r="1.15" style={{ fill: 'var(--nav-bg)' }} />
        </svg>
      ) : (
        <svg {...line}>
          <path d="M12 3C6.9 3 2.8 6.6 2.8 11.1c0 2.4 1.2 4.6 3.1 6.1l-.5 2.1c-.1.6.5 1 .9.7l2.4-1.4c1 .3 2.1.4 3.3.4 5.1 0 9.2-3.6 9.2-8s-4.1-8-9.2-8z" />
          <circle cx="8.3" cy="11" r=".9" fill="currentColor" stroke="none" />
          <circle cx="12" cy="11" r=".9" fill="currentColor" stroke="none" />
          <circle cx="15.7" cy="11" r=".9" fill="currentColor" stroke="none" />
        </svg>
      );
    case 'contacts':
      return active ? (
        <svg {...solid}>
          <circle cx="11" cy="8" r="4" />
          <path d="M3.4 20.5c0-4.1 3.4-6.5 7.6-6.5s7.6 2.4 7.6 6.5H3.4z" />
          <path d="M19 6.4h4.2M21.1 4.3v4.2" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" />
        </svg>
      ) : (
        <svg {...line}>
          <circle cx="11" cy="8" r="3.6" />
          <path d="M4 20c0-3.9 3.1-6.1 7-6.1s7 2.2 7 6.1" />
          <path d="M19.2 6.4h3.8M21.1 4.5v3.8" />
        </svg>
      );
    case 'discover':
      return active ? (
        <svg {...solid}>
          <path d="M12 1.8a10.2 10.2 0 1 0 0 20.4 10.2 10.2 0 0 0 0-20.4zm4 6.2l-2.1 5.9-5.9 2.1 2.1-5.9 5.9-2.1z" fill="currentColor" />
          <path d="M15.5 8.5l-1.9 5.1-5.1 1.9 1.9-5.1 5.1-1.9z" style={{ fill: 'var(--nav-bg)' }} />
        </svg>
      ) : (
        <svg {...line}>
          <circle cx="12" cy="12" r="9" />
          <path d="M15.6 8.4l-1.8 4.9-4.9 1.8 1.8-4.9 4.9-1.8z" />
        </svg>
      );
    case 'me':
      return active ? (
        <svg {...solid}>
          <circle cx="12" cy="7.8" r="4.3" />
          <path d="M3.9 20.8c0-4.5 3.6-7 8.1-7s8.1 2.5 8.1 7H3.9z" />
        </svg>
      ) : (
        <svg {...line}>
          <circle cx="12" cy="8" r="4" />
          <path d="M4.5 20.5c0-4.2 3.4-6.6 7.5-6.6s7.5 2.4 7.5 6.6" />
        </svg>
      );
  }
}

function PlusIcon() {
  return (
    <svg width="23" height="23" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" aria-hidden="true">
      <circle cx="12" cy="12" r="9.2" />
      <path d="M12 7.8v8.4M7.8 12h8.4" />
    </svg>
  );
}

function SearchIcon() {
  return (
    <svg width="23" height="23" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" aria-hidden="true">
      <circle cx="10.8" cy="10.8" r="6.6" />
      <path d="M15.7 15.7L21 21" />
    </svg>
  );
}

function NavItem({ active, onClick, label, icon, badge }: { active: boolean; onClick: () => void; label: string; icon: ReactNode; badge?: number }) {
  return (
    <button type="button" className={`nav-item ${active ? 'active' : ''}`} onClick={onClick} aria-current={active ? 'page' : undefined}>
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

function renderSub(current: SubPageStackItem, onBack: () => void): ReactNode {
  // 🔴 桌面端「点了 A 又点 B，界面还是 A」的根因就在这里（v0.35.5 修）。
  //
  // `push('chat', B)` 之后栈顶仍然是 `chat`，renderSub 返回的仍是同一种元素
  // `<ChatWindowPage />`。React 的调和只看「类型 + 位置」，类型没变就不重建
  // 实例 —— 于是 `openChat` 那支 `useEffect(..., [])` 再也不跑一次，
  // 组件里的 `key` 还是 A，`messagesFor(A)` 自然还是 A 的消息。
  //
  // 修法不是给那个 effect 加依赖：那个效应里还牵着 scroll 锚点、草稿、
  // 待发照片等一堆 per-会话状态，靠"就地切"很容易漏掉某处没重置。
  // 让**换会话 = 换实例**最省心：旧实例的 cleanup 会 `setActiveKey(null)`，
  // 新实例挂载时重新 openChat，所有状态天然归零。
  //
  // key 取 conversation_key（列表页一定会带），退化时用类型 + 对方的 id。
  const chatKeyOf = (p?: Record<string, string>): string => {
    if (!p) return 'chat';
    if (p.conversation_key) return 'chat:' + p.conversation_key;
    return 'chat:' + (p.conversation_type ?? 'direct') + ':' + (p.peer_id ?? p.room_id ?? '');
  };

  switch (current.key) {
    case 'profile':
      return <ProfilePage onBack={onBack} />;
    case 'qrcode':
      return <QrcodePage onBack={onBack} />;
    case 'settings':
      return <SettingsPage onBack={onBack} />;
    case 'admin-tools':
      return <AdminToolsPage onBack={onBack} />;
    case 'chat':
      return <ChatWindowPage key={chatKeyOf(current.params)} />;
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
    case 'update':
      return <UpdatePage />;
    case 'moments':
      return <MomentsPage />;
    case 'articles':
      return (
        <Suspense fallback={<div className="art-empty">正在加载…</div>}>
          <ArticlesPage />
        </Suspense>
      );
    case 'article':
      return (
        <Suspense fallback={<div className="art-empty">正在加载…</div>}>
          <ArticlePage />
        </Suspense>
      );
    case 'article_edit':
      return (
        <Suspense fallback={<div className="art-empty">正在加载…</div>}>
          <ArticleEditPage />
        </Suspense>
      );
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
    case 'admin_bots':
      return <BotListPage />;
    case 'admin_bot_edit':
      // 编辑页参数（bot_id）由 SubNavContext 的 current.params 传入，
      // 与 ChatWindowPage 一致，renderSub 无需改签名。
      return <BotEditPage />;
    case 'admin_site':
      return <SiteFilingPage />;
    case 'admin_federation':
      return <FederationNodesPage />;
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
    setStack((s) => {
      // 聊天窗口之间是**平级切换**，不是逐级深入：桌面端左边列表一直可见，
      // 点完 A 再点 B 属于「换一个看」，不该在栈里叠出两层 chat ——
      // 否则返回键会先退回上一个人的聊天，越点越深。
      // 替换栈顶之后，返回键仍然回到列表（配合 renderSub 里的 key，
      // 换会话会重建实例，见那里的注释）。
      if (key === 'chat' && s.length > 0 && s[s.length - 1].key === 'chat') {
        return [...s.slice(0, -1), { key, params }];
      }
      return [...s, { key, params }];
    });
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

  // v0.43.0：未读数同步到「标题前缀 / favicon 红点 / 系统角标」。
  // `rt.unreadTotal` 是每次渲染 reduce 出来的新数字，值没变时 applyUnreadBadge
  // 内部会直接 return（见 badge.ts 的去重），所以这里不需要自己做比对。
  // 这个效应是纯增强：badge.ts 三条分支各自 try/catch，失败不会影响任何现有功能。
  useEffect(() => {
    applyUnreadBadge(rt.unreadTotal);
  }, [rt.unreadTotal]);

  // v0.43.0：版本自动检查（「我 → 检查更新」页负责手动检查）。
  //   · 启动时检查一次；之后每次回到前台（visibilitychange）再检查；
  //   · 两者都受 1 小时节流（version.ts 的 shouldAutoCheck），
  //     唯一例外是「刚点过立即更新并重载」——那时必须再核对一次。
  //   · 失败完全静默：断网、超时、服务端没起，都不弹错、不影响登录与收发。
  const [versionSnapshot, setVersionSnapshot] = useState<VersionSnapshot | null>(null);
  useEffect(() => {
    let cancelled = false;

    function check() {
      if (cancelled || !shouldAutoCheck()) return;
      checkVersion()
        .then((snap) => {
          if (!cancelled) setVersionSnapshot(snap);
        })
        .catch(() => {
          /* 静默：拿不到版本号就当没有新版本，绝不打扰用户 */
        });
    }

    function onVisibilityChange() {
      if (document.visibilityState === 'visible') check();
    }

    check();
    document.addEventListener('visibilitychange', onVisibilityChange);
    return () => {
      cancelled = true;
      document.removeEventListener('visibilitychange', onVisibilityChange);
    };
  }, []);

  const shownToast = toast || rt.notice;

  // v0.17.0：四个 Tab 顶栏统一「居中标题 + 搜索 + 加号」双图标（对照微信 iOS）。
  // 搜索复用真实存在的 search_user 页，加号下拉里的每一项都对应真实页面，不摆死按钮。
  const plusMenu = [
    { label: '发起群聊', fn: () => pushSub('rooms') },
    { label: '添加朋友', fn: () => pushSub('search_user') },
    { label: '新的朋友', fn: () => pushSub('friend_requests') },
  ];

  function topActions() {
    return (
      <>
        <button type="button" className="top-icon" aria-label="搜索" onClick={() => pushSub('search_user')}>
          <SearchIcon />
        </button>
        <button type="button" className="top-icon" aria-label="更多" aria-expanded={menuOpen} onClick={() => setMenuOpen((v) => !v)}>
          <PlusIcon />
        </button>
      </>
    );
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
  // v0.17.0：四个 Tab 统一顶栏（此前「我」页没有，切 Tab 时顶栏会跳一下）；
  // 标题居中、右侧搜索 + 加号双图标。
  // 下拉菜单仍留在 .topbar 内：它本来就不在 .ptr-body 里（不受 will-change 影响），
  // 若 portal 到 body，宽屏下 right:8px 会跑到整屏最右、脱离 320px 列表栏。
  const listPane = (
    <>
      <header className="topbar">
        <span className="title">{currentTabLabel}</span>
        <div className="top-actions">{topActions()}</div>
        {menuOpen && (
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
            {tab === 'me' && <MeTab onOpen={pushSub} updateAvailable={versionSnapshot !== null && versionSnapshot.newer} />}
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
              <NavItem key={t.key} active={tab === t.key} label={t.label} icon={<TabIcon name={t.key} active={tab === t.key} />} badge={badgeFor(t.key)} onClick={() => switchTab(t.key)} />
            ))}
          </aside>
        )}

        <div className="main">
          {wide ? (
            <>
              <div className="pane-list">{listPane}</div>
              <div className="pane-detail">
                {current ? renderSub(current, popSub) : <div className="pane-empty">选择一个会话开始聊天</div>}
              </div>
            </>
          ) : current ? (
            renderSub(current, popSub)
          ) : (
            listPane
          )}
        </div>

        {!current && !wide && (
          <nav className="tab-bar">
            {TABS.map((t) => (
              <NavItem key={t.key} active={tab === t.key} label={t.label} icon={<TabIcon name={t.key} active={tab === t.key} />} badge={badgeFor(t.key)} onClick={() => switchTab(t.key)} />
            ))}
          </nav>
        )}

        {shownToast && <div className="toast" role="status">{shownToast}</div>}

        {/* v0.44.0：全局更新横幅。自己 portal 到 body（.ptr-body 的 will-change
            会为 fixed 后代建包含块），且只在本机确实落后于服务端时才渲染。
            点击走与「检查更新 → 立即更新」同一份实现；关闭后本次会话不再出现。
            它不自动跳转、不自动 reload、不抢焦点、不改变布局高度。 */}
        <UpdateBanner snapshot={versionSnapshot} />

        {/* v0.46.0：客户端「发现新版本」的启动提示（与上面的横幅**不是**一件事）。
            横幅说的是「网页有新版本」（重载页面），这里说的是「安卓客户端有新版本」
            （下载安装 APK）；触发条件、文案、按钮全不同，别合并。
            它自己 portal 到 body（复用 ConfirmDialog），并且在浏览器 / 老壳里
            整个不渲染 —— 判据在 app-update.ts 的 shouldPromptClientUpdate()。 */}
        <ClientUpdatePrompt />
      </div>
    </SubNavContext.Provider>
  );
}

export default function MainLayout() {
  return (
    <RealtimeProvider>
      {/* CallProvider 在 RealtimeProvider **里面**：它从 realtime 的
          subscribeFrames 分流 call.* 帧，反过来（realtime 依赖 av）会成环。 */}
      <CallProvider>
        <MainShell />
        {/* 通话界面与外壳**同级**，不放进 MainShell 内部：它自己 portal 到 body，
            放在这里等于「无论当前在哪个 Tab / 二级页，来电都盖在最上层」，
            也不需要每个页面各自记得挂一次。idle 时它不渲染任何节点。 */}
        <CallOverlay />
      </CallProvider>
    </RealtimeProvider>
  );
}
