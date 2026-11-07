// 上传封装：canvas 压缩到 JPEG + XHR 进度 + iOS File 显式带 type（AC-26/27）。
// SHA256 幂等由服务端计算（命中返回 {blob_id, deduplicated:true}），前端无需处理。
import { uploadXHR, toApiError } from './api';
import type { UploadProgress } from './api';
import type { UploadResult } from './types';

/** 用 canvas 把图片压缩成 JPEG（限制最长边，控制体积）。 */
async function compressToJpeg(file: Blob, maxEdge: number, quality: number): Promise<Blob> {
  const bitmap = await createImageBitmap(file);
  const scale = Math.min(1, maxEdge / Math.max(bitmap.width, bitmap.height));
  const w = Math.max(1, Math.round(bitmap.width * scale));
  const h = Math.max(1, Math.round(bitmap.height * scale));
  const canvas = document.createElement('canvas');
  canvas.width = w;
  canvas.height = h;
  const ctx = canvas.getContext('2d');
  if (!ctx) throw new Error('无法创建画布');
  ctx.drawImage(bitmap, 0, 0, w, h);
  bitmap.close?.();
  return await new Promise<Blob>((resolve, reject) => {
    canvas.toBlob(
      (blob) => (blob ? resolve(blob) : reject(new Error('图片压缩失败'))),
      'image/jpeg',
      quality,
    );
  });
}

/** 头像上传：multipart `file`（禁用 multiple），服务端缩到 256 JPEG 后返回 avatar_object。 */
export async function uploadAvatar(
  file: File,
  onProgress?: (p: UploadProgress) => void,
): Promise<UploadResult> {
  // 上传前先在本地压缩到头像显示尺寸（最长边 256px），不传原图，减小上行体积。
  const jpeg = await compressToJpeg(file, 256, 0.9);
  const form = new FormData();
  // iOS 上原始 File.type 可能为空，显式用 type='image/jpeg' 重新打包，确保 multipart 正确。
  form.append('file', new File([jpeg], 'avatar.jpg', { type: 'image/jpeg' }));
  const res = await uploadXHR('/me/avatar', form, onProgress);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as UploadResult;
}

/** 图片上传：multipart `file` + 文本字段 conversation_type / peer_id / room_id。 */
export async function uploadImage(
  file: File,
  meta: { conversation_type: string; peer_id?: number; room_id?: number },
  onProgress?: (p: UploadProgress) => void,
): Promise<UploadResult> {
  const jpeg = await compressToJpeg(file, 1280, 0.85);
  const form = new FormData();
  form.append('file', new File([jpeg], 'image.jpg', { type: 'image/jpeg' }));
  form.append('conversation_type', meta.conversation_type);
  if (meta.peer_id != null) form.append('peer_id', String(meta.peer_id));
  if (meta.room_id != null) form.append('room_id', String(meta.room_id));
  const res = await uploadXHR('/images', form, onProgress);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as UploadResult;
}
