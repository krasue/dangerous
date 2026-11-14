// 角色卡前端的**纯判据**（零依赖、零副作用）。
//
// 为什么单独一个文件、而不是留在 botApi.ts 里：
// botApi.ts 会 import '../../../api'（fetch / localStorage 封装），而那条链在
// Node 里跑不起来（ESM 要求带扩展名）。本仓没有 React 组件测试框架，界面行为
// 只能靠人点 —— 但「未勾选 scan_ack 时不许入库」是合规底线（设计 §3.5），
// 不能只靠人点。把它挪到这个零依赖文件里，scripts/persona-logic.selftest.ts
// 就能用 `node --experimental-strip-types` 直接跑，不需要浏览器。
//
// botApi.ts 用 `export ... from './personaLogic'` 原样再导出，因此调用方
// （BotPersonaCard.tsx）的 import 路径不变。

/**
 * canImportPersona 需要的最小形状。
 *
 * 刻意用结构子集而不是 import PersonaPreviewView：后者来自 botApi.ts，
 * 会把那条 fetch 依赖链重新拽进来，自测就跑不起来了。
 */
export interface PersonaImportGate {
  ok: boolean;
  requires_scan_ack: boolean;
}

/**
 * 预览结果是否允许入库 / 启用。
 *
 * 两条同时成立才放行：
 *   1. 预览存在且 ok（没有字段级错误、没有 block 级命中）；
 *   2. 若后端要求确认（warn 级命中，如记忆投毒），管理员必须显式勾选 scan_ack。
 *
 * ⚠️ 判据看的是「后端要求确认」这件事，不是「有没有命中」：
 * 写成「有命中就必须勾选」会让 block 级命中的卡永远进不来 —— 那道闸在 ok 上。
 * busy（交互状态）不混进来，由调用方另行叠加。
 */
export function canImportPersona(
  view: PersonaImportGate | null,
  scanAck: boolean,
): boolean {
  if (view == null || !view.ok) return false;
  if (view.requires_scan_ack && !scanAck) return false;
  return true;
}

/** 评级的中文呈现。mature 必须显式打标（设计 §0 D-6）。 */
export function personaRatingLabel(rating: string): string {
  if (rating === 'general') return '通用';
  if (rating === 'teen') return '青少年';
  if (rating === 'mature') return '成人（已打标）';
  return rating;
}

/** 命中规则的中文名。只用于展示，真源在后端规则表（rule_id 原样透传兜底）。 */
export function personaRuleLabel(ruleID: string): string {
  if (ruleID === 'instruction_override') return '指令覆盖（会阻断导入）';
  if (ruleID === 'identity_denial') return '否认 AI 身份（会阻断导入）';
  if (ruleID === 'config_probe') return '套取系统配置（会阻断导入）';
  if (ruleID === 'memory_poison') return '记忆投毒（需人工确认）';
  return ruleID;
}
