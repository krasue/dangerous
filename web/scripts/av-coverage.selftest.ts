// 装配覆盖率闸：`src/av/*.ts` 里每一个文件，到底是被**真装配**了，还是只被**提过名**。
//
// 为什么要有这一道：
//   现有的自测用三种不同的方式把源码搬进临时目录 ——
//     · `const FILES = [...]`（av-callmachine / av-ice / av-pipeline，**必须手改**，漏了就崩）
//     · 手工逐个 `writeFileSync(join(staged, 'x.ts'), ...)`（av-voice）
//     · `readdirSync(srcDir)`（av-logic-qa，自动）
//   只有第三种是自动的，所以「新增一个 src/av 文件」这件事，在头两种里没有任何东西
//   会提醒你去改列表。历史上真发生过一次：`frameToAction.ts` 提交了、自测改动留在
//   工作区，`FILES` 里没有它，映射表断言 0 条，而 `build` 退出码是 0
//   （绿色通过，什么都没测）。这道闸就是为了让那件事不可能再静默发生。
//
// 它测的是**装配**，不是逻辑。四种结论，措辞不许混：
//   ✓ 已装配   —— 某份自测的代码里真点了它的名（FILES 数组 / 装配步骤 / load(...)）
//   ! 已知缺口 —— 只出现在某份自测的 `finding(...)` 正文里。**它有断言吗？没有。**
//                  这是「我明确知道它没测」的显式记录，不是覆盖率。
//   ~ react 豁免 —— 带 `from 'react'`，hook 进不了 Node 直跑
//   ✗ 零覆盖   —— 谁都没提。这一种才让闸红。
//
// 🔴 「已知缺口」不许写成「已装配」。同一份输出里一边打 ✓、一边打「零覆盖」警告，
//    就是「绿着没测」—— 那正是这道闸要治的病，不能自己得。
//
// 判据必须是**机械**的，不许有白名单（名单会忘，`grep` 出来的东西可以随时重算）：
//   · 「装配」= 文件名出现在 `scripts/*.selftest.ts` 的**代码**里。注释不算。
//   · 「豁免」= `from 'react'`，每次运行现算。
//   · 「已知缺口」= 出现在**未被注释掉**的 `finding(...)` 调用里。
//     注释掉的 `// finding('player.ts ...')` 不算 —— 否则一行注释就能把缺口洗白。
//
// 🔴 这道闸会被提交进版本、然后长期静默。所以它必须证明自己**对一个已知坏输入会红**，
//    见 2.3 的反向对照：喂一个确定没被装配的文件名，判定必须落在「零覆盖」上。
//    那条红的时候不是「有文件没覆盖」，是「闸坏了」—— 失败信息里直接这么说。
//
// 跑法（Node ≥ 22.6）：
//   node --experimental-strip-types web/scripts/av-coverage.selftest.ts

import { readdirSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const SRC_DIR = new URL('../src/av/', import.meta.url);
const SCRIPT_DIR = new URL('./', import.meta.url);
const SELF = fileURLToPath(import.meta.url);

// ── 计数 ────────────────────────────────────────────────────
// 每条自检都留名：一道只报「通过 N 项」的闸，读者无法判断它到底验了什么。
// 所以下面最终会把 13 条自检**逐条**打出来，红绿都打。
let passed = 0;
const failures: string[] = [];
const checklist: { name: string; ok: boolean; detail: string }[] = [];

function check(name: string, ok: boolean, detail: string): void {
  checklist.push({ name, ok, detail });
  if (ok) {
    passed += 1;
    return;
  }
  failures.push(`${name} —— ${detail}`);
}

// ── 判据 0：React 依赖（现算，不写名单）──────────────────────
const REACT_IMPORT = /(?:^|\n)\s*(?:import|export)[^\n]*from\s+'react'/;

function hasReactDependency(source: string): boolean {
  return REACT_IMPORT.test(source);
}

// ── 判据 1：剥注释 ──────────────────────────────────────────
//
// 最初的写法是 `text.includes(name)`，结果 `frameToAction.ts` 在 av-callmachine 里
// 有 4 处命中，其中一处是 `:387` 的分节注释 `// ── 15. 帧 → 动作的映射（frameToAction.ts）`。
// **只要有人在注释里写一句「这里讲的是 x.ts」，这个文件就算「被装配了」** ——
// 那不是覆盖率，是「被提到过」。散文能喂饱的闸等于没有闸。
//
// 🔴 第一版用正则剥注释，把 av-pipeline.selftest.ts 从 17177 字符剪到 11640（−32%），
//    剪掉的正是 `const FILES = [...]`。原因：`:45` 是一行**行注释**，里面写着
//    `src/av/*.ts` —— 那个 `/*` 被当成块注释开头，一路吃到 `:104` 的 `*/`。
//    于是装配证据凭空消失，报告上只表现为「少列了一份自测」，数字看着毫无异样。
//    正则剥注释的通病：**它不知道自己在字符串里还是在注释里**。
// 所以改成手写单趟扫描，认得字符串字面量；顺带连行尾注释也剥了。
function stripComments(source: string): string {
  let out = '';
  let i = 0;
  const n = source.length;
  while (i < n) {
    const c = source[i];
    const d = source[i + 1];
    if (c === '/' && d === '/') {
      while (i < n && source[i] !== '\n') i += 1; // 丢到行尾，保留换行
      continue;
    }
    if (c === '/' && d === '*') {
      i += 2;
      while (i < n && !(source[i] === '*' && source[i + 1] === '/')) i += 1;
      i += 2;
      continue;
    }
    if (c === "'" || c === '"' || c === '`') {
      out += c;
      i += 1;
      while (i < n) {
        if (source[i] === '\\') {
          out += source[i] + (source[i + 1] ?? '');
          i += 2;
          continue;
        }
        out += source[i];
        i += 1;
        if (source[i - 1] === c) break;
      }
      continue;
    }
    out += c;
    i += 1;
  }
  return out;
}

// ── 判据 2：把 `finding(...)` 从代码里挖掉，正文单独留下来 ────
//
// 为什么必须挖：`finding()` 是「记录在案的设计缺口」，它**不下断言**。
// 把文件名写进 finding 正文，只是让缺口从「漏了」变成「知道没测」，
// 不是让这个文件变成「已装配」。两者混成一个字段，就是自欺。
//
// 不写完整 JS 解析器，但要够用：跨行、括号配对、字符串里的 `)` 不吃亏、
// 嵌套调用（`finding(a, foo(b))`）也能整段挖掉。找 `finding` 时也跳过字符串，
// 免得某份自测的数据里正好有 "finding(" 这四个字。
function isIdentChar(ch: string | undefined): boolean {
  return ch !== undefined && /[A-Za-z0-9_$]/.test(ch);
}

function splitFindings(code: string): { code: string; bodies: string[] } {
  const bodies: string[] = [];
  let out = '';
  let i = 0;
  const n = code.length;
  while (i < n) {
    const c = code[i];

    // 字符串原样穿过，不在里面找 finding
    if (c === "'" || c === '"' || c === '`') {
      out += c;
      i += 1;
      while (i < n) {
        if (code[i] === '\\') {
          out += code[i] + (code[i + 1] ?? '');
          i += 2;
          continue;
        }
        out += code[i];
        i += 1;
        if (code[i - 1] === c) break;
      }
      continue;
    }

    const isFinding =
      code.startsWith('finding', i) && !isIdentChar(code[i - 1]) && !isIdentChar(code[i + 7]);

    if (isFinding) {
      let k = i + 'finding'.length;
      while (k < n && /\s/.test(code[k])) k += 1;
      if (code[k] === '(') {
        let j = k + 1;
        let depth = 1;
        const start = j;
        while (j < n && depth > 0) {
          const ch = code[j];
          if (ch === "'" || ch === '"' || ch === '`') {
            j += 1;
            while (j < n) {
              if (code[j] === '\\') {
                j += 2;
                continue;
              }
              const q = code[j];
              j += 1;
              if (q === ch) break;
            }
            continue;
          }
          if (ch === '(') depth += 1;
          else if (ch === ')') {
            depth -= 1;
            if (depth === 0) break;
          }
          j += 1;
        }
        bodies.push(code.slice(start, j));
        out += 'finding(/* 已挖掉：finding 不下断言，不算装配 */)';
        i = j + 1;
        continue;
      }
    }

    out += c;
    i += 1;
  }
  return { code: out, bodies };
}

// ── 判装配 / 判豁免 ─────────────────────────────────────────
//
// 名字只认**代码**里的，不认注释；装配只认**代码**里的，不认 finding 正文。
function mentionsForAssembly(selftestSource: string, fileName: string): boolean {
  return splitFindings(stripComments(selftestSource)).code.includes(fileName);
}

function acknowledges(selftestSource: string, fileName: string): boolean {
  return splitFindings(stripComments(selftestSource)).bodies.some((b) => b.includes(fileName));
}

// ── 扫「谁在点名」─────────────────────────────────────────
//
// 排除自己：本文件的注释与常量里就写着 `player.ts`、`frameToAction.ts` 这些名字
// 当例子，把自己算进去会被自己的注释喂饱。排除自己之后，本文件**只做点名、
// 不下断言**这件事才是安全的：它没有能力让任何一个文件「看起来被装配了」。
function readSelftests(): { name: string; text: string }[] {
  const out: { name: string; text: string }[] = [];
  for (const f of readdirSync(SCRIPT_DIR)) {
    if (!f.endsWith('.selftest.ts')) continue;
    const abs = fileURLToPath(new URL(f, SCRIPT_DIR));
    if (abs === SELF) continue;
    out.push({ name: f, text: readFileSync(abs, 'utf8') });
  }
  return out.sort((a, b) => a.name.localeCompare(b.name));
}

// ── 扫被检查对象 ────────────────────────────────────────────
function readSources(): { name: string; text: string }[] {
  const out: { name: string; text: string }[] = [];
  for (const f of readdirSync(SRC_DIR)) {
    if (!f.endsWith('.ts')) continue; // 排除 .tsx：见文件头说明
    out.push({ name: f, text: readFileSync(new URL(f, SRC_DIR), 'utf8') });
  }
  return out.sort((a, b) => a.name.localeCompare(b.name));
}

// ── 判定：一份源码 + 全部自测 → 四选一 ──────────────────────
type Row =
  | { kind: 'covered'; name: string; by: string[] }
  | { kind: 'acknowledged'; name: string; by: string[] }
  | { kind: 'exempt'; name: string; why: string }
  | { kind: 'orphan'; name: string };

function verdictFor(
  name: string,
  text: string,
  corpus: { name: string; text: string }[],
): Row {
  if (hasReactDependency(text)) return { kind: 'exempt', name, why: "import 'react'" };
  const by = corpus.filter((s) => mentionsForAssembly(s.text, name)).map((s) => s.name);
  if (by.length > 0) return { kind: 'covered', name, by };
  const acked = corpus.filter((s) => acknowledges(s.text, name)).map((s) => s.name);
  if (acked.length > 0) return { kind: 'acknowledged', name, by: acked };
  return { kind: 'orphan', name };
}

const selftests = readSelftests();
const sources = readSources();

// ════════════════════════════════════════════════════════════
// 1. 先验「判据本身对不对」
// ════════════════════════════════════════════════════════════
// 判据错了，下面的表每个文件都会得到「正确」的答案，而整道闸是废的。
// 每条各自能单独红，不是同一个 return 的几个面。

check(
  '1.1 只写在行注释里的文件名**不算**装配证据',
  !mentionsForAssembly('// 这里讲的是 zzz.ts\nconst x = 1;\n', 'zzz.ts'),
  '行注释里的文件名被当成了装配证据 —— 那么一行散文就能让未装配的文件通过',
);
check(
  '1.2 只写在块注释里的文件名**不算**装配证据',
  !mentionsForAssembly('/*\n * 这里讲的是 zzz.ts\n */\nconst x = 1;\n', 'zzz.ts'),
  '块注释里的文件名被当成了装配证据 —— 分节注释就能让未装配的文件通过',
);
check(
  '1.3 写在代码里的文件名**算**装配证据',
  mentionsForAssembly("const FILES = ['zzz.ts'] as const;\n", 'zzz.ts'),
  '代码里的文件名没被认出来 —— 那么所有真装配的文件都会被误报成零覆盖',
);
check(
  '1.4 行注释里出现 `/*`（如 glob `src/av/*.ts`）不会把它后面的代码一起吃掉',
  // 夹具有讲究：后面必须真有一个 `*/` 收尾。旧的「先全局替换块注释、再逐行筛行注释」
  // 实现，在没有 `*/` 时那个 `/*` 匹配不上、什么都不吃，1.4 会假绿。
  // 真实文件里正是靠后面某段 `/** ... */` 收的尾，所以要照真实形状造。
  mentionsForAssembly('// 约定见 src/av/*.ts\nconst FILES = ["zzz.ts"];\n/** 分节 */\n', 'zzz.ts'),
  '行注释里的 `/*` 被当成块注释开头，后面的代码被剥掉了 —— 装配证据会凭空消失，' +
    '而报告只会少列一份自测，数字看着毫无异样',
);
check(
  "1.5 react 豁免只认 from 'react'，不认 react-dom",
  hasReactDependency("import { useState } from 'react';\n") &&
    !hasReactDependency("import { createRoot } from 'react-dom/client';\n"),
  'react 例外的判据宽了或窄了 —— 豁免会漏或多，两种都会让这张表失真',
);
check(
  '1.6 只写在 `finding(...)` 正文里的文件名**不算**装配证据',
  !mentionsForAssembly("finding('G1 zzz.ts 零覆盖', '它没有断言');\n", 'zzz.ts'),
  '`finding` 正文被当成了装配证据 —— 一条「我知道没测」的记录会被读成「测过了」',
);
check(
  '1.7 `finding` 旁边的正常代码**照旧算**装配证据（挖的时候不许连坐）',
  // 代码放在 finding **之后**：只把代码放前面的话，「一直挖到文件末尾」这种写法
  // 也能过这条 —— 那这条就只证明了「它没吃掉前面的东西」，证明不了它没吃掉后面的。
  mentionsForAssembly("finding('G1 aaa.ts 零覆盖', 'x');\nconst FILES = ['zzz.ts'];\n", 'zzz.ts'),
  '挖 `finding(...)` 时把周边代码一起挖掉了 —— 真装配的文件会被误报成零覆盖',
);
check(
  '1.8 被注释掉的 `// finding(...)` **不算**豁免凭据',
  !acknowledges("// finding('G1 zzz.ts 零覆盖', 'x');\nconst a = 1;\n", 'zzz.ts'),
  '注释里的 finding 被当成了豁免凭据 —— 一行注释就能把缺口洗白',
);

// ════════════════════════════════════════════════════════════
// 2. 防空真 / 反向对照
// ════════════════════════════════════════════════════════════
check(
  '2.1 扫到了自测文件',
  selftests.length > 0,
  'scripts/ 下没找到任何 *.selftest.ts（检查自身路径是否写错）—— 这样下面一个失败都不会报',
);
check(
  '2.2 扫到了源码文件',
  sources.length > 0,
  'src/av/ 下没找到任何 *.ts（检查自身路径是否写错）—— 这样下面一个失败都不会报',
);
check(
  '2.3 扫描结果里含一个确定存在的文件（readdirSync 扫对了目录）',
  sources.some((s) => s.name === 'pipeline.ts'),
  'pipeline.ts 不在扫描结果里 —— 闸扫错了目录，它会对任何输入都说「全部覆盖」',
);
// 🔴 闸自检：喂一个确定不存在的文件名。它必须落在「零覆盖」上。
// 这条红的时候**不是有代码 bug，是有量具 bug** —— 失败信息直说。
const fakeVerdict = verdictFor('definitely-not-staged-xyz.ts', 'export const x = 1;\n', selftests);
check(
  '2.4 反向对照：喂一个确定没被装配的文件名，必须判成零覆盖',
  fakeVerdict.kind === 'orphan',
  `闸坏了 —— 它把 definitely-not-staged-xyz.ts 判成了「${fakeVerdict.kind}」，` +
    '说明它会一直说「全部覆盖」，包括真的没覆盖的时候。此时没有代码 bug，是量具 bug',
);

// ════════════════════════════════════════════════════════════
// 3. 逐文件判定
// ════════════════════════════════════════════════════════════
const rows: Row[] = sources.map((s) => verdictFor(s.name, s.text, selftests));

const pick = <K extends Row['kind']>(kind: K): Extract<Row, { kind: K }>[] =>
  rows.filter((r) => r.kind === kind) as Extract<Row, { kind: K }>[];

const covered = pick('covered');
const acknowledged = pick('acknowledged');
const exempt = pick('exempt');
const orphans = pick('orphan');

// ════════════════════════════════════════════════════════════
// 4. 报表（不论对错都打；红了也让人一眼看出差在哪）
// ════════════════════════════════════════════════════════════
const unassembled = acknowledged.length + exempt.length + orphans.length;
const out: string[] = [];
out.push('');
out.push(
  `检查了 ${sources.length} 个文件，${covered.length} 个已覆盖，${unassembled} 个未覆盖` +
    `（已知缺口 ${acknowledged.length}｜react 豁免 ${exempt.length}｜零覆盖 ${orphans.length}）` +
    `；对照 ${selftests.length} 份自测`,
);
out.push('');
for (const r of rows) {
  if (r.kind === 'covered') {
    out.push(`  ✓ ${r.name.padEnd(20)} ← ${r.by.join(', ')}`);
  } else if (r.kind === 'acknowledged') {
    out.push(
      `  ! ${r.name.padEnd(20)} ← 已知缺口（finding 记录在案，**无断言**）：${r.by.join(', ')}`,
    );
  } else if (r.kind === 'exempt') {
    out.push(`  ~ ${r.name.padEnd(20)} ← 豁免（${r.why}，hook 进不了 Node 直跑）`);
  } else {
    out.push(`  ✗ ${r.name.padEnd(20)} ← 没有任何自测点过名`);
  }
}
out.push('');
out.push('  ✓ 已装配＝自测代码里真装配了它　! 已知缺口＝只有 finding 提到、没有断言　✗ 零覆盖');
console.log(out.join('\n'));

// ════════════════════════════════════════════════════════════
// 5. 判
// ════════════════════════════════════════════════════════════
// 只判零覆盖。「已知缺口」是记过案的取舍，不该把这一版挡在门外；
// 但它在报表里永远以 `!` 出现，不许消失。
check(
  '5.1 src/av 下的每个非 React 文件，要么被真装配，要么有 finding 记录在案',
  orphans.length === 0,
  orphans.length === 0
    ? ''
    : `零覆盖：${orphans.map((o) => o.name).join(', ')}` +
      `（修法二选一：把它加进某份自测的 FILES / 装配步骤；` +
      `或者 —— 如果它确实只被 .tsx 用、拿不到纯逻辑，那就在某份自测里用 finding(...) ` +
      `**显式**记一条，让「我知道它没测」变成一个看得见的决定，而不是一次遗漏）`,
);

// ── 汇总 ──────────────────────────────────────────────────
console.log('');
console.log(`闸自检 ${checklist.length} 条：`);
for (const c of checklist) {
  console.log(`  ${c.ok ? '✓' : '✗'} ${c.name}`);
}
console.log('');
if (failures.length > 0) {
  console.error(`FAIL (${failures.length}) ｜ 自检 ${passed}/${checklist.length} 通过`);
  for (const f of failures) console.error(`  · ${f}`);
  process.exit(1);
}
console.log(`全部通过（自检 ${passed}/${checklist.length}）`);
