/**
 * 微信式「按住说话」（v0.41.0）。
 *
 * 形态：输入栏里的**一条长条按钮**，不是全屏浮层 ——
 *   · 按住不放 → 立刻开始录
 *   · 松手      → 停录并交出去（`onRecorded`）
 *   · 手指上移 ≥60px → 进入「松开 取消」态，此时松手**不产生任何上传**
 *
 * 与 `VoiceRecorderBar.tsx` 的关系：**两个组件、两条路径，互不改动**。
 * `VoiceRecorderBar` 是「点一下麦克风 → 全屏浮层 → 一直录到松手」，它的浮层形态
 * 在微信里并不存在（微信只把音量条浮在长条上方），所以按住说话必须自己渲染成
 * 长条，不能把全屏浮层塞进输入栏。录音能力（MIME 探测 / 60s 上限 / 切后台丢弃 /
 * 媒体释放）全部复用 `recorder.ts` 的 `VoiceRecorder`，这里一行都不重写。
 *
 * ── 四条实现约束（每条都对应一次真实的坏结果）──────────────────
 *
 * 1. **`getUserMedia` 必须落在手势里**。iOS 上「先 await 别的东西再要麦克风」
 *    会丢掉 transient activation，表现是「按住了没反应，也不报错」。所以
 *    `pointerdown` / `touchstart` 的监听器里**同步**调 `rec.start()`——
 *    `start()` 的第一个 await 之前就调了 `acquireMic()` → `getUserMedia()`，
 *    仍在同一个任务里，手势成立。
 *
 * 2. **手指可能比麦克风快**。`start()` 是异步的（授权框 / 设备枚举），用户完全
 *    可能在它 resolve 之前就松手。这时直接 `stop()` 会立刻拿到 `null`
 *    （`recorder.ts` 里 `this.rec` 还没建），判成「录音失败」；更糟的是那个
 *    录音器随后才建好，**没有人去停它** —— 麦克风指示灯长亮。所以这里用
 *    `releaseIntent` 记下「松手时想干什么」，等 `start()` 落地后补一次收尾。
 *
 * 3. **收尾只能有一次，且必须归还麦克风**。成功 / 上滑取消 / 切后台 / 录音器报错 /
 *    60s 到点自动发，五条出口全部走 `finishWith()`：`done` 保证只回调一次，
 *    `VoiceRecorder.cancel()/stop()` 保证最后都过 `releaseMedia()`。
 *
 * 4. **`touch-action: none` 必须在按钮上**（见 `styles.css` 的 `.chat-hold-btn`）。
 *    否则移动端把「按住往上滑」当成页面滚动，手指一动就 pointercancel，
 *    上滑取消永远进不去。
 *
 * ── 事件族：指针优先，老内核退回 touch ─────────────────────────
 * `PointerEvent` 存在时只用 pointer 事件；不存在（iOS 11 / 12，本项目下限是
 * iOS 11+）才挂 `touchstart/move/end/cancel`。**不两套同时挂** —— 同一根手指
 * 会同时触发 pointerdown 与 touchstart，于是开两路录音。
 * 移动 / 抬起监听挂在 `window` 上而不是按钮上：鼠标按住后移出那 40px 高的按钮
 * 时按钮收不到 pointerup，录音就再也停不下来了。
 *
 * 组件自己**不上传、不发消息**：录完把 `VoiceClip` 交给调用方，它只管手感。
 */
import { useEffect, useRef, useState } from 'react';
import { VoiceRecorder, VoiceRecorderError } from './recorder';
import type { VoiceClip, VoiceRecordError } from './recorder';

/** 上滑多少像素进入取消态（PRD 的 60px，与 `VoiceRecorderBar` 同一个数）。 */
const CANCEL_SLIDE_PX = 60;

/**
 * 短于这个时长不发送。
 *
 * 「按住说话」最常见的误操作是**点一下**（而不是按住）：手指在按钮上停留
 * 100ms，录出来的是一条 0.1 秒的杂音。微信的做法是丢弃并提示「说话时间太短」，
 * 这里照做 —— 否则每误触一次就往对话里塞一条谁也听不清的语音，
 * 而且是**已经上传成功**的，撤不回成本。
 */
const MIN_SEND_MS = 1000;

