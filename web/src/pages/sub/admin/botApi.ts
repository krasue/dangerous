// v0.19.0 「服务端内置 AI 机器人」管理端接口封装（§7 全部 14 个接口）。
// 字段全 snake_case，与后端 httpapi/bot.go 的 json tag 逐字对齐，绝不做 camelCase 转换。
// 🔴 凭据纪律：API Key / 自定义头的值只出不进 —— 后端只回显 api_key_set /
// api_key_last4（掩码后四位）与 headers:[{key, value_set}]，前端提交时留空 = 不修改。
import { api } from '../../../api';

export type BotProtocol = 'openai_chat' | 'anthropic_messages' | 'gemini_generate';

export const BOT_PROTOCOLS: { value: BotProtocol; label: string }[] = [
  { value: 'openai_chat', label: 'OpenAI 兼容' },
  { value: 'anthropic_messages', label: 'Anthropic' },
  { value: 'gemini_generate', label: 'Gemini' },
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

export interface BotPatch {
  nickname?: string;
  gender?: number | null;
  avatar_object?: string | null;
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

/** v2 / §1.2.1-2 / D8 统一全局性隐私话术，逐字采用，禁止改写为例外式表述。 */
export const BOT_PRIVACY_NOTICE =
  '本产品消息为服务端加密存储、非端到端加密；与机器人对话的内容将发送给第三方 AI 服务处理';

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
