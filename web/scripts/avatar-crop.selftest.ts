// 头像裁剪几何的自测（零依赖、不进 vite build、不参与 tsc 类型检查）。
//
// 为什么值得单独钉：这套换算一旦错了，症状是**成品整体偏移**——用户在 300px 的
// 预览框里看到的是「这个人的脸在中间」，成品出来却偏了半格。这种错在 512px 的
// 方图上肉眼几乎看不出来（除了自己，没人知道原图长什么样），只能靠固定输入下的
// 数值断言盯住。
//
// 跑法（Node ≥ 22，仓库 engines 要求 >=22）：
//   node --experimental-strip-types web/scripts/avatar-crop.selftest.ts
//
// 失败时退出码为 1。
import {
  clampScale,
  cropGeometry,
  cropSourceRect,
} from '../src/crop-geometry.ts';

let total = 0;
let failed = 0;

function ok(name: string, cond: boolean, detail: string): void {
  total += 1;
  if (!cond) {
    failed += 1;
    console.error(`✗ ${name} —— ${detail}`);
  }
}

/** 浮点比较：裁剪几何里全是除法，不适用严格相等。 */
function near(a: number, b: number, eps = 1e-6): boolean {
  return Math.abs(a - b) <= eps;
}

function eq(name: string, actual: number, expected: number): void {
  ok(name, near(actual, expected), `期望 ${expected}，实际 ${actual}`);
}

const STAGE = 300;

// ── 1. 正方形图：scale=1 刚好铺满，两个方向都拖不动 ────────────────
{
  const g = cropGeometry({ imageWidth: 800, imageHeight: 800, stage: STAGE, scale: 1, tx: 0, ty: 0 });
  eq('正方形 base', g.base, STAGE / 800);
  eq('正方形 drawWidth', g.drawWidth, STAGE);
  eq('正方形 drawHeight', g.drawHeight, STAGE);
  eq('正方形 maxTx=0', g.maxTx, 0);
  eq('正方形 maxTy=0', g.maxTy, 0);

  // 拖不动就必须「拖了也没反应」，否则图片会被推出黑边。
  const dragged = cropGeometry({ imageWidth: 800, imageHeight: 800, stage: STAGE, scale: 1, tx: 500, ty: -500 });
  eq('正方形拖不动 tx', dragged.tx, 0);
  eq('正方形拖不动 ty', dragged.ty, 0);
}

// ── 2. 横图：只有 x 方向有余量 ────────────────────────────────
{
  const g = cropGeometry({ imageWidth: 1600, imageHeight: 800, stage: STAGE, scale: 1, tx: 0, ty: 0 });
  eq('横图 base', g.base, STAGE / 800);
  eq('横图 drawWidth', g.drawWidth, 600);
  eq('横图 drawHeight', g.drawHeight, STAGE);
  eq('横图 maxTx', g.maxTx, 150);
  eq('横图 maxTy', g.maxTy, 0);
}

// ── 3. 竖图：镜像结论 ────────────────────────────────────────
{
  const g = cropGeometry({ imageWidth: 800, imageHeight: 1600, stage: STAGE, scale: 1, tx: 0, ty: 0 });
  eq('竖图 drawWidth', g.drawWidth, STAGE);
  eq('竖图 drawHeight', g.drawHeight, 600);
  eq('竖图 maxTx', g.maxTx, 0);
  eq('竖图 maxTy', g.maxTy, 150);
}

// ── 4. 放大 2 倍：两个方向都有余量 ────────────────────────────
{
  const g = cropGeometry({ imageWidth: 1600, imageHeight: 800, stage: STAGE, scale: 2, tx: 0, ty: 0 });
  eq('2x drawWidth', g.drawWidth, 1200);
  eq('2x drawHeight', g.drawHeight, 600);
  eq('2x maxTx', g.maxTx, 450);
  eq('2x maxTy', g.maxTy, 150);
}

// ── 5. 位移越界一律夹回去（NaN 也归 0）──────────────────────────
{
  const g = cropGeometry({ imageWidth: 1600, imageHeight: 800, stage: STAGE, scale: 2, tx: 9999, ty: 9999 });
  eq('越界 tx 夹到 maxTx', g.tx, 450);
  eq('越界 ty 夹到 maxTy', g.ty, 150);

  const nan = cropGeometry({ imageWidth: 1600, imageHeight: 800, stage: STAGE, scale: 2, tx: NaN, ty: NaN });
  eq('NaN tx 归 0', nan.tx, 0);
  eq('NaN ty 归 0', nan.ty, 0);
}

