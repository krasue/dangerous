/**
 * 通话全屏界面（ARCH-AV §4.1 `CallOverlay.tsx`）。
 *
 * 四条实现约束：
 *   1. **portal 到 `document.body`**。`.ptr-body { will-change: transform }` 会为
 *      后代 `position:fixed` 创建包含块 —— 不 portal 的话「全屏」遮罩只能盖住
 *      某个 320px 宽的列表栏，而且在 `.sub-page` 的 `subIn` 动画期间还会跟着位移。
 *   2. **`z-index: 2000`**。`styles.css` 现有最大是 100（`.toast`），其次 90
 *      （`.sheet-mask`）、80（`.dialog-mask`）。来电不能被 toast 盖住。
 *   3. **禁 `inset` 简写、禁 `100vh`**（iOS 14.5 / Chrome 87 之前不认；移动端
 *      地址栏伸缩会让「全屏」抖动）。全屏一律 `top/right/bottom/left:0`。
 *   4. **布局全交给 CSS 媒体查询**，不在 JS 里读断点。三端形态（手机全屏 /
 *      平板居中卡片 / 桌面右上角浮窗）是同一份 DOM，只有一条：桌面那层必须
 *      `pointer-events:none` + 卡片 `pointer-events:auto`，否则通话中整页点不动。
 *
 * 文案一律来自 `callMachine.ts` 的 `terminalText()`，本文件不拼任何终态句子。
 *
 * ── 媒体元素（这一笔新增）────────────────────────────────────
 *
 * 三条都不是风格问题，写错任何一条都会让「接通了但没声音 / 没画面」：
 *
 *   ① 🔴 **音频通话也必须有媒体元素**。远端声音唯一的出口就是它 —— 语音通话
 *      没有画面区，很容易顺手写成「没有 stage 就不渲染 video」，于是接得通、
 *      界面也对，就是听不见。所以没有 stage 时渲染一个不占位的 `<audio>`。
 *
 *   ② 🔴 `playsInline` 必须有。iOS Safari 缺了它，远端 video 会被系统接管成
 *      全屏播放器，来电界面整个消失、三个按钮点不到。
 *
 *   ③ 🔴 **不用 `src={url}`，用 `srcObject`，而且用 `ref` 回调挂**。媒体流是
 *      对象不是 URL；用回调而不是 `useEffect`，是因为元素在「ringing → 有声」
 *      这个切换里会**换位置**（从隐藏的 audio 换成 stage 里的 video），换位置
 *      就是重新挂载 —— `useEffect` 的依赖没变就不会再跑，新元素上永远没有
 *      `srcObject`。回调 ref 在每次挂载时都会拿到新元素。
 *
 * 画面显示判据：**远端真的来了视频轨**（`remoteHasVideo`，来自
 * `stream.getVideoTracks()`），不用 `mediaType === 'video'` 预判 ——
 * 对方可能拒了摄像头，也可能中途关掉；反过来语音通话也可能意外收到视频轨。
 */
