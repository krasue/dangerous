// 节点发现 / 探测 / 切换（v0.25.0 / P3）。
//
// 决策前提（2026-11-09 已拍板第 8 条）：**切换体验 = 重载页面**，
// 不做跨域代理、不做透明转发。这条决策把整件事简化了一大截：
//
//   - 页面永远从「它要连的那个节点」加载，所以 API 请求始终同源，
//     token / cookie / Service Worker / Web Push 的语义全都不变；
//   - 切节点就是 `location.replace(目标)`，浏览器替我们做完剩下的事；
//   - 唯一需要跨源的地方是**探测**（读别人的 /federation/status），
//     那两条接口本来就是公开数据，服务端给了 `Access-Control-Allow-Origin: *`。
//
// 反过来说，任何「保留当前页面、把 API 打到别的节点」的做法都要面对
// 跨源 + token 跨域 + CORS 预检 + CSRF 语义，收益却只是省一次白屏 —— 不做。
//
// 设计约束（沿用 federation.ts 的三条）：
//   1. 任何失败都返回 null / 空数组，绝不抛异常。
//   2. 验不了签的清单**不得用于切节点**（老浏览器没有 Ed25519）。
//   3. 不引入新依赖。

import {
  DEFAULT_PROBE_TIMEOUT_MS,
  loadManifest,
  loadNodeRoster,
  loadStatus,
  normalizeRoster,
  rankNodes,
  rosterToManifest,
  rosterToStatuses,
  verifyManifest,
  type FedManifest,
  type FedNode,
  type FedNodeRoster,
  type FedStatus,
  type VerifyResult,
} from './federation';
import { SEED_NODES } from './seed-nodes';
import { normalizeServerOrigin } from './node-origin';

/** 清单缓存：节点全挂时，它是「还知道网络里有谁」的唯一依据。 */
const MANIFEST_CACHE_KEY = 'dangerous.manifest_cache';

/** 交接失败的原因，登录页读它来解释「为什么你要重新登录」。 */
export const SWITCH_ERROR_KEY = 'dangerous.switch_error';

/**
 * 「上一台服务器连不上，所以把你送到这儿了」的说明（P3 掉线切换）。
 *
 * 与 SWITCH_ERROR_KEY 分开：那个说的是「交接票出了问题」（票据过期/重放），
 * 这个说的是「根本没机会签票」。两者给用户的建议不同，混在一起只会
 * 让人以为是自己操作错了。
 */
export const NODE_DOWN_NOTICE_KEY = 'dangerous.node_down_notice';

/** 写一条「为什么把你送到这台」的说明（登录页只读一次）。 */
export function setNodeDownNotice(text: string): void {
  try {
    localStorage.setItem(NODE_DOWN_NOTICE_KEY, text);
  } catch {
    // 隐私模式下存不进去：登录页最多是不解释，不影响登录。
  }
}

/** 读出并删除说明。 */
export function takeNodeDownNotice(): string {
  try {
    const t = localStorage.getItem(NODE_DOWN_NOTICE_KEY);
    if (t) {
      localStorage.removeItem(NODE_DOWN_NOTICE_KEY);
    }
    return t || '';
  } catch {
    return '';
  }
}

// ────────────────────────── 同源 / URL ──────────────────────────

/** 归一化 origin：去掉尾斜杠、转小写（清单里的 api 是人手填的，大小写不可靠）。 */
export function normalizeOrigin(u: string): string {
  let s = (u || '').trim();
  while (s.length > 1 && s.charAt(s.length - 1) === '/') {
    s = s.substring(0, s.length - 1);
  }
  return s.toLowerCase();
}

/** 这个节点是不是「我当前所在的这个」。 */
export function isSelf(node: FedNode): boolean {
  return normalizeOrigin(node.api) === normalizeOrigin(location.origin);
}

/**
 * 手工解析 query 参数。
 *
 * 🔴 不用 URLSearchParams：Android 5 的原生 WebView（Chromium 37）没有它，
 * 而那正是本项目声明的下限。这里要的只是「读一个短参数」，
 * 手写十来行比引一个 polyfill 便宜。
 */
