/**
 * CallProvider：把 `realtime` 分出来的 `call.*` 帧喂给客户端通话状态机，
 * 执行状态机「翻译」出来的副作用（`callEffects.ts`），并把当前快照暴露给界面。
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
 * 这一笔的范围（分笔第 3 笔）：
 *   · 已接：帧订阅 → 适配 → `reduce` → **effect 执行**（信令上行 / 定时器 / 媒体桩）
 *   · 未接：`webrtc.ts`（对端连接、SDP/ICE）、`media.ts`（真实采集）。
 *     所以**接通之后没有声音**。这是刻意的分笔，不是漏 —— 见 `acquireMediaStub`。
 *
 * 🔴 为什么手写 `useState` + `stateRef`，而不是 `useReducer`：
 * 副作用执行要读「刚落地的那份快照」，而 `useReducer` 的 `state` 在 setState 之后
 * 要等下一次渲染才更新 —— 在事件处理里读到的是旧值。`{...}` 一份进 ref 是唯一的
 * 同步读法。代价是状态更新不再由 React 串行化，所以 `apply()` 里必须自己做
 * 「空操作短路」（`next === before` 就什么都不做），否则一次无效 dispatch 会
 * 触发一次多余的重渲染 + 一轮多余的副作用。
 */
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { useRealtime } from '../realtime';
import { IDLE, isTerminal, reduce } from './callMachine';
import type { CallAction, CallSnapshot, MediaType } from './callMachine';
import { actionForFrame } from './frameToAction';
import { effectsFor, inviteFor } from './callEffects';
import type { CallEffect, TimerReason } from './callEffects';
import { inviteCall, nextUpSeq, resetUpSeq, sendSignal } from './signal';
import type { SignalRequest } from './signal';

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
}

const CallContext = createContext<CallContextValue | null>(null);

