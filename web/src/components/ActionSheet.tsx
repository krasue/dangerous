// 通用底部动作面板 —— 长按菜单的载体（v0.13.0）。
//
// 为什么要单独做一个：长按消息、长按会话、长按群成员三个场景都要「弹出一列操作」。
// 各写一套浮层的结果是三种关闭逻辑（点空白、Esc、滚动时该不该关）和三种动画，
// 而且每加一个功能就要再改一次。这里统一收口，后面加动作只是往 actions 里加一项。
//
// 三个必须处理好的细节：
//   1. 长按触发的 click 会继续派发到原元素（点开图片、进会话）——调用方用
//      useLongPress().consume() 在自己的 onClick 里挡掉；
//   2. 同一瞬间的 click 也可能落在刚铺开的遮罩上，把面板立刻关掉 ——
//      这里对「打开后 350ms 内的遮罩点击」直接忽略；
//   3. 手机刘海屏底部安全区要留出来，否则最后一项会被小白条压住。
//
// 🔴 必须挂到 document.body（portal）：下拉刷新容器 .ptr-body 上有
//   `will-change: transform`（哪怕当前 transform 是单位矩阵），
//   它会给所有后代建立**包含块** ⇒ `position: fixed` 的遮罩退化成相对它定位。
//   表现为「面板跑到页面顶部、上半截被裁掉、遮罩只盖住半屏」。
//   v0.13.0 首版就栽在这里，只有真截图才看得出来。
import type { ReactNode } from 'react';
import { useEffect, useRef } from 'react';
import { createPortal } from 'react-dom';

export interface SheetAction {
  key: string;
  label: string;
  /** 右侧灰色补充说明，例如「2 分钟内可撤回」。 */
  hint?: string;
  danger?: boolean;
  disabled?: boolean;
  onSelect: () => void;
}

export interface ActionSheetProps {
  open: boolean;
  title?: string;
  actions: SheetAction[];
  onClose: () => void;
  /** 面板底部的自定义内容（例如「取消」之外的说明）。 */
  children?: ReactNode;
}

export function ActionSheet({ open, title, actions, onClose, children }: ActionSheetProps) {
  const openedAtRef = useRef(0);

  // 只依赖 open：如果把 onClose 也放进依赖，父组件每次重渲染（来一条消息就会）
  // 都会重置 openedAt，下面那个 350ms 的防误触窗口就会被无限延长 ——
  // 表现为「点遮罩关不掉面板」。
  useEffect(() => {
    if (open) openedAtRef.current = Date.now();
  }, [open]);

  useEffect(() => {
    if (!open) return undefined;
    function onKey(e: KeyboardEvent) {
      if (e.key === 'Escape') onClose();
    }
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [open, onClose]);

  if (!open) return null;

  function onMaskClick() {
    // 长按松手时产生的 click 可能正好打在遮罩上：刚打开就忽略。
    if (Date.now() - openedAtRef.current < 350) return;
    onClose();
  }

  return createPortal(
    <div className="sheet-mask" onClick={onMaskClick}>
      <div
        className="sheet"
        role="dialog"
        aria-modal="true"
        onClick={(e) => e.stopPropagation()}
      >
        {title && <div className="sheet-title">{title}</div>}
        <div className="sheet-list">
          {actions.map((a) => (
            <button
              type="button"
              key={a.key}
              className={`sheet-item${a.danger ? ' sheet-item--danger' : ''}`}
              disabled={a.disabled}
              onClick={() => {
                onClose();
                a.onSelect();
              }}
            >
              <span className="sheet-item-label">{a.label}</span>
              {a.hint && <span className="sheet-item-hint">{a.hint}</span>}
            </button>
          ))}
        </div>
        {children}
        <button type="button" className="sheet-cancel" onClick={onClose}>
          取消
        </button>
      </div>
    </div>,
    document.body,
  );
}
