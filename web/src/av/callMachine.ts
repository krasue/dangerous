/**
 * 客户端通话状态机（PRD §7）。**纯 reducer**，没有 React、没有网络、没有计时器 ——
 * 所有副作用（发 REST、起定时器、申请媒体）都在 `CallProvider.tsx` 里，
 * 这里只回答「收到这个事件之后状态变成什么」。
 *
 * 🔴 两条结构性的红线（不是注释里的约定，是代码形状决定的）：
 *   1. **除 `call.state` 外，没有任何帧能驱动终态收敛。**
 *      `CallAction` 里根本没有 `frame/reject` / `frame/cancel` / `frame/hangup` /
 *      `frame/busy` 这四个成员 —— 它们**没有生产者**（ARCH §5.2 生产者表），
 *      拒接 / 取消 / 挂断 / 忙一律表现为
 *      `call.state{state:'ended', result:...}`。把它们的 case 全删掉，
 *      每一条路径都必须照样收敛到终态。
 *   2. **每个非终态状态都有定时器**（见 `timersFor`）。任何状态都不许"停住不动"。
 *
 * 还有一条容易被写成 bug 的：服务端 `call.state` 的 `result` / `reason` /
 * `ended_at` 带 `omitempty`，非终态帧里**整个键不存在**。所以判空只能写
 * `data.result ?? ''`，写 `=== ''` 永远为假（`undefined !== ''`）。
 */
import type {
  CallControlData,
  CallICEData,
  CallInviteData,
  CallSDPData,
  CallStateData,
} from './signal';

/** 10 个客户端态（PRD §7.1）。`preparing` 是唯一不由信令驱动的。 */
export type ClientPhase =
  | 'idle'
  | 'preparing'
  | 'calling'
  | 'ringing'
  | 'connected'
  | 'active'
  | 'ended'
  | 'missed'
  | 'rejected'
  | 'failed';

export type CallRole = 'caller' | 'callee';
export type MediaType = 'audio' | 'video';

/** 终态：`ended` / `missed` / `rejected` / `failed`。终态不驻留（T21，≤3s 后回 idle）。 */
export function isTerminal(phase: ClientPhase): boolean {
  return phase === 'ended' || phase === 'missed' || phase === 'rejected' || phase === 'failed';
}

export interface CallSnapshot {
  phase: ClientPhase;
  role: CallRole | null;
  callId: string | null;
  mediaType: MediaType | null;
  peerId: number | null;
  peerName: string;
  /** 服务端的 `result`（`ended` / `missed` / `rejected` / `failed` / `busy` / `canceled`）。 */
  result: string;
  /** 服务端的 `reason`（`no_answer` / `caller_cancel` / `ice_failed` / …）。 */
  reason: string;
  startedAt: string;
  endedAt: string;
  durationMs: number;
  /** T2b：摄像头失败只是本端标记，**不产生任何状态迁移**。 */
  cameraUnavailable: boolean;
  muted: boolean;
  camOff: boolean;
  /** 收到过 `call.ringing`（仅文案变化，不是独立状态）。 */
  ringAck: boolean;
  /** 接通时刻（本地 ms），用于计时。 */
  connectedAt: number | null;
  /** 下行 seq 水位：**只**与下行 seq 比。 */
  lastDownSeq: number;
  /** 本地补充文案（「已取消」「未获得麦克风权限，已取消」等）。 */
  note: string;
}

export const IDLE: CallSnapshot = {
  phase: 'idle',
  role: null,
  callId: null,
  mediaType: null,
  peerId: null,
  peerName: '',
  result: '',
  reason: '',
  startedAt: '',
  endedAt: '',
  durationMs: 0,
  cameraUnavailable: false,
  muted: false,
  camOff: false,
  ringAck: false,
  connectedAt: null,
  lastDownSeq: 0,
  note: '',
};

export type CallAction =
  // ── 本地动作 / 定时器 ──
  | { type: 'local/prepare'; role: CallRole; callId: string | null; mediaType: MediaType; peerId: number; peerName: string }
  | { type: 'local/prepared'; callId: string }
  | { type: 'local/prepare-failed'; reason: string; note: string }
  | { type: 'local/prepare-timeout' }
  | { type: 'local/cancel' }
  | { type: 'local/accept' }
  | { type: 'local/reject'; busy: boolean }
  | { type: 'local/hangup' }
  | { type: 'local/camera-unavailable' }
  | { type: 'local/media-connected' }
  | { type: 'local/toggle-mute'; muted: boolean }
  | { type: 'local/toggle-cam'; off: boolean }
  | { type: 'timer/ice-timeout' }
  | { type: 'local/close-after-terminal' }
  | { type: 'clear' }
  // ── 下行帧（只有 7 种，且只有 call.state 能收敛终态）──
  | { type: 'frame/invite'; data: CallInviteData }
  | { type: 'frame/ringing'; data: CallControlData }
  | { type: 'frame/accept'; data: CallControlData }
  /**
   * SDP 帧。`kind` 是**适配层从帧名带下来的**，不在服务端载荷里。
   *
   * 🔴 为什么方向要单独一个字段，而不是让下游从 `role` 推断：`role` 只在
   * 「1v1、无重协商」时唯一确定方向；双设备接听与重协商都会让它失效，
   * 而猜错的代价是 SDP 方向反了（接不通 / 串音）。**用别处的状态推断一件
   * 本来就知道的事** —— 这和「依赖 home_node 做路由，异地登录必然失效」
   * 是同一个家族。
   */
  | { type: 'frame/sdp'; kind: 'offer' | 'answer'; data: CallSDPData }
  | { type: 'frame/ice'; data: CallICEData }
  | { type: 'frame/state'; data: CallStateData };

