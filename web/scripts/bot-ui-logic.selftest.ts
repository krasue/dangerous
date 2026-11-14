// 机器人编辑页前端判据的自测（不引入任何 npm 依赖、不进 vite build）。
//
// 跑法（Node ≥ 22.6，仓库 engines 要求 >=22）：
//   node --experimental-strip-types web/scripts/bot-ui-logic.selftest.ts
//
// 失败时退出码为 1。
// 只 import 那个**零依赖**的 botUiLogic.ts —— 别改成 import BotEditPage.tsx /
// botApi.ts，它们链到 React / fetch / localStorage，在 Node 的 ESM 解析下会因为
// 扩展名缺失或 DOM 全局对象不存在直接崩。
import {
  BOT_SLOTS,
  defaultSlotOpenMap,
  slotSummaryLine,
  stripScheme,
} from '../src/pages/sub/admin/botUiLogic.ts';
import { friendApplyOutcome } from '../src/pages/sub/friendApplyLogic.ts';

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

// ── 默认展开：新建页全展开，编辑页只展开主模型那张 ──────────────

check('新建页：槽 1 展开', defaultSlotOpenMap(BOT_SLOTS, 1, true)[1], true);
check('新建页：槽 2 展开', defaultSlotOpenMap(BOT_SLOTS, 1, true)[2], true);
check('新建页：槽 3 展开', defaultSlotOpenMap(BOT_SLOTS, 1, true)[3], true);

check('编辑页主模型=1：槽 1 展开', defaultSlotOpenMap(BOT_SLOTS, 1, false)[1], true);
check('编辑页主模型=1：槽 2 收起', defaultSlotOpenMap(BOT_SLOTS, 1, false)[2], false);
check('编辑页主模型=1：槽 3 收起', defaultSlotOpenMap(BOT_SLOTS, 1, false)[3], false);

check('编辑页主模型=2：槽 1 收起', defaultSlotOpenMap(BOT_SLOTS, 2, false)[1], false);
check('编辑页主模型=2：槽 2 展开', defaultSlotOpenMap(BOT_SLOTS, 2, false)[2], true);

// 三张卡必须都有键，否则 BotModelSlotCard 的 open 会是 undefined（受控组件里
// undefined 等于「收起」，但父组件再切一次就会变成「展开」——行为不确定）。
check(
  '默认展开表覆盖三个槽位',
  Object.keys(defaultSlotOpenMap(BOT_SLOTS, 3, false)).length === 3,
  true,
);
check(
  '编辑页主模型=3 时恰好只有一张展开',
  Object.keys(defaultSlotOpenMap(BOT_SLOTS, 3, false)).filter(
    (k) => defaultSlotOpenMap(BOT_SLOTS, 3, false)[Number(k)],
  ).length === 1,
  true,
);
check(
  '新建页三张全展开',
  Object.keys(defaultSlotOpenMap(BOT_SLOTS, 1, true)).filter(
    (k) => defaultSlotOpenMap(BOT_SLOTS, 1, true)[Number(k)],
  ).length === 3,
  true,
);

// ── 摘要行：去掉协议前缀、缺字段时如实说 ──────────────────────

checkStr('去 https 前缀', stripScheme('https://api.deepseek.com/v1'), 'api.deepseek.com/v1');
checkStr('去 http 前缀', stripScheme('http://localhost:11434/v1'), 'localhost:11434/v1');
checkStr('大写协议也认', stripScheme('HTTPS://Api.X.com'), 'Api.X.com');
checkStr('无协议原样返回', stripScheme('api.deepseek.com/v1'), 'api.deepseek.com/v1');
checkStr('空串原样返回', stripScheme(''), '');
checkStr('只有协议时返回空串', stripScheme('https://'), '');

checkStr(
  '摘要：模型 + 主机',
  slotSummaryLine({ model: 'deepseek-chat', base_url: 'https://api.deepseek.com/v1' }),
  'deepseek-chat · api.deepseek.com/v1',
);
checkStr(
  '摘要：两边都空 → 未配置',
  slotSummaryLine({ model: '', base_url: '' }),
  '未配置',
);
checkStr(
  '摘要：空槽位（首尾空白也算空）',
  slotSummaryLine({ model: '   ', base_url: '  ' }),
  '未配置',
);
checkStr(
  '摘要：只填了主机',
  slotSummaryLine({ model: '', base_url: 'https://api.deepseek.com/v1' }),
  '未填模型名 · api.deepseek.com/v1',
);
checkStr(
  '摘要：只填了模型名',
  slotSummaryLine({ model: 'qwen3', base_url: '' }),
  'qwen3 · 未填 Base URL',
);
checkStr('摘要：view 缺失也不炸', slotSummaryLine(null), '未配置');
checkStr('摘要：undefined 也不炸', slotSummaryLine(undefined), '未配置');

// ── 加好友结局：只有明确 accepted 才算已加上 ──────────────────

checkStr('机器人自动通过', friendApplyOutcome({ status: 'accepted' }), 'accepted');
checkStr('普通待审申请', friendApplyOutcome({ status: 'pending' }), 'pending');
checkStr('老后端不回 status → 按待审处理', friendApplyOutcome({ request_id: 7 }), 'pending');
checkStr('空响应 → 按待审处理', friendApplyOutcome(null), 'pending');
checkStr('undefined → 按待审处理', friendApplyOutcome(undefined), 'pending');
checkStr('大小写不符不算通过', friendApplyOutcome({ status: 'ACCEPTED' }), 'pending');

console.log(
  failed === 0
    ? `\n结论：全部通过（${total} 项断言）`
    : `\n结论：${failed} / ${total} 项断言失败`,
);
if (failed > 0) process.exitCode = 1;
