// 朋友圈页（v0.10.0）：好友之间互相可见的动态流 + 发布 + 点赞 + 评论。
//
// 三个必须守住的边界：
//   1. 图片不是 <img src="/api/v1/images/..."> —— 取图要带 Bearer，统一走
//      ImageMessage / apiBlob，浏览器缓存不到、也不会把 token 写进 URL；
//   2. 发布是「先传图拿 blob_id，再带着 blob_ids 发动态」两步，动态本身只存引用；
//   3. 删除是软删，动态作者的评论删除权与动态作者本人同级（朋友圈的常规语义：
//      我发的内容，别人在我的动态下评论，我有权清理）。
//
// 兼容性：不用 crypto.randomUUID / Array.prototype.at / aspect-ratio 等新 API，
// 老内核（微信 X5、旧安卓 WebView）上同样可用。
import { useCallback, useEffect, useRef, useState } from 'react';
import { api, ApiError } from '../../api';
import { useAuth } from '../../auth';
import { Avatar } from '../../components/Avatar';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { ImageMessage } from '../../components/ImageMessage';
import { CHAT_IMAGE_OPTIONS, compressImage, uploadMomentImage } from '../../upload';
import type { MomentCommentView, MomentFeed, MomentView, PublicUser } from '../../types';
import { useSubNav } from '../SubPage';
import SubPage from '../SubPage';
import { useRealtime } from '../../realtime';

/** 单条动态最多 9 张图（与服务端 maxMomentImages 一致）。 */
const MAX_IMAGES = 9;

interface PickedImage {
  key: string;
  localUrl: string;
  jpeg: Blob;
  blobId: string;
  state: 'uploading' | 'done' | 'failed';
  percent: number;
}

/** 相对时间：朋友圈读起来比精确时间戳顺。 */
function timeText(iso: string): string {
  const t = new Date(iso).getTime();
  if (!t) return '';
  const diff = Date.now() - t;
  if (diff < 60000) return '刚刚';
  if (diff < 3600000) return `${Math.floor(diff / 60000)}分钟前`;
  if (diff < 86400000) return `${Math.floor(diff / 3600000)}小时前`;
  if (diff < 172800000) return '昨天';
  const d = new Date(t);
  const now = new Date();
  if (d.getFullYear() === now.getFullYear()) {
    return `${d.getMonth() + 1}月${d.getDate()}日`;
  }
  return `${d.getFullYear()}年${d.getMonth() + 1}月${d.getDate()}日`;
}

function shortName(u: PublicUser | null, fallback = '已注销用户'): string {
  if (!u) return fallback;
  return u.nickname || u.username || fallback;
}

/** 九宫格图片区。1 张大图、2/4 张两列，其余三列。 */
function MomentGrid({ images, onOpen }: { images: string[]; onOpen: (blobId: string) => void }) {
  const n = images.length;
  if (n === 0) return null;
  const cols = n === 1 ? 1 : n === 2 || n === 4 ? 2 : 3;
  const cells = [];
  for (let i = 0; i < n; i += 1) {
    const blobId = images[i];
    cells.push(
      <div className="moment-grid-cell" key={`${blobId}_${i}`}>
        <ImageMessage blobId={blobId} onClick={() => onOpen(blobId)} />
      </div>,
    );
  }
  return <div className={`moment-grid moment-grid--${cols} moment-grid--n${n}`.trim()}>{cells}</div>;
}

interface MomentCardProps {
  moment: MomentView;
  myId: number;
  onOpenImage: (blobId: string) => void;
  onOpenUser: (u: PublicUser | null) => void;
  onToggleLike: (m: MomentView) => void;
  onComment: (m: MomentView) => void;
  onDelete: (m: MomentView) => void;
  onDeleteComment: (m: MomentView, c: MomentCommentView) => void;
  commenting: boolean;
}

