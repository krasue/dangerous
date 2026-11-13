// 未读标记（v0.43.0）：把「有多少条未读」同时反映到三处系统级可见位置。
//
//   ① document.title 前缀 —— 全平台唯一都生效的手段。微信 X5 内嵌浏览器里，
//      页面标签栏是不可见的，标题就是唯一还能被用户看到的「页面级」文字。
//   ② favicon 红点 —— 桌面浏览器标签页 / 安卓 Chrome 可见。
//      🔴 必须用 canvas 生成 data URL 直接写进 link.href，**不能指向某个静态文件**
//      （例如 /icons/unread.png）：nginx 对 /icons/ 缓 1 天
//      （deploy/config/nginx.conf.example:72-78），换文件名会命中旧缓存，
//      而 data URL 本身就是一个新的 href，天然绕过缓存。
//   ③ navigator.setAppBadge / clearAppBadge —— 装了 PWA / 加到主屏时由系统外壳
//      显示角标（桌面 Chrome、部分安卓）。iOS Safari 与微信 X5 没有这个 API。
//
// 三条分支**各自** try/catch：任何一条在某个内核上炸掉（画布被禁用、图标 404、
// Badging API 被策略拒绝），都不能把剩下两条一起带走。这个模块是纯增强，
// 绝不能反过来弄坏界面。

/** `applyUnreadBadge` 的可选项。全部有默认值：不传也能正常工作。 */
export interface ApplyBadgeOptions {
  /** 应用名。**未读归零时标题恢复成它本身**，不带任何括号或空格。 */
  baseTitle?: string;
  /** 红点颜色。默认与 .tab-badge 的 --red 一致。 */
  dotColor?: string;
}

/** 与 index.html 的 <title> 保持一字不差：归零后必须完全复原。 */
const DEFAULT_BASE_TITLE = '危险';
/** 与 styles.css 的 `--red: #fa5151` 一致。 */
const DEFAULT_DOT_COLOR = '#fa5151';
/** 合成 favicon 的画布边长：取 icons 里最大的方形图（192）的尺寸，缩小到 16px 也不糊。 */
const CANVAS_SIZE = 192;
/** 红点半径 / 画布边长。约 0.30 时，16px 的 favicon 上红点仍有约 5px，肉眼可辨。 */
const DOT_RATIO = 0.3;
/** 白描边内圈比例：描边宽度 = radius * (1 - 0.82)。深色图标上也能认出红点。 */
const DOT_CORE_RATIO = 0.82;

/** Badging API 不在 TS 内置的 lib.dom 里，这里自己声明最小形状。 */
interface BadgingNavigator {
  setAppBadge?: (contents?: number) => Promise<void>;
  clearAppBadge?: () => Promise<void>;
}

interface IconLink {
  link: HTMLLinkElement;
  /** 启动时的原始 href（attribute 原文，不是解析后的绝对地址）。 */
  originalHref: string;
}

/** 四个 <link rel="icon"> / <link rel="apple-touch-icon"> 的原始状态，首次调用时备份。 */
let iconLinks: IconLink[] | null = null;
/** 原图（用来合成红点），只加载一次。 */
let baseImage: HTMLImageElement | null = null;
let baseImageState: 'idle' | 'loading' | 'ready' | 'failed' = 'idle';
/** 合成好的「带红点」data URL（按颜色缓存）。 */
let dottedHref: string | null = null;
let dottedColor = '';
/** 当前 favicon 是否处于「已替换成合成图」的状态，避免反复写同一个 href。 */
let iconIsDotted = false;
/** 上一次真正生效的入参 —— 用来避免每次渲染都重画一遍 favicon。 */
let lastCount = -1;
let lastBaseTitle = '';
let lastDotColor = '';

/** 把外部传入的计数收敛成「非负整数」。NaN / 负数 / 小数都当 0 处理。 */
function normaliseCount(count: number): number {
  if (typeof count !== 'number' || !isFinite(count) || count <= 0) {
    return 0;
  }
  return Math.floor(count);
}