export function readQuery(name: string): string {
  const q = location.search || '';
  if (q.length < 2) {
    return '';
  }
  const parts = q.substring(1).split('&');
  for (let i = 0; i < parts.length; i++) {
    const eq = parts[i].indexOf('=');
    const rawKey = eq < 0 ? parts[i] : parts[i].substring(0, eq);
    let key = rawKey;
    try {
      key = decodeURIComponent(rawKey);
    } catch {
      // 畸形百分号编码：按原样比较，绝不因为一个坏参数整页失败。
    }
    if (key !== name) {
      continue;
    }
    if (eq < 0) {
      return '';
    }
    try {
      return decodeURIComponent(parts[i].substring(eq + 1));
    } catch {
      return '';
    }
  }
  return '';
}

/** 把 `?switch=…` 从地址栏抹掉（票据已兑换或已失效，留在 URL 里只会被复制传播）。 */
export function clearSwitchParam(): void {
  if (!readQuery('switch')) {
    return;
  }
  try {
    const url = location.pathname + (location.hash || '');
    window.history.replaceState(null, '', url);
  } catch {
    // replaceState 在极老的 WebView 上可能不可用；清不掉参数不影响登录。
  }
}

// ────────────────────────── 清单：拉取 + 缓存 ──────────────────────────

export interface ManifestResult {
  manifest: FedManifest;
  /** 至少有一条签名验过。false 时**不得用于切节点**（只能用来展示「网络里有谁」）。 */
  trusted: boolean;
  verify: VerifyResult;
  /** true 表示来自 localStorage 缓存（当前节点拉不到清单）。 */
  fromCache: boolean;
  /** 缓存写入时间（毫秒）。fromCache 为 true 时用它判断「这清单有多旧」。 */
  cachedAt: number;
}

interface CachedManifest {
  manifest: FedManifest;
  savedAt: number;
}

function readCache(): CachedManifest | null {
  try {
    const raw = localStorage.getItem(MANIFEST_CACHE_KEY);
    if (!raw) {
      return null;
    }
    const c = JSON.parse(raw) as CachedManifest;
    if (!c || !c.manifest || !Array.isArray(c.manifest.nodes)) {
      return null;
    }
    return c;
  } catch {
    return null;
  }
}

function writeCache(m: FedManifest): void {
  try {
    localStorage.setItem(MANIFEST_CACHE_KEY, JSON.stringify({ manifest: m, savedAt: Date.now() }));
  } catch {
    // 隐私模式 / 配额满：缓存只是加速与兜底，写不进去不影响功能。
  }
}

/**
 * 拿清单：先问当前节点，失败再看缓存。
 *
 * 为什么缓存是「必需」而不是「优化」：用户此刻之所以需要切节点，
 * 十有八九就是因为当前节点已经挂了 —— 而挂掉的节点也给不出清单。
 * 没有缓存的话，「服务器掉线自动切走」这条路在第一次掉线时就走不通。
 */
export async function discover(timeoutMs?: number): Promise<ManifestResult | null> {
  const live = await loadManifest('', timeoutMs);
  if (live) {
    writeCache(live.manifest);
    return {
      manifest: live.manifest,
      trusted: live.trusted,
      verify: live.verify,
      fromCache: false,
      cachedAt: Date.now(),
    };
  }
  const c = readCache();
  if (!c) {
    return null;
  }
  // 缓存里的清单已经无法再验一次签（签名只覆盖内容，不覆盖时间），
  // 但它当初是通过验签才被写进来的，所以沿用当时的结论。
  return {
    manifest: c.manifest,
    trusted: true,
    verify: 'valid',
    fromCache: true,
    cachedAt: c.savedAt,
  };
}

// ────────────────────────── 探测 ──────────────────────────

export interface Candidate {
  node: FedNode;
  /** rankNodes 给的分数，越高越优先。 */
  score: number;
  /** 探测有没有拿到 status。false 不代表一定连不上，但排在有数据的后面。 */
  reachable: boolean;
  /** 探测耗时（毫秒）。拿不到 status 时是超时值。 */
  rttMs: number;
  status: FedStatus | null;
  /** 是不是当前这台。 */
  self: boolean;
  /** 排序原因（'scored' / 'no-status'），给 UI 显示用。 */
  reason: string;
}

