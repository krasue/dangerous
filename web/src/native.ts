// Android 容器桥接（v0.16.0）。
//
// 普通浏览器里 window.DangerousNative 不存在，本文件所有导出都是安全的空操作，
// 因此网页端行为完全不变。安卓 WebView 容器会注入这个对象。
//
// 兼容性铁律：不使用 crypto.randomUUID / Array.prototype.at / structuredClone /
// Object.hasOwn / String.replaceAll / AbortSignal.timeout 等未 polyfill 的新 API；
// 不使用可选链与空值合并之外的 ES2020 语法（TS 会按 es2017 目标转译）。

declare global {
  interface Window {
    DangerousNative?: {
      setToken?: (token: string) => void;
      clearToken?: () => void;
      openSettings?: () => void;
      saveFile?: (base64: string, filename: string) => void;
      /** v0.17.0：同步当前网页主题，让原生状态栏底色与图标明暗跟着换。 */
      setTheme?: (theme: string) => void;
    };
    /** 原生物理返回键会调用它；返回 true 表示网页已消费（弹掉一个二级页）。 */
    __dangerousBack?: () => boolean;
  }
}

/** 当前是否运行在安卓原生容器内。 */
export function inAndroidApp(): boolean {
  return typeof window !== 'undefined' && !!window.DangerousNative;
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
