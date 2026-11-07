// 下拉回弹 / 下拉刷新容器（v0.9.0）。
//
// 为什么自己写：安卓 Chrome 默认没有橡皮筋，iOS 的橡皮筋又会和页面内滚动链打架；
// 微信那套手感是「内容跟手下移 + 阻尼 + 松手弹回」，只能自己实现。
//
// 行为约定：
// - 只在滚动容器处于顶部（scrollTop <= 0）且单指竖向下拉时接管；
// - 下拉位移带阻尼（0.45），最大 96px，超过 64px 视为「松手刷新」；
// - 传了 onRefresh 才出现刷新态；没传就只是纯回弹（发现 / 我 这两个 Tab 没有可刷新的数据源，
//   不做假转圈）；
// - touchmove 必须用非 passive 监听才能 preventDefault，React 的合成事件在根节点是 passive 的，
//   所以这里直接 addEventListener。
import { useEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';

export interface PullToRefreshProps {
  /** 松手且越过阈值时调用；不传则只做回弹，不触发刷新。 */
  onRefresh?: () => Promise<unknown> | unknown;
  children: ReactNode;
  /** 是否禁用（例如外层正在展示空态）。 */
  disabled?: boolean;
}

/** 触发刷新的下拉距离（px，已含阻尼）。 */
const THRESHOLD = 64;
/** 最大下拉距离（px）。 */
const MAX_PULL = 96;
/** 阻尼系数：手指移动 100px，内容只下移 45px。 */
const DAMPING = 0.45;

export function PullToRefresh({ onRefresh, children, disabled }: PullToRefreshProps) {
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const [pull, setPull] = useState(0);
  const [refreshing, setRefreshing] = useState(false);

  // 事件里要读最新值，state 在闭包里会过期，用 ref 镜像。
  const pullRef = useRef(0);
  const refreshingRef = useRef(false);
  const disabledRef = useRef(false);
  const onRefreshRef = useRef(onRefresh);
  const gesture = useRef({ startY: 0, active: false, pulling: false, pointerId: -1 });

  pullRef.current = pull;
  refreshingRef.current = refreshing;
  disabledRef.current = Boolean(disabled);
  onRefreshRef.current = onRefresh;

  useEffect(() => {
    const el = wrapRef.current;
    if (!el) return undefined;
    // 真正的滚动容器是外层 .content（.content-inner 与 .ptr 自身都不滚动）。
    const scroller = el.closest('.content') as HTMLElement | null;

    function reset(): void {
      gesture.current.active = false;
      gesture.current.pulling = false;
      setPull(0);
    }

    function onStart(e: TouchEvent): void {
      if (disabledRef.current || refreshingRef.current) return;
      if (e.touches.length !== 1) return;
      // 不在顶部就不要接管，否则会把正常上滑翻页弄坏。
      if (scroller && scroller.scrollTop > 0) return;
      gesture.current.startY = e.touches[0].clientY;
      gesture.current.active = true;
      gesture.current.pulling = false;
    }

    function onMove(e: TouchEvent): void {
      if (!gesture.current.active || disabledRef.current) return;
      const dy = e.touches[0].clientY - gesture.current.startY;
      if (dy <= 0) {
        // 往上滑 = 用户想正常滚动，立刻交还控制权。
        if (gesture.current.pulling) {
          gesture.current.pulling = false;
          setPull(0);
        }
        gesture.current.active = false;
        return;
      }
      if (scroller && scroller.scrollTop > 0) {
        reset();
        return;
      }
      gesture.current.pulling = true;
      if (e.cancelable) e.preventDefault();
      setPull(Math.min(MAX_PULL, dy * DAMPING));
    }

    function onEnd(): void {
      if (!gesture.current.active) return;
      const shouldRefresh =
        gesture.current.pulling && pullRef.current >= THRESHOLD && Boolean(onRefreshRef.current);
      gesture.current.active = false;
      gesture.current.pulling = false;
      if (!shouldRefresh) {
        setPull(0);
        return;
      }
      setRefreshing(true);
      setPull(THRESHOLD);
      Promise.resolve(onRefreshRef.current?.())
        .catch(() => {
          /* 刷新失败不打断手势，下次下拉再来 */
        })
        .finally(() => {
          setRefreshing(false);
          setPull(0);
        });
    }

    el.addEventListener('touchstart', onStart, { passive: true });
    el.addEventListener('touchmove', onMove, { passive: false });
    el.addEventListener('touchend', onEnd);
    el.addEventListener('touchcancel', onEnd);
    return () => {
      el.removeEventListener('touchstart', onStart);
      el.removeEventListener('touchmove', onMove);
      el.removeEventListener('touchend', onEnd);
      el.removeEventListener('touchcancel', onEnd);
    };
    // onRefresh 走 ref 读取，不进依赖：否则父组件每次渲染都会重挂监听。
  }, []);

  const ready = pull >= THRESHOLD;
  const label = refreshing ? '正在刷新…' : ready ? '松手刷新' : '下拉刷新';

  return (
    <div className="ptr" ref={wrapRef}>
      <div
        className="ptr-indicator"
        data-state={refreshing ? 'refreshing' : ready ? 'ready' : 'idle'}
        style={{ height: pull, opacity: pull > 4 || refreshing ? 1 : 0 }}
        aria-hidden={pull === 0 && !refreshing}
      >
        <span className="ptr-arrow" aria-hidden="true">
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
            <path d="M12 5v14M6 13l6 6 6-6" />
          </svg>
        </span>
        {onRefresh && <span className="ptr-label">{label}</span>}
      </div>
      <div
        className={`ptr-body ${pull > 0 || refreshing ? 'ptr-body--pulling' : ''}`}
        style={{ transform: `translate3d(0, ${pull}px, 0)` }}
      >
        {children}
      </div>
    </div>
  );
}

export default PullToRefresh;
