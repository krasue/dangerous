// v0.52.0：「知识与记忆」分区（BotEditPage 的角色卡之后、测试连接之前）。
//
// 这个组件存在的理由很具体：后端七条 learning 接口早就有了，但 `web/src` 里
// 一个调用点都没有 —— 运营方想给某个机器人喂知识，只能自己去敲 CLI。
//
// 三件事必须由界面上说清楚，否则运营方一定会踩：
//
//  1. **知识与记忆是两个世界**。知识（scope=bot）对与这个机器人对话的所有人
//     生效；记忆（scope=user）**必须绑定到某一个人**，别人对话时不会被召回。
//     所以「记忆」tab 多一个「归属用户」输入框，没填就不发请求
//     （服务端会回 400 owner_required，发出去只是白白失败一次）。
//  2. **导入强制两步**：预览（dry_run，一个字节都不写）→ 确认。切块按三级规则
//     （小标题 → 空行分段 → 超 4000 字硬切），切错了只能一条条删，
//     先看清楚比事后收拾便宜。
//  3. **列表里没有正文**（后端刻意如此），看正文要点标题走详情接口。
//     正文是运营方的产品内容，本组件不把它送进任何 console。
//
// 🔴 本文件只负责渲染与状态。所有判断（能不能导入 / 为什么不能 / 显示什么字 /
// 算第几条 / 来源怎么标）都在 learningLogic.ts 里，有
// scripts/learning-logic.selftest.ts 逐条断言 —— 「没预览不许导入」这条纪律
// 由此进 `npm run build`，而不是靠人点页面记住。
//
// 样式 / 错误处理 / 按钮禁用逻辑全部沿用 BotPersonaCard（.ui-* /
// .bot-persona-* / ConfirmDialog）：同一页里两块相似的功能不该长成两副样子。
//
// 约束（与 persona 卡一致）：不新增依赖；不用 ES2020+ 内置方法（build target
// 是 es2017，只降语法不 polyfill）；id 走 uuid.ts 的 newId()；输入框一律
// 复用 .ui-input（16px，iOS 聚焦不会整页放大）。
import { useCallback, useEffect, useState } from 'react';
import type { ChangeEvent } from 'react';
import { ApiError } from '../../../api';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import { newId } from '../../../uuid';
import { fmtDateTime } from '../../../format';
import {
  MEMORY_KIND_OPTIONS, SPLIT_RULE_HINT, canImport, canLoadList, canPreview, clipText,
  deltaValue, hardSplitWarning, importOutcomeSummary, kindLabel, learningErrorText,
  pageLabel, sourceLabel, sourceTagClass, splitPreviewSummary, statValue,
} from './learningLogic';
import {
  deleteLearningItem, getLearningItem, getLearningStats, importLearning,
  listLearning, searchLearning,
} from './botApi';
import type {
  LearningDetailView, LearningHit, LearningImportInput, LearningImportResult,
  LearningItemView, LearningKind, LearningScope, LearningStats,
} from './botApi';

/** 每页条数（与后端 limit 缺省值一致）。 */
const PAGE_SIZE = 50;

/** 切块预览最多列这么多块（几百块一次摆出来既看不清也拖慢渲染）。 */
const PREVIEW_LIMIT = 50;

/** 试召回结果里正文片段的截断长度。 */
const HIT_CLIP = 240;

interface Props {
  /** null = 新建机器人，还没落库，学习条目无处可挂。 */
  botId: number | null;
}

interface Msg {
  text: string;
  bad: boolean;
}

/**
 * 组件里唯一保留的分支：把 unknown 解包成 (code, message)。
 *
 * 真正的错误码 → 中文映射在 learningLogic.learningErrorText，那个文件不能
 * import ApiError（它在 '../../../api' 里，会拖进 fetch / localStorage，
 * 在 Node 下跑不起来，自测就没了）。所以这里只做类型解包，不做判断。
 */
function errText(e: unknown): string {
  if (e instanceof ApiError) return learningErrorText(e.code, e.message);
  return e instanceof Error ? e.message : String(e);
}

/** 一行反馈（info / error）。 */
function MsgLine({ msg }: { msg: Msg | null }) {
  if (msg == null) return null;
  return (
    <div className={`ui-hint bot-persona-msg${msg.bad ? ' bot-hint-error' : ''}`}>{msg.text}</div>
  );
}

