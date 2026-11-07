// 头像组件：从 GET /api/v1/avatars/{object_key} 取 Blob 渲染（绝不把 Bearer 带进 <img src>）。
// 无 object_key 或加载失败时用昵称首字母占位。
//
// 性能要点（v0.8.4）：
// 1) 模块级 urlCache 缓存 objectKey → objectURL，同人头像在会话列表 / 聊天 / 通讯录之间复用同一次下载；
// 2) 模块级 inflight 对同一 objectKey 的并发请求去重（20+ 个列表项同时挂载只发 1 个请求）；
// 3) 失败重试 2 次（200ms / 600ms），避免弱网或 Pi 4 偶发超时后永久停留在首字母；
// 4) 缓存上限 300 条，按插入顺序淘汰，淘汰时才 revokeObjectURL（URL 归缓存所有，卸载不 revoke）。
import { useEffect, useRef, useState } from 'react';
import { apiBlob } from '../api';

export interface AvatarProps {
  objectKey: string | null;
  name: string;
  size?: number;
  className?: string;
  /** 头像归属：user=个人头像（/avatars），room=群头像（/room-avatars）。v0.9.0 起支持群头像。 */
  scope?: 'user' | 'room';
}

/** objectURL 缓存上限：超出一律按插入顺序淘汰最旧一条。 */
const MAX_CACHE_ENTRIES = 300;

/** 失败重试的等待毫秒数（长度即重试次数）。 */
const RETRY_DELAYS_MS: readonly number[] = [200, 600];

/** objectKey → objectURL。 */
const urlCache = new Map<string, string>();
/** objectKey → 正在进行的加载 Promise（并发去重）。 */
const inflight = new Map<string, Promise<string>>();

/** 淘汰最旧的缓存项，并在淘汰时释放 objectURL。 */
function evictOverflow(): void {
  while (urlCache.size > MAX_CACHE_ENTRIES) {
    const oldest = urlCache.keys().next();
    if (oldest.done) return;
    const staleKey = oldest.value;
    const staleUrl = urlCache.get(staleKey);
    urlCache.delete(staleKey);
    if (staleUrl) URL.revokeObjectURL(staleUrl);
  }
}

/** 简单延迟，用于重试节流。 */
function delay(ms: number): Promise<void> {
  return new Promise<void>((resolve) => {
    setTimeout(resolve, ms);
  });
}

/**
 * 加载头像并返回 objectURL。
 * 命中 urlCache 直接返回；命中 inflight 复用同一 Promise；否则发起请求（失败重试 2 次）。
 */
function loadAvatar(objectKey: string, scope: 'user' | 'room'): Promise<string> {
  const cacheKey = `${scope}:${objectKey}`;
  const cached = urlCache.get(cacheKey);
  if (cached) return Promise.resolve(cached);
  const pending = inflight.get(cacheKey);
  if (pending) return pending;

  const url = scope === 'room' ? `/room-avatars/${objectKey}` : `/avatars/${objectKey}`;

  const task = (async (): Promise<string> => {
    let lastError: unknown = new Error('头像加载失败');
    for (let attempt = 0; attempt <= RETRY_DELAYS_MS.length; attempt += 1) {
      try {
        const blob = await apiBlob(url);
        const objectUrl = URL.createObjectURL(blob);
        urlCache.set(cacheKey, objectUrl);
        evictOverflow();
        return objectUrl;
      } catch (err) {
        lastError = err;
        const wait = RETRY_DELAYS_MS[attempt];
        if (wait === undefined) break; // 重试次数用尽
        await delay(wait);
      }
    }
    throw lastError;
  })().finally(() => {
    inflight.delete(cacheKey);
  });

  inflight.set(cacheKey, task);
  return task;
}

export function Avatar({ objectKey, name, size, className, scope = 'user' }: AvatarProps) {
  const cacheKey = objectKey ? `${scope}:${objectKey}` : '';
  // 首帧若缓存已命中则同步置入，避免每次挂载都先闪一下首字母。
  const [url, setUrl] = useState<string | null>(() =>
    cacheKey ? (urlCache.get(cacheKey) ?? null) : null,
  );
  const imgRef = useRef<HTMLImageElement | null>(null);

  useEffect(() => {
    if (!objectKey) {
      setUrl(null);
      return;
    }
    const cached = urlCache.get(cacheKey);
    if (cached) {
      setUrl(cached);
      return;
    }
    let alive = true;
    setUrl(null);
    loadAvatar(objectKey, scope)
      .then((objectUrl) => {
        if (alive) setUrl(objectUrl);
      })
      .catch(() => {
        // 头像缺失 / 无权限 / 重试后仍失败：保留文字首字母，不报错。
      });
    return () => {
      alive = false;
    };
  }, [objectKey, scope, cacheKey]);

  // 命中缓存时 <img> 可能在下一次 effect 前就已 complete，这里补一次 data-loaded 触发淡入。
  useEffect(() => {
    const el = imgRef.current;
    if (el && el.complete && el.naturalWidth > 0) el.dataset.loaded = '1';
  }, [url]);

  const initial = name ? name.charAt(0).toUpperCase() : '';
  const style = size ? { width: size, height: size, flex: '0 0 auto' as const } : undefined;
  return (
    <span className={`avatar ${className ?? ''}`} style={style} aria-hidden="true">
      {url ? (
        <img
          ref={imgRef}
          className="avatar-img"
          src={url}
          alt=""
          draggable={false}
          onLoad={(e) => {
            e.currentTarget.dataset.loaded = '1';
          }}
          onError={() => {
            // blob 不可解码 / objectURL 在加载完成前被 LRU 淘汰：退回文字首字母，
            // 否则配着 .avatar-img{opacity:0} 会永久只剩灰底。
            setUrl(null);
          }}
        />
      ) : (
        initial
      )}
    </span>
  );
}
