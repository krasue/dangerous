// 知识与记忆前端判据的自测（不引入任何 npm 依赖、不进 vite build、不参与 tsc）。
//
// 为什么值得单独一个文件：本仓没有 React 组件测试框架，界面行为只能靠人点。
// 但「没预览不许导入」「记忆没归属用户不许导入」是这套界面的**纪律**——
// 跳过预览的代价是运营方把一份 20 KB 文档按错误的切块倒进库里，而没有批量撤销，
// 只能一条条删。把纪律写成断言之后，将来有人为了省事把预览那道闸去掉，
// `npm run build` 会红，而不是等运营方真的导入错一次才发现。
//
// 跑法（Node ≥ 22.6，仓库 engines 要求 >=22）：
//   node --experimental-strip-types web/scripts/learning-logic.selftest.ts
//
// 只 import 那个**零依赖**的 learningLogic.ts。别改成 import botApi.ts ——
// 它链到 ../../../api（fetch / localStorage），在 Node 的 ESM 解析下会因为
// 扩展名缺失直接 ERR_MODULE_NOT_FOUND。
import assert from 'node:assert/strict';
import {
  MAX_BODY_CHARS,
  MEMORY_KIND_OPTIONS,
  SPLIT_RULE_HINT,
  canImport,
  canLoadList,
  canPreview,
  clipText,
  deltaValue,
  hardSplitWarning,
  importOutcomeSummary,
  isSelfLearned,
  kindLabel,
  learningErrorText,
  pageLabel,
  sourceLabel,
  sourceTagClass,
  splitPreviewSummary,
  statValue,
} from '../src/pages/sub/admin/learningLogic.ts';

let failed = 0;
let total = 0;

/** 一条用例；断言失败只记一次失败，不影响后面的用例。 */
function test(name: string, fn: () => void): void {
  total += 1;
  try {
    fn();
    console.log(`ok   ${name}`);
  } catch (e) {
    failed += 1;
    console.log(`FAIL ${name}`);
    console.log(`       ${e instanceof Error ? e.message : String(e)}`);
  }
}

/** 文案里必须出现某个词（只断言 ok:false 是不够的：原因写错了也照样绿）。 */
function mustInclude(haystack: string, needle: string, what: string): void {
  assert.ok(
    haystack.indexOf(needle) >= 0,
    `${what}：期望包含 ${JSON.stringify(needle)}，实际 ${JSON.stringify(haystack)}`,
  );
}

function mustEqual<T>(got: T, want: T, what: string): void {
  assert.deepEqual(got, want, `${what}：期望 ${JSON.stringify(want)}，实际 ${JSON.stringify(got)}`);
}

// ── 常量：从后端源码抄来的两个数 ───────────────────────────────

test('MaxBodyChars 与后端 learn.MaxBodyChars 一致（4000）', () => {
  mustEqual(MAX_BODY_CHARS, 4000, 'MAX_BODY_CHARS');
});

test('切块规则说明要同时提到小标题、空行分段与 4000 字（三级规则，不是只有小标题）', () => {
  mustInclude(SPLIT_RULE_HINT, '小标题', 'SPLIT_RULE_HINT');
  mustInclude(SPLIT_RULE_HINT, '空行分段', 'SPLIT_RULE_HINT');
  mustInclude(SPLIT_RULE_HINT, '4000', 'SPLIT_RULE_HINT');
});

// ── sourceLabel / isSelfLearned ──────────────────────────────

test('来源 admin → 后台录入', () => {
  mustEqual(sourceLabel('admin'), '后台录入', 'sourceLabel(admin)');
});

test('来源 cli → 命令行', () => {
  mustEqual(sourceLabel('cli'), '命令行', 'sourceLabel(cli)');
});

test('来源 extract → 它自己学的（v0.52.0 起 import 落 admin，extract 只剩抽取管线）', () => {
  const label = sourceLabel('extract');
  mustEqual(label, '它自己学的', 'sourceLabel(extract)');
});

test('来源 chat → 对话沉淀', () => {
  mustEqual(sourceLabel('chat'), '对话沉淀', 'sourceLabel(chat)');
});

test('未知来源原样返回（服务端加新枚举时界面不该崩、也不该空白）', () => {
  mustEqual(sourceLabel('future_source'), 'future_source', 'sourceLabel(未知)');
  mustEqual(sourceLabel(''), '', 'sourceLabel(空串)');
});

