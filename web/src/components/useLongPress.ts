// 长按手势（v0.13.0）。鼠标与触摸各绑一套：兼容下限是 iOS 11 / Android 5，
// 那一代 Safari 没有 PointerEvent，所以不能用 onPointerDown 统一处理。
//
// 用法：
//   const lp = useLongPress(() => setSheetOpen(true));
//   <div {...lp.handlers} onClick={(e) => { if (lp.consume()) return; ... }}>
//
// consume() 是必需的：长按松手之后浏览器仍会补一个 click，
// 不挡掉就会出现「长按弹出菜单的同时，图片查看器也被打开了」。
import { useRef } from 'react';
import type { MouseEvent, TouchEvent } from 'react';

const DEFAULT_DELAY_MS = 450;
/** 手指移动超过这个距离就判定为滚动，取消长按。 */
const MOVE_TOLERANCE_PX = 10;
/**
 * 长按触发后，`fired` 标记最多挂这么久就自动复位。
 *
 * 正常情况下松手会补一个 click，`consume()` 立刻把它清掉；
 * 但如果这次触摸因为滑动 / 被 preventDefault 而没生成 click，
 * 标记会一直挂着，把**下一次**正常点击吃掉一次。这是兜底。
 */
const FIRED_RESET_MS = 800;

export interface LongPressBinding {
  handlers: {
    onTouchStart: (e: TouchEvent) => void;
    onTouchMove: (e: TouchEvent) => void;
    onTouchEnd: () => void;
    onTouchCancel: () => void;
    onMouseDown: (e: MouseEvent) => void;
    onMouseUp: () => void;
    onMouseLeave: () => void;
    onContextMenu: (e: MouseEvent) => void;
  };
  /** 长按刚触发过 → true（并复位）。放在自己的 onClick 最前面。 */
  consume: () => boolean;
}

export function useLongPress(onLongPress: () => void, delay = DEFAULT_DELAY_MS): LongPressBinding {
  const timerRef = useRef<number | null>(null);
  const originRef = useRef<{ x: number; y: number } | null>(null);
  const firedRef = useRef(false);

  function clear() {
    if (timerRef.current != null) {
      window.clearTimeout(timerRef.current);
      timerRef.current = null;
    }
    originRef.current = null;
  }

  function arm(x: number, y: number) {
    clear();
    originRef.current = { x, y };
    timerRef.current = window.setTimeout(() => {
      timerRef.current = null;
      firedRef.current = true;
      window.setTimeout(() => {
        firedRef.current = false;
      }, FIRED_RESET_MS);
      onLongPress();
    }, delay);
  }

  function moved(x: number, y: number): boolean {
    const o = originRef.current;
    if (!o) return false;
    return Math.abs(x - o.x) > MOVE_TOLERANCE_PX || Math.abs(y - o.y) > MOVE_TOLERANCE_PX;
  }

  return {
    handlers: {
      onTouchStart: (e) => {
        const t = e.touches[0];
        if (!t) return;
        arm(t.clientX, t.clientY);
      },
      onTouchMove: (e) => {
        const t = e.touches[0];
        if (!t) return;
        if (moved(t.clientX, t.clientY)) clear();
      },
      onTouchEnd: clear,
      onTouchCancel: clear,
      onMouseDown: (e) => {
        // 只响应左键；右键走 contextmenu。
        if (e.button !== 0) return;
        arm(e.clientX, e.clientY);
      },
      onMouseUp: clear,
      onMouseLeave: clear,
      onContextMenu: (e) => {
        // 桌面右键 = 长按，顺便挡掉浏览器自带的文字选择菜单。
        e.preventDefault();
        clear();
        firedRef.current = true;
        onLongPress();
      },
    },
    consume: () => {
      if (!firedRef.current) return false;
      firedRef.current = false;
      return true;
    },
  };
}
