/**
 * 信令通道（ARCH-AV §5.2 / §5.3）：下行是 WS 帧的**类型**，上行是 REST 调用。
 *
 * 🔴 WS 是单向推送：**发送一律走 REST**。上行必须走 REST 的第二个理由是
 * 「幽灵呼叫 = 0」要求同步裁决 —— fire-and-forget 的 WS 上行给不了
 * 「对方到底响了没有」这个答案。
 *
 * 本文件只做「类型 + 抓取 + 编号」，不含任何状态机、不订阅任何东西。
 */
import { api } from '../api';
import { newId } from '../uuid';

// ── GET /api/v1/av/config ────────────────────────────────────

/** 与 `view.IceServerView` 同形，可直接塞进 `new RTCPeerConnection({iceServers})`。 */
export interface IceServerView {
  urls: string[];
  username?: string;
  credential?: string;
}

/** 与 `view.AvConfigView` 同形。 */
export interface AvConfigResponse {
  av: boolean;
  voice_msg: boolean;
  voice_call: boolean;
  video_call: boolean;
  relay: boolean;
  cross_node: boolean;
  ring_timeout_ms: number;
  ice_ttl: number;
  ice_servers: IceServerView[];
}

/** 配置缓存的硬上限：`min(ice_ttl, 1800s)`（PRD P0-10 ①）。 */
const AV_CONFIG_MAX_TTL_MS = 1800 * 1000;
/** 拿不到 `ice_ttl` 时的保守值：TURN 凭证默认 1 小时，取一半留余量。 */
const AV_CONFIG_FALLBACK_TTL_MS = 10 * 60 * 1000;

interface CachedConfig {
  at: number;
  ttl: number;
  value: AvConfigResponse;
}

let configCache: CachedConfig | null = null;
let configInflight: Promise<AvConfigResponse> | null = null;

function configTtlMs(cfg: AvConfigResponse): number {
  const sec = typeof cfg.ice_ttl === 'number' && cfg.ice_ttl > 0 ? cfg.ice_ttl : 0;
  if (sec <= 0) return AV_CONFIG_FALLBACK_TTL_MS;
  return Math.min(sec * 1000, AV_CONFIG_MAX_TTL_MS);
}

/**
 * 取开关与短期 TURN 凭证（会话内缓存）。
 *
 * 并发调用合并成一次请求：挂载时能力模型与通话入口可能同时要它，
 * 不合并就会在冷启动时打两次，而凭证是**会过期的一次性数据**，两次拿到的不一样
 * 会让 ICE 建链时用上一份已经轮换掉的凭证。
 */
export async function getAvConfig(force: boolean = false): Promise<AvConfigResponse> {
  const now = Date.now();
  if (!force && configCache && now - configCache.at < configCache.ttl) {
    return configCache.value;
  }
  if (!force && configInflight) return configInflight;

  const p = api<AvConfigResponse>('/api/v1/av/config')
    .then((cfg) => {
      const ttl = configTtlMs(cfg);
      configCache = { at: Date.now(), ttl, value: cfg };
      return cfg;
    })
    .finally(() => {
      if (configInflight === p) configInflight = null;
    });
  configInflight = p;
  return p;
}

/** 清缓存（登出 / 换账号 / 需要重取凭证时用）。 */
export function resetAvConfigCache(): void {
  configCache = null;
  configInflight = null;
}

// ── POST /api/v1/calls（发起）──────────────────────────────

export interface InviteCallRequest {
  peer_id: number;
  media_type: 'audio' | 'video';
  /** 幂等键：**必须**用 `newId()` 生成（同一通电话重试要复用它，不能每次新生成）。 */
  client_call_id: string;
}

export interface CallPeerView {
  id: number;
  username: string;
  nickname: string;
  avatar_object?: string | null;
}

export interface InviteCallResponse {
  call_id: string;
  state: string;
  media_type: string;
  peer: CallPeerView;
  ring_timeout_ms: number;
}

/**
 * 发起通话。**必须在麦克风到手之后调用**（ARCH §2.9 步 3a）：
 * 麦克风失败时根本不发 invite，对方一秒都不响 —— 这是结构性的「幽灵呼叫 = 0」，
 * 不是「发了再 cancel」的补偿逻辑。
 */
export async function inviteCall(
  peerId: number,
  mediaType: 'audio' | 'video',
  clientCallId: string = newId(),
): Promise<InviteCallResponse> {
  return api<InviteCallResponse>('/api/v1/calls', {
    method: 'POST',
    body: JSON.stringify({ peer_id: peerId, media_type: mediaType, client_call_id: clientCallId }),
  });
}

// ── POST /api/v1/calls/{id}/signal（上行）────────────────────

/** 八个上行动作（`offer` 与 `ice_failed` 也是上行，别漏）。 */
export type SignalAction =
  | 'accept'
  | 'reject'
  | 'cancel'
  | 'answer'
  | 'offer'
  | 'ice'
  | 'ice_failed'
  | 'hangup';

/** 与 `ws.CallICECandidate` 同形。**元素只有一个类型**，不许出现第二套字段名。 */
export interface CallICECandidate {
  candidate: string;
  sdp_mid: string;
  sdp_mline_index: number;
}

