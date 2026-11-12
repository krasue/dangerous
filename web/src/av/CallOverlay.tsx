/**
 * 通话全屏界面（ARCH-AV §4.1 `CallOverlay.tsx`）。
 *
 * 这一笔**只做界面**，明确不含：`webrtc.ts`（对端连接）、`signal.ts`（信令上行）、
 * `media.ts`（采集）。三个按钮点了只 `dispatch` 本地动作 —— 状态机会如实改变
 * `muted` / `camOff`，所以按钮的按下态看得见，但**远端此时听不到任何声音**。
 * 「界面能不能看」和「通话能不能通」是两件事，混在一笔里就验不清是哪一半坏了。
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
 */
import { useEffect } from 'react';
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
  const { state, dispatch } = useCall();
  const terminal = isTerminal(state.phase);

  // 终态驻留 3 秒后收起（PRD T21 / callMachine.TERMINAL_DWELL_MS）。
  //
  // 🔴 这是本文件**唯一**的定时器，而且它不是状态机的定时器：`timersFor()` 里的
  // 30s / 15s / 看门狗都归 CallProvider（还没写）。这里只负责「把已经结束的通话
  // 从屏幕上收走」，否则一个 ended 的黑色遮罩会永远盖在手机上。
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
        </div>

        {/* 视频通话的画面区。这一笔没有媒体，所以只是一块留白 + 提示；
            接 webrtc 之后这里换成远端 <video>，DOM 位置不用再动。 */}
        {isVideo && state.phase !== 'ringing' ? (
          <div className="call-stage" aria-hidden="true">
            <span className="call-stage-hint">视频画面</span>
          </div>
        ) : null}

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
