/**
 * 头像裁剪器（v0.50.0）。
 *
 * 形态：全屏弹层，中间一个正方形视口，图片按 `cover` 铺满，可**拖动**选位置、
 * **双指 / 滑杆**缩放，点「完成」输出正方形 JPEG。不做「圆形裁剪框」——
 * 本站头像是 `border-radius: 4px` 的圆角方图（styles.css `.avatar`），
 * 用圆形遮罩反而会让用户以为裁掉的四角不会出现。
 *
 * ── 四条实现约束（每条都对应一个真实的坏结果）──────────────────
 *
 * 1. **先 `compressImage` 再裁剪**，不要直接拿原图当源。原因有三个：
 *    手机原图动辄 4000×3000，iOS 上一张大图的 canvas 操作极易 OOM；
 *    HEIC 在安卓/旧浏览器里根本解不出来（`compressImage` 里有 wasm 兜底）；
 *    EXIF 的竖拍方向只有经过 canvas 重编码才会被「烤」进像素里。
 *    归一化到长边 1280 之后，裁剪源最大也就 160 万像素，输出 512 是纯降采样。
 *
 * 2. **`position: fixed` 的弹层一律 portal 到 `document.body`**。`.ptr-body`
 *    带 `will-change: transform`，会给后代建立包含块，`fixed` 遮罩会退化成
 *    相对它定位（只盖住半屏）。这是本项目已经踩过的坑。
 *
 * 3. **指针优先、老内核退回 touch，两套不同时挂**。同一根手指会同时触发
 *    `pointerdown` 与 `touchstart`，两套都挂就等于把每次拖动记了两遍。
 *    项目下限是 iOS 11，而 iOS 11/12 没有 `PointerEvent`。
 *
 * 4. **`touch-action: none` 必须落在视口元素上**（见 styles.css `.crop-stage`），
 *    同时在 touchmove 里 `preventDefault`：iOS 11/12 对 `touch-action` 的支持
 *    不完整，只靠 CSS 的话，拖到一半会被页面滚动抢走手势。
 *
 * 几何全部走 `crop-geometry.ts` 的纯函数 —— 这里不自己再写一遍坐标换算。
 */
