// 「安装到桌面 / 添加到主屏幕」（v0.44.0）。
//
// 用户的原话是「能装到桌面/手机，像 App 一样」。这件事**没有一套统一 API**：
//
//   · Chromium（桌面 Chrome / Edge / 安卓 Chrome）：`beforeinstallprompt` 事件 +
//     `event.prompt()`，能弹系统自己的安装对话框 —— 这是唯一「真·一键」的路径。
//   · iOS Safari：没有任何提示 API。只能在分享菜单里手动「添加到主屏幕」，
//     我们唯一能做的是把步骤写清楚。
//   · 微信 X5（安卓 / iOS 都是）：内嵌浏览器**不允许**安装（没有 beforeinstallprompt，
//     也没有「添加到主屏幕」），必须先「在浏览器打开」再走上面两条之一。
//
// 🔴 `beforeinstallprompt` 的时机是这个模块存在的**全部理由**：Chrome 会在页面加载后
//    自己弹一条 mini-infobar，并且**每次页面加载最多只派发一次**（下一次导航才有机会再来，
//    用户多次取消后还会进入冷却期）。如果我们在 React 挂载之后才
//    挂监听，事件很可能已经发过了 —— 于是 `canPromptInstall()` 永远是 false，
//    入口永远不出现。所以 main.tsx 在 `createRoot` 之前就调用 subscribeInstallPrompt()。
//
// 本模块刻意不做任何 UI、不 import React：全部是纯函数 + 一份模块级单例状态，
// 可以被 `web/scripts/install.selftest.ts` 在 node 里直接跑（宿主环境由参数注入）。
//
// 所有读宿主的函数都接受一个可选的 `env`（默认取真 window），两条理由：
//   1. node 自测能造出「没有 matchMedia」「matchMedia 抛异常」「UA 是伪装成 Mac 的 iPad」
//      这些本机浏览器永远复现不出来的环境；
//   2. 老内核（iOS 11 / X5）上这些 API 有的缺失、有的会抛，必须逐个 try/catch。

/** 平台分类。判据优先 feature detect，UA 只做兜底（UA 可以被改、会被冻结）。 */
export type InstallPlatform = 'chromium' | 'ios' | 'wechat' | 'other';

/**
 * 「我」页那个入口的五种呈现。`hidden` 有三种含义：已安装（standalone 或本次会话里
 * 刚装完）、微信、以及当前环境没有任何可执行的安装路径（火狐 / UC / 魔改 WebView）。
 * 宁可不显示，也不摆一个点了没反应的按钮（本项目一贯原则）。
 *
 * 🔴 v0.44.0 新增 `menuOnly`：**Chromium 上不再允许 hidden**。
 *    Chrome 会按「互动启发式」（新访客至少点过一次、停留够久）才派发
 *    beforeinstallprompt，而且每次页面加载最多派发一次（下一次导航才可能再来，
 *    用户多次取消后还会冷却一段时间）。押在事件上等于：多数用户第一次
 *    访问时入口是空的。所以拿不到事件时退成「从浏览器菜单安装」的说明，
 *    而不是整行消失 —— 那条路在 Chrome 108（移动）/112（桌面）之后一直可用。
 */
export type InstallEntryState = 'hidden' | 'prompt' | 'menuOnly' | 'ios' | 'wechat';


/** `promptInstall()` 的三态返回值，**永不 reject**（调用方不需要 catch）。 */
export type InstallPromptOutcome = 'accepted' | 'dismissed' | 'unavailable';

/**
 * `beforeinstallprompt` 事件的最小子集。
 *
 * 不写 `BeforeInstallPromptEvent`：那个接口不在 lib.dom 里（TS 至今没有它的类型定义），
 * 而 `@types` 里也没有对应的 polyfill 声明。只声明我们真正用到的三个成员。
 */
export interface InstallPromptEvent {
  /** 阻止 Chrome 自己弹那条 mini-infobar —— 否则用户会被两个入口同时打扰。 */
  preventDefault: () => void;
  /** 弹出系统安装对话框。事件**只能用一次**，第二次调用会静默失败。 */
  prompt: () => Promise<void>;
  /** 用户在系统对话框里点了「安装」还是「取消」。 */
  userChoice: Promise<{ outcome: 'accepted' | 'dismissed'; platform?: string }>;
}