export default function BotLearningCard({ botId }: Props) {
  // input 的 id 必须唯一（同一页面可能有多个实例），走 uuid.ts 而不是硬编码。
  const [fileInputId] = useState<string>(() => 'learn-file-' + newId());

  /** 当前 tab：知识 / 记忆。 */
  const [tab, setTab] = useState<LearningScope>('bot');
  /**
   * 归属用户名（只受记忆 tab 用）。
   *
   * 🔴 刻意不用「输入即请求」：每敲一个字符都发一次 list 会打出一串注定
   * owner_not_found 的请求，而管理员只是在打字。列表只在切换 tab /
   * 点「加载记忆」时拉；预览 / 导入 / 试召回则直接用当前输入值。
   */
  const [ownerInput, setOwnerInput] = useState('');

  // 统计（独立请求：统计挂了不该让导入也用不了）
  const [stats, setStats] = useState<LearningStats | null>(null);
  const [statsErr, setStatsErr] = useState('');

  // 列表
  const [items, setItems] = useState<LearningItemView[]>([]);
  const [total, setTotal] = useState(0);
  const [offset, setOffset] = useState(0);
  const [listLoading, setListLoading] = useState(false);
  const [listMsg, setListMsg] = useState<Msg | null>(null);

  // 导入（文本 → dry-run 预览 → 确认）
  const [text, setText] = useState('');
  const [kind, setKind] = useState<LearningKind>('fact');
  const [preview, setPreview] = useState<LearningImportResult | null>(null);
  const [impMsg, setImpMsg] = useState<Msg | null>(null);
  const [importing, setImporting] = useState(false);

  // 详情 / 删除
  const [detail, setDetail] = useState<LearningDetailView | null>(null);
  const [detailLoadingId, setDetailLoadingId] = useState<number | null>(null);
  const [detailErr, setDetailErr] = useState('');
  const [confirmDelete, setConfirmDelete] = useState<{ id: number; title: string } | null>(null);
  const [busy, setBusy] = useState(false);

  // 试召回
  const [query, setQuery] = useState('');
  const [hits, setHits] = useState<LearningHit[] | null>(null);
  const [searchErr, setSearchErr] = useState('');
  const [searching, setSearching] = useState(false);

  const ownerName = ownerInput.trim();
  const needOwner = tab === 'user';
  /** 知识 tab 恒 knowledge；记忆 tab 用用户选的类别。 */
  const effectiveKind: LearningKind = tab === 'bot' ? 'knowledge' : kind;

  const loadStats = useCallback(async (): Promise<void> => {
    if (botId == null) return;
    try {
      const res = await getLearningStats(botId);
      setStats(res);
      setStatsErr('');
    } catch (e) {
      // 统计是「锦上添花」：失败只把数字变成「—」，不弹错、不挡导入。
      setStats(null);
      setStatsErr(errText(e));
    }
  }, [botId]);

  /**
   * 拉列表。owner 为空且 scope=user 时**不发请求**（那是注定 400 的一次失败）。
   *
   * 注意 loadList 的身份依赖 tab / ownerInput，但只在 botId / tab 变化时被
   * effect 调用 —— ownerInput 变化不自动拉取（理由见 ownerInput 的注释）。
   */
  const loadList = useCallback(async (nextOffset: number): Promise<void> => {
    if (botId == null) return;
    const scope = tab;
    const owner = ownerInput.trim();
    if (scope === 'user' && owner === '') {
      setItems([]);
      setTotal(0);
      setOffset(0);
      return;
    }
    setListLoading(true);
    try {
      const res = await listLearning(botId, {
        scope,
        ownerUsername: scope === 'user' ? owner : '',
        limit: PAGE_SIZE,
        offset: nextOffset,
      });
      setItems(res.items);
      setTotal(res.total);
      setOffset(nextOffset);
      // 只清掉**上一次的错误**：删除成功那句「已删除…」是刚写的，
      // 这里无条件 setListMsg(null) 会把它立刻抹掉（列表是删完才刷新的）。
      setListMsg((prev) => (prev != null && prev.bad ? null : prev));
    } catch (e) {
      setItems([]);
      setTotal(0);
      setListMsg({ text: `列表加载失败：${errText(e)}`, bad: true });
    } finally {
      setListLoading(false);
    }
  }, [botId, tab, ownerInput]);

  useEffect(() => {
    void loadStats();
  }, [loadStats]);

  useEffect(() => {
    // 切 tab / 换机器人 = 换数据集：详情、预览、命中全部作废，避免「看着知识
    // 的详情去删记忆的条目」这类串味。
    setDetail(null);
    setDetailErr('');
    setPreview(null);
    setHits(null);
    setSearchErr('');
    setListMsg(null);
    setOffset(0);
    void loadList(0);
    // loadList 故意不进依赖：它跟着 ownerInput 一起变，进依赖会导致打字触发请求。
  }, [botId, tab]); // eslint-disable-line react-hooks/exhaustive-deps

  /** 任何改变「切块输入」的动作都让预览作废 —— 强制两步不能靠自觉。 */
  function invalidatePreview(): void {
    setPreview(null);
    setImpMsg(null);
  }

  function onPickFile(e: ChangeEvent<HTMLInputElement>): void {
    const picked = e.target.files && e.target.files.length > 0 ? e.target.files[0] : null;
    if (picked == null) return;
    const reader = new FileReader();
    reader.onload = () => {
      const raw = typeof reader.result === 'string' ? reader.result : '';
      setText(raw);
      invalidatePreview();
      setImpMsg({
        text: `已读入 ${picked.name}（${raw.length} 字符），点「预览切块」看它会被切成几条。`,
        bad: false,
      });
    };
    reader.onerror = () => {
      setImpMsg({ text: '文件读取失败：请另存为 UTF-8 的 .md / .txt 再试', bad: true });
    };
    reader.readAsText(picked, 'utf-8');
  }

  /** 组装导入体：scope=bot 时**绝不**带 owner_username（服务端会 400）。 */
  function buildImportBody(dryRun: boolean): LearningImportInput {
    const body: LearningImportInput = {
      scope: tab,
      kind: effectiveKind,
      text,
      dry_run: dryRun,
    };
    if (tab === 'user') body.owner_username = ownerName;
    return body;
  }

  /** 第一步：dry-run 预览。一个字节都不写库。 */
  async function doPreview(): Promise<void> {
    if (botId == null || importing) return;
    if (!previewGate.ok) {
      setImpMsg({ text: previewGate.reason ?? '不能预览', bad: true });
      return;
    }
    setImporting(true);
    setImpMsg(null);
    setPreview(null);
    try {
      const res = await importLearning(botId, buildImportBody(true));
      setPreview(res);
    } catch (e) {
      setImpMsg({ text: `预览失败：${errText(e)}`, bad: true });
    } finally {
      setImporting(false);
    }
  }

  /** 第二步：确认导入（必须已有一次成功的预览，判据在 learningLogic.canImport）。 */
  async function doImport(): Promise<void> {
    if (botId == null || importing) return;
    if (!importGate.ok) {
      setImpMsg({ text: importGate.reason ?? '不能导入', bad: true });
      return;
    }
    setImporting(true);
    setImpMsg(null);
    try {
      const res = await importLearning(botId, buildImportBody(false));
      const outcome = importOutcomeSummary({
        added: res.added,
        duplicates: res.duplicates,
        tooLong: res.too_long,
      });
      setImpMsg({ text: outcome.text, bad: outcome.warn });
      // 预览作废：同一份文本再导一次必须重新看切块结果。
      setPreview(null);
      await loadStats();
      await loadList(offset);
    } catch (e) {
      setImpMsg({ text: `导入失败：${errText(e)}`, bad: true });
    } finally {
      setImporting(false);
    }
  }

  /** 点标题展开 / 收起详情（正文只在这里取，一次一条）。 */
  async function toggleDetail(it: LearningItemView): Promise<void> {
    if (botId == null || busy) return;
    if (detail != null && detail.id === it.id) {
      setDetail(null);
      setDetailErr('');
      return;
    }
    setDetailLoadingId(it.id);
    setDetailErr('');
    try {
      const res = await getLearningItem(botId, it.id);
      setDetail(res);
    } catch (e) {
      setDetail(null);
      setDetailErr(errText(e));
    } finally {
      setDetailLoadingId(null);
    }
  }

  async function doDelete(): Promise<void> {
    const target = confirmDelete;
    setConfirmDelete(null);
    if (botId == null || target == null || busy) return;
    setBusy(true);
    setListMsg(null);
    try {
      await deleteLearningItem(botId, target.id);
      setListMsg({ text: `已删除：${target.title}（运行时不再召回）`, bad: false });
      setDetail(null);
      setDetailErr('');
      // 删掉的是本页最后一条时回退一页：total 已经变小、offset 却没动，
      // 不处理就会停在一个永远空着的页上。
      const nextOffset = items.length === 1 && offset > 0
        ? Math.max(0, offset - PAGE_SIZE)
        : offset;
      await loadStats();
      await loadList(nextOffset);
    } catch (e) {
      setListMsg({ text: `删除失败：${errText(e)}`, bad: true });
    } finally {
      setBusy(false);
    }
  }

  async function doSearch(): Promise<void> {
    if (botId == null || searching) return;
    const q = query.trim();
    if (q === '') {
      setSearchErr('先填一句要试召回的话');
      return;
    }
    setSearching(true);
    setHits(null);
    setSearchErr('');
    try {
      const res = await searchLearning(botId, {
        query: q,
        // 只检索知识；记忆仅在记忆 tab 且填了归属用户时追加（与运行时一致）。
        owner_username: tab === 'user' ? ownerName : '',
      });
      setHits(res.hits);
    } catch (e) {
      setHits(null);
      setSearchErr(errText(e));
    } finally {
      setSearching(false);
    }
  }

  if (botId == null) {
    return (
      <div className="ui-card">
        <div className="ui-form">
          <div className="ui-hint">保存机器人之后才能导入知识与记忆（条目挂在机器人账号上）。</div>
        </div>
      </div>
    );
  }

  // 三个闸门都在 learningLogic（纯函数、有断言），这里只叠加「正在请求中」。
  const previewGate = canPreview({ scope: tab, ownerUsername: ownerInput, text });
  const importGate = canImport({
    scope: tab,
    ownerUsername: ownerInput,
    text,
    previewed: preview != null,
    // 预览成功但切不出块（全空白文档）也要拦：导入只会白跑一次请求。
    chunks: preview == null ? 0 : preview.chunks,
  });
  const canDoPreview = !importing && previewGate.ok;
  const canDoImport = !importing && importGate.ok;
  const ownerReady = canLoadList({ scope: tab, ownerUsername: ownerInput }).ok;

  const previewShown = preview == null ? [] : preview.preview.slice(0, PREVIEW_LIMIT);
  const previewSummary = preview == null
    ? ''
    : splitPreviewSummary({ chunks: preview.chunks, tooLong: preview.too_long });
  const previewWarn = preview == null ? '' : hardSplitWarning({ tooLong: preview.too_long });
  const listHint = tab === 'bot'
    ? '还没有知识条目，先用下面的导入区喂一份文档'
    : `「${ownerName}」还没有记忆条目，先用下面的导入区喂一份文档`;
  const rangeText = pageLabel(total, offset, PAGE_SIZE);
  const searchScopeHint = tab === 'user' && ownerName !== ''
    ? `检索范围：这个机器人的知识 + 「${ownerName}」的记忆（与线上完全相同的 BM25 排序）。`
    : '检索范围：只有这个机器人的知识（记忆仅在填入归属用户时才会被召回）。';

  return (
    <>
      {/* ── 1. 统计 + 2. Tab 切换 ───────────────────────────── */}
      <div className="ui-card">
        <div className="ui-form">
          <div className="bot-persona-head">
            <span className="ui-label">库容量</span>
            {statsErr !== '' && (
              <span className="ui-hint bot-hint-error">统计不可用：{statsErr}</span>
            )}
          </div>
          <div className="bot-learn-stats">
            <div className="bot-learn-stat">
              <div className="bot-learn-stat-num">{statValue(stats, 'bot_items')}</div>
              <div className="bot-learn-stat-label">知识条目</div>
            </div>
            <div className="bot-learn-stat">
              <div className="bot-learn-stat-num">{statValue(stats, 'user_items')}</div>
              <div className="bot-learn-stat-label">记忆条目</div>
            </div>
            <div className="bot-learn-stat">
              <div className="bot-learn-stat-num">{statValue(stats, 'users')}</div>
              <div className="bot-learn-stat-label">有记忆的人数</div>
            </div>
            <div className="bot-learn-stat">
              <div className="bot-learn-stat-num">{deltaValue(stats)}</div>
              <div className="bot-learn-stat-label">近 24h 新增</div>
            </div>
          </div>
          {statsErr !== '' && (
            <div className="ui-hint">
              统计加载失败不影响下面的导入与列表 —— 它们各自独立请求。
            </div>
          )}

          <div className="ui-field">
            <span className="ui-label">条目类型</span>
            <div className="ui-seg">
              <button type="button"
                className={`ui-seg-item ${tab === 'bot' ? 'is-on' : ''}`}
                onClick={() => setTab('bot')}>知识</button>
              <button type="button"
                className={`ui-seg-item ${tab === 'user' ? 'is-on' : ''}`}
                onClick={() => setTab('user')}>记忆</button>
            </div>
            <div className="ui-hint">
              {tab === 'bot'
                ? '知识：对这个机器人对话的所有人都生效（政策、FAQ、设定）。'
                : '记忆：只对下面填的那一个人可见，其他人对话时不会被召回。'}
            </div>
          </div>

          {needOwner && (
            <div className="ui-field">
              <span className="ui-label">归属用户（用户名）</span>
              <div className="bot-header-row">
                <input className="ui-input" value={ownerInput}
                  placeholder="要绑定到哪一个人的用户名"
                  onChange={(e) => { setOwnerInput(e.target.value); invalidatePreview(); }} />
                <button type="button" className="ui-btn ui-btn--ghost"
                  disabled={!ownerReady || listLoading}
                  onClick={() => void loadList(0)}>
                  {listLoading ? '加载中…' : '加载记忆'}
                </button>
              </div>
              <div className="ui-hint">
                记忆条目必然有主：用户名不存在 / 已注销 / 已停用会被服务端拒绝（owner_not_found）。
                未填归属用户时，导入与列表都不可用 —— 不发一次注定失败的请求。
              </div>
            </div>
          )}
        </div>
      </div>

      {/* ── 3. 导入区（两个 tab 共用，scope 跟着 tab 走）────────── */}
      <div className="ui-card">
        <div className="ui-form">
          <div className="bot-persona-head">
            <span className="ui-label">导入{tab === 'bot' ? '知识' : '记忆'}</span>
            <span className="ui-hint">先预览再确认 · dry-run 不写库</span>
          </div>

          <div className="ui-field">
            <span className="ui-label">文档内容</span>
            <textarea className="ui-input" value={text}
              style={{ minHeight: 140 }}
              placeholder={'把整篇文档贴在这里，用 “## 小标题” 分段：\n\n## 营业时间\n工作日 10:00–22:00，节假日 11:00–21:00。'}
              onChange={(e) => { setText(e.target.value); invalidatePreview(); }} />
            <div className="ui-hint">
              共 {text.length} 字符。{SPLIT_RULE_HINT}
            </div>
          </div>

          <div className="ui-field">
            <span className="ui-label">选择文件</span>
            <input id={fileInputId} className="ui-input bot-persona-file" type="file"
              accept=".md,.txt,text/markdown,text/plain"
              onChange={onPickFile} disabled={importing} />
            <div className="ui-hint">
              读取 .md / .txt（UTF-8）后填进上面的文本框，正文不会写到服务器磁盘上 ——
              最终只以加密条目的形式落库。
            </div>
          </div>

          {needOwner && (
            <div className="ui-field">
              <span className="ui-label">记忆类别</span>
              <div className="ui-seg">
                {MEMORY_KIND_OPTIONS.map((k) => (
                  <button key={k.value} type="button"
                    className={`ui-seg-item ${effectiveKind === k.value ? 'is-on' : ''}`}
                    onClick={() => { setKind(k.value as LearningKind); invalidatePreview(); }}>
                    {k.label}
                  </button>
                ))}
              </div>
              <div className="ui-hint">
                事实 = 关于这个人的稳定信息（职业、称呼）；经历 = 某次交互里值得记住的片段；
                关系 = 人与人或人与事的关联。类别只影响展示，不影响召回。
              </div>
            </div>
          )}

          <div className="bot-slot-actions">
            <button type="button" className="ui-btn" disabled={!canDoPreview}
              onClick={() => void doPreview()}>
              {importing ? '处理中…' : '预览切块'}
            </button>
            <button type="button" className="ui-btn ui-btn--primary" disabled={!canDoImport}
              onClick={() => void doImport()}>
              确认导入
            </button>
          </div>
          {preview == null && (
            <div className="ui-hint">
              {previewGate.ok
                ? '先点「预览切块」：它是 dry-run，一个字节都不写库，只告诉你这份文档会被切成几块、每块多少字。切块不符合预期时只能一条条删，所以不允许跳过预览直接导入。'
                : `先满足条件再预览：${previewGate.reason ?? ''}`}
            </div>
          )}
          <MsgLine msg={impMsg} />

          {preview != null && (
            <div className="ui-field">
              <span className="ui-label">切块预览：{previewSummary}</span>
              {previewWarn !== '' && (
                <div className="bot-persona-report bot-persona-report--bad">
                  <div className="bot-persona-line">
                    <span className="bot-persona-code">too_long</span>
                    <span>{previewWarn}</span>
                  </div>
                </div>
              )}
              {previewShown.length > 0 && (
                <div className="bot-persona-sections bot-learn-preview">
                  {previewShown.map((p, i) => (
                    <div className="bot-persona-row" key={`pv-${i}-${p.sha8}`}>
                      <span className="bot-persona-row-title">{p.title || '（无标题 · 按空行分段）'}</span>
                      <span className="ui-hint">{p.chars} 字</span>
                      <span className="bot-persona-code">{p.sha8}</span>
                    </div>
                  ))}
                </div>
              )}
              {preview.preview.length > previewShown.length && (
                <div className="ui-hint">
                  只列出前 {PREVIEW_LIMIT} 块（共 {preview.preview.length} 块）。
                </div>
              )}
              <div className="ui-hint">
                预览里没有正文（刻意的）：它只回标题、字数和摘要前 8 位，
                免得整篇文档经响应体多走一遍。
              </div>
            </div>
          )}
        </div>
      </div>

      {/* ── 4. 列表 + 5. 详情 + 6. 删除 ─────────────────────── */}
      <div className="ui-card">
        <div className="ui-form">
          <div className="bot-persona-head">
            <span className="ui-label">{tab === 'bot' ? '知识条目' : '记忆条目'}</span>
            <span className="ui-hint">{listLoading ? '加载中…' : rangeText}</span>
            <span className="bot-persona-row-actions">
              <button type="button" className="ui-btn ui-btn--ghost"
                disabled={listLoading || !ownerReady}
                onClick={() => void loadList(offset)}>
                刷新
              </button>
            </span>
          </div>

          <MsgLine msg={listMsg} />
          {detailErr !== '' && (
            <div className="ui-hint bot-hint-error">详情加载失败：{detailErr}</div>
          )}

          {detail != null && (
            <div className="ui-field bot-learn-detail">
              <div className="bot-persona-head">
                <span className="ui-title">{detail.title || '（无标题）'}</span>
                <span className="bot-persona-tag">{kindLabel(detail.kind)}</span>
                <span className="bot-persona-tag">
                  {detail.scope === 'user' ? `记忆 · ${detail.owner || '—'}` : '知识 · 所有人可见'}
                </span>
                <span className={`bot-persona-tag ${sourceTagClass(detail.source)}`}>
                  {sourceLabel(detail.source)}
                </span>
                <span className="ui-hint">
                  {detail.chars} 字 · 置信度 {detail.confidence.toFixed(2)}
                </span>
                <span className="bot-persona-row-actions">
                  <button type="button" className="ui-btn ui-btn--ghost"
                    onClick={() => { setDetail(null); setDetailErr(''); }}>收起</button>
                  <button type="button" className="ui-btn ui-btn--danger"
                    disabled={busy}
                    onClick={() => setConfirmDelete({ id: detail.id, title: detail.title })}>
                    删除
                  </button>
                </span>
              </div>
              <div className="bot-learn-body">{detail.body}</div>
              <div className="ui-hint">
                创建 {fmtDateTime(detail.created_at)} · 更新 {fmtDateTime(detail.updated_at)}
                {' · '}最近召回 {fmtDateTime(detail.last_used_at)}（「—」= 从来没被召回）
              </div>
            </div>
          )}

          {!ownerReady ? (
            <div className="ui-empty">记忆必须绑定到某一个人：先在上面填「归属用户」，再加载或导入。</div>
          ) : items.length === 0 ? (
            <div className="ui-empty">{listLoading ? '加载中…' : listHint}</div>
          ) : (
            <>
              <div className="bot-learn-list">
                <div className="bot-learn-row bot-learn-row--head">
                  <span>标题</span><span>归属</span><span>字数</span>
                  <span>来源</span><span>创建时间</span>
                </div>
                {items.map((it) => (
                  <div className="bot-learn-row" key={it.id}>
                    <button type="button" className="bot-learn-title"
                      title="点开看正文"
                      disabled={detailLoadingId === it.id || busy}
                      onClick={() => void toggleDetail(it)}>
                      {detailLoadingId === it.id ? '读取中…' : (it.title || '（无标题）')}
                    </button>
                    <span>{it.owner ? it.owner : '—'}</span>
                    <span>{it.chars} 字</span>
                    <span>
                      <span className={`bot-persona-tag ${sourceTagClass(it.source)}`}>
                        {sourceLabel(it.source)}
                      </span>
                    </span>
                    <span>{fmtDateTime(it.created_at)}</span>
                  </div>
                ))}
              </div>
              <div className="ui-hint">
                来源说明：后台录入 = 管理端写入（单条录入，或上面这个切块导入）；命令行 = 由 CLI 手喂；
                「它自己学的」= 对话抽取管线从聊天里沉淀的条目（不是人喂的 —— 它可能记错，
                要看内容就点开详情，那里的置信度只能作参考）。
              </div>
              {total > PAGE_SIZE && (
                <div className="ui-pager">
                  <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm"
                    disabled={offset <= 0 || listLoading}
                    onClick={() => void loadList(Math.max(0, offset - PAGE_SIZE))}>
                    上一页
                  </button>
                  <span className="ui-pager-info">{rangeText}</span>
                  <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm"
                    disabled={offset + PAGE_SIZE >= total || listLoading}
                    onClick={() => void loadList(offset + PAGE_SIZE)}>
                    下一页
                  </button>
                </div>
              )}
            </>
          )}
        </div>
      </div>

      {/* ── 7. 试召回 ──────────────────────────────────────── */}
      <div className="ui-card">
        <div className="ui-form">
          <div className="bot-persona-head">
            <span className="ui-label">试召回</span>
            <span className="ui-hint">用的是线上同一套 BM25 排序</span>
          </div>
          <div className="ui-field">
            <span className="ui-label">模拟一句用户的话</span>
            <div className="bot-header-row">
              <input className="ui-input" value={query}
                placeholder="例如：你们几点关门"
                onChange={(e) => setQuery(e.target.value)} />
              <button type="button" className="ui-btn"
                disabled={searching || query.trim() === ''}
                onClick={() => void doSearch()}>
                {searching ? '检索中…' : '试召回'}
              </button>
            </div>
            <div className="ui-hint">
              {searchScopeHint}
              这里搜不到 = 线上也搜不到：喂了内容却召不回来，当场就能看出来，不用等真实对话。
            </div>
          </div>
          {searchErr !== '' && <div className="ui-hint bot-hint-error">{searchErr}</div>}
          {hits != null && (
            hits.length === 0 ? (
              <div className="ui-empty">
                没有命中：这段内容不会被召回。换个说法，或者检查条目标题/正文里的用词
                （检索是字面 2-gram，不用同义词）。
              </div>
            ) : (
              <div className="bot-persona-sections">
                {hits.map((h) => (
                  <div className="bot-persona-row bot-learn-hit" key={`hit-${h.id}`}>
                    <div className="bot-learn-hit-head">
                      <span className="bot-persona-tag">{kindLabel(h.kind)}</span>
                      <span className="ui-hint">#{h.id} · 分数 {h.score.toFixed(3)}</span>
                    </div>
                    <div className="bot-learn-body bot-learn-body--hit">{clipText(h.body, HIT_CLIP)}</div>
                  </div>
                ))}
              </div>
            )
          )}
        </div>
      </div>

      <ConfirmDialog
        open={confirmDelete != null}
        danger
        title="删除条目"
        message={
          confirmDelete == null
            ? ''
            : `将删除「${confirmDelete.title}」。删除后运行时不再召回，详情也取不到；`
              + '库里是软删归档，但界面与召回都恢复不了 —— 需要重新导入。不可恢复，请确认。'
        }
        confirmText="删除"
        onCancel={() => setConfirmDelete(null)}
        onConfirm={() => void doDelete()}
      />
    </>
  );
}
