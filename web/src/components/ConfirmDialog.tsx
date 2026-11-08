// 通用确认弹窗：遮罩点击取消；对话框内容通过 children 扩展（如二次确认输入框）。
//
// 同样走 portal 挂到 body：下拉刷新容器 .ptr-body 带 `will-change: transform`，
// 会给后代建立包含块，`position: fixed` 的遮罩会退化成相对它定位（只盖住半屏）。
import type { ReactNode } from 'react';
import { createPortal } from 'react-dom';

export interface ConfirmDialogProps {
  open: boolean;
  title?: string;
  message?: string;
  confirmText?: string;
  cancelText?: string;
  danger?: boolean;
  onConfirm: () => void;
  onCancel: () => void;
  children?: ReactNode;
}

export function ConfirmDialog({
  open,
  title,
  message,
  confirmText,
  cancelText,
  danger,
  onConfirm,
  onCancel,
  children,
}: ConfirmDialogProps) {
  if (!open) return null;
  return createPortal(
    <div className="dialog-mask" onClick={onCancel}>
      <div className="dialog" onClick={(e) => e.stopPropagation()} role="dialog" aria-modal="true">
        {title && <div className="dialog-title">{title}</div>}
        {message && <div className="dialog-msg">{message}</div>}
        {children}
        <div className="dialog-actions">
          <button type="button" className="dialog-cancel" onClick={onCancel}>
            {cancelText ?? '取消'}
          </button>
          <button
            type="button"
            className={`dialog-confirm ${danger ? 'danger' : ''}`}
            onClick={onConfirm}
          >
            {confirmText ?? '确定'}
          </button>
        </div>
      </div>
    </div>,
    document.body,
  );
}