/** `navigator` 里我们用到的字段（其余一概不碰，方便 node 里造假对象）。 */
export interface InstallNavigatorLike {
  userAgent?: string;
  /** iPadOS 13+ 的 UA 与 macOS 桌面版一模一样，只能靠触点数区分。 */
  maxTouchPoints?: number;
  /** iOS Safari 的老接口：从主屏图标启动时为 true（matchMedia 之外的第二条判据）。 */
  standalone?: boolean;
}

/** `window.matchMedia()` 的返回值里我们只关心 matches。 */
export interface InstallMediaQueryListLike {
  matches: boolean;
}

/** 宿主环境最小子集。真窗口天然满足它；自测里用手写对象注入。 */
export interface InstallWindowLike {
  matchMedia?: (query: string) => InstallMediaQueryListLike | null;
  navigator?: InstallNavigatorLike;
  addEventListener?: (type: string, listener: (event: unknown) => void) => void;
  removeEventListener?: (type: string, listener: (event: unknown) => void) => void;
  /** 只用于 `'onbeforeinstallprompt' in window` 这个 feature detect。 */
  onbeforeinstallprompt?: unknown;
}

/** 订阅回调：参数是「现在能不能弹系统安装框」。 */
export type InstallPromptListener = (available: boolean) => void;

/**
 * 取默认宿主环境。服务端渲染 / node 里没有 window 时返回 null，
 * 所有对外函数都必须能接受 null（当成「什么能力都没有」）。
 */
export function defaultInstallEnv(): InstallWindowLike | null {
  try {
    if (typeof window === 'undefined') return null;
    return window as unknown as InstallWindowLike;
  } catch {
    return null;
  }
}

// ─────────────────────── 模块级单例状态 ───────────────────────

/** 捕获到的 beforeinstallprompt 事件；null = 当前拿不到（没发过 / 已经用掉了）。 */
let deferredPrompt: InstallPromptEvent | null = null;

/** 是否已经挂过 window 监听（HMR / 重复调用 / StrictMode 下不能挂第二次）。 */
let listening = false;

/**
 * 本次会话里「用户刚把 App 装好」。
 *
 * 为什么需要这个标志：装好之后 `beforeinstallprompt` 不会再来，而 Chromium 上的
 * 入口现在是「拿不到事件 → menuOnly」（见 installEntryState），如果不记这一笔，
 * 用户刚点完安装就会看到一行「从浏览器菜单安装」的建议 —— 纯误导。
 *
 * 置位时机有两个，取先到的那个：
 *   · `appinstalled`（浏览器给的权威信号）；
 *   · `promptInstall()` 拿到 'accepted'（用户已经在系统弹框里点了「安装」）。
 * 复位时机：再次收到 `beforeinstallprompt` —— 浏览器认为可安装，说明它没装成
 * （或已被卸载），那时入口该回来。
 */
let installedInThisSession = false;


/** 所有订阅者。MeTab 用它来在事件到达时重新渲染。 */
const listeners: InstallPromptListener[] = [];

/** 通知所有订阅者。单个订阅者抛错不影响其它订阅者（也不能影响 Chrome 的事件派发）。 */
function notify(available: boolean): void {
  for (let i = 0; i < listeners.length; i++) {
    try {
      listeners[i](available);
    } catch {
      // 订阅方自己的错，吞掉：这里在 Chrome 的事件回调里，抛出去会变成页面报错
    }
  }
}

// ─────────────────────── 纯读函数 ───────────────────────