test('isSelfLearned 只对 extract 为真', () => {
  mustEqual(isSelfLearned('extract'), true, 'isSelfLearned(extract)');
  mustEqual(isSelfLearned('admin'), false, 'isSelfLearned(admin)');
  mustEqual(isSelfLearned('cli'), false, 'isSelfLearned(cli)');
  mustEqual(isSelfLearned(''), false, 'isSelfLearned(空串)');
});

test('sourceTagClass：extract 用 warn 色，其它不带附加 class', () => {
  mustEqual(sourceTagClass('extract'), 'bot-persona-tag--warn', 'sourceTagClass(extract)');
  mustEqual(sourceTagClass('admin'), '', 'sourceTagClass(admin)');
  mustEqual(sourceTagClass(''), '', 'sourceTagClass(空串)');
});

// ── kindLabel / 类别选项 ─────────────────────────────────────

test('kind 四个取值都有中文名，未知原样返回', () => {
  mustEqual(kindLabel('knowledge'), '知识', 'kindLabel(knowledge)');
  mustEqual(kindLabel('fact'), '事实', 'kindLabel(fact)');
  mustEqual(kindLabel('episode'), '经历', 'kindLabel(episode)');
  mustEqual(kindLabel('relation'), '关系', 'kindLabel(relation)');
  mustEqual(kindLabel('weird'), 'weird', 'kindLabel(未知)');
});

test('记忆类别选项只给 fact / episode / relation（知识 tab 不摆选项）', () => {
  mustEqual(MEMORY_KIND_OPTIONS.length, 3, 'MEMORY_KIND_OPTIONS.length');
  mustEqual(MEMORY_KIND_OPTIONS[0].value, 'fact', '第一项');
  mustEqual(MEMORY_KIND_OPTIONS[2].value, 'relation', '第三项');
  const hasKnowledge = MEMORY_KIND_OPTIONS.some((k) => k.value === 'knowledge');
  mustEqual(hasKnowledge, false, '不应包含 knowledge');
});

// ── canPreview：两个「注定白做」的拦法 ────────────────────────

test('canLoadList：知识 tab 恒可拉列表（不需要 owner）', () => {
  const r = canLoadList({ scope: 'bot', ownerUsername: '' });
  mustEqual(r.ok, true, 'ok');
});

test('canLoadList：记忆 tab 没 owner → 拦下，原因点名「归属用户」', () => {
  const r = canLoadList({ scope: 'user', ownerUsername: '  ' });
  mustEqual(r.ok, false, 'ok');
  mustInclude(String(r.reason), '归属用户', 'reason');
});

test('canLoadList：记忆 tab 有 owner → 放行', () => {
  const r = canLoadList({ scope: 'user', ownerUsername: 'lisi' });
  mustEqual(r.ok, true, 'ok');
});

test('canLoadList：scope 异常 → 拦下（刷按钮/加载按钮共用同一道闸）', () => {
  const r = canLoadList({ scope: 'room', ownerUsername: '' });
  mustEqual(r.ok, false, 'ok');
  mustInclude(String(r.reason), '范围异常', 'reason');
});

test('知识 + 有正文 → 可以预览', () => {
  const r = canPreview({ scope: 'bot', ownerUsername: '', text: '## 营业时间\n10:00–22:00' });
  mustEqual(r.ok, true, 'ok');
  mustEqual(r.reason, undefined, 'reason');
});

test('正文为空 → 拦下，原因要说明「先贴文档」', () => {
  const r = canPreview({ scope: 'bot', ownerUsername: '', text: '   \n\t ' });
  mustEqual(r.ok, false, 'ok');
  mustInclude(String(r.reason), '正文为空', 'reason');
});

test('记忆没填归属用户 → 拦下，原因要点名「归属用户」', () => {
  const r = canPreview({ scope: 'user', ownerUsername: '   ', text: '他很喜欢猫' });
  mustEqual(r.ok, false, 'ok');
  mustInclude(String(r.reason), '归属用户', 'reason');
});

test('记忆填了归属用户 → 可以预览', () => {
  const r = canPreview({ scope: 'user', ownerUsername: ' lisi ', text: '他很喜欢猫' });
  mustEqual(r.ok, true, 'ok');
});

test('scope 异常 → 拦下（不把注定 400 的请求发出去）', () => {
  const r = canPreview({ scope: 'room', ownerUsername: '', text: '正文' });
  mustEqual(r.ok, false, 'ok');
  mustInclude(String(r.reason), '范围异常', 'reason');
});

// ── canImport：六种组合（纪律的核心）─────────────────────────

test('组合1：知识 + 有正文 + 已预览 → 允许导入', () => {
  const r = canImport({ scope: 'bot', ownerUsername: '', text: '## 退款\n7 天内', previewed: true, chunks: 3 });
  mustEqual(r.ok, true, 'ok');
});