function MomentCard({
  moment,
  myId,
  onOpenImage,
  onOpenUser,
  onToggleLike,
  onComment,
  onDelete,
  onDeleteComment,
  commenting,
}: MomentCardProps) {
  const author = moment.author;
  const name = moment.mine ? '我' : shortName(author);
  return (
    <article className="moment-card">
      <button
        type="button"
        className="moment-avatar"
        onClick={() => onOpenUser(author)}
        aria-label={`查看 ${name} 的资料`}
      >
        <Avatar objectKey={author ? author.avatar_object : null} name={name} size={40} />
      </button>
      <div className="moment-body">
        <div className="moment-head">
          <button type="button" className="moment-name" onClick={() => onOpenUser(author)}>
            {name}
          </button>
          {moment.visibility === 'private' && <span className="moment-tag">仅自己可见</span>}
        </div>
        {moment.text && <p className="moment-text">{moment.text}</p>}
        <MomentGrid images={moment.images} onOpen={onOpenImage} />
        <div className="moment-meta">
          <span className="moment-time">{timeText(moment.created_at)}</span>
          <div className="moment-acts">
            <button
              type="button"
              className={`moment-act ${moment.liked_by_me ? 'is-on' : ''}`}
              onClick={() => onToggleLike(moment)}
              aria-pressed={moment.liked_by_me}
            >
              {moment.liked_by_me ? '取消赞' : '赞'}
            </button>
            <button type="button" className="moment-act" onClick={() => onComment(moment)}>
              评论
            </button>
            {moment.mine && (
              <button type="button" className="moment-act moment-act--danger" onClick={() => onDelete(moment)}>
                删除
              </button>
            )}
          </div>
        </div>

        {(moment.likes.length > 0 || moment.comments.length > 0) && (
          <div className="moment-social">
            {moment.likes.length > 0 && (
              <div className="moment-likes">
                <span className="moment-like-icon" aria-hidden="true">
                  ♥
                </span>
                <span className="moment-like-names">
                  {moment.likes
                    .map((l) => (l.user && l.user.id === myId ? '我' : shortName(l.user)))
                    .join('、')}
                </span>
              </div>
            )}
            {moment.comments.map((c) => (
              <div className="moment-comment" key={c.comment_id}>
                <span className="moment-comment-who">
                  {c.author && c.author.id === myId ? '我' : shortName(c.author)}
                </span>
                <span className="moment-comment-text">{c.text}</span>
                {(c.mine || moment.mine) && (
                  <button
                    type="button"
                    className="moment-comment-del"
                    onClick={() => onDeleteComment(moment, c)}
                    aria-label="删除这条评论"
                  >
                    ×
                  </button>
                )}
              </div>
            ))}
          </div>
        )}

        {commenting && (
          <div className="moment-comment-open">
            <span className="moment-comment-hint">正在评论…</span>
          </div>
        )}
      </div>
    </article>
  );
}

