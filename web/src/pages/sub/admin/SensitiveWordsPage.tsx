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

// 选项与后端 validateTermInput 严格对齐：只给真正能存下来的值，
// 旧版这里列了 nickname / room_name / global 三个后端不认识的作用域，选中即失败。
const RULE_TYPES = [
  { value: 'replace', label: '替换（命中后改写）' },
  { value: 'reject', label: '拒绝（注册/改名直接拦下）' },
];
const SCOPES = [
  { value: 'message', label: '消息内容', rules: ['replace'] },
  { value: 'username', label: '用户名 / 昵称', rules: ['reject'] },
  { value: 'both', label: '两者都管', rules: ['replace', 'reject'] },
];
const MATCH_MODES = [
  { value: 'substring', label: '包含即命中' },
  { value: 'exact', label: '整段完全相同' },
  { value: 'regex', label: '正则表达式' },
];

// 预设词库的分类是英文键，界面上映射成中文；管理员自建的分类原样显示。
const CATEGORY_LABELS: Record<string, string> = {
  abuse: '辱骂',
  ad_solicit: '广告拉客',
  gambling_scam: '赌博诈骗',
  spam_link: '垃圾链接',
  privacy_pattern: '隐私信息',
  illegal_goods: '违禁品',
  custom: '自定义',
};
const CATEGORY_SUGGESTIONS = ['默认', '辱骂', '广告拉客', '赌博诈骗', '垃圾链接', '隐私信息', '违禁品'];
const catLabel = (c: string) => CATEGORY_LABELS[c] ?? c;
const scopeLabel = (s: string) => SCOPES.find((x) => x.value === s)?.label ?? s;
const modeLabel = (m: string) => MATCH_MODES.find((x) => x.value === m)?.label ?? m;
const ruleLabel = (r: string) => RULE_TYPES.find((x) => x.value === r)?.label ?? r;

// 当前规则类型下允许的作用域。替换只改消息、拒绝只拦名字，交叉组合后端必拒。
function scopesFor(ruleType: string) {
  return SCOPES.filter((s) => s.rules.includes(ruleType));
}

interface CatStat {
  category: string;
  count: number;
}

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
  const [cats, setCats] = useState<CatStat[]>([]);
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
      const [data, catData] = await Promise.all([
        api<{ terms: SensitiveTerm[]; total: number }>(`/admin/sensitive-words?${qs.toString()}`),
        // 分类选项只能来自真实数据：分类是自由标签，写死枚举必然与库里的值对不上。
        api<{ categories: CatStat[] }>('/admin/sensitive-words/categories').catch(() => ({
          categories: [] as CatStat[],
        })),
      ]);
      setTerms(data.terms);
      setTotal(data.total);
      setCats(catData.categories ?? []);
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

  // 切换规则类型时把作用范围收敛到合法集合：
  // 「替换」只能作用消息、「拒绝」只能作用用户名，交叉组合后端必拒。
  function changeRuleType(next: string) {
    const allowed = scopesFor(next).map((s) => s.value);
    setForm((f) => ({ ...f, rule_type: next, scope: allowed.includes(f.scope) ? f.scope : allowed[0] }));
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
            {RULE_TYPES.map((r) => <option key={r.value} value={r.value}>{r.label}</option>)}
          </select>
          <select value={category} onChange={(e) => { setCategory(e.target.value); setPage(1); }}>
            <option value="">全部分类</option>
            {cats.map((c) => (
              <option key={c.category} value={c.category}>{catLabel(c.category)}（{c.count}）</option>
            ))}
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
                <div className="row1"><span className="name">{t.term}</span><span className="time">{ruleLabel(t.rule_type)}</span></div>
                <div className="row2"><span className="preview">{scopeLabel(t.scope)} · {catLabel(t.category)} · {modeLabel(t.match_mode)} · 优先级 {t.priority}{t.replacement ? ` · 替换：${t.replacement}` : ''}</span></div>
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
          <label className="field">词条<input value={form.term} onChange={(e) => setForm({ ...form, term: e.target.value })} placeholder="要拦的词，填什么都可以" /></label>
          <label className="field">类型
            <select value={form.rule_type} onChange={(e) => changeRuleType(e.target.value)}>
              {RULE_TYPES.map((r) => <option key={r.value} value={r.value}>{r.label}</option>)}
            </select>
          </label>
          {form.rule_type === 'replace' && (
            <label className="field">替换为
              <input value={form.replacement} onChange={(e) => setForm({ ...form, replacement: e.target.value })} placeholder="留空则用同等长度的随机字符" />
            </label>
          )}
          <label className="field">作用范围
            <select value={form.scope} onChange={(e) => setForm({ ...form, scope: e.target.value })}>
              {scopesFor(form.rule_type).map((s) => <option key={s.value} value={s.value}>{s.label}</option>)}
            </select>
          </label>
          <label className="field">分类
            <input
              value={form.category}
              onChange={(e) => setForm({ ...form, category: e.target.value })}
              placeholder="随便填，只用于分组"
              list="term-category-options"
            />
            <datalist id="term-category-options">
              {Array.from(new Set([...CATEGORY_SUGGESTIONS, ...cats.map((c) => c.category)])).map((c) => (
                <option key={c} value={c}>{catLabel(c)}</option>
              ))}
            </datalist>
          </label>
          <label className="field">匹配方式
            <select value={form.match_mode} onChange={(e) => setForm({ ...form, match_mode: e.target.value })}>
              {MATCH_MODES.map((m) => <option key={m.value} value={m.value}>{m.label}</option>)}
            </select>
          </label>
          <label className="field">优先级<input value={form.priority} inputMode="numeric" onChange={(e) => setForm({ ...form, priority: e.target.value })} /></label>
          <label className="field checkbox"><input type="checkbox" checked={form.enabled} onChange={(e) => setForm({ ...form, enabled: e.target.checked })} /> 启用</label>
          <div className="field-hint">分类只是给你自己分组用，填中文、英文、emoji 都行；只有词条本身不能为空。</div>
        </div>
      </ConfirmDialog>

      <ConfirmDialog open={delId != null} title="删除词条" message="确定删除该敏感词吗？" confirmText="删除" danger onConfirm={() => void doDelete()} onCancel={() => setDelId(null)} />
    </SubPage>
  );
}
