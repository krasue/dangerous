// 多节点联邦的客户端底座（v0.22.0 / P0 → v0.25.0 / P3 接线）。
//
// P0 时这个文件没有任何调用方（`FF_FEDERATION=false`，整块被 tree-shake 掉），
// 目的是先把「清单长什么样、怎么验签、怎么打分」这三件最容易做错的事
// 写成可单测的纯模块。P3 起由 `nodes.ts` 接管接线：发现 → 探测 → 打分 →
// 选点 / 切换，逻辑本身一行没改。
//
// 三条设计约束（写代码前就定死）：
//
//   1. 任何失败都返回 null，绝不抛异常。选点在登录页执行，抛异常等于白屏。
//      拉不到清单 / 验签失败 / 超时 / 返回垃圾 → 一律静默回退当前 origin。
//   2. 不引入新依赖。Ed25519 用 WebCrypto（新浏览器有、老浏览器没有），
//      没有就报 'unsupported' 而不是「假装验过了」。
//      本项目要跑 iOS 11 / Android 5 / 微信 X5(Chromium 66)，那三个环境
//      都**没有** Ed25519 —— 所以 P3 只允许「验不了就不切节点」，
//      绝对不能因为验不了就放行。
//   3. 规范化字符串必须与 Go 的 federation.CanonicalString 逐字节相同。
//      改这里任何一个字符都要同时改 Go 侧并有对应单测。

/**
 * 功能开关（v0.25.0 起为 true：`nodes.ts` 已经在用这条链路）。
 *
 * 保留这个常量而不是删掉，是为了「单节点部署想彻底关掉选点」时有一个
 * 明确的开关位；真正的运行时判断仍然看「清单里节点数 > 1」，
 * 因为开关是编译期常量，而节点数是运行期事实。
 */
export const FF_FEDERATION = true;

/**
 * 与 Go 侧 federationProtocolVersion 对齐：服务端在 X-Fed-Version 头里回这个值，
 * 客户端拿它判断「对面是不是同一代协议」。P1 加 S2S 时只能加版本，不能改语义。
 */
export const FED_PROTOCOL_VERSION = '1';

/** 缺省探测超时（毫秒）。与清单 policy.probe_timeout_ms 是同一语义，这里是兜底值。 */
export const DEFAULT_PROBE_TIMEOUT_MS = 800;

export interface FedPolicy {
  probe_timeout_ms: number;
  probe_replicas: number;
  sticky_minutes: number;
  max_load_bp: number;
  ticket_ttl_hours: number;
}

export interface FedNode {
  id: string;
  name: string;
  /** 对外基址，如 https://<N0_PUBLIC_HOST>；空串表示不可达，选点时跳过。 */
  api: string;
  pubkey: string;
  realm: string;
  realm_mode: string;
  roles: string[];
  weight: number;
  accept_new: boolean;
}

export interface FedSignature {
  node: string;
  alg: string;
  sig: string;
}

export interface FedManifest {
  schema: number;
  network: string;
  rev: number;
  issued_at: string;
  issued_by: string;
  nodes: FedNode[];
  policy: FedPolicy;
  revoked: string[];
  signatures: FedSignature[];
}

/** 选点用的实时指标（/api/v1/federation/status 的返回）。 */
export interface FedStatus {
  node_id: string;
  realm: string;
  rev: number;
  accept_new: boolean;
  online_users: number;
  msg_per_min: number;
  load1: number;
  mem_used_ratio: number;
  db_ping_ms: number;
  server_time: string;
  fed_version: string;
}

/** 清单的加载结果。status 用字符串而不是 boolean，是为了让调用方无法忽略「验不了」。 */
export type VerifyResult = 'valid' | 'invalid' | 'unsupported';

// ────────────────────────── 规范化 ──────────────────────────

/**
 * 把值里的换行压成空格。与 Go 的 oneLine 顺序一致：
 * 先 "\r\n"，再 "\r"，再 "\n" —— 顺序反了 "\r\n" 会变成两个空格。
 */
function oneLine(s: string): string {
  if (s.indexOf('\n') < 0 && s.indexOf('\r') < 0) {
    return s;
  }
  return s.replace(/\r\n/g, ' ').replace(/\r/g, ' ').replace(/\n/g, ' ');
}

/** 时间一律归一到 UTC 整秒的 RFC3339（与 Go 的 UTC().Truncate(秒).Format(RFC3339) 等价）。 */
export function canonicalTime(iso: string): string {
  const d = new Date(iso);
  if (isNaN(d.getTime())) {
    return iso;
  }
  // toISOString 固定输出 2026-11-09T15:30:00.000Z，截到秒再补 Z。
  return d.toISOString().slice(0, 19) + 'Z';
}