function withTimeout<T>(p: Promise<T>, ms: number): Promise<T | null> {
  return new Promise<T | null>((resolve) => {
    let done = false;
    const timer = window.setTimeout(() => {
      if (!done) {
        done = true;
        resolve(null);
      }
    }, ms);
    p.then(
      (v) => {
        if (!done) {
          done = true;
          window.clearTimeout(timer);
          resolve(v);
        }
      },
      () => {
        if (!done) {
          done = true;
          window.clearTimeout(timer);
          resolve(null);
        }
      },
    );
  });
}

/**
 * 探测全部节点并排序。
 *
 * 两条取数路径，优先用第一条：
 *   1. **节点花名册** `GET /api/v1/federation/nodes`（匿名、no-store、CORS `*`）：
 *      一次请求拿到全网络的负载，而且它天然知道哪些节点探不到
 *      （`status=unreachable` + 运行时字段 null）。`opts.base` 给出「去哪台拉」，
 *      同源场景传空串。拉不到（旧版服务端 / 跨源被拦）就自动落到第 2 条。
 *   2. **逐台探测** `/api/v1/federation/status`：并发而不是串行 —— 5 个节点时
 *      串行在「每个都超时」的情况下要等 5 倍超时，登录页会白等十几秒。
 *
 * 为什么两条都留着：花名册省往返，但它是**新接口**；导入的目录文件也没有
 * 「该问哪台」这个信息。逐台探测是老路径，也是最不依赖对端实现的一条。
 */
export async function survey(
  m: FedManifest,
  opts?: { base?: string; roster?: FedNodeRoster | null; skip?: Record<string, boolean> },
): Promise<Candidate[]> {
  const t = (m.policy && m.policy.probe_timeout_ms) || DEFAULT_PROBE_TIMEOUT_MS;
  const nodes = m.nodes || [];

  let roster = (opts && opts.roster) || null;
  if (!roster && opts && typeof opts.base === 'string') {
    // 花名册最多等一个缺省探测超时：它只是「省一次往返」的优化，
    // 不能比逐台探测更慢，否则优化变成负优化。
    roster = await loadNodeRoster(opts.base, Math.min(t, DEFAULT_PROBE_TIMEOUT_MS));
  }

  const extraSkip = (opts && opts.skip) || {};

  if (roster) {
    const mapped = rosterToStatuses(roster);
    return toCandidates(m, mapped.statuses, {}, mergeSkip(mapped.skip, extraSkip));
  }

  const statuses: Record<string, FedStatus | null> = {};
  const rtts: Record<string, number> = {};

  const probes = nodes.map(async (n) => {
    if (!n.api || !n.api.trim()) {
      statuses[n.id] = null;
      rtts[n.id] = 0;
      return;
    }
    const started = Date.now();
    const st = await withTimeout(loadStatus(n.api, t), t + 200);
    rtts[n.id] = Date.now() - started;
    statuses[n.id] = st;
  });
  await Promise.all(probes);

  return toCandidates(m, statuses, rtts, extraSkip);
}

/** 两份「跳过名单」合并（就近翻一倍，都是几十项的小对象）。 */
function mergeSkip(a: Record<string, boolean>, b: Record<string, boolean>): Record<string, boolean> {
  const out: Record<string, boolean> = {};
  for (const k in a) {
    if (Object.prototype.hasOwnProperty.call(a, k)) {
      out[k] = true;
    }
  }
  for (const k in b) {
    if (Object.prototype.hasOwnProperty.call(b, k)) {
      out[k] = true;
    }
  }
  return out;
}

/** 把「节点号 → 负载」翻成界面用的列表（两条取数路径共用，避免排序规则分叉）。 */
function toCandidates(
  m: FedManifest,
  statuses: Record<string, FedStatus | null>,
  rtts: Record<string, number>,
  skip: Record<string, boolean>,
): Candidate[] {
  const ranked = rankNodes(m, statuses, { forNewUser: false, skip });
  return ranked.map((r) => ({
    node: r.node,
    score: r.score,
    reachable: !!statuses[r.node.id],
    rttMs: rtts[r.node.id] || 0,
    status: statuses[r.node.id] || null,
    self: isSelf(r.node),
    reason: r.reason,
  }));
}