export default function MomentsPage() {
  const nav = useSubNav();
  const rt = useRealtime();
  const { account } = useAuth();
  const myId = account ? account.id : 0;

  const params = nav.current ? nav.current.params ?? {} : {};
  const authorId = Number(params.author_id ?? 0) || 0;
  const title = '朋友圈';

  const [moments, setMoments] = useState<MomentView[]>([]);
  const [cursor, setCursor] = useState(0);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [busyMoment, setBusyMoment] = useState('');

  // 发布器
  const [text, setText] = useState('');
  const [visibility, setVisibility] = useState<'friends' | 'private'>('friends');
  const [picked, setPicked] = useState<PickedImage[]>([]);
  const [publishing, setPublishing] = useState(false);
  const [composerOpen, setComposerOpen] = useState(false);
  const fileRef = useRef<HTMLInputElement | null>(null);
  const keySeq = useRef(0);

  // 评论
  const [commentFor, setCommentFor] = useState('');
  const [commentDraft, setCommentDraft] = useState('');
  const [commentBusy, setCommentBusy] = useState(false);

  // 删除确认
  const [pendingDelete, setPendingDelete] = useState<
    { type: 'moment' | 'comment'; momentId: string; commentId?: string } | null
  >(null);

  const canCompose = authorId === 0 || authorId === myId;

  const load = useCallback(
    async (reset: boolean) => {
      setError('');
      if (reset) setLoading(true);
      try {
        const qs = new URLSearchParams();
        if (authorId) qs.set('author_id', String(authorId));
        if (!reset && cursor) qs.set('before', String(cursor));
        qs.set('limit', '20');
        const data = await api<MomentFeed>(`/moments?${qs.toString()}`);
        const list = data.moments ?? [];
        setMoments((prev) => {
          if (reset) return list;
          const seen = new Set(prev.map((m) => m.moment_id));
          const merged = prev.slice();
          for (const m of list) if (!seen.has(m.moment_id)) merged.push(m);
          return merged;
        });
        setCursor(data.next_cursor ?? 0);
        setHasMore(!!data.has_more);
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      } finally {
        setLoading(false);
      }
    },
    [authorId, cursor],
  );

  useEffect(() => {
    void load(true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [authorId]);

  // 进页面即清掉「发现」上的朋友圈红点。
  useEffect(() => {
    rt.clearMomentBadge();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // 离开时释放未发布的本地预览 URL，避免泄漏。
  const pickedRef = useRef<PickedImage[]>([]);
  pickedRef.current = picked;
  useEffect(
    () => () => {
      for (const p of pickedRef.current) URL.revokeObjectURL(p.localUrl);
    },
    [],
  );

  async function onPickFiles(files: FileList | null) {
    if (!files || files.length === 0) return;
    const room = MAX_IMAGES - picked.length;
    if (room <= 0) {
      setError(`一条朋友圈最多 ${MAX_IMAGES} 张图片`);
      return;
    }
    const list: File[] = [];
    for (let i = 0; i < files.length && list.length < room; i += 1) list.push(files[i]);
    setError('');
    for (const file of list) {
      keySeq.current += 1;
      const key = `p${Date.now()}_${keySeq.current}`;
      let jpeg: Blob;
      let localUrl: string;
      try {
        const compressed = await compressImage(file, CHAT_IMAGE_OPTIONS);
        jpeg = compressed.blob;
        localUrl = URL.createObjectURL(jpeg);
      } catch {
        setError('有图片无法处理（可能是 HEIC 格式），请换一张');
        continue;
      }
      const item: PickedImage = { key, localUrl, jpeg, blobId: '', state: 'uploading', percent: 0 };
      setPicked((prev) => [...prev, item]);
      void uploadOne(item);
    }
    if (fileRef.current) fileRef.current.value = '';
  }

  async function uploadOne(item: PickedImage) {
    try {
      const res = await uploadMomentImage(item.jpeg, (p) => {
        const percent = p.total > 0 ? Math.round((p.loaded / p.total) * 100) : 0;
        setPicked((prev) => prev.map((x) => (x.key === item.key ? { ...x, percent } : x)));
      });
      if (!res.blob_id) throw new ApiError('upload_failed', '图片上传失败');
      setPicked((prev) =>
        prev.map((x) => (x.key === item.key ? { ...x, blobId: res.blob_id as string, state: 'done' } : x)),
      );
    } catch {
      setPicked((prev) => prev.map((x) => (x.key === item.key ? { ...x, state: 'failed' } : x)));
    }
  }

  function removePicked(key: string) {
    setPicked((prev) => {
      const hit = prev.find((x) => x.key === key);
      if (hit) URL.revokeObjectURL(hit.localUrl);
      return prev.filter((x) => x.key !== key);
    });
  }

  async function publish() {
    const body = text.trim();
    const blobIds = picked.filter((p) => p.state === 'done' && p.blobId).map((p) => p.blobId);
    if (!body && blobIds.length === 0) {
      setError('写点什么或选一张图片吧');
      return;
    }
    if (picked.some((p) => p.state === 'uploading')) {
      setError('图片还在上传，稍等一下');
      return;
    }
    setPublishing(true);
    setError('');
    try {
      const created = await api<MomentView>('/moments', {
        method: 'POST',
        body: JSON.stringify({ text: body, blob_ids: blobIds, visibility }),
      });
      setMoments((prev) => [created, ...prev]);
      setText('');
      setVisibility('friends');
      for (const p of picked) URL.revokeObjectURL(p.localUrl);
      setPicked([]);
      setComposerOpen(false);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setPublishing(false);
    }
  }

  async function toggleLike(m: MomentView) {
    if (busyMoment === m.moment_id) return;
    setBusyMoment(m.moment_id);
    try {
      const res = await api<{ liked: boolean }>(`/moments/${m.moment_id}/like`, { method: 'POST' });
      setMoments((prev) =>
        prev.map((x) => {
          if (x.moment_id !== m.moment_id) return x;
          const me: PublicUser | null = account
            ? { id: account.id, username: account.username, nickname: account.nickname, avatar_object: account.avatar_object }
            : null;
          if (res.liked) {
            if (x.likes.some((l) => l.user && l.user.id === myId)) return { ...x, liked_by_me: true };
            return { ...x, liked_by_me: true, likes: [...x.likes, { user: me, created_at: new Date().toISOString() }] };
          }
          return {
            ...x,
            liked_by_me: false,
            likes: x.likes.filter((l) => !(l.user && l.user.id === myId)),
          };
        }),
      );
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusyMoment('');
    }
  }

  async function submitComment(m: MomentView) {
    const body = commentDraft.trim();
    if (!body || commentBusy) return;
    setCommentBusy(true);
    try {
      const created = await api<MomentCommentView>(`/moments/${m.moment_id}/comments`, {
        method: 'POST',
        body: JSON.stringify({ text: body }),
      });
      setMoments((prev) =>
        prev.map((x) => (x.moment_id === m.moment_id ? { ...x, comments: [...x.comments, created] } : x)),
      );
      setCommentDraft('');
      setCommentFor('');
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setCommentBusy(false);
    }
  }

  async function doDelete() {
    if (!pendingDelete) return;
    const target = pendingDelete;
    setPendingDelete(null);
    try {
      if (target.type === 'moment') {
        await api<unknown>(`/moments/${target.momentId}`, { method: 'DELETE' });
        setMoments((prev) => prev.filter((x) => x.moment_id !== target.momentId));
      } else if (target.commentId) {
        await api<unknown>(`/moments/${target.momentId}/comments/${target.commentId}`, { method: 'DELETE' });
        setMoments((prev) =>
          prev.map((x) =>
            x.moment_id === target.momentId
              ? { ...x, comments: x.comments.filter((c) => c.comment_id !== target.commentId) }
              : x,
          ),
        );
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  function openUser(u: PublicUser | null) {
    if (!u || u.id === myId) return;
    nav.push('user_profile', { account_id: String(u.id), user: JSON.stringify(u) });
  }

  return (
    <SubPage
      title={title}
      onBack={nav.pop}
      right={
        canCompose ? (
          <button type="button" className="sub-action" onClick={() => setComposerOpen((v) => !v)}>
            {composerOpen ? '收起' : '发布'}
          </button>
        ) : undefined
      }
    >
      {error && (
        <div className="banner sub-banner" data-kind="error">
          {error}
        </div>
      )}

      {canCompose && composerOpen && (
        <section className="panel moment-composer">
          <textarea
            className="note-area"
            placeholder="这一刻的想法…"
            value={text}
            maxLength={2000}
            onChange={(e) => setText(e.target.value)}
          />
          <div className="moment-picked">
            {picked.map((p) => (
              <div className="moment-picked-item" key={p.key}>
                <img src={p.localUrl} alt="" />
                {p.state === 'uploading' && (
                  <div className="moment-picked-mask">{p.percent > 0 ? `${p.percent}%` : '…'}</div>
                )}
                {p.state === 'failed' && (
                  <button
                    type="button"
                    className="moment-picked-mask moment-picked-retry"
                    onClick={() => {
                      setPicked((prev) => prev.map((x) => (x.key === p.key ? { ...x, state: 'uploading' } : x)));
                      void uploadOne(p);
                    }}
                  >
                    重试
                  </button>
                )}
                <button
                  type="button"
                  className="moment-picked-del"
                  onClick={() => removePicked(p.key)}
                  aria-label="移除这张图片"
                >
                  ×
                </button>
              </div>
            ))}
            {picked.length < MAX_IMAGES && (
              <button type="button" className="moment-picked-add" onClick={() => fileRef.current?.click()}>
                +
              </button>
            )}
          </div>
          <input
            ref={fileRef}
            type="file"
            accept="image/*"
            multiple
            className="sr-only"
            onChange={(e) => void onPickFiles(e.target.files)}
          />
          <div className="moment-composer-acts">
            <label className="moment-vis">
              <span>可见范围</span>
              <select
                value={visibility}
                onChange={(e) => setVisibility(e.target.value === 'private' ? 'private' : 'friends')}
              >
                <option value="friends">好友可见</option>
                <option value="private">仅自己可见</option>
              </select>
            </label>
            <button type="button" className="btn-primary moment-send" disabled={publishing} onClick={() => void publish()}>
              {publishing ? '发布中…' : '发表'}
            </button>
          </div>
        </section>
      )}

      {loading && <div className="empty">加载中…</div>}

      {!loading && moments.length === 0 && (
        <div className="empty">
          <div className="big">还没有动态</div>
          <div>好友发的朋友圈会出现在这里</div>
        </div>
      )}

      {moments.map((m) => (
        <div key={m.moment_id}>
          <MomentCard
            moment={m}
            myId={myId}
            commenting={commentFor === m.moment_id}
            onOpenImage={(blobId) => nav.push('image_viewer', { blob_id: blobId })}
            onOpenUser={openUser}
            onToggleLike={(x) => void toggleLike(x)}
            onComment={(x) => {
              setCommentFor(commentFor === x.moment_id ? '' : x.moment_id);
              setCommentDraft('');
            }}
            onDelete={(x) => setPendingDelete({ type: 'moment', momentId: x.moment_id })}
            onDeleteComment={(x, c) =>
              setPendingDelete({ type: 'comment', momentId: x.moment_id, commentId: c.comment_id })
            }
          />
          {commentFor === m.moment_id && (
            <div className="moment-comment-bar">
              <input
                className="moment-comment-input"
                placeholder="评论"
                value={commentDraft}
                maxLength={500}
                autoFocus
                onChange={(e) => setCommentDraft(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') void submitComment(m);
                }}
              />
              <button
                type="button"
                className="moment-comment-send"
                disabled={commentBusy || !commentDraft.trim()}
                onClick={() => void submitComment(m)}
              >
                发送
              </button>
            </div>
          )}
        </div>
      ))}

      {hasMore && !loading && (
        <div className="moment-more">
          <button type="button" className="mini" onClick={() => void load(false)}>
            加载更早的动态
          </button>
        </div>
      )}

      <ConfirmDialog
        open={pendingDelete !== null}
        title={pendingDelete && pendingDelete.type === 'moment' ? '删除这条朋友圈？' : '删除这条评论？'}
        message="删除后无法恢复。"
        confirmText="删除"
        danger
        onConfirm={() => void doDelete()}
        onCancel={() => setPendingDelete(null)}
      />
    </SubPage>
  );
}
