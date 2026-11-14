// 个人信息页：头像（真实上传 POST /me/avatar）、只读用户名/角色/账号状态，
// 可编辑昵称与性别；保存走真实的 PATCH /api/v1/me/profile，成功后 refresh() 同步全局账号。
//
// v0.50.0：选完图先进裁剪器（AvatarCropper），用户自己拖位置 / 缩放，确认后
// 才上传。之前是「选什么传什么」，服务端按中心切成方图 —— 合影里被截掉半张脸
// 就是那时候的典型结果。
import { useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { api, ApiError } from '../../api';
import { useAuth } from '../../auth';
import { roleLabel, statusLabel } from '../../types';
import type { UpdateProfileRequest, UpdateProfileResponse } from '../../types';
import { Avatar } from '../../components/Avatar';
import { AvatarCropper } from '../../components/AvatarCropper';
import { fileForUpload, uploadAvatar } from '../../upload';
import type { UploadProgress } from '../../api';
import SubPage from '../SubPage';

export default function ProfilePage({ onBack }: { onBack: () => void }) {
  const { account, refresh } = useAuth();

  // hooks 必须在任何提前 return 之前调用。
  const initialNickname = account?.nickname ?? '';
  const initialGender = account?.gender ?? null;
  const [nickname, setNickname] = useState(initialNickname);
  const [gender, setGender] = useState<number | null>(initialGender);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [success, setSuccess] = useState('');

  // 头像上传状态
  const [uploading, setUploading] = useState(false);
  const [progress, setProgress] = useState(0);
  const fileRef = useRef<HTMLInputElement | null>(null);
  // 待裁剪的原图；非空即表示裁剪弹层打开。
  const [cropSource, setCropSource] = useState<File | null>(null);

  if (!account) return null; // RequireAuth 保证非空，此处仅作类型收窄。

  const displayName = account.nickname || account.username;

  /** 选完图先开裁剪器，不直接上传。 */
  function onPick(file: File | undefined) {
    if (!file) {
      // <input type="file"> 非受控：不清空的话重选同一张不触发 change。
      if (fileRef.current) fileRef.current.value = '';
      return;
    }
    setError('');
    setSuccess('');
    setCropSource(file);
  }

  /** 裁剪确认后真正上传（接的是原有那条「归一化 → POST /me/avatar」管线）。 */
  async function onUpload(file: File) {
    if (uploading) return;
    setUploading(true);
    setError('');
    setSuccess('');
    setProgress(0);
    try {
      const res = await uploadAvatar(file, (p: UploadProgress) => {
        setProgress(p.total ? Math.round((p.loaded / p.total) * 100) : 0);
      });
      if (!res.avatar_object) throw new Error('上传失败：未返回 avatar_object');
      await refresh();
      setSuccess('头像已更新');
    } catch (err) {
      const code = err instanceof ApiError ? err.code : undefined;
      setError(code === 'payload_too_large' ? '图片过大' : err instanceof Error ? err.message : String(err));
    } finally {
      setUploading(false);
      if (fileRef.current) fileRef.current.value = '';
    }
  }

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    setError('');
    setSuccess('');

    // 只提交发生变化的字段，避免触发与本字段无关的后端校验。
    const body: UpdateProfileRequest = {};
    if (nickname !== initialNickname) body.nickname = nickname;
    if (gender !== initialGender) body.gender = gender;
    if (Object.keys(body).length === 0) {
      setSuccess('资料没有变化');
      return;
    }

    setBusy(true);
    try {
      const updated = await api<UpdateProfileResponse>('/me/profile', {
        method: 'PATCH',
        body: JSON.stringify(body),
      });
      // 以服务端返回的（已去空格的）值为准，再刷新全局账号。
      setNickname(updated.nickname);
      setGender(updated.gender);
      await refresh();
      setSuccess('已保存');
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <SubPage
      title="个人信息"
      onBack={onBack}
      right={
        <button type="submit" form="profile-form" className="sub-action" disabled={busy}>
          {busy ? '保存中…' : '保存'}
        </button>
      }
    >
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
      {success && <div className="banner sub-banner" data-kind="info">{success}</div>}

      <form id="profile-form" className="form" onSubmit={onSubmit}>
        <div className="profile-group">
          <div className="profile-row profile-row--avatar">
            <span className="profile-label">头像</span>
            <button
              type="button"
              className="avatar-btn"
              onClick={() => fileRef.current?.click()}
              disabled={uploading}
              aria-label="更换头像"
            >
              <Avatar objectKey={account.avatar_object} name={displayName} size={56} />
            </button>
            <input
              ref={fileRef}
              type="file"
              accept="image/*"
              hidden
              onChange={(e) => onPick(e.target.files?.[0])}
            />
            <span className="profile-hint">{uploading ? `上传中… ${progress}%` : '点击更换，可选裁剪'}</span>
          </div>
          <div className="profile-row">
            <span className="profile-label">用户名</span>
            <span className="profile-value">{account.username}</span>
          </div>
          <label className="profile-row">
            <span className="profile-label">昵称</span>
            <input
              className="profile-input"
              value={nickname}
              onChange={(e) => setNickname(e.target.value)}
              maxLength={32}
              placeholder="未设置"
              autoComplete="nickname"
            />
          </label>
          <label className="profile-row">
            <span className="profile-label">性别</span>
            <select
              className="profile-input"
              value={gender === null ? '' : String(gender)}
              onChange={(e) => setGender(e.target.value === '' ? null : Number(e.target.value))}
            >
              <option value="">未设置</option>
              <option value="0">保密</option>
              <option value="1">男</option>
              <option value="2">女</option>
            </select>
          </label>
          <div className="profile-row">
            <span className="profile-label">角色</span>
            <span className="profile-value">{roleLabel[account.role] ?? account.role}</span>
          </div>
          <div className="profile-row">
            <span className="profile-label">账号状态</span>
            <span className="profile-value">{statusLabel[account.status] ?? account.status}</span>
          </div>
        </div>

        <p className="profile-tip">昵称最多 32 个字符，保存时会进行敏感词校验；资料仅本人可见与修改。</p>
        {/* 供键盘回车与辅助技术触发表单提交，视觉上隐藏。 */}
        <button type="submit" className="sr-only" disabled={busy}>保存</button>
      </form>

      {cropSource && (
        <AvatarCropper
          source={cropSource}
          title="调整头像"
          onCancel={() => {
            setCropSource(null);
            if (fileRef.current) fileRef.current.value = '';
          }}
          onError={(err) => {
            // 连归一化都过不去（真 HEIC 解不开 / 0 字节 / 选错文件）：
            // 关掉弹层，把原始错误原样交给上面的横幅，别让用户对着一个空框干等。
            setCropSource(null);
            if (fileRef.current) fileRef.current.value = '';
            setError(err instanceof Error ? err.message : '这张图片无法打开，请换一张');
          }}
          onConfirm={(blob) => {
            setCropSource(null);
            void onUpload(fileForUpload(blob, 'avatar'));
          }}
        />
      )}
    </SubPage>
  );
}
