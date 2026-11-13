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
import { isVersionNewer } from '../src/version.ts';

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

// 🔴 v0.44.0 修的那个 bug：`beforeinstallprompt` 的派发受「互动启发式」约束，而且
// 每次页面加载最多只派发一次；旧逻辑「拿不到事件就 hidden」= 绝大多数 Chromium 用户
// 第一次进「我」页看到的是空白。
// 现在拿不到事件走 menuOnly（教从浏览器菜单安装）。这一格变回 hidden 就是功能再次消失。
check(
  installEntryState(makeEnv({ userAgent: UA.chromeAndroid })) === 'menuOnly',
  '安卓 Chrome 事件还没到 → menuOnly（教「从菜单安装」，不是整行消失）',
  String(installEntryState(makeEnv({ userAgent: UA.chromeAndroid }))),
);
check(installEntryState(makeEnv()) === 'menuOnly', '桌面 Chrome 事件还没到 → menuOnly');
check(
  installEntryState(makeEnv({ userAgent: UA.ipadAsMac, maxTouchPoints: 0 })) === 'menuOnly',
  '真 Mac 上的 Chrome（触点数 0）→ menuOnly',
);
check(
  installEntryState(makeEnv({ userAgent: UA.firefoxAndroid, hasInstallPromptApi: false })) === 'hidden',
  'Firefox 等无 API 环境 → hidden（那边确实没有可执行路径）',
);
check(installEntryState(null) === 'hidden', '没有 window（node / SSR）→ hidden');

// 穷举：把所有「平台判成 chromium」的 UA 都过一遍 —— 只要没装、没刚装完，就**绝不**允许
// hidden。这条不变量比逐个向量更难被将来的改动悄悄破坏。
const CHROMIUM_VECTORS = [
  { name: '桌面 Chrome', userAgent: UA.chromeDesktop },
  { name: '安卓 Chrome', userAgent: UA.chromeAndroid },
  { name: 'Mac 触点数 0（真 Mac）', userAgent: UA.ipadAsMac },
];
let chromiumHidden = 0;
for (const v of CHROMIUM_VECTORS) {
  const state = installEntryState(makeEnv({ userAgent: v.userAgent }));
  if (state === 'hidden') chromiumHidden += 1;
}
check(
  chromiumHidden === 0,
  `穷举 ${CHROMIUM_VECTORS.length} 个 Chromium 向量：拿不到事件时一个都不许 hidden`,
  CHROMIUM_VECTORS.map((v) => `${v.name} → ${installEntryState(makeEnv({ userAgent: v.userAgent }))}`).join('\n'),
);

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

// 🔴 v0.45.0：`isVersionNewer` 从「不相等」改成「服务端**高于**本地」。
//    下面四条向量里，**第三条（回滚）是这次修改存在的全部理由**：旧的 `!==` 实现会让
//    版本更高的客户端在服务端回滚（v0.45 → v0.44）后看到一条点刷新也消不掉的横幅 ——
//    刷新后本地版本没变，判据永远成立。第四条证明用的是数字段比较而不是字符串比较
//    （`v0.9.0` < `v0.10.0`）：少它的话，前三条的期望在字符串比较下也全部成立，
//    等于没证明「真的用了 compareVersions」。
//    实测：把实现换回 `!==` 后，只有第三条与第四条红，前两条照样绿 —— 装饰性判据的典型形状。
check(
  isVersionNewer('v0.45.0', 'v0.45.0') === false,
  '版本相同 → 不提示（否则每次检查更新都会横幅）',
);
check(
  isVersionNewer('v0.46.0', 'v0.45.0') === true,
  '服务端更高 → 提示（这是横幅存在的唯一理由）',
);
check(
  isVersionNewer('v0.44.0', 'v0.45.0') === false,
  '服务端更低（回滚场景）→ **不提示**：旧实现 `!==` 在这里返回 true，刷新永远消不掉',
);
check(
  isVersionNewer('v0.9.0', 'v0.10.0') === false,
  '按数字段比较而不是字符串比较（v0.9.0 < v0.10.0）—— 否则「用了 compareVersions」没被证明',
);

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

