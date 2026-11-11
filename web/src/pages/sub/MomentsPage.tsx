// 朋友圈页（v0.11.0 视觉重做）：版面逐处对照微信朋友圈。
//
// 与 v0.10.0 的差别全在「像不像」上：
//   1. 顶部是整屏封面（可换图），封面右下压着昵称与方角头像，头像骑在封面与
//      内容的分界线上 —— 这是朋友圈最强的识别特征，所以宁可为它加一张封面表；
//   2. 没有导航栏。返回箭头与相机（发表）浮在封面上，白描边 + 阴影，随封面
//      明暗都能看清；
//   3. 动态条目：头像是 40px 方角，昵称是微信蓝 #576b95，「…」是右下角一个小
//      灰块，点赞/评论是它弹出来的深色浮层 —— 不是三个并排的按钮；
//   4. 点赞与评论共用一块浅灰底，顶上一个小三角指向「…」，评论最多先显示
//      3 条，多的收成「余下 N 条」；
//   5. 发表页是独立整屏：左上取消、右上「发表」，正文、九宫格、「谁可以看」。
//
// 三个必须守住的边界（沿用 v0.10.0）：
//   1. 图片不是 <img src="/api/v1/images/..."> —— 取图要带 Bearer，统一走
//      ImageMessage / apiBlob，浏览器缓存不到、也不会把 token 写进 URL；
//   2. 发布是「先传图拿 blob_id，再带着 blob_ids 发动态」两步；
//   3. 删除是软删，动态作者对自己动态下别人的评论也有清理权。
//
// 兼容性：不用 crypto.randomUUID / Array.prototype.at / aspect-ratio / inset 简写，
// 老内核（微信 X5、旧安卓 WebView）上同样可用。
import { useCallback, useEffect, useRef, useState } from 'react';
import { api, apiBlob } from '../../api';
import { useAuth } from '../../auth';
import { Avatar } from '../../components/Avatar';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { ImageMessage } from '../../components/ImageMessage';
import { CHAT_IMAGE_OPTIONS, COVER_IMAGE_OPTIONS, compressImage, uploadMomentCover, uploadMomentImage } from '../../upload';
import type { MomentCommentView, MomentCover, MomentFeed, MomentView, PublicUser } from '../../types';
import { useSubNav } from '../SubPage';
import { useRealtime } from '../../realtime';
import { captureScroll, restoreScroll } from '../../scrollAnchor';

/** 单条动态最多 9 张图（与服务端 maxMomentImages 一致）。 */
const MAX_IMAGES = 9;
/** 评论默认只展开 3 条，其余收成「余下 N 条」——与微信一致。 */
const VISIBLE_COMMENTS = 3;

