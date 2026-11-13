// `web/src/install.ts` 与 `web/src/update-banner.ts` 的纯函数自测（v0.44.0）。
//
// 为什么这两块必须有向量表，而不是「跑一遍 happy path」：
//
//   1. `detectPlatform` 的每一条判据都对应**一类真机**，而本机 Chrome 永远只落在
//      其中一格。iPadOS 13+ 把 UA 伪装成 Mac、微信 X5 的 UA 同时带 Android 和
//      Chrome、iOS 上的 Chrome 是 WebKit 壳但 UA 带 Chrome —— 这三条写错任何一条，
//      呈现给用户的都是一句「做不到的安装说明」。这类错在本机测不出来，只能靠向量表。
//   2. `promptInstall` 的事件**一次性**。写错的表现是「第二次点安装，什么也没发生」
//      （Chrome 对第二次 prompt 静默失败，不报错）。所以必须模拟连点两次。
//   3. 更新横幅的判据（newer / 关闭过 / storage 不可用）决定「会不会打扰用户」。
//      storage 抛异常时若判成「已关闭」，功能就在隐私模式下永久消失且没有任何报错。
//
// 跑法：node --experimental-strip-types web/scripts/install.selftest.ts
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
import {
  canPromptInstall,
  detectPlatform,
  installEntryState,
  isStandalone,
  needsHomeScreenInstallForPush,
  promptInstall,
  subscribeInstallPrompt,
} from '../src/install.ts';
import {
  dismissUpdateBanner,
  isUpdateBannerDismissed,
  shouldShowUpdateBanner,
  UPDATE_BANNER_DISMISS_KEY,
} from '../src/update-banner.ts';

let failed = 0;
let assertions = 0;