// ────────────────────── G. sw.js：透传 fetch handler（v0.44.0） ──────────────────────
//
// 「安装到桌面」在 Chromium 上成立的前提是 `beforeinstallprompt`，而那个事件的派发
// 至今仍要求 service worker 存在 fetch handler（Chrome 108/112 移除的是**菜单安装**
// 的那条要求，不是事件派发的）。所以这段是静态断言：把它删掉，功能就是死的，
// 而删掉之后**没有任何运行时信号** —— 页面照常工作，只是入口永远停在 menuOnly。

console.log('\n── G. sw.js：必须有透传 fetch handler，且一个 caches 都不许碰 ──');

const SW = readFileSync(join(dirname(fileURLToPath(import.meta.url)), '..', 'public', 'sw.js'), 'utf8');

/**
 * 去掉**块注释**（`/* … *\/`）与**行首 `//` 的整行注释**。
 *
 * ⚠ 它剥不干净：**行内尾注释原样保留**（`var a = 1; // caches` 剥后仍含 `caches`）。
 * 这是刻意的，不是漏做 —— 要正确剥行内尾注释必须先懂字符串字面量，而手写的
 * `//.*$` 会把 `var u = "https://x/y"` 截成 `var u = "https:`，也就是**把真代码藏起来**
 * → 判据变假绿。假红有出口（把注释挪到行首即可），假绿没有。
 *
 * 已知代价：将来若有人在某行代码尾部写一句含 `caches` 的注释，下面那条断言会假红。
 * 遇到时**不要**改这里去剥尾注释，把注释挪成行首整行注释就行。
 */
