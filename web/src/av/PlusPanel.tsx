/**
 * 聊天输入栏右侧「+」面板（v0.41.0）。
 *
 * 形态照微信：**4 列网格**，每格是 56×56 圆角方形图标饼 + 下方 11px 小字。
 * 面板占的位置与表情面板**同一块**（输入法/表情/+ 三者轮流占这块空间），
 * 所以两者互斥 —— 由调用方（`ChatWindowPage`）保证「开一个就关另一个」。
 *
 * ── 只放 4 个真有的功能，宁可留空也不放假格子 ────────────────
 * 微信的 + 面板是两行八格：相册 / 拍摄 / 视频通话 / 位置 / 红包 / 转账 /
 * 语音输入 / 收藏。本产品**只有前两个和两个通话**是真能用的，其余五个
 * （位置 / 红包 / 转账 / 语音输入 / 收藏）在这个版本里没有对应能力。
 * 摆上去就是骗用户点：点了什么都不发生，用户会以为是 bug，然后反复点。
 * 所以这里**只渲染 4 格**，一行排满，布局形态与微信一致（4 列、图标饼尺寸、
 * 字号、间距都按微信），格数按能力。等功能真做了再往上加格子，
 * 加的时候不用改布局 —— 网格会自动换行。
 *
 * ── 能力判定只问 `useAvCapability()` 的输出 ────────────────────
 *   · `cap === null`（群聊 / 还没解析出对端）→ 整个格子不渲染
 *   · `cap.hidden`（非安全上下文 / 内核不支持 / 服务端关开关）→ 整个格子不渲染
 *   · `cap.kind === 'no'`（权限被拒 / 无设备）→ 渲染但灰着，**仍然可点**：
 *     点了把 `cap.text` 说清楚。静默禁用会让用户以为是自己手机坏了。
 *   · 通话进行中（`callBusy`）→ 两格真 `disabled`（点了也没有意义：
 *     状态机对非 idle 的 `local/prepare` 是空操作）。
 * 这套判据与「发送语音消息」入口、能力探测页是**同一份输出**（ARCH-AV §2.8.4
 * 第 3 条：入口按钮与探测页不允许各算一遍）。
 */
import type { ReactNode } from 'react';
import type { MediaType } from './callMachine';
import type { AvCapability } from './pipeline';

export interface PlusPanelProps {
  /** 相册：走既有的 `fileRef`（`accept="image/*"`，选完即压缩上传）。 */
  onPickAlbum: () => void;
  /** 拍摄：独立 input（`accept="image/*" capture="environment"`，直接起相机）。 */
  onTakePhoto: () => void;
  /** 语音通话能力；`null` = 本会话没有这一格（群聊 / 对端未解析）。 */
  voiceCall: AvCapability | null;
  /** 视频通话能力；`null` = 同上。 */
  videoCall: AvCapability | null;
  /** 通话进行中：两个通话格 disabled。 */
  callBusy: boolean;
  /** 发起通话（`audio` / `video`）。 */
  onCall: (mediaType: MediaType) => void;
  /** 能力不可用时的说明（复用聊天页那个一闪而过的 toast）。 */
  onHint: (msg: string) => void;
}

export function PlusPanel({
  onPickAlbum,
  onTakePhoto,
  voiceCall,
  videoCall,
  callBusy,
  onCall,
  onHint,
}: PlusPanelProps) {
  const photoIcon = (
    <svg
      width="24"
      height="24"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.8"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <rect x="3" y="4" width="18" height="16" rx="2" />
      <circle cx="9" cy="10" r="2" />
      <path d="M21 16l-5-5L5 20" />
    </svg>
  );

  const cameraIcon = (
    <svg
      width="24"
      height="24"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.8"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d="M3 8.5A2.5 2.5 0 0 1 5.5 6h1.7l1.3-2h6l1.3 2h1.7A2.5 2.5 0 0 1 21 8.5v9A2.5 2.5 0 0 1 18.5 20h-13A2.5 2.5 0 0 1 3 17.5z" />
      <circle cx="12" cy="13" r="3.5" />
    </svg>
  );

  const phoneIcon = (
    <svg
      width="24"
      height="24"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.8"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d="M6.6 3.8h3l1.5 4-2 1.3a11.5 11.5 0 0 0 5.8 5.8l1.3-2 4 1.5v3a2 2 0 0 1-2.2 2A17.5 17.5 0 0 1 4.6 6a2 2 0 0 1 2-2.2z" />
    </svg>
  );

  const videoIcon = (
    <svg
      width="24"
      height="24"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.8"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <rect x="2.5" y="6" width="12" height="12" rx="2.5" />
      <path d="M14.5 11l7-3.5v9L14.5 13" />
    </svg>
  );

  /**
   * 一格。`off` 只上 `aria-disabled`（仍然可点，点了说原因）；
   * `disabled` 才是真 disabled（通话进行中）。
   */
  function renderCell(
    key: string,
    label: string,
    icon: ReactNode,
    onClick: () => void,
    opts: { off?: boolean; disabled?: boolean; hint?: string } = {},
  ): ReactNode {
    const off = opts.off === true;
    const disabled = opts.disabled === true;
    const reason = opts.hint || `${label}不可用`;
    return (
      <button
        key={key}
        type="button"
        className={`plus-cell${off ? ' plus-cell--off' : ''}`}
        aria-label={off ? reason : disabled ? `${label}（通话进行中）` : label}
        aria-disabled={off || disabled}
        title={off ? reason : disabled ? '通话进行中' : label}
        disabled={disabled}
        onClick={onClick}
      >
        <span className="plus-cell-icon">{icon}</span>
        <span className="plus-cell-label">{label}</span>
      </button>
    );
  }

  /** 通话格：`null` / `hidden` → 不渲染；`kind === 'no'` → 灰着可点。 */
  function renderCall(
    key: string,
    label: string,
    icon: ReactNode,
    cap: AvCapability | null,
    mediaType: MediaType,
  ): ReactNode {
    if (!cap || cap.hidden) return null;
    const off = cap.kind === 'no';
    return renderCell(
      key,
      label,
      icon,
      () => {
        if (off) {
          onHint(cap.text || `${label}不可用`);
          return;
        }
        onCall(mediaType);
      },
      { off, disabled: callBusy, hint: cap.text },
    );
  }

  return (
    <div className="plus-panel">
      <div className="plus-grid">
        {renderCell('album', '相册', photoIcon, onPickAlbum)}
        {renderCell('camera', '拍摄', cameraIcon, onTakePhoto)}
        {renderCall('voice-call', '语音通话', phoneIcon, voiceCall, 'audio')}
        {renderCall('video-call', '视频通话', videoIcon, videoCall, 'video')}
      </div>
    </div>
  );
}
