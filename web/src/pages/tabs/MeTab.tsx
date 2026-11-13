// 「我」页：对齐微信 iOS 的视觉结构 —— 白底资料头（大头像 + 名字 + 微信号 + 二维码图标），
// 下面 3 组白色分组菜单（组间灰色间隔 + 彩色扁平圆角图标块）。
// 原则：页面上每一个可点项都有真实后端接口或真实本地行为，不摆设、不放「即将上线」占位。
import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import { Avatar } from '../../components/Avatar';
import { ApkDownloadPanel } from '../../components/ApkDownloadPanel';
import { useAuth } from '../../auth';
import { statusLabel } from '../../types';
import { APP_VERSION } from '../../version';
import {
  INSTALL_ENTRY_NOTE,
  INSTALL_ENTRY_TITLE,
  INSTALL_ENTRY_VALUE,
  INSTALL_PERMISSION_NOTE,
  INSTALL_TIPS,
  detectPlatform,
  installEntryState,
  pageOrigin,
  pageProtocol,
  readClientInfo,
  resolveDownloadPlan,
} from '../../install';
import type { DownloadContext, InstallEntryState, NativeClientInfo } from '../../install';
import {
  clientVersionCodeOf,
  isClientUpdateAvailable,
  loadLatestRelease,
  openDownloadUrl,
} from '../../app-update';
import type { LatestRelease } from '../../app-update';
import { enablePush, readPushNoticeFacts } from '../../push';
import {
  PUSH_NOTICE_DENIED_LABEL,
  PUSH_NOTICE_DENIED_VALUE,
  PUSH_NOTICE_DONE,
  PUSH_NOTICE_HINT,
  PUSH_NOTICE_LABEL,
  PUSH_NOTICE_VALUE,
  pushDeniedFixHint,
  pushNoticeState,
} from '../../push-entry';
import type { PushNoticeFacts } from '../../push-entry';
import type { SubPageKey } from '../SubPage';

interface MeTabProps {
  onOpen: (page: SubPageKey) => void;
  /**
   * 最近一次自动检查发现「服务端版本 ≠ 本机构建版本」（v0.43.0）。
   * 只在「检查更新」那一行右侧换一个小红字，不弹窗、不挡任何操作。
   */
  updateAvailable?: boolean;
}

type Tone = 'green' | 'blue' | 'gray' | 'purple' | 'orange';

function MenuIcon({ tone, children }: { tone: Tone; children: ReactNode }) {
  return <span className="me-icon" data-tone={tone} aria-hidden="true">{children}</span>;
}

function QrIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <rect x="3" y="3" width="7" height="7" rx="1" />
      <rect x="14" y="3" width="7" height="7" rx="1" />
      <rect x="3" y="14" width="7" height="7" rx="1" />
      <path d="M14 14h3v3h-3zM20 14v3M14 20h3M20 20h1" />
    </svg>
  );
}

function QrMiniIcon() {
  return (
    <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round">
      <rect x="3" y="3" width="7" height="7" rx="1" />
      <rect x="14" y="3" width="7" height="7" rx="1" />
      <rect x="3" y="14" width="7" height="7" rx="1" />
      <path d="M14 14h3v3h-3zM20 14v3M14 20h3M20 20h1" />
    </svg>
  );
}

function ProfileIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <circle cx="12" cy="8" r="3.6" />
      <path d="M4.5 20c0-3.9 3.4-6.2 7.5-6.2s7.5 2.3 7.5 6.2" />
    </svg>
  );
}

function StatusIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <circle cx="12" cy="12" r="9" />
      <path d="M8 12.3l2.6 2.6L16.5 9" />
    </svg>
  );
}

function SettingsIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <circle cx="12" cy="12" r="3" />
      <path d="M19.4 15a1.6 1.6 0 0 0 .3 1.8l.1.1-2.1 3.6-.1-.1a1.6 1.6 0 0 0-1.8-.3 1.6 1.6 0 0 0-1 1.5v.2h-4.2v-.2a1.6 1.6 0 0 0-1-1.5 1.6 1.6 0 0 0-1.8.3l-.1.1-2.1-3.6.1-.1a1.6 1.6 0 0 0 .3-1.8 1.6 1.6 0 0 0-1.5-1H3.3v-4.2h.2a1.6 1.6 0 0 0 1.5-1 1.6 1.6 0 0 0-.3-1.8l-.1-.1L6.7 4.3l.1.1a1.6 1.6 0 0 0 1.8.3 1.6 1.6 0 0 0 1-1.5v-.2h4.2v.2a1.6 1.6 0 0 0 1 1.5 1.6 1.6 0 0 0 1.8-.3l.1-.1 2.1 3.6-.1.1a1.6 1.6 0 0 0-.3 1.8 1.6 1.6 0 0 0 1.5 1h.2v4.2h-.2a1.6 1.6 0 0 0-1.5 1z" />
    </svg>
  );
}

function AdminIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <path d="M12 3l7.5 3v5.4c0 4.5-3.1 8.2-7.5 9.6-4.4-1.4-7.5-5.1-7.5-9.6V6L12 3z" />
      <path d="M9 12l2.2 2.2L15.5 10" />
    </svg>
  );
}

/** 检查更新用的顺时针箭头（环形 + 箭头，与系统「刷新 / 更新」语义一致）。 */
function RefreshIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <path d="M20 12a8 8 0 1 1-2.7-6" />
      <path d="M20 4v4.4h-4.4" />
    </svg>
  );
}

/**
 * 「安装应用程序」用的图标：向下箭头落进托盘 = 「装到本机」。
 * 与 RefreshIcon 同一套语言（24 视框、1.9 笔画、圆头圆角），不另立风格。
 */
function InstallIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <path d="M12 3.4v9.8" />
      <path d="M8.2 9.6L12 13.4l3.8-3.8" />
      <path d="M4.6 16.4v2.4a1.8 1.8 0 0 0 1.8 1.8h11.2a1.8 1.8 0 0 0 1.8-1.8v-2.4" />
    </svg>
  );
}

/**
 * 「开启通知」用的铃铛：与 RefreshIcon / InstallIcon 同一套语言
 * （24 视框、1.9 笔画、圆头圆角），不另立风格。
 */
function BellIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round">
      <path d="M12 3.4a5.6 5.6 0 0 1 5.6 5.6c0 3.1.7 4.6 1.5 5.6H4.9c.8-1 1.5-2.5 1.5-5.6A5.6 5.6 0 0 1 12 3.4z" />
      <path d="M9.8 17.8a2.2 2.2 0 0 0 4.4 0" />
    </svg>
  );
}

// 安装步骤文案在 install.ts 里（INSTALL_TIPS / INSTALL_ENTRY_*）—— 设置页就地展开的
// 步骤用的是同一份，不允许在这里再写一份（两份必然漂移，用户在两个页面看到两套说法）。

