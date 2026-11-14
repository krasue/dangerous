// `BotPatch` ↔ `save()` 里 `patchBody` 的接线守卫（不引入任何 npm 依赖）。
//
// 为什么需要它：
//   v0.48.0 有一个「改性别点保存、提示已保存、值却没变」的静默 bug ——
//   `BotPatch` 类型里有 `gender`，`save()` 拼 `patchBody` 时却漏了它。
//   TS 只保证「拼出来的字段都在类型里」（对象字面量的多余属性检查），
//   **不保证「类型里的字段都被拼进去」**。于是漏字段是完全无声的。
//   后端侧是三条链（JSON tag → bot.BotPatch → UpdateBot 的 if 链）的同款隐患，
//   他们已经用反射比对做守卫；前端没有反射可用，只能读源码。
//
// 判据（比「这个词在文件里出现过」严得多，那是无效判据：注释里出现也算过 ——
// `gender` 在 save() 的校验分支 `if (gender === ...)` 里本来就出现过）：
//   1. 切出 `const patchBody: BotPatch = {` 到**配对** `}` 之间的那一段
//      （大括号配平，不用正则贪婪匹配：将来某字段的初值可能带 `}`）；
//   2. 按顶层逗号切开，逐段提取 key（含 `enabled,` 这种简写、`...numeric` 这种展开）；
//   3. 从 `botApi.ts` 里 `interface BotPatch {` 到配对 `}` 之间**解析**出字段名清单
//      —— **绝不手抄**：手抄的那份明年会和代码一起忘，这是这类测试最常见的失效方式；
//   4. 比对，报出「类型里有、patchBody 里没有」的字段名。
//
// 跑法（Node ≥ 22.6，仓库 engines 要求 >=22）：
//   node --experimental-strip-types web/scripts/bot-patch-guard.selftest.ts
//
// 失败时退出码为 1。
//
// 已知局限（写在这里，免得以后误以为它万能）：先把注释与字符串抹成空格再做括号配平，
// 所以字符串里的 `}` 不会干扰；但**正则字面量**里的 `{`/`}`/引号没有特殊处理 ——
// BotEditPage.tsx 目前不含正则字面量。若将来有人在这里加正则且守卫误报，
// 不要删守卫，改成给 regex literal 也做一次抹白。
import { readFileSync, existsSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const HERE = dirname(fileURLToPath(import.meta.url));
const WEB = join(HERE, '..');
const BOT_API = join(WEB, 'src', 'pages', 'sub', 'admin', 'botApi.ts');
const BOT_EDIT = join(WEB, 'src', 'pages', 'sub', 'admin', 'BotEditPage.tsx');

let failed = 0;
let total = 0;

function check(name: string, ok: boolean, detail: string): void {
  total += 1;
  if (!ok) failed += 1;
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}`);
  console.log(`       ${detail}`);
}

/**
 * 把注释与字符串/模板字面量抹成空格（保留换行，长度不变）。
 *
 * 之后所有结构分析都在抹白后的文本上做：注释里的 `{id}`、字符串里的 `}`
 * 都不会再干扰括号配平，注释掉的字段也不会被当成真字段。
 */
function blankCommentsAndStrings(src: string): string {
  const out = src.split('');
  const n = src.length;
  let i = 0;
  while (i < n) {
    const ch = src[i];
    const next = i + 1 < n ? src[i + 1] : '';
    if (ch === '/' && next === '/') {
      while (i < n && src[i] !== '\n') {
        out[i] = ' ';
        i += 1;
      }
      continue;
    }
    if (ch === '/' && next === '*') {
      out[i] = ' ';
      out[i + 1] = ' ';
      i += 2;
      while (i < n && !(src[i] === '*' && i + 1 < n && src[i + 1] === '/')) {
        if (src[i] !== '\n') out[i] = ' ';
        i += 1;
      }
      if (i < n) {
        out[i] = ' ';
        if (i + 1 < n) out[i + 1] = ' ';
        i += 2;
      }
      continue;
    }
    if (ch === '"' || ch === "'" || ch === '`') {
      const quote = ch;
      out[i] = ' ';
      i += 1;
      while (i < n) {
        if (src[i] === '\\') {
          out[i] = ' ';
          if (i + 1 < n && src[i + 1] !== '\n') out[i + 1] = ' ';
          i += 2;
          continue;
        }
        if (src[i] === quote) {
          out[i] = ' ';
          i += 1;
          break;
        }
        if (src[i] !== '\n') out[i] = ' ';
        i += 1;
      }
      continue;
    }
    i += 1;
  }
  return out.join('');
}

