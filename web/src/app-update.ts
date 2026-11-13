// 安卓客户端的「检查更新 / 下载 / 安装」语义（v0.46.0）。
//
// 分工（与 install.ts / native.ts 的边界，写清楚免得以后互相 import 成环）：
//   · `native.ts` —— 只做**桥**：window.DangerousNative 的调用包装，老壳上全是安全空操作；
//   · `install.ts` —— 入口该显示什么（六态判定与文案）；
//   · 本文件     —— 「有没有新版本 / 怎么下 / 什么时候该弹窗」这些**纯语义**。
//
// 本模块刻意零依赖（只 import type，类型在编译后被抹掉）：`web/scripts/install.selftest.ts`
// 用 `node --experimental-strip-types` 直接跑它，任何运行期 import 都会让 node 去解析
// 省略扩展名的模块说明符而失败。
//
// 🔴 三条硬规矩：
//   1. 服务端清单取不到时**一律静默降级**为「未获取到版本信息」，绝不谎报有新版本
//      （PRD P1-6：一条误报的「有新版本」比不提示更糟 —— 用户点了什么也不会发生）。
//   2. 任何一条 UI 路径都不许出现「点了没反应的按钮」：拿不到下载地址就给「可复制地址」
//      面板 + 重试，而不是一个静默失败的链接（老壳没有 DownloadListener，见 install.ts
//      的 resolveDownloadPlan）。
//   3. 「稍后」的规则一次定死（PRD §6）：本次会话不再弹 + 同一自然日内不再弹；
//      跨自然日后的首次启动可以再弹一次；手动检查不受限、也不弹窗。
import type { NativeClientInfo } from './install';

/**
 * 版本清单的地址（PRD P0-2：服务端在 `/dl/` 下托管 APK 与 `latest.json`）。
 *
 * 网页端**不硬编码 APK 地址** —— APK 的真实位置只写在清单的 `url` 字段里，
 * 这样换域名 / 换 CDN / 加机型分包都不用重新发网页。
 */
export const LATEST_JSON_PATH = '/dl/latest.json';

/** 清单拉不到时的超时（毫秒）。超时按失败处理，调用方静默。 */
export const LATEST_JSON_TIMEOUT_MS = 8000;

/** `latest.json` 规范化之后的样子。字段缺失一律给安全默认值，不做「字段必须有」的假设。 */
export interface LatestRelease {
  /** 单调递增的整数，比较「有没有新版本」只认它。 */
  versionCode: number;
  /** 形如 `0.46.0`（不带 v 前缀）。 */
  versionName: string;
  /** 安装包字节数；0 = 清单没给（弹窗里就不写大小）。 */
  sizeBytes: number;
  /** 安装包的 sha256（十六进制小写）；空串 = 清单没给。 */
  sha256: string;
  /** 安装包下载地址（绝对地址或相对本站的地址）。 */
  url: string;
  /** 一句话更新说明；空串 = 没给。本版只在弹窗里留一行，不做完整日志（PRD P2-3）。 */
  notes: string;
  /** 服务端声明的最低可升级版本号；0 = 没给。本版只做展示，不做门禁。 */
  minSupportedVersionCode: number;
}

/** 读 storage 的最小接口（自测里用假对象注入，隐私模式下这里会抛）。 */
export interface UpdateStorageLike {
  getItem: (key: string) => string | null;
  setItem: (key: string, value: string) => void;
  removeItem?: (key: string) => void;
}

/** 「稍后」的跨天记录（localStorage）。 */
export const CLIENT_PROMPT_SNOOZE_KEY = 'dangerous.update.client_prompt';
/** 「本次会话不再弹」（sessionStorage：跟着这个标签页的生命周期走）。 */
export const CLIENT_PROMPT_SESSION_KEY = 'dangerous.update.client_prompt_session';

/** 数字化：字符串数字也认（Android 侧有时把数字拼成字符串回传）。 */
function toNumber(raw: unknown): number {
  if (typeof raw === 'number') return isFinite(raw) ? raw : 0;
  if (typeof raw === 'string' && raw.trim() !== '') {
    const n = Number(raw);
    return isFinite(n) ? n : 0;
  }
  return 0;
}

/** 取第一个「是字符串且非空」的字段（清单里同一个意思常有两个名字）。 */
function firstString(box: Record<string, unknown>, keys: string[]): string {
  for (let i = 0; i < keys.length; i++) {
    const v = box[keys[i]];
    if (typeof v === 'string' && v.trim() !== '') return v.trim();
  }
  return '';
}

