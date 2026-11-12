/**
 * 录制浮层（ARCH-AV §4.1 `VoiceRecorderBar.tsx`）。
 *
 * 形态：计时 + 波形 + 「松开发送 / 上滑取消」，上滑 60px 进入取消态。
 *
 * 三条实现约束（都是踩过的坑）：
 *   1. **portal 到 `document.body`**：浮层挂在聊天页容器里会被
 *      `overflow:hidden` / `transform` 裁掉或错位，而且 `position:fixed`
 *      在有 transform 的祖先下会退化成相对定位。
 *   2. **禁 `inset` 简写**：iOS 14.5 / Chrome 87 之前不认，遮罩会失效。
 *      这里只用 `top/right/bottom/left`（`styles.css` 里的 `.av-*` 块同规矩）。
 *   3. **不碰 100vh / 100dvh**：移动端地址栏伸缩会让「全屏」抖动，
 *      用 `top:0;bottom:0` 表达全屏。
 *
 * 组件自己**不**上传、不发消息：录完把 `VoiceClip` 交给调用方（`onRecorded`），
 * 它只负责「录制 + 手感」。
 */
import { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { VOICE_MAX_MS, VOICE_WARN_MS, VoiceRecorder, VoiceRecorderError } from './recorder';
import type { VoiceClip, VoiceRecordError } from './recorder';

export interface VoiceRecorderBarProps {
  /** 用户松手（或到 60s 自动停）时拿到音频。 */
  onRecorded: (clip: VoiceClip) => void;
  /** 用户主动取消 / 切后台丢弃 —— **不产生任何上传请求**。 */
  onCancelled: (why: 'gesture' | 'background' | 'error') => void;
  /** 录制起不来（无权限 / 无设备 / 无编码）。 */
  onError: (code: VoiceRecordError) => void;
}

/** 上滑多少像素进入取消态（PRD：60px）。 */
const CANCEL_SLIDE_PX = 60;

export function VoiceRecorderBar({ onRecorded, onCancelled, onError }: VoiceRecorderBarProps) {
  const [elapsed, setElapsed] = useState(0);
  const [willCancel, setWillCancel] = useState(false);
  const [level, setLevel] = useState<number[]>(() => new Array(12).fill(0.2));
  const recorderRef = useRef<VoiceRecorder | null>(null);
  const startYRef = useRef<number | null>(null);
  const finishedRef = useRef(false);
  // `onRecorded` 用 ref 取最新引用，**不进**下面那个 effect 的依赖。
  //
  // 🔴 原因：60s 自动收尾要在录制**中途**触发 `onRecorded`，于是它必须被 effect
  // 里的闭包看见。但把 `onRecorded` 加进依赖会带来更糟的事 —— 那个 effect 的
  // cleanup 会 `cancel()` 当前录音，父组件任何一次重渲染（拿到 WS 消息、上传进度）
  // 都会换一个新的箭头函数，等于「说到一半被掐掉，然后从 0 重新开始录」。
  // 一个必须稳定、一个必须最新，两个要求同时成立只能用 ref。
  const onRecordedRef = useRef(onRecorded);
  onRecordedRef.current = onRecorded;

  useEffect(() => {
    const r = new VoiceRecorder();
    recorderRef.current = r;
    r.onProgress = (ms) => {
      setElapsed(ms);
      // 波形只是"有声音在动"的反馈，不解析真实音量：
      // AnalyserNode 在部分安卓 WebView 上要额外授权与音频上下文，代价不值。
      setLevel((prev) => {
        const next = prev.slice(1);
        const t = ms / 1000;
        next.push(0.25 + Math.abs(Math.sin(t * 3.1)) * 0.7);
        return next;
      });
    };
    r.onDiscarded = (why) => {
      if (finishedRef.current) return;
      finishedRef.current = true;
      onCancelled(why);
    };
    // 60s 到点：录制器自己停并把 clip 从这里交出来（见 recorder.ts 的 onAutoStop）。
    // 不接这个出口的后果是「录满 60 秒 → 松手 → 报录音失败」，而丢掉的正是最长的那条。
    r.onAutoStop = (clip) => {
      if (finishedRef.current) return;
      finishedRef.current = true;
      if (clip) onRecordedRef.current(clip);
      else onCancelled('error');
    };

    let alive = true;
    void r.start().catch((err: unknown) => {
      if (!alive || finishedRef.current) return;
      finishedRef.current = true;
      const code = err instanceof VoiceRecorderError ? err.code : 'unknown';
      onError(code);
    });

    return () => {
      alive = false;
      // 卸载即取消：用户切走了，不能留一个还在录的麦克风。
      if (!finishedRef.current) {
        finishedRef.current = true;
        r.cancel();
      }
    };
    // 只跑一次：录制句柄的生命周期与组件挂载严格一致。
  }, [onCancelled, onError]);

  const release = (cancel: boolean): void => {
    const r = recorderRef.current;
    if (!r || finishedRef.current) return;
    finishedRef.current = true;
    if (cancel) {
      r.cancel();
      onCancelled('gesture');
      return;
    }
    void r.stop().then((clip) => {
      if (clip) onRecorded(clip);
      else onCancelled('error');
    });
  };

  const remain = Math.max(0, Math.ceil((VOICE_MAX_MS - elapsed) / 1000));
  const warn = elapsed >= VOICE_WARN_MS;

  return createPortal(
    <div className="av-rec-mask">
      <div className={`av-rec-bar${willCancel ? ' will-cancel' : ''}`}>
        <div className="av-rec-time">
          {warn ? <span className="av-rec-warn">还剩 {remain}s</span> : <span>{Math.floor(elapsed / 1000)}″</span>}
        </div>
        <div className="av-rec-wave" aria-hidden="true">
          {level.map((h, i) => (
            <i key={i} style={{ height: `${Math.round(h * 100)}%` }} />
          ))}
        </div>
        <div className="av-rec-hint">
          {willCancel ? '松开手指，取消发送' : '松开发送 · 上滑取消'}
        </div>
        <button
          type="button"
          className="av-rec-hold"
          onPointerDown={(e) => {
            startYRef.current = e.clientY;
          }}
          onPointerMove={(e) => {
            if (startYRef.current === null) return;
            const dy = startYRef.current - e.clientY;
            setWillCancel(dy >= CANCEL_SLIDE_PX);
          }}
          onPointerUp={() => {
            const cancel = willCancel;
            startYRef.current = null;
            release(cancel);
          }}
          onPointerCancel={() => {
            startYRef.current = null;
            release(true);
          }}
        >
          松开结束
        </button>
      </div>
    </div>,
    document.body,
  );
}
