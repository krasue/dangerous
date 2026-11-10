// 上传封装：本地归一化 → 上传（XHR 带进度）。
//
// v0.9.2 把「压缩」独立成一条可复用的管线，原因有三个，都是真机上撞出来的：
//   1. 手机相册的照片动辄 4000–8000px、单张 5–10MB，直传要等很久甚至超时；
//   2. iOS 的 canvas 有像素面积上限（约 1670 万），把 4800 万像素的原图一次
//      drawImage 到小画布上会得到一张空白图 —— 必须分步减半降采样；
//   3. iPhone 竖拍照片的方向写在 EXIF 里，不按 EXIF 解码就会躺倒。
//
// v0.20.1 再加两层，都是被真机打回来的：
//   - 按**魔数**嗅探真实格式，不再信 `file.type`（安卓常给空串，HEIC 常被改名 .jpg）；
//   - 浏览器解不了的，若服务端能解（TIFF / BMP / 超大图 OOM）就**原样上传**兜底，
//     别替服务端做它本来做得更好的决定；真 HEIC 则用懒加载的 wasm 在本地转 JPEG。
//
// v0.20.0 把「压缩」升级成「归一化」：不再是「一律压成 JPEG」，而是按格式
// 分三路走，因为「统一 JPEG」会毁掉两类图：
//   - GIF 动图：任何重编码都只剩第一帧，动图变静图；
//   - PNG：JPEG 没有 alpha 通道，透明区会被刷成白底（截图、贴纸最明显）。
// 所以现在 GIF / PNG 在达标时原样透传，其余（含 webp / bmp / avif 等浏览器
// 能解的）仍走 canvas 转白底 JPEG。服务端 media.DecodeAutoOrient 侧同步支持
// 这三种格式透传，两边口径必须一致。
import { uploadXHR, toApiError } from './api';
import type { UploadProgress } from './api';
import type { MomentCover, UploadResult } from './types';

/** 单块画布的像素面积上限（Safari / iOS 约 16.7M，留一点余量）。 */
const MAX_CANVAS_AREA = 16_000_000;

/**
 * GIF 动图的体积上限（5MB），与静态图的 `maxBytes` 解耦。
 *
 * 为什么不能复用 `CHAT_IMAGE_OPTIONS.maxBytes`（900KB）：GIF 不能重编码（重编码
 * 只剩第一帧），所以超限只能拒 —— 而表情包动图 2–5MB 是常态，卡在 900KB 等于
 * 「GIF 支持」名存实亡，用户第一反应还是「这软件发不了图」。
 * 静态图继续压到 900KB 是合理的（服务端本来还会再缩一次），只有 GIF 走这道闸门。
 *
 * 5MB 的依据 —— 三道服务端阈值逐层留足余量：
 *   1. nginx `client_max_body_size 12m`（deploy/config/nginx.pi-dev.conf:14）；
 *   2. `httpapi.uploadMaxBytes` = 10MiB + 1MiB = 11MiB（MaxBytesReader 硬拦）；
 *   3. `io.LimitReader(file, media.MaxImageSourceBytes+1)` 单文件 10MiB + 1。
 * multipart/form-data 的二进制部分是原样传输、不做 base64 膨胀，包头只有几百
 * 字节，所以 5MB 的 GIF 落在 10MiB 单文件上限的一半，余量充足。
 */
export const GIF_MAX_BYTES = 5 * 1024 * 1024;

export interface CompressOptions {
  /** 压缩后长边上限（px）。 */
  maxEdge: number;
  /** 压缩后体积目标（字节）；未达标时继续降质 / 降边。 */
  maxBytes: number;
  /** 起始 JPEG 质量（0–1）。 */
  quality?: number;
  /**
   * 是否保留 GIF 动画（达标就原样透传，不重编码）。默认 true。
   *
   * 头像 / 朋友圈封面显式设 false：这两条链路的服务端（ResizeBytes /
   * FitWidthBytes）无论收到什么都重编码成 JPEG，动画根本活不过服务端 ——
   * 前端再拿「GIF 不能超过 120KB」去拒用户，纯属误伤（几百 KB 的 GIF 头像
   * 以前能传，现在会被挡）。所以这两处照旧走 canvas 取首帧转 JPEG。
   */
  preserveGif?: boolean;
}

