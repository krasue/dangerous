// 公众号编辑器（v0.33.0 / P5-3）。
//
// 形态选择：**桌面左右分屏、手机「编辑 / 预览」切换**。
//
// 为什么不是 WYSIWYG 富文本：正文存的是 Markdown 源文（这是产品要求：
// 「文件为 md 格式」），而真正的所见即所得 md 编辑器在浏览器下限
// （iOS 11 / Chromium 66）上普遍不可用，且要拖进来十几 MB 静态资源 +
// 运行时按需加载。分屏预览在手机上是「写一段、切过去看一眼」，一样能
// 确认排版，代价是零依赖、全端可用。要换 WYSIWYG 时，只需替换本文件，
// 数据格式与接口都不用动。
//
// 三条实现约束：
//   1. 工具栏用 execCommand 之外的方式实现（选区插入文本），因为 execCommand
//      对 textarea 只支持一部分，且在 X5 内核上表现不一致；
//   2. 插入图片是「先上传拿 blob_id，再把 ![](/api/v1/images/<id>) 插到光标处」，
//      正文里永远不出现 base64 —— 否则一篇带图的文章会有几 MB 的正文；
//   3. 保存时把正文里出现的 blob_id 一并提交：服务端据此登记 article_images，
//      图片的读权限就是靠这张表反查的。
import { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../../api';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Markdown } from '../../markdown';
import type { ArticleView } from '../../types';
import { CHAT_IMAGE_OPTIONS, compressImage, uploadArticleImage } from '../../upload';
import SubPage, { useSubNav } from '../SubPage';

/** 与服务端 maxArticleBodyRunes 一致。 */
const MAX_BODY = 100000;
const MAX_TITLE = 100;

/** 从正文里抽出所有 /api/v1/images/<blob_id> 引用，保持出现顺序、去重。 */
export function blobIdsOf(body: string): string[] {
  const out: string[] = [];
  const seen: Record<string, true> = {};
  const re = /\/api\/v1\/images\/([A-Za-z0-9_]+)/g;
  let m = re.exec(body);
  while (m) {
    if (!seen[m[1]]) {
      seen[m[1]] = true;
      out.push(m[1]);
    }
    m = re.exec(body);
  }
  return out;
}

const TOOLS: Array<{ label: string; title: string; before: string; after: string; block?: boolean }> = [
  { label: 'H1', title: '一级标题', before: '# ', after: '', block: true },
  { label: 'H2', title: '二级标题', before: '## ', after: '', block: true },
  { label: 'B', title: '加粗', before: '**', after: '**' },
  { label: 'I', title: '斜体', before: '*', after: '*' },
  { label: 'S', title: '删除线', before: '~~', after: '~~' },
  { label: '`', title: '行内代码', before: '`', after: '`' },
  { label: '“', title: '引用', before: '> ', after: '', block: true },
  { label: '•', title: '无序列表', before: '- ', after: '', block: true },
  { label: '1.', title: '有序列表', before: '1. ', after: '', block: true },
  { label: '☑', title: '任务项', before: '- [ ] ', after: '', block: true },
  { label: '—', title: '分隔线', before: '\n---\n', after: '' },
  { label: '表', title: '表格', before: '\n| 列 1 | 列 2 |\n| --- | --- |\n| 内容 | 内容 |\n', after: '' },
  { label: '链', title: '链接', before: '[', after: '](https://)' },
];

export default function ArticleEditPage() {
  const nav = useSubNav();
  const editingId = nav.current?.params?.article_id || '';
  const [id, setId] = useState(editingId);
  const [title, setTitle] = useState('');
  const [summary, setSummary] = useState('');
  const [body, setBody] = useState('');
  const [cover, setCover] = useState('');
  const [status, setStatus] = useState('');
  const [loading, setLoading] = useState(!!editingId);
  const [saving, setSaving] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [error, setError] = useState('');
  const [tab, setTab] = useState<'write' | 'preview'>('write');
  const [leave, setLeave] = useState(false);
  const taRef = useRef<HTMLTextAreaElement | null>(null);
  const fileRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    if (!editingId) return;
    let alive = true;
    api<{ article: ArticleView }>(`/articles/${encodeURIComponent(editingId)}`)
      .then((data) => {
        if (!alive) return;
        const a = data.article;
        setTitle(a.title);
        setSummary(a.summary);
        setBody(a.body || '');
        setCover(a.cover_blob || '');
        setStatus(a.status);
      })
      .catch((err) => alive && setError(err instanceof Error ? err.message : String(err)))
      .finally(() => alive && setLoading(false));
    return () => {
      alive = false;
    };
  }, [editingId]);

  /** 在光标处插入一段文本；选中了内容时用它包裹选区（加粗/斜体等）。 */
  const insert = useCallback((before: string, after: string, block?: boolean) => {
    const ta = taRef.current;
    if (!ta) {
      setBody((b) => b + before + after);
      return;
    }
    const start = ta.selectionStart ?? ta.value.length;
    const end = ta.selectionEnd ?? start;
    const selected = ta.value.slice(start, end);
    let prefix = before;
    // 块级语法要求前面是行首：不在行首就补一个换行，免得 `##` 变成正文里的两撇。
    if (block && start > 0 && ta.value[start - 1] !== '\n') {
      prefix = '\n' + before;
    }
    const next = ta.value.slice(0, start) + prefix + selected + after + ta.value.slice(end);
    setBody(next);
    // 光标放回「包住的内容之后」，连续输入不会越写越乱。
    const caret = start + prefix.length + selected.length + after.length;
    requestAnimationFrame(() => {
      ta.focus();
      ta.setSelectionRange(caret, caret);
    });
  }, []);

  async function pickImage(file: File) {
    setUploading(true);
    setError('');
    try {
      const compressed = await compressImage(file, CHAT_IMAGE_OPTIONS);
      const res = await uploadArticleImage(compressed.blob);
      const blobId = res.blob_id;
      if (!blobId) throw new Error('图片上传失败：服务端没有返回图片标识');
      // 正文里写站内相对路径，渲染时由 Markdown 组件识别成 blob 并走带 Bearer 的取图。
      insert(`\n![](/api/v1/images/${blobId})\n`, '');
      if (!cover) setCover(blobId);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setUploading(false);
    }
  }

  async function save(publish: boolean) {
    if (saving) return;
    const t = title.trim();
    if (!t) {
      setError('标题不能为空');
      return;
    }
    if (!body.trim()) {
      setError('正文不能为空');
      return;
    }
    setSaving(true);
    setError('');
    try {
      const payload = {
        title: t,
        summary: summary.trim(),
        body,
        cover_blob: cover,
        publish,
        blob_ids: blobIdsOf(body),
      };
      if (id) {
        await api(`/articles/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(payload) });
      } else {
        const res = await api<{ article_id: string; status: string }>('/articles', {
          method: 'POST',
          body: JSON.stringify(payload),
        });
        setId(res.article_id);
      }
      // 存完直接进阅读页：作者要立刻看到「别人会看到什么」。
      nav.pop();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  }

  const dirty = !!(title.trim() || body.trim());
  const statusText = status === 'taken_down' ? '已下架' : status === 'published' ? '已发布' : status === 'draft' ? '草稿' : '';

  if (loading) {
    return (
      <SubPage title="写文章" onBack={() => nav.pop()}>
        <div className="art-empty">正在加载…</div>
      </SubPage>
    );
  }

  return (
    <SubPage
      title={id ? '编辑文章' : '写文章'}
      onBack={() => (dirty ? setLeave(true) : nav.pop())}
      right={
        <div className="art-save-group">
          <button type="button" className="sub-action" disabled={saving} onClick={() => void save(false)}>
            存草稿
          </button>
          <button type="button" className="sub-action art-publish" disabled={saving} onClick={() => void save(true)}>
            {saving ? '保存中' : '发布'}
          </button>
        </div>
      }
    >
      {error && <div className="form-error">{error}</div>}
      {statusText && status === 'taken_down' && (
        <div className="art-notice">这篇文章已被下架。修改后点「发布」会重新提交，但仍需管理员恢复。</div>
      )}

      <input
        className="art-input art-input--title"
        placeholder="标题"
        maxLength={MAX_TITLE}
        value={title}
        onChange={(e) => setTitle(e.target.value)}
      />
      <input
        className="art-input art-input--summary"
        placeholder="摘要（选填，列表里显示两句；不填自动取正文开头）"
        maxLength={200}
        value={summary}
        onChange={(e) => setSummary(e.target.value)}
      />

      <div className="art-toolbar">
        {TOOLS.map((t) => (
          <button
            key={t.label}
            type="button"
            className="art-tool"
            title={t.title}
            onClick={() => insert(t.before, t.after, t.block)}
          >
            {t.label}
          </button>
        ))}
        <button
          type="button"
          className="art-tool"
          title="插入图片"
          disabled={uploading}
          onClick={() => fileRef.current?.click()}
        >
          {uploading ? '上传中' : '图'}
        </button>
        <input
          ref={fileRef}
          type="file"
          accept="image/*"
          className="art-file"
          onChange={(e) => {
            const f = e.target.files && e.target.files[0];
            e.target.value = '';
            if (f) void pickImage(f);
          }}
        />
        <span className="art-tool-spacer" />
        <div className="art-seg art-seg--sm">
          <button type="button" className={tab === 'write' ? 'is-on' : ''} onClick={() => setTab('write')}>
            编辑
          </button>
          <button type="button" className={tab === 'preview' ? 'is-on' : ''} onClick={() => setTab('preview')}>
            预览
          </button>
        </div>
      </div>

      <div className="art-editor">
        <textarea
          ref={taRef}
          className={`art-textarea ${tab === 'preview' ? 'is-hidden-sm' : ''}`}
          placeholder={'开始写吧。支持 Markdown：\n\n# 标题\n**加粗**  *斜体*  ~~删除线~~  `代码`\n> 引用\n- 列表\n1. 有序列表\n| 表格 | 也行 |'}
          value={body}
          maxLength={MAX_BODY}
          onChange={(e) => setBody(e.target.value)}
        />
        <div className={`art-preview ${tab === 'write' ? 'is-hidden-sm' : ''}`}>
          {body.trim() ? <Markdown source={body} className="art-body" /> : <div className="art-empty">预览会在这里出现</div>}
        </div>
      </div>
      <div className="art-count">
        {body.length} / {MAX_BODY}
      </div>

      {leave && (
        <ConfirmDialog
          open
          title="放弃编辑"
          message="还有没保存的内容，确定离开吗？"
          confirmText="离开"
          danger
          onCancel={() => setLeave(false)}
          onConfirm={() => {
            setLeave(false);
            nav.pop();
          }}
        />
      )}
    </SubPage>
  );
}
