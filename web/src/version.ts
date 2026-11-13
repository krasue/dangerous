// 版本检查（v0.43.0）：给「我 → 检查更新」页与启动时的自动检查用。
//
// 两个版本号：
//   · 本机构建版本 = 构建期注入的 `__APP_VERSION__`，唯一真源是仓库根 `VERSION`
//     （vite.config.ts:8 读入、:13-15 define 注入、src/vite-env.d.ts 声明）。
//   · 服务端版本 = 匿名接口 `GET /api/v1/version`（server/internal/httpapi/version.go），
//     `Cache-Control: no-store`，未登录也能打。
//
// 🔴 `min_client` 只做提示：任何情况下都不能拿它拦登录、拦跳转、拦发消息。
//    客户端是网页，网页**无法自我更新**；用 min_client 做门禁会把一批用户永久锁在门外
//    （理由逐字写在 version.go 的文件头）。
//
// 本模块不 import 任何 UI / 不 import api.ts：检查失败必须完全静默，
// 更不能因为一次后台检查失败就触发 api.ts 的「连续不可达 → 换节点」流程。

/** `GET /api/v1/version` 的响应体（字段与 version.go 的 versionResponse 一一对应）。 */
export interface VersionInfo {
  /** 形如 `v0.42.0`。 */
  version: string;
  /** RFC3339；未注入 -ldflags 时是服务进程启动时刻。 */
  build_time: string;
  /** 服务端要求的最低客户端版本；未配置时为显式 `null`。**只做提示。** */
  min_client: string | null;
  /** 联邦协议号，形如 `1`。 */
  fed_version: string;
}

/** 一次成功检查的结果快照。失败不会有快照（调用方保持原状即可）。 */
export interface VersionSnapshot {
  /** 服务端版本号。 */
  serverVersion: string;
  buildTime: string;
  fedVersion: string;
  /** 最低客户端版本要求；未配置为 null。 */
  minClient: string | null;
  /** 本次检查的时刻（毫秒时间戳）。 */
  checkedAt: number;
  /** 服务端版本与本机构建版本不一致 → 有新版本。 */
  newer: boolean;
}

/** 本机构建版本。构建期被 vite 的 define 替换成字面量；未替换时（裸跑 node 自测）退化为 'unknown'。 */
export const APP_VERSION: string = typeof __APP_VERSION__ === 'string' ? __APP_VERSION__ : 'unknown';

/** 版本接口路径（同源）。 */
export const VERSION_PATH = '/api/v1/version';

/** 自动检查的节流窗口：1 小时。 */
export const AUTO_CHECK_INTERVAL_MS = 60 * 60 * 1000;

/** 「刚点过立即更新」标记的有效期：5 分钟内视为同一次更新尝试。 */
const RELOAD_MARK_TTL_MS = 5 * 60 * 1000;

/** 上次自动检查时刻（localStorage；隐私模式下读不到就退化成内存变量）。 */
const LAST_CHECK_KEY = 'dangerous.version.last_check_at';
/** 「点过立即更新并重载过」标记（sessionStorage：跟着本次标签页生命周期走）。 */
const RELOAD_MARK_KEY = 'dangerous.version.reload_attempted_at';

/** localStorage 不可用（隐私模式 / 被策略禁）时的兜底，避免每次 visibilitychange 都打接口。 */
let memoryLastCheckAt = 0;
/** sessionStorage 不可用时的兜底。 */
let memoryReloadAt = 0;

function readStoredNumber(storage: 'local' | 'session', key: string): number {
  try {
    if (typeof window === 'undefined') return 0;
    const box = storage === 'local' ? window.localStorage : window.sessionStorage;
    const raw = box.getItem(key);
    if (!raw) return 0;
    const n = parseInt(raw, 10);
    return isFinite(n) && n > 0 ? n : 0;
  } catch {
    return 0;
  }
}

function writeStoredNumber(storage: 'local' | 'session', key: string, value: number): void {
  try {
    if (typeof window === 'undefined') return;
    const box = storage === 'local' ? window.localStorage : window.sessionStorage;
    box.setItem(key, String(value));
  } catch {
    // 隐私模式下 setItem 会抛 QuotaExceededError：内存兜底已经在调用侧写好
  }
}