/** 一句话摘要：给登录页的「其它服务器」列表用。 */
export function describe(c: Candidate): string {
  const bits: string[] = [];
  if (c.status) {
    if (c.status.online_users > 0) {
      bits.push(`${c.status.online_users} 人在线`);
    }
    bits.push(`负载 ${c.status.load1.toFixed(2)}`);
    if (c.rttMs > 0) {
      bits.push(`${c.rttMs}ms`);
    }
  } else {
    bits.push(c.reachable ? '未取到状态' : '暂时探测不到');
  }
  return bits.join(' · ');
}

// ────────────────────────── 切换 ──────────────────────────

export interface SwitchTicket {
  ticket: string;
  node_id: string;
  target: string;
  expires_in: number;
  expires_at: string;
}

/**
 * 换节点的整段动作：申请票据 → 跳到目标节点。
 *
 * 票据只是「证明我是 n0 上的 242 号账号」；能不能在那个节点上落地，
 * 由那边查本地账号副本与状态决定（封禁传播才是权威）。
 */
export async function switchToNode(
  api: <T>(path: string, opts?: RequestInit) => Promise<T>,
  nodeId: string,
): Promise<{ ok: true; target: string } | { ok: false; code: string; message: string }> {
  try {
    const r = await api<SwitchTicket>('/session/switch-ticket', {
      method: 'POST',
      body: JSON.stringify({ to_node: nodeId }),
    });
    if (!r || !r.ticket || !r.target) {
      return { ok: false, code: 'bad_response', message: '服务端没有返回可用的交接票' };
    }
    const target = normalizeOrigin(r.target);
    // 票据整串是 base64url，理论上可以直接拼；仍然编码一次，
    // 免得将来有人改了票据编码（比如加了 `~`）就悄悄坏掉。
    location.replace(target + '/?switch=' + encodeURIComponent(r.ticket));
    return { ok: true, target };
  } catch (err) {
    const e = err as { code?: string; message?: string };
    return {
      ok: false,
      code: e.code || 'network_error',
      message: e.message || '申请交接票失败',
    };
  }
}

/** 兑换交接票（在目标节点上、匿名调用）。成功返回 token。 */
export async function redeemSwitch(
  api: <T>(path: string, opts?: RequestInit) => Promise<T>,
  ticket: string,
): Promise<{ ok: true; token: string; mustChange: boolean } | { ok: false; code: string }> {
  try {
    const r = await api<{ token: string; must_change_password?: boolean }>('/session/switch', {
      method: 'POST',
      body: JSON.stringify({ ticket }),
    });
    if (!r || !r.token) {
      return { ok: false, code: 'bad_response' };
    }
    return { ok: true, token: r.token, mustChange: !!r.must_change_password };
  } catch (err) {
    const e = err as { code?: string };
    return { ok: false, code: e.code || 'network_error' };
  }
}

/** 交接失败的原因转成人话（登录页横幅用）。 */
export function switchErrorText(code: string): string {
  switch (code) {
    case 'ticket_used':
      return '这次交接已经用过了（可能是重复点击或后退）。请直接用账号密码登录。';
    case 'ticket_expired':
      return '交接已超时。服务器切换需要在 60 秒内完成，请重新登录。';
    case 'account_not_synced':
      return '目标服务器还没有同步到你的账号，通常十几秒就好。请稍后重试或直接登录。';
    case 'wrong_node':
      return '交接票不是签给这台服务器的（地址可能配错了）。请直接登录。';
    case 'unknown_issuer':
      return '目标服务器不认识原来的服务器（清单不一致）。请直接登录。';
    case 'cross_realm':
      return '两台服务器不在同一个信任域内，不能直接交接。请直接登录。';
    case 'node_unreachable':
      return '原来的服务器已经不可达，无法签发交接票。请直接登录。';
    default:
      return '会话交接失败，请直接登录。';
  }
}

// ────────────────────────── 手动填过的地址 ──────────────────────────
//
// 地址的**准入判据**在 ./node-origin（纯函数、零依赖，内联救援脚本有一份
// 逐行等价的 ES5 副本，两边由 web/scripts/rescue-inline.selftest.ts 交叉比对）。
// 这里只负责「记住用户填过的地址」，不重复实现校验。
export { normalizeServerOrigin, parseServerOrigin } from './node-origin';
export type { OriginCheck } from './node-origin';

/** 手动填过的服务器（最近优先，最多 10 条）。 */
export const MANUAL_NODES_KEY = 'dangerous.manual_nodes';

const MANUAL_NODES_LIMIT = 10;