/**
 * 现在是不是「已经装好、正跑在独立窗口里」。
 *
 * 两条判据都要（不同内核对不同的一条有反应）：
 *   · `matchMedia('(display-mode: standalone)')` —— 安卓 / 桌面 Chromium 的 PWA 窗口；
 *     老内核上 matchMedia 本身可能不存在、也可能抛，所以整段包 try/catch。
 *   · `navigator.standalone === true` —— iOS Safari 从主屏图标启动时的老接口。
 *
 * 注意：`display-mode: fullscreen` / `minimal-ui` 不在此列。本项目的 manifest 只声明
 * 了 `standalone`，把别的模式也算进来反而会让「装好后又从浏览器打开」时误判。
 */
export function isStandalone(env: InstallWindowLike | null = defaultInstallEnv()): boolean {
  if (!env) return false;

  try {
    if (typeof env.matchMedia === 'function') {
      const mq = env.matchMedia('(display-mode: standalone)');
      if (mq && mq.matches === true) return true;
    }
  } catch {
    // 老内核的 matchMedia 可能直接抛：继续走第二条判据
  }

  try {
    const nav = env.navigator;
    if (nav && nav.standalone === true) return true;
  } catch {
    // navigator 被冻结 / 代理包了一层：当成 false
  }

  return false;
}

/**
 * 有没有「能弹系统安装框」的能力痕迹。
 *
 * 主判据是 `'onbeforeinstallprompt' in window`（HTML 规范里 Window 的 event handler
 * IDL 属性），次判据是我们**真的**已经捕获到事件。两者都只是「像 Chromium」的旁证 ——
 * 真能不能弹，只有 `canPromptInstall()` 说了算。
 */
function supportsInstallPrompt(env: InstallWindowLike): boolean {
  try {
    if ('onbeforeinstallprompt' in env) return true;
  } catch {
    // `in` 在极端宿主上也可能抛（Proxy）：忽略
  }
  return deferredPrompt !== null;
}

/**
 * 平台判定。顺序不能换：
 *   1. 微信先判 —— X5 的 UA 里同时带 Android 和 Chrome，放到后面会被误判成 chromium，
 *      而 X5 里**根本装不了**（必须先「在浏览器打开」）。
 *   2. iOS 在 chromium 之前 —— iOS 上的 Chrome / Edge / 火狐都是 WebKit 壳，
 *      UA 带 Chrome/CriOS 但没有 beforeinstallprompt，判成 chromium 会给出一个坏按钮。
 *   3. 最后才是 chromium 的 feature detect。
 *   4. 都不是 → 'other'（安卓火狐、UC、各种魔改 WebView…），入口不显示。
 */
export function detectPlatform(env: InstallWindowLike | null = defaultInstallEnv()): InstallPlatform {
  if (!env) return 'other';

  let ua = '';
  let touchPoints = 0;
  try {
    const nav = env.navigator;
    if (nav) {
      if (typeof nav.userAgent === 'string') ua = nav.userAgent;
      if (typeof nav.maxTouchPoints === 'number' && nav.maxTouchPoints > 0) {
        touchPoints = nav.maxTouchPoints;
      }
    }
  } catch {
    // navigator 读不到：UA 当空串，下面自然落到 'other'
  }

  // 微信（安卓 / iOS / 桌面微信内置浏览器）都带这个 token。
  if (ua.indexOf('MicroMessenger') >= 0) return 'wechat';

  if (/iPhone|iPad|iPod/.test(ua)) return 'ios';

  // iPadOS 13+ 默认「请求桌面网站」，UA 与 macOS 完全一致。
  // 唯一可靠的区分信号是触点数：Mac 触控板不产生 touch points，iPad 报 5。
  if (touchPoints > 1 && /Macintosh/.test(ua)) return 'ios';

  if (supportsInstallPrompt(env)) return 'chromium';

  return 'other';
}

/** 是否已经捕获到 beforeinstallprompt（也就是「现在点一下真能弹框」）。 */
export function canPromptInstall(): boolean {
  return deferredPrompt !== null;
}

