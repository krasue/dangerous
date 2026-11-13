// Web Push 客户端（v0.14.0）。
//
// 只负责「这台浏览器要不要收推送」：注册 Service Worker、申请权限、subscribe、
// 把订阅上报给服务端。通知怎么显示、点了去哪，全在 public/sw.js 里。
//
// 兼容性说明（务必保留）：
//   - 能力探测必须逐项做，不能只看 PushManager：iOS 11–16.3 有 Service Worker
//     但没有 PushManager，安卓老 WebView 可能三者都缺。
//   - 只用同步风格的 `register` + `await`，不用 async/await 之外的语法糖；
//     这里没有用任何 es2017 之后的内置方法（没有 .at / replaceAll / randomUUID）。
import { api, getDeviceKey } from './api';
import { detectPlatform, isStandalone } from './install';
import type { PushNoticeFacts } from './push-entry';

export interface PushConfig {
  enabled: boolean;
  public_key: string;
  subscriptions: number;
}

export type PushStatus = 'unsupported' | 'server_disabled' | 'denied' | 'on' | 'off';

/** 这个浏览器是否具备 Web Push 三件套。 */
export function pushSupported(): boolean {
  if (typeof window === 'undefined' || typeof navigator === 'undefined') return false;
  return 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window;
}

/**
 * base64url → Uint8Array。
 *
 * 不用 atob 直接吃的标准 base64 是因为浏览器给的 applicationServerKey 是无填充
 * 的 base64url（`-` `_` 代替 `+` `/`，且末尾没有 `=`）。少一步还原，subscribe
 * 会抛 DOMException: InvalidAccessError，且错误信息完全不提编码问题。
 */
export function decodeBase64URL(input: string): Uint8Array {
  const normalized = input.replace(/-/g, '+').replace(/_/g, '/');
  const pad = normalized.length % 4 === 0 ? '' : '===='.slice(normalized.length % 4);
  const raw = atob(normalized + pad);
  const out = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i += 1) {
    out[i] = raw.charCodeAt(i);
  }
  return out;
}

/** 取服务端能力（是否启用 + 浏览器需要的那把公钥）。 */
export function getPushConfig(): Promise<PushConfig> {
  return api<PushConfig>('/push/config');
}

function registerWorker(): Promise<ServiceWorkerRegistration> {
  // register 幂等：已注册时只做一次更新检查，不会重复安装。
  return navigator.serviceWorker.register('/sw.js');
}

/** 当前是否已有订阅（不申请权限、不联网）。 */
export async function getSubscription(): Promise<PushSubscription | null> {
  if (!pushSupported()) return null;
  try {
    const reg = await navigator.serviceWorker.getRegistration('/');
    if (!reg) return null;
    return await reg.pushManager.getSubscription();
  } catch {
    return null;
  }
}

/** 把订阅上报给服务端（幂等 upsert）。 */
async function postSubscription(sub: PushSubscription): Promise<void> {
  const json = sub.toJSON();
  await api('/push/subscribe', {
    method: 'POST',
    body: JSON.stringify({
      endpoint: json.endpoint,
      keys: {
        p256dh: json.keys && json.keys.p256dh ? json.keys.p256dh : '',
        auth: json.keys && json.keys.auth ? json.keys.auth : '',
      },
      // 带上 device_key：服务端据此跳过「这台设备此刻明确在线」的推送。
      device_key: getDeviceKey(),
    }),
  });
}

/** 开启推送。失败时抛错（错误文案直接给用户看）。 */
export async function enablePush(): Promise<void> {
  if (!pushSupported()) {
    throw new Error('此浏览器不支持网页推送');
  }
  const cfg = await getPushConfig();
  if (!cfg.enabled || !cfg.public_key) {
    throw new Error('服务端未启用推送');
  }
  const perm = await Notification.requestPermission();
  if (perm !== 'granted') {
    throw new Error(perm === 'denied' ? '通知权限被拒绝，请在浏览器设置里允许本站通知' : '未获得通知权限');
  }
  const reg = await registerWorker();
  // 首次安装时 register() 会立刻 resolve，但 worker 可能还在 installing ——
  // 此时 pushManager.subscribe 直接抛
  // "Subscription failed - no active Service Worker"。
  // `ready` 会等到「有 worker 处于 active 并接管本页」，这才是能订阅的时机。
  // 这个坑只在「第一次开启」时出现，也就是绝大多数用户的第一次点击。
  const ready = await navigator.serviceWorker.ready;
  const key = decodeBase64URL(cfg.public_key);
  let sub = await ready.pushManager.getSubscription();
  if (!sub) {
    try {
      sub = await ready.pushManager.subscribe({
        userVisibleOnly: true,
        applicationServerKey: key as unknown as BufferSource,
      });
    } catch (e) {
      // 浏览器的内部错误是英文长句，直接给用户看等于没给信息。
      // 这里按关键字翻成人话，原文留在 console 里供排查。
      const detail = e instanceof Error ? e.message : String(e);
      if (typeof console !== 'undefined' && console.warn) {
        console.warn('push subscribe failed:', detail);
      }
      throw new Error(friendlySubscribeError(detail));
    }
  }
  await postSubscription(sub);
  void reg;
}

