// v0.19.0 「服务端内置 AI 机器人」管理端接口封装（§7 全部 14 个接口）。
// 字段全 snake_case，与后端 httpapi/bot.go 的 json tag 逐字对齐，绝不做 camelCase 转换。
// 🔴 凭据纪律：API Key / 自定义头的值只出不进 —— 后端只回显 api_key_set /
// api_key_last4（掩码后四位）与 headers:[{key, value_set}]，前端提交时留空 = 不修改。
import { api, apiBlob, getToken, toApiError, uploadXHR } from '../../../api';
import type { UploadProgress } from '../../../api';
import { AVATAR_IMAGE_OPTIONS, compressImage, fileForUpload } from '../../../upload';

export type BotProtocol = 'openai_chat' | 'anthropic_messages' | 'gemini_generate' | 'codebuddy_cli';

export const BOT_PROTOCOLS: { value: BotProtocol; label: string }[] = [
  { value: 'openai_chat', label: 'OpenAI 兼容' },
  { value: 'anthropic_messages', label: 'Anthropic' },
  { value: 'gemini_generate', label: 'Gemini' },
  // v0.59.0：本机 CodeBuddy CLI 当大脑。接口地址栏填 CLI 路径（留空 = PATH 里的 codebuddy），
  // 模型名对应 --model（留空 = CLI 默认），API Key 不用（走 CLI 自己的登录态）。
  { value: 'codebuddy_cli', label: 'CodeBuddy CLI' },
];

/** 脱敏后的自定义请求头视图：只有 key 与 value_set，绝无 value。 */
export interface BotHeaderView {
  key: string;
  value_set: boolean;
}

/** 提交给后端的自定义请求头（value 留空 = 保留既有值，不修改）。 */
export interface BotHeaderInput {
  key: string;
  value: string;
}

/** 槽位视图（无 Key 明文）。 */
export interface SlotView {
  slot: number;
  enabled: boolean;
  protocol: BotProtocol;
  provider_key: string;
  base_url: string;
  model: string;
  api_key_set: boolean;
  api_key_last4: string;
  headers: BotHeaderView[];
  temperature_present: boolean;
  temperature: number | null;
  max_tokens: number | null;
  system_prompt: string;
  stream: boolean;
  timeout_ms: number | null;
  context_turns: number | null;
}

/** 机器人视图。 */
export interface BotView {
  id: number;
  username: string;
  nickname: string;
  gender: number | null;
  avatar_object: string | null;
  is_bot: true;
  enabled: boolean;
  primary_slot: number;
  failover_enabled: boolean;
  context_turns: number;
  timeout_ms: number;
  rate_per_min: number;
  room_rate_per_min: number;
  max_triggers: number;
  fallback_mode: 'silent' | 'message';
  fallback_text: string;
  /** v0.47.0：当前绑定的角色卡；null = 没有角色卡 = 旧版本行为。 */
  persona_id: number | null;
  slots: SlotView[];
  created_at: string;
  updated_at: string;
}

/** 测试连接结果（固定探针，脱敏失败分类）。 */
export interface TestResult {
  ok: boolean;
  http_status: number;
  elapsed_ms: number;
  model_echo: string;
  error_class: string;
  message: string;
}

/** 调用日志视图（零正文 / 零 thinking / 零 Key）。 */
export interface BotCallView {
  slot: number;
  failover_from: number | null;
  attempt: number;
  http_status: number | null;
  error_class: string;
  elapsed_ms: number;
  prompt_tokens: number | null;
  completion_tokens: number | null;
  answer_runes: number;
  outcome: string;
  created_at: string;
}

export interface BotSettingsView {
  enabled: boolean;
  direct_chat_enabled: boolean;
}

/** 槽位提交体：api_key 留空 = 不修改；clear_key=true 需前端二次确认。 */
export interface SlotInput {
  enabled: boolean;
  protocol: BotProtocol;
  provider_key: string;
  base_url: string;
  model: string;
  api_key?: string;
  clear_key?: boolean;
  headers?: BotHeaderInput[];
  temperature_present: boolean;
  temperature: number | null;
  max_tokens: number | null;
  system_prompt: string;
  stream: boolean;
  timeout_ms: number | null;
  context_turns: number | null;
}