/**
 * 现在这个入口该显示成什么样。
 *
 * | 条件                                   | 呈现                |
 * |----------------------------------------|---------------------|
 * | 已安装（standalone）+ 本次会话刚装完     | hidden              |
 * | 微信                                    | wechat（教「在浏览器打开」）|
 * | iOS Safari（非 standalone、非微信）      | ios（教分享菜单三步）|
 * | Chromium 且已捕获 beforeinstallprompt    | prompt（一键安装）   |
 * | Chromium 但拿不到事件                    | menuOnly（教从浏览器菜单装）|
 * | 其它（Firefox / 安卓魔改 / UC…）          | hidden              |
 *
 * 最后两行是 v0.44.0 修的那个 bug：`beforeinstallprompt` 的派发受「互动启发式」
 * 约束（新访客要至少点过一次、停留一会儿），且每次页面加载最多一次。押在事件上，
 * 大多数 Chromium 用户第一次进「我」页时看到的是空白 —— 功能等于不存在。
 * 现在 Chromium 有事件就走 prompt、没事件就走 menuOnly，**一秒都不许 hidden**；
 * hidden 只留给「确实没有可执行路径」的那些环境。
 */
export function installEntryState(env: InstallWindowLike | null = defaultInstallEnv()): InstallEntryState {
  if (isStandalone(env)) return 'hidden';
  if (installedInThisSession) return 'hidden';

  const platform = detectPlatform(env);
  if (platform === 'wechat') return 'wechat';
  if (platform === 'ios') return 'ios';
  if (platform === 'chromium') return canPromptInstall() ? 'prompt' : 'menuOnly';

  return 'hidden';
}

// ─────────────────────── 安装步骤文案（唯一一份） ───────────────────────
//
// 🔴 这份文案有**两个**消费方：① 「我 → 安装到桌面」展开的步骤；② 设置页里
// 「iOS 推送要先装到主屏幕」那条说明的就地展开。两处必须是同一份 —— 写第二份
// 之后必然漂移（一处改了步骤名、另一处没改，用户在两个页面看到两套说法）。
// 所以文案放这里（纯常量，node 自测也能读），页面只负责排版。
//
// 文案里每一句都是系统菜单里的真实路径，不是概括：「分享」→「添加到主屏幕」→
// 「添加」是 iOS Safari 的原文；微信的「在浏览器打开」在 iOS 上叫「在 Safari 中打开」。

/** 三种来源的步骤文字。`chromium` 是「浏览器这次没给一键安装」时的退路。 */
export const INSTALL_TIPS: Record<'ios' | 'wechat' | 'chromium', string> = {
  // 🔴 iOS 上「装到主屏幕」不只是好不好看的问题：iOS 16.4 的网页推送**只在
  // 主屏幕应用里**可用，Safari 标签页里连权限都拿不到。不写这句，用户会以为推送坏了。
  ios: '点底部「分享」→「添加到主屏幕」→「添加」。装好后从桌面的「危险」图标打开，就是全屏 App；iPhone 上也只有这样装好之后，才能收到新消息通知（iOS 16.4 以上）。',
  // 安卓微信的菜单叫「在浏览器打开」，iOS 微信叫「在 Safari 中打开」——两个名字都写出来，
  // 否则 iPhone 用户会去菜单里找一个不存在的那一项。
  wechat:
    '微信内置浏览器不允许添加到主屏幕。请点右上角「…」，选「在浏览器打开」（iPhone 上是「在 Safari 中打开」），打开后再用底部「分享」→「添加到主屏幕」→「添加」。iPhone 上装到主屏幕后，新消息通知才能收到。',
  chromium: '这个浏览器这次没有提供一键安装入口。可以从浏览器菜单里选「安装应用 / 添加到主屏幕」；桌面 Chrome 还可以点地址栏右侧的安装图标。',
};

// ─────────────────────── 副作用：捕获事件 ───────────────────────

/**
 * 挂 `beforeinstallprompt` / `appinstalled` 监听（window 上全局只挂一次）。
 *
 * 🔴 **必须在 React 挂载之前调用**（见 main.tsx 顶部）。Chrome 在页面满足可安装
 * 条件后**每个页面加载最多派发一次**该事件，并且会顺手弹自己的 mini-infobar；
 * 晚挂监听 = 这一屏永远拿不到。
 *
 * @param listener 可选订阅者。事件到达（available=true）或安装成功（false）时回调。
 * @param env      宿主环境，默认真 window；自测里注入假 window。
 * @returns 退订函数。「我」页每次挂载都会订阅一次，没有退订的话每切一次 Tab 就多
 *          一个指向已卸载组件的回调，最终 notify 会一直调一堆死掉的 setState。
 */
