// 构建产物 `web/dist` 的内置种子断言（对产物，不对源码）。
//
// 为什么必须对产物断言：
//   seedNodesPlugin 写错、顺序不对或被 apply 过滤掉时，源码测试不会红，
//   而 dist/index.html 里的内联救援脚本会带着空种子列表发出去 ——
//   「bundle 加载不出来时最后一根救命绳」静默失效，没有任何报错。
//
// 跑法（由 `npm run build` 在 `vite build` 之后自动调用）：
//   node --experimental-strip-types web/scripts/seed-inject.selftest.ts
import { readFileSync, existsSync, readdirSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
import { readSeedNodes } from './seed-source.ts';

const HERE = dirname(fileURLToPath(import.meta.url));
const WEB = join(HERE, '..');
const DIST = join(WEB, 'dist');
const DIST_INDEX = join(DIST, 'index.html');
const SEEDS = readSeedNodes(WEB);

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

const expectedLiteral = '[' + SEEDS.map((s) => `'${s}'`).join(', ') + ']';

console.log(`唯一真源 seed-nodes.json：${expectedLiteral}`);
if (!existsSync(DIST_INDEX)) {
  check(false, `构建产物不见了：${DIST_INDEX}`);
  process.exitCode = 1;
} else {
  const dist = readFileSync(DIST_INDEX, 'utf8');
  const m = /var DANGEROUS_SEEDS = \/\* @dangerous:seeds \*\/ (\[[\s\S]*?\]);/.exec(dist);
  check(m !== null, 'dist/index.html 里找到已注入的 DANGEROUS_SEEDS');
  check(
    m !== null && m[1] === expectedLiteral,
    '内联种子与 seed-nodes.json 逐字一致（含顺序、ES5 单引号）',
    `产物 ${m === null ? '<missing>' : m[1]}\n真源 ${expectedLiteral}`,
  );

  // bundle 侧：src/seed-nodes.ts 的 SEED_NODES 也应带齐每条种子。
  const assets = join(DIST, 'assets');
  const jsFiles = existsSync(assets)
    ? readdirSync(assets).filter((f) => f.endsWith('.js'))
    : [];
  const js = jsFiles.map((f) => readFileSync(join(assets, f), 'utf8')).join('\n');
  for (const s of SEEDS) {
    check(js.indexOf(s) >= 0, `bundle 中含种子 ${s}`);
  }
}

console.log(`\n${assertions} 项断言，${failed} 项失败`);
if (failed > 0) process.exitCode = 1;
