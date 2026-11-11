// 公众号编辑器「块模型」的 round-trip 自测（不引入任何 npm 依赖、不进 vite build）。
//
// 被测对象是 `ArticleEditPage.tsx` 里 `// ── 块模型开始 … // ── 块模型结束` 之间
// 那段纯 TS。这一段没有 import（唯一外部依赖是 newId()），所以本脚本把它**原样
// 抽出来**、前面贴一个 newId() 桩、写到临时 .mts 再动态 import —— 测的是真源码，
// 不是抄一份副本。以后改块模型，这里会自动跟着变。
//
// 为什么放在 web/scripts/ 而不是 web/src/：
//   · tsconfig 的 include 只有 ["src", "vite.config.ts"]，放这里才不会被
//     `noUnusedLocals` / `types: ["vite/client"]` 约束到（本文件用了 node:fs）；
//   · server/internal/httpapi/browser_compat_test.go 会遍历 web/src 查禁用 API，
//     测试脚本不该被卷进那条契约；
//   · 它在 src 之外，vite 的产物里永远不会有它。
//
// 跑法（Node ≥ 22.6，仓库 engines 要求 >=22）：
//   node --experimental-strip-types web/scripts/article-blocks.selftest.ts
//
// 失败退出码 1，可以直接挂 CI。
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

const HERE = new URL('.', import.meta.url);
const REPO = new URL('../..', HERE);
const EDITOR = new URL('../src/pages/sub/ArticleEditPage.tsx', HERE);

const START = '// ── 块模型开始';
const END = '// ── 块模型结束';

const editorSrc = readFileSync(EDITOR, 'utf8');
const from = editorSrc.indexOf(START);
const to = editorSrc.indexOf(END);
if (from < 0 || to < 0 || to <= from) {
  console.error('在 ArticleEditPage.tsx 里找不到「块模型开始/结束」两个锚点，自测无法运行。');
  process.exit(1);
}

const STUB = 'let __seq = 0;\nfunction newId(): string { __seq += 1; return "id" + __seq; }\n';
const dir = mkdtempSync(join(tmpdir(), 'blk-rt-'));
const modPath = join(dir, 'blocks.mts');
writeFileSync(modPath, STUB + editorSrc.slice(from, to), 'utf8');

interface Block {
  kind: string;
  text: string;
  items?: string[];
  rows?: string[][];
  sep?: string;
  level?: number;
  ordered?: boolean;
}
interface BlocksApi {
  parseBlocks(md: string): Block[];
  serializeBlocks(bs: Block[]): string;
  serializeBlock(b: Block): string;
  blockIsEmpty(b: Block): boolean;
}

const api: BlocksApi = await import(pathToFileURL(modPath).href);
const { parseBlocks, serializeBlocks, serializeBlock, blockIsEmpty } = api;

