// 管理后台 · 用户列表（v0.12.0 重做版面）：approver 只读；admin 点进详情页做软删 / 恢复 / 硬删 / 禁言。
//
// 与旧版的三处不同：
//  1. 去掉每行那个「管理」按钮 —— 一屏十几个一模一样的按钮非常吵，改成整行可点 + 右侧箭头；
//  2. 状态从「当时间显示的灰字」改成右上角胶囊，一眼能扫出谁在待审、谁被封；
//  3. 第二行合并成「@用户名 · 角色」，性别只在资料页里看，列表不占位置。
import { useCallback, useEffect, useState } from 'react';
import { api } from '../../../api';
import { useAuth } from '../../../auth';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { Avatar } from '../../../components/Avatar';
import { statusLabel, roleLabel } from '../../../types';
import type { AdminUser } from '../../../types';

const PAGE_SIZE = 20;

/** 账号状态 → 胶囊色调。 */
function tone(status: string): string {
  if (status === 'active') return 'green';
  if (status === 'pending') return 'amber';
  if (status === 'rejected') return 'red';
  return 'gray';
}

export default function UserListPage() {
  const nav = useSubNav();
  const { account } = useAuth();
  const isAdmin = !!account?.is_admin;

  const [users, setUsers] = useState<AdminUser[]>([]);
  const [total, setTotal] = useState(0);
  const [page, setPage] = useState(1);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const data = await api<{ users: AdminUser[]; total: number }>(
        `/admin/users?page=${page}&limit=${PAGE_SIZE}`,
      );
      setUsers(data.users);
      setTotal(data.total);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [page]);

  useEffect(() => {
    void load();
  }, [load]);

  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE));

  return (
    <SubPage
      title="用户管理"
      onBack={nav.pop}
      right={<span className="ui-val">{total > 0 ? `${total} 人` : ''}</span>}
    >
      {!isAdmin && (
        <div className="banner sub-banner" data-kind="info">只读模式：封禁与禁言需要管理员账号</div>
      )}
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      {loading && users.length === 0 ? (
        <div className="ui-empty">加载中…</div>
      ) : users.length === 0 ? (
        <div className="ui-empty">暂无用户</div>
      ) : (
        <div className="ui-card" style={{ marginTop: 10 }}>
          {users.map((u) => {
            const name = u.nickname || u.username;
            const toneKey = u.deleted_at ? 'gray' : tone(u.status);
            const statusText = u.deleted_at ? '已封禁' : (statusLabel[u.status] ?? u.status);
            return (
              <button
                key={u.id}
                type="button"
                className="ui-row ui-row--tap"
                onClick={() => nav.push('admin_user_delete', { account_id: String(u.id) })}
              >
                <span className="ui-ava">
                  <Avatar objectKey={u.avatar_object} name={name} size={44} />
                </span>
                <span className="ui-main">
                  <span className="ui-title">{name}</span>
                  <span className="ui-sub">
                    @{u.username} · {roleLabel[u.role] ?? u.role}
                    {u.muted ? ' · 已禁言' : ''}
                  </span>
                </span>
                <span className="ui-chip" data-tone={toneKey}>{statusText}</span>
                <span className="ui-arrow">›</span>
              </button>
            );
          })}
        </div>
      )}

      <div className="ui-pager">
        <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm" disabled={page <= 1} onClick={() => setPage((p) => Math.max(1, p - 1))}>
          上一页
        </button>
        <span className="ui-pager-info">{page} / {totalPages}</span>
        <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm" disabled={page >= totalPages} onClick={() => setPage((p) => p + 1)}>
          下一页
        </button>
      </div>
    </SubPage>
  );
}
