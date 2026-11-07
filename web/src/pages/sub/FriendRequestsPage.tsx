// 好友请求页：收件箱 / 发件箱切换；收件箱可同意 / 拒绝，发件箱可撤回。
import { useCallback, useEffect, useState } from 'react';
import { api } from '../../api';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import { useRealtime } from '../../realtime';
import { Avatar } from '../../components/Avatar';
import type { FriendRequestView } from '../../types';

const STATUS_LABEL: Record<string, string> = {
  pending: '待处理',
  accepted: '已通过',
  rejected: '已拒绝',
};

export default function FriendRequestsPage() {
  const nav = useSubNav();
  const rt = useRealtime();
  const [box, setBox] = useState<'inbox' | 'outbox'>('inbox');
  const [items, setItems] = useState<FriendRequestView[] | null>(null);
  const [busy, setBusy] = useState<number | null>(null);
  const [error, setError] = useState('');

  const load = useCallback(async () => {
    setError('');
    try {
      const data = await api<{ requests: FriendRequestView[] }>(`/friend-requests?box=${box}`);
      setItems(data.requests);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setItems([]);
    }
  }, [box]);

  useEffect(() => {
    void load();
  }, [load]);

  async function act(id: number, action: 'accept' | 'reject' | 'cancel') {
    setBusy(id);
    setError('');
    try {
      await api<unknown>(`/friend-requests/${id}/${action}`, { method: 'POST' });
      await load();
      // 处理完立刻更新「通讯录」角标，否则要等下一次 WS 通知才变。
      void rt.refreshPending();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(null);
    }
  }

  return (
    <SubPage title="好友请求" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      <div className="seg">
        <button type="button" className={box === 'inbox' ? 'active' : ''} onClick={() => setBox('inbox')}>
          收到的
        </button>
        <button type="button" className={box === 'outbox' ? 'active' : ''} onClick={() => setBox('outbox')}>
          发出的
        </button>
      </div>

      {items === null ? (
        <div className="empty">加载中…</div>
      ) : items.length === 0 ? (
        <div className="empty">
          <div className="big">暂无{box === 'inbox' ? '收到的' : '发出的'}好友请求</div>
        </div>
      ) : (
        <div className="list">
          {items.map((r) => {
            const u = box === 'inbox' ? r.from_user : r.to_user;
            return (
              <div className="cell" key={r.id}>
                <Avatar objectKey={u.avatar_object} name={u.nickname || u.username} />
                <div className="body">
                  <div className="row1">
                    <span className="name">{u.nickname || u.username}</span>
                    <span className="time">{STATUS_LABEL[r.status] ?? r.status}</span>
                  </div>
                  {r.note && <div className="row2"><span className="preview">验证消息：{r.note}</span></div>}
                  {r.status === 'pending' && (
                    <div className="row2 req-actions">
                      {box === 'inbox' ? (
                        <>
                          <button type="button" className="mini accept" disabled={busy === r.id} onClick={() => void act(r.id, 'accept')}>同意</button>
                          <button type="button" className="mini reject" disabled={busy === r.id} onClick={() => void act(r.id, 'reject')}>拒绝</button>
                        </>
                      ) : (
                        <button type="button" className="mini reject" disabled={busy === r.id} onClick={() => void act(r.id, 'cancel')}>撤回</button>
                      )}
                    </div>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      )}
    </SubPage>
  );
}