/**
 * PATCH /admin/bots/{id} 的提交体。
 *
 * ⚠️ 这个 interface 与 `BotEditPage.save()` 里实际拼的 `patchBody` 是**两处
 * 独立维护**的 —— TS 只保证「拼出来的字段都在类型里」，**不会**告诉你
 * 「类型里有的字段没被拼进去」。gender 就这么漏过一次：改完性别点保存，
 * 提示「已保存」、不报错，值却没变（v0.48.0 修）。后端侧是同款隐患的
 * 三条链（JSON tag → bot.BotPatch → UpdateBot 的 if 链）。
 * 所以在这个接口上加字段时：**加完一次要同时改两个地方**，并在提交信息里写出来。
 * 后端已承诺：给 POST/PATCH 加新字段会主动发消息通知前端（不用靠 PR 描述被看见）。
 */
export interface BotPatch {
  nickname?: string;
  gender?: number | null;
  /**
   * 🔴 刻意**没有** avatar_object。
   *
   * 头像只留一个写入口（POST/DELETE /admin/bots/{id}/avatar），否则 PATCH 和
   * 头像接口会变成两个写者：管理员在页面上传完头像后随手点「保存」，PATCH
   * 里那份过期的本地 avatar_object 就会把刚上传的头像改回去。新建路径
   * BotCreate 仍保留该字段（此时恒为 null，机器人建出来还没有头像）。
   *
   * 后端同事确认的补充事实：PATCH 即使传 `avatar_object: null` 也**清不掉**头像 ——
   * Go 侧该字段是 `*string`，JSON null 与「字段没出现」解出来都是 nil，
   * 更新语句只在非 nil 时写那一列。「清除头像」只能走 DELETE /avatar。
   * 所以将来谁想在保存流程里顺手清头像，改这里是改不出来的，别白试。
   */
  enabled?: boolean;
  failover_enabled?: boolean;
  context_turns?: number;
  timeout_ms?: number;
  rate_per_min?: number;
  room_rate_per_min?: number;
  max_triggers?: number;
  fallback_mode?: 'silent' | 'message';
  fallback_text?: string;
}

export interface BotCreate {
  username: string;
  nickname: string;
  gender?: number | null;
  avatar_object?: string | null;
  primary_slot: number;
  slots: (SlotInput & { slot: number })[];
  enabled?: boolean;
  failover_enabled?: boolean;
  context_turns?: number;
  timeout_ms?: number;
  rate_per_min?: number;
  room_rate_per_min?: number;
  max_triggers?: number;
  fallback_mode?: 'silent' | 'message';
  fallback_text?: string;
}

const BASE = '/admin/bots';

export function listBots(page: number, limit: number, q: string): Promise<{ bots: BotView[]; total: number }> {
  const qs = new URLSearchParams();
  qs.set('page', String(page));
  qs.set('limit', String(limit));
  if (q) qs.set('q', q);
  return api<{ bots: BotView[]; total: number }>(`${BASE}?${qs.toString()}`);
}

export function createBot(body: BotCreate): Promise<BotView> {
  return api<BotView>(BASE, { method: 'POST', body: JSON.stringify(body) });
}

export function getBot(id: number): Promise<BotView> {
  return api<BotView>(`${BASE}/${id}`);
}

export function updateBot(id: number, body: BotPatch): Promise<BotView> {
  return api<BotView>(`${BASE}/${id}`, { method: 'PATCH', body: JSON.stringify(body) });
}

export function deleteBot(id: number, confirmUsername: string): Promise<void> {
  return api<void>(`${BASE}/${id}`, {
    method: 'DELETE',
    body: JSON.stringify({ confirm_username: confirmUsername }),
  });
}

