// 公众号（v0.33.0 / P5-3）：微信「订阅号消息」那种列表。
//
// 版面要点（对照微信）：
//   · 一行一条：左侧标题 + 摘要（灰），右侧 76px 方角封面，封面右对齐；
//   · 没有卡片阴影、没有圆角外框，靠 1px 分隔线分段；
//   · 「全部 / 我的」是两个文字页签，不是分段控件 —— 微信里也是这么切换的；
//   · 底部「加载更多」而不是自动无限滚动：文章数量少，自动加载会让
//     用户永远看不到页脚，也更容易在弱网下反复触发。
//
// 取图统一走 ImageMessage（带 Bearer），不把 token 写进 URL。
import { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../../api';
import { ImageMessage } from '../../components/ImageMessage';
import { useRealtime } from '../../realtime';
import { captureScroll, restoreScroll, scrollableParent } from '../../scrollAnchor';
import type { ArticleFeed, ArticleView } from '../../types';
import SubPage, { useSubNav } from '../SubPage';

function dateText(iso: string): string {
  const t = new Date(iso).getTime();
  if (!t) return '';
  const d = new Date(t);
  const now = new Date();
  const sameYear = d.getFullYear() === now.getFullYear();
  const md = `${d.getMonth() + 1}月${d.getDate()}日`;
  return sameYear ? md : `${d.getFullYear()}年${md}`;
}

function statusChip(a: ArticleView) {
  if (a.status === 'draft') return <span className="art-chip" data-tone="grey">草稿</span>;
  if (a.status === 'taken_down') return <span className="art-chip" data-tone="orange">已下架</span>;
  return null;
}

export default function ArticlesPage() {
  const nav = useSubNav();
  const [tab, setTab] = useState<'all' | 'mine'>('all');
  const [items, setItems] = useState<ArticleView[]>([]);
  const [next, setNext] = useState('');
  const [loading, setLoading] = useState(true);
  const [more, setMore] = useState(false);
  const [error, setError] = useState('');
  const listRef = useRef<HTMLDivElement | null>(null);

  /**
   * @param cursor 翻页游标（首屏传空）
   * @param append true = 「加载更多」，追加到尾部
   * @param silent 静默刷新：不置 loading、不清空列表、不重置 cursor，
   *               只把第一页的新数据合并进头部 —— 收到内容变更帧时走这条路。
   */
  const load = useCallback(
    async (cursor: string, append: boolean, silent = false) => {
      setError('');
      if (append) setMore(true);
      else if (!silent) setLoading(true);
      // 静默刷新不挪动阅读位置：新条目插在头部会把下面整体推下去，这里补回去。
      const snap = silent ? captureScroll(scrollableParent(listRef.current)) : null;
      try {
        const q = `/articles?limit=20${tab === 'mine' ? '&mine=1' : ''}${
          cursor ? `&before=${encodeURIComponent(cursor)}` : ''
        }`;
        const data = await api<ArticleFeed>(q);
        const page = data.articles ?? [];
        setItems((prev) => {
          if (append) return prev.concat(page);
          if (!silent) return page;
          // 已有条目就地更新（状态可能从「已发布」变成「已下架」），新条目插到头部。
          const fresh = new Map(page.map((x) => [x.article_id, x]));
          const merged = prev.map((x) => fresh.get(x.article_id) ?? x);
          const known = new Set(merged.map((x) => x.article_id));
          return page.filter((x) => !known.has(x.article_id)).concat(merged);
        });
        // cursor 只在真正的首屏 / 翻页时更新：静默刷新重置它会让「加载更多」跳页。
        if (!silent) setNext(data.next || '');
        restoreScroll(snap);
      } catch (err) {
        // 静默刷新失败不弹横幅、更不清空列表：用户正在读的东西不该因为
        // 一次后台刷新失败而消失，下一帧变更会再试。
        if (!silent) {
          setError(err instanceof Error ? err.message : String(err));
          if (!append) setItems([]);
        }
      } finally {
        if (!silent) {
          setLoading(false);
          setMore(false);
        }
      }
    },
    [tab],
  );

  useEffect(() => {
    void load('', false);
  }, [load]);

  // v0.38.0：别人（本机另一台设备 / 对端节点）发了新文章或改了状态 →
  // 列表就地刷新，不用退出重进。
  const rt = useRealtime();
  const loadRef = useRef(load);
  loadRef.current = load;
  const articlesVersion = rt.contentVersion.articles;
  /**
   * 已消费到的版本号：首帧只记录、不拉取。
   *
   * 旧写法「版本号 !== 0 就拉」会让本次会话里出现过任意一次变更之后的
   * 每一次进页都多拉一遍（首屏 effect 已经拉过了）。
   */
  const seenVersion = useRef(articlesVersion);
  useEffect(() => {
    if (articlesVersion === seenVersion.current) return;
    seenVersion.current = articlesVersion;
    // 静默：不置 loading（列表不闪回「正在加载」）、不丢已翻页的数据与 cursor。
    void loadRef.current('', false, true);
  }, [articlesVersion]);

  return (
    <SubPage
      title="公众号"
      onBack={() => nav.pop()}
      right={
        <button
          type="button"
          className="sub-action"
          onClick={() => nav.push('article_edit', {})}
          aria-label="写文章"
          title="写文章"
        >
          写文章
        </button>
      }
    >
      <div className="art-tabs" role="tablist">
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'all'}
          className={`art-tab ${tab === 'all' ? 'is-on' : ''}`}
          onClick={() => setTab('all')}
        >
          全部
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'mine'}
          className={`art-tab ${tab === 'mine' ? 'is-on' : ''}`}
          onClick={() => setTab('mine')}
        >
          我的
        </button>
      </div>

      {error && <div className="form-error">{error}</div>}

      {loading && <div className="art-empty">正在加载…</div>}

      {!loading && items.length === 0 && !error && (
        <div className="art-empty">
          {tab === 'mine' ? (
            <>
              <p>你还没有写过文章。</p>
              <button type="button" className="btn btn-primary" onClick={() => nav.push('article_edit', {})}>
                写第一篇
              </button>
            </>
          ) : (
            <p>还没有人发文章。第一篇留给你。</p>
          )}
        </div>
      )}

      <div className="art-list" ref={listRef}>
        {items.map((a) => (
          <div
            key={a.article_id}
            className="art-row"
            role="button"
            tabIndex={0}
            onClick={() => nav.push('article', { article_id: a.article_id })}
            onKeyDown={(e) => {
              if (e.key === 'Enter' || e.key === ' ') {
                e.preventDefault();
                nav.push('article', { article_id: a.article_id });
              }
            }}
          >
            <div className="art-row-main">
              <div className="art-row-title">
                {a.title} {statusChip(a)}
              </div>
              {a.summary && <div className="art-row-summary">{a.summary}</div>}
              <div className="art-row-meta">
                <span>{a.author?.nickname || a.author?.username || '已注销用户'}</span>
                <span className="art-dot">·</span>
                <span>{a.status === 'draft' ? '未发布' : dateText(a.published_at || a.created_at)}</span>
                {a.status === 'published' && (
                  <>
                    <span className="art-dot">·</span>
                    <span>{a.view_count} 阅读</span>
                  </>
                )}
              </div>
            </div>
            {a.cover_blob ? (
              <div className="art-row-thumb">
                <ImageMessage blobId={a.cover_blob} />
              </div>
            ) : a.images.length > 0 ? (
              <div className="art-row-thumb">
                <ImageMessage blobId={a.images[0]} />
              </div>
            ) : null}
          </div>
        ))}
      </div>

      {next && (
        <div className="art-more">
          <button type="button" className="btn btn-ghost" disabled={more} onClick={() => void load(next, true)}>
            {more ? '加载中…' : '加载更多'}
          </button>
        </div>
      )}
    </SubPage>
  );
}
