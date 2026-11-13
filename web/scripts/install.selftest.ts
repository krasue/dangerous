// `web/src/install.ts` / `web/src/app-update.ts` / `web/src/update-banner.ts` 的自测（v0.46.0）。
//
// 为什么这些必须有向量表，而不是「跑一遍 happy path」：
//
//   1. 入口六态里每一格都对应**一类真机**，而本机 Chrome 永远只落在其中一格：
//      在原生壳里（老壳 0.20.4 / 新壳）、手机浏览器、微信 X5、iPhone、伪装成 Mac 的
//      iPad、桌面。写错任何一格的代价都很具体 —— 微信里给出一句做不到的说明、
//      老壳用户看到一个点了没反应的按钮、iPhone 用户去下载一个打不开的安装包。
//   2. 「下载地址与网页同源」这条判据（PRD Q1）是**老壳能不能升级的唯一开关**：
//      老壳的 shouldOverrideUrlLoading 把同源链接留在 WebView 里，而它没有
//      DownloadListener —— 同源 .apk 点下去等于「什么都没发生」。这条在本机浏览器上
//      永远复现不出来（本机 Chrome 会老老实实下载）。
//   3. 「稍后」的三条规则（本次会话 / 同一自然日 / 跨天）决定「会不会烦到用户」。
//      写错的方向只有两个：永远不弹（功能等于没有）或者一天弹三次（用户会卸载）。
//   4. 更新横幅的判据（newer / 关闭过 / storage 不可用）同理：storage 抛异常时若判成
//      「已关闭」，功能就在隐私模式下永久消失且没有任何报错。
//
// 跑法：node --experimental-strip-types web/scripts/install.selftest.ts
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
import {
  detectInstallTarget,
  detectPlatform,
  INSTALL_ENTRY_NOTE,
  INSTALL_ENTRY_TITLE,
  INSTALL_ENTRY_VALUE,
  installEntryState,
  isInAppShell,
  isStandalone,
  needsHomeScreenInstallForPush,
  normalizeClientInfo,
  readClientInfo,
  resolveDownloadPlan,
  shellVersionName,
} from '../src/install.ts';
import {
  clampPercent,
  CLIENT_PROMPT_SESSION_KEY,
  CLIENT_PROMPT_SNOOZE_KEY,
  dayKey,
  formatApproxSize,
  isClientUpdateAvailable,
  isSessionSnoozed,
  markSessionSnoozed,
  normalizeUpdateState,
  openDownloadUrl,
  parseLatestRelease,
  readSnooze,
  shouldPromptClientUpdate,
  updateButtonLabel,
  updateStateHint,
  writeSnooze,
} from '../src/app-update.ts';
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
  // 老壳（v0.20.4）给 WebView 追加的标记（PRD F3）。新壳也带，只是版本名不同。
  shell0204:
    'Mozilla/5.0 (Linux; Android 10; M2012K11AC Build/QKQ1.200826.002; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/66.0.3359.126 Mobile Safari/537.36 DangerousAndroid/0.20.4',
  shell046: '',
};

interface EnvOptions {
  userAgent?: string;
  maxTouchPoints?: number;
  standalone?: boolean;
  /** 是否提供 `onbeforeinstallprompt`（Chromium 家族的特征，detectPlatform 用）。 */
  hasInstallPromptApi?: boolean;
  /** matchMedia 的行为：正常 / 抛异常 / 不存在。 */
  matchMedia?: 'normal' | 'throws' | 'missing';
  /** matchMedia('(display-mode: standalone)') 的返回值。 */
  standaloneMedia?: boolean;
  /**
   * 造一个「有桥」的壳。
   *   undefined  → 完全没有 window.DangerousNative（老壳 / 浏览器）
   *   null       → 有对象但**没有** getClientInfo（半残的壳）
   *   其它       → getClientInfo() 返回这个值（对象或 JSON 字符串都行）
   */
  clientInfo?: unknown;
  origin?: string;
  protocol?: string;
}

