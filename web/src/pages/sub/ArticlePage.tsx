// 公众号文章详情（v0.33.0 / P5-3）：微信图文消息的阅读版面。
//
// 与微信一致的地方，也是「像不像」的关键：
//   · 大标题在顶上（22px / 1.4 行高），下面一行灰色小字「作者 昵称 · 日期 · 阅读」；
//   · 正文 17px / 1.75 行高，段间距比行距大一档 —— 微信的可读性主要靠这两条；
//   · 图片满宽、方角、无边框，居中；
//   · 结尾没有「点赞/在看」这类假按钮（没有就是没有），只留一句来源。
//
// 导航栏只放返回与「…」：标题已经在正文里出现过一次了，标题栏再重复一遍
// 会在手机上挤成两行。
import { useCallback, useEffect, useState } from 'react';
import { api } from '../../api';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Markdown } from '../../markdown';
import type { ArticleView } from '../../types';
import SubPage, { useSubNav } from '../SubPage';

function fullDate(iso: string): string {
  const t = new Date(iso).getTime();
  if (!t) return '';
  const d = new Date(t);
  const pad = (n: number) => (n < 10 ? `0${n}` : String(n));
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export default function ArticlePage() {
  const nav = useSubNav();
  const id = nav.current?.params?.article_id || '';
  const [a, setA] = useState<ArticleView | null>(null);
  const [error, setError] = useState('');
  const [menu, setMenu] = useState(false);
  const [confirm, setConfirm] = useState<'' | 'delete' | 'takedown' | 'restore'>('');
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    setError('');
    try {
      const data = await api<{ article: ArticleView }>(`/articles/${encodeURIComponent(id)}`);
      setA(data.article);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }, [id]);

  useEffect(() => {
    void load();
  }, [load]);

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
        <div className="art-foot">
          {a.word_count > 0 && <span>{a.word_count} 字</span>}
          <span>危险 · 公众号</span>
        </div>
      </article>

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
    </SubPage>
  );
}
