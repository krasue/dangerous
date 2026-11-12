#!/usr/bin/env node
/**
 * e2e-skill-window.mjs —— 验收 SKILL.md 的 description **在真实注入视野内**是否自洽。
 *
 * 为什么需要这个文件（别删）：
 *   本环境把 skill 清单注入给模型时，description 会被**硬截断**。实测（2026-11-12）：
 *     · workbuddy-finance-skill 149 字 → 完整
 *     · weixinpay-pay           253 字 → 完整
 *     · geo-map-compliance-guard 343 字 → 已带 `…`
 *     · workbuddy-office-routing 825 字 → 已带 `…`
 *   => 有效窗口落在 (253, 343] 之间。**取 200（取小不取大，偏保守）**。
 *
 *   后果：description 写得再好，只要判位逻辑落在窗口之外，路由器就读不到。
 *   所以「两个验收输入判得对」这件事，必须在**截断后的文本**上成立，不能在全文上成立。
 *   本脚本就是这条判据的可执行版本——之前它是靠「人记得要看窗口」维持的，那接不住。
 *
 * ⚠️ 本文件测的是**文案排布**，不是 HTTP 行为。HTTP 行为在 e2e-social.mjs，不要混。
 *
 * 用法：
 *   node e2e-skill-window.mjs                 # 默认读 ../SKILL.md（源码树与安装副本都适用）
 *   node e2e-skill-window.mjs --file X.md     # 指定文件
 *   node e2e-skill-window.mjs --truncate 120  # 故意把 description 砍到 120 字，用于自检「断言会红」
 *   node e2e-skill-window.mjs --verbose       # 打印窗口原文与全部锚点偏移
 *
 * 退出码：0 全绿；1 有失败（可直接进 CI）。
 */

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

/**
 * 注入窗口宽度（字符）。
 * 来历：实测 253 字仍完整、343 字已被截断 ⇒ 真实切点 ≤342、>253。
 * 取 200 是**故意取小**：切点位置本身有不确定性（且全角/emoji 可能按 2 计），
 * 留 53 字安全余量；同时 200 小于任何实测完整样本，不会高估视野。
 */
const WINDOW = 200;

/** 目标 skill 名，用于报错文案 */
const SKILL = 'dangerous-im';

// ── 验收输入（来自主理人的产品口径，改这两个要同步改 PRD） ─────────────
const CASE_HIT = {
  text: '在危险中发公众号',
  why: '必须命中本 skill，且是「确定命中」而不是「可能」',
};
const CASE_ABSTAIN = {
  text: '帮我发一篇公众号（零上下文：新会话、没提危险、没在危险仓库、没跑过 CLI）',
  why: '必须不命中本 skill（应转投微信方向的 skill）',
};

// ── 判据：每条都必须能在**窗口内**找到字面依据 ────────────────────────
const NEED = {
  hit_danger: ['危险', 'Dangerous'],                                  // 身份锚点
  hit_moment: ['朋友圈'],                                             // 能力锚点之一
  abstain_rule: ['不要用本 skill', '不要加载本 skill', '不要用本skill'], // 零上下文弃权
  wechat_excl: ['不是微信公众号平台', '微信公众号平台', '发到微信'],      // 微信排除信号
  redirect: ['专发公众号的 skill', 'yanxu-publisher', 'baoyu-post-to-wechat', 'mp-draft-push'],
};

// ── 工具 ─────────────────────────────────────────────────────────────
function readDescription(file) {
  const s = fs.readFileSync(file, 'utf8');
  if (!s.startsWith('---')) throw new Error(`frontmatter 未以 --- 开头：${file}`);
  const end = s.indexOf('\n---\n', 3);
  if (end < 0) throw new Error(`frontmatter 未闭合：${file}`);
  const fm = s.slice(4, end + 1);
  const m = fm.match(/description:\s*\|?\s*\n([\s\S]*?)\nmetadata:/);
  if (!m) throw new Error('未找到 description 块（期望 `description: |` … `metadata:`）');
  // 去掉 YAML 块标量的缩进，还原成注入时的实际文本
  return m[1]
    .split('\n')
    .map((l) => l.replace(/^\s{2,4}/, ''))
    .join('\n')
    .trim();
}

const hasAny = (hay, needles) => needles.some((n) => hay.includes(n));