export default function MeTab({ onOpen, updateAvailable = false }: MeTabProps) {
  const { account } = useAuth();

  // ── 安装应用程序（v0.46.0）──────────────────────────────────
  // entry 是「当前该显示哪种入口」，判据全在 install.ts 的 installEntryState()：
  //   newShell       在原生壳里且能应用内更新 → **不渲染本行**（它就是个 App），
  //                  「检查更新」那行改为显示客户端版本
  //   oldShell       在原生壳里但壳太老（0.20.4）→「更新到新版本 / 去下载」
  //   androidBrowser 手机浏览器 + 安卓 →「安装应用程序 / 下载」，点了下 APK
  //   ios            iPhone / iPad →「安装应用程序 / 查看」，展开「暂不支持安卓安装包」
  //   wechat         微信内置浏览器 →「安装应用程序 / 查看」，展开「在浏览器打开」
  //   desktop        桌面浏览器 →「安装应用程序（安卓）/ 下载」
  //
  // v0.46.0 之前这里是 PWA 语义（beforeinstallprompt / 浏览器菜单安装）的五态，
  // 那套连同事件监听一起删了 —— 用户要的是「下载安装安卓客户端」，不是网页快捷方式。
  const [entry, setEntry] = useState<InstallEntryState>(() => installEntryState());
  const [client, setClient] = useState<NativeClientInfo | null>(() => readClientInfo());
  const [release, setRelease] = useState<LatestRelease | null>(null);
  // 展开的步骤说明（只有 ios / wechat 有「查看 → 展开」这一步）。
  const [tipOpen, setTipOpen] = useState(false);
  // 兜底面板的地址：null = 不显示；'' = 取不到地址（面板里给「重新获取」）。
  const [panelUrl, setPanelUrl] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [retrying, setRetrying] = useState(false);

  useEffect(() => {
    const state = installEntryState();
    setEntry(state);
    const info = readClientInfo();
    setClient(info);

    // 只有新壳才需要知道「客户端有没有新版本」——入口行右侧那颗红字（PRD P1-1：
    // 用户点过「稍后」之后，红字仍在，随时可以手动进）。
    if (state !== 'newShell' || info === null) return;

    let alive = true;
    void loadLatestRelease().then((rel) => {
      if (alive) setRelease(rel);
    });
    return () => {
      alive = false;
    };
  }, []);

  const showInstallRow = entry !== 'newShell';
  const clientNewer = isClientUpdateAvailable(release, clientVersionCodeOf(client));

  /** 入口行右侧的值。动作进行中与展开态各有一个真实状态，不用「加载中」糊过去。 */
  function entryValue(): string {
    if (busy) return '准备中…';
    if ((entry === 'ios' || entry === 'wechat') && tipOpen) return '收起';
    return INSTALL_ENTRY_VALUE[entry];
  }

  /**
   * 入口行下面那行说明。
   *   · ios / wechat：点了才展开（右侧值是「查看」），所以说明跟着 tipOpen 走；
   *   · 安卓浏览器 / 老壳：点击就是动作（直接把用户送去下载），说明必须常驻 ——
   *     否则用户点下去只看到浏览器跳走，不知道刚发生了什么；
   *   · 桌面：常驻（电脑上要自己把包装到手机，这件事不写清楚会被当成「下载失败」）。
   */
  function entryNote(): string {
    if (!showInstallRow) return '';
    const base = INSTALL_ENTRY_NOTE[entry];
    if (entry === 'ios' || entry === 'wechat') {
      if (!tipOpen) return '';
      return base + ' ' + INSTALL_TIPS[entry];
    }
    if (entry === 'androidBrowser' || entry === 'oldShell') {
      return base + ' ' + INSTALL_PERMISSION_NOTE;
    }
    return base;
  }

  /**
   * 按「下载地址」把用户送到能下载的地方。
   *
   * 🔴 三种结果都要有出路（install.ts 的 resolveDownloadPlan）：
   *   direct  → 直接跳（异源链接，老壳会交给系统浏览器）
   *   copy    → 同源地址在老壳里会「点了没反应」，改为展开可复制地址面板
   *   missing → 清单取不到，展开面板给「重新获取」
   */
  async function goDownload(force: boolean): Promise<void> {
    const rel = await loadLatestRelease(force);
    // 判据要按「谁在点」分开（install.ts 的 DownloadContext）：
    //   · 老壳：同源链接会被它留在 WebView 里并静默失败 → 必须转「可复制地址」；
    //   · 真浏览器：同源异源都能下，直接跳 —— 复制面板在那类人身上是纯损失。
    // newShell 走不到这里（它不渲染安装行，下载走原生）。
    const context: DownloadContext = entry === 'oldShell' ? 'oldShell' : 'browser';
    const plan = resolveDownloadPlan(rel !== null ? rel.url : '', pageOrigin(), context, pageProtocol());
    if (plan.kind === 'direct') {
      if (openDownloadUrl(plan.url)) return;
      // 极老内核上 click() 都可能抛：退化成可复制地址，绝不留下一个没反应的按钮。
      setPanelUrl(plan.url);
      return;
    }
    setPanelUrl(plan.url);
  }

  /**
   * 点入口行。四种分支：
   *   newShell  不渲染本行（这里只是防御）
   *   ios/wechat  展开或收起文字步骤（不跳转、不弹窗）
   *   oldShell/androidBrowser/desktop  取地址 → 下载 or 可复制面板
   */
  async function handleInstall() {
    if (!showInstallRow) return;
    if (entry === 'ios' || entry === 'wechat') {
      setTipOpen((cur) => !cur);
      return;
    }
    if (busy) return;
    setBusy(true);
    setPanelUrl(null);
    try {
      await goDownload(false);
    } finally {
      setBusy(false);
    }
  }

  /** 兜底面板里的「重新获取下载地址」（面板自己触发，MeTab 里没有第二个 onClick）。 */
  async function handlePanelRetry() {
    if (retrying) return;
    setRetrying(true);
    try {
      await goDownload(true);
    } finally {
      setRetrying(false);
    }
  }

  // ── 开启通知的入口提醒（v0.44.0）──────────────────────────
  // 生产库里订阅数是 0：推送功能做好了但没人开。这条提醒的目的就一个 ——
  // 让人知道有这么个开关。所以它必须**不打扰**：
  //
  //   · facts 为 null（还没读完）→ 什么都不显示。宁可晚半秒出现，也不先闪一下再消失。
  //   · 判据全在 push-entry.ts 的 pushNoticeState() 里（纯函数，五态各有向量），
  //     本组件只负责「读事实 → 算状态 → 排版」。
  //   · 🔴 权限申请只发生在 handleEnablePush 里，也就是用户点那一下的时候。
  //     绝不能放进 useEffect：没有用户手势的 requestPermission 会被 Chrome
  //     静默降级，甚至把域名拉进黑名单，那是**永久性**的伤害。
  const [noticeFacts, setNoticeFacts] = useState<PushNoticeFacts | null>(null);
  const [noticeBusy, setNoticeBusy] = useState(false);
  const [noticeHint, setNoticeHint] = useState('');
  const notice = noticeFacts ? pushNoticeState(noticeFacts) : 'hidden';

  useEffect(() => {
    let alive = true;
    void (async () => {
      const facts = await readPushNoticeFacts();
      if (alive) setNoticeFacts(facts);
    })();
    return () => {
      alive = false;
    };
  }, []);

  /**
   * 点「开启通知」。这是**唯一**会申请权限的路径。
   *
   * 复用 push.ts 的 enablePush()：注册 SW、申请权限、subscribe、上报服务端都在里面，
   * 它抛出的错误文案本身就是给人看的（「通知权限被拒绝，请在浏览器设置里允许本站通知」），
   * 直接显示，不改写、不美化 —— 失败要如实说。
   */
  async function handleEnablePush() {
    if (noticeBusy) return;
    setNoticeBusy(true);
    setNoticeHint('');
    try {
      await enablePush();
      // 成功之后重算一次：本机已有订阅 → pushNoticeState 第 4 格 → hidden，
      // 提醒**立刻消失**（产品要求），只留一句一次性回执。
      setNoticeFacts(await readPushNoticeFacts());
      setNoticeHint(PUSH_NOTICE_DONE);
    } catch (e) {
      // 失败如实说：把 enablePush 抛出的原话贴出来。同时重算一次状态 ——
      // 用户刚在系统弹框里点了「拒绝」，permission 会翻成 denied，
      // 那一行会从「可点」变成静态说明（不给点了没用的按钮）。
      setNoticeHint(e instanceof Error ? e.message : '开启失败，请稍后再试');
      setNoticeFacts(await readPushNoticeFacts());
    } finally {
      setNoticeBusy(false);
    }
  }

  if (!account) return null; // RequireAuth 保证非空。

  const displayName = account.nickname || account.username;
  const hasTools = account.is_admin || account.role === 'approver';

  // 提醒下方那一行小字：**优先**显示本次操作的结果或错误（失败如实说），
  // 没有操作过时按状态给说明 —— 可点就讲清楚「点了会发生什么」，被拒就讲怎么改。
  const noticeTip = (() => {
    if (noticeHint !== '') return noticeHint;
    if (notice === 'denied') return pushDeniedFixHint(detectPlatform());
    if (notice === 'enable') return PUSH_NOTICE_HINT;
    return '';
  })();

  // 「检查更新」行右侧：新壳显示**客户端**版本（PRD §8），浏览器显示网页版本；
  // 有新版时换红字「有新版本」——客户端新版与网页新版都算，这一行是唯一入口。
  const updateRowValue = client !== null ? 'App ' + client.versionName : APP_VERSION;
  const hasNewVersion = clientNewer || updateAvailable;

  return (
    <>
      {/* 整行可点进个人信息；二维码小图标是行内独立的第二个真实入口。 */}
      <div className="me-head">
        <button type="button" className="me-head-hit" onClick={() => onOpen('profile')} aria-label="查看个人信息" />
        <div className="me-head-content">
          <Avatar objectKey={account.avatar_object} name={displayName} size={64} className="me-avatar" />
          <span className="me-head-info">
            <span className="me-name">{displayName}</span>
            <span className="me-uname">微信号：{account.username}</span>
          </span>
          <button type="button" className="me-qr-btn" onClick={() => onOpen('qrcode')} aria-label="我的二维码" title="我的二维码">
            <QrMiniIcon />
          </button>
          <span className="me-chev" aria-hidden="true">›</span>
        </div>
      </div>

      <div className="menu me-menu">
        <button type="button" className="menu-row" onClick={() => onOpen('qrcode')}>
          <MenuIcon tone="green"><QrIcon /></MenuIcon>
          <span className="label">我的二维码</span>
          <span className="chev">›</span>
        </button>
      </div>

      <div className="menu me-menu">
        <button type="button" className="menu-row" onClick={() => onOpen('profile')}>
          <MenuIcon tone="blue"><ProfileIcon /></MenuIcon>
          <span className="label">个人信息</span>
          <span className="chev">›</span>
        </button>
        <div className="menu-row menu-row--static">
          <MenuIcon tone="gray"><StatusIcon /></MenuIcon>
          <span className="label">账号状态</span>
          <span className="val">{statusLabel[account.status] ?? account.status}</span>
        </div>
      </div>

      <div className="menu me-menu">
        <button type="button" className="menu-row" onClick={() => onOpen('settings')}>
          <MenuIcon tone="purple"><SettingsIcon /></MenuIcon>
          <span className="label">设置</span>
          <span className="chev">›</span>
        </button>
        <button type="button" className="menu-row" onClick={() => onOpen('privacy_settings')}>
          <MenuIcon tone="gray"><StatusIcon /></MenuIcon>
          <span className="label">隐私设置</span>
          <span className="chev">›</span>
        </button>
        <button type="button" className="menu-row" onClick={() => onOpen('privacy_notice')}>
          <MenuIcon tone="gray"><StatusIcon /></MenuIcon>
          <span className="label">隐私说明</span>
          <span className="chev">›</span>
        </button>
        {/* v0.43.0：检查更新。右侧平时显示版本号（v0.46.0 起在 App 内显示**客户端**版本），
            有新版时换成小红字，不做弹窗、不拦操作 —— 版本号只是提示。 */}
        <button type="button" className="menu-row" onClick={() => onOpen('update')}>
          <MenuIcon tone="green"><RefreshIcon /></MenuIcon>
          <span className="label">检查更新</span>
          {hasNewVersion ? <span className="me-new">有新版本</span> : <span className="val">{updateRowValue}</span>}
          <span className="chev">›</span>
        </button>
        {hasTools && (
          <button type="button" className="menu-row" onClick={() => onOpen('admin-tools')}>
            <MenuIcon tone="orange"><AdminIcon /></MenuIcon>
            <span className="label">管理工具</span>
            <span className="chev">›</span>
          </button>
        )}
      </div>

      {/* v0.44.0：开启通知的入口提醒。独立成组 —— 它不是「设置」（点它不跳转），
          而是把藏在设置页里的推送开关搬到门口。整组只在 pushNoticeState 说「该提醒」
          或「有结果要说」时渲染；已订阅 / 微信 / 不支持时它整个不存在，不占位置。 */}
      {(notice !== 'hidden' || noticeTip !== '') && (
        <>
          {notice !== 'hidden' && (
            <div className="menu me-menu">
              {notice === 'enable' ? (
                <button type="button" className="menu-row" onClick={() => void handleEnablePush()} disabled={noticeBusy}>
                  <MenuIcon tone="orange"><BellIcon /></MenuIcon>
                  <span className="label">{PUSH_NOTICE_LABEL}</span>
                  <span className="val">{noticeBusy ? '处理中…' : PUSH_NOTICE_VALUE}</span>
                  <span className="chev">›</span>
                </button>
              ) : (
                // 被浏览器拒绝：静态行。给按钮等于给一个点了必然失败的东西。
                <div className="menu-row menu-row--static">
                  <MenuIcon tone="gray"><BellIcon /></MenuIcon>
                  <span className="label">{PUSH_NOTICE_DENIED_LABEL}</span>
                  <span className="val">{PUSH_NOTICE_DENIED_VALUE}</span>
                </div>
              )}
            </div>
          )}
          {noticeTip !== '' && <p className="me-install-tip">{noticeTip}</p>}
        </>
      )}

      {/* v0.46.0：安装应用程序。独立成组放在最后 —— 它是「把安卓客户端装到这台手机上」，
          与上面的账号/设置不是一类东西；而且几种环境的展开说明要贴着它显示。
          newShell（已经是 App 且能自更新）时整组不渲染：那种用户该看的是上面那行
          「检查更新」，不是「安装应用程序」。 */}
      {showInstallRow && (
        <>
          <div className="menu me-menu">
            <button type="button" className="menu-row" onClick={() => void handleInstall()}>
              <MenuIcon tone="green"><InstallIcon /></MenuIcon>
              <span className="label">{INSTALL_ENTRY_TITLE[entry]}</span>
              <span className="val">{entryValue()}</span>
              <span className="chev">›</span>
            </button>
          </div>
          {entryNote() !== '' && <p className="me-install-tip">{entryNote()}</p>}
          {panelUrl !== null && (
            <ApkDownloadPanel url={panelUrl} onRetry={() => void handlePanelRetry()} retrying={retrying} />
          )}
        </>
      )}
    </>
  );
}
