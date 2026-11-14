// 聊天群详情页（v0.9.0）：群头像 / 群名 / 群说明 / 成员列表 + 邀请（多选后点「邀请」）/
// 改群名 / 改群说明 / 转让 / 退出 / 解散 / 移除成员（按角色显隐）。
//
// v0.13.0 增加两件事：
//   1. 群公告 —— 全群可见的广播位，群主与群管理员都能改，成员只能看；
//   2. 群管理员 —— 长按成员弹菜单设置 / 取消，此前 role='admin' 没有任何赋值入口。
//
// v0.50.0：群头像也走裁剪器（与个人头像、机器人头像同一套），
// 否则「群名旁边的方图被自动居中裁掉一角」永远只能靠再传一张来碰运气。
import { useEffect, useRef, useState } from 'react';
import { api, uploadXHR, toApiError } from '../../api';
import { AVATAR_IMAGE_OPTIONS, compressImage, fileForUpload } from '../../upload';
import { useAuth } from '../../auth';
import { useRealtime } from '../../realtime';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import { Avatar } from '../../components/Avatar';
import { AvatarCropper } from '../../components/AvatarCropper';
import { ActionSheet } from '../../components/ActionSheet';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { SearchBox } from '../../components/SearchBox';
import { useLongPress } from '../../components/useLongPress';
import { fmtDateTime } from '../../format';
import { IconCam, IconChat, IconInvite, IconEdit, IconShield } from '../../components/UiIcons';
import type { RoomDetailView, RoomMemberView, InviteCandidate } from '../../types';

const MAX_DESC = 200;
/** 与后端 maxRoomAnnounceRunes 保持一致。 */
const MAX_ANNOUNCE = 500;

interface MemberRowProps {
  m: RoomMemberView;
  meId: number | undefined;
  isOwner: boolean;
  canRemove: boolean;
  busy: boolean;
  onOpenProfile: () => void;
  onSetRole: (role: 'admin' | 'member') => void;
  onRemove: () => void;
}

/**
 * 一个成员行。群主长按弹菜单设 / 取消群管理员。
 *
 * 为什么不把「设为管理员」做成行内按钮：群成员列表本来就挤（头像 + 昵称 + 账号 + 角色胶囊 + 移除），
 * 再塞一个按钮，390px 下昵称会被压到只剩两三个字。长按是零宽度成本。
 * 拆成独立组件同样是因为 useLongPress 是 hook，不能在 map 里直接调。
 */
function MemberRow({
  m, meId, isOwner, canRemove, busy, onOpenProfile, onSetRole, onRemove,
}: MemberRowProps) {
  const [sheetOpen, setSheetOpen] = useState(false);
  const lp = useLongPress(() => {
    // 群主自己、以及非群主长按别人，都没有可执行的动作，别弹空菜单。
    if (!isOwner || m.role === 'owner' || m.user.id === meId) return;
    setSheetOpen(true);
  });
  const name = m.user.nickname || m.user.username;

  return (
    <>
      <div className="ui-row" {...lp.handlers}>
        <button
          type="button"
          className="ui-main"
          onClick={() => {
            // 长按后浏览器会补一次 click：不挡掉就会出现「弹了菜单又跳走」。
            if (lp.consume()) return;
            onOpenProfile();
          }}
          style={{ display: 'flex', alignItems: 'center', gap: 11, background: 'transparent', border: 0, padding: 0, textAlign: 'left', color: 'inherit' }}
        >
          <span className="ui-ava">
            <Avatar objectKey={m.user.avatar_object} name={name} size={44} />
          </span>
          <span style={{ flex: '1 1 auto', minWidth: 0 }}>
            <span className="ui-title">{name}</span>
            <span className="ui-sub">@{m.user.username}</span>
          </span>
        </button>
        {m.role === 'owner' && <span className="ui-chip" data-tone="green">群主</span>}
        {m.role === 'admin' && <span className="ui-chip" data-tone="amber">管理员</span>}
        {canRemove && (
          <button
            type="button"
            className="ui-btn ui-btn--danger ui-btn--sm"
            disabled={busy}
            onClick={onRemove}
          >
            移除
          </button>
        )}
      </div>
      <ActionSheet
        open={sheetOpen}
        title={name}
        onClose={() => setSheetOpen(false)}
        actions={[
          m.role === 'admin'
            ? { key: 'unadmin', label: '取消管理员', onSelect: () => onSetRole('member') }
            : { key: 'admin', label: '设为管理员', hint: '可改群名、群说明、群公告', onSelect: () => onSetRole('admin') },
        ]}
      />
    </>
  );
}

