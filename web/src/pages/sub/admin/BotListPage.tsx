// 机器人列表页：头像 + 昵称 + @username；恒定「AI」chip；启用/停用；
// 当前主模型名 + 备用已配数；[编辑] [切换主模型] [启停]。
// 分页沿用 SensitiveWordsPage 的 .ui-pager。
import { useCallback, useEffect, useState } from 'react';
import { useAuth } from '../../../auth';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { Avatar } from '../../../components/Avatar';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import { fmtDateTime } from '../../../format';
import {
  BOT_PRIVACY_NOTICE, disableBot, enableBot, getBot, listBots, switchPrimary,
} from './botApi';
import type { BotView } from './botApi';

const PAGE_SIZE = 20;

export default function BotListPage() {
  const nav = useSubNav();
  const { account } = useAuth();
  const isAdmin = !!account && account.is_admin;

  const [bots, setBots] = useState<BotView[]>([]);
  const [total, setTotal] = useState(0);
  const [page, setPage] = useState(1);
  const [q, setQ] = useState('');
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [feedback, setFeedback] = useState('');
  const [busyId, setBusyId] = useState<number | null>(null);
  const [switchTarget, setSwitchTarget] = useState<BotView | null>(null);
  const [switchSlot, setSwitchSlot] = useState(2);

  const load = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const data = await listBots(page, PAGE_SIZE, q.trim());
      setBots(data.bots);
      setTotal(data.total);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }, [page, q]);

  useEffect(() => { void load(); }, [load]);

  async function toggle(b: BotView): Promise<void> {
    if (busyId != null) return;
    setBusyId(b.id);
    setError('');
    try {
      if (b.enabled) await disableBot(b.id);
      else await enableBot(b.id);
      await load();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusyId(null);
    }
  }

  async function openSwitch(b: BotView): Promise<void> {
    setError('');
    try {
      const full = await getBot(b.id);
      const candidates = full.slots.filter((s) => s.slot !== full.primary_slot && s.enabled && s.model);
      if (candidates.length === 0) {
        setError('该机器人没有可用的备用槽位（请先配置并启用备用模型）');
        return;
      }
      setSwitchTarget(full);
      setSwitchSlot(candidates[0].slot);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }

  async function doSwitch(): Promise<void> {
    if (!switchTarget || busyId != null) return;
    setBusyId(switchTarget.id);
    setError('');
    try {
      await switchPrimary(switchTarget.id, switchSlot);
      setFeedback('主模型已切换（三份配置原样保留）');
      setSwitchTarget(null);
      await load();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusyId(null);
    }
  }

  function primaryModelName(b: BotView): string {
    const s = b.slots.find((x) => x.slot === b.primary_slot);
    return s ? s.model : '未配置';
  }

  function backupCount(b: BotView): string {
    const n = b.slots.filter((s) => s.slot !== b.primary_slot && s.model).length;
    return `${n}/2`;
  }

  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE));

  return (
    <SubPage title="机器人" onBack={nav.pop}
      right={isAdmin ? (
        <button type="button" className="ui-btn ui-btn--primary ui-btn--sm"
          onClick={() => nav.push('admin_bot_edit')}>+ 新建</button>
      ) : undefined}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
      {feedback && <div className="banner sub-banner" data-kind="info">{feedback}</div>}

      <div className="ui-filter">
        <input className="ui-input" value={q}
          onChange={(e) => { setQ(e.target.value); setPage(1); }}
          placeholder="搜索昵称 / 用户名" autoComplete="off" />
      </div>

      <div className="ui-sec">
        <span className="ui-sec-title">全部机器人</span>
        <span className="ui-sec-note">共 {total} 个</span>
      </div>
      <div className="ui-card">
        {loading ? (
          <div className="ui-empty">加载中…</div>
        ) : bots.length === 0 ? (
          <div className="ui-empty">还没有机器人，点右上角「+ 新建」创建</div>
        ) : (
          bots.map((b) => (
            <div className="bot-list-row" key={b.id}>
              <div className="bot-list-head">
                <span className="ui-ava">
                  <Avatar objectKey={b.avatar_object} name={b.nickname || b.username} size={44} />
                </span>
                <span className="ui-main">
                  <span className="ui-title">{b.nickname || b.username}</span>
                  <span className="ui-sub">@{b.username}</span>
                </span>
                <span className="bot-ai-chip">AI</span>
                <span className="ui-chip" data-tone={b.enabled ? 'green' : 'gray'}>
                  {b.enabled ? '启用' : '停用'}
                </span>
              </div>
              <div className="bot-list-meta">
                <span>主模型 {primaryModelName(b)}</span>
                <span>备用 {backupCount(b)} 已配</span>
                <span>更新于 {fmtDateTime(b.updated_at)}</span>
              </div>
              {isAdmin && (
                <div className="ui-actions bot-list-actions">
                  <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm"
                    onClick={() => nav.push('admin_bot_edit', { bot_id: String(b.id) })}>编辑</button>
                  <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm"
                    disabled={busyId != null} onClick={() => void openSwitch(b)}>切换主模型</button>
                  <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm"
                    disabled={busyId != null} onClick={() => void toggle(b)}>
                    {b.enabled ? '停用' : '启用'}</button>
                </div>
              )}
            </div>
          ))
        )}
      </div>

      {totalPages > 1 && (
        <div className="ui-pager">
          <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm"
            disabled={page <= 1} onClick={() => setPage((p) => p - 1)}>上一页</button>
          <span className="ui-pager-info">{page} / {totalPages}</span>
          <button type="button" className="ui-btn ui-btn--ghost ui-btn--sm"
            disabled={page >= totalPages} onClick={() => setPage((p) => p + 1)}>下一页</button>
        </div>
      )}

      <div className="bot-warn">{BOT_PRIVACY_NOTICE}</div>
      <div className="ui-foot">机器人为服务端内置账号，永不登录；配置变更全部留痕审计</div>

      <ConfirmDialog
        open={switchTarget != null}
        title="切换主模型"
        message="只切换主模型指针，三份配置原样保留、无需重填；原主自动降为备用。可反复互切。"
        onCancel={() => setSwitchTarget(null)}
        onConfirm={() => void doSwitch()}
      >
        {switchTarget && (
          <div className="ui-field">
            <span className="ui-label">选择新的主模型槽位</span>
            <div className="ui-seg">
              {switchTarget.slots
                .filter((s) => s.slot !== switchTarget.primary_slot && s.enabled && s.model)
                .map((s) => (
                  <button key={s.slot} type="button"
                    className={`ui-seg-item ${switchSlot === s.slot ? 'is-on' : ''}`}
                    onClick={() => setSwitchSlot(s.slot)}>
                    模型 {s.slot} · {s.model}
                  </button>
                ))}
            </div>
          </div>
        )}
      </ConfirmDialog>
    </SubPage>
  );
}
