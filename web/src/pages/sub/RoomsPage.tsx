// 聊天群列表（v0.12.0 重做版面）：GET /rooms + 创建聊天群（POST /rooms，含敏感词校验）。
//
// 旧版直接复用了会话列表那套 .cell：52px 群头像没有，成员数被塞进「时间」的位置
// 显示成「3/2000」，右侧没有箭头，一屏看下来像一堆未读会话。这一版：
//  · 群头像 52px 圆角 11，靠近聊天里群头像的比例；
//  · 成员数做成「12 人」小胶囊，跟群名同一行，一眼知道群多大；
//  · 群说明允许两行，写清楚了才有人愿意点进去；
//  · 右上角换成加号图标（「新建群聊」四个字挤在导航栏里太抢），空态里另给一个大按钮。
import { useEffect, useState } from 'react';
import { api } from '../../api';
import { useSubNav } from '../SubPage';
import { useRealtime } from '../../realtime';
import SubPage from '../SubPage';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Avatar } from '../../components/Avatar';
import { IconPlus, IconGroup } from '../../components/UiIcons';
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
        <button type="button" className="rm-new" onClick={() => setCreating(true)} aria-label="新建聊天群" title="新建聊天群">
          <IconPlus size={20} />
        </button>
      }
    >
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}

      {rooms === null ? (
        <div className="ui-empty">加载中…</div>
      ) : rooms.length === 0 ? (
        <div className="ui-card" style={{ marginTop: 28 }}>
          <div className="ui-empty">
            <div style={{ marginBottom: 10, color: 'var(--text-3)' }}><IconGroup size={34} /></div>
            <div style={{ fontSize: 15, color: 'var(--text-2)', marginBottom: 6 }}>还没有聊天群</div>
            <div>一个群最多 2000 人，建完可以邀请好友进来</div>
          </div>
          <div style={{ padding: '0 14px 14px' }}>
            <button type="button" className="ui-btn ui-btn--primary ui-btn--block" onClick={() => setCreating(true)}>
              新建聊天群
            </button>
          </div>
        </div>
      ) : (
        <>
          <div className="ui-sec">
            <span className="ui-sec-title">我参与的群</span>
            <span className="ui-sec-note">{rooms.length} 个</span>
          </div>
          <div className="ui-card">
            {rooms.map((r) => (
              <button
                type="button"
                className="ui-row ui-row--tap"
                key={r.id}
                onClick={() => nav.push('room_detail', { room_id: String(r.id) })}
              >
                <span className="rm-ava">
                  <Avatar objectKey={r.avatar_object || null} name={r.name} size={52} scope="room" />
                </span>
                <span className="ui-main">
                  <span className="rm-title-row">
                    <span className="ui-title" style={{ flex: '0 1 auto' }}>{r.name}</span>
                    <span className="rm-count">{r.member_count} 人</span>
                  </span>
                  <span className="rm-desc">
                    {r.description || (r.status !== 'active'
                      ? `已${r.status === 'dissolved' ? '解散' : r.status}`
                      : '还没写群说明')}
                  </span>
                </span>
                <span className="ui-arrow">›</span>
              </button>
            ))}
          </div>
          <div className="ui-foot">群里的人数上限 2000，消息在服务端只存密文。</div>
        </>
      )}

      <ConfirmDialog
        open={creating}
        title="创建聊天群"
        confirmText="创建"
        onConfirm={() => void createRoom()}
        onCancel={() => { setCreating(false); setName(''); }}
      >
        <div className="ui-form" style={{ padding: 0 }}>
          <label className="ui-field" style={{ marginTop: 4 }}>
            <span className="ui-label">群名称（1–32 字）</span>
            <input
              className="ui-input"
              value={name}
              maxLength={32}
              onChange={(e) => setName(e.target.value)}
              placeholder="例如：周末爬山群"
              disabled={busy}
            />
            <span className="ui-hint">群名称会过一遍敏感词检查，命中就被拦下。</span>
          </label>
        </div>
      </ConfirmDialog>
    </SubPage>
  );
}
