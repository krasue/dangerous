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

  const load = useCallback(
    async (cursor: string, append: boolean) => {
      setError('');
      if (append) setMore(true);
      else setLoading(true);
      try {
        const q = `/articles?limit=20${tab === 'mine' ? '&mine=1' : ''}${
          cursor ? `&before=${encodeURIComponent(cursor)}` : ''
        }`;
        const data = await api<ArticleFeed>(q);
        setItems((prev) => (append ? prev.concat(data.articles) : data.articles));
        setNext(data.next || '');
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
        if (!append) setItems([]);
      } finally {
        setLoading(false);
        setMore(false);
      }
    },
    [tab],
  );

  useEffect(() => {
    void load('', false);
  }, [load]);

  // v0.38.0：别人（本机另一台设备 / 对端节点）发了新文章或改了状态 →
  // 列表就地刷新，不用退出重进。只是重拉第一页，代价很小。
  const rt = useRealtime();
  const loadRef = useRef(load);
  loadRef.current = load;
  const articlesVersion = rt.contentVersion.articles;
  useEffect(() => {
    if (articlesVersion === 0) return; // 首屏由上面的 load effect 负责
    void loadRef.current('', false);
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

      <div className="art-list">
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