export interface SignalRequest {
  action: SignalAction;
  /** **上行** seq：按 `(call_id, device)` 各自递增，只用于 REST 重试幂等。 */
  seq: number;
  sdp?: string;
  /** **永远是数组**，单条也写 `[c]`。服务端不拆不并、不去重、不排序。 */
  candidates?: CallICECandidate[];
  device_key?: string;
  reason?: string;
  active_ms?: number;
  /**
   * 中继事实（Q8「成本可见性」）。
   *
   * 🔴 这三个字段**不报就是恒 0**，而恒 0 在管理侧的聚合里与「真的没走中继」
   * 完全同形 —— 界面显示 0 而不是「无数据」，整块成本可见性会静默失效。
   * 所以 `hangup` 一定要带上（值来自 `webrtc.ts` 的 `getStats()`）。
   */
  relay_used?: boolean;
  relay_bytes_in?: number;
  relay_bytes_out?: number;
  media_state?: { muted: boolean; cam_off: boolean };
}

/** 上行结果：服务端返回最新的会话快照（可能已终结）。 */
export interface SignalResponse {
  call_id: string;
  state: string;
  result?: string;
  reason?: string;
}

export async function sendSignal(callId: string, body: SignalRequest): Promise<SignalResponse> {
  return api<SignalResponse>(`/api/v1/calls/${encodeURIComponent(callId)}/signal`, {
    method: 'POST',
    body: JSON.stringify(body),
  });
}

// ── GET /api/v1/calls/sessions ─────────────────────────────

/** 与 `view.CallSessionView` 同形（会话页提示条 / 通话记录）。 */
export interface CallSessionView {
  call_id: string;
  media_type: string;
  result: string;
  reason: string;
  mine: string;
  started_at: string;
  ended_at: string;
  duration_ms: number;
  peer_id: number;
}

export async function listCallSessions(
  peerId: number,
  limit: number = 50,
  before?: string,
): Promise<{ sessions: CallSessionView[] }> {
  const q = [`peer_id=${encodeURIComponent(String(peerId))}`, `limit=${encodeURIComponent(String(limit))}`];
  if (before) q.push(`before=${encodeURIComponent(before)}`);
  return api<{ sessions: CallSessionView[] }>(`/api/v1/calls/sessions?${q.join('&')}`);
}

// ── 下行帧（WS）─────────────────────────────────────────────

/**
 * 只有 7 种帧**真的会被发出来**（ARCH §5.2「生产者」表）。
 *
 * 🔴 `call.busy` / `call.reject` / `call.cancel` / `call.hangup` 有常量声明但
 * **全仓库没有生产者**：拒接 / 取消 / 挂断 / 忙 一律表现为
 * `call.state{state:'ended', result:...}`。所以刻意**不**把它们放进这个联合类型
 * —— 放进来了就一定有人写 handler，而那个 handler 永远不会被调用，
 * 真正决定终态的 `call.state` 反倒被当成"其中一条路径"。
 */
export type CallFrameType =
  | 'call.invite'
  | 'call.ringing'
  | 'call.accept'
  | 'call.offer'
  | 'call.answer'
  | 'call.ice'
  | 'call.state';

export interface CallInviteData {
  call_id: string;
  seq: number;
  media_type: 'audio' | 'video';
  from: CallPeerView;
  started_at: string;
  ring_timeout_ms: number;
}

export interface CallControlData {
  call_id: string;
  seq: number;
}

export interface CallSDPData {
  call_id: string;
  seq: number;
  sdp: string;
}

export interface CallICEData {
  call_id: string;
  seq: number;
  /** 服务端 nil 切片会序列化成 `null` → 读的时候必须写 `?? []`。 */
  candidates: CallICECandidate[] | null;
}

/**
 * `call.state` —— **唯一**的终态权威，也是唯一的「状态纠偏」入口。
 *
 * 🔴 `result` / `reason` / `ended_at` 带 `omitempty`：`state` 为 `ringing` /
 * `connected` 时这三个键**根本不存在**。判空只能写 `if (!data.result)`，
 * 写 `data.result === ''` 永远为假（`undefined !== ''`）。
 *
 * 🔴 `state` 是闭集三值 `ringing | connected | ended`。`canceled` 是 **result**
 * 的词，不是 state 的词（双设备竞态的正确答案是
 * `state:'ended', result:'canceled', reason:'answered_elsewhere'`）。
 */
export interface CallStateData {
  call_id: string;
  seq: number;
  state: 'ringing' | 'connected' | 'ended';
  result?: string;
  reason?: string;
  duration_ms?: number;
  started_at?: string;
  ended_at?: string;
}

/** 把 WS 外层帧的 `type` 收窄成我们认的那 7 个（其余一律 null）。 */
export function callFrameTypeOf(type: string): CallFrameType | null {
  switch (type) {
    case 'call.invite':
    case 'call.ringing':
    case 'call.accept':
    case 'call.offer':
    case 'call.answer':
    case 'call.ice':
    case 'call.state':
      return type;
    default:
      return null;
  }
}

// ── 上行 seq：按 (call_id, device) 单点递增 ─────────────────

/**
 * 上行 seq 的水位表。
 *
 * 🔴 两个计数器**独立**：上行 seq 绝不许写进 `lastDownSeq`（那是下行号的表），
 * 混用会让客户端把自己发过的号当成「已见过的下行号」，直接静默丢帧。
 */
const upSeq = new Map<string, number>();

export function nextUpSeq(callId: string): number {
  const cur = upSeq.get(callId) || 0;
  const next = cur + 1;
  upSeq.set(callId, next);
  return next;
}

/** 通话终结时清掉，避免长跑进程里积累一整天的 call_id。 */
export function resetUpSeq(callId: string): void {
  upSeq.delete(callId);
}
