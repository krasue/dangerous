// 「要不要提醒用户开通知」的自测（v0.44.0）。
//
// 为什么这条需求需要向量表而不是「点一遍看看」：
//
//   1. 五种输入态里本机只能复现一种。微信 X5、iOS 标签页、权限被拒、服务端关着
//      —— 这四格在开发机上永远跑不出来，但每一格写错都会**打扰用户**或者给出
//      一个点了必然失败的按钮。
//   2. 最关键的一条是**不该出现时出现**，而这恰恰没有任何运行时信号：提醒多显示
//      一次没人报错，只有用户烦。
//   3. 硬红线「不自动请求权限」是静态性质：只要有人把 enablePush() 挪进
//      useEffect，代码照样编译、页面照样能开，只有 Chrome 会悄悄把这个域名拉黑。
//      这类错只能靠静态断言钉住（见 C 段）。
//
// 跑法：node --experimental-strip-types web/scripts/push-entry.selftest.ts
import { readFileSync, readdirSync } from 'node:fs';
import { dirname, join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  PUSH_NOTICE_DENIED_LABEL,
  PUSH_NOTICE_DENIED_VALUE,
  PUSH_NOTICE_DONE,
  PUSH_NOTICE_HINT,
  PUSH_NOTICE_LABEL,
  PUSH_NOTICE_VALUE,
  pushDeniedFixHint,
  pushNoticeState,
} from '../src/push-entry.ts';
import type { PushNoticeFacts } from '../src/push-entry.ts';

const HERE = dirname(fileURLToPath(import.meta.url));
const SRC = join(HERE, '..', 'src');

let failed = 0;
let assertions = 0;

