// 构建产物 `web/dist/index.html` 的版本 meta 断言（v0.44.0）。
//
// 为什么必须对**产物**断言，而不是只断言源码：
//
//   `transformIndexHtml` 插件写错了不会让任何源码测试变红 —— 源码 index.html 里
//   本来就没有这条 meta（它靠注入）。插件不生效 / 顺序写错 / `apply` 过滤掉了 build，
//   表现是「dist 里没有这条 meta」，而页面上的哨兵读不到 meta 就静默退出 ——
//   于是整个「旧版本用户也能知道有新版本」的能力**一条日志都不打地消失了**。
//   这类「静默失效」只能靠对产物断言抓住。
//
// 跑法（由 `npm run build` 在 `vite build` **之后**自动调用）：
//   node --experimental-strip-types web/scripts/version-meta.selftest.ts
import { readFileSync, existsSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const HERE = dirname(fileURLToPath(import.meta.url));
const WEB = join(HERE, '..');
const DIST_INDEX = join(WEB, 'dist', 'index.html');
const VERSION_FILE = join(WEB, '..', 'VERSION');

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

const expected = readFileSync(VERSION_FILE, 'utf8').replace(/^\s+|\s+$/g, '');
console.log(`VERSION 文件内容：${expected}`);

if (!existsSync(DIST_INDEX)) {
  check(false, `构建产物不见了：${DIST_INDEX}`, '本脚本必须在 `vite build` 之后运行（见 package.json 的 build 脚本）');
  console.log(`\n${assertions} 项断言，${failed} 项失败`);
  process.exitCode = 1;
  process.exit();
}

const dist = readFileSync(DIST_INDEX, 'utf8');

const NEEDLE = '<meta name="dangerous-version"';
const at = dist.indexOf(NEEDLE);
check(at >= 0, 'dist/index.html 里有 <meta name="dangerous-version" …>');

// 只允许一条：两条同名 meta 时浏览器取哪一条是不确定的，等于版本判据随机。
let occurrences = 0;
let scan = dist.indexOf(NEEDLE);
while (scan >= 0) {
  occurrences += 1;
  scan = dist.indexOf(NEEDLE, scan + NEEDLE.length);
}
check(occurrences === 1, `这条 meta 恰好出现 1 次（实际 ${occurrences} 次）`);

// 值必须与 VERSION 文件逐字一致 —— 这是「与 __APP_VERSION__ 同源」的唯一证据。
const m = /<meta name="dangerous-version" content="([^"]*)"\s*\/?>/.exec(dist);
check(m !== null, '能解析出 content 属性（属性顺序 / 自闭合写法都没被改坏）');
const actual = m === null ? '' : m[1];
check(actual === expected, `content 与 VERSION 一致（产物 ${JSON.stringify(actual)} / VERSION ${JSON.stringify(expected)}）`);
check(/^v\d+\.\d+\.\d+/.test(actual), `content 形如 vX.Y.Z（实际 ${JSON.stringify(actual)}）`);

// 必须落在 <head> 里：塞到 <body> 末尾虽然也能被脚本读到，但那条 meta 会在
// 首屏之外的位置，早于它出现的脚本就读不到（顺序依赖，脆）。
const headEnd = dist.indexOf('</head>');
check(headEnd > 0 && at > 0 && at < headEnd, '这条 meta 位于 <head> 内');

// 哨兵本体必须还在产物里（vite 不会删内联脚本，但改 html 结构时可能被带走）。
check(dist.indexOf('@dangerous:version:begin') >= 0, '产物里仍有版本哨兵（@dangerous:version:begin）');
check(dist.indexOf('dangerous-version-banner') >= 0, '产物里仍有横幅的 DOM id 与样式');
check(dist.indexOf('dangerous-version-style') >= 0, '产物里仍有横幅的内联样式');
// 救援脚本同样不能被这段改动挤掉（Go 侧以它为锚点）。
check(dist.indexOf('@dangerous:rescue:begin') >= 0, '产物里仍有救援脚本');

// 版本横幅里出现的版本号必须是真实值，不能是占位符。
check(dist.indexOf('dangerous-version" content="v0') >= 0, '注入的版本号是真实发布号（不是占位符）', `content=${JSON.stringify(actual)}`);

console.log(`\n${assertions} 项断言，${failed} 项失败`);
if (failed > 0) {
  process.exitCode = 1;
} else {
  console.log(`结论：dist/index.html 的版本 meta 正确（content="${actual}"）`);
}