export function upsertSlot(botId: number, slot: number, body: SlotInput): Promise<SlotView> {
  return api<SlotView>(`${BASE}/${botId}/slots/${slot}`, {
    method: 'PUT',
    body: JSON.stringify(body),
  });
}

export function deleteSlot(botId: number, slot: number): Promise<void> {
  return api<void>(`${BASE}/${botId}/slots/${slot}`, { method: 'DELETE' });
}

/**
 * 上传机器人头像：与个人头像**同一条**本地归一化管线（长边 256、≤120KB），
 * 服务端再统一缩一次并返回新的 avatar_object。
 *
 * 字段名固定 `file`，与 `/me/avatar`、`/rooms/{id}/avatar`、聊天图片全部一致 ——
 * 后端 uploadMaxBytes / DecodeAutoOrient 那套是按字段名找文件的，改成别的名字
 * 会得到 400 missing_file。
 *
 * 🔴 这个接口是**立即生效**的：后端收到就把 bots.avatar_object 换成新的并返回。
 * 它不参与编辑页底部那个「保存」事务，所以调用成功后只需同步本地 state 即可，
 * 不要再去排队一个 PATCH（那也是 BotPatch 里去掉 avatar_object 的原因）。
 */
export async function uploadBotAvatar(
  botId: number,
  file: File,
  onProgress?: (p: UploadProgress) => void,
): Promise<{ avatar_object: string }> {
  const compressed = await compressImage(file, AVATAR_IMAGE_OPTIONS);
  const form = new FormData();
  form.append('file', fileForUpload(compressed.blob, 'bot-avatar'));
  // uploadXHR 自己拼 /api/v1 前缀，这里传的路径**不含**前缀。
  const res = await uploadXHR(`${BASE}/${botId}/avatar`, form, onProgress);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as { avatar_object: string };
}

/** 清空机器人头像（204）。同样立即生效，不等页面「保存」。 */
export function clearBotAvatar(botId: number): Promise<void> {
  return api<void>(`${BASE}/${botId}/avatar`, { method: 'DELETE' });
}

export function switchPrimary(botId: number, slot: number): Promise<{ primary_slot: number; from_slot: number }> {
  return api<{ primary_slot: number; from_slot: number }>(`${BASE}/${botId}/primary`, {
    method: 'POST',
    body: JSON.stringify({ slot }),
  });
}

export function enableBot(botId: number): Promise<{ enabled: boolean }> {
  return api<{ enabled: boolean }>(`${BASE}/${botId}/enable`, { method: 'POST' });
}

export function disableBot(botId: number): Promise<{ enabled: boolean }> {
  return api<{ enabled: boolean }>(`${BASE}/${botId}/disable`, { method: 'POST' });
}

/** 测试连接发固定探针，绝不发任何聊天内容；后端不写审计。 */
export function testConnection(botId: number, slot: number): Promise<TestResult> {
  return api<TestResult>(`${BASE}/${botId}/slots/${slot}/test`, {
    method: 'POST',
    body: JSON.stringify({}),
  });
}

export function getBotSettings(): Promise<BotSettingsView> {
  return api<BotSettingsView>(`${BASE}/settings`);
}

export function patchBotSettings(body: {
  enabled?: boolean;
  direct_chat_enabled?: boolean;
}): Promise<BotSettingsView> {
  return api<BotSettingsView>(`${BASE}/settings`, { method: 'PATCH', body: JSON.stringify(body) });
}

export function listBotCalls(botId: number, limit: number): Promise<{ calls: BotCallView[] }> {
  const qs = new URLSearchParams();
  qs.set('limit', String(limit));
  return api<{ calls: BotCallView[] }>(`${BASE}/${botId}/calls?${qs.toString()}`);
}

