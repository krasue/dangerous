// 通用确认弹窗：遮罩点击取消；对话框内容通过 children 扩展（如二次确认输入框）。
import type { ReactNode } from 'react';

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
  return (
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
    </div>
  );
}