/** 从指向 `{` 的下标开始配平，返回配对 `}` 的下标；不配平返回 -1。 */
function matchBrace(src: string, openIndex: number): number {
  if (src[openIndex] !== '{') return -1;
  let depth = 0;
  for (let i = openIndex; i < src.length; i += 1) {
    if (src[i] === '{') depth += 1;
    else if (src[i] === '}') {
      depth -= 1;
      if (depth === 0) return i;
    }
  }
  return -1;
}

/** 定位 `anchor` 之后第一个 `{` 所组成的块，返回内部正文（不含两侧大括号）。 */
function blockBodyAfter(src: string, anchor: string): string | null {
  const at = src.indexOf(anchor);
  if (at < 0) return null;
  const open = src.indexOf('{', at + anchor.length);
  if (open < 0) return null;
  const close = matchBrace(src, open);
  if (close < 0) return null;
  return src.slice(open + 1, close);
}

/**
 * 按**顶层**分隔符切分（括号/方括号/大括号里的不算）。
 *
 * `seps` 必须按场合给：对象字面量的成员用逗号分隔，而 `interface` 的成员用**分号**
 * 分隔 —— 这一点写错了会让整个 interface 被当成「一个成员」，解析出 1 个字段后
 * 静默全绿（第一次跑就是这么翻车的，靠下面那组「解析器真的在工作」断言抓出来的）。
 */
function splitTopLevel(body: string, seps: string): string[] {
  const parts: string[] = [];
  let depth = 0;
  let cur = '';
  for (let i = 0; i < body.length; i += 1) {
    const ch = body[i];
    if (ch === '(' || ch === '[' || ch === '{') depth += 1;
    else if (ch === ')' || ch === ']' || ch === '}') depth -= 1;
    if (depth === 0 && seps.indexOf(ch) >= 0) {
      parts.push(cur);
      cur = '';
      continue;
    }
    cur += ch;
  }
  if (cur.trim() !== '') parts.push(cur);
  return parts;
}

const IDENT = /^([A-Za-z_$][\w$]*)/;

export interface ParsedObject {
  keys: string[];
  spreads: string[];
  unknown: string[];
}

/** 解析对象字面量 / interface 的正文：key、`...展开源`，以及解析不了的片段。 */
function parseObjectBody(body: string, seps: string): ParsedObject {
  const keys: string[] = [];
  const spreads: string[] = [];
  const unknown: string[] = [];
  for (const raw of splitTopLevel(body, seps)) {
    const part = raw.trim();
    if (part === '') continue;
    if (part.startsWith('...')) {
      const m = IDENT.exec(part.slice(3).trim());
      if (m) spreads.push(m[1]);
      else unknown.push(part);
      continue;
    }
    // `nickname: value` / `enabled`（简写）/ `name?: type`（接口可选字段）
    const m = IDENT.exec(part);
    if (!m) {
      unknown.push(part);
      continue;
    }
    const rest = part.slice(m[1].length).replace(/^\s*\??\s*/, '');
    if (rest === '' || rest.startsWith(':') || rest.startsWith('?') || rest.startsWith(';')) {
      keys.push(m[1]);
    } else {
      unknown.push(part);
    }
  }
  return { keys, spreads, unknown };
}

/** 读一个文件；读不到就当作硬失败，别让守卫静默通过。 */
function readSource(path: string, label: string): string {
  if (!existsSync(path)) {
    console.log(`FAIL 找不到 ${label}：${path}`);
    process.exitCode = 1;
    return '';
  }
  return readFileSync(path, 'utf8');
}

const apiRaw = readSource(BOT_API, 'botApi.ts');
const editRaw = readSource(BOT_EDIT, 'BotEditPage.tsx');

const apiSrc = blankCommentsAndStrings(apiRaw);
const editSrc = blankCommentsAndStrings(editRaw);

// ── 1. 解析 `interface BotPatch` 的字段清单（不手抄） ──────────

const patchIfaceBody = blockBodyAfter(apiSrc, 'interface BotPatch ');
const ifaceParsed = patchIfaceBody == null ? null : parseObjectBody(patchIfaceBody, ';,');
const ifaceKeys = ifaceParsed?.keys ?? [];

check(
  '能从 botApi.ts 解析出 interface BotPatch 的字段',
  ifaceKeys.length > 0,
  ifaceParsed == null
    ? '找不到 `interface BotPatch {` 或大括号不配平'
    : `解析到 ${ifaceKeys.length} 个字段：${ifaceKeys.join(', ')}`,
);