/** 取第一个「大于 0」的数字字段。 */
function firstPositiveNumber(box: Record<string, unknown>, keys: string[]): number {
  for (let i = 0; i < keys.length; i++) {
    const n = toNumber(box[keys[i]]);
    if (n > 0) return n;
  }
  return 0;
}

/**
 * 把 `latest.json` 的原始内容规范化。
 *
 * **`versionCode` 与 `versionName` 缺任何一个都返回 null**：没有版本号就没法比较，
 * 也没法在界面上说清「新版本是哪个」，此时唯一诚实的呈现是「未获取到版本信息」。
 * `url` 允许为空（那时会走「取不到下载地址」的兜底面板，不会给出假按钮）。
 */
export function parseLatestRelease(raw: unknown): LatestRelease | null {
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
  const versionCode = firstPositiveNumber(box, ['versionCode', 'version_code']);
  if (versionCode <= 0) return null;

  const versionName = firstString(box, ['versionName', 'version_name']);
  if (versionName === '') return null;

  return {
    versionCode: Math.floor(versionCode),
    versionName,
    sizeBytes: firstPositiveNumber(box, ['size', 'sizeBytes', 'size_bytes']),
    sha256: firstString(box, ['sha256', 'sha_256', 'checksum']),
    url: firstString(box, ['url', 'downloadUrl', 'download_url', 'apk']),
    notes: firstString(box, ['notes', 'changelog', 'releaseNotes', 'release_notes']),
    minSupportedVersionCode: firstPositiveNumber(box, [
      'minSupportedVersionCode',
      'min_supported_version_code',
      'minVersionCode',
    ]),
  };
}

/** 清单里的版本是否比本机客户端新。拿不到本机版本号时一律 false（不谎报）。 */
export function isClientUpdateAvailable(release: LatestRelease | null, localVersionCode: number): boolean {
  if (!release) return false;
  if (!isFinite(localVersionCode) || localVersionCode <= 0) return false;
  return release.versionCode > localVersionCode;
}

/**
 * 体积文案（「约 12 MB」）。清单没给大小时返回空串 —— 界面上就少一句，
 * 不要编一个数字出来。
 */
export function formatApproxSize(bytes: number): string {
  if (!isFinite(bytes) || bytes <= 0) return '';
  const mb = bytes / (1024 * 1024);
  if (mb >= 1) {
    const rounded = Math.round(mb * 10) / 10;
    // 12.0 这种整数不要在界面上显示成「12 MB」以外的形式（PRD 文案是「约 12 MB」）。
    const text = rounded === Math.floor(rounded) ? String(Math.floor(rounded)) : String(rounded);
    return '约 ' + text + ' MB';
  }
  const kb = Math.max(1, Math.round(bytes / 1024));
  return '约 ' + String(kb) + ' KB';
}

// ─────────────────────── 更新状态机（检查更新页 / 弹窗共用） ───────────────────────

/**
 * 更新的九个呈现状态。前九个里的「检查中 / 已是最新 / 下载并安装 / 下载中 /
 * 继续后台下载 / 下载失败重试 / 校验失败重新下载 / 立即安装 / 未获取到版本信息」
 * 就是 PRD §9.2 的文案表（逐字）。
 *
 * `idle`：还没查过（页面刚挂载时的那一瞬间）；
 * `installing`：**比 PRD 表多出来的一个**。系统安装器弹窗那几秒里，如果按钮还写
 * 「立即安装」，用户会连点（以为没生效），而每次点击都会再唤起一次安装器。
 * 如实写「正在安装…」，比假装七态齐全更重要。
 *
 * `verifying`：同上，也是 PRD 表里没有、但**原生侧真的会报**的一格
 * （`UpdateManager.State.Verifying`：下载完做 sha256 校验）。这一段可能持续一两秒，
 * 落到「下载中 100%」比落到「下载中 62%」更假 —— 下载已经结束了，用户在等的是校验结果。
 */
export type ClientUpdatePhase =
  | 'idle'
  | 'checking'
  | 'upToDate'
  | 'available'
  | 'downloading'
  | 'paused'
  | 'downloaded'
  | 'verifying'
  | 'installing'
  | 'failed'
  | 'verifyFailed'
  | 'unknown';

