// 头像组件：从 GET /api/v1/avatars/{object_key} 取 Blob 渲染（绝不把 Bearer 带进 <img src>）。
// 无 object_key 或加载失败时用昵称首字母占位；组件卸载 / key 变化时 revokeObjectURL。
import { useEffect, useRef, useState } from 'react';
import { apiBlob } from '../api';

export interface AvatarProps {
  objectKey: string | null;
  name: string;
  size?: number;
  className?: string;
}

export function Avatar({ objectKey, name, size, className }: AvatarProps) {
  const [url, setUrl] = useState<string | null>(null);
  const urlRef = useRef<string | null>(null);

  useEffect(() => {
    let alive = true;
    let localUrl: string | null = null;
    setUrl(null);
    if (objectKey) {
      apiBlob(`/avatars/${objectKey}`)
        .then((blob) => {
          if (!alive) return;
          localUrl = URL.createObjectURL(blob);
          urlRef.current = localUrl;
          setUrl(localUrl);
        })
        .catch(() => {
          // 头像缺失 / 无权限：保留文字首字母，不报错。
        });
    }
    return () => {
      alive = false;
      if (localUrl) {
        URL.revokeObjectURL(localUrl);
        urlRef.current = null;
      }
    };
  }, [objectKey]);

  const initial = name ? name.charAt(0).toUpperCase() : '';
  const style = size ? { width: size, height: size, flex: '0 0 auto' as const } : undefined;
  return (
    <span className={`avatar ${className ?? ''}`} style={style} aria-hidden="true">
      {url ? <img className="avatar-img" src={url} alt="" /> : initial}
    </span>
  );
}
