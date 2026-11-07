// 聊天图片气泡：GET /api/v1/images/{blob_id} → Blob 渲染；410 过期显示占位，不静默失败。
//
// v0.9.2 加了一层进程内缓存：同一条消息会随滚动、上下翻页、发送回执反复重渲染，
// 每次都重新请求（服务端还要解密 + 读盘）既慢又费流量。缓存按 blob_id 存
// objectURL，超过上限淘汰最早的并 revoke，避免长期挂着几十张图的内存。
import { useEffect, useState } from 'react';
import { apiBlob, ApiError } from '../api';

/** blob_id → objectURL。生命周期跟随页面，不做持久化。 */
const urlCache = new Map<string, string>();
/** 正在下载中的请求：同一张图同时被多个气泡请求时只发一次。 */
const inflight = new Map<string, Promise<string>>();
const MAX_CACHED = 80;

function remember(blobId: string, url: string): void {
  urlCache.set(blobId, url);
  while (urlCache.size > MAX_CACHED) {
    const oldest = urlCache.keys().next().value;
    if (oldest === undefined) break;
    const stale = urlCache.get(oldest);
    urlCache.delete(oldest);
    if (stale) URL.revokeObjectURL(stale);
  }
}

/** 已经下载过的图片地址（查看大图时可秒开，不必再走一次解密下载）。 */
export function getCachedImageUrl(blobId: string): string | null {
  return urlCache.get(blobId) ?? null;
}

function loadImageUrl(blobId: string): Promise<string> {
  const cached = urlCache.get(blobId);
  if (cached) return Promise.resolve(cached);
  const running = inflight.get(blobId);
  if (running) return running;
  const task = apiBlob(`/images/${blobId}`)
    .then((blob) => {
      const url = URL.createObjectURL(blob);
      remember(blobId, url);
      return url;
    })
    .finally(() => {
      inflight.delete(blobId);
    });
  inflight.set(blobId, task);
  return task;
}

export interface ImageMessageProps {
  blobId: string;
  onClick?: () => void;
}

export function ImageMessage({ blobId, onClick }: ImageMessageProps) {
  const [url, setUrl] = useState<string | null>(() => urlCache.get(blobId) ?? null);
  const [expired, setExpired] = useState(false);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    const cached = urlCache.get(blobId);
    if (cached) {
      setUrl(cached);
      setExpired(false);
      setFailed(false);
      return;
    }
    let alive = true;
    setUrl(null);
    setExpired(false);
    setFailed(false);
    loadImageUrl(blobId)
      .then((u) => {
        if (alive) setUrl(u);
      })
      .catch((e) => {
        if (!alive) return;
        if (e instanceof ApiError && e.code === 'image_expired') setExpired(true);
        else setFailed(true);
      });
    return () => {
      alive = false;
    };
  }, [blobId]);

  if (expired) {
    return <div className="img-msg img-msg--expired">图片已过期</div>;
  }
  if (failed) {
    return (
      <button
        type="button"
        className="img-msg img-msg--expired"
        onClick={() => {
          setFailed(false);
          loadImageUrl(blobId)
            .then(setUrl)
            .catch(() => setFailed(true));
        }}
      >
        图片加载失败，点此重试
      </button>
    );
  }
  if (!url) {
    return (
      <button type="button" className="img-msg img-msg--loading" onClick={onClick}>
        <span className="img-loading">加载中…</span>
      </button>
    );
  }
  return (
    <button type="button" className="img-msg" onClick={onClick}>
      <img src={url} alt="图片" loading="lazy" decoding="async" />
    </button>
  );
}
