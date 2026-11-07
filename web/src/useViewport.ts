// 视口尺寸相关的响应式 Hook（无第三方依赖，只依赖 matchMedia）。
import { useEffect, useState } from 'react';

/** 宽屏判定：≥1024px 走「列表 + 详情」双栏（桌面再加左侧竖导航成三栏）。 */
export function useWideLayout(): boolean {
  const query = '(min-width: 1024px)';
  const [wide, setWide] = useState(() =>
    typeof window !== 'undefined' && window.matchMedia
      ? window.matchMedia(query).matches
      : false,
  );

  useEffect(() => {
    if (!window.matchMedia) return;
    const mql = window.matchMedia(query);
    const onChange = (e: MediaQueryListEvent) => setWide(e.matches);
    setWide(mql.matches);
    mql.addEventListener('change', onChange);
    return () => mql.removeEventListener('change', onChange);
  }, []);

  return wide;
}
