// 「安装应用程序」入口的判据与文案（v0.46.0）。
//
// 背景（用户原话）：「我要的不是把网页快捷方式装到桌面，我要的是安卓客户端程序更新后
// 能通知用户；把那个入口改成『安装应用程序』，点一下就下载安装包」。
//
// 所以 v0.46.0 把入口的**语义**整体换掉：不再是 PWA（beforeinstallprompt / 添加到
// 主屏幕 / 浏览器菜单安装），而是「下载安卓安装包 / 更新客户端」。
//
// 🔴 原来那套五态（prompt / menuOnly / ios / wechat / hidden）连同
//    `beforeinstallprompt` 的捕获与 `promptInstall()` 一起**删掉了**，不是并存。
//    新旧两套同时留在页面上，「我」页就会出现两个含义不同的安装入口 —— 那比少一个
//    入口更糟（用户点哪个都可能得到不是他要的结果）。删除的依据：除本模块的测试外，
//    `canPromptInstall` / `promptInstall` / `subscribeInstallPrompt` 在 `web/src` 里
//    没有第二个消费者（`push.ts` 只用 `detectPlatform` / `isStandalone`）。
//
// 现在的**六态**（判据见 installEntryState）：
//
//   newShell       在原生壳里，且壳具备「应用内检查更新 / 下载安装」的能力
//                  → 不显示安装入口（它本来就是个 App），「我」页改显示客户端版本
//   oldShell       在原生壳里，但能力缺失（0.20.4 老壳）→「更新到新版本 / 去下载」
//   androidBrowser 手机浏览器（安卓）→「安装应用程序 / 下载」，点了下 APK
//   ios            iPhone / iPad →「安装应用程序 / 查看」（说明「暂不支持安卓安装包」）
//   wechat         微信内置浏览器 →「安装应用程序 / 查看」（教「在浏览器打开」）
//   desktop        桌面浏览器 →「安装应用程序（安卓）/ 下载」（PRD P2-4 的最低限度）
//
// 兼容性红线（PRD §5）：允许用户长期停留在老壳（0.20.4 的 WebView），所以本模块
// 不使用 `Array.prototype.at` / `Object.hasOwn` / `String.prototype.replaceAll` /
// `structuredClone` 等未 polyfill 的新 API（browser_compat_test.go 会扫原文，
// 注释里也不写它们的调用形态），`build.target` 是 es2017。
//
// 本模块刻意不 import 任何东西（含 React）：全部是纯函数 + 常量，因此
// `web/scripts/install.selftest.ts` 能在 node 里直接跑，宿主环境由 `env` 参数注入 ——
// 真机复现不出来的组合（伪装成 Mac 的 iPad、老壳 UA、甚至没有 `matchMedia` 的内核）
// 只有这样才测得到。

/**
 * 平台分类。**只**服务于推送提醒（`push.ts` / `push-entry.ts`：
 * 微信里订阅必然失败、iOS 上要主屏幕应用才拿得到通知权限）。
 *
 * v0.46.0 起它**不再**决定安装入口 —— 安装入口只按「在不在壳里 / 什么平台」
 * 走 `detectInstallTarget()`（那边多一个 `android`，与本类型不是一回事）。
 */
export type InstallPlatform = 'chromium' | 'ios' | 'wechat' | 'other';

/**
 * 安装入口面向的**设备类别**（与 `InstallPlatform` 分开，因为用途不同）：
 * `android` 在这里是「手机浏览器 + 安卓」，而在 `InstallPlatform` 里安卓 Chrome
 * 属于 `chromium`。把两者合成一个类型会让「推送提示要按平台给真实路径」和
 * 「安装入口要区分安卓 / 桌面」互相绑死。
 *
 * 判定顺序不能换：微信 → iOS（含伪装成 Mac 的 iPad）→ 安卓 → 桌面。
 */
