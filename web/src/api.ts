// API 封装：同源 /api/v1 请求，token 从 localStorage 读取，统一错误抛出。
// 所有外部数据由调用方走 React 文本渲染，天然防 XSS；密码不落 localStorage。

import { newId } from './uuid';
import { nativeSetToken } from './native';

interface ApiErrorBody {
  error?: { code?: string; message?: string };
}

export class ApiError extends Error {
  code: string;
  constructor(code: string, message: string) {
    super(message);
    this.code = code;
  }
}

const TOKEN_KEY = 'dangerous.token';
const DEVICE_KEY = 'dangerous.device_key';

export function getToken(): string | null {
  return localStorage.getItem(TOKEN_KEY);
}

export function setToken(t: string | null): void {
  if (t) {
    localStorage.setItem(TOKEN_KEY, t);
  } else {
    localStorage.removeItem(TOKEN_KEY);
  }
  // v0.16.0：安卓容器里同步给原生层（Keystore 存储 + 启停推送服务）。
  // 普通浏览器无此对象，是空操作。
  nativeSetToken(t);
}

export async function api<T>(path: string, opts: RequestInit = {}): Promise<T> {
  const t = getToken();
  const res = await fetch('/api/v1' + path, {
    ...opts,
    headers: {
      'Content-Type': 'application/json',
      ...(t ? { Authorization: `Bearer ${t}` } : {}),
      ...(opts.headers || {}),
    },
  });
  if (res.status === 204) {
    return undefined as T;
  }
  const data = (await res.json().catch(() => ({}))) as ApiErrorBody & Record<string, unknown>;
  if (!res.ok) {
    const code = data.error?.code ?? 'http_error';
    const message = data.error?.message ?? `HTTP ${res.status}`;
    throw new ApiError(code, message);
  }
  return data as T;
}

/**
 * 二进制资源（头像 / 图片）：fetch + Bearer → Blob，由调用组件自行
 * `URL.createObjectURL` / `revokeObjectURL`。严禁在 <img src> 上直接带 Bearer。
 * 410 表示资源过期 / 缺失，单独抛 code=`image_expired`。
 */
export async function apiBlob(path: string): Promise<Blob> {
  const t = getToken();
  const res = await fetch('/api/v1' + path, {
    headers: t ? { Authorization: `Bearer ${t}` } : {},
  });
  if (res.status === 410) {
    throw new ApiError('image_expired', '图片已过期');
  }
  if (!res.ok) {
    const data = (await res.json().catch(() => ({}))) as ApiErrorBody;
    const code = data.error?.code ?? 'http_error';
    const message = data.error?.message ?? `HTTP ${res.status}`;
    throw new ApiError(code, message);
  }
  return res.blob();
}

export interface UploadProgress {
  loaded: number;
  total: number;
}

/**
 * 带进度的 XHR 上传（fetch 不支持 upload progress）。用于头像与图片。
 * 返回标准的 Web Response，调用方按 .ok / .json() 处理，非 2xx 自行抛错。
 * 进度回调在每次 chunk 触发（仅当 lengthComputable）。
 */
export function uploadXHR(
  path: string,
  form: FormData,
  onProgress?: (p: UploadProgress) => void,
  signal?: AbortSignal,
): Promise<Response> {
  return new Promise<Response>((resolve, reject) => {
    const t = getToken();
    const xhr = new XMLHttpRequest();
    xhr.open('POST', '/api/v1' + path);
    if (t) xhr.setRequestHeader('Authorization', `Bearer ${t}`);
    xhr.responseType = 'blob';
    xhr.upload.addEventListener('progress', (e) => {
      if (onProgress && e.lengthComputable) onProgress({ loaded: e.loaded, total: e.total });
    });
    xhr.addEventListener('load', () => {
      resolve(new Response(xhr.response as Blob, { status: xhr.status }));
    });
    xhr.addEventListener('error', () => reject(new ApiError('network_error', '网络错误，上传失败')));
    xhr.addEventListener('abort', () => reject(new DOMException('上传已取消', 'AbortError')));
    if (signal) {
      if (signal.aborted) xhr.abort();
      else signal.addEventListener('abort', () => xhr.abort(), { once: true });
    }
    xhr.send(form);
  });
}

/** 把 uploadXHR 的 Response 解析成 ApiError（与 api() 一致的错误体形状）。 */
export async function toApiError(res: Response): Promise<ApiError> {
  const data = (await res.json().catch(() => ({}))) as ApiErrorBody;
  return new ApiError(data.error?.code ?? 'http_error', data.error?.message ?? `HTTP ${res.status}`);
}

/** POST /api/v1/ws/ticket → {ticket, expires_in}。 */
export interface WsTicket {
  ticket: string;
  expires_in: number;
}

export async function getWsTicket(): Promise<WsTicket> {
  return api<WsTicket>('/ws/ticket', { method: 'POST' });
}

/**
 * 客户端稳定的设备标识：首次生成一次并持久化（localStorage）。
 * 作为 WS 的 device_id，以及发送消息可选的 device_key（抑制本设备 REST 回声）。
 * 隐私模式不可用时退化为每次启动的临时串（仅影响多设备去重精度，不阻塞功能）。
 *
 * v0.9.4：不再直接调用 crypto.randomUUID —— 旧版 iOS / 微信 X5 / 老安卓 WebView
 * 没有这个方法，抛「crypto.randomUUID is not a function」会连带打挂发送流程。
 * 统一走 newId() 的三级降级。
 */
export function getDeviceKey(): string {
  try {
    const existing = localStorage.getItem(DEVICE_KEY);
    if (existing) return existing;
    const key = newId();
    localStorage.setItem(DEVICE_KEY, key);
    return key;
  } catch {
    return newId();
  }
}