// ── 6. 居中裁剪：源矩形应当正好是「图的中央正方形」────────────────
{
  const g = cropGeometry({ imageWidth: 1600, imageHeight: 800, stage: STAGE, scale: 2, tx: 0, ty: 0 });
  const rect = cropSourceRect(g, { imageWidth: 1600, imageHeight: 800, stage: STAGE });
  // k = 1600 / 1200 = 4/3；视口 300 → 源 400。
  eq('居中 size', rect.size, 400);
  eq('居中 sx', rect.sx, 600);
  eq('居中 sy', rect.sy, 200);
  ok('居中矩形在图内', rect.sx + rect.size <= 1600 && rect.sy + rect.size <= 800,
    `sx+size=${rect.sx + rect.size} sy+size=${rect.sy + rect.size}`);
}

// ── 7. 拖到最右：矩形右边缘必须正好贴住图右边缘（不多取半个像素）────
{
  const g = cropGeometry({ imageWidth: 1600, imageHeight: 800, stage: STAGE, scale: 2, tx: -450, ty: 0 });
  eq('最右 tx', g.tx, -450);
  const rect = cropSourceRect(g, { imageWidth: 1600, imageHeight: 800, stage: STAGE });
  eq('最右 sx', rect.sx, 1200);
  eq('最右 sx+size 贴边', rect.sx + rect.size, 1600);
}

// ── 8. 拖到最左：对称结论 ──────────────────────────────────
{
  const g = cropGeometry({ imageWidth: 1600, imageHeight: 800, stage: STAGE, scale: 2, tx: 450, ty: 0 });
  const rect = cropSourceRect(g, { imageWidth: 1600, imageHeight: 800, stage: STAGE });
  eq('最左 sx', rect.sx, 0);
}

// ── 9. 极端长条图：不能因为窄边太窄算出 NaN / 负数 ────────────────
{
  const g = cropGeometry({ imageWidth: 10000, imageHeight: 100, stage: STAGE, scale: 1, tx: 0, ty: 0 });
  eq('长条 drawHeight', g.drawHeight, STAGE);
  eq('长条 drawWidth', g.drawWidth, 30000);
  eq('长条 maxTx', g.maxTx, (30000 - STAGE) / 2);

  const rect = cropSourceRect(g, { imageWidth: 10000, imageHeight: 100, stage: STAGE });
  ok('长条 size 不超过短边', rect.size <= 100, `size=${rect.size}`);
  ok('长条矩形不为负', rect.sx >= 0 && rect.sy >= 0, `sx=${rect.sx} sy=${rect.sy}`);
}

// ── 10. 未加载完（0 尺寸）：返回中性值，绝不抛 / 不产生 NaN ─────────
{
  const g = cropGeometry({ imageWidth: 0, imageHeight: 0, stage: STAGE, scale: 1, tx: 0, ty: 0 });
  eq('0 尺寸 drawWidth', g.drawWidth, 0);
  const rect = cropSourceRect(g, { imageWidth: 0, imageHeight: 0, stage: STAGE });
  eq('0 尺寸 size', rect.size, 0);
  ok('0 尺寸不产生 NaN', !Number.isNaN(rect.sx) && !Number.isNaN(rect.sy), `${rect.sx}/${rect.sy}`);

  const noStage = cropGeometry({ imageWidth: 800, imageHeight: 800, stage: 0, scale: 1, tx: 0, ty: 0 });
  eq('stage=0 drawWidth', noStage.drawWidth, 0);
}

// ── 11. clampScale：区间外一律夹紧，NaN 回最小值 ──────────────────
{
  eq('clampScale 低于下限', clampScale(0.2, 1, 4), 1);
  eq('clampScale 高于上限', clampScale(9, 1, 4), 4);
  eq('clampScale 区间内', clampScale(2.5, 1, 4), 2.5);
  eq('clampScale NaN', clampScale(NaN, 1, 4), 1);
  eq('clampScale 0', clampScale(0, 1, 4), 1);
  eq('clampScale 负数', clampScale(-3, 1, 4), 1);
}

// ── 12. 缩放不改中心：scale 变化后位移上限同步变化，但居中仍是居中 ────
{
  const g = cropGeometry({ imageWidth: 1600, imageHeight: 800, stage: STAGE, scale: 3, tx: 0, ty: 0 });
  const rect = cropSourceRect(g, { imageWidth: 1600, imageHeight: 800, stage: STAGE });
  // 居中 ⇒ 源矩形的中心必须等于图的中心（800, 400）。
  eq('3x 居中 sx 中心', rect.sx + rect.size / 2, 800);
  eq('3x 居中 sy 中心', rect.sy + rect.size / 2, 400);
}

console.log(
  failed === 0
    ? `\n结论：全部通过（${total} 项断言）`
    : `\n结论：${failed} / ${total} 项断言失败`,
);
if (failed > 0) process.exitCode = 1;
