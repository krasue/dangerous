// Android 容器桥接（v0.16.0 / v0.46.0）。
//
// 普通浏览器里 window.DangerousNative 不存在，本文件所有导出都是安全的空操作，
// 因此网页端行为完全不变。安卓 WebView 容器会注入这个对象。
//
// 🔴 v0.46.0 的分工：本文件只做**桥**（调一下、失败就算了），不做语义。
//    「这是新壳还是老壳」「有没有新版本」「按钮上写什么」全在 install.ts 与
//    app-update.ts 里（纯函数，node 可测）。桥里塞判断的后果是：真机联调时
//    没人能确定某一格到底是谁算错的。
//
// 兼容性铁律：不使用 crypto.randomUUID / Array.prototype.at / structuredClone /
// Object.hasOwn / String.replaceAll / AbortSignal.timeout 等未 polyfill 的新 API；
// 不使用可选链与空值合并之外的 ES2020 语法（TS 会按 es2017 目标转译）。
// 本文件也**不 import 任何运行期模块**（只 import type），这样 install.ts /
// app-update.ts 的自测在 node 里跑时不会被它牵进来。
import type { ClientBridgeLike } from './install';

declare global {
  interface Window {
    DangerousNative?: {
      setToken?: (token: string) => void;
      clearToken?: () => void;
      openSettings?: () => void;
      saveFile?: (base64: string, filename: string) => void;
      /** v0.17.0：同步当前网页主题，让原生状态栏底色与图标明暗跟着换。 */
      setTheme?: (theme: string) => void;
      /**
       * v0.46.0：客户端自报身份。返回对象或 JSON 字符串：
       * `{ versionCode, versionName, canSelfUpdate }`。
       * **老壳（0.20.4）没有这个方法** —— 它是「能不能应用内更新」的唯一判据。
       */
      getClientInfo?: () => unknown;
      /** v0.46.0：立刻向服务端核一次版本（结果通过 __dangerousUpdate 回调上报）。 */
      checkUpdate?: () => void;
      /**
       * v0.46.0：下载并安装。约定是**幂等**的：
       *   · 没下过 → 开始下载；
       *   · 暂停过 → 接着下；
       *   · 已下好且校验通过 → 直接唤起系统安装器。
       * 这样「七态」里除了「已是最新」以外的每个可点状态都只有这一个动作。
       */
      startUpdate?: () => void;
      /** v0.46.0：当前下载状态（对象或 JSON 字符串，字段见 app-update.normalizeUpdateState）。 */
      getUpdateState?: () => unknown;
    };
    /** 原生物理返回键会调用它；返回 true 表示网页已消费（弹掉一个二级页）。 */
    __dangerousBack?: () => boolean;
    /**
     * v0.46.0：原生层把下载进度 / 状态**推进**网页的入口（全局回调，由原生调用）。
     *
     * 🔴 原生可能在页面加载完成之前就调它（下载是在壳里跑的，切页面不打断），
     *    所以本文件在**模块求值时**就把这个函数挂上，而不是等某个组件挂载。
     *    同时支持多个订阅者：后注册的不会覆盖前一个。
     */
    __dangerousUpdate?: (payload: unknown) => void;
  }
}

/** 更新状态订阅者。参数是原生推来的原文（由调用方用 normalizeUpdateState 规范化）。 */
export type ClientUpdateListener = (payload: unknown) => void;

/**
 * 所有订阅者。用数组而不是单个回调：检查更新页、全局弹窗、「我」页可能同时都在听。
 * 后来者覆盖前一个的写法会让「先挂载的那个」永远收不到进度，而它的按钮会一直停在
 * 「下载中 0%」—— 这种坏法在真机上极难定位。
 */
const updateListeners: ClientUpdateListener[] = [];

/**
 * 把原生推来的状态分发给所有订阅者。
 *
 * 单个订阅者抛错必须吞掉：这里跑在**原生调用栈**里，异常会变成 WebView 的 JS 错误
 * 弹窗（debug 版）或者静默中断后续订阅者。
 */
function dispatchUpdate(payload: unknown): void {
  for (let i = 0; i < updateListeners.length; i++) {
    try {
      updateListeners[i](payload);
    } catch {
      // 订阅方自己的错，不影响别人
    }
  }
}

/**
 * 模块求值即挂载全局回调（**早于任何组件渲染**）。
 *
 * 不放在函数里等调用方记得调：原生那边一旦在挂载之前推来「下载完成」，
 * 那一条就永久丢失，用户会看到「下载完成」的通知但页面里的按钮还是「下载中」。
 */
function attachUpdateBridge(): void {
  if (typeof window === 'undefined') return;
  try {
    window.__dangerousUpdate = dispatchUpdate;
  } catch {
    // window 被冻结 / 代理：最坏情况是收不到推送，页面其余功能不受影响
  }
}

attachUpdateBridge();

/** 取桥对象；不存在（普通浏览器）时返回 undefined。 */
function bridge(): ClientBridgeLike | undefined {
  if (typeof window === 'undefined') return undefined;
  const n = window.DangerousNative;
  if (!n) return undefined;
  return n as unknown as ClientBridgeLike;
}

