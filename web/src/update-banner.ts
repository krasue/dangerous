// 全局更新横幅的判据（v0.44.0）。
//
// 组件（components/UpdateBanner.tsx）只负责画，**判据全在这里**：
// 这样「什么时候该显示」可以在 node 里用假 storage 直接测，
// 不必真渲染一棵 React 树，也不必真的 await 一次网络检查。
//
// 🔴 三条硬规矩（写在这里是因为它们比实现更容易被后人改坏）：
//   1. 横幅**只是提示**：不自动跳转、不自动 reload、不抢焦点、不变更布局高度。
//      用户不点它，就什么都不该发生。
//   2. 关闭 = 本次会话不再打扰（sessionStorage：跟着这个标签页的生命周期走，
//      新开标签页/重开浏览器会重新提示一次，这是刻意的 —— 版本还在旧的时候，
//      下次打开仍该看见）。
//   3. 存储不可用（隐私模式 / 被策略禁）时**照常显示**：宁可多提示一次，
//      也不要在「读不到 storage」时把功能静默关掉。

/** sessionStorage 的键。带 dangerous. 前缀，与项目里其它键（dangerous.theme 等）一致。 */
export const UPDATE_BANNER_DISMISS_KEY = 'dangerous.update.banner_dismissed';

/** `Storage` 里我们用到的两个方法（自测里用假对象注入）。 */
export interface BannerStorageLike {
  getItem: (key: string) => string | null;
  setItem: (key: string, value: string) => void;
}

/** 横幅要不要显示所需的最少信息（VersionSnapshot 天然满足）。 */
export interface BannerSnapshotLike {
  /** 服务端版本是否与本机构建版本不一致。 */
  newer: boolean;
  /** 服务端版本号，形如 v0.44.0。 */
  serverVersion: string;
}

/**
 * 取浏览器 sessionStorage；不可用（隐私模式 / 非浏览器环境）返回 null。
 * 读取本身也可能抛（部分浏览器的隐私策略），所以整段包 try/catch。
 */
export function browserSessionStorage(): BannerStorageLike | null {
  try {
    if (typeof window === 'undefined' || !window.sessionStorage) return null;
    return window.sessionStorage;
  } catch {
    return null;
  }
}

/** 本次会话里是否已经关掉过横幅。读不到 storage 时按「没关过」处理。 */
export function isUpdateBannerDismissed(storage: BannerStorageLike | null): boolean {
  if (!storage) return false;
  try {
    return storage.getItem(UPDATE_BANNER_DISMISS_KEY) === '1';
  } catch {
    return false;
  }
}

/** 记一次「用户关掉了横幅」。写不进去也不影响本次渲染（组件自己还有一份 state）。 */
export function dismissUpdateBanner(storage: BannerStorageLike | null): void {
  if (!storage) return;
  try {
    storage.setItem(UPDATE_BANNER_DISMISS_KEY, '1');
  } catch {
    // QuotaExceededError / 隐私模式：忽略，只是下次还会提示
  }
}

/**
 * 现在该不该显示更新横幅。
 *
 * 只认「检查成功且版本不一致」这一种情况：
 *   · snapshot 为 null（还没检查 / 检查失败）→ 不显示。拿不到版本号时谎报「有新版本」
 *     比不报更糟，用户点一下只会重载出一个一模一样的页面。
 *   · serverVersion 为空串 → 不显示（服务端没给版本号时无从显示具体版本）。
 *   · 本次会话已经关过 → 不显示。
 */
export function shouldShowUpdateBanner(
  snapshot: BannerSnapshotLike | null,
  storage: BannerStorageLike | null,
): boolean {
  if (!snapshot || !snapshot.newer) return false;
  if (typeof snapshot.serverVersion !== 'string' || snapshot.serverVersion === '') return false;
  return !isUpdateBannerDismissed(storage);
}