/** 剥掉块标记，只留内容文本 —— 用来判「内容有没有丢」。 */
function plain(md: string): string {
  const out: string[] = [];
  for (const raw of (md || '').replace(/\r\n?/g, '\n').split('\n')) {
    let l = raw;
    l = l.replace(/^ {0,3}#{1,6}\s+/, '');
    l = l.replace(/^ {0,3}>\s?/, '');
    l = l.replace(/^([-*+]|\d{1,9}[.)])\s+/, '');
    if (/^ {0,3}(```+|~~~+)[A-Za-z0-9_+.-]*\s*$/.test(l)) continue;
    if (/^ {0,3}\|?[ \t]*:?-{2,}.*$/.test(l)) continue;
    l = l.replace(/!\[[^\]]*\]\(\/api\/v1\/images\/[A-Za-z0-9_]+\)/g, '');
    l = l.trim();
    if (l) out.push(l);
  }
  return out.join('\n');
}

const kinds = (bs: Block[]) => bs.map((b) => b.kind).join(',');
const trimAll = (bs: Block[]) => bs.filter((b) => !blockIsEmpty(b));

let failed = 0;
function fail(msg: string) {
  failed += 1;
  console.log(`FAIL ${msg}`);
}

// ── 一、整篇 round-trip：幂等 + 块类型序列稳定 + 内容零丢失 ──────────────
const TYPICAL = [
  '> 这是导语：一篇讲同步机制的文章，开头先给结论。',
  '',
  '## 一、为什么要做联邦同步',
  '',
  '单节点部署够用，但**多节点**才是这个项目的目标。同步的核心是三个游标：',
  '目录、文章、互动。',
  '',
  '1. 目录游标记录账号与群的变更',
  '2. 文章游标记录文章的增删改',
  '3. 互动游标记录评论与点赞',
  '',
  '## 二、实现要点',
  '',
  '- 每个节点保存自己的出站队列',
  '- 对端不可达时按退避重试，最多 20 次',
  '- 墓碑（tombstone）单向置位，删了不会复活',
  '',
  '```go',
  'func digestNeedsFullResync(before, now string) bool {',
  '\treturn false',
  '}',
  '```',
  '',
  '![](/api/v1/images/abc123_XYZ)',
  '',
  '## 三、性能数据',
  '',
  '| 场景 | 条数 | 耗时 |',
  '| --- | --- | --- |',
  '| 首次全量 | 1000 | 3.2s |',
  '| 增量 | 10 | 40ms |',
  '',
  '---',
  '',
  '以上就是全部内容。',
  '',
].join('\n');

const WEIRD = [
  '# 一级标题',
  '',
  '#### 四级标题',
  '',
  '##　全角空格开头的标题',
  '',
  '###没有空格的井号不是标题',
  '',
  '> 引用第一行',
  '> 引用第二行',
  '>',
  '> 引用里的空行',
  '',
  '> > 嵌套引用',
  '',
  '    // 四空格缩进代码（不认，降级成段落保留原文）',
  '    fmt.Println("hi")',
  '',
  '- 顶层列表项',
  '    - 缩进子项（不认，落进上一段）',
  '- [ ] 任务项一',
  '- [x] 任务项二',
  '',
  '~~~',
  '使用波浪号围栏',
  '~~~',
  '',
  '3) 从 3 开始的有序列表',
  '4) 第二项',
  '',
  '<div class="raw">HTML 片段原样保留</div>',
  '',
  '行尾两个空格是硬换行  ',
  '第二行还在同一段',
  '',
  '| 单列表格 |',
  '| --- |',
  '| 只有一列 |',
  '',
  '```',
  '未闭合的围栏吃到文件尾',
  '',
].join('\n');

const samples: Array<[string, string]> = [
  ['README.md（真实仓库文档）', readFileSync(new URL('README.md', REPO), 'utf8')],
  ['FEATURES.md（真实仓库文档）', readFileSync(new URL('FEATURES.md', REPO), 'utf8')],
  ['构造：典型公众号文章', TYPICAL],
  ['构造：刁钻构造（降级路径）', WEIRD],
];

console.log('── 一、整篇 round-trip ──────────────────────────────');
for (const [name, md] of samples) {
  const b1 = parseBlocks(md);
  const s1 = serializeBlocks(trimAll(b1));
  const b2 = parseBlocks(s1);
  const s2 = serializeBlocks(trimAll(b2));
  const stable = s1 === s2;
  const sameKinds = kinds(b1) === kinds(b2);
  const noLoss = plain(md) === plain(s1);
  const ok = stable && sameKinds && noLoss;
  if (!ok) fail(`${name}: 幂等=${stable} 块序列一致=${sameKinds} 内容零丢失=${noLoss}`);
  console.log(
    `${ok ? 'ok  ' : 'FAIL'} ${name}：${b1.length} 块 → 幂等 ${stable ? 'yes' : 'NO'}` +
      `，块序列 ${sameKinds ? '一致' : '不一致'}，内容${noLoss ? '零丢失' : '有丢失'}` +
      `（${plain(md).length} → ${plain(s1).length} 字符）`,
  );
}

// ── 二、定点断言 ────────────────────────────────────────────────────
console.log('\n── 二、定点断言 ────────────────────────────────────');
function eq(name: string, got: unknown, want: unknown) {
  const g = JSON.stringify(got);
  const w = JSON.stringify(want);
  if (g !== w) fail(`${name}\n       期望 ${w}\n       实际 ${g}`);
  else console.log(`ok   ${name}`);
}
const one = (md: string): Block => {
  const bs = parseBlocks(md);
  if (bs.length !== 1) throw new Error(`期望 1 块，得到 ${bs.length}：${md}`);
  return bs[0];
};

eq('导语 = 文档第一个引用块', one('> 导语').kind, 'intro');
eq('非首块的引用是 quote', parseBlocks('段落\n\n> 引用').map((b) => b.kind), ['para', 'quote']);
eq('标题层级保留 ###', one('### 小标题').level, 3);
eq('无序列表保留 - 导出', serializeBlock(one('- 甲\n- 乙')), '- 甲\n- 乙');
eq('有序列表导出为 1. 2.', serializeBlock(one('3) 甲\n4) 乙')), '1. 甲\n2. 乙');
eq('代码围栏语言保留', serializeBlock(one('```go\nx := 1\n```')), '```go\nx := 1\n```');
eq('图片 blob 与 alt 保留', serializeBlock(one('![说明](/api/v1/images/ab_1)')), '![说明](/api/v1/images/ab_1)');
eq('外部图片降级为 para（不丢）', one('![x](https://e.com/a.png)').kind, 'para');
eq('分隔线落在 para 但原文保留', serializeBlock(one('---')), '---');
eq('缩进代码降级为 para 且原文不变', serializeBlock(one('    code()')), '    code()');
eq('HTML 片段降级为 para 且原文不变', serializeBlock(one('<div>x</div>')), '<div>x</div>');
eq('空块判定：空标题', blockIsEmpty(one('## ')), true);
eq('空块判定：有内容的段落', blockIsEmpty(one('a')), false);
eq('空块判定：列表全空', blockIsEmpty(one('- \n- ')), true);
eq('段内换行保留', serializeBlock(one('第一行\n第二行')), '第一行\n第二行');
eq('硬换行两个空格保留', serializeBlock(one('第一行  \n第二行')), '第一行  \n第二行');

// ── 三、表格对齐（v0.38.5 修复项，必须有独立用例）───────────────────
console.log('\n── 三、表格对齐 ────────────────────────────────────');
const ALIGNED = '| 左 | 中 | 右 |\n|:---|:---:|---:|\n| a | b | c |';
eq('对齐分隔行 parse→serialize 后与原文逐字节一致', serializeBlock(one(ALIGNED)), ALIGNED);
eq(
  '三种对齐都保住（含原文里的空格差异）',
  serializeBlock(one('| 左 | 右 |\n| :--- | ---: |\n| a | b |')),
  '| 左 | 右 |\n| :--- | ---: |\n| a | b |',
);
{
  // 打开一篇带对齐的文章 → 保存：整篇 round-trip 后分隔行不能变。
  const doc = `## 数据\n\n${ALIGNED}\n\n尾段。\n`;
  const back = serializeBlocks(trimAll(parseBlocks(doc)));
  eq('整篇 round-trip 保住对齐', back.indexOf('|:---|:---:|---:|') >= 0, true);
}
{
  // 用户加了列 → 原文分隔行列数对不上 → 必须退回生成默认分隔行，不能吐一行错的。
  const b = one(ALIGNED);
  b.rows = [['左', '中', '右', '新'], ['a', 'b', 'c', 'd']];
  const out = serializeBlock(b);
  eq('加了列时退回默认分隔行', out.split('\n')[1], '| --- | --- | --- | --- |');
}

// ── 收尾 ────────────────────────────────────────────────────────────
rmSync(dir, { recursive: true, force: true });
console.log(
  failed === 0
    ? `\n结论：全部通过（${samples.length} 个整篇样本 + 16 条定点断言 + 4 条表格对齐断言）`
    : `\n结论：${failed} 项失败`,
);
if (failed > 0) process.exitCode = 1;