/**
 * 取消 / 中途终止的原因，与 `VoiceRecorderBar` 的 `onCancelled` 同一套语义：
 *   · `gesture`    用户自己上滑取消 → 调用方**不要**提示（他刚刚就是要取消）
 *   · `background` 切后台 / 手势被系统打断 → 必须告知，否则用户以为发出去了
 *   · `error`      录音器报错 / 拿到空音频
 *   · `short`      不到 1 秒（误触点一下）→ 丢弃 + 提示「说话时间太短」
 */
export type HoldCancelReason = 'gesture' | 'background' | 'error' | 'short';

export interface HoldToTalkProps {
  /** 松手（或录满 60s 自动收尾）时拿到音频。 */
  onRecorded: (clip: VoiceClip) => void;
  /** 取消 / 中断 / 空音频 —— **不产生任何上传请求**。 */
  onCancelled: (why: HoldCancelReason) => void;
  /** 录制起不来（无权限 / 无设备 / 无可用编码）。 */
  onError: (code: VoiceRecordError) => void;
}

/** 三态：待按 / 录音中 / 松开取消。 */
type HoldPhase = 'idle' | 'rec' | 'cancel';

/** `0:03` 这种分钟:秒。60s 上限由 `recorder.ts` 兜住，这里只负责显示。 */
function formatElapsed(ms: number): string {
  const total = Math.max(0, Math.floor(ms / 1000));
  const minutes = Math.floor(total / 60);
  const seconds = total - minutes * 60;
  return `${minutes}:${seconds < 10 ? `0${seconds}` : `${seconds}`}`;
}

/** 在 `TouchList` 里按 identifier 找手指（多指时会混进来别的手指）。 */
function findTouch(list: TouchList, identifier: number): Touch | null {
  for (let i = 0; i < list.length; i += 1) {
    const t = list[i];
    if (t.identifier === identifier) return t;
  }
  return null;
}