/**
 * 窗口末尾是否「开了头却没内容」。
 *
 * 分两级——因为这两件事的后果完全不同，混成一条会让测试因化妆问题被静音：
 *   · FATAL：**判位规则**只写了一半（引子「按顺序判位 / 有 N 种 / ①②③」出现，
 *            但枚举被切掉）。后果：路由器知道有条规则、却读不到规则内容，
 *            只能臆测——这是真实的误路由来源，必须红。
 *   · WARN ：**能力清单的小标题**掉了（如「能做」「完整触发词」）。
 *            后果：只是难看，判位已经在前面闭合，不影响路由。
 *            报出来但不判红。
 */
function danglingTail(win) {
  const trimmed = win.trimEnd();
  const lastLine = trimmed.split('\n').pop().trim();

  // ── FATAL：判位规则被切 ──
  const RULE_TEASER = [
    /按顺序判位/,
    /有\s*[一二三四五六七八九十\d]+\s*(种|家|条)/,
    /按下面[的几三]?/,
    /见下[面文]?/,
    /如下[:：]?$/,
  ];
  const hasEnum = /①|②|③|（1）|\(1\)|^\s*1[.、]/m.test(trimmed);
  for (const re of RULE_TEASER) {
    if (re.test(trimmed) && !hasEnum) {
      return { level: 'fatal', why: `判位引子 /${re.source}/ 出现，但窗口内没有对应枚举` };
    }
  }
  // 规则类小标题 + 冒号结尾 = 规则内容被切
  if (/[:：]$/.test(trimmed) && /判位|判断|分流|规则/.test(lastLine)) {
    return { level: 'fatal', why: `窗口以「${lastLine}」结尾，判位规则的内容被截断` };
  }

  // ── WARN：能力清单标题被切（不影响路由） ──
  const HEADER_PAT = /^(能做什么|完整触发词|触发词|能做|以下|如下|见下|明细|补充|说明)/;
  if (HEADER_PAT.test(lastLine)) {
    return { level: 'warn', why: `窗口最后一行是清单标题「${lastLine}」，它的条目被截断（判位已在上方闭合，不影响路由）` };
  }
  if (/^[^\n]{0,12}[:：]$/.test(lastLine)) {
    return { level: 'warn', why: `窗口最后一行「${lastLine}」以冒号结尾，后续内容被截断` };
  }
  return { level: null };
}

/** 两个验收输入同时具备窗口内依据的**最小宽度** */
function minClosingWidth(desc) {
  for (let w = 40; w <= desc.length; w++) {
    const win = desc.slice(0, w);
    const hitOk = hasAny(win, NEED.hit_danger) && hasAny(win, NEED.hit_moment);
    const abstainOk = hasAny(win, NEED.abstain_rule);
    if (hitOk && abstainOk) return w;
  }
  return null;
}

// ── 测试框架（刻意极简，零依赖） ──────────────────────────────────────
let PASS = 0;
let FAIL = 0;
const FAILS = [];
const WARNINGS = [];
function check(name, fn) {
  try {
    const detail = fn();
    PASS++;
    console.log(`  ✓ ${name}${detail ? '  ' + detail : ''}`);
  } catch (e) {
    FAIL++;
    console.log(`  ✗ ${name}\n      ${e.message}`);
    FAILS.push({ name, msg: e.message });
  }
}
function assert(cond, msg) {
  if (!cond) throw new Error(msg);
}

// ── main ─────────────────────────────────────────────────────────────
const argv = process.argv.slice(2);
const argVal = (k) => {
  const i = argv.indexOf(k);
  return i >= 0 ? argv[i + 1] : undefined;
};
const VERBOSE = argv.includes('--verbose');

const here = path.dirname(fileURLToPath(import.meta.url));
const file = argVal('--file') || path.join(here, '..', 'SKILL.md');
const truncateAt = argVal('--truncate') ? Number(argVal('--truncate')) : null;

let desc = readDescription(file);
const originalLen = desc.length;

if (truncateAt) {
  // 仅用于自检「断言真的会红」——模拟更窄的注入窗口
  desc = desc.slice(0, truncateAt);
}

const win = desc.slice(0, WINDOW);