test('组合2：知识 + 有正文 + 未预览 → 拦下，原因必须提到「预览」', () => {
  const r = canImport({ scope: 'bot', ownerUsername: '', text: '## 退款\n7 天内', previewed: false, chunks: 0 });
  mustEqual(r.ok, false, 'ok');
  mustInclude(String(r.reason), '预览', 'reason');
});

test('组合3：记忆 + 有归属用户 + 已预览 → 允许导入', () => {
  const r = canImport({
    scope: 'user', ownerUsername: 'lisi', text: '他住在成都', previewed: true, chunks: 1,
  });
  mustEqual(r.ok, true, 'ok');
});

test('组合4：记忆 + 没归属用户 + 已预览 → 拦下，原因点名「归属用户」', () => {
  const r = canImport({ scope: 'user', ownerUsername: '', text: '他住在成都', previewed: true, chunks: 0 });
  mustEqual(r.ok, false, 'ok');
  mustInclude(String(r.reason), '归属用户', 'reason');
});

test('组合5：知识 + 正文为空 + 已预览 → 拦下，原因点名「正文为空」', () => {
  const r = canImport({ scope: 'bot', ownerUsername: '', text: '  ', previewed: true, chunks: 0 });
  mustEqual(r.ok, false, 'ok');
  mustInclude(String(r.reason), '正文为空', 'reason');
});

test('组合6：记忆 + 没归属用户 + 未预览 → 仍拦在归属用户（先说最该改的那件事）', () => {
  const r = canImport({ scope: 'user', ownerUsername: '', text: '他住在成都', previewed: false, chunks: 0 });
  mustEqual(r.ok, false, 'ok');
  mustInclude(String(r.reason), '归属用户', 'reason');
});

test('组合7：记忆 + 有归属用户 + 未预览 → 拦在「预览」上', () => {
  const r = canImport({
    scope: 'user', ownerUsername: 'lisi', text: '他住在成都', previewed: false, chunks: 0,
  });
  mustEqual(r.ok, false, 'ok');
  mustInclude(String(r.reason), '预览', 'reason');
});

test('组合8：scope 异常 + 已预览 + 有正文 → 拦在范围上', () => {
  const r = canImport({ scope: 'all', ownerUsername: '', text: '正文', previewed: true, chunks: 1 });
  mustEqual(r.ok, false, 'ok');
  mustInclude(String(r.reason), '范围异常', 'reason');
});

// 🔴 最值得钉的一条：预览成功了，但切出来 0 块。
// split.go 对「全空白」直接返回 nil（chunks=0），点下去等于白打一次请求、
// 回来一句「新增 0 条」。这条闸只在 canImport 的 chunks>0 上，没有测试就没人守着。
test('组合9：已预览但 chunks=0 → 不可导入，原因点名「分块」', () => {
  const r = canImport({ scope: 'bot', ownerUsername: '', text: '正文', previewed: true, chunks: 0 });
  mustEqual(r.ok, false, 'ok');
  mustInclude(String(r.reason), '分块', 'reason');
});

test('组合10：已预览 + chunks=1 → 可导入（上一条闸不能顺手把正常路径也拦掉）', () => {
  const r = canImport({ scope: 'bot', ownerUsername: '', text: '正文', previewed: true, chunks: 1 });
  mustEqual(r.ok, true, 'ok');
});

// ── splitPreviewSummary：too_long 是「几块」，不是「有没有」──

test('切不出分块 → 说明文档是空的', () => {
  const s = splitPreviewSummary({ chunks: 0, tooLong: 0 });
  mustInclude(s, '切不出', '文案');
});

test('tooLong=0 → 不含「硬切」字样（没硬切就别吓人），且报出块数', () => {
  const s = splitPreviewSummary({ chunks: 12, tooLong: 0 });
  assert.equal(s.indexOf('硬切'), -1, `不该提硬切，实际 ${JSON.stringify(s)}`);
  mustInclude(s, '12', '文案');
});

test('tooLong=3 → 文案里必须出现「3」与 4000（管理员要知道去改几处）', () => {
  const s = splitPreviewSummary({ chunks: 12, tooLong: 3 });
  mustInclude(s, '其中 3 块', '文案');
  mustInclude(s, '4000', '文案');
});

test('hardSplitWarning：没硬切时返回空串（界面据此不渲染红框）', () => {
  mustEqual(hardSplitWarning({ tooLong: 0 }), '', 'hardSplitWarning(0)');
});