export default function RoomDetailPage() {
  const nav = useSubNav();
  const rt = useRealtime();
  const { account } = useAuth();
  const params = nav.current?.params ?? {};
  const roomId = Number(params.room_id);

  const [room, setRoom] = useState<RoomDetailView | null>(null);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [busy, setBusy] = useState(false);
  /** 待裁剪的群头像原图；非空即表示裁剪弹层打开。 */
  const [cropSource, setCropSource] = useState<File | null>(null);

  // 邀请：输入即匹配（昵称 / 账号 / 完整手机号），多选 → 点「邀请」才发出。
  // 上一版要先按回车才搜、而且必须搜全名，用户反馈"得把所有字打全"就是这里。
  const [inviteOpen, setInviteOpen] = useState(false);
  const [inviteQuery, setInviteQuery] = useState('');
  const [inviteResults, setInviteResults] = useState<InviteCandidate[] | null>(null);
  const [inviteSearching, setInviteSearching] = useState(false);
  const [inviteSelected, setInviteSelected] = useState<number[]>([]);
  const [inviteMsg, setInviteMsg] = useState('');
  const inviteSeqRef = useRef(0);

  const [transferOpen, setTransferOpen] = useState(false);
  const [renameOpen, setRenameOpen] = useState(false);
  const [nameDraft, setNameDraft] = useState('');
  const [descOpen, setDescOpen] = useState(false);
  const [descDraft, setDescDraft] = useState('');
  const [announceOpen, setAnnounceOpen] = useState(false);
  const [announceDraft, setAnnounceDraft] = useState('');
  const [confirmDissolve, setConfirmDissolve] = useState(false);
  const [confirmLeave, setConfirmLeave] = useState(false);
  const [memberToRemove, setMemberToRemove] = useState<RoomMemberView | null>(null);
  const avatarRef = useRef<HTMLInputElement | null>(null);

  async function load() {
    if (!roomId) return;
    setError('');
    try {
      const data = await api<RoomDetailView>(`/rooms/${roomId}`);
      setRoom(data);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  useEffect(() => {
    void load();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [roomId]);

  // 输入即搜：250ms 防抖，空输入直接列好友（邀请的第一选择永远是熟人）。
  // 用序号丢弃过期响应，避免慢的旧请求覆盖新结果。
  useEffect(() => {
    if (!inviteOpen || !roomId) return undefined;
    const seq = ++inviteSeqRef.current;
    const q = inviteQuery.trim();
    const timer = window.setTimeout(
      () => {
        void (async () => {
          setInviteSearching(true);
          try {
            const data = await api<{ candidates: InviteCandidate[] }>(`/rooms/${roomId}/invite-search`, {
              method: 'POST',
              body: JSON.stringify({ q }),
            });
            if (seq === inviteSeqRef.current) setInviteResults(data.candidates);
          } catch (err) {
            if (seq === inviteSeqRef.current) {
              setInviteResults([]);
              setInviteMsg(err instanceof Error ? err.message : String(err));
            }
          } finally {
            if (seq === inviteSeqRef.current) setInviteSearching(false);
          }
        })();
      },
      q ? 250 : 0,
    );
    return () => window.clearTimeout(timer);
  }, [inviteOpen, inviteQuery, roomId]);

  if (!room) {
    return (
      <SubPage title="聊天群" onBack={nav.pop}>
        {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
        <div className="empty">加载中…</div>
      </SubPage>
    );
  }

  const isOwner = room.owner?.id === account?.id;
  const isMember = isOwner || room.members.some((m) => m.user.id === account?.id);
  const myRole = room.members.find((m) => m.user.id === account?.id)?.role ?? '';
  // 群资料 / 公告的编辑权：群主、群管理员、站点管理员三者任一（与后端 canEditRoomProfile 对齐）。
  //
  // v0.29.0：再与「本节点是不是这个群的归属节点」相与。群资料与成员表由归属节点
  // 整份复制过来，本地那份是只读镜像 —— 在这儿改，下一轮同步就把它盖回去了。
  // 只置灰不够，服务端也拒（requireRoomHome）；这里的置灰只是别让人白点一次。
  //
  // v0.30.0：**邀请不再受这条限制**。邀请/接受/拒绝会被服务端转发给归属节点执行
  // （成员权威在那里），所以镜像节点上也能拉人 —— 之前挡掉它，等于让在阿里云
  // 登录的群管理员只能跑到树莓派的域名下重登一次才能做这件事。
  const isHomeRoom = room.is_home !== false;
  const hasEditRight = isOwner || myRole === 'admin' || !!account?.is_admin;
  const canEditProfile = hasEditRight && isHomeRoom;

  function toggleInvitee(c: InviteCandidate) {
    if (c.already_member) return; // 已在群里：置灰，不参与勾选
    setInviteMsg('');
    setInviteSelected((prev) =>
      prev.includes(c.id) ? prev.filter((x) => x !== c.id) : [...prev, c.id],
    );
  }

  async function submitInvites() {
    if (inviteSelected.length === 0) {
      setInviteMsg('先选中要邀请的人');
      return;
    }
    setBusy(true);
    setInviteMsg('');
    try {
      const res = await api<{ invitations: number[]; skipped: number[] }>(`/rooms/${roomId}/invitations`, {
        method: 'POST',
        body: JSON.stringify({ invitee_ids: inviteSelected }),
      });
      const sent = res.invitations?.length ?? 0;
      const skipped = res.skipped?.length ?? 0;
      setInviteOpen(false);
      setInviteQuery('');
      setInviteResults(null);
      setInviteSelected([]);
      setNotice(
        skipped > 0
          ? `已发出 ${sent} 条邀请，${skipped} 人跳过（已在群里或已有待处理邀请）`
          : `已发出 ${sent} 条邀请`,
      );
      await load();
      void rt.refreshPending();
    } catch (err) {
      setInviteMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  /**
   * 群头像上传：与个人头像同一条「本地归一化 → 上传」管线（长边 256 / ≤120KB）。
   *
   * 这里此前是全站唯一「原图直传」的入口：手机拍的 8MB 照片要等整张传完，
   * 服务端再缩到 256 —— 白烧用户流量；超过 10MB 干脆直接 413。现在先本地
   * 归一化再传，GIF / PNG 透传时文件扩展名与 MIME 跟着实际格式走，不硬写 .jpg。
   *
   * v0.50.0：进来的是已经裁剪好的方图（见 CropAvatar 弹层），不再是原始照片。
   */
  async function uploadRoomAvatar(file: File) {
    setBusy(true);
    setError('');
    setNotice('');
    try {
      const compressed = await compressImage(file, AVATAR_IMAGE_OPTIONS);
      const form = new FormData();
      form.append('file', fileForUpload(compressed.blob, 'room-avatar'));
      const res = await uploadXHR(`/rooms/${roomId}/avatar`, form);
      if (!res.ok) throw await toApiError(res);
      await load();
      setNotice('群头像已更新');
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      if (avatarRef.current) avatarRef.current.value = '';
      setBusy(false);
    }
  }

  /** 选完图先进裁剪器。 */
  function onPickRoomAvatar(file: File | undefined) {
    if (!file) {
      if (avatarRef.current) avatarRef.current.value = '';
      return;
    }
    setError('');
    setNotice('');
    setCropSource(file);
  }

  async function leave() {
    setBusy(true);
    setError('');
    try {
      await api<unknown>(`/rooms/${roomId}/leave`, { method: 'POST' });
      nav.pop();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setBusy(false);
    }
  }

  async function dissolve() {
    setBusy(true);
    setError('');
    try {
      await api<unknown>(`/rooms/${roomId}/dissolve`, { method: 'POST' });
      nav.pop();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setBusy(false);
    }
  }

  async function transfer(targetId: number) {
    setBusy(true);
    setError('');
    try {
      // 后端字段是 to_account_id；此前前端发的是 account_id，
      // 解析成 0 后一律 403「无权转让或目标不是成员」——转让功能一直是坏的。
      await api<unknown>(`/rooms/${roomId}/transfer`, {
        method: 'POST',
        body: JSON.stringify({ to_account_id: targetId }),
      });
      setTransferOpen(false);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function rename() {
    const next = nameDraft.trim();
    if (!next) {
      setError('群名不能为空');
      return;
    }
    setBusy(true);
    setError('');
    try {
      const updated = await api<{ id: number; name: string }>(`/rooms/${roomId}`, {
        method: 'PATCH',
        body: JSON.stringify({ name: next }),
      });
      setRenameOpen(false);
      if (room) {
        const merged: RoomDetailView = { ...room, name: updated.name };
        setRoom(merged);
        // 同步会话列表里的群名，避免退回去还看到旧名字。
        const { members: _members, ...roomView } = merged;
        rt.upsertRoomConversation(roomView);
      }
      await load();
    } catch (err) {
      const code = err instanceof Error ? (err as { code?: string }).code : undefined;
      if (code === 'sensitive_word') setError('群名包含敏感词，请更换');
      else setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function saveDescription() {
    const next = descDraft.trim();
    setBusy(true);
    setError('');
    try {
      const updated = await api<RoomDetailView>(`/rooms/${roomId}`, {
        method: 'PATCH',
        body: JSON.stringify({ description: next }),
      });
      setDescOpen(false);
      setRoom((prev) => (prev ? { ...prev, description: updated.description } : prev));
      setNotice(next ? '群说明已更新' : '群说明已清空');
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function saveAnnouncement() {
    const next = announceDraft.trim();
    setBusy(true);
    setError('');
    try {
      const updated = await api<RoomDetailView>(`/rooms/${roomId}`, {
        method: 'PATCH',
        body: JSON.stringify({ announcement: next }),
      });
      setAnnounceOpen(false);
      setRoom((prev) =>
        prev
          ? {
              ...prev,
              announcement: updated.announcement,
              announcement_updated_at: updated.announcement_updated_at,
            }
          : prev,
      );
      setNotice(next ? '群公告已更新，全群可见' : '群公告已清空');
      // 顺手把公告同步进会话列表里的房间视图：从这儿点「进入聊天」时，
      // 聊天页的公告条直接读得到，不必再为一条公告去请求一次全量成员。
      const { members: _members, ...roomView } = updated;
      rt.upsertRoomConversation(roomView);
    } catch (err) {
      const code = err instanceof Error ? (err as { code?: string }).code : undefined;
      if (code === 'sensitive_word') setError('群公告包含敏感词，请修改');
      else setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  /** 设 / 取消群管理员。只有群主能点，后端同样只放行群主与站点管理员。 */
  async function setMemberRole(targetId: number, role: 'admin' | 'member') {
    setBusy(true);
    setError('');
    try {
      await api<unknown>(`/rooms/${roomId}/members/${targetId}/role`, {
        method: 'POST',
        body: JSON.stringify({ role }),
      });
      await load();
      setNotice(role === 'admin' ? '已设为群管理员' : '已取消群管理员');
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function removeMember(id: number) {
    setBusy(true);
    setError('');
    try {
      await api<unknown>(`/rooms/${roomId}/members/${id}`, { method: 'DELETE' });
      setMemberToRemove(null);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <SubPage title={room.name} onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
      {notice && <div className="banner sub-banner" data-kind="info">{notice}</div>}

      {/* 只读副本提示（v0.29.0）。没有这一条，界面表现是「编辑按钮忽然没了」，
          用户会当成 bug 报过来，而真正的原因是「这个群不归这台服务器管」。
          说清楚归属，比让人猜要省一个来回。
          v0.30.0：措辞收窄 —— 邀请已经能跨节点做了（服务端转发给归属节点），
          还把它列在「不能改」里会让人以为加不了人。 */}
      {!isHomeRoom && (
        <div className="banner sub-banner" data-kind="info">
          这个群归属 {room.home_node || '其他'} 服务器，群名 / 群说明 / 群公告 / 成员管理要在归属服务器上改。
          聊天、发图、撤回、邀请好友进群都不受影响。
        </div>
      )}

      {/* 群资料头：头像 + 群名 + 人数。头像角标做成右下角小相机，不再是一个黑底「换」方块。
          权限与群名 / 群说明 / 群公告统一为 canEditProfile（群主 / 群管理员 / 站点管理员，
          与后端 canEditRoomProfile 一致）。无权限时按钮仍然可点 —— 用 disabled 做「不可点」
          会让用户点下去毫无反应，正是这次要修掉的那种「死按钮」。 */}
      <div className="ui-card" style={{ marginTop: 12 }}>
        <div className="rm-hero">
          <button
            type="button"
            className="rm-hero-ava"
            aria-label={canEditProfile ? '更换群头像' : '群头像'}
            onClick={() => {
              if (!canEditProfile) {
                setNotice('');
                setError('只有群主或群管理员可以修改群头像');
                return;
              }
              if (busy) {
                setError('图片正在处理中，请稍候再试');
                return;
              }
              avatarRef.current?.click();
            }}
            style={{ padding: 0, border: 0 }}
          >
            <Avatar objectKey={room.avatar_object || null} name={room.name} size={64} scope="room" />
            {canEditProfile && (
              <span className="rm-hero-cam" aria-hidden="true">
                <IconCam size={14} />
              </span>
            )}
          </button>
          <input
            ref={avatarRef}
            type="file"
            accept="image/*"
            hidden
            onChange={(e) => onPickRoomAvatar(e.target.files?.[0])}
          />
          <div style={{ flex: '1 1 auto', minWidth: 0 }}>
            <div className="rm-hero-name">{room.name}</div>
            <div className="rm-hero-sub">
              {room.member_count} / {room.max_members} 人
              {room.status !== 'active' && ` · 已${room.status === 'dissolved' ? '解散' : room.status}`}
            </div>
          </div>
        </div>
      </div>

      {/* 群公告：全群可见的广播位。放在群说明之前 —— 公告是要所有人看见的，
          说明是介绍，权重本来就更低。 */}
      <div className="ui-sec">
        <span className="ui-sec-title">群公告</span>
        {room.announcement_updated_at && (
          <span className="ui-sec-note" style={{ marginLeft: 8 }}>
            {fmtDateTime(room.announcement_updated_at)}
          </span>
        )}
        {canEditProfile && (
          <button
            type="button"
            className="ui-log-toggle"
            style={{ marginLeft: 'auto' }}
            onClick={() => {
              setAnnounceDraft(room.announcement || '');
              setAnnounceOpen(true);
            }}
          >
            编辑
          </button>
        )}
      </div>
      <div className="ui-card">
        <div
          className={`rm-announce-text${room.announcement ? '' : ' rm-announce-text--empty'}`}
          style={{ padding: '12px 14px' }}
        >
          {room.announcement || '暂无群公告'}
        </div>
      </div>

      <div className="ui-sec">
        <span className="ui-sec-title">群说明</span>
        {canEditProfile && (
          <button
            type="button"
            className="ui-log-toggle"
            style={{ marginLeft: 'auto' }}
            onClick={() => {
              setDescDraft(room.description || '');
              setDescOpen(true);
            }}
          >
            编辑
          </button>
        )}
      </div>
      <div className="ui-card">
        <div className={`rm-desc-box ${room.description ? '' : 'rm-desc-box--empty'}`}>
          {room.description || '群主还没有填写群说明'}
        </div>
      </div>

      {isMember && (
        <>
          <div className="ui-sec"><span className="ui-sec-title">操作</span></div>
          <div className="ui-card">
            <button
              type="button"
              className="ui-row ui-row--tap"
              onClick={() =>
                nav.push('chat', {
                  conversation_type: 'room',
                  room_id: String(roomId),
                  title: room.name,
                  announce: room.announcement,
                })
              }
            >
              <span className="ui-ico" data-tone="green"><IconChat /></span>
              <span className="ui-main"><span className="ui-title">进入聊天</span></span>
              <span className="ui-arrow">›</span>
            </button>
          </div>
        </>
      )}

      <div className="ui-sec">
        <span className="ui-sec-title">群成员</span>
        <span className="ui-sec-note">
          {room.members.length} 人{isOwner && isHomeRoom ? ' · 长按可设管理员' : ''}
        </span>
      </div>
      <div className="ui-card">
        {room.members.map((m) => {
          const targetIsSelf = m.user.id === account?.id;
          // 移除权限与后端 handleRemoveRoomMember 对齐：
          //   群主 / 站点管理员 → 除自己与群主外都能移除（含其他管理员）；
          //   群管理员 → 只能移除普通成员（不能互踢，v0.9.0 收口结论不变）。
          const canRemove = isHomeRoom && !targetIsSelf && m.role !== 'owner' &&
            (isOwner || !!account?.is_admin || (myRole === 'admin' && m.role === 'member'));
          return (
            <MemberRow
              key={m.user.id}
              m={m}
              meId={account?.id}
              isOwner={isOwner}
              canRemove={canRemove}
              busy={busy}
              onOpenProfile={() =>
                nav.push('user_profile', {
                  account_id: String(m.user.id),
                  user: JSON.stringify(m.user),
                })
              }
              onSetRole={(role) => void setMemberRole(m.user.id, role)}
              onRemove={() => setMemberToRemove(m)}
            />
          );
        })}
      </div>

      <div className="ui-sec"><span className="ui-sec-title">管理</span></div>
      <div className="ui-card">
        {/* 邀请成员（v0.30.0 起镜像节点也能做）：服务端会把请求转发给归属节点执行，
            因为成员的权威只在那里。之前这条被 isHomeRoom 挡住，等于让在阿里云登录的
            群管理员只能跑到树莓派的域名下重登一次才能拉人。 */}
        {isMember && (
          <button
            type="button"
            className="ui-row ui-row--tap"
            onClick={() => {
              setInviteMsg('');
              setInviteSelected([]);
              setInviteQuery('');
              setInviteResults(null);
              setInviteOpen(true);
            }}
          >
            <span className="ui-ico" data-tone="blue"><IconInvite /></span>
            <span className="ui-main"><span className="ui-title">邀请成员</span></span>
            <span className="ui-arrow">›</span>
          </button>
        )}
        {canEditProfile && (
          <button
            type="button"
            className="ui-row ui-row--tap"
            onClick={() => {
              setNameDraft(room.name);
              setRenameOpen(true);
            }}
          >
            <span className="ui-ico" data-tone="gray"><IconEdit /></span>
            <span className="ui-main"><span className="ui-title">修改群名</span></span>
            <span className="ui-arrow">›</span>
          </button>
        )}
        {isOwner && isHomeRoom && (
          <button type="button" className="ui-row ui-row--tap" onClick={() => setTransferOpen(true)}>
            <span className="ui-ico" data-tone="purple"><IconShield /></span>
            <span className="ui-main"><span className="ui-title">转让群主</span></span>
            <span className="ui-arrow">›</span>
          </button>
        )}
        {isMember && !isOwner && (
          <button type="button" className="ui-row ui-row--tap" onClick={() => setConfirmLeave(true)}>
            <span className="ui-main"><span className="ui-title" style={{ color: 'var(--red)' }}>退出群聊</span></span>
          </button>
        )}
        {isOwner && isHomeRoom && (
          <button type="button" className="ui-row ui-row--tap" onClick={() => setConfirmDissolve(true)}>
            <span className="ui-main"><span className="ui-title" style={{ color: 'var(--red)' }}>解散群聊</span></span>
          </button>
        )}
      </div>

      <div className="ui-foot">群成员看到的是同一份群资料；头像与说明由群主或群管理员维护。</div>

      {/* 邀请对话框：输入即搜 → 多选 → 点「邀请」发出。 */}
      <ConfirmDialog
        open={inviteOpen}
        title="邀请成员"
        confirmText={busy ? '邀请中…' : inviteSelected.length > 0 ? `邀请（${inviteSelected.length}）` : '邀请'}
        onConfirm={() => void submitInvites()}
        onCancel={() => setInviteOpen(false)}
      >
        {inviteMsg && <div className="dialog-msg" style={{ color: 'var(--red)', marginBottom: 12 }}>{inviteMsg}</div>}
        <div className="search-wrap">
          <SearchBox
            value={inviteQuery}
            onChange={setInviteQuery}
            placeholder="昵称 / 账号 / 11 位手机号"
          />
        </div>
        <div className="dialog-hint">
          {inviteQuery.trim()
            ? inviteSearching
              ? '匹配中…'
              : inviteResults && inviteResults.length === 0
                ? '没有匹配到人，换个关键字试试；手机号需输入完整 11 位'
                : '点击选中，可多选，再点下方「邀请」'
            : inviteSearching
              ? '加载好友…'
              : '不输入则列出你的好友；也可以输入昵称、账号（前缀即可）或完整手机号'}
        </div>
        {inviteResults && inviteResults.length > 0 && (
          <div className="dialog-list">
            {inviteResults.map((c) => {
              const picked = inviteSelected.includes(c.id);
              const shownName = c.alias || c.nickname || c.username;
              return (
                <button
                  type="button"
                  key={c.id}
                  className={`dialog-user ${picked ? 'dialog-user--picked' : ''}`}
                  disabled={busy || c.already_member}
                  onClick={() => toggleInvitee(c)}
                >
                  <Avatar objectKey={c.avatar_object} name={shownName} size={36} />
                  <span className="dialog-user-main">
                    <span className="dialog-user-name">
                      {shownName}
                      {c.is_friend && !c.already_member && <span className="dialog-tag">好友</span>}
                      {c.already_member && <span className="dialog-tag dialog-tag--muted">已在群聊</span>}
                    </span>
                    <span className="dialog-user-sub">
                      @{c.username}
                      {c.alias && c.nickname ? ` · 昵称 ${c.nickname}` : ''}
                    </span>
                  </span>
                  <span className="dialog-pick" aria-hidden="true">{picked ? '✓' : ''}</span>
                </button>
              );
            })}
          </div>
        )}
      </ConfirmDialog>

      {/* 修改群名对话框 */}
      <ConfirmDialog
        open={renameOpen}
        title="修改群名"
        confirmText="保存"
        onConfirm={() => void rename()}
        onCancel={() => setRenameOpen(false)}
      >
        <label className="field">
          群名（1–32 字）
          <input
            className="chat-input-text"
            value={nameDraft}
            maxLength={32}
            disabled={busy}
            onChange={(e) => setNameDraft(e.target.value)}
            placeholder="输入新的群名"
          />
        </label>
      </ConfirmDialog>

      {/* 修改群说明对话框 */}
      <ConfirmDialog
        open={descOpen}
        title="群说明"
        confirmText="保存"
        onConfirm={() => void saveDescription()}
        onCancel={() => setDescOpen(false)}
      >
        <label className="field">
          说明（最多 {MAX_DESC} 字，留空即清空）
          <textarea
            className="note-area"
            value={descDraft}
            maxLength={MAX_DESC}
            disabled={busy}
            onChange={(e) => setDescDraft(e.target.value)}
            placeholder="例如：本群只聊周末爬山，广告一律移除"
          />
        </label>
      </ConfirmDialog>

      {/* 修改群公告对话框 */}
      <ConfirmDialog
        open={announceOpen}
        title="群公告"
        confirmText={busy ? '保存中…' : '保存'}
        onConfirm={() => void saveAnnouncement()}
        onCancel={() => setAnnounceOpen(false)}
      >
        <label className="field">
          公告（最多 {MAX_ANNOUNCE} 字，留空即清空）
          <textarea
            className="note-area"
            value={announceDraft}
            maxLength={MAX_ANNOUNCE}
            disabled={busy}
            onChange={(e) => setAnnounceDraft(e.target.value)}
            placeholder="例如：本周六 8:30 地铁 2 号线北新泾站集合，迟到不候"
          />
        </label>
        <div className="dialog-hint">公告全群可见，会显示在聊天页顶部，建议只写时间、地点一类必须知道的事。</div>
      </ConfirmDialog>

      {/* 转让对话框 */}
      <ConfirmDialog open={transferOpen} title="转让群主" confirmText="关闭" onConfirm={() => setTransferOpen(false)} onCancel={() => setTransferOpen(false)}>
        <div className="dialog-list">
          {room.members.filter((m) => m.role !== 'owner').map((m) => (
            <button type="button" key={m.user.id} className="dialog-user" disabled={busy} onClick={() => void transfer(m.user.id)}>
              <Avatar objectKey={m.user.avatar_object} name={m.user.nickname || m.user.username} size={36} />
              <span>{m.user.nickname || m.user.username}</span>
            </button>
          ))}
        </div>
      </ConfirmDialog>

      <ConfirmDialog open={confirmLeave} title="退出群聊" message="确定退出该群聊吗？" confirmText="退出" danger onConfirm={() => void leave()} onCancel={() => setConfirmLeave(false)} />
      <ConfirmDialog open={confirmDissolve} title="解散群聊" message="解散后所有成员将被移出，且不可恢复。" confirmText="解散" danger onConfirm={() => void dissolve()} onCancel={() => setConfirmDissolve(false)} />
      <ConfirmDialog open={memberToRemove != null} title="移除成员" message={`确定将 ${memberToRemove ? memberToRemove.user.nickname || memberToRemove.user.username : ''} 移出群聊吗？`} confirmText="移除" danger onConfirm={() => memberToRemove && void removeMember(memberToRemove.user.id)} onCancel={() => setMemberToRemove(null)} />

      {cropSource && (
        <AvatarCropper
          source={cropSource}
          title="调整群头像"
          onCancel={() => {
            setCropSource(null);
            if (avatarRef.current) avatarRef.current.value = '';
          }}
          onError={(err) => {
            setCropSource(null);
            if (avatarRef.current) avatarRef.current.value = '';
            setError(err instanceof Error ? err.message : '这张图片无法打开，请换一张');
          }}
          onConfirm={(blob) => {
            setCropSource(null);
            void uploadRoomAvatar(fileForUpload(blob, 'room-avatar'));
          }}
        />
      )}
    </SubPage>
  );
}
