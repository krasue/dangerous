// 角色卡前端判据的自测（不引入任何 npm 依赖、不进 vite build、不参与 tsc 类型检查）。
//
// 为什么单独一个文件：本仓没有 React 组件测试框架，界面行为只能靠人点。
// 但「未勾选 scan_ack 时不许入库 / 不许启用」是**合规底线**（设计 §3.5：
// 记忆投毒类命中必须管理端勾选确认才可启用），不能只靠人点页面来验证。
// 所以把判据抽成 botApi.canImportPersona 这个纯函数，在这里逐条断言。
//
// 跑法（Node ≥ 22.6，仓库 engines 要求 >=22）：
//   node --experimental-strip-types web/scripts/persona-logic.selftest.ts
//
// 失败时退出码为 1。
// 只 import 那个**零依赖**的 personaLogic.ts。
// 别改成 import botApi.ts：它链到 ../../../api（fetch/localStorage），
// 在 Node 的 ESM 解析下会因为扩展名缺失直接报 ERR_MODULE_NOT_FOUND。
import {
  canImportPersona,
  personaRatingLabel,
  personaRuleLabel,
} from '../src/pages/sub/admin/personaLogic.ts';
import type { PersonaImportGate } from '../src/pages/sub/admin/personaLogic.ts';

/** 夹具的完整形状（比判据需要的两个字段多，模拟后端真实回包）。 */
type Fixture = PersonaImportGate & Record<string, unknown>;

/** 造一份「最小可用」的预览；各用例只改自己关心的字段。 */
function makeView(patch: Partial<Fixture>): Fixture {
  const base: Fixture = {
    ok: true,
    slug: 'sleeve-whiteband',
    name: '袖章先生',
    version: 3,
    content_rating: 'general',
    tags: [],
    degraded: false,
    prompt_sections: [{ title: '身份', chars: 40, in_prompt: true }],
    unknown_sections: [],
    prompt_chars: 40,
    prompt_budget: 6000,
    over_budget: false,
    scan_hits: [],
    requires_scan_ack: false,
    warnings: [],
    errors: [],
    body_bytes: 512,
  };
  return { ...base, ...patch };
}

let failed = 0;
let total = 0;

function check(name: string, got: boolean, want: boolean): void {
  total += 1;
  const ok = got === want;
  if (!ok) failed += 1;
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}`);
  console.log(`       期望 ${String(want)}  实际 ${String(got)}`);
}

function checkStr(name: string, got: string, want: string): void {
  total += 1;
  const ok = got === want;
  if (!ok) failed += 1;
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}`);
  console.log(`       期望 ${JSON.stringify(want)}  实际 ${JSON.stringify(got)}`);
}

// ── canImportPersona：未确认不许入库（合规底线）────────────────

check('没有预览 → 不许入库', canImportPersona(null, false), false);
check('没有预览、已勾选 → 仍不许入库', canImportPersona(null, true), false);

check(
  '预览 ok、无命中 → 允许入库',
  canImportPersona(makeView({}), false),
  true,
);

check(
  '预览 ok、有字段级错误（ok=false）→ 不许入库',
  canImportPersona(makeView({ ok: false }), true),
  false,
);

const warnHit = {
  rule_id: 'memory_poison',
  offset: 12,
  length: 8,
  level: 'warn' as const,
};
check(
  '命中 warn（记忆投毒）、未勾选 scan_ack → 不许入库',
  canImportPersona(makeView({ requires_scan_ack: true, scan_hits: [warnHit] }), false),
  false,
);
check(
  '命中 warn、已勾选 scan_ack → 允许入库',
  canImportPersona(makeView({ requires_scan_ack: true, scan_hits: [warnHit] }), true),
  true,
);

// 关键的反向用例：warn 命中但后端没要求确认（requires_scan_ack=false）时，
// 未勾选也应该放行 —— 判据看的是「后端要求确认」这件事，不是「有没有命中」。
// 写成「有命中就必须勾选」会让 block 级命中的卡永远无法入库（那道闸在 ok 上）。
check(
  '有命中但后端不要求确认、未勾选 → 仍允许（闸在 ok 上，不重复拦）',
  canImportPersona(
    makeView({
      requires_scan_ack: false,
      scan_hits: [{ rule_id: 'instruction_override', offset: 0, length: 4, level: 'block' }],
      ok: false,
    }),
    false,
  ),
  false,
);

check(
  '有命中但后端不要求确认、ok=true → 允许',
  canImportPersona(makeView({ requires_scan_ack: false }), false),
  true,
);

// ── 展示映射：评级与规则名 ────────────────────────────────────

checkStr('评级 general', personaRatingLabel('general'), '通用');
checkStr('评级 teen', personaRatingLabel('teen'), '青少年');
checkStr('评级 mature 必须显式打标', personaRatingLabel('mature'), '成人（已打标）');
checkStr('未知评级原样返回', personaRatingLabel('weird'), 'weird');

checkStr(
  '规则 instruction_override',
  personaRuleLabel('instruction_override'),
  '指令覆盖（会阻断导入）',
);
checkStr(
  '规则 memory_poison 标为需人工确认',
  personaRuleLabel('memory_poison'),
  '记忆投毒（需人工确认）',
);
checkStr('未知规则原样返回 rule_id', personaRuleLabel('future_rule'), 'future_rule');

console.log(
  failed === 0
    ? `\n结论：全部通过（${total} 项断言）`
    : `\n结论：${failed} / ${total} 项断言失败`,
);
if (failed > 0) process.exitCode = 1;