check(
  'interface BotPatch 里没有解析不了的成员',
  (ifaceParsed?.unknown.length ?? 1) === 0,
  ifaceParsed == null || ifaceParsed.unknown.length === 0
    ? '全部成员都是普通字段'
    : `有无法解析的成员：${ifaceParsed.unknown.join(' | ')}`,
);

// 钉住「解析器真的在工作」：必须有这几个已知字段。
// 这不是手抄整份清单（清单仍从源码解析），只是防止解析器退化成一个空壳后
// 「两个空集合相等 → 全绿」这种假阳性。
for (const must of ['nickname', 'gender', 'enabled', 'fallback_mode']) {
  check(
    `interface 解析结果里含 ${must}`,
    ifaceKeys.indexOf(must) >= 0,
    ifaceKeys.indexOf(must) >= 0 ? '存在' : `缺失（解析器退化了？）：${ifaceKeys.join(', ')}`,
  );
}

// ── 2. 解析 `save()` 里的 patchBody ──────────────────────────

const patchBodyBody = blockBodyAfter(editSrc, 'const patchBody: BotPatch = ');
const bodyParsed = patchBodyBody == null ? null : parseObjectBody(patchBodyBody, ',');

check(
  '能定位并配平 BotEditPage.tsx 的 `const patchBody: BotPatch = { … }`',
  bodyParsed != null,
  bodyParsed == null
    ? '找不到该对象字面量，或大括号不配平（守卫无法工作，这本身就是失败）'
    : `对象体 ${(patchBodyBody ?? '').length} 字符，解析到 ${bodyParsed.keys.join(', ')}`,
);

check(
  'patchBody 里没有解析不了的片段',
  (bodyParsed?.unknown.length ?? 1) === 0,
  bodyParsed == null || bodyParsed.unknown.length === 0
    ? '全部是 key / 简写 / 展开'
    : `有无法解析的片段（守卫无法证明完整性，必须人工确认后修守卫）：${
        bodyParsed.unknown.join(' | ')
      }`,
);

// 展开源（`...numeric`）要能在同文件里找到对象字面量并解析出 key ——
// 否则「完整性」无从证明，必须硬失败，不能默默放过。
const spreadKeys: string[] = [];
let spreadUnresolved = '';
for (const name of bodyParsed?.spreads ?? []) {
  const spreadBody = blockBodyAfter(editSrc, `const ${name} = `);
  const spreadParsed = spreadBody == null ? null : parseObjectBody(spreadBody, ',');
  if (spreadParsed == null) {
    spreadUnresolved = name;
    continue;
  }
  for (const k of spreadParsed.keys) spreadKeys.push(k);
}

check(
  'patchBody 的每个展开源都能在同文件里解析',
  spreadUnresolved === '',
  spreadUnresolved === ''
    ? `展开源：${(bodyParsed?.spreads ?? []).join(', ') || '(无)'}；共带出 ${
        spreadKeys.length
      } 个字段：${spreadKeys.join(', ') || '(空)'}`
    : `无法解析展开源 \`${spreadUnresolved}\`：守卫无法证明完整性（别改成静默放过）`,
);

// ── 3. 核心断言：类型里有、patchBody 里没有 ──────────────────

const patchKeys = [...(bodyParsed?.keys ?? []), ...spreadKeys];
const missing = ifaceKeys.filter((k) => patchKeys.indexOf(k) < 0);

check(
  'BotPatch 的每个字段都出现在 save() 的 patchBody 里（漏一个就是「保存成功但没生效」）',
  missing.length === 0,
  missing.length === 0
    ? `已接线 ${ifaceKeys.length}/${ifaceKeys.length}：${patchKeys.join(', ')}`
    : `漏接字段 ${missing.length} 个：${missing.join(', ')} ← 补进 patchBody，别只补类型`,
);

// ── 4. 反向：patchBody 里不该有 BotPatch 之外的字段 ───────────
// TS 的多余属性检查会拦这种，但拦不住「拼错字段名后 TS 报错、有人顺手加进类型」。
// 这里只报出来，不判失败以外的情况 —— 缺字段才是真 bug，多字段一般 TS 先炸。

const extra = patchKeys.filter((k) => ifaceKeys.indexOf(k) < 0);
check(
  'patchBody 里没有 BotPatch 之外的多余字段',
  extra.length === 0,
  extra.length === 0 ? '两边字段集合一致' : `多余字段：${extra.join(', ')}`,
);

console.log(
  failed === 0
    ? `\n结论：全部通过（${total} 项断言）—— BotPatch ↔ patchBody 已全部接线`
    : `\n结论：${failed} / ${total} 项断言失败`,
);
if (failed > 0) process.exitCode = 1;