interface PickedImage {
  key: string;
  localUrl: string;
  jpeg: Blob;
  blobId: string;
  state: 'uploading' | 'done' | 'failed';
  percent: number;
  /** 上传失败原因（成功 / 上传中为空）。失败缩略图上直接显示，别让用户猜。 */
  error?: string;
  /** 失败原因的错误码（payload_too_large / unsupported_image_format …）。 */
  errorCode?: string;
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

/**
 * 失败缩略图上的短标签。
 *
 * 九宫格格子只有 ~110px 宽，把「图片格式不支持，请换成 JPG／PNG／GIF／WebP 格式」
 * 原样塞进去会被裁成半截；title 属性在手机上又点不出来。所以遮罩上给一句能直接
 * 指导动作的短语，完整 message 放 title 供桌面端悬停看。
 */
function failureLabel(item: PickedImage): string {
  switch (item.errorCode) {
    case 'payload_too_large':
      return '图片太大';
    case 'unsupported_image_format':
    case 'invalid_image':
      return '格式不支持';
    case 'network_error':
      return '网络错误';
    case 'muted':
      return '被禁言';
    default:
      return '上传失败';
  }
}

function CameraIcon() {
  return (
    <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M3 8.5h3.4l1.3-2h8.6l1.3 2H21v11H3z" />
      <circle cx="12" cy="13.6" r="3.5" />
    </svg>
  );
}

function BackIcon() {
  return (
    <svg width="26" height="26" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M15.2 4.5L8 12l7.2 7.5" />
    </svg>
  );
}

function DotsIcon() {
  return (
    <svg width="17" height="5" viewBox="0 0 17 5" aria-hidden="true">
      <circle cx="2.5" cy="2.5" r="1.6" fill="currentColor" />
      <circle cx="8.5" cy="2.5" r="1.6" fill="currentColor" />
      <circle cx="14.5" cy="2.5" r="1.6" fill="currentColor" />
    </svg>
  );
}

function HeartIcon({ filled }: { filled?: boolean }) {
  return (
    <svg width="16" height="15" viewBox="0 0 24 22" aria-hidden="true" fill={filled ? 'currentColor' : 'none'} stroke="currentColor" strokeWidth="1.7" strokeLinejoin="round">
      <path d="M12 20S3.4 14.6 3.4 9.5A4.7 4.7 0 0 1 12 6.4a4.7 4.7 0 0 1 8.6 3.1C20.6 14.6 12 20 12 20z" />
    </svg>
  );
}

function CommentIcon() {
  return (
    <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinejoin="round" aria-hidden="true">
      <path d="M21 11.8a8.2 8.2 0 0 1-12 7.3L4.5 20.5l1.4-4.2A8.2 8.2 0 1 1 21 11.8z" />
    </svg>
  );
}

/** 九宫格。1 张按原比例显示，2/4 张两列，3 张「左大右二」，其余三列方形裁切。 */
function MomentGrid({ images, onOpen }: { images: string[]; onOpen: (blobId: string) => void }) {
  const n = images.length;
  if (n === 0) return null;

  const cell = (blobId: string, i: number) => (
    <div className="mm-grid-cell" key={`${blobId}_${i}`}>
      <ImageMessage blobId={blobId} onClick={() => onOpen(blobId)} />
    </div>
  );

  // 三张不按三列切：微信是「左边一大格、右边上下两小格」，
  // 三张等分会让横图被压成窄条，也不像朋友圈。
  if (n === 3) {
    return (
      <div className="mm-grid is-3s">
        {cell(images[0], 0)}
        <div className="mm-grid-split">
          {cell(images[1], 1)}
          {cell(images[2], 2)}
        </div>
      </div>
    );
  }

  const shape = n === 1 ? 'is-1' : n === 2 || n === 4 ? 'is-2' : 'is-3';
  const cells = [];
  for (let i = 0; i < n; i += 1) cells.push(cell(images[i], i));
  return <div className={`mm-grid ${shape}`}>{cells}</div>;
}

interface MomentItemProps {
  moment: MomentView;
  myId: number;
  popOpen: boolean;
  expanded: boolean;
  onTogglePop: (rect: DOMRect) => void;
  onExpand: () => void;
  onOpenImage: (blobId: string) => void;
  onOpenAuthor: (u: PublicUser | null) => void;
  onOpenProfile: (u: PublicUser | null) => void;
  onDeleteComment: (m: MomentView, c: MomentCommentView) => void;
}

function MomentItem({
  moment,
  myId,
  popOpen,
  expanded,
  onTogglePop,
  onExpand,
  onOpenImage,
  onOpenAuthor,
  onOpenProfile,
  onDeleteComment,
}: MomentItemProps) {
  const author = moment.author;
  // 微信里自己的动态也显示自己的昵称（只有评论/点赞里才写「我」），照做。
  const name = shortName(author, moment.mine ? '我' : '已注销用户');
  const hidden = !expanded && moment.comments.length > VISIBLE_COMMENTS;
  const shown = hidden ? moment.comments.slice(0, VISIBLE_COMMENTS) : moment.comments;

  return (
    <li className="mm-item" data-mid={moment.moment_id}>
      <div className="mm-item-inner">
        <button
          type="button"
          className="mm-ava-btn"
          onClick={() => onOpenAuthor(author)}
          aria-label={`查看 ${name} 的朋友圈`}
        >
          <Avatar objectKey={author ? author.avatar_object : null} name={name} size={40} />
        </button>

        <div className="mm-body">
          <div className="mm-head">
            <button type="button" className="mm-name" onClick={() => onOpenProfile(author)}>
              {name}
            </button>
            {moment.visibility === 'private' && <span className="mm-lock">仅自己可见</span>}
          </div>

          {moment.text && <p className="mm-text">{moment.text}</p>}
          <MomentGrid images={moment.images} onOpen={onOpenImage} />

          <div className="mm-meta">
            <span className="mm-time">{timeText(moment.created_at)}</span>
            <button
              type="button"
              className={`mm-dots ${popOpen ? 'is-open' : ''}`}
              aria-label="点赞或评论"
              aria-expanded={popOpen}
              onClick={(e) => {
                e.stopPropagation();
                onTogglePop(e.currentTarget.getBoundingClientRect());
              }}
            >
              <DotsIcon />
            </button>
          </div>

          {(moment.likes.length > 0 || moment.comments.length > 0) && (
            <div className="mm-social">
              {moment.likes.length > 0 && (
                <div className="mm-likes">
                  <span className="mm-likes-icon">
                    <HeartIcon filled />
                  </span>
                  <span className="mm-likes-names">
                    {moment.likes
                      .map((l) => (l.user && l.user.id === myId ? '我' : shortName(l.user)))
                      .join('，')}
                  </span>
                </div>
              )}
              {moment.comments.length > 0 && (
                <div className={`mm-comment-list ${moment.likes.length > 0 ? 'is-sep' : ''}`}>
                  {shown.map((c) => {
                    const who = c.author && c.author.id === myId ? '我' : shortName(c.author);
                    const canDel = c.mine || moment.mine;
                    return (
                      <div className="mm-comment" key={c.comment_id}>
                        <span className="mm-comment-who">{who}</span>
                        <span className="mm-comment-colon">：</span>
                        <span
                          className={`mm-comment-text ${canDel ? 'is-delible' : ''}`}
                          onClick={() => {
                            if (canDel) onDeleteComment(moment, c);
                          }}
                        >
                          {c.text}
                        </span>
                      </div>
                    );
                  })}
                  {hidden && (
                    <button type="button" className="mm-more-comments" onClick={onExpand}>
                      余下 {moment.comments.length - VISIBLE_COMMENTS} 条
                      <span className="mm-chev">›</span>
                    </button>
                  )}
                </div>
              )}
            </div>
          )}

        </div>
      </div>
    </li>
  );
}

export default function MomentsPage() {
  const nav = useSubNav();
  const rt = useRealtime();
  const { account } = useAuth();
  const myId = account ? account.id : 0;
  const myName = account ? account.nickname || account.username : '';

  const params = nav.current ? nav.current.params ?? {} : {};
  const authorId = Number(params.author_id ?? 0) || 0;
  const isMine = authorId === 0 || authorId === myId;
  const pageTitle = isMine ? '朋友圈' : `${params.name || '好友'}的朋友圈`;

  const [moments, setMoments] = useState<MomentView[]>([]);
  const [cursor, setCursor] = useState(0);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  /**
   * 点赞请求在飞时的锁。用 ref 而不是 state 判重（v0.38.5）：
   * 连点时两下点击可能落在**同一批渲染**里，此时 state 还是旧值（空串），
   * 于是两次请求一起飞出去 —— 服务端把赞翻转两次，界面最终与真实状态相反。
   * 写法与 ArticlePage 的 likeLock.current 保持一致。
   */
  const likeLock = useRef(false);
  /**
   * 「…」浮层。位置按点击时「…」的屏幕坐标现算，并且浮层挂在页面根节点上、
   * 不挂在列表里 —— 列表是 overflow:auto 的，浮层放里面会被列表上边缘裁掉
   * （实测：第一条约动态点开只剩一条黑边）。
   */
  const [pop, setPop] = useState<{ id: string; right: number; top: number | null; bottom: number | null } | null>(
    null,
  );
  const pageRef = useRef<HTMLDivElement | null>(null);
  /** 真正的滚动容器（.mm-scroll）：静默刷新时要拿它做滚动锚定。 */
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const [expanded, setExpanded] = useState<string[]>([]);

  // 封面（仅自己主页）
  const [coverUrl, setCoverUrl] = useState<string | null>(null);
  const [coverBusy, setCoverBusy] = useState(false);
  const coverUrlRef = useRef<string | null>(null);
  const coverInputRef = useRef<HTMLInputElement | null>(null);

  // 发布页
  const [composerOpen, setComposerOpen] = useState(false);
  const [text, setText] = useState('');
  const [visibility, setVisibility] = useState<'friends' | 'private'>('friends');
  const [picked, setPicked] = useState<PickedImage[]>([]);
  const [publishing, setPublishing] = useState(false);
  const fileRef = useRef<HTMLInputElement | null>(null);
  const keySeq = useRef(0);

  // 评论
  const [commentFor, setCommentFor] = useState('');
  const [commentDraft, setCommentDraft] = useState('');
  const [commentBusy, setCommentBusy] = useState(false);

  // 底部动作面板（换封面 / 选可见范围）
  const [sheet, setSheet] = useState<'' | 'cover' | 'visibility'>('');

  // 删除确认
  const [pendingDelete, setPendingDelete] = useState<
    { type: 'moment' | 'comment'; momentId: string; commentId?: string } | null
  >(null);

  /**
   * @param reset  true = 回第一页（切人 / 手动重试）；false = 按 cursor 加载更早
   * @param silent 静默刷新：不置 loading、不清空列表、不动 cursor，只把最新一页
   *               合并进头部 —— 收到 moments_changed 帧时走这条路。
   */
  const load = useCallback(
    async (reset: boolean, silent = false) => {
      // v0.38.5：静默刷新不许清错误横幅。silent 是「收到 moments_changed 帧
      // 后顺手合并最新一页」，它每秒都可能触发一次；无条件 setError('') 会让
      // 用户刚看到的「有 2 张图片上传失败」在下一帧就凭空消失，症状是
      // 「报错闪一下就没了，我还以为没事了」。
      if (!silent) setError('');
      if (reset && !silent) setLoading(true);
      const snap = silent ? captureScroll(scrollRef.current) : null;
      try {
        const qs = new URLSearchParams();
        if (authorId) qs.set('author_id', String(authorId));
        // 静默刷新永远要「最新一页」，不能带 cursor，否则拉回来的是更早的旧数据。
        if (!reset && !silent && cursor) qs.set('before', String(cursor));
        qs.set('limit', '20');
        const data = await api<MomentFeed>(`/moments?${qs.toString()}`);
        const list = data.moments ?? [];
        setMoments((prev) => {
          if (silent) {
            // 已有条目就地更新（点赞、评论可能变了），新条目插到头部；
            // 已经翻到第 3 页的条目一条都不丢。
            const fresh = new Map(list.map((m) => [m.moment_id, m]));
            const merged = prev.map((m) => fresh.get(m.moment_id) ?? m);
            const known = new Set(merged.map((m) => m.moment_id));
            return list.filter((m) => !known.has(m.moment_id)).concat(merged);
          }
          if (reset) return list;
          const seen = new Set(prev.map((m) => m.moment_id));
          const merged = prev.slice();
          for (const m of list) if (!seen.has(m.moment_id)) merged.push(m);
          return merged;
        });
        // 静默刷新不碰 cursor / has_more：重置它们等于把用户翻的页丢掉。
        if (!silent) {
          setCursor(data.next_cursor ?? 0);
          setHasMore(!!data.has_more);
        }
        restoreScroll(snap);
      } catch (err) {
        if (!silent) setError(err instanceof Error ? err.message : String(err));
      } finally {
        if (!silent) setLoading(false);
      }
    },
    [authorId, cursor],
  );

  useEffect(() => {
    void load(true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [authorId]);

  // v0.38.0：后端（本机或对端节点）往朋友圈写了东西 → 不刷新重拉。
  //
  // 🔴 依赖数组里只放版本号，不放 load：load 的依赖含 cursor，
  // 翻页时它会换身份，effect 跟着重跑就会「刚加载更多就整页重置」。
  // 所以走 ref 拿最新的 load，effect 只认版本号。
  //
  // v0.38.1：必须是**静默**刷新。旧实现 load(true) 会置 loading、回第一页，
  // 单机部署下自己发一条动态就把列表重置了。同理，版本号首帧只记录不拉取，
  // 否则「本次会话变过一次之后」每次进页面都白跑一趟（本页只在本页挂载，
  // 不在朋友圈时不会有请求 —— 页面栈只渲染栈顶）。
  const loadRef = useRef(load);
  loadRef.current = load;
  const momentsVersion = rt.contentVersion.moments;
  const seenVersion = useRef(momentsVersion);
  useEffect(() => {
    if (momentsVersion === seenVersion.current) return;
    seenVersion.current = momentsVersion;
    void loadRef.current(true, true);
  }, [momentsVersion]);

  // 进页面即清掉「发现」上的朋友圈红点。
  useEffect(() => {
    rt.clearMomentBadge();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // 取自己的封面。封面属于「我」的主页，看别人的朋友圈时不请求。
  useEffect(() => {
    if (!isMine) return;
    let alive = true;
    api<MomentCover>('/me/moments-cover')
      .then((res) => {
        if (!alive || !res.cover_object) return undefined;
        return apiBlob(`/covers/${res.cover_object}`).then((blob) => {
          if (!alive) return;
          const url = URL.createObjectURL(blob);
          if (coverUrlRef.current) URL.revokeObjectURL(coverUrlRef.current);
          coverUrlRef.current = url;
          setCoverUrl(url);
        });
      })
      .catch(() => {
        // 封面是装饰：拉不到就用默认渐变底，不弹错。
      });
    return () => {
      alive = false;
    };
  }, [isMine]);

  useEffect(
    () => () => {
      if (coverUrlRef.current) URL.revokeObjectURL(coverUrlRef.current);
    },
    [],
  );

  // 离开时释放未发布的本地预览 URL，避免泄漏。
  const pickedRef = useRef<PickedImage[]>([]);
  pickedRef.current = picked;
  useEffect(
    () => () => {
      for (const p of pickedRef.current) URL.revokeObjectURL(p.localUrl);
    },
    [],
  );

  async function onPickCover(file: File | undefined) {
    if (!file) return;
    setCoverBusy(true);
    setError('');
    const prevUrl = coverUrlRef.current;
    let localUrl: string | null = null;
    try {
      const compressed = await compressImage(file, COVER_IMAGE_OPTIONS);
      localUrl = URL.createObjectURL(compressed.blob);
      coverUrlRef.current = localUrl;
      setCoverUrl(localUrl); // 先本地显示，不等上传
      await uploadMomentCover(compressed.blob);
      // 上传成功后本地预览就可以撤了：服务端那份才是下次进来看到的东西。
      if (prevUrl) URL.revokeObjectURL(prevUrl);
    } catch (err) {
      // 上传失败必须把预览退回去，否则用户以为换好了、刷新一下又变回旧图。
      if (localUrl) URL.revokeObjectURL(localUrl);
      coverUrlRef.current = prevUrl;
      setCoverUrl(prevUrl);
      setError(err instanceof Error ? err.message : '封面更换失败，请重试');
    } finally {
      setCoverBusy(false);
      if (coverInputRef.current) coverInputRef.current.value = '';
    }
  }

  async function resetCover() {
    setCoverBusy(true);
    try {
      await api<MomentCover>('/me/moments-cover', { method: 'DELETE' });
      if (coverUrlRef.current) URL.revokeObjectURL(coverUrlRef.current);
      coverUrlRef.current = null;
      setCoverUrl(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setCoverBusy(false);
    }
  }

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
      } catch (err) {
        // 用真实原因，不要一律甩「可能是 HEIC」：超体积的 GIF、损坏的文件、
        // canvas 不可用都会走到这里，文案必须让用户知道下一步做什么。
        setError(err instanceof Error ? err.message : '有图片无法处理，请换一张');
        continue;
      }
      const item: PickedImage = { key, localUrl, jpeg, blobId: '', state: 'uploading', percent: 0 };
      setPicked((prev) => [...prev, item]);
      void uploadOne(item);
    }
    if (fileRef.current) fileRef.current.value = '';
  }

  /**
   * 上传单张。失败必须把原因留在条目上并在发表时拦下来 ——
   * 旧实现 `catch {}` 只把 state 改成 failed，发表时又只挑 done 的 blob_id，
   * 结果是「九张图传上去五张，发出去的是五张，用户完全不知道丢了四张」。
   */
  async function uploadOne(item: PickedImage) {
    try {
      const res = await uploadMomentImage(item.jpeg, (p) => {
        const percent = p.total > 0 ? Math.round((p.loaded / p.total) * 100) : 0;
        setPicked((prev) => prev.map((x) => (x.key === item.key ? { ...x, percent } : x)));
      });
      if (!res.blob_id) throw new Error('图片上传失败，请重试');
      setPicked((prev) =>
        prev.map((x) =>
          x.key === item.key
            ? { ...x, blobId: res.blob_id as string, state: 'done', error: '', errorCode: '' }
            : x,
        ),
      );
    } catch (err) {
      const code = err instanceof Error ? (err as { code?: string }).code : undefined;
      const message = err instanceof Error && err.message ? err.message : '图片上传失败，请重试';
      setPicked((prev) =>
        prev.map((x) =>
          x.key === item.key ? { ...x, state: 'failed', error: message, errorCode: code || '' } : x,
        ),
      );
    }
  }

  function removePicked(key: string) {
    setPicked((prev) => {
      const hit = prev.find((x) => x.key === key);
      if (hit) URL.revokeObjectURL(hit.localUrl);
      return prev.filter((x) => x.key !== key);
    });
  }

  function closeComposer() {
    for (const p of picked) URL.revokeObjectURL(p.localUrl);
    setPicked([]);
    setText('');
    setVisibility('friends');
    setComposerOpen(false);
    setSheet('');
  }

  async function publish() {
    const body = text.trim();
    const blobIds = picked.filter((p) => p.state === 'done' && p.blobId).map((p) => p.blobId);
    // 先拦「还有在上传的」，再拦「已经失败的」：两者的用户动作不同。
    if (picked.some((p) => p.state === 'uploading')) {
      setError('图片还在上传，稍等一下');
      return;
    }
    // 失败项绝不能默默丢掉：旧实现只把 done 的算进 blob_ids，用户以为发了九张、
    // 实际只发出成功的几张，且没有任何提示。现在必须让用户先处理（重试或移除）。
    const failedCount = picked.filter((p) => p.state === 'failed').length;
    if (failedCount > 0) {
      setError(`有 ${failedCount} 张图片上传失败，请点缩略图重试，或点右上角 × 移除后再发表`);
      return;
    }
    if (!body && blobIds.length === 0) {
      setError('写点什么或选一张图片吧');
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
      closeComposer();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setPublishing(false);
    }
  }

  async function toggleLike(m: MomentView) {
    setPop(null);
    // 锁用 ref 判重（v0.38.5）：state 版在连点时锁不住（见 likeLock 的注释）。
    if (likeLock.current) return;
    likeLock.current = true;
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
      likeLock.current = false;
    }
  }

  function openComment(m: MomentView) {
    setPop(null);
    const next = commentFor === m.moment_id ? '' : m.moment_id;
    setCommentFor(next);
    setCommentDraft('');
    if (!next) return;
    // 底部输入条会盖住页面下沿，把正在评论的那条挪到中间来。
    setTimeout(() => {
      const el = document.querySelector('.mm-item[data-mid="' + m.moment_id + '"]');
      if (el && el.scrollIntoView) el.scrollIntoView({ block: 'center' });
    }, 60);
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

  function openAuthor(u: PublicUser | null) {
    if (!u || u.id === myId) return;
    nav.push('moments', { author_id: String(u.id), name: shortName(u) });
  }

  function openProfile(u: PublicUser | null) {
    if (!u || u.id === myId) return;
    nav.push('user_profile', { account_id: String(u.id), user: JSON.stringify(u) });
  }

  // 浮层锚定：以「…」按钮的屏幕坐标换算成页面内坐标。
  // 下面放不下一整条浮层（约 70px）就翻到按钮上方，避免顶到屏幕底看不见。
  function togglePop(m: MomentView, rect: DOMRect) {
    if (pop && pop.id === m.moment_id) {
      setPop(null);
      return;
    }
    const root = pageRef.current;
    if (!root) return;
    const rr = root.getBoundingClientRect();
    const flip = rr.height - (rect.bottom - rr.top) < 74;
    setPop({
      id: m.moment_id,
      right: Math.max(0, rr.right - rect.right),
      top: flip ? null : rect.bottom - rr.top + 7,
      bottom: flip ? rr.bottom - rect.top + 7 : null,
    });
  }

  const popMoment = pop ? moments.find((m) => m.moment_id === pop.id) : undefined;
  const commentTarget = commentFor ? moments.find((m) => m.moment_id === commentFor) : undefined;

  return (
    <div className="sub-page mm-page" ref={pageRef} onClick={() => setPop(null)}>
      {/* 停在页面上时好友又发了动态：红点在「发现」页看不见，这里给一个可点的提示 */}
      {rt.momentBadge > 0 && (
        <button
          type="button"
          className="mm-new"
          onClick={(e) => {
            e.stopPropagation();
            rt.clearMomentBadge();
            void load(true);
          }}
        >
          有新动态
        </button>
      )}

      <div
        className={`mm-scroll ${commentFor ? 'has-bar' : ''}`.trim()}
        ref={scrollRef}
        onScroll={() => {
          // 滚动时浮层坐标会失效，直接关掉 —— 比让它漂在半空好。
          if (pop) setPop(null);
        }}
      >
        {isMine ? (
          <div
            className={`mm-cover ${coverUrl ? 'has-img' : ''}`.trim()}
            style={coverUrl ? { backgroundImage: `url(${coverUrl})` } : undefined}
            onClick={() => {
              if (!coverBusy) setSheet('cover');
            }}
          >
            <div className="mm-cover-shade" />
            <button
              type="button"
              className="mm-back"
              aria-label="返回"
              onClick={(e) => {
                e.stopPropagation();
                nav.pop();
              }}
            >
              <BackIcon />
            </button>
            <button
              type="button"
              className="mm-cam"
              aria-label="发表朋友圈"
              onClick={(e) => {
                e.stopPropagation();
                setComposerOpen(true);
              }}
            >
              <CameraIcon />
            </button>
            {/* 昵称/头像这一块不参与「点封面换封面」，否则想点头像会误触 */}
            <div className="mm-cover-user" onClick={(e) => e.stopPropagation()}>
              <span className="mm-cover-name">{myName}</span>
              <span className="mm-cover-ava">
                <Avatar objectKey={account ? account.avatar_object : null} name={myName} size={70} />
              </span>
            </div>
            {coverBusy && <div className="mm-cover-busy">封面上传中…</div>}
            <input
              ref={coverInputRef}
              type="file"
              accept="image/*"
              className="sr-only"
              onChange={(e) => void onPickCover(e.target.files?.[0])}
            />
          </div>
        ) : (
          <header className="mm-fbar">
            <button type="button" className="mm-back mm-back--dark" aria-label="返回" onClick={nav.pop}>
              <BackIcon />
            </button>
            <span className="mm-fbar-title">{pageTitle}</span>
          </header>
        )}

        {error && (
          <div className="banner mm-banner" data-kind="error">
            {error}
          </div>
        )}

        {loading && <div className="mm-empty">加载中…</div>}

        {!loading && moments.length === 0 && (
          <div className="mm-empty">
            <div className="mm-empty-big">{isMine ? '还没有发过朋友圈' : '暂时看不到内容'}</div>
            <div className="mm-empty-sub">
              {isMine ? '点右上角相机，发第一条' : '对方只展示了部分内容，或者还没有发过'}
            </div>
          </div>
        )}

        {moments.length > 0 && (
          <ul className="mm-list">
            {moments.map((m) => (
              <MomentItem
                key={m.moment_id}
                moment={m}
                myId={myId}
                popOpen={pop !== null && pop.id === m.moment_id}
                expanded={expanded.indexOf(m.moment_id) >= 0}
                onTogglePop={(rect) => togglePop(m, rect)}
                onExpand={() => setExpanded((prev) => [...prev, m.moment_id])}
                onOpenImage={(blobId) => nav.push('image_viewer', { blob_id: blobId })}
                onOpenAuthor={openAuthor}
                onOpenProfile={openProfile}
                onDeleteComment={(x, c) => setPendingDelete({ type: 'comment', momentId: x.moment_id, commentId: c.comment_id })}
              />
            ))}
          </ul>
        )}

        {hasMore && !loading && (
          <div className="mm-more">
            <button type="button" className="mini" onClick={() => void load(false)}>
              加载更早的动态
            </button>
          </div>
        )}
        <div className="mm-tail" />
      </div>

      {/* 「…」浮层：挂在页面根节点上，位置由点击时的坐标算出，列表滚动即关闭 */}
      {pop && popMoment && (
        <div
          className={`mm-pop mm-pop--float ${pop.bottom !== null ? 'is-above' : 'is-below'}`}
          style={{ right: pop.right, top: pop.top === null ? undefined : pop.top, bottom: pop.bottom === null ? undefined : pop.bottom }}
          role="menu"
          onClick={(e) => e.stopPropagation()}
        >
          <button
            type="button"
            className={`mm-pop-btn ${popMoment.liked_by_me ? 'is-on' : ''}`}
            onClick={() => void toggleLike(popMoment)}
          >
            <HeartIcon filled={popMoment.liked_by_me} />
            <span>{popMoment.liked_by_me ? '取消' : '赞'}</span>
          </button>
          <button type="button" className="mm-pop-btn" onClick={() => openComment(popMoment)}>
            <CommentIcon />
            <span>评论</span>
          </button>
          {popMoment.mine && (
            <button
              type="button"
              className="mm-pop-btn mm-pop-btn--danger"
              onClick={() => {
                setPop(null);
                setPendingDelete({ type: 'moment', momentId: popMoment.moment_id });
              }}
            >
              <span>删除</span>
            </button>
          )}
        </div>
      )}

      {commentTarget && (
        <div className="mm-comment-bar">
          <input
            className="mm-comment-input"
            placeholder="评论"
            value={commentDraft}
            maxLength={500}
            autoFocus
            onChange={(e) => setCommentDraft(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter') void submitComment(commentTarget);
            }}
          />
          <button
            type="button"
            className="mm-comment-send"
            disabled={commentBusy || !commentDraft.trim()}
            onClick={() => void submitComment(commentTarget)}
          >
            发送
          </button>
        </div>
      )}

      {/* 发表页：独立整屏，左上取消、右上发表 */}
      {composerOpen && (
        <div className="mm-composer" onClick={(e) => e.stopPropagation()}>
          <header className="mm-composer-nav">
            <button type="button" className="mm-composer-cancel" onClick={closeComposer}>
              取消
            </button>
            <button
              type="button"
              className="mm-composer-submit"
              disabled={publishing}
              onClick={() => void publish()}
            >
              {publishing ? '发表中…' : '发表'}
            </button>
          </header>
          {/* 错误条必须同时出现在发表页里：.mm-composer 是 z-index 40 的整屏浮层，
              页面里那条 .mm-banner 会被压在它下面 —— 「有 3 张图片上传失败」这种
              提示如果只画在浮层后面，等于没提示。 */}
          {error && (
            <div className="banner mm-banner" data-kind="error" style={{ flex: '0 0 auto' }}>
              {error}
            </div>
          )}
          <div className="mm-composer-body">
            <textarea
              className="mm-composer-text"
              placeholder="这一刻的想法…"
              value={text}
              maxLength={2000}
              onChange={(e) => setText(e.target.value)}
            />
            <div className="mm-picked">
              {picked.map((p) => (
                <div className="mm-picked-item" key={p.key} title={p.error || undefined}>
                  <img src={p.localUrl} alt="" />
                  {p.state === 'uploading' && (
                    <div className="mm-picked-mask">{p.percent > 0 ? `${p.percent}%` : '…'}</div>
                  )}
                  {p.state === 'failed' && (
                    <button
                      type="button"
                      className="mm-picked-mask mm-picked-retry"
                      title={p.error || '上传失败，点击重试'}
                      style={{
                        display: 'flex',
                        flexDirection: 'column',
                        alignItems: 'center',
                        justifyContent: 'center',
                        gap: 2,
                        padding: 2,
                        textAlign: 'center',
                        lineHeight: 1.25,
                      }}
                      onClick={() => {
                        // 重试前先清掉上一次的原因，否则遮罩会一直挂着旧错误文案。
                        setPicked((prev) =>
                          prev.map((x) =>
                            x.key === p.key
                              ? { ...x, state: 'uploading', percent: 0, error: '', errorCode: '' }
                              : x,
                          ),
                        );
                        void uploadOne(p);
                      }}
                    >
                      <span style={{ fontSize: 13 }}>重试</span>
                      <span style={{ fontSize: 10, opacity: 0.9 }}>{failureLabel(p)}</span>
                    </button>
                  )}
                  <button
                    type="button"
                    className="mm-picked-del"
                    onClick={() => removePicked(p.key)}
                    aria-label="移除这张图片"
                  >
                    ×
                  </button>
                </div>
              ))}
              {picked.length < MAX_IMAGES && (
                <button type="button" className="mm-picked-add" onClick={() => fileRef.current?.click()}>
                  <span className="mm-picked-plus">+</span>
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

            <button type="button" className="mm-row" onClick={() => setSheet('visibility')}>
              <span className="mm-row-label">谁可以看</span>
              <span className="mm-row-value">{visibility === 'private' ? '私密' : '公开'}</span>
              <span className="mm-chev">›</span>
            </button>
          </div>
        </div>
      )}

      {/* 底部动作面板 */}
      {sheet !== '' && (
        <div className="mm-sheet-mask" onClick={() => setSheet('')}>
          <div className="mm-sheet" onClick={(e) => e.stopPropagation()}>
            {sheet === 'cover' && (
              <>
                <button
                  type="button"
                  className="mm-sheet-btn"
                  onClick={() => {
                    setSheet('');
                    coverInputRef.current?.click();
                  }}
                >
                  更换封面
                </button>
                {coverUrl && (
                  <button
                    type="button"
                    className="mm-sheet-btn"
                    onClick={() => {
                      setSheet('');
                      void resetCover();
                    }}
                  >
                    恢复默认封面
                  </button>
                )}
              </>
            )}
            {sheet === 'visibility' &&
              [
                { key: 'friends' as const, label: '公开', desc: '好友可见' },
                { key: 'private' as const, label: '私密', desc: '仅自己可见' },
              ].map((opt) => (
                <button
                  key={opt.key}
                  type="button"
                  className={`mm-sheet-btn ${visibility === opt.key ? 'is-on' : ''}`}
                  onClick={() => {
                    setVisibility(opt.key);
                    setSheet('');
                  }}
                >
                  {opt.label}
                  <span className="mm-sheet-desc">{opt.desc}</span>
                </button>
              ))}
            <button type="button" className="mm-sheet-btn mm-sheet-cancel" onClick={() => setSheet('')}>
              取消
            </button>
          </div>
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
    </div>
  );
}