export interface CompressedImage {
  blob: Blob;
  width: number;
  height: number;
  originalWidth: number;
  originalHeight: number;
}

/**
 * 归一化失败的错误码。调用方按 code 给文案，不要只认 message。
 *   - empty_file：选到的是 0 字节文件（选择器没真正选中 / 文件没下载完）
 *   - decode_failed：解码失败（真 HEIC / 损坏 / 内存不足 / 根本不是图片）
 *   - gif_too_large：GIF 超过体积上限（GIF 不能重编码，只能拒）
 *   - canvas_failed：拿不到 2D 上下文（极老内核 / 画布被禁用）
 *   - encode_failed：canvas.toBlob 返回空
 */
export type CompressErrorCode =
  | 'empty_file'
  | 'decode_failed'
  | 'gif_too_large'
  | 'canvas_failed'
  | 'encode_failed';

/**
 * 带错误码的归一化异常。
 *
 * 继承 Error 并显式修正 prototype：目标 es2017 下这样才保证 `instanceof
 * CompressError` 与 `instanceof Error` 同时成立；同时保持 message 是人类可读
 * 中文，老调用方只读 `err.message` 也能正常工作。
 */
export class CompressError extends Error {
  readonly code: CompressErrorCode;

  constructor(code: CompressErrorCode, message: string) {
    super(message);
    this.name = 'CompressError';
    this.code = code;
    Object.setPrototypeOf(this, CompressError.prototype);
  }
}

/** 聊天图片：长边 1600、≤900KB。清晰度和流量在手机屏上最平衡。 */
export const CHAT_IMAGE_OPTIONS: CompressOptions = {
  maxEdge: 1600,
  maxBytes: 900 * 1024,
  quality: 0.82,
};

/** 头像：长边 256、≤120KB（服务端还会再缩一次到 256）。 */
export const AVATAR_IMAGE_OPTIONS: CompressOptions = {
  maxEdge: 256,
  maxBytes: 120 * 1024,
  quality: 0.9,
  // 服务端 handleUploadAvatar → ResizeBytes 一定重编码成 JPEG，动图保不住，
  // 所以这里不保留 GIF：宁可本地转首帧，也不能把超过 120KB 的 GIF 头像拒掉。
  preserveGif: false,
};

/**
 * 朋友圈封面（v0.11.0）：长边 1440、≤700KB。
 * 封面是整屏顶部的横幅，糊了就整页廉价；但也没必要按原图传 —— 服务端会
 * 统一按宽度 1080 再压一次，前端这一步只是省流量、缩短等待。
 */
export const COVER_IMAGE_OPTIONS: CompressOptions = {
  maxEdge: 1440,
  maxBytes: 700 * 1024,
  quality: 0.86,
  // 同上：服务端 FitWidthBytes 也一定转 JPEG。
  preserveGif: false,
};

interface DecodedSource {
  source: CanvasImageSource;
  width: number;
  height: number;
  release: () => void;
}

/**
 * 按**魔数**嗅探真实格式，不信 `file.type`。
 *
 * v0.20.1 加这一层是被真机打回来的：安卓部分机型的文件选择器给的 `type` 是空串，
 * 而 HEIC 又常被改名为 .jpg，只看 MIME 会把「能处理的」当「不能处理的」。
 * 只读前 32 字节，不解码，代价可以忽略。
 */
export type ImageFormat =
  | 'jpeg'
  | 'png'
  | 'gif'
  | 'webp'
  | 'bmp'
  | 'tiff'
  | 'heic'
  | 'avif'
  | 'unknown';

const FORMAT_MIME: Record<ImageFormat, string> = {
  jpeg: 'image/jpeg',
  png: 'image/png',
  gif: 'image/gif',
  webp: 'image/webp',
  bmp: 'image/bmp',
  tiff: 'image/tiff',
  heic: 'image/heic',
  avif: 'image/avif',
  unknown: '',
};

/** 格式的中文名，用于错误提示（不写「可能是 HEIC」这种猜测）。 */
const FORMAT_LABEL: Record<ImageFormat, string> = {
  jpeg: 'JPEG',
  png: 'PNG',
  gif: 'GIF',
  webp: 'WebP',
  bmp: 'BMP',
  tiff: 'TIFF',
  heic: 'HEIC/HEIF',
  avif: 'AVIF',
  unknown: '未知格式',
};