function removeStored(storage: 'local' | 'session', key: string): void {
  try {
    if (typeof window === 'undefined') return;
    const box = storage === 'local' ? window.localStorage : window.sessionStorage;
    box.removeItem(key);
  } catch {
    // 同上：忽略
  }
}

/** 上次自动检查的时刻；0 表示从未检查过（或读不到）。 */
export function readLastCheckAt(): number {
  const stored = readStoredNumber('local', LAST_CHECK_KEY);
  return stored > 0 ? stored : memoryLastCheckAt;
}

/** 记一次「刚检查过」。 */
export function writeLastCheckAt(at: number = Date.now()): void {
  memoryLastCheckAt = at;
  writeStoredNumber('local', LAST_CHECK_KEY, at);
}

/** 上次「点立即更新 → 重载」的时刻；0 表示没有。 */
export function readReloadAttemptedAt(): number {
  const stored = readStoredNumber('session', RELOAD_MARK_KEY);
  return stored > 0 ? stored : memoryReloadAt;
}

/** 点「立即更新」时先落这个标记：重载后要据此判断「刷新了还是旧版本」→ 给手动步骤。 */
export function markReloadAttempted(at: number = Date.now()): void {
  memoryReloadAt = at;
  writeStoredNumber('session', RELOAD_MARK_KEY, at);
}

/** 检查结果已经一致时清掉标记，避免下次打开还挂着「刷新过了」的旧状态。 */
export function clearReloadAttempt(): void {
  memoryReloadAt = 0;
  removeStored('session', RELOAD_MARK_KEY);
}

/**
 * 现在该不该做一次**自动**检查（手动点「检查更新」不受此限制）。
 *
 * 规则：
 *   1. 距上次自动检查不足 1 小时 → 不查（visibilitychange 会频繁触发，必须节流）。
 *   2. 唯一例外：刚点过「立即更新」并重载过（5 分钟内）→ 必须再核对一次。
 *      否则重载后不检查，就永远发现不了「刷新也没好」，也就给不出手动步骤。
 */
export function shouldAutoCheck(now: number = Date.now()): boolean {
  const reloadAt = readReloadAttemptedAt();
  if (reloadAt > 0 && now - reloadAt < RELOAD_MARK_TTL_MS) {
    return true;
  }
  const last = readLastCheckAt();
  return now - last >= AUTO_CHECK_INTERVAL_MS;
}

/** `v0.42.0` → [0, 42, 0]；解析不出的段当 0（`v0.42.0-rc1` 的第三段取 0）。 */
function numericParts(version: string): number[] {
  const trimmed = version.trim();
  const body = trimmed.charAt(0) === 'v' || trimmed.charAt(0) === 'V' ? trimmed.slice(1) : trimmed;
  const segments = body.split('.');
  const parts: number[] = [];
  for (let i = 0; i < segments.length; i++) {
    const n = parseInt(segments[i], 10);
    parts.push(isFinite(n) ? n : 0);
  }
  return parts;
}

/**
 * 逐段数值比较：a > b 返回 1，a < b 返回 -1，相等返回 0。
 *
 * 只用于 `min_client` 那一行提示（`v0.9.0` 与 `v0.10.0` 按字符串比会得出反的结论）。
 * 「有没有新版本」**不用**它，见 isVersionNewer。
 */
export function compareVersions(a: string, b: string): number {
  const pa = numericParts(a);
  const pb = numericParts(b);
  const len = Math.max(pa.length, pb.length);
  for (let i = 0; i < len; i++) {
    const x = i < pa.length ? pa[i] : 0;
    const y = i < pb.length ? pb[i] : 0;
    if (x > y) return 1;
    if (x < y) return -1;
  }
  return 0;
}

