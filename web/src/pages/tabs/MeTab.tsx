// 「我」页：对齐微信 iOS 的视觉结构 —— 白底资料头（大头像 + 名字 + 微信号 + 二维码图标），
// 下面 3 组白色分组菜单（组间灰色间隔 + 彩色扁平圆角图标块）。
// 原则：页面上每一个可点项都有真实后端接口或真实本地行为，不摆设、不放「即将上线」占位。
import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import { Avatar } from '../../components/Avatar';
import { useAuth } from '../../auth';
import { statusLabel } from '../../types';
import { APP_VERSION } from '../../version';
import {
  INSTALL_TIPS,
  detectPlatform,
  installEntryState,
  promptInstall,
  subscribeInstallPrompt,
} from '../../install';
import type { InstallEntryState } from '../../install';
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
 * 「安装到桌面」用的图标：向下箭头落进托盘 = 「装到本机」。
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

// 安装步骤文案在 install.ts 里（INSTALL_TIPS）—— 设置页就地展开的步骤用的是同一份，
// 不允许在这里再写一份（两份必然漂移，用户在两个页面会看到两套说法）。

export default function MeTab({ onOpen, updateAvailable = false }: MeTabProps) {
  const { account } = useAuth();

  // ── 安装到桌面（v0.44.0）──────────────────────────────────
  // entry 是「当前该显示哪种入口」（install.ts 的 installEntryState 算出来的）：
  //   prompt    Chromium 且已捕获 beforeinstallprompt → 点一下弹系统安装框
  //   menuOnly  Chromium 但没拿到事件（互动启发式没过 / 事件已用掉）→ 展开「从浏览器菜单安装」
  //   ios       iOS Safari（非 standalone、非微信）→ 展开分享菜单三步
  //   wechat    微信 X5 → 展开「在浏览器打开」提示
  //   hidden    已安装 / 刚装完 / 环境不支持（Firefox、魔改 WebView…）→ 整行不渲染
  //
  // v0.44.0 之前这里还有第二个本地标志（menuOnly）来表达「prompt() 报错后降级」。
  // 那个降级与「浏览器从头到尾没派发事件」是**同一件事**，所以两者现在合并成
  // install.ts 的 menuOnly 一个状态 —— 两套 UI 两套文案必然漂移。
  const [entry, setEntry] = useState<InstallEntryState>(() => installEntryState());
  const [installTip, setInstallTip] = useState<'ios' | 'wechat' | 'chromium' | null>(null);

  // beforeinstallprompt 到达时间不确定（Chromium 会等一小会儿），到了就重新算一次；
  // appinstalled 之后同样是这条路径（entry 变 hidden）。事件到达意味着「现在能一键装」，
  // 展开中的菜单步骤已经过时，所以顺手收起。
  // 必须退订：切 Tab 会让本组件卸载重挂，不退订的话每切一次就多一个死回调。
  useEffect(() => {
    return subscribeInstallPrompt(() => {
      setEntry(installEntryState());
      setInstallTip(null);
    });
  }, []);

  const showInstallRow = entry !== 'hidden';

  /** 把入口状态映射到那一份安装文案上（文案只有 INSTALL_TIPS 一份）。 */
  function installTipKey(state: InstallEntryState): 'ios' | 'wechat' | 'chromium' | null {
    if (state === 'ios') return 'ios';
    if (state === 'wechat') return 'wechat';
    if (state === 'menuOnly') return 'chromium';
    return null; // prompt / hidden：没有可展开的步骤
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

  async function handleInstall() {
    if (entry === 'prompt') {
      // 事件一次性：promptInstall 内部会先清空再 await，连点两下第二次返回 unavailable。
      const outcome = await promptInstall();
      if (outcome === 'unavailable') {
        // 浏览器把事件收走了（或 prompt() 抛错）：降级成「从菜单安装」的说明。
        // 重算之后 entry 就是 menuOnly —— 与「从头没收到事件」走同一条路径，
        // 不再有第二套降级 UI。
        setEntry(installEntryState());
        setInstallTip('chromium');
        return;
      }
      // accepted → 已装（entry 变 hidden，整行消失）；
      // dismissed → 与 Chrome 自己的 mini-inbar 一致，这次访问里不再劝，
      // 但 Chromium 上入口仍留着（menuOnly），因为「从菜单安装」这条路依然有效。
      setEntry(installEntryState());
      setInstallTip(null);
      return;
    }
    // menuOnly / ios / wechat：展开或收起文字步骤（不跳转、不弹窗）。
    const next = installTipKey(entry);
    if (!next) return;
    setInstallTip((cur) => (cur === next ? null : next));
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
        {/* v0.43.0：检查更新。右侧平时显示本机构建版本；服务端版本不一致时换成小红字，
            不做弹窗、不拦操作 —— 版本号只是提示。 */}
        <button type="button" className="menu-row" onClick={() => onOpen('update')}>
          <MenuIcon tone="green"><RefreshIcon /></MenuIcon>
          <span className="label">检查更新</span>
          {updateAvailable ? <span className="me-new">有新版本</span> : <span className="val">{APP_VERSION}</span>}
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

      {/* v0.44.0：安装到桌面。独立成组放在最后 —— 它是「把这个网站装成 App」，
          与上面的账号/设置不是一类东西；而且三种平台的展开说明要贴着它显示。
          已安装（standalone）或本次会话刚装完时 showInstallRow 为 false，
          整组连同说明一起不渲染。 */}
      {showInstallRow && (
        <>
          <div className="menu me-menu">
            <button type="button" className="menu-row" onClick={() => void handleInstall()}>
              <MenuIcon tone="green"><InstallIcon /></MenuIcon>
              <span className="label">安装到桌面</span>
              <span className="val">{entry === 'prompt' ? '像 App 一样' : installTip ? '收起步骤' : '查看步骤'}</span>
              <span className="chev">›</span>
            </button>
          </div>
          {installTip && <p className="me-install-tip">{INSTALL_TIPS[installTip]}</p>}
        </>
      )}
    </>
  );
}
