// API 封装：同源 /api/v1 请求，token 从 localStorage 读取，统一错误抛出。
// 所有外部数据由调用方走 React 文本渲染，天然防 XSS；密码不落 localStorage。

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

export function getToken(): string | null {
  return localStorage.getItem(TOKEN_KEY);
}

export function setToken(t: string | null): void {
  if (t) {
    localStorage.setItem(TOKEN_KEY, t);
  } else {
    localStorage.removeItem(TOKEN_KEY);
  }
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