/**
 * 下行 seq 去重：**只有一条规则**，不按帧类型开特例。
 *
 * 前提是服务端「一个 call_id 只有一个发号器」（ARCH §5.2 硬条件一）。
 * 一旦有人给某个帧单独发号，这条统一规则会立刻失效 —— 所以它必须只有一条。
 *
 * 🔴 上行 seq **不许**进这里：两个计数器独立递增，混用会让客户端把自己发过的号
 * 当成「已见过的下行号」，直接静默丢帧。本 reducer 根本没有上行 seq 字段，
 * 上行水位在 `signal.ts` 的 `nextUpSeq` 里单独记。
 */
export function shouldApplyDownSeq(lastDownSeq: number, seq: number): boolean {
  if (typeof seq !== 'number' || !isFinite(seq)) return false;
  return seq > lastDownSeq;
}

/** 服务端 `state` 三值闭集（`canceled` 是 result 的词，不是 state 的词）。 */
function isServerState(s: string): s is 'ringing' | 'connected' | 'ended' {
  return s === 'ringing' || s === 'connected' || s === 'ended';
}

/**
 * `result` → 本地终态。
 *
 * 表来自 PRD §7.2：T5 rejected / T7,T12,T13 missed / T8 failed(busy) /
 * T15 failed(ice_failed) / T16 ended / T17 failed(network) / T18 ended(peer_offline) /
 * T20 ended(background)。
 *
 * 为什么 `reason` 也是入参（而不仅是文案用）：**判定和文案读的必须是同一份
 * 输入**。原来这里只收 `result`，于是 `answered_elsewhere` 在判定这一步就被
 * 丢了 —— 文案表里那条「已在其他设备接听」写得再好也走不到，因为 phase 早就
 * 被判成 `missed` 了。一个事实两个读取点、其中一个读了另一个没读，两处就会
 * 对同一件事得出不同结论。
 */
function terminalFor(s: CallSnapshot, result: string, reason: string): ClientPhase {
  if (result === 'rejected') return 'rejected';
  if (result === 'missed') return 'missed';
  if (result === 'busy') return 'failed';
  if (result === 'failed') return 'failed';
  if (result === 'canceled') {
    // 🔴 双设备竞态必须先拦：这不是「取消」，是「你在别处接了」。
    // 被叫侧（role=callee, phase=ringing）原本会落到下面那个 'missed'，于是
    // 界面上显示「对方已取消」—— 两个错叠在一起：一是把「已接听」说成「未接」，
    // 二是替主叫说了一句他没说过的话（他没取消，是我在另一台设备接了）。
    //
    // 为什么这条判据是 reason 而不是别的：服务端 Accept 的 losers 帧推给其余
    // 被叫设备时，用的正是 `Result: canceled, Reason: answered_elsewhere`
    // （service.go 的 Accept 分支）；这是全系统唯一产生这个 (result, reason)
    // 组合的地方。
    if (reason === 'answered_elsewhere') return 'ended';
    // T6 / T13：主叫取消对被叫来说是「未接」，对主叫自己是「已结束」。
    return s.role === 'callee' && s.phase === 'ringing' ? 'missed' : 'ended';
  }
  // result 缺失（老服务端 / 异常帧）：保守落到 ended —— 终态帧就是终态，
  // 绝不能因为少一个字段就把它当成"不是终态"。
  return 'ended';
}

function toTerminal(s: CallSnapshot, phase: ClientPhase, result: string, reason: string): CallSnapshot {
  return {
    ...s,
    phase,
    result,
    // 🔴 `result='busy'` 时服务端**不带** reason（它是 result 的一部分），
    // 而文案表按 reason 分派 —— 这里把 result 折叠进 reason，
    // 否则界面上「对方正在通话中」会退化成「通话失败」。
    reason: reason || (result === 'busy' ? 'busy' : ''),
    // `note` **不清空**：本地路径（取消 / 30s 超时 / 麦克风不可用）在调本函数之前
    // 就把该说的那句话放进去了，清空会让「未获得麦克风权限，已取消」变成空白。
    note: s.note,
  };
}