/** 造一个宿主环境。默认「桌面 Chrome、没装、matchMedia 说不是 standalone」。 */
function makeEnv(opts: EnvOptions = {}): any {
  const env: any = {
    navigator: {
      userAgent: opts.userAgent ?? UA.chromeDesktop,
      maxTouchPoints: opts.maxTouchPoints ?? 0,
    },
    location: {
      origin: opts.origin ?? 'https://app.example.com',
      protocol: opts.protocol ?? 'https:',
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
  if (opts.clientInfo !== undefined) {
    const value = opts.clientInfo;
    env.DangerousNative = value === null ? {} : { getClientInfo: () => value };
  }
  return env;
}

/** 新壳的自报身份（PRD P0-1 的返回形状）。 */
const CLIENT_NEW = { versionCode: 4600, versionName: '0.46.0', canSelfUpdate: true };
/** 老壳若真被植入了桥，也只是这个形状（没有下载能力）。 */
const CLIENT_NO_SELF_UPDATE = { versionCode: 6, versionName: '0.20.4', canSelfUpdate: false };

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

// ────────────────────── B. detectPlatform（推送提示用） ──────────────────────
//
// 这个函数 v0.46.0 起**不再决定安装入口**（入口看 detectInstallTarget），但推送那条
// 「权限被拒后去哪里改」还按它给真实路径，所以向量表照旧要全绿 —— 它退化成
// 「平台分类器」，两个消费方，任何一格错了都会给用户一条走不通的路径。

console.log('\n── B. detectPlatform（推送提示用） ──');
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
  'Mac + 无安装 API（Safari 桌面）→ other',
);
check(
  detectPlatform(makeEnv({ userAgent: UA.wechatAndroid, maxTouchPoints: 5, hasInstallPromptApi: false })) === 'wechat',
  '微信 X5 安卓 → wechat（优先于 chromium）',
);
check(detectPlatform(makeEnv({ userAgent: UA.wechatIos, maxTouchPoints: 5, hasInstallPromptApi: false })) === 'wechat', '微信 iOS → wechat（优先于 ios）');
check(detectPlatform(makeEnv({ userAgent: UA.firefoxAndroid, maxTouchPoints: 5, hasInstallPromptApi: false })) === 'other', '安卓火狐 → other');
check(detectPlatform(makeEnv({ userAgent: UA.ucAndroid, maxTouchPoints: 5, hasInstallPromptApi: false })) === 'other', 'UC 浏览器 → other');
check(detectPlatform(null) === 'other', '没有 window → other');

// ────────────────────── B′. detectInstallTarget（入口六态用） ──────────────────────

console.log('\n── B′. detectInstallTarget ──');
check(detectInstallTarget(makeEnv({ userAgent: UA.chromeAndroid })) === 'android', '安卓 Chrome → android');
check(detectInstallTarget(makeEnv({ userAgent: UA.firefoxAndroid })) === 'android', '安卓火狐 → android（也能下 APK）');
check(detectInstallTarget(makeEnv({ userAgent: UA.ucAndroid })) === 'android', 'UC → android');
check(detectInstallTarget(makeEnv({ userAgent: UA.wechatAndroid })) === 'wechat', '微信安卓 → wechat（早于 android）');
check(detectInstallTarget(makeEnv({ userAgent: UA.wechatIos })) === 'wechat', '微信 iOS → wechat（早于 ios）');
check(detectInstallTarget(makeEnv({ userAgent: UA.iosSafari })) === 'ios', 'iOS Safari → ios');
check(detectInstallTarget(makeEnv({ userAgent: UA.ipadAsMac, maxTouchPoints: 5 })) === 'ios', 'iPad 伪装成 Mac → ios');
check(detectInstallTarget(makeEnv({ userAgent: UA.ipadAsMac, maxTouchPoints: 0 })) === 'desktop', '真 Mac → desktop');
check(detectInstallTarget(makeEnv()) === 'desktop', '桌面 Chrome → desktop');
check(detectInstallTarget(null) === 'desktop', '没有 window → desktop（服务端渲染时按桌面处理）');

// ────────────────────── C. 入口六态（v0.46.0 的核心） ──────────────────────

console.log('\n── C. installEntryState：六态 ──');

// 1) 新壳：UA 带壳标记 + getClientInfo 说 canSelfUpdate → 不显示「安装应用程序」
check(
  installEntryState(makeEnv({ userAgent: UA.shell0204, clientInfo: CLIENT_NEW })) === 'newShell',
  '在壳里 + canSelfUpdate=true → newShell（入口换成「检查更新」）',
  String(installEntryState(makeEnv({ userAgent: UA.shell0204, clientInfo: CLIENT_NEW }))),
);
check(
  installEntryState(makeEnv({ userAgent: UA.shell0204, clientInfo: JSON.stringify(CLIENT_NEW) })) === 'newShell',
  'getClientInfo 回 JSON 字符串也认（Android 侧常回字符串）',
);

// 2) 老壳：UA 带壳标记但没有任何桥
check(
  installEntryState(makeEnv({ userAgent: UA.shell0204 })) === 'oldShell',
  '在壳里但没有 getClientInfo（0.20.4）→ oldShell',
);
check(
  installEntryState(makeEnv({ userAgent: UA.shell0204, clientInfo: null })) === 'oldShell',
  '有 DangerousNative 对象但没有 getClientInfo → oldShell（半残的壳不当作新壳）',
);
check(
  installEntryState(makeEnv({ userAgent: UA.shell0204, clientInfo: CLIENT_NO_SELF_UPDATE })) === 'oldShell',
  'canSelfUpdate=false → oldShell（宁可让用户多下一次，也不给死按钮）',
);
check(
  installEntryState(makeEnv({ userAgent: UA.shell0204, clientInfo: { versionCode: 4600, versionName: '0.46.0' } })) === 'oldShell',
  'canSelfUpdate 字段缺失 → oldShell（缺字段按不能自更新处理）',
);
check(
  installEntryState(makeEnv({ userAgent: UA.shell0204, clientInfo: { versionCode: 0, versionName: '', canSelfUpdate: true } })) === 'oldShell',
  'getClientInfo 返回垃圾（versionCode=0 / 空版本名）→ oldShell',
);
check(
  installEntryState(makeEnv({ userAgent: UA.shell0204, clientInfo: 'not-json' })) === 'oldShell',
  'getClientInfo 返回非 JSON 垃圾 → oldShell（解析失败不能崩、也不能当成新壳）',
);

// 3) 安卓浏览器
check(
  installEntryState(makeEnv({ userAgent: UA.chromeAndroid })) === 'androidBrowser',
  '非壳 + 安卓 UA → androidBrowser（点一下下 APK）',
);
check(
  installEntryState(makeEnv({ userAgent: UA.firefoxAndroid, hasInstallPromptApi: false })) === 'androidBrowser',
  '安卓火狐 → androidBrowser（以前是 hidden，现在也能下 APK）',
);

// 4) iOS
check(installEntryState(makeEnv({ userAgent: UA.iosSafari, hasInstallPromptApi: false })) === 'ios', 'iOS Safari → ios');
check(installEntryState(makeEnv({ userAgent: UA.ipadReal, maxTouchPoints: 5 })) === 'ios', 'iPad → ios');
check(
  installEntryState(makeEnv({ userAgent: UA.ipadAsMac, maxTouchPoints: 5, hasInstallPromptApi: false })) === 'ios',
  'iPadOS 伪装成 Mac → ios（否则会给一个装不上的下载）',
);
check(
  installEntryState(makeEnv({ userAgent: UA.iosSafari, standalone: true })) === 'ios',
  'iOS 已添加到主屏幕（standalone）仍 → ios（PWA 兜底不许抢走 iOS 的正确说明）',
);

// 5) 微信
check(installEntryState(makeEnv({ userAgent: UA.wechatAndroid })) === 'wechat', '微信安卓 → wechat');
check(installEntryState(makeEnv({ userAgent: UA.wechatIos })) === 'wechat', '微信 iOS → wechat（优先于 ios）');

// 6) 桌面
check(installEntryState(makeEnv()) === 'desktop', '桌面 Chrome → desktop');
check(
  installEntryState(makeEnv({ userAgent: UA.ipadAsMac, maxTouchPoints: 0 })) === 'desktop',
  '真 Mac → desktop（不会被当成 iPad）',
);

// 7) 边界：安卓上的 PWA 独立窗口 = 已经在「App」里，但不带桥 → oldShell
check(
  installEntryState(makeEnv({ userAgent: UA.chromeAndroid, standaloneMedia: true })) === 'oldShell',
  '安卓 PWA 独立窗口（无壳标记）→ oldShell（该去装真客户端，而不是再看一遍安装入口）',
);
check(
  isInAppShell(makeEnv({ userAgent: UA.chromeAndroid, standaloneMedia: true })) === true,
  'isInAppShell 认得安卓 PWA 独立窗口',
);
check(isInAppShell(makeEnv({ userAgent: UA.chromeAndroid })) === false, '安卓普通标签页不算「在 App 里」');
check(shellVersionName(makeEnv({ userAgent: UA.shell0204 })) === '0.20.4', '从 UA 里取出壳版本名 0.20.4');
check(shellVersionName(makeEnv({ userAgent: UA.chromeAndroid })) === '', '不在壳里时壳版本名为空');
check(installEntryState(null) === 'desktop', '没有 window（node / SSR）→ desktop（不抛异常）');

// 六态穷举：每个状态都必须能被造出来，且**没有** hidden 这种「整行消失」的结果。
const SIX_STATES = [
  installEntryState(makeEnv({ userAgent: UA.shell0204, clientInfo: CLIENT_NEW })),
  installEntryState(makeEnv({ userAgent: UA.shell0204 })),
  installEntryState(makeEnv({ userAgent: UA.chromeAndroid })),
  installEntryState(makeEnv({ userAgent: UA.iosSafari, hasInstallPromptApi: false })),
  installEntryState(makeEnv({ userAgent: UA.wechatAndroid })),
  installEntryState(makeEnv()),
];
check(
  SIX_STATES.join(',') === 'newShell,oldShell,androidBrowser,ios,wechat,desktop',
  '六态各有一个向量，且顺序与 PRD §8.1 一致',
  SIX_STATES.join(','),
);

// 文案表：每一格都必须有值（空标题 = 界面上出现一个没有文字的入口）。
let missingCopy = 0;
for (const key of ['newShell', 'oldShell', 'androidBrowser', 'ios', 'wechat', 'desktop'] as const) {
  if (INSTALL_ENTRY_TITLE[key] === '') missingCopy += 1;
  if (INSTALL_ENTRY_VALUE[key] === '' && key !== 'newShell') missingCopy += 1;
}
check(missingCopy === 0, '六态的标题与右侧值都有文案（newShell 除外：它不渲染安装行）', `缺 ${missingCopy} 条`);
check(INSTALL_ENTRY_TITLE.androidBrowser === '安装应用程序', '安卓浏览器的标题是「安装应用程序」（PRD §9.1 逐字）');
check(INSTALL_ENTRY_TITLE.desktop === '安装应用程序（安卓）', '桌面端的标题是「安装应用程序（安卓）」');
check(INSTALL_ENTRY_TITLE.oldShell === '更新到新版本', '老壳的标题是「更新到新版本」');
check(INSTALL_ENTRY_VALUE.androidBrowser === '下载' && INSTALL_ENTRY_VALUE.oldShell === '去下载', '安卓=下载 / 老壳=去下载');
check(INSTALL_ENTRY_VALUE.ios === '查看' && INSTALL_ENTRY_VALUE.wechat === '查看', 'iOS / 微信 的右侧值是「查看」');
check(
  INSTALL_ENTRY_NOTE.ios === 'iPhone 暂不支持安卓安装包',
  'iOS 的副说明是「iPhone 暂不支持安卓安装包」',
  INSTALL_ENTRY_NOTE.ios,
);
check(
  INSTALL_ENTRY_NOTE.wechat.indexOf('在浏览器打开') > 0,
  '微信的副说明教「在浏览器打开」',
  INSTALL_ENTRY_NOTE.wechat,
);
check(
  INSTALL_ENTRY_NOTE.oldShell === '当前是旧版客户端，请用浏览器下载新版',
  '老壳的副说明是「当前是旧版客户端，请用浏览器下载新版」',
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

// ────────────────────── D. 客户端身份（normalizeClientInfo / readClientInfo） ──────────────────────

console.log('\n── D. 客户端身份：老壳必须被判成老壳 ──');
check(normalizeClientInfo(CLIENT_NEW) !== null, '合法对象 → 规范化成功');
check(
  JSON.stringify(normalizeClientInfo({ versionCode: '4600', versionName: ' 0.46.0 ', canSelfUpdate: true })) ===
    JSON.stringify({ versionCode: 4600, versionName: '0.46.0', canSelfUpdate: true }),
  'versionCode 是字符串、versionName 带空格 → 都规范化掉',
);
check(normalizeClientInfo(null) === null, 'null → null（老壳）');
check(normalizeClientInfo(undefined) === null, 'undefined → null');
check(normalizeClientInfo({}) === null, '空对象 → null');
check(normalizeClientInfo({ versionName: '0.46.0' }) === null, '缺 versionCode → null（没法比较版本）');
check(normalizeClientInfo({ versionCode: 4600 }) === null, '缺 versionName → null（界面上没法显示版本）');
check(normalizeClientInfo({ versionCode: -1, versionName: '0.46.0' }) === null, 'versionCode 非正 → null');
check(normalizeClientInfo('{') === null, '坏 JSON → null（不能抛）');
check(normalizeClientInfo(42) === null, '数字 → null');

check(readClientInfo(makeEnv({ userAgent: UA.shell0204, clientInfo: CLIENT_NEW })) !== null, '新壳 → 读到身份');
check(readClientInfo(makeEnv({ userAgent: UA.shell0204 })) === null, '老壳（没有桥）→ null');
check(readClientInfo(null) === null, '没有 window → null');
check(
  readClientInfo({
    DangerousNative: {
      getClientInfo: () => {
        throw new Error('native boom');
      },
    },
  }) === null,
  '桥抛异常 → null（异常不能漏到渲染里）',
);

// ────────────────────── E. 下载地址：同源判定与兜底（PRD Q1） ──────────────────────
//
// 🔴 这几种「地址形态」是老壳用户能不能升级的唯一开关。老壳的
//    shouldOverrideUrlLoading 只对异源放行到系统浏览器；同源链接留在 WebView 里，
//    而它没有 DownloadListener —— 表现为「点了没反应」。所以同源必须走可复制地址。

console.log('\n── E. resolveDownloadPlan：下载地址怎么用 ──');

const ORIGIN = 'https://app.example.com';
const SAME_ORIGIN_URL = 'https://app.example.com/dl/dangerous-0.46.0.apk';
const CROSS_ORIGIN_URL = 'https://dl.example.net/dangerous-0.46.0.apk';

/** 只取结论里我们真正关心的那一维，断言失败时打出来更直观。 */
function planKind(url: string, context: 'browser' | 'oldShell', pageProtocol: string = 'https:'): string {
  return resolveDownloadPlan(url, ORIGIN, context, pageProtocol).kind;
}

// 🔴 四条核心向量（判据 = 「谁在点」× 「同源与否」）。
//
// 这一格错放的代价是不对称的，所以四条必须一起看：
//   · 老壳 + 同源 → 必须 copy。老壳的 shouldOverrideUrlLoading 对
//     「同 scheme + host + port」返回 false（留在 WebView），而它没有
//     DownloadListener —— 同源 .apk 点下去是「什么都没发生」（Android 7–9 尤其明显）。
//   · 浏览器 + 同源 → 必须 direct。Chrome 遇到 application/vnd.android.package-archive
//     不渲染、直接落盘；这里给复制面板等于用一个能点的下载换一次手抄地址。
//   · 异源两条都是 direct：老壳会 ACTION_VIEW 交给系统浏览器，浏览器更不用说。
const CONTEXT_MATRIX: Array<[string, 'browser' | 'oldShell', string, string]> = [
  [SAME_ORIGIN_URL, 'oldShell', 'copy', '老壳 + 同源 → copy（会坏的那一类人才走复制面板）'],
  [CROSS_ORIGIN_URL, 'oldShell', 'direct', '老壳 + 异源 → direct（老壳会交给系统浏览器）'],
  [SAME_ORIGIN_URL, 'browser', 'direct', '真浏览器 + 同源 → direct（本来就能下，别让人手抄地址）'],
  [CROSS_ORIGIN_URL, 'browser', 'direct', '真浏览器 + 异源 → direct'],
];
let matrixBroken = 0;
const matrixActual: string[] = [];
for (const [url, context, expected, name] of CONTEXT_MATRIX) {
  const actual = planKind(url, context);
  matrixActual.push(`${context}/${url.indexOf('dl.example.net') >= 0 ? '异源' : '同源'}=${actual}`);
  if (actual !== expected) matrixBroken += 1;
  check(actual === expected, name, `期望 ${expected}，实际 ${actual}`);
}
check(
  matrixBroken === 0,
  '2×2 矩阵（老壳/浏览器 × 同源/异源）四条全部符合预期',
  matrixActual.join(' '),
);

check(
  planKind('https://app.example.com:8443/dl/app.apk', 'oldShell') === 'direct',
  '同 host 不同 port → 老壳也 direct（老壳判的是 scheme+host+port，port 不同即异源）',
);
check(planKind('http://app.example.com/dl/app.apk', 'oldShell') === 'direct', 'scheme 不同 → 老壳也 direct');
check(planKind('/dl/app.apk', 'oldShell') === 'copy', '相对地址 = 同源 → 老壳 copy');
check(planKind('/dl/app.apk', 'browser') === 'direct', '相对地址 = 同源 → 浏览器 direct');
check(
  planKind('//dl.example.net/app.apk', 'oldShell') === 'direct',
  '协议相对地址（//host/x）→ 按页面协议补全后判异源 → direct',
);
check(
  resolveDownloadPlan('//dl.example.net/app.apk', ORIGIN, 'oldShell', 'https:').url === 'https://dl.example.net/app.apk',
  '协议相对地址会被补全成绝对地址再跳',
);
check(planKind('', 'oldShell') === 'missing', '地址为空（清单里没给 url）→ missing（兜底面板 + 重试）');
check(planKind('   ', 'browser') === 'missing', '地址是空白 → missing（两种上下文都一样）');
check(
  resolveDownloadPlan(SAME_ORIGIN_URL, '', 'oldShell').kind === 'copy',
  '判不出页面 origin → copy（保守：给地址让人复制，绝不跳一个可能被吞掉的链接）',
);
check(
  resolveDownloadPlan(SAME_ORIGIN_URL, '', 'browser').kind === 'copy',
  '浏览器里判不出 origin 同样给 copy —— 连 origin 都解析不出来，跳过去必然是死链',
);
check(openDownloadUrl('https://dl.example.net/app.apk') === false, 'node 里没有 document → openDownloadUrl 返回 false（调用方退成兜底面板）');
check(openDownloadUrl('') === false, '空地址 → false');

// ────────────────────── F. latest.json：解析与「取不到就静默降级」 ──────────────────────

console.log('\n── F. latest.json 解析（取不到一律降级，绝不谎报） ──');

const RELEASE_RAW = {
  versionCode: 4600,
  versionName: '0.46.0',
  size: 12582912,
  sha256: 'abc123',
  url: 'https://dl.example.net/dangerous-0.46.0.apk',
  notes: '修了安卓更新',
  minSupportedVersionCode: 6,
};

const release = parseLatestRelease(RELEASE_RAW);
check(release !== null, '完整清单 → 解析成功');
check(release !== null && release.versionCode === 4600 && release.versionName === '0.46.0', '版本号解析正确');
check(release !== null && release.sizeBytes === 12582912, 'size → sizeBytes');
check(release !== null && release.url === 'https://dl.example.net/dangerous-0.46.0.apk', 'url 原样保留');
check(release !== null && release.minSupportedVersionCode === 6, '最低支持版本号解析出来');

const releaseFromString = parseLatestRelease(JSON.stringify(RELEASE_RAW));
check(releaseFromString !== null && releaseFromString.versionCode === 4600, 'JSON 字符串也认');

check(parseLatestRelease(null) === null, 'null（请求失败）→ null');
check(parseLatestRelease('') === null, '空串（404 拿到空 body）→ null');
check(parseLatestRelease('{') === null, '坏 JSON → null（不能抛）');
check(parseLatestRelease({}) === null, '空对象 → null');
check(parseLatestRelease({ versionName: '0.46.0' }) === null, '缺 versionCode → null（没法比较就别说有新版本）');
check(parseLatestRelease({ versionCode: 4600 }) === null, '缺 versionName → null');
check(parseLatestRelease({ versionCode: 4600, versionName: '0.46.0' }) !== null, '只有版本号也能解析（url 为空 → 稍后走兜底面板）');

const noUrl = parseLatestRelease({ versionCode: 4600, versionName: '0.46.0' });
check(noUrl !== null && noUrl.url === '', '清单没给 url 时 url 是空串');
check(
  noUrl !== null && resolveDownloadPlan(noUrl.url, ORIGIN, 'oldShell').kind === 'missing',
  '「清单在但没有 url」→ missing 兜底路径（不是死按钮）',
);

check(isClientUpdateAvailable(release, 4400) === true, '清单 4600 > 本机 4400 → 有新版本');
check(isClientUpdateAvailable(release, 4600) === false, '同版本 → 没有新版本（不弹窗）');
check(isClientUpdateAvailable(release, 4700) === false, '本机更高（服务端回滚）→ 不提示');
check(isClientUpdateAvailable(release, 0) === false, '拿不到本机版本号 → 不提示（不谎报）');
check(isClientUpdateAvailable(null, 4400) === false, '清单取不到 → 不提示');

check(formatApproxSize(12582912) === '约 12 MB', '12582912 字节 → 约 12 MB', formatApproxSize(12582912));
check(formatApproxSize(0) === '', '没给体积 → 空串（不编数字）');
check(formatApproxSize(819200) === '约 800 KB', '819200 字节 → 约 800 KB', formatApproxSize(819200));

// ────────────────────── G. 原生上报的状态 → 七态按钮文案 ──────────────────────

console.log('\n── G. 更新状态机与「七态」按钮文案（PRD §9.2 逐字） ──');

const stateDownloading = normalizeUpdateState({ phase: 'downloading', percent: 62, versionCode: 4600 });
check(stateDownloading.phase === 'downloading' && stateDownloading.percent === 62, '对象入参 → 规范化');
check(
  normalizeUpdateState(JSON.stringify({ phase: 'paused', percent: 30 })).phase === 'paused',
  'JSON 字符串入参 → 规范化',
);
check(normalizeUpdateState('downloading').phase === 'downloading', '只回一个状态名（裸字符串）也认');
check(normalizeUpdateState('what-is-this').phase === 'unknown', '表外的状态名 → unknown（不猜）');
check(normalizeUpdateState(null).phase === 'unknown', 'null → unknown');
check(normalizeUpdateState({ status: 'verify_failed' }).phase === 'verifyFailed', 'status 字段 + 别名也认');
check(normalizeUpdateState({ state: 'ready' }).phase === 'downloaded', 'state 字段 + ready 别名 → downloaded');
check(normalizeUpdateState({ phase: 'failed', error: '写入失败' }).message === '写入失败', '错误原文透出来');

const LABEL_VECTORS: Array<[string, string]> = [
  [updateButtonLabel('checking'), '检查中…'],
  [updateButtonLabel('upToDate'), '已是最新'],
  [updateButtonLabel('available'), '下载并安装'],
  [updateButtonLabel('downloading', 62), '下载中 62%'],
  [updateButtonLabel('paused'), '继续后台下载'],
  [updateButtonLabel('failed'), '下载失败，重试'],
  [updateButtonLabel('verifyFailed'), '安装包校验失败，重新下载'],
  [updateButtonLabel('downloaded'), '立即安装'],
  [updateButtonLabel('unknown'), '未获取到版本信息'],
];
for (const [actual, expected] of LABEL_VECTORS) {
  check(actual === expected, `按钮文案「${expected}」`, actual);
}
check(updateButtonLabel('idle') === '检查更新', '初始态按钮是「检查更新」');
check(updateButtonLabel('downloading', 150) === '下载中 100%', '百分比越界按 100 夹住');
check(updateButtonLabel('downloading', -5) === '下载中 0%', '百分比负数按 0 夹住');
check(clampPercent(62.4) === 62 && clampPercent(-1) === 0 && clampPercent(101) === 100, 'clampPercent 三档');
check(updateStateHint('downloading', 62).indexOf('62%') >= 0, '下载中的说明里带着同一个百分比（两处数字必须一致）');
check(updateStateHint('unknown') !== '', '「未获取到版本信息」也有解释，不是干瞪眼');

// 🔴 跨端协议向量：`android/app/src/main/java/com/dangerous/app/UpdateManager.kt` 的
//    `State.wire` 就是这几个字符串（idle / checking / found / downloading / verifying /
//    ready / installing / failed）。**这些是协议，不是实现细节**：任何一个在网页侧
//    落成 unknown，用户看到的就是「未获取到版本信息」—— 明明原生已经把状态报上来了。
//    第一次联调就抓到过 `found`（查到了新版本）被落成 unknown 这一格。
const WIRE_STATES: Array<[string, string]> = [
  ['idle', 'idle'],
  ['checking', 'checking'],
  ['found', 'available'],
  ['downloading', 'downloading'],
  ['verifying', 'verifying'],
  ['ready', 'downloaded'],
  ['installing', 'installing'],
  ['failed', 'failed'],
];
let wireBroken = 0;
const wireActual: string[] = [];
for (const [wire, expected] of WIRE_STATES) {
  const actual = normalizeUpdateState(JSON.stringify({ state: wire, progress: 42 })).phase;
  wireActual.push(`${wire}→${actual}`);
  if (actual !== expected) wireBroken += 1;
}
check(
  wireBroken === 0,
  `原生 State.wire 的 ${WIRE_STATES.length} 个状态全部落到对应 phase（没有一个掉进 unknown）`,
  wireActual.join(' '),
);
// 「继续后台下载」这一格：PRD §9.2 里有，但**原生侧现在没有 paused 状态**
// （UpdateManager.detach() 直接把下载取消掉，没有「暂停/续传」）。一个永远不亮的
// 按钮比少一格更糟，所以钉一条：八个 wire 值里没有任何一个落到 paused。
// 文案本身留着 —— 原生补上 paused wire 值时它立刻就能用，不必再改网页。
let pausedReachable = 0;
for (const [wire] of WIRE_STATES) {
  if (normalizeUpdateState(JSON.stringify({ state: wire, progress: 10 })).phase === 'paused') pausedReachable += 1;
}
check(
  pausedReachable === 0,
  '原生 8 个 wire 状态里没有一个落到 paused（「继续后台下载」不会凭空出现）',
);
check(updateButtonLabel('paused') === '继续后台下载', '文案留着：原生哪天补上 paused wire 值就能直接用');

check(
  updateButtonLabel('verifying') === '校验安装包…',
  '校验中也有一格自己的文案（落到「下载中 100%」是在说谎：下载已经结束了）',
  updateButtonLabel('verifying'),
);
check(
  normalizeUpdateState({ state: 'failed', error: '安装包校验失败（sha256 不符），已丢弃' }).phase === 'verifyFailed',
  'failed + 错误原文里提到校验 → 落到「安装包校验失败，重新下载」（P1-3）',
);
check(
  normalizeUpdateState({ state: 'failed', error: '网络中断' }).phase === 'failed',
  'failed + 普通错误 → 仍是「下载失败，重试」（不许把所有失败都说成校验失败）',
);
check(
  normalizeUpdateState(JSON.stringify({ state: 'idle', progress: 0, upToDate: true })).phase === 'upToDate',
  'idle + upToDate=true → 「已是最新」（协议里 idle 兼两义，不许让它变成「检查更新」）',
);
check(
  normalizeUpdateState(JSON.stringify({ state: 'idle', progress: 0, upToDate: false })).phase === 'idle',
  'idle + upToDate=false → 仍待检查（默认值不许被当成「已是最新」）',
);

// ────────────────────── H. 「稍后」之后什么时候再弹（PRD §6） ──────────────────────

console.log('\n── H. 「稍后」规则：本次会话 / 同一自然日 / 跨天 ──');

/** 造一个假 storage（与 update-banner 自测同一形状，抛错行为可配置）。 */
function makeStore(opts: { throwOnRead?: boolean; throwOnWrite?: boolean } = {}): any {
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

// 固定时刻：本地时间 2026-02-14 10:00。用 Date 构造而不是写死毫秒，
// 这样在任何 TZ 下这条断言都在验「本地自然日」这件事本身。
const NOW = new Date(2026, 1, 14, 10, 0, 0).getTime();
const SAME_DAY_LATER = new Date(2026, 1, 14, 23, 30, 0).getTime();
const NEXT_DAY = new Date(2026, 1, 15, 8, 0, 0).getTime();

check(dayKey(NOW) === '2026-02-14', 'dayKey 用本地自然日（2026-02-14）', dayKey(NOW));
check(dayKey(NEXT_DAY) === '2026-02-15', '跨天后是另一个 key');
check(dayKey(SAME_DAY_LATER) === dayKey(NOW), '同一自然日的 23:30 仍是同一个 key（不能按 UTC 算）');

const local = makeStore();
const session = makeStore();
const release46 = parseLatestRelease(RELEASE_RAW);

check(
  shouldPromptClientUpdate({ release: release46, localVersionCode: 6, now: NOW, local, session }) === true,
  '全新状态 + 有新版 → 弹',
);
check(
  shouldPromptClientUpdate({ release: null, localVersionCode: 6, now: NOW, local, session }) === false,
  '清单取不到 → 不弹（P1-6：绝不谎报）',
);
check(
  shouldPromptClientUpdate({ release: release46, localVersionCode: 0, now: NOW, local, session }) === false,
  '拿不到本机版本号 → 不弹',
);
check(
  shouldPromptClientUpdate({ release: release46, localVersionCode: 4600, now: NOW, local, session }) === false,
  '版本相同 → 不弹',
);

// 点「稍后」
markSessionSnoozed(session);
writeSnooze(local, 4600, NOW);
check(session.map[CLIENT_PROMPT_SESSION_KEY] === '1', '「稍后」写进 sessionStorage');
check(readSnooze(local) !== null && readSnooze(local)!.lastPromptDate === '2026-02-14', '「稍后」记下 versionCode + 自然日', JSON.stringify(readSnooze(local)));
check(isSessionSnoozed(session) === true, 'sessionStorage 里记着「本次会话别弹」');
check(
  shouldPromptClientUpdate({ release: release46, localVersionCode: 6, now: SAME_DAY_LATER, local, session }) === false,
  '同一会话 / 同一自然日内不再弹（23:30 也不弹）',
);

// 新的一天 + 新会话（sessionStorage 清空，localStorage 留着）
const nextSession = makeStore();
check(
  shouldPromptClientUpdate({ release: release46, localVersionCode: 6, now: NEXT_DAY, local, session: nextSession }) === true,
  '跨自然日后的首次启动可以再弹一次',
);

// 同一天但换了新会话：仍然不弹（跨天规则与会话规则是两条独立的抑制）
check(
  shouldPromptClientUpdate({ release: release46, localVersionCode: 6, now: SAME_DAY_LATER, local, session: nextSession }) === false,
  '同一天里换了新标签页也不弹（自然日规则单独生效）',
);

// 新版本发布：versionCode 变了 → 视为全新提示
const release47 = parseLatestRelease({ ...RELEASE_RAW, versionCode: 4700, versionName: '0.47.0' });
check(
  shouldPromptClientUpdate({ release: release47, localVersionCode: 6, now: SAME_DAY_LATER, local, session: nextSession }) === true,
  'versionCode 变了 → 当天也重新提示（新版本是全新的事）',
);

// storage 不可用（隐私模式）：照常弹，不能把功能静默关掉
const deniedLocal = makeStore({ throwOnRead: true });
const deniedSession = makeStore({ throwOnRead: true });
check(readSnooze(deniedLocal) === null, 'storage 读抛异常 → 当成没记过');
check(isSessionSnoozed(deniedSession) === false, 'storage 读抛异常 → 当成没抑制');
check(
  shouldPromptClientUpdate({ release: release46, localVersionCode: 6, now: NOW, local: deniedLocal, session: deniedSession }) === true,
  'storage 不可用时照常提示（宁可多提示一次，也别静默关掉）',
);
check(
  shouldPromptClientUpdate({ release: release46, localVersionCode: 6, now: NOW, local: null, session: null }) === true,
  '没有 storage（null）→ 照常提示',
);

let snoozeThrew = false;
try {
  writeSnooze(makeStore({ throwOnWrite: true }), 4600, NOW);
  markSessionSnoozed(makeStore({ throwOnWrite: true }));
} catch {
  snoozeThrew = true;
}
check(snoozeThrew === false, 'storage 写抛异常也不能漏出去（弹窗组件还有内存态兜底）');
check(CLIENT_PROMPT_SNOOZE_KEY.indexOf('dangerous.') === 0, `「稍后」的键带 dangerous. 前缀（${CLIENT_PROMPT_SNOOZE_KEY}）`);

// ────────────────────── I. 更新横幅判据（本版不动，防回归） ──────────────────────

console.log('\n── I. 更新横幅判据（update-banner.ts，本版不动） ──');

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
//    第三条（回滚）是那次修改存在的全部理由：旧的 `!==` 实现会让版本更高的客户端
//    在服务端回滚后看到一条点刷新也消不掉的横幅。第四条证明用的是数字段比较
//    而不是字符串比较（v0.9.0 < v0.10.0）。
check(isVersionNewer('v0.45.0', 'v0.45.0') === false, '版本相同 → 不提示');
check(isVersionNewer('v0.46.0', 'v0.45.0') === true, '服务端更高 → 提示');
check(isVersionNewer('v0.44.0', 'v0.45.0') === false, '服务端更低（回滚场景）→ 不提示');
check(isVersionNewer('v0.9.0', 'v0.10.0') === false, '按数字段比较而不是字符串比较');

dismissUpdateBanner(clean);
check(clean.map[UPDATE_BANNER_DISMISS_KEY] === '1', '关闭写入 sessionStorage（值为 1）');
check(isUpdateBannerDismissed(clean) === true, '关闭后 isUpdateBannerDismissed 为 true');
check(shouldShowUpdateBanner({ newer: true, serverVersion: 'v0.44.0' }, clean) === false, '关闭后同一会话不再显示');

const deniedBanner = makeStorage({ throwOnRead: true });
check(isUpdateBannerDismissed(deniedBanner) === false, 'storage 读抛异常 → 当成没关闭');
check(
  shouldShowUpdateBanner({ newer: true, serverVersion: 'v0.44.0' }, deniedBanner) === true,
  'storage 不可用时照常显示（隐私模式不该静默关掉功能）',
);

const quota = makeStorage({ throwOnWrite: true });
let bannerThrew = false;
try {
  dismissUpdateBanner(quota);
} catch {
  bannerThrew = true;
}
check(bannerThrew === false, 'storage 写抛异常也不能把异常漏出去（组件还有内存态兜底）');
check(shouldShowUpdateBanner({ newer: true, serverVersion: 'v0.44.0' }, null) === true, '没有 storage（null）→ 照常显示');

// ────────────────────── J. 横幅定位：不许盖住顶栏 ──────────────────────
//
// 这条是静态断言（读 CSS 原文），理由：横幅的定位一旦从「顶栏正下方」退回 `top: 0`，
// 行为上完全看不出来 —— 它照样显示、照样能点、测试照样绿，只是顶栏上的「搜索 / 加号」
// 两个按钮被浮层吃掉，用户点不到。这种回归没有任何运行时信号，只能钉在这里。

console.log('\n── J. 横幅定位（不许盖住顶栏的可点区域）──');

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

// v0.46.0：可复制地址面板的样式必须存在（否则同源地址的用户会看到一个没有边框的裸输入框，
// 或者更糟：什么都没渲染 —— 那条路是老壳用户**唯一**能升级的路径）。
check(cssBlock(CSS, '.me-install-panel-url').length > 0, 'styles.css 里有 .me-install-panel-url 规则（可复制地址面板）');
check(cssBlock(CSS, '.me-install-panel-steps').length > 0, 'styles.css 里有 .me-install-panel-steps 规则（三步说明）');

// ────────────────────── K. sw.js：透传 fetch handler（v0.44.0 引入，v0.46.0 保留） ──────────────────────
//
// v0.46.0 之后，「我」页入口不再依赖 `beforeinstallprompt`（入口改成下载 APK），
// 但 fetch handler 仍保留：Chrome 108 之前「从浏览器菜单安装」要求它存在，
// 而它是**纯透传**（不缓存、不改造响应），删掉的收益是零、代价是一次 SW 迁移。
// 这段判据钉的是「它在，且仍然只是透传」—— 一旦有人在里面加缓存，页面就会
// 出现「更新了但打开还是旧的」，而那种故障没有任何报错。

console.log('\n── K. sw.js：必须有透传 fetch handler，且一个 caches 都不许碰 ──');

const SW = readFileSync(join(dirname(fileURLToPath(import.meta.url)), '..', 'public', 'sw.js'), 'utf8');

/**
 * 去掉**块注释**（`/* … *\/`）与**行首 `//` 的整行注释**。
 *
 * ⚠ 它剥不干净：**行内尾注释原样保留**（`var a = 1; // caches` 剥后仍含 `caches`）。
 * 这是刻意的，不是漏做 —— 要正确剥行内尾注释必须先懂字符串字面量，而手写的
 * `//.*$` 会把 `var u = "https://x/y"` 截成 `var u = "https:`，也就是**把真代码藏起来**
 * → 判据变假绿。假红有出口（把注释挪到行首即可），假绿没有。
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
 * 后两种**假红**。返回 `end` 是为了让调用方还能看到「括号之后还链了什么」——
 * 链尾同样是契约的一部分。
 *
 * 只做括号配平 + 跳过字符串字面量（`'` `"` `` ` ``，含 `\` 转义）。`sw.js` 里没有正则
 * 字面量；注释由调用方先用 `swCodeOnly()` 剥掉（行内尾注释不影响配平）。
 *
 * 取不到时返回 `{ inner: '', end: -1 }` —— 调用方必须把 `end < 0` 当成**红**。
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

check(SW.indexOf("self.addEventListener('fetch'") >= 0, "sw.js 注册了 'fetch' 事件");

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
//    形态用**白名单**，不用黑名单：未知形态默认红，而不是默认绿。
//    链尾规则：`fetch(...)` 之后**只允许** `.catch(`（错误路径兜底）。
const FETCH_PASSTHROUGH_ARGS = ['req', 'event.request', 'newRequest(req)', 'newRequest(event.request)'];
const respondSpan = extractCallSpan(swCode, 'event.respondWith(');
const respondArg = respondSpan.inner;
const fetchSpan = extractCallSpan(respondArg, 'fetch(');
const fetchArgCanonical = fetchSpan.inner.replace(/\s+/g, '');
const fetchArgWhitelisted = FETCH_PASSTHROUGH_ARGS.indexOf(fetchArgCanonical) >= 0;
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

// ────────────────────── L. 旧语义不许回潮（v0.46.0 的删除必须有判据钉住） ──────────────────────
//
// PWA 安装那套（beforeinstallprompt 捕获 / promptInstall / menuOnly）是被**明确删除**的。
// 它一旦被「顺手」加回来，「我」页就会出现两个含义不同的安装入口 —— 那种回归
// 在真机上表现为「用户点了『安装应用程序』结果弹出一个装网页快捷方式的框」，
// 而所有运行时判据都是绿的。所以按源码原文钉住。

console.log('\n── L. 旧 PWA 安装语义不许回潮 ──');

const SRC = join(dirname(fileURLToPath(import.meta.url)), '..', 'src');
const installSrc = readFileSync(join(SRC, 'install.ts'), 'utf8');
const meTabRaw = readFileSync(join(SRC, 'pages', 'tabs', 'MeTab.tsx'), 'utf8');
const mainSrc = readFileSync(join(SRC, 'main.tsx'), 'utf8');

/**
 * 只留**代码**：去掉块注释与整行 `//` 注释（与 K 段同一套口径）。
 *
 * 为什么「硬编码文案」这条必须剥注释再判：MeTab 的文件头注释里就写着
 * 「v0.46.0：安装应用程序」讲这次改动，按原文 Contains 会在一份完全正确的代码上变红。
 * 而这条判据的意图是「JSX 里不许再写一份标题」—— 判据必须对准意图。
 */
function codeOnly(source: string): string {
  const noBlock = source.replace(/\/\*[\s\S]*?\*\//g, '');
  return noBlock
    .split('\n')
    .filter((line) => line.trim().indexOf('//') !== 0)
    .join('\n');
}

const meTabSrc = codeOnly(meTabRaw);

check(installSrc.indexOf('export async function promptInstall') < 0, 'install.ts 不再导出 promptInstall()');
check(installSrc.indexOf('export function canPromptInstall') < 0, 'install.ts 不再导出 canPromptInstall()');
check(installSrc.indexOf('export function subscribeInstallPrompt') < 0, 'install.ts 不再导出 subscribeInstallPrompt()');
check(installSrc.indexOf("'menuOnly'") < 0, "install.ts 里不再有 menuOnly 状态");
check(mainSrc.indexOf('subscribeInstallPrompt') < 0, 'main.tsx 不再挂 beforeinstallprompt 监听');
check(meTabSrc.indexOf('promptInstall') < 0, 'MeTab 不再调用 promptInstall');
check(meTabSrc.indexOf('INSTALL_ENTRY_TITLE') >= 0, 'MeTab 的入口标题来自 install.ts 的文案表（不许就地硬编码）');
check(meTabSrc.indexOf('ApkDownloadPanel') >= 0, 'MeTab 挂上了可复制地址兜底面板');
check(meTabSrc.indexOf('安装应用程序') < 0, 'MeTab 的代码里没有硬编码的入口标题（唯一真源在 install.ts）');

console.log(`\n${assertions} 项断言，${failed} 项失败`);
console.log(
  failed === 0
    ? '结论：全部通过'
    : '结论：有失败 —— 安装入口 / 客户端更新 / 更新横幅在真机上会出现「点了没反应」「永远不出现」「一天弹三次」或「盖住顶栏按钮」',
);
if (failed > 0) {
  process.exitCode = 1;
}
