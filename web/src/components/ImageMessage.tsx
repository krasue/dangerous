// 聊天图片气泡：GET /api/v1/images/{blob_id} → Blob 渲染；410 过期显示占位，不静默失败。
import { useEffect, useState } from 'react';
import { apiBlob, ApiError } from '../api';

export interface ImageMessageProps {
  blobId: string;
  onClick?: () => void;
}

export function ImageMessage({ blobId, onClick }: ImageMessageProps) {
  const [url, setUrl] = useState<string | null>(null);
  const [expired, setExpired] = useState(false);

  useEffect(() => {
    let alive = true;
    let localUrl: string | null = null;
    setUrl(null);
    setExpired(false);
    apiBlob(`/images/${blobId}`)
      .then((blob) => {
        if (!alive) return;
        localUrl = URL.createObjectURL(blob);
        setUrl(localUrl);
      })
      .catch((e) => {
        if (alive && e instanceof ApiError && e.code === 'image_expired') setExpired(true);
      });
    return () => {
      alive = false;
      if (localUrl) URL.revokeObjectURL(localUrl);
    };
  }, [blobId]);

  if (expired) {
    return <div className="img-msg img-msg--expired">图片已过期</div>;
  }
  return (
    <button type="button" className="img-msg" onClick={onClick}>
      {url ? <img src={url} alt="图片" /> : <span className="img-loading">加载中…</span>}
    </button>
  );
}
