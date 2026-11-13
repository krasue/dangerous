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
  installEntryState,
  promptInstall,
  subscribeInstallPrompt,
} from '../../install';
import type { InstallEntryState } from '../../install';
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

/** 展开后的安装说明。三种来源各一句话，都是系统菜单里的真实路径。 */
const INSTALL_TIPS: Record<'ios' | 'wechat' | 'chromium', string> = {
  // 🔴 iOS 上「装到主屏幕」不只是好不好看的问题：iOS 16.4 的网页推送**只在
  // 主屏幕应用里**可用，Safari 标签页里连权限都拿不到。不写这句，用户会以为推送坏了。
  ios: '点底部「分享」→「添加到主屏幕」→「添加」。装好后从桌面的「危险」图标打开，就是全屏 App；iPhone 上也只有这样装好之后，才能收到新消息通知（iOS 16.4 以上）。',
  // 安卓微信的菜单叫「在浏览器打开」，iOS 微信叫「在 Safari 中打开」——两个名字都写出来，
  // 否则 iPhone 用户会去菜单里找一个不存在的那一项。
  wechat:
    '微信内置浏览器不允许添加到主屏幕。请点右上角「…」，选「在浏览器打开」（iPhone 上是「在 Safari 中打开」），打开后再用底部「分享」→「添加到主屏幕」→「添加」。iPhone 上装到主屏幕后，新消息通知才能收到。',
  chromium: '这个浏览器这次没有提供一键安装入口。可以从浏览器菜单里选「安装应用 / 添加到主屏幕」；桌面 Chrome 还可以点地址栏右侧的安装图标。',
};

export default function MeTab({ onOpen, updateAvailable = false }: MeTabProps) {
  const { account } = useAuth();

  // ── 安装到桌面（v0.44.0）──────────────────────────────────
  // entry 是「当前该显示哪种入口」（install.ts 的 installEntryState 算出来的）：
  //   prompt  Chromium 且已捕获 beforeinstallprompt → 点一下弹系统安装框
  //   ios     iOS Safari（非 standalone、非微信）→ 展开分享菜单三步
  //   wechat  微信 X5 → 展开「在浏览器打开」提示
  //   hidden  已安装 / 环境不支持（Firefox、魔改 WebView…）→ 整行不渲染
  // menuOnly 是第 5 种只有 UI 才知道的状态：Chromium 上浏览器这次没给事件
  //   （或事件已经用掉了），入口留着但只能给「从浏览器菜单安装」的说明，
  //   免得用户点了个什么都没发生的按钮。
  const [entry, setEntry] = useState<InstallEntryState>(() => installEntryState());
  const [menuOnly, setMenuOnly] = useState(false);
  const [installTip, setInstallTip] = useState<'ios' | 'wechat' | 'chromium' | null>(null);

  // beforeinstallprompt 到达时间不确定（Chromium 会等一小会儿），到了就重新算一次；
  // appinstalled 之后同样是这条路径（canPromptInstall 变 false）。
  // 必须退订：切 Tab 会让本组件卸载重挂，不退订的话每切一次就多一个死回调。
  useEffect(() => {
    return subscribeInstallPrompt(() => {
      setEntry(installEntryState());
      setMenuOnly(false);
    });
  }, []);

  const showInstallRow = entry !== 'hidden' || menuOnly;

  async function handleInstall() {
    if (entry === 'prompt') {
      // 事件一次性：promptInstall 内部会先清空再 await，连点两下第二次返回 unavailable。
      const outcome = await promptInstall();
      if (outcome === 'unavailable') {
        // 浏览器把事件收走了（或 prompt() 抛错）：退回「从菜单安装」的说明。
        setMenuOnly(true);
        setInstallTip('chromium');
        return;
      }
      // accepted → canPromptInstall 变 false，entry 自然翻成 hidden，整行消失；
      // dismissed → 与 Chrome 自己的 mini-infobar 一致，这次访问里不再提示。
      setEntry(installEntryState());
      setInstallTip(null);
      return;
    }
    // ios / wechat / menuOnly：展开或收起文字步骤（不跳转、不弹窗）。
    const next = entry === 'ios' ? 'ios' : entry === 'wechat' ? 'wechat' : 'chromium';
    setInstallTip((cur) => (cur === next ? null : next));
  }

  if (!account) return null; // RequireAuth 保证非空。

  const displayName = account.nickname || account.username;
  const hasTools = account.is_admin || account.role === 'approver';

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

      {/* v0.44.0：安装到桌面。独立成组放在最后 —— 它是「把这个网站装成 App」，
          与上面的账号/设置不是一类东西；而且三种平台的展开说明要贴着它显示。
          已安装（standalone）时 showInstallRow 为 false，整组连同说明一起不渲染。 */}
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