/** 用 FileReader 而不是 `blob.arrayBuffer()`：iOS 11/12 没有后者。 */
function readHead(blob: Blob, size: number): Promise<Uint8Array> {
  return new Promise((resolve) => {
    const fail = () => resolve(new Uint8Array(0));
    if (typeof FileReader === 'undefined') {
      fail();
      return;
    }
    try {
      const fr = new FileReader();
      fr.onload = () => {
        const buf = fr.result;
        resolve(buf instanceof ArrayBuffer ? new Uint8Array(buf) : new Uint8Array(0));
      };
      fr.onerror = fail;
      fr.onabort = fail;
      fr.readAsArrayBuffer(blob.slice(0, size));
    } catch {
      fail();
    }
  });
}

function matchesAt(head: Uint8Array, offset: number, ascii: string): boolean {
  if (head.length < offset + ascii.length) return false;
  for (let i = 0; i < ascii.length; i += 1) {
    if (head[offset + i] !== ascii.charCodeAt(i)) return false;
  }
  return true;
}

/** ISO-BMFF（HEIC/AVIF）在偏移 4 是 "ftyp"，偏移 8 是 brand（4 字节）。 */
const HEIF_BRANDS = ['heic', 'heix', 'hevc', 'hevx', 'heim', 'heis', 'hevm', 'hevs', 'heif', 'mif1', 'msf1'];
const AVIF_BRANDS = ['avif', 'avis'];

export async function sniffImageFormat(blob: Blob): Promise<ImageFormat> {
  const head = await readHead(blob, 32);
  if (head.length < 4) return 'unknown';
  if (head[0] === 0xff && head[1] === 0xd8 && head[2] === 0xff) return 'jpeg';
  if (head[0] === 0x89 && matchesAt(head, 1, 'PNG')) return 'png';
  if (matchesAt(head, 0, 'GIF8')) return 'gif';
  if (matchesAt(head, 0, 'BM')) return 'bmp';
  if ((head[0] === 0x49 && head[1] === 0x49 && head[2] === 0x2a) || (head[0] === 0x4d && head[1] === 0x4d && head[3] === 0x2a))
    return 'tiff';
  if (matchesAt(head, 0, 'RIFF') && matchesAt(head, 8, 'WEBP')) return 'webp';
  if (matchesAt(head, 4, 'ftyp')) {
    for (const b of HEIF_BRANDS) if (matchesAt(head, 8, b)) return 'heic';
    for (const b of AVIF_BRANDS) if (matchesAt(head, 8, b)) return 'avif';
    // 只认到 ftyp 但 brand 不认识：多半仍是 HEIF 家族（如 heim/msf1 的变体），
    // 交给 HEIC 转换器试一次，比直接判死更有利于用户。
    return 'heic';
  }
  return 'unknown';
}

/**
 * 服务端（`server/internal/media`）能解的格式。
 *
 * 这张表是「客户端解不了就原样上传」的白名单：TIFF / BMP 浏览器普遍解析不出来，
 * 但 Go 侧有解码器 —— 旧实现直接在客户端判死，等于把服务端本来能做的事挡在门外。
 */
function serverCanDecode(format: ImageFormat): boolean {
  return (
    format === 'jpeg' ||
    format === 'png' ||
    format === 'gif' ||
    format === 'webp' ||
    format === 'bmp' ||
    format === 'tiff'
  );
}

/** 原样上传的体积上限，与服务端单文件 10MiB 留出余量（multipart 包头几百字节）。 */
const PASSTHROUGH_MAX_BYTES = 8 * 1024 * 1024;

type Heic2Any = (opts: {
  blob: Blob;
  toType?: string;
  quality?: number;
  multiple?: boolean;
}) => Promise<Blob | Blob[]>;

let heicLoader: Promise<Heic2Any | null> | null = null;

/**
 * 懒加载 HEIC 解码器（libheif 的 wasm 包，约 1.35MB）。
 *
 * 为什么不放进主包：绝大多数用户一辈子传不到 HEIC，没必要为它拖慢首屏。
 * 动态 import 让 Vite 单独切一个 chunk，只有真的遇到 HEIC 才去下。
 * 加载失败（老内核无 WASM / 离线）返回 null，由调用方给出可操作的中文提示。
 */