/** 原生侧上报的下载状态（规范化之后）。 */
export interface NativeUpdateState {
  phase: ClientUpdatePhase;
  /** 正在下载 / 已下载的是哪个版本；0 = 原生侧没给。 */
  versionCode: number;
  versionName: string;
  /** 0–100 的整数百分比。 */
  percent: number;
  /** 原生侧给的错误原文（「无法写入存储」这类人话），空串表示没有。 */
  message: string;
  /**
   * 原生侧「上次检查的结论是已是最新」（`upToDate` 布尔）。
   *
   * 为什么不能只靠比对版本号：协议里的 `idle` 同时承担「还没查过」和「查过，已最新」
   * 两种含义，而清单又可能取不到（网络 / 404）。这时唯一诚实的答案来自原生 ——
   * 它刚刚核过。默认 false（原生侧也只在自己确认之后才置 true）。
   */
  upToDate: boolean;
}

/** 原生侧可能上报的状态名 → 本模块的 phase。表外的值一律当 `unknown`（不猜）。 */
const PHASE_ALIASES: Record<string, ClientUpdatePhase> = {
  idle: 'idle',
  checking: 'checking',
  check: 'checking',
  uptodate: 'upToDate',
  up_to_date: 'upToDate',
  latest: 'upToDate',
  available: 'available',
  update_available: 'available',
  // 原生侧「查到了新版本」用的是 found（UpdateManager.State.Found 的 wire 值）。
  // 少了这一条，用户点「检查更新」后按钮会变成「未获取到版本信息」—— 明明查到了。
  found: 'available',
  downloading: 'downloading',
  download: 'downloading',
  running: 'downloading',
  paused: 'paused',
  pause: 'paused',
  background: 'paused',
  downloaded: 'downloaded',
  download_done: 'downloaded',
  ready: 'downloaded',
  installing: 'installing',
  verifying: 'verifying',
  failed: 'failed',
  fail: 'failed',
  error: 'failed',
  download_failed: 'failed',
  verify_failed: 'verifyFailed',
  verifyfailed: 'verifyFailed',
  checksum_failed: 'verifyFailed',
  unknown: 'unknown',
};

/**
 * 把原生侧上报的状态规范化。
 *
 * 输入可能是对象，也可能是 JSON 字符串（Android 侧通常回字符串）。**字段名两边都猜**：
 * `phase` / `status` / `state` 三个名字在真机联调时都遇过，只认一个就会静默丢掉进度，
 * 表现为「点了下载，按钮一直不变成百分比」。
 */
export function normalizeUpdateState(raw: unknown): NativeUpdateState {
  const empty: NativeUpdateState = {
    phase: 'unknown',
    versionCode: 0,
    versionName: '',
    percent: 0,
    message: '',
    upToDate: false,
  };

  let value: unknown = raw;
  if (typeof raw === 'string') {
    if (raw.trim() === '') return empty;
    try {
      value = JSON.parse(raw);
    } catch {
      // 原生侧只回了一个状态名（不带 JSON）时也认
      const key = raw.trim().toLowerCase();
      if (key in PHASE_ALIASES) return { ...empty, phase: PHASE_ALIASES[key] };
      return empty;
    }
  }
  if (!value || typeof value !== 'object') return empty;

  const box = value as Record<string, unknown>;
  const rawPhase = firstString(box, ['phase', 'status', 'state']).toLowerCase();
  const phase = rawPhase !== '' && rawPhase in PHASE_ALIASES ? PHASE_ALIASES[rawPhase] : 'unknown';

  const percent = clampPercent(toNumber(box.percent !== undefined ? box.percent : box.progress));
  const message = firstString(box, ['message', 'error', 'reason']);

  // 校验失败单独一格（PRD P1-3：文案必须是「安装包校验失败，重新下载」，不能静默失败）。
  //
  // ⚠ 这条是**过渡期的适配**，不是理想形态：原生侧现在只有一个 `failed` 状态
  //   （`UpdateManager.fail()`），校验失败只是 error 文案不同。所以这里按错误原文里
  //   有没有「校验」认一下。它退化的方式很安全 —— 措辞变了只是少显示一格更精确的
  //   文案，仍然会显示「下载失败，重试」+ 原生给的原话，绝不会静默。
  //   正解是原生加一个独立 wire 状态（如 verify_failed），那时删掉这段即可。
  const upToDate = box.upToDate === true;
  const phase2: ClientUpdatePhase =
    phase === 'failed' && message.indexOf('校验') >= 0
      ? 'verifyFailed'
      : phase === 'idle' && upToDate
        ? 'upToDate'
        : phase;

  return {
    phase: phase2,
    versionCode: Math.floor(firstPositiveNumber(box, ['versionCode', 'version_code'])),
    versionName: firstString(box, ['versionName', 'version_name']),
    percent,
    message,
    upToDate,
  };
}

