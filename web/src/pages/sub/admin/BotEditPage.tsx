// 新建 / 编辑机器人页（PRD §7.3，自上而下 5 分区）。
// D2：切换主模型只改指针 —— 三张卡片的所有输入值一个都不清空、不重填。
// D13：沿用 .ui-* / SubPage / ConfirmDialog；宽屏限宽由 .sub-inner 保证；
// 全屏覆盖层走 ConfirmDialog 自带的 createPortal(..., document.body)。
import { useCallback, useEffect, useState } from 'react';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import BotModelSlotCard from './BotModelSlotCard';
import BotPersonaCard from './BotPersonaCard';
import {
  BOT_PRIVACY_NOTICE,
  callOutcomeLabel, createBot, deleteBot, deleteSlot, disableBot, emptySlotInput, enableBot, getBot,
  getBotSettings, listBotCalls, patchBotSettings, slotToInput, switchPrimary, testConnection,
  updateBot, upsertSlot, validateBotUsername,
} from './botApi';
import type {
  BotCallView, BotCreate, BotPatch, BotSettingsView, BotView, SlotInput, SlotView, TestResult,
} from './botApi';
import { fmtDateTime } from '../../../format';

const SLOTS = [1, 2, 3];

interface ProfileForm {
  context_turns: string;
  timeout_ms: string;
  rate_per_min: string;
  room_rate_per_min: string;
  max_triggers: string;
  fallback_mode: 'silent' | 'message';
  fallback_text: string;
}

// v2 / §11：默认 0 = 不读历史、只带本次触发消息（产品隐私最小化选择，
// 与密码学能力无关）；管理员可配 1..50 带最近 N 条同会话文本。
const EMPTY_PROFILE: ProfileForm = {
  context_turns: '0', timeout_ms: '30000', rate_per_min: '10',
  room_rate_per_min: '20', max_triggers: '1',
  fallback_mode: 'silent', fallback_text: '',
};

function toNumber(v: string): number | undefined {
  if (v.trim() === '') return undefined;
  const n = Number(v);
  return Number.isFinite(n) ? n : undefined;
}

