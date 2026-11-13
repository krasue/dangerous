// 二级页面外壳：微信式导航栏（左返回箭头 + 居中标题 + 右侧按需放操作）+ 可滚动内容。
// 页面栈由 MainLayout 管理（useState 数组栈），二级页自身不持有路由，切换 Tab 时会被卸载。
import type { ReactNode } from 'react';
import { createContext, useContext } from 'react';

/** 「我」页可进入的二级页面 + v0.8.0 新增的业务二级页（共 19 键，详见 DESIGN §8.7）。 */
export type SubPageKey =
  // 既有 4 键
  | 'profile'
  | 'qrcode'
  | 'settings'
  | 'admin-tools'
  // v0.8.0 新增 15 键
  | 'chat'
  | 'friend_requests'
  | 'search_user'
  | 'user_profile'
  | 'rooms'
  | 'room_detail'
  | 'room_invitations'
  | 'image_viewer'
  | 'privacy_settings'
  | 'privacy_notice'
  // v0.10.0：朋友圈
  | 'moments'
  | 'admin_users'
  | 'admin_user_delete'
  | 'admin_mute'
  | 'admin_terms'
  | 'admin_audit'
  // v0.19.0：服务端内置 AI 机器人
  | 'admin_bots'
  | 'admin_bot_edit'
  // v0.21.0：站点备案（ICP + 公安联网备案）
  | 'admin_site'
  // v0.23.0：多节点联邦（节点清单 / 加入 / 吊销 / 手动同步）
  | 'admin_federation'
  // v0.33.0：公众号（列表 / 阅读 / 编辑）
  | 'articles'
  | 'article'
  | 'article_edit'
  // v0.43.0：检查更新（「我 → 检查更新」，入口在 MeTab）
  | 'update';

export interface SubPageStackItem {
  key: SubPageKey;
  params?: Record<string, string>;
}

export interface SubPageProps {
  /**
   * 导航栏标题。从 string 放宽到 ReactNode：群聊页要把群名做成「点一下进群详情」
   * 的可点元素，而标题栏的位置只能由 SubPage 提供。传字符串的调用方不受影响。
   */
  title: ReactNode;
  onBack: () => void;
  right?: ReactNode;
  children: ReactNode;
  /**
   * 贴边铺满模式：去掉 .sub-inner 的内边距 / 限宽 / 自身滚动，把滚动权交给页面自己。
   * 聊天页用它消除「外层 .sub-inner 与 .msg-list 各自滚动」的双层滚动。
   */
  flush?: boolean;
}

export default function SubPage({ title, onBack, right, children, flush = false }: SubPageProps) {
  return (
    <div className={`sub-page ${flush ? 'sub-page--flush' : ''}`.trim()}>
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

/** 次级页面导航上下文：由 MainLayout 提供 push/pop，以及当前栈顶项（含 params）。 */
export interface SubNav {
  push: (key: SubPageKey, params?: Record<string, string>) => void;
  pop: () => void;
  current: SubPageStackItem | null;
}

export const SubNavContext = createContext<SubNav | null>(null);

export function useSubNav(): SubNav {
  const ctx = useContext(SubNavContext);
  if (!ctx) throw new Error('useSubNav 必须在 SubNavContext 内使用');
  return ctx;
}