function check(ok: boolean, name: string, detail?: string): void {
  assertions += 1;
  if (!ok) {
    failed += 1;
  }
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${name}`);
  if (!ok && detail) {
    for (const line of detail.split('\n')) {
      console.log(`       ${line}`);
    }
  }
}

// 常用 UA（原样取自真机上报串，只截掉无关的 Build/ 段）。
const UA = {
  chromeDesktop:
    'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36',
  chromeAndroid:
    'Mozilla/5.0 (Linux; Android 13; Pixel 6) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36',
  iosSafari:
    'Mozilla/5.0 (iPhone; CPU iPhone OS 16_6 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/16.6 Mobile/15E148 Safari/604.1',
  ipadAsMac:
    'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/16.6 Safari/605.1.15',
  ipadReal:
    'Mozilla/5.0 (iPad; CPU OS 16_6 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/16.6 Mobile/15E148 Safari/604.1',
  wechatAndroid:
    'Mozilla/5.0 (Linux; Android 10; M2012K11AC Build/QKQ1.200826.002; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/66.0.3359.126 MQQBrowser/6.2 TBS/045913 Mobile Safari/537.36 MMWEBID/2248 MicroMessenger/8.0.30.2260(0x28001E3B) WeChat/arm64',
  wechatIos:
    'Mozilla/5.0 (iPhone; CPU iPhone OS 16_6 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 MicroMessenger/8.0.40(0x1800282f) NetType/WIFI Language/zh_CN',
  firefoxAndroid:
    'Mozilla/5.0 (Android 13; Mobile; rv:120.0) Gecko/120.0 Firefox/120.0',
  ucAndroid:
    'Mozilla/5.0 (Linux; U; Android 12; zh-CN; V2134A Build/SP1A.210812.003) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/100.0.4896.58 UCBrowser/15.0.2.1217 Mobile Safari/537.36',
};

interface EnvOptions {
  userAgent?: string;
  maxTouchPoints?: number;
  standalone?: boolean;
  /** 是否提供 `onbeforeinstallprompt`（Chromium 家族的特征）。 */
  hasInstallPromptApi?: boolean;
  /** matchMedia 的行为：正常 / 抛异常 / 不存在。 */
  matchMedia?: 'normal' | 'throws' | 'missing';
  /** matchMedia('(display-mode: standalone)') 的返回值。 */
  standaloneMedia?: boolean;
}

/** 造一个宿主环境。默认「桌面 Chrome、没装、matchMedia 说不是 standalone」。 */
function makeEnv(opts: EnvOptions = {}): any {
  const env: any = {
    navigator: {
      userAgent: opts.userAgent ?? UA.chromeDesktop,
      maxTouchPoints: opts.maxTouchPoints ?? 0,
    },
  };
  if (opts.standalone) env.navigator.standalone = true;
  if (opts.hasInstallPromptApi !== false) env.onbeforeinstallprompt = null;
  if (opts.matchMedia !== 'missing') {
    if (opts.matchMedia === 'throws') {
      env.matchMedia = () => {
        throw new Error('matchMedia is not a function');
      };
    } else {
      env.matchMedia = (query: string) => ({ matches: opts.standaloneMedia === true && query.indexOf('standalone') >= 0 });
    }
  }
  return env;
}

// ────────────────────── A. isStandalone ──────────────────────

console.log('── A. isStandalone ──');
check(isStandalone(makeEnv()) === false, '桌面 Chrome 未安装 → false');
check(isStandalone(makeEnv({ standaloneMedia: true })) === true, 'matchMedia 说 standalone → true');
check(isStandalone(makeEnv({ standalone: true })) === true, 'iOS navigator.standalone → true');
check(
  isStandalone(makeEnv({ matchMedia: 'throws' })) === false,
  'matchMedia 抛异常 → 不当成 standalone（也不能把异常漏出去）',
);
check(
  isStandalone(makeEnv({ matchMedia: 'throws', standalone: true })) === true,
  'matchMedia 抛异常时仍能靠 navigator.standalone 判定',
);
check(isStandalone(makeEnv({ matchMedia: 'missing' })) === false, 'matchMedia 不存在（极老内核）→ false');
check(isStandalone(null) === false, '没有 window（node / SSR）→ false');

// ────────────────────── B. detectPlatform ──────────────────────

console.log('\n── B. detectPlatform ──');
check(detectPlatform(makeEnv()) === 'chromium', '桌面 Chrome → chromium');
check(detectPlatform(makeEnv({ userAgent: UA.chromeAndroid })) === 'chromium', '安卓 Chrome → chromium');
check(
  detectPlatform(makeEnv({ userAgent: UA.iosSafari, maxTouchPoints: 5, hasInstallPromptApi: false })) === 'ios',
  'iOS Safari → ios',
);
check(detectPlatform(makeEnv({ userAgent: UA.ipadReal, maxTouchPoints: 5 })) === 'ios', 'iPad（真 UA）→ ios');
check(
  detectPlatform(makeEnv({ userAgent: UA.ipadAsMac, maxTouchPoints: 5, hasInstallPromptApi: false })) === 'ios',
  'iPadOS 13+ 伪装成 Mac（触点数 5）→ ios',
);
check(
  detectPlatform(makeEnv({ userAgent: UA.ipadAsMac, maxTouchPoints: 0 })) === 'chromium',
  '真 Mac（触点数 0）不被误判成 iOS —— 靠 onbeforeinstallprompt 落到 chromium',
);
check(
  detectPlatform(makeEnv({ userAgent: UA.ipadAsMac, maxTouchPoints: 0, hasInstallPromptApi: false })) === 'other',
  'Mac + 无安装 API（Safari 桌面）→ other（不显示入口，也不乱给步骤）',
);
check(detectPlatform(makeEnv({ userAgent: UA.wechatAndroid, maxTouchPoints: 5, hasInstallPromptApi: false })) === 'wechat', '微信 X5 安卓 → wechat（优先于 chromium）');
check(detectPlatform(makeEnv({ userAgent: UA.wechatIos, maxTouchPoints: 5, hasInstallPromptApi: false })) === 'wechat', '微信 iOS → wechat（优先于 ios）');
check(detectPlatform(makeEnv({ userAgent: UA.firefoxAndroid, maxTouchPoints: 5, hasInstallPromptApi: false })) === 'other', '安卓火狐（无 beforeinstallprompt）→ other');
check(detectPlatform(makeEnv({ userAgent: UA.ucAndroid, maxTouchPoints: 5, hasInstallPromptApi: false })) === 'other', 'UC 浏览器 → other');
check(detectPlatform(null) === 'other', '没有 window → other');

// ────────────────────── C. installEntryState（事件尚未捕获时） ──────────────────────

console.log('\n── C. installEntryState：事件未到达 / 已安装 ──');
check(
  installEntryState(makeEnv({ standaloneMedia: true, userAgent: UA.chromeAndroid })) === 'hidden',
  '已安装（standalone）→ hidden（整行不显示）',
);
check(installEntryState(makeEnv({ userAgent: UA.wechatAndroid })) === 'wechat', '微信 → wechat');
check(installEntryState(makeEnv({ userAgent: UA.iosSafari, hasInstallPromptApi: false })) === 'ios', 'iOS Safari → ios');
check(
  installEntryState(makeEnv({ userAgent: UA.chromeAndroid })) === 'hidden',
  'Chromium 但事件还没到 → hidden（宁可不显示，也不摆一个点了没反应的按钮）',
);
check(installEntryState(makeEnv({ userAgent: UA.firefoxAndroid, hasInstallPromptApi: false })) === 'hidden', 'Firefox 等无 API 环境 → hidden');
check(installEntryState(null) === 'hidden', '没有 window → hidden');

// ────────────────────── C′. 设置页「iOS 推送要先装到主屏幕」的判据 ──────────────────────

// 这个判据决定「设置页要不要多念一段安装说明」。写错的两个方向都很难受：
//   · 该显示时不显示 → 用户看到「不支持」以为推送坏了（这正是这条需求存在的理由）；
//   · 不该显示时显示 → 安卓 / 桌面上出现一句 iOS 的废话，微信里还会把人往
//     「添加到主屏幕」引（微信里根本做不到）。
console.log('\n── C′. needsHomeScreenInstallForPush ──');
check(
  needsHomeScreenInstallForPush(makeEnv({ userAgent: UA.iosSafari, hasInstallPromptApi: false })) === true,
  'iOS Safari 标签页 → true（要先装到主屏幕）',
);
check(
  needsHomeScreenInstallForPush(makeEnv({ userAgent: UA.iosSafari, hasInstallPromptApi: false, standaloneMedia: true })) === false,
  'iOS 已装到主屏幕（display-mode standalone）→ false',
);
check(
  needsHomeScreenInstallForPush(makeEnv({ userAgent: UA.ipadReal, standalone: true })) === false,
  'iPadOS 已安装（navigator.standalone）→ false',
);
check(
  needsHomeScreenInstallForPush(makeEnv({ userAgent: UA.chromeAndroid })) === false,
  '安卓 Chrome → false（安卓推送与安装无关，不该显示这句）',
);
check(needsHomeScreenInstallForPush(makeEnv()) === false, '桌面 Chrome → false');
check(
  needsHomeScreenInstallForPush(makeEnv({ userAgent: UA.wechatIos })) === false,
  '微信 iOS → false（微信里装不了也推不了，该说的是「在浏览器打开」，不在这里说）',
);
check(needsHomeScreenInstallForPush(null) === false, '没有 window → false');

// ────────────────────── D. beforeinstallprompt 生命周期 ──────────────────────

console.log('\n── D. subscribeInstallPrompt / promptInstall ──');

/** 一个能派发事件的假 window。全程只用它一个：install.ts 的监听是进程级单例。 */
function makePromptWindow(): any {
  const handlers: Record<string, Array<(e: unknown) => void>> = {};
  return {
    handlers,
    addEventListener(type: string, fn: (e: unknown) => void) {
      if (!handlers[type]) handlers[type] = [];
      handlers[type].push(fn);
    },
    removeEventListener() {},
    navigator: { userAgent: UA.chromeAndroid, maxTouchPoints: 5 },
    onbeforeinstallprompt: null,
    dispatch(type: string, event: unknown) {
      const list = handlers[type] ?? [];
      for (const fn of list) fn(event);
    },
  };
}

function makePromptEvent(opts: { outcome?: 'accepted' | 'dismissed'; promptThrows?: boolean } = {}): any {
  const state = { prevented: 0, prompted: 0 };
  const evt = {
    state,
    preventDefault() {
      state.prevented += 1;
    },
    prompt() {
      state.prompted += 1;
      if (opts.promptThrows) return Promise.reject(new Error('prompt rejected'));
      return Promise.resolve();
    },
    userChoice: Promise.resolve({ outcome: opts.outcome ?? 'accepted', platform: 'web' }),
  };
  return evt;
}

const promptWin = makePromptWindow();
check(canPromptInstall() === false, '订阅之前 canPromptInstall() 为 false');

// 两个订阅者：验证「多订阅者都会收到通知」，且单个订阅者抛错不影响别人。
let notifyCountA = 0;
let notifyCountB = 0;
subscribeInstallPrompt(() => {
  notifyCountA += 1;
}, promptWin);
subscribeInstallPrompt(() => {
  notifyCountB += 1;
  throw new Error('subscriber 自己的错，必须被吞掉');
}, promptWin);

check(Object.keys(promptWin.handlers).length >= 1, 'app 里挂上了 beforeinstallprompt 监听', JSON.stringify(Object.keys(promptWin.handlers)));

const evt1 = makePromptEvent({ outcome: 'accepted' });
promptWin.dispatch('beforeinstallprompt', evt1);
check(evt1.state.prevented === 1, '捕获事件时调了 preventDefault（避免 Chrome 自己弹 mini-infobar）');
check(canPromptInstall() === true, '捕获后 canPromptInstall() 为 true');
check(notifyCountA === 1 && notifyCountB === 1, '两个订阅者各收到一次通知', `A=${notifyCountA} B=${notifyCountB}`);
check(
  installEntryState(promptWin) === 'prompt',
  '事件到达后 installEntryState 翻成 prompt（入口从 hidden 变成可点）',
);

// 真正的安装流程（async，顶层 await）。
const first = await promptInstall();
check(first === 'accepted', 'promptInstall() 接受 → accepted', String(first));
check(canPromptInstall() === false, 'accept 之后能力被清空');
check(installEntryState(promptWin) === 'hidden', '装好之后入口消失 —— hidden');

// 🔴 连点两次：第二次必须返回 unavailable，而不是抛错或静默挂着。
const evt2 = makePromptEvent({ outcome: 'dismissed' });
promptWin.dispatch('beforeinstallprompt', evt2);
const a = await promptInstall();
const b = await promptInstall();
check(a === 'dismissed', '用户取消 → dismissed', String(a));
check(b === 'unavailable', '同一个事件第二次使用 → unavailable（事件只能用一次）', String(b));
check(evt2.state.prompted === 1, '第二次点击根本没有再调 prompt()', `prompted=${evt2.state.prompted}`);

// prompt() 抛错：不能把异常漏给调用方（调用方在渲染里 click handler 里，抛出去就是页面报错）。
const evt3 = makePromptEvent({ promptThrows: true });
promptWin.dispatch('beforeinstallprompt', evt3);
const c = await promptInstall();
check(c === 'unavailable', 'prompt() reject → unavailable（永不 reject）', String(c));
check(canPromptInstall() === false, '失败后能力同样被清空，不会反复失败');

// 没有事件时直接调用。
const d = await promptInstall();
check(d === 'unavailable', '从来没有事件 → unavailable', String(d));

// appinstalled：来自浏览器自己的通知，入口应立刻消失。
promptWin.dispatch('beforeinstallprompt', makePromptEvent());
check(canPromptInstall() === true, '重新捕获到一个事件');
promptWin.dispatch('appinstalled', {});
check(canPromptInstall() === false, 'appinstalled 之后能力清空');
check(notifyCountA >= 4, '订阅者在 appinstalled 时也被通知了一次', `A=${notifyCountA}`);

// 退订：「我」页每次挂载都订阅，切 Tab 会卸载重挂 —— 没有退订就是一路累积死回调。
let unsubCount = 0;
const unsubscribe = subscribeInstallPrompt(() => {
  unsubCount += 1;
}, promptWin);
promptWin.dispatch('beforeinstallprompt', makePromptEvent());
check(unsubCount === 1, '新订阅者收到通知');
unsubscribe();
promptWin.dispatch('beforeinstallprompt', makePromptEvent());
check(unsubCount === 1, '退订之后不再收到通知（卸载的组件不会留着死回调）');

// ────────────────────── E. 更新横幅判据 ──────────────────────

console.log('\n── E. 更新横幅判据（update-banner.ts） ──');

function makeStorage(opts: { throwOnRead?: boolean; throwOnWrite?: boolean } = {}): any {
  const map: Record<string, string> = {};
  return {
    map,
    getItem(k: string) {
      if (opts.throwOnRead) throw new Error('access denied');
      return k in map ? map[k] : null;
    },
    setItem(k: string, v: string) {
      if (opts.throwOnWrite) throw new Error('QuotaExceededError');
      map[k] = v;
    },
  };
}

check(
  UPDATE_BANNER_DISMISS_KEY.indexOf('dangerous.') === 0,
  `键名带 dangerous. 前缀（${UPDATE_BANNER_DISMISS_KEY}）`,
);

const clean = makeStorage();
check(shouldShowUpdateBanner(null, clean) === false, '还没检查（snapshot=null）→ 不显示');
check(shouldShowUpdateBanner({ newer: false, serverVersion: 'v0.44.0' }, clean) === false, '版本一致（newer=false）→ 不显示');
check(shouldShowUpdateBanner({ newer: true, serverVersion: '' }, clean) === false, '服务端没给版本号 → 不显示（不谎报）');
check(shouldShowUpdateBanner({ newer: true, serverVersion: 'v0.44.0' }, clean) === true, '真有新版本 → 显示');

dismissUpdateBanner(clean);
check(clean.map[UPDATE_BANNER_DISMISS_KEY] === '1', '关闭写入 sessionStorage（值为 1）');
check(isUpdateBannerDismissed(clean) === true, '关闭后 isUpdateBannerDismissed 为 true');
check(shouldShowUpdateBanner({ newer: true, serverVersion: 'v0.44.0' }, clean) === false, '关闭后同一会话不再显示');

const denied = makeStorage({ throwOnRead: true });
check(isUpdateBannerDismissed(denied) === false, 'storage 读抛异常 → 当成没关闭');
check(shouldShowUpdateBanner({ newer: true, serverVersion: 'v0.44.0' }, denied) === true, 'storage 不可用时照常显示（隐私模式不该静默关掉功能）');

const quota = makeStorage({ throwOnWrite: true });
let threw = false;
try {
  dismissUpdateBanner(quota);
} catch {
  threw = true;
}
check(threw === false, 'storage 写抛异常也不能把异常漏出去（组件还有内存态兜底）');
check(shouldShowUpdateBanner({ newer: true, serverVersion: 'v0.44.0' }, null) === true, '没有 storage（null）→ 照常显示');

// ────────────────────── F. 横幅定位：不许盖住顶栏 ──────────────────────
//
// 这条是静态断言（读 CSS 原文），理由：横幅的定位一旦从「顶栏正下方」退回 `top: 0`，
// 行为上完全看不出来 —— 它照样显示、照样能点、测试照样绿，只是顶栏上的「搜索 / 加号」
// 两个按钮被浮层吃掉，用户点不到。这种回归没有任何运行时信号，只能钉在这里。

console.log('\n── F. 横幅定位（不许盖住顶栏的可点区域）──');

const CSS = readFileSync(join(dirname(fileURLToPath(import.meta.url)), '..', 'src', 'styles.css'), 'utf8');

function cssBlock(source: string, selector: string): string {
  const at = source.indexOf(selector + ' {');
  if (at < 0) return '';
  const end = source.indexOf('}', at);
  return end > at ? source.substring(at, end) : '';
}

const bannerBlock = cssBlock(CSS, '.upd-banner');
check(bannerBlock.length > 0, 'styles.css 里有 .upd-banner 规则');
check(
  bannerBlock.indexOf('top: calc(var(--safe-top) + var(--topbar-h))') >= 0,
  '.upd-banner 的 top = 安全区 + 顶栏高度（顶栏正下方）',
  bannerBlock,
);
check(!/top:\s*0\s*;/.test(bannerBlock), '.upd-banner 没有退回 top: 0（那会盖住顶栏的搜索/加号）');
check(
  CSS.indexOf('@media (min-width: 1024px) {\n  .upd-banner { left: var(--side-w); }') >= 0,
  '宽屏下横幅右移到竖导航右侧（不压 68px 侧栏的四个 Tab 按钮）',
);
// 安全区与顶栏高度必须是同一个来源，不能各写一份数字。
check(CSS.indexOf('--safe-top: env(safe-area-inset-top, 0px);') >= 0, '--safe-top 仍是 env(safe-area-inset-top) 的真源');
check(CSS.indexOf('--topbar-h: 48px;') >= 0, '--topbar-h 仍是 :root 上的唯一来源');
check(
  CSS.indexOf('padding-top: var(--safe-top);') >= 0,
  '.app-shell 的 padding-top 确实吃 --safe-top（横幅的 top 才有同一个基准）',
);

// 内联横幅（旧 bundle 场景）同样是「顶栏正下方」，但必须给不认识 CSS 自定义属性的
// 内核（Android 5 WebView 37）留 top:0 的兜底 —— 老内核会整条丢弃第二条声明。
const INDEX = readFileSync(join(dirname(fileURLToPath(import.meta.url)), '..', 'index.html'), 'utf8');
const inlineBanner = cssBlock(INDEX, '#dangerous-version-banner');
check(inlineBanner.length > 0, 'index.html 里有 #dangerous-version-banner 的内联样式');
check(
  inlineBanner.indexOf('top: calc(var(--safe-top, 0px) + var(--topbar-h, 48px))') >= 0,
  '内联横幅的 top 与 React 横幅同一口径（并带 var() 的兜底值）',
  inlineBanner,
);
check(/top:\s*0;/.test(inlineBanner), '内联横幅保留 top: 0 作为旧内核（不支持自定义属性）的兜底');

console.log(`\n${assertions} 项断言，${failed} 项失败`);
console.log(
  failed === 0
    ? '结论：全部通过'
    : '结论：有失败 —— 安装入口 / 更新横幅在真机上会出现「点了没反应」「永远不出现」或「盖住顶栏按钮」',
);
if (failed > 0) {
  process.exitCode = 1;
}
if (failed > 0) {
  process.exitCode = 1;
}