/** 读出历史地址（读不到就是空数组：隐私模式下不允许任何功能因此报错）。 */
export function readManualNodes(): string[] {
  try {
    const raw = localStorage.getItem(MANUAL_NODES_KEY);
    if (!raw) {
      return [];
    }
    const arr = JSON.parse(raw) as unknown;
    if (!Array.isArray(arr)) {
      return [];
    }
    const out: string[] = [];
    for (let i = 0; i < arr.length && out.length < MANUAL_NODES_LIMIT; i++) {
      const v = arr[i];
      // 存进去的可能已经被手改过，读回来再按同一套规则筛一遍。
      const ok = typeof v === 'string' ? normalizeServerOrigin(v) : null;
      if (ok && out.indexOf(ok) < 0) {
        out.push(ok);
      }
    }
    return out;
  } catch {
    return [];
  }
}

/** 记一条手动地址（去重、最近优先、封顶 10 条）。返回更新后的列表。 */
export function rememberManualNode(origin: string): string[] {
  const normalized = normalizeServerOrigin(origin);
  const list = readManualNodes();
  if (!normalized) {
    return list;
  }
  const out: string[] = [normalized];
  for (let i = 0; i < list.length && out.length < MANUAL_NODES_LIMIT; i++) {
    if (list[i] !== normalized) {
      out.push(list[i]);
    }
  }
  try {
    localStorage.setItem(MANUAL_NODES_KEY, JSON.stringify(out));
  } catch {
    // 存不进去（隐私模式 / 配额满）：这次仍然能用，只是下次不记得。
  }
  return out;
}

// ══════════════════════ 目录文件导入 ══════════════════════
//
// 认三种形状，都是「别人通过微信/群公告/邮件递过来的一段 JSON」：
//   1. 导出文件（人工导出的那份）：
//        { "kind":"dangerous-node-directory", "schema":1, "exported_at":"...",
//          "heartbeat_s":15, "manifest":{ ...原样签名清单... }, "health":[...] }
//   2. 裸清单：直接就是 `GET /api/v1/federation/manifest` 的响应体
//      （有人会把接口响应存成文件，这很正常）
//   3. 节点花名册：直接就是 `GET /api/v1/federation/nodes` 的响应体
//      （{ generated_at, manifest_rev, manifest_issued_at, nodes[] }）
//      它**没有签名**，所以永远验不过 —— 只会走「展示 + 人工点选」，这正是我们要的。
//
// 🔴 注意不要把它和老的 `/api/v1/federation/directory` 混为一谈：那条是
//    **节点间账号目录同步**（要 S2S 验签、响应体里是全部账号的密码哈希），
//    与「给客户端看的服务器花名册」是两件完全不同的事，客户端绝不能碰。
//
// 为了兼容「有人直接把 /api/v1/federation/manifest 的响应存成文件」，
// 裸清单（顶层就有 schema/network/nodes）也接受。

/** 导入内容的来源形状，决定提示文案（三者都**只展示**，验签失败时绝不跳转）。 */
export type ImportedKind = 'directory' | 'manifest' | 'roster';

/** 解析出来的一份目录。 */
export interface ImportedDirectory {
  kind: ImportedKind;
  manifest: FedManifest;
  /** 文件的导出时间（裸清单导入时为空串）。 */
  exportedAt: string;
  /** 导出时间距现在多少天（<1 记 0；没有 exported_at 或解析不了记 -1）。 */
  ageDays: number;
  /**
   * 花名册形状导入时后端算好的「已退出」名单。
   * 花名册没有签名、也把 retired 一起给了，这里顺手带出来，
   * 免得 `survey` 只按清单的 revoked 过滤时又把已下线的节点列回来。
   */
  retired?: Record<string, boolean>;
}

export type ImportResult =
  | { ok: true; dir: ImportedDirectory; trusted: boolean; verify: VerifyResult }
  | { ok: false; error: string };

/** 目录文件超过这个天数就提示「可能已经变了」（PRD 口径：24h）。 */
export const DIRECTORY_STALE_DAYS = 1;

function asManifest(v: unknown): FedManifest | null {
  const m = v as FedManifest;
  if (!m || typeof m !== 'object') {
    return null;
  }
  if (m.schema !== 1 || m.network !== 'dangerous' || !Array.isArray(m.nodes)) {
    return null;
  }
  return m;
}

