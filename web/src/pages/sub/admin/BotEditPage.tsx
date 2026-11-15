// 新建 / 编辑机器人页（PRD §7.3，自上而下 5 分区）。
// D2：切换主模型只改指针 —— 三张卡片的所有输入值一个都不清空、不重填。
// D13：沿用 .ui-* / SubPage / ConfirmDialog；宽屏限宽由 .sub-inner 保证；
// 全屏覆盖层走 ConfirmDialog 自带的 createPortal(..., document.body)。
//
// v0.48.0 三处修正（都来自管理员实测）：
//   1. 「头像对象键（可选）」文本框删掉，换成真正的头像上传（此前全站没有任何
//      头像上传 UI，只有人肉填写 av_xxx 这种不透明对象键）。头像接口立即生效，
//      不进本页「保存」事务。
//   2. AI 配置区三张卡改为可折叠：编辑页默认只展开主模型那张，新建页全展开。
//   3. 同一段隐私声明原本在本页出现 5 次（三张卡各一次 + 页面两处），v0.48.0 收敛到
//      一处；v0.50.2 起本页这一处也撤掉 —— 告知统一落在《隐私说明》页（设置 → 隐私说明），
//      管理端界面不再承载「第三方 AI 处理」的常驻告知。
import { useCallback, useEffect, useRef, useState } from 'react';
import { useSubNav } from '../../SubPage';
import SubPage from '../../SubPage';
import { Avatar } from '../../../components/Avatar';
import { AvatarCropper } from '../../../components/AvatarCropper';
import { ConfirmDialog } from '../../../components/ConfirmDialog';
import { fileForUpload } from '../../../upload';
import BotModelSlotCard from './BotModelSlotCard';
import BotPersonaCard from './BotPersonaCard';
import BotLearningCard from './BotLearningCard';
import {
  callOutcomeLabel, clearBotAvatar, createBot, deleteBot, deleteSlot, disableBot,
  emptySlotInput, enableBot, getBot, getBotSettings, listBotCalls, patchBotSettings,
  slotToInput, switchPrimary, testConnection, updateBot, uploadBotAvatar, upsertSlot,
  validateBotUsername,
} from './botApi';
import type {
  BotCallView, BotCreate, BotPatch, BotSettingsView, BotView, SlotInput, SlotView, TestResult,
} from './botApi';
import { BOT_SLOTS, avatarErrorText, defaultSlotOpenMap, genderHint, genderOptions, genderPatchValue } from './botUiLogic';
import { fmtDateTime } from '../../../format';