/** 把任意数字夹到 0–100 的整数。进度条与文案都吃它，越界值不许传到界面上。 */
export function clampPercent(value: number): number {
  if (!isFinite(value) || value <= 0) return 0;
  if (value >= 100) return 100;
  return Math.round(value);
}

/**
 * 按钮上那一句（PRD §9.2 逐字）。`percent` 只在 `downloading` 时用得上。
 *
 * 🔴 这张表和 PRD 的对应关系是**逐字**的，改文案前先改文档：
 *    检查中… / 已是最新 / 下载并安装 / 下载中 62% / 继续后台下载 /
 *    下载失败，重试 / 安装包校验失败，重新下载 / 立即安装 / 未获取到版本信息
 */
export function updateButtonLabel(phase: ClientUpdatePhase, percent: number = 0): string {
  switch (phase) {
    case 'checking':
      return '检查中…';
    case 'upToDate':
      return '已是最新';
    case 'available':
      return '下载并安装';
    case 'downloading':
      return '下载中 ' + String(clampPercent(percent)) + '%';
    case 'paused':
      return '继续后台下载';
    case 'downloaded':
      return '立即安装';
    case 'verifying':
      return '校验安装包…';
    case 'installing':
      return '正在安装…';
    case 'failed':
      return '下载失败，重试';
    case 'verifyFailed':
      return '安装包校验失败，重新下载';
    case 'unknown':
      return '未获取到版本信息';
    case 'idle':
    default:
      return '检查更新';
  }
}

/**
 * 按钮下面那行小字：说清「现在会发生什么 / 该注意什么」。
 * 不写「请稍候」这类空话 —— 用户在等的这几秒里最想知道的是「要不要一直开着屏幕」。
 */
export function updateStateHint(phase: ClientUpdatePhase, percent: number = 0): string {
  switch (phase) {
    case 'checking':
      return '正在向服务器核对版本，几秒就好。';
    case 'upToDate':
      return '当前已是最新版本。';
    case 'available':
      return '下载完成后会交给系统安装器；安装时系统会弹一次确认，点「安装」即可。首次安装需允许「安装未知应用」。';
    case 'downloading':
      return '正在下载 ' + String(clampPercent(percent)) + '%，可以退到后台，下载会在通知栏继续。';
    case 'paused':
      return '下载已暂停。点一下继续，会从断开的地方接着下。';
    case 'downloaded':
      return '安装包已下载并校验通过。点「立即安装」交给系统安装器。';
    case 'verifying':
      return '安装包已下载完，正在核对校验值，很快好。';
    case 'installing':
      return '已在系统安装器的界面里，跟着系统提示点「安装」即可。';
    case 'failed':
      return '下载中断了。点一下重试，不需要重新找入口。';
    case 'verifyFailed':
      return '安装包与服务器上的校验值不一致，已丢弃。点一下重新下载。';
    case 'unknown':
      return '暂时取不到服务器上的版本信息（可能是网络或服务端问题）。点一下重试。';
    case 'idle':
    default:
      return '';
  }
}

// ─────────────────────── 「稍后」之后什么时候再弹（PRD §6） ───────────────────────

/**
 * 自然日的键（本地时区）：`2026-02-14`。
 *
 * 🔴 用**本地**日期而不是 UTC：用户在 UTC+8 的晚上 23:30 点了「稍后」，
 * 若按 UTC 算，两小时后就跨了「天」，凌晨 1:30 再打开 App 又会弹一次 ——
 * 那正是 PRD §6 要避免的「一天弹两遍」。
 */
export function dayKey(now: number): string {
  const d = new Date(now);
  const y = d.getFullYear();
  const m = d.getMonth() + 1;
  const day = d.getDate();
  return String(y) + '-' + (m < 10 ? '0' : '') + String(m) + '-' + (day < 10 ? '0' : '') + String(day);
}

/** 读「稍后」记录；读不到 / 解析失败 / 存储抛异常 → null（= 没记过）。 */
export function readSnooze(storage: UpdateStorageLike | null): { versionCode: number; lastPromptDate: string } | null {
  if (!storage) return null;
  try {
    const raw = storage.getItem(CLIENT_PROMPT_SNOOZE_KEY);
    if (raw === null || raw === '') return null;
    const box = JSON.parse(raw) as Record<string, unknown> | null;
    if (!box || typeof box !== 'object') return null;
    const versionCode = toNumber(box.versionCode);
    const lastPromptDate = typeof box.lastPromptDate === 'string' ? box.lastPromptDate : '';
    if (versionCode <= 0 || lastPromptDate === '') return null;
    return { versionCode: Math.floor(versionCode), lastPromptDate };
  } catch {
    return null;
  }
}