function loadHeicDecoder(): Promise<Heic2Any | null> {
  if (!heicLoader) {
    heicLoader = import('heic2any')
      .then((mod) => {
        const fn = (mod as unknown as { default?: Heic2Any }).default || (mod as unknown as Heic2Any);
        return typeof fn === 'function' ? fn : null;
      })
      .catch(() => null);
  }
  return heicLoader;
}

async function heicToJpeg(file: Blob): Promise<Blob> {
  if (typeof WebAssembly === 'undefined') {
    throw new CompressError(
      'decode_failed',
      '这张图是 HEIC/HEIF 格式，当前浏览器不支持转换，请升级浏览器或另存为 JPG 后再试',
    );
  }
  const decode = await loadHeicDecoder();
  if (!decode) {
    throw new CompressError(
      'decode_failed',
      '这张图是 HEIC/HEIF 格式，解码组件加载失败（可检查网络后重试），或另存为 JPG 后再试',
    );
  }
  try {
    const out = await decode({ blob: file, toType: 'image/jpeg', quality: 0.92, multiple: false });
    const blob = Array.isArray(out) ? out[0] : out;
    if (!blob || !blob.size) throw new Error('empty');
    return blob;
  } catch {
    throw new CompressError(
      'decode_failed',
      '这张 HEIC/HEIF 图片转换失败（可能是损坏或非标准编码），请另存为 JPG 后再试',
    );
  }
}

/**
 * 生成「谁」这一小段：有文件名就带文件名，没有就说「这个文件」。
 *
 * 带文件名不是装饰：用户报「解码失败」时，能直接看到 `IMG_4821.HEIC` 就知道是
 * 什么文件，省掉一轮「你选的是哪张图」的来回。
 */
function describeWho(origin: { name?: string } | undefined): string {
  return origin && origin.name ? `「${origin.name}」` : '这个文件';
}

/**
 * 解码图片。优先 createImageBitmap（带 EXIF 方向），失败退回 <img>（老 Safari）。
 *
 * 三条路都失败才报错 —— 报错信息必须带**真实格式、真实字节数、文件名**：
 * 上一版写「可能是 HEIC」，把 OOM / 损坏 / 空文件全都误导向「换格式」，
 * 用户按提示换格式也没用。
 */
async function decodeImage(
  blob: Blob,
  format: ImageFormat,
  origin?: { name?: string; bytes?: number },
): Promise<DecodedSource> {
  try {
    const bitmap = await createImageBitmap(blob, { imageOrientation: 'from-image' });
    return {
      source: bitmap,
      width: bitmap.width,
      height: bitmap.height,
      release: () => bitmap.close?.(),
    };
  } catch {
    /* 继续走 <img> 兜底 */
  }
  try {
    const bitmap = await createImageBitmap(blob);
    return {
      source: bitmap,
      width: bitmap.width,
      height: bitmap.height,
      release: () => bitmap.close?.(),
    };
  } catch {
    /* 继续走 <img> 兜底 */
  }
  const url = URL.createObjectURL(blob);
  try {
    const img = await new Promise<HTMLImageElement>((resolve, reject) => {
      const el = new Image();
      el.onload = () => resolve(el);
      el.onerror = () => reject(new Error('decode_failed'));
      el.src = url;
    });
    const width = img.naturalWidth || img.width;
    const height = img.naturalHeight || img.height;
    if (!width || !height) throw new Error('decode_failed');
    return { source: img, width, height, release: () => URL.revokeObjectURL(url) };
  } catch {
    URL.revokeObjectURL(url);
    const bytes = origin && typeof origin.bytes === 'number' ? origin.bytes : blob.size;
    const who = describeWho(origin);
    if (format === 'unknown') {
      // 连图片头都没有：这不是「格式不支持」，是「这压根不像一张图」。
      // 用户最需要知道的是「你可能没选中/文件是空的」，而不是「去换格式」。
      const hint = bytes <= 0 ? '文件是空的，可能没有真正选中，或文件还没下载完成' : '没有检测到任何图片头，可能选错了文件或文件已损坏';
      throw new CompressError('decode_failed', `无法识别${who}（${sizeText(bytes)}）：${hint}，请重新选择`);
    }
    throw new CompressError(
      'decode_failed',
      `这张图片${origin && origin.name ? who : ''}（${FORMAT_LABEL[format]}，${sizeText(bytes)}）无法在本机解码，请换一张，或另存为 JPG/PNG 后再试`,
    );
  }
}

