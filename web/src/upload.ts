// 上传封装：本地压缩 → canvas 出 JPEG → XHR 带进度上传。
//
// v0.9.2 把「压缩」独立成一条可复用的管线，原因有三个，都是真机上撞出来的：
//   1. 手机相册的照片动辄 4000–8000px、单张 5–10MB，直传要等很久甚至超时；
//   2. iOS 的 canvas 有像素面积上限（约 1670 万），把 4800 万像素的原图一次
//      drawImage 到小画布上会得到一张空白图 —— 必须分步减半降采样；
//   3. iPhone 竖拍照片的方向写在 EXIF 里，不按 EXIF 解码就会躺倒。
//
// 所以这里先按 EXIF 解码，再逐级减半缩到目标长边，最后压成白底 JPEG，
// 并在超过目标体积时继续降质 / 降边。调用方拿到的是可以直接上传、也可以
// 立刻用 URL.createObjectURL 显示在聊天里的成品。
import { uploadXHR, toApiError } from './api';
import type { UploadProgress } from './api';
import type { MomentCover, UploadResult } from './types';

/** 单块画布的像素面积上限（Safari / iOS 约 16.7M，留一点余量）。 */
const MAX_CANVAS_AREA = 16_000_000;

export interface CompressOptions {
  /** 压缩后长边上限（px）。 */
  maxEdge: number;
  /** 压缩后体积目标（字节）；未达标时继续降质 / 降边。 */
  maxBytes: number;
  /** 起始 JPEG 质量（0–1）。 */
  quality?: number;
}

export interface CompressedImage {
  blob: Blob;
  width: number;
  height: number;
  originalWidth: number;
  originalHeight: number;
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
};

interface DecodedSource {
  source: CanvasImageSource;
  width: number;
  height: number;
  release: () => void;
}

/**
 * 解码图片。优先 createImageBitmap（带 EXIF 方向），失败退回 <img>（老 Safari）。
 * 两条路都失败时抛出可读的中文错误——最常见的是 Chrome 不认 HEIC。
 */
async function decodeImage(file: Blob): Promise<DecodedSource> {
  try {
    const bitmap = await createImageBitmap(file, { imageOrientation: 'from-image' });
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
    const bitmap = await createImageBitmap(file);
    return {
      source: bitmap,
      width: bitmap.width,
      height: bitmap.height,
      release: () => bitmap.close?.(),
    };
  } catch {
    /* 继续走 <img> 兜底 */
  }
  const url = URL.createObjectURL(file);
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
    throw new Error('这张图片的格式浏览器无法识别（HEIC 等），请另存为 JPG/PNG 后再发送');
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
  if (!ctx) throw new Error('无法创建画布');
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
      (blob) => (blob ? resolve(blob) : reject(new Error('图片压缩失败'))),
      'image/jpeg',
      quality,
    );
  });
}

/**
 * 压缩图片。返回的 blob 可直接上传，也可直接 createObjectURL 预览。
 *
 * 策略：先按目标长边压一次；超体积就降质量（每次 -0.12，最低 0.55），
 * 质量到底仍超就降长边（每次 ×0.82），最多 6 轮。取「满足体积的最小尺寸」，
 * 实在压不下去就返回体积最小的那一版，不让发送失败。
 */
export async function compressImage(file: Blob, opts: CompressOptions): Promise<CompressedImage> {
  const decoded = await decodeImage(file);
  try {
    const { width: sw, height: sh } = decoded;
    const longEdge = Math.max(sw, sh);

    // 已经是 JPEG、尺寸和体积都达标：原样直传。
    // 再走一遍 canvas 等于花钱把图弄糊（重编码只掉质量不涨信息），
    // 而服务端本来还会按自己的上限统一处理一次。
    if (file.type === 'image/jpeg' && file.size <= opts.maxBytes && longEdge <= opts.maxEdge) {
      return { blob: file, width: sw, height: sh, originalWidth: sw, originalHeight: sh };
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

/** 头像上传：本地压到 256 / ≤120KB，服务端再统一缩一次并返回 avatar_object。 */
export async function uploadAvatar(
  file: File,
  onProgress?: (p: UploadProgress) => void,
): Promise<UploadResult> {
  const compressed = await compressImage(file, AVATAR_IMAGE_OPTIONS);
  const form = new FormData();
  // iOS 上原始 File.type 可能为空，显式用 type='image/jpeg' 重新打包，确保 multipart 正确。
  form.append('file', new File([compressed.blob], 'avatar.jpg', { type: 'image/jpeg' }));
  const res = await uploadXHR('/me/avatar', form, onProgress);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as UploadResult;
}

/**
 * 聊天图片上传。传进来的是已经压好的 JPEG（见 compressImage），这里不再重复压缩：
 * 调用方需要那份 blob 在本地立刻显示，二次压缩既浪费算力也拿不到预览。
 */
export async function uploadImage(
  jpeg: Blob,
  meta: { conversation_type: string; peer_id?: number; room_id?: number },
  onProgress?: (p: UploadProgress) => void,
): Promise<UploadResult> {
  const form = new FormData();
  form.append('file', new File([jpeg], 'image.jpg', { type: 'image/jpeg' }));
  form.append('conversation_type', meta.conversation_type);
  if (meta.peer_id != null) form.append('peer_id', String(meta.peer_id));
  if (meta.room_id != null) form.append('room_id', String(meta.room_id));
  const res = await uploadXHR('/images', form, onProgress);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as UploadResult;
}

/**
 * 朋友圈图片上传（v0.10.0）：与聊天图片同一条加密管线，只是落库归属键不同。
 * 同样接收「已压好的 JPEG」，本地预览由调用方用同一个 blob 生成 objectURL。
 */
export async function uploadMomentImage(
  jpeg: Blob,
  onProgress?: (p: UploadProgress) => void,
): Promise<UploadResult> {
  const form = new FormData();
  form.append('file', new File([jpeg], 'moment.jpg', { type: 'image/jpeg' }));
  const res = await uploadXHR('/moments/images', form, onProgress);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as UploadResult;
}

/** 朋友圈封面上传（v0.11.0）：同样收「已压好的 JPEG」，返回新的 cover_object。 */
export async function uploadMomentCover(
  jpeg: Blob,
  onProgress?: (p: UploadProgress) => void,
): Promise<MomentCover> {
  const form = new FormData();
  form.append('file', new File([jpeg], 'cover.jpg', { type: 'image/jpeg' }));
  const res = await uploadXHR('/me/moments-cover', form, onProgress);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as MomentCover;
}