export default function BotEditPage() {
  const nav = useSubNav();
  const botIdParam = nav.current?.params?.bot_id;
  const botId: number | null = botIdParam ? Number(botIdParam) : null;
  const isNew = botId == null;

  const [loading, setLoading] = useState(!isNew);
  const [error, setError] = useState('');
  const [feedback, setFeedback] = useState('');
  const [busy, setBusy] = useState(false);

  // A 基础资料
  const [username, setUsername] = useState('');
  const [nickname, setNickname] = useState('');
  const [gender, setGender] = useState<string>('');
  const [avatarObject, setAvatarObject] = useState('');

  // B 三模型卡片：父组件统一持有输入值，互切主模型绝不清空。
  const [views, setViews] = useState<Record<number, SlotView | null>>({ 1: null, 2: null, 3: null });
  const [inputs, setInputs] = useState<Record<number, SlotInput>>({
    1: emptySlotInput(), 2: emptySlotInput(), 3: emptySlotInput(),
  });
  const [primarySlot, setPrimarySlot] = useState(1);

  // C 运行策略
  const [enabled, setEnabled] = useState(true);
  const [failoverEnabled, setFailoverEnabled] = useState(true);
  const [profile, setProfile] = useState<ProfileForm>(EMPTY_PROFILE);

  // D 测试连接（由卡片内部结果行展示，这里只做转发）
  const [settings, setSettings] = useState<BotSettingsView | null>(null);


  // 二次确认
  const [confirmPrimary, setConfirmPrimary] = useState<number | null>(null);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [confirmClear, setConfirmClear] = useState<number | null>(null);
  const [deleteConfirmName, setDeleteConfirmName] = useState('');

  // 最近调用（只读、可折叠、失败不打断主表单）
  const [calls, setCalls] = useState<BotCallView[] | null>(null);
  const [callsErr, setCallsErr] = useState('');
  const [callsOpen, setCallsOpen] = useState(false);

  // BUG-03：用户名 @ 提及字符集即时校验（与后端同一份终止符集合）
  const usernameWarn = isNew ? validateBotUsername(username) : '';

  const load = useCallback(async () => {
    if (isNew) return;
    setLoading(true);
    setError('');
    try {
      const b: BotView = await getBot(botId);
      setUsername(b.username);
      setNickname(b.nickname);
      setGender(b.gender == null ? '' : String(b.gender));
      setAvatarObject(b.avatar_object ?? '');
      setPrimarySlot(b.primary_slot);
      setEnabled(b.enabled);
      setFailoverEnabled(b.failover_enabled);
      setProfile({
        context_turns: String(b.context_turns), timeout_ms: String(b.timeout_ms),
        rate_per_min: String(b.rate_per_min), room_rate_per_min: String(b.room_rate_per_min),
        max_triggers: String(b.max_triggers), fallback_mode: b.fallback_mode,
        fallback_text: b.fallback_text,
      });
      const nextViews: Record<number, SlotView | null> = { 1: null, 2: null, 3: null };
      const nextInputs: Record<number, SlotInput> = {
        1: emptySlotInput(), 2: emptySlotInput(), 3: emptySlotInput(),
      };
      for (const s of b.slots) {
        nextViews[s.slot] = s;
        nextInputs[s.slot] = slotToInput(s);
      }
      setViews(nextViews);
      setInputs(nextInputs);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }, [botId, isNew]);

  useEffect(() => { void load(); }, [load]);
  useEffect(() => {
    void getBotSettings().then(setSettings).catch(() => setSettings(null));
  }, []);

  function patchProfile(p: Partial<ProfileForm>): void {
    setProfile((prev) => ({ ...prev, ...p }));
  }

  /** 拉「最近调用」：只读、零正文。失败只在折叠区内提示，绝不影响主表单。 */
  const loadCalls = useCallback(async () => {
    if (botId == null) return;
    try {
      const res = await listBotCalls(botId, 20);
      setCalls(res.calls);
      setCallsErr('');
    } catch (e) {
      setCalls([]);
      setCallsErr(e instanceof Error ? e.message : String(e));
    }
  }, [botId]);

  function toggleCalls(): void {
    const next = !callsOpen;
    setCallsOpen(next);
    if (next && calls == null) void loadCalls();
  }

  function setSlotInput(slot: number, next: SlotInput): void {
    setInputs((prev) => ({ ...prev, [slot]: next }));
  }

  function validateSlot1(): string {
    const s = inputs[1];
    if (!s || !s.base_url.trim() || !s.model.trim()) return '模型 1 为必填项：请填写 Base URL 与模型名';
    return '';
  }

  /** 保存：新建走 createBot，编辑走 updateBot + 逐槽 upsertSlot。 */
  async function save(): Promise<void> {
    if (busy) return;
    const slotErr = validateSlot1();
    if (slotErr) { setError(slotErr); return; }
    if (isNew && !username.trim()) { setError('请填写用户名'); return; }
    if (isNew && usernameWarn) { setError(usernameWarn); return; }
    if (!nickname.trim()) { setError('请填写昵称'); return; }
    setBusy(true);
    setError('');
    setFeedback('');
    try {
      const numeric = {
        context_turns: toNumber(profile.context_turns),
        timeout_ms: toNumber(profile.timeout_ms),
        rate_per_min: toNumber(profile.rate_per_min),
        room_rate_per_min: toNumber(profile.room_rate_per_min),
        max_triggers: toNumber(profile.max_triggers),
      };
      if (isNew) {
        const slotsToCreate = SLOTS
          .filter((n) => inputs[n] && inputs[n].base_url.trim() && inputs[n].model.trim())
          .map((n) => ({ slot: n, ...inputs[n] }));
        const body: BotCreate = {
          username: username.trim(), nickname: nickname.trim(),
          gender: gender === '' ? null : Number(gender),
          avatar_object: avatarObject.trim() || null,
          primary_slot: primarySlot, slots: slotsToCreate,
          enabled, failover_enabled: failoverEnabled,
          ...numeric, fallback_mode: profile.fallback_mode,
          fallback_text: profile.fallback_text,
        };
        const created = await createBot(body);
        setFeedback('机器人已创建');
        nav.push('admin_bot_edit', { bot_id: String(created.id) });
        return;
      }
      const patchBody: BotPatch = {
        nickname: nickname.trim(),
        enabled, failover_enabled: failoverEnabled,
        ...numeric, fallback_mode: profile.fallback_mode,
        fallback_text: profile.fallback_text,
      };
      await updateBot(botId, patchBody);
      for (const n of SLOTS) {
        const s = inputs[n];
        if (views[n] && s) {
          await upsertSlot(botId, n, s);
        } else if (!views[n] && s && s.base_url.trim() && s.model.trim()) {
          await upsertSlot(botId, n, s);
        }
      }
      setFeedback('已保存');
      await load();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  /** D2 手动互切：只改指针，三卡输入值一个都不清空。 */
  async function doSwitchPrimary(slot: number): Promise<void> {
    if (botId == null || busy) return;
    setBusy(true);
    setError('');
    try {
      const res = await switchPrimary(botId, slot);
      setPrimarySlot(res.primary_slot);
      setFeedback(`已把模型 ${slot} 设为主模型（三份配置原样保留）`);
      // 刻意不重新拉取 views/inputs —— 只重拉主指针，零字段重填。
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  async function doClearKey(slot: number): Promise<void> {
    if (botId == null || busy) return;
    setBusy(true);
    setError('');
    try {
      const s = inputs[slot];
      await upsertSlot(botId, slot, { ...s, clear_key: true, api_key: '', headers: [] });
      setFeedback(`模型 ${slot} 的凭据已清除`);
      await load();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  async function doDeleteSlot(slot: number): Promise<void> {
    if (botId == null || busy) return;
    setBusy(true);
    setError('');
    try {
      await deleteSlot(botId, slot);
      setViews((prev) => ({ ...prev, [slot]: null }));
      setInputs((prev) => ({ ...prev, [slot]: emptySlotInput() }));
      setFeedback(`模型 ${slot} 已删除`);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  async function doDeleteBot(confirmUsername: string): Promise<void> {
    if (botId == null || busy) return;
    setBusy(true);
    setError('');
    try {
      await deleteBot(botId, confirmUsername);
      nav.pop();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  async function doTest(slot: number): Promise<TestResult> {
    if (botId == null) {
      return {
        ok: false, http_status: 0, elapsed_ms: 0, model_echo: '',
        error_class: 'not_saved', message: '请先保存机器人后再测试连接',
      };
    }
    return testConnection(botId, slot);
  }

  async function toggleEnabled(): Promise<void> {
    if (botId == null || busy) return;
    setBusy(true);
    setError('');
    try {
      if (enabled) await disableBot(botId);
      else await enableBot(botId);
      setEnabled(!enabled);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  async function toggleDirectChat(): Promise<void> {
    if (!settings || busy) return;
    setBusy(true);
    setError('');
    try {
      const next = await patchBotSettings({ direct_chat_enabled: !settings.direct_chat_enabled });
      setSettings(next);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <SubPage title={isNew ? '新建机器人' : '编辑机器人'} onBack={nav.pop}>
      {error && <div className="banner sub-banner" data-kind="error">{error}</div>}
      {feedback && <div className="banner sub-banner" data-kind="info">{feedback}</div>}
      {loading && <div className="ui-empty">加载中…</div>}

      {!loading && (
        <>
          {/* A 基础资料 */}
          <div className="ui-sec"><span className="ui-sec-title">基础资料</span>
            <span className="ui-sec-note">与真人同构 · 身份体系不同</span></div>
          <div className="ui-card">
            <div className="ui-form">
              <div className="bot-identity">
                <span className="ui-chip" data-tone="blue">AI · 不可关闭</span>
                <span className="ui-hint">机器人永不登录、无密码、不走审批；前端恒定展示 AI 标识。</span>
              </div>
              <label className="ui-field">
                <span className="ui-label">用户名（@ 精确点名用，唯一）</span>
                <input className="ui-input" value={username} disabled={!isNew}
                  onChange={(e) => setUsername(e.target.value)}
                  placeholder="例如 assistant" maxLength={32}
                  autoComplete="off" autoCapitalize="none" spellCheck={false} />
                {usernameWarn ? (
                  <div className="ui-hint bot-hint-error">{usernameWarn}</div>
                ) : (
                  <div className="ui-hint">只能使用字母 / 数字 / 下划线 / 连字符 / 中文；含标点或空格会导致 @ 提及被截断。</div>
                )}
              </label>
              <label className="ui-field">
                <span className="ui-label">昵称</span>
                <input className="ui-input" value={nickname}
                  onChange={(e) => setNickname(e.target.value)}
                  placeholder="例如 小助手" maxLength={32} autoComplete="off" />
              </label>
              <div className="ui-field">
                <span className="ui-label">性别（仅展示）</span>
                <div className="ui-seg">
                  {[{ v: '', l: '未设置' }, { v: '0', l: '未知' }, { v: '1', l: '男' }, { v: '2', l: '女' }].map((g) => (
                    <button key={g.v} type="button"
                      className={`ui-seg-item ${gender === g.v ? 'is-on' : ''}`}
                      onClick={() => setGender(g.v)}>{g.l}</button>
                  ))}
                </div>
              </div>
              <label className="ui-field">
                <span className="ui-label">头像对象键（可选）</span>
                <input className="ui-input" value={avatarObject}
                  onChange={(e) => setAvatarObject(e.target.value)}
                  placeholder="留空用默认机器人占位图" autoComplete="off" />
              </label>
              <div className="bot-warn">{BOT_PRIVACY_NOTICE}</div>
            </div>
          </div>

          {/* B AI 模型配置 */}
          <div className="ui-sec"><span className="ui-sec-title">AI 模型配置</span>
            <span className="ui-sec-note">槽 1 必填 · 可反复互切、零字段重填</span></div>
          {SLOTS.map((n) => (
            <BotModelSlotCard
              key={n}
              slot={n}
              primarySlot={primarySlot}
              view={views[n]}
              value={inputs[n]}
              onChange={(next) => setSlotInput(n, next)}
              botId={botId}
              onTest={doTest}
              onSetPrimary={(s) => setConfirmPrimary(s)}
              onClearKey={(s) => setConfirmClear(s)}
              onDeleteSlot={(s) => void doDeleteSlot(s)}
              busy={busy}
            />
          ))}

          {/* C 运行策略 */}
          <div className="ui-sec"><span className="ui-sec-title">运行策略</span></div>
          <div className="ui-card">
            <div className="ui-form">
              <div className="ui-field">
                <span className="ui-label">触发方式</span>
                <div className="ui-hint">P0 仅群聊 @&lt;机器人用户名&gt; 精确点名；机器人之间不互相触发；单条消息默认最多触发 1 个。</div>
              </div>
              <div className="bot-slot-num-row">
                <label className="ui-field"><span className="ui-label">上下文条数（0–50）</span>
                  <input className="ui-input" type="number" min="0" max="50"
                    value={profile.context_turns} onChange={(e) => patchProfile({ context_turns: e.target.value })} />
                  <div className="ui-hint">默认 0 = 不读历史，只带本次提问；填 1–50 才带最近 N 条同会话文本。这是产品隐私最小化选择，与密码学能力无关。</div>
                </label>
                <label className="ui-field"><span className="ui-label">超时(ms)</span>
                  <input className="ui-input" type="number" min="1000" max="120000"
                    value={profile.timeout_ms} onChange={(e) => patchProfile({ timeout_ms: e.target.value })} /></label>
                <label className="ui-field"><span className="ui-label">频率(次/分)</span>
                  <input className="ui-input" type="number" min="1" max="600"
                    value={profile.rate_per_min} onChange={(e) => patchProfile({ rate_per_min: e.target.value })} /></label>
                <label className="ui-field"><span className="ui-label">会话频率(次/分)</span>
                  <input className="ui-input" type="number" min="1" max="600"
                    value={profile.room_rate_per_min} onChange={(e) => patchProfile({ room_rate_per_min: e.target.value })} /></label>
              </div>
              <label className="ui-field"><span className="ui-label">单条消息最多触发数</span>
                <input className="ui-input" type="number" min="1" max="3"
                  value={profile.max_triggers} onChange={(e) => patchProfile({ max_triggers: e.target.value })} /></label>
              <div className="ui-field">
                <span className="ui-label">失败降级</span>
                <div className="ui-seg">
                  {[{ v: 'silent' as const, l: '静默 + 错误态' }, { v: 'message' as const, l: '兜底话术' }].map((f) => (
                    <button key={f.v} type="button"
                      className={`ui-seg-item ${profile.fallback_mode === f.v ? 'is-on' : ''}`}
                      onClick={() => patchProfile({ fallback_mode: f.v })}>{f.l}</button>
                  ))}
                </div>
                {profile.fallback_mode === 'message' && (
                  <input className="ui-input" value={profile.fallback_text}
                    onChange={(e) => patchProfile({ fallback_text: e.target.value })}
                    placeholder="兜底话术（失败时发一条）" />
                )}
              </div>
              <div className="bot-slot-switches">
                <label className="bot-check"><input type="checkbox" checked={failoverEnabled}
                  onChange={(e) => setFailoverEnabled(e.target.checked)} />
                  自动 failover（主→备最多降级 2 次，绝不改写主模型指针）</label>
                <label className="bot-check"><input type="checkbox" checked={enabled}
                  onChange={() => { if (isNew) setEnabled(!enabled); else void toggleEnabled(); }} />
                  启用该机器人</label>
              </div>
            </div>
          </div>

          {/* E 角色卡（P1）：插在「运行策略」之后。
              整个分区状态自洽（上传 / 预览 / 列表 / 启用 / 导出都在组件内），
              刻意**不**回调父组件重拉：本页的 A/B/C 表单有未保存的本地编辑，
              一次 load() 就会把它们静默覆盖掉。「哪张卡生效」看列表里的
              is_active 即可，不需要跨组件同步。 */}
          <div className="ui-sec"><span className="ui-sec-title">角色卡</span>
            <span className="ui-sec-note">先预览再入库 · 内容加密存储</span></div>
          <BotPersonaCard botId={botId} />

          {/* D 测试连接 / 全局开关 */}
          <div className="ui-sec"><span className="ui-sec-title">测试连接与开关</span>
            <span className="ui-sec-note">探针固定，不含聊天内容</span></div>
          <div className="ui-card">
            <div className="ui-form">
              <div className="ui-hint">每张模型卡片都有独立「测试连接」，只发固定探针，不落库、不写审计正文。</div>
              {settings && (
                <label className="bot-check bot-direct-toggle">
                  <input type="checkbox" checked={settings.direct_chat_enabled}
                    onChange={() => void toggleDirectChat()} />
                  私聊 1:1 开关（P0 默认关闭、暂不承载；这是产品隐私最小化选择，与密码学能力无关）
                </label>
              )}
              <div className="bot-warn">{BOT_PRIVACY_NOTICE}</div>
            </div>
          </div>

          {/* E 最近调用（只读、可折叠）：零正文 / 零 thinking / 零凭据 */}
          {!isNew && (
            <>
              <div className="ui-sec"><span className="ui-sec-title">最近调用</span>
                <span className="ui-sec-note">只读 · 不含对话正文与凭据</span></div>
              <div className="ui-card">
                <button type="button" className="bot-calls-head" onClick={toggleCalls}
                  aria-expanded={callsOpen}>
                  <span>{callsOpen ? '收起调用记录' : '展开调用记录'}</span>
                  <span className="ui-hint">{calls == null ? '未加载' : `共 ${calls.length} 条`}</span>
                </button>
                {callsOpen && (
                  callsErr ? (
                    <div className="ui-hint bot-calls-msg">调用记录加载失败（不影响上方配置）：{callsErr}</div>
                  ) : calls == null ? (
                    <div className="ui-empty">加载中…</div>
                  ) : calls.length === 0 ? (
                    <div className="ui-empty">暂无调用记录</div>
                  ) : (
                    <div className="bot-calls-list">
                      <div className="bot-calls-row bot-calls-row--head">
                        <span>时间</span><span>槽位</span><span>结果</span>
                        <span>错误分类</span><span>耗时</span><span>HTTP</span>
                      </div>
                      {calls.map((c, i) => (
                        <div className="bot-calls-row" key={`${c.created_at}-${i}`}>
                          <span>{fmtDateTime(c.created_at)}</span>
                          <span>
                            {c.slot}
                            {c.failover_from != null ? `（从 ${c.failover_from} 降级）` : ''}
                          </span>
                          <span>{callOutcomeLabel(c.outcome)}</span>
                          <span>{c.error_class || '—'}</span>
                          <span>{c.elapsed_ms} ms</span>
                          <span>{c.http_status == null ? '—' : String(c.http_status)}</span>
                        </div>
                      ))}
                    </div>
                  )
                )}
              </div>
            </>
          )}

          {/* F 底部操作条 */}
          <div className="ui-actions bot-edit-actions">
            <button type="button" className="ui-btn ui-btn--primary"
              disabled={busy} onClick={() => void save()}>
              {busy ? '保存中…' : '保存'}
            </button>
            <button type="button" className="ui-btn ui-btn--ghost"
              disabled={busy} onClick={nav.pop}>取消</button>
            {!isNew && (
              <button type="button" className="ui-btn ui-btn--danger"
                disabled={busy} onClick={() => setConfirmDelete(true)}>删除机器人</button>
            )}
          </div>
        </>
      )}

      <ConfirmDialog
        open={confirmPrimary != null}
        title="设为主模型"
        message={`将把模型 ${confirmPrimary ?? ''} 设为当前主模型，原主自动转为备用，所有配置原样保留、无需重填。可反复互切。`}
        onCancel={() => setConfirmPrimary(null)}
        onConfirm={() => {
          const s = confirmPrimary;
          setConfirmPrimary(null);
          if (s != null) void doSwitchPrimary(s);
        }}
      />
      <ConfirmDialog
        open={confirmClear != null}
        danger
        title="清除凭据"
        message="该槽位的 API Key 与自定义头的值将被清除，需重新填写才能调用。"
        onCancel={() => setConfirmClear(null)}
        onConfirm={() => {
          const s = confirmClear;
          setConfirmClear(null);
          if (s != null) void doClearKey(s);
        }}
      />
      <ConfirmDialog
        open={confirmDelete}
        danger
        title="删除机器人"
        message={`请输入用户名「${username}」以确认；删除后该机器人将从列表移除并停止响应，历史消息、审计记录与调用日志保留。`}
        confirmText="删除"
        onCancel={() => { setConfirmDelete(false); setDeleteConfirmName(''); }}
        onConfirm={() => {
          setConfirmDelete(false);
          void doDeleteBot(deleteConfirmName.trim());
          setDeleteConfirmName('');
        }}
      >
        <label className="ui-field">
          <span className="ui-label">确认用户名</span>
          <input
            className="ui-input"
            value={deleteConfirmName}
            onChange={(e) => setDeleteConfirmName(e.target.value)}
            placeholder={username}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
          />
        </label>
      </ConfirmDialog>
    </SubPage>
  );
}
