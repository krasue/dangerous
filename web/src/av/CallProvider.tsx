/**
 * CallProvider：把 `realtime` 分出来的 `call.*` 帧喂给客户端通话状态机，
 * 执行状态机「翻译」出来的副作用（`callEffects.ts`），并把当前快照**与媒体**
 * 暴露给界面。
 *
 * 🔴 依赖方向（别反过来）：`av/CallProvider → realtime`，**`realtime` 不许
 * import `av/*`**。反过来的话 `av/CallProvider → realtime → av/signal` 就成环，
 * 而这个环会在「realtime 只是想复用一下 CallFrameType」这种小事上被建立，
 * 然后很难拆掉。
 *
 * 🔴 为什么帧要从 `realtime` 的订阅里来，而不是自己连一条 WS：`connectWs` 只
 * 接受一个 `onFrame`，WS ticket 是 30s TTL + 单次消费 —— 第二条连接既拿不到
 * ticket，又会让两处各自维护一套 seq 水位。
 *
 * ── 这一笔的范围（分笔第 4 笔）：把媒体接上 ────────────────────
 *
 * 上一笔接通之后**没有声音**：`media.ts`（采集）与 `webrtc.ts`（对端连接）
 * 写好了但一行都没被调用过。这一笔把它们接进来，于是：
 *   · 主叫：点按钮 → 拿麦克风（视频再拿摄像头）→ **成功之后才** invite →
 *     PeerSession → offer → `local/prepared`；
 *   · 被叫：接听 → 拿麦克风 → PeerSession → 吃 offer → 回 answer；
 *   · SDP / ICE 走**旁路**进 PeerSession（不改状态机，见下面的帧订阅）；
 *   · 挂断带中继事实（不报就是恒 0，Q8 成本可见性会静默失效）。
 *
 * 🔴 为什么手写 `useState` + `stateRef`，而不是 `useReducer`：
 * 副作用执行要读「刚落地的那份快照」，而 `useReducer` 的 `state` 在 setState 之后
 * 要等下一次渲染才更新 —— 在事件处理里读到的是旧值。`{...}` 一份进 ref 是唯一的
 * 同步读法。代价是状态更新不再由 React 串行化，所以 `apply()` 里必须自己做
 * 「空操作短路」（`next === before` 就什么都不做），否则一次无效 dispatch 会
 * 触发一次多余的重渲染 + 一轮多余的副作用。
 *
 * 🔴 媒体与 PeerSession 一律**只经 ref 访问**，不进 state：
 * 它们的生命周期跟着「这通电话」，而不是跟着渲染。进 state 会让每次
 * `setState` 都重建一份引用，`useEffect` 依赖写不对就重复建连。
 * 进 state 的只有**界面要看的那几个视图**（remote stream / 本地预览 / 提示文案）。
 */
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { useRealtime } from '../realtime';
import { IDLE, isTerminal, reduce } from './callMachine';
import type { CallAction, CallSnapshot, MediaType } from './callMachine';
import { actionForFrame } from './frameToAction';
import { ICE_TIMEOUT_MS, calleePlan, effectsFor, inviteFor } from './callEffects';
import type { CallEffect, TimerReason } from './callEffects';
import { getAvConfig, inviteCall, nextUpSeq, resetUpSeq, sendSignal } from './signal';
import type { CallICECandidate, IceServerView, SignalRequest } from './signal';
import { MediaError, acquireCamera, acquireMic, newMediaSession, releaseMedia } from './media';
import type { MediaSession } from './media';
import { PeerSession } from './webrtc';
import type { PeerHandlers, RelayFacts } from './webrtc';

export interface CallContextValue {
  /** 当前通话快照。UI 只读它，不自己拼状态。 */
  state: CallSnapshot;
  /**
   * 给 UI 用的动作入口（如按钮 → `local/prepare` / `local/accept`）。
   *
   * 名字保留 `dispatch` 是为了不动 `CallOverlay.tsx` 与调用方的既有契约，
   * 但它已经不是 `useReducer` 的 dispatch 了 —— 它同时负责跑副作用。
   */
  dispatch: (action: CallAction) => void;
  /** 远端媒体流（音频 + **可能的**视频）。`null` = 还没到。 */
  remoteStream: MediaStream | null;
  /** 远端**真的有**视频轨。渲染以轨道为准，不用 `mediaType` 预判。 */
  remoteHasVideo: boolean;
  /** 本地摄像头流（视频通话的小窗）。音频通话 / 摄像头失败时为 `null`。 */
  localStream: MediaStream | null;
  /**
   * 媒体看门狗的提示（空串 = 无）。
   *
   * 🔴 它**只**是提示：看门狗到点不迁移状态、不挂断（见 `runWatchdog`）。
   */
  mediaWarning: string;
}

const CallContext = createContext<CallContextValue | null>(null);

export function useCall(): CallContextValue {
  const ctx = useContext(CallContext);
  if (!ctx) throw new Error('useCall 必须在 CallProvider 内使用');
  return ctx;
}

/** 中继事实的空值。`stats()` 失败 / 还没建连时用它，形状必须是完整的。 */
const EMPTY_FACTS: RelayFacts = { used: false, bytesIn: 0, bytesOut: 0 };

/**
 * 被叫侧「早到的 ICE 候选」缓冲上限。
 *
 * 一次 gather 出 10–20 条，正常不会接近这个数；设上限只是为了防止
 * 「对端疯了 / 帧重放」把内存顶起来。超出的丢弃是安全的：ICE 对少几条候选
 * 是能容忍的（`webrtc.ts::addRemoteCandidates` 的注释同理），只要不是全丢。
 */
