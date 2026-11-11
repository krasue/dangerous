// `safe-href.ts` 的自测（不引入任何 npm 依赖、不进 vite build、不参与 tsc 类型检查）。
//
// 为什么放在 web/scripts/ 而不是 web/src/：
//   1. tsconfig 的 include 是 ["src", "vite.config.ts"]，放这里既能 import
//      '../src/safe-href.ts'（带扩展名，node 才解析得到），又不会被 tsc 的
//      `noUnusedLocals` / `types: ["vite/client"]` 那一套约束到（本文件用了 process）；
//   2. server/internal/httpapi/browser_compat_test.go 会遍历 web/src 下所有
//      .ts/.tsx 查禁用 API，自测文件不该被卷进那条契约；
//   3. 它不被任何页面 import，所以 vite 的产物里不会有它。
//
// 跑法（Node ≥ 22.6，仓库 engines 要求 >=22）：
//   node --experimental-strip-types web/scripts/safe-href.selftest.ts
//
// 失败时退出码为 1，可以直接挂到 CI 里。
import { safeHref } from '../src/safe-href.ts';

/** [说明, 输入, 期望]；期望为 null 表示「必须拒绝」。 */
const VECTORS: Array<[string, string, string | null]> = [
  // ── 必须拒绝：脚本协议 ──
  ['javascript: 基本', 'javascript:alert(1)', null],
  ['javascript: 大小写混写', 'JaVaScRiPt:alert(1)', null],
  ['javascript: 前导 TAB（浏览器会剥掉再解析）', '\tjavascript:alert(1)', null],
  ['javascript: scheme 里夹 TAB（浏览器会剥掉）', 'java\tscript:alert(1)', null],
  ['data: HTML', 'data:text/html,<script>alert(1)</script>', null],
  ['vbscript:', 'vbscript:msgbox(1)', null],
  ['file:', 'file:///etc/passwd', null],

  // ── 必须拒绝：协议相对（含混合斜杠，v0.38.5 补的缺口）──
  ['// 协议相对', '//evil.com', null],
  ['\\\\ 协议相对（反斜杠）', '\\\\evil.com', null],
  ['/\\ 混合斜杠（WHATWG 里 \\ 等价于 /）', '/\\evil.com', null],
  ['\\/ 混合斜杠', '\\/evil.com', null],
  ['// 协议相对 + 空白包裹', '  //evil.com  ', null],

  // ── 必须放行：绝对 http(s)/mailto ──
  ['https 绝对地址', 'https://example.com/a?b=1#c', 'https://example.com/a?b=1#c'],
  ['http 大写 scheme', 'HTTP://Example.com/x', 'HTTP://Example.com/x'],
  ['mailto', 'mailto:a@b.c', 'mailto:a@b.c'],

  // ── 必须放行：站内相对 ──
  ['站内绝对路径', '/api/v1/images/abc123', '/api/v1/images/abc123'],
  ['锚点', '#某一段', '#某一段'],
  ['相对路径', '../docs/x', '../docs/x'],
  ['查询串', '?q=1', '?q=1'],
  ['路径里的冒号不是 scheme', '/api/v1/a:b', '/api/v1/a:b'],
  ['单斜杠', '/', '/'],

  // ── 空值 ──
  ['空串', '', null],
  ['纯空白', '   ', null],
];

let failed = 0;
for (let i = 0; i < VECTORS.length; i += 1) {
  const name = VECTORS[i][0];
  const input = VECTORS[i][1];
  const want = VECTORS[i][2];
  const got = safeHref(input);
  const ok = got === want;
  if (!ok) failed += 1;
  const show = (v: string | null) => (v === null ? 'null（拒绝）' : JSON.stringify(v));
  console.log(`${ok ? 'ok  ' : 'FAIL'} #${String(i + 1).padStart(2, '0')} ${name}`);
  console.log(`       输入 ${JSON.stringify(input)}`);
  console.log(`       期望 ${show(want)}  实际 ${show(got)}`);
}

console.log(
  failed === 0
    ? `\n结论：全部通过（${VECTORS.length} 个向量）`
    : `\n结论：${failed} / ${VECTORS.length} 个向量失败`,
);
if (failed > 0) process.exitCode = 1;