export function useCall(): CallContextValue {
  const ctx = useContext(CallContext);
  if (!ctx) throw new Error('useCall 必须在 CallProvider 内使用');
  return ctx;
}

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

  /** 对外入口的稳定引用：Provider 重渲染不该让所有按钮的 onClick 换身份。 */
  const dispatch = useCallback((action: CallAction) => {
    applyRef.current(action);
  }, []);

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
      if (reason === 'prepare_timeout') {
        // PRD T0c：30s 还没拿到麦克风 → 本地收敛，**一个信令都没发**。
        applyRef.current({ type: 'local/prepare-timeout' });
      }
      // 🔴 `ring_timeout` / `ice_timeout` / `media_watchdog` 这一笔**没有生产者**：
      //    · 振铃 45s 归服务端（它到点自己推 `call.state{missed}`；客户端再判一次
      //      会让两端各发一次终态）；
      //    · ICE 15s 与媒体看门狗要等 `webrtc.ts` 接进来才有观测点。
      //    类型保留、**不写 case** —— 写了就有人以为它在跑，然后靠一个永远不触发的
      //    分支去兜底。（和 `callFrames.ts` 里那四个「有常量无生产者」的帧同一处理。）
    }, ms);
  }

  // ── 媒体（这一笔是桩）────────────────────────────────────

  function acquireMediaStub(mediaType: MediaType): void {
    // 🔴 这一笔还没接 media.ts。这里直接放行 → 主叫立刻发 invite、被叫立刻回 accept。
    //
    // 接媒体时必须把下面两行换成 media.ts 的 acquire + 失败时
    // dispatch(local/prepare-failed)，否则「麦克风拿不到就不发 invite」
    // （幽灵呼叫 = 0 的结构性保证）在这一笔里是**不成立的**。
    // 后果已知且用户可见：接通后没有声音。这是刻意的分笔，不是漏。
    //
    // TODO(接媒体)：
    //   const r = await acquire(mediaType);
    //   r.ok ? (role === 'caller' ? startInvite() : dispatch(local/media-connected))
    //        : dispatch({ type: 'local/prepare-failed', reason: r.reason, note: r.text });
    //
    // 现在：主叫走 startInvite()；被叫什么都不用做 —— 它的 accept 信令由
    // `effectsFor` 的 signal effect 发出去，媒体这一侧没有可做的事。
    // `mediaType` 在这一笔只作为「将来 acquire 的入参」保留，省掉它会让接媒体时
    // 连带改 `callEffects` 的类型。
    void mediaType;
    if (stateRef.current.role !== 'caller') return;
    void startInvite();
  }

  function releaseMediaStub(): void {
    // 🔴 同理：媒体没拿到过，这里没有可释放的东西。
    // 位置留在这里是因为**它必须被调用**：接媒体之后这一行换成
    // `media.release()`，而调用点（effect 表）已经在跑了 —— 收尾路径先接通，
    // 才能保证「接上媒体之后不会有麦克风一直亮着」这种问题不会在切换那一笔出现。
    // TODO(接媒体)：换成 media.release()。
  }

  // ── 主叫的 invite 链（三行胶水）──────────────────────────
  //
  // 🔴 invite 为什么不是 effect：`inviteCall()` 返回的 `call_id` 是
  // **下一个 action（`local/prepared`）的入参**。做成 effect 就要让 effect 反向
  // 喂 action，纯函数立刻不纯。所以 `callEffects` 只给「该不该发」的纯判据
  // （`inviteFor`），胶水留在这里。详见 `callEffects.ts` 文件头 ①。
  async function startInvite(): Promise<void> {
    const spec = inviteFor(stateRef.current);
    if (!spec) return;
    try {
      const r = await inviteCall(spec.peerId, spec.mediaType);

      // 🔴 竞态：invite 在飞的时候用户可能已经按了「取消」。
      // `preparing` 阶段还没有 call_id，所以那次取消只收敛了本地、一个信令都没发；
      // 而这通电话在服务端**已经存在**、正在让对端振铃 —— 不补这一刀就是一次
      // 幽灵呼叫，与 PRD「幽灵呼叫 = 0」直接冲突。这里用刚拿到的 call_id 就地补偿。
      if (stateRef.current.phase !== 'preparing') {
        void sendSignal(r.call_id, { action: 'cancel', seq: nextUpSeq(r.call_id) }).catch(() => {
          /* 补偿失败也只能算了：本地已经是终态，界面上不会再出现这通电话 */
        });
        resetUpSeq(r.call_id);
        return;
      }

      applyRef.current({ type: 'local/prepared', callId: r.call_id });
    } catch {
      // 文案与 `callMachine` 里 T0c 的三句之一对齐，不自造新句子。
      applyRef.current({ type: 'local/prepare-failed', reason: 'invite_failed', note: '发起通话失败，请重试' });
    }
  }

  // ── 副作用执行器 ─────────────────────────────────────────

  function runEffects(fx: CallEffect[], after: CallSnapshot): void {
    for (const e of fx) {
      switch (e.kind) {
        case 'signal': {
          // 🔴 seq 在这里落地：`effectsFor` 是纯函数，只能给 0 占位
          // （它不许碰 `nextUpSeq` 的模块级水位，否则「同一份输入同一份输出」不成立）。
          const body: SignalRequest = { ...e.body, seq: nextUpSeq(e.callId) };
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
          acquireMediaStub(e.mediaType);
          break;
        case 'releaseMedia':
          releaseMediaStub();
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

  // ── 唯一的状态推进入口 ───────────────────────────────────

  function apply(action: CallAction): void {
    const before = stateRef.current;
    const next = reduce(before, action);
    // reduce 空操作（同一个 action 在别的 phase 下不生效）→ 不重渲染、不跑 effect。
    // 这一条是「点了一下取消但其实什么都没变，却发出去一条 cancel 信令」的唯一防线。
    if (next === before) return;

    const fx = effectsFor(action, before, next);

    // 🔴 顺序：先把快照落地，再跑副作用。
    //    副作用里可能出现「读 stateRef 决定做什么」的动作（`acquireMedia` 桩要看
    //    role、`startInvite` 要看还在不在 preparing）。反过来的话它们读到的是上一份
    //    快照 —— 典型现象：主叫永远停在 preparing（inviteFor 看到 idle 直接返回 null）。
    stateRef.current = next;
    if (mountedRef.current) setState(next);
    runEffects(fx, next);
  }
  applyRef.current = apply;

  // ── 帧订阅 ───────────────────────────────────────────────
  useEffect(() => {
    // 退订函数由 realtime 返回：OnMount 订阅、OnUnmount 退订。
    // 不写退订的话，热更新（StrictMode 双挂载）之后同一个订阅会累积多份，
    // 表现是「一次接听触发了两次状态迁移」—— 而这个现象很难归因到订阅上。
    return subscribeFrames((frame) => {
      const action = actionForFrame(frame);
      if (action) applyRef.current(action);
    });
  }, [subscribeFrames]);

  // ── 卸载清理 ─────────────────────────────────────────────
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      disarmTimer();
      // 卸载也要收敛：不 dispatch clear 的话，状态机会停在 preparing / ringing，
      // 媒体与上行 seq 都不会被释放，StrictMode 第二次挂载会直接继承它
      // （现象：重进页面就已经在「准备中」，而用户没点过任何东西）。
      // setState 由 `mountedRef` 挡住（组件已经卸载），副作用照常跑完。
      applyRef.current({ type: 'clear' });
    };
  }, []);

  const value = useMemo<CallContextValue>(() => ({ state, dispatch }), [state, dispatch]);

  return <CallContext.Provider value={value}>{children}</CallContext.Provider>;
}
