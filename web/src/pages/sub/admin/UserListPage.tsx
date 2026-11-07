// 管理后台 · 用户列表：approver 只读；admin 可软删 / 恢复 / 硬删 / 禁言。
// GET /admin/users?page=&limit= → {users, total}（withApprover 把关，approver 只读）。
import { useCallback, useEffect, useState } from 'react';
import { api } from '../../../api';
import { useAuth } from '../../../auth';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { Avatar } from '../../../components/Avatar';
import { statusLabel, roleLabel, genderText } from '../../../types';
import type { AdminUser } from '../../../types';

const PAGE_SIZE = 20;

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
    <SubPage title="用户管理" onBack={nav.pop}>
      {!isAdmin && (
        <div className="banner sub-banner" data-kind="info">你只有只读权限，操作需管理员账号</div>
      )}
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      {loading && users.length === 0 ? (
        <div className="empty">加载中…</div>
      ) : users.length === 0 ? (
        <div className="empty"><div className="big">暂无用户</div></div>
      ) : (
        <div className="list">
          {users.map((u) => (
            <div className="cell" key={u.id}>
              <Avatar objectKey={u.avatar_object} name={u.nickname || u.username} />
              <div className="body">
                <div className="row1">
                  <span className="name">{u.nickname || u.username}</span>
                  <span className="time">{statusLabel[u.status] ?? u.status}</span>
                </div>
                <div className="row2">
                  <span className="preview">@{u.username} · {roleLabel[u.role] ?? u.role} · {genderText(u.gender)}</span>
                </div>
                {u.deleted_at && <div className="row2"><span className="preview danger-text">已封禁</span></div>}
                {u.muted && <div className="row2"><span className="preview danger-text">已禁言</span></div>}
              </div>
              {isAdmin && (
                <button type="button" className="mini" onClick={() => nav.push('admin_user_delete', { account_id: String(u.id) })}>
                  管理
                </button>
              )}
            </div>
          ))}
        </div>
      )}

      <div className="pager">
        <button type="button" className="mini" disabled={page <= 1} onClick={() => setPage((p) => Math.max(1, p - 1))}>上一页</button>
        <span className="pager-info">{page} / {totalPages}</span>
        <button type="button" className="mini" disabled={page >= totalPages} onClick={() => setPage((p) => p + 1)}>下一页</button>
      </div>
    </SubPage>
  );
}
