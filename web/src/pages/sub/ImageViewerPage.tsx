// 图片查看器：放大查看聊天图片；410 过期显示占位，不静默失败。
// 聊天里已经下载过的图直接复用气泡的缓存地址，点开即显示，不再走一次服务端解密。
import { useEffect, useState } from 'react';
import { apiBlob, ApiError } from '../../api';
import { getCachedImageUrl } from '../../components/ImageMessage';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';

export default function ImageViewerPage() {
  const nav = useSubNav();
  const params = nav.current?.params ?? {};
  const blobId = params.blob_id ?? '';

  const [url, setUrl] = useState<string | null>(() => (blobId ? getCachedImageUrl(blobId) : null));
  const [expired, setExpired] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    const cached = blobId ? getCachedImageUrl(blobId) : null;
    if (cached) {
      setUrl(cached);
      setExpired(false);
      setError('');
      return;
    }
    let alive = true;
    let localUrl: string | null = null;
    setUrl(null);
    setExpired(false);
    setError('');
    if (!blobId) {
      setError('缺少图片参数');
      return;
    }
    apiBlob(`/images/${blobId}`)
      .then((blob) => {
        if (!alive) return;
        localUrl = URL.createObjectURL(blob);
        setUrl(localUrl);
      })
      .catch((e) => {
        if (alive && e instanceof ApiError && e.code === 'image_expired') setExpired(true);
        else if (alive) setError(e instanceof Error ? e.message : String(e));
      });
    return () => {
      alive = false;
      if (localUrl) URL.revokeObjectURL(localUrl);
    };
  }, [blobId]);

  return (
    <SubPage title="图片" onBack={nav.pop}>
      <div className="img-viewer">
        {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
        {expired && <div className="img-expired">图片已过期</div>}
        {url && <img className="img-viewer-img" src={url} alt="图片" />}
        {!url && !expired && !error && <div className="empty">加载中…</div>}
      </div>
    </SubPage>
  );
}
