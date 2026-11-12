/**
 * 微信内置浏览器的 A/B 结论常量与 UA 解析（ARCH-AV §2.8.5）。
 *
 * 🔴 这个文件**只**回答两件事：
 *   1. 「现在是不是微信内置浏览器」+「iOS 版本是多少」（事实）；
 *   2. 「微信里这三个维度到底能不能用」（产品结论，由真机实测得出）。
 *
 * 它**不做**任何探测、不读任何设备状态 —— 那是 probe.ts 的事。
 * 判定叠加与文案叠加都只在 pipeline.ts 里做，别在这里顺手改结论。
 */

/** 三个维度各自一个结论，禁止压成一个布尔。 */
export type WechatBranch = 'A' | 'B';

/**
 * 微信真机实测的 A/B 结论。
 *
 * `'B'` = 拦截（该维度在微信内不可用），`'A'` = 放行。
 *
 * 🔴 默认全 `'B'`（PRD §13.3 W1 从架构稿的 `'A'` 改为 `'B'`）：
 * 微信 X5 / iOS WKWebView 在微信内的 WebRTC 与 MediaRecorder 实测不通，
 * 让用户「点进去再失败」比「当场告诉他去浏览器打开」差得多。
 *
 * 🔴 三个维度**独立**：录音（MediaRecorder）与通话（getUserMedia +
 * RTCPeerConnection）是两套 API，真机上可能「录音能用、通话不能用」。
 * 所以这是一个对象字面量（仍然只改一处），不是三个散落的常量，也不是一个布尔。
 *
 * 填值前提（未满足前不要动）：真机实测 + 至少一台 Android 微信 + 一台 iOS 微信。
 */
export const AV_WECHAT_BRANCH: { voiceMsg: WechatBranch; voiceCall: WechatBranch; videoCall: WechatBranch } = {
  voiceMsg: 'B',
  voiceCall: 'B',
  videoCall: 'B',
};

/** 三个维度的键，供 pipeline 遍历（顺序与界面一致：语音消息 / 语音通话 / 视频通话）。 */
export const AV_DIMS = ['voiceMsg', 'voiceCall', 'videoCall'] as const;
export type AvDim = (typeof AV_DIMS)[number];

/** 微信内置浏览器的 UA 标记。QQ 浏览器 / 企业微信也带 MicroMessenger，一并识别。 */
export function isWeChat(ua: string = defaultUserAgent()): boolean {
  return /MicroMessenger/i.test(ua);
}

function defaultUserAgent(): string {
  if (typeof navigator === 'undefined') return '';
  return navigator.userAgent || '';
}

/**
 * 解析 iOS 版本号（`[major, minor]`），取不到返回 `null`。
 *
 * ✅ **解决的**：iPadOS 13+ 的 Safari 默认发桌面版 UA（`Macintosh; Intel Mac OS X`），
 *    只看 `/iPhone|iPad/` 会把 iPad 判成 macOS。用 `maxTouchPoints > 1` +
 *    UA 含 `Macintosh` 可以**认对平台**（触摸屏 Mac 目前不存在）。
 *
 * ❌ **没解决的（已知未解决，不是遗漏）**：认对平台之后**版本仍然取不到**。
 *    桌面版 UA 里的 `Mac OS X 10_15_7` 是冻结值，`/OS (\d+)/` 匹配不上
 *    （`OS` 后面跟的是 `X` 而不是数字），所以这里 return null → 上层
 *    `osTooOld` 为 false → 「iOS 低于 14.3 不支持」这条硬规则**在 iPad 上
 *    fail-open**。
 *
 *    为什么不修：从 UA 里拿不到真实版本，这是 UA 的性质，不是代码缺陷。
 *
 *    **fail-open 在这里是结构上正确的**，不是「懒得修」：这条链上两个守卫的
 *    方向相反 —— UA 判断**只能上判**（说不行一定不行，说行不一定行），
 *    canary **只能下判**（真建链失败才说不行）。iPad 桌面 UA 取不到版本 →
 *    上判缺席 → 由 canary 下判兜底。而 iOS 14.2 的已知失败形态恰好是
 *    「`RTCPeerConnection` 存在但建链必失败」，这正是 canary 的设计目标。
 *    反过来写成 fail-closed（取不到版本就拒绝），所有现代 iPad（15+，绝大多数）
 *    会一起用不了通话 —— 拿一个几乎必然发生的误伤，防一个极少见的老设备。
 *
 *    **别为了「看起来完整」在这里编一个版本号出来，也别把注释写成「已兼容 iPad」。**
 */
