// `web/index.html` 内联「版本哨兵」的自测（v0.44.0，不引依赖、不进 vite build）。
//
// 这段脚本的作用只有一个：让**还在跑旧 bundle 的用户**知道有新版本。旧 bundle 里
// 没有「检查更新」页（`APP_VERSION` 是编译进 bundle 的常量），所以这是唯一通道。
//
// 也正因为它只在「代码是旧的时候」才起作用，坏掉的方式极其安静：
//   · 用了 ES6 语法 → iOS 11 / 微信 X5 上整段不执行（硬错误，不是降级），
//     表现为「这个功能从来没生效过」，没有任何报错；
//   · 逻辑写错（把一致的判成不一致）→ 每次打开都横一条假横幅，用户学会无视它；
//   · 判据写反（不一致时不显示）→ 功能等于不存在。
// 本机 Chrome 上这三种都复现不出来，所以用语法扫描 + 手写 DOM/XHR 桩真跑一遍。
//
// 六组断言：
//   A. ES5 语法扫描（11 类，与 Go 侧 inlineES6Bans 逐条对应）
//   B. 禁用 API 扫描（6 个，与 browser_compat_test.go 的 browserCompatBanned 同一张清单）+ fetch
//   C. 能被当作 classic script 解析（new Function 只解析不执行）
//   D. 行为：版本一致 / 不一致 / XHR 失败 / 非 2xx / 坏 JSON / 无 version 字段
//   E. 共存：救援层已显示 → 不显示横幅；新版 bundle 已接管 → 不显示横幅
//   F. 延后执行：不在首屏关键路径上（load 之后 + setTimeout），且没有 meta 时不打接口
//
// 跑法：node --experimental-strip-types web/scripts/version-sentinel.selftest.ts
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const HERE = dirname(fileURLToPath(import.meta.url));
const INDEX = join(HERE, '..', 'index.html');
const html = readFileSync(INDEX, 'utf8');

const BANNER_ID = 'dangerous-version-banner';
const META_NEEDLE = 'name="dangerous-version"';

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

/** 取两个标记之间的原文；标记缺失直接判失败（不能静默跳过）。 */
function slice(open: string, close: string, label: string): string {
  const a = html.indexOf(open);
  const b = html.indexOf(close);
  if (a < 0 || b < 0 || b <= a) {
    check(false, `找不到 ${label} 标记（${open} … ${close}）`);
    return '';
  }
  return html.substring(a + open.length, b);
}

const SENTINEL = slice('/* @dangerous:version:begin */', '/* @dangerous:version:end */', '版本哨兵');

/**
 * 把 `//` 行注释与 `/* *\/` 块注释的字符换成空格（换行保留），字符串字面量原样不动。
 * 与 server/internal/httpapi/browser_compat_test.go 的 stripJSComments 同一策略：
 * 注释里出现 `const` / `await` 这种英文词是正常的，不该因此判红。
 */
function stripComments(js: string): string {
  const out: string[] = [];
  let quote = '';
  let i = 0;
  while (i < js.length) {
    const c = js[i];
    if (quote !== '') {
      out.push(c);
      if (c === '\\' && i + 1 < js.length) {
        out.push(js[i + 1]);
        i += 2;
        continue;
      }
      if (c === quote) quote = '';
      i += 1;
      continue;
    }
    if (c === "'" || c === '"') {
      quote = c;
      out.push(c);
      i += 1;
      continue;
    }
    if (c === '/' && js[i + 1] === '/') {
      while (i < js.length && js[i] !== '\n') {
        out.push(' ');
        i += 1;
      }
      continue;
    }
    if (c === '/' && js[i + 1] === '*') {
      out.push(' ', ' ');
      i += 2;
      while (i < js.length) {
        if (js[i] === '*' && js[i + 1] === '/') {
          out.push(' ', ' ');
          i += 2;
          break;
        }
        out.push(js[i] === '\n' ? '\n' : ' ');
        i += 1;
      }
      continue;
    }
    out.push(c);
    i += 1;
  }
  return out.join('');
}

// ────────────────────── A. ES5 语法扫描 ──────────────────────