import { useCallback, useEffect } from 'react';
import type { ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { useCall } from './CallProvider';
import { TERMINAL_DWELL_MS, isTerminal, terminalText } from './callMachine';
import type { CallSnapshot } from './callMachine';

/** 头像里的那个字：昵称首字符（空昵称兜底成「?」）。 */
function initialOf(name: string): string {
  const n = (name || '').trim();
  return n.length > 0 ? n.slice(0, 1) : '?';
}

/** 状态行（非终态；终态走 `terminalText()`）。 */
function statusLine(s: CallSnapshot): string {
  switch (s.phase) {
    case 'preparing':
      // 这一句专指「麦克风还没到手」，绝不能写成「正在呼叫」——
      // 权限没给时用户会以为是对方不接。
      return '正在获取麦克风…';
    case 'calling':
      return s.ringAck ? '对方已收到，等待接听' : '正在呼叫…';
    case 'ringing':
      return s.mediaType === 'video' ? '邀请你视频通话' : '邀请你语音通话';
    case 'connected':
      return '已接通';
    case 'active':
      return '通话中';
    default:
      return terminalText(s);
  }
}

/**
 * 画面区里那句提示。**只在没有远端视频轨时显示**（有轨就是画面，不叠字）。
 *
 * 三个分支的理由：
 *   · 有流但没视频轨 → 对方关了摄像头（**不是**「连接中」，说「连接中」会让人一直等）；
 *   · 没流且通话已结束 → 空串：终态那 3 秒里写「视频连接中…」是在说假话，
 *     而且会盖住下面那句真正的终态文案；
 *   · 其余 → 确实还在连。
 */
function stageHint(s: CallSnapshot, hasStream: boolean): string {
  if (hasStream) return '对方未开启摄像头';
  if (isTerminal(s.phase)) return '';
  return '视频连接中…';
}

/**
 * 把 MediaStream 挂到 `<video>` / `<audio>` 上（回调 ref，见文件头 ③）。
 *
 * `muted` 的元素（本地小窗）不需要 `play()` 的手势豁免；远端元素必须有声音，
 * 而 `play()` 在部分内核上会返回一个被拒绝的 Promise（自动播放策略）——
 * 那一次拒绝**不**改变任何状态：流已经挂上了，用户点一下界面就会响。
 */
function attachStream(stream: MediaStream | null) {
  return (el: HTMLMediaElement | null): void => {
    if (!el) return;
    if (el.srcObject !== stream) el.srcObject = stream;
    if (!stream) return;
    try {
      const p = el.play();
      if (p && typeof p.catch === 'function') p.catch(() => {});
    } catch {
      /* 老内核的 play() 直接抛：同上，不阻断任何东西 */
    }
  };
}

function PhoneIcon({ hangup }: { hangup?: boolean }) {
  return (
    <svg
      width="24"
      height="24"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.9"
      strokeLinecap="round"
      strokeLinejoin="round"
      style={hangup ? { transform: 'rotate(135deg)' } : undefined}
      aria-hidden="true"
    >
      <path d="M6.6 3.8h3l1.5 4-2 1.3a11.5 11.5 0 0 0 5.8 5.8l1.3-2 4 1.5v3a2 2 0 0 1-2.2 2A17.5 17.5 0 0 1 4.6 6a2 2 0 0 1 2-2.2z" />
    </svg>
  );
}


function MicIcon({ off }: { off?: boolean }) {
  return (
    <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <rect x="9" y="2.5" width="6" height="11" rx="3" />
      <path d="M5.5 11a6.5 6.5 0 0 0 13 0" />
      <path d="M12 17.5V21" />
      {off ? <path d="M4 3l16 18" /> : null}
    </svg>
  );
}

function CamIcon({ off }: { off?: boolean }) {
  return (
    <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <rect x="2.5" y="6" width="12" height="12" rx="2.5" />
      <path d="M14.5 11l7-3.5v9L14.5 13" />
      {off ? <path d="M4 3l16 18" /> : null}
    </svg>
  );
}

/** 控件按钮。`tone` 决定配色语义：接通/主操作是绿，挂断/拒绝是红，其余是半透明。 */
function CallButton(props: {
  label: string;
  tone: 'green' | 'red' | 'ghost';
  on: boolean;
  onClick: () => void;
  icon: ReactNode;
}) {
  return (
    <button
      type="button"
      className={`call-btn call-btn--${props.tone}${props.on ? ' is-on' : ''}`}
      aria-label={props.label}
      aria-pressed={props.on || undefined}
      onClick={props.onClick}
    >
      <span className="call-btn-icon">{props.icon}</span>
      <span className="call-btn-label">{props.label}</span>
    </button>
  );
}

export function CallOverlay() {
  const { state, dispatch, remoteStream, remoteHasVideo, localStream, mediaWarning } = useCall();
  const terminal = isTerminal(state.phase);

  // 媒体元素的 ref 回调：依赖只有 stream 本身，其它状态变化不需要重新挂流。
  const attachRemote = useCallback(attachStream(remoteStream), [remoteStream]);
  const attachLocal = useCallback(attachStream(localStream), [localStream]);

  // 终态驻留 3 秒后收起（PRD T21 / callMachine.TERMINAL_DWELL_MS）。
  //
  // 🔴 这是本文件**唯一**的定时器，而且它不是状态机的定时器：`timersFor()` 里的
  // 30s / ICE 15s / 媒体看门狗都归 CallProvider（`armTimer`），这里只负责
  // 「把已经结束的通话从屏幕上收走」，否则一个 ended 的黑色遮罩会永远盖在手机上。
  // 两个定时器职责不同，所以它们**不共用**句柄，也不许合并。
  useEffect(() => {
    if (!terminal) return;
    const id = window.setTimeout(() => {
      dispatch({ type: 'local/close-after-terminal' });
    }, TERMINAL_DWELL_MS);
    return () => window.clearTimeout(id);
  }, [terminal, dispatch]);

  // idle 不渲染任何东西（也不 portal）。
  if (state.phase === 'idle') return null;

  const isVideo = state.mediaType === 'video';
  const name = state.peerName || '未知联系人';
  /**
   * 画面区只在**视频通话、且不在振铃**时出现（振铃时是来电页，微信也是这个形态）。
   *
   * ⚠️ 这个变量只决定「有没有那块区域」，**不**决定「有没有画面」：
   * 画面由 `remoteHasVideo` 决定（见文件头）。两者混用就会在「视频通话但对方
   * 关了摄像头」时留一块黑，而不是显示头像。
   */
  const showStage = isVideo && state.phase !== 'ringing';

  return createPortal(
    <div className="call-layer" data-phase={state.phase} data-role={state.role ?? ''} data-media={state.mediaType ?? ''}>
      <div className="call-card" role="dialog" aria-modal="true" aria-label={`与 ${name} 的通话`}>
        <div className="call-head">
          <div className="call-avatar" aria-hidden="true">
            {initialOf(name)}
          </div>
          <div className="call-name">{name}</div>
          <div className="call-status">{statusLine(state)}</div>
          {/* 终态文案已经由 `terminalText()` 把 `note` 折叠进去了（它优先返回 note），
              这里只补一句 `terminalText()` 不管的：摄像头降级。 */}
          {isVideo && state.cameraUnavailable ? (
            <div className="call-note">摄像头不可用，将以语音方式接通</div>
          ) : null}
          {/* 媒体看门狗的提示。**只是提示**：它不迁移状态、不挂断电话，
              唯一的作用是把「接通了却没人听得见」说出来，而不是让人对着
              一块「通话中」的界面反复「喂？」。 */}
          {mediaWarning ? <div className="call-note">{mediaWarning}</div> : null}
        </div>

        {/* 画面区（视频通话）。远端轨真的到了才是画面，否则是提示文案。
            `.call-stage` 现在需要 `position: relative`（远端 video 绝对铺满、
            本地小窗绝对定位），这条 CSS 由负责人合并，见交付说明。 */}
        {showStage ? (
          <div className="call-stage">
            {remoteStream ? (
              // 远端的**声音**也走这个元素（视频通话没有第二个出口）。
              <video className="call-video" ref={attachRemote} autoPlay playsInline />
            ) : null}
            {remoteHasVideo ? null : (
              <span className="call-stage-hint">{stageHint(state, remoteStream !== null)}</span>
            )}
            {/* 本地小窗：镜像（CSS `transform: scaleX(-1)`），并且**必须 muted**，
                否则自己的声音会从自己的扬声器回来，听起来像回声/啸叫。 */}
            {localStream ? <video className="call-preview" ref={attachLocal} muted autoPlay playsInline /> : null}
          </div>
        ) : null}

        {/* 🔴 音频通话（以及视频通话的振铃阶段）：远端声音唯一的出口。
            没有它，语音通话接得通、界面全对，就是**听不见** —— 而且这个错
            在任何「界面截图」型的验收里都看不出来。 */}
        {!showStage && remoteStream ? <audio ref={attachRemote} autoPlay playsInline /> : null}

        <div className="call-actions">
          {state.phase === 'ringing' ? (
            <>
              <CallButton
                label="拒绝"
                tone="red"
                on={false}
                onClick={() => dispatch({ type: 'local/reject', busy: false })}
                icon={<PhoneIcon hangup />}
              />
              <CallButton
                label="接听"
                tone="green"
                on={false}
                onClick={() => dispatch({ type: 'local/accept' })}
                icon={<PhoneIcon />}
              />
            </>
          ) : null}

          {state.phase === 'preparing' || state.phase === 'calling' ? (
            <CallButton
              label="取消"
              tone="red"
              on={false}
              onClick={() => dispatch({ type: 'local/cancel' })}
              icon={<PhoneIcon hangup />}
            />
          ) : null}

          {state.phase === 'connected' || state.phase === 'active' ? (
            <>
              <CallButton
                label={state.muted ? '取消静音' : '静音'}
                tone={state.muted ? 'green' : 'ghost'}
                on={state.muted}
                onClick={() => dispatch({ type: 'local/toggle-mute', muted: !state.muted })}
                icon={<MicIcon off={state.muted} />}
              />
              {isVideo && !state.cameraUnavailable ? (
                <CallButton
                  label={state.camOff ? '开摄像头' : '关摄像头'}
                  tone={state.camOff ? 'green' : 'ghost'}
                  on={state.camOff}
                  onClick={() => dispatch({ type: 'local/toggle-cam', off: !state.camOff })}
                  icon={<CamIcon off={state.camOff} />}
                />
              ) : null}
              <CallButton
                label="挂断"
                tone="red"
                on={false}
                onClick={() => dispatch({ type: 'local/hangup' })}
                icon={<PhoneIcon hangup />}
              />
            </>
          ) : null}

          {/* 终态本来 3 秒后自己收；这个按钮是「定时器万一没跑」时的逃生门，
              没有它的话手机上会剩一块点不动的黑屏。 */}
          {terminal ? (
            <button
              type="button"
              className="call-close"
              onClick={() => dispatch({ type: 'local/close-after-terminal' })}
            >
              关闭
            </button>
          ) : null}
        </div>
      </div>
    </div>,
    document.body,
  );
}