/** 当前是否运行在安卓原生容器内（**只看对象在不在**，不代表能力齐备）。 */
export function inAndroidApp(): boolean {
  return bridge() !== undefined;
}

/**
 * 客户端自报身份的原文。老壳 / 浏览器 / 桥抛错 → null。
 *
 * 规范化（`normalizeClientInfo`）在 install.ts：那里要在 node 自测里跑同一套判据，
 * 所以语义放在纯函数里，本文件不重复实现一遍。
 */
export function nativeGetClientInfoRaw(): unknown {
  const n = bridge();
  if (!n || typeof n.getClientInfo !== 'function') return null;
  try {
    return n.getClientInfo();
  } catch {
    return null;
  }
}

/**
 * 触发一次原生侧的版本检查。
 * @returns 是否真的发起（老壳 / 浏览器 → false，调用方退回「查网页版本」那条路）
 */
export function nativeCheckUpdate(): boolean {
  const n = bridge();
  if (!n || typeof n.checkUpdate !== 'function') return false;
  try {
    n.checkUpdate();
    return true;
  } catch {
    return false;
  }
}

/**
 * 下载并安装（幂等，语义见 Window.DangerousNative.startUpdate 的注释）。
 * @returns 是否真的发起；false 时调用方必须给出别的出路（不能留一个点了没反应的按钮）
 */
export function nativeStartUpdate(): boolean {
  const n = bridge();
  if (!n || typeof n.startUpdate !== 'function') return false;
  try {
    n.startUpdate();
    return true;
  } catch {
    return false;
  }
}

/** 当前下载状态的原文；拿不到 → null。 */
export function nativeGetUpdateStateRaw(): unknown {
  const n = bridge();
  if (!n || typeof n.getUpdateState !== 'function') return null;
  try {
    return n.getUpdateState();
  } catch {
    return null;
  }
}

/**
 * 订阅原生推来的更新状态。
 *
 * @param listener 收到的是**原文**（对象或 JSON 字符串），用 app-update.ts 的
 *                 `normalizeUpdateState()` 规范化之后再进 state。
 * @returns 退订函数。组件卸载必须调它，否则切页面会累积一堆指向已卸载组件的回调。
 */
export function onUpdate(listener: ClientUpdateListener): () => void {
  if (typeof listener !== 'function') return function () {};
  updateListeners.push(listener);
  return function () {
    const at = updateListeners.indexOf(listener);
    if (at >= 0) updateListeners.splice(at, 1);
  };
}

/** 登录 / 登出后把 token 同步给原生层（原生存 Keystore 并据此启动推送服务）。 */
export function nativeSetToken(token: string | null): void {
  if (typeof window === 'undefined') return;
  const n = window.DangerousNative;
  if (!n) return;
  try {
    if (token && n.setToken) n.setToken(token);
    else if (!token && n.clearToken) n.clearToken();
  } catch {
    // 桥接失败不能阻断网页自身的登录流程。
  }
}

/** 打开原生设置页（服务器地址 / 消息通知 / 后台保活）。 */
export function nativeOpenSettings(): void {
  const n = typeof window !== 'undefined' ? window.DangerousNative : undefined;
  if (!n || !n.openSettings) return;
  try {
    n.openSettings();
  } catch {
    // 原生页拉不起来时静默失败，网页仍可用。
  }
}

/**
 * 安装物理返回键处理器，返回 cleanup 供 useEffect 卸载时调用。
 * 原生层优先走这里；旧 dist 没有这个属性时，原生会兜底点击 .sub-back。
 */
export function installBackHandler(handler: () => boolean): () => void {
  if (typeof window === 'undefined') return function () {};
  window.__dangerousBack = handler;
  return function () {
    if (window.__dangerousBack === handler) delete window.__dangerousBack;
  };
}

/**
 * 把 Blob 交给原生保存。Android WebView 不支持 blob: + a.download，
 * 返回 true 表示已由原生接管，调用方不要再走浏览器下载路径。
 */
export function nativeSaveBlob(blob: Blob, filename: string): boolean {
  const n = typeof window !== 'undefined' ? window.DangerousNative : undefined;
  if (!n || !n.saveFile) return false;
  try {
    const reader = new FileReader();
    reader.onload = function () {
      const result = reader.result;
      if (typeof result !== 'string') return;
      const comma = result.indexOf(',');
      if (comma < 0) return;
      try {
        if (n.saveFile) n.saveFile(result.slice(comma + 1), filename);
      } catch {
        // 保存失败不影响页面。
      }
    };
    reader.readAsDataURL(blob);
    return true;
  } catch {
    return false;
  }
}

/**
 * v0.17.0：把当前生效主题同步给安卓容器，让它调整状态栏底色与图标明暗。
 * 普通浏览器无此对象，是空操作；旧版 App 没有该方法时同样静默跳过。
 */
export function nativeSetTheme(theme: 'light' | 'dark'): void {
  const n = typeof window !== 'undefined' ? window.DangerousNative : undefined;
  if (!n || !n.setTheme) return;
  try {
    n.setTheme(theme);
  } catch {
    // 桥接失败不能阻断网页换肤。
  }
}
