// 管理后台 / 群管理用的线性图标（v0.12.0）。
// 统一 24 网格、1.7 描边、圆头圆角，尺寸交给 CSS（.ui-ico svg / .rm-new svg）控制。
// 只画真正用得上的几个，不铺一整套图标库 —— 缺图标的按钮不如没有按钮。
import type { ReactNode } from 'react';

type P = { size?: number };

function Svg({ size = 17, children }: P & { children: ReactNode }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.7"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      {children}
    </svg>
  );
}

/** 用户管理。 */
export function IconUsers(p: P) {
  return (
    <Svg {...p}>
      <circle cx="9" cy="8.2" r="3.4" />
      <path d="M3.4 20c0-3.2 2.5-5.4 5.6-5.4S14.6 16.8 14.6 20" />
      <path d="M16.2 5.2a3.2 3.2 0 0 1 0 6.2" />
      <path d="M17.4 14.9c2 .6 3.3 2.3 3.3 4.4" />
    </Svg>
  );
}

/** 禁言（喇叭划掉）。 */
export function IconMute(p: P) {
  return (
    <Svg {...p}>
      <path d="M4.5 9.6h2.6L12 5.8v12.4L7.1 14.4H4.5z" />
      <path d="M16 9.4l4.2 5.2M20.2 9.4L16 14.6" />
    </Svg>
  );
}

/** 敏感词库（标签）。 */
export function IconTerms(p: P) {
  return (
    <Svg {...p}>
      <path d="M11.3 3.6H5.2a1.6 1.6 0 0 0-1.6 1.6v6.1L11 18.9a1.6 1.6 0 0 0 2.3 0l5.6-5.6a1.6 1.6 0 0 0 0-2.3z" />
      <circle cx="8.2" cy="8.2" r="1.3" />
    </Svg>
  );
}

/** 操作日志（清单）。 */
export function IconLog(p: P) {
  return (
    <Svg {...p}>
      <path d="M5 4.6h9.5L19 9.1V19a1.4 1.4 0 0 1-1.4 1.4H5A1.4 1.4 0 0 1 3.6 19V6A1.4 1.4 0 0 1 5 4.6z" />
      <path d="M14 4.8V9.4h4.6" />
      <path d="M7 12.6h6M7 16.2h4.2" />
    </Svg>
  );
}

/** 角色（盾）。 */
export function IconShield(p: P) {
  return (
    <Svg {...p}>
      <path d="M12 3.4l6.4 2.3v5.5c0 4-2.7 7.3-6.4 8.4-3.7-1.1-6.4-4.4-6.4-8.4V5.7z" />
      <path d="M9.4 11.9l1.9 1.9 3.4-3.6" />
    </Svg>
  );
}

/** 新建（加号）。 */
export function IconPlus(p: P) {
  return (
    <Svg {...p}>
      <path d="M12 5.2v13.6M5.2 12h13.6" />
    </Svg>
  );
}

/** 换头像（相机）。 */
export function IconCam(p: P) {
  return (
    <Svg {...p}>
      <path d="M3.4 8.6h3.2l1.2-2h8.4l1.2 2h3.2v10.8H3.4z" />
      <circle cx="12" cy="13.6" r="3.1" />
    </Svg>
  );
}

/** 群（两个人）。 */
export function IconGroup(p: P) {
  return (
    <Svg {...p}>
      <circle cx="8.6" cy="9" r="3" />
      <path d="M3.4 19.4c0-2.9 2.3-4.9 5.2-4.9s5.2 2 5.2 4.9" />
      <circle cx="16.6" cy="10.2" r="2.4" />
      <path d="M15.4 14.6c2.9-.5 5.2 1.4 5.2 4.2" />
    </Svg>
  );
}

/** 聊天（气泡）。 */
export function IconChat(p: P) {
  return (
    <Svg {...p}>
      <path d="M20.4 11.6a8 8 0 0 1-11.7 7.1L4 20.2l1.6-4.4A8 8 0 1 1 20.4 11.6z" />
      <path d="M8.6 11.4h.01M12 11.4h.01M15.4 11.4h.01" />
    </Svg>
  );
}

/** 邀请（人 + 加号）。 */
export function IconInvite(p: P) {
  return (
    <Svg {...p}>
      <circle cx="9.6" cy="8.6" r="3.4" />
      <path d="M3.6 19.6c0-3.1 2.7-5.4 6-5.4 1.3 0 2.5.3 3.4.9" />
      <path d="M17.4 12.6v5.8M14.5 15.5h5.8" />
    </Svg>
  );
}

/** 编辑（笔）。 */
export function IconEdit(p: P) {
  return (
    <Svg {...p}>
      <path d="M4.4 19.6l.9-3.9L16 5a2 2 0 0 1 2.8 0l.3.3a2 2 0 0 1 0 2.8L8.3 18.7z" />
      <path d="M14.6 6.4l3 3" />
    </Svg>
  );
}

/** 联邦节点（三个互连的点，象征多台服务器组成一张网）。 */
export function IconNodes(p: P) {
  return (
    <Svg {...p}>
      <circle cx="12" cy="5.6" r="2.6" />
      <circle cx="5.2" cy="17.4" r="2.6" />
      <circle cx="18.8" cy="17.4" r="2.6" />
      <path d="M10.4 7.9L6.8 15M13.6 7.9l3.6 7.1M7.8 17.4h8.4" />
    </Svg>
  );
}