function swCodeOnly(source: string): string {
  const noBlock = source.replace(/\/\*[\s\S]*?\*\//g, '');
  return noBlock
    .split('\n')
    .filter((line) => line.trim().indexOf('//') !== 0)
    .join('\n');
}

/**
 * 定位某个调用的第一个括号组，返回**实参原文**与**右括号之后的下标**。
 *
 * 为什么需要它：`respondWith(...)` 里 `fetch(req)`、`fetch(event.request)`、
 * `fetch(new Request(req))` 是同一件事（原样转发这个请求）。用子串 `fetch(req)` 去判会让
 * 后两种**假红**（QA 报告 §3-B2 独立抓到了这一面），所以判据必须先把实参切出来再判形态。
 * 返回 `end` 是为了让调用方还能看到「括号之后还链了什么」——链尾同样是契约的一部分。
 *
 * 只做括号配平 + 跳过字符串字面量（`'` `"` `` ` ``，含 `\` 转义）。`sw.js` 里没有正则
 * 字面量；注释由调用方先用 `swCodeOnly()` 剥掉（行内尾注释不影响配平）。
 *
 * 取不到时返回 `{ inner: '', end: -1 }`（调用不存在 / 括号不配平 / 字符串没闭合）——
 * 调用方必须把 `end < 0` 当成**红**，不能当成「跳过」：缺席不是通过。
 *
 * @param source 已剥注释的源码。
 * @param callToken 调用前缀，必须以 `(` 结尾，例如 `event.respondWith(`。
 * @return 实参原文（已 trim）与右括号之后的下标；取不到时 inner 为空串、end 为 -1。
 */
function extractCallSpan(source: string, callToken: string): { inner: string; end: number } {
  const at = source.indexOf(callToken);
  if (at < 0) return { inner: '', end: -1 };
  const start = at + callToken.length; // 指向 '(' 之后
  let depth = 0;
  let quote = '';
  for (let i = start - 1; i < source.length; i += 1) {
    const ch = source[i];
    if (quote !== '') {
      if (ch === '\\') {
        i += 1;
      } else if (ch === quote) {
        quote = '';
      }
      continue;
    }
    if (ch === "'" || ch === '"' || ch === '`') {
      quote = ch;
      continue;
    }
    if (ch === '(') {
      depth += 1;
      continue;
    }
    if (ch === ')') {
      depth -= 1;
      if (depth === 0) return { inner: source.substring(start, i).trim(), end: i + 1 };
    }
  }
  return { inner: '', end: -1 };
}

const swCode = swCodeOnly(SW);

check(SW.indexOf("self.addEventListener('fetch'") >= 0, "sw.js 注册了 'fetch' 事件（beforeinstallprompt 的前提）");

// 取出 fetch handler 的函数体，后面几条都在它身上看。
const fetchAt = SW.indexOf("self.addEventListener('fetch'");
const fetchEnd = fetchAt >= 0 ? SW.indexOf('\n});', fetchAt) : -1;
const fetchBlock = fetchAt >= 0 && fetchEnd > fetchAt ? SW.substring(fetchAt, fetchEnd) : '';
check(fetchBlock.length > 0, '能定位到 fetch handler 的函数体');
check(
  fetchBlock.indexOf('event.respondWith(') >= 0,
  'handler 真的调了 respondWith（Chrome 112 起会**忽略空的 fetch handler**，空函数体等于没写）',
  fetchBlock.split('\n').slice(0, 6).join('\n'),
);
// 🔴 这一条判的是**契约**：「respondWith 的实参 = 原样转发这个请求，不改响应、不加选项」。
//
//    形态用**白名单**，不用黑名单：`fetch(...)` 的括号内容（空白归一化后）必须整串等于
//    下面四种之一。理由——黑名单要求写判据的人预先想到所有坏写法，白名单要求写代码的人
//    证明自己的写法在名单里：**未知形态默认红，而不是默认绿**。
//      req                        ← 线上写法
//      event.request              ← 等价写法（旧判据的假红面，QA §3-B2 抓到的）
//      new Request(req)           ← 等价写法
//      new Request(event.request)
//    `fetch(req, { cache: 'no-store' })` 与 `new Request(req, { cache: 'no-store' })`
//    **都是红**：后者逗号在嵌套括号里，「禁止顶层逗号」这种黑名单写法会放它过去，
//    而它同样改变行为（每条同源 GET 绕过 HTTP 缓存）。
//
//    链尾规则：`fetch(...)` 之后**只允许** `.catch(`。它是错误路径兜底
//    （`return Response.error()` 等价于「没有 SW」），**线上代码现在就长这样**；
//    `.then(` 是改造响应内容的入口 —— 恒等的 `.then(function (r) { return r; })` 也禁，
//    因为判据挡的是入口不是这一次的用法。遇到这条假红时删掉那个 `.then`，别放宽判据。
//
//    ⚠ 已知代价（假红）：将来有人写出一种**等价但不在名单里**的新形态（例如
//    `fetch(request.clone())`）会判红。处置是「往名单里加一条并说明为什么等价」——
//    这是一次有价值的评审，不是噪声；这是白名单唯一能被接受的原因。
//
//    推翻条件：只有当「SW 必须参与响应」（离线壳成为需求）时才需要放宽 —— 那属于改
//    v0.14.0 的决定，先改文档再改这里，不要在代码里单方面松。
const FETCH_PASSTHROUGH_ARGS = ['req', 'event.request', 'newRequest(req)', 'newRequest(event.request)'];
const respondSpan = extractCallSpan(swCode, 'event.respondWith(');
const respondArg = respondSpan.inner;
const fetchSpan = extractCallSpan(respondArg, 'fetch(');
const fetchArgCanonical = fetchSpan.inner.replace(/\s+/g, '');
const fetchArgWhitelisted = FETCH_PASSTHROUGH_ARGS.indexOf(fetchArgCanonical) >= 0;
// fetch(...) 之后剩下的部分：必须是空串，或以 .catch( 开头（别的链尾都是「改造」的入口）
const fetchTail = fetchSpan.end >= 0 ? respondArg.slice(fetchSpan.end).trim() : '(取不到 fetch 调用)';
const fetchTailOk = fetchSpan.end >= 0 && (fetchTail === '' || fetchTail.indexOf('.catch(') === 0);
const fetchAtCode = swCode.indexOf("self.addEventListener('fetch'");
const fetchEndCode = fetchAtCode >= 0 ? swCode.indexOf('\n});', fetchAtCode) : -1;
const fetchBlockCode =
  fetchAtCode >= 0 && fetchEndCode > fetchAtCode ? swCode.substring(fetchAtCode, fetchEndCode) : '';
const noNewResponse = fetchBlockCode.indexOf('new Response(') < 0;
check(
  fetchArgWhitelisted && fetchTailOk && noNewResponse,
  'respondWith 的实参是原样 fetch(<白名单>) 的纯透传（允许 .catch 兜错误路径；禁止 .then / 选项参数 / new Response 改造响应）',
  [
    `实参=${JSON.stringify(respondArg)}`,
    `fetch 实参（归一化后）=${JSON.stringify(fetchArgCanonical)}`,
    `在白名单=${fetchArgWhitelisted}`,
    `链尾只允许 .catch=(${fetchTailOk}) tail=${JSON.stringify(fetchTail)}`,
    `handler 内不含 new Response(=${noNewResponse}`,
  ].join(' | '),
);
check(
  fetchBlock.indexOf("req.method !== 'GET'") >= 0,
  '只拦 GET：非 GET 被 SW 包一层可能丢 body / 改变 redirect 语义，且与安装能力无关',
);
check(fetchBlock.indexOf('.origin') >= 0, '做了同源判断（跨域不拦截）');
check(
  (fetchBlock.match(/try \{/g) ?? []).length >= 2,
  '内层 + 外层都有 try/catch：出任何意外都不能拦请求',
  `try 次数=${(fetchBlock.match(/try \{/g) ?? []).length}`,
);

// 零缓存：v0.14.0 的决定没变。fetch handler 只转发，一个 caches 都不碰。
// 判据扫的是 swCodeOnly() 的输出：**块注释 + 行首 // 已剥，行内尾注释没剥**
// （为什么不剥见该函数的注释 —— 剥尾注释会把 "https://…" 截断成假绿）。
// 也就是说：注释里反复写着的「一个 caches 都不碰」不会误伤，因为它们是行首或块注释；
// 但若将来有人写出含 caches 的**行内尾注释**，这里会假红 —— 把注释挪到行首即可。
check(swCode.indexOf('caches') < 0, 'sw.js 代码里不出现 caches（没有缓存层，行为与「没有 SW」一致）');
check(swCode.indexOf('CacheStorage') < 0 && swCode.indexOf('cache.addAll') < 0, '也没有用 CacheStorage / cache.addAll 之类绕过 caches 的写法');

// 严格 ES5：Android 5 的老 WebView 里，新语法会在 install 阶段直接语法报错，
// 表现为「推送开关打开了但永远收不到」—— 连 fetch 事件都不会注册上。
check(swCode.indexOf('=>') < 0, '没有箭头函数');
check(!/\b(const|let)\s/.test(swCode), '没有 const / let（只用 var）');
check(swCode.indexOf('`') < 0, '没有模板字符串');
check(!/\basync\b/.test(swCode) && !/\bawait\b/.test(swCode), '没有 async / await');
check(!/\.\.\./.test(swCode), '没有展开运算符');
check(!/function\s*\([^)]*=[^)]*\)/.test(swCode), '没有默认参数');

// fetch handler 与「推送还能用」这两件事互不影响：其余四个监听必须还在。
for (const eventName of ['install', 'activate', 'push', 'notificationclick']) {
  check(SW.indexOf(`self.addEventListener('${eventName}'`) >= 0, `原有的 '${eventName}' 监听仍在（加 fetch 不改推送行为）`);
}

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