/** `0 → 危险`、`3 → (3) 危险`、`120 → (99+) 危险`。 */
function formatTitle(count: number, baseTitle: string): string {
  if (count <= 0) {
    return baseTitle;
  }
  return '(' + (count > 99 ? '99+' : String(count)) + ') ' + baseTitle;
}

/** 分支 ①：标题前缀。全平台可用，失败也只是少一个提示。 */
function applyTitle(count: number, baseTitle: string): void {
  try {
    if (typeof document === 'undefined') return;
    document.title = formatTitle(count, baseTitle);
  } catch {
    // 某些内核里 document.title 是只读的（极少见）：静默跳过
  }
}

/** 备份 / 取出页面里现有的图标 link。只在第一次调用时收集。 */
function collectIconLinks(): IconLink[] {
  const links: IconLink[] = [];
  if (typeof document === 'undefined') return links;
  const nodes = document.querySelectorAll<HTMLLinkElement>('link[rel~="icon"], link[rel="apple-touch-icon"]');
  for (let i = 0; i < nodes.length; i++) {
    const link = nodes[i];
    links.push({ link, originalHref: link.getAttribute('href') ?? '' });
  }
  return links;
}

/** 挑一张当底图：优先 192 那张方图，其次第一个有 href 的。 */
function pickBaseIconSrc(links: IconLink[]): string {
  for (let i = 0; i < links.length; i++) {
    const sizes = links[i].link.getAttribute('sizes') ?? '';
    if (sizes.indexOf('192') === 0) {
      return links[i].originalHref;
    }
  }
  for (let i = 0; i < links.length; i++) {
    if (links[i].originalHref) return links[i].originalHref;
  }
  return '';
}

/**
 * 加载底图。同源图片不需要 crossOrigin，也就不存在「画到 canvas 上会被
 * 污染导致 toDataURL 抛错」的问题。
 * 加载成功后再进一次 renderFavicon：applyUnreadBadge 是同步函数，等不了图片。
 */
function ensureBaseImage(src: string): void {
  if (baseImageState === 'ready' || baseImageState === 'failed' || baseImageState === 'loading') {
    return;
  }
  baseImageState = 'loading';
  try {
    const img = new Image();
    img.onload = () => {
      baseImage = img;
      baseImageState = 'ready';
      renderFavicon();
    };
    img.onerror = () => {
      baseImageState = 'failed';
    };
    img.src = src;
  } catch {
    baseImageState = 'failed';
  }
}

/** 在底图上画红点，返回 data URL；底图没就绪 / 拿不到 2d 上下文时返回 null。 */
function drawDottedIcon(): string | null {
  if (baseImageState !== 'ready' || baseImage === null) return null;
  const canvas = document.createElement('canvas');
  canvas.width = CANVAS_SIZE;
  canvas.height = CANVAS_SIZE;
  const ctx = canvas.getContext('2d');
  if (!ctx) return null;

  ctx.clearRect(0, 0, CANVAS_SIZE, CANVAS_SIZE);

  // 底图铺满画布；非正方形时按「覆盖」方式居中裁切，不拉伸变形。
  const iw = baseImage.naturalWidth || CANVAS_SIZE;
  const ih = baseImage.naturalHeight || CANVAS_SIZE;
  const scale = Math.max(CANVAS_SIZE / iw, CANVAS_SIZE / ih);
  const dw = iw * scale;
  const dh = ih * scale;
  ctx.drawImage(baseImage, (CANVAS_SIZE - dw) / 2, (CANVAS_SIZE - dh) / 2, dw, dh);

  const radius = CANVAS_SIZE * DOT_RATIO;
  const cx = CANVAS_SIZE - radius * 0.92;
  const cy = radius * 0.92;

  // 白描边：深色底图上红点会糊成一片，靠一圈白边把边界顶出来。
  ctx.beginPath();
  ctx.arc(cx, cy, radius, 0, Math.PI * 2);
  ctx.fillStyle = '#ffffff';
  ctx.fill();

  ctx.beginPath();
  ctx.arc(cx, cy, radius * DOT_CORE_RATIO, 0, Math.PI * 2);
  ctx.fillStyle = lastDotColor || DEFAULT_DOT_COLOR;
  ctx.fill();

  return canvas.toDataURL('image/png');
}

