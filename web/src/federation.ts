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
  /** 对外基址（部署时由服务端 DANGEROUS_API_BASE 写进清单）；空串表示不可达，选点时跳过。 */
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

/**
 * 本网络的**唯一签发权**（服务端 v0.31.0 / P5-1 引入）。
 *
 * 为什么客户端也要认它：v0.30.0 及以前任何节点都能签一版新清单，客户端
 * 「任一节点的签名验过就采纳」。把签发权写进**被签名的内容**之后，
 * 「谁能改这份花名册」这件事才有协议层答案。
 *
 * 为什么公钥也要一起被签：只钉节点号的话，攻击者造一份「authority=n0、
 * 公钥是攻击者的」清单就能接管网络。所以节点号与公钥必须成对出现。
 */
export interface FedAuthority {
  /** 签发节点号，如 "n0"。空串表示 v0.30.0 及更早签的兼容期清单。 */
  node: string;
  /** 签发节点公钥（base64 ed25519）。 */
  pubkey: string;
}

export interface FedManifest {
  schema: number;
  network: string;
  rev: number;
  issued_at: string;
  issued_by: string;
  /**
   * v0.31.0 起服务端无条件写入（`Manifest.Authority` 没有 omitempty），
   * 但 v0.30.0 及更早签出的清单里**没有这个键**，所以这里是可选的：
   * 缺失 / node 为空串 → 兼容期清单，规范串里不出现 authority 行。
   */
  authority?: FedAuthority;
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

/**
 * 去掉首尾空白。与 Go 的 `strings.TrimSpace` 对齐。
 *
 * 为什么不用 String.prototype.trim：Go 的 TrimSpace 用的是 unicode.IsSpace，
 * 比 JS 的 trim 多认 U+0085（NEL）。这里的判断只用于「签发权是否声明」
 * 这一个布尔，差异影响极小；但仍然按 Go 的字符集实现，免得以后有人
 * 拿它做严格比较时踩一次「服务端认为有 authority、客户端认为没有」。
 */
function trimSpace(s: string): string {
  // JS 的 \s 覆盖 Go 白名单里的其余字符（含 U+00A0 / U+3000 / U+202F），
  // 差的那一个 U+0085 显式补上。
  return s.replace(/^[\s\u0085]+/, '').replace(/[\s\u0085]+$/, '');
}

/**
 * 取清单的签发权，字段缺失时补空串（Go 反序列化到零值也是空串）。
 *
 * 不直接读 `m.authority.node` 是因为要挡住两种坏输入：
 * 老清单（没这个键）与手工编辑过的文件（`"authority": null` / 字段类型不对）。
 */
export function readAuthority(m: FedManifest): FedAuthority {
  const a = m.authority as FedAuthority | null | undefined;
  if (!a || typeof a !== 'object') {
    return { node: '', pubkey: '' };
  }
  return {
    node: typeof a.node === 'string' ? a.node : '',
    pubkey: typeof a.pubkey === 'string' ? a.pubkey : '',
  };
}

/**
 * 这份清单是否声明了签发权。等价于 Go 的 `Manifest.HasAuthority()`：
 * 只看 node 去空白后是否非空，**不看 pubkey**（服务端注释里写明这一点，
 * 两边必须同判据，否则「有 node 没 pubkey」的清单会在两侧拼出不同的串）。
 */
export function hasAuthority(m: FedManifest): boolean {
  return trimSpace(readAuthority(m).node) !== '';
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
 *   authority=n0;pubkey=...        ← 仅当声明了签发权时才有这一行
 *   policy=probe_timeout_ms=800;probe_replicas=6;sticky_minutes=30;max_load_bp=8500;ticket_ttl_hours=720
 *   node=id=n0;name=...;api=...;pubkey=...;realm=main;realm_mode=owner;roles=relay;weight=50;accept_new=true
 *   revoked=
 *
 * 🔴 `authority` 这一行是 v0.31.0 补上的**致命缺口**：服务端在
 * `manifest.go:266-271` 会在 `HasAuthority()` 时多输出一行，而本函数此前
 * 完全不输出 —— 于是 v0.31.0 之后签出的每一份清单都在浏览器里验签失败
 * （`loadManifest` 恒返回 trusted=false）→ 多节点下拉永不出现 →
 * 「掉线自动换服务器」整条链路是死的。对齐之后才第一次真正验得过。
 */
export function canonicalManifest(m: FedManifest): string {
  const lines: string[] = [
    'dangerous-manifest-v1',
    'network=' + m.network,
    'rev=' + m.rev,
    'issued_at=' + canonicalTime(m.issued_at),
    'issued_by=' + m.issued_by,
  ];
  // 只在声明了签发权时输出。**无条件输出**会让 v0.30.0 及更早签的清单
  // 全部验签失败 —— 那正是这一行最初被加进来时的兼容顾虑，沿用 Go 的判断。
  if (hasAuthority(m)) {
    const a = readAuthority(m);
    lines.push('authority=' + a.node + ';pubkey=' + a.pubkey);
  }
  lines.push('policy=' + canonicalPolicy(m.policy));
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

/**
 * 整份清单的信任判定（`loadManifest` 与「导入目录文件」共用同一份逻辑）。
 *
 * 🔴 有 authority 时的判据**必须**是「只有签发权那一把签名算数」：
 * v0.30.0 及以前的规则是「任一节点验过就采纳」，而清单是全网共享的，
 * 于是 n1 的管理员也能改全网主机列表 —— 那正是 v0.31.0 要消灭的东西。
 * 服务端 `ValidateUpgrade` 在本地已有 authority 时也只认那一把公钥，
 * 客户端若继续「任一节点即可」，两边的信任语义就分裂了。
 *
 * 返回三态：'unsupported' 只在**本浏览器没有 Ed25519** 时出现，
 * 与「验了但不通过」（'invalid'）必须区分开 —— 前者要提示用户
 * 「这份文件没法校验」，后者要提示「这份文件被改过」。
 */
export async function verifyManifest(
  m: FedManifest,
): Promise<{ trusted: boolean; verify: VerifyResult }> {
  const sigs = m.signatures || [];
  if (sigs.length === 0) {
    return { trusted: false, verify: 'invalid' };
  }

  // 先看有没有 Ed25519：没有就一律 unsupported，别把「验不了」说成「验过了」。
  if (!hasEd25519()) {
    return { trusted: false, verify: 'unsupported' };
  }

  const authNode = hasAuthority(m) ? readAuthority(m).node : '';

  if (authNode !== '') {
    // 有签发权：只认它的签名。顺序也按它先来，取第一条有效结果。
    let found = false;
    for (let i = 0; i < sigs.length; i++) {
      if (sigs[i].node !== authNode) {
        continue;
      }
      found = true;
      const r = await verifyManifestSignature(m, sigs[i]);
      return { trusted: r === 'valid', verify: r };
    }
    // 声明了签发权却没有它的签名：这不是「兼容期」，是缺签。
    if (!found) {
      return { trusted: false, verify: 'invalid' };
    }
  }

  // 兼容期（没有 authority）或上面没能短路：沿用老判据，任一可信签名即可。
  let verify: VerifyResult = 'unsupported';
  for (let i = 0; i < sigs.length; i++) {
    const r = await verifyManifestSignature(m, sigs[i]);
    if (r === 'valid') {
      return { trusted: true, verify: 'valid' };
    }
    // 保留「第一条」的结果：全是 invalid 时报 invalid 比报 unsupported 更有信息量。
    if (i === 0) {
      verify = r;
    }
  }
  return { trusted: false, verify };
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

  // 验签统一走 verifyManifest：有 authority 时只认签发权那一把，
  // 与 Go 的 ValidateUpgrade 同判据（详见该函数的注释）。
  const verdict = await verifyManifest(manifest);
  return { manifest, trusted: verdict.trusted, verify: verdict.verify, source: root };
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

/**
 * 节点花名册里的一行（`GET /api/v1/federation/nodes` 的 `nodes[]`）。
 *
 * 🔴 三条与「探测不到的节点」有关的约定，任何一条理解错都会让选点把用户带到黑洞：
 *   1. **探测不到的节点不会被省略**：它会保留这一行，`status` 是 `"unreachable"`，
 *      运行时字段是 **`null`**。所以这些字段的类型必须是 `number | null`，
 *      不能用「有默认值」的写法 —— **`null` 不是 0**。把 `null` 当 0 会让一台
 *      完全挂掉的机器拿到「负载 0、库延迟 0」的满分，直接排到第一位。
 *   2. `retired` 是**后端算好的**（`节点号在 manifest.revoked 里 || api 为空`），
 *      客户端直接用，不要自己再拼一遍条件 —— 两处判断早晚会分叉，而分叉的表现是
 *      「有些客户端还能看到已下线的节点」。
 *   3. `node_id` 在 JSON 里是**字符串**（`"n0"`），不是数字。这里仍然兼容数字
 *      （写成 `0` 时按 `n0` 理解），因为协议早期版本和手写文件都可能给数字。
 */
export interface FedRosterNode {
  node_id: string;
  name: string;
  /**
   * 对外基址。线上可能发 `null`（Go 侧是 `*string`：节点没配对外地址时就是空）。
   * 归一化时统一压成空串，于是下游只需要判 `''` 这一种情况。
   */
  api_base: string;
  realm: string;
  weight: number;
  accept_new: boolean;
  /** 后端算好的「已退出」标记。true 表示不再作为选点候选。 */
  retired: boolean;
  /** `"online"` / `"unreachable"`（将来可能加值，未知值一律按不可用处理）。 */
  status: string;
  online_users: number | null;
  load1: number | null;
  mem_used_ratio: number | null;
  db_ping_ms: number | null;
  observed_at: string | null;
}

/** `GET /api/v1/federation/nodes` 的整份响应。 */
export interface FedNodeRoster {
  generated_at: string;
  /** 这份花名册是基于哪一版清单算出来的（与 manifest.rev 对应）。 */
  manifest_rev: number;
  manifest_issued_at: string;
  nodes: FedRosterNode[];
}

/** 与 Go 的 federation.DefaultPolicy() 同值（缺省选点参数）。 */
export const DEFAULT_POLICY: FedPolicy = {
  probe_timeout_ms: 800,
  probe_replicas: 6,
  sticky_minutes: 30,
  max_load_bp: 8500,
  ticket_ttl_hours: 720,
};

/** 数字字段归一化：非有限值一律变 null（**不当 0**），见 FedRosterNode 的注释。 */
function numOrNull(v: unknown): number | null {
  return typeof v === 'number' && isFinite(v) ? v : null;
}

function nodeIdOf(v: unknown): string {
  if (typeof v === 'string') {
    return v;
  }
  // 数字 0 → "n0"：协议写的是字符串，但早期/手写的花名册里出现过数字。
  if (typeof v === 'number' && isFinite(v) && v >= 0) {
    return 'n' + Math.floor(v);
  }
  return '';
}

/**
 * 把响应体归一化成 `FedNodeRoster`；形状不对返回 null（宁可当「拉不到」，
 * 也不要把一段垃圾当成花名册喂给选点）。
 */
export function normalizeRoster(raw: unknown): FedNodeRoster | null {
  const r = raw as {
    generated_at?: unknown;
    manifest_rev?: unknown;
    manifest_issued_at?: unknown;
    nodes?: unknown;
  };
  if (!r || typeof r !== 'object' || !Array.isArray(r.nodes)) {
    return null;
  }
  const nodes: FedRosterNode[] = [];
  for (let i = 0; i < r.nodes.length; i++) {
    const n = r.nodes[i] as Record<string, unknown>;
    if (!n || typeof n !== 'object') {
      continue;
    }
    const id = nodeIdOf(n.node_id);
    if (id === '') {
      // 没有节点号的行无法与清单对上，直接丢弃（清单才是身份的权威）。
      continue;
    }
    nodes.push({
      node_id: id,
      name: typeof n.name === 'string' ? n.name : '',
      api_base: typeof n.api_base === 'string' ? n.api_base : '',
      realm: typeof n.realm === 'string' ? n.realm : '',
      weight: typeof n.weight === 'number' && isFinite(n.weight) ? n.weight : 50,
      // accept_new 缺省时按「接新用户」处理，与 Go 的零值语义相反但更安全：
      // 全网络都 draining 时 rankNodes 本来就会退回全集。
      accept_new: n.accept_new !== false,
      retired: n.retired === true,
      status: typeof n.status === 'string' ? n.status : '',
      online_users: numOrNull(n.online_users),
      load1: numOrNull(n.load1),
      mem_used_ratio: numOrNull(n.mem_used_ratio),
      db_ping_ms: numOrNull(n.db_ping_ms),
      observed_at: typeof n.observed_at === 'string' ? n.observed_at : null,
    });
  }
  return {
    generated_at: typeof r.generated_at === 'string' ? r.generated_at : '',
    manifest_rev: typeof r.manifest_rev === 'number' && isFinite(r.manifest_rev) ? r.manifest_rev : 0,
    manifest_issued_at: typeof r.manifest_issued_at === 'string' ? r.manifest_issued_at : '',
    nodes,
  };
}

/**
 * 拉一份节点花名册（匿名、`no-store`、CORS `*`，**不需要 token**）。
 *
 * 为什么用它而不是逐台探 `/federation/status`：一台机器一次请求就能拿到全网络
 * 的负载，5 台节点的网络从「5 次跨源往返」变成 1 次；而且它天然知道
 * 「哪些节点探不到」（status=unreachable），不需要我们自己推断。
 * 拉不到就返回 null，调用方退回逐台探测 —— 服务端可能是旧版本（没有这个接口）。
 */
export async function loadNodeRoster(
  base: string,
  timeoutMs: number = DEFAULT_PROBE_TIMEOUT_MS,
): Promise<FedNodeRoster | null> {
  const root = (base || '').replace(/\/+$/, '');
  const res = await fetchWithTimeout(root + '/api/v1/federation/nodes', timeoutMs, {
    Accept: 'application/json',
  });
  if (!res || !res.ok) {
    return null;
  }
  try {
    return normalizeRoster(await res.json());
  } catch {
    return null;
  }
}

/**
 * 把花名册翻译成「节点号 → 负载」，供 `rankNodes` 打分；同时给出「应当跳过」的名单。
 *
 * 只有当 `status === 'online'` **且**三个打分要用的指标全都有值时才给 status，
 * 否则一律给 null（= 不参与打分、排在有数据的后面）。
 * 这一条是「不要把 null 当成 0」的具体落点：`load1: null` 若被当成 0，
 * 一台连不上的机器会算出满分。
 */
export function rosterToStatuses(roster: FedNodeRoster): {
  statuses: Record<string, FedStatus | null>;
  skip: Record<string, boolean>;
} {
  const statuses: Record<string, FedStatus | null> = {};
  const skip: Record<string, boolean> = {};
  for (let i = 0; i < roster.nodes.length; i++) {
    const n = roster.nodes[i];
    if (n.retired) {
      skip[n.node_id] = true;
      continue;
    }
    // 没有对外基址的节点给了也连不上。后端本应把它算成 retired（`api 为空`），
    // 这里再兜一层：宁可少列一台，也不要让用户点到一个空地址。
    if (!n.api_base) {
      skip[n.node_id] = true;
      continue;
    }
    if (n.status !== 'online' || n.load1 === null || n.mem_used_ratio === null || n.db_ping_ms === null) {
      statuses[n.node_id] = null;
      continue;
    }
    statuses[n.node_id] = {
      node_id: n.node_id,
      realm: n.realm,
      rev: roster.manifest_rev,
      accept_new: n.accept_new,
      online_users: n.online_users === null ? 0 : n.online_users,
      // 花名册里没有「每分钟消息数」和协议版本，给中性值：
      // 这两个字段不参与打分（见 rankNodes），留空比编一个数字诚实。
      msg_per_min: 0,
      fed_version: '',
      load1: n.load1,
      mem_used_ratio: n.mem_used_ratio,
      db_ping_ms: n.db_ping_ms,
      server_time: n.observed_at === null ? '' : n.observed_at,
    };
  }
  return { statuses, skip };
}

/**
 * 把花名册当成一份「清单」用（**没有公钥、没有签名**）。
 *
 * 用途只有一个：用户把 `/api/v1/federation/nodes` 的响应存成文件、或直接粘进来时，
 * 我们仍然能列出节点让人点选。它**永远验不过签**（没有 signatures），
 * 所以上层只会走「展示 + 人工点选」那条路，不可能被自动跳转 —— 这正是我们要的。
 */
export function rosterToManifest(r: FedNodeRoster): FedManifest {
  const nodes: FedNode[] = [];
  for (let i = 0; i < r.nodes.length; i++) {
    const n = r.nodes[i];
    nodes.push({
      id: n.node_id,
      name: n.name !== '' ? n.name : n.node_id,
      api: n.api_base,
      pubkey: '',
      realm: n.realm,
      realm_mode: '',
      roles: [],
      weight: n.weight,
      accept_new: n.accept_new,
    });
  }
  return {
    schema: 1,
    network: 'dangerous',
    rev: r.manifest_rev,
    issued_at: r.manifest_issued_at,
    issued_by: '',
    nodes,
    policy: DEFAULT_POLICY,
    revoked: [],
    signatures: [],
  };
}

// ────────────────────────── 选点 ──────────────────────────

/** 打分用的中间结构，导出是为了单测能直接看分数。 */
export interface NodeScore {
  node: FedNode;
  score: number;
  reason: string;
}

/**
 * 没有负载数据的节点固定拿这个分（见 rankNodes 的注释：必须低于任何有数据节点的最低分）。
 * 抽成常量是为了让「改分数」这件事只有一处、且能被单测直接引用。
 */
export const NO_STATUS_SCORE = -1000;

/**
 * 给候选节点打分（分数越高越优先）。纯函数，不发请求。
 *
 * 打分不是一个「越忙越靠后」的线性排序，因为现实里有几种情况必须一票否决：
 *   - api 为空 → 直接出局（unreachable，配置文件里本来就没给地址）；
 *   - revoked 名单里的 → 直接出局（被踢出网络的节点可能还在应答，但不能再导流给它）；
 *   - `opts.skip[id]` 为真 → 直接出局（花名册里 `retired=true` 的节点，
 *     后端已经算好了「已退出」，这里直接用，不再自己拼一遍条件）；
 *   - accept_new=false → 出局**除非**名单里已经没有别人接新用户（那是排空中的节点，
 *     宁可慢也不要 502）。
 * 剩下的按「负载越低越高分、权重越大越高分、库延迟越低越高分」加权。
 *
 * 🔴 没有负载数据（含花名册里 `status=unreachable`、运行时字段为 null 的节点）
 * 给的是 **-1000 分**，不是一个「小正数」。原因：有数据的节点在极端情况下会算出
 * 负分（负载打满 -60、内存 -20、库延迟 -30），如果无数据只给 1 分，一台**完全连不上**
 * 的机器就会排在一台「很忙但活着」的机器前面 —— 首开用户会被送到黑洞里。
 * -1000 低于任何有数据节点的最低分（约 -60），保证「有数据的永远在前」。
 */
export function rankNodes(
  manifest: FedManifest,
  statuses: Record<string, FedStatus | null>,
  opts?: { forNewUser?: boolean; preferRealm?: string; skip?: Record<string, boolean> },
): NodeScore[] {
  const forNewUser = !!(opts && opts.forNewUser);
  const preferRealm = (opts && opts.preferRealm) || '';
  const skip = (opts && opts.skip) || {};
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
    if (skip[n.id]) {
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
      out.push({ node: n, score: NO_STATUS_SCORE, reason: 'no-status' });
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
