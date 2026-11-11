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
// contentVersion.articles 会 +1，这里据此重拉正文与评论。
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
  const [commentsError, setCommentsError] = useState('');
  const [draft, setDraft] = useState('');
  const [sending, setSending] = useState(false);
  const [pendingComment, setPendingComment] = useState<string>('');

  const load = useCallback(async () => {
    setError('');
    try {
      const data = await api<{ article: ArticleView }>(`/articles/${encodeURIComponent(id)}`);
      setA(data.article);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [id]);

  const loadComments = useCallback(async () => {
    setCommentsError('');
    try {
      const data = await api<{ comments: ArticleCommentView[] }>(
        `/articles/${encodeURIComponent(id)}/comments`,
      );
      setComments(data.comments ?? []);
    } catch (err) {
      // 评论区拉不到不该让整篇文章变成错误页：正文才是主体。
      setCommentsError(err instanceof Error ? err.message : String(err));
    }
  }, [id]);

  useEffect(() => {
    void load();
    void loadComments();
  }, [load, loadComments]);

  // v0.38.0：后端内容一变就重拉（不刷新）。
  //
  // 🔴 只认版本号，不把 load 放进依赖：load 的依赖含 id，
  // 但更关键的是 —— 这个 effect 的语义是「别人动了内容」，
  // 而不是「我的加载函数换了身份」。混在一起会在切换文章时重复拉两遍。
  const reloadRef = useRef<() => void>(() => {});
  reloadRef.current = () => {
    void load();
    void loadComments();
  };
  const articlesVersion = rt.contentVersion.articles;
  useEffect(() => {
    if (articlesVersion === 0) return; // 首屏由上面的 effect 负责
    reloadRef.current();
  }, [articlesVersion]);

  async function toggleLike() {
    if (!a || !a.can_comment) return;
    // 先本地翻转：等网络回来才变，用户会以为「点了没反应」。
    setA((prev) =>
      prev
        ? { ...prev, liked: !prev.liked, like_count: prev.like_count + (prev.liked ? -1 : 1) }
        : prev,
    );
    try {
      const res = await api<{ liked: boolean }>(`/articles/${encodeURIComponent(a.article_id)}/like`, {
        method: 'POST',
      });
      // 以服务端为准：连点两下时本地翻转可能与实际相反，这里把状态纠回来；
      // 计数直接重拉（点赞数要合并别人的赞，只能由后端算）。
      setA((prev) => (prev ? { ...prev, liked: res.liked } : prev));
      void load();
    } catch {
      void load(); // 失败就回到服务端真相，不做静默漂移
    }
  }

  async function sendComment() {
    const text = draft.trim();
    if (!text || !a || sending) return;
    setSending(true);
    setCommentsError('');
    try {
      const created = await api<ArticleCommentView>(
        `/articles/${encodeURIComponent(a.article_id)}/comments`,
        { method: 'POST', body: JSON.stringify({ text }) },
      );
      // 本地先插进去，不让用户等一轮往返看自己的评论。
      setComments((prev) => [...prev, created]);
      setDraft('');
      void load(); // 评论数变了，重拉一次拿准确计数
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
      void load();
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
              <span>{a.comment_count > 0 ? a.comment_count : '评论'}</span>
            </button>
          </div>
        )}

        <div className="art-foot">
          {a.word_count > 0 && <span>{a.word_count} 字</span>}
          <span>危险 · 公众号</span>
        </div>
      </article>

      <section className="art-comments">
        <div className="art-comments-head">
          {a.comment_count > 0 ? `${a.comment_count} 条评论` : '还没有评论'}
        </div>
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
          <div className="art-comment-bar" style={{ padding: '0 16px 16px' }}>
            <textarea
              id="art-comment-input"
              className="art-comment-input"
              rows={1}
              maxLength={300}
              placeholder="写评论…"
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
            />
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