/** 把后端 SlotView 转成可编辑的提交体；api_key 永远留空（留空 = 不修改）。 */
export function slotToInput(s: SlotView): SlotInput {
  return {
    enabled: s.enabled,
    protocol: s.protocol,
    provider_key: s.provider_key,
    base_url: s.base_url,
    model: s.model,
    headers: s.headers.map((h) => ({ key: h.key, value: '' })),
    temperature_present: s.temperature_present,
    temperature: s.temperature,
    max_tokens: s.max_tokens,
    system_prompt: s.system_prompt,
    stream: s.stream,
    timeout_ms: s.timeout_ms,
    context_turns: s.context_turns,
  };
}

/** 空槽位的编辑初值（备用槽尚未配置时）。 */
export function emptySlotInput(): SlotInput {
  return {
    enabled: true,
    protocol: 'openai_chat',
    provider_key: 'custom',
    base_url: '',
    model: '',
    headers: [],
    temperature_present: false,
    temperature: null,
    max_tokens: null,
    system_prompt: '',
    stream: true,
    timeout_ms: null,
    context_turns: null,
  };
}

/** 槽位显示名（主 / 备 1 / 备 2）。 */
export function slotRoleLabel(slot: number, primarySlot: number): string {
  if (slot === primarySlot) return '主模型';
  if (slot === 1) return '备用 1';
  if (slot === 2) return '备用 2';
  return '备用 3';
}

/**
 * 与后端 bot/service.go 的 mentionTerminators + usernameUnsafeExtra **逐字对齐**的
 * 用户名禁用字符集。后端是唯一真源（校验在后端做），这里只为即时提示，
 * 避免管理员白填一遍；后端拒绝集是解析终止符的超集，前端必须同步保持一致。
 */
export const BOT_USERNAME_TERMINATORS = ',，。!！?？;；:：()（）[]{}' + `"'` + '.【】@';

/**
 * 校验机器人用户名是否「@ 提及安全」：不含空白（含全角空格）与终止标点。
 * 通过返回空串；否则返回可直接展示的中文文案（与后端 400 的 message 一致）。
 *
 * 为什么必须拦：形如「客服，小助手」的用户名能创建成功，但 @客服，小助手 会被
 * 截断成 @客服 → 解析不到机器人 → 静默丢弃，零调用 / 零日志 / 零报错。
 */
export function validateBotUsername(raw: string): string {
  for (let i = 0; i < raw.length; i += 1) {
    const ch = raw.charAt(i);
    if (ch === ' ' || ch === '\t' || ch === '\n' || ch === '\r' || ch === '\u3000') {
      return '用户名不能包含逗号、句号、括号等标点或空格';
    }
    if (BOT_USERNAME_TERMINATORS.indexOf(ch) >= 0) {
      return '用户名不能包含逗号、句号、括号等标点或空格';
    }
  }
  return '';
}

/** 调用结局的中文呈现（只读日志区用）。 */
export function callOutcomeLabel(outcome: string): string {
  if (outcome === 'ok') return '成功';
  if (outcome === 'failed') return '失败';
  if (outcome === 'rate_limited') return '限流丢弃';
  if (outcome === 'skipped') return '并发丢弃';
  return outcome;
}

// ══════════════════════════════════════════════════════════════════
// v0.47.0 / P1：角色卡（7 个接口）
// ══════════════════════════════════════════════════════════════════
//
// 流程是两步：上传 → preview（只解析、不入库）→ 管理员确认 → import。
// preview 的价值就是「明文还没落库之前先看清楚这张卡会变成什么」。
//
// 🔴 上传走 FormData，**不能**用上面的 api()：它固定写
// `Content-Type: application/json`，而 multipart 的 boundary 必须由浏览器自己
// 生成。所以这里单写一条 fetch（与 apiBlob 同款：只带 Bearer，不碰 Content-Type）。

/** 分区清单项：标题 + 字符数 + 是否进 prompt。 */
export interface PersonaSectionView {
  title: string;
  chars: number;
  in_prompt: boolean;
}

/** 危险内容命中：只有 rule_id + 偏移 + 长度，**没有片段**（后端 §3.5）。 */
export interface PersonaScanHit {
  rule_id: string;
  offset: number;
  length: number;
  level: 'block' | 'warn' | string;
}

