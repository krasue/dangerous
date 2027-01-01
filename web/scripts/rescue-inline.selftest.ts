// `web/index.html` 内联救援脚本的自测（不引依赖、不进 vite build）。
//
// 这段内联脚本有两类「只在用户手机上才会炸」的风险，本机 Chrome 永远复现不出来：
//   1. 用了 ES6+ 语法 → iOS 11 的 Safari / 微信 X5 直接**语法报错、整段不执行**
//      （不是降级，是硬错误）。而这段脚本存在的唯一场景就是「后端已经挂了」，
//      它再挂一次就彻底没有自救路径了。
//   2. 与 src/nodes.ts 的手填地址校验规则分叉 → 同一次输入在救援页与登录页
//      得到不同结论（一个能跳、一个拒），用户以为「这个地址时好时坏」。
//
// 四项断言：
//   A. 语法扫描：救援块里不许出现箭头函数 / 块级声明 / 模板字符串 / 类语法 /
//      for-of / async-await / 新增内置方法（Promise、Object.assign、Array.from…）。
//   B. 能被当作 classic script 解析（new Function 只解析不执行）。
//   C. 单一真源守卫：src/seed-nodes.ts 与 index.html 都从 seed-nodes.json 派生（产物注入由 seed-inject.selftest.ts 断言）。
//   D. 手填地址校验：同一张向量表分别喂给 index.html 里的实现与
//      src/nodes.ts 的 normalizeServerOrigin，要求逐个答案相同。
//   另外还核对：脚本引用的每个 DOM id 在 HTML 里都存在（少一个就是点了没反应）。
//
// 跑法（Node ≥ 22）：
//   node --experimental-strip-types web/scripts/rescue-inline.selftest.ts
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
import { normalizeServerOrigin } from '../src/node-origin.ts';
import { readSeedNodes } from './seed-source.ts';

const HERE = dirname(fileURLToPath(import.meta.url));
const WEB = join(HERE, '..');
const INDEX = join(WEB, 'index.html');
const SEED_JSON = join(WEB, 'seed-nodes.json');
const SEED_TS = join(WEB, 'src', 'seed-nodes.ts');

// 唯一真源读取函数与 vite.config.ts 共用；默认空数组，当前部署域名由 location.origin 提供。
const SEED_NODES: string[] = readSeedNodes(WEB);

const html = readFileSync(INDEX, 'utf8');

let failed = 0;

