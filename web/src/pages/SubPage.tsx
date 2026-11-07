// 二级页面外壳：微信式导航栏（左返回箭头 + 居中标题 + 右侧按需放操作）+ 可滚动内容。
// 页面栈由 MainLayout 管理，二级页自身不持有路由，切换 Tab 时会被卸载并回到「我」页。
import type { ReactNode } from 'react';

/** 「我」页可进入的二级页面。 */
export type SubPageKey = 'profile' | 'qrcode' | 'settings' | 'admin-tools';

export interface SubPageProps {
  title: string;
  onBack: () => void;
  right?: ReactNode;
  children: ReactNode;
}

export default function SubPage({ title, onBack, right, children }: SubPageProps) {
  return (
    <div className="sub-page">
      <header className="sub-navbar">
        <button type="button" className="sub-back" onClick={onBack} aria-label="返回" title="返回">‹</button>
        <span className="sub-title">{title}</span>
        <div className="sub-right">{right ?? null}</div>
      </header>
      <div className="sub-body">
        <div className="sub-inner">{children}</div>
      </div>
    </div>
  );
}