export interface PersonaWarningView {
  kind: string;
  field?: string;
  line?: number;
  message: string;
}

export interface PersonaErrorView {
  code: string;
  field?: string;
  line?: number;
  message: string;
}

/** 预览 / 详情共用视图。errors 非空即不可导入。 */
export interface PersonaPreviewView {
  ok: boolean;
  slug: string;
  name: string;
  version: number;
  author?: string;
  language?: string;
  content_rating: string;
  tags: string[];
  temperature_hint?: number;
  max_answer_runes?: number;
  degraded: boolean;
  prompt_sections: PersonaSectionView[];
  unknown_sections: PersonaSectionView[];
  prompt_chars: number;
  prompt_budget: number;
  over_budget: boolean;
  scan_hits: PersonaScanHit[];
  requires_scan_ack: boolean;
  warnings: PersonaWarningView[];
  errors: PersonaErrorView[];
  body_bytes: number;
}

/** 已入库的角色卡（**零正文、零密文**，后端的密文字段未导出）。 */
export interface PersonaRecord {
  id: number;
  bot_id: number;
  slug: string;
  title: string;
  spec_version: string;
  card_version: number;
  content_rating: string;
  byte_size: number;
  scan_hits: PersonaScanHit[];
  scan_ack: boolean;
  is_active: boolean;
  home_node: number;
  fed_seq: number;
  origin_node?: number | null;
  created_by?: number | null;
  updated_by?: number | null;
  created_at: string;
  updated_at: string;
  deleted_at?: string | null;
}

/**
 * 带结构化拒绝信息的错误：422 时后端会连整份 preview 一起回，
 * 前端据此逐条展示字段级错误，而不是只弹一句「导入失败」。
 */
export class PersonaRequestError extends Error {
  code: string;

  preview: PersonaPreviewView | null;

  constructor(code: string, message: string, preview: PersonaPreviewView | null) {
    super(message);
    this.code = code;
    this.preview = preview;
  }
}

/** 角色卡接口的 fetch：只带 Bearer（multipart 的 Content-Type 交给浏览器）。 */
async function personaFetch<T>(path: string, init: RequestInit): Promise<T> {
  const t = getToken();
  const res = await fetch('/api/v1' + path, {
    ...init,
    headers: t ? { Authorization: `Bearer ${t}` } : {},
  });
  if (res.status === 204) {
    return undefined as T;
  }
  const data = (await res.json().catch(() => ({}))) as {
    error?: { code?: string; message?: string };
    preview?: PersonaPreviewView;
  };
  if (!res.ok) {
    throw new PersonaRequestError(
      data.error?.code ?? 'http_error',
      data.error?.message ?? `HTTP ${res.status}`,
      data.preview ?? null,
    );
  }
  return data as T;
}

/** 组装上传体：文件 + confirm / scan_ack / activate 三个开关。 */
function personaForm(file: File, fields: Record<string, string>): FormData {
  const form = new FormData();
  form.append('file', file, file.name);
  for (const k of Object.keys(fields)) {
    form.append(k, fields[k]);
  }
  return form;
}

/** 上传解析（不入库）。返回带错误的报告，本身总是成功。 */
export function previewPersona(botId: number, file: File): Promise<PersonaPreviewView> {
  return personaFetch<PersonaPreviewView>(`${BASE}/${botId}/personas/preview`, {
    method: 'POST',
    body: personaForm(file, {}),
  });
}

/** 确认导入。confirm 恒为 1；activate 决定是否同时启用。 */
export function importPersona(
  botId: number,
  file: File,
  opts: { activate: boolean; scanAck: boolean },
): Promise<{ persona: PersonaRecord; preview: PersonaPreviewView }> {
  return personaFetch<{ persona: PersonaRecord; preview: PersonaPreviewView }>(
    `${BASE}/${botId}/personas`,
    {
      method: 'POST',
      body: personaForm(file, {
        confirm: '1',
        activate: opts.activate ? '1' : '0',
        scan_ack: opts.scanAck ? '1' : '0',
      }),
    },
  );
}

