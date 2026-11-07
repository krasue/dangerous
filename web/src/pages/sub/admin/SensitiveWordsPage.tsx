// 管理后台 · 敏感词库：分类筛选 + 实时预览 + CRUD + 导入预置 / CSV 导入导出。
// GET /admin/sensitive-words?... → {terms, total}；预览不落库；导入幂等。
import { useCallback, useEffect, useRef, useState } from 'react';
import { api, getToken, uploadXHR, toApiError } from '../../../api';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import { SearchBox } from '../../../components/SearchBox';
import type { SensitiveTerm } from '../../../types';

const PAGE_SIZE = 20;
const RULE_TYPES = ['replace', 'reject'];
const SCOPES = ['message', 'username', 'nickname', 'room_name', 'global'];
// 与后端 validateTermInput + 0004 CHECK 约束一致（substring / regex / exact）。
const MATCH_MODES = ['exact', 'substring', 'regex'];

interface TermForm {
  term: string;
  rule_type: string;
  scope: string;
  category: string;
  match_mode: string;
  replacement: string;
  priority: string;
  enabled: boolean;
}

const EMPTY_FORM: TermForm = {
  term: '',
  rule_type: 'replace',
  scope: 'message',
  category: '默认',
  match_mode: 'substring',
  replacement: '',
  priority: '50',
  enabled: true,
};

interface PreviewResult {
  result: string;
  hit_count: number;
  elapsed_ms: number;
}