function check(ok: boolean, name: string, detail?: string): void {
  assertions += 1;
  if (!ok) failed += 1;
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}`);
  if (!ok && detail) {
    for (const line of detail.split('\n')) console.log(`       ${line}`);
  }
}

/** 默认那一格：桌面 Chrome、权限还没问过、没订阅、服务端能推。 */
function facts(patch: Partial<PushNoticeFacts> = {}): PushNoticeFacts {
  const base: PushNoticeFacts = {
    supported: true,
    platform: 'chromium',
    standalone: false,
    permission: 'default',
    subscribed: false,
    serverEnabled: true,
  };
  const merged: PushNoticeFacts = { ...base, ...patch };
  return merged;
}

// ────────────────────── A. 五态向量 ──────────────────────

console.log('── A. pushNoticeState：产品要求的五态 ──');

// ① permission === 'default' 且有三件套且没有已注册订阅 → 可点提醒
check(
  pushNoticeState(facts()) === 'enable',
  '① default + 三件套齐 + 无订阅 → enable（显示可点提醒）',
  String(pushNoticeState(facts())),
);

// ② permission === 'granted' 且已有订阅 → 不显示
check(
  pushNoticeState(facts({ permission: 'granted', subscribed: true })) === 'hidden',
  '② granted + 已有订阅 → hidden（已经开了，绝不打扰）',
);
// granted 但订阅丢了（清过站点数据 / 服务端 410 清掉了）→ 仍然要提醒
check(
  pushNoticeState(facts({ permission: 'granted', subscribed: false })) === 'enable',
  '②b granted 但没有订阅 → enable（权限还在，点一下只补订阅，不会再弹框）',
);
// 本地有订阅但权限被重置成 default：仍然不打扰 —— 用户已经在收了
check(
  pushNoticeState(facts({ permission: 'default', subscribed: true })) === 'hidden',
  '②c 有订阅时权限读成 default 也不提醒（订阅优先，不被权限字段翻盘）',
);

// ③ permission === 'denied' → 显示说明但**不给按钮**
check(
  pushNoticeState(facts({ permission: 'denied' })) === 'denied',
  '③ denied + 无订阅 → denied（换文案 + 怎么改，不给按钮）',
);
check(
  pushNoticeState(facts({ permission: 'denied', subscribed: true })) === 'hidden',
  '③b denied 但已经有订阅 → hidden（订阅优先于权限，别多嘴）',
);

// ④ 微信 X5 / 无 PushManager / 无 serviceWorker → 不显示
check(
  // 故意把 supported 设成 true：新版 X5 内核确实可能有这两件套，但订阅必然失败。
  // 所以「微信」这一格必须自己拦住，不能指望能力探测。
  pushNoticeState(facts({ platform: 'wechat', supported: true })) === 'hidden',
  '④ 微信 X5（即使三件套齐全）→ hidden（X5 里订阅必然失败）',
);
check(
  pushNoticeState(facts({ supported: false })) === 'hidden',
  '④b 缺 PushManager / serviceWorker / Notification 任一项 → hidden',
);

// ⑤ iOS 且非 standalone → 只保留「先装到主屏幕」说明，不显示「开启」
check(
  pushNoticeState(facts({ platform: 'ios', standalone: false })) === 'hidden',
  '⑤ iOS 非 standalone → hidden（不摆「开启」，解释在设置页那条安装说明里）',
);
check(
  pushNoticeState(facts({ platform: 'ios', standalone: true })) === 'enable',
  '⑤b iOS 已装到主屏幕 + default → enable（这才是 iOS 上真正能开的那一格）',
);
check(
  pushNoticeState(facts({ platform: 'ios', standalone: true, permission: 'denied' })) === 'denied',
  '⑤c iOS 主屏幕应用里被拒 → denied（走「设置 → 通知」那条路径）',
);

// 第六格（产品表里没写，但真实存在）：服务端关着推送 → 不提醒
check(
  pushNoticeState(facts({ serverEnabled: false })) === 'hidden',
  '⑥ 服务端未启用 / 没公钥 → hidden（点了必然失败，不提醒）',
);
check(
  pushNoticeState(facts({ serverEnabled: false, permission: 'denied' })) === 'hidden',
  '⑥b 服务端关着时连「怎么改权限」都不说（推送整个关着，那条说明是噪音）',
);

// 桌面 Firefox / 安卓火狐：有真 Web Push，但 detectPlatform 给的是 'other'
check(
  pushNoticeState(facts({ platform: 'other' })) === 'enable',
  "桌面 Firefox（platform='other' 但真有 PushManager）→ enable（不被平台判据误杀）",
);

// 穷举：不管输入怎么组合，已订阅和微信这两条不变量都不能破。
let swept = 0;
let sweepBad = 0;
const PLATFORMS: PushNoticeFacts['platform'][] = ['chromium', 'ios', 'wechat', 'other'];
const PERMISSIONS: PushNoticeFacts['permission'][] = ['default', 'granted', 'denied'];
for (const platform of PLATFORMS) {
  for (const permission of PERMISSIONS) {
    for (const supported of [true, false]) {
      for (const serverEnabled of [true, false]) {
        for (const subscribed of [true, false]) {
          for (const standalone of [true, false]) {
            const state = pushNoticeState({ platform, permission, supported, serverEnabled, subscribed, standalone });
            swept += 1;
            if (state !== 'hidden' && state !== 'enable' && state !== 'denied') sweepBad += 1;
            if (subscribed && state !== 'hidden') sweepBad += 1;
            if (platform === 'wechat' && state !== 'hidden') sweepBad += 1;
            if (!supported && state !== 'hidden') sweepBad += 1;
          }
        }
      }
    }
  }
}
check(swept === 4 * 3 * 2 * 2 * 2 * 2, `穷举覆盖 ${swept} 种组合（4 平台 × 3 权限 × 2 能力 × 2 服务端 × 2 订阅 × 2 安装态）`);
check(sweepBad === 0, '穷举里三条不变量都成立：已订阅 → hidden、微信 → hidden、无能力 → hidden', `违反 ${sweepBad} 次`);

// ────────────────────── B. 文案契约 ──────────────────────

console.log('\n── B. 文案：不承诺必达、不暗示自动弹窗、失败能照着改 ──');

const ALL_TEXT = [
  PUSH_NOTICE_LABEL,
  PUSH_NOTICE_VALUE,
  PUSH_NOTICE_HINT,
  PUSH_NOTICE_DENIED_LABEL,
  PUSH_NOTICE_DENIED_VALUE,
  PUSH_NOTICE_DONE,
  pushDeniedFixHint('ios'),
  pushDeniedFixHint('chromium'),
  pushDeniedFixHint('other'),
];
check(
  ALL_TEXT.every((t) => typeof t === 'string' && t.length > 0),
  '所有文案都非空（没有把占位符露给用户）',
);
check(
  ALL_TEXT.every((t) => t.indexOf('TODO') < 0 && t.indexOf('...') < 0 && t.indexOf('undefined') < 0),
  '文案里没有 TODO / ... / undefined 之类的占位残留',
);
// 「不承诺必达」：不能出现「一定」「保证」「必达」，必须明说是条件性的。
check(
  PUSH_NOTICE_HINT.indexOf('取决于') >= 0,
  '主文案写明了「能不能真收到还取决于系统的通知开关和厂商的省电策略」',
  PUSH_NOTICE_HINT,
);
check(
  ['一定', '保证', '必达', '百分之百'].every((word) => PUSH_NOTICE_HINT.indexOf(word) < 0),
  '主文案没有「一定 / 保证 / 必达」这类承诺',
);
// 「不自动请求权限」这层意思必须让用户看见，否则他不敢点。
check(
  PUSH_NOTICE_HINT.indexOf('不会自己弹') >= 0,
  '主文案明确告诉用户「不会自己弹权限框」',
  PUSH_NOTICE_HINT,
);
// 一行小字：太长就不是提示而是文档了。
check(PUSH_NOTICE_HINT.length <= 120, `主文案是「一行小字」（${PUSH_NOTICE_HINT.length} 字 ≤ 120）`);
check(
  pushDeniedFixHint('ios').indexOf('设置 → 通知') >= 0,
  'iOS 的改法指向系统「设置 → 通知」',
  pushDeniedFixHint('ios'),
);
check(
  pushDeniedFixHint('chromium').indexOf('网站设置') >= 0,
  'Chrome 的改法指向「网站设置」，并给出安卓的那条三级菜单路径',
  pushDeniedFixHint('chromium'),
);
check(
  pushDeniedFixHint('other').length > 0 && pushDeniedFixHint('wechat').length > 0,
  'other / wechat 也有兜底文案（判据顺序若被改动，文案不会崩成空白）',
);
check(
  PUSH_NOTICE_DONE.indexOf('新消息推送') >= 0,
  '成功回执告诉用户从哪里可以关掉（不留一个找不到出口的开关）',
  PUSH_NOTICE_DONE,
);

// ────────────────────── C. 硬红线：不自动请求权限（静态） ──────────────────────

console.log('\n── C. 硬红线：Notification.requestPermission 只在 enablePush 里、只被点击触发 ──');

function walk(dir: string): string[] {
  const out: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) out.push(...walk(full));
    else if (/\.(ts|tsx)$/.test(entry.name)) out.push(full);
  }
  return out;
}

const sources: Record<string, string> = {};
for (const file of walk(SRC)) sources[relative(SRC, file)] = readFileSync(file, 'utf8');

const callSite = 'Notification.requestPermission(';
const callers = Object.keys(sources).filter((name) => sources[name].indexOf(callSite) >= 0);
check(
  callers.length === 1 && callers[0] === 'push.ts',
  '全仓库只有 push.ts 调 Notification.requestPermission（唯一入口）',
  `实际：${callers.join(', ') || '无'}`,
);

const pushSrc = sources['push.ts'] ?? '';
const callAt = pushSrc.indexOf(callSite);
check(callAt > 0, 'push.ts 里确实有那一次权限申请');
check(
  pushSrc.indexOf(callSite, callAt + 1) < 0,
  'push.ts 里只有一处（第二处往往就是「顺手在别处再问一次」的开始）',
);
check(
  callAt > pushSrc.indexOf('export async function enablePush') &&
    callAt < pushSrc.indexOf('export async function disablePush'),
  '那句权限申请确实在 enablePush() 函数体内（没有被挪到模块顶层）',
);
// 🔴 这条一开始我写成「indexOf('requestPermission()') 是否等于第一处调用的位置」，
// 结果它**必然通过** —— 就算有人加了第二个调用点，indexOf 找到的还是第一处。
// 那是假绿，比没有断言更糟。现在改成：剥掉注释后按次数数。
function stripComments(source: string): string {
  const kept: string[] = [];
  for (const line of source.split('\n')) {
    const trimmed = line.trim();
    // 只剥整行注释（与 Go 侧 profile_qa_test.go 同一套粗暴但可验证的口径）：
    // 行首是 // 、/* 或块注释续行的 * 就不算代码。
    if (trimmed.indexOf('//') === 0 || trimmed.indexOf('/*') === 0 || trimmed.indexOf('*') === 0) continue;
    kept.push(line);
  }
  return kept.join('\n');
}

const pushCodeOnly = stripComments(pushSrc);
const permCodeHits = (pushCodeOnly.match(/requestPermission/g) ?? []).length;
check(
  permCodeHits === 1,
  '剥掉注释后，push.ts 里 requestPermission 只出现 1 次（多一处就是「顺手在别处再问一次」的开始）',
  `实际 ${permCodeHits} 次`,
);
check(
  (pushCodeOnly.match(/Notification\.requestPermission\(\)/g) ?? []).length === 1,
  '而且那唯一一处就是带调用括号的真调用（不是被注释掉的死代码）',
);

// 页面侧的调用点：MeTab 与设置页各一处，且都在「点击触发的函数」里。
const meTab = sources[join('pages', 'tabs', 'MeTab.tsx')] ?? '';
const settings = sources[join('pages', 'me', 'SettingsPage.tsx')] ?? '';

/** 抽出所有 useEffect(() => { ... }, [deps]) 的正文，用于查「有没有在 effect 里悄悄申请权限」。 */
function effectBlocks(source: string): string[] {
  const blocks: string[] = [];
  let from = 0;
  for (;;) {
    const at = source.indexOf('useEffect(', from);
    if (at < 0) return blocks;
    const end = source.indexOf('}, [', at);
    if (end < 0) return blocks;
    blocks.push(source.substring(at, end));
    from = end + 1;
  }
}

const meEffects = effectBlocks(meTab);
const settingsEffects = effectBlocks(settings);
check(meEffects.length >= 2, `MeTab 里识别出 ${meEffects.length} 个 useEffect（安装入口 + 通知事实各一个）`);
check(
  meEffects.every((block) => block.indexOf('enablePush') < 0 && block.indexOf('requestPermission') < 0),
  'MeTab 的 useEffect 里没有 enablePush / requestPermission（挂载即申请权限 = 被 Chrome 拉黑）',
);
check(
  settingsEffects.every((block) => block.indexOf('enablePush') < 0 && block.indexOf('requestPermission') < 0),
  '设置页的 useEffect 里同样没有（它只在 togglePush 里调，那是点击）',
);
check(
  (meTab.match(/await enablePush\(/g) ?? []).length === 1 &&
    meTab.indexOf('await enablePush(') > meTab.indexOf('async function handleEnablePush'),
  'MeTab 的 await enablePush() 只有一处，且在 handleEnablePush 体内',
);
check(
  meTab.indexOf('onClick={() => void handleEnablePush()}') >= 0,
  'MeTab 里 handleEnablePush 的唯一起点是那个 onClick',
);
check(
  (settings.match(/await enablePush\(/g) ?? []).length === 1 &&
    settings.indexOf('await enablePush(') > settings.indexOf('async function togglePush'),
  '设置页的 await enablePush() 也只有一处，在 togglePush 体内（由 onClick 触发）',
);
// 内联哨兵脚本绝对不能碰通知权限（它是 ES5、跑在每个页面加载时）。
const indexHtml = readFileSync(join(HERE, '..', 'index.html'), 'utf8');
check(
  indexHtml.indexOf('requestPermission') < 0,
  'index.html 的内联脚本没有 requestPermission（页面加载即申请权限是最坏的一种）',
);

// ────────────────────── D. 安装步骤文案只有一份 ──────────────────────

console.log('\n── D. 安装步骤文案唯一来源：install.ts 的 INSTALL_TIPS ──');

const install = sources['install.ts'] ?? '';
const IOS_STEP_LITERAL = '点底部「分享」→「添加到主屏幕」→「添加」';
check(install.indexOf('export const INSTALL_TIPS') >= 0, 'install.ts 导出 INSTALL_TIPS');
check(install.indexOf(IOS_STEP_LITERAL) >= 0, 'iOS 步骤文字在 install.ts 里');
check(meTab.indexOf(IOS_STEP_LITERAL) < 0, 'MeTab 不再自带一份 iOS 步骤文字（第二份必然漂移）');
check(settings.indexOf(IOS_STEP_LITERAL) < 0, '设置页也不自带一份');
check(
  meTab.indexOf('INSTALL_TIPS') >= 0 && settings.indexOf('INSTALL_TIPS') >= 0,
  '两个页面都从 install.ts 取文案（MeTab 展开用、设置页就地展开用）',
);
// 设置页那条说明必须是**就地展开**，不许跳去「我 → 安装到桌面」。
check(
  settings.indexOf('onClick={() => setIosSteps((open) => !open)}') >= 0,
  '设置页的「查看步骤」是就地展开（改 state），不是跳转',
);
check(
  settings.indexOf('{iosSteps && <p className="settings-hint settings-steps">{INSTALL_TIPS.ios}</p>}') >= 0,
  '展开的是 INSTALL_TIPS.ios，且用的是 .settings-steps 那套样式',
);
const iosBlockStart = settings.indexOf('{iosNeedsInstall && (');
const iosBlockEnd = settings.indexOf('{pushHint || pushHintDefault}');
check(
  iosBlockStart >= 0 && iosBlockEnd > iosBlockStart,
  '能定位到设置页那条 iOS 说明的代码块',
);
const iosBlock = iosBlockStart >= 0 && iosBlockEnd > iosBlockStart ? settings.substring(iosBlockStart, iosBlockEnd) : '';
check(iosBlock.length > 0 && iosBlock.indexOf('navigate(') < 0, '那条说明里没有任何 navigate() —— 不做跨页跳转');

console.log(`\n${assertions} 项断言，${failed} 项失败`);
console.log(
  failed === 0
    ? '结论：全部通过'
    : '结论：有失败 —— 开通知的提醒会在不该出现时出现，或权限申请出现在没有用户手势的路径上',
);
if (failed > 0) {
  process.exitCode = 1;
}