function canonicalPolicy(p: FedPolicy): string {
  return (
    'probe_timeout_ms=' + p.probe_timeout_ms +
    ';probe_replicas=' + p.probe_replicas +
    ';sticky_minutes=' + p.sticky_minutes +
    ';max_load_bp=' + p.max_load_bp +
    ';ticket_ttl_hours=' + p.ticket_ttl_hours
  );
}

function canonicalNode(n: FedNode): string {
  return (
    'id=' + n.id +
    ';name=' + oneLine(n.name) +
    ';api=' + oneLine(n.api) +
    ';pubkey=' + n.pubkey +
    ';realm=' + n.realm +
    ';realm_mode=' + n.realm_mode +
    ';roles=' + (n.roles || []).join(',') +
    ';weight=' + n.weight +
    ';accept_new=' + (n.accept_new ? 'true' : 'false')
  );
}

/**
 * 生成验签用的规范化字符串。**必须与 Go 的 federation.CanonicalString 逐字节相同。**
 *
 * 🔴 不要改成 JSON.stringify：Go 与 JS 在键序、浮点格式、HTML 转义（<>&）、
 * Unicode 转义上都不同，一旦用 JSON 做签名载体，浏览器永远验不过服务端签名。
 *
 * 格式（行序固定，行尾 \n）：
 *   dangerous-manifest-v1
 *   network=dangerous
 *   rev=1
 *   issued_at=2026-11-09T15:15:00Z
 *   issued_by=n0
 *   policy=probe_timeout_ms=800;probe_replicas=6;sticky_minutes=30;max_load_bp=8500;ticket_ttl_hours=720
 *   node=id=n0;name=...;api=...;pubkey=...;realm=main;realm_mode=owner;roles=relay;weight=50;accept_new=true
 *   revoked=
 */
export function canonicalManifest(m: FedManifest): string {
  const lines: string[] = [
    'dangerous-manifest-v1',
    'network=' + m.network,
    'rev=' + m.rev,
    'issued_at=' + canonicalTime(m.issued_at),
    'issued_by=' + m.issued_by,
    'policy=' + canonicalPolicy(m.policy),
  ];
  for (let i = 0; i < m.nodes.length; i++) {
    lines.push('node=' + canonicalNode(m.nodes[i]));
  }
  lines.push('revoked=' + (m.revoked || []).join(','));
  return lines.join('\n') + '\n';
}

// ────────────────────────── 验签 ──────────────────────────

function b64ToBytes(b64: string): Uint8Array | null {
  try {
    const raw = atob(b64);
    const out = new Uint8Array(raw.length);
    for (let i = 0; i < raw.length; i++) {
      out[i] = raw.charCodeAt(i);
    }
    return out;
  } catch {
    return null;
  }
}

/**
 * WebCrypto 的 Ed25519 尚未进入 TS 的 AlgorithmIdentifier 联合类型，
 * 这里用一个最小接口描述「我们实际用到的那两个方法」。
 *
 * 不用 @ts-expect-error：那个指令在「TS 开始认 Ed25519」之后会变成
 * 「未使用的指令」而报错，升级 TS 就会突然编译不过。用一个本地接口最稳。
 */
interface Ed25519Subtle {
  importKey(
    format: string,
    keyData: Uint8Array,
    algorithm: { name: string },
    extractable: boolean,
    usages: string[],
  ): Promise<unknown>;
  verify(
    algorithm: { name: string },
    key: unknown,
    signature: Uint8Array,
    data: Uint8Array,
  ): Promise<boolean>;
}

/** 本环境是否具备校验 ed25519 的能力（结果缓存，避免每次探测都试一遍）。 */
let ed25519Support: boolean | null = null;

function hasEd25519(): boolean {
  if (ed25519Support !== null) {
    return ed25519Support;
  }
  try {
    const subtle = globalThis.crypto && globalThis.crypto.subtle;
    ed25519Support = !!(subtle && typeof subtle.importKey === 'function');
  } catch {
    ed25519Support = false;
  }
  return ed25519Support;
}

