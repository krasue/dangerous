/**
 * 头像裁剪的几何数学（v0.50.0）。
 *
 * 为什么单独抽成纯函数：这套式子决定「用户看到的方框里的那块」与「最终交给
 * canvas 的源矩形」是不是同一块。一旦算错，症状是**裁剪结果整体偏移**（偏一格
 * 半格、或者边缘多出半条别的东西），而那在 512px 的成品上很难一眼看出，
 * 只能靠一组固定输入下的数值断言来盯住。
 *
 * 三层坐标（必须是同一套口径，任何一层错都会让成品歪）：
 *   1. **视口坐标**（stage）：正方形边长 `stage`，原点在左上；
 *   2. **展示坐标**（draw）：`<img>` 被摆成 `drawWidth × drawHeight`，
 *      以视口中心为中心，再叠加 `tx / ty` 的位移；
 *   3. **源像素坐标**（source）：解码后的真实像素，`k = imageWidth / drawWidth`
 *      是从展示坐标回到源像素的唯一换算比（等比，x/y 共用）。
 *
 * `cover` 语义：把图放大到「两边都不小于视口」，多出来的部分靠拖动选择。
 * 所以 `base = stage / min(imageWidth, imageHeight)`，`scale = 1` 就是刚好铺满。
 */

/** 生成几何所需的输入。 */
export interface CropGeometryInput {
  imageWidth: number;
  imageHeight: number;
  /** 视口边长（正方形，px）。 */
  stage: number;
  /** 相对 cover 的缩放倍数，1 = 刚好铺满视口。 */
  scale: number;
  /** 用户拖动产生的位移（px，展示坐标）。 */
  tx: number;
  ty: number;
}

/** 归一化后的几何：`scale / tx / ty` 都已夹到合法区间。 */
export interface CropGeometry {
  /** cover 基准比例（源像素 → 视口像素）。 */
  base: number;
  /** 图片在视口里的展示尺寸。 */
  drawWidth: number;
  drawHeight: number;
  /** 位移的合法半区间；0 表示该轴已被图片完全覆盖，不能拖。 */
  maxTx: number;
  maxTy: number;
  scale: number;
  tx: number;
  ty: number;
}

/** 源图上的裁剪矩形（单位：源像素）。 */
export interface CropSourceRect {
  sx: number;
  sy: number;
  /** 正方形边长。 */
  size: number;
}

/** 把任意输入夹到合法区间。不合法输入（0 / NaN / 负）返回 1，绝不产生 NaN。 */
export function clampScale(scale: number, minScale: number, maxScale: number): number {
  if (!Number.isFinite(scale) || scale <= 0) return minScale;
  if (scale < minScale) return minScale;
  if (scale > maxScale) return maxScale;
  return scale;
}

/** 把位移夹到 [-max, max]。NaN 归 0（宁可回中，也不要图片飞出去）。 */
function clampOffset(value: number, max: number): number {
  if (!Number.isFinite(value)) return 0;
  if (value < -max) return -max;
  if (value > max) return max;
  return value;
}

/**
 * 计算展示几何。
 *
 * 图片尺寸或视口为 0（还没加载完 / 弹层尚未测量）时返回一个安全的中性值：
 * `drawWidth = drawHeight = 0`、位移锁死为 0，调用方据此跳过渲染即可。
 */
export function cropGeometry(input: CropGeometryInput): CropGeometry {
  const { imageWidth, imageHeight, stage } = input;

  if (
    !Number.isFinite(imageWidth) || imageWidth <= 0 ||
    !Number.isFinite(imageHeight) || imageHeight <= 0 ||
    !Number.isFinite(stage) || stage <= 0
  ) {
    return {
      base: 0, drawWidth: 0, drawHeight: 0,
      maxTx: 0, maxTy: 0,
      scale: input.scale, tx: 0, ty: 0,
    };
  }

  const scale = Number.isFinite(input.scale) && input.scale > 0 ? input.scale : 1;
  const base = stage / Math.min(imageWidth, imageHeight);
  const drawWidth = imageWidth * base * scale;
  const drawHeight = imageHeight * base * scale;
  // 只有一边会超出：短边那侧刚好等于视口时 max 为 0，另一侧才有余量。
  const maxTx = Math.max(0, (drawWidth - stage) / 2);
  const maxTy = Math.max(0, (drawHeight - stage) / 2);

  return {
    base,
    drawWidth,
    drawHeight,
    maxTx,
    maxTy,
    scale,
    tx: clampOffset(input.tx, maxTx),
    ty: clampOffset(input.ty, maxTy),
  };
}

/**
 * 视口方框对应到源图上的矩形。
 *
 * 推导（x 轴，y 轴同理）：
 *   图片左边缘在视口里的位置 = `stage/2 - drawWidth/2 + tx`
 *   于是视口左边缘（0）相对图片左边缘 = `(drawWidth - stage)/2 - tx`
 *   再乘 `k = imageWidth / drawWidth` 得到源像素。
 *
 * 结果会被夹进 `[0, imageWidth - size]`：浮点误差不该让我们向外多取半个像素
 * ——那半个像素在 canvas 上会变成一条 1px 的透明/黑边。
 */
export function cropSourceRect(
  geometry: CropGeometry,
  image: { imageWidth: number; imageHeight: number; stage: number },
): CropSourceRect {
  const { drawWidth, drawHeight, tx, ty } = geometry;
  const { imageWidth, imageHeight, stage } = image;

  if (drawWidth <= 0 || drawHeight <= 0 || stage <= 0 || imageWidth <= 0 || imageHeight <= 0) {
    return { sx: 0, sy: 0, size: 0 };
  }

  const k = imageWidth / drawWidth;
  const size = Math.min(stage * k, Math.min(imageWidth, imageHeight));
  const rawX = ((drawWidth - stage) / 2 - tx) * k;
  const rawY = ((drawHeight - stage) / 2 - ty) * k;

  return {
    sx: Math.min(Math.max(0, rawX), Math.max(0, imageWidth - size)),
    sy: Math.min(Math.max(0, rawY), Math.max(0, imageHeight - size)),
    size,
  };
}
