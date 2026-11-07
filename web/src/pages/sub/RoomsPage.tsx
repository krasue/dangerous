// 聊天群列表页：GET /rooms 列表 + 创建聊天群（POST /rooms，含敏感词校验）。
import { useEffect, useState } from 'react';
import { api } from '../../api';
import { useSubNav } from '../SubPage';
import { useRealtime } from '../../realtime';
import SubPage from '../SubPage';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Avatar } from '../../components/Avatar';
import type { RoomView } from '../../types';

export default function RoomsPage() {
  const nav = useSubNav();
  const rt = useRealtime();
  const [rooms, setRooms] = useState<RoomView[] | null>(null);
  const [error, setError] = useState('');
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState('');
  const [busy, setBusy] = useState(false);

  async function load() {
    setError('');
    try {
      const data = await api<{ rooms: RoomView[] }>('/rooms');
      setRooms(data.rooms);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setRooms([]);
    }
  }

  useEffect(() => {
    void load();
  }, []);

  async function createRoom() {
    const n = name.trim();
    if (!n || busy) return;
    setBusy(true);
    setError('');
    try {
      const created = await api<RoomView>('/rooms', { method: 'POST', body: JSON.stringify({ name: n }) });
      // 立即把房间插入会话列表（ChatsTab 消费），不依赖 WS / 后端返回空房间。
      rt.upsertRoomConversation(created);
      setCreating(false);
      setName('');
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <SubPage
      title="聊天群"
      onBack={nav.pop}
      right={
        <button type="button" className="sub-action" onClick={() => setCreating(true)}>
          新建群聊
        </button>
      }
    >
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      {rooms === null ? (
        <div className="empty">加载中…</div>
      ) : rooms.length === 0 ? (
        <div className="empty">
          <div className="big">还没有聊天群</div>
          <div>点击右上角「新建群聊」创建一个聊天群，最多 2000 人</div>
        </div>
      ) : (
        <div className="list">
          {rooms.map((r) => (
            <div className="cell" key={r.id} onClick={() => nav.push('room_detail', { room_id: String(r.id) })}>
              <Avatar objectKey={r.avatar_object || null} name={r.name} scope="room" />
              <div className="body">
                <div className="row1">
                  <span className="name">{r.name}</span>
                  <span className="time">{r.member_count}/{r.max_members}</span>
                </div>
                <div className="row2">
                  <span className="preview">
                    {r.description || (r.status !== 'active' ? `已${r.status === 'dissolved' ? '解散' : r.status}` : `${r.member_count} 人`)}
                  </span>
                </div>
              </div>
            </div>
          ))}
        </div>
      )}

      <ConfirmDialog
        open={creating}
        title="创建聊天群"
        confirmText="创建"
        onConfirm={() => void createRoom()}
        onCancel={() => { setCreating(false); setName(''); }}
      >
        <label className="field">
          名称（1–32 字）
          <input
            value={name}
            maxLength={32}
            onChange={(e) => setName(e.target.value)}
            placeholder="例如：周末爬山群"
            disabled={busy}
          />
        </label>
      </ConfirmDialog>
    </SubPage>
  );
}