/**
 * 用清单里该节点的公钥验证它自己的一条签名。
 *
 * 返回三态而不是 boolean：
 *   'valid'       —— 签名对得上；
 *   'invalid'     —— 签名对不上（内容被改，或公钥不是它）；
 *   'unsupported' —— 这个浏览器没有 Ed25519（iOS 11 / Android 5 / X5 都没有）。
 *
 * 🔴 'unsupported' 绝不能被当成 'valid'。拿不到验签能力时唯一安全的做法是
 * 「不使用这份清单做任何决策」，而不是「让它过」—— 否则攻击者只要挑老浏览器
 * 下手就能把用户导去任意服务器。
 */
export async function verifyManifestSignature(
  m: FedManifest,
  sig: FedSignature,
): Promise<VerifyResult> {
  if (!hasEd25519()) {
    return 'unsupported';
  }
  let node: FedNode | null = null;
  for (let i = 0; i < m.nodes.length; i++) {
    if (m.nodes[i].id === sig.node) {
      node = m.nodes[i];
      break;
    }
  }
  if (!node) {
    return 'invalid';
  }
  const pubBytes = b64ToBytes(node.pubkey);
  const sigBytes = b64ToBytes(sig.sig);
  if (!pubBytes || pubBytes.length !== 32 || !sigBytes || sigBytes.length !== 64) {
    return 'invalid';
  }
  // 验签必须把签名列表排除在规范化内容之外，否则「签名包含签名」成了自指。
  const unsigned: FedManifest = { ...m, signatures: [] };
  const data = new TextEncoder().encode(canonicalManifest(unsigned));
  try {
    const subtle = globalThis.crypto.subtle as unknown as Ed25519Subtle;
    const key = await subtle.importKey('raw', pubBytes, { name: 'Ed25519' }, false, ['verify']);
    const ok = await subtle.verify({ name: 'Ed25519' }, key, sigBytes, data);
    return ok ? 'valid' : 'invalid';
  } catch {
    // 有的环境 importKey 存在但不认 Ed25519：此时仍然是「验不了」。
    ed25519Support = false;
    return 'unsupported';
  }
}

// ────────────────────────── 抓取 ──────────────────────────

/**
 * 带超时的 fetch。**不用 AbortSignal.timeout**：它在 iOS<16 / Chromium<103 上不存在，
 * 而本项目的最低支持线是 iOS 11 —— 直接调用会抛 TypeError，
 * 表现为「登录页选点静默失效」，线上极难定位。
 */
async function fetchWithTimeout(url: string, timeoutMs: number, headers?: Record<string, string>): Promise<Response | null> {
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), timeoutMs);
  try {
    return await fetch(url, {
      method: 'GET',
      signal: ctrl.signal,
      // 不带 cookie：这两个接口本来就是匿名的，带上反而会在跨域时触发预检。
      credentials: 'omit',
      cache: 'no-cache',
      headers: headers || {},
    });
  } catch {
    return null;
  } finally {
    clearTimeout(timer);
  }
}

export interface LoadedManifest {
  manifest: FedManifest;
  /** 至少有一条签名验过了。为 false 时**不得用于切节点**。 */
  trusted: boolean;
  /** 第一条可验签名（或第一条签名）的验签结果，便于上层区分「被篡改」与「验不了」。 */
  verify: VerifyResult;
  /** 这份清单来自哪个 origin（同源时为空串）。 */
  source: string;
}

/**
 * 从某个节点拉清单并验签。任何失败返回 null（不抛异常）。
 *
 * base 为空串表示同源。返回值里 trusted=false 的清单只可用于「知道网络里还有谁」，
 * 不能用于自动切服务器。
 */
export async function loadManifest(
  base: string,
  timeoutMs: number = DEFAULT_PROBE_TIMEOUT_MS * 2,
): Promise<LoadedManifest | null> {
  const root = (base || '').replace(/\/+$/, '');
  const res = await fetchWithTimeout(root + '/api/v1/federation/manifest', timeoutMs, {
    Accept: 'application/json',
  });
  if (!res || !res.ok) {
    return null;
  }
  let manifest: FedManifest;
  try {
    manifest = (await res.json()) as FedManifest;
  } catch {
    return null;
  }
  // 基础形状校验：宁可当成「拉不到」，也不要把一段垃圾当成清单。
  if (!manifest || manifest.schema !== 1 || manifest.network !== 'dangerous' || !Array.isArray(manifest.nodes)) {
    return null;
  }

  let verify: VerifyResult = 'unsupported';
  let trusted = false;
  const sigs = manifest.signatures || [];
  for (let i = 0; i < sigs.length; i++) {
    const r = await verifyManifestSignature(manifest, sigs[i]);
    if (r === 'valid') {
      verify = 'valid';
      trusted = true;
      break;
    }
    // 保留「第一条」的结果：全是 invalid 时报 invalid 比报 unsupported 更有信息量。
    if (i === 0) {
      verify = r;
    }
  }
  return { manifest, trusted, verify, source: root };
}