/**
 * 分支 ②：favicon 红点。
 * 未读归零时把四个 link 的 href **原样写回备份值** —— 不是写回某个硬编码路径，
 * 那样一旦 index.html 换了图标名就会指向 404。
 */
function renderFavicon(): void {
  try {
    if (typeof document === 'undefined') return;
    if (iconLinks === null) iconLinks = collectIconLinks();
    const links = iconLinks;
    if (links.length === 0) return;

    if (lastCount <= 0) {
      if (!iconIsDotted) return;
      for (let i = 0; i < links.length; i++) {
        links[i].link.setAttribute('href', links[i].originalHref);
      }
      iconIsDotted = false;
      return;
    }

    if (dottedHref === null || dottedColor !== lastDotColor) {
      ensureBaseImage(pickBaseIconSrc(links));
      const url = drawDottedIcon();
      if (!url) return; // 底图还没加载好：onload 里会再进一次本函数
      dottedHref = url;
      dottedColor = lastDotColor;
    }

    for (let i = 0; i < links.length; i++) {
      links[i].link.setAttribute('href', dottedHref);
    }
    iconIsDotted = true;
  } catch {
    // 画布被禁用 / 图标 404 / toDataURL 被拦：只丢一个视觉提示，其它两条继续
  }
}

/** 分支 ③：系统级角标。iOS Safari 与微信 X5 没有这个 API，会自然跳过。 */
function applyAppBadge(count: number): void {
  try {
    if (typeof navigator === 'undefined') return;
    const badging = navigator as unknown as BadgingNavigator;
    const setBadge = badging.setAppBadge;
    const clearBadge = badging.clearAppBadge;

    if (count > 0) {
      if (typeof setBadge !== 'function') return;
      const p = setBadge.call(navigator, count);
      if (p && typeof p.catch === 'function') {
        p.catch(function () {
          /* 权限被策略拒绝等：忽略 */
        });
      }
      return;
    }

    if (typeof clearBadge !== 'function') return;
    const p = clearBadge.call(navigator);
    if (p && typeof p.catch === 'function') {
      p.catch(function () {
        /* 同上 */
      });
    }
  } catch {
    // 没有 Badging API 或调用抛错：静默跳过，不影响标题与 favicon
  }
}

/**
 * 把未读数应用到「标题前缀 / favicon 红点 / 系统角标」三处。
 *
 * 🔴 幂等 + 去重：调用方通常会在一次渲染里拿到新算出来的数字（`unreadTotal`
 * 是 reduce 出来的，每次渲染都是新值但往往相等），所以入参与上次完全相同时
 * 直接返回，避免每帧重画一遍 favicon。
 *
 * @param count 未读总数。≤0 表示归零：标题恢复成 baseTitle、favicon 恢复原图、清系统角标。
 * @param opts 见 ApplyBadgeOptions。
 */
export function applyUnreadBadge(count: number, opts: ApplyBadgeOptions = {}): void {
  const n = normaliseCount(count);
  const baseTitle = opts.baseTitle || DEFAULT_BASE_TITLE;
  const dotColor = opts.dotColor || DEFAULT_DOT_COLOR;

  if (n === lastCount && baseTitle === lastBaseTitle && dotColor === lastDotColor) {
    return;
  }
  lastCount = n;
  lastBaseTitle = baseTitle;
  lastDotColor = dotColor;

  applyTitle(n, baseTitle);
  applyAppBadge(n);
  renderFavicon();
}

/** 当前已应用的未读数（主要给自测与调试用；业务代码不需要读它）。 */
export function currentBadgeCount(): number {
  return lastCount < 0 ? 0 : lastCount;
}
