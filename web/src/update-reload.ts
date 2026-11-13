// 「催一下 Service Worker，然后重载页面」（v0.44.0）。
//
// 这段逻辑原本只写在 pages/sub/UpdatePage.tsx 的 handleUpdate 里。v0.44.0 加了
// 全局更新横幅，两处都要「点一下就更新」，所以抽到这里 —— **一份实现，两个调用方**。
// 复制粘贴两份的后果很具体：将来只改了其中一处（比如加上 waitUntil 或超时语义），
// 另一处就变成「点了没反应」的老代码，而这种偏差没人会去比对。
//
// 行为约定（与 UpdatePage 原实现逐条一致）：
//   1. 先落「刚点过更新」的标记 —— 重载后要靠它判断「刷新了还是旧版本」，进而给出手动步骤；
//   2. 让所有已注册的 SW 查一次更新，**每一步最多等 3 秒**：不让 SW 把用户钉在页面上；
//   3. reload。reload 抛错（极少数 WebView 会拦）就直接返回，调用方恢复按钮即可。
//
// 🔴 本项目的 sw.js **没有缓存层**（见 web/public/sw.js 文件头）：v0.44.0 起它有一个
//    fetch handler，但只做透传（`respondWith(fetch(req))`），一个 caches 都不碰。
//    所以这里**不清 caches** —— 既没有可清的，清缓存也只会让下次冷启动更慢，
//    还解决不了「index.html 被中间层缓存」这类问题。
import { markReloadAttempted } from './version';

/** 单个 registration 查更新的最长等待：3 秒。超时也要往下走，不能把用户钉在这页。 */
export const SW_UPDATE_TIMEOUT_MS = 3000;

/**
 * 等 promise 落定，但最多等 ms 毫秒；成功、失败、超时都 resolve，**永不 reject**。
 *
 * 用 Promise.race 也行，但那样还得给超时那一路补 catch，这里写清楚更省事。
 */
export function settleWithin(promise: Promise<unknown>, ms: number): Promise<void> {
  return new Promise<void>((resolve) => {
    let settled = false;
    const finish = () => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve();
    };
    const timer = setTimeout(finish, ms);
    promise.then(finish, finish);
  });
}

/**
 * 让所有已注册的 Service Worker 去查一次更新。
 *
 * 任何一步失败都不影响后面的 reload：SW 只是「顺手催一下」，页面的 HTML/JS 最终
 * 由浏览器自己的 HTTP 缓存策略决定。**永不 reject**。
 */
export async function refreshServiceWorkers(): Promise<void> {
  try {
    if (typeof navigator === 'undefined' || !('serviceWorker' in navigator)) return;
    let registrations: readonly ServiceWorkerRegistration[] = [];
    try {
      registrations = await navigator.serviceWorker.getRegistrations();
    } catch {
      return;
    }
    for (let i = 0; i < registrations.length; i++) {
      let pending: Promise<unknown>;
      try {
        pending = registrations[i].update();
      } catch {
        continue; // 单个 registration 出错不影响其它，也不影响后面的 reload
      }
      await settleWithin(pending, SW_UPDATE_TIMEOUT_MS);
    }
  } catch {
    // 整个分支都失败也照样重载：SW 只是顺手催一下
  }
}

/**
 * 完整的一次「立即更新」：落标记 → 催 SW → 重载。
 *
 * **永不 reject**：调用方只需要管自己的 busy 状态，不需要 catch。
 */
export async function applyUpdateAndReload(): Promise<void> {
  // 先落标记再重载：重载后这个标签页要据此判断「刷过了还是旧版本」。
  markReloadAttempted();
  try {
    await refreshServiceWorkers();
  } catch {
    // refreshServiceWorkers 自己已经兜底了，这里只是双保险
  }
  try {
    window.location.reload();
    // reload 之后通常不会再往下走；万一是被内核拦下的（极少数 WebView），
    // 至少让调用方恢复按钮，用户可以再试一次。
  } catch {
    // 忽略
  }
}