/**
 * 服务端版本是否**高于**本机构建版本（是 → 提示「有新版本」）。
 *
 * 🔴 v0.45.0 起判「高于」，不再判「不相等」。旧实现在**服务端回滚**（v0.45 → v0.44）时
 * 也返回 true，于是版本更高的客户端会看到一条**点刷新也消不掉**的横幅：刷新后本地版本
 * 没变，判据永远成立。这正是本版要消灭的那类体验。
 *
 * 「不一致就提示」不是这条横幅的职责：强推客户端升级由 `min_client` 表达
 * （见 `isBelowMinClient`），两件事已经分开，别再混回去。
 *
 * 比较用 `compareVersions`（按数字段比大小），不是字符串比较 —— `v0.9.0` 低于 `v0.10.0`。
 * 两边都是 `vX.Y.Z` 形式；`v0.42.0` 与 `v0.42.0-rc1` 的先后不在本项目使用范围内
 * （按数字段解析后两者相等 → 返回 false，即「不提示」，这是安全侧）。
 * 任一为空都返回 false：拿不到版本号时不该谎报「有新版本」。
 */
export function isVersionNewer(serverVersion: string, localVersion: string): boolean {
  if (!serverVersion || !localVersion) return false;
  return compareVersions(serverVersion.trim(), localVersion.trim()) > 0;
}

/** 当前版本是否低于服务端要求的最低版本（仅用于显示一行提示）。 */
export function isBelowMinClient(localVersion: string, minClient: string | null): boolean {
  if (!minClient || !localVersion) return false;
  return compareVersions(localVersion, minClient) < 0;
}

/**
 * 拉一次版本接口。
 *
 * 🔴 不复用 api.ts 的 `api()`：那条路径失败会累加「连续不可达」计数，
 * 连挂 3 次就会把用户送去换节点 —— 一次后台版本检查不该有这个权力。
 *
 * 超时用 AbortController + setTimeout 自己实现：`AbortSignal.timeout` 需
 * Safari 16 / Chrome 103，是被 browser_compat_test.go 明确禁用的 API
 * （那条门禁是纯文本扫描、不跳过注释，所以本注释里也刻意不写它的调用形式）。
 *
 * @param timeoutMs 超时毫秒数，默认 8 秒；超时按失败处理（调用方静默）。
 * @throws 网络错误 / 非 2xx / JSON 解析失败 —— 调用方负责吞掉。
 */
export async function fetchVersionInfo(timeoutMs: number = 8000): Promise<VersionInfo> {
  let controller: AbortController | null = null;
  try {
    if (typeof AbortController === 'function') {
      controller = new AbortController();
    }
  } catch {
    controller = null;
  }

  let timer: ReturnType<typeof setTimeout> | null = null;
  if (controller) {
    const ctrl = controller;
    timer = setTimeout(() => {
      try {
        ctrl.abort();
      } catch {
        // 某些老内核的 abort 会抛：忽略，交给下面的 fetch 报错
      }
    }, timeoutMs);
  }

  try {
    const init: RequestInit = { method: 'GET', cache: 'no-store' };
    if (controller) init.signal = controller.signal;
    const res = await fetch(VERSION_PATH, init);
    if (!res.ok) {
      throw new Error('version_http_' + String(res.status));
    }
    const raw = (await res.json()) as Partial<VersionInfo> | null;
    return {
      version: typeof raw?.version === 'string' ? raw.version : '',
      build_time: typeof raw?.build_time === 'string' ? raw.build_time : '',
      min_client: typeof raw?.min_client === 'string' ? raw.min_client : null,
      fed_version: typeof raw?.fed_version === 'string' ? raw.fed_version : '',
    };
  } finally {
    if (timer !== null) clearTimeout(timer);
  }
}

/**
 * 完整的一次版本核对：拉接口 → 与本地版本比对 → 记录检查时刻。
 *
 * @throws 与 fetchVersionInfo 相同。**调用方必须 catch 并静默**（断网 / 超时是常态）。
 */
export async function checkVersion(): Promise<VersionSnapshot> {
  const info = await fetchVersionInfo();
  writeLastCheckAt();
  return {
    serverVersion: info.version,
    buildTime: info.build_time,
    fedVersion: info.fed_version,
    minClient: info.min_client,
    checkedAt: Date.now(),
    newer: isVersionNewer(info.version, APP_VERSION),
  };
}