export default function SensitiveWordsPage() {
  const nav = useSubNav();
  const [terms, setTerms] = useState<SensitiveTerm[]>([]);
  const [total, setTotal] = useState(0);
  const [page, setPage] = useState(1);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(false);

  const [q, setQ] = useState('');
  const [ruleType, setRuleType] = useState('');
  const [category, setCategory] = useState('');
  const [source] = useState('');
  const [enabled, setEnabled] = useState('');

  const [formOpen, setFormOpen] = useState(false);
  const [editing, setEditing] = useState<SensitiveTerm | null>(null);
  const [form, setForm] = useState<TermForm>(EMPTY_FORM);
  const [, setBusy] = useState(false);
  const [formErr, setFormErr] = useState(''); // 弹窗内可见错误，避免被遮罩挡住
  const [feedback, setFeedback] = useState(''); // 页面级成功反馈

  const [previewText, setPreviewText] = useState('');
  const [preview, setPreview] = useState<PreviewResult | null>(null);
  const [previewBusy, setPreviewBusy] = useState(false);

  const [delId, setDelId] = useState<number | null>(null);
  const [importMsg, setImportMsg] = useState('');
  const csvRef = useRef<HTMLInputElement | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const qs = new URLSearchParams();
      qs.set('page', String(page));
      qs.set('limit', String(PAGE_SIZE));
      if (q) qs.set('q', q);
      if (ruleType) qs.set('rule_type', ruleType);
      if (category) qs.set('category', category);
      if (source) qs.set('source', source);
      if (enabled) qs.set('enabled', enabled);
      const data = await api<{ terms: SensitiveTerm[]; total: number }>(
        `/admin/sensitive-words?${qs.toString()}`,
      );
      setTerms(data.terms);
      setTotal(data.total);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [page, q, ruleType, category, source, enabled]);

  useEffect(() => {
    void load();
  }, [load]);

  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE));

  function openCreate() {
    setEditing(null);
    setForm(EMPTY_FORM);
    setFormErr('');
    setFeedback('');
    setFormOpen(true);
  }
  function openEdit(t: SensitiveTerm) {
    setEditing(t);
    setForm({
      term: t.term,
      rule_type: t.rule_type,
      scope: t.scope,
      category: t.category,
      match_mode: t.match_mode,
      replacement: t.replacement,
      priority: String(t.priority),
      enabled: t.enabled,
    });
    setFormErr('');
    setFeedback('');
    setFormOpen(true);
  }

  async function submitForm() {
    if (!form.term.trim()) {
      setFormErr('词条不能为空');
      return;
    }
    setBusy(true);
    setFormErr('');
    setFeedback('');
    const body = {
      term: form.term.trim(),
      rule_type: form.rule_type,
      scope: form.scope,
      category: form.category.trim() || '默认',
      match_mode: form.match_mode,
      replacement: form.rule_type === 'replace' ? form.replacement.trim() : '',
      priority: Number(form.priority) || 50,
      enabled: form.enabled,
    };
    try {
      if (editing) {
        await api<SensitiveTerm>(`/admin/sensitive-words/${editing.id}`, {
          method: 'PATCH',
          body: JSON.stringify(body),
        });
      } else {
        await api<SensitiveTerm>('/admin/sensitive-words', {
          method: 'POST',
          body: JSON.stringify(body),
        });
      }
      setFormOpen(false);
      setFeedback(editing ? '已保存词条' : '已添加词条');
      await load();
    } catch (err) {
      // 错误留在弹窗内可见，避免被遮罩挡住（旧实现写到页面 banner，被模态盖住）。
      setFormErr(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function toggleEnabled(t: SensitiveTerm) {
    setError('');
    try {
      await api<SensitiveTerm>(`/admin/sensitive-words/${t.id}/toggle`, {
        method: 'POST',
        body: JSON.stringify({ enabled: !t.enabled }),
      });
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function doDelete() {
    if (delId == null) return;
    setBusy(true);
    setError('');
    try {
      await api<unknown>(`/admin/sensitive-words/${delId}`, { method: 'DELETE' });
      setDelId(null);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function runPreview() {
    if (!previewText) return;
    setPreviewBusy(true);
    setError('');
    try {
      const data = await api<PreviewResult>('/admin/sensitive-words/preview', {
        method: 'POST',
        body: JSON.stringify({ text: previewText }),
      });
      setPreview(data);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setPreviewBusy(false);
    }
  }

  async function importPreset() {
    setImportMsg('');
    setError('');
    try {
      const data = await api<{ inserted: number; skipped: number }>('/admin/sensitive-words/import-preset', {
        method: 'POST',
      });
      setImportMsg(`预置词库导入完成：新增 ${data.inserted}，跳过 ${data.skipped}`);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function exportCsv() {
    const t = getToken();
    try {
      const res = await fetch('/api/v1/admin/sensitive-words/export', {
        headers: t ? { Authorization: `Bearer ${t}` } : {},
      });
      const blob = await res.blob();
      const u = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = u;
      a.download = 'sensitive-words.csv';
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(u);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function importCsv(file: File | undefined) {
    if (!file) return;
    setImportMsg('');
    setError('');
    try {
      const form = new FormData();
      form.append('file', file);
      const res = await uploadXHR('/admin/sensitive-words/import', form);
      if (!res.ok) throw await toApiError(res);
      const data = (await res.json()) as { inserted: number; skipped: number };
      setImportMsg(`CSV 导入完成：新增 ${data.inserted}，跳过 ${data.skipped}`);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      if (csvRef.current) csvRef.current.value = '';
    }
  }

  return (
    <SubPage title="敏感词库" onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
      {importMsg && <div className="banner sub-banner" data-kind="info">{importMsg}</div>}
      {feedback && <div className="banner sub-banner" data-kind="info">{feedback}</div>}

      <div className="filter-bar">
        <SearchBox value={q} onChange={setQ} onSubmit={() => { setPage(1); void load(); }} placeholder="搜索词条" />
        <div className="filter-selects">
          <select value={ruleType} onChange={(e) => { setRuleType(e.target.value); setPage(1); }}>
            <option value="">全部类型</option>
            {RULE_TYPES.map((r) => <option key={r} value={r}>{r}</option>)}
          </select>
          <select value={category} onChange={(e) => { setCategory(e.target.value); setPage(1); }}>
            <option value="">全部分类</option>
            <option value="默认">默认</option>
            <option value="政治">政治</option>
            <option value="色情">色情</option>
            <option value="暴恐">暴恐</option>
            <option value="广告">广告</option>
            <option value="辱骂">辱骂</option>
          </select>
          <select value={enabled} onChange={(e) => { setEnabled(e.target.value); setPage(1); }}>
            <option value="">全部状态</option>
            <option value="true">启用</option>
            <option value="false">停用</option>
          </select>
        </div>
      </div>

      <div className="menu-group-title">实时预览（不落库）</div>
      <div className="preview-box">
        <textarea
          className="note-area"
          value={previewText}
          onChange={(e) => setPreviewText(e.target.value)}
          placeholder="输入一段文本，实时查看敏感词替换 / 命中结果"
        />
        <button type="button" className="btn-primary" onClick={() => void runPreview()} disabled={previewBusy}>
          {previewBusy ? '检测中…' : '预览'}
        </button>
        {preview && (
          <div className="preview-result">
            <div><b>替换后：</b>{preview.result}</div>
            <div className="preview-meta">命中 {preview.hit_count} 处 · 耗时 {preview.elapsed_ms} ms</div>
          </div>
        )}
      </div>

      <div className="menu-group-title">词库（{total}）</div>
      {loading && terms.length === 0 ? (
        <div className="empty">加载中…</div>
      ) : terms.length === 0 ? (
        <div className="empty"><div className="big">暂无词条</div></div>
      ) : (
        <div className="list">
          {terms.map((t) => (
            <div className="cell term-cell" key={t.id}>
              <div className="body">
                <div className="row1"><span className="name">{t.term}</span><span className="time">{t.rule_type}</span></div>
                <div className="row2"><span className="preview">{t.scope} · {t.category} · {t.match_mode} · 优先级 {t.priority}{t.replacement ? ` · 替换：${t.replacement}` : ''}</span></div>
              </div>
              <div className="term-actions">
                <button type="button" className={`mini ${t.enabled ? 'on' : 'off'}`} onClick={() => void toggleEnabled(t)}>{t.enabled ? '启用' : '停用'}</button>
                <button type="button" className="mini" onClick={() => openEdit(t)}>编辑</button>
                <button type="button" className="mini reject" onClick={() => setDelId(t.id)}>删除</button>
              </div>
            </div>
          ))}
        </div>
      )}

      <div className="pager">
        <button type="button" className="mini" disabled={page <= 1} onClick={() => setPage((p) => Math.max(1, p - 1))}>上一页</button>
        <span className="pager-info">{page} / {totalPages}</span>
        <button type="button" className="mini" disabled={page >= totalPages} onClick={() => setPage((p) => p + 1)}>下一页</button>
      </div>

      <div className="menu">
        <button type="button" className="menu-row" onClick={openCreate}><span className="label">新建词条</span><span className="chev">›</span></button>
        <button type="button" className="menu-row" onClick={() => void importPreset()}><span className="label">导入预置词库</span></button>
        <button type="button" className="menu-row" onClick={() => void exportCsv()}><span className="label">导出 CSV</span></button>
        <button type="button" className="menu-row" onClick={() => csvRef.current?.click()}><span className="label">导入 CSV</span></button>
        <input ref={csvRef} type="file" accept=".csv,text/csv" hidden onChange={(e) => void importCsv(e.target.files?.[0])} />
      </div>

      <ConfirmDialog open={formOpen} title={editing ? '编辑词条' : '新建词条'} confirmText="保存" onConfirm={() => void submitForm()} onCancel={() => { setFormOpen(false); setFormErr(''); }}>
        {formErr && <div className="dialog-msg" style={{ color: 'var(--red)', marginBottom: 12 }}>{formErr}</div>}
        <div className="panel-form">
          <label className="field">词条<input value={form.term} onChange={(e) => setForm({ ...form, term: e.target.value })} placeholder="敏感词" /></label>
          <label className="field">类型
            <select value={form.rule_type} onChange={(e) => setForm({ ...form, rule_type: e.target.value })}>
              {RULE_TYPES.map((r) => <option key={r} value={r}>{r}</option>)}
            </select>
          </label>
          {form.rule_type === 'replace' && (
            <label className="field">替换为
              <input value={form.replacement} onChange={(e) => setForm({ ...form, replacement: e.target.value })} placeholder="命中后替换成的文本" />
            </label>
          )}
          <label className="field">作用域
            <select value={form.scope} onChange={(e) => setForm({ ...form, scope: e.target.value })}>
              {SCOPES.map((s) => <option key={s} value={s}>{s}</option>)}
            </select>
          </label>
          <label className="field">分类<input value={form.category} onChange={(e) => setForm({ ...form, category: e.target.value })} placeholder="默认" /></label>
          <label className="field">匹配模式
            <select value={form.match_mode} onChange={(e) => setForm({ ...form, match_mode: e.target.value })}>
              {MATCH_MODES.map((m) => <option key={m} value={m}>{m}</option>)}
            </select>
          </label>
          <label className="field">优先级<input value={form.priority} inputMode="numeric" onChange={(e) => setForm({ ...form, priority: e.target.value })} /></label>
          <label className="field checkbox"><input type="checkbox" checked={form.enabled} onChange={(e) => setForm({ ...form, enabled: e.target.checked })} /> 启用</label>
        </div>
      </ConfirmDialog>

      <ConfirmDialog open={delId != null} title="删除词条" message="确定删除该敏感词吗？" confirmText="删除" danger onConfirm={() => void doDelete()} onCancel={() => setDelId(null)} />
    </SubPage>
  );
}