const MAX_PENDING_ICE = 300;

export function CallProvider({ children }: { children: ReactNode }) {
  const { subscribeFrames } = useRealtime();

  const stateRef = useRef<CallSnapshot>(IDLE);
  const [state, setState] = useState<CallSnapshot>(IDLE);
  /** 唯一的定时器句柄（PRD §7.2：任何时刻最多一个）。 */
  const timerRef = useRef<number | null>(null);
  /** 卸载后不许再 setState；但副作用照常收尾（见卸载清理的那段注释）。 */
  const mountedRef = useRef(true);
  /**
   * 真实执行体。每次渲染重新赋值，所以它永远持有最新闭包；
   * `runEffects` 里需要「副作用反向产生下一个 action」时一律走这个 ref，
   * 直接调 `apply` 会被首次渲染的闭包钉死。
   */
  const applyRef = useRef<(action: CallAction) => void>(() => {});

  // ── 媒体 / 对端连接（全部只经 ref）─────────────────────────

  /** 本通电话的媒体。**唯一**持有者，释放一律走 `media.ts::releaseMedia()`。 */
  const mediaRef = useRef<MediaSession | null>(null);
  /** 对端连接。同一时刻最多一个（`webrtc.ts` 的三条结构性保证之一）。 */
  const peerRef = useRef<PeerSession | null>(null);
  /**
   * 被叫：**早到的 offer**。
   *
   * offer 可以比「用户点接听」更早到（主叫建连很快、或用户手慢），那时既没有
   * PeerSession 也不该 answer。丢掉它 = 这一通电话永远接不通，而且只在
   * 「offer 先到」的那种时序下复现。
   */
  const pendingOfferRef = useRef<string | null>(null);
  /**
   * 被叫：**早到的 ICE 候选**（与 offer 同一类问题，说明里没提但必须处理）。
   *
   * 主叫发完 offer 就立刻开始 gather，候选会在被叫还**振铃**的时候就到几十条。
   * 那个时刻 `peerRef` 还是 null，直接丢掉它们等于让对端只剩最后几个候选 ——
   * 现象正是「接通了但没有声音」，而且网越好越不容易复现（同网段 host 候选就够）。
   */
  const pendingIceRef = useRef<CallICECandidate[]>([]);
  /** answer 只做一次：重复的 offer（重放 / 重连）不许触发第二次 createAnswer。 */
  const answerStartedRef = useRef(false);
  /**
   * 中继事实的**唯一取用点**：同一通电话只问 PC 一次。
   *
   * 两个消费者必须拿到同一份：`hangup` 信号要用它、关 PC 要等它。
   * 存 Promise 而不是值，是因为 `getStats()` 是异步的，而这两件事都在
   * 同一个同步批次里发起。
   */
  const factsRef = useRef<{ peer: PeerSession; promise: Promise<RelayFacts> } | null>(null);
  /** 接通时刻（本地 ms）。`hangup` 的 `active_ms` 用它（状态机不读时间）。 */
  const activeSinceRef = useRef<number | null>(null);
  /**
   * `acquireMedia` 是否在飞。
   *
   * 首次通话时 `getUserMedia` 会弹权限框，用户可能十几秒才点「允许」——
   * 这段时间里「ICE 15s 没通」的判断毫无意义（我们连候选都还没开始 gather）。
   * 所以 `ice_timeout` 到点先看这个标记，在飞就把表往后推（见 `armTimer`）。
   */
  const mediaInFlightRef = useRef(false);

  // ── 界面要看的媒体视图 ────────────────────────────────────

  const [remote, setRemote] = useState<{ stream: MediaStream | null; hasVideo: boolean }>({
    stream: null,
    hasVideo: false,
  });
  const [localStream, setLocalStream] = useState<MediaStream | null>(null);
  const [mediaWarning, setMediaWarning] = useState('');

  /** 对外入口的稳定引用：Provider 重渲染不该让所有按钮的 onClick 换身份。 */
  const dispatch = useCallback((action: CallAction) => {
    applyRef.current(action);
  }, []);

  /**
   * 把远端流推给界面。
   *
   * 🔴 每次都换一个**新对象**，不复用同一个 stream 引用：`setState` 对相同引用
   * 会 bail out，而**视频轨可能是后到的**（先音频、后视频，`ontrack` 会
   * 各触发一次）。复用引用就永远不会重渲染，画面永远出不来 —— 而音频是通的，
   * 于是这条 bug 表现为「能听见但看不见」，很容易被归因成摄像头。
   */
  function pushRemote(stream: MediaStream | null): void {
    if (!mountedRef.current) return;
    setRemote({ stream, hasVideo: !!stream && stream.getVideoTracks().length > 0 });
  }

  // ── 定时器 ────────────────────────────────────────────────

  function disarmTimer(): void {
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  }

  function armTimer(ms: number, reason: TimerReason): void {
    // 先清旧的再起新的：两个计时器同时在跑的话，先到点的那个会用一个
    // 已经过时的 reason 去收敛状态（典型现象：刚接听就被「准备超时」掐断）。
    disarmTimer();
    timerRef.current = window.setTimeout(() => {
      timerRef.current = null;
      switch (reason) {
        case 'prepare_timeout':
          // PRD T0c：30s 还没拿到麦克风 → 本地收敛，**一个信令都没发**。
          applyRef.current({ type: 'local/prepare-timeout' });
          return;

        case 'ice_timeout':
          // 🔴 首次授权弹窗可能还开着（`mediaInFlight`）：这时「15s 没通」不是
          //    事实，只是我们还没开始。把表往后推，别把「用户正在决定给不给
          //    麦克风」判成「连接失败」。
          //    推不完也没关系：主叫侧的 `prepare_timeout`（30s）与被叫侧
          //    主叫的 ICE 兜底会各自收敛，服务端还有自己的终态。
          if (mediaInFlightRef.current) {
            armTimer(ICE_TIMEOUT_MS, 'ice_timeout');
            return;
          }
          // T15：15s 内 ICE 没完成 → `failed / ice_failed`（文案「连接失败」）。
          // `ice_failed` 的上行信令由 `callEffects` ⑦ 那一格发出，这里不重复。
          applyRef.current({ type: 'timer/ice-timeout' });
          return;

        case 'media_watchdog':
          // 🔴 只观测、只提示，**不迁移状态**。
          //    把它写成挂断，就会把「对方在安静的房间」判成「通话失败」。
          void runWatchdog();
          return;

        case 'ring_timeout':
          // 有意没有生产者：振铃 45s 归服务端（它到点推 `call.state{missed}`）。
          // 客户端再判一次会让两端各发一次终态。
          return;

        default: {
          const unhandled: never = reason;
          throw new Error(`未处理的定时器语义：${String(unhandled)}`);
        }
      }
    }, ms);
  }

  /**
   * 媒体看门狗：把「接通了却没人听得见」这件事**说出来**。
   *
   * 两路判据，任一成立就提示：
   *   ① 远端**根本没有音频轨**（对端答了 offer 却没挂麦克风）；
   *   ② 中继/候选对上 `bytesReceived === 0`（15s 一个字节都没进来）。
   *
   * 🔴 它的盲区必须写清楚：**对端静音、对端设备坏了、声音被系统路由到别处**
   * 这三种情况它会判成「正常」—— `track.enabled=false` 仍然发静音包，
   * `bytesReceived` 照涨。所以它抓到的是「连接层没数据」，不是「人耳没听见」。
   * 真要判后者只能靠音频能量分析（`AnalyserNode`），那是另一笔的事。
   */
  async function runWatchdog(): Promise<void> {
    const peer = peerRef.current;
    if (!peer) return;

    const stream = peer.remoteStreamOrNull();
    const hasAudioTrack = !!stream && stream.getAudioTracks().length > 0;

    let bytesIn = 0;
    let statsOk = false;
    try {
      const facts = await peer.stats();
      bytesIn = facts.bytesIn;
      statsOk = true;
    } catch {
      statsOk = false;
    }

    if (!hasAudioTrack) {
      if (mountedRef.current) setMediaWarning('对方的声音没有传过来，可以尝试挂断后重新拨打');
      return;
    }
    if (statsOk && bytesIn === 0) {
      if (mountedRef.current) setMediaWarning('网络似乎没有数据往来，可以尝试挂断后重新拨打');
      return;
    }
    if (mountedRef.current) setMediaWarning('');
  }

  // ── 中继事实 ──────────────────────────────────────────────

  /**
   * 取中继事实（同一通电话只问 PC 一次）。
   *
   * 🔴 必须在 `peer.close()` **之前**发起：PC 关掉之后 `getStats()` 会拒绝，
   * 于是 `hangup` 报上去的 `relay_used` 永远 false、字节数永远 0 —— 而「恒 0」
   * 与「真的没走中继」在管理侧聚合里完全同形（Q8 静默失效）。
   * 所以 `teardown()` 里关 PC 的那一步是**等这个 promise** 之后再做的。
   */
  function factsOf(peer: PeerSession | null): Promise<RelayFacts> {
    if (!peer) return Promise.resolve(EMPTY_FACTS);
    const cached = factsRef.current;
    if (cached && cached.peer === peer) return cached.promise;
    // stats() 失败时返回「零」而不是拒绝：挂断这条路径上绝不能因为拿不到统计
    // 就把「我已经挂断了」这件事丢掉。
    const promise = peer.stats().catch(() => EMPTY_FACTS);
    factsRef.current = { peer, promise };
    return promise;
  }

  // ── 收尾（媒体 + 对端连接 + 界面视图）─────────────────────

  /**
   * 收尾。**幂等**：终态路径天然会被触发两次（服务端 `call.state` + 本端动作），
   * 第二次必须是空操作。
   *
   * `graceful` = 这一格是 `local/hangup`（我们要发那条带中继事实的信令）。
   * 只有它会等 `stats()`；其它路径（服务端推来的终态、`clear`、卸载）立刻关 PC ——
   * 卸载时多等一个微任务就是多亮几百毫秒的麦克风灯。
   */
  function teardown(why: string, graceful: boolean): void {
    const peer = peerRef.current;
    const session = mediaRef.current;
    peerRef.current = null;
    mediaRef.current = null;
    pendingOfferRef.current = null;
    pendingIceRef.current = [];
    answerStartedRef.current = false;

    // 媒体先放（隐私优先）：麦克风指示灯不能因为等一个 stats 而多亮一会儿。
    releaseMedia(session, why);
    pushRemote(null);
    if (mountedRef.current) {
      setLocalStream(null);
      setMediaWarning('');
    }

    if (!peer) {
      factsRef.current = null;
      return;
    }
    if (!graceful) {
      peer.close();
      factsRef.current = null;
      return;
    }
    // `factsOf` 里的 `stats()` 在上一格（signal）就已经发起了；这里等同一份。
    void factsOf(peer).then(() => {
      peer.close();
      factsRef.current = null;
    });
  }

  // ── 媒体采集 + 对端连接 ───────────────────────────────────

  /** `MediaError.code` → 人话。文案只用于 `note`，不参与任何判定。 */
  function mediaFailureText(code: string): string {
    switch (code) {
      case 'perm_denied_mic':
        return '未获得麦克风权限，已取消';
      case 'no_mic_device':
        return '找不到麦克风设备，已取消';
      case 'device_busy':
        return '麦克风被其它应用占用，已取消';
      case 'perm_denied_cam':
        return '未获得摄像头权限，已取消';
      case 'no_cam_device':
        return '找不到摄像头设备，已取消';
      default:
        return '无法使用麦克风，已取消';
    }
  }

  function mediaErrorCode(err: unknown): string {
    return err instanceof MediaError ? err.code : 'unknown';
  }

  /**
   * ICE 服务器列表（服务端下发的短期 TURN 凭证）。
   *
   * 拿不到就退化成空表：`PeerSession` 仍然能工作（只剩 host / mDNS 候选），
   * 同网段照样通。比「直接把通话判失败」好 —— 真正的失败会由 15s ICE 兜底
   * 收敛成「连接失败」，那时文案是对的。
   */
  async function loadIceServers(): Promise<IceServerView[]> {
    try {
      const cfg = await getAvConfig();
      return Array.isArray(cfg.ice_servers) ? cfg.ice_servers : [];
    } catch {
      return [];
    }
  }

  /**
   * 建 PeerSession 并挂上本地流。
   *
   * 返回 `null` 的两种情况，调用方都要本地收敛：
   *   1. 拿配置这段时间里这通电话已经结束（用户取消 / 服务端终态）；
   *   2. 浏览器根本建不起 `RTCPeerConnection`（极老的 WebView）。
   */
  async function createPeer(callId: string, session: MediaSession): Promise<PeerSession | null> {
    const iceServers = await loadIceServers();

    const phase = stateRef.current.phase;
    if (phase !== 'calling' && phase !== 'connected') return null;
    if (peerRef.current) return peerRef.current;

    let peer: PeerSession;
    try {
      peer = new PeerSession(iceServers, handlersFor(callId));
    } catch {
      return null;
    }
    peerRef.current = peer;

    // 麦克风与摄像头分别挂：`addTrack` 各留一个 sender，静音/关摄像头只翻
    // `track.enabled`（`webrtc.ts:263`），不重协商、不 removeTrack。
    peer.addLocalStream(session.mic);
    peer.addLocalStream(session.cam);
    // 媒体到手前用户可能已经按过静音 / 关摄像头（按钮在 connected 才出现，
    // 但 StrictMode 重挂载会让状态先于媒体存在）。补一次，别让「界面上静音了、
    // 实际上还在发声音」这种事发生。
    if (stateRef.current.muted) peer.setMicEnabled(false);
    if (stateRef.current.camOff) peer.setCamEnabled(false);

    // 早到的候选（见 `pendingIceRef`）。
    flushPendingIce(peer);
    return peer;
  }

  function flushPendingIce(peer: PeerSession): void {
    const list = pendingIceRef.current;
    pendingIceRef.current = [];
    if (list.length === 0) return;
    // 逐条 try/catch 在 `addRemoteCandidates` 里，这里只管交出去。
    void peer.addRemoteCandidates(list);
  }

  /** `PeerSession` 的四个回调。全部只依赖 ref + `applyRef`，不捕获渲染期变量。 */
  function handlersFor(callId: string): PeerHandlers {
    return {
      // 一批 1–3 条。**永远是数组**，单条也写 `[c]`（服务端不拆不并、不去重）。
      onIceBatch: (batch) => {
        if (!batch || batch.length === 0) return;
        void sendSignal(callId, {
          action: 'ice',
          seq: nextUpSeq(callId),
          candidates: batch,
        }).catch(() => {
          /* 单批候选丢了 ICE 还能靠剩下的候选通；不弹错，不阻断任何本地状态 */
        });
      },
      // ICE 配对成功 → `local/media-connected`（connected → active，计时开始）。
      onConnected: () => {
        applyRef.current({ type: 'local/media-connected' });
      },
      // PC 自己判 failed。用 `timer/ice-timeout` 这一个动作表达「连接没成」：
      // `reduce` 只在 `connected` 里把它判成 failed/ice_failed，在 `active`
      // 里是空操作 —— 通话中掉线交给服务端的终态帧和服务端侧的自愈，
      // 客户端不自己挂一通已经在通话中的电话。
      onIceFailed: () => {
        applyRef.current({ type: 'timer/ice-timeout' });
      },
      onRemoteStream: (stream) => {
        pushRemote(stream);
      },
    };
  }

  /**
   * 建不起对端连接 / 建不起 offer：本地收敛，别让对方响到 45s 超时。
   *
   * 用既有动作而不是新动作：`preparing` / `calling` 走 `local/cancel`（会发
   * cancel 信令），`connected` / `active` 走 `local/hangup`（会发 hangup）。
   * 两者在别的相位都是空操作，所以这里不需要再判一次终态。
   */
  function endLocally(): void {
    const phase = stateRef.current.phase;
    if (phase === 'preparing' || phase === 'calling') {
      applyRef.current({ type: 'local/cancel' });
    } else if (phase === 'connected' || phase === 'active') {
      applyRef.current({ type: 'local/hangup' });
    }
  }

  /** `acquireMedia` 副作用的执行体。按角色分成两条完全不同的链路。 */
  async function runAcquireMedia(mediaType: MediaType): Promise<void> {
    mediaInFlightRef.current = true;
    try {
      if (stateRef.current.role === 'callee') await startCalleeCall(mediaType);
      else await startCallerCall();
    } finally {
      mediaInFlightRef.current = false;
    }
  }

  /**
   * 媒体到手之后、**发任何信令之前**，再确认一次「这通电话还需要媒体」。
   *
   * 🔴 这不是防御性编程，是一条真实的幽灵呼叫路径：
   *    `getUserMedia` 的权限框可能开着十几秒。这期间用户按了「取消」（或本地
   *    30s 超时）→ 状态机已经收敛到终态、媒体也被释放过了；然后用户点了
   *    「允许」，`await` 在这里返回 —— 如果不复查，代码会继续往下走去发
   *    `invite`，于是对端为了一通**本端已经结束**的电话响起来。这正是
   *    PRD「幽灵呼叫 = 0」要挡的东西。
   *
   * 顺带修掉一个泄漏：`media.ts::acquireMic()` 成功时会把 `session.released`
   * **重置为 false**（见它的实现）。所以「先释放、后到手」的流不会被前一次
   * release 收走 —— 必须在这里再放一次，否则麦克风指示灯会一直亮着。
   */
  function stillWantsMedia(role: 'caller' | 'callee'): boolean {
    const snap = stateRef.current;
    if (snap.role !== role) return false;
    if (role === 'caller') return snap.phase === 'preparing';
    return snap.phase === 'connected' || snap.phase === 'active';
  }

  /** 放弃一次已经拿到的媒体（调用方随后 `return`，保证一个信令都不发）。 */
  function dropMedia(session: MediaSession, why: string): void {
    releaseMedia(session, why);
    if (mediaRef.current === session) mediaRef.current = null;
    if (mountedRef.current) setLocalStream(null);
  }

  // ── 主叫链路 ─────────────────────────────────────────────
  //
  // 时序（ARCH §2.9）：拿麦克风 →（视频再拿摄像头）→ invite → PeerSession
  //                    → offer → `local/prepared`
  //
  // 🔴 「幽灵呼叫 = 0」是**结构性**保证，不是补偿逻辑：麦克风拿不到时**一个
  //    信令都不发**，对方一秒都不响。上一笔因为媒体是桩而暂时不成立，这一笔
  //    恢复它 —— `acquireMic` 失败分支下面 `return` 之前没有任何 `sendSignal`。
  //
  // 🔴 `acquireMic` 必须在用户点击的**同一个任务**里发起（第一次 await 之前
  //    不许 await 别的东西）：先 await 网络再申请会丢掉 transient activation，
  //    iOS 上表现为「点了没反应」。所以 `runEffects` 用 `void` 调用本函数，
  //    同步段一直跑到 `acquireMic()` 内部才让出。
  //
  //    媒体类型不从入参拿，而是从 `inviteFor(stateRef)` 拿：那是 invite 的
  //    必填字段，猜一个默认值等于「用户点了视频，对方收到的是语音」。
  async function startCallerCall(): Promise<void> {
    const spec = inviteFor(stateRef.current);
    if (!spec) return;

    const session = newMediaSession();
    mediaRef.current = session;

    // ① 麦克风。失败 → 本地收敛，**不发 invite**。
    try {
      await acquireMic(session);
    } catch (err) {
      const code = mediaErrorCode(err);
      dropMedia(session, 'mic-failed');
      applyRef.current({ type: 'local/prepare-failed', reason: code, note: mediaFailureText(code) });
      return;
    }

    // ①b 授权框开着的时候用户可能已经取消了（见 `stillWantsMedia`）。
    //     此刻 invite **还没发**，服务端不知道有这通电话，所以这里既不用发
    //     cancel，也不用再动状态机 —— 只把刚到手的麦克风放掉。
    if (!stillWantsMedia('caller')) {
      dropMedia(session, 'aborted-before-invite');
      return;
    }

    // ② 摄像头。**失败不是失败路径**（T2b）：只打标记，音频通话照常进行。
    //    视频通话里这是常态 —— 用户拒了摄像头不等于不想接电话。
    if (spec.mediaType === 'video') {
      try {
        await acquireCamera(session);
        if (mountedRef.current) setLocalStream(session.cam);
      } catch {
        applyRef.current({ type: 'local/camera-unavailable' });
      }
      // 摄像头也可能弹权限框，所以同一道复查再做一次。
      if (!stillWantsMedia('caller')) {
        dropMedia(session, 'aborted-before-invite');
        return;
      }
    }

    // ③ invite（此刻才发）。
    let callId = '';
    try {
      const r = await inviteCall(spec.peerId, spec.mediaType);
      callId = r.call_id;
    } catch {
      dropMedia(session, 'invite-failed');
      // 文案与 `callMachine` 里 T0c 的三句之一对齐，不自造新句子。
      applyRef.current({ type: 'local/prepare-failed', reason: 'invite_failed', note: '发起通话失败，请重试' });
      return;
    }

    // ④ 竞态：invite 在飞的时候用户可能已经按了「取消」（或 30s 本地超时）。
    //    那一次取消在 `preparing` 里只收敛了本地、一个信令都没发，而这通电话
    //    在服务端**已经存在**、正在让对端振铃 —— 不补这一刀就是一次幽灵呼叫。
    //    这里用刚拿到的 call_id 就地补偿（`signal.ts` 的 `resetUpSeq` 一并还掉）。
    if (stateRef.current.phase !== 'preparing') {
      void sendSignal(callId, { action: 'cancel', seq: nextUpSeq(callId) }).catch(() => {
        /* 补偿失败也只能算了：本地已经是终态，界面上不会再出现这通电话 */
      });
      resetUpSeq(callId);
      // 取消那一路已经释放过一次（幂等），这里只是兜底：媒体可能还没被收走。
      dropMedia(session, 'race-cancel');
      return;
    }

    // ⑤ preparing → calling。界面上从「正在获取麦克风」变成「正在呼叫」。
    //
    // 🔴 说明里的时序把这一步排在 offer 之后。这里提前一位，理由是**取消**：
    //    停在 `preparing` 期间按取消走的是「本地收敛、不发信令」那条路，而这时
    //    服务端已经有这通电话了 —— 要么在这里补第二处补偿逻辑，要么让相位先
    //    进入 `calling`，让既有的 `local/cancel` 分支把 cancel 信令发出去。
    //    后者只多一行，且 `local/prepared` 的 effect 只有一个 `disarmTimer`，
    //    不依赖任何「offer 已经发出去」的事实。
    applyRef.current({ type: 'local/prepared', callId });

    // ⑥ 对端连接 + offer。拿配置、建 PC 都是异步的，期间这通电话可能已经结束。
    const peer = await createPeer(callId, session);
    if (!peer) {
      endLocally();
      return;
    }

    try {
      const sdp = await peer.createOffer();
      // 空串 = PC 已被关掉（走 `createOffer` 的 closed 短路）。
      if (!sdp) throw new Error('empty_offer');
      await sendSignal(callId, { action: 'offer', seq: nextUpSeq(callId), sdp });
    } catch {
      // offer 建不出来 = 这通电话不可能有声音。主动取消，而不是让对方响到超时：
      // 对端会一直振铃 45s，然后双方各看到一句「无人接听」—— 而事实是
      // 本端根本没发出过 offer。
      endLocally();
    }
  }

  // ── 被叫链路 ─────────────────────────────────────────────
  //
  // 🔴 进来时相位**已经是 `connected`**：`effectsFor` ⑤ 是
  //    `[signal accept, acquireMedia, armTimer]`，而 `apply()` 是先落地快照
  //    再跑副作用。于是：
  //      · 麦克风失败时 `local/prepare-failed` 是**空操作**（它只认 `preparing`），
  //        只能挂断 —— 接了却没有麦克风，接下去就是「接通了却没声音」；
  //      · answer 的方向有两个入口（`pendingOfferRef` 有/没有），见 `calleePlan`。
  async function startCalleeCall(mediaType: MediaType): Promise<void> {
    const callId = stateRef.current.callId;
    if (!callId) return;

    const session = newMediaSession();
    mediaRef.current = session;

    try {
      await acquireMic(session);
    } catch {
      dropMedia(session, 'mic-failed');
      // 见上：这里只能用 `local/hangup`。它会发 hangup 信令，主叫侧看到的是
      // 「对方已挂断」而不是永远「已接通」。
      // ⚠️ 代价：`note` 写不进去（`local/hangup` 不带文案），界面上是
      //    「通话已结束」。这是不允许改 `callMachine` 的前提下最小的错。
      applyRef.current({ type: 'local/hangup' });
      return;
    }

    // 授权框开着的时候主叫可能已经取消了（见 `stillWantsMedia`）。
    // 此时本端已经是终态、accept 信令早就发出去了，服务端会自己收敛；
    // 这里只要**别再建 PC、别再发 answer**，并把刚到手的麦克风放掉。
    if (!stillWantsMedia('callee')) {
      dropMedia(session, 'aborted-before-answer');
      return;
    }

    if (mediaType === 'video') {
      try {
        await acquireCamera(session);
        if (mountedRef.current) setLocalStream(session.cam);
      } catch {
        applyRef.current({ type: 'local/camera-unavailable' });
      }
      if (!stillWantsMedia('callee')) {
        dropMedia(session, 'aborted-before-answer');
        return;
      }
    }

    const peer = await createPeer(callId, session);
    if (!peer) {
      endLocally();
      return;
    }

    // 早到的 offer：立刻 answer。晚到的：等 `onRemoteSdp` 那一半。
    if (calleePlan(stateRef.current.phase, pendingOfferRef.current !== null) === 'answer_now') {
      await answerNow(peer);
    }
  }

  /**
   * 被叫：吃下 offer 并回 answer。
   *
   * 🔴 只做一次。重复的 offer（WS 重连重放、服务端重投）会让
   * `setRemoteDescription` 在 `stable` 状态下抛 `InvalidStateError`；
   * 用 `answerStartedRef` 挡住，而不是靠 catch 兜 —— 后者会静默吞掉真错误。
   */
  async function answerNow(peer: PeerSession): Promise<void> {
    if (answerStartedRef.current) return;
    const offer = pendingOfferRef.current;
    const callId = stateRef.current.callId;
    if (!offer || !callId) return;
    answerStartedRef.current = true;
    pendingOfferRef.current = null;

    try {
      const answer = await peer.acceptOffer(offer);
      if (!answer) return;
      await sendSignal(callId, { action: 'answer', seq: nextUpSeq(callId), sdp: answer });
    } catch {
      // answer 出不来 → 这通电话不会有声音。**不在这里挂断**：
      // 15s ICE 兜底会把它收敛成「连接失败」（`failed / ice_failed`），文案是对的；
      // 而 `acceptOffer` 失败也可能只是对端刚挂断，那时服务端的终态帧比我们准。
    }
  }

  // ── SDP / ICE 旁路 ───────────────────────────────────────
  //
  // 🔴 SDP / ICE **不进状态机**。`callMachine.reduce` 对 `frame/sdp` /
  //    `frame/ice` 只推下行 seq 水位、什么都不做（那段注释在
  //    `callMachine.ts:118-126`），方向 `kind` 由 `frameToAction` 从帧名带下来，
  //    **不要**在这里从 `role` 反推 —— 双设备接听与重协商都会让它失效。

  function onRemoteSdp(kind: 'offer' | 'answer', sdp: string): void {
    // 空 SDP 喂进 `setRemoteDescription` 只会抛；它通常意味着对端在建
    // 描述时已经把 PC 关了（也就是这通电话结束了）。
    if (!sdp) return;

    if (kind === 'answer') {
      const peer = peerRef.current;
      // 主叫：answer 不可能比 PeerSession 更早（我们是建完 PC 才发 offer 的），
      // 所以 peer 为空只有一种解释 —— 这通电话已经收尾了，丢掉即可。
      if (!peer) return;
      void peer.acceptAnswer(sdp).catch(() => {
        /* 已经在终态：服务端的帧比这个错误更权威 */
      });
      return;
    }

    // 被叫：先把 offer 存下来，再由 `calleePlan` 决定此刻能不能 answer。
    pendingOfferRef.current = sdp;
    const peer = peerRef.current;
    // 还没建 PC（媒体还没到手 / 用户还没点接听）→ 就放在那里，
    // `startCalleeCall` 建好 PC 之后会来取。
    if (!peer) return;
    if (calleePlan(stateRef.current.phase, true) !== 'answer_now') return;
    void answerNow(peer);
  }

  function onRemoteIce(cands: CallICECandidate[] | null): void {
    // 服务端 nil 切片会序列化成 null（`CallICEData.candidates` 的类型注释）。
    const list = cands ?? [];
    if (list.length === 0) return;

    const peer = peerRef.current;
    if (!peer) {
      // 振铃期就到的候选（见 `pendingIceRef`）。逐条 push，超上限的丢掉。
      for (const c of list) {
        if (pendingIceRef.current.length >= MAX_PENDING_ICE) break;
        pendingIceRef.current.push(c);
      }
      return;
    }
    void peer.addRemoteCandidates(list);
  }

  /** 帧订阅里用的是这两个 ref：订阅只建一次，闭包不许被首帧钉死。 */
  const onRemoteSdpRef = useRef<(kind: 'offer' | 'answer', sdp: string) => void>(() => {});
  const onRemoteIceRef = useRef<(cands: CallICECandidate[] | null) => void>(() => {});
  onRemoteSdpRef.current = onRemoteSdp;
  onRemoteIceRef.current = onRemoteIce;

  // ── 副作用执行器 ─────────────────────────────────────────

  function runEffects(fx: CallEffect[], after: CallSnapshot, action: CallAction): void {
    // 只有 `local/hangup` 要发带中继事实的信令，也只有它需要「等 stats 再关 PC」。
    const graceful = action.type === 'local/hangup';

    for (const e of fx) {
      switch (e.kind) {
        case 'signal': {
          // 🔴 seq 在这里落地：`effectsFor` 是纯函数，只能给 0 占位
          // （它不许碰 `nextUpSeq` 的模块级水位，否则「同一份输入同一份输出」不成立）。
          const seq = nextUpSeq(e.callId);
          const body: SignalRequest = { ...e.body, seq };

          if (body.action === 'hangup') {
            // 🔴 中继事实必须**在 PC 关闭之前**取到，而关 PC 是下一个 effect
            // （releaseMedia）的活。`factsOf` 在这一次同步批次里就把 `getStats()`
            // 发出去了，releaseMedia 那一格等的是同一个 promise。
            // 不这么写的话：`relay_used` 恒 false、字节数恒 0，而它与「真的
            // 没走中继」在管理侧聚合里完全同形 —— Q8 静默失效且看不出来。
            const peer = peerRef.current;
            void factsOf(peer).then((facts) => {
              const startedAt = activeSinceRef.current;
              void sendSignal(e.callId, {
                ...body,
                relay_used: facts.used,
                relay_bytes_in: facts.bytesIn,
                relay_bytes_out: facts.bytesOut,
                active_ms: startedAt == null ? 0 : Math.max(0, Date.now() - startedAt),
              }).catch(() => {
                /* 见下：让服务端的终态帧说话 */
              });
            });
            break;
          }

          // 信令失败**不阻断**本地状态收敛：界面已经按 reduce 的结果前进了，
          // 一次 4xx/5xx 只意味着「对方可能没收到」—— 服务端的 `call.state` 会来纠偏。
          // 把错误弹回界面反而会让用户看到「已在通话中」+ 一条红色横幅。
          void sendSignal(e.callId, body).catch(() => {
            /* 见上：让服务端的终态帧说话 */
          });
          break;
        }
        case 'armTimer':
          armTimer(e.ms, e.reason);
          break;
        case 'disarmTimer':
          disarmTimer();
          break;
        case 'acquireMedia':
          // 不能 await：`runEffects` 是同步的，而 `acquireMedia` 的同步段必须
          // 留在用户点击的任务里（iOS 的 transient activation，见 `startCallerCall`）。
          void runAcquireMedia(e.mediaType);
          break;
        case 'releaseMedia':
          teardown(teardownReason(after), graceful);
          break;
        default: {
          // 新增一种 effect 却没在这里执行 = **静默丢掉一个副作用**（界面全对，
          // 只是某个网络动作没发）。用 `never` 把它变成编译错误，而不是让
          // 「这个分支永远走不到」的注释去承担这个保证。
          const unhandled: never = e;
          throw new Error(`未处理的通话副作用：${JSON.stringify(unhandled)}`);
        }
      }
    }

    // 通话终结就把上行 seq 的水位还回去（`signal.ts` 的 `resetUpSeq`）。
    // 不做的话长跑进程里会攒一整天的 call_id —— 每个都是一条永不释放的 Map 项。
    if (isTerminal(after.phase) && after.callId) resetUpSeq(after.callId);
  }

  /** 释放原因只用于留痕（`media.ts::releaseMedia` 的 `why` 不影响释放行为）。 */
  function teardownReason(after: CallSnapshot): string {
    return `call:${after.phase}`;
  }

  // ── 唯一的状态推进入口 ───────────────────────────────────

  function apply(action: CallAction): void {
    const before = stateRef.current;
    const next = reduce(before, action);
    // reduce 空操作（同一个 action 在别的 phase 下不生效）→ 不重渲染、不跑 effect。
    // 这一条是「点了一下取消但其实什么都没变，却发出去一条 cancel 信令」的唯一防线。
    if (next === before) return;

    const fx = effectsFor(action, before, next);

    // 🔴 顺序：先把快照落地，再跑副作用。
    //    副作用里可能出现「读 stateRef 决定做什么」的动作（`acquireMedia` 要看
    //    role、`calleePlan` 要看 phase）。反过来的话它们读到的是上一份快照 ——
    //    典型现象：主叫永远停在 preparing（inviteFor 看到 idle 直接返回 null）。
    stateRef.current = next;
    if (mountedRef.current) setState(next);

    // 计时起点跟着相位走：`hangup` 的 `active_ms` 要用它，而 `reduce` 不写
    // `connectedAt`（状态机不读时间，这是它的设计约束之一）。
    if (next.phase === 'connected' && before.phase !== 'connected') activeSinceRef.current = Date.now();
    if (next.phase === 'idle' || isTerminal(next.phase)) activeSinceRef.current = null;

    // 静音 / 关摄像头：只翻 `track.enabled`，**不重协商**、不 removeTrack
    // （`webrtc.ts:263`）。不做成 effect 是因为 `local/toggle-*` 不产生相位
    // 迁移，`effectsFor` 对它返回空数组 —— 而那个空数组本身是被断言钉住的
    // （`callEffects` ①：静音绝不顺手 releaseMedia）。
    const peer = peerRef.current;
    if (peer) {
      if (action.type === 'local/toggle-mute') peer.setMicEnabled(!action.muted);
      else if (action.type === 'local/toggle-cam') peer.setCamEnabled(!action.off);
    }

    runEffects(fx, next, action);
  }
  applyRef.current = apply;

  // ── 帧订阅 ───────────────────────────────────────────────
  useEffect(() => {
    // 退订函数由 realtime 返回：OnMount 订阅、OnUnmount 退订。
    // 不写退订的话，热更新（StrictMode 双挂载）之后同一个订阅会累积多份，
    // 表现是「一次接听触发了两次状态迁移」—— 而这个现象很难归因到订阅上。
    return subscribeFrames((frame) => {
      const action = actionForFrame(frame);
      if (!action) return;

      // ① 水位照推、状态机行为一个字不改。
      //    🔴 这一步**不能跳**：`frame/sdp` / `frame/ice` 在 `reduce` 里唯一的
      //    作用就是推下行 seq 水位；跳过它，一条迟到的 `call.state` 就能把
      //    已经结束的通话改回去。
      applyRef.current(action);

      // ② 旁路：SDP / ICE 直接喂给 PeerSession，不经过 reduce、不进 `CallAction`。
      if (action.type === 'frame/sdp') onRemoteSdpRef.current(action.kind, action.data.sdp);
      else if (action.type === 'frame/ice') onRemoteIceRef.current(action.data.candidates);
    });
  }, [subscribeFrames]);

  // ── 卸载清理 ─────────────────────────────────────────────
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      disarmTimer();
      // 卸载也要收敛：不 dispatch clear 的话，状态机会停在 preparing / ringing，
      // 媒体、PeerSession 与上行 seq 都不会被释放，StrictMode 第二次挂载会直接
      // 继承它（现象：重进页面就已经在「准备中」，而用户没点过任何东西；
      // 更糟的是麦克风灯一直亮着）。
      // setState 由 `mountedRef` 挡住（组件已经卸载），副作用照常跑完。
      applyRef.current({ type: 'clear' });
    };
  }, []);

  const value = useMemo<CallContextValue>(
    () => ({
      state,
      dispatch,
      remoteStream: remote.stream,
      remoteHasVideo: remote.hasVideo,
      localStream,
      mediaWarning,
    }),
    [state, dispatch, remote, localStream, mediaWarning],
  );

  return <CallContext.Provider value={value}>{children}</CallContext.Provider>;
}
