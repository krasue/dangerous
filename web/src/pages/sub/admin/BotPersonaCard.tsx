// v0.47.0 / P1：机器人「角色卡」分区（BotEditPage 的 E 分区，插在运行策略之后）。
//
// 设计 §3 / §4。这个组件的核心不是表单，而是**预览**：
//
//   上传 → 后端解析 → 这里展示「这张卡会变成什么」（哪些分区进 prompt、
//   每段多少字、有没有命中越狱规则、错在哪一行）→ 管理员确认 → 才入库。
//
// 为什么不直接上传就入库：入库意味着正文被加密落库、账号上多一份人设。
// 而一张卡完全可能「看起来像人设、实际是越狱指令」，或者「写了 8 个分区，
// 其中 5 个根本不在白名单里、永远不会生效」。管理员必须在**明文还没落库**时
// 看到这些事实。
//
// D13 约束：沿用 .ui-* / ConfirmDialog；不新增依赖；不用 ES2020+ 内置 API；
// id 一律走 uuid.ts 的 newId()；输入框字号 ≥16px（.ui-input 已是 16px）。
import { useCallback, useEffect, useState } from 'react';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import { newId } from '../../../uuid';
import {
  activatePersona, canImportPersona, deletePersona, exportPersona, importPersona,
  listPersonas, personaRatingLabel, personaRuleLabel, previewPersona, PersonaRequestError,
} from './botApi';
import type {
  PersonaErrorView, PersonaPreviewView, PersonaRecord, PersonaScanHit,
  PersonaSectionView, PersonaWarningView,
} from './botApi';

interface Props {
  /** null = 新建机器人，还没落库，不能上传角色卡。 */
  botId: number | null;
}

// 🔴 为什么没有 onChanged 回调：本组件曾经在入库 / 启用 / 删除后通知父组件
// 「重拉机器人」，而父组件的 load() 会**整份覆盖** A/B/C 三个分区的本地表单
// 状态 —— 管理员在别处改了一半还没保存的内容会被静默抹掉。
// 「哪一张卡正在生效」这件事不需要父组件参与：列表里的 is_active 就是权威值，
// 直接在本地推导即可。这条链路上少一次跨组件重载，就少一次静默丢数据。

function sectionSummary(sections: PersonaSectionView[]): string {
  let chars = 0;
  for (const s of sections) chars += s.chars;
  return `${sections.length} 段 · ${chars} 字`;
}