/**
 * 逐级减半把源图缩到目标尺寸。
 *
 * 关键点：不能一步从 8000px 画到 1600px —— 中间那块画布的面积会超过 iOS 上限，
 * 结果是透明/全黑。每次减半把单步面积压在上限以内，同时在最后一步用高质量
 * 采样落到精确尺寸，避免锯齿。
 */
function drawScaled(
  src: CanvasImageSource,
  sw: number,
  sh: number,
  dw: number,
  dh: number,
): HTMLCanvasElement {
  let cur: CanvasImageSource = src;
  let cw = sw;
  let ch = sh;

  while (cw > dw * 2 || ch > dh * 2) {
    const nw = Math.max(dw, Math.ceil(cw / 2));
    const nh = Math.max(dh, Math.ceil(ch / 2));
    if (nw * nh > MAX_CANVAS_AREA) break;
    const step = document.createElement('canvas');
    step.width = nw;
    step.height = nh;
    const sctx = step.getContext('2d');
    if (!sctx) break;
    sctx.imageSmoothingEnabled = true;
    sctx.imageSmoothingQuality = 'high';
    sctx.drawImage(cur, 0, 0, cw, ch, 0, 0, nw, nh);
    cur = step;
    cw = nw;
    ch = nh;
  }

  const out = document.createElement('canvas');
  out.width = dw;
  out.height = dh;
  const ctx = out.getContext('2d');
  if (!ctx) throw new CompressError('canvas_failed', '无法创建画布');
  // JPEG 没有 alpha 通道：先铺白底，否则带透明区的 PNG 截图会变成黑块。
  ctx.fillStyle = '#ffffff';
  ctx.fillRect(0, 0, dw, dh);
  ctx.imageSmoothingEnabled = true;
  ctx.imageSmoothingQuality = 'high';
  ctx.drawImage(cur, 0, 0, cw, ch, 0, 0, dw, dh);
  return out;
}

function canvasToJpeg(canvas: HTMLCanvasElement, quality: number): Promise<Blob> {
  return new Promise<Blob>((resolve, reject) => {
    canvas.toBlob(
      (blob) =>
        blob
          ? resolve(blob)
          : reject(new CompressError('encode_failed', '图片压缩失败，请重试或换一张图片')),
      'image/jpeg',
      quality,
    );
  });
}

/**
 * 把体积写成人类可读的单位。
 *
 * v0.20.2 修：旧实现用 `Math.max(1, …)` 兜底，导致 0–1023 字节全都显示成「1KB」。
 * 用户反馈里那句「解码失败（1KB）」其实是 0 字节文件，被这行代码硬抬成了 1KB，
 * 排查时差点误判成「一个很小的合法图片解不开」。**宁可说「0 字节」，也不许四舍五入
 * 到看起来合理的数字**。
 */
function sizeText(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 字节';
  if (bytes < 1024) return `${bytes} 字节`;
  if (bytes < 1024 * 1024) return `${Math.round(bytes / 1024)}KB`;
  return `${Math.round((bytes / (1024 * 1024)) * 10) / 10}MB`;
}

/**
 * 给透传的 blob 补上正确的 MIME。
 *
 * 为什么要包一层：`File.type` 是只读的，而安卓文件选择器经常给空串。空串一路传到
 * `fileForUpload` 会被当成 .jpg 命名（服务端靠嗅探字节不受伤，但抓包/日志会骗人，
 * 排查问题时非常误导）。这里只在类型不一致时才复制，正常情况零开销。
 */
function withType(blob: Blob, mime: string): Blob {
  if (!mime || blob.type === mime) return blob;
  try {
    return new Blob([blob], { type: mime });
  } catch {
    return blob;
  }
}

/** 用 FileReader 全量读取（iOS 11/12 没有 `blob.arrayBuffer()`，不能图省事）。 */
function readAll(blob: Blob): Promise<ArrayBuffer | null> {
  return new Promise((resolve) => {
    if (typeof FileReader === 'undefined') {
      resolve(null);
      return;
    }
    try {
      const fr = new FileReader();
      fr.onload = () => resolve(fr.result instanceof ArrayBuffer ? fr.result : null);
      fr.onerror = () => resolve(null);
      fr.onabort = () => resolve(null);
      fr.readAsArrayBuffer(blob);
    } catch {
      resolve(null);
    }
  });
}