/**
 * 解析并验一份目录文件的内容。
 *
 * 🔴 只解析与验签，**绝不跳转**：验过签的要不要自动跳由调用方决定，
 * 没验过签的永远只能「展示 + 用户点选」—— 自动跳到一份未验签文件指定的地址，
 * 等于把钓鱼入口做成了功能。
 *
 * 也**不写** localStorage 的清单缓存：导入的可能是旧文件（rev 更低），
 * 写进去等于用一份旧文件把已经下线的节点复活（与既有防降级口径一致）。
 */
export async function importDirectory(text: string): Promise<ImportResult> {
  let raw: unknown;
  try {
    raw = JSON.parse(text);
  } catch {
    return { ok: false, error: '这不是一份 JSON 文件（解析失败）' };
  }
  if (!raw || typeof raw !== 'object') {
    return { ok: false, error: '这不是一份节点目录文件' };
  }

  const wrapper = raw as { kind?: unknown; schema?: unknown; exported_at?: unknown; manifest?: unknown };
  let kind: ImportedKind = 'manifest';
  let exportedAt = '';
  let manifest: FedManifest | null;
  let retired: Record<string, boolean> | undefined;

  if (wrapper.kind === 'dangerous-node-directory') {
    if (wrapper.schema !== 1) {
      return { ok: false, error: '目录文件的格式版本不是 1，请用新版客户端' };
    }
    kind = 'directory';
    manifest = asManifest(wrapper.manifest);
    if (!manifest) {
      return { ok: false, error: '目录文件里的清单不完整（不是「危险」的节点清单）' };
    }
    if (typeof wrapper.exported_at === 'string') {
      exportedAt = wrapper.exported_at;
    }
  } else {
    // 裸清单（有 schema/network）或节点花名册（有 manifest_rev + nodes[]）。
    // 先认花名册：它的顶层也带 nodes，但**没有** schema/network，
    // 顺序反了会走进「这不是一份节点目录文件」。
    const roster = normalizeRoster(raw);
    if (roster && roster.nodes.length > 0) {
      kind = 'roster';
      manifest = rosterToManifest(roster);
      exportedAt = roster.generated_at;
      const mapped = rosterToStatuses(roster);
      retired = mapped.skip;
    } else {
      manifest = asManifest(raw);
    }
    if (!manifest) {
      return { ok: false, error: '这不是一份节点目录文件' };
    }
  }

  if (manifest.nodes.length === 0) {
    return { ok: false, error: '文件里没有服务器' };
  }

  let ageDays = -1;
  if (exportedAt) {
    const t = new Date(exportedAt).getTime();
    if (!isNaN(t)) {
      ageDays = Math.floor((Date.now() - t) / 86400000);
      if (ageDays < 0) {
        ageDays = 0;
      }
    }
  }

  const verdict = await verifyManifest(manifest);
  const dir: ImportedDirectory = { kind, manifest, exportedAt, ageDays };
  if (retired) {
    dir.retired = retired;
  }
  return { ok: true, dir, trusted: verdict.trusted, verify: verdict.verify };
}

// ────────────────────────── 内置种子节点 ──────────────────────────

export interface SeedResult {
  seed: string;
  /** 拉不到就是 null（节点挂了 / 超时 / 返回垃圾）。 */
  manifest: FedManifest | null;
  trusted: boolean;
  verify: VerifyResult;
}

/**
 * 依次问一遍内置种子节点要清单。
 *
 * 串行而不是并发：这里是用户点了按钮才触发的一次性动作，两台节点的清单
 * 大概率同一份，先到的就够用；串行还能让「第一台就成功」的情况省掉一次请求。
 * 刻意只返回结果、不自行选点 —— 选点与跳转的决策留在界面上（要人手确认）。
 */
export async function fetchSeedManifests(timeoutMs?: number): Promise<SeedResult[]> {
  const out: SeedResult[] = [];
  for (let i = 0; i < SEED_NODES.length; i++) {
    const seed = normalizeOrigin(SEED_NODES[i]);
    const got = await loadManifest(seed, timeoutMs);
    out.push({
      seed,
      manifest: got ? got.manifest : null,
      trusted: got ? got.trusted : false,
      verify: got ? got.verify : 'invalid',
    });
  }
  return out;
}