/** 记一次「用户点了稍后」。写不进去也不影响本次会话的抑制（sessionStorage 那一路还在）。 */
export function writeSnooze(storage: UpdateStorageLike | null, versionCode: number, now: number): void {
  if (!storage) return;
  try {
    storage.setItem(CLIENT_PROMPT_SNOOZE_KEY, JSON.stringify({ versionCode: Math.floor(versionCode), lastPromptDate: dayKey(now) }));
  } catch {
    // QuotaExceededError / 隐私模式：忽略，只是跨天后可能多弹一次
  }
}

/** 本次会话是否已经点过「稍后」（或已经处理过这次提示）。 */
export function isSessionSnoozed(storage: UpdateStorageLike | null): boolean {
  if (!storage) return false;
  try {
    return storage.getItem(CLIENT_PROMPT_SESSION_KEY) === '1';
  } catch {
    return false;
  }
}

/** 记一次「本次会话不再弹」。 */
export function markSessionSnoozed(storage: UpdateStorageLike | null): void {
  if (!storage) return;
  try {
    storage.setItem(CLIENT_PROMPT_SESSION_KEY, '1');
  } catch {
    // 同上
  }
}

/** `shouldPromptClientUpdate()` 需要的全部输入。 */
export interface PromptDecisionInput {
  /** 服务端清单；null = 取不到（此时不弹）。 */
  release: LatestRelease | null;
  /** 本机客户端的 versionCode；0 / 非数字 = 拿不到（此时不弹）。 */
  localVersionCode: number;
  /** 当前时刻（毫秒），自测里注入固定值。 */
  now: number;
  /** localStorage（跨天记录）。 */
  local: UpdateStorageLike | null;
  /** sessionStorage（本次会话记录）。 */
  session: UpdateStorageLike | null;
}

/**
 * 启动时该不该弹「发现新版本」。
 *
 * 规则（PRD §6，一次定死，别再改）：
 *   1. 有新版（`release.versionCode > localVersionCode`）才谈得上弹；
 *   2. 本次会话已经点过「稍后」→ 不弹；
 *   3. 同一个 `versionCode` 在**同一自然日**里已经弹过 → 不弹；
 *   4. 跨自然日后的首次启动 → 可以再弹一次（仍可再「稍后」）；
 *   5. 新版本发布（`versionCode` 变了）→ 视为全新提示，规则重来；
 *   6. 用户手动检查不受这里约束，也**不弹窗**（只在页面内显示）。
 */
export function shouldPromptClientUpdate(input: PromptDecisionInput): boolean {
  const { release, localVersionCode, now, local, session } = input;
  if (release === null) return false;
  if (!isClientUpdateAvailable(release, localVersionCode)) return false;
  if (isSessionSnoozed(session)) return false;

  const snooze = readSnooze(local);
  if (snooze !== null && snooze.versionCode === release.versionCode && snooze.lastPromptDate === dayKey(now)) {
    return false;
  }
  return true;
}

// ─────────────────────── 拉清单（带缓存与去重） ───────────────────────

/**
 * 拉一次 `latest.json`。**永不 reject**：失败一律返回 null（调用方按「未获取到版本信息」呈现）。
 *
 * 不复用 `api.ts` 的 `api()`：那条路径失败会累加「连续不可达」计数，
 * 连挂 3 次就会把用户送去换节点 —— 一次版本检查不该有这个权力（与 version.ts 同一理由）。
 *
 * 超时用 AbortController + setTimeout 自己实现（`AbortSignal.timeout` 需 Chrome 103，
 * 在 browser_compat_test.go 的禁用清单里）。
 */
export async function fetchLatestRelease(timeoutMs: number = LATEST_JSON_TIMEOUT_MS): Promise<LatestRelease | null> {
  if (typeof fetch !== 'function') return null;

  let controller: AbortController | null = null;
  try {
    if (typeof AbortController === 'function') controller = new AbortController();
  } catch {
    controller = null;
  }

  let timer: ReturnType<typeof setTimeout> | null = null;
  if (controller !== null) {
    const ctrl = controller;
    timer = setTimeout(() => {
      try {
        ctrl.abort();
      } catch {
        // 个别老内核的 abort 会抛：忽略，交给下面的 fetch 报错
      }
    }, timeoutMs);
  }

  try {
    const init: RequestInit = { method: 'GET', cache: 'no-store' };
    if (controller !== null) init.signal = controller.signal;
    const res = await fetch(LATEST_JSON_PATH, init);
    if (!res.ok) return null;
    const raw = (await res.json()) as unknown;
    return parseLatestRelease(raw);
  } catch {
    return null;
  } finally {
    if (timer !== null) clearTimeout(timer);
  }
}