/** 把浏览器的英文报错翻成一句用户能照着做的话。 */
function friendlySubscribeError(detail: string): string {
  const lower = detail.toLowerCase();
  if (lower.indexOf('permission denied') >= 0) {
    // Chrome 系在没有推送服务授权 / 系统关了通知时会这么报。
    return '浏览器拒绝了推送订阅：请检查系统的通知权限，以及浏览器的「站点设置 → 通知」。';
  }
  if (lower.indexOf('push service') >= 0) {
    return '浏览器的推送服务不可用（部分精简版 / 无谷歌服务的系统没有）。';
  }
  if (lower.indexOf('no active service worker') >= 0) {
    return '页面还没准备好，请刷新后重试。';
  }
  if (lower.indexOf('applicationServerKey') >= 0 || lower.indexOf('invalidaccess') >= 0) {
    // 只可能是服务端下发的公钥有问题，用户端无解，提示联系管理员。
    return '推送公钥无效，请联系管理员检查服务端配置。';
  }
  return '订阅失败，请刷新页面后重试。';
}

/** 关闭推送：先通知服务端摘掉订阅，再本地退订。 */
export async function disablePush(): Promise<void> {
  const reg = await navigator.serviceWorker.getRegistration('/');
  const sub = reg ? await reg.pushManager.getSubscription() : null;
  if (!sub) return;
  try {
    await api('/push/unsubscribe', {
      method: 'POST',
      body: JSON.stringify({ endpoint: sub.endpoint }),
    });
  } catch {
    // 服务端可能已经没有这条订阅了（换过账号、或已被 410 清理），
    // 这不影响本地退订，继续往下走。
  }
  await sub.unsubscribe();
}

/**
 * 打开设置页时对一次账：权限还在、订阅还在，就把订阅重报一遍。
 *
 * 必要性：endpoint 会随浏览器更新、清数据、换推送服务而失效，本地 `getSubscription`
 * 拿到的可能是服务端已删掉的那条。重报一次（ON CONFLICT 覆盖）比让用户
 * 「关掉再打开」更省事，也顺手把换账号后的归属修正回当前账号。
 */
export async function syncSubscription(): Promise<boolean> {
  if (!pushSupported() || Notification.permission !== 'granted') return false;
  const sub = await getSubscription();
  if (!sub) return false;
  try {
    await postSubscription(sub);
    return true;
  } catch {
    return false;
  }
}

/** 发一条测试通知，返回服务端投递结果。 */
export function sendTestPush(): Promise<{ sent: number; failed: number }> {
  return api<{ sent: number; failed: number }>('/push/test', { method: 'POST' });
}

/** 综合服务端能力 + 本机权限 + 订阅状态，给出界面要显示的状态。 */
export async function resolvePushStatus(cfg: PushConfig): Promise<PushStatus> {
  if (!pushSupported()) return 'unsupported';
  if (!cfg.enabled) return 'server_disabled';
  if (Notification.permission === 'denied') return 'denied';
  const sub = await getSubscription();
  return sub ? 'on' : 'off';
}

// ─────────────────── 「要不要提醒用户开通知」的事实收集（v0.44.0）───────────────────

/**
 * 当前通知权限。读不到（宿主冻结 / 属性被代理）时返回 'default'。
 *
 * 刻意**不返回** 'denied' 兜底：把「读不到」谎报成「已拒绝」，会让本来能开的
 * 用户看到一条「你去设置里改」的死说明。返回 'default' 最多多问一次，
 * 而且 requestPermission 只会在用户点击时发生 —— 多问一次不打扰。
 */
function notifyPermission(): PushNoticeFacts['permission'] {
  try {
    const state = Notification.permission;
    if (state === 'granted' || state === 'denied') return state;
    return 'default';
  } catch {
    return 'default';
  }
}

/**
 * 收集「要不要在「我」页放一条开通知的提醒」所需的全部事实。
 *
 * 决策本身在 `push-entry.ts` 的 `pushNoticeState()`（纯函数，有向量表），
 * 这里只负责把真实宿主读出来 —— 判据与读取分开，才能让 node 自测逐格跑五态。
 *
 * 失败方向一律「不提醒」：服务端能力拿不到（网络错、老服务端 404）就当作没启用。
 * 理由与哨兵、安装入口同一条：**宁可少提醒一次，也不摆一个点了必然失败的按钮**。
 * 提醒是拉新手段，不值得为它牺牲「点了就有反应」这条底线。
 */
export async function readPushNoticeFacts(): Promise<PushNoticeFacts> {
  const facts: PushNoticeFacts = {
    supported: pushSupported(),
    platform: detectPlatform(),
    standalone: isStandalone(),
    permission: notifyPermission(),
    subscribed: false,
    serverEnabled: false,
  };

  // 三件套不全时后面的网络与订阅查询都没有意义（也不该为它发请求）。
  if (!facts.supported) return facts;

  try {
    const cfg = await getPushConfig();
    // 只有 public_key 也算数：没公钥时 subscribe() 必然抛 InvalidAccessError。
    facts.serverEnabled = cfg.enabled && typeof cfg.public_key === 'string' && cfg.public_key.length > 0;
  } catch {
    // 拿不到服务端能力 → serverEnabled 保持 false → 提醒不出现（不谎报「可以开」）
    return facts;
  }

  if (!facts.serverEnabled) return facts;

  // 本机已有订阅 = 已经在收推送。判定用本地 getSubscription()：与设置页
  // resolvePushStatus() 同一判据，两处不会给出相反结论。
  facts.subscribed = (await getSubscription()) !== null;
  return facts;
}
