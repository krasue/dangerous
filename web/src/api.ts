// API 封装：同源 /api/v1 请求，token 从 localStorage 读取，统一错误抛出。
// 所有外部数据由调用方走 React 文本渲染，天然防 XSS；密码不落 localStorage。

import { newId } from './uuid';
import { nativeSetToken } from './native';

interface ApiErrorBody {
  error?: { code?: string; message?: string };
}

export class ApiError extends Error {
  code: string;
  /**
   * 网络层失败（连不上 / 网关错误），而不是业务拒绝。
   *
   * 单独一个字段而不是多写一个 code，是因为上层对这两种的处置完全不同：
   * 业务拒绝要展示给用户，网络失败则要考虑「换一台服务器」（P3）。
   * 混在 code 里会让每个调用点都得记一遍「哪几个 code 算连不上」。
   */
  unreachable: boolean;
  constructor(code: string, message: string, unreachable = false) {
    super(message);
    this.code = code;
    this.unreachable = unreachable;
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

// ── 节点不可达的连续计数（v0.25.0 / P3）────────────────────
//
// 单次失败不能当作「服务器挂了」：手机切网、进电梯、cpolar 抖动都会失败一次。
// 连续 3 次 + 每次都真的没连上，才值得把用户送到另一台服务器。
//
// 阈值放在这里而不是各调用点，是因为「连续」这个状态只有请求层看得见；
// 放到 UI 层就变成了每个组件各自数数，最后没人说得清到底几次算挂。
const UNREACHABLE_THRESHOLD = 3;
let unreachableStreak = 0;
let unreachableHandler: (() => void) | null = null;

/** 注册「连续不可达」回调（由 NodeGuard 挂载）。传 null 注销。 */
export function onNodeUnreachable(cb: (() => void) | null): void {
  unreachableHandler = cb;
  unreachableStreak = 0;
}

function noteUnreachable(): void {
  unreachableStreak += 1;
  if (unreachableStreak < UNREACHABLE_THRESHOLD) {
    return;
  }
  // 先清零再回调：回调里多半会跳页，不清零会在跳转前再触发两次。
  unreachableStreak = 0;
  if (unreachableHandler) {
    const h = unreachableHandler;
    h();
  }
}

export async function api<T>(path: string, opts: RequestInit = {}): Promise<T> {
  const t = getToken();
  let res: Response;
  try {
    res = await fetch('/api/v1' + path, {
      ...opts,
      headers: {
        'Content-Type': 'application/json',
        ...(t ? { Authorization: `Bearer ${t}` } : {}),
        ...(opts.headers || {}),
      },
    });
  } catch {
    // fetch 只在「请求根本没发出去」或「连接被切断」时抛：DNS、TLS、
    // 服务器进程没了、超时都会走到这里。这正是「这台节点挂了」的定义。
    noteUnreachable();
    throw new ApiError('node_unreachable', '无法连接服务器', true);
  }
  if (res.status === 204) {
    return undefined as T;
  }
  const data = (await res.json().catch(() => ({}))) as ApiErrorBody & Record<string, unknown>;
  if (!res.ok) {
    const code = data.error?.code ?? 'http_error';
    const message = data.error?.message ?? `HTTP ${res.status}`;
    // 502/504 是**网关**给的，说明请求到了前面但没到后端（或后端超时），
    // 对客户端而言等价于「这台节点不可用」。503 不在此列：它有明确业务码
    // （db_unavailable 等），是否换节点应交由上层按语义决定。
    if (res.status === 502 || res.status === 504) {
      noteUnreachable();
    }
    throw new ApiError(code, message, res.status === 502 || res.status === 504);
  }
  // 有任何一次成功就归零：抖动的网络里偶尔通一次，说明节点还活着。
  unreachableStreak = 0;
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