// 与 browser_compat_test.go 的 inlineES6Bans 逐条对应（多一条默认参数由正则单独判）。
const BANNED_SYNTAX: Array<[RegExp, string]> = [
  [/=>/, '箭头函数需 iOS 10+ / Chrome 45+，且是**语法**错误（整段不执行）'],
  [/`/, '模板字符串是 ES6 语法'],
  [/\bconst\s/, 'const 是 ES6 块级声明'],
  [/\blet\s/, 'let 是 ES6 块级声明'],
  [/\bclass\s/, 'class 是 ES6 语法'],
  [/\.\.\.[A-Za-z_$(\[]/, '展开运算符是 ES6 语法'],
  [/\bfor\s*\([^;)]*\bof\b/, 'for-of 需要 Symbol.iterator，Android 5 原生 WebView 没有'],
  [/\basync\s/, 'async 函数需 iOS 10.3+ / Chrome 55+'],
  [/\bawait\s/, 'await 需 async 上下文'],
  [/\bPromise[.(]/, 'Promise 需 Chrome 32 / Safari 8；本段应保持纯回调'],
  [/\bnew\s+(Map|Set|WeakMap|WeakSet)\s*\(/, 'Map/Set 需 Chrome 38 / Safari 8'],
];

function checkSyntax(): void {
  console.log('── A. 内联哨兵的 ES5 语法扫描（扫去掉注释后的代码）──');
  check(SENTINEL.length > 1200, `哨兵块非空且长度合理（${SENTINEL.length} 字符）`);
  // 防空转：标记写错时 slice 会返回空串，下面的循环会一条不报反而变绿。
  check(SENTINEL.indexOf('dangerous-version') >= 0, '哨兵块里确实提到了 dangerous-version');

  const code = stripComments(SENTINEL);
  for (const [re, why] of BANNED_SYNTAX) {
    const m = re.exec(code);
    if (!m) {
      check(true, `无 ${String(re)}`);
      continue;
    }
    const lineNo = code.substring(0, m.index).split('\n').length;
    const line = code.split('\n')[lineNo - 1] ?? '';
    check(false, `出现禁用语法 ${String(re)}（第 ${lineNo} 行）`, `${line.trim()}\n原因：${why}`);
  }

  // 默认参数（function f(a = 1)）单独判：写成裸 `=` 会把每个赋值都算进去。
  const funcRe = /\bfunction\s*[A-Za-z_$0-9]*\s*\(([^)]*)\)/g;
  const defaultRe = /[A-Za-z_$][0-9A-Za-z_$]*\s*=/;
  let fm = funcRe.exec(code);
  let defaultHits = 0;
  while (fm !== null) {
    if (defaultRe.test(fm[1])) {
      defaultHits += 1;
      check(false, `出现默认参数：${fm[1].trim()}`, '默认参数需 iOS 10 / Chrome 49，且是语法错误');
    }
    fm = funcRe.exec(code);
  }
  if (defaultHits === 0) check(true, '无默认参数');

  // for (var i = 0; ...) 是 ES5；确认脚本用的是它而不是别的循环写法。
  check(/\bfor\s*\(\s*var\s/.test(code), '循环用的是 for (var i = 0; …) 这种 ES5 写法');
}

// ────────────────────── B. 禁用 API ──────────────────────

// 与 browser_compat_test.go 的 browserCompatBanned 完全一致（含左括号的调用形式）。
// 扫**原文**（不剥注释）—— 与 Go 侧口径一致，所以注释里也不能写这些字面量。
const BANNED_APIS: Array<[string, string]> = [
  ['crypto.randomUUID(', '需 iOS 15.4 / Chromium 92'],
  ['.at(-1)', 'Array.prototype.at 需 iOS 15.4 / Chrome 92'],
  ['structuredClone(', '需 Safari 15.4 / Chrome 98'],
  ['Object.hasOwn(', '需 Safari 15.4 / Chrome 93'],
  ['.replaceAll(', '需 Safari 13.1'],
  ['AbortSignal.timeout(', '需 Safari 16 / Chrome 103'],
];

function checkApis(): void {
  console.log('\n── B. 禁用 API 扫描（扫原文，含注释）──');
  for (const [needle, why] of BANNED_APIS) {
    const at = SENTINEL.indexOf(needle);
    check(at < 0, `无 ${needle}`, at >= 0 ? `原因：${why}` : undefined);
  }
  // 微信 X5 里 fetch 的 polyfill 行为不一致，内联脚本一律走 XHR。
  check(!/\bfetch\s*\(/.test(SENTINEL), '不用 fetch（用 XMLHttpRequest）');
  check(SENTINEL.indexOf('XMLHttpRequest') >= 0, '确实用 XMLHttpRequest 发请求');
  check(!/URLSearchParams/.test(SENTINEL), '不用 URLSearchParams（需 Chrome 49 / Safari 10.1）');
  check(!/Object\.assign\s*\(/.test(SENTINEL), '不用 Object.assign（保守起见）');
  check(!/Array\.from\s*\(/.test(SENTINEL), '不用 Array.from（保守起见）');
  check(!/\.includes\s*\(/.test(SENTINEL), '不用 String.includes（需 Chrome 41 / Safari 9）');
}

// ────────────────────── C. 可解析 ──────────────────────

function checkParses(): void {
  console.log('\n── C. 能被当作 classic script 解析 ──');
  try {
    // 只解析不执行：能构造出来就说明语法是通的。
    // eslint-disable-next-line no-new-func
    new Function(SENTINEL);
    check(true, '哨兵块能被解析为普通脚本（无语法错误）');
  } catch (e) {
    check(false, '哨兵块语法解析失败', String(e));
  }
  // 救援脚本的标记必须还在（Go 侧 TestBrowserCompatInlineScript 以它为锚）。
  check(html.indexOf('@dangerous:rescue:begin') >= 0, '救援脚本标记 @dangerous:rescue:begin 仍在');
  check(html.indexOf('<script type="module" src="/src/main.tsx"></script>') >= 0, '入口 bundle 仍在');
}

// ────────────────────── D/E/F. 行为 ──────────────────────

class StubEl {
  tag: string;
  id = '';
  type = '';
  value = '';
  onclick: (() => void) | null = null;
  attrs: Record<string, string> = {};
  childNodes: StubEl[] = [];

  constructor(tag: string) {
    this.tag = tag;
  }

  get firstChild(): StubEl | null {
    return this.childNodes.length > 0 ? this.childNodes[0] : null;
  }

  appendChild(child: StubEl): StubEl {
    this.childNodes.push(child);
    return child;
  }

  setAttribute(key: string, value: string): void {
    this.attrs[key] = value;
  }

  getAttribute(key: string): string | null {
    return key in this.attrs ? this.attrs[key] : null;
  }

  removeAttribute(key: string): void {
    delete this.attrs[key];
  }
}

function textOf(el: StubEl): string {
  if (el.tag === '#text') return el.value;
  let out = '';
  for (const c of el.childNodes) {
    out += textOf(c);
  }
  return out;
}

interface HarnessOptions {
  /** meta 的 content；null = 干脆没有这条 meta（开发态）。 */
  metaVersion?: string | null;
  /** 接口返回的 version；null = 响应体里没有 version 字段。 */
  serverVersion?: string | null;
  /** true = 把 version 塞成数字（畸形响应 / 将来改型）→ 必须静默退出。 */
  versionNotString?: boolean;
  /** 响应体里 build_version 的值（v0.44.0 新增字段，哨兵不读它）。 */
  buildVersion?: string;
  xhr?: 'ok' | 'error' | 'status500' | 'badjson';
  /** 救援层已经显示（data-open="1"）。 */
  rescueOpen?: boolean;
  /** 新版 bundle 已接管横幅（window.__dangerousVersionBanner）。 */
  appOwnsBanner?: boolean;
  /** document.readyState；默认 'loading'（走 load 事件那条路）。 */
  readyState?: string;
}

interface Harness {
  banner: () => StubEl | null;
  bannerText: () => string;
  clickBanner: () => void;
  reloads: () => number;
  xhrUrls: () => string[];
  pendingTimers: () => number;
  triggerLoad: () => void;
  runTimers: () => void;
}

function makeHarness(opts: HarnessOptions = {}): Harness {
  const metas: StubEl[] = [];
  // 先塞一条无关的 meta：脚本必须按 name 找，而不是「取第一条 meta」。
  const charset = new StubEl('meta');
  charset.attrs['charset'] = 'utf-8';
  metas.push(charset);
  if (opts.metaVersion !== null && opts.metaVersion !== undefined) {
    const meta = new StubEl('meta');
    meta.attrs['name'] = 'dangerous-version';
    meta.attrs['content'] = opts.metaVersion;
    metas.push(meta);
  }

  const els: Record<string, StubEl> = {};
  if (opts.rescueOpen) {
    const panel = new StubEl('div');
    panel.id = 'dangerous-rescue';
    panel.attrs['data-open'] = '1';
    els['dangerous-rescue'] = panel;
  }

  const body = new StubEl('body');
  const xhrUrls: string[] = [];
  let reloadCount = 0;

  const mode = opts.xhr ?? 'ok';
  class FakeXHR {
    status = 0;
    responseText = '';
    timeout = 0;
    onload: (() => void) | null = null;
    onerror: (() => void) | null = null;
    ontimeout: (() => void) | null = null;
    onabort: (() => void) | null = null;
    url = '';

    open(_method: string, url: string): void {
      this.url = url;
    }

    send(): void {
      xhrUrls.push(this.url);
      if (mode === 'error') {
        if (this.onerror) this.onerror();
        return;
      }
      if (mode === 'status500') {
        this.status = 500;
        if (this.onload) this.onload();
        return;
      }
      this.status = 200;
      if (mode === 'badjson') {
        this.responseText = '<html>502 Bad Gateway</html>';
        if (this.onload) this.onload();
        return;
      }
      // 桩响应刻意与真服务端**同形状**（v0.44.0 起 /api/v1/version 多了
      // build_version 字段）：哨兵只读 version，多出来的字段必须被忽略。
      // 如果哪天有人把哨兵写成「字段全对得上才提示」，这里会立刻红。
      const v = opts.serverVersion;
      const body = {
        build_time: '2026-11-13T00:00:00Z',
        build_version: opts.buildVersion ?? 'v0.44.0',
        min_client: null,
        fed_version: '1',
      };
      if (opts.versionNotString === true) {
        // 畸形 / 未来改型：version 不是字符串 → 必须走 typeof 守卫静默退出。
        this.responseText = JSON.stringify({ ...body, version: 44 });
      } else if (v === null || v === undefined) {
        this.responseText = JSON.stringify(body);
      } else {
        this.responseText = JSON.stringify({ ...body, version: v });
      }
      if (this.onload) this.onload();
    }
  }

  const timers: Array<() => void> = [];
  const loadHandlers: Array<() => void> = [];

  const doc = {
    readyState: opts.readyState ?? 'loading',
    body,
    getElementById: (id: string): StubEl | null => (id in els ? els[id] : null),
    getElementsByTagName: (tag: string): StubEl[] => (tag === 'meta' ? metas : []),
    createElement: (tag: string): StubEl => new StubEl(tag),
    createTextNode: (text: string): StubEl => {
      const el = new StubEl('#text');
      el.value = text;
      return el;
    },
  };

  const win = {
    addEventListener: (type: string, fn: () => void): void => {
      if (type === 'load') loadHandlers.push(fn);
    },
    __dangerousVersionBanner: opts.appOwnsBanner === true,
  };

  const loc = {
    href: 'https://current.example/',
    reload: (): void => {
      reloadCount += 1;
    },
  };

  // 包进一个函数，用桩替换它依赖的宿主；它自己是 IIFE，会立即绑定 load。
  const factory = new Function('document', 'window', 'XMLHttpRequest', 'location', 'setTimeout', SENTINEL) as (
    ...args: unknown[]
  ) => void;
  factory(doc, win, FakeXHR, loc, (fn: () => void) => {
    timers.push(fn);
    return timers.length;
  });

  function banner(): StubEl | null {
    for (const c of body.childNodes) {
      if (c.id === BANNER_ID) return c;
    }
    return null;
  }

  return {
    banner,
    bannerText: () => {
      const b = banner();
      return b === null ? '' : textOf(b);
    },
    clickBanner: () => {
      const b = banner();
      const btn = b && b.childNodes[0];
      if (btn && btn.onclick) btn.onclick();
    },
    reloads: () => reloadCount,
    xhrUrls: () => xhrUrls,
    pendingTimers: () => timers.length,
    triggerLoad: () => {
      for (const fn of loadHandlers) fn();
    },
    runTimers: () => {
      const pending = timers.splice(0, timers.length);
      for (const fn of pending) fn();
    },
  };
}

function checkBehavior(): void {
  console.log('\n── D. 行为：版本一致 / 不一致 ──');

  // D1 一致 → 不显示横幅（但确实打了接口，说明它真的在检查）。
  const same = makeHarness({ metaVersion: 'v0.44.0', serverVersion: 'v0.44.0' });
  same.triggerLoad();
  same.runTimers();
  check(same.xhrUrls().length === 1, '版本一致时也真的打了 /api/v1/version', JSON.stringify(same.xhrUrls()));
  check(same.banner() === null, '版本一致 → 不显示横幅');

  // D2 不一致 → 显示横幅，文案与点击行为都对。
  const diff = makeHarness({ metaVersion: 'v0.43.0', serverVersion: 'v0.44.0' });
  diff.triggerLoad();
  diff.runTimers();
  check(diff.banner() !== null, '版本不一致 → 出现横幅');
  check(diff.bannerText() === '有新版本，点此刷新', '横幅文案是「有新版本，点此刷新」', diff.bannerText());
  check(
    diff.banner() !== null && diff.banner()!.getAttribute('role') === 'status',
    '横幅带 role="status"（读屏软件能读到）',
  );
  check(diff.reloads() === 0, '显示横幅本身不触发任何 reload（绝不自动刷新）');
  diff.clickBanner();
  check(diff.reloads() === 1, '点击横幅 → location.reload() 一次');

  // D3 缓存穿透参数：带 ?t= 时间戳。
  check(
    diff.xhrUrls()[0].indexOf('/api/v1/version?t=') === 0,
    '请求带 ?t= 时间戳（防中间层缓存）',
    diff.xhrUrls()[0],
  );

  // D4 服务端版本为空串 / 只有空白 → 不谎报。
  const empty = makeHarness({ metaVersion: 'v0.43.0', serverVersion: '   ' });
  empty.triggerLoad();
  empty.runTimers();
  check(empty.banner() === null, '服务端版本是空白 → 不显示横幅（不谎报有新版本）');

  // D5 跨端契约：/api/v1/version 在 v0.44.0 追加了 build_version（部署自检用），
  //    哨兵**只认 version**。这里用与真服务端同形状的响应体锁住这条依赖：
  //      · 多一个字段不能影响判定（否则服务端每加一个字段，前端就得跟着改）；
  //      · version 不是字符串时必须静默退出（typeof 守卫），不能拿它去做字符串比较。
  const extraField = makeHarness({ metaVersion: 'v0.43.0', serverVersion: 'v0.44.0', buildVersion: '' });
  extraField.triggerLoad();
  extraField.runTimers();
  check(
    extraField.banner() !== null,
    '响应体多出 build_version 字段（未注入时为空串）→ 照常按 version 判定，不受影响',
  );
  const mismatchedBuild = makeHarness({
    metaVersion: 'v0.43.0',
    serverVersion: 'v0.44.0',
    buildVersion: 'v0.41.0',
  });
  mismatchedBuild.triggerLoad();
  mismatchedBuild.runTimers();
  check(
    mismatchedBuild.banner() !== null,
    'build_version 与 version 不一致时哨兵仍只看 version（部署错配由服务端自检负责，前端不替它判断）',
  );
  const notString = makeHarness({ metaVersion: 'v0.43.0', versionNotString: true });
  notString.triggerLoad();
  notString.runTimers();
  check(notString.banner() === null, 'version 不是字符串（畸形响应 / 将来改型）→ 静默不显示');

  console.log('\n── D′. 失败路径必须静默 ──');

  const offline = makeHarness({ metaVersion: 'v0.43.0', xhr: 'error' });
  offline.triggerLoad();
  offline.runTimers();
  check(offline.banner() === null, 'XHR 失败（断网 / 后端挂了）→ 静默不显示');
  check(offline.reloads() === 0, 'XHR 失败不会引发任何导航');

  const s500 = makeHarness({ metaVersion: 'v0.43.0', serverVersion: 'v0.44.0', xhr: 'status500' });
  s500.triggerLoad();
  s500.runTimers();
  check(s500.banner() === null, 'HTTP 500 → 静默不显示');

  const badJson = makeHarness({ metaVersion: 'v0.43.0', xhr: 'badjson' });
  badJson.triggerLoad();
  badJson.runTimers();
  check(badJson.banner() === null, '响应不是 JSON（典型：nginx 的 502 页面）→ 静默不显示');

  const noField = makeHarness({ metaVersion: 'v0.43.0', serverVersion: null });
  noField.triggerLoad();
  noField.runTimers();
  check(noField.banner() === null, '响应里没有 version 字段 → 静默不显示');

  console.log('\n── E. 共存：救援层优先 / 新版 bundle 优先 ──');

  const rescue = makeHarness({ metaVersion: 'v0.43.0', serverVersion: 'v0.44.0', rescueOpen: true });
  rescue.triggerLoad();
  rescue.runTimers();
  check(rescue.banner() === null, '救援层已显示 → 不显示版本横幅（连不上就别谈更新）');
  check(rescue.xhrUrls().length === 0, '救援层已显示时连版本接口都不打（不浪费一次往返）');

  const owned = makeHarness({ metaVersion: 'v0.43.0', serverVersion: 'v0.44.0', appOwnsBanner: true });
  owned.triggerLoad();
  owned.runTimers();
  check(owned.banner() === null, '新版 bundle 已接管横幅（window.__dangerousVersionBanner）→ 哨兵沉默');
  check(owned.xhrUrls().length === 0, '新版 bundle 在场时也不打接口');

  console.log('\n── F. 不进首屏关键路径 ──');

  const deferred = makeHarness({ metaVersion: 'v0.43.0', serverVersion: 'v0.44.0' });
  check(deferred.pendingTimers() === 0 && deferred.xhrUrls().length === 0, '构造时什么都不做（等 load）');
  deferred.triggerLoad();
  check(deferred.xhrUrls().length === 0, 'load 那一刻还不打接口（setTimeout 延后）');
  check(deferred.pendingTimers() === 1, 'load 之后排了一个 setTimeout');
  deferred.runTimers();
  check(deferred.xhrUrls().length === 1, '定时器到点才发请求');

  const alreadyLoaded = makeHarness({ metaVersion: 'v0.43.0', serverVersion: 'v0.44.0', readyState: 'complete' });
  check(alreadyLoaded.pendingTimers() === 1, 'readyState 已经是 complete 时直接排定时器（不再等 load 事件）');
  alreadyLoaded.runTimers();
  check(alreadyLoaded.banner() !== null, '这条路径同样能显示横幅');

  const dev = makeHarness({ metaVersion: null, serverVersion: 'v0.44.0' });
  dev.triggerLoad();
  dev.runTimers();
  check(dev.xhrUrls().length === 0, '没有 meta（vite dev）→ 一个请求都不发');
  check(dev.banner() === null, '没有 meta → 不显示横幅');
}

checkSyntax();
checkApis();
checkParses();
checkBehavior();

// 顺带确认构建期注入的那条 meta 真的会落在 index.html 里 —— 具体值由
// scripts/version-meta.selftest.ts 对 **dist 产物** 断言（那条才是真的门禁）。
console.log('\n── G. 与构建期的衔接 ──');
// 源码里不能自带这条 meta（否则 dev 与 build 两套行为会分叉，且版本号会写死在源码里）。
// 判据带 content=：文件头的说明性注释里会出现这条标签的形状，但那不是注入。
check(html.indexOf('<meta name="dangerous-version" content') < 0, '源码 index.html 里没有写死 dangerous-version（由 vite 注入）');
const viteSrc = readFileSync(join(HERE, '..', 'vite.config.ts'), 'utf8');
check(viteSrc.indexOf(META_NEEDLE) >= 0, 'vite.config.ts 会注入这条 meta');
check(viteSrc.indexOf("readFileSync(new URL('../VERSION'") >= 0, '注入的版本号读自仓库根 VERSION（不硬编码）');

console.log(`\n${assertions} 项断言，${failed} 项失败`);
console.log(
  failed === 0
    ? '结论：全部通过'
    : '结论：有失败 —— 版本哨兵在真机上要么不执行、要么谎报有新版本',
);
if (failed > 0) {
  process.exitCode = 1;
}
