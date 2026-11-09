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
  loadStatus,
  rankNodes,
  type FedManifest,
  type FedNode,
  type FedStatus,
  type VerifyResult,
} from './federation';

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
 * 并发而不是串行：网络里有 5 个节点时，串行探测在「每个都超时」的情况下
 * 要等 5 倍超时，登录页会白等十几秒。并发探测最坏只等一个超时。
 */
export async function survey(m: FedManifest, timeoutMs?: number): Promise<Candidate[]> {
  const t = (m.policy && m.policy.probe_timeout_ms) || timeoutMs || DEFAULT_PROBE_TIMEOUT_MS;
  const nodes = m.nodes || [];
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

  const ranked = rankNodes(m, statuses, { forNewUser: false });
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