export function HoldToTalk({ onRecorded, onCancelled, onError }: HoldToTalkProps) {
  const btnRef = useRef<HTMLButtonElement | null>(null);
  const [phase, setPhase] = useState<HoldPhase>('idle');
  const [elapsed, setElapsed] = useState(0);

  // 回调走 ref：一次按压最长 60 秒，期间父组件会因为收到 WS 消息、上传进度、
  // 通话状态变化而反复重渲染。把这些箭头函数放进下面那个 effect 的依赖，
  // 依赖一变就会「清理（当前录音被 cancel）→ 重新挂载」，等于说到一半被掐掉。
  // 与 `VoiceRecorderBar.tsx` 里那个 `onRecordedRef` 是同一个坑、同一个解法。
  const cbRef = useRef({ onRecorded, onCancelled, onError });
  cbRef.current = { onRecorded, onCancelled, onError };

  useEffect(() => {
    const el = btnRef.current;
    if (!el) return;

    // ── 一次按压的全部可变状态 ──────────────────────────────────
    // 全部留在闭包里、不进 React state：它们在同一个手势内被**同步**读写，
    // 走 state 会拿到上一次渲染的旧值（`startY` 读到 0 就等于「手指没动过」，
    // 上滑永远是 0px）。
    let rec: VoiceRecorder | null = null;
    let started = false; // start() 已经 resolve
    let pressing = false; // 手指还在屏幕上
    let done = true; // 本次按压已经出过终态（没有进行中的录音时视为已收尾）
    let startY = 0;
    let willCancel = false;
    let releaseIntent: 'send' | HoldCancelReason | null = null; // start() 未落地时先记意图
    let pointerId = -1;
    let touchId = -1;

    const useTouchEvents = !('PointerEvent' in window);

    // ── 移动 / 抬起监听（挂 window，见文件头「事件族」）──────────
    const unbindMove = (): void => {
      if (useTouchEvents) {
        window.removeEventListener('touchmove', handleTouchMove);
        window.removeEventListener('touchend', handleTouchEnd);
        window.removeEventListener('touchcancel', handleTouchCancel);
        return;
      }
      window.removeEventListener('pointermove', handlePointerMove);
      window.removeEventListener('pointerup', handlePointerUp);
      window.removeEventListener('pointercancel', handlePointerCancel);
    };

    const bindMove = (): void => {
      if (useTouchEvents) {
        // `passive: false` 是必需的：iOS 11 / 12 不支持 `touch-action`，
        // 只能靠这里 `preventDefault()` 挡住滚动，否则上滑会滚页面。
        window.addEventListener('touchmove', handleTouchMove, { passive: false });
        window.addEventListener('touchend', handleTouchEnd);
        window.addEventListener('touchcancel', handleTouchCancel);
        return;
      }
      window.addEventListener('pointermove', handlePointerMove);
      window.addEventListener('pointerup', handlePointerUp);
      window.addEventListener('pointercancel', handlePointerCancel);
    };

    /** 归零。**不动麦克风** —— 释放只在 `VoiceRecorder.cancel()/stop()` 里发生。 */
    const teardown = (): void => {
      unbindMove();
      rec = null;
      started = false;
      pressing = false;
      releaseIntent = null;
      willCancel = false;
      pointerId = -1;
      touchId = -1;
      setPhase('idle');
      setElapsed(0);
    };

    /** 五条出口唯一的收尾口：`done` 保证只回调一次，`teardown` 保证监听不残留。 */
    const finishWith = (fn: () => void): void => {
      if (done) return;
      done = true;
      teardown();
      fn();
    };

    const deliver = (clip: VoiceClip): void =>
      finishWith(() => cbRef.current.onRecorded(clip));
    const cancelWith = (why: HoldCancelReason): void =>
      finishWith(() => cbRef.current.onCancelled(why));
    const failWith = (code: VoiceRecordError): void =>
      finishWith(() => cbRef.current.onError(code));

    /** 按「发送」收尾：`stop()` 是异步的（等最后一个 `ondataavailable`）。 */
    const stopAndSend = (r: VoiceRecorder): void => {
      void r.stop().then((clip) => {
        if (!clip) {
          cancelWith('error');
          return;
        }
        // 误触一下（<1s）：丢弃并提示，不往对话里塞一条 0.1 秒的杂音。
        // 60s 自动收尾那条路不走这里（它一定够长），见 `onAutoStop`。
        if (clip.durationMs < MIN_SEND_MS) {
          cancelWith('short');
          return;
        }
        deliver(clip);
      });
    };

    // ── 手势过程中的两个动作 ─────────────────────────────────
    const trackMove = (clientY: number): void => {
      if (!pressing) return;
      // 向上移动为正。
      const cancel = startY - clientY >= CANCEL_SLIDE_PX;
      if (cancel === willCancel) return; // 逐像素不必重渲染
      willCancel = cancel;
      setPhase(cancel ? 'cancel' : 'rec');
    };

    const release = (): void => {
      if (!pressing) return;
      pressing = false;
      unbindMove();
      const r = rec;
      const intent: 'send' | HoldCancelReason = willCancel ? 'gesture' : 'send';
      willCancel = false;
      // 手指已经离开，按钮立刻回到「按住 说话」：后面是上传（父组件有自己的
      // pending 气泡）或丢弃，长条上不该继续显示计时。
      setPhase('idle');

      if (!r) {
        // 理论上不可达（`rec` 与 `pressing` 同时建立）；兜住是为了不留一条
        // 「界面回到 idle、录音器还在录」的路。
        cancelWith(intent === 'send' ? 'error' : intent);
        return;
      }
      if (!started) {
        // 见文件头第 2 条：麦克风还没到手，记意图，等 `start()` 落地再收尾。
        releaseIntent = intent;
        return;
      }
      if (intent === 'gesture') {
        r.cancel();
        cancelWith('gesture');
        return;
      }
      stopAndSend(r);
    };

    /** 被打断（pointercancel / touchcancel）：按「后台中断」上报并丢弃音频。 */
    const interrupt = (): void => {
      if (!pressing) return;
      pressing = false;
      unbindMove();
      const r = rec;
      willCancel = false;
      setPhase('idle');
      if (!r) {
        cancelWith('background');
        return;
      }
      if (!started) {
        releaseIntent = 'background';
        return;
      }
      r.cancel();
      cancelWith('background');
    };

    const begin = (clientY: number): void => {
      if (pressing || !done) return; // 多指 / 重复事件：只认第一根手指
      pressing = true;
      done = false;
      started = false;
      willCancel = false;
      releaseIntent = null;
      startY = clientY;
      setPhase('rec');
      setElapsed(0);

      const r = new VoiceRecorder();
      rec = r;
      r.onProgress = (ms) => setElapsed(ms);
      // 录音器自己发现的两种「外部终止」：切后台掐麦 / MediaRecorder 报错。
      r.onDiscarded = (why) => cancelWith(why);
      // 🔴 录满 60 秒：录制器自己停并把 clip 从 `onAutoStop` 交出来（PRD 要求
      // 到点直接发出去，不是弹窗让用户决定）。不接这个出口的后果是
      // 「录满 60 秒 → 松手 → 提示录音失败」，而丢掉的正是最长、最想发的那条。
      r.onAutoStop = (clip) => {
        if (clip) deliver(clip);
        else cancelWith('error');
      };

      // 🔴 同步调用：`start()` 内部第一个 await 之前就调了 `getUserMedia()`，
      // 所以这一句仍在 pointerdown / touchstart 的手势里（见文件头第 1 条）。
      r.start().then(
        () => {
          started = true;
          if (done) return;
          const intent = releaseIntent;
          if (!intent) return; // 手指还按着，正常录音中
          releaseIntent = null;
          if (intent === 'send') {
            stopAndSend(r);
            return;
          }
          r.cancel();
          cancelWith(intent);
        },
        (err: unknown) => {
          failWith(err instanceof VoiceRecorderError ? err.code : 'unknown');
        },
      );
      bindMove();
    };

    // ── 移动 / 抬起（pointer 族）────────────────────────────
    function handlePointerMove(ev: PointerEvent): void {
      if (ev.pointerId !== pointerId) return;
      trackMove(ev.clientY);
    }
    function handlePointerUp(ev: PointerEvent): void {
      if (ev.pointerId !== pointerId) return;
      release();
    }
    function handlePointerCancel(ev: PointerEvent): void {
      if (ev.pointerId !== pointerId) return;
      interrupt();
    }

    // ── 移动 / 抬起（touch 族，iOS 11 / 12）──────────────────
    function handleTouchMove(ev: TouchEvent): void {
      const t = findTouch(ev.touches, touchId) ?? findTouch(ev.changedTouches, touchId);
      if (!t) return;
      ev.preventDefault(); // 挡住滚动（见 bindMove 里的说明）
      trackMove(t.clientY);
    }
    function handleTouchEnd(ev: TouchEvent): void {
      if (!findTouch(ev.changedTouches, touchId)) return;
      release();
    }
    function handleTouchCancel(ev: TouchEvent): void {
      if (!findTouch(ev.changedTouches, touchId)) return;
      interrupt();
    }

    // ── 按下 ────────────────────────────────────────────────
    function handlePointerDown(ev: PointerEvent): void {
      // 鼠标只认左键（右键 / 中键不该开始录音）。
      if (ev.pointerType === 'mouse' && ev.button !== 0) return;
      if (pressing) return;
      pointerId = ev.pointerId;
      begin(ev.clientY);
    }

    function handleTouchStart(ev: TouchEvent): void {
      if (pressing) return;
      const t = ev.changedTouches[0];
      if (!t) return;
      touchId = t.identifier;
      // 挡住合成的 mouse 事件与 iOS 的文本选择 / 长按菜单。
      ev.preventDefault();
      begin(t.clientY);
    }

    /** iOS 长按会弹「拷贝 / 存储图像」菜单，按住说话时它是纯干扰。 */
    function handleContextMenu(ev: Event): void {
      ev.preventDefault();
    }

    if (useTouchEvents) {
      el.addEventListener('touchstart', handleTouchStart, { passive: false });
    } else {
      el.addEventListener('pointerdown', handlePointerDown);
    }
    el.addEventListener('contextmenu', handleContextMenu);

    return () => {
      el.removeEventListener('touchstart', handleTouchStart);
      el.removeEventListener('pointerdown', handlePointerDown);
      el.removeEventListener('contextmenu', handleContextMenu);
      unbindMove();
      // 🔴 卸载必须停掉麦克风：切回文字态时如果还在录，`VoiceRecorder.cancel()`
      // 是唯一会走到 `releaseMedia()` 的出口。磁盘上留一个还在录的句柄，
      // 用户看到的就是「没在录音，麦克风指示灯却长亮」。
      if (!done && rec) {
        done = true;
        rec.cancel();
      }
    };
  }, []);

  const label =
    phase === 'cancel'
      ? '松开 取消'
      : phase === 'rec'
        ? `松手 发送 · ${formatElapsed(elapsed)}`
        : '按住 说话';
  const ariaLabel =
    phase === 'cancel'
      ? '松开手指，取消发送'
      : phase === 'rec'
        ? '松手发送，手指上滑取消'
        : '按住说话';

  return (
    <button
      type="button"
      ref={btnRef}
      className={`chat-hold-btn${phase === 'rec' ? ' chat-hold-btn--rec' : ''}${
        phase === 'cancel' ? ' chat-hold-btn--cancel' : ''
      }`}
      aria-label={ariaLabel}
      data-phase={phase}
    >
      {label}
    </button>
  );
}