test('hardSplitWarning：有硬切时报出块数', () => {
  const s = hardSplitWarning({ tooLong: 2 });
  mustInclude(s, '有 2 块', '文案');
  mustInclude(s, '4000', '文案');
});

test('importOutcomeSummary：无硬切 → 只报新增/重复，不染红', () => {
  const out = importOutcomeSummary({ added: 5, duplicates: 1, tooLong: 0 });
  mustEqual(out.warn, false, 'warn');
  mustInclude(out.text, '新增 5 条', '文案');
  mustInclude(out.text, '重复跳过 1 条', '文案');
  assert.equal(out.text.indexOf('硬切'), -1, `不该提硬切，实际 ${JSON.stringify(out.text)}`);
});

test('importOutcomeSummary：有硬切 → 报出块数并置 warn', () => {
  const out = importOutcomeSummary({ added: 5, duplicates: 1, tooLong: 2 });
  mustEqual(out.warn, true, 'warn');
  mustInclude(out.text, '有 2 块', '文案');
});

// ── pageLabel：三种边界 ─────────────────────────────────────

test('0 条', () => {
  mustEqual(pageLabel(0, 0, 50), '共 0 条', 'pageLabel(0,0,50)');
});

test('恰好一整页', () => {
  mustEqual(pageLabel(50, 0, 50), '第 1–50 条 / 共 50 条', 'pageLabel(50,0,50)');
});

test('中间页', () => {
  mustEqual(pageLabel(237, 50, 50), '第 51–100 条 / 共 237 条', 'pageLabel(237,50,50)');
});

test('最后一页不满', () => {
  mustEqual(pageLabel(237, 200, 50), '第 201–237 条 / 共 237 条', 'pageLabel(237,200,50)');
});

test('offset 越过末尾（删完 total 变小）→ 回「共 M 条」，不编造空区间', () => {
  mustEqual(pageLabel(40, 50, 50), '共 40 条', 'pageLabel(40,50,50)');
});

test('limit 非法兜底', () => {
  mustEqual(pageLabel(10, 0, 0), '共 10 条', 'pageLabel(10,0,0)');
});

// ── 统计 / 截断 ─────────────────────────────────────────────

test('统计未加载 → 「—」（不挡住下面的功能）', () => {
  mustEqual(statValue(null, 'bot_items'), '—', 'statValue(null)');
  mustEqual(deltaValue(null), '—', 'deltaValue(null)');
});

test('统计有值 → 数字原样；近 24h 带正号', () => {
  const stats = { bot_items: 7, user_items: 3, users: 2, last_24h: 5 };
  mustEqual(statValue(stats, 'bot_items'), '7', 'statValue(bot_items)');
  mustEqual(statValue(stats, 'users'), '2', 'statValue(users)');
  mustEqual(deltaValue(stats), '+5', 'deltaValue');
});

test('长正文截断加省略号，短正文原样', () => {
  mustEqual(clipText('短', 10), '短', 'clipText(短)');
  const long = '一'.repeat(20);
  const clipped = clipText(long, 5);
  mustEqual(clipped, '一一一一一…', 'clipText(长)');
  mustEqual(clipText('随便', 0), '', 'clipText(max=0)');
});

// ── learningErrorText：每种码都要说「下一步改什么」───────────

test('owner_required 点名归属用户', () => {
  mustInclude(learningErrorText('owner_required', ''), '归属用户', '文案');
});

test('owner_not_found 说明账号不可用', () => {
  mustInclude(learningErrorText('owner_not_found', ''), '不存在或不可用', '文案');
});

test('learning_invalid 带上服务端原文', () => {
  mustInclude(learningErrorText('learning_invalid', 'body 不能为空'), 'body 不能为空', '文案');
});

test('not_found / db_unavailable / forbidden / internal 各有专门文案', () => {
  mustInclude(learningErrorText('not_found', ''), '不存在', 'not_found');
  mustInclude(learningErrorText('db_unavailable', ''), '未启用', 'db_unavailable');
  mustInclude(learningErrorText('forbidden', ''), '权限', 'forbidden');
  mustInclude(learningErrorText('internal', ''), '服务端错误', 'internal');
});

test('未知码回落到服务端 message；message 也为空时给可读兜底', () => {
  mustEqual(learningErrorText('some_new_code', '自定义说明'), '自定义说明', '未知码');
  mustInclude(learningErrorText('some_new_code', ''), 'some_new_code', '未知码空 message');
});

console.log(
  failed === 0
    ? `\n结论：全部通过（${total} 项断言）`
    : `\n结论：${failed} / ${total} 项断言失败`,
);
if (failed > 0) process.exit(1);