export function listPersonas(botId: number): Promise<{ personas: PersonaRecord[] }> {
  return api<{ personas: PersonaRecord[] }>(`${BASE}/${botId}/personas`);
}

export function getPersona(
  botId: number,
  personaId: number,
): Promise<{ persona: PersonaRecord; preview: PersonaPreviewView }> {
  return api<{ persona: PersonaRecord; preview: PersonaPreviewView }>(
    `${BASE}/${botId}/personas/${personaId}`,
  );
}

export function activatePersona(
  botId: number,
  personaId: number,
): Promise<{ persona_id: number; active: boolean }> {
  return api<{ persona_id: number; active: boolean }>(
    `${BASE}/${botId}/personas/${personaId}/activate`,
    { method: 'POST' },
  );
}

export function deletePersona(botId: number, personaId: number): Promise<void> {
  return api<void>(`${BASE}/${botId}/personas/${personaId}`, { method: 'DELETE' });
}

/**
 * 导出卡片 md 并触发浏览器下载。
 *
 * 文件名前端自己拼（含 slug + 版本），与后端 Content-Disposition 一致；
 * 不依赖响应头，是因为走 fetch 拿 Blob 时浏览器不会读那个头。
 */
export async function exportPersona(
  botId: number,
  rec: PersonaRecord,
): Promise<void> {
  const blob = await apiBlob(`${BASE}/${botId}/personas/${rec.id}/export`);
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = `persona-${rec.slug}-v${rec.card_version}.md`;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  // 立刻 revoke 在部分浏览器上会把下载掐断（与头像下载同款处理）。
  window.setTimeout(() => URL.revokeObjectURL(url), 10000);
}


// 纯判据与展示映射放在 personaLogic.ts（零依赖），这样
// scripts/persona-logic.selftest.ts 能脱离浏览器跑。这里只做再导出，
// 调用方的 import 路径保持不变。
export {
  canImportPersona, personaRatingLabel, personaRuleLabel,
} from './personaLogic';
export type { PersonaImportGate } from './personaLogic';


// ══════════════════════════════════════════════════════════════════
// v0.52.0：知识与记忆（学习条目，7 个接口）
// ══════════════════════════════════════════════════════════════════
//
// 后端真源：server/internal/httpapi/bot_learning.go。字段逐字对齐
// internal/bot/learn 的 json tag，**不做 camelCase 转换**。
//
// 两条与其它管理接口不同的约定，照着写才不会踩：
//
//  1. **列表响应里零正文**（只有 title / chars）。正文只走详情接口，一次一条。
//     所以列表界面不可能显示正文，别指望「一次拉完再本地过滤」。
//  2. **scope=bot 时不能带 owner_username**（服务端回 400 learning_invalid）：
//     知识对所有人生效，带 owner 是自相矛盾的入参。反之 scope=user 时
//     owner_username 必填（缺了回 400 owner_required）。

/** 条目的可见范围：bot = 知识（所有人），user = 记忆（只属于 owner）。 */
export type LearningScope = 'bot' | 'user';

/** 条目的语义类别。检索**不**按 kind 过滤，它只服务展示与审计。 */
export type LearningKind = 'knowledge' | 'fact' | 'episode' | 'relation';

/**
 * 条目来源，只有展示与审计意义。
 *
 * 口径（以 server/internal/httpapi/bot_learning.go 为准）：
 *   · `admin` —— 管理端写入：单条录入（POST /learning）与切块导入
 *     （POST /learning/import）都落这个值（import 的 source 走同一个
 *     `learningSource()` 解析器，缺省 admin）；
 *   · `cli` —— 命令行手喂（CLI 侧显式传 source=cli）；
 *   · `extract` —— **机器代为抽取**，只剩对话抽取管线一条入口
 *     （bot/extract_run.go）。所以界面上标「它自己学的」是成立的，
 *     但它的可信度只能看详情里的 confidence 作参考。
 */