/** 拉某节点的实时负载指标。失败返回 null。 */
export async function loadStatus(
  base: string,
  timeoutMs: number = DEFAULT_PROBE_TIMEOUT_MS,
): Promise<FedStatus | null> {
  const root = (base || '').replace(/\/+$/, '');
  const res = await fetchWithTimeout(root + '/api/v1/federation/status', timeoutMs, {
    Accept: 'application/json',
  });
  if (!res || !res.ok) {
    return null;
  }
  try {
    const st = (await res.json()) as FedStatus;
    if (!st || typeof st.node_id !== 'string') {
      return null;
    }
    return st;
  } catch {
    return null;
  }
}

// ────────────────────────── 选点 ──────────────────────────

/** 打分用的中间结构，导出是为了单测能直接看分数。 */
export interface NodeScore {
  node: FedNode;
  score: number;
  reason: string;
}

/**
 * 给候选节点打分（分数越高越优先）。纯函数，不发请求。
 *
 * 打分不是一个「越忙越靠后」的线性排序，因为现实里有几种情况必须一票否决：
 *   - api 为空 → 直接出局（unreachable，配置文件里本来就没给地址）；
 *   - revoked 名单里的 → 直接出局（被踢出网络的节点可能还在应答，但不能再导流给它）；
 *   - accept_new=false → 出局**除非**名单里已经没有别人接新用户（那是排空中的节点，
 *     宁可慢也不要 502）。
 * 剩下的按「负载越低越高分、权重越大越高分、库延迟越低越高分」加权。
 */
export function rankNodes(
  manifest: FedManifest,
  statuses: Record<string, FedStatus | null>,
  opts?: { forNewUser?: boolean; preferRealm?: string },
): NodeScore[] {
  const forNewUser = !!(opts && opts.forNewUser);
  const preferRealm = (opts && opts.preferRealm) || '';
  const revoked = manifest.revoked || [];
  const maxLoadBP = (manifest.policy && manifest.policy.max_load_bp) || 8500;

  const usable: FedNode[] = [];
  for (let i = 0; i < manifest.nodes.length; i++) {
    const n = manifest.nodes[i];
    if (!n.api || !n.api.trim()) {
      continue;
    }
    if (revoked.indexOf(n.id) >= 0) {
      continue;
    }
    usable.push(n);
  }

  let candidates = usable;
  if (forNewUser) {
    const accepting = usable.filter((n) => n.accept_new);
    // 全都在排空时退回全集：至少还有地方能登，而不是告诉用户「没有可用服务器」。
    candidates = accepting.length > 0 ? accepting : usable;
  }

  const out: NodeScore[] = [];
  for (let i = 0; i < candidates.length; i++) {
    const n = candidates[i];
    const st = statuses[n.id] || null;
    if (!st) {
      // 拉不到 status：可以选，但排在有数据的后面。完全排除会让
      // 「/federation/status 被防火墙拦了」这种局部故障变成整网不可用。
      out.push({ node: n, score: 1, reason: 'no-status' });
      continue;
    }
    let score = 100;
    const weight = n.weight > 0 ? n.weight : 50;
    score += Math.min(weight, 100) * 0.5;
    // 负载：在 max_load_bp（万分比）处扣到 0 分，超过则倒扣。
    const loadBP = Math.round(st.load1 * 10000);
    score -= Math.min(loadBP / Math.max(maxLoadBP, 1), 2) * 30;
    score -= Math.min(st.mem_used_ratio, 1) * 20;
    score -= Math.min(st.db_ping_ms / 100, 3) * 10;
    if (preferRealm && n.realm === preferRealm) {
      score += 20;
    }
    if (forNewUser && !n.accept_new) {
      score -= 200; // 排空中的节点只作为兜底
    }
    out.push({ node: n, score: score, reason: 'scored' });
  }
  // 稳定排序：同分时按节点 id 定序。老引擎（Android 5 / X5）的 Array.sort
  // 不保证稳定，同分节点顺序抖动会让登录页的「推荐服务器」跳来跳去。
  out.sort((a, b) => {
    if (b.score !== a.score) {
      return b.score - a.score;
    }
    return a.node.id < b.node.id ? -1 : a.node.id > b.node.id ? 1 : 0;
  });
  return out;
}
