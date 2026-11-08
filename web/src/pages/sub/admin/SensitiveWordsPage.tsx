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

      {/* 筛选：搜索占一行，三个下拉各占 1/3。旧版三个 select 横着并排，窄屏直接溢出到屏幕外：
          「全部状态」被切掉、行尾按钮只露出半个。改成两行后永不横向溢出。 */}
      <div className="ui-filter">
        <SearchBox value={q} onChange={setQ} onSubmit={() => { setPage(1); void load(); }} placeholder="搜索词条" />
        <div className="ui-filter-row ui-filter-row--three">
          <select className="ui-select" value={ruleType} onChange={(e) => { setRuleType(e.target.value); setPage(1); }}>
            <option value="">全部类型</option>
            {RULE_TYPES.map((r) => <option key={r.value} value={r.value}>{r.value === 'replace' ? '替换' : '拒绝'}</option>)}
          </select>
          <select className="ui-select" value={category} onChange={(e) => { setCategory(e.target.value); setPage(1); }}>
            <option value="">全部分类</option>
            {cats.map((c) => (
              <option key={c.category} value={c.category}>{catLabel(c.category)}（{c.count}）</option>
            ))}
          </select>
          <select className="ui-select" value={enabled} onChange={(e) => { setEnabled(e.target.value); setPage(1); }}>
            <option value="">全部状态</option>
            <option value="true">启用</option>
            <option value="false">停用</option>
          </select>
        </div>
      </div>

      <div className="ui-sec">
        <span className="ui-sec-title">实时预览</span>
        <span className="ui-sec-note">不落库</span>
      </div>
      <div className="ui-card">
        <div className="ui-form">
          <label className="ui-field" style={{ marginTop: 6 }}>
            <textarea
              className="ui-input"
              value={previewText}
              onChange={(e) => setPreviewText(e.target.value)}
              placeholder="粘一段文本进来，看看哪些词会被替换、会被换成什么"
              style={{ minHeight: 76 }}
            />
          </label>
          <button
            type="button"
            className="ui-btn ui-btn--primary ui-btn--block"
            onClick={() => void runPreview()}
            disabled={previewBusy || !previewText}
          >
            {previewBusy ? '检测中…' : '预览'}
          </button>
          {preview && (
            <div className="ui-preview">
              <div className="ui-preview-text">{preview.result}</div>
              <div className="ui-preview-meta">命中 {preview.hit_count} 处 · 耗时 {preview.elapsed_ms} ms</div>
            </div>
          )}
        </div>
      </div>

      <div className="ui-sec">
        <span className="ui-sec-title">词库</span>
        <span className="ui-sec-note">{total} 条</span>
      </div>
      {loading && terms.length === 0 ? (
        <div className="ui-empty">加载中…</div>
      ) : terms.length === 0 ? (
        <div className="ui-empty">没有符合条件的词条</div>
      ) : (
        <div className="ui-card">
          {terms.map((t) => (
            <div className="ui-row" key={t.id}>
              {/* 主体可点进编辑；右侧胶囊单独可点，一键启停（管理员高频操作，不塞进弹窗）。 */}
              <button
                type="button"
                className="ui-main"
                onClick={() => openEdit(t)}
                style={{ textAlign: 'left', background: 'transparent', border: 0, padding: 0, color: 'inherit' }}
              >
                <span className="ui-title">{t.term}</span>
                <span className="ui-sub">
                  {ruleLabel(t.rule_type)} · {scopeLabel(t.scope)} · {catLabel(t.category)}
                  {t.replacement ? ` · 换成「${t.replacement}」` : ''}
                </span>
              </button>
              <button
                type="button"
                className="ui-chip"
                data-tone={t.enabled ? 'green' : 'gray'}
                onClick={() => void toggleEnabled(t)}
                title={t.enabled ? '点击停用' : '点击启用'}
              >
                {t.enabled ? '启用' : '停用'}
              </button>
              <button type="button" className="ui-arrow" onClick={() => openEdit(t)} aria-label="编辑词条" style={{ background: 'transparent', border: 0, padding: '0 0 0 6px' }}>
                ›
              </button>
            </div>
          ))}
        </div>
      )}

      <div className="ui-pager">
        <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm" disabled={page <= 1} onClick={() => setPage((p) => Math.max(1, p - 1))}>上一页</button>
        <span className="ui-pager-info">{page} / {totalPages}</span>
        <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm" disabled={page >= totalPages} onClick={() => setPage((p) => p + 1)}>下一页</button>
      </div>

      <div className="ui-sec">
        <span className="ui-sec-title">维护</span>
      </div>
      <div className="ui-card">
        <button type="button" className="ui-row ui-row--tap" onClick={openCreate}>
          <span className="ui-main"><span className="ui-title">新建词条</span></span>
          <span className="ui-arrow">›</span>
        </button>
        <button type="button" className="ui-row ui-row--tap" onClick={() => void importPreset()}>
          <span className="ui-main"><span className="ui-title">导入预置词库</span></span>
          <span className="ui-arrow">›</span>
        </button>
        <button type="button" className="ui-row ui-row--tap" onClick={() => void exportCsv()}>
          <span className="ui-main"><span className="ui-title">导出 CSV</span></span>
          <span className="ui-arrow">›</span>
        </button>
        <button type="button" className="ui-row ui-row--tap" onClick={() => csvRef.current?.click()}>
          <span className="ui-main"><span className="ui-title">导入 CSV</span></span>
          <span className="ui-arrow">›</span>
        </button>
        <input ref={csvRef} type="file" accept=".csv,text/csv" hidden onChange={(e) => void importCsv(e.target.files?.[0])} />
      </div>

      <div className="ui-foot">词库更新后，下一条消息起生效，不需要重启服务。</div>

      <ConfirmDialog open={formOpen} title={editing ? '编辑词条' : '新建词条'} confirmText="保存" onConfirm={() => void submitForm()} onCancel={() => { setFormOpen(false); setFormErr(''); }}>
        {formErr && <div className="dialog-msg" style={{ color: 'var(--red)', marginBottom: 12 }}>{formErr}</div>}
        <div className="ui-form" style={{ padding: 0 }}>
          <label className="ui-field">
            <span className="ui-label">词条</span>
            <input className="ui-input" value={form.term} onChange={(e) => setForm({ ...form, term: e.target.value })} placeholder="要拦的词" />
          </label>
          <div className="ui-field">
            <span className="ui-label">类型</span>
            <div className="ui-seg">
              {RULE_TYPES.map((r) => (
                <button
                  key={r.value}
                  type="button"
                  className={`ui-seg-item ${form.rule_type === r.value ? 'is-on' : ''}`}
                  onClick={() => changeRuleType(r.value)}
                >
                  {r.value === 'replace' ? '替换' : '拒绝'}
                </button>
              ))}
            </div>
            <div className="ui-hint">
              {form.rule_type === 'replace'
                ? '命中后改写成替换词，对方看不出被拦。'
                : '注册或改名时直接拦下，提示换一个。'}
            </div>
          </div>
          {form.rule_type === 'replace' && (
            <label className="ui-field">
              <span className="ui-label">替换为</span>
              <input className="ui-input" value={form.replacement} onChange={(e) => setForm({ ...form, replacement: e.target.value })} placeholder="留空则用等长随机字符" />
            </label>
          )}
          <div className="ui-field">
            <span className="ui-label">作用范围</span>
            <div className="ui-seg">
              {scopesFor(form.rule_type).map((s) => (
                <button
                  key={s.value}
                  type="button"
                  className={`ui-seg-item ${form.scope === s.value ? 'is-on' : ''}`}
                  onClick={() => setForm({ ...form, scope: s.value })}
                >
                  {s.label}
                </button>
              ))}
            </div>
          </div>
          <label className="ui-field">
            <span className="ui-label">分类</span>
            <input
              className="ui-input"
              value={form.category}
              onChange={(e) => setForm({ ...form, category: e.target.value })}
              placeholder="只用于分组，随意填"
              list="term-category-options"
            />
            <datalist id="term-category-options">
              {Array.from(new Set([...CATEGORY_SUGGESTIONS, ...cats.map((c) => c.category)])).map((c) => (
                <option key={c} value={c}>{catLabel(c)}</option>
              ))}
            </datalist>
          </label>
          <label className="ui-field">
            <span className="ui-label">匹配方式</span>
            <select className="ui-select" value={form.match_mode} onChange={(e) => setForm({ ...form, match_mode: e.target.value })}>
              {MATCH_MODES.map((m) => <option key={m.value} value={m.value}>{m.label}</option>)}
            </select>
          </label>
          <div className="ui-field">
            <span className="ui-label">优先级与状态</span>
            <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
              <input
                className="ui-input"
                value={form.priority}
                inputMode="numeric"
                onChange={(e) => setForm({ ...form, priority: e.target.value })}
                style={{ flex: '1 1 auto' }}
              />
              <button
                type="button"
                className="ui-btn ui-btn--sm"
                data-tone={form.enabled ? 'green' : 'gray'}
                onClick={() => setForm({ ...form, enabled: !form.enabled })}
                style={form.enabled ? { background: 'var(--ui-chip-green-bg)', color: 'var(--ui-chip-green-fg)' } : undefined}
              >
                {form.enabled ? '已启用' : '已停用'}
              </button>
            </div>
            <div className="ui-hint">数字越大越先匹配。分类只是给你自己分组；只有词条本身不能为空。</div>
          </div>
          {editing && (
            <button
              type="button"
              className="ui-btn ui-btn--danger ui-btn--block"
              onClick={() => { setFormOpen(false); setDelId(editing.id); }}
            >
              删除该词条
            </button>
          )}
        </div>
      </ConfirmDialog>

      <ConfirmDialog open={delId != null} title="删除词条" message="确定删除该敏感词吗？" confirmText="删除" danger onConfirm={() => void doDelete()} onCancel={() => setDelId(null)} />
    </SubPage>
  );
}
