// 搜索用户页：三通道统一搜索（POST /users/search），结果按关系展示并可直接发起好友申请。
import { useState } from 'react';
import { api } from '../../api';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import { SearchBox } from '../../components/SearchBox';
import { Avatar } from '../../components/Avatar';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import type { SearchUser } from '../../types';

const REL_LABEL: Record<string, string> = {
  self: '我自己',
  friend: '已是好友',
  pending: '请求待处理',
  none: '',
};

export default function SearchUserPage() {
  const nav = useSubNav();
  const [q, setQ] = useState('');
  const [results, setResults] = useState<SearchUser[] | null>(null);
  const [searched, setSearched] = useState(false);
  const [error, setError] = useState('');
  const [applying, setApplying] = useState<SearchUser | null>(null);
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);

  async function doSearch(query: string) {
    const term = query.trim();
    if (!term) return;
    setError('');
    try {
      const data = await api<{ results: SearchUser[] }>('/users/search', {
        method: 'POST',
        body: JSON.stringify({ q: term }),
      });
      setResults(data.results);
      setSearched(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setResults([]);
    }
  }

  async function confirmApply() {
    if (!applying) return;
    setBusy(true);
    setError('');
    try {
      await api<unknown>('/friend-requests', {
        method: 'POST',
        body: JSON.stringify({ to_account_id: applying.id, note: note.slice(0, 200) }),
      });
      setApplying(null);
      setNote('');
      await doSearch(q);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <SubPage title="添加朋友" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      <div className="search-wrap">
        <SearchBox value={q} onChange={setQ} onSubmit={doSearch} placeholder="用户名 / 昵称" />
      </div>

      {!searched && <div className="empty">输入用户名或昵称搜索好友</div>}
      {searched && results && results.length === 0 && (
        <div className="empty">
          <div className="big">未找到相关用户</div>
          <div>为保护隐私，未注册用户不会暴露</div>
        </div>
      )}

      {results && results.length > 0 && (
        <div className="list">
          {results.map((u) => (
            <div className="cell" key={u.id}>
              <Avatar objectKey={u.avatar_object} name={u.nickname || u.username} />
              <div className="body">
                <div className="row1">
                  <span className="name">{u.nickname || u.username}</span>
                  <span className="time">@{u.username}</span>
                </div>
                <div className="row2">
                  {u.relationship === 'none' && u.can_apply ? (
                    <button type="button" className="mini accept" onClick={() => { setApplying(u); setNote(''); }}>
                      添加
                    </button>
                  ) : (
                    <span className="preview">{REL_LABEL[u.relationship] || '无法添加'}</span>
                  )}
                </div>
              </div>
            </div>
          ))}
        </div>
      )}

      <ConfirmDialog
        open={applying != null}
        title={`添加 ${applying ? applying.nickname || applying.username : ''}`}
        confirmText="发送申请"
        onConfirm={() => void confirmApply()}
        onCancel={() => { setApplying(null); setNote(''); }}
      >
        <label className="field">
          验证消息（选填，≤200 字）
          <textarea
            className="note-area"
            value={note}
            maxLength={200}
            onChange={(e) => setNote(e.target.value)}
            placeholder="例如：我是…"
            disabled={busy}
          />
        </label>
      </ConfirmDialog>
    </SubPage>
  );
}