import { useCallback, useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { CompressError, compressImage } from '../upload';
import type { CompressOptions } from '../upload';
import { clampScale, cropGeometry, cropSourceRect } from '../crop-geometry';

/** 成品边长。服务端还会缩到 256，留 2 倍冗余给高清屏。 */
const OUTPUT_SIZE = 512;

/** 缩放区间：1 = 刚好铺满视口，4 倍足够把一张合影里的人单独框出来。 */
const MIN_SCALE = 1;
const MAX_SCALE = 4;

/**
 * 裁剪源归一化参数。
 *
 * `maxBytes` 给到 3MB 是刻意放宽的：这一步只是为了把源图变「小到能安全操作」，
 * 不是最终产物，压太狠会让用户裁出来的头像发糊。最终 120KB 的限制在
 * `uploadAvatar` 那一层照旧执行。
 */
const CROP_SOURCE_OPTIONS: CompressOptions = {
  maxEdge: 1280,
  maxBytes: 3 * 1024 * 1024,
  quality: 0.94,
  // 圆角方图不需要动图；而且服务端一定重编码成 JPEG，动图活不过去。
  preserveGif: false,
};

export interface AvatarCropperProps {
  /** 用户刚选中的原始文件。内部会先归一化，所以 HEIC / 大图都能接。 */
  source: Blob;
  title?: string;
  onCancel: () => void;
  /** 已裁好的正方形 JPEG（512×512），调用方负责再包成 File 上传。 */
  onConfirm: (blob: Blob) => void;
  /**
   * 解码 / 编码失败。给了就交给上层决定怎么兜底（例如「按原图上传」），
   * 不给自己在弹层里报一句红字就完事。
   */
  onError?: (err: unknown) => void;
}

interface Point {
  x: number;
  y: number;
}

interface CropView {
  scale: number;
  tx: number;
  ty: number;
}

/** 视口边长：跟着窗口走，但留出标题 / 滑杆 / 按钮的高度。 */
function stageEdge(): number {
  if (typeof window === 'undefined') return 280;
  const vw = window.innerWidth || 320;
  const vh = window.innerHeight || 568;
  const byWidth = vw - 56;
  // 标题 ~40 + 滑杆 ~56 + 按钮 ~64 + 上下内边距 ~40 = 200，再留一点呼吸感。
  const byHeight = vh - 240;
  return Math.max(160, Math.min(320, byWidth, byHeight));
}

/** 两点距离；不足两点返回 0。 */
function distanceOf(points: Map<number, Point>): number {
  const list: Point[] = [];
  points.forEach((p) => list.push(p));
  if (list.length < 2) return 0;
  const dx = list[0].x - list[1].x;
  const dy = list[0].y - list[1].y;
  return Math.sqrt(dx * dx + dy * dy);
}

/** 取「唯一剩下的那根手指」（用于双指松开一指后重新锚定拖动起点）。 */
function firstOf(points: Map<number, Point>): Point | null {
  let out: Point | null = null;
  points.forEach((p) => {
    if (!out) out = p;
  });
  return out;
}

/** 当前环境是否有 PointerEvent（iOS 11/12 没有）。 */
const HAS_POINTER_EVENT = typeof window !== 'undefined' && 'PointerEvent' in window;

export function AvatarCropper({ source, title, onCancel, onConfirm, onError }: AvatarCropperProps) {
  const [stage, setStage] = useState<number>(() => stageEdge());
  const [src, setSrc] = useState<string | null>(null);
  const [natural, setNatural] = useState<{ w: number; h: number } | null>(null);
  const [view, setViewState] = useState<CropView>({ scale: 1, tx: 0, ty: 0 });
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  const stageRef = useRef(stage);
  const naturalRef = useRef<{ w: number; h: number } | null>(null);
  const viewRef = useRef(view);
  const imgRef = useRef<HTMLImageElement | null>(null);
  const stageElRef = useRef<HTMLDivElement | null>(null);

  // 手势状态全部走 ref：move 里要读「上一次的值」，state 的异步更新会拿到旧的。
  const pointersRef = useRef(new Map<number, Point>());
  const dragRef = useRef<{ x: number; y: number; tx: number; ty: number } | null>(null);
  const pinchRef = useRef<{ dist: number; scale: number } | null>(null);

  stageRef.current = stage;
  naturalRef.current = natural;
  viewRef.current = view;

  /** 统一入口：任何输入都先夹到合法区间，再一次性写进 state + ref。 */
  const commit = useCallback((next: CropView) => {
    const n = naturalRef.current;
    const g = cropGeometry({
      imageWidth: n ? n.w : 0,
      imageHeight: n ? n.h : 0,
      stage: stageRef.current,
      scale: clampScale(next.scale, MIN_SCALE, MAX_SCALE),
      tx: next.tx,
      ty: next.ty,
    });
    const value: CropView = { scale: g.scale, tx: g.tx, ty: g.ty };
    viewRef.current = value;
    setViewState(value);
  }, []);

  /** 一根手指 / 一个指针按下。 */
  const press = useCallback((id: number, x: number, y: number) => {
    const points = pointersRef.current;
    points.set(id, { x, y });
    if (points.size === 1) {
      // 单指：以当前位移为锚点开始拖。
      dragRef.current = { x, y, tx: viewRef.current.tx, ty: viewRef.current.ty };
      pinchRef.current = null;
    } else if (points.size === 2) {
      // 第二根手指落下：停掉拖动，记住捏合的起点（距离 + 当时的 scale）。
      dragRef.current = null;
      pinchRef.current = { dist: distanceOf(points), scale: viewRef.current.scale };
    }
  }, []);

  /** 移动。 */
  const move = useCallback((id: number, x: number, y: number) => {
    const points = pointersRef.current;
    if (!points.has(id)) return;
    points.set(id, { x, y });

    if (points.size >= 2) {
      const pinch = pinchRef.current;
      if (pinch && pinch.dist > 0) {
        const d = distanceOf(points);
        if (d > 0) {
          commit({
            scale: pinch.scale * (d / pinch.dist),
            tx: viewRef.current.tx,
            ty: viewRef.current.ty,
          });
        }
      }
      return;
    }

    const drag = dragRef.current;
    if (!drag) return;
    commit({
      scale: viewRef.current.scale,
      tx: drag.tx + (x - drag.x),
      ty: drag.ty + (y - drag.y),
    });
  }, [commit]);

  /** 抬起（含被系统打断的 cancel）。 */
  const release = useCallback((id: number) => {
    const points = pointersRef.current;
    points.delete(id);
    if (points.size < 2) pinchRef.current = null;
    if (points.size === 1) {
      // 双指变单指：重新以剩下那根手指为锚点，否则图片会「跳」一下。
      const rest = firstOf(points);
      dragRef.current = rest
        ? { x: rest.x, y: rest.y, tx: viewRef.current.tx, ty: viewRef.current.ty }
        : null;
    } else if (points.size === 0) {
      dragRef.current = null;
    }
  }, []);

  // 视口尺寸跟随窗口变化（横竖屏切换、桌面端拉窗口）。
  useEffect(() => {
    function onResize() {
      setStage(stageEdge());
    }
    window.addEventListener('resize', onResize);
    window.addEventListener('orientationchange', onResize);
    return () => {
      window.removeEventListener('resize', onResize);
      window.removeEventListener('orientationchange', onResize);
    };
  }, []);

  // 归一化用户选的文件 → 可显示、可绘制的源。
  useEffect(() => {
    let alive = true;
    let objectUrl: string | null = null;
    setError('');
    setNatural(null);
    setSrc(null);

    compressImage(source, CROP_SOURCE_OPTIONS)
      .then((out) => {
        if (!alive) return;
        objectUrl = URL.createObjectURL(out.blob);
        setSrc(objectUrl);
      })
      .catch((err: unknown) => {
        if (!alive) return;
        const message = err instanceof Error ? err.message : '这张图片无法打开';
        setError(message);
        if (onError) onError(err);
      });

    return () => {
      alive = false;
      if (objectUrl) URL.revokeObjectURL(objectUrl);
    };
    // source 只在选新图时变化，onError 变了不该重跑整条归一化。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [source]);

  // 老内核（无 PointerEvent）才挂 touch 事件。move 必须 passive:false 才能 preventDefault。
  useEffect(() => {
    const el = stageElRef.current;
    if (!el || HAS_POINTER_EVENT) return;

    const onStart = (e: TouchEvent) => {
      if (!e.touches.length) return;
      e.preventDefault();
      for (let i = 0; i < e.touches.length; i += 1) {
        const t = e.touches[i];
        press(t.identifier, t.clientX, t.clientY);
      }
    };
    const onMove = (e: TouchEvent) => {
      if (!e.touches.length) return;
      e.preventDefault();
      for (let i = 0; i < e.touches.length; i += 1) {
        const t = e.touches[i];
        move(t.identifier, t.clientX, t.clientY);
      }
    };
    const onEnd = (e: TouchEvent) => {
      const all = e.touches;
      const seen = new Set<number>();
      for (let i = 0; i < all.length; i += 1) seen.add(all[i].identifier);
      // 抬起的那根手指已经不在 touches 里，按「当前还按着的」反推谁走了。
      const gone: number[] = [];
      pointersRef.current.forEach((_p, id) => {
        if (!seen.has(id)) gone.push(id);
      });
      for (let i = 0; i < gone.length; i += 1) release(gone[i]);
    };

    el.addEventListener('touchstart', onStart, { passive: false });
    el.addEventListener('touchmove', onMove, { passive: false });
    el.addEventListener('touchend', onEnd, { passive: false });
    el.addEventListener('touchcancel', onEnd, { passive: false });
    return () => {
      el.removeEventListener('touchstart', onStart);
      el.removeEventListener('touchmove', onMove);
      el.removeEventListener('touchend', onEnd);
      el.removeEventListener('touchcancel', onEnd);
    };
  }, [press, move, release]);

  // 桌面滚轮缩放。React 的 onWheel 走 root 上的 passive 监听，preventDefault 无效，
  // 所以这里手动挂。目的是顺手，不是唯一入口（滑杆一直在）。
  useEffect(() => {
    const el = stageElRef.current;
    if (!el) return;
    const onWheel = (e: WheelEvent) => {
      e.preventDefault();
      const factor = Math.exp(-e.deltaY / 320);
      commit({
        scale: clampScale(viewRef.current.scale * factor, MIN_SCALE, MAX_SCALE),
        tx: viewRef.current.tx,
        ty: viewRef.current.ty,
      });
    };
    el.addEventListener('wheel', onWheel, { passive: false });
    return () => el.removeEventListener('wheel', onWheel);
  }, [commit]);

  const ready = !!src && !!natural && natural.w > 0 && natural.h > 0;

  const geometry = cropGeometry({
    imageWidth: natural ? natural.w : 0,
    imageHeight: natural ? natural.h : 0,
    stage,
    scale: view.scale,
    tx: view.tx,
    ty: view.ty,
  });

  const onImgLoad = useCallback(() => {
    const el = imgRef.current;
    if (!el) return;
    const w = el.naturalWidth || el.width;
    const h = el.naturalHeight || el.height;
    if (!w || !h) {
      const err = new CompressError('decode_failed', '这张图片尺寸为 0，无法裁剪，请换一张');
      setError(err.message);
      if (onError) onError(err);
      return;
    }
    const size = { w, h };
    naturalRef.current = size;
    setNatural(size);
    // 换了图就回到「铺满 + 居中」的初始态。
    viewRef.current = { scale: 1, tx: 0, ty: 0 };
    setViewState({ scale: 1, tx: 0, ty: 0 });
  }, [onError]);

  const onImgError = useCallback(() => {
    const err = new CompressError('decode_failed', '这张图片无法在本机显示，请换一张 JPG / PNG 图片');
    setError(err.message);
    if (onError) onError(err);
  }, [onError]);

  /** 出片：把视口方框对应的源矩形画进 512×512 画布。 */
  const confirm = useCallback(() => {
    const el = imgRef.current;
    const n = naturalRef.current;
    if (!el || !n || busy) return;

    const rect = cropSourceRect(geometry, {
      imageWidth: n.w,
      imageHeight: n.h,
      stage,
    });
    if (!(rect.size > 0)) {
      setError('裁剪区域计算失败，请重新选图');
      return;
    }

    const canvas = document.createElement('canvas');
    // 源区域本来就比 OUTPUT_SIZE 小（例如用户传了一张 200×200 的老头像）时，
    // 放大到 512 只是插值糊一遍，再被服务端缩回 256 —— 白掉一次质量。
    // 所以取「源区域的实际像素数」封顶，小图原尺寸出片。
    const out = Math.max(1, Math.min(OUTPUT_SIZE, Math.round(rect.size)));
    canvas.width = out;
    canvas.height = out;
    const ctx = canvas.getContext('2d');
    if (!ctx) {
      const err = new CompressError('canvas_failed', '当前浏览器不支持图片裁剪，请换一个浏览器');
      setError(err.message);
      if (onError) onError(err);
      return;
    }
    // JPEG 没有 alpha：先铺白底，否则带透明区的 PNG 会变成黑块。
    ctx.fillStyle = '#ffffff';
    ctx.fillRect(0, 0, out, out);
    ctx.imageSmoothingEnabled = true;
    ctx.imageSmoothingQuality = 'high';
    ctx.drawImage(el, rect.sx, rect.sy, rect.size, rect.size, 0, 0, out, out);

    setBusy(true);
    canvas.toBlob(
      (blob) => {
        if (!blob) {
          setBusy(false);
          const err = new CompressError('encode_failed', '裁剪结果生成失败，请重试');
          setError(err.message);
          if (onError) onError(err);
          return;
        }
        onConfirm(blob);
      },
      'image/jpeg',
      0.92,
    );
  }, [busy, geometry, onConfirm, onError, stage]);

  return createPortal(
    <div className="crop-mask">
      <div className="crop-panel" role="dialog" aria-modal="true" aria-label={title ?? '调整头像'}>
        <div className="crop-title">{title ?? '调整头像'}</div>

        <div
          ref={stageElRef}
          className="crop-stage"
          style={{ width: stage, height: stage }}
          onPointerDown={
            HAS_POINTER_EVENT
              ? (e) => {
                  // 捕获指针：手指滑出视口后依然能收到 move / up，
                  // 否则拖出去就「粘住」了。
                  try {
                    e.currentTarget.setPointerCapture(e.pointerId);
                  } catch {
                    /* 老内核不支持，忽略 */
                  }
                  press(e.pointerId, e.clientX, e.clientY);
                }
              : undefined
          }
          onPointerMove={
            HAS_POINTER_EVENT
              ? (e) => {
                  move(e.pointerId, e.clientX, e.clientY);
                }
              : undefined
          }
          onPointerUp={
            HAS_POINTER_EVENT
              ? (e) => {
                  release(e.pointerId);
                }
              : undefined
          }
          onPointerCancel={
            HAS_POINTER_EVENT
              ? (e) => {
                  release(e.pointerId);
                }
              : undefined
          }
        >
          {src && (
            <img
              ref={imgRef}
              className="crop-img"
              src={src}
              alt=""
              draggable={false}
              onLoad={onImgLoad}
              onError={onImgError}
              style={{
                width: geometry.drawWidth,
                height: geometry.drawHeight,
                transform: `translate3d(${geometry.tx - geometry.drawWidth / 2}px, ${geometry.ty - geometry.drawHeight / 2}px, 0)`,
              }}
            />
          )}
          {!src && !error && <span className="crop-loading">正在打开图片…</span>}
          <span className="crop-frame" aria-hidden="true" />
        </div>

        <div className="crop-zoom">
          <span className="crop-zoom-icon" aria-hidden="true">－</span>
          <input
            className="crop-range"
            type="range"
            min={MIN_SCALE}
            max={MAX_SCALE}
            step={0.01}
            value={view.scale}
            disabled={!ready}
            aria-label="缩放"
            onChange={(e) => {
              const next = Number(e.target.value);
              commit({ scale: next, tx: viewRef.current.tx, ty: viewRef.current.ty });
            }}
          />
          <span className="crop-zoom-icon" aria-hidden="true">＋</span>
        </div>

        {error ? (
          <div className="crop-error">{error}</div>
        ) : (
          <div className="crop-hint">拖动调整位置，双指或滑杆缩放</div>
        )}

        <div className="crop-actions">
          <button type="button" className="crop-btn" onClick={onCancel} disabled={busy}>
            取消
          </button>
          <button
            type="button"
            className="crop-btn crop-btn--primary"
            onClick={confirm}
            disabled={!ready || busy}
          >
            {busy ? '处理中…' : '完成'}
          </button>
        </div>
      </div>
    </div>,
    document.body,
  );
}
