// 「要不要提醒用户开通知」的判据与文案（v0.44.0）。
//
// 背景：生产库 `push_subscriptions` 是 0 条 / 0 个账号 —— 推送功能做完了，但
// 没有一个人订阅。原因是「设置 → 新消息推送」藏在二级页里，用户根本想不到去点。
// 所以需要一个**入口提醒**。而提醒这件事做错的代价比不做更大：
//
//   · 一进页面就弹权限框（没有用户手势）→ Chrome 静默降级甚至拉黑该域名，
//     用户以后连手动开都开不了。**所以本模块只回答「该不该显示一条提醒」，
//     权限申请永远是用户点击之后才发生的事**（见 push.ts 的 enablePush）。
//   · 已经开了还天天提醒 → 纯打扰。
//   · 被浏览器拒了还给一个「开启」按钮 → 点了必然失败，等于假按钮。
//
// 本模块刻意**纯函数**、不 import React、不 import api：判据与文案都能被
// `web/scripts/push-entry.selftest.ts` 在 node 里逐格跑（五态每一种都有向量）。
// 读真实宿主的那一步在 push.ts 的 readPushNoticeFacts()，这里只做决策。
import type { InstallPlatform } from './install';

/**
 * 提醒的三种呈现。产品要求的「五态」在输入侧展开（permission / 订阅 / 平台 /
 * 服务端能力），在输出侧收敛成三种 —— 因为「不显示」的那些态在界面上没有区别。
 *
 *   hidden  已订阅 / 环境不支持 / 微信 / iOS 没装到主屏幕 / 服务端关着 → 什么都不显示
 *   enable  可以点：「开启通知」，点了就地订阅
 *   denied  被浏览器拦住了：只显示怎么改，**不给按钮**
 */
export type PushNoticeState = 'hidden' | 'enable' | 'denied';

/**
 * 决策所需的全部事实。每一项都由调用方（push.ts 的 readPushNoticeFacts）从真实
 * 宿主读出来，本模块不碰任何全局对象 —— 这样才能在 node 里造出本机浏览器永远
 * 复现不出来的组合（微信 UA + 三件套齐全、iOS 标签页 + 权限被拒…）。
 */
export interface PushNoticeFacts {
  /** pushSupported()：serviceWorker + PushManager + Notification 三件套齐全。 */
  supported: boolean;
  /** detectPlatform()：区分微信（X5 里订阅必然失败，不该提醒）。 */
  platform: InstallPlatform;
  /** isStandalone()：iOS 只有主屏幕应用里才拿得到通知权限。 */
  standalone: boolean;
  /** Notification.permission 的三值。残留的 'default' 表示「还没问过」。 */
  permission: 'default' | 'granted' | 'denied';
  /** 本机是否已有 PushSubscription —— 有就是「已经在收推送」，不必提醒。 */
  subscribed: boolean;
  /** 服务端 enabled 且下发了公钥。false 时点了必然失败，不提醒。 */
  serverEnabled: boolean;
}

/**
 * 五态 → 三呈现。判据顺序是刻意的，每一格都对应一类真机上会遇到的用户：
 *
 * | 顺序 | 条件                                  | 结果    | 为什么排在这里 |
 * |------|---------------------------------------|---------|----------------|
 * | 1    | 微信（X5）                            | hidden  | X5 里订阅必然失败；该说的是「在浏览器打开」，那句话在安装入口里 |
 * | 2    | 三件套不全（含老 WebView / 火狐）      | hidden  | 提醒也无从开起 |
 * | 3    | 服务端没启用推送 / 没公钥              | hidden  | 点了必然失败 |
 * | 4    | 已有订阅                              | hidden  | **已经开了，绝不打扰** |
 * | 5    | iOS 且不在主屏幕应用里                 | hidden  | 现在点也拿不到权限；解释在设置页那条「先装到主屏幕」里，不在这里重复 |
 * | 6    | permission === 'denied'               | denied  | 只能教怎么改，给按钮就是假按钮 |
 * | 7    | 其余（default，或 granted 但没订阅）   | enable  | 唯一需要提醒的那一格 |
 *
 * 第 4 格必须早于第 5、6 格：iOS 主屏幕应用里已经订阅成功的人，不该因为
 * 「display-mode 读不到」之类的边角被判成需要提醒。
 */
export function pushNoticeState(facts: PushNoticeFacts): PushNoticeState {
  if (facts.platform === 'wechat') return 'hidden';
  if (!facts.supported) return 'hidden';
  if (!facts.serverEnabled) return 'hidden';
  if (facts.subscribed) return 'hidden';
  if (facts.platform === 'ios' && !facts.standalone) return 'hidden';
  if (facts.permission === 'denied') return 'denied';
  return 'enable';
}

// ─────────────────────── 文案 ───────────────────────
//
// 三条硬约束写进文案本身（而不是靠代码兜）：
//   1. 不承诺必达 —— 写「能不能真收到还取决于系统通知开关和厂商省电策略」。
//      推送在国产安卓上被杀后台是常态，承诺「一定提醒你」是在骗人。
//   2. 不暗示会自动弹权限框 —— 明说「只有你点这一下的时候才会申请」。
//   3. 失败如实说 —— 错误文案直接用 enablePush() 抛出来的那句人话，不吞不美化。

/** 「开启通知」那一行的左侧主文案。 */
export const PUSH_NOTICE_LABEL = '开启通知';

/** 右侧短标签（`.menu-row .val` 会被 label 挤，只放四个字）。 */
export const PUSH_NOTICE_VALUE = '点此开启';

/** 提醒下方的解释（一行小字）。这就是产品要的那句「有新版本或新消息时提醒你」。 */
export const PUSH_NOTICE_HINT =
  '开启后，有新版本或新消息时提醒你。只有你点这一下的时候才会弹出系统的权限询问，不会自己弹；能不能真收到还取决于系统的通知开关和厂商的省电策略。';

/** 被浏览器拒绝时那一行的主文案（静态行，不可点）。 */
export const PUSH_NOTICE_DENIED_LABEL = '通知被浏览器拦住了';

/** 被浏览器拒绝时右侧的短标签。 */
export const PUSH_NOTICE_DENIED_VALUE = '需手动允许';

/** 开启成功后就地确认一句（提醒本身消失，这句是一次性回执）。 */
export const PUSH_NOTICE_DONE = '已开启。之后有新版本或新消息时会提醒你，可以在「设置 → 新消息推送」里关掉。';

/**
 * 权限被拒后「去哪里改」。按平台给**真实存在**的路径：
 *   · iOS：主屏幕应用的通知权限在系统设置里（不是在 Safari 的站点设置里）；
 *   · 安卓 Chrome：站点设置藏在三级菜单；
 *   · 桌面 Chrome / Edge：地址栏左侧图标 → 网站设置。
 * 微信走不到这里（pushNoticeState 第 1 格就返回 hidden），但也给一句兜底，
 * 免得以后有人把判据顺序改了却忘了改文案。
 */
export function pushDeniedFixHint(platform: InstallPlatform): string {
  switch (platform) {
    case 'ios':
      return '到 iPhone / iPad 的「设置 → 通知 → 危险」里允许通知，然后回到这里重试。';
    case 'chromium':
      return '点地址栏左侧的图标 →「网站设置」→ 把「通知」改成「允许」，然后刷新页面重试；安卓 Chrome 是「⋮ → 设置 → 网站设置 → 通知」。';
    default:
      return '到这个浏览器的站点设置里把「通知」改成「允许」，然后刷新页面重试。';
  }
}