export type InstallTarget = 'android' | 'ios' | 'wechat' | 'desktop';

/**
 * 「我」页那个入口该显示成什么样。六态，**没有 hidden**：
 * 每一种状态都有可执行的动作或一句能照着做的说明（宁可有说明，也不许整行消失）。
 */
export type InstallEntryState =
  | 'newShell'
  | 'oldShell'
  | 'androidBrowser'
  | 'ios'
  | 'wechat'
  | 'desktop';

/**
 * 原生壳自报的身份（新壳 `DangerousNative.getClientInfo()` 的返回值规范化之后）。
 *
 * 老壳（0.20.4）没有这个方法，`readClientInfo()` 返回 null —— 这就是网页端
 * 「我这个壳能不能自己更新」的唯一判据，PRD P0-1 / P0-7 都靠它。
 */
export interface NativeClientInfo {
  /** 单调递增的整数；比较「有没有新版本」只认它（versionName 只用于显示）。 */
  versionCode: number;
  /** 形如 `0.46.0`（不带 v 前缀）。 */
  versionName: string;
  /** 壳是否具备「应用内下载并安装」的能力。false / 缺失 → 按老壳处理。 */
  canSelfUpdate: boolean;
}

/**
 * 新壳注入的桥。老壳上没有这些方法（甚至没有 `DangerousNative` 对象），
 * 所以每个成员都是可选的，且调用方一律要当作「可能不存在」。
 *
 * 这里只声明**我们真正用到的**成员；其它桥接方法（setToken / saveFile / …）
 * 在 `native.ts` 的 `Window` 声明里，与这里不重复。
 */