/**
 * 每个非终态状态**必须**有的定时器（PRD §7.2 的一句话记法）。
 *
 * 返回 null = 这个状态不该有定时器（终态 / idle）。
 * `preparing` 的 30s 与 `calling` 的 45s 是**两个**计时器，不可合并、不可互相推导：
 * 合并会出现「权限没给却提示无人接听」这种错误归因。
 */
export function timersFor(phase: ClientPhase): { preparingMs?: number; iceMs?: number; mediaWatchdogMs?: number } | null {
  switch (phase) {
    case 'preparing':
      return { preparingMs: 30_000 };
    case 'calling':
      // 45s 归服务端（它到点会推 call.state{missed}）；客户端只兜「ICE 根本没起来」。
      return {};
    case 'ringing':
      // 45s 同样归服务端；客户端不自己判未接（否则两边各发一次终态）。
      return {};
    case 'connected':
      return { iceMs: 15_000 };
    case 'active':
      return { mediaWatchdogMs: 15_000 };
    default:
      return null;
  }
}

export function reduce(state: CallSnapshot, action: CallAction): CallSnapshot {
  // 终态锁定：终态不驻留，但也不许被迟到的帧改回去（WS 重连会重放旧帧）。
  // 唯一合法的出口是 `local/close-after-terminal` 与 `clear`。
  if (isTerminal(state.phase)) {
    if (action.type === 'clear' || action.type === 'local/close-after-terminal') return { ...IDLE };
    return state;
  }

  switch (action.type) {
    // ── T0a：点按钮 → preparing（界面立刻可见）──
    case 'local/prepare':
      if (state.phase !== 'idle') return state;
      return {
        ...IDLE,
        phase: 'preparing',
        role: action.role,
        callId: action.callId,
        mediaType: action.mediaType,
        peerId: action.peerId,
        peerName: action.peerName,
      };

    // ── T0b：麦克风到手 → calling（invite 此刻才发）──
    case 'local/prepared':
      if (state.phase !== 'preparing') return state;
      return { ...state, phase: 'calling', callId: action.callId };

    // ── T0c：麦克风不可用 / 用户取消 / 本地 30s ──
    // 三种原因三句文案，**不得共用**：说「已取消」时不能提权限（用户自己按的）。
    case 'local/prepare-failed':
      if (state.phase !== 'preparing') return state;
      return toTerminal({ ...state, note: action.note }, 'failed', 'failed', action.reason);

    case 'local/prepare-timeout':
      if (state.phase !== 'preparing') return state;
      // 30s 到点时**一个信令都还没发**，所以这句文案不可能被误解成"无人接听"。
      return toTerminal({ ...state, note: '未获得麦克风权限，已取消' }, 'ended', 'canceled', 'local_timeout');

    // ── T6：主叫在振铃期放弃 ──
    case 'local/cancel':
      if (state.phase !== 'calling' && state.phase !== 'preparing') return state;
      return toTerminal({ ...state, note: '已取消' }, 'ended', 'canceled', 'caller_cancel');

    // ── T10：被叫点接听 ──
    case 'local/accept':
      if (state.phase !== 'ringing') return state;
      return { ...state, phase: 'connected' };

    // ── T11 / T14：被叫拒接 / 本设备忙 ──
    case 'local/reject':
      if (state.phase !== 'ringing') return state;
      return action.busy
        ? toTerminal(state, 'failed', 'busy', 'busy')
        : toTerminal(state, 'rejected', 'rejected', '');

    // ── T16：任一方挂断 ──
    case 'local/hangup':
      if (state.phase !== 'connected' && state.phase !== 'active') return state;
      return toTerminal(state, 'ended', 'ended', 'ended');

    // ── T2b：摄像头失败**不产生状态迁移**（逐字段相等，只有标记变化）──
    case 'local/camera-unavailable':
      return { ...state, cameraUnavailable: true };

    // ── T4：ICE 成功 → active（计时开始）──
    case 'local/media-connected':
      if (state.phase === 'connected') return { ...state, phase: 'active' };
      if (state.phase === 'calling') return { ...state, phase: 'connected' };
      return state;

    case 'local/toggle-mute':
      return { ...state, muted: action.muted };

    case 'local/toggle-cam':
      return { ...state, camOff: action.off };

    // ── T15：15s 内 ICE 没完成 ──
    case 'timer/ice-timeout':
      if (state.phase !== 'connected') return state;
      return toTerminal(state, 'failed', 'failed', 'ice_failed');

    // ── 帧处理 ──

    // 被叫收到 invite。seq 去重同样适用（同号重推是幂等的）。
    case 'frame/invite': {
      const d = action.data;
      if (!shouldApplyDownSeq(state.lastDownSeq, d.seq)) return state;
      // 已在本通里（重复投递）→ 只更新水位，不动状态。
      if (state.phase === 'ringing' && state.callId === d.call_id) {
        return { ...state, lastDownSeq: d.seq };
      }
      // 正在别的通话里 → T14：**不弹来电界面**，由 CallProvider 自动回 reject{busy}。
      // 这里只记录水位，状态不动（弹界面会让用户以为可以接）。
      if (state.phase !== 'idle') return { ...state, lastDownSeq: d.seq };
      return {
        ...IDLE,
        phase: 'ringing',
        role: 'callee',
        callId: d.call_id,
        mediaType: d.media_type,
        peerId: d.from ? d.from.id : null,
        peerName: d.from ? d.from.nickname || d.from.username : '',
        startedAt: d.started_at || '',
        lastDownSeq: d.seq,
      };
    }

    // 主叫收到 ringing：**仅文案变化**，不为独立状态（T2）。
    case 'frame/ringing': {
      const d = action.data;
      if (!shouldApplyDownSeq(state.lastDownSeq, d.seq)) return state;
      return { ...state, lastDownSeq: d.seq, ringAck: true };
    }

    // T3：主叫收到 accept → connected。
    case 'frame/accept': {
      const d = action.data;
      if (!shouldApplyDownSeq(state.lastDownSeq, d.seq)) return state;
      if (state.phase !== 'calling') return { ...state, lastDownSeq: d.seq };
      return { ...state, phase: 'connected', lastDownSeq: d.seq };
    }

    // SDP / ICE 不改状态机（由 webrtc.ts 吃）：只推进水位。
    // 🔴 `action.kind`（offer / answer）在这里**故意不用** —— 它是给 webrtc.ts
    // 的（决定这份 SDP 是用来 setRemote 还是要回一份 answer），不是状态机的事。
    case 'frame/sdp': {
      const d = action.data;
      if (!shouldApplyDownSeq(state.lastDownSeq, d.seq)) return state;
      return { ...state, lastDownSeq: d.seq };
    }

    case 'frame/ice': {
      const d = action.data;
      if (!shouldApplyDownSeq(state.lastDownSeq, d.seq)) return state;
      return { ...state, lastDownSeq: d.seq };
    }

    // 🔴 唯一能收敛终态的帧。
    case 'frame/state': {
      const d = action.data;
      if (!shouldApplyDownSeq(state.lastDownSeq, d.seq)) return state;
      if (!isServerState(d.state)) return { ...state, lastDownSeq: d.seq };

      // `result` / `reason` / `ended_at` 可能**键都不存在**（omitempty）→ 用 ?? ''
      const result = d.result ?? '';
      const reason = d.reason ?? '';
      const endedAt = d.ended_at ?? '';

      if (d.state === 'ended') {
        const phase = terminalFor(state, result, reason);
        const durationMs = typeof d.duration_ms === 'number' && isFinite(d.duration_ms) ? d.duration_ms : 0;
        return toTerminal(
          { ...state, startedAt: d.started_at ?? state.startedAt, endedAt, durationMs },
          phase,
          result,
          reason,
        );
      }

      if (d.state === 'connected') {
        if (state.phase === 'ringing' || state.phase === 'calling' || state.phase === 'connected') {
          return { ...state, phase: 'connected', lastDownSeq: d.seq, startedAt: d.started_at ?? state.startedAt };
        }
        return { ...state, lastDownSeq: d.seq };
      }

      // d.state === 'ringing'：状态纠偏，什么都不改（只推水位）。
      return { ...state, lastDownSeq: d.seq };
    }

    case 'clear':
      return { ...IDLE };

    default:
      return state;
  }
}

/** 终态要展示多久再回 idle（T21，≤3s）。 */
export const TERMINAL_DWELL_MS = 3000;

/** 终态文案（业务层不得自己拼）。 */
export function terminalText(s: CallSnapshot): string {
  switch (s.phase) {
    case 'rejected':
      return '对方已拒绝';
    case 'missed':
      return s.role === 'callee' ? '对方已取消' : '无人接听';
    case 'failed':
      if (s.reason === 'busy') return '对方正在通话中';
      if (s.reason === 'ice_failed') return '连接失败';
      if (s.reason === 'network') return '网络无法建立连接';
      return s.note || '通话失败';
    case 'ended':
      if (s.reason === 'peer_offline') return '对方已断开';
      if (s.reason === 'background') return '通话已中断（浏览器在后台会暂停通话）';
      if (s.reason === 'answered_elsewhere') return '已在其它设备接听';
      if (s.reason === 'ice_failed') return '连接失败';
      return s.note || '通话已结束';
    default:
      return '';
  }
}