export function subscribeInstallPrompt(
  listener?: InstallPromptListener,
  env: InstallWindowLike | null = defaultInstallEnv(),
): () => void {
  if (typeof listener === 'function') listeners.push(listener);

  const unsubscribe = (): void => {
    if (typeof listener !== 'function') return;
    const at = listeners.indexOf(listener);
    if (at >= 0) listeners.splice(at, 1);
  };

  if (listening) return unsubscribe;
  if (!env || typeof env.addEventListener !== 'function') return unsubscribe;

  listening = true;
  try {
    env.addEventListener('beforeinstallprompt', (event: unknown) => {
      const evt = event as InstallPromptEvent;
      try {
        // 拦住 Chrome 自己的 mini-infobar：我们有自己的入口，不该出现两套 UI。
        evt.preventDefault();
      } catch {
        // 事件对象不完整（极老内核 / 测试桩）：仍然收下，至少 prompt() 还能试
      }
      deferredPrompt = evt;
      // 浏览器又给了可安装事件：说明它认为当前没装（或已卸载），入口该回来。
      installedInThisSession = false;
      notify(true);
    });

    env.addEventListener('appinstalled', () => {
      // 装完了：事件已经作废，入口立刻消失。
      deferredPrompt = null;
      installedInThisSession = true;
      notify(false);
    });
  } catch {
    // addEventListener 都挂不上：能力等于没有，把标志退回来以便下次重试
    listening = false;
  }

  return unsubscribe;
}

/**
 * 「iOS 上，网页推送必须先装到主屏幕」这个前提现在是否成立（v0.44.0）。
 *
 * 依据是 WebKit 的规则：iOS / iPadOS 16.4 起有了 Web Push，但**只对主屏幕应用生效** ——
 * 停在 Safari 标签页里的站点连通知权限都申请不到。这不是我们没做好，是系统限制，
 * 所以设置页必须解释清楚，否则用户只会看到「不支持」并以为推送坏了。
 *
 * 判据刻意**不用** UA 直接猜能力，只回答「要不要提示用户去安装」这一件事：
 *   · 微信（X5）→ false。微信里既装不了也推不了，该说的是「在浏览器打开」，
 *     那句话在「安装到桌面」入口里，不该在这里重复一遍。
 *   · iOS 且不在主屏幕应用里 → true。
 *   · 安卓 / 桌面 → false（那边的推送与安装无关，写这句纯属噪音）。
 */
export function needsHomeScreenInstallForPush(env: InstallWindowLike | null = defaultInstallEnv()): boolean {
  return detectPlatform(env) === 'ios' && !isStandalone(env);
}

/**
 * 弹系统安装框。
 *
 * 🔴 事件**一次性**：这里先把 `deferredPrompt` 清空再 await，所以连点两下时
 * 第二次立刻拿到 'unavailable'，而不是抛错或静默卡住。
 *
 * @returns 'accepted' / 'dismissed' / 'unavailable'。**永不 reject**。
 */
export async function promptInstall(): Promise<InstallPromptOutcome> {
  const evt = deferredPrompt;
  deferredPrompt = null;

  if (!evt) return 'unavailable';

  try {
    // userChoice 要在 prompt() 之前取好：某些版本里 prompt() 之后事件对象会被回收。
    const choice = evt.userChoice;
    await evt.prompt();
    const result = await choice;
    if (result && result.outcome === 'accepted') {
      // 用户在系统弹框里点了「安装」：入口立刻消失，别再劝他「从菜单安装」。
      // 不依赖 appinstalled —— 个别内核上它来得晚，中间那一秒会闪一下错误建议。
      installedInThisSession = true;
      return 'accepted';
    }
    return 'dismissed';
  } catch {
    return 'unavailable';
  }
}
