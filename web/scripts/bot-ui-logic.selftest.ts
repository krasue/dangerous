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
  avatarErrorText,
  defaultSlotOpenMap,
  genderHint,
  genderOptions,
  genderPatchValue,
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

// ── 头像错误文案：认得的码给可执行建议，认不得的原样退回 ────────

checkStr(
  '头像 404 提示去刷新列表',
  avatarErrorText({ code: 'not_found', message: '机器人不存在' }),
  '该机器人已不存在，请返回列表刷新后重试',
);
checkStr(
  '头像 403 提示没权限（不泄露内部信息）',
  avatarErrorText({ code: 'forbidden', message: '需要管理员权限' }),
  '当前账号没有管理员权限，无法修改机器人头像',
);
checkStr(
  '头像格式不支持时让人换格式',
  avatarErrorText({ code: 'unsupported_image_format', message: 'unsupported' }),
  '这张图的格式不支持，请换 JPG / PNG / GIF / WebP',
);
checkStr(
  '头像 413 说清上限',
  avatarErrorText({ code: 'payload_too_large', message: 'too big' }),
  '图片太大了（上限 10MB），请换一张小一点的',
);
checkStr(
  '未知错误码原样退回后端 message',
  avatarErrorText({ code: 'weird_new_code', message: '后端新加的说明' }),
  '后端新加的说明',
);
checkStr(
  '空 code + 有 message → 用 message',
  avatarErrorText({ message: '无法识别这张图片，请重新选择' }),
  '无法识别这张图片，请重新选择',
);
checkStr('没有任何信息时给兜底文案', avatarErrorText(null), '头像操作失败，请重试');
checkStr('字符串异常也能显示', avatarErrorText('网络错误，上传失败'), '网络错误，上传失败');
checkStr(
  'message 前后空白被裁掉',
  avatarErrorText({ message: '  压缩失败  ' }),
  '压缩失败',
);
checkStr(
  'CompressError 的 empty_file 有专门提示',
  avatarErrorText({ code: 'empty_file', message: 'empty' }),
  '没有选中任何图片（或文件是不是 0 字节），请重新选择',
);

// ── 性别：编辑页不给「未设置」，提交值不得是 NaN ──────────────
//
// 这条钉的是「改性别点保存 → 提示已保存但没变」那个 bug 的两个面：
//   1. patchBody 漏了 gender（已补，见 BotEditPage.save()）；
//   2. 就算补上，PATCH 也永远清不回「未设置」（*int16 + JSON null 不可区分），
//      所以编辑页不能给这个按钮 —— 否则就是让人点一个承诺不了的操作。

const gendersNew = genderOptions(true);
check('新建页有 4 个性别选项', gendersNew.length === 4, true);
check('新建页第一个是「未设置」', gendersNew[0].v === '' && gendersNew[0].l === '未设置', true);
check('新建页含「男」', gendersNew.some((o) => o.v === '1' && o.l === '男'), true);

const gendersEdit = genderOptions(false);
check('编辑页只剩 3 个选项', gendersEdit.length === 3, true);
check('编辑页**不含**空串项（不许出现「未设置」按钮）', gendersEdit.some((o) => o.v === ''), false);
check('编辑页仍有「未知 / 男 / 女」', gendersEdit.map((o) => o.l).join(',') === '未知,男,女', true);

checkStr('空串 → null（不修改）', String(genderPatchValue('')), 'null');
checkStr('空白串 → null', String(genderPatchValue('   ')), 'null');
checkStr('未知 0 保持 0（不能被当成 falsy 丢掉）', String(genderPatchValue('0')), '0');
checkStr('男 → 1', String(genderPatchValue('1')), '1');
checkStr('女 → 2', String(genderPatchValue('2')), '2');
checkStr('非法值 → null（而不是 NaN，NaN 会被 JSON 序列化成 null）', String(genderPatchValue('abc')), 'null');

checkStr('新建页提示可以留未设置', genderHint(true, ''), '可先选「未设置」；保存后无法再改回未设置。');
checkStr(
  '编辑页 + 当前未设置时说明无法改回',
  genderHint(false, ''),
  '性别仅展示；当前未设置，选定后无法再改回未设置。',
);
checkStr(
  '编辑页 + 已设置时说明无法改回',
  genderHint(false, '1'),
  '性别仅展示；设置后无法再改回未设置。',
);

console.log(
  failed === 0
    ? `\n结论：全部通过（${total} 项断言）`
    : `\n结论：${failed} / ${total} 项断言失败`,
);
if (failed > 0) process.exitCode = 1;
