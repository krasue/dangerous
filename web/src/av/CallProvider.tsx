/**
 * CallProvider：把 `realtime` 分出来的 `call.*` 帧喂给客户端通话状态机，
 * 并把当前快照暴露给界面。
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
 * 这一笔的范围（T04 第 2 笔）：订阅 → 适配（`frameToAction`）→ `reduce` →
 * 上下文。**不含**定时器、不含任何 REST 调用、不含媒体采集 —— 那三件事的
 * 契约已经分别在 `timersFor()` / `api` / `webrtc.ts` 里定好了，等 Overlay
 * 有界面可看时再接，才能验。
 */
import { createContext, useContext, useEffect, useMemo, useReducer } from 'react';
import type { ReactNode } from 'react';
import { useRealtime } from '../realtime';
import { IDLE, reduce } from './callMachine';
import type { CallAction, CallSnapshot } from './callMachine';
import { actionForFrame } from './frameToAction';

export interface CallContextValue {
  /** 当前通话快照。UI 只读它，不自己拼状态。 */
  state: CallSnapshot;
  /** 给 UI 用的动作入口（如按钮 → `local/accept`）。 */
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
  const [state, dispatch] = useReducer(reduce, IDLE);

  useEffect(() => {
    // 退订函数由 realtime 返回：OnMount 订阅、OnUnmount 退订。
    // 不写退订的话，热更新（StrictMode 双挂载）之后同一个订阅会累积多份，
    // 表现是「一次接听触发了两次状态迁移」—— 而这个现象很难归因到订阅上。
    return subscribeFrames((frame) => {
      const action = actionForFrame(frame);
      if (action) dispatch(action);
    });
  }, [subscribeFrames]);

  // dispatch 是 useReducer 给的稳定引用，所以依赖只有 state。
  const value = useMemo<CallContextValue>(() => ({ state, dispatch }), [state]);

  return <CallContext.Provider value={value}>{children}</CallContext.Provider>;
}
