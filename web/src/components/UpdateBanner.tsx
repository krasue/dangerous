// 全局更新横幅（v0.44.0）。
//
// 出现在页面顶部的一条窄条：
//   「有新版本 v0.44.0，点此刷新」 + 一个 ✕。
//
// 三条硬约束（写进注释是因为它们看起来都可以「优化」，实际都不能）：
//
//   1. 🔴 **portal 到 `document.body`**。横幅是 `position: fixed`，而它上层的
//      `.ptr-body { will-change: transform }`（styles.css:306）会为后代 fixed 元素
//      创建包含块 —— 不 portal 的话「页面顶部」会变成「列表栏顶部」，安卓上还会
//      跟着下拉刷新的位移漂。
//   2. **绝不阻塞**：不自动跳转、不自动 reload、不抢焦点（不 autofocus、不加
//      tabIndex）、不改布局高度。用 fixed 浮层而不是文档流里的元素，就是为了
//      避免「横幅出现在打字中途 → 聊天输入框被顶下去」。代价是它会盖住顶栏
//      一条 36px 的高度，用户点 ✕ 就消失；这是刻意的取舍（底部会盖输入框，更糟）。
//   3. **关闭 = 本次会话不再显示**，状态落 sessionStorage（见 update-banner.ts）。
//
// 点击走的是与「我 → 检查更新 → 立即更新」完全相同的实现（update-reload.ts），
// 不复制粘贴第二份。
import { useState } from 'react';
import { createPortal } from 'react-dom';
import { applyUpdateAndReload } from '../update-reload';
import { browserSessionStorage, dismissUpdateBanner, shouldShowUpdateBanner } from '../update-banner';
import type { VersionSnapshot } from '../version';

interface UpdateBannerProps {
  /** MainLayout 的自动检查结果；null = 还没检查或检查失败（此时不显示）。 */
  snapshot: VersionSnapshot | null;
}

declare global {
  interface Window {
    /**
     * 「这个 bundle 自带全局更新横幅」（v0.44.0）。
     *
     * 读它的是 `web/index.html` 里那段内联版本哨兵：哨兵是为**旧 bundle** 准备的
     * （旧代码里没有本组件），一旦本文件被打进包里，哨兵就该彻底沉默，否则同一条
     * 「有新版本」会同时出现两遍（一条绿色的 React 横幅 + 一条内联横幅）。
     *
     * 由下面的模块级赋值置位，而不是等组件挂载：即使本次检查没发现新版本、
     * 或用户已经关掉过横幅（sessionStorage），这个 bundle 也已经「接管」了这件事，
     * 哨兵不该越俎代庖。
     */
    __dangerousVersionBanner?: boolean;
  }
}

// 模块求值即声明接管（只需一次，且早于页面的 load 事件 —— 哨兵在 load 之后才跑）。
try {
  if (typeof window !== 'undefined') window.__dangerousVersionBanner = true;
} catch {
  // window 被代理 / 非浏览器环境：忽略。最坏情况是两套横幅都出现，不会白屏。
}

/** 关闭按钮里的叉号。用 SVG 而不是 × 字符：三条主题下粗细与居中都可控。 */
function CloseIcon() {
  return (
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true">
      <path d="M7 7l10 10M17 7L7 17" />
    </svg>
  );
}

export function UpdateBanner({ snapshot }: UpdateBannerProps) {
  // 本次渲染内「刚点过 ✕」：storage 写入可能失败（隐私模式），内存这份兜底。
  const [closed, setClosed] = useState(false);
  const [busy, setBusy] = useState(false);

  if (!snapshot || closed) return null;
  if (!shouldShowUpdateBanner(snapshot, browserSessionStorage())) return null;

  const serverVersion = snapshot.serverVersion;

  function handleClose() {
    setClosed(true);
    dismissUpdateBanner(browserSessionStorage());
  }

  function handleReload() {
    if (busy) return;
    setBusy(true);
    // applyUpdateAndReload 永不 reject；reload 生效后这个组件就不存在了。
    void applyUpdateAndReload().finally(() => {
      setBusy(false);
    });
  }

  return createPortal(
    <div className="upd-banner" role="status" aria-live="polite">
      <button type="button" className="upd-banner-hit" onClick={handleReload} disabled={busy}>
        有新版本 {serverVersion}，点此刷新
      </button>
      <button type="button" className="upd-banner-x" onClick={handleClose} aria-label="关闭更新提示" title="关闭">
        <CloseIcon />
      </button>
    </div>,
    document.body,
  );
}