export default function BotPersonaCard({ botId }: Props) {
  // input 的 id 必须唯一（同一页面可能有多个实例），走 uuid.ts 而不是硬编码。
  const [fileInputId] = useState<string>(() => 'persona-file-' + newId());

  const [items, setItems] = useState<PersonaRecord[] | null>(null);
  const [listErr, setListErr] = useState('');
  const [file, setFile] = useState<File | null>(null);
  const [preview, setPreview] = useState<PersonaPreviewView | null>(null);
  const [errors, setErrors] = useState<PersonaErrorView[]>([]);
  const [scanAck, setScanAck] = useState(false);
  const [msg, setMsg] = useState('');
  const [busy, setBusy] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState<PersonaRecord | null>(null);

  const load = useCallback(async () => {
    if (botId == null) {
      setItems([]);
      return;
    }
    try {
      const res = await listPersonas(botId);
      setItems(res.personas);
      setListErr('');
    } catch (e) {
      setItems([]);
      setListErr(e instanceof Error ? e.message : String(e));
    }
  }, [botId]);

  useEffect(() => { void load(); }, [load]);

  function resetPreview(): void {
    setPreview(null);
    setErrors([]);
    setScanAck(false);
    setMsg('');
  }

  function onPick(e: React.ChangeEvent<HTMLInputElement>): void {
    const picked = e.target.files && e.target.files.length > 0 ? e.target.files[0] : null;
    setFile(picked);
    resetPreview();
  }

  /** 只解析不入库：拿到分区清单 / 字数 / 命中 / 逐条错误。 */
  async function doPreview(): Promise<void> {
    if (botId == null || file == null || busy) return;
    setBusy(true);
    setMsg('');
    try {
      const view = await previewPersona(botId, file);
      setPreview(view);
      setErrors(view.errors);
      setScanAck(false);
    } catch (e) {
      // 预览接口本身按约定总回 200；走到这里说明是 413 / 415 / 网络这类
      // 连解析都没开始的失败 —— 原文必须展示出来，不能吞成「失败」。
      setPreview(null);
      setErrors([]);
      setMsg(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  async function doImport(activate: boolean): Promise<void> {
    if (botId == null || file == null || busy || preview == null) return;
    setBusy(true);
    setMsg('');
    try {
      const res = await importPersona(botId, file, { activate, scanAck });
      setMsg(
        activate
          ? `已保存并启用：${res.persona.title} v${res.persona.card_version}`
          : `已保存（未启用）：${res.persona.title} v${res.persona.card_version}`,
      );
      // 保留 file 不清空：<input type="file"> 是非受控组件，清 state 不会清显示，
      // 结果是「框里还显示着文件名、按钮却变灰」——看起来像功能坏了。
      setPreview(null);
      setErrors([]);
      setScanAck(false);
      await load();
    } catch (e) {
      if (e instanceof PersonaRequestError) {
        // 422 会带整份 preview：逐条展示字段级错误 / 命中，而不是一句「导入失败」。
        if (e.preview) {
          setPreview(e.preview);
          setErrors(e.preview.errors);
        }
        setMsg(e.message);
      } else {
        setMsg(e instanceof Error ? e.message : String(e));
      }
    } finally {
      setBusy(false);
    }
  }

  async function doActivate(id: number): Promise<void> {
    if (botId == null || busy) return;
    setBusy(true);
    setMsg('');
    try {
      await activatePersona(botId, id);
      setMsg('已启用该角色卡');
      await load();
    } catch (e) {
      setMsg(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  async function doDelete(rec: PersonaRecord): Promise<void> {
    if (botId == null || busy) return;
    setBusy(true);
    setMsg('');
    try {
      await deletePersona(botId, rec.id);
      setMsg(`已删除：${rec.title} v${rec.card_version}`);
      await load();
    } catch (e) {
      setMsg(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  async function doExport(rec: PersonaRecord): Promise<void> {
    if (botId == null || busy) return;
    setBusy(true);
    setMsg('');
    try {
      await exportPersona(botId, rec);
      setMsg(`已导出 persona-${rec.slug}-v${rec.card_version}.md`);
    } catch (e) {
      setMsg(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  if (botId == null) {
    return (
      <div className="ui-card">
        <div className="ui-form">
          <div className="ui-hint">保存机器人之后才能上传角色卡（角色卡挂在机器人账号上）。</div>
        </div>
      </div>
    );
  }

  const requiresAck = preview != null && preview.requires_scan_ack;
  // 判据在 botApi.canImportPersona 里（纯函数，有自测覆盖），这里只叠加 busy。
  const canImport = canImportPersona(preview, scanAck) && !busy;

  return (
    <>
      <div className="ui-card">
        <div className="ui-form">
          <div className="ui-field">
            <span className="ui-label">角色卡文件</span>
            <input
              id={fileInputId}
              className="ui-input bot-persona-file"
              type="file"
              accept=".md,text/markdown"
              onChange={onPick}
              disabled={busy}
            />
            <div className="ui-hint">
              只接受 UTF-8 的 .md（≤ 64 KiB）。上传后先解析成预览，确认之后才加密入库；
              原始文件不会写到服务器磁盘上。
            </div>
          </div>

          <div className="bot-slot-actions">
            <button type="button" className="ui-btn" disabled={file == null || busy}
              onClick={() => void doPreview()}>
              {busy ? '处理中…' : '解析预览'}
            </button>
            <button type="button" className="ui-btn ui-btn--primary" disabled={!canImport}
              onClick={() => void doImport(true)}>
              保存并启用
            </button>
            <button type="button" className="ui-btn" disabled={!canImport}
              onClick={() => void doImport(false)}>
              仅保存（不启用）
            </button>
          </div>
          {preview == null && (
            <div className="ui-hint">
              先点「解析预览」：它会告诉你哪些分区会进人设、每段多少字、有没有命中危险规则。
            </div>
          )}
          {msg && <div className="ui-hint bot-persona-msg">{msg}</div>}
        </div>
      </div>

      {preview != null && (
        <div className="ui-card bot-persona-preview">
          <div className="ui-form">
            <div className="bot-persona-head">
              <span className="ui-title">{preview.name || '（无名）'}</span>
              <span className="ui-hint">v{preview.version}</span>
              <span className="ui-hint">slug: {preview.slug || '（缺）'}</span>
              <span className="ui-hint">{personaRatingLabel(preview.content_rating)}</span>
              {preview.degraded && (
                <span className="bot-persona-tag bot-persona-tag--warn">
                  无 front-matter · 按纯文本人设
                </span>
              )}
            </div>

            {/* 分区清单：进 prompt 的 / 不进 prompt 的分两栏摆出来 */}
            <div className="ui-field">
              <span className="ui-label">
                进人设的分区（{sectionSummary(preview.prompt_sections)}）
              </span>
              {preview.prompt_sections.length === 0 ? (
                <div className="ui-hint">没有任何白名单分区会进人设。</div>
              ) : (
                <div className="bot-persona-sections">
                  {preview.prompt_sections.map((s) => (
                    <div className="bot-persona-row" key={'ps-' + s.title}>
                      <span className="bot-persona-row-title">{s.title}</span>
                      <span className="ui-hint">{s.chars} 字</span>
                      <span className={`bot-persona-tag ${s.in_prompt ? 'is-on' : ''}`}>
                        {s.in_prompt ? '进 prompt' : '不进 prompt'}
                      </span>
                    </div>
                  ))}
                </div>
              )}
              <div className="ui-hint">
                prompt 占用 {preview.prompt_chars} / {preview.prompt_budget} 字
                {preview.over_budget ? '（超出预算，低优先级分区会被裁掉）' : ''}
              </div>
            </div>

            {preview.unknown_sections.length > 0 && (
              <div className="ui-field">
                <span className="ui-label">
                  不会生效的分区（{preview.unknown_sections.length} 段）
                </span>
                <div className="bot-persona-sections">
                  {preview.unknown_sections.map((s) => (
                    <div className="bot-persona-row" key={'us-' + s.title}>
                      <span className="bot-persona-row-title">{s.title}</span>
                      <span className="ui-hint">{s.chars} 字</span>
                      <span className="bot-persona-tag bot-persona-tag--warn">未知标题 · 不进 prompt</span>
                    </div>
                  ))}
                </div>
                <div className="ui-hint">
                  只有白名单标题（身份 / 性格 / 说话风格 / 口头禅 / 世界观 / 禁忌 / 示例对话 …）
                  会进人设。写别的标题里等于没写 —— 这是刻意的：否则「补充说明」里能塞越狱指令。
                </div>
              </div>
            )}

            {preview.scan_hits.length > 0 && (
              <div className="ui-field">
                <span className="ui-label">危险内容命中（{preview.scan_hits.length} 处）</span>
                <div className="bot-persona-sections">
                  {preview.scan_hits.map((h: PersonaScanHit, i: number) => (
                    <div className="bot-persona-row" key={'hit-' + i}>
                      <span className={`bot-persona-tag ${h.level === 'block' ? 'bot-persona-tag--bad' : 'bot-persona-tag--warn'}`}>
                        {h.level === 'block' ? '阻断' : '需确认'}
                      </span>
                      <span className="bot-persona-row-title">{personaRuleLabel(h.rule_id)}</span>
                      <span className="ui-hint">第 {h.offset + 1} 字起 · 长 {h.length}</span>
                    </div>
                  ))}
                </div>
                <div className="ui-hint">
                  出于安全考虑这里只给位置，不显示命中原文。
                </div>
              </div>
            )}

            {preview.warnings.length > 0 && (
              <div className="ui-field">
                <span className="ui-label">提示（{preview.warnings.length} 条，不影响导入）</span>
                <div className="bot-persona-report">
                  {preview.warnings.map((w: PersonaWarningView, i: number) => (
                    <div className="bot-persona-line" key={'w-' + i}>
                      <span className="bot-persona-code">{w.kind}</span>
                      <span>
                        {w.field ? `${w.field}${w.line ? `（第 ${w.line} 行）` : ''}：` : ''}
                        {w.message}
                      </span>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {errors.length > 0 && (
              <div className="ui-field">
                <span className="ui-label">必须修正（{errors.length} 条）</span>
                <div className="bot-persona-report bot-persona-report--bad">
                  {errors.map((e: PersonaErrorView, i: number) => (
                    <div className="bot-persona-line" key={'e-' + i}>
                      <span className="bot-persona-code">{e.code}</span>
                      <span>
                        {e.field ? `${e.field}${e.line ? `（第 ${e.line} 行）` : ''}：` : ''}
                        {e.message}
                      </span>
                    </div>
                  ))}
                </div>
                <div className="ui-hint">
                  逐条修好再上传。字段级问题（缺 name、version 不是整数、评级取值不对…）
                  都会点名到字段与行号。
                </div>
              </div>
            )}

            {requiresAck && (
              <label className="bot-check">
                <input type="checkbox" checked={scanAck}
                  onChange={(e) => setScanAck(e.target.checked)} />
                我已核对上面的「需确认」命中，确认这张卡是正当的角色设定
                （未勾选时无法保存或启用）
              </label>
            )}
          </div>
        </div>
      )}

      <div className="ui-card">
        <div className="ui-form">
          <div className="bot-persona-head">
            <span className="ui-label">已保存的角色卡</span>
            {!items?.some((r) => r.is_active) && (
              <span className="ui-hint">当前没有生效的角色卡（机器人按旧版本行为运行）</span>
            )}
          </div>
          {listErr && <div className="ui-hint bot-hint-error">列表加载失败：{listErr}</div>}
          {items == null ? (
            <div className="ui-empty">加载中…</div>
          ) : items.length === 0 ? (
            <div className="ui-empty">还没有角色卡。上传一份 .md 开始。</div>
          ) : (
            <div className="bot-persona-sections">
              {items.map((rec) => {
                const active = rec.is_active;
                return (
                  <div className="bot-persona-row bot-persona-row--saved" key={'rec-' + rec.id}>
                    <span className="bot-persona-row-title">{rec.title}</span>
                    <span className="ui-hint">v{rec.card_version}</span>
                    <span className="ui-hint">{personaRatingLabel(rec.content_rating)}</span>
                    <span className="ui-hint">{Math.ceil(rec.byte_size / 1024)} KB</span>
                    {active ? (
                      <span className="bot-persona-tag is-on">当前生效</span>
                    ) : (
                      <span className="bot-persona-tag">未启用</span>
                    )}
                    {rec.scan_hits.length > 0 && (
                      <span className="bot-persona-tag bot-persona-tag--warn">
                        {rec.scan_hits.length} 处命中
                      </span>
                    )}
                    <span className="bot-persona-row-actions">
                      <button type="button" className="ui-btn ui-btn--ghost"
                        disabled={busy || active} onClick={() => void doActivate(rec.id)}>
                        启用
                      </button>
                      <button type="button" className="ui-btn ui-btn--ghost"
                        disabled={busy} onClick={() => void doExport(rec)}>
                        导出
                      </button>
                      <button type="button" className="ui-btn ui-btn--danger"
                        disabled={busy} onClick={() => setConfirmDelete(rec)}>
                        删除
                      </button>
                    </span>
                  </div>
                );
              })}
            </div>
          )}
        </div>
      </div>

      <ConfirmDialog
        open={confirmDelete != null}
        danger
        title="删除角色卡"
        message={
          confirmDelete == null
            ? ''
            : `将删除「${confirmDelete.title} v${confirmDelete.card_version}」。`
              + '若它正在生效，机器人会立刻回到「没有人设」的状态（与旧版本一致）。'
              + '删除是软删，历史仍在库里可追溯。'
        }
        onCancel={() => setConfirmDelete(null)}
        onConfirm={() => {
          const rec = confirmDelete;
          setConfirmDelete(null);
          if (rec != null) void doDelete(rec);
        }}
      />
    </>
  );
}