/**
 * 防御「系统说 0 字节，其实内容可读」。
 *
 * 真机上出现过：相册里明明有图，`File.size` 报 0。两种成因都值得救一次：
 *   1. 某些平台对惰性物化的素材把 size 报成 0，内容其实拿得到；
 *   2. 云端素材在选中之后才落地，等一下再读就有。
 * 读不到就原样返回，让上层按「真空文件」处理 —— 这里**不猜、不伪造**。
 */
async function reviveEmptyBlob(file: Blob): Promise<Blob> {
  if (file.size > 0) return file;
  for (let attempt = 0; attempt < 2; attempt += 1) {
    if (attempt > 0) await new Promise((r) => setTimeout(r, 250));
    const bytes = await readAll(file);
    if (bytes && bytes.byteLength > 0) {
      // 用真实字节重建：size 从此正确，后面的嗅探/解码都按正常路径走。
      return new Blob([bytes], { type: file.type || '' });
    }
  }
  return file;
}

/**
 * 归一化图片。返回的 blob 可直接上传，也可直接 createObjectURL 预览。
 *
 * 三路分支（顺序不能乱，见文件头注释）：
 *   1. GIF —— 默认原样返回，绝不重编码（重编码只剩第一帧）。超体积直接抛
 *      gif_too_large：既然不能压，就别假装能压。这里的体积闸门是 GIF_MAX_BYTES
 *      （5MB），与选项里的 maxBytes 无关。调用方显式关掉 preserveGif
 *      （头像 / 封面：服务端反正会转 JPEG）时退回第 3 路，用各自的 maxBytes。
 *   2. PNG —— 体积与长边都达标就原样返回，保住 alpha 通道。
 *   3. 其余 —— 走 canvas 转白底 JPEG：先按目标长边压一次；超体积就降质量
 *      （每次 -0.12，最低 0.55），质量到底仍超就降长边（每次 ×0.82），最多
 *      6 轮。取「满足体积的最小尺寸」，实在压不下去就返回体积最小的那一版，
 *      不让发送失败。
 *
 * 透传分支的 blob 就是入参 File 本身（不是拷贝），调用方可以照常建 objectURL。
 */