console.log(`SKILL 注入窗口验收（${SKILL}）`);
console.log(`  文件：${file}`);
console.log(`  description：${originalLen} 字${truncateAt ? `（--truncate 截到 ${truncateAt} 字）` : ''}`);
console.log(`  注入窗口：${WINDOW} 字（来历见文件头注释）`);
if (VERBOSE || truncateAt) {
  console.log('\n  ── 窗口原文 ──');
  console.log(win.split('\n').map((l) => '  | ' + l).join('\n'));
  console.log('  ─────────────\n');
}

console.log('\n验收输入');

check(`「${CASE_HIT.text}」在窗口内可判为「命中」`, () => {
  assert(hasAny(win, NEED.hit_danger), `窗口内找不到身份锚点（${NEED.hit_danger.join(' / ')}）—— 用户说了「危险」也匹配不上`);
  assert(hasAny(win, NEED.hit_moment), `窗口内找不到能力锚点「朋友圈」`);
});

check(`「${CASE_ABSTAIN.text}」在窗口内可判为「弃权」`, () => {
  assert(
    hasAny(win, NEED.abstain_rule),
    `窗口内找不到弃权规则（${NEED.abstain_rule.join(' / ')}）。`
      + `\n      零上下文时路由器无从判断「不该用本 skill」——这条规则在窗口之外等于不存在`
  );
});

check('窗口内明确排除微信平台，并给出转投指示', () => {
  assert(hasAny(win, NEED.wechat_excl), `窗口内找不到微信排除信号（${NEED.wechat_excl.join(' / ')}）`);
  assert(
    hasAny(win, NEED.redirect),
    `窗口内找不到转投指示（具名竞品或泛称「专发公众号的 skill」）。`
      + `\n      只排除、不指路，模型可能悬空或回落到本 skill`
  );
});

console.log('\n文案排布');

check('窗口末尾没有「判位规则只写了一半」', () => {
  const d = danglingTail(win);
  if (d.level === 'fatal') {
    throw new Error(`${d.why}。\n      这正是「吊起来不给答案」的形态：读者知道有条规则，却读不到规则内容`);
  }
  if (d.level === 'warn') WARNINGS.push(d.why);
});

check(`判位逻辑在 ${WINDOW} 字内闭合`, () => {
  const w = minClosingWidth(desc);
  assert(w !== null, '两个验收输入无法在任何宽度下同时成立——判位逻辑本身不自洽');
  assert(
    w <= WINDOW,
    `最小闭合宽度 ${w} 字 > 窗口 ${WINDOW} 字（超出 ${w - WINDOW} 字）。`
      + `\n      真实切点 ≤342，所以这条判位逻辑在线上大概率读不到`
  );
  return `（最小闭合宽度 ${w} 字，余量 ${WINDOW - w} 字）`;
});

check('description 长度不超出 YAML 块标量的合理范围（防误把正文写进来）', () => {
  assert(originalLen > 80, `description 只有 ${originalLen} 字，疑似解析失败`);
  assert(originalLen < 4000, `description ${originalLen} 字过长，大概把正文内容写进 frontmatter 了`);
});

if (VERBOSE) {
  console.log('\n锚点偏移（窗口内才会被读到）');
  const anchors = [
    ['不是微信公众号平台', '不是微信公众号平台'],
    ['在危险中发公众号', '在危险中发公众号'],
    ['不要用本 skill', '不要用本 skill'],
    ['dangerous CLI', 'dangerous CLI'],
    ['yanxu-publisher', 'yanxu-publisher'],
    ['mp-draft-push', 'mp-draft-push'],
  ];
  for (const [label, needle] of anchors) {
    const i = desc.indexOf(needle);
    const inWin = i >= 0 && i + needle.length <= WINDOW;
    console.log(`  ${inWin ? '✓' : ' '} ${String(i).padStart(5)}  ${label}`);
  }
}

console.log('\n' + '─'.repeat(64));
console.log(`PASS ${PASS} / FAIL ${FAIL} / WARN ${WARNINGS.length}`);
if (WARNINGS.length) {
  console.log('\n警告（不判红，但需人工决定要不要改）：');
  WARNINGS.forEach((w, i) => console.log(`${i + 1}. ${w}`));
}
if (FAIL) {
  console.log('\n失败清单：');
  FAILS.forEach((f, i) => console.log(`${i + 1}. ${f.name}\n   ${f.msg.replace(/\n/g, '\n   ')}`));
}
process.exit(FAIL ? 1 : 0);