/** 进程内缓存：清单在一次页面生命周期里只拉一次（弹窗 / 「我」页 / 检查更新页共用）。 */
let cachedRelease: LatestRelease | null = null;
/** 正在进行的那个请求（并发调用共享同一个 promise，避免连开三个弹窗就发三个请求）。 */
let inFlight: Promise<LatestRelease | null> | null = null;

/**
 * 取清单（带缓存与并发去重）。
 *
 * @param force true = 忽略缓存重新拉（「重新检查」按钮、兜底面板的「重试」用它）
 */
export function loadLatestRelease(force: boolean = false): Promise<LatestRelease | null> {
  if (!force && cachedRelease !== null) return Promise.resolve(cachedRelease);
  if (inFlight !== null) return inFlight;

  const pending = fetchLatestRelease()
    .then((release) => {
      inFlight = null;
      if (release !== null) cachedRelease = release;
      return release;
    })
    .catch(() => {
      inFlight = null;
      return null;
    });

  inFlight = pending;
  return pending;
}

/** 清掉缓存（自测用；对外没有调用方 —— 界面上要重拉请用 loadLatestRelease(true)）。 */
export function resetLatestReleaseCache(): void {
  cachedRelease = null;
  inFlight = null;
}

// ─────────────────────── 跳转下载 ───────────────────────

/**
 * 用一次真实的链接点击把用户送到下载地址。
 *
 * 🔴 为什么不用 `location.assign()`：老壳的 `shouldOverrideUrlLoading` 看的是
 *    WebView 里的**导航请求**，两者都能触发；但用 `<a>` 点击更接近用户自己点链接的
 *    路径（部分 WebView 对脚本发起的导航另有策略），也更方便带 `rel="noopener"`。
 *
 * 故意**不写** `download` 属性：同源地址在 WebView 里带 `download` 会被它那个
 * 静默吞异常的下载器接管（就是「点了没反应」的那个坑）；跨源时该属性本来就被忽略。
 * 同源地址根本走不到这里 —— install.ts 的 resolveDownloadPlan 会把它判成 `copy`。
 *
 * @returns 是否成功发起跳转（`document` 不存在时 false，调用方据此给兜底文案）
 */
export function openDownloadUrl(url: string, doc?: Document): boolean {
  if (typeof document === 'undefined') return false;
  const d: Document = doc !== undefined ? doc : document;
  const href = typeof url === 'string' ? url.trim() : '';
  if (href === '') return false;
  try {
    const a = d.createElement('a');
    a.href = href;
    a.rel = 'noopener noreferrer';
    d.body.appendChild(a);
    a.click();
    d.body.removeChild(a);
    return true;
  } catch {
    // 极老内核上 click() 可能抛：调用方会退化成「可复制地址」面板
    return false;
  }
}

/** 本机客户端版本的便捷取值；返回 0 表示「拿不到」（浏览器 / 老壳）。 */
export function clientVersionCodeOf(info: NativeClientInfo | null): number {
  if (info === null) return 0;
  return info.versionCode > 0 ? info.versionCode : 0;
}

// ─────────────────────── 浏览器存储的取法（唯一一份） ───────────────────────

/**
 * 取 localStorage；不可用（隐私模式 / 被策略禁 / node）→ null。
 *
 * 读属性本身就可能抛，所以整段包 try/catch。**null 不等于「没记录过」以外的任何
 * 语义**：调用方一律按「这次记不住」处理，绝不能因此把提示功能静默关掉。
 */
export function browserLocalStorage(): UpdateStorageLike | null {
  try {
    if (typeof window === 'undefined' || !window.localStorage) return null;
    return window.localStorage;
  } catch {
    return null;
  }
}

/** 取 sessionStorage；不可用 → null。语义同上。 */
export function browserSessionStorage(): UpdateStorageLike | null {
  try {
    if (typeof window === 'undefined' || !window.sessionStorage) return null;
    return window.sessionStorage;
  } catch {
    return null;
  }
}
