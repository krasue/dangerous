// 聊天室列表页：GET /rooms 列表 + 创建聊天室（POST /rooms，含敏感词校验）。
import { useEffect, useState } from 'react';
import { api } from '../../api';
import { useSubNav } from '../SubPage';
import { useRealtime } from '../../realtime';
import SubPage from '../SubPage';
import { ConfirmDialog } from '../../components/ConfirmDialog';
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
      title="聊天室"
      onBack={nav.pop}
      right={
        <button type="button" className="sub-action" onClick={() => setCreating(true)}>
          建房
        </button>
      }
    >
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      {rooms === null ? (
        <div className="empty">加载中…</div>
      ) : rooms.length === 0 ? (
        <div className="empty">
          <div className="big">还没有聊天室</div>
          <div>点击右上角「建房」创建临时聊天室</div>
        </div>
      ) : (
        <div className="list">
          {rooms.map((r) => (
            <div className="cell" key={r.id} onClick={() => nav.push('room_detail', { room_id: String(r.id) })}>
              <span className="avatar room-avatar" aria-hidden="true">
                <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round">
                  <path d="M4 11l8-7 8 7" />
                  <path d="M6 9.5V20h12V9.5" />
                </svg>
              </span>
              <div className="body">
                <div className="row1">
                  <span className="name">{r.name}</span>
                  <span className="time">{r.member_count}/{r.max_members}</span>
                </div>
                {r.status !== 'active' && <div className="row2"><span className="preview">已{r.status === 'dissolved' ? '解散' : r.status}</span></div>}
              </div>
            </div>
          ))}
        </div>
      )}

      <ConfirmDialog
        open={creating}
        title="创建聊天室"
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