export type LearningSource = 'admin' | 'cli' | 'extract' | 'chat';

/** 列表项：零正文视图（后端刻意不返回 body）。 */
export interface LearningItemView {
  id: number;
  scope: string;
  /** 用户名；知识条目为空串（界面显示「—」）。 */
  owner: string;
  kind: string;
  title: string;
  chars: number;
  source: string;
  created_at: string;
  /** null = 从来没被召回。 */
  last_used_at: string | null;
}

export interface LearningListResult {
  items: LearningItemView[];
  total: number;
}

/** 详情视图（含解密后的正文）。 */
export interface LearningDetailView {
  id: number;
  scope: string;
  owner: string;
  kind: string;
  title: string;
  body: string;
  chars: number;
  source: string;
  /** 写入方给的置信度：管理端导入恒为 1；抽取管线按模型自评写入。 */
  confidence: number;
  created_at: string;
  updated_at: string;
  last_used_at: string | null;
}

/** 统计（GET /learning/stats 直接把 learn.Stats 原样回）。 */
export interface LearningStats {
  /** 知识条数（scope=bot）。 */
  bot_items: number;
  /** 记忆条数（scope=user）。 */
  user_items: number;
  /** 有记忆的人数。 */
  users: number;
  /** 近 24h 新增条数。 */
  last_24h: number;
}

/** 试召回的一条命中：id / kind / BM25 分数 / 正文。 */
export interface LearningHit {
  id: number;
  kind: string;
  score: number;
  body: string;
}

/**
 * 切块预览的一项。
 *
 * 🔴 **不含正文**：预览只回答「切成几块、每块标题与字数、摘要前 8 位」，
 * 刻意不回显切块内容 —— 否则整篇文档会经响应体 / 浏览器缓存 / 前端日志
 * 多走三处不该走的地方。所以界面只能显示这三样，不要再试图展示切块正文。
 */
export interface LearningPreviewItem {
  title: string;
  chars: number;
  sha8: string;
}

/** 批量导入结果。dry_run=true 时 added / duplicates 恒为 0，只回 preview。 */
export interface LearningImportResult {
  chunks: number;
  added: number;
  duplicates: number;
  /**
   * 🔴 **int，不是 bool** —— 语义是「有几块长到必须硬切」，
   * 来自后端的 `learn.SplitWithStats(text) ([]Chunk, int)`（第二个返回值），
   * 响应里就是 `"too_long": 0` / `"too_long": 2`。
   *
   * 写成 boolean 的话 tsc 不会报错（JSON 是运行时解析的），但界面就只剩
   * 「有没有」、拿不到「几块」—— 而管理员正需要知道回头要改几处。
   */
  too_long: number;
  preview: LearningPreviewItem[];
}

export interface LearningAddResult {
  id: number;
  /** true = 同内容已存在，返回的是既有 id。 */
  deduped: boolean;
}

/** 列表查询参数。scope 省略 = 全部；scope=user 时 ownerUsername 必填。 */
export interface LearningListQuery {
  scope?: LearningScope;
  ownerUsername?: string;
  limit?: number;
  offset?: number;
}

/** 单条写入体。scope=bot 时**不能**带 owner_username。 */
export interface LearningAddInput {
  scope: LearningScope;
  owner_username?: string;
  kind?: LearningKind;
  title: string;
  body: string;
  source?: LearningSource;
}

/** 批量导入体。 */
export interface LearningImportInput {
  scope: LearningScope;
  owner_username?: string;
  kind?: LearningKind;
  /**
   * 来源，可省略。省略时服务端缺省 `admin`（与单条创建同一个解析器）——
   * 管理界面就该落 admin，所以本组件的调用点**不传**。
   * 将来若要区分「管理界面导入」与「CLI 导入」，CLI 侧显式传 `cli` 即可。
   */
  source?: LearningSource;
  /** 整篇文档原文。 */
  text: string;
  /** true = 只算不写（一个字节都不落库）。 */
  dry_run: boolean;
}