const SLOTS = BOT_SLOTS;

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
  // 头像上传是**立即生效**的独立事务（后端收到就写库），不走页面底部「保存」。
  const [avatarUploading, setAvatarUploading] = useState(false);
  const [avatarProgress, setAvatarProgress] = useState(0);
  const avatarFileRef = useRef<HTMLInputElement | null>(null);
  /** 待裁剪的头像原图；非空即表示裁剪弹层打开（v0.50.0）。 */
  const [avatarCrop, setAvatarCrop] = useState<File | null>(null);

  // B 三模型卡片：父组件统一持有输入值，互切主模型绝不清空。
  const [views, setViews] = useState<Record<number, SlotView | null>>({ 1: null, 2: null, 3: null });
  const [inputs, setInputs] = useState<Record<number, SlotInput>>({
    1: emptySlotInput(), 2: emptySlotInput(), 3: emptySlotInput(),
  });
  const [primarySlot, setPrimarySlot] = useState(1);
  // 折叠态也由本组件持有：卡片是受控的，折叠只是切 UI，绝不碰 inputs。
  // 新建页三张全展开（否则用户看不到槽 1 该填什么）；编辑页等到 load() 拿到
  // 真实 primary_slot 后再按默认值铺一次。
  const [openSlots, setOpenSlots] = useState<Record<number, boolean>>(
    () => defaultSlotOpenMap(SLOTS, 1, isNew),
  );
  // 默认展开只在**首次**拿到数据时铺一次：save() / 清除凭据都会再调 load()，
  // 那几次不能把用户手动收起/展开的选择覆盖掉。
  const openSlotsInit = useRef(false);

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
      // 首次拿到 primary_slot 后铺一次默认展开表；后续 load() 不再覆盖。
      if (!openSlotsInit.current) {
        openSlotsInit.current = true;
        setOpenSlots(defaultSlotOpenMap(SLOTS, b.primary_slot, false));
      }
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

  /** 折叠/展开某张模型卡。只切 UI —— 不读不写 inputs，不发任何请求。 */
  function toggleSlotOpen(slot: number): void {
    setOpenSlots((prev) => ({ ...prev, [slot]: !prev[slot] }));
  }

  /**
   * 上传机器人头像。
   *
   * 与页面底部「保存」无关：后端 POST /admin/bots/{id}/avatar 收到就把库里
   * 的 avatar_object 换掉并返回新值，所以成功后只同步本地 state + 给一句提示，
   * 绝不再排一个 PATCH（BotPatch 里已经没有 avatar_object 了）。
   *
   * 本地归一化到长边 256 / ≤120KB 后才上传（手机相册原图动辄 8MB）。
   * v0.50.0：传进来的是裁剪好的方图，不是相册原图 —— 选图后先过 AvatarCropper。
   */
  async function doUploadAvatar(file: File): Promise<void> {
    if (botId == null) {
      if (avatarFileRef.current) avatarFileRef.current.value = '';
      return;
    }
    setAvatarUploading(true);
    setAvatarProgress(0);
    setError('');
    setFeedback('');
    try {
      const res = await uploadBotAvatar(botId, file, (p) => {
        setAvatarProgress(p.total > 0 ? Math.min(100, Math.round((p.loaded / p.total) * 100)) : 0);
      });
      setAvatarObject(res.avatar_object);
      setFeedback('头像已更新（立即生效）');
    } catch (e) {
      setError(avatarErrorText(e));
    } finally {
      // <input type="file"> 是非受控的：不清空 value 的话，重新选同一张图
      // 不会触发 change（用户会以为按钮坏了）。
      if (avatarFileRef.current) avatarFileRef.current.value = '';
      setAvatarUploading(false);
      setAvatarProgress(0);
    }
  }

  /** 选完图先进裁剪器（v0.50.0）。 */
  function onPickAvatar(file: File | undefined): void {
    if (!file) {
      if (avatarFileRef.current) avatarFileRef.current.value = '';
      return;
    }
    setError('');
    setFeedback('');
    setAvatarCrop(file);
  }

  /** 移除机器人头像（204）。同样立即生效，不需要点「保存」。 */
  async function doClearAvatar(): Promise<void> {
    if (botId == null) return;
    setAvatarUploading(true);
    setError('');
    setFeedback('');
    try {
      await clearBotAvatar(botId);
      setAvatarObject('');
      setFeedback('头像已移除（立即生效）');
    } catch (e) {
      setError(avatarErrorText(e));
    } finally {
      setAvatarUploading(false);
      setAvatarProgress(0);
    }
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
          gender: genderPatchValue(gender),
          // 新建时恒为 null：头像接口需要 bot_id，所以只能建完再传
          // （创建成功后下面立刻 nav.push 到编辑页，那里就有上传按钮了）。
          avatar_object: null,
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
        // 🔴 此前这里漏了 gender —— 管理员改完性别点保存，提示「已保存」、
        // 不报错，但性别根本没变（`Operation succeeded ≠ thing happened` 那类）。
        // 空串 = 未设置 → null：后端 BotPatch.Gender 是 *int16，JSON null 解出来是
        // nil，与「字段没出现」无法区分，更新语句只在非 nil 时写列，
        // 所以 null 等价于「不修改」（真正的清空本版不提供，见 genderOptions）。
        gender: genderPatchValue(gender),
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
                  {genderOptions(isNew).map((g) => (
                    <button key={g.v} type="button"
                      className={`ui-seg-item ${gender === g.v ? 'is-on' : ''}`}
                      onClick={() => setGender(g.v)}>{g.l}</button>
                  ))}
                </div>
                <div className="ui-hint">{genderHint(isNew, gender)}</div>
              </div>
              <div className="ui-field">
                <span className="ui-label">头像</span>
                <div className="bot-avatar-row">
                  <Avatar
                    objectKey={avatarObject || null}
                    name={nickname || username || '机器人'}
                    size={64}
                  />
                  <div className="bot-avatar-main">
                    {isNew ? (
                      <div className="ui-hint">保存后可上传头像（头像接口需要机器人 ID）。</div>
                    ) : (
                      <>
                        <div className="bot-avatar-actions">
                          <button
                            type="button"
                            className="ui-btn ui-btn--ghost ui-btn--sm"
                            disabled={avatarUploading || busy}
                            onClick={() => avatarFileRef.current?.click()}
                          >
                            {avatarUploading ? `上传中… ${avatarProgress}%` : '上传头像'}
                          </button>
                          {avatarObject ? (
                            <button
                              type="button"
                              className="ui-btn ui-btn--ghost ui-btn--sm"
                              disabled={avatarUploading || busy}
                              onClick={() => void doClearAvatar()}
                            >
                              移除头像
                            </button>
                          ) : null}
                        </div>
                        <div className="ui-hint">
                          选图后可拖动 / 双指缩放裁剪；本地压到长边 256、≤120KB 再传。上传 / 移除立即生效，不用点下面的「保存」。
                        </div>
                      </>
                    )}
                  </div>
                  {!isNew && (
                    <input
                      ref={avatarFileRef}
                      type="file"
                      accept="image/*"
                      hidden
                      onChange={(e) => onPickAvatar(e.target.files?.[0])}
                    />
                  )}
                </div>
              </div>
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
              open={!!openSlots[n]}
              onToggleOpen={() => toggleSlotOpen(n)}
            />
          ))}

          {/* C 运行策略 */}
          <div className="ui-sec"><span className="ui-sec-title">运行策略</span></div>
          <div className="ui-card">
            <div className="ui-form">
              <div className="ui-field">
                <span className="ui-label">触发方式</span>
                <div className="ui-hint">群聊中 @&lt;机器人用户名&gt; 精确点名触发；私聊 1:1 由下方的全局开关控制。机器人之间不互相触发，单条消息默认最多触发 1 个。</div>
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

              {/* 私聊 1:1 开关：settings 来自 GET /admin/bots/settings，
                  是全局 bot_settings 单行 —— 对**所有**机器人同时生效，
                  不是本机器人单独的设置。
                  文案必须照实说：后端这一轮已实现私聊触发，但「开关打开」
                  不等于「每条都一定发出去」——机器人自身停用、并发队列满
                  （outcome=skipped）、触发频率超限（rate_limited）都仍是零上游
                  调用，写死「每条都会转给 AI」会变成一句可被运维日志证伪的承诺。
                  排除项只写真实存在的 kind：messages.kind 是封闭四值集
                  text / image / voice / system（0037_av.sql:49-50），产品里
                  没有「表情消息」这种东西，而输入法打的 emoji 就是 kind='text'、
                  会正常触发 —— 写「表情不触发」等于给用户一句发个 😀 就能证伪的
                  承诺，放在隐私披露里尤其不能这么写。 */}
              <div className="ui-field">
                <span className="ui-label">私聊 1:1 回复（全局开关）</span>
                {settings == null ? (
                  <div className="ui-hint">全局开关加载失败，暂不可修改（不影响本页其它配置）。</div>
                ) : (
                  <label className="bot-check bot-direct-toggle">
                    <input type="checkbox" checked={settings.direct_chat_enabled}
                      disabled={busy}
                      onChange={() => void toggleDirectChat()} />
                    允许机器人在私聊 1:1 中回复（全局开关，影响所有机器人）
                  </label>
                )}
                <div className="ui-hint">
                  {/* 用模板串而不是换行文本：JSX 会把换行折成一个空格，
                      中文里凭空多出的空格会让这句话读起来别扭。 */}
                  {'开启后，与已启用的机器人单聊时，每条文本消息都会触发一次处理，内容将转给第三方 AI 服务；' +
                    '实际是否发出还受该机器人的启停、限流与并发上限约束。图片、语音、系统消息不会触发。' +
                    '关闭时单聊不触发任何调用、不消耗额度。'}
                </div>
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

          {/* E2 知识与记忆（v0.52.0）：角色卡之后、测试连接之前。
              每个机器人一套独立的知识（scope=bot）与记忆（scope=user），
              互不通用。分区内部同样状态自洽（导入 / 预览 / 列表 / 详情 / 试召回
              都在组件内），也刻意**不**回调父组件重拉 —— 同上，本页 A/B/C
              表单有未保存的本地编辑。新建时没有 botId 可挂，整块不渲染。 */}
          {!isNew && (
            <>
              <div className="ui-sec"><span className="ui-sec-title">知识与记忆</span>
                <span className="ui-sec-note">每个机器人独立 · 加密存储 · 按小标题切块（单条 4000 字上限）</span></div>
              <BotLearningCard botId={botId} />
            </>
          )}

          {/* D 测试连接：私聊开关已挪进「运行策略」，这里只留说明。 */}
          <div className="ui-sec"><span className="ui-sec-title">测试连接</span>
            <span className="ui-sec-note">探针固定，不含聊天内容</span></div>
          <div className="ui-card">
            <div className="ui-form">
              <div className="ui-hint">每张模型卡片（展开后）都有独立「测试连接」，只发固定探针，不落库、不写审计正文。</div>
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

      {avatarCrop && (
        <AvatarCropper
          source={avatarCrop}
          title="调整头像"
          onCancel={() => {
            setAvatarCrop(null);
            if (avatarFileRef.current) avatarFileRef.current.value = '';
          }}
          onError={(err) => {
            setAvatarCrop(null);
            if (avatarFileRef.current) avatarFileRef.current.value = '';
            setError(err instanceof Error ? err.message : '这张图片无法打开，请换一张');
          }}
          onConfirm={(blob) => {
            setAvatarCrop(null);
            void doUploadAvatar(fileForUpload(blob, 'bot-avatar'));
          }}
        />
      )}
    </SubPage>
  );
}
