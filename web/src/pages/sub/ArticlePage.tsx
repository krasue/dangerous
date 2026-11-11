// 公众号文章详情（v0.33.0 / P5-3）：微信图文消息的阅读版面。
// v0.38.0 加评论与点赞 —— 用户的原话是「连朋友圈评论，公众号评论点赞等都要同步。
// 所有都要感觉像一个服务器」。
//
// 与微信一致的地方，也是「像不像」的关键：
//   · 大标题在顶上（22px / 1.4 行高），下面一行灰色小字「作者 昵称 · 日期 · 阅读」；
//   · 正文 17px / 1.75 行高，段间距比行距大一档 —— 微信的可读性主要靠这两条；
//   · 图片满宽、方角、无边框，居中；
//   · 正文之后是互动区（点赞 / 评论），再下面是来源。
//
// 🔴 「不刷新就能看到别人评论」是这个页面在本版的核心验收点：
// WS 收到 articles_changed 时（本机发的、对端节点同步过来的都会发），
// contentVersion.articles 会 +1，这里据此重拉正文与评论（评论是**合并**，
// 不是替换：已展开的「更早」不该被收回去）。
//
// v0.38.1：
//   · 评论分页：后端只给最新一页 + comment_count，更早的按 before=最早一条的
//     created_at 往前翻，插在列表**前面**；
//   · 点赞加 in-flight 锁（连点只发一次请求），成功只改本地 liked/like_count，
//     失败回滚并给一行可见提示 —— 不再靠重拉整篇来纠错。
import { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../../api';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Markdown } from '../../markdown';
import { useRealtime } from '../../realtime';
import type { ArticleCommentView, ArticleView } from '../../types';
import SubPage, { useSubNav } from '../SubPage';

function fullDate(iso: string): string {
  const t = new Date(iso).getTime();
  if (!t) return '';
  const d = new Date(t);
  const pad = (n: number) => (n < 10 ? `0${n}` : String(n));
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/**
 * 评论输入上限 300 字，按**字符**（rune）算 —— emoji 算 1 个字，与后端一致。
 *
 * 不能用 textarea 的 maxLength：它数的是 UTF-16 码元，一个 emoji 占 2，
 * 用户打字时会莫名少一半额度，而且和后端 rune 校验对不上。
 */
const COMMENT_MAX_CHARS = 300;
/** 输入框最多长到 4 行，再多就在框内滚动，别把正文/评论列表挤没了。 */
const COMMENT_MAX_ROWS = 4;

/** 按字符（而非码元）计数：`[...s]` 逐个 code point 迭代。 */
function charCount(s: string): number {
  return [...s].length;
}

/** 相对时间：评论列表里精确到分钟没有意义，微信也只显示「3 分钟前」。 */
function shortTime(iso: string): string {
  const t = new Date(iso).getTime();
  if (!t) return '';
  const diff = Date.now() - t;
  if (diff < 60_000) return '刚刚';
  if (diff < 3600_000) return `${Math.floor(diff / 60_000)} 分钟前`;
  if (diff < 86400_000) return `${Math.floor(diff / 3600_000)} 小时前`;
  if (diff < 7 * 86400_000) return `${Math.floor(diff / 86400_000)} 天前`;
  return fullDate(iso).slice(0, 10);
}

/** 点赞图标。🔴 颜色必须走 style：SVG 呈现属性不吃 CSS 变量（v0.17.0 的教训）。 */
function ThumbIcon({ on }: { on: boolean }) {
  return (
    <svg viewBox="0 0 24 24" aria-hidden="true">
      <path
        d="M7 10.5V20H4.6A1.6 1.6 0 0 1 3 18.4v-6.3c0-.9.7-1.6 1.6-1.6H7Zm0 0 4.3-7.3c.3-.5.8-.8 1.4-.8 1.3 0 2.3 1 2.3 2.3V9h3.4c1.4 0 2.4 1.3 2.1 2.6l-1.5 6.6c-.2 1-1.1 1.8-2.1 1.8H7"
        style={{
          fill: on ? 'var(--red)' : 'var(--text-3)',
          stroke: on ? 'var(--red)' : 'var(--text-3)',
          strokeWidth: 1.4,
          strokeLinejoin: 'round',
        }}
      />
    </svg>
  );
}

export default function ArticlePage() {
  const nav = useSubNav();
  const rt = useRealtime();
  const id = nav.current?.params?.article_id || '';
  const [a, setA] = useState<ArticleView | null>(null);
  const [error, setError] = useState('');
  const [menu, setMenu] = useState(false);
  const [confirm, setConfirm] = useState<'' | 'delete' | 'takedown' | 'restore' | 'delComment'>('');
  const [busy, setBusy] = useState(false);

  const [comments, setComments] = useState<ArticleCommentView[]>([]);
  /**
   * 评论总数（后端 comment_count）。列表里只装了「最新的一页」，
   * 两者之差就是「更早的 N 条」——不能拿 comments.length 当总数。
   */
  const [commentTotal, setCommentTotal] = useState(0);
  const [earlierBusy, setEarlierBusy] = useState(false);
  const [commentsError, setCommentsError] = useState('');
  const [draft, setDraft] = useState('');
  const [sending, setSending] = useState(false);
  const [pendingComment, setPendingComment] = useState<string>('');
  /**
   * 点赞请求在飞时的锁。用 ref 而不是 state 判重：连点时点击事件可能
   * 在同一批渲染里到达，state 还是旧的 false，锁不住。
   */
  const likeLock = useRef(false);
  const [likeBusy, setLikeBusy] = useState(false);
  const [likeError, setLikeError] = useState('');
  const likeErrTimer = useRef<number | null>(null);
  const inputRef = useRef<HTMLTextAreaElement | null>(null);

  const load = useCallback(async () => {
    setError('');
    try {
      const data = await api<{ article: ArticleView }>(`/articles/${encodeURIComponent(id)}`);
      setA(data.article);
      setCommentTotal(data.article.comment_count ?? 0);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [id]);

  /**
   * 拉评论。`mode` 只影响合并方式：
   *   · replace —— 首屏 / 重试，直接用服务端这一页；
   *   · merge   —— 收到内容变更帧时就地补新评论：已有的按服务端刷新（昵称、
   *     删除权限可能变了），新的追加在尾部。这样已展开的「更早」不会被收回，
   *     也不会因为重拉而把阅读位置顶掉。
   */
  const loadComments = useCallback(
    async (mode: 'replace' | 'merge') => {
      setCommentsError('');
      try {
        const data = await api<{ comments: ArticleCommentView[]; comment_count?: number }>(
          `/articles/${encodeURIComponent(id)}/comments`,
        );
        const list = data.comments ?? [];
        if (typeof data.comment_count === 'number') setCommentTotal(data.comment_count);
        setComments((prev) => {
          if (mode === 'replace') return list;
          const fresh = new Map(list.map((c) => [c.comment_id, c]));
          const merged = prev.map((c) => fresh.get(c.comment_id) ?? c);
          const known = new Set(merged.map((c) => c.comment_id));
          return merged.concat(list.filter((c) => !known.has(c.comment_id)));
        });
      } catch (err) {
        // 评论区拉不到不该让整篇文章变成错误页：正文才是主体。
        setCommentsError(err instanceof Error ? err.message : String(err));
      }
    },
    [id],
  );

  useEffect(() => {
    void load();
    void loadComments('replace');
  }, [load, loadComments]);

  // 点赞失败的提示条 3 秒后自己消失，不用用户去关。
  useEffect(
    () => () => {
      if (likeErrTimer.current !== null) window.clearTimeout(likeErrTimer.current);
    },
    [],
  );

  // v0.38.0：后端内容一变就重拉（不刷新）。
  //
  // 🔴 只认版本号，不把 load 放进依赖：load 的依赖含 id，
  // 但更关键的是 —— 这个 effect 的语义是「别人动了内容」，
  // 而不是「我的加载函数换了身份」。混在一起会在切换文章时重复拉两遍。
  const reloadRef = useRef<() => void>(() => {});
  reloadRef.current = () => {
    void load();
    void loadComments('merge');
  };
  const articlesVersion = rt.contentVersion.articles;
  /**
   * 已经消费到的版本号。
   *
   * 旧写法是「版本号 !== 0 就拉」，于是**本次会话里只要发生过任意一次变更**，
   * 之后再进任何文章首屏都会立刻多拉一次（首屏 effect 已经拉过一遍）。
   * 首帧只记录、不拉取；之后版本号真的变了才拉。
   */
  const seenVersion = useRef(articlesVersion);
  useEffect(() => {
    if (articlesVersion === seenVersion.current) return;
    seenVersion.current = articlesVersion;
    reloadRef.current();
  }, [articlesVersion]);

  /**
   * 输入框高度跟着内容走：先置 auto 再读 scrollHeight（否则缩小删字时不会回缩），
   * 超过 4 行就封顶并改在框内滚动。行高/内边距从计算样式里取，
   * 不写死像素 —— 否则改一次 CSS 这里就错位。
   */
  useEffect(() => {
    const el = inputRef.current;
    if (!el) return;
    el.style.height = 'auto';
    const cs = window.getComputedStyle(el);
    const line = parseFloat(cs.lineHeight) || 23;
    const pad = (parseFloat(cs.paddingTop) || 0) + (parseFloat(cs.paddingBottom) || 0);
    const border = (parseFloat(cs.borderTopWidth) || 0) + (parseFloat(cs.borderBottomWidth) || 0);
    const max = Math.ceil(line * COMMENT_MAX_ROWS + pad + border);
    const natural = el.scrollHeight + border; // border-box 下 scrollHeight 不含边框
    el.style.height = `${Math.min(natural, max)}px`;
    el.style.overflowY = natural > max ? 'auto' : 'hidden';
  }, [draft]);

  async function toggleLike() {
    if (!a || !a.can_comment || likeLock.current) return;
    likeLock.current = true;
    setLikeBusy(true);
    setLikeError('');
    const before = { liked: a.liked, count: a.like_count };
    const want = !before.liked;
    // 先本地翻转：等网络回来才变，用户会以为「点了没反应」。
    // 连点已被 likeLock 挡住，这里不会和服务端拧成相反状态。
    setA((prev) =>
      prev ? { ...prev, liked: want, like_count: Math.max(0, prev.like_count + (want ? 1 : -1)) } : prev,
    );
    try {
      const res = await api<{ liked: boolean }>(`/articles/${encodeURIComponent(a.article_id)}/like`, {
        method: 'POST',
      });
      // 成功后只校正本地的 liked / like_count：不重拉整篇文章 ——
      // 重拉会把阅读位置顶回去，也会和「连点」互相覆盖。
      // 计数按方向补一次，避免出现「已赞但数字没动」。
      setA((prev) => {
        if (!prev || prev.liked === res.liked) return prev;
        return {
          ...prev,
          liked: res.liked,
          like_count: Math.max(0, prev.like_count + (res.liked ? 1 : -1)),
        };
      });
    } catch (err) {
      // 失败退回点击前的快照，并且给一句看得见的反馈 —— 静默回滚等于让用户
      // 以为自己点到了（或没点到），比直接报错更糟。
      setA((prev) => (prev ? { ...prev, liked: before.liked, like_count: before.count } : prev));
      const why = err instanceof Error && err.message ? err.message : '请重试';
      setLikeError(`点赞失败：${why}`);
      if (likeErrTimer.current !== null) window.clearTimeout(likeErrTimer.current);
      likeErrTimer.current = window.setTimeout(() => setLikeError(''), 3000);
    } finally {
      likeLock.current = false;
      setLikeBusy(false);
    }
  }

  /** 「查看更早的 N 条」：把更早的一页插到列表**前面**，不替换现有列表。 */
  async function loadEarlier() {
    if (!a || earlierBusy || comments.length === 0) return;
    const oldest = comments[0];
    setEarlierBusy(true);
    setCommentsError('');
    try {
      // 游标带 comment_id：后端 ORDER BY 是 (created_at, comment_id)，
      // 联邦批量写入的评论共享同一个时间戳，只传时间会把同一时刻的那一组
      // 切在页边界上、永久漏掉半组。两个都传才是严格续读。
      const data = await api<{ comments: ArticleCommentView[]; comment_count?: number }>(
        `/articles/${encodeURIComponent(id)}/comments?before=${encodeURIComponent(oldest.created_at)}&before_id=${encodeURIComponent(oldest.comment_id)}`,
      );
      const page = data.comments ?? [];
      if (typeof data.comment_count === 'number') setCommentTotal(data.comment_count);
      if (page.length === 0) {
        // 后端已经没更早的了（可能被删）：把总数收回已加载条数，按钮自己消失。
        setCommentTotal(comments.length);
        return;
      }
      setComments((prev) => {
        const seen = new Set(prev.map((c) => c.comment_id));
        const older = page.filter((c) => !seen.has(c.comment_id));
        return older.concat(prev);
      });
    } catch (err) {
      setCommentsError(err instanceof Error ? err.message : String(err));
    } finally {
      setEarlierBusy(false);
    }
  }

  async function sendComment() {
    const text = draft.trim();
    if (!text || !a || sending) return;
    if (charCount(text) > COMMENT_MAX_CHARS) return; // 输入时已截断，兜个底
    setSending(true);
    setCommentsError('');
    try {
      const created = await api<ArticleCommentView>(
        `/articles/${encodeURIComponent(a.article_id)}/comments`,
        { method: 'POST', body: JSON.stringify({ text }) },
      );
      // 本地先插进去，不让用户等一轮往返看自己的评论。
      setComments((prev) =>
        prev.some((c) => c.comment_id === created.comment_id) ? prev : [...prev, created],
      );
      setCommentTotal((n) => n + 1);
      // 计数就地加一，不重拉正文（重拉会把刚滚到评论区的阅读位置顶回去）。
      setA((prev) => (prev ? { ...prev, comment_count: prev.comment_count + 1 } : prev));
      setDraft('');
    } catch (err) {
      setCommentsError(err instanceof Error ? err.message : String(err));
    } finally {
      setSending(false);
    }
  }

  async function deleteComment(commentId: string) {
    if (!a) return;
    setBusy(true);
    try {
      await api(
        `/articles/${encodeURIComponent(a.article_id)}/comments/${encodeURIComponent(commentId)}`,
        { method: 'DELETE' },
      );
      setComments((prev) => prev.filter((c) => c.comment_id !== commentId));
      setCommentTotal((n) => Math.max(0, n - 1));
      setA((prev) => (prev ? { ...prev, comment_count: Math.max(0, prev.comment_count - 1) } : prev));
    } catch (err) {
      setCommentsError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
      setConfirm('');
      setPendingComment('');
    }
  }

  async function doAction(kind: 'delete' | 'takedown' | 'restore') {
    if (!a) return;
    setBusy(true);
    setError('');
    try {
      if (kind === 'delete') {
        await api(`/articles/${encodeURIComponent(a.article_id)}`, { method: 'DELETE' });
        nav.pop();
        return;
      }
      await api(`/articles/${encodeURIComponent(a.article_id)}/takedown`, {
        method: 'POST',
        body: JSON.stringify({ action: kind === 'restore' ? 'restore' : 'takedown' }),
      });
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
      setConfirm('');
    }
  }

  if (!a && !error) {
    return (
      <SubPage title="" onBack={() => nav.pop()}>
        <div className="art-empty">正在加载…</div>
      </SubPage>
    );
  }

  if (!a) {
    return (
      <SubPage title="" onBack={() => nav.pop()}>
        <div className="form-error">{error}</div>
        <div className="art-empty">
          <button type="button" className="btn btn-ghost" onClick={() => void load()}>
            重试
          </button>
        </div>
      </SubPage>
    );
  }

  const canAct = a.can_edit || a.can_takedown;
  return (
    <SubPage
      title=""
      onBack={() => nav.pop()}
      right={
        canAct ? (
          <button type="button" className="sub-action" onClick={() => setMenu((v) => !v)} aria-label="更多">
            ⋯
          </button>
        ) : null
      }
    >
      {menu && (
        <div className="art-menu">
          {a.can_edit && (
            <button
              type="button"
              className="menu-row"
              onClick={() => {
                setMenu(false);
                nav.push('article_edit', { article_id: a.article_id });
              }}
            >
              <span className="label">编辑</span>
            </button>
          )}
          {a.can_takedown && a.status === 'published' && (
            <button type="button" className="menu-row" onClick={() => { setMenu(false); setConfirm('takedown'); }}>
              <span className="label">下架</span>
            </button>
          )}
          {a.can_takedown && a.status === 'taken_down' && (
            <button type="button" className="menu-row" onClick={() => { setMenu(false); setConfirm('restore'); }}>
              <span className="label">恢复上架</span>
            </button>
          )}
          {a.can_edit && (
            <button type="button" className="menu-row menu-row--danger" onClick={() => { setMenu(false); setConfirm('delete'); }}>
              <span className="label">删除</span>
            </button>
          )}
        </div>
      )}

      {a.status === 'taken_down' && (
        <div className="art-notice">这篇文章已被管理员下架，其他成员看不到。修改后可申请恢复。</div>
      )}
      {a.status === 'draft' && <div className="art-notice">这是草稿，只有你自己能看到。</div>}
      {error && <div className="form-error">{error}</div>}

      <article className="art-read">
        <h1 className="art-title">{a.title}</h1>
        <div className="art-byline">
          <span className="art-author">{a.author?.nickname || a.author?.username || '已注销用户'}</span>
          <span className="art-byline-sub">{fullDate(a.published_at || a.created_at)}</span>
          {a.status === 'published' && <span className="art-byline-sub">{a.view_count} 阅读</span>}
        </div>
        <Markdown source={a.body || ''} className="art-body" />

        {a.can_comment && (
          <div className="art-actions">
            <button
              type="button"
              className="art-action"
              data-on={a.liked ? 'true' : 'false'}
              disabled={likeBusy}
              aria-busy={likeBusy}
              onClick={() => void toggleLike()}
              aria-label={a.liked ? '取消点赞' : '点赞'}
            >
              <ThumbIcon on={a.liked} />
              <span>{a.like_count > 0 ? a.like_count : '赞'}</span>
            </button>
            <button
              type="button"
              className="art-action"
              onClick={() => {
                const el = document.getElementById('art-comment-input');
                if (el) {
                  el.scrollIntoView({ block: 'center' });
                  el.focus();
                }
              }}
            >
              <svg viewBox="0 0 24 24" aria-hidden="true">
                <path
                  d="M4 5.5h16v10H9.2L5 19v-3.5H4z"
                  style={{ fill: 'none', stroke: 'var(--text-3)', strokeWidth: 1.6, strokeLinejoin: 'round' }}
                />
              </svg>
              <span>{commentTotal > 0 ? commentTotal : '评论'}</span>
            </button>
            {likeError && (
              <span className="art-action-hint" role="status">
                {likeError}
              </span>
            )}
          </div>
        )}

        <div className="art-foot">
          {a.word_count > 0 && <span>{a.word_count} 字</span>}
          <span>危险 · 公众号</span>
        </div>
      </article>

      <section className="art-comments">
        <div className="art-comments-head">
          {commentTotal > 0 ? `${commentTotal} 条评论` : '还没有评论'}
        </div>
        {/* 后端只给最新的一页，更早的按需再取；取到头了这行自动消失。 */}
        {commentTotal > comments.length && (
          <button
            type="button"
            className="art-comments-earlier"
            disabled={earlierBusy}
            onClick={() => void loadEarlier()}
          >
            {earlierBusy ? '正在加载…' : `查看更早的 ${commentTotal - comments.length} 条评论`}
          </button>
        )}
        {commentsError && <div className="art-comments-empty">{commentsError}</div>}
        {!commentsError && comments.length === 0 && (
          <div className="art-comments-empty">说点什么吧</div>
        )}
        {comments.map((c) => (
          <div className="art-comment" key={c.comment_id}>
            <div className="art-comment-main">
              <div className="art-comment-name">
                {c.author?.nickname || c.author?.username || '已注销用户'}
              </div>
              <div className="art-comment-text">{c.text}</div>
              <div className="art-comment-meta">
                <span>{shortTime(c.created_at)}</span>
                {c.can_delete && (
                  <button
                    type="button"
                    className="art-comment-del"
                    onClick={() => {
                      setPendingComment(c.comment_id);
                      setConfirm('delComment');
                    }}
                  >
                    删除
                  </button>
                )}
              </div>
            </div>
          </div>
        ))}
        {a.can_comment && (
          <div className="art-comment-bar">
            <div className="art-comment-field">
              <textarea
                id="art-comment-input"
                ref={inputRef}
                className="art-comment-input"
                rows={1}
                placeholder="写评论…"
                value={draft}
                onChange={(e) => {
                  // 按字符截断，不用 maxLength（它数 UTF-16 码元，emoji 算 2）。
                  const v = e.target.value;
                  const chars = [...v];
                  setDraft(chars.length > COMMENT_MAX_CHARS ? chars.slice(0, COMMENT_MAX_CHARS).join('') : v);
                }}
                onKeyDown={(e) => {
                  // Enter 发送、Shift+Enter 换行。isComposing 必须在：中文输入法
                  // 用回车选词时不能把半截拼音当成一条评论发出去。
                  if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                    e.preventDefault();
                    void sendComment();
                  }
                }}
              />
              <span className="art-comment-count">
                {charCount(draft)}/{COMMENT_MAX_CHARS}
              </span>
            </div>
            <button
              type="button"
              className="art-comment-send"
              disabled={sending || draft.trim() === ''}
              onClick={() => void sendComment()}
            >
              {sending ? '…' : '发送'}
            </button>
          </div>
        )}
      </section>

      {confirm === 'delete' && (
        <ConfirmDialog
          open
          title="删除文章"
          message="删除后这篇文章对其他成员立刻不可见，且无法恢复。确定删除吗？"
          confirmText={busy ? '删除中…' : '删除'}
          danger
          onCancel={() => setConfirm('')}
          onConfirm={() => void doAction('delete')}
        />
      )}
      {confirm === 'takedown' && (
        <ConfirmDialog
          open
          title="下架文章"
          message="下架后所有成员都看不到这篇文章（作者仍能看到，并显示「已下架」）。确定下架吗？"
          confirmText={busy ? '处理中…' : '下架'}
          onCancel={() => setConfirm('')}
          onConfirm={() => void doAction('takedown')}
        />
      )}
      {confirm === 'restore' && (
        <ConfirmDialog
          open
          title="恢复上架"
          message="恢复后这篇文章重新对所有成员可见。确定恢复吗？"
          confirmText={busy ? '处理中…' : '恢复'}
          onCancel={() => setConfirm('')}
          onConfirm={() => void doAction('restore')}
        />
      )}
      {confirm === 'delComment' && (
        <ConfirmDialog
          open
          title="删除评论"
          message="删除后这条评论对所有节点都不再显示，且无法恢复。确定删除吗？"
          confirmText={busy ? '删除中…' : '删除'}
          danger
          onCancel={() => { setConfirm(''); setPendingComment(''); }}
          onConfirm={() => void deleteComment(pendingComment)}
        />
      )}
    </SubPage>
  );
}