export async function compressImage(input: Blob, opts: CompressOptions): Promise<CompressedImage> {
  const fileName = typeof File !== 'undefined' && input instanceof File ? input.name : '';

  // 0 字节要单独判，而且先救一次：真机上「相册里有图、File.size 报 0」是会发生的
  // （云端素材未落地 / 惰性物化）。救不回来才判定「系统没把数据交给网页」——
  // 这不是格式问题，让用户去「换格式」是错误指引。
  const file = input.size > 0 ? input : await reviveEmptyBlob(input);
  if (!file.size) {
    if (typeof console !== 'undefined' && typeof console.warn === 'function') {
      // 诊断信息只进控制台，不打扰用户；下次再报可以先看这行。
      console.warn('[dangerous] 选中的文件为空，系统未提供任何字节', {
        name: fileName,
        size: input.size,
        type: input.type,
        lastModified: input instanceof File ? input.lastModified : undefined,
      });
    }
    throw new CompressError(
      'empty_file',
      `选中的${fileName ? `「${fileName}」` : '文件'}是空的（0 字节）：系统没有把图片数据交给网页。请先在相册里打开这张图、等它加载完成后再选，或换一张图片`,
    );
  }

  // 先按魔数认格式，再决定走哪条路。**不要**用 file.type 判断：
  // 安卓部分机型给空串，HEIC 又常被改名 .jpg，只看 MIME 会误判。
  const sniffed = await sniffImageFormat(file);

  // ── 0. HEIC/HEIF：浏览器三家全解不了，先本地转 JPEG 再走正常流程 ──
  // 转出来的 blob type 已是 image/jpeg，后面的透传判断因此不会误判成原格式。
  let source: Blob = file;
  let format = sniffed;
  if (format === 'heic') {
    source = await heicToJpeg(file);
    format = 'jpeg';
  }

  const preserveGif = opts.preserveGif !== false;

  // ── 1. GIF：只校验，不处理 ────────────────────────────────
  // 体积闸门用 GIF_MAX_BYTES（5MB）而不是 opts.maxBytes（900KB）：GIF 不能压，
  // 拿静态图的目标体积去卡会把绝大多数表情包直接拒掉。见常量上的注释。
  if (format === 'gif' && preserveGif) {
    if (source.size > GIF_MAX_BYTES) {
      throw new CompressError(
        'gif_too_large',
        `GIF 动图不能超过 ${sizeText(GIF_MAX_BYTES)}，请换个更小的动图，或另存为 JPG/PNG`,
      );
    }
    // 仍然解一次拿真实宽高：一来校验它确实是图片，二来调用方要用尺寸排版。
    const probe = await decodeImage(source, format, { name: fileName, bytes: source.size });
    try {
      return {
        blob: withType(source, FORMAT_MIME.gif),
        width: probe.width,
        height: probe.height,
        originalWidth: probe.width,
        originalHeight: probe.height,
      };
    } finally {
      probe.release();
    }
  }

  let decoded: DecodedSource;
  try {
    decoded = await decodeImage(source, format, { name: fileName, bytes: source.size });
  } catch (err) {
    // ── 关键兜底：浏览器解不了，但服务端能解（TIFF / BMP / 超大图 OOM 等）──
    // 旧实现在这里直接判死，等于替服务端做了它本来做得更好的决定
    // （Go 侧 media.DecodeAutoOrient 支持 jpeg/png/gif/webp/bmp/tiff）。
    // 原样上传的代价只是流量，换来的是「本来能发出去的图现在能发」。
    if (serverCanDecode(format) && source.size <= PASSTHROUGH_MAX_BYTES) {
      return {
        blob: withType(source, FORMAT_MIME[format]),
        width: 0,
        height: 0,
        originalWidth: 0,
        originalHeight: 0,
      };
    }
    throw err;
  }
  try {
    const { width: sw, height: sh } = decoded;
    const longEdge = Math.max(sw, sh);

    // ── 2. PNG：达标就透传，转 JPEG 会把透明区刷成白底 ──────────
    if (format === 'png' && source.size <= opts.maxBytes && longEdge <= opts.maxEdge) {
      return { blob: withType(source, FORMAT_MIME.png), width: sw, height: sh, originalWidth: sw, originalHeight: sh };
    }

    // ── 3. 已经是 JPEG、尺寸和体积都达标：原样直传 ─────────────
    // 再走一遍 canvas 等于花钱把图弄糊（重编码只掉质量不涨信息），
    // 而服务端本来还会按自己的上限统一处理一次。
    if (format === 'jpeg' && source.size <= opts.maxBytes && longEdge <= opts.maxEdge) {
      return { blob: withType(source, FORMAT_MIME.jpeg), width: sw, height: sh, originalWidth: sw, originalHeight: sh };
    }

    let edge = Math.min(opts.maxEdge, longEdge);
    let quality = opts.quality ?? 0.82;
    let best: CompressedImage | null = null;

    for (let attempt = 0; attempt < 6; attempt += 1) {
      const scale = Math.min(1, edge / longEdge);
      const dw = Math.max(1, Math.round(sw * scale));
      const dh = Math.max(1, Math.round(sh * scale));
      const canvas = drawScaled(decoded.source, sw, sh, dw, dh);
      const blob = await canvasToJpeg(canvas, quality);
      const candidate: CompressedImage = {
        blob,
        width: dw,
        height: dh,
        originalWidth: sw,
        originalHeight: sh,
      };
      // canvas 用完即弃，帮助手机尽早释放内存。
      canvas.width = 0;
      canvas.height = 0;
      if (!best || candidate.blob.size < best.blob.size) best = candidate;
      if (blob.size <= opts.maxBytes) return candidate;

      if (quality > 0.55) {
        quality = Math.max(0.55, quality - 0.12);
      } else {
        edge = Math.max(320, Math.round(edge * 0.82));
      }
    }
    return best as CompressedImage;
  } finally {
    decoded.release();
  }
}

/** 归一化结果对应的文件名后缀（透传时 PNG/GIF 不能硬写成 .jpg）。 */
const IMAGE_EXT: Record<string, string> = {
  'image/jpeg': 'jpg',
  'image/png': 'png',
  'image/gif': 'gif',
  'image/webp': 'webp',
  'image/bmp': 'bmp',
  'image/tiff': 'tiff',
};