export interface ClientBridgeLike {
  getClientInfo?: () => unknown;
  checkUpdate?: () => unknown;
  startUpdate?: () => unknown;
  getUpdateState?: () => unknown;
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

/** `location` 里我们用到的字段（下载地址的同源判定要用）。 */
export interface InstallLocationLike {
  origin?: string;
  protocol?: string;
}

/** 宿主环境最小子集。真窗口天然满足它；自测里用手写对象注入。 */
export interface InstallWindowLike {
  matchMedia?: (query: string) => InstallMediaQueryListLike | null;
  navigator?: InstallNavigatorLike;
  /** 只用于 `'onbeforeinstallprompt' in window` 这个「像不像 Chromium」的探测。 */
  onbeforeinstallprompt?: unknown;
  location?: InstallLocationLike;
  DangerousNative?: ClientBridgeLike;
}

/** 原生壳给 WebView 追加的 UA 标记：`DangerousAndroid/<versionName>`（PRD F3）。 */
export const ANDROID_SHELL_UA_TOKEN = 'DangerousAndroid/';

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

// ─────────────────────── 纯读函数 ───────────────────────

/**
 * 现在是不是「已经装好、正跑在独立窗口里」（PWA 语义）。
 *
 * 两条判据都要（不同内核对不同的一条有反应）：
 *   · `matchMedia('(display-mode: standalone)')` —— 安卓 / 桌面 Chromium 的 PWA 窗口；
 *     老内核上 matchMedia 本身可能不存在、也可能抛，所以整段包 try/catch。
 *   · `navigator.standalone === true` —— iOS Safari 从主屏图标启动时的老接口。
 *
 * v0.46.0 仍然保留它：安装入口改成下载 APK 之后，「我是不是已经在一个独立窗口里」
 * 这件事反而更重要 —— 安卓上从主屏幕图标启动的 PWA 已经算「在 App 里」，
 * 该看到的是「更新到新版本」而不是「安装应用程序」（见 isInAppShell）。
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

/** 读 UA。读不到（navigator 被冻结 / 没有 window）时返回空串。 */
function readUserAgent(env: InstallWindowLike | null): string {
  if (!env) return '';
  try {
    const nav = env.navigator;
    if (nav && typeof nav.userAgent === 'string') return nav.userAgent;
  } catch {
    // navigator 读不到：当成空 UA，下面自然落到「桌面」
  }
  return '';
}

/** UA 里有没有「我在安卓原生壳里」的标记（老壳也带，PRD F3）。 */
export function hasAndroidShellUA(env: InstallWindowLike | null = defaultInstallEnv()): boolean {
  return readUserAgent(env).indexOf(ANDROID_SHELL_UA_TOKEN) >= 0;
}

/**
 * 从 UA 里取出壳的版本名（`0.20.4`）。取不到返回空串。
 *
 * 只用于显示与日志。**能不能自更新不看它** —— UA 里的版本名是原生壳自己拼的，
 * 而「有没有 getClientInfo」是能力本身，后者才是判据（PRD P0-1）。
 */
export function shellVersionName(env: InstallWindowLike | null = defaultInstallEnv()): string {
  const ua = readUserAgent(env);
  const at = ua.indexOf(ANDROID_SHELL_UA_TOKEN);
  if (at < 0) return '';
  const rest = ua.slice(at + ANDROID_SHELL_UA_TOKEN.length);
  let end = rest.length;
  for (let i = 0; i < rest.length; i++) {
    const ch = rest.charAt(i);
    const ok = (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch === '.' || ch === '_' || ch === '-';
    if (!ok) {
      end = i;
      break;
    }
  }
  return rest.slice(0, end);
}

/**
 * 有没有「这是一颗 Chromium 内核」的痕迹（`'onbeforeinstallprompt' in window`）。
 *
 * v0.46.0 起它**不再**决定安装入口（入口只看壳与平台）。留着它是因为
 * `detectPlatform()` 还被推送提醒用着：权限被拒之后要给**真实存在**的设置路径，
 * 安卓 Chrome 与桌面 Chrome 的菜单层级不一样，那句提示不能瞎写。
 */
function hasChromiumTrace(env: InstallWindowLike): boolean {
  try {
    if ('onbeforeinstallprompt' in env) return true;
  } catch {
    // `in` 在极端宿主上也可能抛（Proxy）：忽略
  }
  return false;
}

/**
 * 推送提醒用的平台判定。顺序不能换：
 *   1. 微信先判 —— X5 的 UA 里同时带 Android 和 Chrome，放到后面会被误判成 chromium，
 *      而 X5 里**根本订阅不了**推送。
 *   2. iOS 在 chromium 之前 —— iOS 上的 Chrome / Edge / 火狐都是 WebKit 壳，
 *      UA 带 Chrome/CriOS，判成 chromium 会给出错误的设置路径。
 *   3. 最后才是 Chromium 的 feature detect。
 *   4. 都不是 → 'other'（安卓火狐、UC、各种魔改 WebView…），给最保守的那句提示。
 */
export function detectPlatform(env: InstallWindowLike | null = defaultInstallEnv()): InstallPlatform {
  if (!env) return 'other';

  const ua = readUserAgent(env);
  let touchPoints = 0;
  try {
    const nav = env.navigator;
    if (nav && typeof nav.maxTouchPoints === 'number' && nav.maxTouchPoints > 0) {
      touchPoints = nav.maxTouchPoints;
    }
  } catch {
    // navigator 读不到：点数当 0
  }

  // 微信（安卓 / iOS / 桌面微信内置浏览器）都带这个 token。
  if (ua.indexOf('MicroMessenger') >= 0) return 'wechat';

  if (/iPhone|iPad|iPod/.test(ua)) return 'ios';

  // iPadOS 13+ 默认「请求桌面网站」，UA 与 macOS 完全一致。
  // 唯一可靠的区分信号是触点数：Mac 触控板不产生 touch points，iPad 报 5。
  if (touchPoints > 1 && /Macintosh/.test(ua)) return 'ios';

  if (hasChromiumTrace(env)) return 'chromium';

  return 'other';
}

/**
 * 安装入口用的设备类别判定（六态要区分安卓浏览器与桌面浏览器，`detectPlatform`
 * 分不出来 —— 它把两者都算 `chromium`）。
 *
 * 顺序：微信 → iOS（含伪装成 Mac 的 iPad）→ 安卓 → 桌面。
 * 微信必须最先：它的 UA 同时带 Android 与 Safari，晚判一步就会给出一句
 * 在微信里做不到的说明。
 */
export function detectInstallTarget(env: InstallWindowLike | null = defaultInstallEnv()): InstallTarget {
  if (!env) return 'desktop';

  const ua = readUserAgent(env);
  if (ua.indexOf('MicroMessenger') >= 0) return 'wechat';
  if (/iPhone|iPad|iPod/.test(ua)) return 'ios';

  let touchPoints = 0;
  try {
    const nav = env.navigator;
    if (nav && typeof nav.maxTouchPoints === 'number' && nav.maxTouchPoints > 0) {
      touchPoints = nav.maxTouchPoints;
    }
  } catch {
    // 同上
  }
  // iPadOS 13+ 请求桌面站点后 UA 与 macOS 一致，只能靠触点数认出来。
  if (touchPoints > 1 && /Macintosh/.test(ua)) return 'ios';

  if (/Android/.test(ua)) return 'android';
  return 'desktop';
}

/**
 * 现在是不是「已经在 App 里」。两条依据：
 *   1. UA 里带 `DangerousAndroid/` —— 原生壳（新壳老壳都带，PRD F3）；
 *   2. 安卓上 PWA 独立窗口（`isStandalone`）—— 从主屏幕图标启动的网页快捷方式。
 *      它**不是**原生壳（没有桥），所以下面会落到 oldShell：那位用户最该做的事
 *      就是装上真正的客户端，而不是再看一遍「安装应用程序」。
 *
 * 只对安卓启用第 2 条：iPhone 的 PWA 必须继续落到 `ios` 态（那里要给
 * 「暂不支持安卓安装包」+「添加到主屏幕」的正确说明），桌面的 PWA 则仍按桌面处理
 * （电脑上装不了 APK）。
 */
export function isInAppShell(env: InstallWindowLike | null = defaultInstallEnv()): boolean {
  if (hasAndroidShellUA(env)) return true;
  return detectInstallTarget(env) === 'android' && isStandalone(env);
}

/**
 * 把原生壳自报的信息规范化。**任何一项不成立都返回 null**（= 当成老壳）：
 * 宁可把新壳误判成老壳（用户多点一次下载，能装），也不要把老壳误判成新壳
 * （点了「下载并安装」毫无反应，那是死按钮）。
 *
 * @param raw 桥的返回值：可能是对象，也可能是 JSON 字符串（Android 侧通常回字符串）。
 */
export function normalizeClientInfo(raw: unknown): NativeClientInfo | null {
  let value: unknown = raw;
  if (typeof value === 'string') {
    if (value.trim() === '') return null;
    try {
      value = JSON.parse(value);
    } catch {
      return null;
    }
  }
  if (!value || typeof value !== 'object') return null;

  const box = value as Record<string, unknown>;

  const rawCode = box.versionCode;
  const code = typeof rawCode === 'number' ? rawCode : Number(rawCode);
  if (typeof code !== 'number' || !isFinite(code) || code <= 0) return null;

  const rawName = box.versionName;
  const name = typeof rawName === 'string' ? rawName.trim() : '';
  if (name === '') return null;

  return {
    versionCode: Math.floor(code),
    versionName: name,
    canSelfUpdate: box.canSelfUpdate === true,
  };
}

/**
 * 读当前壳自报的身份。老壳 / 普通浏览器 / 桥抛异常 → null。
 *
 * 🔴 这是「新壳还是老壳」的唯一判据：**不看 UA 里的版本号**。
 * UA 是壳自己拼的字符串，而 `getClientInfo` 是能力本身 —— 老壳连这个方法都没有。
 */
export function readClientInfo(env: InstallWindowLike | null = defaultInstallEnv()): NativeClientInfo | null {
  if (!env) return null;
  try {
    const bridge = env.DangerousNative;
    if (!bridge || typeof bridge.getClientInfo !== 'function') return null;
    return normalizeClientInfo(bridge.getClientInfo());
  } catch {
    // 桥抛错（原生侧异常 / 被注入的对象不完整）：当成老壳
    return null;
  }
}

/**
 * 现在这个入口该显示成什么样（六态，判据见文件头）。
 *
 * 逐格说明**为什么这么排**：
 *   1. 先判「在不在壳里」—— 在壳里的用户要的是**更新客户端**，不是「安装应用程序」。
 *      在壳里且能自更新 → newShell（入口整行换成「检查更新」，见 MeTab）；
 *      在壳里但不能自更新（0.20.4）→ oldShell，把人送到浏览器去下载。
 *   2. 不在壳里才按平台分流。微信必须早于其它判据（X5 的 UA 同时像安卓）。
 *   3. iOS 早于安卓：iPad 伪装成 Mac 的情况已经在 detectInstallTarget 里收口。
 *   4. 剩下的非移动端 = 桌面（PRD P2-4：显示入口，标注「安卓」，点击下 APK）。
 */
export function installEntryState(env: InstallWindowLike | null = defaultInstallEnv()): InstallEntryState {
  if (isInAppShell(env)) {
    const info = readClientInfo(env);
    return info !== null && info.canSelfUpdate === true ? 'newShell' : 'oldShell';
  }

  const target = detectInstallTarget(env);
  if (target === 'wechat') return 'wechat';
  if (target === 'ios') return 'ios';
  if (target === 'android') return 'androidBrowser';
  return 'desktop';
}

// ─────────────────────── 入口文案（唯一一份） ───────────────────────
//
// 文案逐字来自 PRD §9.1，页面只负责排版。放这里而不是写在 JSX 里，是因为
// `install.selftest.ts` 要能逐条核对「某个状态给的是不是那句话」——
// 文案写进组件之后就只能靠肉眼看，而看的人永远会看成自己期望的那句。

/** 入口行标题。 */
export const INSTALL_ENTRY_TITLE: Record<InstallEntryState, string> = {
  // newShell 不会渲染安装行（它显示的是「检查更新」），这里留原文只为类型完整。
  newShell: '检查更新',
  oldShell: '更新到新版本',
  androidBrowser: '安装应用程序',
  ios: '安装应用程序',
  wechat: '安装应用程序',
  desktop: '安装应用程序（安卓）',
};

/** 入口行右侧的值。 */
export const INSTALL_ENTRY_VALUE: Record<InstallEntryState, string> = {
  newShell: '',
  oldShell: '去下载',
  androidBrowser: '下载',
  ios: '查看',
  wechat: '查看',
  desktop: '下载',
};

/**
 * 入口行下面那行副说明。空串 = 这个状态不需要副说明。
 *
 * `ios` / `wechat` 的副说明是**展开后**才显示的（右侧值是「查看」，点了才展开），
 * `oldShell` / `androidBrowser` 常驻显示 —— 它们的点击是直接动作，没有「展开」这一步，
 * 说明必须提前在那里，否则用户点下去只会看到浏览器跳走，不知道发生了什么。
 */
export const INSTALL_ENTRY_NOTE: Record<InstallEntryState, string> = {
  newShell: '',
  oldShell: '当前是旧版客户端，请用浏览器下载新版',
  androidBrowser: '下载安卓安装包，装完像 App 一样用',
  ios: 'iPhone 暂不支持安卓安装包',
  wechat: '请点右上角「…」→「在浏览器打开」',
  desktop: '下载安卓安装包，再用数据线或网盘传到手机上安装',
};

/** 首次安装前的权限提醒（PRD §7 第 1 条：不给提示，用户会以为装坏了）。 */
export const INSTALL_PERMISSION_NOTE = '首次安装需允许「安装未知应用」';

/**
 * 两种来源的详细步骤（唯一一份，两个消费方）：
 *   ① 「我 → 安装应用程序」展开后的步骤；
 *   ② 设置页里「iOS 推送要先装到主屏幕」那条说明的就地展开。
 * 写成第二份之后必然漂移（一处改了步骤名、另一处没改，用户在两个页面看到两套说法），
 * 所以文案放这里（纯常量，node 自测也能读），页面只负责排版。
 *
 * 文案里每一句都是系统菜单里的真实路径，不是概括：「分享」→「添加到主屏幕」→
 * 「添加」是 iOS Safari 的原文；微信的「在浏览器打开」在 iOS 上叫「在 Safari 中打开」。
 */
export const INSTALL_TIPS: Record<'ios' | 'wechat', string> = {
  // 🔴 iOS 上「装到主屏幕」不只是好不好看的问题：iOS 16.4 的网页推送**只在
  // 主屏幕应用里**可用，Safari 标签页里连权限都拿不到。不写这句，用户会以为推送坏了。
  ios: '本版没有 iOS 客户端，安卓安装包在 iPhone / iPad 上装不了。想把它当 App 用：点底部「分享」→「添加到主屏幕」→「添加」；装好后从桌面图标打开就是全屏，也只有这样装好之后才能收到新消息通知（iOS 16.4 以上）。',
  // 安卓微信的菜单叫「在浏览器打开」，iOS 微信叫「在 Safari 中打开」——两个名字都写出来，
  // 否则 iPhone 用户会去菜单里找一个不存在的那一项。
  wechat:
    '微信内置浏览器不允许下载安装安卓应用。请点右上角「…」，选「在浏览器打开」（iPhone 上是「在 Safari 中打开」），在浏览器里再点一次「安装应用程序」就能下载。',
};

// ─────────────────────── 下载地址：同源判定 ───────────────────────

/**
 * 点「下载」之后该做什么。三种结果，**没有第四种**（不许出现点了没反应的按钮）：
 *
 *   direct  跳过去就能下载
 *   copy    不许直接跳，改为展开「可复制地址」面板
 *   missing 拿不到地址（latest.json 取不到 / 字段为空）→ 展开兜底面板 + 重试
 *
 * 🔴 `copy` 这一格是 PRD Q1 的落点，但它**只对会坏的那一类人生效**（见
 *    DownloadContext）。判据错放方向的代价是两种：
 *      · 老壳里直接跳同源地址 → 老壳的 `shouldOverrideUrlLoading` 对
 *        「同 scheme + host + port」返回 false（留在 WebView），而它**没有
 *        DownloadListener** —— 同源 .apk 点下去的表现是「什么都没发生」
 *        （Android 7–9 尤其明显）。这是真坏。
 *      · 真浏览器里为了同源而改成复制面板 → 用一个能点的下载换一次手抄地址。
 *        Chrome 遇到 `application/vnd.android.package-archive` 本来就不渲染、
 *        直接落盘。这是纯损失。
 *    所以判据要按上下文分开，不能一刀切。
 */
export type DownloadPlan =
  | { kind: 'direct'; url: string }
  | { kind: 'copy'; url: string }
  | { kind: 'missing'; url: '' };

/**
 * 谁在点这个下载。**这个参数不是风格问题，是判据本身**：
 *
 *   browser   真浏览器（手机 Chrome / 夸克 / 系统浏览器 / 桌面浏览器）。
 *             同源 APK 链接照常能下，一律 direct。
 *   oldShell  安卓老壳（0.20.4 的 WebView）。同源链接会被它留在 WebView 里、
 *             再被那个静默吞异常的 DownloadManager 吃掉，所以同源必须转 copy。
 *
 * 新壳（newShell）不在这套里：它走原生下载器（`nativeStartUpdate()`），
 * 根本不产生 URL 跳转，也就没有「copy 还是 direct」这个问题。
 */
export type DownloadContext = 'browser' | 'oldShell';

/**
 * 判定下载地址要怎么用。
 *
 * @param url          服务端 `latest.json` 里的 `url`（网页端**不硬编码**下载地址）
 * @param pageOrigin   当前页面的 origin（`location.origin`）
 * @param context      谁在点（见 DownloadContext）—— 只有 `oldShell` + 同源才转复制面板
 * @param pageProtocol 当前页面的协议，仅用于把协议相对地址（`//host/x.apk`）补全
 *
 * 判不出 origin 时（老内核没有 URL 构造器 / 地址本身不合法）两种上下文都返回 `copy`：
 * 连地址都解析不出来，跳过去必然是死链，而「给一个能复制的地址」在任何环境里都成立。
 */
export function resolveDownloadPlan(
  url: string,
  pageOrigin: string,
  context: DownloadContext,
  pageProtocol: string = 'https:',
): DownloadPlan {
  const raw = typeof url === 'string' ? url.trim() : '';
  if (raw === '') return { kind: 'missing', url: '' };

  const absolute = raw.indexOf('//') === 0 ? pageProtocol + raw : raw;

  let targetOrigin = '';
  try {
    targetOrigin = new URL(absolute, pageOrigin + '/').origin;
  } catch {
    return { kind: 'copy', url: absolute };
  }

  // 真浏览器：同源异源都能下，直接跳 —— 复制面板在这里是纯损失。
  if (context === 'browser') return { kind: 'direct', url: absolute };

  // 老壳：同源（含相对地址）会被 WebView 留在里面并静默失败，必须走「可复制地址」。
  if (targetOrigin === pageOrigin) return { kind: 'copy', url: absolute };
  return { kind: 'direct', url: absolute };
}

/** 当前页面的 origin（同源判定要用）。取不到返回空串。 */
export function pageOrigin(env: InstallWindowLike | null = defaultInstallEnv()): string {
  if (!env) return '';
  try {
    const loc = env.location;
    if (loc && typeof loc.origin === 'string') return loc.origin;
  } catch {
    // location 被代理 / 读不到：当成空，调用方会落到「判不出 origin」的保守分支
  }
  return '';
}

/** 当前页面的协议（把协议相对地址补全用）。取不到按 https 处理。 */
export function pageProtocol(env: InstallWindowLike | null = defaultInstallEnv()): string {
  if (!env) return 'https:';
  try {
    const loc = env.location;
    if (loc && typeof loc.protocol === 'string' && loc.protocol !== '') return loc.protocol;
  } catch {
    // 同上
  }
  return 'https:';
}

/**
 * 「iOS 上，网页推送必须先装到主屏幕」这个前提现在是否成立。
 *
 * 依据是 WebKit 的规则：iOS / iPadOS 16.4 起有了 Web Push，但**只对主屏幕应用生效** ——
 * 停在 Safari 标签页里的站点连通知权限都申请不到。这不是我们没做好，是系统限制，
 * 所以设置页必须解释清楚，否则用户只会看到「不支持」并以为推送坏了。
 *
 * 判据刻意**不用** UA 直接猜能力，只回答「要不要提示用户去安装」这一件事：
 *   · 微信（X5）→ false（该说的是「在浏览器打开」，那句话在安装入口里）；
 *   · iOS 且不在主屏幕应用里 → true；
 *   · 安卓 / 桌面 → false（那边的推送与安装无关，写这句纯属噪音）。
 */
export function needsHomeScreenInstallForPush(env: InstallWindowLike | null = defaultInstallEnv()): boolean {
  return detectPlatform(env) === 'ios' && !isStandalone(env);
}
