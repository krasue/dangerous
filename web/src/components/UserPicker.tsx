// 后台的「选人」控件。
//
// 旧版禁言页让人直接填「账号 ID」——那是数据库主键，管理员既记不住也没处查，
// 只能先去用户列表翻数字再回来填。这里换成：输关键词（昵称 / @用户名 / 手机号）
// → 实时搜 → 点一个人 → 显示选中卡片。
//
// 数据源复用 GET /admin/users?q=&limit=，不新增后端接口。
// 搜索有 250ms 防抖；空关键词不出结果，避免一进页面就拉一次全表。
import { useEffect, useRef, useState } from 'react';
import { api } from '../api';
import { Avatar } from './Avatar';
import type { AdminUser } from '../types';

interface Props {
  /** 已选用户；null 表示还没选。 */
  value: AdminUser | null;
  onPick: (user: AdminUser | null) => void;
  placeholder?: string;
  /** 选中后卡片右侧的动作文案，默认「更换」。 */
  changeText?: string;
}

const STATUS_LABEL: Record<string, string> = {
  active: '已通过',
  pending: '待审批',
  rejected: '已拒绝',
  disabled: '已停用',
};

function statusLabel(u: AdminUser): string {
  if (u.deleted_at) return '已封禁';
  return STATUS_LABEL[u.status] ?? u.status;
}

function statusTone(u: AdminUser): string {
  if (u.deleted_at) return 'gray';
  if (u.status === 'active') return 'green';
  if (u.status === 'pending') return 'amber';
  return 'red';
}

export function UserPicker({ value, onPick, placeholder = '搜昵称 / @用户名 / 手机号', changeText = '更换' }: Props) {
  const [kw, setKw] = useState('');
  const [list, setList] = useState<AdminUser[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [open, setOpen] = useState(false);
  // 每次输入自增，用来丢弃「旧请求后到」的结果。
  const seq = useRef(0);

  useEffect(() => {
    const q = kw.trim();
    if (!q) {
      setList([]);
      setLoading(false);
      setError('');
      return;
    }
    const mine = ++seq.current;
    setLoading(true);
    setError('');
    const timer = window.setTimeout(() => {
      void (async () => {
        try {
          const data = await api<{ users: AdminUser[] }>(
            `/admin/users?q=${encodeURIComponent(q)}&limit=6`,
          );
          if (mine !== seq.current) return;
          setList(data.users ?? []);
          setOpen(true);
        } catch (err) {
          if (mine !== seq.current) return;
          setError(err instanceof Error ? err.message : String(err));
        } finally {
          if (mine === seq.current) setLoading(false);
        }
      })();
    }, 250);
    return () => window.clearTimeout(timer);
  }, [kw]);

  if (value) {
    // 只有 ID 没有档案的占位对象（老入口只传 account_id）不画 @用户名 和状态胶囊，
    // 有什么显示什么，不编造。
    const known = !!value.status || !!value.deleted_at;
    return (
      <div className="ui-pick-on">
        <Avatar objectKey={value.avatar_object} name={value.nickname || value.username || '?'} size={36} />
        <span className="ui-pick-info">
          <span className="ui-pick-name">{value.nickname || value.username}</span>
          {value.username ? <span className="ui-pick-sub">@{value.username}</span> : null}
        </span>
        {known && <span className="ui-chip" data-tone={statusTone(value)}>{statusLabel(value)}</span>}
        <button type="button" className="ui-pick-change" onClick={() => onPick(null)}>
          {changeText}
        </button>
      </div>
    );
  }

  return (
    <div className="ui-pick">
      <input
        className="ui-input"
        value={kw}
        onChange={(e) => setKw(e.target.value)}
        onFocus={() => list.length > 0 && setOpen(true)}
        placeholder={placeholder}
        autoComplete="off"
      />
      {error && <div className="ui-hint" style={{ color: 'var(--ui-chip-red-fg)' }}>{error}</div>}
      {loading && <div className="ui-hint">搜索中…</div>}
      {!loading && !error && kw.trim() && list.length === 0 && open && (
        <div className="ui-hint">没找到匹配的账号</div>
      )}
      {open && list.length > 0 && (
        <div className="ui-pick-list">
          {list.map((u) => (
            <button
              type="button"
              className="ui-pick-item"
              key={u.id}
              onClick={() => {
                onPick(u);
                setKw('');
                setList([]);
                setOpen(false);
              }}
            >
              <Avatar objectKey={u.avatar_object} name={u.nickname || u.username} size={32} />
              <span className="ui-pick-info">
                <span className="ui-pick-name">{u.nickname || u.username}</span>
                <span className="ui-pick-sub">@{u.username}</span>
              </span>
              <span className="ui-chip" data-tone={statusTone(u)}>{statusLabel(u)}</span>
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