/** 试召回入参。永远检索知识；只有给了 owner_username 才追加该人的记忆。 */
export interface LearningSearchInput {
  query: string;
  owner_username?: string;
  /** 缺省 20、上限 50（服务端会把越界值拉回 20）。 */
  limit?: number;
}

const LEARNING_BASE = 'learning';

/**
 * 列表（**零正文**）。scope 省略 = 知识与记忆一起返回。
 *
 * 🔴 scope=user 而 ownerUsername 为空时服务端回 400 owner_required。
 * 调用方应在发请求前就拦住（见 BotLearningCard 的 ownerReady），
 * 不要把一次注定失败的请求发出去再显示错误。
 */
export function listLearning(
  botId: number,
  q: LearningListQuery = {},
): Promise<LearningListResult> {
  const qs = new URLSearchParams();
  if (q.scope) qs.set('scope', q.scope);
  if (q.ownerUsername) qs.set('owner_username', q.ownerUsername);
  qs.set('limit', String(q.limit ?? 50));
  qs.set('offset', String(q.offset ?? 0));
  return api<LearningListResult>(`${BASE}/${botId}/${LEARNING_BASE}?${qs.toString()}`);
}

/** 详情（含解密后的正文）。404 not_found 表示不存在或已归档。 */
export function getLearningItem(
  botId: number,
  itemId: number,
): Promise<LearningDetailView> {
  return api<LearningDetailView>(`${BASE}/${botId}/${LEARNING_BASE}/${itemId}`);
}

/** 单条写入（201）。deduped=true 表示同内容已存在，拿到的是既有 id。 */
export function addLearningItem(
  botId: number,
  body: LearningAddInput,
): Promise<LearningAddResult> {
  return api<LearningAddResult>(`${BASE}/${botId}/${LEARNING_BASE}`, {
    method: 'POST',
    body: JSON.stringify(body),
  });
}

/**
 * 批量导入（切块规则见 learningLogic.ts 的 SPLIT_RULE_HINT：三级 ——
 * 小标题 → 空行分段 → 单块超 4000 字硬切）。
 *
 * dry_run=true 是**预览**：后端 SplitWithStats 切块后只算标题 / 字数 / sha8，
 * 一个字节都不写库（added / duplicates 此时都是 0）。
 * 切块结果不符合预期时只能一条条删，所以界面必须强制「先预览、再导入」
 * （判据是 learningLogic.canImport，有 selftest 覆盖）。
 */
export function importLearning(
  botId: number,
  body: LearningImportInput,
): Promise<LearningImportResult> {
  return api<LearningImportResult>(`${BASE}/${botId}/${LEARNING_BASE}/import`, {
    method: 'POST',
    body: JSON.stringify(body),
  });
}

/**
 * 试召回：用的是**和运行时完全相同的 BM25 排序**（不是 SQL LIKE），
 * 所以这里的结果就是线上真实命中 —— 「喂了但召回不到」当场可见。
 */
export function searchLearning(
  botId: number,
  input: LearningSearchInput,
): Promise<{ hits: LearningHit[] }> {
  return api<{ hits: LearningHit[] }>(`${BASE}/${botId}/${LEARNING_BASE}/search`, {
    method: 'POST',
    body: JSON.stringify(input),
  });
}

/** 统计。bot_items=知识、user_items=记忆、users=有记忆的人数、last_24h=近 24h 新增。 */
export function getLearningStats(botId: number): Promise<LearningStats> {
  return api<LearningStats>(`${BASE}/${botId}/${LEARNING_BASE}/stats`);
}

/**
 * 删除（软删进 archived，204 无 body）。
 *
 * 删完运行时召回取不到、详情也 404，**不可恢复** —— 调用方必须先二次确认。
 */
export function deleteLearningItem(botId: number, itemId: number): Promise<void> {
  return api<void>(`${BASE}/${botId}/${LEARNING_BASE}/${itemId}`, { method: 'DELETE' });
}