export function iosVersion(ua: string = defaultUserAgent(), maxTouchPoints?: number): [number, number] | null {
  const m = /OS (\d+)[_.](\d+)/.exec(ua);
  const isIOSUA = /iPhone|iPad|iPod/.test(ua);
  const touch = typeof maxTouchPoints === 'number' ? maxTouchPoints : defaultMaxTouchPoints();
  const iPadDesktopUA = /Macintosh/.test(ua) && touch > 1;
  if (!m || (!isIOSUA && !iPadDesktopUA)) return null;
  return [Number(m[1]), Number(m[2])];
}

function defaultMaxTouchPoints(): number {
  if (typeof navigator === 'undefined') return 0;
  return typeof navigator.maxTouchPoints === 'number' ? navigator.maxTouchPoints : 0;
}

/**
 * iOS 最低可用版本 = 14.3（PRD 硬规则）。
 *
 * 14.2 及以下缺 WebRTC 的关键实现：`RTCPeerConnection` 存在但建链必失败，
 * 而且 `getUserMedia` 的权限语义与后续版本不同 —— 表现是「能点到、点了没声音」。
 * 所以它是**硬规则**，不能被 canary 通过推翻（canary 只能下判，不能上判）。
 */
export const IOS_MIN: [number, number] = [14, 3];

/** `version` 是否低于 `IOS_MIN`。非 iOS 一律 false（别的平台不适用这条规则）。 */
export function isIOSBelowMin(ua: string = defaultUserAgent(), maxTouchPoints?: number): boolean {
  const v = iosVersion(ua, maxTouchPoints);
  if (!v) return false;
  if (v[0] !== IOS_MIN[0]) return v[0] < IOS_MIN[0];
  return v[1] < IOS_MIN[1];
}

/**
 * 微信内「怎么办」的文案覆盖（只换行动建议，不改结论）。
 *
 * 理由（ARCH §2.8.5 (2)）：微信内被拒权限后基本没有自救路径 —— 系统设置里
 * 改了也常常不生效，因为 WebView 的授权记在微信自己那边。照抄浏览器文案
 * （「点地址栏左边的锁图标允许麦克风」）等于让用户走到死路：微信里根本没有地址栏。
 *
 * 键是**原因码**，不是维度：同一个 `perm_denied_mic` 在三个维度里的自救路径相同。
 */
export const WECHAT_HINT: Record<string, string> = {
  ok: '',
  unknown: '',
  insecure_context: '请点右上角「…」→ 在浏览器打开后重试（微信内无法换协议或信任证书）。',
  unsupported_api: '请点右上角「…」→ 在浏览器打开后重试（微信内用的是残缺内核）。',
  os_too_old: '请点右上角「…」→ 在浏览器打开后重试；系统版本过低，换浏览器也需先升级系统。',
  wechat_blocked: '请点右上角「…」→ 在浏览器打开后重试（微信内不支持音视频通话）。',
  codec_unsupported: '请点右上角「…」→ 在浏览器打开后重试。',
  negotiation_unavailable: '请点右上角「…」→ 在浏览器打开后重试（微信内无法建立连接）。',
  perm_denied_mic: '微信内被拒后通常无法重新授权，请点右上角「…」→ 在浏览器打开后重试。',
  perm_denied_cam: '微信内被拒后通常无法重新授权，请点右上角「…」→ 在浏览器打开后重试。',
  no_mic_device: '微信内读不到设备信息，请点右上角「…」→ 在浏览器打开后重试。',
  no_cam_device: '微信内读不到设备信息，请点右上角「…」→ 在浏览器打开后重试。',
  device_busy: '可能其它应用占着麦克风。请先在微信外结束占用，或点右上角「…」→ 在浏览器打开后重试。',
  canary_fake_success: '请点右上角「…」→ 在浏览器打开后重试（微信内采音不可靠）。',
};