/**
 * 把归一化结果包成上传用的 File。
 *
 * 为什么不固定 `new File([blob], 'avatar.jpg', {type:'image/jpeg'})`：透传分支
 * 的 blob 是 GIF/PNG 原文件，硬写 .jpg + image/jpeg 会让 multipart 的 part 头
 * 与实际字节不符（服务端靠嗅探字节不受伤，但抓包 / 日志会骗人）。
 *
 * 映射（blob.type → 文件名扩展名，type 一律原样写进 File）：
 *   image/jpeg → .jpg    image/png → .png    image/gif → .gif
 *   image/webp → .webp   image/bmp → .bmp    image/tiff → .tiff
 * 表外 mime → 取 subtype 的字母数字部分（image/avif → .avif、image/svg+xml → .svg），
 * 让文件名不撒谎；blob.type 为空（iOS 上原始 File 常见）或 subtype 取不出来时
 * 回落 .jpg + image/jpeg。
 */
export function fileForUpload(blob: Blob, baseName: string): File {
  const type = (blob.type || 'image/jpeg').toLowerCase();
  const ext = IMAGE_EXT[type] || subtypeExt(type) || 'jpg';
  return new File([blob], `${baseName}.${ext}`, { type });
}

/** 表外 mime 的兜底扩展名：`image/svg+xml` → `svg`，`image/avif` → `avif`。 */
function subtypeExt(type: string): string {
  const slash = type.indexOf('/');
  if (slash < 0) return '';
  return type
    .slice(slash + 1)
    .split('+')[0]
    .replace(/[^a-z0-9]/g, '');
}

/** 头像上传：本地归一化到 256 / ≤120KB，服务端再统一缩一次并返回 avatar_object。 */
export async function uploadAvatar(
  file: File,
  onProgress?: (p: UploadProgress) => void,
): Promise<UploadResult> {
  const compressed = await compressImage(file, AVATAR_IMAGE_OPTIONS);
  const form = new FormData();
  form.append('file', fileForUpload(compressed.blob, 'avatar'));
  const res = await uploadXHR('/me/avatar', form, onProgress);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as UploadResult;
}

/**
 * 聊天图片上传。传进来的是已经归一化过的 blob（见 compressImage），这里不再重复压缩：
 * 调用方需要那份 blob 在本地立刻显示，二次压缩既浪费算力也拿不到预览。
 */
export async function uploadImage(
  image: Blob,
  meta: { conversation_type: string; peer_id?: number; room_id?: number },
  onProgress?: (p: UploadProgress) => void,
): Promise<UploadResult> {
  const form = new FormData();
  form.append('file', fileForUpload(image, 'image'));
  form.append('conversation_type', meta.conversation_type);
  if (meta.peer_id != null) form.append('peer_id', String(meta.peer_id));
  if (meta.room_id != null) form.append('room_id', String(meta.room_id));
  const res = await uploadXHR('/images', form, onProgress);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as UploadResult;
}

/**
 * 朋友圈图片上传（v0.10.0）：与聊天图片同一条加密管线，只是落库归属键不同。
 * 同样接收「已归一化的 blob」，本地预览由调用方用同一个 blob 生成 objectURL。
 */
export async function uploadMomentImage(
  image: Blob,
  onProgress?: (p: UploadProgress) => void,
): Promise<UploadResult> {
  const form = new FormData();
  form.append('file', fileForUpload(image, 'moment'));
  const res = await uploadXHR('/moments/images', form, onProgress);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as UploadResult;
}

/** 朋友圈封面上传（v0.11.0）：同样收「已归一化的 blob」，返回新的 cover_object。 */
export async function uploadMomentCover(
  image: Blob,
  onProgress?: (p: UploadProgress) => void,
): Promise<MomentCover> {
  const form = new FormData();
  form.append('file', fileForUpload(image, 'cover'));
  const res = await uploadXHR('/me/moments-cover', form, onProgress);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as MomentCover;
}

/**
 * 公众号图片上传（v0.33.0）：与朋友圈图片同一条加密管线，归属键换成 a:<作者>。
 * 同样接收「已归一化的 blob」，本地预览由调用方用同一个 blob 生成 objectURL。
 */
export async function uploadArticleImage(
  image: Blob,
  onProgress?: (p: UploadProgress) => void,
): Promise<UploadResult> {
  const form = new FormData();
  form.append('file', fileForUpload(image, 'article'));
  const res = await uploadXHR('/articles/images', form, onProgress);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as UploadResult;
}