function check(ok: boolean, name: string, detail?: string): void {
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
function slice(open: string, close: string, label: string): string | null {
  const a = html.indexOf(open);
  const b = html.indexOf(close);
  if (a < 0 || b < 0 || b <= a) {
    check(false, `找不到 ${label} 标记（${open} … ${close}）`);
    return null;
  }
  return html.substring(a + open.length, b);
}

// ────────────────────────── A. ES5 语法扫描 ──────────────────────────

const RESCUE = slice('/* @dangerous:rescue:begin */', '/* @dangerous:rescue:end */', '救援脚本');

const BANNED: Array<[RegExp, string]> = [
  [/=>/, '箭头函数需 iOS 10+ / Chrome 45+，且是**语法**错误（整段不执行）'],
  [/\bconst\b/, 'const 是 ES6 块级声明'],
  [/\blet\b/, 'let 是 ES6 块级声明'],
  [/`/, '模板字符串是 ES6 语法'],
  [/\bclass\b/, 'class 是 ES6 语法（注意 className 不算）'],
  [/\basync\b/, 'async 函数需 iOS 10.3+ / Chrome 55+'],
  [/\bawait\b/, 'await 需 async 上下文'],
  [/\bfor\s*\([^)]*\bof\b/, 'for-of 需要 Symbol.iterator，Android 5 原生 WebView 没有'],
  [/\bfetch\s*\(/, 'fetch 在本项目下限（Android 5 WebView 37）不存在，用 XMLHttpRequest'],
  [/URLSearchParams/, 'URLSearchParams 需 Chrome 49 / Safari 10.1'],
  [/Object\.assign\s*\(/, 'Object.assign 需 Chrome 45 / Safari 9（保守起见不用）'],
  [/Array\.from\s*\(/, 'Array.from 需 Chrome 45 / Safari 9（保守起见不用）'],
  [/\bPromise\b/, 'Promise 需 Chrome 32 / Safari 8；救援脚本应保持纯回调'],
  [/new Map\s*\(/, 'Map 需 Chrome 38 / Safari 8'],
  [/new Set\s*\(/, 'Set 需 Chrome 38 / Safari 8'],
  [/\.includes\s*\(/, 'String.includes 需 Chrome 41 / Safari 9'],
  [/\.startsWith\s*\(/, 'String.startsWith 需 Chrome 41 / Safari 9'],
  [/\.endsWith\s*\(/, 'String.endsWith 需 Chrome 41 / Safari 9'],
  [/\.padStart\s*\(/, 'String.padStart 需 Chrome 57 / Safari 10'],
  [/Number\.isInteger/, 'Number.isInteger 需 Chrome 34 / Safari 9'],
  [/\?\./, '可选链是语法错误（老内核整段不执行）'],
  [/\?\?/, '空值合并是语法错误（老内核整段不执行）'],
];

function checkEs5(): void {
  console.log('── A. 内联脚本 ES5 语法扫描 ──');
  if (RESCUE === null) {
    return;
  }
  check(RESCUE.length > 2000, `救援块非空且长度合理（${RESCUE.length} 字符）`);
  for (const [re, why] of BANNED) {
    const m = re.exec(RESCUE);
    if (!m) {
      check(true, `无 ${String(re)}`);
      continue;
    }
    const before = RESCUE.substring(0, m.index);
    const lineNo = before.split('\n').length;
    const line = RESCUE.split('\n')[lineNo - 1] ?? '';
    check(false, `出现禁用语法 ${String(re)}（第 ${lineNo} 行）`, `${line.trim()}\n原因：${why}`);
  }
}

// ────────────────────────── B. 可解析 + DOM id 齐全 ──────────────────────────

function checkParses(): void {
  console.log('\n── B. 能被 classic script 解析 / 引用的 id 都存在 ──');
  if (RESCUE === null) {
    return;
  }
  let parsed = true;
  try {
    // 只解析不执行：能构造出来就说明语法是通的。
    // eslint-disable-next-line no-new-func
    new Function(RESCUE);
  } catch (e) {
    parsed = false;
    check(false, '救援块语法解析失败', String(e));
  }
  if (parsed) {
    check(true, '救援块能被解析为普通脚本（无语法错误）');
  }

  // 脚本里 byId('x') 引用的 id，HTML 里必须有对应元素，否则运行到那一步就是
  // 「点了没反应 / 抛 null 引用」。这条防的是「改了 id 忘了改脚本」。
  const ids = new Set<string>();
  const re = /byId\('([^']+)'\)/g;
  let m = re.exec(RESCUE);
  while (m !== null) {
    ids.add(m[1]);
    m = re.exec(RESCUE);
  }
  check(ids.size >= 5, `脚本引用了 ${ids.size} 个 DOM id（应至少 5 个）`);
  for (const id of ids) {
    check(html.indexOf(`id="${id}"`) >= 0, `DOM 存在 id="${id}"`);
  }
}

// ────────────────────────── C. 种子列表一致 ──────────────────────────

function checkSeeds(): void {
  console.log('\n── C. 内置种子单一真源（seed-nodes.json） ──');
  const src = readFileSync(SEED_TS, 'utf8');
  check(
    /import\s+seeds\s+from\s+'\.\.\/seed-nodes\.json'/.test(src),
    'src/seed-nodes.ts 从 seed-nodes.json 导入（不硬编码地址）',
  );
  check(
    html.indexOf('var DANGEROUS_SEEDS = /* @dangerous:seeds */ [];') >= 0,
    'index.html 保留构建期注入占位符（不手抄种子列表）',
  );
  check(Array.isArray(SEED_NODES), `唯一真源是数组，当前 ${SEED_NODES.length} 条种子（允许为空）`);
  // 种子本身必须是通过校验的 https 地址（写错一个字符就是「永远探不通」）。
  for (const s of SEED_NODES) {
    check(normalizeServerOrigin(s) === s, `种子 ${s} 本身是合法 origin`);
  }
  // 源码内不写死任何部署域名：种子只来自 seed-nodes.json 或构建期 DANGEROUS_SEED_NODES。
  const jsonText = readFileSync(SEED_JSON, 'utf8');
  check(!/https?:\/\//.test(jsonText), 'seed-nodes.json 无硬编码 URL（默认 []）');
  // 产物里的逐字注入由 seed-inject.selftest.ts 在 vite build 之后断言。
}

// ────────────────────────── D. 手填地址判据一致 ──────────────────────────

const ORIGIN_VECTORS: Array<[string, string]> = [
  // ── 合法 ──
  ['https 纯 origin', 'https://example.com'],
  ['https 带尾斜杠', 'https://example.com/'],
  ['https 大写 scheme + 大写域名', 'HTTPS://Example.COM'],
  ['https 带端口', 'https://example.com:8443'],
  ['https 默认端口被省略', 'https://example.com:443'],
  ['http 默认端口被省略', 'http://192.168.1.9:80'],
  ['前后空白被去掉', '  https://example.com  '],
  ['localhost + http', 'http://localhost'],
  ['localhost 带端口', 'http://localhost:8080'],
  ['127.0.0.1', 'http://127.0.0.1'],
  ['127 段内其它地址', 'http://127.1.2.3'],
  ['10 段', 'http://10.0.0.7:8000'],
  ['192.168 段', 'http://192.168.1.9'],
  ['172.16 边界', 'http://172.16.0.1'],
  ['172.31 边界', 'http://172.31.255.255'],
  ['IPv6 环回', 'http://[::1]:8080'],
  ['https IPv6', 'https://[2001:db8::1]'],
  ['单段主机名（内网 DNS）https', 'https://nas'],
  // ── 非法：协议 / 路径 / 凭据 ──
  ['空串', ''],
  ['纯空白', '   '],
  ['没有 scheme', 'example.com'],
  ['ftp', 'ftp://example.com'],
  ['javascript:', 'javascript:alert(1)'],
  ['带路径', 'https://example.com/x'],
  ['带 query', 'https://example.com/?a=1'],
  ['带 hash', 'https://example.com/#a'],
  ['带路径与查询', 'https://example.com/chat?x=1'],
  ['userinfo 钓鱼写法', 'https://real.com@evil.com'],
  ['公网 http（必须拒）', 'http://example.com'],
  ['公网 http + 端口', 'http://example.com:8080'],
  ['172.15 不在私网段内', 'http://172.15.0.1'],
  ['172.32 不在私网段内', 'http://172.32.0.1'],
  ['11.0.0.1 不在私网段内', 'http://11.0.0.1'],
  ['域名里有空格', 'https://exa mple.com'],
  ['域名里有下划线', 'https://exa_mple.com'],
  ['畸形端口', 'https://example.com:abc'],
  ['端口越界', 'https://example.com:70000'],
  ['空端口', 'https://example.com:'],
  ['双斜杠但没有主机', 'https://'],
  ['只有点', 'https://.'],
];

function checkOriginParity(): void {
  console.log('\n── D. 手填地址判据：内联实现 vs src/nodes.ts ──');
  const block = slice(
    '/* @dangerous:origin-check:begin */',
    '/* @dangerous:origin-check:end */',
    '地址校验块',
  );
  if (block === null) {
    return;
  }

  let inlineFn: (raw: string) => string | null;
  try {
    // 这段是纯函数、只依赖正则与 String 方法，可以直接在 Node 里跑。
    const factory = new Function(`${block}\nreturn dangerousNormalizeOrigin;`) as () => (raw: string) => string | null;
    inlineFn = factory();
  } catch (e) {
    check(false, '地址校验块无法独立执行', String(e));
    return;
  }

  for (const [name, input] of ORIGIN_VECTORS) {
    const a = inlineFn(input);
    const b = normalizeServerOrigin(input);
    check(a === b, `${name}：${JSON.stringify(input)} → ${JSON.stringify(a)}`, `内联 ${JSON.stringify(a)} / nodes.ts ${JSON.stringify(b)}`);
  }

  // 反向兜底：至少要有「合法」和「非法」两类，否则断言全过也说明不了什么。
  const okCount = ORIGIN_VECTORS.filter(([, v]) => inlineFn(v) !== null).length;
  check(okCount > 0 && okCount < ORIGIN_VECTORS.length, `向量表里合法/非法两类都有（合法 ${okCount} / 非法 ${ORIGIN_VECTORS.length - okCount}）`);
}

// ────────────────────────── E. 别把主题脚本弄丢 ──────────────────────────

function checkThemeScript(): void {
  console.log('\n── E. 原有主题首帧脚本仍在 ──');
  check(html.indexOf("localStorage.getItem('dangerous.theme')") >= 0, '主题偏好仍从 dangerous.theme 读取');
  check(html.indexOf("setAttribute('data-theme'") >= 0, '仍会写 data-theme');
  check(html.indexOf('<div id="root"></div>') >= 0, '#root 仍在');
  check(html.indexOf('src="/src/main.tsx"') >= 0, '入口 bundle 仍在');
  // 主题脚本必须在 rescue 样式之前落地，否则深色首帧会闪一下浅色。
  const themeAt = html.indexOf('dangerous.theme');
  const styleAt = html.indexOf('<style id="dangerous-rescue-style">');
  check(themeAt > 0 && styleAt > themeAt, '主题脚本在救援样式之前（避免深色首帧闪白）');
}

console.log('index.html 内联救援脚本自测');
checkEs5();
checkParses();
checkSeeds();
checkOriginParity();
checkThemeScript();

// ══════════════════════ F. 行为（用最小 DOM 桩真跑一遍）══════════════════════
//
// 光有语法检查还不够：这段脚本最怕的是「语法没问题、逻辑跑不通」——
// 它偏偏只在后端已经挂了时才执行，用户没法反馈「救援页点了没反应」。
// 这里用一个手写的极简 DOM 桩把整段脚本真跑一遍，断言：
//   1. 全部探不通 → 救援层出现，并列出「当前 origin + 主 + 备」；
//   2. 只要有一台应答 → 救援层**不出现**（正常用户不该看到它）；
//   3. 手填地址非法 → 不跳转、有提示；合法 → 跳到该 origin 根路径；
//   4. 导入目录文件 → 只列表、标「未校验」、**一次导航都不发生**（防钓鱼回归）。

class StubEl {
  tag: string;
  id = '';
  className = '';
  type = '';
  value = '';
  onclick: (() => void) | null = null;
  onchange: (() => void) | null = null;
  /** setAttribute 落这里（测试只关心 data-open）。 */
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

  removeChild(child: StubEl): StubEl {
    const i = this.childNodes.indexOf(child);
    if (i >= 0) {
      this.childNodes.splice(i, 1);
    }
    return child;
  }

  setAttribute(key: string, value: string): void {
    this.attrs[key] = value;
  }

  removeAttribute(key: string): void {
    delete this.attrs[key];
  }
}

function textOf(el: StubEl): string {
  if (el.tag === '#text') {
    return el.value;
  }
  let out = '';
  for (const c of el.childNodes) {
    out += textOf(c);
  }
  return out;
}

interface Harness {
  navs: string[];
  probeUrls: string[];
  panelOpen: () => boolean;
  /** 每个候选按钮的整段文字（地址 + 标记）。 */
  servers: () => string[];
  importedNodes: () => string[];
  hint: (id: string) => string;
  triggerBoot: () => void;
  clickManual: (value: string) => void;
  parsePaste: (text: string) => void;
  clickNode: (index: number) => void;
}

function makeHarness(opts: {
  search?: string;
  port?: string;
  origin?: string;
  alive?: (url: string) => boolean;
  seeds?: string[];
}): Harness {
  const seeds = opts.seeds ?? SEED_NODES;
  const ids = [
    'root',
    'dangerous-rescue',
    'dangerous-rescue-servers',
    'dangerous-rescue-retry',
    'dangerous-rescue-address',
    'dangerous-rescue-go',
    'dangerous-rescue-hint',
    'dangerous-rescue-file',
    'dangerous-rescue-paste',
    'dangerous-rescue-parse',
    'dangerous-rescue-import-hint',
    'dangerous-rescue-nodes',
  ];
  const els: Record<string, StubEl> = {};
  for (const id of ids) {
    const el = new StubEl('div');
    el.id = id;
    els[id] = el;
  }

  const navs: string[] = [];
  const probeUrls: string[] = [];
  const alive = opts.alive ?? (() => false);

  const doc = {
    readyState: 'loading',
    listeners: {} as Record<string, Array<() => void>>,
    getElementById: (id: string) => (id in els ? els[id] : null),
    createElement: (tag: string) => new StubEl(tag),
    createTextNode: (text: string) => {
      const el = new StubEl('#text');
      el.value = text;
      return el;
    },
    addEventListener: (name: string, fn: () => void) => {
      if (!doc.listeners[name]) {
        doc.listeners[name] = [];
      }
      doc.listeners[name].push(fn);
    },
  };

  class FakeXHR {
    status = 0;
    timeout = 0;
    onload: (() => void) | null = null;
    onerror: (() => void) | null = null;
    ontimeout: (() => void) | null = null;
    onabort: (() => void) | null = null;
    private url = '';

    open(_method: string, url: string): void {
      this.url = url;
    }

    send(): void {
      probeUrls.push(this.url);
      if (alive(this.url)) {
        this.status = 200;
        if (this.onload) {
          this.onload();
        }
      } else if (this.onerror) {
        // 跨源不通 / 后端挂了在浏览器里都是 onerror（CORS 失败也算）。
        this.onerror();
      }
    }
  }

  const loc = {
    origin: opts.origin ?? 'https://current.example',
    port: opts.port ?? '',
    search: opts.search ?? '',
    replace: (u: string) => {
      navs.push(u);
    },
    href: '',
  };

  const store: Record<string, string> = {};
  const storage = {
    getItem: (k: string) => (k in store ? store[k] : null),
    setItem: (k: string, v: string) => {
      store[k] = v;
    },
    removeItem: (k: string) => {
      delete store[k];
    },
  };

  // 与 vite.config.ts 的 seedNodesPlugin 等价：在内存里把唯一真源注入占位符，
  // 让行为测试跑的是「构建后真正会下发给用户」的那份救援脚本。
  const seedsLiteral = '[' + seeds.map((s) => `'${s}'`).join(', ') + ']';
  const block = (
    slice('/* @dangerous:rescue:begin */', '/* @dangerous:rescue:end */', '救援脚本') ?? ''
  ).replace('/* @dangerous:seeds */ []', `/* @dangerous:seeds */ ${seedsLiteral}`);
  // 把脚本包进一个函数，用桩替换掉它依赖的宿主环境；它自己是 IIFE，会立即跑 boot。
  const factory = new Function(
    'document',
    'XMLHttpRequest',
    'location',
    'localStorage',
    'setInterval',
    'clearInterval',
    'FileReader',
    block,
  ) as (...args: unknown[]) => void;
  factory(
    doc,
    FakeXHR,
    loc,
    storage,
    () => 1,
    () => undefined,
    class {
      readAsText(): void {
        // 本测试不模拟选文件，走的是粘贴框那条路。
      }
    },
  );

  return {
    navs,
    probeUrls,
    panelOpen: () => els['dangerous-rescue'].attrs['data-open'] === '1',
    servers: () => els['dangerous-rescue-servers'].childNodes.map((li) => textOf(li)),
    importedNodes: () => els['dangerous-rescue-nodes'].childNodes.map((li) => textOf(li)),
    hint: (id: string) => textOf(els[id] ?? new StubEl('div')),
    triggerBoot: () => {
      for (const fn of doc.listeners['DOMContentLoaded'] ?? []) {
        fn();
      }
    },
    clickManual: (value: string) => {
      els['dangerous-rescue-address'].value = value;
      const btn = els['dangerous-rescue-go'];
      if (btn.onclick) {
        btn.onclick();
      }
    },
    parsePaste: (text: string) => {
      els['dangerous-rescue-paste'].value = text;
      const btn = els['dangerous-rescue-parse'];
      if (btn.onclick) {
        btn.onclick();
      }
    },
    clickNode: (index: number) => {
      const li = els['dangerous-rescue-nodes'].childNodes[index];
      const btn = li && li.childNodes[0];
      if (btn && btn.onclick) {
        btn.onclick();
      }
    },
  };
}

/** 最小可用的导出文件：两个合法地址（含一个内网 http）+ 一个公网 http 非法地址。 */
const DIRECTORY_JSON = JSON.stringify({
  kind: 'dangerous-node-directory',
  schema: 1,
  exported_at: '2026-11-13T00:00:00Z',
  heartbeat_s: 15,
  manifest: {
    schema: 1,
    network: 'dangerous',
    rev: 3,
    issued_at: '2026-11-13T00:00:00Z',
    issued_by: 'n0',
    nodes: [
      { id: 'n0', name: '甲', api: 'https://a.example', pubkey: 'K0', realm: 'main', realm_mode: 'owner', roles: [], weight: 50, accept_new: true },
      { id: 'n1', name: '乙', api: 'http://192.168.1.5:8080', pubkey: 'K1', realm: 'main', realm_mode: 'owner', roles: [], weight: 50, accept_new: true },
      { id: 'n2', name: '丙', api: 'http://evil.example', pubkey: 'K2', realm: 'main', realm_mode: 'owner', roles: [], weight: 50, accept_new: true },
    ],
    policy: { probe_timeout_ms: 800, probe_replicas: 6, sticky_minutes: 30, max_load_bp: 8500, ticket_ttl_hours: 720 },
    revoked: [],
    signatures: [],
  },
  health: [],
});

function checkBehavior(): void {
  console.log('\n── F. 行为：最小 DOM 桩里真跑一遍 ──');

  // 1) 全部探不通 → 出救援层，列出「当前 origin + 主 + 备」。
  const allDead = makeHarness({ alive: () => false });
  allDead.triggerBoot();
  check(allDead.panelOpen(), '全部探不通 → 救援层出现');
  const servers = allDead.servers();
  const expectedServers = ['https://current.example当前', ...SEED_NODES];
  check(
    servers.length === expectedServers.length &&
      expectedServers.every((v, i) => servers[i] === v),
    '候选列表 = 当前 origin（标「当前」）+ 唯一真源的全部种子',
    `实际 ${JSON.stringify(servers)}\n期望 ${JSON.stringify(expectedServers)}`,
  );
  check(
    allDead.probeUrls.length === 1 + SEED_NODES.length &&
      allDead.probeUrls.every((u) => u.indexOf('/api/v1/federation/status') > 0),
    `探测打的是 /api/v1/federation/status（${1 + SEED_NODES.length} 个候选并发）`,
    JSON.stringify(allDead.probeUrls),
  );

  // 2) 当前 origin 活着 → 不出救援层（正常用户完全无感）。
  const selfAlive = makeHarness({ alive: (u) => u.indexOf('https://current.example/') === 0 });
  selfAlive.triggerBoot();
  check(!selfAlive.panelOpen(), '当前 origin 应答 → 救援层不出现');

  // 3) 注入外部种子时：只有备用种子活着 → 也不出救援层（验证种子机制在空真源下仍可用）。
  const probeSeeds = ['https://seed.example'];
  const backupAlive = makeHarness({
    seeds: probeSeeds,
    alive: (u) => u.indexOf(probeSeeds[0] + '/') === 0,
  });
  backupAlive.triggerBoot();
  check(!backupAlive.panelOpen(), '只有备用种子应答 → 救援层不出现');

  // 4) 开关：?rescue=0 关、?rescue=1 强制、5173（vite dev）不探测。
  const off = makeHarness({ search: '?rescue=0' });
  off.triggerBoot();
  check(!off.panelOpen() && off.probeUrls.length === 0, '?rescue=0 → 不探测也不显示');
  const forced = makeHarness({ search: '?rescue=1' });
  forced.triggerBoot();
  check(forced.panelOpen() && forced.probeUrls.length === 0, '?rescue=1 → 强制显示（QA / 截图用）');
  const dev = makeHarness({ port: '5173' });
  dev.triggerBoot();
  check(!dev.panelOpen() && dev.probeUrls.length === 0, 'vite dev（5173）→ 不探测，不挡热更新');

  // 5) 手填地址：非法不跳转 + 有提示；合法跳到根路径。
  const manual = makeHarness({ alive: () => false });
  manual.triggerBoot();
  manual.clickManual('http://example.com');
  check(manual.navs.length === 0, '手填公网 http → 不跳转');
  check(manual.hint('dangerous-rescue-hint').length > 10, '手填公网 http → 给出提示文案', manual.hint('dangerous-rescue-hint'));
  manual.clickManual('https://ok.example/chat');
  check(manual.navs.length === 0, '手填带路径 → 不跳转');
  manual.clickManual('https://ok.example');
  check(
    manual.navs.length === 1 && manual.navs[0] === 'https://ok.example/',
    '手填合法地址 → 跳到该 origin 的根路径',
    JSON.stringify(manual.navs),
  );

  // 6) 导入目录文件：只列表、标「未校验」、绝不自动跳转。
  const imp = makeHarness({ alive: () => false });
  imp.triggerBoot();
  imp.parsePaste(DIRECTORY_JSON);
  const nodes = imp.importedNodes();
  check(imp.navs.length === 0, '导入目录文件 → 一次导航都没发生（绝不自动跳转）');
  check(nodes.length === 2, '导入目录文件 → 列出 2 个合法地址（公网 http 那条被跳过）', JSON.stringify(nodes));
  check(nodes.every((t) => t.indexOf('未校验') >= 0), '导入的每一条都标「未校验」', JSON.stringify(nodes));
  check(
    imp.hint('dangerous-rescue-import-hint').indexOf('未校验') >= 0,
    '导入后提示「请确认来源再点选」',
    imp.hint('dangerous-rescue-import-hint'),
  );
  check(nodes[0].indexOf('https://a.example') === 0, '列表第一项是清单里的第一个合法地址');
  check(nodes[1].indexOf('http://192.168.1.5:8080') === 0, '私有网段 http 被保留（内网自建是正常用法）');
  // 人工点一下才允许导航。
  imp.clickNode(0);
  check(
    imp.navs.length === 1 && imp.navs[0] === 'https://a.example/',
    '手动点选后才跳转',
    JSON.stringify(imp.navs),
  );

  // 7) 不是目录文件 → 明确提示，不列表、不跳转。
  const bad = makeHarness({ alive: () => false });
  bad.triggerBoot();
  bad.parsePaste('{"a":1}');
  check(bad.importedNodes().length === 0 && bad.navs.length === 0, '导入普通 JSON → 不列表、不跳转');
  check(
    bad.hint('dangerous-rescue-import-hint').indexOf('不是一份节点目录文件') >= 0,
    '导入普通 JSON → 提示「这不是一份节点目录文件」',
    bad.hint('dangerous-rescue-import-hint'),
  );
  bad.parsePaste('not json at all');
  check(bad.hint('dangerous-rescue-import-hint').indexOf('JSON') >= 0, '导入非 JSON 文本 → 提示解析失败');
}

checkBehavior();

console.log(
  failed === 0
    ? '\n结论：全部通过'
    : `\n结论：${failed} 项失败 —— 老内核上这段脚本可能整段不执行，救援路径等于不存在`,
);
if (failed > 0) {
  process.exitCode = 1;
}
